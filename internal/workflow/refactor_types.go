package workflow

import (
	"fmt"
	"strings"
	"time"
)

// Roles of a refactoring workflow besides the lead, the peers, the
// verifier and the integrator.
const (
	RoleTester   Role = "tester"   // writes the test plan in its own checkout
	RoleCloser   Role = "closure"  // checks the closure of findings on a new snapshot, in a fresh session
	RoleHardware Role = "hardware" // prepares the device tests the user requires
)

// Phases of a refactoring workflow. A workflow's phase is the gate it is
// at; an attempt's phase is the gate it belongs to.
const (
	PhaseDiscover     Phase = "discover"      // the lead maps the old system and drafts the contract
	PhasePlanReview   Phase = "plan_review"   // the test plan and an independent design review
	PhaseFreeze       Phase = "freeze"        // the lead freezes the contract and the test plan
	PhaseValidatePlan Phase = "validate_plan" // an independent check of the frozen contract and plan
	PhaseBaseline     Phase = "baseline"      // the verifier runs the baseline on the original code
	PhaseCycle        Phase = "cycle"         // independent reviews and the cycle's checks
	PhaseRepair       Phase = "repair"        // the lead rules on the findings and fixes
	PhaseClosure      Phase = "closure"       // fresh sessions check each closure
	PhaseFinalAudit   Phase = "final_audit"   // a fresh auditor and the full suite on the integrated commit
	PhaseDevicePlan   Phase = "device_plan"   // the hardware engineer prepares the device tests
	PhaseDevice       Phase = "device"        // the verifier runs the device suite
	PhaseFinalGate    Phase = "final_gate"    // the program's last check of all evidence
)

// refactorPromptVersion is recorded with every refactoring workflow.
const refactorPromptVersion = 1

// refactorSchemaVersion is the version of every file the refactoring
// workflow reads from its agents or writes itself.
const refactorSchemaVersion = 1

// Files of a refactoring workflow.
const (
	ArchitectureFile = "architecture.md"
	ImpactMapFile    = "impact-map.json"
	ContractFile     = "acceptance-contract.json"
	TestPlanFile     = "test-plan.json"
	TestPatchFile    = "tests.patch"
	DevicePlanFile   = "device-plan.md"
	RegisterFile     = "register.json"
)

// Gates a check of the test plan runs in.
const (
	GateBaseline = "baseline"
	GateCycle    = "cycle" // every cycle; cycle1..cycle3 name one
	GateFinal    = "final"
	GateDevice   = "device"
)

// Where a criterion is shown to hold.
const (
	WhereDocker = "docker"
	WhereDevice = "device"
	WhereReview = "review"
)

// Classes of a check's result against the baseline.
const (
	ClassPassed       = "passed"
	ClassRegression   = "regression"
	ClassKnown        = "known_baseline_failure"
	ClassFlaky        = "flaky"
	ClassInconclusive = "inconclusive"
	ClassInfra        = "infrastructure_failure"
	ClassBlocked      = "blocked"
	ClassSkipped      = "not_applicable"
	// ClassBaseFailure is a baseline check that fails on the original code
	// although the plan expected it to pass: an exception only once the
	// user approves it.
	ClassBaseFailure = "fails_on_original"
)

// Finding statuses in the program's register.
const (
	FindingOpen        = "open"
	FindingConfirmed   = "confirmed"
	FindingRefuted     = "refuted"
	FindingUnresolved  = "unresolved"
	FindingNonblocking = "nonblocking"
	FindingClosed      = "closed"
)

// Severities of a finding.
const (
	SeverityBlocking    = "blocking"
	SeverityNonBlocking = "non_blocking"
)

// --- the acceptance contract and the test plan ------------------------------

