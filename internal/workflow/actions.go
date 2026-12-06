package workflow

import (
	"context"
	"errors"
	"fmt"
)

// Pause stops new dispatches; running steps keep running and stay visible.
func (c *Controller) Pause(id string) error { return c.setPaused(id, true) }

// Resume lets the workflow dispatch again.
func (c *Controller) Resume(id string) error { return c.setPaused(id, false) }

func (c *Controller) setPaused(id string, paused bool) error {
	return c.Store.Update(func(tx *Tx) error {
		w, err := tx.Workflow(id)
		if err != nil {
			return err
		}
		if w.State == StateCancelled {
			return fmt.Errorf("workflow %s is cancelled", id)
		}
		if w.Paused == paused {
			return nil
		}
		w.Paused = paused
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		kind := "resumed"
		if paused {
			kind = "paused"
		}
		return tx.AddEvent(id, "", kind, nil)
	})
}

// CancelResult says what a cancel did.
type CancelResult struct {
	Stopped  []string `json:"stopped_sessions"`
	Released []string `json:"released_leases"`
	Kept     []string `json:"kept_leases,omitempty"` // a session could not be confirmed stopped
}

// Cancel stops the sessions this workflow started, and only those (by the
// ids it recorded), marks unfinished attempts cancelled and releases each
// attempt's leases once its session is confirmed stopped. Worktrees,
// branches, commits and artifacts are kept.
func (c *Controller) Cancel(ctx context.Context, id string) (CancelResult, error) {
	var res CancelResult
	w, t, atts, err := c.load(id)
	if err != nil {
		return res, err
	}
	stopped := map[string]bool{}
	for _, a := range atts {
		if a.SessionID == "" || a.ExecState.Terminal() {
			continue
		}
		if err := c.Sessions.Stop(ctx, a.SessionID); err != nil {
			return res, fmt.Errorf("stopping %s: %w", a.SessionTitle, err)
		}
		info, err := c.Sessions.Info(ctx, a.SessionID)
		if err != nil {
			return res, err
		}
		if sessionEnded(info) {
			stopped[a.ID] = true
			res.Stopped = append(res.Stopped, a.SessionID)
		}
	}
	err = c.Store.Update(func(tx *Tx) error {
		leases, err := tx.Leases()
		if err != nil {
			return err
		}
		for _, a := range atts {
			if a.ExecState.Terminal() {
				continue
			}
			mine := a.SessionID == "" || stopped[a.ID]
			for _, l := range leases {
				if l.AttemptID != a.ID {
					continue
				}
				if mine {
					if err := tx.ReleaseLease(l.Resource, a.ID); err != nil {
						return err
					}
					res.Released = append(res.Released, l.Resource)
				} else {
					res.Kept = append(res.Kept, l.Resource)
				}
			}
			a.ExecState, a.Reason, a.FinishedAt = ExecCancelled, "cancelled by the user", c.now()
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
		}
		t.ExecState, t.Reason = ExecCancelled, "cancelled by the user"
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		w.State, w.Reason = StateCancelled, "cancelled by the user"
		if len(res.Kept) > 0 {
			w.Reason += "; some sessions did not confirm the stop, their leases are kept"
		}
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(id, "", "cancelled", res)
	})
	return res, err
}

// RetryOptions change what a retried step runs with.
type RetryOptions struct {
	// Assignment replaces the role's assignment for the new attempt and
	// for later attempts of the role (an explicit, recorded change).
	Assignment *Assignment
}

