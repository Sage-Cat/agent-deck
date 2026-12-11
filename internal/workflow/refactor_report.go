package workflow

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// The final gate and the result of a refactoring workflow. The final gate
// is the program's own check of everything the earlier gates recorded:
// each piece of evidence must name the same integrated commit and the same
// frozen plan, every receipt must still match its hash, every mandatory
// criterion must have its evidence and nothing may be left open.

// RefactorResult is refactoring/report.json of a ready workflow.
type RefactorResult struct {
	SchemaVersion int               `json:"schema_version"`
	WorkflowID    string            `json:"workflow_id"`
	Kind          string            `json:"kind"`
	Verification  Verification      `json:"verification"`
	Base          string            `json:"base_commit"`
	Target        string            `json:"target"`
	TargetTip     string            `json:"target_tip"`
	Candidate     string            `json:"candidate"`
	Commit        string            `json:"integrated_commit"`
	Tree          string            `json:"integrated_tree"`
	Branch        string            `json:"branch"`
	Plan          PlanVersion       `json:"plan"`
	Baseline      *Baseline         `json:"baseline"`
	Cycles        []*Cycle          `json:"cycles"`
	Findings      []*RegFinding     `json:"findings"`
	Docker        []GateCheck       `json:"docker_checks"`
	Device        DeviceGate        `json:"device"`
	DeviceChecks  []GateCheck       `json:"device_checks,omitempty"`
	Audit         string            `json:"final_audit_attempt"`
	Criteria      []CriterionResult `json:"criteria"`
	Limits        RefactorLimits    `json:"limits"`
	Extensions    []Extension       `json:"extensions,omitempty"`
	Files         map[string]string `json:"files"`
}

// CriterionResult is how one criterion was shown to hold.
type CriterionResult struct {
	ID        string   `json:"id"`
	Source    string   `json:"source"`
	Mandatory bool     `json:"mandatory"`
	Text      string   `json:"text"`
	Evidence  string   `json:"evidence"` // check or review
	Checks    []string `json:"checks,omitempty"`
	Result    string   `json:"result"` // shown, not_shown
	Note      string   `json:"note,omitempty"`
}

func (c *Controller) refactorResultJSON(w *Workflow) string {
	return filepath.Join(c.refactorDir(w), "report.json")
}

