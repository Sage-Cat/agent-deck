package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/workflow/testdata/reviewfixture"
)

func storedReview(t *testing.T, kind, phase string) (*harness, *reviewCrew, View) {
	t.Helper()
	h, crew := newReviewHarness(t)
	reviewfixture.Load(t, h.c.Store.db.DB(), kind, phase, "wfexample", h.c.Root, h.repo, gitT(t, h.repo, "rev-parse", "main"), gitT(t, h.repo, "rev-parse", "topic"))
	crew.findings["opus"] = crew.findings["sonnet"]
	crew.probes = []Probe{{ID: "P1", Question: "what happens on retry?", FindingIDs: []string{"F1"}}}
	v, err := h.c.Load("wfexample")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range v.Attempts {
		if a.SessionID == "" {
			continue
		}
		info := SessionInfo{ID: a.SessionID, Exists: true, Status: "waiting", Tool: a.Assignment.Tool, Command: a.Assignment.Tool}
		h.f.sessions[a.SessionID] = &fakeSession{id: a.SessionID, title: a.SessionTitle, info: info}
		h.f.byTitle[a.SessionTitle] = a.SessionID
	}
	h.f.next = len(h.f.sessions)
	return h, crew, v
}

// storedCourse is what a stored review's steps must look like at the end:
// the rows it was stored with, then the ones this build adds.
type storedStep struct {
	role       Role
	phase      Phase
	label      string
	title      string
	assignment Assignment
}

func storedCourse(v View, leadTitle string) []storedStep {
	sol := Assignment{Tool: "codex", Model: "gpt-6.2-sol", Effort: "xhigh"}
	sonnet := Assignment{Tool: "claude", Model: "claude-sonnet-5-5", Effort: "xhigh"}
	opus := Assignment{Tool: "claude", Model: "claude-opus-5-5", Effort: "xhigh"}
	astra := Assignment{Tool: "codex", Model: "gpt-6.2-astra", Effort: "xhigh"}
	id, name := v.Workflow.ID, "Review"
	lead, second, check := storedStep{label: "opus", assignment: opus}, storedStep{label: "sonnet", assignment: sonnet}, storedStep{label: "astra", assignment: astra}
	if v.Task.Kind == "review-deep" {
		name = "Deep_review"
		lead, second, check = check, lead, lead
	}
	steps := []storedStep{
		{RoleLead, PhaseRiskmap, lead.label, leadTitle, lead.assignment},
		{RolePeer, PhaseReview, "sol", id + "-02-review-sol", sol},
		{RolePeer, PhaseReview, second.label, id + "-03-review-" + second.label, second.assignment},
		{RoleLead, PhaseArbitrate, lead.label, name + " - " + v.Workflow.Title, lead.assignment},
		{RoleProbe, PhaseProbe, check.label, id + "-05-check-" + check.label, check.assignment},
		{RoleLead, PhaseReport, lead.label, name + " - " + v.Workflow.Title, lead.assignment},
	}
	for i, a := range v.Attempts {
		steps[i].title = a.SessionTitle // a stored title is never rewritten
	}
	return steps
}