// AcceptanceContract is the machine-readable form of the user's Goal and
// Success Criteria. The raw text is kept verbatim; every criterion has a
// stable id and says how it is shown to hold.
type AcceptanceContract struct {
	SchemaVersion int    `json:"schema_version"`
	Goal          string `json:"goal"`
	DoneWhen      string `json:"done_when"`
	// Criteria are the requirements: the user's (mandatory), inferred
	// regression coverage and optional diagnostics.
	Criteria []Criterion `json:"criteria"`
	// IntendedChanges are behaviour changes the goal or the criteria
	// authorise; each is tied to a criterion and separately tested.
	IntendedChanges []IntendedChange `json:"intended_changes,omitempty"`
	// Defects are known defects found on the way (a security defect, an
	// unrelated bug), with their impact and the scope decision.
	Defects    []KnownDefect `json:"known_defects,omitempty"`
	OutOfScope []string      `json:"out_of_scope,omitempty"`
}

// Criterion is one requirement of the contract.
type Criterion struct {
	ID string `json:"id"`
	// Source is user (from the user's text), inferred (regression
	// coverage the workflow adds) or diagnostic (optional).
	Source    string `json:"source"`
	Mandatory bool   `json:"mandatory"`
	Text      string `json:"text"`
	// Behavior is the affected behaviour; Evidence what shows it holds;
	// Predicate the pass/fail rule.
	Behavior  string `json:"behavior,omitempty"`
	Evidence  string `json:"evidence,omitempty"`
	Predicate string `json:"predicate"`
	// Where it must be shown: docker, device or review.
	Where []string `json:"where"`
}

// IntendedChange is a behaviour change the user authorised.
type IntendedChange struct {
	ID          string `json:"id"`
	Criterion   string `json:"criterion"`
	Description string `json:"description"`
}

// KnownDefect is a defect found while mapping the system.
type KnownDefect struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Impact      string `json:"impact"`
	// Decision is fix (in scope), keep (out of scope, reported) or ask
	// (the user must decide: the workflow waits).
	Decision string `json:"decision"`
}

// TestPlan is the executable plan: the checks the verifier runs, in which
// gates, and which criteria they show.
type TestPlan struct {
	SchemaVersion int `json:"schema_version"`
	// TestPaths are the paths tests live under (globs, relative to the
	// repository): before the baseline the branch may change only these.
	TestPaths []string        `json:"test_paths"`
	Checks    []PlanCheck     `json:"checks"`
	Coverage  []PlanCoverage  `json:"coverage"`
	Inputs    []PlanInput     `json:"inputs,omitempty"`
	Known     []KnownFailure  `json:"known_failures,omitempty"`
	Hardware  HardwarePlan    `json:"hardware"`
	Notes     string          `json:"notes,omitempty"`
	Excluded  []ExcludedCheck `json:"excluded,omitempty"`
}

// PlanCheck is one command of the test plan.
type PlanCheck struct {
	Name string   `json:"name"`
	Argv []string `json:"argv"`
	// Gates: baseline, cycle (every cycle), cycle1..cycle3, final, device.
	Gates   []string `json:"gates"`
	Timeout string   `json:"timeout,omitempty"`
	// Cases is how the verifier reads the cases the run executed:
	// go-test-json (stdout of go test -json) or junit:<path> (a JUnit XML
	// file; the {artifacts}, {build_dir} and {worktree} placeholders work).
	// Empty: the check has no case list and is judged by its exit code.
	Cases string `json:"cases,omitempty"`
	// MinCases is how many cases a run must execute; default 1 with Cases.
	MinCases int `json:"min_cases,omitempty"`
	// Criteria are the contract ids this check shows.
	Criteria []string `json:"criteria"`
	// Environment is docker or device: where the command runs. A docker
	// check runs in Image, a fresh container per run; a device check runs
	// the lab's commands on this machine against leased devices. The
	// user's own checks (--check, --profile) run as given ("host").
	Environment string `json:"environment"`
	// Image is the pinned image of a docker check: name@sha256:<digest>
	// or an image id sha256:<id>.
	Image string `json:"image,omitempty"`
	// Network lets a docker check reach the network; it has none by
	// default.
	Network       bool     `json:"network,omitempty"`
	Repeat        int      `json:"repeat,omitempty"`
	PassRule      string   `json:"pass_rule,omitempty"`
	FailExitCodes []int    `json:"fail_exit_codes,omitempty"`
	Resources     []string `json:"resources,omitempty"`
	Preflight     []string `json:"preflight,omitempty"`
	// Identity marks the check the program makes of a device target's
	// identity command; a plan never sets it.
	Identity bool `json:"identity,omitempty"`
	// ExpectOnBase is pass (default), fail (a test of an intended new
	// behaviour, failing on the original code) or any.
	ExpectOnBase string `json:"expect_on_base,omitempty"`
	// Source is user for a check the user gave (--check, --profile): the
	// program adds it and nothing may drop it; plan otherwise.
	Source string `json:"source,omitempty"`
}

