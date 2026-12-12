package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// What the user does to a refactoring workflow besides create and cancel:
// retry a blocked step, extend an exhausted limit, approve a gate.

// retryRefactoring runs a blocked or waiting step again in a fresh session,
// or lifts the workflow's hold: an exhausted limit is raised by one, a
// gate is checked again. An approval is never given by retry.
func (c *Controller) retryRefactoring(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, o RetryOptions) (*Attempt, error) {
	if o.Assignment != nil {
		return nil, errors.New("a built-in workflow has fixed agents; its steps cannot be reassigned")
	}
	k, ok := LookupKind(t.Kind)
	if !ok {
		return nil, fmt.Errorf("unknown workflow kind %q", t.Kind)
	}
	st, err := c.Store.View().RefactorState(w.ID)
	if err != nil {
		return nil, err
	}
	old := retryTarget(atts, o.Attempt)
	if old == nil {
		if o.Attempt != "" {
			return nil, fmt.Errorf("step %s of workflow %s is not blocked or waiting", o.Attempt, w.ID)
		}
		if st.Hold == nil {
			return nil, fmt.Errorf("workflow %s has no blocked or waiting step to retry", w.ID)
		}
		return c.liftHold(ctx, k, w, t, st, atts)
	}
	if err := c.freeForRetry(ctx, old); err != nil {
		return nil, err
	}
	next, err := c.rerun(k, w, t, st, atts, old, "retried")
	if err != nil {
		return nil, err
	}
	return next, nil
}

// freeForRetry stops a step's session before it runs again. The lead keeps
// its session: it must still be running, or be gone (the next step then
// launches it again). A verifier that still holds a lease is refused: only
// the user can tell that the devices are free.
func (c *Controller) freeForRetry(ctx context.Context, old *Attempt) error {
	if old.Role == RoleLead {
		if old.SessionID == "" {
			return nil
		}
		info, err := c.Sessions.Info(ctx, old.SessionID)
		if err != nil {
			return err
		}
		if info.Exists && sessionEnded(info) {
			return errors.New("the lead's session has ended; start it again in agent-deck (it keeps its conversation), then retry")
		}
		return nil
	}
	if old.Role == RoleVerify {
		leases, err := c.Store.View().Leases()
		if err != nil {
			return err
		}
		var held []string
		for _, l := range leases {
			if l.AttemptID == old.ID {
				held = append(held, l.Resource)
			}
		}
		if len(held) > 0 {
			return fmt.Errorf("step %s still holds %s: its processes or devices may still run; check them, release each with `agent-deck workflow release-lease <resource>`, then retry",
				old.ID, strings.Join(held, ", "))
		}
	}
	if old.SessionID != "" {
		if err := c.Sessions.Stop(ctx, old.SessionID); err != nil {
			return fmt.Errorf("stopping %s: %w", old.SessionTitle, err)
		}
	}
	return nil
}

// rerun queues a new attempt of the same step: the same role, label, ref
// and commit, so it counts once in place of the old one.
func (c *Controller) rerun(k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt, old *Attempt, why string) (*Attempt, error) {
	next := c.newRefactorAttempt(w, t, k, len(atts)+1, old.Role, old.Phase, k.slotOf(old), refactorRef(old), old.CandidateCommit)
	next.PrevAttemptID, next.SnapshotID = old.ID, old.SnapshotID
	if old.Role == RoleIntegrate {
		next.Workspace, next.Branch, next.SnapshotID = old.Workspace, old.Branch, ""
		if in := st.integration(); in != nil && in.AttemptID == old.ID {
			in.AttemptID = next.ID
		}
	}
	if old.Role == RoleVerify && old.Phase == PhaseDevice {
		if in := st.integration(); in != nil {
			in.DeviceAttempts = append(in.DeviceAttempts, next.ID)
		}
	}
	st.Hold = nil
	err := c.Store.Update(func(tx *Tx) error {
		if !old.ExecState.Terminal() {
			old.ExecState, old.FinishedAt = ExecFailed, c.now()
			if old.Reason == "" {
				old.Reason = why
			}
			if err := tx.UpdateAttempt(old); err != nil {
				return err
			}
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		if err := tx.UpdateRefactorState(st); err != nil {
			return err
		}
		w.State, w.Reason = StateActive, ""
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, next.ID, "retry", map[string]any{"of": old.ID, "why": why})
	})
	return next, err
}

