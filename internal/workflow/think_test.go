package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// planner writes a plan and its report, touching nothing in the checkout.
func planner(t *testing.T, c *Controller, status string) func(*fakeSessions, *fakeSession) {
	return func(f *fakeSessions, s *fakeSession) {
		a := attemptOf(t, c, s)
		writeT(t, filepath.Join(a.ArtifactsDir, PlanFile), "1. Write feature.txt with the word good.\n")
		writeReport(t, a, PlanReport{SchemaVersion: 1, ReportType: "plan", WorkflowID: a.WorkflowID, TaskID: a.TaskID,
			AttemptID: a.ID, Status: status, Summary: "one file"})
		s.info.Status = "waiting"
	}
}

// "Codex thinks, Claude writes": the planner runs first on its own
// assignment, the implementer gets the plan, the reviewer sees it as
// context, and the workflow still reaches ready.
func TestThink_PlanFeedsImplementerAndReview(t *testing.T) {
	h := newHarness(t)
	var codePrompt string
	h.f.think = planner(t, h.c, "done")
	impl := implementer(t, h.c, "good\n")
	h.f.code = func(f *fakeSessions, s *fakeSession) {
		b, _ := os.ReadFile(s.spec.MessageFile)
		codePrompt = string(b)
		impl(f, s)
	}
	h.f.review = reviewer(t, h.c, 0)
	think := Assignment{Tool: "codex", Model: "gpt-6.2-astra", Effort: "xhigh"}
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Goal: "add feature.txt saying good",
		Profile: Profile{Name: "test", Checks: []Check{goodCheck}},
		Roles:   Roles{Think: &think, Code: Assignment{Tool: "claude", Account: "work"}, Review: Assignment{Tool: "claude", Account: "personal"}}})
	if err != nil {
		t.Fatal(err)
	}
	if w.Phase != PhasePlan {
		t.Fatalf("phase %s, want plan first", w.Phase)
	}
	if w = h.run(w.ID, 30); w.State != StateReady {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	if l := h.f.launches[0]; !strings.HasSuffix(l.Title, "-think") || l.Tool != "codex" || l.Model != "gpt-6.2-astra" || l.Effort != "xhigh" {
		t.Fatalf("first launch %+v, want the planner", l)
	}
	_, _, atts, _ := h.c.load(w.ID)
	plan := filepath.Join(atts[0].ArtifactsDir, PlanFile)
	if !strings.Contains(codePrompt, plan) {
		t.Fatalf("implementer prompt does not name the plan %s:\n%s", plan, codePrompt)
	}
	var review *Attempt
	for _, a := range atts {
		if a.Role == RoleReview {
			review = a
		}
	}
	if _, err := os.Stat(filepath.Join(review.ArtifactsDir, "context", PlanFile)); err != nil {
		t.Fatalf("plan not in the review context: %v", err)
	}
	if dirt, _ := Dirt(context.Background(), atts[0].Workspace); len(dirt) != 0 {
		t.Fatalf("planning checkout changed: %v", dirt)
	}
}

func TestThink_BlockedPlanBlocksWithoutImplementing(t *testing.T) {
	h := newHarness(t)
	h.f.think = planner(t, h.c, "blocked")
	think := Assignment{Tool: "codex"}
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Goal: "contradictory goal", Profile: Profile{Checks: []Check{goodCheck}},
		Roles: Roles{Think: &think, Code: Assignment{Tool: "claude"}, Review: Assignment{Tool: "claude"}}})
	if err != nil {
		t.Fatal(err)
	}
	if w = h.run(w.ID, 10); w.State != StateBlocked || !strings.Contains(w.Reason, "planner reports blocked") {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	if n := h.f.count("-code"); n != 0 {
		t.Fatalf("implementer started %d time(s) after a blocked plan", n)
	}
}

func TestResolveRoles(t *testing.T) {
	cfg := session.WorkflowSettings{DefaultPreset: "claude-writes", Presets: map[string]session.WorkflowPreset{
		"claude-writes": {Think: &session.WorkflowRole{Tool: "codex", Model: "gpt-6.2-astra"},
			Code: session.WorkflowRole{Tool: "claude", Account: "work"}, Review: session.WorkflowRole{Tool: "claude", Account: "personal"}},
		"codex-writes": {Code: session.WorkflowRole{Tool: "codex"}, Review: session.WorkflowRole{Tool: "claude", Account: "personal"}},
	}}
	r, name, err := ResolveRoles(cfg, RoleChoice{})
	if err != nil || name != "claude-writes" || r.Think == nil || r.Think.Model != "gpt-6.2-astra" || r.Code.Account != "work" {
		t.Fatalf("default preset: %+v %q %v", r, name, err)
	}
	r, _, err = ResolveRoles(cfg, RoleChoice{Preset: "codex-writes", Review: "claude:personal:fable-5-2"})
	if err != nil || r.Think != nil || r.Code.Tool != "codex" || r.Review.Model != "fable-5-2" {
		t.Fatalf("override: %+v %v", r, err)
	}
	r, _, err = ResolveRoles(cfg, RoleChoice{Think: "none"})
	if err != nil || r.Think != nil {
		t.Fatalf("think none: %+v %v", r, err)
	}
	// The preset itself is not changed by an override.
	if p := cfg.Presets["claude-writes"]; p.Think == nil || p.Think.Tool != "codex" {
		t.Fatalf("preset mutated: %+v", p)
	}
	if _, _, err := ResolveRoles(cfg, RoleChoice{Preset: "missing"}); err == nil {
		t.Fatal("unknown preset accepted")
	}
	if _, _, err := ResolveRoles(session.WorkflowSettings{}, RoleChoice{Code: "claude"}); err == nil {
		t.Fatal("missing reviewer accepted")
	}
	bad := session.WorkflowSettings{DefaultPreset: "x"}
	if _, _, err := ResolveRoles(bad, RoleChoice{Code: "claude", Review: "claude"}); err == nil {
		t.Fatal("undefined default preset accepted")
	}
}