// PlanCoverage maps one criterion onto its evidence.
type PlanCoverage struct {
	Criterion string   `json:"criterion"`
	Checks    []string `json:"checks,omitempty"`
	// Evidence is check (the checks above) or review (the reviewers and
	// the auditor, for what no command can show).
	Evidence string `json:"evidence"`
	Note     string `json:"note,omitempty"`
}

// PlanInput is a file outside the repository a check depends on (a
// fixture, an image manifest, a lab script); its hash is pinned.
type PlanInput struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// KnownFailure is a failure the test engineer expects on the original
// code. It becomes an exception only when the baseline shows it and the
// user approves it.
type KnownFailure struct {
	Check  string `json:"check"`
	Case   string `json:"case,omitempty"`
	Reason string `json:"reason"`
}

// ExcludedCheck is a check the lead left out of the engineer's plan.
type ExcludedCheck struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// HardwarePlan says whether the user requires real devices.
type HardwarePlan struct {
	Required bool `json:"required"`
	// Available is false when a required device cannot be reached: the
	// workflow then blocks at the device gate instead of skipping it.
	Available *bool `json:"available,omitempty"`
	// Reason: why no device is required, or why one is unavailable.
	Reason  string         `json:"reason"`
	Targets []DeviceTarget `json:"targets,omitempty"`
}

// DeviceTarget is one device the user authorised.
type DeviceTarget struct {
	Name     string `json:"name"`
	Resource string `json:"resource"`
	// Access is the address the device is reached at (a host, a serial
	// port): its identity command names it.
	Access string `json:"access,omitempty"`
	// Identity asks the device which build it runs and prints it on a
	// RUNNING_BUILD= line. The program runs it after the device checks,
	// outside the checkout and without the candidate's id, which it
	// compares itself: the plan is frozen before the candidate exists, so
	// the right answer can only come from the device.
	Identity []string `json:"identity,omitempty"`
	// Restore puts the device back after the checks and exits 0 only once
	// it has seen the restored state. Leave is the reason the candidate
	// stays on the device instead. A target of a device suite has one.
	Restore []string `json:"restore,omitempty"`
	Leave   string   `json:"leave,omitempty"`
}

// --- reports -----------------------------------------------------------------

// RefactorFinding is one finding of a reviewer, the auditor or a closure.
type RefactorFinding struct {
	ID           string `json:"id"`
	Severity     string `json:"severity"` // blocking or non_blocking
	Category     string `json:"category,omitempty"`
	Criterion    string `json:"criterion,omitempty"`
	Location     string `json:"location"`
	Claim        string `json:"claim"`
	Scenario     string `json:"scenario,omitempty"`
	Evidence     string `json:"evidence,omitempty"`
	Impact       string `json:"impact,omitempty"`
	Reproduction string `json:"reproduction,omitempty"`
}

// CriterionCheck is a reviewer's or the auditor's word on one criterion.
type CriterionCheck struct {
	Criterion string `json:"criterion"`
	Verdict   string `json:"verdict"` // verified, not_verified, issue
	Note      string `json:"note,omitempty"`
}

