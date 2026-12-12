package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// The gates of a refactoring workflow. advanceRefactor runs once every
// step of the current gate has ended, reads their evidence, records it and
// queues the next steps in one transaction, so a crash between two passes
// never counts a cycle twice nor loses one.

// refactorFocus is what a cycle looks at first. Every reviewer still
// checks the goal and criteria, old against new behaviour, the affected
// consumers and significant regressions.
func refactorFocus(n int, cause string) string {
	f := ""
	switch n {
	case 1:
		f = "architecture and semantic correctness: the complete change from base to candidate, planned against actual architecture, dependency direction, removed or duplicated functionality, invariants, public interfaces and migration paths"
	case 2:
		f = "behaviour and integration regression: the whole affected system, not only the last fixes; baseline against candidate under the same fixtures; callers outside the refactored code; API, ABI, data and configuration compatibility; startup and shutdown; persistent state; unauthorised behaviour changes"
	default:
		f = "adversarial reliability and whole-system regression: try to disprove correctness; ordering, races, lifecycle, ownership, timeouts, errors, cancellation, restart and recovery, rare state transitions, repeated calls and performance"
	}
	if cause != "" {
		f = "an additional cycle (" + cause + "); " + f
	}
	return f
}

// advanceRefactor moves the workflow to its next gate once nothing of the
// current one runs.
func (c *Controller) advanceRefactor(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	for _, a := range atts {
		if !a.ExecState.Terminal() {
			return false, nil
		}
	}
	switch w.Phase {
	case PhaseDiscover:
		lead := lastFinished(atts, RoleLead, PhaseDiscover)
		if lead == nil {
			return false, nil
		}
		return c.refactorNext(w, t, st, PhasePlanReview, "plan_review", nil,
			c.newRefactorAttempt(w, t, k, len(atts)+1, RoleTester, PhasePlanReview, k.Tester, "plan", w.BaseCommit),
			c.newRefactorAttempt(w, t, k, len(atts)+2, RolePeer, PhasePlanReview, k.peer(RefactorArchitecture), "design", w.BaseCommit))
	case PhasePlanReview:
		design := lastFinishedRef(atts, RolePeer, "design")
		if lastFinished(atts, RoleTester, PhasePlanReview) == nil || design == nil {
			return false, nil
		}
		if err := c.registerReview(st, design, 0, "D"); err != nil {
			return false, err
		}
		return c.refactorNext(w, t, st, PhaseFreeze, "freeze", nil,
			c.newRefactorAttempt(w, t, k, len(atts)+1, RoleLead, PhaseFreeze, k.Lead, "freeze-1", w.BaseCommit))
	case PhaseFreeze:
		return c.afterFreeze(ctx, k, w, t, st, atts)
	case PhaseValidatePlan:
		return c.afterValidation(ctx, k, w, t, st, atts)
	case PhaseBaseline:
		return c.afterBaseline(k, w, t, st, atts)
	case PhaseImplement:
		impl := lastFinished(atts, RoleLead, PhaseImplement)
		if impl == nil {
			return false, nil
		}
		tree, err := TreeOf(ctx, w.RepoPath, impl.CandidateCommit)
		if err != nil {
			return false, err
		}
		st.Candidate, st.CandidateTree = impl.CandidateCommit, tree
		return c.openCycle(ctx, k, w, t, st, atts, "")
	case PhaseCycle, PhaseClosure:
		return c.nextInCycle(ctx, k, w, t, st, atts)
	case PhaseRepair:
		return c.afterRepair(ctx, k, w, t, st, atts)
	case PhaseIntegrate:
		return c.afterIntegration(ctx, k, w, t, st, atts)
	case PhaseFinalAudit:
		return c.afterFinalAudit(ctx, k, w, t, st, atts)
	case PhaseDevicePlan:
		return c.afterDevicePlan(k, w, t, st, atts)
	case PhaseDevice:
		return c.afterDevice(ctx, k, w, t, st, atts)
	case PhaseFinalGate:
		return c.finalGate(ctx, k, w, t, st, atts)
	}
	return false, nil
}

// lastFinishedRef is the newest finished attempt of a role on a ref.
func lastFinishedRef(atts []*Attempt, role Role, ref string) *Attempt {
	for i := len(atts) - 1; i >= 0; i-- {
		if a := atts[i]; a.Role == role && refactorRef(a) == ref && a.ExecState == ExecFinished {
			return a
		}
	}
	return nil
}

// newestRef is the newest attempt of a role and label on a ref.
func newestRef(atts []*Attempt, role Role, label, ref string) *Attempt {
	for i := len(atts) - 1; i >= 0; i-- {
		if a := atts[i]; a.Role == role && refactorRef(a) == ref && (label == "" || researchLabel(a) == label) {
			return a
		}
	}
	return nil
}

// refactorNext records the state, moves the workflow to phase and queues
// steps, in one transaction.
func (c *Controller) refactorNext(w *Workflow, t *Task, st *RefactorState, phase Phase, event string, detail map[string]any, steps ...*Attempt) (bool, error) {
	return true, c.Store.Update(func(tx *Tx) error {
		w.Phase, t.Phase = phase, phase
		w.State, w.Reason = StateActive, ""
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		if err := tx.UpdateRefactorState(st); err != nil {
			return err
		}
		ids := []string{}
		for _, a := range steps {
			if err := tx.InsertAttempt(a); err != nil {
				return err
			}
			ids = append(ids, a.ID)
		}
		if detail == nil {
			detail = map[string]any{}
		}
		detail["phase"], detail["steps"] = phase, ids
		first := ""
		if len(steps) > 0 {
			first = steps[0].ID
		}
		return tx.AddEvent(w.ID, first, event, detail)
	})
}

// hold stops the workflow until the user lifts the hold.
func (c *Controller) hold(w *Workflow, st *RefactorState, h Hold) (bool, error) {
	st.Hold = &h
	return true, c.Store.Update(func(tx *Tx) error {
		if err := tx.UpdateRefactorState(st); err != nil {
			return err
		}
		w.State, w.Reason = h.State, h.Reason
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, "", "hold", h)
	})
}

