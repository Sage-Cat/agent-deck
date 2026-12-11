package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The refactoring kind ("Refactoring") restructures or replaces a part of
// an existing system without breaking it:
//
//	lead: discovery ─▶ test plan ‖ design review ─▶ lead: freeze ─▶ plan validation
//	  ─▶ baseline (verifier, original code) ─▶ lead: implementation
//	  ─▶ cycle 1..N: reviews ‖ checks ─▶ [lead: rulings and fixes ─▶ closures ‖ checks]…
//	  ─▶ integration ─▶ final audit ‖ full suite ─▶ [device plan ─▶ device suite] ─▶ final gate
//
// The program, not an agent, moves it from gate to gate, counts the cycles
// and judges the evidence: a cycle passes only when every reviewer of it
// gave a usable review, every finding has a ruling, every blocking finding
// was closed by an independent check on the newest snapshot and the cycle's
// checks passed against the baseline. At least three cycles run even when
// nobody finds anything. The lead is the one writer: one persistent session
// on the workflow's branch; every other agent is a fresh session in its own
// checkout. The record of the gates is one row of wf_refactorings.

// refactorRef is what a step of a refactoring workflow works on, from its
// dispatch key: "discover", "plan", "design", "freeze-<n>", "plan-v<n>",
// "baseline-v<n>", "implement", "c<n>" (a cycle's review), "c<n>r<r>" (a
// round of a cycle), "i<n>" (an integration and what follows it).
func refactorRef(a *Attempt) string { return researchRef(a) }

// refactorSlot is the slot a refactoring attempt runs, by its role and the
// role label it carries: three roles run the same model.
func (k Kind) refactorSlot(a *Attempt) Slot {
	label := researchLabel(a)
	switch {
	case a.Role == RoleLead:
		return k.Lead
	case a.Role == RoleTester:
		return k.Tester
	case label == k.Auditor.Label:
		return k.Auditor
	case label == k.Hardware.Label:
		return k.Hardware
	}
	for _, p := range k.Peers {
		if p.Label == label {
			return p
		}
	}
	return Slot{Label: label, Assignment: a.Assignment}
}

// peer is the peer slot with this label.
func (k Kind) peer(label string) Slot {
	for _, p := range k.Peers {
		if p.Label == label {
			return p
		}
	}
	return Slot{}
}

// refactorPhaseTag names a step's phase in its session title.
func refactorPhaseTag(p Phase) string {
	switch p {
	case PhasePlanReview:
		return "plan"
	case PhaseValidatePlan:
		return "validate"
	case PhaseCycle:
		return "cycle"
	case PhaseClosure:
		return "closure"
	case PhaseFinalAudit:
		return "audit"
	case PhaseDevicePlan:
		return "device"
	}
	return string(p)
}

// newRefactorAttempt builds a queued step: its slot's assignment, its own
// checkout (the lead keeps one for all its steps, on the workflow's
// branch), a title naming its role and a dispatch key carrying its role
// label and ref, its stable identity whatever model it runs.
func (c *Controller) newRefactorAttempt(w *Workflow, t *Task, k Kind, seq int, role Role, phase Phase, s Slot, ref, head string) *Attempt {
	a := c.newKindAttempt(w, t, k, seq, role, phase, s, head)
	if spec, err := t.Spec(); err == nil && spec.Accounts[s.Label] != "" {
		a.Assignment.Account = spec.Accounts[s.Label] // fixed at creation
	}
	label := s.Label
	switch role {
	case RoleLead:
		a.Workspace, a.Branch = filepath.Join(c.Root, w.ID, "ws", "lead"), "wf/"+w.ID
		a.SessionTitle = leadTitle(w, k)
	case RoleVerify:
		a.Assignment, label = Assignment{}, "verifier"
		a.Workspace = c.attemptWorkspace(w, a)
		a.SessionTitle = fmt.Sprintf("%s-verify-%s", a.ID, strings.ReplaceAll(ref, "/", "-"))
	case RoleIntegrate:
		a.Assignment, label = Assignment{}, "integrator"
		a.SessionTitle = ""
	default:
		a.Workspace = c.attemptWorkspace(w, a)
		a.SessionTitle = fmt.Sprintf("%s-%s-%s", a.ID, refactorPhaseTag(phase), s.Label)
	}
	a.DispatchKey = a.ID + "/" + string(role) + "/" + label + "/" + ref
	return a
}

// --- creation ---------------------------------------------------------------

