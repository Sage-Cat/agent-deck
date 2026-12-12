package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// Controller drives workflows one step at a time. It is the only writer of
// workflow state; every transition is one store transaction, and every
// external effect (a worktree, a launch, a stop) is made idempotent by a
// deterministic name recorded before the effect.
type Controller struct {
	Store    *Store
	Sessions Sessions
	// Root holds the workflows' worktrees and artifacts:
	// <Root>/<workflow>/{ws,attempts}/...
	Root string
	// ProfilesDir holds the directories of all profiles, Root's own among
	// them: a resource another profile's workflow holds is not free. ""
	// looks at this profile only.
	ProfilesDir string
	// RunnerCommand returns the command line that runs the verifier on a
	// check spec file (agent-deck workflow exec-check --spec <path>).
	RunnerCommand func(specPath string) string
	// Group is the agent-deck group workflow sessions are placed in; the
	// workflow id is appended.
	Group string
	// TurnGrace is how long after dispatch a finished turn without a report
	// is still taken as start-up rather than "stopped without a report".
	TurnGrace time.Duration
	// ContainerRuntime is the program that runs a refactoring workflow's
	// docker checks in their pinned image (default "docker"); it takes
	// docker's run flags.
	ContainerRuntime string
	// CancelWait is how long Cancel waits for a stopped verifier's summary
	// before it keeps the verifier's leases (default 15s).
	CancelWait time.Duration
	Now        func() time.Time
	// Exe and Profile start workflow drivers: the agent-deck binary and the
	// resolved profile (see ProcessStarter).
	Exe     string
	Profile string
	// ReportCommand is an optional local destination for finished reports.
	ReportCommand     []string
	readReportCommand func() []string

	// stopSeen is when a pass first saw a step's session stopped without a
	// report, by attempt id (see watchSubAgent).
	stopSeen sync.Map
}

var wfLog = logging.ForComponent(logging.CompWorkflow)

func (c *Controller) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Controller) group(w *Workflow) string {
	if c.Group == "" {
		return "workflows/" + w.ID
	}
	return c.Group + "/" + w.ID
}

// maxStepsPerTick bounds how many transitions one workflow makes in a tick,
// so a fast chain (finish → next attempt queued → dispatched) completes in
// one tick without a runaway loop.
const maxStepsPerTick = 8

