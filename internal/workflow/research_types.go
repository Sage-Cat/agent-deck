package workflow

import (
	"fmt"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/readcmd"
)

// Types of the research kind: its roles and phases, the depth presets and
// budget, the frozen input, the reports every agent writes and the shared
// evidence model the controller keeps. The controller owns the evidence:
// agents report what they found, and only the controller writes it into
// the ledger, from the newest finished attempt of each job.

// Roles of a research workflow besides the lead.
const (
	RoleResearcher  Role = "researcher"  // one research job, in its own session
	RoleAnalyst     Role = "analyst"     // gaps and contradictions after a wave
	RoleSynthesizer Role = "synthesizer" // writes the answer
	RoleAuditor     Role = "auditor"     // checks one version of the answer, always in a fresh session
)

// Phases of a research workflow. The lead plans (PhasePlan), the jobs of a
// wave run in PhaseExplore, the analyst in PhaseAnalyze, the lead decides
// on the next wave or the synthesis in PhaseDirect.
const (
	PhaseExplore    Phase = "explore"
	PhaseAnalyze    Phase = "analyze"
	PhaseDirect     Phase = "direct"
	PhaseSynthesize Phase = "synthesize"
	PhaseAudit      Phase = "audit"
)

// Depth presets.
const (
	DepthQuick      = "quick"
	DepthDeep       = "deep"
	DepthExhaustive = "exhaustive"
)

// ResearchBudget bounds one research workflow. Every limit is an upper
// bound: the lead may finish earlier.
type ResearchBudget struct {
	// MaxWaves is how many waves of research jobs may run, the first,
	// independent exploration included.
	MaxWaves int `json:"max_waves"`
	// MaxParallel is how many researchers run at once. A wave may have
	// more jobs: those past it wait their turn and run as others end.
	MaxParallel int `json:"max_parallel"`
	// MaxJobs is how many research jobs the workflow may run in all.
	// Planning, analysis, synthesis and the audit are not jobs.
	MaxJobs int `json:"max_jobs"`
	// MaxRevisions is how many times the answer may be revised after a
	// failed audit; every revision is audited again.
	MaxRevisions int `json:"max_revisions"`
	// MaxSteps is how many agent steps the workflow may take in all. A
	// new wave starts only while the steps for the synthesis and every
	// audit round stay in reserve.
	MaxSteps int `json:"max_steps"`
}

// Limits of what a budget may be set to.
const (
	maxResearchWaves     = 10
	maxResearchParallel  = 12
	maxResearchJobs      = 64
	maxResearchRevisions = 5
	maxResearchSteps     = 300
)

// DepthBudget is the budget of a depth preset.
func DepthBudget(depth string) (ResearchBudget, bool) {
	switch depth {
	case DepthQuick:
		return ResearchBudget{MaxWaves: 1, MaxParallel: 2, MaxJobs: 2, MaxRevisions: 2, MaxSteps: 14}, true
	case DepthDeep:
		return ResearchBudget{MaxWaves: 2, MaxParallel: 4, MaxJobs: 8, MaxRevisions: 2, MaxSteps: 28}, true
	case DepthExhaustive:
		return ResearchBudget{MaxWaves: 4, MaxParallel: 6, MaxJobs: 16, MaxRevisions: 2, MaxSteps: 48}, true
	}
	return ResearchBudget{}, false
}

// reserve is how many steps the synthesis and every audit round need.
func (b ResearchBudget) reserve() int { return 2 * (b.MaxRevisions + 1) }

// validate checks a budget's limits.
func (b ResearchBudget) validate() error {
	for _, l := range []struct {
		name     string
		v, lo, h int
	}{
		{"max waves", b.MaxWaves, 1, maxResearchWaves},
		{"max parallel researchers", b.MaxParallel, 1, maxResearchParallel},
		{"max research jobs", b.MaxJobs, 1, maxResearchJobs},
		{"max revisions", b.MaxRevisions, 0, maxResearchRevisions},
		{"max steps", b.MaxSteps, 1, maxResearchSteps},
	} {
		if l.v < l.lo || l.v > l.h {
			return fmt.Errorf("research %s %d is outside %d..%d", l.name, l.v, l.lo, l.h)
		}
	}
	// The plan, one job, the analysis, the lead's decision, then the
	// synthesis and every audit round.
	if need := 4 + b.reserve(); b.MaxSteps < need {
		return fmt.Errorf("research max steps %d leaves no room for one job, the synthesis and its audits: give at least %d", b.MaxSteps, need)
	}
	return nil
}

