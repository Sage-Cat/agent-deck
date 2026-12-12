package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- max_parallel queues jobs, it does not drop them -------------------------------

// The review's case: two jobs within the job and step budget run one after
// the other in one wave when only one researcher may work at once.
func TestResearch_ParallelLimitQueuesJobs(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.inTurn["researcher/web"] = true
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxParallel: 1})
	h.run(w.ID, 6)
	var web, code *Attempt
	for _, a := range h.attempts(w.ID) {
		switch researchLabel(a) {
		case ResearchWeb:
			web = a
		case ResearchCode:
			code = a
		}
	}
	if web == nil || code == nil || web.SessionID == "" {
		t.Fatalf("fixture: both jobs queued in one wave, web launched: web=%+v code=%+v", web, code)
	}
	if code.SessionID != "" || !strings.Contains(code.Reason, web.ID) {
		t.Fatalf("the second job did not wait for the first: %+v", code)
	}
	h.f.sessions[web.SessionID].info.Status = "waiting"
	w = h.run(w.ID, 100)
	res := h.researchResult(w)
	if w.State != StateReady || res.Used.Jobs != 2 || res.Used.Waves != 1 || len(res.DroppedJobs) != 0 {
		t.Fatalf("two in-budget jobs should run one after the other in one wave: state %s, used %+v, dropped %+v", w.State, res.Used, res.DroppedJobs)
	}
}

// A wave of more jobs than max_parallel runs every one of them, never more
// than max_parallel at once.
func TestResearch_AWaveLargerThanMaxParallelRunsInTurns(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = nil
	for i := range 5 {
		role := []string{ResearchWeb, ResearchCode}[i%2]
		crew.jobs = append(crew.jobs, JobRequest{Role: role, Question: fmt.Sprintf("Question %d about the link?", i+1), Sources: []string{"web"}, Subquestions: []string{"Q1"}})
	}
	crew.inTurn["researcher/web"], crew.inTurn["researcher/code"] = true, true
	w := h.createResearch(&ResearchOptions{MaxParallel: 2})
	working := func() []*fakeSession {
		var out []*fakeSession
		for _, a := range h.attempts(w.ID) {
			if a.Role == RoleResearcher && a.SessionID != "" {
				if s := h.f.sessions[a.SessionID]; s.info.Status == "running" {
					out = append(out, s)
				}
			}
		}
		return out
	}
	for range 10 {
		h.run(w.ID, 4)
		busy := working()
		if len(busy) > 2 {
			t.Fatalf("%d researchers work at once, max_parallel is 2", len(busy))
		}
		for _, s := range busy {
			s.info.Status = "waiting"
		}
	}
	w = h.run(w.ID, 100)
	res := h.researchResult(w)
	if w.State != StateReady || res.Used.Jobs != 5 || len(res.DroppedJobs) != 0 {
		t.Fatalf("state %s: %s; used %+v, dropped %+v", w.State, w.Reason, res.Used, res.DroppedJobs)
	}
}

// --- a budget used up without a usable report ends inconclusive -------------------

// spoilStep makes the next run of role in phase write a report that is
// not valid.
func spoilStep(h *harness, crew *researchCrew, role Role, phase Phase) {
	done := false
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		if a := attemptForSession(h.t, h.c, s); !done && a.Role == role && a.Phase == phase {
			done = true
			writeT(h.t, filepath.Join(a.ArtifactsDir, ReportFile), `{"schema_version": 1, "report_type": "something else"}`)
			s.info.Status = "waiting"
			return
		}
		crew.act(f, s)
	}
}

// The review's case: the first wave gives nothing, a retry gives nothing
// and no further run fits: the reserved steps synthesize and audit an
// inconclusive answer instead of leaving the workflow blocked.
func TestResearch_NoUsableReportAtBudgetLimitDeliversInconclusive(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.silent["researcher/web"] = 3
	crew.synth = func(r *SynthesisReport, _ int) {
		r.Outcome, r.Claims = OutcomeInconclusive, nil
		r.Coverage[0].Status, r.Coverage[0].Claims = "unanswered", nil
	}
	crew.audit = func(r *AuditReport, _ int) { r.Checked, r.Reopened = nil, nil }
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxSteps: 6, MaxRevisions: -1})
	w = h.run(w.ID, 100)
	if w.State != StateBlocked || !strings.Contains(w.Reason, "retry runs this job again") {
		t.Fatalf("fixture: a first block while a retry fits: %s: %s", w.State, w.Reason)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	if w.State != StateReady {
		_, err := os.Stat(h.c.ResultPath(w))
		t.Fatalf("no further retry fits; reserved steps should synthesize and audit: state %s, phase %s, reason %q, result: %v", w.State, w.Phase, w.Reason, err)
	}
	res := h.researchResult(w)
	if res.Outcome != OutcomeInconclusive || res.Audit.Passed || res.Audit.Verdict != AuditPass || res.Stop.Code != StopBudget || !strings.Contains(res.Stop.Detail, "wave 1") {
		t.Fatalf("expected an audited inconclusive report stopped by the budget at wave 1: %+v", res)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); err != nil {
		t.Fatal(err)
	}
}

