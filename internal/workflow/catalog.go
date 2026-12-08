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
	agentSol    = Assignment{Tool: "codex", Model: "gpt-6.2-sol", Effort: "high"}
	agentAstra  = Assignment{Tool: "codex", Model: "gpt-6.2-astra", Effort: "high"}
	agentSonnet = Assignment{Tool: "claude", Model: "claude-sonnet-5-5", Effort: "high"}
	agentOpus   = Assignment{Tool: "claude", Model: "claude-opus-5-5", Effort: "high"}
)

const (
	focusLifecycle = "states, the order of events, object lifetime, resource cleanup and repeated calls"
	focusContracts = "contracts between components, assumptions about the environment, failures, recovery, and whether the change meets the real need"
)

// Kind ids.
const (
	KindReview     = "review"
	KindReviewDeep = "review-deep"
)

// Catalog lists the built-in kinds in menu order.
func Catalog() []Kind {
	return []Kind{
		{
			ID:      KindReview,
			Title:   "Review",
			Summary: "Sol and Sonnet review independently; Opus maps the risks first, rules on every finding and writes the report",
			Price:   "~$0.52, +$0.24 with targeted checks",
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
			Price:   "~$0.88, +$0.12 with targeted checks",
			Lead:    Slot{Label: "astra", Assignment: agentAstra},
			Peers: []Slot{
				{Label: "sol", Assignment: agentSol, Focus: focusLifecycle},
				{Label: "opus", Assignment: agentOpus, Focus: focusContracts},
			},
			Probe: Slot{Label: "opus", Assignment: agentOpus},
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

// Agents describes the kind's agents in one line, lead first.
func (k Kind) Agents() string {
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
	if s.Assignment.Effort == "" {
		return s.Label
	}
	return fmt.Sprintf("%s (%s)", s.Label, s.Assignment.Effort)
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