// finalGate checks every recorded gate once more and makes the workflow
// ready, re-integrates when the target moved, or holds with what is wrong.
func (c *Controller) finalGate(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (bool, error) {
	in := st.integration()
	if in == nil {
		return c.hold(w, st, Hold{Kind: HoldGate, State: StateBlocked, Reason: "the final gate has no integration to check; retry"})
	}
	tip, err := RevParse(ctx, w.RepoPath, w.TargetRef)
	if err != nil {
		return c.hold(w, st, Hold{Kind: HoldGate, State: StateBlocked, Reason: "target " + w.TargetRef + " does not resolve: " + err.Error() + "; retry"})
	}
	if tip != in.TargetTip {
		// What was certified is a merge onto a tip that is no longer the
		// target's: integrate again and check the new commit from scratch.
		return c.startIntegration(w, t, k, st, atts, fmt.Sprintf("the target moved from %s to %s", short(in.TargetTip), short(tip)))
	}
	ct, plan, problems := c.checkFinalEvidence(st, in, atts)
	if len(problems) > 0 {
		return c.hold(w, st, Hold{Kind: HoldGate, State: StateBlocked,
			Reason: "the final gate refuses the evidence: " + strings.Join(limitList(problems, 6), "; ") + "; retry checks it again"})
	}
	crit, missing := criteriaResults(ct, plan, st, in, atts)
	if len(missing) > 0 {
		return c.hold(w, st, Hold{Kind: HoldGate, State: StateBlocked,
			Reason: "mandatory criteria without evidence on the integrated commit: " + strings.Join(missing, ", ") + "; retry checks it again"})
	}
	verif := VerifPassed
	for _, g := range append(append([]GateCheck{}, in.DockerChecks...), in.DeviceChecks...) {
		if g.Class == ClassKnown {
			verif = VerifPassedKnownBaseline
		}
	}
	st.Gate = &FinalGate{Passed: true, Commit: in.Commit, TargetTip: tip, At: c.now().UTC()}
	res := RefactorResult{SchemaVersion: refactorSchemaVersion, WorkflowID: w.ID, Kind: k.ID, Verification: verif, Base: w.BaseCommit,
		Target: w.TargetRef, TargetTip: tip, Candidate: in.Candidate, Commit: in.Commit, Tree: in.Tree, Branch: in.Branch, Plan: *st.plan(),
		Baseline: st.Baseline, Cycles: st.Cycles, Findings: st.Findings, Docker: in.DockerChecks, Device: st.Device, DeviceChecks: in.DeviceChecks,
		Audit: in.AuditAttempt, Criteria: crit, Limits: st.Limits, Extensions: st.Extensions,
		Files: map[string]string{"report": c.ResultPath(w), "result": c.refactorResultJSON(w), "plan": st.plan().Dir}}
	if res.Findings == nil {
		res.Findings = []*RegFinding{}
	}
	if err := writeJSONFile(c.refactorResultJSON(w), res); err != nil {
		return false, err
	}
	if err := atomicfile.WriteFileDurable(c.ResultPath(w), []byte(refactorResultMarkdown(w, res)), 0o644); err != nil {
		return false, fmt.Errorf("writing the result: %w", err)
	}
	headline := fmt.Sprintf("%s: %d cycles passed, final audit and full suite passed on %s (branch %s)", verif, st.passedCycles(), short(in.Commit), in.Branch)
	if st.Device.State == "passed" {
		headline += ", device suite passed"
	} else {
		headline += ", device tests not applicable: " + orDash(st.Device.Reason)
	}
	return true, c.Store.Update(func(tx *Tx) error {
		if err := tx.UpdateRefactorState(st); err != nil {
			return err
		}
		t.ExecState, t.Phase, t.Acceptance, t.Reason = ExecFinished, PhaseDone, AccAccepted, headline
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		w.State, w.Phase, w.Reason, w.Verification = StateReady, PhaseDone, headline, verif
		w.ResultCommit, w.ResultBranch = in.Commit, in.Branch
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, "", "ready", map[string]any{"result": c.ResultPath(w), "verification": verif, "commit": in.Commit,
			"branch": in.Branch, "cycles": st.passedCycles(), "device": st.Device.State})
	})
}