// refactorRoles are the agent slots of a refactoring workflow, one per
// label (the test engineer is a peer and the plan's author), in the order
// they are listed.
func refactorRoles(k Kind) []Slot {
	var out []Slot
	seen := map[string]bool{}
	for _, s := range append(append([]Slot{k.Lead}, k.Peers...), k.Tester, k.Auditor, k.Hardware) {
		if !seen[s.Label] {
			seen[s.Label] = true
			out = append(out, s)
		}
	}
	return out
}

// createRefactoring checks a refactoring workflow's inputs and stores it
// with its first step, the lead's discovery. The goal and the success
// criteria are the only inputs it needs; the checks the user gives
// (--check, --profile) are mandatory checks the plan cannot drop.
func (c *Controller) createRefactoring(ctx context.Context, o CreateOptions, k Kind) (*Workflow, error) {
	switch {
	case strings.TrimSpace(o.Goal) == "":
		return nil, fmt.Errorf("a refactoring workflow needs a goal: the architectural change and what it should achieve")
	case strings.TrimSpace(o.DoneWhen) == "":
		return nil, fmt.Errorf("a refactoring workflow needs its success criteria (done when): the requirements and the tests that must show them")
	case o.Roles.Code.Tool != "" || o.Roles.Review.Tool != "" || o.Roles.Think != nil || o.Preset != "":
		return nil, fmt.Errorf("workflow %s has fixed agents; for chosen roles use kind feature, bugfix, refactor or docs", k.ID)
	case o.Research != nil:
		return nil, fmt.Errorf("research options are for kind %s, not %s", KindResearch, k.ID)
	case strings.TrimSpace(o.Rules) != "" || len(o.Materials) > 0:
		return nil, fmt.Errorf("rules and materials are for kind %s, not %s", KindWriting, k.ID)
	}
	if err := o.Profile.Validate(); err != nil {
		return nil, err
	}
	repo, err := TopLevel(ctx, o.Repo)
	if err != nil {
		return nil, fmt.Errorf("%s is not inside a git repository: %w", o.Repo, err)
	}
	if o.TargetRef == "" {
		if o.TargetRef, err = gitCmd(ctx, repo, "symbolic-ref", "--short", "HEAD"); err != nil {
			return nil, fmt.Errorf("no target branch given and the checkout is not on a branch: %w", err)
		}
	}
	base, err := RevParse(ctx, repo, o.TargetRef)
	if err != nil {
		return nil, fmt.Errorf("target %s does not resolve to a commit: %w", o.TargetRef, err)
	}
	identity, err := RepoIdentity(ctx, repo)
	if err != nil {
		return nil, err
	}
	profileJSON, profileDigest, err := o.Profile.JSON()
	if err != nil {
		return nil, err
	}
	group := strings.TrimSpace(o.Group)
	if group == "" {
		group = session.GroupPathForProject(repo)
	}
	accounts, err := kindAccounts(o, k, group, refactorRoles(k))
	if err != nil {
		return nil, err
	}
	spec, err := json.Marshal(TaskSpec{Goal: o.Goal, DoneWhen: o.DoneWhen, Kind: k.ID, Head: base, Group: strings.TrimSpace(o.Group),
		SourceDir: sourceDirectory(o.Repo, repo), Accounts: accounts, ClaudeConfigDir: session.NewSessionClaudeConfigDir(group)})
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
		State: StateActive, Phase: PhaseDiscover, FixLimit: defaultRefactorLimits.RepairsPerCycle,
	}
	task := &Task{
		ID: id + "-t1", WorkflowID: id, Title: o.Title, Kind: k.ID, SpecJSON: string(spec), SpecDigest: BytesSHA256(spec),
		SpecVersion: 1, ExecState: ExecRunning, Phase: PhaseDiscover, Acceptance: AccPending,
	}
	st := &RefactorState{SchemaVersion: refactorSchemaVersion, WorkflowID: id, Limits: defaultRefactorLimits,
		UserChecks: userChecks(o.Profile), Device: DeviceGate{State: "pending"}}
	// The user's uncommitted work stays where it is: the workflow works
	// from the commit, in its own worktree, and says so.
	if dirt, err := Dirt(ctx, repo); err == nil && len(dirt) > 0 {
		st.Notes = map[string]string{"checkout": fmt.Sprintf("the checkout had %d uncommitted or untracked path(s); the workflow works from commit %s and neither includes nor touches them",
			len(dirt), short(base))}
	}
	lead := c.newRefactorAttempt(w, task, k, 1, RoleLead, PhaseDiscover, k.Lead, "discover", base)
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
		if err := tx.InsertRefactorState(st); err != nil {
			return err
		}
		if err := tx.InsertAttempt(lead); err != nil {
			return err
		}
		return tx.AddEvent(id, "", "created", map[string]any{"repo": repo, "kind": k.ID, "target": o.TargetRef, "base": base,
			"agents": k.Agents(), "user_checks": len(st.UserChecks), "limits": st.Limits, "prompt_version": refactorPromptVersion,
			"notes": st.Notes})
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// --- the step loop ------------------------------------------------------------

