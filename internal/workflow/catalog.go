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
}

// Slot is one agent of a kind.
type Slot struct {
	Label      string // short name in session titles: sol, sonnet, opus, astra
	Assignment Assignment
	// Focus is the reviewer's extra focus on top of the shared checklist.
	Focus string
}

// Model ids of the built-in kinds. An empty account means the tool's
// default account slot from config.toml.
var (
	agentSol    = Assignment{Tool: "codex", Model: "gpt-6.2-sol", Effort: "xhigh"}
	agentAstra  = Assignment{Tool: "codex", Model: "gpt-6.2-astra", Effort: "xhigh"}
	agentSonnet = Assignment{Tool: "claude", Model: "claude-sonnet-5-5", Effort: "xhigh"}
	agentOpus   = Assignment{Tool: "claude", Model: "claude-opus-5-5", Effort: "xhigh"}
	// agentProbe answers the lead's targeted questions: few, but the hardest.
	agentProbe = Assignment{Tool: "claude", Model: "claude-opus-5-5", Effort: "max"}
)

const (
	focusLifecycle = "states, the order of events, object lifetime, resource cleanup and repeated calls"
	focusContracts = "contracts between components, assumptions about the environment, failures, recovery, and whether the change meets the real need"
)

// Kind ids.
const (
	KindReview     = "review"
	KindReviewDeep = "review-deep"
	KindCode       = "code"
)

// Catalog lists the built-in kinds in menu order.
func Catalog() []Kind {
	return []Kind{
		{
			ID:      KindReview,
			Title:   "Review",
			Summary: "Sol and Sonnet review independently; Opus maps the risks first, rules on every finding and writes the report",
			Price:   "~$0.80, +$0.25 with targeted checks",
			Lead:    Slot{Label: "opus", Assignment: agentOpus},
			Peers: []Slot{
				{Label: "sol", Assignment: agentSol, Focus: focusLifecycle},
				{Label: "sonnet", Assignment: agentSonnet, Focus: focusContracts},
			},
			Probe: Slot{Label: "opus", Assignment: agentProbe},
		},
		{
			ID:      KindReviewDeep,
			Title:   "Deep review",
			Summary: "for state machines, timers, concurrency and recovery: Sol and Opus review independently; Astra maps the risks, rules and writes the report",
			Price:   "~$1.30, +$0.25 with targeted checks",
			Lead:    Slot{Label: "astra", Assignment: agentAstra},
			Peers: []Slot{
				{Label: "sol", Assignment: agentSol, Focus: focusLifecycle},
				{Label: "opus", Assignment: agentOpus, Focus: focusContracts},
			},
			Probe: Slot{Label: "opus", Assignment: agentProbe},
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
	return ok && !k.Code
}

// roles are the fixed assignments of a code kind.
func (k Kind) roles() Roles { return Roles{Code: k.Lead.Assignment, Review: k.Peers[0].Assignment} }

// Agents describes the kind's agents in one line, lead first.
func (k Kind) Agents() string {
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
	if s.Assignment.Effort == "" {
		return name
	}
	return fmt.Sprintf("%s (%s)", name, s.Assignment.Effort)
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
	case RolePeer:
		for _, p := range k.Peers {
			if p.Assignment == a.Assignment {
				return p
			}
		}
	}
	return Slot{Label: string(a.Role), Assignment: a.Assignment}
}
