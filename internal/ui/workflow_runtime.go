package ui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/safego"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// Each workflow runs in its own driver process (`agent-deck workflow run
// <id>`), which keeps running after the TUI quits. The TUI only looks
// after them: every workflowTickInterval it starts the driver of each
// workflow that needs one and has none, as after a reboot or a crash. Any
// number of TUIs can do that at once; a workflow's lock lets one driver
// run. User actions (pause, cancel, retry, ...) run in the TUI itself and
// are safe across processes.

const (
	// workflowTickInterval paces the supervisor.
	workflowTickInterval = 5 * time.Second
	// workflowStopWait bounds the wait for the supervisor at quit.
	workflowStopWait = 10 * time.Second
)

var errWorkflowNoState = errors.New("workflow state is not available (no state database)")

// workflowSupervisor starts the drivers workflows need.
type workflowSupervisor interface {
	EnsureDrivers() (map[string]workflow.Driver, error)
}

// processSupervisor starts drivers as background agent-deck processes.
type processSupervisor struct {
	c     *workflow.Controller
	start workflow.DriverStarter
}

func (s processSupervisor) EnsureDrivers() (map[string]workflow.Driver, error) {
	return s.c.EnsureDrivers(s.start)
}

// workflowRuntime owns the supervisor goroutine. Whoever calls
// startWorkflowRuntime owns the runtime and must call Stop, which joins the
// goroutine; for the TUI that is Home.performFinalShutdown.
type workflowRuntime struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.Mutex
	err error // why the last pass could not start a driver
}

// startWorkflowRuntime starts sup's loop in a goroutine.
func startWorkflowRuntime(sup workflowSupervisor, interval time.Duration) *workflowRuntime {
	ctx, cancel := context.WithCancel(context.Background())
	rt := &workflowRuntime{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	safego.Go(uiLog, "workflow_supervisor", func() {
		defer close(rt.done)
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			_, err := sup.EnsureDrivers()
			rt.mu.Lock()
			if err != nil && (rt.err == nil || rt.err.Error() != err.Error()) {
				uiLog.Warn("workflow_driver_start_failed", slog.String("error", err.Error()))
			}
			rt.err = err
			rt.mu.Unlock()
			timer.Reset(interval)
		}
	})
	return rt
}

// Context is cancelled by Stop. User actions run under it so that a Cancel
// that waits for sessions to stop does not hold up quitting.
func (rt *workflowRuntime) Context() context.Context {
	if rt == nil {
		return context.Background()
	}
	return rt.ctx
}

// Err is why the last pass could not start a driver, nil when it could.
func (rt *workflowRuntime) Err() error {
	if rt == nil {
		return nil
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.err
}

// Stop cancels the supervisor and waits up to wait for it to end. It
// reports whether the goroutine ended. Drivers keep running. Stop is
// idempotent and safe on a nil runtime.
func (rt *workflowRuntime) Stop(wait time.Duration) bool {
	if rt == nil {
		return true
	}
	rt.cancel()
	select {
	case <-rt.done:
		return true
	case <-time.After(wait):
		return false
	}
}

// newWorkflowController builds a controller on the TUI's own state database
// for the resolved profile, the same directory `agent-deck workflow` uses, so
// the driver locks are shared with it.
func newWorkflowController(profile string) (*workflow.Controller, error) {
	db := statedb.GetGlobal()
	if db == nil {
		return nil, errWorkflowNoState
	}
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return nil, fmt.Errorf("resolving profile for workflows: %w", err)
	}
	dbPath, err := session.GetDBPathForProfile(resolved)
	if err != nil {
		return nil, fmt.Errorf("resolving state path for workflows: %w", err)
	}
	return workflow.NewController(db, filepath.Dir(dbPath), resolved, workflow.SelfExe()), nil
}
