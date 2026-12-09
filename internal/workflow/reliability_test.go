package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// counts is everything a parked workflow must not grow.
type counts struct{ events, receipts, findings, attempts, launches int }

func (h *harness) counts(id string) counts {
	h.t.Helper()
	v := h.c.Store.View()
	ev, err := v.Events(id)
	if err != nil {
		h.t.Fatal(err)
	}
	_, _, atts, err := h.c.load(id)
	if err != nil {
		h.t.Fatal(err)
	}
	c := counts{events: len(ev), attempts: len(atts)}
	for _, a := range atts {
		rs, _ := v.Receipts(a.ID)
		fs, _ := v.Findings(a.ID)
		c.receipts += len(rs)
		c.findings += len(fs)
	}
	h.f.mu.Lock()
	c.launches = len(h.f.launches)
	h.f.mu.Unlock()
	return c
}

func intPtr(n int) *int { return &n }

// Every parked state (waiting for the user, blocked) is quiet: more ticks
// add no events, receipts, findings, attempts or launches.
func TestParkedStatesAreQuiet(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *harness) *Workflow
		state WorkflowState
	}{
		{"invalid implementer report", func(h *harness) *Workflow {
			h.f.code = func(f *fakeSessions, s *fakeSession) {
				a := attemptOf(t, h.c, s)
				writeReport(t, a, ImplementationReport{SchemaVersion: 1, ReportType: "implementation", WorkflowID: a.WorkflowID,
					TaskID: a.TaskID, AttemptID: "someone-else", Status: "done"})
				s.info.Status = "waiting"
			}
			return h.create(goodCheck)
		}, StateWaitingInput},
		{"turn over without a report", func(h *harness) *Workflow {
			h.c.TurnGrace = time.Millisecond
			h.f.code = func(f *fakeSessions, s *fakeSession) { s.info.Status = "waiting" }
			w := h.create(goodCheck)
			h.run(w.ID, 1)
			time.Sleep(5 * time.Millisecond)
			return w
		}, StateWaitingInput},
		{"agent session shows an error", func(h *harness) *Workflow {
			h.f.code = func(f *fakeSessions, s *fakeSession) { s.info.Status = "error" }
			return h.create(goodCheck)
		}, StateWaitingInput},
		{"preflight failed", func(h *harness) *Workflow {
			h.f.code = implementer(t, h.c, "good\n")
			return h.create(Check{Name: "dut", Argv: []string{"true"}, Preflight: []string{"false"}})
		}, StateWaitingInput},
		{"quota", func(h *harness) *Workflow {
			h.f.code = func(f *fakeSessions, s *fakeSession) { s.info.Status, s.info.Substate = "error", "usage-limit" }
			return h.create(goodCheck)
		}, StateBlocked},
		{"fix limit reached", func(h *harness) *Workflow {
			h.f.code = implementer(t, h.c, "good\n")
			h.f.review = reviewer(t, h.c, 99)
			w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Goal: "g", FixLimit: intPtr(0),
				Profile: Profile{Checks: []Check{goodCheck}}, Roles: Roles{Code: Assignment{Tool: "codex"}, Review: Assignment{Tool: "claude"}}})
			if err != nil {
				t.Fatal(err)
			}
			return w
		}, StateBlocked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			w := tc.setup(h)
			w = h.run(w.ID, 30)
			if w.State != tc.state {
				t.Fatalf("state %s (%s), want %s", w.State, w.Reason, tc.state)
			}
			before := h.counts(w.ID)
			for i := 0; i < 5; i++ {
				if err := h.c.Tick(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if after := h.counts(w.ID); after != before {
				t.Fatalf("parked workflow changed: %+v -> %+v", before, after)
			}
		})
	}
}

// The way out of "fix limit reached": retry grants one more fix (recorded),
// optionally with another implementer, and the cycle continues.
func TestRetry_AfterFixLimitAllowsOneMoreFix(t *testing.T) {
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 3)
	w := h.create(goodCheck)
	if w = h.run(w.ID, 60); w.State != StateBlocked || !strings.Contains(w.Reason, "retry allows one more fix") {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Assignment: &Assignment{Tool: "claude", Account: "work"}})
	if err != nil {
		t.Fatal(err)
	}
	if next.Role != RoleCode || next.Assignment.Account != "work" {
		t.Fatalf("retry attempt %+v", next)
	}
	if w = h.run(w.ID, 60); w.State != StateReady {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	if w.FixLimit != 3 {
		t.Fatalf("fix limit %d, want 3 after one extension", w.FixLimit)
	}
}

