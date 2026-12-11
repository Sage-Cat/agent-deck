package workflow

import (
	"fmt"
	"strings"
)

// Kind is one built-in workflow: a fixed set of agents with fixed roles.
// The user picks a kind and gives only the task; nothing in a kind is
// configurable. Every kind has exactly one lead, the controller agent whose
// session is the parent of every other session of the workflow.
type Kind struct {
	ID      string
	Title   string
	Summary string
	// Price is a rough cost of one run at list API prices; subscription
	// use is not billed this way, so it is a comparison, not a quote.
	Price string
	// Family is what the kind does, and so how the controller runs it.
	Family Family
	// Needs is what the kind needs before it can start.
	Needs Requirements
	Lead  Slot
	Peers []Slot
	// Probe runs targeted checks when the lead asks for them, at most once.
	Probe Slot
	// A writing kind: Evidence builds the registers first; the Peers
	// review one fixed version in parallel; a fresh Validator checks every
	// version the lead finishes.
	Evidence  Slot
	Validator Slot
	// A research kind: the Peers are the researcher roles the lead may
	// give jobs to; the Analyst looks for gaps and contradictions after
	// every wave; the Synthesizer writes the answer; a fresh Auditor
	// checks every version of it.
	Analyst     Slot
	Synthesizer Slot
	Auditor     Slot
	// A refactoring kind: the Peers review every cycle independently; the
	// Tester (also one of the Peers) writes the test plan; a fresh Auditor
	// audits the integrated candidate; the Hardware engineer prepares the
	// device tests when the user requires them.
	Tester   Slot
	Hardware Slot
}

// Family is what a built-in workflow does. It is stated for every kind:
// a kind is never a review only because it is nothing else.
type Family string

const (
	// FamilyReview judges a subject and writes result.md.
	FamilyReview Family = "review"
	// FamilyCode implements a change: the lead writes it on the workflow's
	// branch and gets every fix request as a new message; the verifier and
	// the reviewer are its sub-sessions; the result is a local integration
	// commit.
	FamilyCode Family = "code"
	// FamilyWriting writes or edits a text on the workflow's branch: the
	// lead writes and later integrates it.
	FamilyWriting Family = "writing"
	// FamilyResearch answers a question with evidence and writes
	// result.md. It needs neither a repository nor a target.
	FamilyResearch Family = "research"
	// FamilyRefactoring restructures an existing system under a frozen
	// acceptance contract: a persistent lead writes the change, the
	// program runs a baseline and at least three review-repair-verification
	// cycles of several independent reviewers, integrates the candidate,
	// has a fresh auditor check it and runs the full and device suites.
	// The result is a local integration commit with its evidence.
	FamilyRefactoring Family = "refactoring"
)

// Requirements are what a kind needs before it can run.
type Requirements struct {
	// Git: it works on commits of a git repository and refuses a
	// directory outside one.
	Git bool `json:"git"`
	// Target: it takes what it works on as the target (the subject of a
	// review, the branch a change is for, the manuscript).
	Target bool `json:"target"`
	// Checks: its result must pass at least one verification command.
	Checks bool `json:"checks"`
	// Commit: its result is a commit on a workflow branch.
	Commit bool `json:"commit"`
}

// Slot is one agent of a kind.
type Slot struct {
	Label      string // short name in session titles: sol, sonnet, opus, astra
	Assignment Assignment
	// Name is a research role's name, which is its identity: several
	// roles may run the same model with the same account and effort.
	Name string
	// Focus is the reviewer's extra focus on top of the shared checklist.
	Focus string
	// Duty names a writing reviewer's prompt: science, claims or editing.
	Duty string
	// OwnAccount marks an agent that runs on the account named for it in
	// [workflow.accounts.<kind>] (by label), never on a default: without
	// one the workflow refuses to start.
	OwnAccount bool
}

