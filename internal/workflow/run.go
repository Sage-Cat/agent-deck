package workflow

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// ErrControllerBusy means another process already drives this profile's
// workflows.
var ErrControllerBusy = errors.New("another workflow controller (a TUI or workflow run) is running for this profile")

// Run drives the profile's workflows until ctx ends: it takes the
// profile's controller lock (ErrControllerBusy when another process holds
// it) and ticks every interval. once makes a single pass. It returns only
// after its last tick has finished, so a caller that cancels ctx and waits
// for Run has joined it.
func (c *Controller) Run(ctx context.Context, interval time.Duration, once bool) error {
	release, ok, err := TryControllerLock(c.Root)
	if err != nil {
		return err
	}
	if !ok {
		return ErrControllerBusy
	}
	defer release()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		if err := c.Tick(ctx); err != nil && !errors.Is(err, context.Canceled) {
			wfLog.Warn("workflow_tick_failed", slog.String("error", err.Error()))
		}
		if once {
			return nil
		}
		timer.Reset(interval)
	}
}

// View is a workflow as the UI shows it: the rows, the step that runs or
// waits, and the leases it holds.
type View struct {
	Workflow *Workflow
	Task     *Task
	Attempts []*Attempt
	// Live is the newest unfinished attempt, nil when none.
	Live   *Attempt
	Leases []Lease
	// Kind is the catalog kind of a built-in workflow (code, review,
	// review-deep), "" for a workflow with chosen roles.
	Kind string
	// Running lists every unfinished attempt, oldest first: a review runs
	// several at once.
	Running []*Attempt
	// LeadSessionID is the session of a built-in workflow's lead, the
	// parent of all its other sessions; "" until it is launched.
	LeadSessionID string
	// ResultPath is where a built-in review writes its result; "" for code,
	// whose result is the integration commit.
	ResultPath string
}

// NeedsUser reports whether the workflow waits for the user: an answer, a
// retry, an assignment or a cancel.
func (v View) NeedsUser() bool {
	return v.Workflow.State == StateWaitingInput || v.Workflow.State == StateBlocked
}

// Load reads one workflow for display.
func (c *Controller) Load(id string) (View, error) {
	w, t, atts, err := c.load(id)
	if err != nil {
		return View{}, err
	}
	leases, err := c.Store.View().Leases()
	if err != nil {
		return View{}, err
	}
	v := View{Workflow: w, Task: t, Attempts: atts, Live: live(atts)}
	for _, a := range atts {
		if !a.ExecState.Terminal() {
			v.Running = append(v.Running, a)
		}
	}
	switch {
	case IsReviewKind(t.Kind):
		v.Kind, v.LeadSessionID, v.ResultPath = t.Kind, leadSession(atts), c.ResultPath(w)
	case codeLeadMode(t):
		v.Kind, v.LeadSessionID = t.Kind, codeLead(atts)
	}
	for _, l := range leases {
		if l.WorkflowID == id {
			v.Leases = append(v.Leases, l)
		}
	}
	return v, nil
}

// List reads every workflow for display, newest first.
func (c *Controller) List() ([]View, error) {
	wfs, err := c.Store.View().Workflows()
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(wfs))
	for _, w := range wfs {
		v, err := c.Load(w.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
