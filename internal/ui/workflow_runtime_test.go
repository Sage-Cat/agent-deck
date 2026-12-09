package ui

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// fakeWorkflowSupervisor stands in for the driver supervisor: it counts its
// passes and returns the error set for them.
type fakeWorkflowSupervisor struct {
	mu     sync.Mutex
	err    error
	passes int
	pass   chan struct{}
	// block, when set, holds every pass until it is closed; entered says
	// a pass has started.
	block   chan struct{}
	entered chan struct{}
}

func newFakeWorkflowSupervisor(err error) *fakeWorkflowSupervisor {
	return &fakeWorkflowSupervisor{err: err, pass: make(chan struct{}, 100)}
}

func (f *fakeWorkflowSupervisor) EnsureDrivers() (map[string]workflow.Driver, error) {
	if f.block != nil {
		f.entered <- struct{}{}
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.passes++
	f.pass <- struct{}{}
	return nil, f.err
}

func (f *fakeWorkflowSupervisor) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeWorkflowSupervisor) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.passes
}

func TestWorkflowRuntime_PassesUntilStopped(t *testing.T) {
	sup := newFakeWorkflowSupervisor(nil)
	rt := startWorkflowRuntime(sup, 5*time.Millisecond)
	// The first pass runs at once, later ones every interval: a driver
	// that is gone is started again without anyone asking.
	for i := 0; i < 3; i++ {
		select {
		case <-sup.pass:
		case <-time.After(5 * time.Second):
			t.Fatalf("pass %d never ran", i+1)
		}
	}
	if !rt.Stop(5 * time.Second) {
		t.Fatal("Stop did not join the supervisor goroutine")
	}
	after := sup.count()
	time.Sleep(30 * time.Millisecond)
	if sup.count() != after {
		t.Error("the supervisor kept passing after Stop")
	}
	if rt.Context().Err() == nil {
		t.Error("the runtime context is still live after Stop; actions would outlive the TUI")
	}
	if !rt.Stop(time.Second) {
		t.Error("a second Stop must be a no-op that still reports joined")
	}
}

func TestWorkflowRuntime_ErrIsTheLastPass(t *testing.T) {
	boom := errors.New("starting the driver of workflow wf1: exec failed")
	sup := newFakeWorkflowSupervisor(boom)
	rt := startWorkflowRuntime(sup, 5*time.Millisecond)
	t.Cleanup(func() { rt.Stop(5 * time.Second) })
	<-sup.pass
	deadline := time.Now().Add(5 * time.Second)
	for !errors.Is(rt.Err(), boom) {
		if time.Now().After(deadline) {
			t.Fatalf("Err() = %v, want %v", rt.Err(), boom)
		}
		time.Sleep(time.Millisecond)
	}
	sup.setErr(nil)
	for rt.Err() != nil {
		if time.Now().After(deadline) {
			t.Fatal("a good pass did not clear the error")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestWorkflowRuntime_StopTimesOutOnAStuckSupervisor(t *testing.T) {
	sup := newFakeWorkflowSupervisor(nil)
	sup.block, sup.entered = make(chan struct{}), make(chan struct{}, 100)
	rt := startWorkflowRuntime(sup, time.Second)
	// A Stop before the first pass joins at once; the supervisor must be
	// stuck inside a pass first.
	<-sup.entered
	if rt.Stop(30 * time.Millisecond) {
		t.Error("Stop claimed a join while the supervisor was stuck")
	}
	close(sup.block)
	if !rt.Stop(5 * time.Second) {
		t.Error("Stop did not join once the supervisor let go")
	}
}

func TestWorkflowRuntime_NilIsSafe(t *testing.T) {
	var rt *workflowRuntime
	if !rt.Stop(time.Millisecond) || rt.Err() != nil || rt.Context() == nil {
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
				t.Fatal("a supervisor was started where none must run")
			}
			h.stopWorkflows(time.Millisecond) // nothing to join; must not panic
		})
	}
}

func TestHome_StopWorkflowsJoinsTheSupervisor(t *testing.T) {
	sup := newFakeWorkflowSupervisor(nil)
	h := &Home{}
	h.workflows.rt = startWorkflowRuntime(sup, time.Second)
	<-sup.pass
	h.stopWorkflows(5 * time.Second)
	select {
	case <-h.workflows.rt.done:
	default:
		t.Fatal("stopWorkflows returned before the supervisor goroutine ended")
	}
}
