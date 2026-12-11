package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

// finishedHarness runs a code workflow to ready_for_user with the controller
// alone (no driver), so its implementer and reviewer sessions are still
// open, as a finished workflow's sessions were before the driver closed
// them.
func finishedHarness(t *testing.T) (*harness, *Workflow) {
	t.Helper()
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 0)
	w := h.run(h.create(goodCheck).ID, 20)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q, want ready_for_user", w.State, w.Reason)
	}
	return h, w
}

// agentSessions returns the sessions of the workflow's agent steps (all but
// the verifier, whose program session ends with its checks).
func agentSessions(t *testing.T, h *harness, id string) []*fakeSession {
	t.Helper()
	_, _, atts, err := h.c.load(id)
	if err != nil {
		t.Fatal(err)
	}
	var out []*fakeSession
	for _, a := range atts {
		if a.Role == RoleVerify || a.SessionID == "" {
			continue
		}
		out = append(out, h.f.sessions[a.SessionID])
	}
	if len(out) == 0 {
		t.Fatal("the workflow has no agent sessions")
	}
	return out
}

func closedEvents(t *testing.T, h *harness, id string) []map[string][]string {
	t.Helper()
	evs, err := h.c.Store.View().Events(id)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string][]string
	for _, e := range evs {
		if e.Kind != "sessions_closed" {
			continue
		}
		d := map[string][]string{}
		if err := json.Unmarshal([]byte(e.Detail), &d); err != nil {
			t.Fatalf("event detail %q: %v", e.Detail, err)
		}
		out = append(out, d)
	}
	return out
}

// markSessionsClosed records that workflow id's sessions were closed.
func markSessionsClosed(t *testing.T, c *Controller, id string) {
	t.Helper()
	if err := c.Store.Update(func(tx *Tx) error { return tx.AddEvent(id, "", "sessions_closed", nil) }); err != nil {
		t.Fatal(err)
	}
}

func runOnce(t *testing.T, h *harness, id string) {
	t.Helper()
	if err := h.c.RunWorkflow(context.Background(), id, time.Millisecond, true); err != nil {
		t.Fatal(err)
	}
}

// When a workflow finishes, its driver stops every agent session it left
// open (the lead and each step's agent), records it, and only then ends.
func TestCloseSessions_DriverStopsTheAgentsOfAFinishedWorkflow(t *testing.T) {
	h, w := finishedHarness(t)
	for _, s := range agentSessions(t, h, w.ID) {
		if s.info.Status == "stopped" {
			t.Fatalf("session %s was stopped before the driver ran", s.title)
		}
	}
	done := runDriver(t, h.c, w.ID)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("driver ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the driver of a finished workflow did not end")
	}
	for _, s := range agentSessions(t, h, w.ID) {
		if s.info.Status != "stopped" {
			t.Errorf("session %s is %s after the workflow finished, want stopped", s.title, s.info.Status)
		}
	}
	evs := closedEvents(t, h, w.ID)
	if len(evs) != 1 {
		t.Fatalf("sessions_closed events %v, want one", evs)
	}
	for _, s := range agentSessions(t, h, w.ID) {
		if !slices.Contains(evs[0]["closed"], s.id) {
			t.Errorf("closing record %v does not name %s", evs[0], s.id)
		}
	}
	if d := waitDriver(t, h.c, w.ID, false); !d.Done {
		t.Errorf("driver %s after closing, want not needed", d)
	}
}

// A cancelled workflow's driver closes the sessions Cancel left open too:
// the implementer of a code workflow whose step had already finished.
func TestCloseSessions_CancelledWorkflowClosesFinishedSteps(t *testing.T) {
	h, w := finishedHarness(t)
	setState(t, h.c, w.ID, StateCancelled)
	runOnce(t, h, w.ID)
	for _, s := range agentSessions(t, h, w.ID) {
		if s.info.Status != "stopped" {
			t.Errorf("session %s is %s after cancel, want stopped", s.title, s.info.Status)
		}
	}
}

