package workflow

import (
	"context"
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

func TestReviewDepthStoredContinuation(t *testing.T) {
	for _, kind := range []string{"review", "review-deep"} {
		for _, phase := range []string{"review", "adopt", "running", "arbitrate", "probe", "report"} {
			t.Run(kind+"/"+phase, func(t *testing.T) {
				checkpoint := phase
				if phase == "adopt" {
					checkpoint = "review"
				}
				h, _, v := storedReview(t, kind, checkpoint)
				if ok, why := CanDrive(v.Task); !ok {
					t.Fatal(why)
				}
				if phase == "adopt" {
					if _, err := h.f.Launch(context.Background(), LaunchSpec{Title: v.Attempts[0].SessionTitle}); err != nil {
						t.Fatal(err)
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
					if old.SessionID != "" && a.SessionID != old.SessionID {
						t.Errorf("%s session changed from %s to %s", old.ID, old.SessionID, a.SessionID)
					}
					if old.ExecState == ExecFinished && !reflect.DeepEqual(a, old) {
						t.Errorf("rewrote completed attempt %s", a.ID)
					}
					if old.Assignment != a.Assignment || old.SessionTitle != a.SessionTitle || old.DispatchKey != a.DispatchKey {
						t.Errorf("identity changed for %s", a.ID)
					}
					if old.SessionID != "" && len(launchesWithPrefix(h.f, old.SessionTitle)) != 0 {
						t.Errorf("relaunched %s", old.SessionTitle)
					}
				}
				lead, check := "Review - ", "gpt-6.2-astra"
				if kind == "review-deep" {
					lead, check = "Deep_review - ", "claude-opus-5-5"
				}
				if len(end.Attempts) != 6 || end.Attempts[4].Role != RoleProbe || end.Attempts[4].Assignment.Model != check {
					t.Fatalf("wrong checks step: %+v", end.Attempts)
				}
				for _, a := range end.Attempts {
					if a.Role == RoleLead && (a.SessionID != end.LeadSessionID || a.SessionTitle != lead+v.Workflow.Title || a.Assignment != v.Attempts[0].Assignment) {
						t.Errorf("wrong lead: %+v", a)
					}
				}
				if phase == "adopt" && len(launchesWithPrefix(h.f, lead)) != 1 {
					t.Fatal("another lead launched after adoption")
				}
				b, err := os.ReadFile(end.ResultPath)
				if err != nil || !strings.Contains(string(b), "P1") {
					t.Errorf("final result %q: %v", b, err)
				}
			})
		}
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
			t.Run(kind+"/retry-"+string(role), func(t *testing.T) {
				phase := "running"
				if role == RoleProbe {
					phase = "probe"
				}
				h, _, v := storedReview(t, kind, phase)
				var old *Attempt
				for _, a := range v.Attempts {
					if a.Role == role {
						old = a
						break
					}
				}
				old.ExecState, v.Workflow.State = ExecBlocked, StateBlocked
				err := h.c.Store.Update(func(tx *Tx) error {
					if err := tx.UpdateWorkflow(v.Workflow); err != nil {
						return err
					}
					return tx.UpdateAttempt(old)
				})
				if err != nil {
					t.Fatal(err)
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
			})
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
			h, _, v := storedReview(t, kind, "running")
			if _, err := h.c.Cancel(context.Background(), v.Workflow.ID); err != nil {
				t.Fatal(err)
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