// limitHold stops the workflow at an exhausted limit.
func (c *Controller) limitHold(w *Workflow, st *RefactorState, limit string, n int, what string) (bool, error) {
	return c.hold(w, st, Hold{Kind: HoldLimit, Limit: limit, State: StateBlocked,
		Reason: fmt.Sprintf("%s after %d (the limit of %s); the evidence is in the report; retry allows one more, or cancel", what, n, limit)})
}

// registerReview adds a review's findings to the record under neutral ids:
// prefix plus a number, in an order that says nothing about who found what.
// A review is registered once, whatever pass sees it again.
func (c *Controller) registerReview(st *RefactorState, a *Attempt, cycle int, prefix string) error {
	for _, f := range st.Findings {
		if f.Origin.Attempt == a.ID {
			return nil
		}
	}
	r, err := ReadRefactorReview(filepath.Join(a.ArtifactsDir, ReportFile), a)
	if err != nil {
		return fmt.Errorf("reading the review %s: %w", a.ID, err)
	}
	return c.addFindings(st, cycle, prefix, FindingOrigin{Kind: "review", Label: researchLabel(a), Attempt: a.ID}, r.Findings)
}

// addFindings registers findings under the next free ids of a prefix.
func (c *Controller) addFindings(st *RefactorState, cycle int, prefix string, origin FindingOrigin, fs []RefactorFinding) error {
	sorted := append([]RefactorFinding{}, fs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Location != sorted[j].Location {
			return sorted[i].Location < sorted[j].Location
		}
		return sorted[i].Claim < sorted[j].Claim
	})
	n := 0
	for _, f := range st.Findings {
		if strings.HasPrefix(f.ID, prefix) {
			n++
		}
	}
	for _, f := range sorted {
		n++
		o := origin
		o.OwnID = f.ID
		st.Findings = append(st.Findings, &RegFinding{ID: fmt.Sprintf("%s%d", prefix, n), Cycle: cycle, Origin: o, Severity: f.Severity,
			Finding: f, Status: FindingOpen})
	}
	return nil
}

// --- discovery and the frozen plan ---------------------------------------

// afterFreeze takes the frozen contract and plan the lead wrote, records
// the lead's rulings on the design findings and queues an independent
// validation of what was frozen.
func (c *Controller) afterFreeze(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	fr := lastFinished(atts, RoleLead, PhaseFreeze)
	if fr == nil {
		return false, nil
	}
	r, err := ReadRefactorLeadReport(filepath.Join(fr.ArtifactsDir, ReportFile), fr)
	if err != nil {
		return false, err
	}
	v, err := c.freezePlan(w, st, fr)
	if err != nil {
		return true, c.blockAttempt(w, fr, ExecBlocked, "freezing the plan: "+err.Error())
	}
	ct, plan, err := readPlan(v.Dir)
	if err != nil {
		return false, err
	}
	applyRulings(st, fr, r, "")
	st.Plans = append(st.Plans, v)
	st.FreezeCommit = fr.CandidateCommit
	st.Device = deviceGate(plan)
	val := c.newRefactorAttempt(w, t, k, len(atts)+1, RolePeer, PhaseValidatePlan, k.peer(RefactorRegression),
		fmt.Sprintf("plan-v%d", v.Version), st.FreezeCommit)
	return c.refactorNext(w, t, st, PhaseValidatePlan, "plan_frozen", map[string]any{"version": v.Version, "contract": v.ContractSHA256,
		"plan": v.PlanSHA256, "criteria": len(ct.Criteria), "checks": len(effectiveChecks(plan, st.UserChecks)), "commit": st.FreezeCommit,
		"device": st.Device}, val)
}

// deviceGate is the device gate's standing under a plan. What an approval
// must name is known only once there is an integrated commit.
func deviceGate(plan TestPlan) DeviceGate {
	hw := plan.Hardware
	switch {
	case !hw.Required:
		return DeviceGate{State: "not_applicable", Reason: hw.Reason}
	case hw.Available != nil && !*hw.Available:
		return DeviceGate{State: "unavailable", Reason: hw.Reason}
	}
	return DeviceGate{State: "required", Reason: hw.Reason}
}

// applyRulings records a lead step's rulings on the findings it was given.
func applyRulings(st *RefactorState, a *Attempt, r RefactorLeadReport, commit string) {
	for _, x := range r.Rulings {
		f := st.finding(x.Finding)
		if f == nil {
			continue
		}
		f.Status, f.Ruling, f.Reason, f.RuledBy = x.Ruling, x.Ruling, x.Reason, a.ID
		f.FixedIn = ""
		if x.Fixed && commit != "" {
			f.FixedIn = commit
		}
	}
}

// afterValidation takes the independent validation of the frozen plan: a
// blocking finding sends the plan back to the lead (within the limit of
// freezes), none lets the baseline run.
func (c *Controller) afterValidation(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	pv := st.plan()
	ref := fmt.Sprintf("plan-v%d", pv.Version)
	val := lastFinishedRef(atts, RolePeer, ref)
	if val == nil {
		return false, nil
	}
	if err := c.registerReview(st, val, 0, fmt.Sprintf("P%d-", pv.Version)); err != nil {
		return false, err
	}
	var blocking []string
	for _, f := range st.Findings {
		if f.Origin.Attempt == val.ID && f.Severity == SeverityBlocking {
			blocking = append(blocking, f.ID)
		}
	}
	if len(blocking) > 0 {
		if pv.Version >= st.Limits.PlanRounds {
			return c.limitHold(w, st, "plan_rounds", pv.Version, "the frozen plan still has blocking findings ("+strings.Join(blocking, ", ")+")")
		}
		return c.refactorNext(w, t, st, PhaseFreeze, "plan_rejected", map[string]any{"version": pv.Version, "findings": blocking},
			c.newRefactorAttempt(w, t, k, len(atts)+1, RoleLead, PhaseFreeze, k.Lead, fmt.Sprintf("freeze-%d", pv.Version+1), st.FreezeCommit))
	}
	// The validation closes what the design review and earlier validations
	// raised: it judged the frozen plan with their rulings in hand.
	for _, f := range st.Findings {
		if f.Cycle == 0 && f.Status != FindingClosed && f.Origin.Attempt != val.ID {
			f.Status, f.ClosedBy, f.ClosedOn, f.CloseReason = FindingClosed, val.ID, val.SnapshotID, "the plan validation found no blocking problem in the frozen plan"
		}
		if f.Origin.Attempt == val.ID {
			f.Status, f.Ruling, f.Reason = FindingNonblocking, FindingNonblocking, "a non-blocking remark of the plan validation"
		}
	}
	st.Plans[len(st.Plans)-1].ValidatedBy = val.ID
	base := c.newRefactorAttempt(w, t, k, len(atts)+1, RoleVerify, PhaseBaseline, Slot{}, fmt.Sprintf("baseline-v%d", pv.Version), st.FreezeCommit)
	return c.refactorNext(w, t, st, PhaseBaseline, "plan_validated", map[string]any{"version": pv.Version, "by": val.ID}, base)
}

