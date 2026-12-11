package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- a wave that gives nothing, and the retries that lift it --------------------

// failingWave runs a first wave whose two jobs (web, code) give no usable
// report until fail says otherwise, and returns it blocked with its web
// and code steps.
func failingWave(t *testing.T, ro *ResearchOptions) (*harness, *researchCrew, map[string]bool, *Workflow, *Attempt, *Attempt) {
	t.Helper()
	h, crew := newResearchHarness(t)
	fail := map[string]bool{ResearchWeb: true, ResearchCode: true}
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		if fail[job.Role] && job.Wave == 1 {
			r.Sources[0].Access = "invalid"
		}
		return r
	}
	w := h.createResearch(ro)
	w = h.run(w.ID, 30)
	if w.State != StateBlocked || w.Phase != PhaseExplore || !strings.Contains(w.Reason, "no job of wave 1 gave a usable report") {
		t.Fatalf("fixture: state %s, phase %s: %s", w.State, w.Phase, w.Reason)
	}
	var web, code *Attempt
	for _, a := range h.attempts(w.ID) {
		switch researchLabel(a) {
		case ResearchWeb:
			web = a
		case ResearchCode:
			code = a
		}
	}
	if web == nil || web.ExecState != ExecFailed || code == nil || code.ExecState != ExecBlocked {
		t.Fatalf("fixture: web=%+v code=%+v", web, code)
	}
	// The step that holds the block keeps its own reason; the workflow
	// says why it waits.
	if !strings.HasPrefix(code.Reason, "the job failed") || (strings.Contains(w.Reason, "by default") && !strings.Contains(w.Reason, code.ID)) {
		t.Fatalf("blocked step's reason %q, workflow's %q", code.Reason, w.Reason)
	}
	return h, crew, fail, w, web, code
}

func TestResearch_WaveStateTransitions(t *testing.T) {
	type outcome int
	const (
		ready outcome = iota
		blockedAgain
	)
	for _, c := range []struct {
		name   string
		retry  string // "blocked", "other" or "default"
		usable bool
		want   outcome
	}{
		{"retry the blocked job, usable", "blocked", true, ready},
		{"retry the blocked job, fails again", "blocked", false, blockedAgain},
		{"retry another job, usable", "other", true, ready},
		{"retry another job, fails again", "other", false, blockedAgain},
		{"default retry, usable", "default", true, ready},
		{"default retry, fails again", "default", false, blockedAgain},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, crew, fail, w, web, code := failingWave(t, nil)
			target := map[string]string{"blocked": code.ID, "other": web.ID, "default": ""}[c.retry]
			// The answer cites the evidence of the job run again: the web
			// job's is E1.1, the code job's (the default) E2.1.
			cite := map[string]string{"blocked": "E2.1", "other": "E1.1", "default": "E2.1"}[c.retry]
			crew.synth = func(r *SynthesisReport, n int) { r.Claims[0].Supports = []string{cite} }
			if c.usable {
				fail[ResearchWeb], fail[ResearchCode] = false, false
			}
			next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Attempt: target})
			if err != nil {
				t.Fatal(err)
			}
			// The retry lifts the block at once: the wave waits for it.
			mid, err := h.c.Store.View().Workflow(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range h.attempts(w.ID) {
				if a.ExecState == ExecBlocked {
					t.Fatalf("after the retry %s is still blocked (workflow %s): %s", a.ID, mid.State, a.Reason)
				}
			}
			w = h.run(w.ID, 100)
			switch c.want {
			case ready:
				if w.State != StateReady {
					t.Fatalf("state %s: %s", w.State, w.Reason)
				}
			case blockedAgain:
				if w.State != StateBlocked || !strings.Contains(w.Reason, "no job of wave 1 gave a usable report") {
					t.Fatalf("state %s: %s", w.State, w.Reason)
				}
				// The block sits on one step of the wave, the one retry
				// runs by default, and the retried step is done.
				var held []string
				for _, a := range h.attempts(w.ID) {
					if a.ExecState == ExecBlocked {
						held = append(held, a.ID)
					}
				}
				if len(held) != 1 || !strings.Contains(w.Reason, "by default "+held[0]) {
					t.Fatalf("blocked steps %v: %s", held, w.Reason)
				}
				if got := byID(h.attempts(w.ID), next.ID); got.ExecState != ExecBlocked && got.ExecState != ExecFailed {
					t.Fatalf("retried step %s is %s", next.ID, got.ExecState)
				}
			}
		})
	}
	t.Run("no room in the budget", func(t *testing.T) {
		// No retry fits: the wave does not wait for one, the synthesis says
		// what could not be found.
		h, crew := newResearchHarness(t)
		crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
			r := defaultFindings(job, a)
			r.Sources[0].Access = "invalid"
			return r
		}
		crew.synth = func(r *SynthesisReport, _ int) {
			r.Outcome, r.Claims = OutcomeInconclusive, nil
			r.Coverage[0].Status, r.Coverage[0].Claims = "unanswered", nil
		}
		crew.audit = func(r *AuditReport, _ int) { r.Checked, r.Reopened = nil, nil }
		w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxSteps: 11})
		w = h.run(w.ID, 100)
		res := h.researchResult(w)
		if w.State != StateReady || res.Outcome != OutcomeInconclusive || res.Stop.Code != StopBudget || !strings.Contains(res.Stop.Detail, "no job of wave 1") {
			t.Fatalf("state %s: %s; result %+v", w.State, w.Reason, res)
		}
	})
	t.Run("pause and resume keep the block and its reason", func(t *testing.T) {
		h, _, _, w, _, _ := failingWave(t, nil)
		reason := w.Reason
		if err := h.c.Pause(w.ID); err != nil {
			t.Fatal(err)
		}
		if err := h.c.Resume(w.ID); err != nil {
			t.Fatal(err)
		}
		if w = h.run(w.ID, 5); w.State != StateBlocked || w.Reason != reason {
			t.Fatalf("after pause and resume: %s: %q, want %q", w.State, w.Reason, reason)
		}
	})
	t.Run("one usable job: no block", func(t *testing.T) {
		h, crew := newResearchHarness(t)
		crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
			r := defaultFindings(job, a)
			if job.Role == ResearchCode {
				r.Sources[0].Access = "invalid"
			}
			return r
		}
		w := h.createResearch(nil)
		if w = h.run(w.ID, 100); w.State != StateReady {
			t.Fatalf("state %s: %s", w.State, w.Reason)
		}
	})
	t.Run("a later wave that gives nothing goes on", func(t *testing.T) {
		h, crew := newResearchHarness(t)
		crew.jobs = crew.jobs[:1]
		crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{{
			Role: ResearchCode, Question: "Which revision changed the behavior?", Sources: []string{"repository"},
			Trigger: "E1.1", Why: "dates change", Resolves: "revision", Inputs: []string{"E1.1"},
		}}}}
		crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
			r := defaultFindings(job, a)
			if job.Wave == 2 {
				r.Sources[0].Access = "invalid"
			}
			return r
		}
		w := h.createResearch(nil)
		if w = h.run(w.ID, 120); w.State != StateReady {
			t.Fatalf("state %s: %s", w.State, w.Reason)
		}
	})
}