// ResearchOptions is what the user gives a research workflow besides the
// question (CreateOptions.Goal). Everything is optional.
type ResearchOptions struct {
	Depth   string // quick, deep or exhaustive; "" is deep
	Context string // additional context and instructions
	// Sources the user names: repositories, local directories and
	// documents, URLs, issues/merge requests/CI jobs, and the machines and
	// devices the research may inspect.
	Repos, Paths, URLs, Tickets, Hosts []string
	Period                             string // time period and software versions
	Restrict                           string // source restrictions
	Format                             string // desired output format
	Language                           string // output language; "" is the question's
	// AllowChanges authorizes state-changing operations (experiments,
	// configuration changes, restarts, flashing) and says on what: when it
	// names some of Hosts, it covers only those; "" is read only.
	AllowChanges string
	// Limits override the depth's; zero keeps it.
	MaxWaves, MaxParallel, MaxJobs, MaxRevisions, MaxSteps int
}

// ResearchRepo is a repository the user named, with the revision it was
// at when the workflow was created.
type ResearchRepo struct {
	Path     string `json:"path"`
	Revision string `json:"revision,omitempty"` // "" when it is not a git repository
	Branch   string `json:"branch,omitempty"`
}

// ResearchSpec is the frozen input of a research workflow (TaskSpec.Research).
type ResearchSpec struct {
	// Question is the user's question, verbatim.
	Question     string         `json:"question"`
	Context      string         `json:"context,omitempty"`
	Depth        string         `json:"depth"`
	Budget       ResearchBudget `json:"budget"`
	Directory    string         `json:"directory"` // where it was created from; read only
	Repos        []ResearchRepo `json:"repos,omitempty"`
	Paths        []string       `json:"paths,omitempty"`
	URLs         []string       `json:"urls,omitempty"`
	Tickets      []string       `json:"tickets,omitempty"`
	Hosts        []string       `json:"hosts,omitempty"`
	Period       string         `json:"period,omitempty"`
	Restrict     string         `json:"restrict,omitempty"`
	Format       string         `json:"format,omitempty"`
	Language     string         `json:"language,omitempty"`
	AllowChanges string         `json:"allow_changes,omitempty"`
	// ReadAccess are the commands that read remote sources for it, nil when
	// none were configured when it was created.
	ReadAccess *readcmd.Access `json:"read_access,omitempty"`
}

// --- reports ----------------------------------------------------------------

// Subquestion is one part of the question the answer needs.
type Subquestion struct {
	ID        string `json:"id"` // Q1, Q2, ...
	Text      string `json:"text"`
	Mandatory bool   `json:"mandatory"`
}

// PlanHypothesis is one possible answer and what would contradict it.
type PlanHypothesis struct {
	ID            string `json:"id"` // H1, H2, ...
	Statement     string `json:"statement"`
	Disconfirming string `json:"disconfirming"`
}

// JobRequest is one research job the lead asks for.
type JobRequest struct {
	Role     string   `json:"role"`     // web, internal, code or runtime
	Question string   `json:"question"` // the exact question to investigate
	Scope    string   `json:"scope,omitempty"`
	Sources  []string `json:"sources"` // the sources it may use
	// Subquestions are the ids of the subquestions it serves.
	Subquestions []string `json:"subquestions,omitempty"`
	// A targeted job (after the first wave) says what triggered it, why
	// it matters to the answer and what would resolve it, and may get
	// evidence of earlier waves.
	Trigger  string   `json:"trigger,omitempty"`
	Why      string   `json:"why,omitempty"`
	Resolves string   `json:"resolves,omitempty"`
	Inputs   []string `json:"inputs,omitempty"` // evidence ids
	// Changed says, for a job that repeats an earlier one, what changed in
	// the method or the evidence; a repeat without it is refused.
	Changed string `json:"changed,omitempty"`
	// A runtime job names its targets, which must be machines or devices
	// the user named; Active marks one that changes their state and needs
	// the user's authorization.
	Targets []string `json:"targets,omitempty"`
	Active  bool     `json:"active,omitempty"`
}

