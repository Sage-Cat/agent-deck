package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// A review workflow checks the change from a base commit to a head commit
// and ends with a written result, not a commit:
//
//	lead: risk map ─┐
//	peer A review ──┼─▶ lead: rulings on a neutral register ─▶ [probe ─▶ lead: final] ─▶ result.md
//	peer B review ──┘
//
// The lead is the workflow's controller agent: one session that gets every
// lead step as a new message, the parent of every other session.

// ResultFile is the result of a review workflow, written by the lead.
const ResultFile = "result.md"

// ResultPath is where a review workflow's result is written.
func (c *Controller) ResultPath(w *Workflow) string { return filepath.Join(c.Root, w.ID, ResultFile) }

func (c *Controller) reviewContextDir(w *Workflow) string {
	return filepath.Join(c.Root, w.ID, "context")
}

// errLeadDeleted: a review's later steps build on the lead's conversation,
// so a deleted lead cannot be replaced.
var errLeadDeleted = errors.New("the lead's session was deleted; the review cannot go on without it: cancel and create it again")

// leadTitle is the title of the lead's session: the kind's short name and
// the workflow's title, "Deep_review - R4 TS master". Dispatch adopts a
// session by its title, so a new workflow's title is made unique first
// (uniqueTitle).
func leadTitle(w *Workflow, k Kind) string {
	return strings.ReplaceAll(k.Title, " ", "_") + " - " + w.Title
}

// uniqueTitle is title, or title with " (2)", " (3)"… when another workflow
// of the profile has it or a session already carries the lead title it
// would give: the lead of a new workflow must never adopt someone else's
// session.
func (c *Controller) uniqueTitle(ctx context.Context, title string, k Kind) (string, error) {
	all, err := c.Store.View().Workflows()
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, w := range all {
		taken[w.Title] = true
	}
	for n := 1; ; n++ {
		t := title
		if n > 1 {
			t = fmt.Sprintf("%s (%d)", title, n)
		}
		if taken[t] {
			continue
		}
		lead := leadTitle(&Workflow{Title: t}, k)
		if _, found, err := c.Sessions.Find(ctx, lead); err != nil {
			return "", fmt.Errorf("looking for session %s: %w", lead, err)
		} else if !found {
			return t, nil
		}
	}
}

// titleStillUnique fails a create that lost a race to another create of
// the same title.
func titleStillUnique(tx *Tx, w *Workflow) error {
	all, err := tx.Workflows()
	if err != nil {
		return err
	}
	for _, o := range all {
		if o.ID != w.ID && o.Title == w.Title {
			return fmt.Errorf("a workflow titled %q was created at the same time; create this one again", w.Title)
		}
	}
	return nil
}

