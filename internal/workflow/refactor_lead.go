package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// What the program checks in a lead step before it accepts it. The lead's
// account is never evidence: the branch, the files and the frozen plan are
// read from disk and from git.

// checkLeadStep says why a finished lead step cannot be used, "" when it
// can.
func (c *Controller) checkLeadStep(ctx context.Context, w *Workflow, st *RefactorState, atts []*Attempt, a *Attempt, r RefactorLeadReport) string {
	dirt, err := Dirt(ctx, a.Workspace)
	if err != nil {
		return "reading the workspace: " + err.Error()
	}
	if len(dirt) > 0 {
		return "the workspace has uncommitted changes: " + strings.Join(limitList(dirt, 6), "; ")
	}
	head, err := RevParse(ctx, a.Workspace, "HEAD")
	if err != nil {
		return "reading the branch head: " + err.Error()
	}
	if a.Phase == PhaseDiscover {
		if head != w.BaseCommit {
			return "discovery changes nothing: the branch must stay at the base commit " + short(w.BaseCommit) +
				" until the contract, the test plan and the baseline are frozen"
		}
		return c.checkDiscovery(w, a)
	}
	if r.Commit != head {
		return fmt.Sprintf("the report names commit %q but the branch head is %s", r.Commit, short(head))
	}
	switch a.Phase {
	case PhaseFreeze:
		return c.checkFreeze(ctx, w, st, atts, a, head)
	case PhaseImplement:
		if ok, err := IsAncestor(ctx, a.Workspace, st.FreezeCommit, head); err != nil || !ok {
			return "the branch no longer descends from the frozen commit " + short(st.FreezeCommit) + ": never rewrite it"
		}
		if head == st.FreezeCommit {
			return "the implementation step committed nothing"
		}
		if _, _, err := c.frozenPlan(st); err != nil {
			return err.Error()
		}
	case PhaseRepair:
		return c.checkRepair(ctx, st, a, r, head)
	}
	return ""
}

// checkDiscovery checks the files the discovery leaves: the architecture
// map, the impact map and the draft contract with the user's text verbatim.
func (c *Controller) checkDiscovery(w *Workflow, a *Attempt) string {
	if fi, err := os.Stat(filepath.Join(a.ArtifactsDir, ArchitectureFile)); err != nil || fi.Size() == 0 {
		return "the report is written but " + ArchitectureFile + " is missing or empty"
	}
	var impact any
	if err := readJSONLoose(filepath.Join(a.ArtifactsDir, ImpactMapFile), &impact); err != nil {
		return ImpactMapFile + " cannot be used: " + err.Error()
	}
	var ct AcceptanceContract
	if err := readJSON(filepath.Join(a.ArtifactsDir, ContractFile), &ct); err != nil {
		return ContractFile + " cannot be used: " + err.Error()
	}
	if ct.Goal != w.Goal || ct.DoneWhen != w.DoneWhen {
		return "the contract must keep the user's goal and success criteria verbatim"
	}
	if len(ct.Criteria) == 0 {
		return "the contract has no criteria"
	}
	return ""
}

// registerIDs reads the ids of the findings a step was given to rule on.
func registerIDs(a *Attempt) ([]string, error) {
	var reg struct {
		Findings []struct {
			ID string `json:"id"`
		} `json:"findings"`
	}
	if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "context", RegisterFile), &reg); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(reg.Findings))
	for _, f := range reg.Findings {
		ids = append(ids, f.ID)
	}
	return ids, nil
}