// Model ids of the built-in kinds. An empty account means the tool's
// default account slot from config.toml.
var (
	agentSol    = Assignment{Tool: "codex", Model: "gpt-6.2-sol", Effort: "xhigh"}
	agentAstra  = Assignment{Tool: "codex", Model: "gpt-6.2-astra", Effort: "xhigh"}
	agentSonnet = Assignment{Tool: "claude", Model: "claude-sonnet-5-5", Effort: "xhigh"}
	agentOpus   = Assignment{Tool: "claude", Model: "claude-opus-5-5", Effort: "xhigh"}
)

// Duties of the writing reviewers.
const (
	DutyScience = "science" // scientific correctness, method, numbers, citations, novelty, missed problems
	DutyClaims  = "claims"  // overclaiming and needless weakening
	DutyEditing = "editing" // readability, coherence, terms, repetition, the rules
)

const (
	focusLifecycle = "states, the order of events, object lifetime, resource cleanup and repeated calls"
	focusContracts = "contracts between components, assumptions about the environment, failures, recovery, and whether it meets the real need"
)

// Kind ids.
const (
	KindReview     = "review"
	KindReviewDeep = "review-deep"
	KindCode       = "code"
	KindWriting    = "scientific-writing"
	KindResearch   = "research"
	// KindRefactoring is the built-in Refactoring workflow; "refactor" is
	// the older implementation kind with chosen roles and stays as it was.
	KindRefactoring = "refactoring"
)

// Labels of the research roles: the identity of each role, in session
// titles and job records, whatever model it runs.
const (
	ResearchLead        = "lead"
	ResearchWeb         = "web"
	ResearchInternal    = "internal"
	ResearchCode        = "code"
	ResearchRuntime     = "runtime"
	ResearchAnalyst     = "analyst"
	ResearchSynthesizer = "synthesizer"
	ResearchAuditor     = "auditor"
)

// Labels of the refactoring roles: each role's identity in session titles,
// dispatch keys and records, whatever model it runs. Three roles run the
// same model with the same account and effort, so a role is never told by
// its model.
const (
	RefactorLead         = "lead"
	RefactorArchitecture = "architecture"
	RefactorRegression   = "regression"
	RefactorReliability  = "reliability"
	RefactorTests        = "tests"
	RefactorAudit        = "audit"
	RefactorHardware     = "hardware"
)