// Tick advances every live workflow as far as it can go without waiting,
// in this process and without driver locks: for tests and one-off passes.
// A workflow is normally run by its own driver (RunWorkflow).
func (c *Controller) Tick(ctx context.Context) error {
	wfs, err := c.Store.View().Workflows()
	if err != nil {
		return err
	}
	var errs []error
	// A cancelled workflow is only visited while it holds a lease that its
	// cancel kept (releaseKeptLeases).
	var leased map[string]bool
	for _, w := range wfs {
		if w.State == StateCancelled && leased == nil {
			leased = map[string]bool{}
			leases, err := c.Store.View().Leases()
			if err != nil {
				return err
			}
			for _, l := range leases {
				leased[l.WorkflowID] = true
			}
		}
		if w.State == StateFailed || (w.State == StateCancelled && !leased[w.ID]) {
			continue
		}
		if _, err := c.tickWorkflow(ctx, w.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// tickWorkflow advances one workflow as far as it can go without waiting
// and reports whether it changed anything.
func (c *Controller) tickWorkflow(ctx context.Context, id string) (bool, error) {
	moved := false
	for i := 0; i < maxStepsPerTick; i++ {
		progressed, err := c.lockedStep(ctx, id)
		if err != nil {
			return moved, fmt.Errorf("workflow %s: %w", id, err)
		}
		if !progressed {
			break
		}
		moved = true
	}
	return moved, nil
}

// load reads a workflow with its single task and the task's attempts.
func (c *Controller) load(id string) (*Workflow, *Task, []*Attempt, error) {
	v := c.Store.View()
	w, err := v.Workflow(id)
	if err != nil {
		return nil, nil, nil, err
	}
	tasks, err := v.Tasks(id)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(tasks) == 0 {
		return nil, nil, nil, fmt.Errorf("workflow %s has no task", id)
	}
	atts, err := v.Attempts(tasks[0].ID)
	if err != nil {
		return nil, nil, nil, err
	}
	return w, tasks[0], atts, nil
}

// live returns the newest attempt of the task that is not terminal.
func live(atts []*Attempt) *Attempt {
	for i := len(atts) - 1; i >= 0; i-- {
		if !atts[i].ExecState.Terminal() {
			return atts[i]
		}
	}
	return nil
}

func byID(atts []*Attempt, id string) *Attempt {
	for _, a := range atts {
		if a.ID == id {
			return a
		}
	}
	return nil
}

func (c *Controller) lockedStep(ctx context.Context, id string) (bool, error) {
	unlock, err := c.exclusive()
	if err != nil {
		return false, err
	}
	defer unlock()
	return c.step(ctx, id)
}

// step makes at most one transition of one workflow and reports whether it
// changed anything.
func (c *Controller) step(ctx context.Context, id string) (bool, error) {
	w, t, atts, err := c.load(id)
	if err != nil {
		return false, err
	}
	if w.State == StateCancelled && IsResearchKind(t.Kind) {
		res, err := c.releaseKeptLeases(ctx, w, atts)
		return len(res.Released) > 0, err
	}
	if w.State == StateCancelled || w.State == StateFailed {
		return false, nil
	}
	switch familyOf(t.Kind) {
	case FamilyReview:
		return c.stepReview(ctx, w, t, atts)
	case FamilyWriting:
		return c.stepWriting(ctx, w, t, atts)
	case FamilyResearch:
		return c.stepResearch(ctx, w, t, atts)
	case FamilyRefactoring:
		return c.stepRefactoring(ctx, w, t, atts)
	}
	a := live(atts)
	if a == nil {
		return false, nil
	}
	switch a.ExecState {
	case ExecBlocked:
		return false, nil // waits for retry, assign or cancel
	case ExecWaitingInput:
		if a.Role == RoleVerify {
			// The verifier has finished and its evidence is recorded;
			// only the user (retry or cancel) moves it on.
			return false, nil
		}
	case ExecQueued:
		if w.Paused {
			return false, nil // pause stops new dispatches only
		}
		return c.start(ctx, w, t, atts, a)
	}
	return c.observe(ctx, w, t, atts, a)
}

// start begins a queued attempt.
func (c *Controller) start(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	switch a.Role {
	case RoleThink:
		return c.startThink(ctx, w, t, a)
	case RoleCode:
		return c.startCode(ctx, w, t, atts, a)
	case RoleVerify:
		return c.startVerify(ctx, w, t, atts, a)
	case RoleReview:
		return c.startReview(ctx, w, t, atts, a)
	case RoleIntegrate:
		return c.integrate(ctx, w, t, atts, a)
	}
	return false, fmt.Errorf("attempt %s has unknown role %s", a.ID, a.Role)
}

// observe checks a running or waiting attempt.
func (c *Controller) observe(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	if a.Role != RoleVerify {
		if settling, err := c.reportSettling(ctx, a); err != nil || settling {
			return false, err
		}
	}
	switch a.Role {
	case RoleThink:
		return c.observeThink(ctx, w, t, atts, a)
	case RoleCode:
		return c.observeCode(ctx, w, t, atts, a)
	case RoleVerify:
		return c.observeVerify(ctx, w, t, atts, a)
	case RoleReview:
		return c.observeReview(ctx, w, t, atts, a)
	}
	return false, nil
}

// reportSettle is how long a report may stay untouched while its agent's
// turn goes on before it is judged anyway.
const reportSettle = 5 * time.Minute

// reportSettling reports whether an agent's report must wait before it is
// judged: the agent wrote it but its turn goes on, so the report, or the
// files and commits it points at, may still change. A report untouched for
// reportSettle is judged anyway, so a session whose status never settles
// cannot hold the workflow.
func (c *Controller) reportSettling(ctx context.Context, a *Attempt) (bool, error) {
	if a.SessionID == "" {
		return false, nil
	}
	fi, err := os.Stat(filepath.Join(a.ArtifactsDir, ReportFile))
	if err != nil || time.Since(fi.ModTime()) >= reportSettle {
		return false, nil
	}
	info, err := c.Sessions.Info(ctx, a.SessionID)
	if err != nil {
		return false, err
	}
	return info.Exists && !sessionEnded(info) && !sessionTurnOver(info) && !sessionErrored(info) &&
		info.Substate != "interactive-menu" && !blockingSubstate(info.Substate), nil
}

// --- dispatch ---------------------------------------------------------------

// dispatch launches the attempt's session at most once. The intent (the
// title) was committed with the attempt row; a session found under that
// title is adopted, so a crash between launch and record never launches a
// second one.
func (c *Controller) dispatch(ctx context.Context, w *Workflow, a *Attempt, spec LaunchSpec) (bool, error) {
	spec.Title = a.SessionTitle
	if spec.Group == "" && spec.Parent == "" {
		var err error
		if spec.Parent, spec.Group, err = c.placement(ctx, w, a); errors.Is(err, errCodeLeadDeleted) {
			return true, c.blockAttempt(w, a, ExecBlocked, err.Error())
		} else if err != nil {
			return false, err
		}
	}
	id, found, err := c.Sessions.Find(ctx, a.SessionTitle)
	if err != nil {
		return false, fmt.Errorf("looking for session %s: %w", a.SessionTitle, err)
	}
	pending := false
	if !found {
		res, err := c.Sessions.Launch(ctx, spec)
		switch {
		case errors.Is(err, ErrSessionExists):
			id, found, err = c.Sessions.Find(ctx, a.SessionTitle)
			if err != nil || !found {
				return false, fmt.Errorf("session %s exists but cannot be found: %v", a.SessionTitle, err)
			}
		case err != nil:
			return true, c.blockAttempt(w, a, ExecBlocked, "launch failed: "+err.Error())
		default:
			id, pending = res.SessionID, res.MessagePending
		}
	}
	state := DispatchLaunched
	if pending {
		state = DispatchUnknown
	}
	return true, c.Store.Update(func(tx *Tx) error {
		a.SessionID, a.DispatchState, a.DispatchAt = id, state, c.now()
		a.ExecState, a.StartedAt, a.Reason = ExecRunning, c.now(), ""
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "dispatched", map[string]any{"session_id": id, "title": a.SessionTitle, "adopted": found,
			"tool": a.Assignment.Tool, "account": a.Assignment.Account, "model": a.Assignment.Model, "effort": a.Assignment.Effort, "delivery": state})
	})
}

func writePrompt(a *Attempt, prompt []byte) (string, error) {
	if err := os.MkdirAll(a.ArtifactsDir, 0o755); err != nil {
		return "", fmt.Errorf("creating artifacts dir: %w", err)
	}
	path := filepath.Join(a.ArtifactsDir, PromptFile)
	if err := atomicfile.WriteFileDurable(path, prompt, 0o644); err != nil {
		return "", fmt.Errorf("writing prompt: %w", err)
	}
	return path, nil
}

// --- code -------------------------------------------------------------------

func (c *Controller) startCode(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	lead := ""
	if codeLeadMode(t) {
		var err error
		if lead, err = c.findCodeLead(ctx, atts, a); err != nil {
			return false, err
		}
	}
	// One writer per workspace: the previous writer's session must be
	// stopped before this one starts, and the lease must be free. The lead
	// is the one writer of its workflow: it is never stopped for a fix.
	if prev := byID(atts, a.PrevAttemptID); prev != nil && prev.SessionID != "" && prev.SessionID != lead {
		info, err := c.Sessions.Info(ctx, prev.SessionID)
		if err != nil {
			return false, err
		}
		if !sessionEnded(info) {
			if err := c.Sessions.Stop(ctx, prev.SessionID); err != nil {
				return false, fmt.Errorf("stopping previous writer %s: %w", prev.SessionID, err)
			}
			return false, nil // confirm the stop on the next tick
		}
	}
	lease := "workspace:" + a.Workspace
	err := c.Store.Update(func(tx *Tx) error { return tx.AcquireLease(lease, w.ID, a.ID, "writer") })
	var held *LeaseHeldError
	if errors.As(err, &held) {
		return false, c.noteWaiting(a, "waiting for "+held.Error())
	} else if err != nil {
		return false, err
	}
	if err := EnsureBranchWorktree(ctx, w.RepoPath, a.Workspace, a.Branch, w.BaseCommit); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing workspace: "+err.Error())
	}
	data := PromptData{
		WorkflowID: w.ID, TaskID: t.ID, AttemptID: a.ID, Goal: w.Goal, DoneWhen: orNone(w.DoneWhen),
		Workspace: a.Workspace, Branch: a.Branch, Base: w.BaseCommit, ReportPath: filepath.Join(a.ArtifactsDir, ReportFile),
	}
	if trig := byID(atts, a.SubjectAttemptID); trig != nil {
		data.FixCause, data.FixEvidence = fixCause(trig)
	}
	data.PlanPath = planPath(atts)
	data.Lead = codeLeadMode(t)
	prompt, err := RenderPrompt(RoleCode, data)
	if err != nil {
		return false, err
	}
	path, err := writePrompt(a, prompt)
	if err != nil {
		return false, err
	}
	if lead != "" {
		return c.sendLead(ctx, w, a, lead, path)
	}
	if codeLeadMode(t) {
		if err := c.markLaunch(a); err != nil {
			return false, err
		}
	}
	return c.dispatch(ctx, w, a, LaunchSpec{Path: a.Workspace, Tool: a.Assignment.Tool, Account: a.Assignment.Account,
		Model: a.Assignment.Model, Effort: a.Assignment.Effort, MessageFile: path})
}

// planPath is the plan of the workflow's finished planning attempt, "" when
// there is none.
func planPath(atts []*Attempt) string {
	for i := len(atts) - 1; i >= 0; i-- {
		if a := atts[i]; a.Role == RoleThink && a.ExecState == ExecFinished {
			return filepath.Join(a.ArtifactsDir, PlanFile)
		}
	}
	return ""
}

// --- think ------------------------------------------------------------------

// startThink runs the planner on a read-only checkout of the base commit.
func (c *Controller) startThink(ctx context.Context, w *Workflow, t *Task, a *Attempt) (bool, error) {
	if err := EnsureDetachedWorktree(ctx, w.RepoPath, a.Workspace, w.BaseCommit); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing planning workspace: "+err.Error())
	}
	prompt, err := RenderPrompt(RoleThink, PromptData{WorkflowID: w.ID, TaskID: t.ID, AttemptID: a.ID, Goal: w.Goal,
		DoneWhen: orNone(w.DoneWhen), Workspace: a.Workspace, Base: w.BaseCommit,
		PlanPath: filepath.Join(a.ArtifactsDir, PlanFile), ReportPath: filepath.Join(a.ArtifactsDir, ReportFile)})
	if err != nil {
		return false, err
	}
	path, err := writePrompt(a, prompt)
	if err != nil {
		return false, err
	}
	return c.dispatch(ctx, w, a, LaunchSpec{Path: a.Workspace, Tool: a.Assignment.Tool, Account: a.Assignment.Account,
		Model: a.Assignment.Model, Effort: a.Assignment.Effort, MessageFile: path})
}