// Whichever step of the class gives no usable report when the budget has
// no room to run it again, the workflow ends inconclusive with result.md
// and the reason research stopped, instead of waiting blocked: the lead's
// decision and the analysis give way to the synthesis; without a
// synthesis or its audit the result says that no audit ran.
func TestResearch_ABudgetUsedUpWithoutAUsableReportEndsInconclusive(t *testing.T) {
	for _, c := range []struct {
		name    string
		role    Role
		phase   Phase
		audited bool   // the delivered answer was audited
		answer  string // in result.md
	}{
		{"the analysis", RoleAnalyst, PhaseAnalyze, true, "## Direct answer"},
		{"the lead's decision", RoleLead, PhaseDirect, true, "## Direct answer"},
		{"the synthesis", RoleSynthesizer, PhaseSynthesize, false, "no answer"},
		{"the audit", RoleAuditor, PhaseAudit, false, "## Direct answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[:1]
			spoilStep(h, crew, c.role, c.phase)
			w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxSteps: 6, MaxRevisions: -1})
			w = h.run(w.ID, 100)
			if w.State != StateReady {
				t.Fatalf("state %s, phase %s: %s", w.State, w.Phase, w.Reason)
			}
			res := h.researchResult(w)
			if res.Stop.Code != StopBudget || res.Stop.By != "controller" || res.Audit.Passed != c.audited {
				t.Fatalf("stop %+v, audit %+v", res.Stop, res.Audit)
			}
			if !c.audited && (res.Outcome != OutcomeInconclusive || res.Audit.Status != "not_run") {
				t.Fatalf("outcome %s, audit %+v", res.Outcome, res.Audit)
			}
			body, err := os.ReadFile(h.c.ResultPath(w))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), c.answer) || !strings.Contains(string(body), StopBudget) {
				t.Fatalf("result.md:\n%s", body)
			}
			if !c.audited && strings.Contains(string(body), "**passed**") {
				t.Fatalf("an unaudited answer reads as audited:\n%s", body)
			}
		})
	}
}

// A step blocked for any reason at the budget's edge, where a retry would
// be refused, does not leave the research waiting for one: a usage limit
// on the last audit delivers the answer unaudited, a login moved before
// the synthesis ends with no answer; either way inconclusive, with
// result.md and the reason.
func TestResearch_ABlockTheBudgetCannotRetryEndsTheResearch(t *testing.T) {
	for _, c := range []struct {
		name   string
		hook   func(h *harness, a *Attempt, s *fakeSession, claudeDir string) bool // true: the step does nothing
		answer string                                                              // in result.md
		why    string                                                              // in the stop
	}{
		{"a usage limit on the last audit", func(h *harness, a *Attempt, s *fakeSession, _ string) bool {
			if a.Role == RoleAuditor {
				s.info.Status, s.info.Substate = "waiting", "usage-limit"
				return true
			}
			return false
		}, "## Direct answer", "usage-limit"},
		{"a login moved before the synthesis", func(h *harness, a *Attempt, s *fakeSession, dir string) bool {
			if a.Role == RoleLead && a.Phase == PhaseDirect {
				writeT(h.t, filepath.Join(dir, ".claude.json"), `{"oauthAccount": {"accountUuid": "second", "organizationUuid": "org"}}`)
			}
			return false
		}, "no answer", ".claude.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[1:] // a Codex job: the lead and the synthesis are the Claude steps
			isolateLaunchConfig(t)
			claudeDir := t.TempDir()
			writeClaudeConfig(t, fmt.Sprintf("[claude]\nconfig_dir = %q\n", claudeDir))
			writeT(t, filepath.Join(claudeDir, ".claude.json"), `{"oauthAccount": {"accountUuid": "first", "organizationUuid": "org"}}`)
			h.f.agent = func(f *fakeSessions, s *fakeSession) {
				a := attemptForSession(t, h.c, s)
				if c.hook(h, a, s, claudeDir) {
					return
				}
				crew.act(f, s)
			}
			w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1, MaxSteps: 6})
			w = h.run(w.ID, 100)
			if w.State != StateReady {
				t.Fatalf("state %s, phase %s: %s", w.State, w.Phase, w.Reason)
			}
			res := h.researchResult(w)
			if res.Outcome != OutcomeInconclusive || res.Audit.Status != "not_run" || res.Audit.Passed || res.Stop.Code != StopBudget ||
				!strings.Contains(res.Stop.Detail, c.why) || res.Used.Steps > 6 || res.Used.Revisions < 0 {
				t.Fatalf("result %+v", res)
			}
			body, err := os.ReadFile(h.c.ResultPath(w))
			if err != nil || !strings.Contains(string(body), c.answer) || !strings.Contains(string(body), "**not run**") {
				t.Fatalf("result.md (%v):\n%s", err, body)
			}
			if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil {
				t.Error("a retry of the ended research was taken")
			}
		})
	}
}