// Catalog lists the built-in kinds in menu order.
func Catalog() []Kind {
	return []Kind{
		{
			ID:      KindReview,
			Title:   "Review",
			Summary: "Sol and Sonnet review independently; Opus maps the risks first, rules on every finding and writes the report",
			Price:   "~$0.80, +$0.36 with targeted checks",
			Family:  FamilyReview,
			Needs:   Requirements{Git: true, Target: true},
			Lead:    Slot{Label: "opus", Assignment: agentOpus},
			Peers: []Slot{
				{Label: "sol", Assignment: agentSol, Focus: focusLifecycle},
				{Label: "sonnet", Assignment: agentSonnet, Focus: focusContracts},
			},
			Probe: Slot{Label: "astra", Assignment: agentAstra},
		},
		{
			ID:      KindReviewDeep,
			Title:   "Deep review",
			Summary: "for state machines, timers, concurrency and recovery: Sol and Opus review independently; Astra maps the risks, rules and writes the report",
			Price:   "~$1.30, +$0.18 with targeted checks",
			Family:  FamilyReview,
			Needs:   Requirements{Git: true, Target: true},
			Lead:    Slot{Label: "astra", Assignment: agentAstra},
			Peers: []Slot{
				{Label: "sol", Assignment: agentSol, Focus: focusLifecycle},
				{Label: "opus", Assignment: agentOpus, Focus: focusContracts},
			},
			Probe: Slot{Label: "opus", Assignment: agentOpus},
		},
		{
			ID:      KindCode,
			Title:   "Code",
			Summary: "Opus writes the change and fixes what the checks and Sol's review find; the result is a local commit on a workflow branch",
			Price:   "~$1.35, +~$0.60 per fix round",
			Family:  FamilyCode,
			Needs:   Requirements{Git: true, Target: true, Checks: true, Commit: true},
			Lead:    Slot{Label: "opus", Assignment: agentOpus},
			Peers:   []Slot{{Label: "sol", Assignment: agentSol, Focus: "the fit to the requirements, regressions and reachable faulty scenarios"}},
		},
		{
			ID:       KindWriting,
			Title:    "Writing publication",
			Summary:  "an article or thesis chapter: Sol builds the evidence, Opus writes; Astra, Sol and Sonnet review one version in parallel; Opus integrates; a fresh Astra validates",
			Price:    "~$4.00, +~$1.50 per fix round",
			Family:   FamilyWriting,
			Needs:    Requirements{Git: true, Target: true, Commit: true},
			Lead:     Slot{Label: "opus", Assignment: agentOpus, OwnAccount: true},
			Evidence: Slot{Label: "sol", Assignment: agentSol},
			Peers: []Slot{
				{Label: "astra", Assignment: agentAstra, Duty: DutyScience,
					Focus: "scientific correctness, methodology, numbers, citations, novelty and problems nobody raised"},
				{Label: "sol", Assignment: agentSol, Duty: DutyClaims,
					Focus: "overclaiming and needless weakening of what the evidence establishes"},
				{Label: "sonnet", Assignment: agentSonnet, Duty: DutyEditing, OwnAccount: true,
					Focus: "readability, coherence, terminology, repetition and the rules"},
			},
			Validator: Slot{Label: "astra", Assignment: agentAstra},
		},
		{
			ID:      KindResearch,
			Title:   "Research",
			Summary: "answers a question with evidence: Opus plans and directs waves of researchers it picks (web Opus; internal, code and runtime Astra); Astra looks for gaps and contradictions; Opus synthesizes; a fresh Astra audits every claim",
			Price:   "~$2 quick, ~$5 deep, ~$10 exhaustive",
			Family:  FamilyResearch,
			Lead:    Slot{Label: ResearchLead, Name: "research lead", Assignment: agentOpus},
			Peers: []Slot{
				{Label: ResearchWeb, Name: "web and literature research", Assignment: agentOpus,
					Focus: "web search, official documentation, specifications and standards, scientific publications, public repositories, forums, alternative implementations, release notes"},
				{Label: ResearchInternal, Name: "internal research", Assignment: agentAstra,
					Focus: "internal documentation and wiki, issue trackers, merge and pull requests with their reviews, CI pipelines and logs, internal discussions, local notes"},
				{Label: ResearchCode, Name: "code and history research", Assignment: agentAstra,
					Focus: "the current implementation, architecture, branches, tags and releases, commit history, blame, historical diffs, removed and renamed code, reverts and backports"},
				{Label: ResearchRuntime, Name: "runtime research", Assignment: agentAstra,
					Focus: "authorized machines and devices: running versions, build identity, processes and services, configuration, logs, interfaces, events, existing test results"},
			},
			Analyst:     Slot{Label: ResearchAnalyst, Name: "gaps and contradictions", Assignment: agentAstra},
			Synthesizer: Slot{Label: ResearchSynthesizer, Name: "synthesis", Assignment: agentOpus},
			Auditor:     Slot{Label: ResearchAuditor, Name: "evidence audit", Assignment: agentAstra},
		},
		{
			ID:      KindRefactoring,
			Title:   "Refactoring",
			Summary: "restructures or replaces a subsystem from a goal and success criteria: Opus maps the old system and freezes an acceptance contract and a baseline, then writes the change; at least three cycles of independent reviews (architecture Astra, regression Sol, reliability Sonnet, tests Astra) with repairs and checks; a fresh Astra audits the integrated commit before the full and device suites",
			Price:   "estimate ~$12, +~$2.50 per extra cycle",
			Family:  FamilyRefactoring,
			Needs:   Requirements{Git: true, Target: true, Checks: true, Commit: true},
			Lead:    Slot{Label: RefactorLead, Name: "lead and implementer", Assignment: agentOpus},
			Peers: []Slot{
				{Label: RefactorArchitecture, Name: "architecture review", Assignment: agentAstra,
					Focus: "system-wide architecture, invariants, interfaces, dependency direction and boundaries, removed or duplicated functionality, the migration strategy"},
				{Label: RefactorRegression, Name: "regression review", Assignment: agentSol,
					Focus: "old against new behaviour, every caller and consumer, data, configuration and API compatibility, reachable regressions and unauthorised behaviour changes"},
				{Label: RefactorReliability, Name: "reliability review", Assignment: agentSonnet,
					Focus: "concurrency, ordering, lifecycle and resource ownership, errors, timeouts, cancellation, restart and recovery, repeated calls, performance risks"},
				{Label: RefactorTests, Name: "test engineering", Assignment: agentAstra,
					Focus: "test integrity: omitted, weakened or deleted tests, changed expected values, coverage of every criterion, characterization and differential tests, test sensitivity"},
			},
			Tester:   Slot{Label: RefactorTests, Name: "test engineering", Assignment: agentAstra},
			Auditor:  Slot{Label: RefactorAudit, Name: "final audit", Assignment: agentAstra},
			Hardware: Slot{Label: RefactorHardware, Name: "hardware tests", Assignment: agentSol},
		},
	}
}

