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
	Lead  Slot
	Peers []Slot
	// Probe runs targeted checks when the lead asks for them, at most once.
	Probe Slot
	// Code marks an implementation workflow: the lead writes the change on
	// the workflow's branch and gets every fix request as a new message;
	// the verifier and the reviewer are its sub-sessions; the result is a
	// local integration commit. It needs at least one check command.
	Code bool
	// Writing marks a scientific-writing workflow: the lead writes and
	// later integrates the text on the workflow's branch; Evidence builds
	// the registers first; the Peers review one fixed version in parallel;
	// a fresh Validator checks every version the lead finishes.
	Writing   bool
	Evidence  Slot
	Validator Slot
}

// Slot is one agent of a kind.
type Slot struct {
	Label      string // short name in session titles: sol, sonnet, opus, astra
	Assignment Assignment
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
)

// Catalog lists the built-in kinds in menu order.
func Catalog() []Kind {
	return []Kind{
		{
			ID:      KindReview,
			Title:   "Review",
			Summary: "Sol and Sonnet review independently; Opus maps the risks first, rules on every finding and writes the report",
			Price:   "~$0.80, +$0.36 with targeted checks",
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
			Lead:    Slot{Label: "opus", Assignment: agentOpus},
			Peers:   []Slot{{Label: "sol", Assignment: agentSol, Focus: "the fit to the requirements, regressions and reachable faulty scenarios"}},
			Code:    true,
		},
		{
			ID:       KindWriting,
			Title:    "Writing publication",
			Summary:  "an article or thesis chapter: Sol builds the evidence, Opus writes; Astra, Sol and Sonnet review one version in parallel; Opus integrates; a fresh Astra validates",
			Price:    "~$4.00, +~$1.50 per fix round",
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
			Writing:   true,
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

// IsReviewKind reports whether a task kind is a built-in review workflow,
// one whose result is a report file rather than a commit.
func IsReviewKind(id string) bool {
	k, ok := LookupKind(id)
	return ok && !k.Code && !k.Writing
}

// IsWritingKind reports whether a task kind is the built-in writing
// workflow, whose result is a text on the workflow's branch.
func IsWritingKind(id string) bool {
	k, ok := LookupKind(id)
	return ok && k.Writing
}

// roles are the fixed assignments of a code kind.
func (k Kind) roles() Roles { return Roles{Code: k.Lead.Assignment, Review: k.Peers[0].Assignment} }

// Agents describes the kind's agents in one line, lead first.
func (k Kind) Agents() string {
	if k.Writing {
		parts := []string{"lead: writer and integrator " + k.Lead.describe(), "evidence " + k.Evidence.describe()}
		for _, p := range k.Peers {
			parts = append(parts, p.Duty+" review "+p.describe())
		}
		return strings.Join(append(parts, "validation "+k.Validator.describe()), ", ")
	}
	if k.Code {
		parts := []string{"lead and code " + k.Lead.describe()}
		for _, p := range k.Peers {
			parts = append(parts, "review "+p.describe())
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

// slotOf finds the slot of a kind an attempt runs, by role and assignment.
func (k Kind) slotOf(a *Attempt) Slot {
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