// ResearchPlanReport is the lead's first step.
type ResearchPlanReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"` // research_plan
	WorkflowID    string `json:"workflow_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done or blocked
	Summary       string `json:"summary"`
	// Question is the user's question, verbatim.
	Question     string           `json:"question"`
	Need         string           `json:"need"`     // the information the user actually needs
	Language     string           `json:"language"` // of the answer
	Subquestions []Subquestion    `json:"subquestions"`
	Terms        []string         `json:"terms"` // terminology and alternative search terms
	Hypotheses   []PlanHypothesis `json:"hypotheses"`
	// Criteria are the comparison criteria of a comparative question, or
	// the observations that tell competing explanations apart.
	Criteria   []string     `json:"criteria"`
	Sources    []string     `json:"sources"`    // sources and tools found available
	Completion []string     `json:"completion"` // completion criteria
	Limits     string       `json:"limits"`     // the limits it sets itself, within the budget
	Jobs       []JobRequest `json:"jobs"`       // the first wave
}

// FoundSource is one source a researcher used or tried.
type FoundSource struct {
	Ref     string `json:"ref"`     // the researcher's own id: s1, s2, ...
	Kind    string `json:"kind"`    // web, paper, standard, doc, repo, commit, issue, mr, ci, chat, file, host, other
	Title   string `json:"title"`   // what it is
	Locator string `json:"locator"` // URL, DOI, path, repo@revision:path, host
	// Primary is the original this source repeats (a URL, DOI or path),
	// "" when it is an original itself.
	Primary  string `json:"primary,omitempty"`
	Boundary string `json:"boundary"` // internal or external
	Access   string `json:"access"`   // read, unavailable, denied or not_configured
	Revision string `json:"revision,omitempty"`
	// Published is the date or version of the source; Status its standing:
	// for a paper peer_reviewed, preprint, retracted; for an internal record
	// proposal, discussion, decision, implemented or deployed.
	Published string `json:"published,omitempty"`
	Status    string `json:"status,omitempty"`
	DOI       string `json:"doi,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Observation is one thing a source shows, without interpretation.
type Observation struct {
	Ref       string `json:"ref"` // o1, o2, ...
	Source    string `json:"source"`
	Locator   string `json:"locator"` // page, section, file:line, log line
	Excerpt   string `json:"excerpt,omitempty"`
	Statement string `json:"statement"`
	// Observed is when (RFC 3339); Version the software, firmware or
	// revision; Target the machine or device; Command what was run; all
	// required for a runtime observation.
	Observed   string `json:"observed,omitempty"`
	Version    string `json:"version,omitempty"`
	Target     string `json:"target,omitempty"`
	Command    string `json:"command,omitempty"`
	Conditions string `json:"conditions,omitempty"` // setting, dataset, metrics, configuration
	Limits     string `json:"limits,omitempty"`
}

// Interpretation is what a researcher reads into its observations.
type Interpretation struct {
	Ref          string   `json:"ref"`
	Statement    string   `json:"statement"`
	Observations []string `json:"observations"`
	Limits       string   `json:"limits,omitempty"`
}

// Search is one search and how it went.
type Search struct {
	Query   string `json:"query"`
	Where   string `json:"where"`
	Outcome string `json:"outcome"` // results, no_results, unavailable, denied or not_configured
	Note    string `json:"note,omitempty"`
}

// FindingsReport is what a researcher writes.
type FindingsReport struct {
	SchemaVersion   int              `json:"schema_version"`
	ReportType      string           `json:"report_type"` // research_findings
	WorkflowID      string           `json:"workflow_id"`
	AttemptID       string           `json:"attempt_id"`
	Status          string           `json:"status"` // done, incomplete or blocked
	Summary         string           `json:"summary"`
	Sources         []FoundSource    `json:"sources"`
	Observations    []Observation    `json:"observations"`
	Interpretations []Interpretation `json:"interpretations"`
	Searches        []Search         `json:"searches"`
	Limitations     []string         `json:"limitations"`
	Alternatives    []string         `json:"alternatives"` // alternative explanations
	Unresolved      []string         `json:"unresolved"`
}