// afterBaseline accepts the baseline, or holds the workflow until the user
// approves the failures of the original code the plan did not expect: an
// exception is the user's decision, never the agents'.
func (c *Controller) afterBaseline(k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	b := st.Baseline
	if b == nil {
		return false, nil
	}
	ba := byID(atts, b.AttemptID)
	if ba == nil || ba.ExecState != ExecFinished {
		return false, nil
	}
	if len(b.Unexpected) > 0 && b.State != "approved" {
		digest := failuresDigest(b.Unexpected)
		if !st.approved("baseline", digest) {
			b.State, b.Digest = "waiting_approval", digest
			var ids []string
			for _, u := range b.Unexpected {
				ids = append(ids, strings.TrimSuffix(u.Check+" "+u.Case, " "))
			}
			return c.hold(w, st, Hold{Kind: HoldApproval, Gate: "baseline", Digest: digest, State: StateWaitingInput,
				Reason: fmt.Sprintf("the original code fails %d check(s) or case(s) the plan expected to pass (%s); approve them as known baseline failures with `agent-deck workflow approve %s --gate baseline`, or cancel",
					len(b.Unexpected), strings.Join(limitList(ids, 5), ", "), w.ID)})
		}
		b.State, b.Digest, b.Exceptions = "approved", digest, append([]CaseFailure{}, b.Unexpected...)
	} else if b.State == "recorded" {
		b.State = "passed"
	}
	st.Candidate = st.FreezeCommit
	impl := c.newRefactorAttempt(w, t, k, len(atts)+1, RoleLead, PhaseImplement, k.Lead, "implement", st.FreezeCommit)
	return c.refactorNext(w, t, st, PhaseImplement, "baseline_accepted", map[string]any{"state": b.State, "snapshot": b.SnapshotID,
		"exceptions": len(b.Exceptions)}, impl)
}

// --- the cycles -------------------------------------------------------------

// snapshotOf pins the candidate and the frozen plan: the snapshot every
// step of a round judges. An external input that changed since the baseline
// is refused: the original code and the candidate would then be compared on
// different data.
func (c *Controller) snapshotOf(ctx context.Context, w *Workflow, t *Task, st *RefactorState, base, commit string) (string, error) {
	_, plan, err := c.frozenPlan(st)
	if err != nil {
		return "", err
	}
	if st.Baseline != nil {
		ba, err := c.Store.View().Attempt(st.Baseline.AttemptID)
		if err != nil {
			return "", err
		}
		var man Manifest
		if err := readJSON(filepath.Join(ba.ArtifactsDir, "snapshot.json"), &man); err != nil {
			return "", fmt.Errorf("the baseline's snapshot: %w", err)
		}
		if id, err := man.ID(); err != nil || id != ba.SnapshotID {
			return "", fmt.Errorf("the baseline's snapshot.json is not the snapshot it ran on")
		}
		if name := man.VerifyInputs(); name != "" {
			return "", fmt.Errorf("%s changed since the baseline, which ran the original code on its earlier content; put that content back", name)
		}
	}
	man, err := BuildManifest(ctx, w.RepoPath, w.RepoIdentity, base, commit, t.SpecDigest, w.ProfileDigest, planInputs(st.plan(), plan))
	if err != nil {
		return "", err
	}
	return man.ID()
}

// openCycle opens the next cycle on the current candidate: every peer
// reviews it in a fresh session while the verifier runs the cycle's checks.
func (c *Controller) openCycle(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt, cause string) (bool, error) {
	n := len(st.Cycles) + 1
	if n > st.Limits.MaxCycles {
		return c.limitHold(w, st, "max_cycles", len(st.Cycles), "another full cycle is needed ("+orDash(cause)+")")
	}
	snap, err := c.snapshotOf(ctx, w, t, st, w.BaseCommit, st.Candidate)
	if err != nil {
		return c.hold(w, st, Hold{Kind: HoldGate, State: StateBlocked, Reason: "pinning the cycle's snapshot: " + err.Error() + "; retry tries again"})
	}
	cy := &Cycle{N: n, Focus: refactorFocus(n, cause), Cause: cause, State: "open", Candidate: st.Candidate, Tree: st.CandidateTree,
		PlanVersion: len(st.Plans), SnapshotID: snap, OpenedAt: c.now().UTC()}
	st.Cycles = append(st.Cycles, cy)
	var steps []*Attempt
	for _, p := range k.Peers {
		a := c.newRefactorAttempt(w, t, k, len(atts)+1+len(steps), RolePeer, PhaseCycle, p, fmt.Sprintf("c%d", n), st.Candidate)
		a.SnapshotID = snap
		steps = append(steps, a)
	}
	v := c.newRefactorAttempt(w, t, k, len(atts)+1+len(steps), RoleVerify, PhaseCycle, Slot{}, fmt.Sprintf("c%dr0", n), st.Candidate)
	v.SnapshotID = snap
	steps = append(steps, v)
	return c.refactorNext(w, t, st, PhaseCycle, "cycle_opened", map[string]any{"cycle": n, "candidate": st.Candidate,
		"snapshot": snap, "cause": cause, "passed": st.passedCycles()}, steps...)
}

