package ui

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// fakeWorkflowRunner stands in for the controller loop: it blocks until its
// context ends, like Controller.Run, or returns a canned error at once.
type fakeWorkflowRunner struct {
	err      error
	started  chan struct{}
	finished atomic.Bool
	interval time.Duration
	once     bool
}

func newFakeWorkflowRunner(err error) *fakeWorkflowRunner {
	return &fakeWorkflowRunner{err: err, started: make(chan struct{})}
}

func (f *fakeWorkflowRunner) Run(ctx context.Context, interval time.Duration, once bool) error {
	f.interval, f.once = interval, once
	close(f.started)
	defer f.finished.Store(true)
	if f.err != nil {
		return f.err
	}
	<-ctx.Done()
	// A real controller finishes its last tick after the cancel.
	time.Sleep(20 * time.Millisecond)
	return nil
}

func TestWorkflowRuntime_StopJoinsTheController(t *testing.T) {
	run := newFakeWorkflowRunner(nil)
	rt := startWorkflowRuntime(run, 7*time.Second)
	<-run.started
	if run.finished.Load() {
		t.Fatal("controller ended before Stop")
	}
	if !rt.Stop(5 * time.Second) {
		t.Fatal("Stop did not join the controller goroutine")
	}
	if !run.finished.Load() {
		t.Fatal("Stop returned while the controller was still running")
	}
	if run.interval != 7*time.Second || run.once {
		t.Fatalf("controller ran with interval %v once %v, want 7s continuous", run.interval, run.once)
	}
	if rt.Context().Err() == nil {
		t.Error("the runtime context is still live after Stop; actions would outlive the TUI")
	}
	if !rt.Stop(time.Second) {
		t.Error("a second Stop must be a no-op that still reports joined")
	}
	if rt.Busy() || rt.Err() != nil {
		t.Errorf("clean stop reported busy=%v err=%v", rt.Busy(), rt.Err())
	}
}

func TestWorkflowRuntime_Outcomes(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name     string
		err      error
		wantBusy bool
		wantErr  error
	}{
		{"another process holds the lock", workflow.ErrControllerBusy, true, nil},
		{"wrapped busy", errors.Join(errors.New("ctx"), workflow.ErrControllerBusy), true, nil},
		{"loop failed", boom, false, boom},
		{"cancelled", context.Canceled, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := newFakeWorkflowRunner(tt.err)
			rt := startWorkflowRuntime(run, time.Second)
			if !rt.Stop(5 * time.Second) {
				t.Fatal("goroutine not joined")
			}
			if rt.Busy() != tt.wantBusy {
				t.Errorf("Busy() = %v, want %v", rt.Busy(), tt.wantBusy)
			}
			if !errors.Is(rt.Err(), tt.wantErr) || (tt.wantErr == nil && rt.Err() != nil) {
				t.Errorf("Err() = %v, want %v", rt.Err(), tt.wantErr)
			}
		})
	}
}

func TestWorkflowRuntime_StopTimesOutOnAStuckController(t *testing.T) {
	release := make(chan struct{})
	run := &stuckWorkflowRunner{release: release}
	rt := startWorkflowRuntime(run, time.Second)
	if rt.Stop(30 * time.Millisecond) {
		t.Error("Stop claimed a join while the controller was stuck")
	}
	close(release)
	if !rt.Stop(5 * time.Second) {
		t.Error("Stop did not join once the controller let go")
	}
}

type stuckWorkflowRunner struct{ release chan struct{} }

func (s *stuckWorkflowRunner) Run(context.Context, time.Duration, bool) error {
	<-s.release
	return nil
}

func TestWorkflowRuntime_NilIsSafe(t *testing.T) {
	var rt *workflowRuntime
	if !rt.Stop(time.Millisecond) || rt.Busy() || rt.Err() != nil || rt.Context() == nil {
		t.Fatal("a nil runtime must be inert")
	}
}

func TestHome_StartWorkflowsIsGated(t *testing.T) {
	tests := []struct {
		name     string
		headless bool
		workers  bool
	}{
		{"headless web server", true, true},
		{"background workers disabled", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old := homeBackgroundWorkersEnabled
			homeBackgroundWorkersEnabled = tt.workers
			t.Cleanup(func() { homeBackgroundWorkersEnabled = old })
			h := &Home{headless: tt.headless}
			h.startWorkflows()
			if h.workflows.rt != nil {
				t.Fatal("a controller was started where none must run")
			}
			h.stopWorkflows(time.Millisecond) // nothing to join; must not panic
		})
	}
}

func TestHome_StopWorkflowsJoinsTheController(t *testing.T) {
	run := newFakeWorkflowRunner(nil)
	h := &Home{}
	h.workflows.rt = startWorkflowRuntime(run, time.Second)
	<-run.started
	h.stopWorkflows(5 * time.Second)
	if !run.finished.Load() {
		t.Fatal("stopWorkflows returned before the controller goroutine ended")
	}
}