// ResearchGap is one thing the analyst finds missing or wrong.
type ResearchGap struct {
	ID string `json:"id"` // G1, G2, ...
	// Kind: missing, unanswered, unsupported, alternative, history,
	// version, assumption or source.
	Kind        string      `json:"kind"`
	Statement   string      `json:"statement"`
	Evidence    []string    `json:"evidence,omitempty"`
	Significant bool        `json:"significant"`
	Proposal    *JobRequest `json:"proposal,omitempty"` // the job that would settle it
}

// Contradiction is evidence that disagrees.
type Contradiction struct {
	ID          string   `json:"id"` // X1, X2, ...
	Statement   string   `json:"statement"`
	Evidence    []string `json:"evidence"`
	Status      string   `json:"status"` // unresolved or explained
	Explanation string   `json:"explanation,omitempty"`
	Significant bool     `json:"significant"`
}

// QuestionCoverage is how far a subquestion is answered.
type QuestionCoverage struct {
	Subquestion string   `json:"subquestion"`
	Status      string   `json:"status"` // answered, partial or unanswered
	Claims      []string `json:"claims,omitempty"`
	Note        string   `json:"note,omitempty"`
}

// GapsReport is what the analyst writes after a wave.
type GapsReport struct {
	SchemaVersion  int                `json:"schema_version"`
	ReportType     string             `json:"report_type"` // research_gaps
	WorkflowID     string             `json:"workflow_id"`
	AttemptID      string             `json:"attempt_id"`
	Status         string             `json:"status"` // done or blocked
	Summary        string             `json:"summary"`
	Gaps           []ResearchGap      `json:"gaps"`
	Contradictions []Contradiction    `json:"contradictions"`
	Coverage       []QuestionCoverage `json:"coverage"`
}

// Lead decisions after a wave or a failed audit.
const (
	DecisionResearch   = "research"
	DecisionSynthesize = "synthesize"
)

// Why research stopped.
const (
	StopCriteriaMet       = "criteria_met"            // the completion criteria are satisfied
	StopDiminishing       = "diminishing_returns"     // more research is unlikely to change the answer
	StopSourcesExhausted  = "sources_exhausted"       // the relevant sources are used up
	StopUnavailable       = "information_unavailable" // what is needed cannot be reached
	StopBudget            = "budget_exhausted"        // waves, jobs or steps are used up
	StopAuditRounds       = "audit_rounds_exhausted"  // the audit still fails after the last revision
	stopReasonsByTheLeads = StopCriteriaMet + " " + StopDiminishing + " " + StopSourcesExhausted + " " + StopUnavailable + " " + StopBudget
)

// DirectionReport is the lead's decision after a wave.
type DirectionReport struct {
	SchemaVersion int          `json:"schema_version"`
	ReportType    string       `json:"report_type"` // research_direction
	WorkflowID    string       `json:"workflow_id"`
	AttemptID     string       `json:"attempt_id"`
	Status        string       `json:"status"`   // done or blocked
	Summary       string       `json:"summary"`  // what the research knows now
	Decision      string       `json:"decision"` // research or synthesize
	Jobs          []JobRequest `json:"jobs"`
	Stop          string       `json:"stop,omitempty"` // with synthesize: why research stops
	StopDetail    string       `json:"stop_detail,omitempty"`
}

// Claim classes. There is no numerical confidence: a claim's basis says
// how strong and how limited its evidence is.
const (
	ClassConfirmed    = "confirmed"
	ClassLikely       = "likely"
	ClassHypothesis   = "hypothesis"
	ClassContradicted = "contradicted"
	ClassUnknown      = "unknown"
)

// Claim is one statement of the answer.
type Claim struct {
	ID          string   `json:"id"` // C1, C2, ...
	Statement   string   `json:"statement"`
	Class       string   `json:"class"`
	Supports    []string `json:"supports"`    // evidence ids
	Contradicts []string `json:"contradicts"` // evidence ids
	// Basis explains the class: the strength and the limits of the
	// evidence.
	Basis        string   `json:"basis"`
	Subquestions []string `json:"subquestions,omitempty"`
	// Independent is filled in by the controller: how many distinct
	// original sources support the claim.
	Independent int `json:"independent"`
}

