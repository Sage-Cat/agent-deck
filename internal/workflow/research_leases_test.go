package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// lostLaunch makes every launch of a runtime job create its session and
// then fail, as when agent-deck is cut off before it prints the id.
func lostLaunch(h *harness) {
	h.f.launchErr = func(spec LaunchSpec) error {
		if strings.HasSuffix(spec.Title, "-research-runtime") {
			return errors.New("lost launch acknowledgement")
		}
		return nil
	}
}

func setSessionStatus(h *harness, title, status string) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	h.f.sessions[h.f.byTitle[title]].info.Status = status
}

func activeFixtureJob(crew *researchCrew) {
	crew.jobs = []JobRequest{{Role: ResearchRuntime, Question: "observe the fixture", Sources: []string{"fixture"}, Targets: []string{"fixture"}, Active: true}}
}

func fixtureOptions() *ResearchOptions {
	return &ResearchOptions{Depth: DepthQuick, Hosts: []string{"fixture"}, AllowChanges: "run the fixture experiment"}
}

// A launch that created its session but gave no id keeps the device lease
// while that session, found by its title, still runs.
func TestResearch_ALaunchWithoutAnAnswerKeepsTheDeviceLease(t *testing.T) {
	h, crew := newResearchHarness(t)
	activeFixtureJob(crew)
	lostLaunch(h)
	w := h.createResearch(fixtureOptions())
	if w = h.run(w.ID, 10); w.State != StateBlocked {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	a := h.attempts(w.ID)[1]
	if a.SessionID != "" || !strings.Contains(a.Reason, "launch failed") {
		t.Fatalf("step %+v", a)
	}
	for range 3 {
		if err := h.c.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if leases := mustLeases(t, h.c); len(leases) != 1 || leases[0].AttemptID != a.ID {
		t.Fatalf("the session may still run, but the leases are %+v", leases)
	}
	if id, ok, _ := h.f.Find(context.Background(), a.SessionTitle); !ok || h.f.sessions[id].info.Status == "stopped" {
		t.Fatal("the controller stopped a session the user has not dealt with")
	}
	setSessionStatus(h, a.SessionTitle, "stopped")
	if err := h.c.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Errorf("leases once the session stopped: %+v", leases)
	}
}

// Retry stops the session of such a launch, found by its title, and the
// lease goes to the new step only once it is stopped.
func TestResearch_RetryStopsTheSessionOfALaunchWithoutAnAnswer(t *testing.T) {
	h, crew := newResearchHarness(t)
	activeFixtureJob(crew)
	lostLaunch(h)
	w := h.createResearch(fixtureOptions())
	h.run(w.ID, 10)
	old := h.attempts(w.ID)[1]
	id, _, _ := h.f.Find(context.Background(), old.SessionTitle)
	stop := &stopFails{fakeSessions: h.f, id: id, fail: true}
	h.c.Sessions = stop
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil {
		t.Fatal("retry went on although the old session could not be stopped")
	}
	if leases := mustLeases(t, h.c); len(leases) != 1 || leases[0].AttemptID != old.ID {
		t.Fatalf("leases %+v", leases)
	}
	stop.fail = false
	h.f.launchErr = nil
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if info, _ := h.f.Info(context.Background(), id); info.Status != "stopped" {
		t.Errorf("the old session is %s", info.Status)
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Errorf("the old step still holds %+v", leases)
	}
}

// A research that is ready while a job's agent is still in its turn keeps
// its driver: the driver frees the device lease when the turn is over and
// only then exits, having delivered the report once.
func TestDriver_StaysWhileAReadyResearchHoldsALease(t *testing.T) {
	h, crew := newResearchHarness(t)
	activeFixtureJob(crew)
	crew.inTurn["researcher/runtime"] = true
	out := filepath.Join(t.TempDir(), "deliveries")
	h.c.ReportCommand = []string{"/bin/sh", "-c", `echo delivered >> "$1"`, "report", out}
	w := h.createResearch(fixtureOptions())
	h.run(w.ID, 3)
	job := h.attempts(w.ID)[1]
	stale := time.Now().Add(-reportSettle - time.Minute)
	if err := os.Chtimes(filepath.Join(job.ArtifactsDir, ReportFile), stale, stale); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.c.RunWorkflow(ctx, w.ID, time.Millisecond, false) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		cur, err := h.c.Store.View().Workflow(w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.State == StateReady {
			break
		}
		if cur.State != StateActive || time.Now().After(deadline) {
			t.Fatalf("state %s: %s", cur.State, cur.Reason)
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("the driver exited with the lease still held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if leases := mustLeases(t, h.c); len(leases) != 1 {
		t.Fatalf("leases %+v", leases)
	}
	if d, err := h.c.EnsureDriver(w.ID, func(string) error { return nil }); err != nil || d.Done {
		t.Errorf("driver %+v, %v: a ready research holding a lease is not done", d, err)
	}
	setSessionStatus(h, job.SessionTitle, "waiting")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("the driver did not exit once the lease was free")
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Errorf("leases %+v", leases)
	}
	if b, _ := os.ReadFile(out); strings.Count(string(b), "delivered") != 1 {
		t.Errorf("deliveries: %q", b)
	}
	if d, err := h.c.EnsureDriver(w.ID, func(string) error { t.Error("a done workflow got a driver"); return nil }); err != nil || !d.Done {
		t.Errorf("driver %+v, %v", d, err)
	}
}

// A driver started again only for a lease does not deliver the report a
// second time.
func TestDriver_ArestartForALeaseDoesNotDeliverAgain(t *testing.T) {
	h, crew := newResearchHarness(t)
	activeFixtureJob(crew)
	crew.inTurn["researcher/runtime"] = true
	out := filepath.Join(t.TempDir(), "deliveries")
	h.c.ReportCommand = []string{"/bin/sh", "-c", `echo delivered >> "$1"`, "report", out}
	w := h.createResearch(fixtureOptions())
	h.run(w.ID, 3)
	job := h.attempts(w.ID)[1]
	stale := time.Now().Add(-reportSettle - time.Minute)
	if err := os.Chtimes(filepath.Join(job.ArtifactsDir, ReportFile), stale, stale); err != nil {
		t.Fatal(err)
	}
	if w = h.run(w.ID, 80); w.State != StateReady || len(mustLeases(t, h.c)) != 1 {
		t.Fatalf("state %s, leases %+v", w.State, mustLeases(t, h.c))
	}
	// The first driver delivers the report, then stops while the lease is held.
	if err := h.c.RunWorkflow(context.Background(), w.ID, time.Millisecond, true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != "delivered\n" {
		t.Fatalf("first delivery: %q", b)
	}
	started := false
	if _, err := h.c.EnsureDriver(w.ID, func(string) error { started = true; return nil }); err != nil || !started {
		t.Fatalf("no driver started for the lease: %v", err)
	}
	setSessionStatus(h, job.SessionTitle, "waiting")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h.c.RunWorkflow(ctx, w.ID, time.Millisecond, false); err != nil || ctx.Err() != nil {
		t.Fatalf("driver: %v, %v", err, ctx.Err())
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Errorf("leases %+v", leases)
	}
	if b, _ := os.ReadFile(out); string(b) != "delivered\n" {
		t.Errorf("the report was delivered again: %q", b)
	}
}

// A driver that stopped after the research became ready and before it
// delivered the report: the driver started again for the lease delivers it,
// once, and only then exits.
func TestDriver_ARestartForALeaseDeliversAReportNotYetDelivered(t *testing.T) {
	h, crew := newResearchHarness(t)
	activeFixtureJob(crew)
	crew.inTurn["researcher/runtime"] = true
	out := filepath.Join(t.TempDir(), "deliveries")
	h.c.ReportCommand = []string{"/bin/sh", "-c", `echo delivered >> "$1"`, "report", out}
	w := h.createResearch(fixtureOptions())
	h.run(w.ID, 3)
	job := h.attempts(w.ID)[1]
	stale := time.Now().Add(-reportSettle - time.Minute)
	if err := os.Chtimes(filepath.Join(job.ArtifactsDir, ReportFile), stale, stale); err != nil {
		t.Fatal(err)
	}
	// The passes reach ready, as the driver's do, without its delivery.
	if w = h.run(w.ID, 80); w.State != StateReady || len(mustLeases(t, h.c)) != 1 {
		t.Fatalf("state %s, leases %+v", w.State, mustLeases(t, h.c))
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("delivered before any driver ran: %v", err)
	}
	setSessionStatus(h, job.SessionTitle, "waiting")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h.c.RunWorkflow(ctx, w.ID, time.Millisecond, false); err != nil || ctx.Err() != nil {
		t.Fatalf("driver: %v, %v", err, ctx.Err())
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Errorf("leases %+v", leases)
	}
	if b, _ := os.ReadFile(out); string(b) != "delivered\n" {
		t.Errorf("deliveries: %q", b)
	}
}