// --- a targeted job gets what an interpretation rests on --------------------------

// The review's case: an interpretation given to a targeted job comes with
// the observations under it and their sources.
func TestResearch_TargetedInterpretationHasProvenance(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{{
		Role: ResearchInternal, Question: "Which internal observation contradicts this interpretation?",
		Sources: []string{"tracker"}, Trigger: "interpretation E1.2", Why: "verify the interpretation",
		Resolves: "an independent observation", Inputs: []string{"E1.2"},
	}}}}
	w := h.createResearch(nil)
	w = h.run(w.ID, 120)
	if w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	for _, a := range h.attempts(w.ID) {
		var got struct {
			Evidence []LedgerEvidence `json:"evidence"`
			Sources  []LedgerSource   `json:"sources"`
		}
		if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "inputs.json"), &got); errors.Is(err, ErrNoReport) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		ids := map[string]string{}
		for _, ev := range got.Evidence {
			ids[ev.ID] = ev.Source
		}
		if _, ok := ids["E1.2"]; !ok {
			t.Fatalf("the interpretation asked for is missing: %+v", got)
		}
		based, ok := ids["E1.1"]
		if !ok || based == "" {
			t.Fatalf("interpretation was supplied without its observation: %+v", got)
		}
		for _, src := range got.Sources {
			if src.ID == based {
				return
			}
		}
		t.Fatalf("interpretation was supplied without its source: %+v", got)
	}
	t.Fatal("no targeted inputs")
}

// --- a cancelled step's lease goes once its session stops --------------------------