// A targeted retry of the job that did not hold the block gives usable
// evidence: the wave goes on to the analysis.
func TestResearch_RetryCanRecoverAFailedWaveViaAnotherJob(t *testing.T) {
	h, crew := newResearchHarness(t)
	allowWeb := false
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		if job.Role != ResearchWeb || !allowWeb {
			r.Sources[0].Access = "invalid"
		}
		return r
	}
	w := h.createResearch(nil)
	w = h.run(w.ID, 16)
	if w.State != StateBlocked || w.Phase != PhaseExplore {
		t.Fatalf("fixture: state %s, phase %s, reason %s", w.State, w.Phase, w.Reason)
	}
	var web, code *Attempt
	for _, a := range h.attempts(w.ID) {
		switch researchLabel(a) {
		case ResearchWeb:
			web = a
		case ResearchCode:
			code = a
		}
	}
	if web == nil || web.ExecState != ExecFailed || code == nil || code.ExecState != ExecBlocked {
		t.Fatalf("fixture: web=%+v code=%+v", web, code)
	}
	allowWeb = true
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Attempt: web.ID})
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if err := h.c.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	w, _, atts, err := h.c.load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := byID(atts, next.ID); got == nil || got.ExecState != ExecFinished {
		t.Fatalf("fixture: retried step is not finished: %+v", got)
	}
	if w.State == StateBlocked {
		t.Fatalf("targeted retry yielded usable evidence, but the workflow will not advance: %s", w.Reason)
	}
	if w.Phase == PhaseExplore {
		t.Fatalf("still exploring after the retry gave a usable report")
	}
}

// --- at most max_parallel researchers work at once ------------------------------

// infoFails cannot tell the state of one session.
type infoFails struct {
	*fakeSessions
	id string
}

func (s *infoFails) Info(ctx context.Context, id string) (SessionInfo, error) {
	if id == s.id {
		return SessionInfo{}, errors.New("session show failed")
	}
	return s.fakeSessions.Info(ctx, id)
}