func (c *Controller) createReview(ctx context.Context, o CreateOptions, k Kind) (*Workflow, error) {
	if strings.TrimSpace(o.Goal) == "" {
		return nil, fmt.Errorf("a workflow needs a goal")
	}
	repo, err := TopLevel(ctx, o.Repo)
	if err != nil {
		return nil, fmt.Errorf("%s is not inside a git repository: %w", o.Repo, err)
	}
	scope, err := resolveReviewScope(ctx, repo, o.TargetRef)
	if err != nil {
		return nil, err
	}
	head, base := scope.Head, scope.Base
	o.TargetRef = strings.TrimSpace(o.TargetRef)
	identity, err := RepoIdentity(ctx, repo)
	if err != nil {
		return nil, err
	}
	profileJSON, profileDigest, err := o.Profile.JSON()
	if err != nil {
		return nil, err
	}
	spec, err := json.Marshal(TaskSpec{Goal: o.Goal, DoneWhen: o.DoneWhen, Kind: k.ID, Head: head, Against: scope.Against,
		Group: strings.TrimSpace(o.Group), SourceDir: sourceDirectory(o.Repo, repo)})
	if err != nil {
		return nil, fmt.Errorf("encoding task spec: %w", err)
	}
	id, err := newID("wf")
	if err != nil {
		return nil, err
	}
	if o.Title == "" {
		o.Title = firstLine(o.Goal, 60)
	}
	if o.Title, err = c.uniqueTitle(ctx, o.Title, k); err != nil {
		return nil, err
	}
	w := &Workflow{
		ID: id, Title: o.Title, RepoPath: repo, RepoIdentity: identity, TargetRef: o.TargetRef, BaseCommit: base,
		Goal: o.Goal, DoneWhen: o.DoneWhen, ProfileName: o.ProfileName, ProfileJSON: profileJSON, ProfileDigest: profileDigest,
		State: StateActive, Phase: PhaseReview,
	}
	task := &Task{
		ID: id + "-t1", WorkflowID: id, Title: o.Title, Kind: k.ID, SpecJSON: string(spec), SpecDigest: BytesSHA256(spec),
		SpecVersion: 1, ExecState: ExecRunning, Phase: PhaseReview, Acceptance: AccPending,
	}
	atts := []*Attempt{c.newKindAttempt(w, task, k, 1, RoleLead, PhaseRiskmap, k.Lead, head)}
	for i, p := range k.Peers {
		atts = append(atts, c.newKindAttempt(w, task, k, i+2, RolePeer, PhaseReview, p, head))
	}
	err = c.Store.Update(func(tx *Tx) error {
		if err := titleStillUnique(tx, w); err != nil {
			return err
		}
		if err := tx.InsertWorkflow(w); err != nil {
			return err
		}
		if err := tx.InsertTask(task); err != nil {
			return err
		}
		for _, a := range atts {
			if err := tx.InsertAttempt(a); err != nil {
				return err
			}
		}
		return tx.AddEvent(id, "", "created", map[string]any{"repo": repo, "kind": k.ID, "head_ref": o.TargetRef, "head": head,
			"against": scope.Against, "base": base, "scope": scope.kind(), "agents": k.Agents(), "prompt_version": reviewPromptVersion})
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// newKindAttempt builds a queued attempt of a catalog kind: its slot's
// assignment, its own checkout of the head (the lead keeps one for all its
// steps) and a readable session title.
func (c *Controller) newKindAttempt(w *Workflow, t *Task, k Kind, seq int, role Role, phase Phase, s Slot, head string) *Attempt {
	a := c.newAttempt(w, t, seq, role, phase)
	a.Assignment = s.Assignment
	if s.OwnAccount {
		if spec, err := t.Spec(); err == nil {
			a.Assignment.Account = spec.Accounts[s.Label]
		}
	}
	a.BaseCommit, a.CandidateCommit = w.BaseCommit, head
	switch role {
	case RoleLead:
		a.Workspace = filepath.Join(c.Root, w.ID, "ws", "lead")
		a.SessionTitle = leadTitle(w, k)
	case RoleProbe:
		a.Workspace = c.attemptWorkspace(w, a)
		a.SessionTitle = fmt.Sprintf("%s-check-%s", a.ID, s.Label)
	case RoleEvidence:
		a.Workspace = c.attemptWorkspace(w, a)
		a.SessionTitle = fmt.Sprintf("%s-evidence-%s", a.ID, s.Label)
	case RoleValidator:
		a.Workspace = c.attemptWorkspace(w, a)
		a.SessionTitle = fmt.Sprintf("%s-validate-%s", a.ID, s.Label)
	default:
		a.Workspace = c.attemptWorkspace(w, a)
		a.SessionTitle = fmt.Sprintf("%s-review-%s", a.ID, s.Label)
	}
	a.DispatchKey = a.ID + "/" + string(role) + "/" + s.Label
	return a
}

// leadSession is the id of the lead's session, once it is launched.
func leadSession(atts []*Attempt) string {
	for _, a := range atts {
		if a.Role == RoleLead && a.SessionID != "" {
			return a.SessionID
		}
	}
	return ""
}

// stepReview makes at most one transition of a review workflow. Several
// attempts run at once, so it looks at every unfinished one in order and
// moves the workflow on only when none is left.
func (c *Controller) stepReview(ctx context.Context, w *Workflow, t *Task, atts []*Attempt) (bool, error) {
	k, ok := LookupKind(t.Kind)
	if !ok {
		return false, fmt.Errorf("unknown workflow kind %q", t.Kind)
	}
	if changed, err := c.syncKindState(w, atts); changed || err != nil {
		return changed, err
	}
	for _, a := range atts {
		var progressed bool
		var err error
		switch a.ExecState {
		case ExecFinished, ExecFailed, ExecCancelled, ExecBlocked:
			continue
		case ExecQueued:
			if w.Paused {
				continue
			}
			progressed, err = c.startKind(ctx, k, w, t, atts, a)
		default:
			progressed, err = c.observeKind(ctx, k, w, t, atts, a)
		}
		if err != nil || progressed {
			return progressed, err
		}
	}
	return c.advanceReview(ctx, k, w, t, atts)
}

// syncKindState derives the workflow's state from all its unfinished
// attempts: blocked when one is blocked, waiting when one waits for the
// user, active otherwise. One attempt resuming must not hide another that
// still needs the user.
func (c *Controller) syncKindState(w *Workflow, atts []*Attempt) (bool, error) {
	switch w.State {
	case StateActive, StateBlocked, StateWaitingInput:
	default:
		return false, nil
	}
	state, reason := StateActive, ""
	for _, a := range atts {
		switch {
		case a.ExecState == ExecBlocked && state != StateBlocked:
			state, reason = StateBlocked, a.Reason
		case a.ExecState == ExecWaitingInput && state == StateActive:
			state, reason = StateWaitingInput, a.Reason
		}
	}
	if state == w.State {
		return false, nil
	}
	return true, c.Store.Update(func(tx *Tx) error {
		w.State, w.Reason = state, reason
		return tx.UpdateWorkflow(w)
	})
}

func (c *Controller) startKind(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	lead := leadSession(atts)
	if a.Role != RoleLead && lead == "" {
		return false, c.noteWaiting(a, "waiting for the lead's session")
	}
	if a.Role != RoleLead {
		// agent-deck refuses a sub-session of a session it no longer has.
		info, err := c.Sessions.Info(ctx, lead)
		if err != nil {
			return false, err
		}
		if !info.Exists {
			return true, c.blockAttempt(w, a, ExecBlocked, errLeadDeleted.Error())
		}
	}
	if err := EnsureDetachedWorktree(ctx, w.RepoPath, a.Workspace, a.CandidateCommit); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the checkout: "+err.Error())
	}
	ctxDir, err := c.writeReviewContext(ctx, w, t, a)
	if err != nil {
		return false, err
	}
	scratch := filepath.Join(a.ArtifactsDir, "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return false, fmt.Errorf("creating %s: %w", scratch, err)
	}
	d := kindPromptData{WorkflowID: w.ID, AttemptID: a.ID, Kind: k, Workspace: a.Workspace, Base: a.BaseCommit,
		Head: a.CandidateCommit, Project: w.RepoPath, What: "the change", ContextDir: ctxDir, ScratchDir: scratch, ReportPath: filepath.Join(a.ArtifactsDir, ReportFile),
		ResultPath: c.ResultPath(w), Focus: k.slotOf(a).Focus}
	if a.BaseCommit == "" {
		d.What = "the subject"
	}
	switch {
	case a.Role == RolePeer:
	case a.Role == RoleLead && a.Phase == PhaseRiskmap:
		d.RiskmapPath = filepath.Join(a.ArtifactsDir, "riskmap.md")
	case a.Role == RoleLead && a.Phase == PhaseArbitrate:
		d.RiskmapPath = riskmapPath(atts)
		if d.RegisterPath, err = c.buildRegister(w, k, atts, a); err != nil {
			return false, err
		}
	case a.Role == RoleProbe:
		if d.ProbesPath, err = c.writeProbes(atts, a); err != nil {
			return false, err
		}
	case a.Role == RoleLead && a.Phase == PhaseReport:
		arb := lastFinished(atts, RoleLead, PhaseArbitrate)
		probe := lastFinished(atts, RoleProbe, PhaseProbe)
		if arb == nil || probe == nil {
			return false, errors.New("the final step needs a finished arbitration and probe")
		}
		d.ArbitrationPath = filepath.Join(arb.ArtifactsDir, ReportFile)
		d.ProbeReportPath = filepath.Join(probe.ArtifactsDir, ReportFile)
		if rep, err := ReadProbeReport(d.ProbeReportPath, probe); err != nil || rep.Status == "blocked" {
			// closeSubStep ended the checks without answers.
			d.ProbesUnanswered = probe.Reason
		}
	default:
		return false, fmt.Errorf("no step for %s in phase %s", a.Role, a.Phase)
	}
	prompt, err := renderKindPrompt(a, d)
	if err != nil {
		return false, err
	}
	path, err := writePrompt(a, prompt)
	if err != nil {
		return false, err
	}
	if a.Role == RoleLead && lead != "" {
		return c.sendLead(ctx, w, a, lead, path)
	}
	spec := LaunchSpec{Path: a.Workspace, Tool: a.Assignment.Tool, Account: a.Assignment.Account, Model: a.Assignment.Model,
		Effort: a.Assignment.Effort, MessageFile: path, Parent: lead}
	if a.Role == RoleLead {
		// The lead is the workflow's top-level session, in the group the
		// workflow was created from.
		spec.Parent, spec.Group = "", leadGroup(w, t)
	}
	return c.dispatch(ctx, w, a, spec)
}

// sendLead delivers a later lead step to the lead's session. The attempt is
// recorded as dispatched before the send, so a crash can lose a step (it
// then waits for the user) but never sends it twice.
func (c *Controller) sendLead(ctx context.Context, w *Workflow, a *Attempt, lead, prompt string) (bool, error) {
	info, err := c.Sessions.Info(ctx, lead)
	if err != nil {
		return false, err
	}
	switch {
	case !info.Exists:
		return true, c.blockAttempt(w, a, ExecBlocked, errLeadDeleted.Error())
	case sessionEnded(info):
		return true, c.blockAttempt(w, a, ExecBlocked, "the lead's session has ended; start it again in agent-deck (it keeps its conversation), then retry")
	case blockingSubstate(info.Substate):
		return true, c.blockAttempt(w, a, ExecBlocked, fmt.Sprintf("the lead's %s session reports %s; wait until it clears, then retry",
			a.Assignment.Tool, info.Substate))
	case sessionErrored(info):
		return true, c.blockAttempt(w, a, ExecBlocked, "the lead's session shows an error; deal with it in the session, then retry")
	case info.Substate == "interactive-menu":
		return true, c.blockAttempt(w, a, ExecBlocked, "the lead asks for an action in its session; answer it there, then retry")
	case !sessionTurnOver(info):
		return false, c.noteWaiting(a, "waiting for the lead to finish its turn")
	}
	err = c.Store.Update(func(tx *Tx) error {
		a.SessionID, a.DispatchState, a.DispatchAt = lead, DispatchUnknown, c.now()
		a.ExecState, a.StartedAt, a.Reason = ExecRunning, c.now(), ""
		return tx.UpdateAttempt(a)
	})
	if err != nil {
		return false, err
	}
	if err := c.Sessions.Send(ctx, lead, prompt); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "sending the step to the lead failed, it may not have arrived: "+err.Error())
	}
	return true, c.Store.Update(func(tx *Tx) error {
		a.DispatchState = DispatchLaunched
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "dispatched", map[string]any{"session_id": lead, "title": a.SessionTitle, "via": "send",
			"tool": a.Assignment.Tool, "model": a.Assignment.Model, "effort": a.Assignment.Effort})
	})
}