// checkRulings says which given findings have no ruling, and refuses a
// ruling on a finding the step was not given.
func checkRulings(ids []string, rulings []RefactorRuling) string {
	given := map[string]bool{}
	for _, id := range ids {
		given[id] = true
	}
	ruled := map[string]bool{}
	for _, r := range rulings {
		if !given[r.Finding] {
			return "a ruling names finding " + r.Finding + ", which this step was not given"
		}
		if ruled[r.Finding] {
			return "finding " + r.Finding + " is ruled twice"
		}
		ruled[r.Finding] = true
	}
	var missing []string
	for _, id := range ids {
		if !ruled[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return "no ruling on " + strings.Join(missing, ", ")
	}
	return ""
}

// checkFreeze checks the frozen contract and plan before the program takes
// them: they must be usable, keep the user's text and checks, keep every
// check of the engineer's plan or say why not, rule on every finding of
// the design review and the validation, and the branch may hold only test
// changes: the baseline runs the original production code.
func (c *Controller) checkFreeze(ctx context.Context, w *Workflow, st *RefactorState, atts []*Attempt, a *Attempt, head string) string {
	if ok, err := IsAncestor(ctx, a.Workspace, w.BaseCommit, head); err != nil || !ok {
		return "the branch does not descend from the base commit " + short(w.BaseCommit)
	}
	for _, f := range []string{ArchitectureFile, ImpactMapFile} {
		if fi, err := os.Stat(filepath.Join(a.ArtifactsDir, f)); err != nil || fi.Size() == 0 {
			return "the report is written but " + f + " is missing or empty"
		}
	}
	ct, plan, err := readPlan(a.ArtifactsDir)
	if err != nil {
		return err.Error()
	}
	if probs := planProblems(w, ct, plan, st.UserChecks); len(probs) > 0 {
		return "the contract and the plan cannot be frozen: " + strings.Join(limitList(probs, 10), "; ")
	}
	prod, err := productionChanges(ctx, w.RepoPath, w.BaseCommit, head, plan.TestPaths)
	if err != nil {
		return "reading the changes: " + err.Error()
	}
	if len(prod) > 0 {
		return "before the baseline the branch may change only test paths; it changes " + strings.Join(limitList(prod, 8), ", ") +
			": move production changes after the baseline"
	}
	changed, err := changedTests(ctx, w.RepoPath, w.BaseCommit, head)
	if err != nil {
		return "reading the changes: " + err.Error()
	}
	if len(changed) > 0 {
		return "before the baseline the branch may only add test files; it changes or removes " + strings.Join(limitList(changed, 8), ", ") +
			": the baseline runs the original tests as they are; put new cases in new files and change an existing test after the baseline"
	}
	ids, err := registerIDs(a)
	if err != nil {
		return "the findings of this step cannot be read: " + err.Error()
	}
	var r RefactorLeadReport
	if r, err = ReadRefactorLeadReport(filepath.Join(a.ArtifactsDir, ReportFile), a); err != nil {
		return err.Error()
	}
	if why := checkRulings(ids, r.Rulings); why != "" {
		return why
	}
	// Every check the engineer proposed is in the frozen plan or excluded
	// with a reason.
	if tp := lastFinished(atts, RoleTester, PhasePlanReview); tp != nil {
		var proposed TestPlan
		if err := readJSONLoose(filepath.Join(tp.ArtifactsDir, TestPlanFile), &proposed); err == nil {
			kept := map[string]bool{}
			for _, ch := range effectiveChecks(plan, st.UserChecks) {
				kept[ch.Name] = true // the user's checks always run
			}
			for _, x := range plan.Excluded {
				if strings.TrimSpace(x.Reason) != "" {
					kept[x.Name] = true
				}
			}
			var dropped []string
			for _, ch := range proposed.Checks {
				if !kept[ch.Name] {
					dropped = append(dropped, ch.Name)
				}
			}
			if len(dropped) > 0 {
				return "the test engineer's checks " + strings.Join(dropped, ", ") + " are neither in the plan nor excluded with a reason"
			}
		}
	}
	return ""
}

// checkRepair checks a repair step: a ruling with a reason on every finding
// it was given, a fix for every confirmed blocking one, and a branch that
// only grows from the previous candidate.
func (c *Controller) checkRepair(ctx context.Context, st *RefactorState, a *Attempt, r RefactorLeadReport, head string) string {
	if ok, err := IsAncestor(ctx, a.Workspace, st.Candidate, head); err != nil || !ok {
		return "the branch no longer descends from the candidate " + short(st.Candidate) + ": never rewrite it, add commits"
	}
	ids, err := registerIDs(a)
	if err != nil {
		return "the register of this step cannot be read: " + err.Error()
	}
	if why := checkRulings(ids, r.Rulings); why != "" {
		return why
	}
	for _, x := range r.Rulings {
		f := st.finding(x.Finding)
		if f == nil {
			return "finding " + x.Finding + " is not in the record"
		}
		if x.Fixed && head == st.Candidate {
			return "finding " + x.Finding + " is marked fixed but the step committed nothing"
		}
		if x.Ruling == FindingConfirmed && f.Severity == SeverityBlocking && !x.Fixed {
			return "blocking finding " + x.Finding + " is confirmed but not fixed: fix it, or rule it unresolved and say what would settle it"
		}
		if failingCheck(f) && (x.Ruling == FindingRefuted || x.Ruling == FindingNonblocking) {
			return "finding " + x.Finding + " is a failing check: a check is settled by passing, not by a ruling"
		}
	}
	if _, _, err := c.frozenPlan(st); err != nil {
		return err.Error()
	}
	return ""
}

// failingCheck reports whether a finding is a check the verifier ran and
// saw fail: in a cycle, in the full suite or on a device.
func failingCheck(f *RegFinding) bool {
	switch f.Origin.Kind {
	case "check", "final", "device":
		return true
	}
	return false
}

// leadRegister is a finding as the lead and a closure verifier see it:
// neutral, without who raised it.
type leadRegister struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"` // review, check, audit, device, integration, design, plan
	Severity string          `json:"severity"`
	Status   string          `json:"status"`
	Finding  RefactorFinding `json:"finding"`
	Ruling   string          `json:"ruling,omitempty"`
	Reason   string          `json:"reason,omitempty"`
	FixedIn  string          `json:"fixed_in,omitempty"`
	// Reopened says why an earlier closure was refused.
	CloseReason string `json:"close_reason,omitempty"`
}