// applied reports whether an attempt's evidence is already in the record.
func applied(list []string, id string) bool {
	for _, x := range list {
		if x == id {
			return true
		}
	}
	return false
}

// applyCycleEvidence records what the current round of a cycle produced:
// the reviews of round 0, the verifier's checks and the closures. Each
// attempt is applied once; a late or superseded attempt is never applied,
// as only the newest attempt of each step of the round counts.
func (c *Controller) applyCycleEvidence(k Kind, st *RefactorState, cy *Cycle, atts []*Attempt) (why, redo string, err error) {
	if cy.Round == 0 {
		for _, p := range k.Peers {
			a := newestRef(atts, RolePeer, p.Label, fmt.Sprintf("c%d", cy.N))
			if a == nil || a.ExecState != ExecFinished || a.Verdict != AccAccepted {
				if a == nil {
					return fmt.Sprintf("the %s review of cycle %d is missing", p.Label, cy.N), "", nil
				}
				return fmt.Sprintf("the %s review of cycle %d did not finish", p.Label, cy.N), a.ID, nil
			}
			if a.CandidateCommit != cy.Candidate || a.SnapshotID != cy.SnapshotID {
				return fmt.Sprintf("the %s review of cycle %d judged another snapshot", p.Label, cy.N), a.ID, nil
			}
			if applied(cy.Reviews, a.ID) {
				continue
			}
			if err := c.registerReview(st, a, cy.N, fmt.Sprintf("C%d-F", cy.N)); err != nil {
				return "", "", err
			}
			cy.Reviews = append(cy.Reviews, a.ID)
		}
	}
	round := fmt.Sprintf("c%dr%d", cy.N, cy.Round)
	if v := newestRef(atts, RoleVerify, "", round); v != nil && !applied(cy.Verifications, v.ID) {
		if v.ExecState != ExecFinished || v.CandidateCommit != st.Candidate {
			return "the checks of round " + round + " did not finish on the candidate", v.ID, nil
		}
		c.applyChecks(st, cy, v)
		cy.Verifications = append(cy.Verifications, v.ID)
	}
	for _, label := range closureLabels(k) {
		a := newestRef(atts, RoleCloser, label, round)
		if a == nil || applied(cy.Closures, a.ID) {
			continue
		}
		if a.ExecState != ExecFinished || a.CandidateCommit != st.Candidate {
			return "the " + label + " closure check of round " + round + " did not finish on the candidate", a.ID, nil
		}
		if err := c.applyClosure(st, cy, a); err != nil {
			return "", "", err
		}
		cy.Closures = append(cy.Closures, a.ID)
	}
	return "", "", nil
}

// closureLabels are the labels a closure can run under: the peers' and
// the auditor's.
func closureLabels(k Kind) []string {
	out := []string{}
	for _, p := range k.Peers {
		out = append(out, p.Label)
	}
	return append(out, k.Auditor.Label)
}

// applyChecks records a round's checks: a regression opens (or reopens) a
// finding for its check, a pass closes the open finding of its check.
func (c *Controller) applyChecks(st *RefactorState, cy *Cycle, v *Attempt) {
	for _, g := range cy.Checks {
		var open *RegFinding
		for _, f := range st.Findings {
			if f.Origin.Kind == "check" && f.Origin.Label == g.Name && f.Status != FindingClosed {
				open = f
			}
		}
		switch {
		case g.Class == ClassRegression && open == nil:
			_ = c.addFindings(st, cy.N, fmt.Sprintf("C%d-V", cy.N), FindingOrigin{Kind: "check", Label: g.Name, Attempt: v.ID},
				[]RefactorFinding{{ID: g.Name, Severity: SeverityBlocking, Category: "regression", Location: "check " + g.Name,
					Claim: "the check regressed against the baseline: " + g.Note, Evidence: filepath.Join(v.ArtifactsDir, "classification.json")}})
		case g.Class == ClassRegression:
			open.Status, open.CloseReason = FindingOpen, "still failing on "+short(v.CandidateCommit)+": "+g.Note
			open.Reopened++
		case open != nil && (g.Class == ClassPassed || g.Class == ClassKnown || g.Class == ClassFlaky):
			open.Status, open.ClosedBy, open.ClosedOn, open.CloseReason = FindingClosed, v.ID, v.SnapshotID, "the check passes on "+short(v.CandidateCommit)
		}
	}
}

// applyClosure records a closure verifier's verdicts and the problems it
// found in the fix.
func (c *Controller) applyClosure(st *RefactorState, cy *Cycle, a *Attempt) error {
	r, err := ReadRefactorClosure(filepath.Join(a.ArtifactsDir, ReportFile), a)
	if err != nil {
		return fmt.Errorf("reading the closure %s: %w", a.ID, err)
	}
	for _, v := range r.Verdicts {
		f := st.finding(v.Finding)
		if f == nil {
			continue
		}
		if v.Verdict == FindingClosed {
			f.Status, f.ClosedBy, f.ClosedOn, f.CloseReason = FindingClosed, a.ID, a.SnapshotID, v.Reason
			continue
		}
		f.Status, f.CloseReason = FindingOpen, "the closure check refused it: "+v.Reason
		f.Reopened++
	}
	return c.addFindings(st, cy.N, fmt.Sprintf("C%d-R%d-F", cy.N, cy.Round), FindingOrigin{Kind: "closure", Label: researchLabel(a), Attempt: a.ID}, r.Findings)
}

// closable reports whether an agent can close a finding by checking it:
// reviews, audits and closures. A failing check closes only by passing,
// a device failure only on the device, a conflict only by merging.
func closable(f *RegFinding) bool {
	switch f.Origin.Kind {
	case "review", "audit", "closure":
		return true
	}
	return false
}

// closureLabel is who checks a finding's closure: the reviewer that raised
// it, in a fresh session; the auditor for an audit finding.
func closureLabel(k Kind, f *RegFinding) string {
	if f.Origin.Kind == "audit" {
		return k.Auditor.Label
	}
	if k.peer(f.Origin.Label).Label != "" {
		return f.Origin.Label
	}
	return RefactorRegression
}