// writeReviewContext writes the shared package every agent of the workflow
// starts from: the requirements and, for a change, the diff. Nothing an
// agent wrote.
func (c *Controller) writeReviewContext(ctx context.Context, w *Workflow, t *Task, a *Attempt) (string, error) {
	dir := c.reviewContextDir(w)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("creating %s: %w", dir, err)
	}
	spec, err := t.Spec()
	if err != nil {
		return "", err
	}
	var what string
	if a.BaseCommit != "" {
		what = fmt.Sprintf("Repository: %s\nChange: %s (%s) since its base %s, merge base %s\n",
			w.RepoPath, w.TargetRef, a.CandidateCommit, orNone(spec.Against), a.BaseCommit)
	} else {
		what = fmt.Sprintf("Project: %s\nSubject: %s\n", w.RepoPath, ReviewSubject(w.TargetRef))
		what += fmt.Sprintf("\nYour checkout holds commit %s of the project. Uncommitted work and ignored files, such as logs and build output, are only in the project directory.\n",
			a.CandidateCommit)
	}
	task := fmt.Sprintf("# What to review\n\n%s\n## Goal\n\n%s\n\n## Done when\n\n%s\n", what, w.Goal, orNone(w.DoneWhen))
	if err := atomicfile.WriteFileDurable(filepath.Join(dir, "task.md"), []byte(task), 0o644); err != nil {
		return "", fmt.Errorf("writing review requirements: %w", err)
	}
	if a.BaseCommit == "" {
		return dir, nil
	}
	patch, err := DiffPatch(ctx, w.RepoPath, a.BaseCommit, a.CandidateCommit)
	if err != nil {
		return "", err
	}
	if err := atomicfile.WriteFileDurable(filepath.Join(dir, "diff.patch"), []byte(patch), 0o644); err != nil {
		return "", fmt.Errorf("writing review diff: %w", err)
	}
	return dir, nil
}