// RefactorLeadReport closes a lead step: discovery, freeze, implementation
// or repair.
type RefactorLeadReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"`
	WorkflowID    string `json:"workflow_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done or blocked
	Summary       string `json:"summary"`
	// Commit is the branch head the step leaves (freeze, implementation,
	// repair).
	Commit string `json:"commit,omitempty"`
	// Rulings: the design review's findings (freeze) or the register's
	// (repair).
	Rulings []RefactorRuling `json:"rulings,omitempty"`
}

// RefactorRuling is the lead's decision on one finding.
type RefactorRuling struct {
	Finding string `json:"finding"`
	// Ruling: confirmed, refuted, unresolved or nonblocking (a trade-off).
	Ruling string `json:"ruling"`
	Reason string `json:"reason"`
	// Fixed is true when this step's commit fixes the finding.
	Fixed bool `json:"fixed,omitempty"`
}

// RefactorReviewReport is what a reviewer writes: a design review, a plan
// validation, a cycle review or a device plan.
type RefactorReviewReport struct {
	SchemaVersion int               `json:"schema_version"`
	ReportType    string            `json:"report_type"`
	WorkflowID    string            `json:"workflow_id"`
	AttemptID     string            `json:"attempt_id"`
	SnapshotID    string            `json:"snapshot_id,omitempty"`
	Status        string            `json:"status"` // done, incomplete or blocked
	Summary       string            `json:"summary"`
	Coverage      Coverage          `json:"coverage"`
	Findings      []RefactorFinding `json:"findings"`
	Criteria      []CriterionCheck  `json:"criteria,omitempty"`
}

// ClosureVerdict is a closure verifier's word on one finding.
type ClosureVerdict struct {
	Finding  string `json:"finding"`
	Verdict  string `json:"verdict"` // closed or open
	Reason   string `json:"reason"`
	Evidence string `json:"evidence,omitempty"`
}

// RefactorClosureReport is what a closure verifier writes.
type RefactorClosureReport struct {
	SchemaVersion int               `json:"schema_version"`
	ReportType    string            `json:"report_type"`
	WorkflowID    string            `json:"workflow_id"`
	AttemptID     string            `json:"attempt_id"`
	SnapshotID    string            `json:"snapshot_id"`
	Status        string            `json:"status"` // done, incomplete or blocked
	Summary       string            `json:"summary"`
	Verdicts      []ClosureVerdict  `json:"verdicts"`
	Findings      []RefactorFinding `json:"findings"` // new: what the fix broke
}

// AuditChecks are the questions the final auditor must answer yes to.
type AuditChecks struct {
	TestsIntact      bool   `json:"tests_intact"`      // no required test omitted, weakened or misclassified
	CallersPreserved bool   `json:"callers_preserved"` // no important caller or behaviour lost
	CyclesComplete   bool   `json:"cycles_complete"`   // every mandatory cycle really completed
	ContractCovered  bool   `json:"contract_covered"`  // every mandatory criterion has its evidence
	Notes            string `json:"notes,omitempty"`
}

// RefactorAuditReport is what the final auditor writes.
type RefactorAuditReport struct {
	SchemaVersion int               `json:"schema_version"`
	ReportType    string            `json:"report_type"`
	WorkflowID    string            `json:"workflow_id"`
	AttemptID     string            `json:"attempt_id"`
	SnapshotID    string            `json:"snapshot_id"`
	Status        string            `json:"status"`  // done, incomplete or blocked
	Verdict       string            `json:"verdict"` // pass or fail
	Summary       string            `json:"summary"`
	Checks        AuditChecks       `json:"checks"`
	Criteria      []CriterionCheck  `json:"criteria"`
	Findings      []RefactorFinding `json:"findings"`
}

// RefactorTestPlanReport closes the test engineer's plan step.
type RefactorTestPlanReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"`
	WorkflowID    string `json:"workflow_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done or blocked
	Summary       string `json:"summary"`
}

// RefactorDevicePlanReport closes the hardware engineer's step.
type RefactorDevicePlanReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"`
	WorkflowID    string `json:"workflow_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done or blocked
	// Ready is the engineer's view that the lab and the plan are ready;
	// it certifies nothing: only the verifier's receipts do.
	Ready   bool   `json:"ready"`
	Summary string `json:"summary"`
}

// Report types of a refactoring workflow.
const (
	reportDiscovery      = "refactoring_discovery"
	reportFreeze         = "refactoring_freeze"
	reportImplementation = "refactoring_implementation"
	reportRepair         = "refactoring_repair"
	reportTestPlan       = "refactoring_test_plan"
	reportReview         = "refactoring_review"
	reportClosure        = "refactoring_closure"
	reportAudit          = "refactoring_audit"
	reportDevicePlan     = "refactoring_device_plan"
)

// leadReportType is the report a lead step of this phase writes.
func leadReportType(p Phase) string {
	switch p {
	case PhaseDiscover:
		return reportDiscovery
	case PhaseFreeze:
		return reportFreeze
	case PhaseImplement:
		return reportImplementation
	}
	return reportRepair
}

// ReadRefactorLeadReport reads and checks a lead step's report.
func ReadRefactorLeadReport(path string, a *Attempt) (RefactorLeadReport, error) {
	var r RefactorLeadReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, leadReportType(a.Phase), r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked"); err != nil {
		return r, err
	}
	for _, x := range r.Rulings {
		switch x.Ruling {
		case FindingConfirmed, FindingRefuted, FindingUnresolved, FindingNonblocking:
		default:
			return r, fmt.Errorf("finding %s has ruling %q, want confirmed, refuted, unresolved or nonblocking", x.Finding, x.Ruling)
		}
		if strings.TrimSpace(x.Reason) == "" {
			return r, fmt.Errorf("the ruling on %s gives no reason", x.Finding)
		}
	}
	return r, nil
}

// checkRefactorFindings refuses a finding that does not say what and where.
func checkRefactorFindings(fs []RefactorFinding) error {
	seen := map[string]bool{}
	for i, f := range fs {
		if strings.TrimSpace(f.Claim) == "" || strings.TrimSpace(f.Location) == "" {
			return fmt.Errorf("finding %d has no claim or no location", i+1)
		}
		if f.Severity != SeverityBlocking && f.Severity != SeverityNonBlocking {
			return fmt.Errorf("finding %d has severity %q, want blocking or non_blocking", i+1, f.Severity)
		}
		if f.ID == "" || seen[f.ID] {
			return fmt.Errorf("finding %d has no id or repeats %q", i+1, f.ID)
		}
		seen[f.ID] = true
	}
	return nil
}

// checkSnapshot refuses a report for another snapshot than the one the
// attempt was given: evidence for one snapshot never approves another.
func checkSnapshot(a *Attempt, got string) error {
	if a.SnapshotID != "" && got != a.SnapshotID {
		return &ReportMismatchError{Field: "snapshot_id", Got: got, Want: a.SnapshotID}
	}
	return nil
}

// ReadRefactorReview reads and checks a review.
func ReadRefactorReview(path string, a *Attempt) (RefactorReviewReport, error) {
	var r RefactorReviewReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, reportReview, r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "incomplete", "blocked"); err != nil {
		return r, err
	}
	if err := checkSnapshot(a, r.SnapshotID); err != nil {
		return r, err
	}
	return r, checkRefactorFindings(r.Findings)
}

// ReadRefactorClosure reads and checks a closure verification.
func ReadRefactorClosure(path string, a *Attempt) (RefactorClosureReport, error) {
	var r RefactorClosureReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, reportClosure, r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "incomplete", "blocked"); err != nil {
		return r, err
	}
	if err := checkSnapshot(a, r.SnapshotID); err != nil {
		return r, err
	}
	for _, v := range r.Verdicts {
		if v.Verdict != FindingClosed && v.Verdict != FindingOpen {
			return r, fmt.Errorf("finding %s has verdict %q, want closed or open", v.Finding, v.Verdict)
		}
		if strings.TrimSpace(v.Reason) == "" {
			return r, fmt.Errorf("the verdict on %s gives no reason", v.Finding)
		}
	}
	return r, checkRefactorFindings(r.Findings)
}

// ReadRefactorAudit reads and checks the final audit.
func ReadRefactorAudit(path string, a *Attempt) (RefactorAuditReport, error) {
	var r RefactorAuditReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, reportAudit, r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "incomplete", "blocked"); err != nil {
		return r, err
	}
	if err := checkSnapshot(a, r.SnapshotID); err != nil {
		return r, err
	}
	if r.Status == "done" && r.Verdict != "pass" && r.Verdict != "fail" {
		return r, fmt.Errorf("verdict %q is not pass or fail", r.Verdict)
	}
	return r, checkRefactorFindings(r.Findings)
}

// ReadRefactorTestPlanReport reads the test engineer's report.
func ReadRefactorTestPlanReport(path string, a *Attempt) (RefactorTestPlanReport, error) {
	var r RefactorTestPlanReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	return r, checkHeader(a, reportTestPlan, r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked")
}

// ReadRefactorDevicePlanReport reads the hardware engineer's report.
func ReadRefactorDevicePlanReport(path string, a *Attempt) (RefactorDevicePlanReport, error) {
	var r RefactorDevicePlanReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	return r, checkHeader(a, reportDevicePlan, r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked")
}

// --- the program's record ----------------------------------------------------

// RefactorLimits bound the workflow; the user may extend one when it is
// exhausted (retry), which is recorded.
type RefactorLimits struct {
	MinCycles       int `json:"min_cycles"`
	MaxCycles       int `json:"max_cycles"`
	RepairsPerCycle int `json:"repairs_per_cycle"`
	Integrations    int `json:"integrations"`
	PlanRounds      int `json:"plan_rounds"`
}

// defaultRefactorLimits: at least three full cycles, at most six; three
// repair rounds in a cycle; three integrations; two freezes of the plan.
var defaultRefactorLimits = RefactorLimits{MinCycles: 3, MaxCycles: 6, RepairsPerCycle: 3, Integrations: 3, PlanRounds: 2}

// RefactorState is the program's record of a refactoring workflow, one row
// of wf_refactorings. It is the authority on which gates passed: the
// counts in it change only in the transaction of the transition.
type RefactorState struct {
	SchemaVersion int            `json:"schema_version"`
	WorkflowID    string         `json:"workflow_id"`
	Limits        RefactorLimits `json:"limits"`
	Extensions    []Extension    `json:"extensions,omitempty"`
	// FreezeCommit is the commit the baseline ran on: the original code
	// plus the tests the plan added.
	FreezeCommit string        `json:"freeze_commit,omitempty"`
	Plans        []PlanVersion `json:"plans,omitempty"`
	Baseline     *Baseline     `json:"baseline,omitempty"`
	// Candidate is the lead's newest accepted commit.
	Candidate     string         `json:"candidate,omitempty"`
	CandidateTree string         `json:"candidate_tree,omitempty"`
	Cycles        []*Cycle       `json:"cycles,omitempty"`
	Findings      []*RegFinding  `json:"findings,omitempty"`
	Integrations  []*Integration `json:"integrations,omitempty"`
	Device        DeviceGate     `json:"device"`
	Approvals     []Approval     `json:"approvals,omitempty"`
	Gate          *FinalGate     `json:"final_gate,omitempty"`
	// Hold is why the workflow waits for the user with no step to retry:
	// a limit, an approval or a failed final gate. Nothing moves while it
	// stands; retry or approve lifts it.
	Hold       *Hold             `json:"hold,omitempty"`
	UserChecks []PlanCheck       `json:"user_checks,omitempty"`
	Rev        int               `json:"-"`
	Notes      map[string]string `json:"notes,omitempty"`
}

// Extension is one limit the user raised.
type Extension struct {
	Limit string    `json:"limit"`
	To    int       `json:"to"`
	At    time.Time `json:"at"`
}

// PlanVersion is one frozen version of the contract and the test plan.
type PlanVersion struct {
	Version        int       `json:"version"`
	Dir            string    `json:"dir"`
	ContractSHA256 string    `json:"contract_sha256"`
	PlanSHA256     string    `json:"plan_sha256"`
	FrozenBy       string    `json:"frozen_by"`
	FrozenAt       time.Time `json:"frozen_at"`
	ValidatedBy    string    `json:"validated_by,omitempty"`
}

// Baseline is what the original code did under the plan.
type Baseline struct {
	PlanVersion int    `json:"plan_version"`
	AttemptID   string `json:"attempt_id"`
	SnapshotID  string `json:"snapshot_id"`
	Commit      string `json:"commit"`
	// State: passed, waiting_approval or approved.
	State  string      `json:"state"`
	Checks []GateCheck `json:"checks"`
	// Unexpected are failures the plan did not expect; Exceptions are the
	// ones the user approved as known baseline failures.
	Unexpected []CaseFailure `json:"unexpected,omitempty"`
	Exceptions []CaseFailure `json:"exceptions,omitempty"`
	Digest     string        `json:"digest,omitempty"`
}

// CaseFailure is one failure identity: a check, a case (empty: the whole
// check) and the normalised failure signature.
type CaseFailure struct {
	Check     string `json:"check"`
	Case      string `json:"case,omitempty"`
	Signature string `json:"signature"`
}

// GateCheck is one check of a gate run, classified.
type GateCheck struct {
	Name    string       `json:"name"`
	Outcome string       `json:"outcome"` // the runner's outcome
	Class   string       `json:"class"`
	Cases   []CaseResult `json:"cases,omitempty"`
	// Signature is the whole run's failure signature, for a check with no
	// case list.
	Signature string `json:"signature,omitempty"`
	Executed  int    `json:"executed"`
	// Unsteady are the cases that ran in some of the check's runs only.
	Unsteady []string `json:"unsteady,omitempty"`
	Note     string   `json:"note,omitempty"`
	// Environment is where the check ran: "docker <image>", "device" or
	// "host"; a known baseline failure must fail in the same one.
	Environment string `json:"environment,omitempty"`
}

// Cycle is one review-repair-verification cycle.
type Cycle struct {
	N     int    `json:"n"`
	Focus string `json:"focus"`
	// Cause is why the cycle was opened beyond the mandatory ones.
	Cause string `json:"cause,omitempty"`
	// State: open, passed.
	State string `json:"state"`
	// Round is the repair round; 0 is the independent reviews.
	Round int `json:"round"`
	// Candidate and Tree are the snapshot the cycle's reviews judged;
	// PassedOn and PassedTree the candidate it passed on, which a repair
	// round replaced after its closures and checks held there.
	Candidate     string      `json:"candidate"`
	Tree          string      `json:"tree"`
	PassedOn      string      `json:"passed_on,omitempty"`
	PassedTree    string      `json:"passed_tree,omitempty"`
	PlanVersion   int         `json:"plan_version"`
	SnapshotID    string      `json:"snapshot_id,omitempty"`
	Reviews       []string    `json:"reviews,omitempty"`
	Verifications []string    `json:"verifications,omitempty"`
	Repairs       []string    `json:"repairs,omitempty"`
	Closures      []string    `json:"closures,omitempty"`
	Checks        []GateCheck `json:"checks,omitempty"`
	OpenedAt      time.Time   `json:"opened_at"`
	PassedAt      time.Time   `json:"passed_at,omitempty"`
}

// FindingOrigin is who raised a finding. It stays in the program's record:
// the lead's register shows only the neutral id.
type FindingOrigin struct {
	Kind    string `json:"kind"` // review, check, audit, device, integration, closure
	Label   string `json:"label,omitempty"`
	Attempt string `json:"attempt,omitempty"`
	OwnID   string `json:"own_id,omitempty"`
}

// RegFinding is one finding in the program's register.
type RegFinding struct {
	ID       string          `json:"id"`
	Cycle    int             `json:"cycle"`
	Origin   FindingOrigin   `json:"origin"`
	Severity string          `json:"severity"`
	Finding  RefactorFinding `json:"finding"`
	Status   string          `json:"status"`
	Ruling   string          `json:"ruling,omitempty"`
	Reason   string          `json:"reason,omitempty"`
	RuledBy  string          `json:"ruled_by,omitempty"`
	FixedIn  string          `json:"fixed_in,omitempty"`
	// ClosedBy is the attempt whose evidence closed it, on ClosedOn.
	ClosedBy    string `json:"closed_by,omitempty"`
	ClosedOn    string `json:"closed_on,omitempty"`
	CloseReason string `json:"close_reason,omitempty"`
	Reopened    int    `json:"reopened,omitempty"`
}

// Integration is one merge of the candidate onto the target's tip.
type Integration struct {
	N         int    `json:"n"`
	AttemptID string `json:"attempt_id"`
	Candidate string `json:"candidate"`
	TargetTip string `json:"target_tip,omitempty"`
	Commit    string `json:"commit,omitempty"`
	Tree      string `json:"tree,omitempty"`
	Branch    string `json:"branch,omitempty"`
	// State: integrated, conflict, audited, verified, failed, superseded.
	State          string      `json:"state"`
	SnapshotID     string      `json:"snapshot_id,omitempty"`
	Audit          string      `json:"audit,omitempty"`
	AuditAttempt   string      `json:"audit_attempt,omitempty"`
	Docker         string      `json:"docker,omitempty"`
	DockerAttempt  string      `json:"docker_attempt,omitempty"`
	DockerChecks   []GateCheck `json:"docker_checks,omitempty"`
	DevicePlan     string      `json:"device_plan_attempt,omitempty"`
	Device         string      `json:"device,omitempty"`
	DeviceAttempts []string    `json:"device_attempts,omitempty"`
	DeviceChecks   []GateCheck `json:"device_checks,omitempty"`
}

// DeviceGate is the device gate's standing.
type DeviceGate struct {
	// State: not_applicable, required, unavailable, approved, passed.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Digest is what an approval must name: the device checks and targets.
	Digest string `json:"digest,omitempty"`
}

// Approval is a decision only the user may take, bound to what it approves.
type Approval struct {
	Gate   string    `json:"gate"` // baseline, device or contract
	Digest string    `json:"digest"`
	At     time.Time `json:"at"`
	Note   string    `json:"note,omitempty"`
}

// Hold kinds.
const (
	HoldLimit    = "limit"    // retry raises the limit by one
	HoldApproval = "approval" // approve with the gate and the digest
	HoldGate     = "gate"     // retry checks the gate again
)

// Hold is a stop only the user can lift.
type Hold struct {
	Kind   string        `json:"kind"`
	Limit  string        `json:"limit,omitempty"`
	Gate   string        `json:"gate,omitempty"`
	Digest string        `json:"digest,omitempty"`
	State  WorkflowState `json:"state"`
	Reason string        `json:"reason"`
	// Redo is a step retry runs again.
	Redo string `json:"redo,omitempty"`
}

// FinalGate is the program's last check.
type FinalGate struct {
	Passed    bool      `json:"passed"`
	Commit    string    `json:"commit"`
	TargetTip string    `json:"target_tip"`
	At        time.Time `json:"at"`
}