// checkFinalEvidence re-reads what the gates recorded and returns the
// problems: a stale or changed piece of evidence, an open finding, too few
// cycles, a receipt that no longer matches its hash.
func (c *Controller) checkFinalEvidence(st *RefactorState, in *Integration, atts []*Attempt) (AcceptanceContract, TestPlan, []string) {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	ct, plan, err := c.frozenPlan(st)
	if err != nil {
		add("%v", err)
	}
	if n := st.passedCycles(); n < st.Limits.MinCycles {
		add("%d of the %d mandatory cycles passed", n, st.Limits.MinCycles)
	}
	if cy := st.current(); cy == nil || cy.State != "passed" || cy.PassedOn != in.Candidate {
		add("the integrated candidate is not the one the last passed cycle approved")
	}
	if st.Baseline == nil || (st.Baseline.State != "passed" && st.Baseline.State != "approved") {
		add("there is no accepted baseline")
	}
	for _, f := range st.pending() {
		add("finding %s is still %s", f.ID, f.Status)
	}
	if in.State != "verified" || in.Audit != "passed" || in.Docker != "passed" {
		add("the integration %d is %s (audit %s, full suite %s)", in.N, in.State, orDash(in.Audit), orDash(in.Docker))
	}
	check := func(id, what string) {
		a := byID(atts, id)
		switch {
		case a == nil:
			add("the %s step %s is missing", what, id)
		case a.ExecState != ExecFinished || a.Verdict != AccAccepted:
			add("the %s step %s did not pass", what, id)
		case a.CandidateCommit != in.Commit || a.SnapshotID != in.SnapshotID:
			add("the %s step %s judged %s, not the integrated commit %s", what, id, short(a.CandidateCommit), short(in.Commit))
		case a.Role == RoleVerify:
			if err := recheckVerification(a); err != nil {
				add("the evidence of the %s step %s no longer holds: %v", what, id, err)
			}
		}
	}
	check(in.AuditAttempt, "final audit")
	check(in.DockerAttempt, "full suite")
	switch st.Device.State {
	case "passed":
		if len(in.DeviceAttempts) == 0 {
			add("the device suite passed but its step is missing")
		} else {
			check(in.DeviceAttempts[len(in.DeviceAttempts)-1], "device suite")
		}
	case "not_applicable":
		if strings.TrimSpace(st.Device.Reason) == "" {
			add("the device tests are not applicable but no reason was given")
		}
	default:
		add("the device gate is %s", st.Device.State)
	}
	if st.Baseline == nil {
		// Reported above.
	} else if ba := byID(atts, st.Baseline.AttemptID); ba != nil {
		if err := recheckVerification(ba); err != nil {
			add("the baseline's evidence no longer holds: %v", err)
		}
	}
	// Each cycle passed on a candidate its checks ran on: that run's
	// receipts must still be there and match their hashes.
	for _, cy := range st.Cycles {
		if cy.State != "passed" {
			continue
		}
		var on *Attempt
		for _, id := range cy.Verifications {
			if a := byID(atts, id); a != nil && a.ExecState == ExecFinished && a.Verdict == AccAccepted && a.CandidateCommit == cy.PassedOn {
				on = a
			}
		}
		if on == nil {
			add("cycle %d has no accepted check run on the candidate %s it passed on", cy.N, short(cy.PassedOn))
		} else if err := recheckVerification(on); err != nil {
			add("the evidence of cycle %d (step %s) no longer holds: %v", cy.N, on.ID, err)
		}
	}
	return ct, plan, out
}

// recheckVerification reads a verifier step's summary again and checks
// every receipt it names against its hash.
func recheckVerification(a *Attempt) error {
	sum, err := ReadVerificationSummary(filepath.Join(a.ArtifactsDir, SummaryFile), a)
	if err != nil {
		return err
	}
	return verifyReceipts(a.ArtifactsDir, sum)
}

// criteriaResults says how each criterion was shown on the integrated
// commit, and which mandatory ones were not.
func criteriaResults(ct AcceptanceContract, plan TestPlan, st *RefactorState, in *Integration, atts []*Attempt) ([]CriterionResult, []string) {
	ran, docker, device := map[string]GateCheck{}, map[string]GateCheck{}, map[string]GateCheck{}
	for _, g := range in.DockerChecks {
		ran[g.Name], docker[g.Name] = g, g
	}
	for _, g := range in.DeviceChecks {
		ran[g.Name], device[g.Name] = g, g
	}
	shows := func(g GateCheck, ok bool) bool {
		return ok && (g.Class == ClassPassed || g.Class == ClassKnown || g.Class == ClassFlaky)
	}
	audited := map[string]string{}
	if a := byID(atts, in.AuditAttempt); a != nil {
		if r, err := ReadRefactorAudit(filepath.Join(a.ArtifactsDir, ReportFile), a); err == nil {
			for _, cc := range r.Criteria {
				audited[cc.Criterion] = cc.Verdict
			}
		}
	}
	cover := map[string]PlanCoverage{}
	for _, cv := range plan.Coverage {
		cover[cv.Criterion] = cv
	}
	var out []CriterionResult
	var missing []string
	for _, cr := range ct.Criteria {
		cv := cover[cr.ID]
		r := CriterionResult{ID: cr.ID, Source: cr.Source, Mandatory: cr.Mandatory, Text: cr.Text, Evidence: cv.Evidence, Checks: cv.Checks, Result: "shown"}
		switch cv.Evidence {
		case "check":
			for _, n := range cv.Checks {
				g, ok := ran[n]
				switch {
				case !ok:
					r.Result, r.Note = "not_shown", "check "+n+" did not run on the integrated commit"
				case g.Class != ClassPassed && g.Class != ClassKnown && g.Class != ClassFlaky:
					r.Result, r.Note = "not_shown", "check "+n+" is "+g.Class
				}
			}
			// Each place the contract names must have shown it: a check in
			// docker does not show what must hold on a device.
			inDocker, onDevice := false, false
			for _, n := range cv.Checks {
				g, ok := docker[n]
				inDocker = inDocker || (shows(g, ok) && strings.HasPrefix(g.Environment, EnvDocker+" "))
				g, ok = device[n]
				onDevice = onDevice || shows(g, ok)
			}
			switch {
			case r.Result != "shown":
			case shownIn(cr, WhereDocker) && !inDocker:
				r.Result, r.Note = "not_shown", "no docker check showed it on the integrated commit"
			case shownIn(cr, WhereDevice) && !onDevice:
				r.Result, r.Note = "not_shown", "no device check showed it on the integrated commit"
			}
		case "review":
			if audited[cr.ID] != "verified" {
				r.Result, r.Note = "not_shown", "the final audit did not verify it"
			} else {
				r.Note = "verified by the final audit: " + cv.Note
			}
		default:
			r.Result, r.Note = "not_shown", "the plan gives it no evidence"
		}
		if cr.Mandatory && r.Result != "shown" {
			missing = append(missing, cr.ID)
		}
		out = append(out, r)
	}
	return out, missing
}