func (c *Controller) observeThink(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	rep, err := ReadPlanReport(filepath.Join(a.ArtifactsDir, ReportFile), a)
	if errors.Is(err, ErrNoReport) {
		return c.watchAgent(ctx, w, a)
	}
	if err != nil {
		return c.setWaiting(w, a, "invalid plan report: "+err.Error())
	}
	if rep.Status == "blocked" {
		return true, c.blockAttempt(w, a, ExecBlocked, "planner reports blocked: "+rep.Summary)
	}
	plan := filepath.Join(a.ArtifactsDir, PlanFile)
	sum, err := FileSHA256(plan)
	if err != nil {
		return c.setWaiting(w, a, "the plan report is written but "+PlanFile+" is missing")
	}
	next := c.newCodeAttempt(w, t, len(atts)+1)
	return true, c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFinished, AccAccepted, c.now(), ""
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		t.Phase, t.ExecState = PhaseImplement, ExecRunning
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		w.Phase, w.State, w.Reason = PhaseImplement, StateActive, ""
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "planned", map[string]string{"plan": plan, "sha256": sum, "summary": rep.Summary})
	})
}

// fixCause explains a fix attempt from the attempt that asked for it.
func fixCause(trig *Attempt) (cause, evidence string) {
	switch trig.Role {
	case RoleReview:
		return fmt.Sprintf("The independent review %s asked for changes.", trig.ID), filepath.Join(trig.ArtifactsDir, ReportFile)
	case RoleVerify:
		return fmt.Sprintf("The checks of attempt %s failed on your candidate %s.", trig.ID, short(trig.CandidateCommit)),
			filepath.Join(trig.ArtifactsDir, SummaryFile)
	}
	return "", ""
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(no extra criteria: the goal itself, with the project's checks passing)"
	}
	return s
}

func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

func (c *Controller) observeCode(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	rep, err := ReadImplementationReport(filepath.Join(a.ArtifactsDir, ReportFile), a)
	if err == nil {
		if rep.Status == "blocked" {
			return true, c.blockAttempt(w, a, ExecBlocked, "implementer reports blocked: "+rep.Summary)
		}
		return c.finishCode(ctx, w, t, atts, a, rep)
	}
	if !errors.Is(err, ErrNoReport) {
		return c.setWaiting(w, a, "invalid implementer report: "+err.Error())
	}
	return c.watchAgent(ctx, w, a)
}

// watchAgent maps the session's observed state onto an attempt that has not
// produced its report yet.
func (c *Controller) watchAgent(ctx context.Context, w *Workflow, a *Attempt) (bool, error) {
	info, err := c.Sessions.Info(ctx, a.SessionID)
	if err != nil {
		return false, err
	}
	switch {
	case blockingSubstate(info.Substate):
		advice := "change the assignment or wait, then retry"
		if _, t, _, err := c.load(w.ID); err != nil {
			return false, err
		} else if IsCatalogKind(t.Kind) {
			advice = "wait until it clears, then retry"
		}
		return true, c.blockAttempt(w, a, ExecBlocked, fmt.Sprintf("%s session reports %s; %s", a.Assignment.Tool, info.Substate, advice))
	case sessionEnded(info):
		return true, c.blockAttempt(w, a, ExecBlocked, "session ended without a report")
	case sessionErrored(info):
		return c.setWaiting(w, a, "the agent's session shows an error")
	case info.Substate == "interactive-menu":
		return c.setWaiting(w, a, "the agent asks for an action in its session")
	case sessionTurnOver(info) && c.now().Sub(a.DispatchAt) > c.turnGrace():
		return c.setWaiting(w, a, reasonNoReport)
	}
	if a.ExecState == ExecWaitingInput {
		return true, c.Store.Update(func(tx *Tx) error {
			a.ExecState, a.Reason = ExecRunning, ""
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			w.State, w.Reason = StateActive, ""
			return tx.UpdateWorkflow(w)
		})
	}
	return false, nil
}