func lastFinished(atts []*Attempt, role Role, phase Phase) *Attempt {
	for i := len(atts) - 1; i >= 0; i-- {
		if a := atts[i]; a.Role == role && a.Phase == phase && a.ExecState == ExecFinished {
			return a
		}
	}
	return nil
}

func riskmapPath(atts []*Attempt) string {
	if a := lastFinished(atts, RoleLead, PhaseRiskmap); a != nil {
		return filepath.Join(a.ArtifactsDir, "riskmap.md")
	}
	return ""
}

// peerResults returns the finished review of every peer slot, in slot
// order. A slot retried several times counts with its newest finished run.
func peerResults(k Kind, atts []*Attempt) []*Attempt {
	var out []*Attempt
	for _, p := range k.Peers {
		for i := len(atts) - 1; i >= 0; i-- {
			a := atts[i]
			if a.Role == RolePeer && a.ExecState == ExecFinished && p.runs(a) {
				out = append(out, a)
				break
			}
		}
	}
	return out
}

// buildRegister merges the peers' findings into one register under neutral
// ids, in an order that says nothing about who found what. Who found what
// is recorded in the workflow's history, outside the lead's context.
func (c *Controller) buildRegister(w *Workflow, k Kind, atts []*Attempt, a *Attempt) (string, error) {
	type source struct {
		Reviewer string `json:"reviewer"`
		Attempt  string `json:"attempt"`
		Label    string `json:"label"`
		Model    string `json:"model"`
	}
	peers := peerResults(k, atts)
	sort.Slice(peers, func(i, j int) bool { return neutralKey(peers[i].ID) < neutralKey(peers[j].ID) })
	reg := Register{SchemaVersion: 1, Findings: []RegisterFinding{}}
	type item struct {
		f   PeerFinding
		src source
	}
	var items []item
	sources := map[string]source{}
	for i, p := range peers {
		src := source{Reviewer: fmt.Sprintf("R%d", i+1), Attempt: p.ID, Label: k.slotOf(p).Label, Model: p.Assignment.Model}
		sources[src.Reviewer] = src
		rep, err := ReadPeerReport(filepath.Join(p.ArtifactsDir, ReportFile), p)
		if err != nil || rep.Status == "blocked" {
			// The step ended without a review (closeSubStep): the lead sees
			// why instead of findings.
			reg.Coverage = append(reg.Coverage, RegisterCoverage{Reviewer: src.Reviewer,
				Coverage: Coverage{NotChecked: "everything: this reviewer did not finish (" + p.Reason + ")"}})
			continue
		}
		reg.Coverage = append(reg.Coverage, RegisterCoverage{Reviewer: src.Reviewer, Complete: rep.Status == "done",
			Coverage: rep.Coverage})
		for _, f := range rep.Findings {
			items = append(items, item{f: f, src: src})
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].f.Location != items[j].f.Location {
			return items[i].f.Location < items[j].f.Location
		}
		return items[i].f.Claim < items[j].f.Claim
	})
	mapping := map[string]source{}
	for i, it := range items {
		id := fmt.Sprintf("F%d", i+1)
		reg.Findings = append(reg.Findings, RegisterFinding{ID: id, PeerFinding: it.f})
		mapping[id] = it.src
	}
	for r, s := range sources {
		mapping[r] = s
	}
	// Who found what goes into the workflow's history in the database,
	// nowhere near the files the lead reads or writes.
	if err := c.Store.Update(func(tx *Tx) error { return tx.AddEvent(w.ID, a.ID, "register", mapping) }); err != nil {
		return "", err
	}
	if err := os.MkdirAll(a.ArtifactsDir, 0o755); err != nil {
		return "", fmt.Errorf("creating artifacts dir: %w", err)
	}
	path := filepath.Join(a.ArtifactsDir, "register.json")
	if err := writeJSONFile(path, reg); err != nil {
		return "", err
	}
	return path, nil
}