// nextInCycle decides what a cycle needs after a round: a ruling, a closure
// check, checks of a new candidate, or nothing more, and then it passes.
func (c *Controller) nextInCycle(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	cy := st.current()
	if cy == nil {
		return false, nil
	}
	if cy.State == "passed" {
		// A hold (a changed input, a limit) stopped what follows the cycle.
		return c.afterCycle(ctx, k, w, t, st, atts)
	}
	if cy.State != "open" {
		return false, nil
	}
	why, redo, err := c.applyCycleEvidence(k, st, cy, atts)
	if err != nil {
		return false, err
	}
	if why != "" {
		return c.hold(w, st, Hold{Kind: HoldGate, State: StateBlocked, Redo: redo, Reason: why + "; retry runs it again, or cancel"})
	}
	needVerify := !verifiedCandidate(cy, atts, st.Candidate)
	if !needVerify {
		// A failing check is settled only by passing on the candidate; one
		// the candidate's checks did not settle goes back to the lead.
		for _, f := range st.Findings {
			if f.Origin.Kind == "check" && f.Status != FindingClosed && f.Status != FindingOpen {
				f.Status, f.CloseReason = FindingOpen, "the checks of "+short(st.Candidate)+" did not show it fixed"
			}
		}
	}
	unruled, close := pendingWork(k, st)
	round := fmt.Sprintf("c%dr%d", cy.N, cy.Round)
	switch {
	case len(unruled) > 0:
		if cy.Round >= st.Limits.RepairsPerCycle {
			return c.limitHold(w, st, "repairs_per_cycle", cy.Round, fmt.Sprintf("cycle %d still has %d finding(s) without a closed ruling", cy.N, len(unruled)))
		}
		cy.Round++
		a := c.newRefactorAttempt(w, t, k, len(atts)+1, RoleLead, PhaseRepair, k.Lead, fmt.Sprintf("c%dr%d", cy.N, cy.Round), st.Candidate)
		return c.refactorNext(w, t, st, PhaseRepair, "repair_requested", map[string]any{"cycle": cy.N, "round": cy.Round, "findings": ids(unruled)}, a)
	case len(close) > 0 || needVerify:
		if hasClosuresFor(atts, round, close) {
			// This round's closures already ran on this candidate and the
			// findings are still not settled: rule on them again.
			for _, fs := range close {
				for _, f := range fs {
					f.Status = FindingOpen
				}
			}
			return c.nextInCycle(ctx, k, w, t, st, atts)
		}
		snap, err := c.snapshotOf(ctx, w, t, st, w.BaseCommit, st.Candidate)
		if err != nil {
			return c.hold(w, st, Hold{Kind: HoldGate, State: StateBlocked, Reason: "pinning the snapshot: " + err.Error() + "; retry tries again"})
		}
		var steps []*Attempt
		labels := make([]string, 0, len(close))
		for l := range close {
			labels = append(labels, l)
		}
		sort.Strings(labels)
		for _, l := range labels {
			s := k.peer(l)
			if l == k.Auditor.Label {
				s = k.Auditor
			}
			a := c.newRefactorAttempt(w, t, k, len(atts)+1+len(steps), RoleCloser, PhaseClosure, s, round, st.Candidate)
			a.SnapshotID = snap
			steps = append(steps, a)
		}
		if needVerify {
			v := c.newRefactorAttempt(w, t, k, len(atts)+1+len(steps), RoleVerify, PhaseCycle, Slot{}, round, st.Candidate)
			v.SnapshotID = snap
			steps = append(steps, v)
		}
		return c.refactorNext(w, t, st, PhaseClosure, "closure_requested", map[string]any{"cycle": cy.N, "round": cy.Round,
			"closures": labels, "checks": needVerify, "snapshot": snap}, steps...)
	}
	return c.passCycle(ctx, k, w, t, st, atts)
}

func ids(fs []*RegFinding) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.ID)
	}
	return out
}

// verifiedCandidate reports whether a verification of this cycle ran on
// the candidate.
func verifiedCandidate(cy *Cycle, atts []*Attempt, candidate string) bool {
	for _, id := range cy.Verifications {
		if a := byID(atts, id); a != nil && a.CandidateCommit == candidate {
			return true
		}
	}
	return false
}

// hasClosuresFor reports whether closures of this round already ran for
// every label that still needs one.
func hasClosuresFor(atts []*Attempt, round string, close map[string][]*RegFinding) bool {
	if len(close) == 0 {
		return false
	}
	for l := range close {
		if newestRef(atts, RoleCloser, l, round) == nil {
			return false
		}
	}
	return true
}

// passCycle records a passed cycle and goes on.
func (c *Controller) passCycle(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	cy := st.current()
	cy.State, cy.PassedAt = "passed", c.now().UTC()
	// The cycle approves the candidate its last round verified: the
	// reviewed snapshot, or the repair whose closures and checks held.
	cy.PassedOn, cy.PassedTree = st.Candidate, st.CandidateTree
	return c.afterCycle(ctx, k, w, t, st, atts)
}

// afterCycle opens the next cycle, or integrates once the mandatory cycles
// passed.
func (c *Controller) afterCycle(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	if st.passedCycles() < st.Limits.MinCycles {
		return c.openCycle(ctx, k, w, t, st, atts, "")
	}
	return c.startIntegration(w, t, k, st, atts, "")
}

// --- repairs -------------------------------------------------------------------

