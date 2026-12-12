package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// holdLock opens path and holds a flock on it until the test ends, as
// another process would (a flock belongs to the open file, not the process).
func holdLock(t *testing.T, path string, how int) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		f.Close()
		t.Fatalf("taking %s: %v", path, err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() })
	}
	t.Cleanup(release)
	return release
}

// recordStarts is a DriverStarter that records which workflows it started.
type recordStarts struct {
	mu  sync.Mutex
	ids []string
}

func (r *recordStarts) start(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, id)
	return nil
}

func (r *recordStarts) started() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ids...)
}

func setTask(t *testing.T, c *Controller, id string, change func(*Task)) {
	t.Helper()
	err := c.Store.Update(func(tx *Tx) error {
		tasks, err := tx.Tasks(id)
		if err != nil {
			return err
		}
		change(tasks[0])
		return tx.UpdateTask(tasks[0])
	})
	if err != nil {
		t.Fatal(err)
	}
}

func setState(t *testing.T, c *Controller, id string, s WorkflowState) {
	t.Helper()
	err := c.Store.Update(func(tx *Tx) error {
		w, err := tx.Workflow(id)
		if err != nil {
			return err
		}
		w.State = s
		return tx.UpdateWorkflow(w)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// runDriver runs workflow id's driver in a goroutine until the test ends.
func runDriver(t *testing.T, c *Controller, id string) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		done <- c.RunWorkflow(ctx, id, 5*time.Millisecond, false)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Error("the driver did not end after its context was cancelled")
		}
	})
	return done
}

func waitDriver(t *testing.T, c *Controller, id string, running bool) Driver {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		w, task, err := c.WorkflowAndTask(id)
		if err != nil {
			t.Fatal(err)
		}
		d := c.DriverOf(w, task)
		if d.Running == running {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("workflow %s: driver %s, want running=%v", id, d, running)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Each workflow has its own driver: a second driver of the same workflow
// is turned away, while another workflow's driver runs alongside.
func TestDriver_OnePerWorkflow(t *testing.T) {
	h := newHarness(t)
	a, b := h.create(goodCheck), h.create(goodCheck)
	BuildVersion = "v-test"
	t.Cleanup(func() { BuildVersion = "dev" })

	runDriver(t, h.c, a.ID)
	d := waitDriver(t, h.c, a.ID, true)
	if d.PID != os.Getpid() || d.Version != "v-test" {
		t.Errorf("driver of %s is %s, want this process at v-test", a.ID, d)
	}
	err := h.c.RunWorkflow(context.Background(), a.ID, time.Millisecond, true)
	if !errors.Is(err, ErrDriverBusy) {
		t.Fatalf("a second driver of %s: %v, want ErrDriverBusy", a.ID, err)
	}
	runDriver(t, h.c, b.ID)
	waitDriver(t, h.c, b.ID, true)
	if h.f.count("") == 0 {
		t.Error("the drivers launched no session")
	}
}

// An agent-deck from before per-workflow drivers drives the whole profile
// under controller.lock. While it runs, no driver starts and status says
// why; once a driver runs, such a build finds the lock taken.
func TestDriver_OlderAgentDeckDrivingTheProfile(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	legacy := holdLock(t, filepath.Join(h.c.Root, "controller.lock"), syscall.LOCK_EX)

	err := h.c.RunWorkflow(context.Background(), w.ID, time.Millisecond, true)
	if !errors.Is(err, ErrLegacyController) {
		t.Fatalf("RunWorkflow with an older controller running: %v, want ErrLegacyController", err)
	}
	var starts recordStarts
	d, err := h.c.EnsureDriver(w.ID, starts.start)
	if err != nil || len(starts.started()) != 0 {
		t.Fatalf("EnsureDriver started %v (err %v) while an older controller runs", starts.started(), err)
	}
	if !strings.Contains(d.String(), "older agent-deck") {
		t.Errorf("driver %q does not name the older agent-deck", d)
	}
	if h.f.count("") != 0 {
		t.Error("a session was launched while an older controller holds the profile")
	}

	legacy()
	runDriver(t, h.c, w.ID)
	waitDriver(t, h.c, w.ID, true)
	f, err := os.OpenFile(filepath.Join(h.c.Root, "controller.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("an older controller could take the profile lock while a driver runs")
	}
}

// A build never drives a workflow whose kind or spec version it does not
// know, and says what is needed.
func TestDriver_UnknownWorkflowIsNotDriven(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Task)
		want   string
	}{
		{"kind", nil, `does not know the "review-galaxy" workflow`},
		{"spec version", func(k *Task) { k.SpecVersion = maxSpecVersion + 1 }, "spec version 2 is newer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			w := h.create(goodCheck)
			if tt.change != nil {
				setTask(t, h.c, w.ID, tt.change)
			} else if _, err := h.c.Store.db.DB().Exec(`UPDATE wf_tasks SET kind = 'review-galaxy' WHERE workflow_id = ?`, w.ID); err != nil {
				t.Fatal(err)
			}
			err := h.c.RunWorkflow(context.Background(), w.ID, time.Millisecond, true)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("RunWorkflow: %v, want %q", err, tt.want)
			}
			var starts recordStarts
			d, err := h.c.EnsureDriver(w.ID, starts.start)
			if err != nil || len(starts.started()) != 0 {
				t.Fatalf("EnsureDriver started %v (err %v)", starts.started(), err)
			}
			if !strings.Contains(d.String(), tt.want) || !strings.Contains(d.String(), "use a newer agent-deck") {
				t.Errorf("driver %q, want %q and what to do", d, tt.want)
			}
			if _, err := os.Stat(h.c.driverLockPath(w.ID)); err == nil {
				t.Error("a build that cannot drive the workflow took its lock")
			}
		})
	}
}