// reasonNoReport is why a step waits when its agent's turn ended without
// a report.
const reasonNoReport = "the agent stopped without writing its report"

func (c *Controller) turnGrace() time.Duration {
	if c.TurnGrace > 0 {
		return c.TurnGrace
	}
	return 90 * time.Second
}

func (c *Controller) setWaiting(w *Workflow, a *Attempt, reason string) (bool, error) {
	if a.ExecState == ExecWaitingInput && a.Reason == reason {
		return false, nil
	}
	return true, c.blockAttempt(w, a, ExecWaitingInput, reason)
}

// noteWaiting records why a queued attempt cannot start yet, without
// changing its state.
func (c *Controller) noteWaiting(a *Attempt, reason string) error {
	if a.Reason == reason {
		return nil
	}
	return c.Store.Update(func(tx *Tx) error {
		a.Reason = reason
		return tx.UpdateAttempt(a)
	})
}

// blockAttempt puts an attempt (and so its workflow) into blocked or
// waiting_input with a reason.
func (c *Controller) blockAttempt(w *Workflow, a *Attempt, state ExecState, reason string) error {
	return c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Reason = state, reason
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		w.Reason = reason
		if state == ExecBlocked {
			w.State = StateBlocked
		} else {
			w.State = StateWaitingInput
		}
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, string(state), reason)
	})
}

func (c *Controller) finishCode(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt, rep ImplementationReport) (bool, error) {
	dirt, err := Dirt(ctx, a.Workspace)
	if err != nil {
		return false, err
	}
	if len(dirt) > 0 {
		return c.setWaiting(w, a, "the report is written but the workspace has uncommitted changes: "+strings.Join(dirt, "; "))
	}
	head, err := RevParse(ctx, a.Workspace, "HEAD")
	if err != nil {
		return false, err
	}
	if ok, err := IsAncestor(ctx, a.Workspace, w.BaseCommit, head); err != nil {
		return false, err
	} else if !ok {
		return true, c.blockAttempt(w, a, ExecBlocked, "the candidate does not descend from the base commit")
	}
	if head == w.BaseCommit {
		return true, c.blockAttempt(w, a, ExecBlocked, "the implementer finished without a commit")
	}
	tree, err := TreeOf(ctx, a.Workspace, head)
	if err != nil {
		return false, err
	}
	if prev := byID(atts, t.CandidateAttemptID); prev != nil && a.PrevAttemptID != "" && prev.CandidateTree == tree {
		// Verifying and reviewing the rejected tree again would drop its
		// findings and spend a fix iteration on nothing.
		return true, c.blockAttempt(w, a, ExecBlocked, "the fix attempt left the rejected candidate unchanged")
	}
	next := c.newAttempt(w, t, len(atts)+1, RoleVerify, PhaseVerify)
	next.SubjectAttemptID = a.ID
	next.CandidateCommit, next.CandidateTree, next.BaseCommit = head, tree, w.BaseCommit
	next.Workspace = c.attemptWorkspace(w, next)
	return true, c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.FinishedAt, a.Reason = ExecFinished, c.now(), ""
		a.CandidateCommit, a.CandidateTree = head, tree
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if err := tx.ReleaseLease("workspace:"+a.Workspace, a.ID); err != nil {
			return err
		}
		t.Phase, t.ExecState, t.CandidateAttemptID, t.Acceptance = PhaseVerify, ExecRunning, a.ID, AccPending
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		w.Phase, w.State, w.Reason = PhaseVerify, StateActive, ""
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "candidate", map[string]string{"commit": head, "tree": tree, "summary": rep.Summary})
	})
}

// --- verify -----------------------------------------------------------------

// checkPhase maps an attempt phase onto the profile's check phases.
func checkPhase(p Phase) string {
	if p == PhaseFinalVerify {
		return "final_verify"
	}
	return "verify"
}

func (c *Controller) startVerify(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	profile, err := ProfileFromJSON(w.ProfileJSON)
	if err != nil {
		return false, err
	}
	phase := checkPhase(a.Phase)
	// Leases first: a check never runs while another attempt holds one of
	// its resources. All or nothing, in one transaction.
	resources := map[string]bool{}
	for _, ch := range profile.Checks {
		if ch.RunsIn(phase) {
			for _, r := range ch.Resources {
				resources[r] = true
			}
		}
	}
	names := make([]string, 0, len(resources))
	for r := range resources {
		names = append(names, r)
	}
	sort.Strings(names)
	if wait, err := c.takeLeases(w, a, "check", names); err != nil {
		return false, err
	} else if wait != "" {
		return false, c.noteWaiting(a, wait)
	}
	if err := EnsureDetachedWorktree(ctx, w.RepoPath, a.Workspace, a.CandidateCommit); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing verify workspace: "+err.Error())
	}
	man, err := BuildManifest(ctx, w.RepoPath, w.RepoIdentity, a.BaseCommit, a.CandidateCommit, t.SpecDigest, w.ProfileDigest, nil)
	if err != nil {
		return false, err
	}
	snap, err := man.ID()
	if err != nil {
		return false, err
	}
	a.SnapshotID = snap
	spec := CheckRunSpec{WorkflowID: w.ID, TaskID: t.ID, AttemptID: a.ID, SnapshotID: snap, Phase: phase,
		Worktree: a.Workspace, Candidate: a.CandidateCommit, Artifacts: a.ArtifactsDir, Profile: profile, Manifest: man}
	if err := os.MkdirAll(a.ArtifactsDir, 0o755); err != nil {
		return false, fmt.Errorf("creating artifacts dir: %w", err)
	}
	if err := writeJSONFile(filepath.Join(a.ArtifactsDir, "snapshot.json"), man); err != nil {
		return false, err
	}
	specPath := filepath.Join(a.ArtifactsDir, SpecFile)
	if err := writeJSONFile(specPath, spec); err != nil {
		return false, err
	}
	if err := c.Store.Update(func(tx *Tx) error { return tx.UpdateAttempt(a) }); err != nil {
		return false, err
	}
	return c.dispatch(ctx, w, a, LaunchSpec{Path: a.Workspace, Command: c.RunnerCommand(specPath)})
}