// afterRepair records the lead's rulings and fixes. In a cycle it goes on
// with the cycle; after an integration it opens an additional full cycle:
// every earlier approval of the integrated candidate is void.
func (c *Controller) afterRepair(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	var rep *Attempt
	for i := len(atts) - 1; i >= 0; i-- {
		if a := atts[i]; a.Role == RoleLead && a.Phase == PhaseRepair && a.ExecState == ExecFinished {
			rep = a
			break
		}
	}
	if rep == nil {
		return false, nil
	}
	r, err := ReadRefactorLeadReport(filepath.Join(rep.ArtifactsDir, ReportFile), rep)
	if err != nil {
		return false, err
	}
	commit := r.Commit
	if commit != st.Candidate {
		tree, err := TreeOf(ctx, w.RepoPath, commit)
		if err != nil {
			return false, err
		}
		st.Candidate, st.CandidateTree = commit, tree
	}
	applyRulings(st, rep, r, commit)
	if strings.HasPrefix(refactorRef(rep), "i") {
		cause := fmt.Sprintf("after integration %s: %s", strings.TrimPrefix(refactorRef(rep), "i"), firstLine(r.Summary, 80))
		return c.openCycle(ctx, k, w, t, st, atts, cause)
	}
	w.Phase = PhaseCycle
	return c.nextInCycle(ctx, k, w, t, st, atts)
}

// postIntegrationRepair records the findings against an integrated
// candidate and sends them to the lead; what it fixes goes through an
// additional full cycle and a new integration.
func (c *Controller) postIntegrationRepair(k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt, in *Integration, prefix string,
	origin FindingOrigin, fs []RefactorFinding, cause string) (bool, error) {
	if err := c.addFindings(st, len(st.Cycles), fmt.Sprintf("I%d-%s", in.N, prefix), origin, fs); err != nil {
		return false, err
	}
	in.State = "failed"
	if len(st.Cycles) >= st.Limits.MaxCycles {
		return c.limitHold(w, st, "max_cycles", len(st.Cycles), "the integrated candidate failed ("+cause+") and the fix needs another full cycle")
	}
	a := c.newRefactorAttempt(w, t, k, len(atts)+1, RoleLead, PhaseRepair, k.Lead, fmt.Sprintf("i%d", in.N), st.Candidate)
	return c.refactorNext(w, t, st, PhaseRepair, "integration_failed", map[string]any{"integration": in.N, "cause": cause}, a)
}

// --- integration, final audit, devices --------------------------------------------

// startIntegration queues a merge of the candidate onto the target's tip.
func (c *Controller) startIntegration(w *Workflow, t *Task, k Kind, st *RefactorState, atts []*Attempt, cause string) (bool, error) {
	n := len(st.Integrations) + 1
	if n > st.Limits.Integrations {
		return c.limitHold(w, st, "integrations", len(st.Integrations), "another integration is needed ("+orDash(cause)+")")
	}
	for _, in := range st.Integrations {
		if in.State != "failed" {
			in.State = "superseded"
		}
	}
	a := c.newRefactorAttempt(w, t, k, len(atts)+1, RoleIntegrate, PhaseIntegrate, Slot{}, fmt.Sprintf("i%d", n), st.Candidate)
	a.Workspace = filepath.Join(c.Root, w.ID, "ws", "integration")
	a.Branch = "wf/" + w.ID + "-integration"
	if n > 1 {
		a.Workspace = filepath.Join(c.Root, w.ID, "ws", fmt.Sprintf("integration-%d", n))
		a.Branch = fmt.Sprintf("wf/%s-integration-%d", w.ID, n)
	}
	st.Integrations = append(st.Integrations, &Integration{N: n, AttemptID: a.ID, Candidate: st.Candidate, Branch: a.Branch, State: "queued"})
	return c.refactorNext(w, t, st, PhaseIntegrate, "integration_queued", map[string]any{"integration": n, "candidate": st.Candidate, "cause": cause}, a)
}

// refactorIntegrate merges the candidate into a fresh branch cut from the
// target's current tip, in its own worktree; the user's branch is never
// touched. A conflict is a finding for the lead, not a block.
func (c *Controller) refactorIntegrate(ctx context.Context, w *Workflow, a *Attempt) (bool, error) {
	tip, err := RevParse(ctx, w.RepoPath, w.TargetRef)
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "target "+w.TargetRef+" does not resolve: "+err.Error())
	}
	if err := EnsureBranchWorktree(ctx, w.RepoPath, a.Workspace, a.Branch, tip); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the integration workspace: "+err.Error())
	}
	head, mergeErr := MergeInto(ctx, a.Workspace, a.CandidateCommit, fmt.Sprintf("Merge workflow %s: %s", w.ID, w.Title))
	conflict := errors.Is(mergeErr, ErrMergeConflict)
	if mergeErr != nil && !conflict {
		return true, c.blockAttempt(w, a, ExecBlocked, "integration failed: "+mergeErr.Error())
	}
	tree := ""
	if !conflict {
		if ok, err := IsAncestor(ctx, a.Workspace, tip, head); err != nil {
			return false, err
		} else if !ok {
			return true, c.blockAttempt(w, a, ExecBlocked, "the target moved during integration; retry integrates again from the new tip")
		}
		if tree, err = TreeOf(ctx, a.Workspace, head); err != nil {
			return false, err
		}
	}
	return true, c.Store.Update(func(tx *Tx) error {
		st, err := tx.RefactorState(w.ID)
		if err != nil {
			return err
		}
		in := st.integration()
		if in == nil || in.AttemptID != a.ID {
			return fmt.Errorf("integration attempt %s is not the current integration", a.ID)
		}
		a.ExecState, a.FinishedAt, a.BaseCommit = ExecFinished, c.now(), tip
		in.TargetTip = tip
		if conflict {
			a.Verdict, a.Reason = AccNeedsChanges, mergeErr.Error()
			in.State = "conflict"
		} else {
			a.Verdict, a.CandidateCommit, a.CandidateTree = AccAccepted, head, tree
			in.State, in.Commit, in.Tree = "integrated", head, tree
		}
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if err := tx.UpdateRefactorState(st); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "integrated", map[string]any{"target_tip": tip, "commit": head, "tree": tree, "conflict": conflict})
	})
}

