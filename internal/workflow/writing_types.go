package workflow

// Types of the scientific-writing kind ("Writing publication"): its roles
// and phases, the registers and rules every agent of the workflow works
// from, the reports they write and the programmatic checks. The registers
// help the agents find their way; they are not evidence: a claim is checked
// against its source, never against its register entry.

// Roles of a writing workflow besides the lead (the architect and writer,
// later the integrator) and the peers (the three reviewers).
const (
	RoleEvidence  Role = "evidence"  // builds the source and claim registers
	RoleValidator Role = "validator" // checks the final text in a fresh session
)

// Phases of a writing workflow. The lead's intake and the evidence run in
// parallel in PhaseEvidence; the reviewers and the programmatic checks in
// PhaseReview; the lead integrates in PhaseIntegrate.
const (
	PhaseIntake   Phase = "intake"
	PhaseEvidence Phase = "evidence"
	PhaseDraft    Phase = "draft"
	PhaseValidate Phase = "validate"
)

// Files of a writing workflow, under <Root>/<workflow>/writing/.
const (
	WritingRegistersFile = "registers.json" // sources, claims, links, gaps
	WritingRulesFile     = "rules.json"     // the rules as the lead read them at intake
	// WritingRulesIntakeFile is the rules as the intake was accepted with
	// them: what the checks and the gate apply.
	WritingRulesIntakeFile = "rules.intake.json"
	WritingBriefFile       = "brief.json" // document type, language, audience, ...
)

// Claim types and statuses.
const (
	ClaimOwnResult      = "own_result"
	ClaimLiterature     = "literature"
	ClaimInference      = "inference"
	ClaimInterpretation = "interpretation"
	ClaimHypothesis     = "hypothesis"

	ClaimVerified      = "verified"       // the cited passage says it, within the stated conditions
	ClaimPartial       = "partial"        // the source supports part of it, or under narrower conditions
	ClaimUnverified    = "unverified"     // not checked: the source could not be read, or nobody looked
	ClaimContradicted  = "contradicted"   // the source says otherwise
	ClaimMissingSource = "missing_source" // no source or result supports it
)

// SourceEntry is one source: a paper, a dataset, an experiment record, a
// file of the project.
type SourceEntry struct {
	ID       string `json:"id"`             // S1, S2, ...
	Kind     string `json:"kind"`           // paper, book, standard, dataset, experiment, file, web, other
	Citation string `json:"citation"`       // as in the bibliography
	Key      string `json:"key,omitempty"`  // bibliography key, such as the BibTeX key
	Origin   string `json:"origin"`         // where it is: a project file, a DOI, a URL
	Read     bool   `json:"read"`           // the agent read the relevant part itself
	Note     string `json:"note,omitempty"` // why it could not be read, and the like
}

// ClaimEvidence ties a claim to the exact place in a source.
type ClaimEvidence struct {
	SourceID string `json:"source_id"`
	Locator  string `json:"locator"`         // page, section, table, file:line, run id
	Quote    string `json:"quote,omitempty"` // the passage or value
	Supports string `json:"supports"`        // full, partial or contradicts
}

// ClaimEntry is one significant claim of the text.
type ClaimEntry struct {
	ID         string          `json:"id"`   // C1, C2, ...
	Type       string          `json:"type"` // own_result, literature, inference, interpretation, hypothesis
	Statement  string          `json:"statement"`
	Evidence   []ClaimEvidence `json:"evidence"`
	Conditions string          `json:"conditions,omitempty"` // sample, setting, assumptions, baseline
	Limits     string          `json:"limits,omitempty"`
	Status     string          `json:"status"`             // verified, partial, unverified, contradicted, missing_source
	Location   string          `json:"location,omitempty"` // where the text states it; "" when it does not (yet)
}

// LinkEntry is one chain from an aim of the work to what it contributes.
type LinkEntry struct {
	ID         string   `json:"id"` // L1, L2, ...
	Aim        string   `json:"aim"`
	Method     string   `json:"method"`
	Result     string   `json:"result"`
	Claims     []string `json:"claims"` // the claims that carry it
	Conclusion string   `json:"conclusion"`
}