// neutralKey orders reviewers by a hash of the attempt id: stable, and
// unrelated to the slot order that would tell which model is R1.
func neutralKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// writeProbes gives the probe the questions of the newest arbitration.
func (c *Controller) writeProbes(atts []*Attempt, a *Attempt) (string, error) {
	arb := lastFinished(atts, RoleLead, PhaseArbitrate)
	if arb == nil {
		return "", errors.New("a probe needs a finished arbitration")
	}
	rep, err := ReadArbitrationReport(filepath.Join(arb.ArtifactsDir, ReportFile), arb)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(a.ArtifactsDir, 0o755); err != nil {
		return "", fmt.Errorf("creating artifacts dir: %w", err)
	}
	path := filepath.Join(a.ArtifactsDir, "probes.json")
	return path, writeJSONFile(path, struct {
		Probes []Probe `json:"probes"`
	}{rep.Probes})
}

func (c *Controller) observeKind(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	if settling, err := c.reportSettling(ctx, a); err != nil || settling {
		return false, err
	}
	path := filepath.Join(a.ArtifactsDir, ReportFile)
	var status, summary string
	var err error
	verdict := AccAccepted
	switch {
	case a.Role == RolePeer:
		var r PeerReport
		r, err = ReadPeerReport(path, a)
		status, summary = r.Status, r.Summary
		if status == "incomplete" {
			verdict = AccInconclusive
		}
	case a.Role == RoleProbe:
		var r ProbeReport
		r, err = ReadProbeReport(path, a)
		status, summary = r.Status, r.Summary
	case a.Role == RoleLead && a.Phase == PhaseArbitrate:
		var r ArbitrationReport
		r, err = ReadArbitrationReport(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" {
			if why := c.checkArbitration(w, k, atts, a, r); why != "" {
				return c.setWaiting(w, a, why)
			}
		}
	default: // the lead's risk map and final report
		var r StepReport
		r, err = ReadStepReport(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" {
			if why := c.checkStepFiles(w, a); why != "" {
				return c.setWaiting(w, a, why)
			}
		}
	}
	if a.Role != RoleLead {
		// Only the lead asks the user: whatever stops a step under it ends
		// the step, and the lead reads why in its materials.
		switch {
		case errors.Is(err, ErrNoReport):
			return c.watchSubAgent(ctx, w, a, func(reason string) error { return c.closeSubStep(ctx, k, w, t, atts, a, reason) })
		case err != nil:
			return true, c.closeSubStep(ctx, k, w, t, atts, a, "its report is not valid: "+err.Error())
		case status == "blocked":
			return true, c.closeSubStep(ctx, k, w, t, atts, a, "it could not go on: "+summary)
		}
	}
	switch {
	case errors.Is(err, ErrNoReport):
		return c.watchAgent(ctx, w, a)
	case err != nil:
		return c.setWaiting(w, a, "the report is not valid: "+err.Error())
	case status == "blocked":
		// Only the lead gets here: it asks the user.
		return true, c.blockAttempt(w, a, ExecBlocked, "the lead asks: "+summary+"; answer in its session, then retry")
	}
	return true, c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFinished, verdict, c.now(), ""
		if verdict == AccInconclusive {
			a.Reason = "the review is incomplete: " + summary
		}
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "finished", map[string]any{"role": a.Role, "phase": a.Phase, "status": status, "summary": summary})
	})
}