// The review's case: a cancel that could not confirm a step's session
// stopped keeps its device lease; once the session stops, the next pass
// (or another cancel) releases it.
func TestResearch_CancelledJobReleasesLeaseWhenItsSessionStops(t *testing.T) {
	for _, by := range []string{"a pass", "another cancel"} {
		t.Run(by, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			activeFixtureJob(crew)
			crew.inTurn["researcher/runtime"] = true
			w := h.createResearch(fixtureOptions())
			h.run(w.ID, 3)
			job := h.attempts(w.ID)[1]
			if job.SessionID == "" || len(mustLeases(t, h.c)) != 1 {
				t.Fatalf("fixture needs a running job with a lease: job=%+v", job)
			}
			h.c.Sessions = &stopIgnored{fakeSessions: h.f, id: job.SessionID}
			cancelled, err := h.c.Cancel(context.Background(), w.ID)
			if err != nil || len(cancelled.Kept) != 1 {
				t.Fatalf("fixture needs stop with delayed confirmation: %+v, %v", cancelled, err)
			}
			if err := h.c.Tick(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(mustLeases(t, h.c)) != 1 {
				t.Fatal("the lease went while the session still runs")
			}
			setSessionStatus(h, job.SessionTitle, "stopped")
			h.c.Sessions = h.f
			if by == "a pass" {
				if err := h.c.Tick(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else if res, err := h.c.Cancel(context.Background(), w.ID); err != nil || len(res.Released) != 1 {
				t.Fatalf("cancel again: %+v, %v", res, err)
			}
			if leases := mustLeases(t, h.c); len(leases) != 0 {
				t.Fatalf("a cancelled workflow still holds a lease after its session stopped: %+v", leases)
			}
			if w, _ = h.c.Store.View().Workflow(w.ID); w.State != StateCancelled {
				t.Fatalf("state %s", w.State)
			}
		})
	}
}

// The review's case: a cancelled workflow whose step's session has not
// stopped yet keeps its driver while that step holds a device lease; once
// the session stops, the driver frees the lease and goes.
func TestResearch_ACancelledWorkflowKeepsItsDriverUntilTheLeaseGoes(t *testing.T) {
	h, crew := newResearchHarness(t)
	activeFixtureJob(crew)
	crew.inTurn["researcher/runtime"] = true
	w := h.createResearch(fixtureOptions())
	h.run(w.ID, 4)
	job := h.attempts(w.ID)[1]
	h.c.Sessions = &stopIgnored{fakeSessions: h.f, id: job.SessionID}
	res, err := h.c.Cancel(context.Background(), w.ID)
	if err != nil || len(res.Kept) != 1 {
		t.Fatalf("fixture needs a stop the session ignores: %+v, %v", res, err)
	}
	if w, _ = h.c.Store.View().Workflow(w.ID); h.c.driverDone(w) {
		t.Fatal("a cancelled workflow that holds a lease needs no driver")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.c.RunWorkflow(ctx, w.ID, time.Millisecond, false) }()
	select {
	case err := <-done:
		t.Fatalf("the driver went while the step still holds its lease: %v", err)
	case <-time.After(300 * time.Millisecond):
		setSessionStatus(h, job.SessionTitle, "stopped")
	}
	if err := <-done; err != nil || ctx.Err() != nil {
		t.Fatalf("waiting for the driver: %v, %v", err, ctx.Err())
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Fatalf("the stopped session still holds %v", leases)
	}
	if w, _ = h.c.Store.View().Workflow(w.ID); !h.c.driverDone(w) {
		t.Fatal("the driver is still needed after the lease went")
	}
}

// The review's case: a cancelled job's session that ignored the first stop
// is stopped again, by every pass (the driver's too) and by another cancel,
// not only looked at; its device lease stays until the session has stopped
// and goes then.
func TestResearch_ACancelledJobsSessionIsStoppedAgain(t *testing.T) {
	for _, by := range []string{"a pass", "the driver", "another cancel"} {
		t.Run(by, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			activeFixtureJob(crew)
			crew.inTurn["researcher/runtime"] = true
			w := h.createResearch(fixtureOptions())
			h.run(w.ID, 4)
			job := h.attempts(w.ID)[1]
			if job.SessionID == "" || len(mustLeases(t, h.c)) != 1 {
				t.Fatal("fixture needs a live job with a lease")
			}
			h.c.Sessions = &stopIgnored{fakeSessions: h.f, id: job.SessionID}
			res, err := h.c.Cancel(context.Background(), w.ID)
			if err != nil || len(res.Kept) != 1 {
				t.Fatalf("fixture needs a cancel with a kept lease: %+v, %v", res, err)
			}
			if err := h.c.Tick(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(mustLeases(t, h.c)) != 1 {
				t.Fatal("the lease went while the session still runs")
			}
			h.c.Sessions = h.f // a stop works now
			switch by {
			case "a pass":
				err = h.c.Tick(context.Background())
			case "the driver":
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err = h.c.RunWorkflow(ctx, w.ID, time.Millisecond, false); err == nil {
					err = ctx.Err()
				}
			case "another cancel":
				res, err = h.c.Cancel(context.Background(), w.ID)
				if len(res.Released) != 1 || len(res.Kept) != 0 {
					t.Errorf("cancel again: %+v", res)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			info, err := h.f.Info(context.Background(), job.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			if leases := mustLeases(t, h.c); !sessionEnded(info) || len(leases) != 0 {
				t.Fatalf("the cancelled job's session is %s and the workflow holds %+v", info.Status, leases)
			}
		})
	}
}

// A targeted job gets, with an observation, the original that observation
// rests on, also when another report named another original for the same
// source.
func TestResearch_TargetedInputsCarryTheOriginalOfEachObservation(t *testing.T) {
	h, crew := newResearchHarness(t)
	const roundup = "https://example.org/roundup"
	primary := map[int]string{1: "https://study.example.org/first", 2: "https://study.example.org/second"}
	crew.jobs = []JobRequest{
		{Role: ResearchWeb, Question: "What does the roundup say about the first study?", Sources: []string{roundup}, Subquestions: []string{"Q1"}},
		{Role: ResearchWeb, Question: "What does the roundup say about the second study?", Sources: []string{roundup}, Subquestions: []string{"Q1"}},
	}
	crew.findings = func(job *ResearchJob, a *Attempt, _ int) *FindingsReport {
		rep := defaultFindings(job, a)
		if p, ok := primary[job.Seq]; ok {
			rep.Sources[0].Locator, rep.Sources[0].Primary = roundup, p
		}
		return rep
	}
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{{
		Role: ResearchWeb, Question: "Does the second study say what the roundup says?", Sources: []string{"web"},
		Trigger: "E2.1", Why: "the roundup may misreport it", Resolves: "the study's own text", Inputs: []string{"E2.1"},
	}}}}
	w := h.createResearch(nil)
	if w = h.run(w.ID, 120); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	var l Ledger
	if err := readJSONLoose(h.c.LedgerPath(w), &l); err != nil {
		t.Fatal(err)
	}
	original := ""
	for _, e := range l.Evidence {
		if e.ID == "E2.1" {
			original = e.Original
		}
	}
	for _, a := range h.attempts(w.ID) {
		var got struct {
			Sources []LedgerSource `json:"sources"`
		}
		if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "inputs.json"), &got); errors.Is(err, ErrNoReport) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		for _, src := range got.Sources {
			if src.ID == original && strings.Contains(src.Key, "study.example.org/second") {
				return
			}
		}
		t.Fatalf("E2.1 came without its original %s (the second study): %+v", original, got.Sources)
	}
	t.Fatal("no targeted inputs")
}

// A revision the budget cannot run again ends the research with the
// earlier answer and its failed audit, inconclusive as any finish the
// budget forces, not partial.
func TestResearch_ARevisionPastTheBudgetEndsInconclusive(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.audit = func(r *AuditReport, n int) {
		if n == 1 {
			r.Verdict = AuditFail
			r.Findings = []AuditFinding{{ID: "A1", Claim: "C1", Problem: "wording", Detail: "overstated", Fix: "synthesis", Significant: true}}
		}
	}
	syntheses := 0
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		if a := attemptForSession(t, h.c, s); a.Role == RoleSynthesizer {
			if syntheses++; syntheses == 2 {
				writeT(t, filepath.Join(a.ArtifactsDir, ReportFile), `{"schema_version": 1, "report_type": "something else"}`)
				s.info.Status = "waiting"
				return
			}
		}
		crew.act(f, s)
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: 1, MaxSteps: 8})
	w = h.run(w.ID, 100)
	if w.State != StateReady || syntheses != 2 {
		t.Fatalf("state %s, phase %s, %d syntheses: %s", w.State, w.Phase, syntheses, w.Reason)
	}
	res := h.researchResult(w)
	if res.Outcome != OutcomeInconclusive || res.Audit.Passed || res.Audit.Verdict != AuditFail || res.Stop.Code != StopBudget || res.Used.Steps > 8 {
		t.Fatalf("result %+v", res)
	}
	body, err := os.ReadFile(h.c.ResultPath(w))
	if err != nil || !strings.Contains(string(body), "## Direct answer") || !strings.Contains(string(body), "**not passed**") {
		t.Fatalf("result.md (%v):\n%s", err, body)
	}
}

// The review's case: with room left only for the synthesis and its audit,
// the lead ends its decision without a report. Retry is refused to keep
// that room, so the controller must not wait: the decision gives way to
// the synthesis, as for a blocked one.
func TestResearch_ASilentDecisionAtTheBudgetGivesWayToTheSynthesis(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		if a := attemptForSession(t, h.c, s); a.Phase == PhaseDirect {
			s.info.Status = "waiting"
			return
		}
		crew.act(f, s)
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxSteps: 6, MaxRevisions: -1})
	w = h.run(w.ID, 100)
	if w.State != StateReady {
		t.Fatalf("state %s, phase %s: %s", w.State, w.Phase, w.Reason)
	}
	res := h.researchResult(w)
	if res.Stop.Code != StopBudget || !strings.Contains(res.Stop.Detail, "without writing its report") || res.Used.Steps > 6 {
		t.Fatalf("result %+v", res)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); err != nil {
		t.Fatalf("no result.md: %v", err)
	}
	synthesized := false
	for _, a := range h.attempts(w.ID) {
		synthesized = synthesized || (a.Role == RoleSynthesizer && a.ExecState == ExecFinished)
	}
	if !synthesized {
		t.Fatal("the synthesis never ran")
	}
}