// Registers is the shared navigation of a writing workflow.
type Registers struct {
	SchemaVersion int           `json:"schema_version"`
	Sources       []SourceEntry `json:"sources"`
	Claims        []ClaimEntry  `json:"claims"`
	Links         []LinkEntry   `json:"links"`
	// Gaps is what the materials do not settle: missing results, sources
	// that could not be read, numbers without a record.
	Gaps []string `json:"gaps"`
}

// Rule is one rule the text must follow. A hard rule is never weakened by
// an agent; a conflict is reported for the user to decide.
type Rule struct {
	ID    string `json:"id"`
	Level string `json:"level"` // hard or soft
	Scope string `json:"scope"` // where it applies: "all", a section, "terms", ...
	Text  string `json:"text"`
	// Forbid and Require are regular expressions (Go syntax) the text in
	// scope must not and must match, when a rule can be checked by a
	// program at all.
	Forbid  []string `json:"forbid,omitempty"`
	Require []string `json:"require,omitempty"`
}

// Term is a term of the text and the variants it replaces.
type Term struct {
	Use   string   `json:"use"`
	Avoid []string `json:"avoid"`
}

// RuleConflict is two rules, or a rule and the evidence, that cannot both
// hold.
type RuleConflict struct {
	Rules    []string `json:"rules"`
	Issue    string   `json:"issue"`
	Decision string   `json:"decision"` // what the user has to decide
}

// Rules is the rule set of a writing workflow, written by the lead at
// intake and frozen after it.
type Rules struct {
	SchemaVersion int            `json:"schema_version"`
	Rules         []Rule         `json:"rules"`
	Terms         []Term         `json:"terms,omitempty"`
	Conflicts     []RuleConflict `json:"conflicts,omitempty"`
}

// Brief is the task as the lead read it at intake.
type Brief struct {
	DocType  string `json:"doc_type"` // article, thesis chapter, abstract, ...
	Language string `json:"language"`
	Audience string `json:"audience"`
	Topic    string `json:"topic"`
	Aim      string `json:"aim"`
	Size     string `json:"size"`
	Mode     string `json:"mode"` // new or edit
}

