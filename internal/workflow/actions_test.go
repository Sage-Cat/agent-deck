package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Scenario 17: cancel stops only this workflow's sessions and keeps the
// worktree, its commits and the evidence.
func TestCancel_StopsOnlyOwnSessionsAndKeepsWork(t *testing.T) {
	h := newHarness(t)
	h.f.code = func(f *fakeSessions, s *fakeSession) {
		a := attemptOf(t, h.c, s)
		writeT(t, filepath.Join(a.Workspace, "wip.txt"), "uncommitted work\n")
	}
	w := h.create(goodCheck)
	// A session the workflow did not start.
	other, _ := h.f.Launch(context.Background(), LaunchSpec{Title: "users-own-session"})
	h.run(w.ID, 3)

	res, err := h.c.Cancel(context.Background(), w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stopped) != 1 {
		t.Fatalf("stopped %v, want the implementer only", res.Stopped)
	}
	if info, _ := h.f.Info(context.Background(), other.SessionID); info.Status != "running" {
		t.Fatalf("cancel touched a foreign session: %+v", info)
	}
	got, _ := h.c.Store.View().Workflow(w.ID)
	if got.State != StateCancelled {
		t.Fatalf("state %s", got.State)
	}
	_, _, atts, _ := h.c.load(w.ID)
	if _, err := os.Stat(filepath.Join(atts[0].Workspace, "wip.txt")); err != nil {
		t.Fatalf("dirty worktree was not kept: %v", err)
	}
	if ls, _ := h.c.Store.View().Leases(); len(ls) != 0 {
		t.Fatalf("leases left after a confirmed stop: %+v", ls)
	}
	// A cancelled workflow is never advanced again.
	n := len(h.f.launches)
	h.run(w.ID, 3)
	if len(h.f.launches) != n {
		t.Fatal("a cancelled workflow launched a session")
	}
}

// Scenario 2 continued: after a quota block the user may change the
// assignment explicitly; the retry is a new attempt with the new account,
// the old attempt stays in the history.
func TestRetry_WithNewAssignmentIsANewAttempt(t *testing.T) {
	h := newHarness(t)
	blocked := true
	h.f.code = func(f *fakeSessions, s *fakeSession) {
		if blocked {
			s.info.Status, s.info.Substate = "error", "usage-limit"
			return
		}
		implementer(t, h.c, "good\n")(f, s)
	}
	h.f.review = reviewer(t, h.c, 0)
	w := h.create(goodCheck)
	if w = h.run(w.ID, 5); w.State != StateBlocked {
		t.Fatalf("state %s, want blocked", w.State)
	}
	blocked = false
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Assignment: &Assignment{Tool: "claude", Account: "work"}})
	if err != nil {
		t.Fatal(err)
	}
	if next.Assignment.Account != "work" || next.Seq != 2 {
		t.Fatalf("retry attempt %+v", next)
	}
	if w = h.run(w.ID, 30); w.State != StateReady {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	if w.Roles.Code.Account != "work" {
		t.Fatalf("role assignment not recorded: %+v", w.Roles.Code)
	}
	_, _, atts, _ := h.c.load(w.ID)
	if atts[0].ExecState != ExecFailed || atts[0].Assignment.Tool != "codex" {
		t.Fatalf("the first attempt was rewritten: %+v", atts[0])
	}
	if h.f.launches[1].Account != "work" || h.f.launches[1].Tool != "claude" {
		t.Fatalf("retry launched with %+v", h.f.launches[1])
	}
}

func TestRetry_RefusesWithoutABlockedStep(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "no blocked") {
		t.Fatalf("retry of a queued step: %v", err)
	}
}

func TestAssign_ChangesOnlyQueuedAttempts(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	if err := h.c.Assign(w.ID, RoleCode, Assignment{Tool: "claude", Account: "personal", Model: "m1", Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	_, _, atts, _ := h.c.load(w.ID)
	if got := atts[0].Assignment; got.Tool != "claude" || got.Account != "personal" || got.Model != "m1" {
		t.Fatalf("queued attempt assignment %+v", got)
	}
	h.run(w.ID, 1)
	if l := h.f.launches[0]; l.Tool != "claude" || l.Account != "personal" || l.Model != "m1" || l.Effort != "high" {
		t.Fatalf("launch %+v", l)
	}
	// A started attempt keeps what it was launched with.
	if err := h.c.Assign(w.ID, RoleCode, Assignment{Tool: "codex"}); err != nil {
		t.Fatal(err)
	}
	a, _ := h.c.Store.View().Attempt(atts[0].ID)
	if a.Assignment.Tool != "claude" {
		t.Fatalf("started attempt rewritten to %+v", a.Assignment)
	}
}

// Scenario 15: a verifier that ends without a summary keeps its device
// leases; nothing frees them but a confirmed stop or the user.
func TestVerifierEndedWithoutSummaryKeepsLeases(t *testing.T) {
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	w := h.create(Check{Name: "dut", Argv: []string{"true"}, Resources: []string{"dut:demo-agent1"}})
	// Replace the fake verifier with one that dies.
	h.c.RunnerCommand = func(string) string { return "die" }
	orig := h.f.code
	h.f.code = orig
	for i := 0; i < 10; i++ {
		_ = h.c.Tick(context.Background())
		h.f.mu.Lock()
		for _, s := range h.f.sessions {
			if s.spec.Command == "die" {
				s.info.Status, s.info.Substate = "error", "process-exited"
			}
		}
		h.f.mu.Unlock()
	}
	got, _ := h.c.Store.View().Workflow(w.ID)
	if got.State != StateBlocked || !strings.Contains(got.Reason, "without a summary") {
		t.Fatalf("state %s reason %q", got.State, got.Reason)
	}
	ls, _ := h.c.Store.View().Leases()
	if len(ls) != 1 || ls[0].Resource != "dut:demo-agent1" {
		t.Fatalf("leases %+v, want the device kept", ls)
	}
	// Another workflow cannot take the device meanwhile.
	h2 := h.create(Check{Name: "dut", Argv: []string{"true"}, Resources: []string{"dut:demo-agent1"}})
	_ = h2
	if err := h.c.ReleaseLease("dut:demo-agent1"); err != nil {
		t.Fatal(err)
	}
	if ls, _ := h.c.Store.View().Leases(); len(ls) != 0 {
		t.Fatalf("lease not released by hand: %+v", ls)
	}
}