func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding %s: %w", filepath.Base(path), err)
	}
	if err := atomicfile.WriteFileDurable(path, b, 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}
	return nil
}

func (c *Controller) observeVerify(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	sum, err := ReadVerificationSummary(filepath.Join(a.ArtifactsDir, SummaryFile), a)
	if errors.Is(err, ErrNoReport) {
		info, ierr := c.Sessions.Info(ctx, a.SessionID)
		if ierr != nil {
			return false, ierr
		}
		if sessionEnded(info) {
			// The summary may have landed between the two reads.
			sum, err = ReadVerificationSummary(filepath.Join(a.ArtifactsDir, SummaryFile), a)
		}
	}
	if errors.Is(err, ErrNoReport) {
		info, ierr := c.Sessions.Info(ctx, a.SessionID)
		if ierr != nil {
			return false, ierr
		}
		if sessionEnded(info) {
			// Leases stay held: nothing proves the checks' processes and
			// devices were released.
			return true, c.blockAttempt(w, a, ExecBlocked, "the verifier ended without a summary; its resources stay leased until released by hand")
		}
		return false, nil
	}
	if err == nil {
		err = verifyReceipts(a.ArtifactsDir, sum)
	}
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "invalid verification evidence: "+err.Error())
	}
	return true, c.Store.Update(func(tx *Tx) error {
		for _, ch := range sum.Checks {
			for _, r := range ch.Runs {
				if err := tx.InsertReceipt(ReceiptRow{AttemptID: a.ID, SnapshotID: a.SnapshotID, CheckName: ch.Name, RunIndex: r.Run,
					Outcome: r.Outcome, ExitCode: r.ExitCode, ReceiptPath: filepath.Join(a.ArtifactsDir, r.Receipt), ReceiptSHA256: r.ReceiptSHA256}); err != nil {
					return err
				}
			}
		}
		if len(sum.Survivors) > 0 {
			// Processes outlived their check: nothing proves the devices
			// and slots are free, so the leases stay with this attempt.
			a.ExecState, a.Verdict, a.Reason = ExecBlocked, AccInconclusive, sum.Reason
			a.FinishedAt = c.now()
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			w.State, w.Reason = StateBlocked, sum.Reason+"; check the processes, then release-lease"
			if err := tx.UpdateWorkflow(w); err != nil {
				return err
			}
			return tx.AddEvent(w.ID, a.ID, "verification_survivors", sum.Survivors)
		}
		if err := releaseLeases(tx, a.ID); err != nil {
			return err
		}
		a.FinishedAt = c.now()
		switch sum.Verdict {
		case VerdictPass:
			a.ExecState, a.Verdict = ExecFinished, AccAccepted
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			if err := tx.AddEvent(w.ID, a.ID, "verified", map[string]string{"snapshot": a.SnapshotID, "commit": a.CandidateCommit}); err != nil {
				return err
			}
			return c.afterVerifyPass(tx, w, t, atts, a)
		case VerdictFail:
			a.ExecState, a.Verdict = ExecFinished, AccNeedsChanges
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			return c.requestFix(tx, w, t, atts, a, "checks failed")
		case VerdictWaitInput:
			a.ExecState, a.Verdict, a.Reason = ExecWaitingInput, AccInconclusive, sum.Reason
			w.State, w.Reason = StateWaitingInput, sum.Reason
		default:
			a.ExecState, a.Verdict, a.Reason = ExecBlocked, AccInconclusive, sum.Reason
			w.State, w.Reason = StateBlocked, "verification inconclusive: "+sum.Reason
		}
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "verification_"+sum.Verdict, sum.Reason)
	})
}

// verifyReceipts checks that every receipt the summary names exists with
// the recorded hash, belongs to the attempt and is of exactly the check and
// run that name it: one run never counts twice.
func verifyReceipts(dir string, sum VerificationSummary) error {
	seen := map[string]bool{}
	for _, ch := range append(append([]CheckOutcome{}, sum.Checks...), sum.Restore...) {
		for _, r := range ch.Runs {
			path := filepath.Join(dir, r.Receipt)
			if seen[path] {
				return fmt.Errorf("receipt %s is named twice", r.Receipt)
			}
			seen[path] = true
			if rel, err := filepath.Rel(dir, path); err != nil || strings.HasPrefix(rel, "..") {
				return fmt.Errorf("receipt %s is outside the attempt", r.Receipt)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("receipt %s: %w", r.Receipt, err)
			}
			if BytesSHA256(b) != r.ReceiptSHA256 {
				return fmt.Errorf("receipt %s does not match its hash", r.Receipt)
			}
			var rc Receipt
			if err := json.Unmarshal(b, &rc); err != nil {
				return fmt.Errorf("receipt %s: %w", r.Receipt, err)
			}
			if rc.AttemptID != sum.AttemptID || rc.SnapshotID != sum.SnapshotID || rc.Outcome != r.Outcome {
				return fmt.Errorf("receipt %s does not belong to this run", r.Receipt)
			}
			kind := "check"
			if r.Run == 0 {
				kind = "preflight"
			}
			if rc.Check != ch.Name || rc.Run != r.Run || rc.Kind != kind || rc.ExitCode != r.ExitCode {
				return fmt.Errorf("receipt %s is of %s %s run %d, not of %s run %d", r.Receipt, rc.Kind, rc.Check, rc.Run, ch.Name, r.Run)
			}
			for _, log := range []struct{ path, sum string }{{rc.StdoutPath, rc.StdoutSHA256}, {rc.StderrPath, rc.StderrSHA256}} {
				if got, err := FileSHA256(log.path); err != nil || got != log.sum {
					return fmt.Errorf("log %s does not match its receipt", log.path)
				}
			}
		}
	}
	return nil
}

func releaseLeases(tx *Tx, attemptID string) error {
	leases, err := tx.Leases()
	if err != nil {
		return err
	}
	for _, l := range leases {
		if l.AttemptID == attemptID {
			if err := tx.ReleaseLease(l.Resource, attemptID); err != nil {
				return err
			}
		}
	}
	return nil
}