// EnsureDrivers starts a driver only for unfinished workflows without one.
func TestDriver_EnsureStartsOnlyMissingDrivers(t *testing.T) {
	h := newHarness(t)
	running, missing, done := h.create(goodCheck), h.create(goodCheck), h.create(goodCheck)
	setState(t, h.c, done.ID, StateReady)
	runDriver(t, h.c, running.ID)
	waitDriver(t, h.c, running.ID, true)

	var starts recordStarts
	drivers, err := h.c.EnsureDrivers(starts.start)
	if err != nil {
		t.Fatal(err)
	}
	if got := starts.started(); len(got) != 1 || got[0] != missing.ID {
		t.Fatalf("started %v, want only %s", got, missing.ID)
	}
	if !drivers[running.ID].Running || !drivers[missing.ID].Started {
		t.Errorf("drivers %v", drivers)
	}
	if _, ok := drivers[done.ID]; ok {
		t.Error("a finished workflow got a driver")
	}
}

// A driver ends once its workflow is finished, so drivers do not pile up.
func TestDriver_EndsWithItsWorkflow(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	done := runDriver(t, h.c, w.ID)
	waitDriver(t, h.c, w.ID, true)
	setState(t, h.c, w.ID, StateCancelled)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("driver ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the driver kept running after its workflow was cancelled")
	}
	waitDriver(t, h.c, w.ID, false)
}

// A finished workflow leaves its agents' sessions open: the user reads and
// continues them, and neither its driver nor a later look at it stops them.
func TestDriver_LeavesTheSessionsOfAFinishedWorkflowOpen(t *testing.T) {
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 0)
	w := h.run(h.create(goodCheck).ID, 20)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q, want ready_for_user", w.State, w.Reason)
	}
	if err := h.c.RunWorkflow(context.Background(), w.ID, time.Millisecond, true); err != nil {
		t.Fatal(err)
	}
	var starts recordStarts
	if _, err := h.c.EnsureDriver(w.ID, starts.start); err != nil {
		t.Fatal(err)
	}
	if got := starts.started(); len(got) != 0 {
		t.Errorf("a finished workflow got a driver: %v", got)
	}
	_, _, atts, err := h.c.load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	agents := 0
	for _, a := range atts {
		if a.Role == RoleVerify || a.SessionID == "" {
			continue // the verifier is a program: its session ends with its checks
		}
		agents++
		if s := h.f.sessions[a.SessionID]; s.info.Status == "stopped" {
			t.Errorf("the session %s of a finished workflow was stopped", s.title)
		}
	}
	if agents == 0 {
		t.Fatal("the workflow has no agent sessions")
	}
}