// A session busy with a turn when the workflow finishes is given time to
// end it (its last message is not cut off); it is stopped once it is done.
// The idle ones do not wait for it.
func TestCloseSessions_WaitsForABusyTurnToEnd(t *testing.T) {
	h, w := finishedHarness(t)
	ss := agentSessions(t, h, w.ID)
	busy := ss[0]
	busy.info.Status = "running"
	runOnce(t, h, w.ID)
	if busy.info.Status == "stopped" {
		t.Fatalf("session %s was stopped in the middle of a turn", busy.title)
	}
	for _, s := range ss[1:] {
		if s.info.Status != "stopped" {
			t.Errorf("idle session %s is %s while another is busy, want stopped", s.title, s.info.Status)
		}
	}
	if evs := closedEvents(t, h, w.ID); len(evs) != 0 {
		t.Fatalf("closing recorded while a session was busy: %v", evs)
	}
	busy.info.Status = "waiting"
	runOnce(t, h, w.ID)
	for _, s := range ss {
		if s.info.Status != "stopped" {
			t.Errorf("session %s is %s after the busy turn ended, want stopped", s.title, s.info.Status)
		}
	}
}

// Waiting for its background work counts as busy too.
func TestCloseSessions_BackgroundWorkIsBusy(t *testing.T) {
	h, w := finishedHarness(t)
	s := agentSessions(t, h, w.ID)[0]
	s.info.Status, s.info.Substate = "waiting", "background-work"
	runOnce(t, h, w.ID)
	if s.info.Status == "stopped" {
		t.Fatal("a session waiting for its background work was stopped")
	}
}

// A session still busy when the grace is over (a monitor or a background
// shell that never ends) is stopped too: every session is closed.
func TestCloseSessions_StopsABusySessionAfterTheGrace(t *testing.T) {
	h, w := finishedHarness(t)
	ss := agentSessions(t, h, w.ID)
	busy := ss[0]
	busy.info.Status, busy.info.Substate = "waiting", "background-work"
	h.c.Now = func() time.Time { return w.UpdatedAt.Add(closeGrace + time.Minute) }
	runOnce(t, h, w.ID)
	for _, s := range ss {
		if s.info.Status != "stopped" {
			t.Errorf("session %s is %s after the grace, want stopped", s.title, s.info.Status)
		}
	}
	if evs := closedEvents(t, h, w.ID); len(evs) != 1 {
		t.Fatalf("sessions_closed events %v, want one", evs)
	}
}

// A session that cannot be stopped does not hold up the others; it is
// tried again until the grace is over, then named in the record.
func TestCloseSessions_AFailingStopDoesNotHoldUpTheOthers(t *testing.T) {
	h, w := finishedHarness(t)
	ss := agentSessions(t, h, w.ID)
	bad := ss[0]
	h.f.stopErr = func(id string) error {
		if id == bad.id {
			return errors.New("agent-deck is busy")
		}
		return nil
	}
	runOnce(t, h, w.ID)
	for _, s := range ss[1:] {
		if s.info.Status != "stopped" {
			t.Errorf("session %s is %s although only %s failed to stop", s.title, s.info.Status, bad.title)
		}
	}
	if evs := closedEvents(t, h, w.ID); len(evs) != 0 {
		t.Fatalf("closing recorded within the grace with a stop to retry: %v", evs)
	}
	h.c.Now = func() time.Time { return w.UpdatedAt.Add(closeGrace + time.Minute) }
	runOnce(t, h, w.ID)
	evs := closedEvents(t, h, w.ID)
	if len(evs) != 1 || !slices.Contains(evs[0]["failed"], bad.id) {
		t.Fatalf("sessions_closed events %v, want %s failed", evs, bad.id)
	}
}

// A step whose launch failed after the session was created has no session
// id; its session is found by its title and closed too.
func TestCloseSessions_FindsASessionByItsTitle(t *testing.T) {
	h, w := finishedHarness(t)
	_, _, atts, err := h.c.load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	var orphan *fakeSession
	for _, a := range atts {
		if a.Role == RoleReview {
			orphan = h.f.sessions[a.SessionID]
			a.SessionID = ""
			if err := h.c.Store.Update(func(tx *Tx) error { return tx.UpdateAttempt(a) }); err != nil {
				t.Fatal(err)
			}
		}
	}
	if orphan == nil {
		t.Fatal("no review step")
	}
	runOnce(t, h, w.ID)
	if orphan.info.Status != "stopped" {
		t.Fatalf("session %s without a recorded id is %s, want stopped", orphan.title, orphan.info.Status)
	}
}