// afterVerifyPass moves a task whose checks passed on to its next phase.
func (c *Controller) afterVerifyPass(tx *Tx, w *Workflow, t *Task, atts []*Attempt, a *Attempt) error {
	if a.Phase == PhaseFinalVerify {
		integ := byID(atts, a.SubjectAttemptID)
		reviewed := c.acceptedReviewTree(atts)
		if integ != nil && integ.CandidateTree == reviewed {
			return c.markReady(tx, w, t, integ, "the integrated tree is identical to the reviewed candidate")
		}
		next := c.newAttempt(w, t, len(atts)+1, RoleReview, PhaseFinalReview)
		// The final review judges what the merge brings onto the target's
		// tip, not the target's own new commits.
		next.SubjectAttemptID, next.BaseCommit = a.SubjectAttemptID, a.BaseCommit
		next.CandidateCommit, next.CandidateTree = a.CandidateCommit, a.CandidateTree
		next.Workspace = c.attemptWorkspace(w, next)
		t.Phase, w.Phase = PhaseFinalReview, PhaseFinalReview
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.InsertAttempt(next)
	}
	next := c.newAttempt(w, t, len(atts)+1, RoleReview, PhaseReview)
	next.SubjectAttemptID, next.BaseCommit = a.SubjectAttemptID, w.BaseCommit
	next.CandidateCommit, next.CandidateTree = a.CandidateCommit, a.CandidateTree
	next.Workspace = c.attemptWorkspace(w, next)
	t.Phase, w.Phase = PhaseReview, PhaseReview
	if err := tx.UpdateTask(t); err != nil {
		return err
	}
	if err := tx.UpdateWorkflow(w); err != nil {
		return err
	}
	return tx.InsertAttempt(next)
}

// acceptedReviewTree is the tree of the newest candidate an independent
// review accepted.
func (c *Controller) acceptedReviewTree(atts []*Attempt) string {
	for i := len(atts) - 1; i >= 0; i-- {
		a := atts[i]
		if a.Role == RoleReview && a.Verdict == AccAccepted {
			return a.CandidateTree
		}
	}
	return ""
}

// requestFix starts a fix attempt on the implementer's branch, or blocks
// the workflow when the fix limit is reached. trig is the attempt that
// asked for changes.
func (c *Controller) requestFix(tx *Tx, w *Workflow, t *Task, atts []*Attempt, trig *Attempt, cause string) error {
	code := byID(atts, t.CandidateAttemptID)
	if code == nil || trig.Phase == PhaseFinalVerify || trig.Phase == PhaseFinalReview {
		w.State, w.Reason = StateBlocked, cause+" on the integrated result; retry starts a fix on the implementer's branch, or cancel"
		t.ExecState, t.Reason = ExecBlocked, w.Reason
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, trig.ID, "blocked", w.Reason)
	}
	t.Acceptance = AccNeedsChanges
	if t.FixIterations >= w.FixLimit {
		w.State = StateBlocked
		w.Reason = fmt.Sprintf("%s after %d fix iteration(s), the limit; see %s; retry allows one more fix, or cancel",
			cause, t.FixIterations, trig.ArtifactsDir)
		t.ExecState, t.Reason = ExecBlocked, w.Reason
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, trig.ID, "fix_limit", w.Reason)
	}
	_, err := c.insertFix(tx, w, t, atts, code, trig, cause, nil)
	return err
}

// insertFix queues a fix attempt on the implementer's branch for the
// findings or failures of trig.
func (c *Controller) insertFix(tx *Tx, w *Workflow, t *Task, atts []*Attempt, code, trig *Attempt, cause string, as *Assignment) (*Attempt, error) {
	t.FixIterations++
	next := c.newAttempt(w, t, len(atts)+1, RoleCode, PhaseImplement)
	if as != nil {
		next.Assignment = *as
	}
	next.PrevAttemptID, next.SubjectAttemptID = code.ID, trig.ID
	next.Workspace, next.Branch, next.BaseCommit = code.Workspace, code.Branch, w.BaseCommit
	t.Phase, t.ExecState, t.Reason, w.Phase, w.State, w.Reason = PhaseImplement, ExecRunning, "", PhaseImplement, StateActive, ""
	if err := tx.UpdateTask(t); err != nil {
		return nil, err
	}
	if err := tx.UpdateWorkflow(w); err != nil {
		return nil, err
	}
	if err := tx.InsertAttempt(next); err != nil {
		return nil, err
	}
	return next, tx.AddEvent(w.ID, next.ID, "fix_requested", map[string]any{"cause": cause, "by": trig.ID, "iteration": t.FixIterations})
}

// --- review -----------------------------------------------------------------

func (c *Controller) startReview(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	if err := EnsureDetachedWorktree(ctx, w.RepoPath, a.Workspace, a.CandidateCommit); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing review workspace: "+err.Error())
	}
	ctxDir := filepath.Join(a.ArtifactsDir, "context")
	scratch := filepath.Join(a.ArtifactsDir, "scratch")
	for _, d := range []string{ctxDir, scratch} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return false, fmt.Errorf("creating %s: %w", d, err)
		}
	}
	files, err := c.reviewContext(ctx, w, atts, a, ctxDir)
	if err != nil {
		return false, err
	}
	ctxSum, err := writeContextManifest(ctxDir, files, c.independence(w, ctx, a))
	if err != nil {
		return false, err
	}
	man, err := BuildManifest(ctx, w.RepoPath, w.RepoIdentity, a.BaseCommit, a.CandidateCommit, t.SpecDigest, w.ProfileDigest, nil)
	if err != nil {
		return false, err
	}
	man.ContextSHA256 = ctxSum
	snap, err := man.ID()
	if err != nil {
		return false, err
	}
	a.SnapshotID = snap
	if err := writeJSONFile(filepath.Join(a.ArtifactsDir, "snapshot.json"), man); err != nil {
		return false, err
	}
	a.Independence = c.independence(w, ctx, a).Level
	if err := c.Store.Update(func(tx *Tx) error { return tx.UpdateAttempt(a) }); err != nil {
		return false, err
	}
	prompt, err := RenderPrompt(RoleReview, PromptData{WorkflowID: w.ID, TaskID: t.ID, AttemptID: a.ID, SnapshotID: snap,
		Workspace: a.Workspace, Base: a.BaseCommit, Candidate: a.CandidateCommit, ContextDir: ctxDir, ScratchDir: scratch,
		PlanPath: reviewPlanPath(ctxDir), ReportPath: filepath.Join(a.ArtifactsDir, ReportFile), Focus: reviewFocus(t)})
	if err != nil {
		return false, err
	}
	path, err := writePrompt(a, prompt)
	if err != nil {
		return false, err
	}
	return c.dispatch(ctx, w, a, LaunchSpec{Path: a.Workspace, Tool: a.Assignment.Tool, Account: a.Assignment.Account,
		Model: a.Assignment.Model, Effort: a.Assignment.Effort, MessageFile: path})
}

