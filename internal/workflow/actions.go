package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Pause stops new dispatches; running steps keep running and stay visible.
func (c *Controller) Pause(id string) error { return c.setPaused(id, true) }

// Resume lets the workflow dispatch again.
func (c *Controller) Resume(id string) error { return c.setPaused(id, false) }

func (c *Controller) setPaused(id string, paused bool) error {
	unlock, err := c.exclusive()
	if err != nil {
		return err
	}
	defer unlock()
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
// ids it recorded, or by an attempt's own title when a crash lost the id),
// marks unfinished attempts cancelled and releases an attempt's leases only
// when its processes are known to be gone: an agent session confirmed
// stopped, or a verifier that wrote its summary with no survivors after the
// stop. Worktrees, branches, commits and artifacts are kept.
func (c *Controller) Cancel(ctx context.Context, id string) (CancelResult, error) {
	var res CancelResult
	unlock, err := c.exclusive()
	if err != nil {
		return res, err
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	w, t, atts, err := c.load(id)
	if err != nil {
		return res, err
	}
	if w.State == StateCancelled {
		if IsResearchKind(t.Kind) {
			return c.releaseKeptLeases(ctx, w, atts)
		}
		return res, nil
	}
	safe := map[string]bool{}
	for _, a := range atts {
		if a.ExecState.Terminal() {
			continue
		}
		sid := a.SessionID
		if sid == "" && a.SessionTitle != "" {
			found, ok, err := c.Sessions.Find(ctx, a.SessionTitle)
			if err != nil {
				return res, fmt.Errorf("looking for session %s: %w", a.SessionTitle, err)
			}
			if ok {
				sid = found
			}
		}
		if sid == "" {
			safe[a.ID] = true // never started: nothing runs for it
			continue
		}
		if err := c.Sessions.Stop(ctx, sid); err != nil {
			return res, fmt.Errorf("stopping %s: %w", a.SessionTitle, err)
		}
		info, err := c.Sessions.Info(ctx, sid)
		if err != nil {
			return res, err
		}
		if !sessionEnded(info) {
			continue
		}
		res.Stopped = append(res.Stopped, sid)
		if a.Role == RoleVerify {
			safe[a.ID] = c.verifierSettled(ctx, a)
		} else {
			safe[a.ID] = true
		}
	}
	if IsCatalogKind(t.Kind) {
		// Sessions of finished steps stay open, the lead's between its
		// steps too: a cancelled workflow leaves none of them running.
		for _, a := range atts {
			if a.SessionID == "" || slices.Contains(res.Stopped, a.SessionID) {
				continue
			}
			if err := c.Sessions.Stop(ctx, a.SessionID); err != nil {
				return res, fmt.Errorf("stopping %s: %w", a.SessionTitle, err)
			}
			res.Stopped = append(res.Stopped, a.SessionID)
		}
	}
	// A research step that ended while its session could not be confirmed
	// stopped kept its device lease: that session is stopped again, and the
	// lease goes once it is gone.
	ended := map[string]bool{}
	if IsResearchKind(t.Kind) {
		held, err := c.Store.View().Leases()
		if err != nil {
			return res, err
		}
		for _, l := range held {
			a := byID(atts, l.AttemptID)
			if l.WorkflowID != w.ID || a == nil || !a.ExecState.Terminal() {
				continue // a step still running or blocked was stopped above
			}
			ended[a.ID] = c.stopStep(ctx, a)
		}
	}
	err = c.Store.Update(func(tx *Tx) error {
		leases, err := tx.Leases()
		if err != nil {
			return err
		}
		for _, a := range atts {
			if gone, ok := ended[a.ID]; ok {
				for _, l := range leases {
					switch {
					case l.AttemptID != a.ID:
					case gone:
						if err := tx.ReleaseLease(l.Resource, a.ID); err != nil {
							return err
						}
						res.Released = append(res.Released, l.Resource)
					default:
						res.Kept = append(res.Kept, l.Resource)
					}
				}
			}
			if a.ExecState.Terminal() {
				continue
			}
			for _, l := range leases {
				if l.AttemptID != a.ID {
					continue
				}
				if safe[a.ID] {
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
			w.Reason += "; leases kept until released by hand: " + strings.Join(res.Kept, ", ")
		}
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(id, "", "cancelled", res)
	})
	unlock()
	unlock = nil
	if err == nil && !c.DriverOf(w, t).Running {
		err = c.deliverReport(ctx, w)
	}
	return res, err
}

// releaseKeptLeases stops again the sessions whose device leases a cancel
// of research workflow w kept because they could not be confirmed stopped,
// and releases the leases of each one that has stopped now; the others
// stay kept. The caller holds the controller's lock.
func (c *Controller) releaseKeptLeases(ctx context.Context, w *Workflow, atts []*Attempt) (CancelResult, error) {
	var res CancelResult
	held, err := c.Store.View().Leases()
	if err != nil {
		return res, err
	}
	gone := map[string]bool{}
	for _, l := range held {
		if a := byID(atts, l.AttemptID); l.WorkflowID == w.ID && a != nil {
			if _, ok := gone[a.ID]; !ok {
				gone[a.ID] = c.stopStep(ctx, a)
			}
		}
	}
	if len(gone) == 0 {
		return res, nil
	}
	err = c.Store.Update(func(tx *Tx) error {
		leases, err := tx.Leases()
		if err != nil {
			return err
		}
		for _, l := range leases {
			g, ok := gone[l.AttemptID]
			switch {
			case !ok || l.WorkflowID != w.ID:
			case g:
				if err := tx.ReleaseLease(l.Resource, l.AttemptID); err != nil {
					return err
				}
				res.Released = append(res.Released, l.Resource)
				if err := tx.AddEvent(w.ID, l.AttemptID, "lease_released", map[string]any{"why": "the session of the cancelled step has stopped"}); err != nil {
					return err
				}
			default:
				res.Kept = append(res.Kept, l.Resource)
			}
		}
		if len(res.Released) == 0 {
			return nil
		}
		w.Reason = "cancelled by the user"
		if len(res.Kept) > 0 {
			w.Reason += "; leases kept until released by hand: " + strings.Join(res.Kept, ", ")
		}
		return tx.UpdateWorkflow(w)
	})
	return res, err
}

// verifierSettled waits for the summary of a stopped verifier: exec-check
// writes it only after it has killed its checks' process groups, so a
// summary without survivors proves the checks are gone. A device its
// checks did not leave in its agreed state is not free either.
func (c *Controller) verifierSettled(ctx context.Context, a *Attempt) bool {
	wait := c.CancelWait
	if wait <= 0 {
		wait = 15 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		sum, err := ReadVerificationSummary(filepath.Join(a.ArtifactsDir, SummaryFile), a)
		if err == nil {
			return len(sum.Survivors) == 0 && len(sum.Unsettled) == 0 && c.devicesSettled(a, sum)
		}
		if !errors.Is(err, ErrNoReport) || time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// RetryOptions change what a retried step runs with.
type RetryOptions struct {
	// Assignment replaces the role's assignment for the new attempt and
	// for later attempts of the role (an explicit, recorded change).
	Assignment *Assignment
	// Attempt picks the step to retry in a built-in workflow, where several
	// can wait at once. Default: the first blocked step, else the first
	// one waiting for input.
	Attempt string
}

// Retry starts a new attempt for the step that is blocked or waiting for
// input. The old attempt stays in the history; its session is stopped
// first when it belongs to a writer, so two writers never share a
// workspace, except a code workflow's lead: it gets the step again as a
// message, or is launched anew when it was deleted.
func (c *Controller) Retry(ctx context.Context, id string, o RetryOptions) (*Attempt, error) {
	unlock, err := c.exclusive()
	if err != nil {
		return nil, err
	}
	defer unlock()
	w, t, atts, err := c.load(id)
	if err != nil {
		return nil, err
	}
	if w.State == StateCancelled || w.State == StateReady {
		return nil, fmt.Errorf("workflow %s is %s", id, w.State)
	}
	switch familyOf(t.Kind) {
	case FamilyReview, FamilyWriting:
		return c.retryKind(ctx, w, t, atts, o)
	case FamilyResearch:
		return c.retryResearch(ctx, w, t, atts, o)
	case FamilyRefactoring:
		return c.retryRefactoring(ctx, w, t, atts, o)
	}
	lead := ""
	if codeLeadMode(t) {
		if o.Assignment != nil {
			return nil, errors.New("a built-in workflow has fixed agents; its steps cannot be reassigned")
		}
		lead = codeLead(atts)
	}
	old := live(atts)
	if old == nil && w.State == StateBlocked {
		if o.Attempt != "" {
			return nil, fmt.Errorf("workflow %s has no blocked step %s: retry without --step starts one more fix", id, o.Attempt)
		}
		return c.retryFix(id, w, t, atts, o)
	}
	if old == nil || (old.ExecState != ExecBlocked && old.ExecState != ExecWaitingInput) {
		return nil, fmt.Errorf("workflow %s has no blocked or waiting step to retry", id)
	}
	if o.Attempt != "" && o.Attempt != old.ID {
		return nil, fmt.Errorf("step %s of workflow %s is not the blocked or waiting one (%s)", o.Attempt, id, old.ID)
	}
	if lead != "" && old.Role != RoleCode {
		info, err := c.Sessions.Info(ctx, lead)
		if err != nil {
			return nil, err
		}
		if !info.Exists {
			return nil, errCodeLeadDeleted
		}
	}
	if old.Role == RoleCode && lead != "" {
		// A lead step is sent again to the lead, which must still be there.
		// It may have been blocked before it was bound to the session. A
		// deleted lead is launched anew by the next attempt.
		info, err := c.Sessions.Info(ctx, lead)
		if err != nil {
			return nil, err
		}
		if info.Exists && sessionEnded(info) {
			return nil, errors.New("the lead's session has ended; start it again in agent-deck (it keeps its conversation), then retry")
		}
	} else if old.SessionID != "" && old.Role != RoleVerify {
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
	if old.Role == RoleIntegrate {
		next.Workspace, next.Branch = c.integrationPlace(w, atts, next)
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

// retryFix is the exit from a workflow blocked with no live step: the fix
// limit was reached, or the integrated result failed its final check or
// review. It queues one more fix on the implementer's branch for the newest
// rejection, raising the fix limit by one when needed (recorded).
func (c *Controller) retryFix(id string, w *Workflow, t *Task, atts []*Attempt, o RetryOptions) (*Attempt, error) {
	code := byID(atts, t.CandidateAttemptID)
	var trig *Attempt
	for i := len(atts) - 1; i >= 0; i-- {
		if atts[i].Verdict == AccNeedsChanges {
			trig = atts[i]
			break
		}
	}
	if code == nil || trig == nil {
		return nil, fmt.Errorf("workflow %s is blocked without a rejected candidate; nothing to retry", id)
	}
	if o.Assignment != nil && o.Assignment.Tool == "" {
		return nil, errors.New("an assignment needs a tool")
	}
	var next *Attempt
	err := c.Store.Update(func(tx *Tx) error {
		extended := false
		if t.FixIterations >= w.FixLimit {
			w.FixLimit = t.FixIterations + 1
			extended = true
		}
		if o.Assignment != nil {
			w.Roles.Code = *o.Assignment
		}
		var err error
		if next, err = c.insertFix(tx, w, t, atts, code, trig, "retry after "+string(trig.Role)+" "+trig.ID+" rejected the candidate", o.Assignment); err != nil {
			return err
		}
		return tx.AddEvent(id, next.ID, "retry", map[string]any{"of": trig.ID, "fix_limit": w.FixLimit, "limit_extended": extended,
			"assignment": next.Assignment})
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
	unlock, err := c.exclusive()
	if err != nil {
		return err
	}
	defer unlock()
	return c.Store.Update(func(tx *Tx) error {
		w, err := tx.Workflow(id)
		if err != nil {
			return err
		}
		tasks, err := tx.Tasks(id)
		if err != nil {
			return err
		}
		if len(tasks) > 0 && IsCatalogKind(tasks[0].Kind) {
			return errors.New("a built-in workflow has fixed agents; they cannot be reassigned")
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
	unlock, err := c.exclusive()
	if err != nil {
		return err
	}
	defer unlock()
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