// stepRefactoring makes at most one transition of a refactoring workflow.
// Several steps run at once; the workflow moves to its next gate only when
// none is left running: that is the barrier of every fan-out.
func (c *Controller) stepRefactoring(ctx context.Context, w *Workflow, t *Task, atts []*Attempt) (bool, error) {
	k, ok := LookupKind(t.Kind)
	if !ok {
		return false, fmt.Errorf("unknown workflow kind %q", t.Kind)
	}
	st, err := c.Store.View().RefactorState(w.ID)
	if err != nil {
		return false, err
	}
	if st.Hold != nil {
		return c.applyHold(w, st)
	}
	if changed, err := c.syncKindState(w, atts); changed || err != nil {
		return changed, err
	}
	for _, a := range atts {
		var progressed bool
		switch a.ExecState {
		case ExecFinished, ExecFailed, ExecCancelled, ExecBlocked:
			continue
		case ExecQueued:
			if w.Paused {
				continue
			}
			progressed, err = c.startRefactor(ctx, k, w, t, st, atts, a)
		default:
			progressed, err = c.observeRefactor(ctx, k, w, t, st, atts, a)
		}
		if err != nil || progressed {
			return progressed, err
		}
	}
	return c.advanceRefactor(ctx, k, w, t, st, atts)
}

// applyHold keeps a held workflow in the state its hold names.
func (c *Controller) applyHold(w *Workflow, st *RefactorState) (bool, error) {
	if w.State == st.Hold.State && w.Reason == st.Hold.Reason {
		return false, nil
	}
	return true, c.Store.Update(func(tx *Tx) error {
		w.State, w.Reason = st.Hold.State, st.Hold.Reason
		return tx.UpdateWorkflow(w)
	})
}

// liveLead is the lead's session when it still exists, "" when the lead
// was never launched or its session is gone: the next lead step launches
// it again, and it restores its context from the workflow's records.
func (c *Controller) liveLead(ctx context.Context, atts []*Attempt) string {
	for i := len(atts) - 1; i >= 0; i-- {
		a := atts[i]
		if a.Role != RoleLead || a.SessionID == "" {
			continue
		}
		info, err := c.Sessions.Info(ctx, a.SessionID)
		if err != nil || !info.Exists {
			return ""
		}
		return a.SessionID
	}
	return ""
}

// refactorPlacement puts a step under the lead, or in the workflow's group
// while the lead has no session.
func (c *Controller) refactorPlacement(ctx context.Context, w *Workflow, atts []*Attempt) (parent, group string) {
	if lead := c.liveLead(ctx, atts); lead != "" {
		return lead, ""
	}
	return "", c.group(w)
}

// startRefactor prepares a step's checkout, context and prompt and starts
// it. The lead works on the workflow's branch; every other agent gets a
// detached checkout of the snapshot it judges, read only by its rules.
func (c *Controller) startRefactor(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt, a *Attempt) (bool, error) {
	switch a.Role {
	case RoleVerify:
		return c.startRefactorVerify(ctx, w, t, st, atts, a)
	case RoleIntegrate:
		return c.refactorIntegrate(ctx, w, a)
	}
	if a.Assignment.Tool == "claude" && a.Assignment.Account == "" && (a.Role != RoleLead || c.liveLead(ctx, atts) == "") {
		// Created when a new Claude session got no account: a default or
		// a config dir set since would move this step onto another one.
		spec, err := t.Spec()
		if err != nil {
			return false, err
		}
		if why := claudeAccountMoved(leadGroup(w, t), spec.ClaudeConfigDir); why != "" {
			return true, c.blockAttempt(w, a, ExecBlocked, why+"; it does not change accounts: undo that change and retry, or cancel")
		}
	}
	var err error
	if a.Role == RoleLead {
		err = EnsureBranchWorktree(ctx, w.RepoPath, a.Workspace, a.Branch, w.BaseCommit)
	} else {
		err = EnsureDetachedWorktree(ctx, w.RepoPath, a.Workspace, a.CandidateCommit)
	}
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the checkout: "+err.Error())
	}
	d, err := c.refactorPromptData(ctx, k, w, t, st, atts, a)
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the step: "+err.Error()+"; fix it, then retry")
	}
	if a.SnapshotID != d.SnapshotID {
		a.SnapshotID = d.SnapshotID
		if err := c.Store.Update(func(tx *Tx) error { return tx.UpdateAttempt(a) }); err != nil {
			return false, err
		}
	}
	prompt, err := renderRefactorPrompt(a, d)
	if err != nil {
		return false, err
	}
	path, err := writePrompt(a, prompt)
	if err != nil {
		return false, err
	}
	ls := LaunchSpec{Path: a.Workspace, Tool: a.Assignment.Tool, Account: a.Assignment.Account, Model: a.Assignment.Model,
		Effort: a.Assignment.Effort, MessageFile: path}
	if a.Role == RoleLead {
		if lead := c.liveLead(ctx, atts); lead != "" {
			return c.sendLead(ctx, w, a, lead, path)
		}
		ls.Group = leadGroup(w, t)
		return c.dispatch(ctx, w, a, ls)
	}
	ls.Parent, ls.Group = c.refactorPlacement(ctx, w, atts)
	return c.dispatch(ctx, w, a, ls)
}