// LookupKind returns the built-in kind with this id.
func LookupKind(id string) (Kind, bool) {
	for _, k := range Catalog() {
		if k.ID == id {
			return k, true
		}
	}
	return Kind{}, false
}

// IsCatalogKind reports whether a task kind is a built-in catalog kind
// rather than one of the implementation kinds (feature, bugfix, ...).
func IsCatalogKind(id string) bool {
	_, ok := LookupKind(id)
	return ok
}

// familyOf is the family of a built-in kind, "" for any other task kind.
func familyOf(id string) Family {
	if k, ok := LookupKind(id); ok {
		return k.Family
	}
	return ""
}

// IsReviewKind reports whether a task kind is a built-in review workflow,
// one whose result is a report file rather than a commit.
func IsReviewKind(id string) bool { return familyOf(id) == FamilyReview }

// IsWritingKind reports whether a task kind is the built-in writing
// workflow, whose result is a text on the workflow's branch.
func IsWritingKind(id string) bool { return familyOf(id) == FamilyWriting }

// IsResearchKind reports whether a task kind is the built-in research
// workflow, whose result is an answer with its evidence.
func IsResearchKind(id string) bool { return familyOf(id) == FamilyResearch }

// IsCodeKind reports whether a task kind is the built-in code workflow.
func IsCodeKind(id string) bool { return familyOf(id) == FamilyCode }

// IsRefactoringKind reports whether a task kind is the built-in
// refactoring workflow. The older implementation kind "refactor" is not.
func IsRefactoringKind(id string) bool { return familyOf(id) == FamilyRefactoring }

// KindNeeds returns what a task kind needs to run. A kind with chosen roles
// (feature, bugfix, ...) works on a branch, checks it and commits.
func KindNeeds(id string) Requirements {
	if k, ok := LookupKind(id); ok {
		return k.Needs
	}
	return Requirements{Git: true, Target: true, Checks: true, Commit: true}
}

// RunsSteps reports whether a task kind is a built-in workflow whose lead
// runs several steps at once, each retried on its own, and whose result
// is result.md: a review, a writing, a research or a refactoring workflow.
func RunsSteps(id string) bool {
	switch familyOf(id) {
	case FamilyReview, FamilyWriting, FamilyResearch, FamilyRefactoring:
		return true
	}
	return false
}

// roles are the fixed assignments of a code kind.
func (k Kind) roles() Roles { return Roles{Code: k.Lead.Assignment, Review: k.Peers[0].Assignment} }