// A fix that leaves the rejected tree as it was is not reviewed again.
func TestFixWithoutChangeBlocks(t *testing.T) {
	h := newHarness(t)
	impl := implementer(t, h.c, "good\n")
	first := true
	h.f.code = func(f *fakeSessions, s *fakeSession) {
		if first {
			first = false
			impl(f, s)
			return
		}
		a := attemptOf(t, h.c, s)
		writeReport(t, a, ImplementationReport{SchemaVersion: 1, ReportType: "implementation", WorkflowID: a.WorkflowID,
			TaskID: a.TaskID, AttemptID: a.ID, Status: "done", Summary: "nothing to change"})
		s.info.Status = "waiting"
	}
	h.f.review = reviewer(t, h.c, 1)
	w := h.create(goodCheck)
	if w = h.run(w.ID, 40); w.State != StateBlocked || !strings.Contains(w.Reason, "unchanged") {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	if n := h.f.count("-review"); n != 1 {
		t.Fatalf("reviews = %d, want 1", n)
	}
}

func TestCreate_RefusesWithoutChecks(t *testing.T) {
	h := newHarness(t)
	_, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Goal: "g",
		Roles: Roles{Code: Assignment{Tool: "codex"}, Review: Assignment{Tool: "claude"}}})
	if err == nil || !strings.Contains(err.Error(), "no check for verify") {
		t.Fatalf("create without checks: %v", err)
	}
	// A profile whose only check runs in verify leaves final_verify empty.
	_, err = h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Goal: "g",
		Profile: Profile{Checks: []Check{{Name: "x", Argv: []string{"true"}, Phases: []string{"verify"}}}},
		Roles:   Roles{Code: Assignment{Tool: "codex"}, Review: Assignment{Tool: "claude"}}})
	if err == nil || !strings.Contains(err.Error(), "final_verify") {
		t.Fatalf("create without a final check: %v", err)
	}
}

// A verifier stopped by cancel that never writes its summary keeps its
// device leases: nothing proves the checks are gone.
func TestCancel_VerifierWithoutSummaryKeepsLeases(t *testing.T) {
	h := newHarness(t)
	h.c.CancelWait = 200 * time.Millisecond
	h.f.code = implementer(t, h.c, "good\n")
	w := h.create(Check{Name: "dut", Argv: []string{"true"}, Resources: []string{"dut:demo-agent1"}})
	h.c.RunnerCommand = func(string) string { return "hang" }
	h.run(w.ID, 6)
	res, err := h.c.Cancel(context.Background(), w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Kept) != 1 || res.Kept[0] != "dut:demo-agent1" || len(res.Released) != 0 {
		t.Fatalf("cancel result %+v, want the device kept", res)
	}
	got, _ := h.c.Store.View().Workflow(w.ID)
	if got.State != StateCancelled || !strings.Contains(got.Reason, "dut:demo-agent1") {
		t.Fatalf("state %s reason %q", got.State, got.Reason)
	}
	// Cancel is idempotent.
	if _, err := h.c.Cancel(context.Background(), w.ID); err != nil {
		t.Fatal(err)
	}
}

// A stale copy of a row cannot overwrite a newer one.
func TestStore_StaleUpdateConflicts(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	a, _ := h.c.Store.View().Workflow(w.ID)
	b, _ := h.c.Store.View().Workflow(w.ID)
	if err := h.c.Store.Update(func(tx *Tx) error { a.Reason = "first"; return tx.UpdateWorkflow(a) }); err != nil {
		t.Fatal(err)
	}
	err := h.c.Store.Update(func(tx *Tx) error { b.Reason = "second"; return tx.UpdateWorkflow(b) })
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	got, _ := h.c.Store.View().Workflow(w.ID)
	if got.Reason != "first" {
		t.Fatalf("reason %q", got.Reason)
	}
}

func pidAlive(t *testing.T, pidFile string) (int, bool) {
	t.Helper()
	var b []byte
	for i := 0; i < 50; i++ {
		var err error
		if b, err = os.ReadFile(pidFile); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("pid file %s: %q", pidFile, b)
	}
	// A zombie is not alive for this purpose.
	st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return pid, syscall.Kill(pid, 0) == nil
	}
	s := string(st)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	return pid, len(f) > 0 && f[0] != "Z"
}