// liftHold lifts a hold the user retries: a limit is raised by one and the
// extension recorded; a gate is checked again, with its step run again
// when the hold names one.
func (c *Controller) liftHold(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt) (*Attempt, error) {
	h := *st.Hold
	switch h.Kind {
	case HoldApproval:
		return nil, fmt.Errorf("workflow %s waits for your approval of the %s gate: agent-deck workflow approve %s --gate %s", w.ID, h.Gate, w.ID, h.Gate)
	case HoldLimit:
		to := 0
		switch h.Limit {
		case "max_cycles":
			st.Limits.MaxCycles++
			to = st.Limits.MaxCycles
		case "repairs_per_cycle":
			st.Limits.RepairsPerCycle++
			to = st.Limits.RepairsPerCycle
		case "integrations":
			st.Limits.Integrations++
			to = st.Limits.Integrations
		case "plan_rounds":
			st.Limits.PlanRounds++
			to = st.Limits.PlanRounds
		default:
			return nil, fmt.Errorf("unknown limit %q", h.Limit)
		}
		st.Extensions = append(st.Extensions, Extension{Limit: h.Limit, To: to, At: c.now().UTC()})
	case HoldGate:
		switch h.Gate {
		case "device_unavailable":
			// The user says the device is there now: the device gate runs,
			// when the frozen plan has commands for it.
			_, plan, err := c.frozenPlan(st)
			if err != nil {
				return nil, err
			}
			if len(gateChecks(plan, st.UserChecks, GateDevice)) == 0 {
				return nil, errors.New(noDeviceCommands)
			}
			st.Device.State = "required"
		}
		if h.Redo != "" {
			if old := byID(atts, h.Redo); old != nil {
				if err := c.freeForRetry(ctx, old); err != nil {
					return nil, err
				}
				return c.rerun(k, w, t, st, atts, old, "retried: "+h.Reason)
			}
		}
	}
	st.Hold = nil
	err := c.Store.Update(func(tx *Tx) error {
		if err := tx.UpdateRefactorState(st); err != nil {
			return err
		}
		w.State, w.Reason = StateActive, ""
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, "", "hold_lifted", map[string]any{"hold": h, "limits": st.Limits})
	})
	return nil, err
}

// Approve records the user's approval of a gate the workflow waits at:
// the baseline's failures on the original code, or the device commands.
// The approval names the exact digest the workflow showed; a changed plan
// or other failures need a new one.
func (c *Controller) Approve(ctx context.Context, id, gate string) (string, error) {
	unlock, err := c.exclusive()
	if err != nil {
		return "", err
	}
	defer unlock()
	w, t, _, err := c.load(id)
	if err != nil {
		return "", err
	}
	if familyOf(t.Kind) != FamilyRefactoring {
		return "", fmt.Errorf("workflow %s is kind %s: only a refactoring workflow has gates to approve", id, t.Kind)
	}
	if w.State == StateCancelled || w.State == StateReady || w.State == StateFailed {
		return "", fmt.Errorf("workflow %s is %s", id, w.State)
	}
	st, err := c.Store.View().RefactorState(w.ID)
	if err != nil {
		return "", err
	}
	if st.Hold == nil || st.Hold.Kind != HoldApproval {
		return "", fmt.Errorf("workflow %s does not wait for an approval", id)
	}
	if st.Hold.Gate != gate {
		return "", fmt.Errorf("workflow %s waits for the %s gate, not %s", id, st.Hold.Gate, gate)
	}
	h := *st.Hold
	st.Approvals = append(st.Approvals, Approval{Gate: gate, Digest: h.Digest, At: c.now().UTC(), Note: h.Reason})
	st.Hold = nil
	err = c.Store.Update(func(tx *Tx) error {
		if err := tx.UpdateRefactorState(st); err != nil {
			return err
		}
		w.State, w.Reason = StateActive, ""
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, "", "approved", map[string]any{"gate": gate, "digest": h.Digest})
	})
	return h.Digest, err
}