// refactorResultMarkdown is result.md: what was done and what shows it.
func refactorResultMarkdown(w *Workflow, r RefactorResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Refactoring %s: %s\n\n", w.ID, w.Title)
	fmt.Fprintf(&b, "Verification: **%s**\n\n", r.Verification)
	fmt.Fprintf(&b, "- Integrated commit: %s (tree %s) on branch %s\n", r.Commit, r.Tree, r.Branch)
	fmt.Fprintf(&b, "- Target: %s at %s; base %s; candidate %s\n", r.Target, r.TargetTip, r.Base, r.Candidate)
	fmt.Fprintf(&b, "- Contract and test plan: version %d (contract sha256 %s, plan sha256 %s)\n", r.Plan.Version, r.Plan.ContractSHA256, r.Plan.PlanSHA256)
	fmt.Fprintf(&b, "- Device tests: %s%s\n\n", r.Device.State, noteSuffix(r.Device.Reason))
	b.WriteString("## Goal\n\n" + w.Goal + "\n\n## Success criteria\n\n" + w.DoneWhen + "\n\n## Criteria\n\n| id | source | mandatory | evidence | result |\n|---|---|---|---|---|\n")
	for _, c := range r.Criteria {
		fmt.Fprintf(&b, "| %s | %s | %t | %s %s | %s%s |\n", c.ID, c.Source, c.Mandatory, c.Evidence, strings.Join(c.Checks, ", "), c.Result, noteSuffix(c.Note))
	}
	b.WriteString("\n## Cycles\n\n")
	for _, cy := range r.Cycles {
		on := short(cy.Candidate)
		if cy.PassedOn != "" && cy.PassedOn != cy.Candidate {
			on = short(cy.PassedOn) + " (reviewed " + short(cy.Candidate) + ")"
		}
		fmt.Fprintf(&b, "- Cycle %d (%s): %s on %s, %d review(s), %d repair round(s)%s\n", cy.N, firstLine(cy.Focus, 60), cy.State,
			on, len(cy.Reviews), cy.Round, noteSuffix(cy.Cause))
	}
	b.WriteString("\n## Checks on the integrated commit\n\n")
	gates := append(append([]GateCheck{}, r.Docker...), r.DeviceChecks...)
	for _, g := range gates {
		fmt.Fprintf(&b, "- %s: %s, %d case(s) executed%s\n", g.Name, g.Class, g.Executed, noteSuffix(g.Note))
	}
	if r.Baseline != nil && len(r.Baseline.Exceptions) > 0 {
		b.WriteString("\n## Known baseline failures (approved)\n\n")
		for _, e := range r.Baseline.Exceptions {
			fmt.Fprintf(&b, "- %s %s (%s)\n", e.Check, e.Case, e.Signature)
		}
	}
	counts := map[string]int{}
	for _, f := range r.Findings {
		counts[f.Status]++
	}
	keys := make([]string, 0, len(counts))
	for s := range counts {
		keys = append(keys, s)
	}
	sort.Strings(keys)
	b.WriteString("\n## Findings\n\n")
	if len(r.Findings) == 0 {
		b.WriteString("None.\n")
	}
	for _, s := range keys {
		fmt.Fprintf(&b, "- %s: %d\n", s, counts[s])
	}
	fmt.Fprintf(&b, "\nThe full record: %s\n", r.Files["result"])
	return b.String()
}