// afterIntegration queues the final audit and the full suite on the
// integrated commit, or sends a conflict to the lead.
func (c *Controller) afterIntegration(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	in := st.integration()
	if in == nil {
		return false, nil
	}
	a := byID(atts, in.AttemptID)
	if a == nil || a.ExecState != ExecFinished {
		return false, nil
	}
	if in.State == "conflict" {
		return c.postIntegrationRepair(k, w, t, st, atts, in, "M", FindingOrigin{Kind: "integration", Label: "merge", Attempt: a.ID},
			[]RefactorFinding{{ID: "conflict", Severity: SeverityBlocking, Category: "integration", Location: w.TargetRef,
				Claim: "the candidate conflicts with the target's tip " + short(in.TargetTip) + ": " + a.Reason +
					"; merge the target into the workflow's branch and resolve it there"}}, "merge conflict")
	}
	for _, f := range st.Findings {
		if f.Origin.Kind == "integration" && f.Status != FindingClosed {
			f.Status, f.ClosedBy, f.CloseReason = FindingClosed, a.ID, "the candidate merges cleanly onto "+short(in.TargetTip)
		}
	}
	snap, err := c.snapshotOf(ctx, w, t, st, w.BaseCommit, in.Commit)
	if err != nil {
		return c.hold(w, st, Hold{Kind: HoldGate, State: StateBlocked, Reason: "pinning the integrated snapshot: " + err.Error() + "; retry tries again"})
	}
	in.SnapshotID = snap
	ref := fmt.Sprintf("i%d", in.N)
	audit := c.newRefactorAttempt(w, t, k, len(atts)+1, RoleAuditor, PhaseFinalAudit, k.Auditor, ref, in.Commit)
	audit.SnapshotID = snap
	full := c.newRefactorAttempt(w, t, k, len(atts)+2, RoleVerify, PhaseFinalVerify, Slot{}, ref, in.Commit)
	full.SnapshotID = snap
	in.AuditAttempt, in.DockerAttempt = audit.ID, full.ID
	return c.refactorNext(w, t, st, PhaseFinalAudit, "final_audit", map[string]any{"integration": in.N, "commit": in.Commit, "snapshot": snap}, audit, full)
}

// afterFinalAudit judges the audit and the full suite of the integrated
// commit together: both must pass before any device is touched.
func (c *Controller) afterFinalAudit(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	in := st.integration()
	ref := fmt.Sprintf("i%d", in.N)
	audit := newestRef(atts, RoleAuditor, k.Auditor.Label, ref)
	full := newestRef(atts, RoleVerify, "", ref)
	if audit == nil || full == nil || audit.ExecState != ExecFinished || full.ExecState != ExecFinished || full.Phase != PhaseFinalVerify {
		return false, nil
	}
	in.AuditAttempt, in.DockerAttempt = audit.ID, full.ID
	in.Audit, in.Docker = "passed", "passed"
	var fs []RefactorFinding
	origin := FindingOrigin{Kind: "audit", Label: k.Auditor.Label, Attempt: audit.ID}
	if audit.Verdict != AccAccepted {
		in.Audit = "failed"
		r, err := ReadRefactorAudit(filepath.Join(audit.ArtifactsDir, ReportFile), audit)
		if err != nil {
			return false, err
		}
		fs = auditFindings(r)
	}
	if full.Verdict != AccAccepted {
		in.Docker = "failed"
	}
	switch {
	case in.Audit == "failed" && in.Docker == "failed":
		var vs []RefactorFinding
		for _, g := range in.DockerChecks {
			if g.Class == ClassRegression {
				vs = append(vs, RefactorFinding{ID: g.Name, Severity: SeverityBlocking, Category: "regression", Location: "check " + g.Name,
					Claim: "the full suite regressed on the integrated commit: " + g.Note})
			}
		}
		if err := c.addFindings(st, len(st.Cycles), fmt.Sprintf("I%d-V", in.N), FindingOrigin{Kind: "final", Label: "final", Attempt: full.ID}, vs); err != nil {
			return false, err
		}
		return c.postIntegrationRepair(k, w, t, st, atts, in, "A", origin, fs, "the final audit and the full suite failed")
	case in.Audit == "failed":
		return c.postIntegrationRepair(k, w, t, st, atts, in, "A", origin, fs, "the final audit failed")
	case in.Docker == "failed":
		for _, g := range in.DockerChecks {
			if g.Class == ClassRegression {
				fs = append(fs, RefactorFinding{ID: g.Name, Severity: SeverityBlocking, Category: "regression", Location: "check " + g.Name,
					Claim: "the full suite regressed on the integrated commit: " + g.Note})
			}
		}
		return c.postIntegrationRepair(k, w, t, st, atts, in, "V", FindingOrigin{Kind: "final", Label: "final", Attempt: full.ID}, fs,
			"the full suite failed")
	}
	in.State = "verified"
	// The full suite of a new integrated commit settles what the previous
	// one failed; the audit's findings were closed by their closure checks.
	for _, f := range st.Findings {
		if f.Origin.Kind == "final" && f.Status != FindingClosed {
			f.Status, f.ClosedBy, f.ClosedOn, f.CloseReason = FindingClosed, full.ID, full.SnapshotID, "the full suite passes on "+short(in.Commit)
		}
	}
	switch st.Device.State {
	case "not_applicable":
		return c.refactorNext(w, t, st, PhaseFinalGate, "software_gates_passed", map[string]any{"integration": in.N, "device": "not_applicable"})
	case "unavailable":
		_, plan, err := c.frozenPlan(st)
		if err != nil {
			return false, err
		}
		next := "make the device available and retry, or cancel"
		if len(gateChecks(plan, st.UserChecks, GateDevice)) == 0 {
			next = noDeviceCommands
		}
		return c.hold(w, st, Hold{Kind: HoldGate, Gate: "device_unavailable", State: StateBlocked, Reason: "the user's criteria require a real device that is unavailable (" +
			st.Device.Reason + "); the software gates passed, but the workflow is not ready without the device suite; " + next})
	}
	hw := c.newRefactorAttempt(w, t, k, len(atts)+1, RoleHardware, PhaseDevicePlan, k.Hardware, ref, in.Commit)
	hw.SnapshotID = in.SnapshotID
	in.DevicePlan = hw.ID
	return c.refactorNext(w, t, st, PhaseDevicePlan, "software_gates_passed", map[string]any{"integration": in.N, "device": "required"}, hw)
}

// noDeviceCommands is what a plan frozen without device commands leaves the
// user: the plan cannot grow once the baseline ran.
const noDeviceCommands = "the frozen plan has no device commands, so this workflow cannot run one: cancel it and create another once the device is available"