// Pausing, resuming or reassigning a finished workflow does not undo its
// closing: a session the user opened again stays open.
func TestCloseSessions_ActionsAfterClosingDoNotCloseAgain(t *testing.T) {
	h, w := finishedHarness(t)
	runOnce(t, h, w.ID)
	s := agentSessions(t, h, w.ID)[0]
	s.info.Status = "waiting" // the user opened it again
	time.Sleep(5 * time.Millisecond)
	if err := h.c.Pause(w.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.c.Resume(w.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.c.Assign(w.ID, RoleReview, Assignment{Tool: "codex"}); err != nil {
		t.Fatal(err)
	}
	runOnce(t, h, w.ID)
	if s.info.Status == "stopped" {
		t.Fatal("a session the user opened again was stopped after pause, resume and assign")
	}
}

// A finished workflow this build cannot drive gets no driver to close its
// sessions, and is not listed among the drivers.
func TestCloseSessions_NoDriverForAKindThisBuildDoesNotKnow(t *testing.T) {
	h, w := finishedHarness(t)
	if _, err := h.c.Store.db.DB().Exec(`UPDATE wf_tasks SET kind = 'from-the-future' WHERE workflow_id = ?`, w.ID); err != nil {
		t.Fatal(err)
	}
	var starts recordStarts
	drivers, err := h.c.EnsureDrivers(starts.start)
	if err != nil {
		t.Fatal(err)
	}
	if got := starts.started(); len(got) != 0 {
		t.Fatalf("started %v for a kind this build does not know", got)
	}
	if _, ok := drivers[w.ID]; ok {
		t.Errorf("drivers %v list a workflow nobody can close", drivers)
	}
}

// Closing happens once: a session the user starts again afterwards is not
// stopped by a later driver, and no driver is started for it.
func TestCloseSessions_OnlyOnce(t *testing.T) {
	h, w := finishedHarness(t)
	runOnce(t, h, w.ID)
	s := agentSessions(t, h, w.ID)[0]
	s.info.Status = "waiting" // the user opened it again
	runOnce(t, h, w.ID)
	if s.info.Status == "stopped" {
		t.Fatal("a session the user opened again after closing was stopped")
	}
	var starts recordStarts
	if _, err := h.c.EnsureDrivers(starts.start); err != nil {
		t.Fatal(err)
	}
	if got := starts.started(); len(got) != 0 {
		t.Fatalf("drivers started for a closed workflow: %v", got)
	}
}

// A finished workflow whose sessions were never closed (its driver ended
// first, or an older agent-deck drove it) has them closed by EnsureDrivers
// itself: no driver starts, so nothing of the finish is done again.
func TestCloseSessions_EnsureDriversClosesWithoutADriver(t *testing.T) {
	h, w := finishedHarness(t)
	var starts recordStarts
	if _, err := h.c.EnsureDrivers(starts.start); err != nil {
		t.Fatal(err)
	}
	if got := starts.started(); len(got) != 0 {
		t.Fatalf("started drivers %v for a finished workflow", got)
	}
	for _, s := range agentSessions(t, h, w.ID) {
		if s.info.Status != "stopped" {
			t.Errorf("session %s is %s, want stopped", s.title, s.info.Status)
		}
	}
	if evs := closedEvents(t, h, w.ID); len(evs) != 1 {
		t.Fatalf("sessions_closed events %v, want one", evs)
	}
}

// A workflow a retry brought back after it finished closes its sessions
// again when it finishes again.
func TestCloseSessions_AgainAfterTheWorkflowFinishesAgain(t *testing.T) {
	h, w := finishedHarness(t)
	runOnce(t, h, w.ID)
	s := agentSessions(t, h, w.ID)[0]
	s.info.Status = "waiting"
	setState(t, h.c, w.ID, StateActive)
	if err := h.c.Store.Update(func(tx *Tx) error { return tx.AddEvent(w.ID, "", "retry", nil) }); err != nil {
		t.Fatal(err)
	}
	setState(t, h.c, w.ID, StateReady)
	runOnce(t, h, w.ID)
	if s.info.Status != "stopped" {
		t.Fatalf("session %s is %s after the workflow finished again, want stopped", s.title, s.info.Status)
	}
}

// Cancel means stop: a cancelled workflow's busy session is not waited for.
func TestCloseSessions_CancelStopsABusySession(t *testing.T) {
	h, w := finishedHarness(t)
	s := agentSessions(t, h, w.ID)[0]
	s.info.Status = "running"
	setState(t, h.c, w.ID, StateCancelled)
	runOnce(t, h, w.ID)
	if s.info.Status != "stopped" {
		t.Fatalf("busy session of a cancelled workflow is %s, want stopped", s.info.Status)
	}
}