// RefactorProgress is what the TUI and the CLI show of a refactoring
// workflow.
type RefactorProgress struct {
	Phase        Phase
	Cycle        int
	CyclesPassed int
	MinCycles    int
	MaxCycles    int
	Round        int
	Repairs      int
	Candidate    string
	Baseline     string
	Coverage     string
	Findings     map[string]int
	Open         int
	Gates        []string
	Device       string
	Hold         string
	Notes        []string
	// Agents are the roles with their model, effort and the account
	// fixed at creation ("" is the tool's default).
	Agents []ResearchAgent
}

// RefactorProgress reads a refactoring workflow's progress.
func (c *Controller) RefactorProgress(w *Workflow) (RefactorProgress, error) {
	v := c.Store.View()
	st, err := v.RefactorState(w.ID)
	if err != nil {
		return RefactorProgress{}, err
	}
	p := st.progress(w.Phase)
	tasks, err := v.Tasks(w.ID)
	if err != nil || len(tasks) == 0 {
		return p, err
	}
	k, _ := LookupKind(tasks[0].Kind)
	spec, err := tasks[0].Spec()
	if err != nil {
		return p, err
	}
	for _, s := range refactorRoles(k) {
		p.Agents = append(p.Agents, ResearchAgent{Label: s.Label, Role: s.Name, Tool: s.Assignment.Tool, Model: s.Assignment.Model,
			Effort: s.Assignment.Effort, Account: spec.Accounts[s.Label]})
	}
	return p, nil
}

func (st *RefactorState) progress(phase Phase) RefactorProgress {
	p := RefactorProgress{Phase: phase, CyclesPassed: st.passedCycles(), MinCycles: st.Limits.MinCycles, MaxCycles: st.Limits.MaxCycles,
		Repairs: st.Limits.RepairsPerCycle, Candidate: st.Candidate, Findings: map[string]int{}, Device: st.Device.State}
	if cy := st.current(); cy != nil {
		p.Cycle, p.Round = cy.N, cy.Round
	}
	switch {
	case st.Baseline == nil:
		p.Baseline = "not run"
	default:
		p.Baseline = fmt.Sprintf("%s on %s, %d exception(s)", st.Baseline.State, short(st.Baseline.Commit), len(st.Baseline.Exceptions))
	}
	if v := st.plan(); v != nil {
		p.Coverage = fmt.Sprintf("plan v%d frozen", v.Version)
		if v.ValidatedBy != "" {
			p.Coverage += ", validated"
		}
	} else {
		p.Coverage = "plan not frozen"
	}
	for _, f := range st.Findings {
		p.Findings[f.Status]++
	}
	p.Open = len(st.pending())
	if in := st.integration(); in != nil {
		p.Gates = append(p.Gates, fmt.Sprintf("integration %d %s", in.N, in.State))
		if in.Audit != "" {
			p.Gates = append(p.Gates, "final audit "+in.Audit)
		}
		if in.Docker != "" {
			p.Gates = append(p.Gates, "full suite "+in.Docker)
		}
		if in.Device != "" {
			p.Gates = append(p.Gates, "device suite "+in.Device)
		}
	}
	if st.Hold != nil {
		p.Hold = st.Hold.Reason
	}
	for k, v := range st.Notes {
		p.Notes = append(p.Notes, k+": "+v)
	}
	sort.Strings(p.Notes)
	return p
}
