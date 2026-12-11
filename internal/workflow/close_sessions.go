package workflow

import (
	"context"
	"log/slog"
	"time"
)

// closeGrace is how long after a workflow finished its sessions get before
// they are closed regardless: a session busy with a turn may end it (its
// last message is not cut off), and a session that could not be stopped is
// tried again. After it every session left is stopped, busy or not.
const closeGrace = 10 * time.Minute

// eventSessionsClosed records that a finished workflow's sessions were
// closed.
const eventSessionsClosed = "sessions_closed"

// sessionsClosed reports whether workflow w's sessions were closed since it
// last finished. Only a retry brings a finished workflow back, so a closing
// recorded after the last retry holds; pausing, assigning or reading the
// workflow does not undo it.
func sessionsClosed(tx *Tx, w *Workflow) (bool, error) {
	closed, err := tx.LastEventID(w.ID, eventSessionsClosed)
	if err != nil || closed == 0 {
		return false, err
	}
	retried, err := tx.LastEventID(w.ID, "retry")
	if err != nil {
		return false, err
	}
	return closed > retried, nil
}

// settled reports a finished workflow whose sessions were closed: nothing
// is left for a driver to do. A read error counts as settled, so that it
// never starts drivers.
func (c *Controller) settled(w *Workflow) bool {
	if !finished(w) {
		return false
	}
	closed, err := sessionsClosed(c.Store.View(), w)
	if err != nil {
		wfLog.Warn("workflow_sessions_closed_unreadable", slog.String("workflow", w.ID), slog.String("error", err.Error()))
		return true
	}
	return closed
}

// sessionBusy reports a session in the middle of a turn, or at its prompt
// waiting for work it started in the background.
func sessionBusy(i SessionInfo) bool {
	return i.Status == "running" || i.Status == "starting" || i.Substate == "background-work"
}

// closeSessions stops, once, every agent session a finished workflow left
// open: the lead and the session of every step, so that no agent of a
// finished workflow keeps running. Stopping keeps a session and its
// conversation; the user can start it again. Idle sessions are stopped at
// once. Within closeGrace of the finish a busy session is left to end its
// turn and a session that did not stop is tried again; after it, or when
// the workflow was cancelled, every session is stopped. done is true once
// the closing is recorded.
func (c *Controller) closeSessions(ctx context.Context, id string) (done bool, err error) {
	unlock, err := c.exclusive()
	if err != nil {
		return false, err
	}
	defer unlock()
	w, _, atts, err := c.load(id)
	if err != nil {
		return false, err
	}
	if !finished(w) {
		return false, nil
	}
	if closed, err := sessionsClosed(c.Store.View(), w); err != nil || closed {
		return closed, err
	}
	waitFor := w.State != StateCancelled && c.now().Sub(w.UpdatedAt) < closeGrace
	closed, failed := []string{}, []string{}
	pending := false
	seen := map[string]bool{}
	for _, a := range atts {
		sid := a.SessionID
		if sid == "" && a.SessionTitle != "" {
			// A launch that failed after creating the session left no id.
			found, ok, err := c.Sessions.Find(ctx, a.SessionTitle)
			if err != nil {
				wfLog.Warn("workflow_close_find_failed", slog.String("workflow", w.ID), slog.String("title", a.SessionTitle), slog.String("error", err.Error()))
				failed, pending = append(failed, a.SessionTitle), true
				continue
			}
			if ok {
				sid = found
			}
		}
		if sid == "" || seen[sid] {
			continue
		}
		seen[sid] = true
		if a.Role == RoleVerify && !a.ExecState.Terminal() {
			// A verifier that never settled keeps its session and its
			// leases until the user frees them (workflow release-lease).
			continue
		}
		info, err := c.Sessions.Info(ctx, sid)
		if err != nil {
			wfLog.Warn("workflow_close_info_failed", slog.String("workflow", w.ID), slog.String("session", sid), slog.String("error", err.Error()))
			failed, pending = append(failed, sid), true
			continue
		}
		if !info.Exists || sessionEnded(info) {
			closed = append(closed, sid)
			continue
		}
		if sessionBusy(info) && waitFor {
			pending = true
			continue
		}
		if err := c.Sessions.Stop(ctx, sid); err != nil {
			wfLog.Warn("workflow_close_stop_failed", slog.String("workflow", w.ID), slog.String("session", sid), slog.String("error", err.Error()))
			failed, pending = append(failed, sid), true
			continue
		}
		if info, err = c.Sessions.Info(ctx, sid); err != nil || (info.Exists && !sessionEnded(info)) {
			failed, pending = append(failed, sid), true
			continue
		}
		closed = append(closed, sid)
	}
	if pending && waitFor {
		return false, nil
	}
	err = c.Store.Update(func(tx *Tx) error {
		return tx.AddEvent(w.ID, "", eventSessionsClosed, map[string]any{"closed": closed, "failed": failed})
	})
	if err != nil {
		return false, err
	}
	wfLog.Info("workflow_sessions_closed", slog.String("workflow", w.ID),
		slog.Int("closed", len(closed)), slog.Int("failed", len(failed)))
	return true, nil
}