// reviewContext writes the neutral package a reviewer gets: requirements,
// the diff and the verifier's own results. No implementer notes.
func (c *Controller) reviewContext(ctx context.Context, w *Workflow, atts []*Attempt, a *Attempt, dir string) ([]string, error) {
	task := fmt.Sprintf("# Requirements\n\nRepository: %s\nTarget branch: %s\n\n## Goal\n\n%s\n\n## Done when\n\n%s\n",
		w.RepoPath, w.TargetRef, w.Goal, orNone(w.DoneWhen))
	if err := atomicfile.WriteFileDurable(filepath.Join(dir, "task.md"), []byte(task), 0o644); err != nil {
		return nil, fmt.Errorf("writing review requirements: %w", err)
	}
	patch, err := DiffPatch(ctx, w.RepoPath, a.BaseCommit, a.CandidateCommit)
	if err != nil {
		return nil, err
	}
	if err := atomicfile.WriteFileDurable(filepath.Join(dir, "diff.patch"), []byte(patch), 0o644); err != nil {
		return nil, fmt.Errorf("writing review diff: %w", err)
	}
	files := []string{"task.md", "diff.patch"}
	if p := planPath(atts); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("reading plan for review: %w", err)
		}
		if err := atomicfile.WriteFileDurable(filepath.Join(dir, PlanFile), b, 0o644); err != nil {
			return nil, fmt.Errorf("writing review plan: %w", err)
		}
		files = append(files, PlanFile)
	}
	for i := len(atts) - 1; i >= 0; i-- {
		v := atts[i]
		if v.Role == RoleVerify && v.CandidateCommit == a.CandidateCommit && v.Verdict == AccAccepted {
			b, err := os.ReadFile(filepath.Join(v.ArtifactsDir, SummaryFile))
			if err != nil {
				return nil, fmt.Errorf("reading verification for review: %w", err)
			}
			if err := atomicfile.WriteFileDurable(filepath.Join(dir, "verification.json"), b, 0o644); err != nil {
				return nil, fmt.Errorf("writing review verification: %w", err)
			}
			files = append(files, "verification.json")
			break
		}
	}
	return files, nil
}

func reviewPlanPath(ctxDir string) string {
	p := filepath.Join(ctxDir, PlanFile)
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// Independence records how independent a review is and what context the
// workflow could not keep from it.
type Independence struct {
	Level   string   `json:"level"` // procedural or partial
	Reasons []string `json:"reasons,omitempty"`
}

func (c *Controller) independence(w *Workflow, ctx context.Context, a *Attempt) Independence {
	ind := Independence{Level: "procedural"}
	if w.Roles.Code.Tool == a.Assignment.Tool {
		ind.Level = "partial"
		ind.Reasons = append(ind.Reasons, "reviewer and implementer use the same tool family ("+a.Assignment.Tool+")")
	}
	for _, f := range []string{"CLAUDE.md", "AGENTS.md", ".claude/CLAUDE.md"} {
		if _, err := os.Stat(filepath.Join(a.Workspace, f)); err == nil {
			ind.Reasons = append(ind.Reasons, "repository instructions loaded automatically: "+f)
		}
	}
	ind.Reasons = append(ind.Reasons, "the tool's own global instructions and memory of account "+orDefault(a.Assignment.Account)+" are not separated")
	return ind
}

func orDefault(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

// writeContextManifest records the files given to the reviewer with their
// hashes and the known limits of independence; its hash goes into the
// review snapshot.
func writeContextManifest(dir string, files []string, ind Independence) (string, error) {
	type entry struct {
		Name   string `json:"name"`
		SHA256 string `json:"sha256"`
	}
	m := struct {
		SchemaVersion int          `json:"schema_version"`
		Files         []entry      `json:"files"`
		Independence  Independence `json:"independence"`
	}{SchemaVersion: 1, Independence: ind}
	for _, f := range files {
		sum, err := FileSHA256(filepath.Join(dir, f))
		if err != nil {
			return "", fmt.Errorf("hashing review context %s: %w", f, err)
		}
		m.Files = append(m.Files, entry{Name: f, SHA256: sum})
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encoding review context manifest: %w", err)
	}
	if err := atomicfile.WriteFileDurable(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		return "", fmt.Errorf("writing review context manifest: %w", err)
	}
	return BytesSHA256(b), nil
}

func (c *Controller) observeReview(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	rep, err := ReadReviewReport(filepath.Join(a.ArtifactsDir, ReportFile), a)
	if codeLeadMode(t) && err != nil {
		// The reviewer is under the lead and never waits for the user.
		redo := func(reason string) error { return c.redoReview(ctx, w, t, atts, a, reason) }
		if errors.Is(err, ErrNoReport) {
			return c.watchSubAgent(ctx, w, a, redo)
		}
		return true, redo("its report is not valid: " + err.Error())
	}
	if errors.Is(err, ErrNoReport) {
		return c.watchAgent(ctx, w, a)
	}
	if err != nil {
		return c.setWaiting(w, a, "invalid review report: "+err.Error())
	}
	return true, c.Store.Update(func(tx *Tx) error {
		for _, f := range rep.Findings {
			if err := tx.InsertFinding(FindingRow{AttemptID: a.ID, SnapshotID: a.SnapshotID, FindingID: f.ID, Severity: f.Severity,
				Kind: f.Kind, File: f.File, Line: f.Line, Summary: f.Summary}); err != nil {
				return err
			}
		}
		a.ExecState, a.FinishedAt, a.Reason = ExecFinished, c.now(), ""
		if rep.Verdict == "pass" {
			a.Verdict = AccAccepted
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			if err := tx.AddEvent(w.ID, a.ID, "review_pass", map[string]any{"snapshot": a.SnapshotID, "findings": len(rep.Findings)}); err != nil {
				return err
			}
			if a.Phase == PhaseFinalReview {
				return c.markReady(tx, w, t, byID(atts, a.SubjectAttemptID), "final review passed")
			}
			t.Acceptance = AccAccepted
			next := c.newAttempt(w, t, len(atts)+1, RoleIntegrate, PhaseIntegrate)
			next.SubjectAttemptID, next.BaseCommit = a.SubjectAttemptID, w.BaseCommit
			next.CandidateCommit, next.CandidateTree = a.CandidateCommit, a.CandidateTree
			next.Workspace, next.Branch = c.integrationPlace(w, atts, next)
			t.Phase, w.Phase = PhaseIntegrate, PhaseIntegrate
			if err := tx.UpdateTask(t); err != nil {
				return err
			}
			if err := tx.UpdateWorkflow(w); err != nil {
				return err
			}
			return tx.InsertAttempt(next)
		}
		a.Verdict = AccNeedsChanges
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if err := tx.AddEvent(w.ID, a.ID, "review_changes_requested", map[string]any{"blocking": rep.BlockingFindings()}); err != nil {
			return err
		}
		return c.requestFix(tx, w, t, atts, a, fmt.Sprintf("review found %d blocking finding(s)", rep.BlockingFindings()))
	})
}

// redoReview handles a reviewer under the lead that gave no usable review:
// the review runs once more in a new session. When that one gives none
// either, the step stops the workflow with the reason: an unfinished review
// never counts toward integration.
func (c *Controller) redoReview(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt, reason string) error {
	if a.SessionID != "" {
		if err := c.Sessions.Stop(ctx, a.SessionID); err != nil {
			wfLog.Warn("workflow_substep_stop_failed", slog.String("attempt", a.ID), slog.String("error", err.Error()))
		}
	}
	for _, p := range atts {
		if p.ID != a.ID && p.Role == RoleReview && p.Phase == a.Phase && p.CandidateCommit == a.CandidateCommit &&
			p.ExecState == ExecFailed && p.Verdict == AccInconclusive {
			return c.blockAttempt(w, a, ExecBlocked, "the independent review did not finish twice ("+reason+"); retry runs it again, or cancel")
		}
	}
	return c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), "the review did not finish: "+reason
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if err := tx.AddEvent(w.ID, a.ID, "closed_without_report", reason); err != nil {
			return err
		}
		next := c.newAttempt(w, t, len(atts)+1, RoleReview, a.Phase)
		next.SubjectAttemptID, next.BaseCommit = a.SubjectAttemptID, a.BaseCommit
		next.CandidateCommit, next.CandidateTree = a.CandidateCommit, a.CandidateTree
		next.Workspace = c.attemptWorkspace(w, next)
		if w.State != StateActive {
			w.State, w.Reason = StateActive, ""
			if err := tx.UpdateWorkflow(w); err != nil {
				return err
			}
		}
		return tx.InsertAttempt(next)
	})
}