// checkStepFiles checks what a lead step must leave besides its report.
func (c *Controller) checkStepFiles(w *Workflow, a *Attempt) string {
	need := filepath.Join(a.ArtifactsDir, "riskmap.md")
	if a.Phase == PhaseReport {
		need = c.ResultPath(w)
	}
	if fi, err := os.Stat(need); err != nil || fi.Size() == 0 {
		return "the report is written but " + need + " is missing or empty"
	}
	return ""
}

// checkArbitration checks that every finding of the register has a ruling
// and that the result exists when no probe is asked for.
func (c *Controller) checkArbitration(w *Workflow, k Kind, atts []*Attempt, a *Attempt, r ArbitrationReport) string {
	var reg Register
	if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "register.json"), &reg); err != nil {
		return "the register of this step cannot be read: " + err.Error()
	}
	ruled := map[string]bool{}
	for _, f := range r.Findings {
		ruled[f.ID] = true
	}
	var missing []string
	for _, f := range reg.Findings {
		if !ruled[f.ID] {
			missing = append(missing, f.ID)
		}
	}
	if len(missing) > 0 {
		return "the arbitration has no ruling on " + strings.Join(missing, ", ")
	}
	if len(r.Probes) > 0 && k.Probe.Assignment.Tool == "" {
		return "the arbitration asks for checks this workflow cannot run"
	}
	if len(r.Probes) == 0 {
		if fi, err := os.Stat(c.ResultPath(w)); err != nil || fi.Size() == 0 {
			return "the arbitration asks for no checks but " + c.ResultPath(w) + " is missing or empty"
		}
	}
	return ""
}

// advanceReview moves a review workflow to its next phase once nothing of
// the current one is left running.
func (c *Controller) advanceReview(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt) (bool, error) {
	for _, a := range atts {
		if !a.ExecState.Terminal() {
			return false, nil
		}
	}
	next := func(role Role, phase Phase, s Slot) (bool, error) {
		head := w.BaseCommit
		if len(atts) > 0 {
			head = atts[0].CandidateCommit
		}
		a := c.newKindAttempt(w, t, k, len(atts)+1, role, phase, s, head)
		if role == RoleLead {
			a.Workspace = atts[0].Workspace
		}
		wfPhase := phase
		return true, c.Store.Update(func(tx *Tx) error {
			w.Phase, t.Phase = wfPhase, wfPhase
			if err := tx.UpdateWorkflow(w); err != nil {
				return err
			}
			if err := tx.UpdateTask(t); err != nil {
				return err
			}
			if err := tx.InsertAttempt(a); err != nil {
				return err
			}
			return tx.AddEvent(w.ID, a.ID, "phase", map[string]any{"phase": phase})
		})
	}
	switch w.Phase {
	case PhaseReview:
		if lastFinished(atts, RoleLead, PhaseRiskmap) == nil || len(peerResults(k, atts)) != len(k.Peers) {
			return false, nil
		}
		return next(RoleLead, PhaseArbitrate, k.Lead)
	case PhaseArbitrate:
		arb := lastFinished(atts, RoleLead, PhaseArbitrate)
		if arb == nil {
			return false, nil
		}
		rep, err := ReadArbitrationReport(filepath.Join(arb.ArtifactsDir, ReportFile), arb)
		if err != nil {
			return false, err
		}
		if len(rep.Probes) > 0 {
			return next(RoleProbe, PhaseProbe, k.Probe)
		}
		return c.reviewReady(w, t, arb)
	case PhaseProbe:
		if lastFinished(atts, RoleProbe, PhaseProbe) == nil {
			return false, nil
		}
		return next(RoleLead, PhaseReport, k.Lead)
	case PhaseReport:
		final := lastFinished(atts, RoleLead, PhaseReport)
		if final == nil {
			return false, nil
		}
		return c.reviewReady(w, t, final)
	}
	return false, nil
}