// IntakeReport is the lead's first step.
type IntakeReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"` // intake
	WorkflowID    string `json:"workflow_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done or blocked
	Summary       string `json:"summary"`
	Brief         Brief  `json:"brief"`
	// Missing lists inputs the work needs and does not have.
	Missing []string `json:"missing"`
}

// WritingFinding is one remark of a reviewer or the validator. Severity
// (how much it matters) and Confidence (how sure the evidence is) are
// separate.
type WritingFinding struct {
	ID             string `json:"id"`
	Location       string `json:"location"`
	Category       string `json:"category"` // science, method, number, citation, novelty, overclaim, underclaim, clarity, coherence, terminology, repetition, rule, register
	Severity       string `json:"severity"` // critical, major or minor
	ClaimID        string `json:"claim_id,omitempty"`
	RuleID         string `json:"rule_id,omitempty"`
	Evidence       string `json:"evidence"`
	Explanation    string `json:"explanation"`
	ProposedChange string `json:"proposed_change"`
	Confidence     string `json:"confidence"` // high, medium or low
	// Fix is, from the validator, what closes it: "text" (an edit),
	// "evidence" (material the workflow does not have) or "decision" (the
	// user's choice).
	Fix string `json:"fix,omitempty"`
}

// Severities of a writing finding.
const (
	SeverityCritical = "critical"
	SeverityMajor    = "major"
	SeverityMinor    = "minor"
)

// Significant reports whether a finding has to be dealt with before the
// text counts as done.
func (f WritingFinding) Significant() bool {
	return f.Severity == SeverityCritical || f.Severity == SeverityMajor
}

// WritingReviewReport is what each reviewer writes.
type WritingReviewReport struct {
	SchemaVersion int              `json:"schema_version"`
	ReportType    string           `json:"report_type"` // writing_review
	WorkflowID    string           `json:"workflow_id"`
	AttemptID     string           `json:"attempt_id"`
	Status        string           `json:"status"` // done, incomplete or blocked
	Summary       string           `json:"summary"`
	Coverage      Coverage         `json:"coverage"`
	Findings      []WritingFinding `json:"findings"`
}

// Decision is the integrator's ruling on one remark.
type Decision struct {
	Ref    string `json:"ref"`    // R1-F2 (reviewer and finding), V1-F3 (validation), or a check id
	Status string `json:"status"` // accepted, rejected or unresolved
	Reason string `json:"reason"`
}

// IntegrationReport is the lead's integration step.
type IntegrationReport struct {
	SchemaVersion int        `json:"schema_version"`
	ReportType    string     `json:"report_type"` // integration
	WorkflowID    string     `json:"workflow_id"`
	AttemptID     string     `json:"attempt_id"`
	Status        string     `json:"status"` // done or blocked
	Summary       string     `json:"summary"`
	Decisions     []Decision `json:"decisions"`
	// DecisionsNeeded are the user's decisions the text waits for.
	DecisionsNeeded []string `json:"decisions_needed"`
	// Commit is the version the step leaves: the head of the workflow's
	// branch, the previous version when nothing was accepted.
	Commit string `json:"commit"`
}

// DraftReport closes the lead's draft: the first version of the text.
type DraftReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"` // draft
	WorkflowID    string `json:"workflow_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done or blocked
	Summary       string `json:"summary"`
	Commit        string `json:"commit"`
}

// ValidationReport is the final validator's verdict on one version.
type ValidationReport struct {
	SchemaVersion int              `json:"schema_version"`
	ReportType    string           `json:"report_type"` // validation
	WorkflowID    string           `json:"workflow_id"`
	AttemptID     string           `json:"attempt_id"`
	Status        string           `json:"status"`  // done, incomplete or blocked
	Verdict       string           `json:"verdict"` // pass or fail
	Summary       string           `json:"summary"`
	Coverage      Coverage         `json:"coverage"`
	Findings      []WritingFinding `json:"findings"`
	// Consistency is the check of aims, methods, results, novelty,
	// abstract and conclusions against each other, where the text has them.
	Consistency string `json:"consistency"`
	// RegisterChecked says the validator went through the whole text for
	// significant claims the register does not have; Unregistered lists
	// them. The register is written by the agents the gate judges, so the
	// gate does not trust it alone.
	RegisterChecked bool     `json:"register_checked"`
	Unregistered    []string `json:"unregistered_claims"`
}

// CheckResult is one programmatic check of the text.
type CheckResult struct {
	ID       string `json:"id"`       // stable: rule:R3, term:<use>, cite:<key>, claim:C4, register:<what>
	Kind     string `json:"kind"`     // rule, term, citation, claim or register
	Status   string `json:"status"`   // pass, fail or skip
	Severity string `json:"severity"` // hard (blocks completion) or soft
	Location string `json:"location,omitempty"`
	Detail   string `json:"detail"`
}

// CheckReport is the programmatic checks of one version of the text.
type CheckReport struct {
	SchemaVersion int           `json:"schema_version"`
	Manuscript    string        `json:"manuscript"` // path in the repository
	Commit        string        `json:"commit"`     // the version checked
	Checks        []CheckResult `json:"checks"`
}

// Failed returns the failed checks of a severity ("" for all).
func (r CheckReport) Failed(severity string) []CheckResult {
	var out []CheckResult
	for _, c := range r.Checks {
		if c.Status == "fail" && (severity == "" || c.Severity == severity) {
			out = append(out, c)
		}
	}
	return out
}

// WritingCheckInput is what the programmatic checks read. Bibliography is
// the set of keys in the project's bibliography files; nil means the
// project has none, so citations are not checked.
type WritingCheckInput struct {
	Manuscript   string // path in the repository, for locations
	Commit       string
	Text         string
	Rules        Rules
	Registers    Registers
	Bibliography map[string]bool
}

// Outcomes of a writing workflow: why it ended, recorded in result.json and
// the workflow's reason.
const (
	OutcomeCompleted       = "completed"            // the checks passed; no known significant problem is left
	OutcomeEvidenceGaps    = "evidence_gaps"        // a significant problem needs material the workflow does not have
	OutcomeRuleConflict    = "rule_conflict"        // rules contradict each other or the evidence
	OutcomeNeedsDecisions  = "needs_decisions"      // the text waits for the user's decisions
	OutcomeRoundsExhausted = "fix_rounds_exhausted" // fixable problems remain after the last round
)