// deviceEndings says, for the approval, what the program runs on each
// target after the checks: how it learns the build and leaves the device.
func deviceEndings(plan TestPlan) string {
	var out []string
	for _, t := range plan.Hardware.Targets {
		end := "is restored by `" + strings.Join(t.Restore, " ") + "`"
		if len(t.Restore) == 0 {
			end = "keeps the candidate (" + t.Leave + ")"
		}
		out = append(out, t.Name+" shows its build by `"+strings.Join(t.Identity, " ")+"` and "+end)
	}
	return strings.Join(out, ", ")
}

// auditFindings are the audit's findings, with a finding for every
// question the auditor did not answer yes to.
func auditFindings(r RefactorAuditReport) []RefactorFinding {
	fs := append([]RefactorFinding{}, r.Findings...)
	for q, ok := range map[string]bool{"required tests were omitted, weakened or misclassified": r.Checks.TestsIntact,
		"an important caller or behaviour was lost": r.Checks.CallersPreserved,
		"a mandatory cycle did not really complete": r.Checks.CyclesComplete,
		"a mandatory criterion lacks its evidence":  r.Checks.ContractCovered} {
		if !ok {
			fs = append(fs, RefactorFinding{ID: "audit-" + strings.ReplaceAll(q, " ", "-"), Severity: SeverityBlocking, Category: "audit",
				Location: "the integrated candidate", Claim: "the auditor reports that " + q + ": " + orDash(r.Checks.Notes)})
		}
	}
	for _, cc := range r.Criteria {
		if cc.Verdict != "verified" {
			fs = append(fs, RefactorFinding{ID: "criterion-" + cc.Criterion, Severity: SeverityBlocking, Category: "criterion",
				Criterion: cc.Criterion, Location: "criterion " + cc.Criterion, Claim: "the auditor could not verify criterion " + cc.Criterion + ": " + orDash(cc.Note)})
		}
	}
	return fs
}

// afterDevicePlan lets the device suite run once the hardware engineer
// found the lab ready and the user approved exactly these device commands.
func (c *Controller) afterDevicePlan(k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	in := st.integration()
	hw := newestRef(atts, RoleHardware, k.Hardware.Label, fmt.Sprintf("i%d", in.N))
	if hw == nil || hw.ExecState != ExecFinished {
		return false, nil
	}
	if hw.Verdict != AccAccepted {
		r, _ := ReadRefactorDevicePlanReport(filepath.Join(hw.ArtifactsDir, ReportFile), hw)
		return c.hold(w, st, Hold{Kind: HoldGate, Redo: hw.ID, State: StateWaitingInput, Reason: "the hardware engineer finds the lab not ready: " + r.Summary +
			"; see " + filepath.Join(hw.ArtifactsDir, DevicePlanFile) + "; make it ready and retry, or cancel"})
	}
	_, plan, err := c.frozenPlan(st)
	if err != nil {
		return c.hold(w, st, Hold{Kind: HoldGate, State: StateBlocked, Reason: "the frozen plan cannot be read: " + err.Error()})
	}
	st.Device.Digest = deviceDigest(plan, st.UserChecks, in.Tree)
	if !st.approved("device", st.Device.Digest) {
		return c.hold(w, st, Hold{Kind: HoldApproval, Gate: "device", Digest: st.Device.Digest, State: StateWaitingInput,
			Reason: "the device suite needs your approval of its exact commands, targets and integrated commit " + short(in.Commit) + " (see " +
				filepath.Join(hw.ArtifactsDir, DevicePlanFile) + "); afterwards " + deviceEndings(plan) +
				"; approve with `agent-deck workflow approve " + w.ID + " --gate device`, or cancel"})
	}
	st.Device.State = "approved"
	dev := c.newRefactorAttempt(w, t, k, len(atts)+1, RoleVerify, PhaseDevice, Slot{}, fmt.Sprintf("i%dd%d", in.N, len(in.DeviceAttempts)+1), in.Commit)
	dev.SnapshotID = in.SnapshotID
	in.DeviceAttempts = append(in.DeviceAttempts, dev.ID)
	return c.refactorNext(w, t, st, PhaseDevice, "device_suite", map[string]any{"integration": in.N, "commit": in.Commit}, dev)
}

// afterDevice judges the device suite: a product failure goes to the lead
// and through a complete revalidation; a pass leads to the final gate.
func (c *Controller) afterDevice(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	in := st.integration()
	if len(in.DeviceAttempts) == 0 {
		return false, nil
	}
	dev := byID(atts, in.DeviceAttempts[len(in.DeviceAttempts)-1])
	if dev == nil || dev.ExecState != ExecFinished {
		// A retried run is a newer attempt on the same ref.
		dev = newestRef(atts, RoleVerify, "", fmt.Sprintf("i%dd%d", in.N, len(in.DeviceAttempts)))
		if dev == nil || dev.ExecState != ExecFinished {
			return false, nil
		}
	}
	if dev.Verdict != AccAccepted {
		in.Device = "failed"
		var fs []RefactorFinding
		for _, g := range in.DeviceChecks {
			if g.Class == ClassRegression {
				fs = append(fs, RefactorFinding{ID: g.Name, Severity: SeverityBlocking, Category: "device", Location: "device check " + g.Name,
					Claim: "the device suite failed on the integrated commit: " + g.Note})
			}
		}
		return c.postIntegrationRepair(k, w, t, st, atts, in, "D", FindingOrigin{Kind: "device", Label: "device", Attempt: dev.ID}, fs,
			"the device suite failed")
	}
	in.Device, st.Device.State = "passed", "passed"
	for _, f := range st.Findings {
		if f.Origin.Kind == "device" && f.Status != FindingClosed {
			f.Status, f.ClosedBy, f.ClosedOn, f.CloseReason = FindingClosed, dev.ID, dev.SnapshotID, "the device suite passes on "+short(in.Commit)
		}
	}
	return c.refactorNext(w, t, st, PhaseFinalGate, "device_suite_passed", map[string]any{"integration": in.N})
}
