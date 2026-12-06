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

// The TUI drives the profile's workflows while it is open: a workflow
// controller runs in a goroutine and ticks every workflowTickInterval. Only
// one process drives a profile at a time (a lock under the profile's
// workflows directory); when another TUI or `agent-deck workflow run` holds
// it, this TUI still lists the workflows and still takes user actions
// (pause, cancel, retry, ...), which are safe across processes, but starts
// no steps itself.

const (
	// workflowTickInterval paces the controller.
	workflowTickInterval = 5 * time.Second
	// workflowStopWait bounds the wait for the controller at quit: its last
	// tick has to see the cancelled context and end its steps.
	workflowStopWait = 10 * time.Second
)

var errWorkflowNoState = errors.New("workflow state is not available (no state database)")

// workflowRunner is the controller loop as the runtime needs it.
// *workflow.Controller implements it.
type workflowRunner interface {
	Run(ctx context.Context, interval time.Duration, once bool) error
}

// workflowRuntime owns the controller goroutine. Whoever calls
// startWorkflowRuntime owns the runtime and must call Stop, which joins the
// goroutine; for the TUI that is Home.performFinalShutdown.
type workflowRuntime struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu   sync.Mutex
	busy bool  // another process holds the controller lock
	err  error // why the loop ended, other than busy or a clean stop
}

// startWorkflowRuntime starts run's controller loop in a goroutine.
func startWorkflowRuntime(run workflowRunner, interval time.Duration) *workflowRuntime {
	ctx, cancel := context.WithCancel(context.Background())
	rt := &workflowRuntime{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	safego.Go(uiLog, "workflow_controller", func() {
		defer close(rt.done)
		err := run.Run(ctx, interval, false)
		rt.mu.Lock()
		defer rt.mu.Unlock()
		switch {
		case err == nil, errors.Is(err, context.Canceled):
		case errors.Is(err, workflow.ErrControllerBusy):
			rt.busy = true
		default:
			rt.err = err
			uiLog.Warn("workflow_controller_stopped", slog.String("error", err.Error()))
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

// Busy reports that another process drives the workflows of this profile.
func (rt *workflowRuntime) Busy() bool {
	if rt == nil {
		return false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.busy
}

// Err is the failure that ended the controller loop, nil when it runs, is
// busy or stopped cleanly.
func (rt *workflowRuntime) Err() error {
	if rt == nil {
		return nil
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.err
}

// Stop cancels the controller and waits up to wait for it to finish its last
// tick. It reports whether the goroutine ended. Stop is idempotent and safe
// on a nil runtime.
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
// the controller lock excludes a second driver in either process.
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

// workflowHome is the Home's workflow state.
type workflowHome struct {
	rt *workflowRuntime
}

// startWorkflows starts the controller for the TUI. It does nothing for a
// headless Home (no TUI keeps it alive), in tests that disable background
// workers, or without a state database.
func (h *Home) startWorkflows() {
	if h.headless || !homeBackgroundWorkersEnabled || h.workflows.rt != nil {
		return
	}
	c, err := newWorkflowController(h.profile)
	if err != nil {
		if !errors.Is(err, errWorkflowNoState) {
			uiLog.Warn("workflow_controller_unavailable", slog.String("error", err.Error()))
		}
		return
	}
	h.workflows.rt = startWorkflowRuntime(c, workflowTickInterval)
}

// stopWorkflows joins the controller goroutine started by startWorkflows.
func (h *Home) stopWorkflows(wait time.Duration) {
	if !h.workflows.rt.Stop(wait) {
		uiLog.Warn("workflow_controller_stop_timeout")
	}
}