// Every researcher counts toward max_parallel until it is known to be
// done, whatever state its step is in: a finished one while its agent is
// still in its turn, a failed or cancelled one whose session will not
// stop, a blocked one whose session is there, and any whose session
// cannot be told.
func TestResearch_ResearcherWaitCountsEveryUnfinishedResearcher(t *testing.T) {
	for _, c := range []struct {
		name    string
		state   ExecState
		status  string // the session's status; "" when there is no session
		ignored bool   // the session does not stop when told to
		unknown bool   // its state cannot be told
		busy    bool
	}{
		{name: "queued", state: ExecQueued, busy: false},
		{name: "running", state: ExecRunning, status: "running", busy: true},
		{name: "waiting for input", state: ExecWaitingInput, status: "waiting", busy: true},
		{name: "finished, still in its turn", state: ExecFinished, status: "running", busy: true},
		{name: "finished, turn over", state: ExecFinished, status: "waiting", busy: false},
		{name: "finished, idle", state: ExecFinished, status: "idle", busy: false},
		{name: "finished, stopped", state: ExecFinished, status: "stopped", busy: false},
		{name: "finished, gone", state: ExecFinished, busy: false},
		{name: "finished, unknown", state: ExecFinished, status: "running", unknown: true, busy: true},
		{name: "failed, stops", state: ExecFailed, status: "running", busy: false},
		{name: "failed, will not stop", state: ExecFailed, status: "running", ignored: true, busy: true},
		{name: "failed, unknown", state: ExecFailed, status: "running", ignored: true, unknown: true, busy: true},
		{name: "cancelled, will not stop", state: ExecCancelled, status: "running", ignored: true, busy: true},
		{name: "cancelled, stopped", state: ExecCancelled, status: "stopped", busy: false},
		{name: "blocked, session there", state: ExecBlocked, status: "waiting", busy: true},
		{name: "blocked, gone", state: ExecBlocked, busy: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _ := newResearchHarness(t)
			p := &Attempt{ID: "wf-02", Role: RoleResearcher, ExecState: c.state, SessionTitle: "wf-02-research-web"}
			if c.status != "" {
				s := &fakeSession{id: "sess-p", title: p.SessionTitle, info: SessionInfo{ID: "sess-p", Exists: true, Status: c.status}}
				h.f.sessions[s.id], h.f.byTitle[s.title] = s, s.id
				p.SessionID = s.id
			}
			var sessions Sessions = h.f
			if c.ignored {
				sessions = &stopIgnored{fakeSessions: h.f, id: "sess-p"}
			}
			if c.unknown {
				if si, ok := sessions.(*stopIgnored); ok {
					sessions = &infoFails{fakeSessions: si.fakeSessions, id: "sess-p"}
				} else {
					sessions = &infoFails{fakeSessions: h.f, id: "sess-p"}
				}
			}
			h.c.Sessions = sessions
			a := &Attempt{ID: "wf-03", Role: RoleResearcher, ExecState: ExecQueued}
			wait := h.c.researcherWait(context.Background(), ResearchBudget{MaxParallel: 1}, []*Attempt{p, a}, a)
			if (wait != "") != c.busy {
				t.Fatalf("wait %q, want busy %v", wait, c.busy)
			}
			if c.busy && !strings.Contains(wait, p.ID) {
				t.Errorf("the note does not name %s: %s", p.ID, wait)
			}
		})
	}
}

func ageReport(t *testing.T, a *Attempt) {
	t.Helper()
	stale := time.Now().Add(-reportSettle - time.Minute)
	if err := os.Chtimes(filepath.Join(a.ArtifactsDir, ReportFile), stale, stale); err != nil {
		t.Fatal(err)
	}
}

// A researcher whose report was read once it settled, while its agent is
// still in its turn, keeps its place: with max_parallel 1 the next wave's
// researcher waits, named in its note, until that agent's turn ends.
func TestResearch_ParallelLimitIncludesUnsettledJob(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.inTurn["researcher/web"] = true
	crew.inTurn["researcher/code"] = true
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{{
		Role: ResearchCode, Question: "Which revision changed the behavior?", Sources: []string{"repository"},
		Trigger: "E1.1", Why: "dates change", Resolves: "revision", Inputs: []string{"E1.1"},
	}}}}
	w := h.createResearch(&ResearchOptions{MaxParallel: 1})
	h.run(w.ID, 3)
	first := h.attempts(w.ID)[1]
	if first.SessionID == "" {
		t.Fatal("fixture: first researcher did not launch")
	}
	ageReport(t, first)
	h.run(w.ID, 12)
	firstInfo, err := h.f.Info(context.Background(), first.SessionID)
	if err != nil || firstInfo.Status != "running" {
		t.Fatalf("fixture: first researcher is no longer working: %+v, %v", firstInfo, err)
	}
	var waiting *Attempt
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleResearcher && a.ID != first.ID {
			if a.SessionID != "" {
				t.Fatalf("max_parallel=1, but researchers %s and %s overlap", first.ID, a.ID)
			}
			waiting = a
		}
	}
	if waiting == nil || !strings.Contains(waiting.Reason, first.ID) {
		t.Fatalf("fixture: no second-wave researcher waiting for %s: %+v", first.ID, waiting)
	}
	// Its turn over, the place is free.
	h.f.sessions[first.SessionID].info.Status = "waiting"
	h.run(w.ID, 6)
	if waiting = byID(h.attempts(w.ID), waiting.ID); waiting.SessionID == "" {
		t.Fatalf("the second researcher did not start once the first was done: %s", waiting.Reason)
	}
}