// watchSubAgent follows a step under the lead that has no report yet. It
// never waits for the user: a session that ended, or that has stayed
// stopped, at a prompt or in an error for the turn grace, ends the step
// through end. The grace runs from the first pass that saw it stopped, so a
// pause between two turns of a long step does not end it. Only a usage
// limit or a failed account still stops the workflow, since nobody but the
// user can clear it.
func (c *Controller) watchSubAgent(ctx context.Context, w *Workflow, a *Attempt, end func(reason string) error) (bool, error) {
	info, err := c.Sessions.Info(ctx, a.SessionID)
	if err != nil {
		return false, err
	}
	if blockingSubstate(info.Substate) {
		c.stopSeen.Delete(a.ID)
		return c.watchAgent(ctx, w, a)
	}
	var reason string
	switch {
	case sessionEnded(info):
		reason = "its session ended without a report"
	case sessionErrored(info):
		reason = "its session shows an error and it wrote no report"
	case info.Substate == "interactive-menu":
		reason = "it stopped at a prompt in its session and wrote no report"
	case sessionTurnOver(info):
		reason = "it stopped without writing its report"
	}
	if reason == "" {
		c.stopSeen.Delete(a.ID)
		if a.ExecState != ExecWaitingInput {
			return false, nil
		}
		// A step that waited for the user under an older build goes on.
		return true, c.Store.Update(func(tx *Tx) error {
			a.ExecState, a.Reason = ExecRunning, ""
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			w.State, w.Reason = StateActive, ""
			return tx.UpdateWorkflow(w)
		})
	}
	if !sessionEnded(info) {
		first, _ := c.stopSeen.LoadOrStore(a.ID, c.now())
		if c.now().Sub(first.(time.Time)) <= c.turnGrace() {
			return false, nil
		}
	}
	if _, err := os.Stat(filepath.Join(a.ArtifactsDir, ReportFile)); err == nil {
		return false, nil // written since this pass read it: the next pass takes it
	}
	c.stopSeen.Delete(a.ID)
	return true, end(reason)
}

// closeSubStep ends a step under the lead that gave no usable report, and
// stops its session so that it does not sit in the tree waiting for the
// user. The first time, the step runs once more in a new session. The
// second time, it ends without a verdict and the lead reads why; but when
// no reviewer gave a usable review, it stops the workflow instead: a review
// without any independent review is not one.
func (c *Controller) closeSubStep(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt, reason string) error {
	if a.SessionID != "" {
		if err := c.Sessions.Stop(ctx, a.SessionID); err != nil {
			wfLog.Warn("workflow_substep_stop_failed", slog.String("attempt", a.ID), slog.String("error", err.Error()))
		}
	}
	if !ranTwice(k, atts, a) {
		next := c.newKindAttempt(w, t, k, len(atts)+1, a.Role, a.Phase, k.slotOf(a), a.CandidateCommit)
		next.PrevAttemptID = a.ID
		return c.Store.Update(func(tx *Tx) error {
			a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), "runs once more: "+reason
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			if err := tx.InsertAttempt(next); err != nil {
				return err
			}
			return tx.AddEvent(w.ID, next.ID, "rerun", map[string]any{"of": a.ID, "reason": reason})
		})
	}
	if a.Role == RolePeer && noUsableReview(k, atts, a) {
		return c.blockAttempt(w, a, ExecBlocked, "no reviewer gave a usable review (this one: "+reason+"); retry runs it again, or cancel")
	}
	return c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFinished, AccInconclusive, c.now(), reason
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if w.State == StateWaitingInput || w.State == StateBlocked {
			w.State, w.Reason = StateActive, ""
			if err := tx.UpdateWorkflow(w); err != nil {
				return err
			}
		}
		return tx.AddEvent(w.ID, a.ID, "closed_without_report", reason)
	})
}