// HypothesisStatus is where a planned hypothesis ended.
type HypothesisStatus struct {
	ID     string   `json:"id"`
	Class  string   `json:"class"` // a claim class
	Claims []string `json:"claims,omitempty"`
	Note   string   `json:"note,omitempty"`
}

// OpenQuestion is what the research could not settle.
type OpenQuestion struct {
	ID         string `json:"id"` // O1, O2, ...
	Question   string `json:"question"`
	Why        string `json:"why,omitempty"`
	NextAction string `json:"next_action,omitempty"`
}

// Research outcomes: how far the question is answered. They say nothing
// about how the workflow ran.
const (
	OutcomeAnswered     = "answered"
	OutcomePartial      = "partial"
	OutcomeInconclusive = "inconclusive"
)

// SynthesisReport closes the synthesis of one version of the answer.
type SynthesisReport struct {
	SchemaVersion  int                `json:"schema_version"`
	ReportType     string             `json:"report_type"` // research_synthesis
	WorkflowID     string             `json:"workflow_id"`
	AttemptID      string             `json:"attempt_id"`
	Status         string             `json:"status"` // done or blocked
	Summary        string             `json:"summary"`
	Outcome        string             `json:"outcome"` // answered, partial or inconclusive
	Language       string             `json:"language"`
	Claims         []Claim            `json:"claims"`
	Hypotheses     []HypothesisStatus `json:"hypotheses"`
	Contradictions []Contradiction    `json:"contradictions"`
	Open           []OpenQuestion     `json:"open"`
	Coverage       []QuestionCoverage `json:"coverage"`
}

// AuditFinding is one problem the auditor found with a claim.
type AuditFinding struct {
	ID    string `json:"id"`    // A1, A2, ...
	Claim string `json:"claim"` // a claim id, or "report" for the answer as a whole
	// Problem: unsupported, misquoted, number, citation, history,
	// causal, overclaim, counterevidence, alternative, wording or outcome.
	Problem  string `json:"problem"`
	Detail   string `json:"detail"`
	Evidence string `json:"evidence,omitempty"`
	// Fix is what closes it: synthesis (wording or interpretation) or
	// research (missing evidence).
	Fix         string `json:"fix"`
	Significant bool   `json:"significant"`
}

// Audit verdicts.
const (
	AuditPass = "pass"
	AuditFail = "fail"
)

// AuditReport is the auditor's verdict on one version of the answer.
type AuditReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"` // research_audit
	WorkflowID    string `json:"workflow_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done, incomplete or blocked
	Summary       string `json:"summary"`
	Verdict       string `json:"verdict"` // pass or fail
	// ReportSHA256 is the hash of the version it audited.
	ReportSHA256 string         `json:"report_sha256"`
	Checked      []string       `json:"checked"`  // claim ids it verified itself
	Reopened     []string       `json:"reopened"` // sources it opened again
	Findings     []AuditFinding `json:"findings"`
}

// Passed reports whether the audit verifies its version.
func (r AuditReport) Passed() bool {
	if r.Status != "done" || r.Verdict != AuditPass {
		return false
	}
	for _, f := range r.Findings {
		if f.Significant {
			return false
		}
	}
	return true
}

// --- vocabularies -----------------------------------------------------------

var (
	researcherRoles = []string{ResearchWeb, ResearchInternal, ResearchCode, ResearchRuntime}
	sourceKinds     = words("web paper standard doc repo commit issue mr ci chat file host other")
	sourceAccess    = words("read unavailable denied not_configured")
	searchOutcomes  = words("results no_results unavailable denied not_configured")
	gapKinds        = words("missing unanswered unsupported alternative history version assumption source")
	claimClasses    = words("confirmed likely hypothesis contradicted unknown")
	coverageStates  = words("answered partial unanswered")
	auditProblems   = words("unsupported misquoted number citation history causal overclaim counterevidence alternative wording outcome")
	stopReasons     = words(stopReasonsByTheLeads)
)

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// isResearcherRole reports whether r names a researcher role.
func isResearcherRole(r string) bool {
	for _, x := range researcherRoles {
		if x == r {
			return true
		}
	}
	return false
}