// --- integrate --------------------------------------------------------------

// integrationPlace is where an integration attempt merges: the first one on
// wf/<id>-integration, later ones (after a fix or a retry) on their own
// branch, each cut fresh from the target tip, so an old merge is never
// reused or rewritten.
func (c *Controller) integrationPlace(w *Workflow, atts []*Attempt, a *Attempt) (workspace, branch string) {
	for _, p := range atts {
		if p.Role == RoleIntegrate && p.ID != a.ID {
			return filepath.Join(c.Root, w.ID, "ws", fmt.Sprintf("%02d-integrate", a.Seq)), fmt.Sprintf("wf/%s-integration-%02d", w.ID, a.Seq)
		}
	}
	return filepath.Join(c.Root, w.ID, "ws", "integration"), "wf/" + w.ID + "-integration"
}

// integrate merges the accepted candidate into a fresh integration branch
// cut from the target's current tip, in its own worktree. It never touches
// the user's target branch.
func (c *Controller) integrate(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	tip, err := RevParse(ctx, w.RepoPath, w.TargetRef)
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "target "+w.TargetRef+" does not resolve: "+err.Error())
	}
	if err := EnsureBranchWorktree(ctx, w.RepoPath, a.Workspace, a.Branch, tip); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing integration workspace: "+err.Error())
	}
	head, err := MergeInto(ctx, a.Workspace, a.CandidateCommit, fmt.Sprintf("Merge workflow %s: %s", w.ID, w.Title))
	if errors.Is(err, ErrMergeConflict) {
		return true, c.blockAttempt(w, a, ExecBlocked, "the candidate conflicts with "+w.TargetRef+": "+err.Error())
	}
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "integration failed: "+err.Error())
	}
	if ok, err := IsAncestor(ctx, a.Workspace, tip, head); err != nil {
		return false, err
	} else if !ok {
		// An earlier run of this attempt merged onto an older tip and the
		// target has moved since: that merge must not be passed off as one
		// on the current tip.
		return true, c.blockAttempt(w, a, ExecBlocked, "the target moved during integration; retry integrates again from the new tip")
	}
	tree, err := TreeOf(ctx, a.Workspace, head)
	if err != nil {
		return false, err
	}
	next := c.newAttempt(w, t, len(atts)+1, RoleVerify, PhaseFinalVerify)
	next.SubjectAttemptID, next.BaseCommit = a.ID, tip
	next.CandidateCommit, next.CandidateTree = head, tree
	next.Workspace = c.attemptWorkspace(w, next)
	return true, c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt = ExecFinished, AccAccepted, c.now()
		a.BaseCommit, a.CandidateCommit, a.CandidateTree = tip, head, tree
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		t.Phase, w.Phase = PhaseFinalVerify, PhaseFinalVerify
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "integrated", map[string]string{"target_tip": tip, "commit": head, "tree": tree})
	})
}

// markReady records the result: a local integration commit with evidence.
func (c *Controller) markReady(tx *Tx, w *Workflow, t *Task, integ *Attempt, why string) error {
	if integ == nil {
		return fmt.Errorf("no integration attempt to mark ready")
	}
	t.Phase, t.ExecState, t.Acceptance = PhaseDone, ExecFinished, AccAccepted
	if err := tx.UpdateTask(t); err != nil {
		return err
	}
	w.Phase, w.State, w.Reason = PhaseDone, StateReady, ""
	w.Verification = VerifPassed
	w.ResultCommit, w.ResultBranch = integ.CandidateCommit, integ.Branch
	if err := tx.UpdateWorkflow(w); err != nil {
		return err
	}
	return tx.AddEvent(w.ID, integ.ID, "ready_for_user", map[string]string{"commit": integ.CandidateCommit, "branch": integ.Branch, "why": why})
}