// --- observing a step -----------------------------------------------------------

// observeRefactor reads a running step's report once its agent's turn is
// over. A lead step whose output the program cannot use goes back to the
// lead once; any other step runs once more in a fresh session, then blocks
// the workflow: every review of a cycle is required, and an incomplete one
// is never a clean one.
func (c *Controller) observeRefactor(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt, a *Attempt) (bool, error) {
	switch a.Role {
	case RoleVerify:
		if a.ExecState == ExecWaitingInput {
			return false, nil // the user makes the resources usable, then retries
		}
		return c.observeRefactorVerify(ctx, w, t, st, a)
	case RoleIntegrate:
		return false, nil
	}
	if settling, err := c.reportSettling(ctx, a); err != nil || settling {
		return false, err
	}
	path := filepath.Join(a.ArtifactsDir, ReportFile)
	var status, summary, why, commit string
	var err error
	verdict := AccAccepted
	switch a.Role {
	case RoleLead:
		var r RefactorLeadReport
		r, err = ReadRefactorLeadReport(path, a)
		status, summary, commit = r.Status, r.Summary, r.Commit
		if err == nil && status == "done" {
			why = c.checkLeadStep(ctx, w, st, atts, a, r)
		}
	case RoleTester:
		var r RefactorTestPlanReport
		r, err = ReadRefactorTestPlanReport(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" {
			var plan TestPlan
			if perr := readJSON(filepath.Join(a.ArtifactsDir, TestPlanFile), &plan); perr != nil {
				why = "its " + TestPlanFile + " cannot be used: " + perr.Error()
			}
		}
	case RoleCloser:
		var r RefactorClosureReport
		r, err = ReadRefactorClosure(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" {
			why = closureCoverage(st, a, r)
		}
	case RoleAuditor:
		var r RefactorAuditReport
		r, err = ReadRefactorAudit(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" && !auditPassed(r) {
			verdict = AccNeedsChanges
		}
	case RoleHardware:
		var r RefactorDevicePlanReport
		r, err = ReadRefactorDevicePlanReport(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" {
			if fi, ferr := os.Stat(filepath.Join(a.ArtifactsDir, DevicePlanFile)); ferr != nil || fi.Size() == 0 {
				why = "the report is written but " + DevicePlanFile + " is missing or empty"
			} else if !r.Ready {
				verdict = AccNeedsChanges
			}
		}
	default:
		var r RefactorReviewReport
		r, err = ReadRefactorReview(path, a)
		status, summary = r.Status, r.Summary
	}
	if a.Role != RoleLead {
		end := func(reason string) error { return c.closeRefactorStep(ctx, k, w, t, atts, a, reason) }
		switch {
		case errors.Is(err, ErrNoReport):
			return c.watchSubAgent(ctx, w, a, end)
		case err != nil:
			return true, end("its report is not valid: " + err.Error())
		case status == "blocked":
			// The agent saw why it cannot go on; running it again would
			// meet the same wall.
			return true, c.blockAttempt(w, a, ExecBlocked, fmt.Sprintf("the %s step could not go on: %s; deal with it, then retry, or cancel",
				k.slotOf(a).Label, summary))
		case status == "incomplete":
			return true, end("it did not finish its work: " + summary)
		case why != "":
			return true, end(why)
		}
	} else {
		switch {
		case errors.Is(err, ErrNoReport):
			return c.watchAgent(ctx, w, a)
		case err != nil:
			return c.refactorSendBack(ctx, k, w, t, atts, a, "the report is not valid: "+err.Error())
		case status == "blocked":
			return true, c.blockAttempt(w, a, ExecBlocked, "the lead asks: "+summary+"; answer in its session, then retry")
		case why != "":
			return c.refactorSendBack(ctx, k, w, t, atts, a, why)
		}
	}
	return true, c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFinished, verdict, c.now(), ""
		if commit != "" {
			a.CandidateCommit = commit
		}
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "finished", map[string]any{"role": a.Role, "phase": a.Phase, "label": researchLabel(a),
			"ref": refactorRef(a), "status": status, "summary": summary, "commit": commit, "verdict": verdict})
	})
}