// Retry starts a new attempt for the step that is blocked or waiting for
// input. The old attempt stays in the history; its session is stopped
// first when it belongs to a writer, so two writers never share a
// workspace.
func (c *Controller) Retry(ctx context.Context, id string, o RetryOptions) (*Attempt, error) {
	w, t, atts, err := c.load(id)
	if err != nil {
		return nil, err
	}
	if w.State == StateCancelled || w.State == StateReady {
		return nil, fmt.Errorf("workflow %s is %s", id, w.State)
	}
	old := live(atts)
	if old == nil || (old.ExecState != ExecBlocked && old.ExecState != ExecWaitingInput) {
		return nil, fmt.Errorf("workflow %s has no blocked or waiting step to retry", id)
	}
	if old.SessionID != "" && old.Role != RoleVerify {
		if err := c.Sessions.Stop(ctx, old.SessionID); err != nil {
			return nil, fmt.Errorf("stopping %s: %w", old.SessionTitle, err)
		}
	}
	if old.Role == RoleVerify {
		// A verifier that ended without a summary keeps its leases; only a
		// session confirmed gone frees them for the new attempt.
		if old.SessionID != "" {
			info, err := c.Sessions.Info(ctx, old.SessionID)
			if err != nil {
				return nil, err
			}
			if !sessionEnded(info) {
				return nil, fmt.Errorf("verifier session %s is still running; stop it first", old.SessionTitle)
			}
		}
	}
	next := c.newAttempt(w, t, len(atts)+1, old.Role, old.Phase)
	if o.Assignment != nil {
		if old.Role != RoleCode && old.Role != RoleReview && old.Role != RoleThink {
			return nil, fmt.Errorf("the %s step has no agent assignment", old.Role)
		}
		next.Assignment = *o.Assignment
	}
	next.PrevAttemptID, next.SubjectAttemptID = old.ID, old.SubjectAttemptID
	next.Workspace, next.Branch, next.BaseCommit = old.Workspace, old.Branch, old.BaseCommit
	next.CandidateCommit, next.CandidateTree = old.CandidateCommit, old.CandidateTree
	if old.Role == RoleVerify || old.Role == RoleReview || old.Role == RoleThink {
		// A fresh checkout for the new attempt: the old one is evidence.
		next.Workspace = c.attemptWorkspace(w, next)
	}
	if old.Role == RoleCode {
		next.PrevAttemptID = old.ID
	}
	err = c.Store.Update(func(tx *Tx) error {
		old.ExecState, old.FinishedAt = ExecFailed, c.now()
		if old.Reason == "" {
			old.Reason = "retried"
		}
		if err := tx.UpdateAttempt(old); err != nil {
			return err
		}
		if old.Role == RoleVerify || old.SessionID == "" {
			if err := releaseLeases(tx, old.ID); err != nil {
				return err
			}
		}
		if old.Role == RoleCode {
			if err := tx.ReleaseLease("workspace:"+old.Workspace, old.ID); err != nil {
				return err
			}
		}
		if o.Assignment != nil {
			switch old.Role {
			case RoleCode:
				w.Roles.Code = *o.Assignment
			case RoleReview:
				w.Roles.Review = *o.Assignment
			case RoleThink:
				as := *o.Assignment
				w.Roles.Think = &as
			}
		}
		t.ExecState, t.Reason = ExecRunning, ""
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		w.State, w.Reason = StateActive, ""
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		return tx.AddEvent(id, next.ID, "retry", map[string]any{"of": old.ID, "assignment": next.Assignment})
	})
	if err != nil {
		return nil, err
	}
	return next, nil
}

// Assign changes a role's assignment for attempts that have not started.
// A started attempt keeps what it was launched with; use Retry to rerun it.
func (c *Controller) Assign(id string, role Role, as Assignment) error {
	if as.Tool == "" {
		return errors.New("an assignment needs a tool")
	}
	return c.Store.Update(func(tx *Tx) error {
		w, err := tx.Workflow(id)
		if err != nil {
			return err
		}
		switch role {
		case RoleCode:
			w.Roles.Code = as
		case RoleReview:
			w.Roles.Review = as
		case RoleThink:
			a := as
			w.Roles.Think = &a
		default:
			return fmt.Errorf("role %s has no agent assignment", role)
		}
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		tasks, err := tx.Tasks(id)
		if err != nil {
			return err
		}
		for _, t := range tasks {
			atts, err := tx.Attempts(t.ID)
			if err != nil {
				return err
			}
			for _, a := range atts {
				if a.Role == role && a.ExecState == ExecQueued && a.SessionID == "" {
					a.Assignment = as
					if err := tx.UpdateAttemptAssignment(a); err != nil {
						return err
					}
				}
			}
		}
		return tx.AddEvent(id, "", "assigned", map[string]any{"role": role, "assignment": as})
	})
}

// ReleaseLease frees a lease by hand, for a verifier that ended without a
// summary once the user has confirmed the resource is free.
func (c *Controller) ReleaseLease(resource string) error {
	return c.Store.Update(func(tx *Tx) error {
		leases, err := tx.Leases()
		if err != nil {
			return err
		}
		for _, l := range leases {
			if l.Resource == resource {
				if err := tx.ReleaseLease(resource, l.AttemptID); err != nil {
					return err
				}
				return tx.AddEvent(l.WorkflowID, l.AttemptID, "lease_released_by_user", resource)
			}
		}
		return fmt.Errorf("no lease on %s", resource)
	})
}