// Nothing a check started outlives it: a background job of a passing check
// and a child that ignores SIGTERM after a timeout are both killed, and the
// logs keep matching their receipts.
func TestRunChecks_LeavesNoProcessBehind(t *testing.T) {
	old := killGrace
	killGrace = 200 * time.Millisecond
	t.Cleanup(func() { killGrace = old })
	repo := newRepo(t)
	head := gitT(t, repo, "rev-parse", "HEAD")
	dir := t.TempDir()
	bg, stubborn := filepath.Join(dir, "bg.pid"), filepath.Join(dir, "stubborn.pid")
	spec := CheckRunSpec{WorkflowID: "wf", AttemptID: "wf-01", SnapshotID: "s", Phase: "verify", Worktree: repo, Candidate: head,
		Artifacts: filepath.Join(dir, "art"), Profile: Profile{Checks: []Check{
			{Name: "background", Argv: []string{"sh", "-c", "sleep 30 & echo $! > " + bg + "; echo started"}},
			{Name: "stubborn", Argv: []string{"sh", "-c", "(trap '' TERM; sleep 30 & echo $! > " + stubborn + "; wait) & wait"}, Timeout: "1s"},
		}}}
	sum, err := RunChecks(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{bg, stubborn} {
		if pid, alive := pidAlive(t, f); alive {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("process %d from %s outlived its check", pid, filepath.Base(f))
		}
	}
	if len(sum.Survivors) != 0 {
		t.Fatalf("survivors %v", sum.Survivors)
	}
	// A timed-out run proves nothing about the product: infra for the series.
	if sum.Checks[0].Outcome != OutcomePass || sum.Checks[1].Outcome != OutcomeInfra || sum.Checks[1].Runs[0].Outcome != OutcomeTimeout {
		t.Fatalf("outcomes %s/%s", sum.Checks[0].Outcome, sum.Checks[1].Outcome)
	}
	if err := verifyReceipts(spec.Artifacts, sum); err != nil {
		t.Fatalf("receipts after the checks: %v", err)
	}
}

func TestRunChecks_NoChecksIsNotAPass(t *testing.T) {
	repo := newRepo(t)
	head := gitT(t, repo, "rev-parse", "HEAD")
	sum, err := RunChecks(context.Background(), CheckRunSpec{AttemptID: "a", Phase: "final_verify", Worktree: repo, Candidate: head,
		Artifacts: t.TempDir(), Profile: Profile{Checks: []Check{{Name: "x", Argv: []string{"true"}, Phases: []string{"verify"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Verdict != VerdictInconclusive {
		t.Fatalf("verdict %s, want inconclusive", sum.Verdict)
	}
}

// Only `session show` exiting 2 with NOT_FOUND means the session is gone;
// a failure to load the sessions (exit 1) is an error, not an ended session.
func TestAgentDeckSessions_InfoGoneOnlyOnRealMiss(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		writeT(t, p, "#!/bin/sh\n"+body+"\n")
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	miss := &AgentDeckSessions{Exe: script("miss", `echo '{"success":false,"code":"NOT_FOUND"}'; exit 2`), Profile: "p"}
	info, err := miss.Info(context.Background(), "x")
	if err != nil || info.Exists {
		t.Fatalf("real miss: %+v %v", info, err)
	}
	broken := &AgentDeckSessions{Exe: script("broken", `echo '{"success":false,"code":"NOT_FOUND"}'; exit 1`), Profile: "p"}
	if info, err := broken.Info(context.Background(), "x"); err == nil {
		t.Fatalf("load failure taken as %+v", info)
	}
	ok := &AgentDeckSessions{Exe: script("ok", `echo '{"id":"x","status":"waiting","substate":""}'`), Profile: "p"}
	if info, err := ok.Info(context.Background(), "x"); err != nil || !info.Exists || info.Status != "waiting" {
		t.Fatalf("live session: %+v %v", info, err)
	}
}

// The receipts index keeps one row per run of a check.
func TestReceiptsAreUniquePerRun(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	_, _, atts, _ := h.c.load(w.ID)
	row := ReceiptRow{AttemptID: atts[0].ID, CheckName: "c", RunIndex: 1, Outcome: "pass"}
	if err := h.c.Store.Update(func(tx *Tx) error { return tx.InsertReceipt(row) }); err != nil {
		t.Fatal(err)
	}
	if err := h.c.Store.Update(func(tx *Tx) error { return tx.InsertReceipt(row) }); err == nil {
		t.Fatal("duplicate receipt row accepted")
	}
}