// olderLeadTitle gives the stored lead the title earlier versions wrote.
func olderLeadTitle(t *testing.T, h *harness, v View) View {
	t.Helper()
	title := "Review: "
	if v.Task.Kind == "review-deep" {
		title = "Deep review: "
	}
	title += v.Workflow.Title + " (" + v.Workflow.ID + ")"
	for _, a := range v.Attempts {
		if a.Role != RoleLead {
			continue
		}
		if s := h.f.sessions[a.SessionID]; s != nil {
			delete(h.f.byTitle, s.title)
			s.title = title
			h.f.byTitle[title] = s.id
		}
	}
	if _, err := h.c.Store.db.DB().Exec("UPDATE wf_attempts SET session_title=? WHERE workflow_id=? AND role=?", title, v.Workflow.ID, string(RoleLead)); err != nil {
		t.Fatal(err)
	}
	v, err := h.c.Load(v.Workflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestReviewDepthStoredContinuation(t *testing.T) {
	for _, kind := range []string{"review", "review-deep"} {
		for _, phase := range []string{"review", "adopt", "running", "arbitrate", "probe", "report"} {
			t.Run(kind+"/"+phase, func(t *testing.T) { continueStoredReview(t, kind, phase, false) })
			t.Run(kind+"/"+phase+"/older-title", func(t *testing.T) { continueStoredReview(t, kind, phase, true) })
		}
	}
}

func continueStoredReview(t *testing.T, kind, phase string, older bool) {
	checkpoint := phase
	if phase == "adopt" {
		checkpoint = "review"
	}
	h, crew, v := storedReview(t, kind, checkpoint)
	if older {
		v = olderLeadTitle(t, h, v)
		// The crew finds its step by the title of its session; a lead
		// under the older title gets the later steps too.
		h.f.agent = func(f *fakeSessions, s *fakeSession) {
			step := *s
			all, err := h.c.Load(v.Workflow.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range all.Attempts {
				if a.Role == RoleLead && !a.ExecState.Terminal() && s.title == v.Attempts[0].SessionTitle {
					step.title = a.SessionTitle
				}
			}
			crew.act(f, &step)
			s.info = step.info
		}
	}
	if ok, why := CanDrive(v.Task); !ok {
		t.Fatal(why)
	}
	// The sessions a driver launched before it stopped, without having
	// recorded them.
	launched := map[string]string{}
	if phase == "adopt" {
		parent := ""
		for _, a := range v.Attempts[:2] {
			res, err := h.f.Launch(context.Background(), LaunchSpec{Title: a.SessionTitle, Tool: a.Assignment.Tool, Parent: parent})
			if err != nil {
				t.Fatal(err)
			}
			parent, launched[a.ID] = res.SessionID, res.SessionID
		}
	}
	if w := h.run(v.Workflow.ID, 35); w.State != StateReady {
		t.Fatalf("%s: %s", w.State, w.Reason)
	}
	end, err := h.c.Load(v.Workflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if end.Task.SpecJSON != v.Task.SpecJSON || end.Task.Kind != kind || end.Task.SpecDigest != v.Task.SpecDigest || end.Task.SpecVersion != 1 {
		t.Fatalf("old spec changed: %+v", end.Task)
	}
	for i, old := range v.Attempts {
		a := end.Attempts[i]
		if old.ID != a.ID || old.Seq != a.Seq || old.Role != a.Role || old.Phase != a.Phase || old.Assignment != a.Assignment ||
			old.SessionTitle != a.SessionTitle || old.DispatchKey != a.DispatchKey || old.Workspace != a.Workspace {
			t.Errorf("identity changed from %+v to %+v", old, a)
		}
		if old.SessionID != "" && a.SessionID != old.SessionID {
			t.Errorf("%s session changed from %s to %s", old.ID, old.SessionID, a.SessionID)
		}
		if id := launched[old.ID]; id != "" && a.SessionID != id {
			t.Errorf("%s took session %s, not %s launched for it", old.ID, a.SessionID, id)
		}
		if old.ExecState == ExecFinished && !reflect.DeepEqual(a, old) {
			t.Errorf("rewrote completed attempt %s", a.ID)
		}
	}
	steps := storedCourse(v, v.Attempts[0].SessionTitle)
	if len(end.Attempts) != len(steps) {
		t.Fatalf("%d steps, want %d: %+v", len(end.Attempts), len(steps), end.Attempts)
	}
	var want []string // the sessions still to launch, in the order of their steps
	recorded := map[string]bool{}
	for _, a := range v.Attempts {
		recorded[a.SessionTitle] = recorded[a.SessionTitle] || a.SessionID != ""
	}
	for i, s := range steps {
		a, id := end.Attempts[i], fmt.Sprintf("%s-%02d", v.Workflow.ID, i+1)
		if a.ID != id || a.Role != s.role || a.Phase != s.phase || a.Assignment != s.assignment || a.SessionTitle != s.title ||
			a.DispatchKey != id+"/"+string(s.role)+"/"+s.label {
			t.Errorf("step %d is %+v, want %+v", i+1, a, s)
		}
		if a.SessionID == "" || (a.Role == RoleLead) != (a.SessionID == end.LeadSessionID) {
			t.Errorf("%s runs in session %q, the lead's is %q", a.ID, a.SessionID, end.LeadSessionID)
		}
		if s.role != RoleLead || i == 0 {
			if !recorded[s.title] {
				want = append(want, fmt.Sprint(s.title, s.assignment.Tool))
			}
		}
	}
	var got []string
	for i, l := range h.f.launches {
		got = append(got, fmt.Sprint(l.Title, l.Tool))
		if i < len(launched) {
			continue // this test launched it
		}
		for _, s := range steps {
			if s.title == l.Title && (l.Model != s.assignment.Model || l.Effort != s.assignment.Effort) {
				t.Errorf("%s was launched with %s/%s", l.Title, l.Model, l.Effort)
			}
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("launched %v, want %v", got, want)
	}
	b, err := os.ReadFile(end.ResultPath)
	if err != nil || !strings.Contains(string(b), "P1") {
		t.Errorf("final result %q: %v", b, err)
	}
}

func TestReviewDepthStoredActions(t *testing.T) {
	for _, kind := range []string{"review", "review-deep"} {
		t.Run(kind+"/pause-resume", func(t *testing.T) {
			h, _, v := storedReview(t, kind, "review")
			if err := h.c.Pause(v.Workflow.ID); err != nil {
				t.Fatal(err)
			}
			h.run(v.Workflow.ID, 3)
			if len(h.f.launches) != 0 {
				t.Fatal("launched while paused")
			}
			if err := h.c.Resume(v.Workflow.ID); err != nil {
				t.Fatal(err)
			}
			if w := h.run(v.Workflow.ID, 35); w.State != StateReady {
				t.Fatalf("resume: %s %s", w.State, w.Reason)
			}
		})
		t.Run(kind+"/cancel", func(t *testing.T) {
			h, _, v := storedReview(t, kind, "running")
			a := v.Attempts[1]
			a.ExecState = ExecFinished
			if err := h.c.Store.Update(func(tx *Tx) error { return tx.UpdateAttempt(a) }); err != nil {
				t.Fatal(err)
			}
			res, err := h.c.Cancel(context.Background(), v.Workflow.ID)
			if err != nil {
				t.Fatal(err)
			}
			for id, s := range h.f.sessions {
				if !sessionEnded(s.info) || !slices.Contains(res.Stopped, id) {
					t.Errorf("session %s still active or missing from cancellation", id)
				}
			}
		})
		for _, role := range []Role{RoleLead, RolePeer, RoleProbe} {
			phase := "running"
			if role == RoleProbe {
				phase = "probe"
			}
			t.Run(kind+"/retry-"+string(role), func(t *testing.T) { retryStoredReview(t, kind, phase, role, ExecBlocked, StateBlocked) })
			t.Run(kind+"/retry-"+string(role)+"-waiting", func(t *testing.T) {
				retryStoredReview(t, kind, phase, role, ExecWaitingInput, StateWaitingInput)
			})
		}
		// The lead's later steps, stopped the way the older build stored it.
		t.Run(kind+"/retry-stored-arbitrate", func(t *testing.T) {
			retryStoredReview(t, kind, "waiting_input", RoleLead, ExecWaitingInput, StateWaitingInput)
		})
		t.Run(kind+"/retry-stored-report", func(t *testing.T) {
			retryStoredReview(t, kind, "blocked", RoleLead, ExecBlocked, StateBlocked)
		})
	}
}

// retryStoredReview retries a stored step that stopped and runs the review
// on: the new attempt is the same step, and its session starts once. A step
// that the checkpoint left running is stopped first.
func retryStoredReview(t *testing.T, kind, phase string, role Role, exec ExecState, state WorkflowState) {
	h, _, v := storedReview(t, kind, phase)
	var old *Attempt
	for _, a := range v.Attempts {
		if a.Role == role && (old == nil || a.ExecState == exec) {
			old = a
		}
	}
	if phase == string(state) && (old.ExecState != exec || v.Workflow.State != state) {
		t.Fatalf("stored %s: %+v", phase, old)
	}
	if old.SessionID == "" {
		// The step stopped in a session of its own.
		res, err := h.f.Launch(context.Background(), LaunchSpec{Title: old.SessionTitle, Tool: old.Assignment.Tool, Parent: v.LeadSessionID})
		if err != nil {
			t.Fatal(err)
		}
		old.SessionID = res.SessionID
		if err := os.Remove(filepath.Join(old.ArtifactsDir, ReportFile)); err != nil {
			t.Fatal(err)
		}
	}
	before := len(h.f.launches)
	if old.ExecState != exec {
		old.ExecState, old.Reason, v.Workflow.State, v.Workflow.Reason = exec, "it stopped", state, "it stopped"
		err := h.c.Store.Update(func(tx *Tx) error {
			if err := tx.UpdateWorkflow(v.Workflow); err != nil {
				return err
			}
			return tx.UpdateAttempt(old)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := h.c.Assign(v.Workflow.ID, role, Assignment{Tool: "other"}); err == nil || !strings.Contains(err.Error(), "fixed") {
		t.Errorf("reassignment error = %v", err)
	}
	a, err := h.c.Retry(context.Background(), v.Workflow.ID, RetryOptions{Attempt: old.ID})
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == old.ID || a.PrevAttemptID != old.ID || a.Role != role || a.Phase != old.Phase || a.Assignment != old.Assignment || filepath.Base(a.DispatchKey) != filepath.Base(old.DispatchKey) {
		t.Errorf("retried %+v as %+v", old, a)
	}
	if w := h.run(v.Workflow.ID, 40); w.State != StateReady {
		t.Fatalf("after the retry %s: %s", w.State, w.Reason)
	}
	end, err := h.c.Load(v.Workflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := byID(end.Attempts, a.ID)
	if done.ExecState != ExecFinished || done.Assignment != old.Assignment || done.SessionTitle != a.SessionTitle {
		t.Errorf("the retried step ended as %+v", done)
	}
	launches := launchesWithPrefix(h.f, a.SessionTitle)
	if role == RoleLead {
		if done.SessionID != v.LeadSessionID || len(launches) != 0 {
			t.Errorf("the lead went on in %s with %d launches, want %s and none", done.SessionID, len(launches), v.LeadSessionID)
		}
	} else if len(launches) != 1 || launches[0].Tool != old.Assignment.Tool || launches[0].Model != old.Assignment.Model ||
		launches[0].Effort != old.Assignment.Effort || launches[0].Parent != v.LeadSessionID || done.SessionID == old.SessionID {
		t.Errorf("the retried step was launched as %+v, session %s after %s", launches, done.SessionID, old.SessionID)
	}
	for _, l := range h.f.launches[before:] {
		if l.Title == old.SessionTitle || strings.HasPrefix(l.Title, "Review") || strings.HasPrefix(l.Title, "Deep") {
			t.Errorf("launched %s again", l.Title)
		}
	}
}

// What an action refused on an ended review it still refuses, and a second
// cancel stops nothing again.
func TestReviewDepthStoredRefusals(t *testing.T) {
	for _, kind := range []string{"review", "review-deep"} {
		t.Run(kind+"/ready", func(t *testing.T) {
			h, _, v := storedReview(t, kind, "done")
			if v.Workflow.State != StateReady {
				t.Fatalf("fixture is %s", v.Workflow.State)
			}
			if _, err := h.c.Retry(context.Background(), v.Workflow.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "is "+string(StateReady)) {
				t.Errorf("retry of a finished review: %v", err)
			}
		})
		t.Run(kind+"/cancelled", func(t *testing.T) {
			h, _, v := storedReview(t, kind, "cancelled")
			if v.Workflow.State != StateCancelled {
				t.Fatalf("fixture is %s", v.Workflow.State)
			}
			if res, err := h.c.Cancel(context.Background(), v.Workflow.ID); err != nil || len(res.Stopped) != 0 {
				t.Errorf("second cancel: %+v, %v", res, err)
			}
			if err := h.c.Pause(v.Workflow.ID); err == nil || !strings.Contains(err.Error(), "is cancelled") {
				t.Errorf("pause of a cancelled review: %v", err)
			}
			if _, err := h.c.Retry(context.Background(), v.Workflow.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "is cancelled") {
				t.Errorf("retry of a cancelled review: %v", err)
			}
		})
	}
}

func TestReviewDepthChangeDeepTitleCollision(t *testing.T) {
	h, _, old := storedReview(t, "review-deep", "review")
	o := depthOptions(t, h.repo, "review", "deep")
	o.Title = old.Workflow.Title
	w, err := h.c.Create(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	v, err := h.c.Load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w.Title != o.Title+" (2)" || v.Attempts[0].SessionTitle != "Deep_review - "+w.Title {
		t.Errorf("new title %q, lead %q", w.Title, v.Attempts[0].SessionTitle)
	}
}

// A session that already has the title the new lead would get is someone
// else's, also when no workflow has that title: dispatch adopts by title.
func TestReviewDepthChangeLeadSessionCollision(t *testing.T) {
	for _, tc := range []struct{ name, kind, depth, taken string }{
		{"deep", "review", "deep", "Deep_review - mine"}, {"alias", "review-deep", "", "Deep_review - mine"},
		{"regular", "review", "", "Review - mine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, crew := newReviewHarness(t)
			crew.findings["opus"] = crew.findings["sonnet"]
			foreign := &fakeSession{id: "someone-elses", title: tc.taken, info: SessionInfo{ID: "someone-elses", Exists: true, Status: "waiting"}}
			h.f.sessions[foreign.id], h.f.byTitle[tc.taken] = foreign, foreign.id
			o := depthOptions(t, h.repo, tc.kind, tc.depth)
			o.Title = "mine"
			w, err := h.c.Create(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if end := h.run(w.ID, 40); end.State != StateReady {
				t.Fatalf("%s: %s", end.State, end.Reason)
			}
			v, err := h.c.Load(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if w.Title != "mine (2)" || v.Attempts[0].SessionTitle != tc.taken+" (2)" {
				t.Errorf("title %q, lead %q next to a session %q", w.Title, v.Attempts[0].SessionTitle, tc.taken)
			}
			for _, a := range v.Attempts {
				if a.SessionID == foreign.id {
					t.Errorf("%s runs in someone else's session", a.ID)
				}
			}
			for _, s := range h.f.sends {
				if s.id == foreign.id {
					t.Errorf("%s was sent to someone else's session", s.file)
				}
			}
		})
	}
}

func TestReviewDepthRulingsAndRetry(t *testing.T) {
	for _, kind := range []string{"review", "review-deep"} {
		t.Run(kind, func(t *testing.T) {
			h, crew, v := storedReview(t, kind, "review")
			crew.stuck["sol"], crew.stuckRuns["sol"] = "garbage", 1
			missing := true
			h.f.agent = func(f *fakeSessions, s *fakeSession) {
				crew.act(f, s)
				a := attemptForSession(t, h.c, s)
				if a.Phase == PhaseArbitrate && missing {
					path := filepath.Join(a.ArtifactsDir, ReportFile)
					rep, err := ReadArbitrationReport(path, a)
					if err != nil {
						t.Fatal(err)
					}
					if len(rep.Findings) < 2 {
						t.Fatal("fixture needs two independent findings")
					}
					rep.Findings = rep.Findings[:1]
					crew.write(path, rep)
				}
			}
			got := h.run(v.Workflow.ID, 40)
			if got.State != StateWaitingInput || !strings.Contains(got.Reason, "no ruling on F2") {
				t.Fatalf("missing ruling: %s %s", got.State, got.Reason)
			}
			missing = false
			if _, err := h.c.Retry(context.Background(), got.ID, RetryOptions{}); err != nil {
				t.Fatal(err)
			}
			if end := h.run(got.ID, 40); end.State != StateReady {
				t.Fatalf("after retry %s: %s", end.State, end.Reason)
			}
			if len(launchesWithPrefix(h.f, v.Workflow.ID)) != 4 {
				t.Errorf("expected initial peer pair, repeated reviewer and check; launches %+v", h.f.launches)
			}
		})
	}
}