func neutral(f *RegFinding) leadRegister {
	nf := f.Finding
	nf.ID = f.ID
	return leadRegister{ID: f.ID, Kind: f.Origin.Kind, Severity: f.Severity, Status: f.Status, Finding: nf, Ruling: f.Ruling,
		Reason: f.Reason, FixedIn: f.FixedIn, CloseReason: f.CloseReason}
}

// writeRegister writes the findings a step works on into its context.
func writeRegister(dir string, fs []*RegFinding) error {
	reg := struct {
		SchemaVersion int            `json:"schema_version"`
		Findings      []leadRegister `json:"findings"`
	}{SchemaVersion: refactorSchemaVersion, Findings: []leadRegister{}}
	for _, f := range fs {
		reg.Findings = append(reg.Findings, neutral(f))
	}
	return writeJSONFile(filepath.Join(dir, RegisterFile), reg)
}

// leadView is the record a (re)launched lead restores its context from:
// the gates and the findings, without who raised what.
func (c *Controller) writeLeadView(w *Workflow, st *RefactorState, dir string) (string, error) {
	type cycleView struct {
		N         int    `json:"n"`
		Focus     string `json:"focus"`
		State     string `json:"state"`
		Round     int    `json:"round"`
		Candidate string `json:"candidate"`
		PassedOn  string `json:"passed_on,omitempty"`
	}
	v := struct {
		SchemaVersion int            `json:"schema_version"`
		WorkflowID    string         `json:"workflow_id"`
		Phase         Phase          `json:"phase"`
		BaseCommit    string         `json:"base_commit"`
		FreezeCommit  string         `json:"freeze_commit,omitempty"`
		Candidate     string         `json:"candidate,omitempty"`
		Plans         []PlanVersion  `json:"plans,omitempty"`
		Baseline      *Baseline      `json:"baseline,omitempty"`
		Cycles        []cycleView    `json:"cycles,omitempty"`
		Passed        int            `json:"cycles_passed"`
		Limits        RefactorLimits `json:"limits"`
		Findings      []leadRegister `json:"findings"`
		Device        DeviceGate     `json:"device"`
	}{SchemaVersion: refactorSchemaVersion, WorkflowID: w.ID, Phase: w.Phase, BaseCommit: w.BaseCommit, FreezeCommit: st.FreezeCommit,
		Candidate: st.Candidate, Plans: st.Plans, Baseline: st.Baseline, Passed: st.passedCycles(), Limits: st.Limits,
		Findings: []leadRegister{}, Device: st.Device}
	for _, cy := range st.Cycles {
		v.Cycles = append(v.Cycles, cycleView{N: cy.N, Focus: cy.Focus, State: cy.State, Round: cy.Round, Candidate: cy.Candidate, PassedOn: cy.PassedOn})
	}
	for _, f := range st.Findings {
		v.Findings = append(v.Findings, neutral(f))
	}
	path := filepath.Join(dir, "workflow-record.json")
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encoding the workflow record: %w", err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return "", fmt.Errorf("writing the workflow record: %w", err)
	}
	return path, nil
}