// ranTwice says whether a's step already ran once more after a failure.
func ranTwice(k Kind, atts []*Attempt, a *Attempt) bool {
	for _, p := range atts {
		if p.ID != a.ID && p.Role == a.Role && p.Phase == a.Phase && p.Assignment == a.Assignment &&
			p.CandidateCommit == a.CandidateCommit && p.ExecState == ExecFailed && p.Verdict == AccInconclusive {
			return true
		}
	}
	return false
}

// noUsableReview says whether, with a giving none, no reviewer has given or
// can still give a usable review.
func noUsableReview(k Kind, atts []*Attempt, a *Attempt) bool {
	for _, slot := range k.Peers {
		var last *Attempt
		for _, p := range atts {
			if p.Role == RolePeer && slot.runs(p) {
				last = p
			}
		}
		if last == nil || last.ID == a.ID {
			continue
		}
		if !last.ExecState.Terminal() {
			return false
		}
		if last.ExecState == ExecFinished {
			if rep, err := ReadPeerReport(filepath.Join(last.ArtifactsDir, ReportFile), last); err == nil && rep.Status != "blocked" {
				return false
			}
		}
	}
	return true
}

// reviewReady ends a review workflow with its written result. Its driver
// then closes the lead's session with the others; starting it again keeps
// its conversation, so the user can still ask it about the result.
func (c *Controller) reviewReady(w *Workflow, t *Task, last *Attempt) (bool, error) {
	return true, c.Store.Update(func(tx *Tx) error {
		t.ExecState, t.Phase, t.Acceptance, t.Reason = ExecFinished, PhaseDone, AccAccepted, ""
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		w.State, w.Phase, w.Reason = StateReady, PhaseDone, "result: "+c.ResultPath(w)
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, last.ID, "ready", map[string]any{"result": c.ResultPath(w)})
	})
}

// retryKind reruns the step of a built-in workflow that is blocked or
// waits for the user: the first such step, as several can wait at once.
// A reviewer or probe gets a fresh session and checkout; a lead step is sent
// to the lead's session again, which must still be there.
func (c *Controller) retryKind(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, o RetryOptions) (*Attempt, error) {
	if o.Assignment != nil {
		return nil, errors.New("a built-in workflow has fixed agents; its steps cannot be reassigned")
	}
	k, ok := LookupKind(t.Kind)
	if !ok {
		return nil, fmt.Errorf("unknown workflow kind %q", t.Kind)
	}
	old := retryTarget(atts, o.Attempt)
	if old == nil {
		if o.Attempt != "" {
			return nil, fmt.Errorf("step %s of workflow %s is not blocked or waiting", o.Attempt, w.ID)
		}
		return nil, fmt.Errorf("workflow %s has no blocked or waiting step to retry", w.ID)
	}
	lead := leadSession(atts)
	if lead != "" {
		// Every step runs in the lead or under it.
		info, err := c.Sessions.Info(ctx, lead)
		if err != nil {
			return nil, err
		}
		if !info.Exists {
			return nil, errLeadDeleted
		}
		if old.Role == RoleLead && sessionEnded(info) {
			return nil, errors.New("the lead's session has ended; start it again in agent-deck (it keeps its conversation), then retry")
		}
	}
	if old.Role != RoleLead && old.SessionID != "" {
		if err := c.Sessions.Stop(ctx, old.SessionID); err != nil {
			return nil, fmt.Errorf("stopping %s: %w", old.SessionTitle, err)
		}
	}
	next := c.newKindAttempt(w, t, k, len(atts)+1, old.Role, old.Phase, k.slotOf(old), old.CandidateCommit)
	next.PrevAttemptID = old.ID
	if old.Role == RoleLead {
		next.Workspace, next.Branch = old.Workspace, old.Branch
	}
	err := c.Store.Update(func(tx *Tx) error {
		old.ExecState, old.FinishedAt = ExecFailed, c.now()
		if old.Reason == "" {
			old.Reason = "retried"
		}
		if err := tx.UpdateAttempt(old); err != nil {
			return err
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		// Another step may still need the user; the next step derives
		// the state again from all of them.
		w.State, w.Reason = StateActive, ""
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, next.ID, "retry", map[string]any{"of": old.ID})
	})
	if err != nil {
		return nil, err
	}
	return next, nil
}

// retryTarget is the step a retry reruns: the one asked for, else the first
// blocked step, else the first one waiting for input.
func retryTarget(atts []*Attempt, id string) *Attempt {
	stuck := func(a *Attempt) bool { return a.ExecState == ExecBlocked || a.ExecState == ExecWaitingInput }
	if id != "" {
		if a := byID(atts, id); a != nil && stuck(a) {
			return a
		}
		return nil
	}
	for _, state := range []ExecState{ExecBlocked, ExecWaitingInput} {
		for _, a := range atts {
			if a.ExecState == state {
				return a
			}
		}
	}
	return nil
}