// Agents describes the kind's agents in one line, lead first.
func (k Kind) Agents() string {
	switch k.Family {
	case FamilyWriting:
		parts := []string{"lead: writer and integrator " + k.Lead.describe(), "evidence " + k.Evidence.describe()}
		for _, p := range k.Peers {
			parts = append(parts, p.Duty+" review "+p.describe())
		}
		return strings.Join(append(parts, "validation "+k.Validator.describe()), ", ")
	case FamilyCode:
		parts := []string{"lead and code " + k.Lead.describe()}
		for _, p := range k.Peers {
			parts = append(parts, "review "+p.describe())
		}
		return strings.Join(append(parts, "checks by the agent-deck verifier"), ", ")
	case FamilyResearch:
		parts := []string{"lead " + k.Lead.describe()}
		for _, p := range k.Peers {
			parts = append(parts, p.Name+" "+p.describe())
		}
		for _, s := range []Slot{k.Analyst, k.Synthesizer, k.Auditor} {
			parts = append(parts, s.Name+" "+s.describe())
		}
		return strings.Join(parts, ", ")
	case FamilyRefactoring:
		parts := []string{k.Lead.Name + " " + k.Lead.describe()}
		for _, p := range k.Peers {
			parts = append(parts, p.Name+" "+p.describe())
		}
		for _, s := range []Slot{k.Auditor, k.Hardware} {
			parts = append(parts, s.Name+" "+s.describe())
		}
		return strings.Join(append(parts, "checks by the agent-deck verifier"), ", ")
	}
	parts := []string{"lead " + k.Lead.describe()}
	for _, p := range k.Peers {
		parts = append(parts, "review "+p.describe())
	}
	if k.Probe.Assignment.Tool != "" {
		parts = append(parts, "checks "+k.Probe.describe())
	}
	return strings.Join(parts, ", ")
}

func (s Slot) describe() string {
	name := ModelName(s.Assignment.Model)
	var notes []string
	if s.Assignment.Effort != "" {
		notes = append(notes, s.Assignment.Effort)
	}
	if s.OwnAccount {
		notes = append(notes, "own account")
	}
	if len(notes) == 0 {
		return name
	}
	return fmt.Sprintf("%s (%s)", name, strings.Join(notes, ", "))
}

// modelNames are the display names, with version, of the catalog's models.
var modelNames = map[string]string{
	agentOpus.Model:   "Opus 5.5",
	agentSonnet.Model: "Sonnet 5.5",
	agentSol.Model:    "Sol 6.2",
	agentAstra.Model:  "Astra 6.2",
}

// ModelName is a model's display name with its version, such as
// "Opus 5.5"; an unknown model is shown by its id.
func ModelName(model string) string {
	if n, ok := modelNames[model]; ok {
		return n
	}
	return model
}

// slotOf finds the slot of a kind an attempt runs: by role and assignment,
// and for a research attempt by the role label it carries.
func (k Kind) slotOf(a *Attempt) Slot {
	switch k.Family {
	case FamilyResearch:
		return k.researchSlot(a)
	case FamilyRefactoring:
		return k.refactorSlot(a)
	}
	switch a.Role {
	case RoleLead:
		return k.Lead
	case RoleProbe:
		return k.Probe
	case RoleEvidence:
		return k.Evidence
	case RoleValidator:
		return k.Validator
	case RolePeer:
		for _, p := range k.Peers {
			if p.runs(a) {
				return p
			}
		}
	}
	return Slot{Label: string(a.Role), Assignment: a.Assignment}
}

// runs reports whether an attempt runs this slot's agent. The account is
// left out: an agent with its own account gets it from the configuration.
func (s Slot) runs(a *Attempt) bool {
	return a.Assignment.Tool == s.Assignment.Tool && a.Assignment.Model == s.Assignment.Model &&
		a.Assignment.Effort == s.Assignment.Effort
}