// auditPassed: the auditor passes the candidate only when it says pass,
// answers every question yes and raises no blocking finding.
func auditPassed(r RefactorAuditReport) bool {
	if r.Verdict != "pass" || !r.Checks.TestsIntact || !r.Checks.CallersPreserved || !r.Checks.CyclesComplete || !r.Checks.ContractCovered {
		return false
	}
	for _, f := range r.Findings {
		if f.Severity == SeverityBlocking {
			return false
		}
	}
	for _, cc := range r.Criteria {
		if cc.Verdict != "verified" {
			return false
		}
	}
	return true
}

// closureCoverage says what a closure report leaves out of the findings
// it was given to check.
func closureCoverage(st *RefactorState, a *Attempt, r RefactorClosureReport) string {
	var asked []string
	if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "context", "closures.json"), &struct {
		IDs *[]string `json:"ids"`
	}{&asked}); err != nil {
		return "its list of findings cannot be read: " + err.Error()
	}
	got := map[string]bool{}
	for _, v := range r.Verdicts {
		got[v.Finding] = true
	}
	var missing []string
	for _, id := range asked {
		if !got[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return "it gave no verdict on " + strings.Join(missing, ", ")
	}
	return ""
}

// refactorSendBack returns a lead step whose output cannot be used to the
// lead, once, as a new step that says what is wrong. A step that was
// itself sent back waits for the user instead.
func (c *Controller) refactorSendBack(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt, why string) (bool, error) {
	if p := byID(atts, a.PrevAttemptID); p != nil && strings.HasPrefix(p.Reason, sentBack) {
		return c.setWaiting(w, a, leadStuck+why)
	}
	next := c.newRefactorAttempt(w, t, k, len(atts)+1, RoleLead, a.Phase, k.Lead, refactorRef(a), a.CandidateCommit)
	next.PrevAttemptID = a.ID
	return true, c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), sentBack+why
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, next.ID, "sent_back", map[string]any{"of": a.ID, "why": why})
	})
}

// refactorRanTwice reports whether a's step already ran once more: the same
// role and label on the same ref.
func refactorRanTwice(atts []*Attempt, a *Attempt) bool {
	for _, p := range atts {
		if p.ID != a.ID && p.Role == a.Role && researchLabel(p) == researchLabel(a) && refactorRef(p) == refactorRef(a) &&
			p.ExecState == ExecFailed && strings.HasPrefix(p.Reason, ranOnceMore) {
			return true
		}
	}
	return false
}

// closeRefactorStep ends a step under the lead that gave no usable report:
// it runs once more in a fresh session and checkout, then blocks. A step
// whose report is missing never counts as passed.
func (c *Controller) closeRefactorStep(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt, reason string) error {
	if a.SessionID != "" {
		if err := c.Sessions.Stop(ctx, a.SessionID); err != nil {
			wfLog.Warn("workflow_substep_stop_failed", "workflow", w.ID, "attempt", a.ID, "error", err.Error())
		}
	}
	if refactorRanTwice(atts, a) {
		return c.blockAttempt(w, a, ExecBlocked, fmt.Sprintf("the %s step gave no usable result twice (%s); retry runs it again, or cancel",
			k.slotOf(a).Label, reason))
	}
	next := c.newRefactorAttempt(w, t, k, len(atts)+1, a.Role, a.Phase, k.slotOf(a), refactorRef(a), a.CandidateCommit)
	next.PrevAttemptID, next.SnapshotID = a.ID, a.SnapshotID
	return c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), ranOnceMore+reason
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, next.ID, "rerun", map[string]any{"of": a.ID, "why": reason})
	})
}