// Looking at a driver must not turn away one that is starting.
func TestDriver_ProbeDoesNotTurnAwayADriver(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	probe := holdLock(t, h.c.driverLockPath(w.ID), syscall.LOCK_SH)
	go func() {
		time.Sleep(100 * time.Millisecond)
		probe()
	}()
	runDriver(t, h.c, w.ID)
	waitDriver(t, h.c, w.ID, true)
}

func TestDriver_TestBinaryStartsNoProcess(t *testing.T) {
	h := newHarness(t)
	h.c.Exe, h.c.Profile = os.Args[0], "_test"
	w := h.create(goodCheck)
	if err := h.c.ProcessStarter()(w.ID); err == nil {
		t.Fatal("ProcessStarter started the test binary as a driver")
	}
}

// sh reports success even when the binary is gone; the starter must not, or
// a TUI shows no reason and starts the missing driver again every pass.
func TestDriver_MissingBinaryIsAnError(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	plain := filepath.Join(t.TempDir(), "agent-deck")
	writeT(t, plain, "not a program")
	for _, exe := range []string{filepath.Join(t.TempDir(), "gone"), plain} {
		h.c.Exe, h.c.Profile = exe, "_test"
		err := h.c.ProcessStarter()(w.ID)
		if err == nil || !strings.Contains(err.Error(), "cannot run the agent-deck binary") {
			t.Errorf("%s: %v, want a missing-binary error", exe, err)
		}
	}
}

// A finished workflow needs no driver, and status says so instead of
// "not running".
func TestDriver_FinishedWorkflowNeedsNone(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	setState(t, h.c, w.ID, StateCancelled)
	got, err := h.c.Load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d := got.Driver; d.Running || !d.Done || d.String() != "not needed: the workflow is finished" {
		t.Fatalf("driver of a cancelled workflow: %+v %q", d, d.String())
	}
}

func TestDriver_DeliversReportAfterFinishing(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	out := filepath.Join(t.TempDir(), "report.json")
	h.c.ReportCommand = []string{"/bin/sh", "-c", `cat > "$1"`, "report", out}
	if err := h.c.RunWorkflow(context.Background(), w.ID, time.Millisecond, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("expected no report while the workflow is live, got %v", err)
	}
	setState(t, h.c, w.ID, StateCancelled)
	if err := h.c.RunWorkflow(context.Background(), w.ID, time.Millisecond, true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var received struct {
		Report
		FinishedAt time.Time `json:"finished_at"`
	}
	if err := json.Unmarshal(data, &received); err != nil {
		t.Fatal(err)
	}
	if received.WorkflowID != w.ID || received.State != StateCancelled || received.FinishedAt.IsZero() {
		t.Fatalf("unexpected delivered report: %s", data)
	}

	h.c.ReportCommand = []string{"/bin/false"}
	if err := h.c.RunWorkflow(context.Background(), w.ID, time.Millisecond, true); err == nil {
		t.Fatal("expected a delivery error for a failing command")
	}
	if h.c.ReportDeliveryError(w.ID) == "" {
		t.Fatal("delivery error is missing from workflow status")
	}
	h.c.ReportCommand = []string{"/bin/true"}
	if err := h.c.RunWorkflow(context.Background(), w.ID, time.Millisecond, true); err != nil {
		t.Fatal(err)
	}
	if h.c.ReportDeliveryError(w.ID) != "" {
		t.Fatal("successful retry did not clear the delivery error")
	}

}

func TestCancelDeliversReportWithoutDriver(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	out := filepath.Join(t.TempDir(), "cancelled.json")
	h.c.ReportCommand = []string{"/bin/sh", "-c", `cat > "$1"`, "report", out}
	if _, err := h.c.Cancel(context.Background(), w.ID); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.State != StateCancelled {
		t.Fatalf("reported state %q", report.State)
	}
}
