package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// --- an answer needs evidence ---------------------------------------------------

func TestSynthesis_AnAnswerNeedsSupportedClaims(t *testing.T) {
	l := Ledger{Question: LedgerQuestion{Subquestions: []Subquestion{{ID: "Q1", Mandatory: true}}},
		Evidence: []LedgerEvidence{{ID: "E1.1", Kind: "observation"}}}
	answered := func() SynthesisReport {
		return SynthesisReport{Outcome: OutcomeAnswered,
			Claims:   []Claim{{ID: "C1", Statement: "s", Class: ClassConfirmed, Supports: []string{"E1.1"}, Basis: "b"}},
			Coverage: []QuestionCoverage{{Subquestion: "Q1", Status: "answered", Claims: []string{"C1"}}}}
	}
	if err := checkSynthesis(answered(), l); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*SynthesisReport){
		"answered without claims":         func(r *SynthesisReport) { r.Claims = nil },
		"partial without claims":          func(r *SynthesisReport) { r.Outcome, r.Claims, r.Coverage[0].Status = OutcomePartial, nil, "partial" },
		"coverage names a missing claim":  func(r *SynthesisReport) { r.Coverage[0].Claims = []string{"C9"} },
		"answered coverage without claim": func(r *SynthesisReport) { r.Coverage[0].Claims = nil },
		"answered by a hypothesis only": func(r *SynthesisReport) {
			r.Claims[0].Class = ClassHypothesis
		},
	} {
		r := answered()
		edit(&r)
		if err := checkSynthesis(r, l); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Inconclusive claims nothing it cannot support.
	in := SynthesisReport{Outcome: OutcomeInconclusive, Coverage: []QuestionCoverage{{Subquestion: "Q1", Status: "unanswered"}}}
	if err := checkSynthesis(in, l); err != nil {
		t.Errorf("an inconclusive answer without claims: %v", err)
	}
}

// The synthesis lists every significant contradiction the evidence
// records, an explained one with its explanation; one it leaves out, or
// explains with nothing, is not accepted. An insignificant one may go.
func TestSynthesis_KeepsEverySignificantContradiction(t *testing.T) {
	l := Ledger{Question: LedgerQuestion{Subquestions: []Subquestion{{ID: "Q1", Mandatory: true}}},
		Evidence: []LedgerEvidence{{ID: "E1.1", Kind: "observation"}, {ID: "E2.1", Kind: "observation"}},
		Contradictions: []Contradiction{
			{ID: "X1", Statement: "the second source records no reset", Evidence: []string{"E1.1", "E2.1"}, Status: "unresolved", Significant: true},
			{ID: "X2", Statement: "a date differs", Status: "unresolved"},
		}}
	answer := func(x ...Contradiction) SynthesisReport {
		return SynthesisReport{Outcome: OutcomeAnswered,
			Claims:         []Claim{{ID: "C1", Statement: "s", Class: ClassConfirmed, Supports: []string{"E1.1"}, Basis: "b"}},
			Coverage:       []QuestionCoverage{{Subquestion: "Q1", Status: "answered", Claims: []string{"C1"}}},
			Contradictions: x}
	}
	unresolved := Contradiction{ID: "X1", Statement: "the second source records no reset", Evidence: []string{"E1.1", "E2.1"}, Status: "unresolved", Significant: true}
	explained := unresolved
	explained.Status, explained.Explanation = "explained", "the second source ran older firmware"
	if err := checkSynthesis(answer(unresolved), l); err != nil {
		t.Errorf("documented unresolved: %v", err)
	}
	if err := checkSynthesis(answer(explained), l); err != nil {
		t.Errorf("explained: %v", err)
	}
	if err := checkSynthesis(answer(), l); err == nil || !strings.Contains(err.Error(), "X1") {
		t.Errorf("left out: %v", err)
	}
	bare := explained
	bare.Explanation = " "
	if err := checkSynthesis(answer(bare), l); err == nil {
		t.Error("explained without an explanation: accepted")
	}
}

// Contradictions are merged and named by their ids, so an analysis or a
// synthesis that gives one without an id, or two under one id, is not
// accepted.
func TestContradictions_HaveIDsOfTheirOwn(t *testing.T) {
	l := Ledger{Question: LedgerQuestion{Subquestions: []Subquestion{{ID: "Q1", Mandatory: true}}},
		Evidence: []LedgerEvidence{{ID: "E1.1", Kind: "observation"}}}
	one := Contradiction{ID: "X1", Statement: "a", Evidence: []string{"E1.1"}, Status: "unresolved", Significant: true}
	other := Contradiction{ID: "X1", Statement: "b", Evidence: []string{"E1.1"}, Status: "unresolved", Significant: true}
	blank := Contradiction{ID: " ", Statement: "c", Evidence: []string{"E1.1"}, Status: "unresolved", Significant: true}
	for name, xs := range map[string][]Contradiction{"repeated": {one, other}, "missing": {blank}} {
		if err := checkGaps(GapsReport{Contradictions: xs}, l, nil); err == nil {
			t.Errorf("an analysis with a %s id: accepted", name)
		}
		r := SynthesisReport{Outcome: OutcomeAnswered,
			Claims:         []Claim{{ID: "C1", Statement: "s", Class: ClassConfirmed, Supports: []string{"E1.1"}, Basis: "b"}},
			Coverage:       []QuestionCoverage{{Subquestion: "Q1", Status: "answered", Claims: []string{"C1"}}},
			Contradictions: xs}
		if err := checkSynthesis(r, l); err == nil {
			t.Errorf("a synthesis with a %s id: accepted", name)
		}
	}
}

// The answer itself names every significant contradiction of the
// synthesis, as a word of its own.
func TestSynthesis_TheAnswerNamesItsSignificantContradictions(t *testing.T) {
	r := SynthesisReport{Contradictions: []Contradiction{{ID: "X1", Status: "unresolved", Significant: true}, {ID: "X2", Status: "unresolved"}}}
	for body, ok := range map[string]bool{
		"## Contradictions\n\n- X1: the second source records no reset\n": true,
		"## Contradictions\n\n(X1) unresolved\n":                          true,
		"## Contradictions\n\nNone.\n":                                    false,
		"## Contradictions\n\n- X10: another one\n":                       false,
	} {
		if err := contradictionsNamed([]byte(body), r.Contradictions); (err == nil) != ok {
			t.Errorf("%q: %v, want ok %v", body, err, ok)
		}
	}
}

func TestAudit_APassReopensWhatItChecks(t *testing.T) {
	l := Ledger{Sources: []LedgerSource{{ID: "S-11111111"}}, Evidence: []LedgerEvidence{{ID: "E1.1", Kind: "observation"}}}
	claims := []Claim{{ID: "C1", Class: ClassConfirmed, Supports: []string{"E1.1"}}}
	pass := AuditReport{Status: "done", Verdict: AuditPass, ReportSHA256: "v1", Checked: []string{"C1"}, Reopened: []string{"S-11111111", "E1.1"}}
	if err := checkAudit(pass, "v1", claims, l); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*AuditReport){
		"nothing reopened":       func(r *AuditReport) { r.Reopened = nil },
		"an unknown source":      func(r *AuditReport) { r.Reopened = []string{"S-99999999"} },
		"an unknown claim":       func(r *AuditReport) { r.Checked = []string{"C1", "C7"} },
		"nothing checked at all": func(r *AuditReport) { r.Checked = nil },
	} {
		r := pass
		edit(&r)
		if err := checkAudit(r, "v1", claims, l); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// With nothing claimed there is nothing to reopen.
	none := AuditReport{Status: "done", Verdict: AuditPass, ReportSHA256: "v1"}
	if err := checkAudit(none, "v1", nil, l); err != nil {
		t.Errorf("an audit of an answer that claims nothing: %v", err)
	}
}

// The synthesis claims an answer and covers its question with a claim it
// does not make: it runs once more, then its step blocks, and nothing is
// delivered as verified.
func TestResearch_AnswerWithoutEvidenceIsNotVerified(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		r.Status, r.Summary = "incomplete", "searched and found no sources"
		r.Sources, r.Observations, r.Interpretations = nil, nil, nil
		r.Searches = []Search{{Query: "firmware", Where: "web", Outcome: "no_results"}}
		return r
	}
	crew.synth = func(r *SynthesisReport, n int) { r.Claims = nil }
	crew.audit = func(r *AuditReport, n int) { r.Checked, r.Reopened = nil, nil }
	w := h.createResearch(nil)
	w = h.run(w.ID, 100)
	var synths []*Attempt
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleSynthesizer {
			synths = append(synths, a)
		}
		if a.Role == RoleAuditor {
			t.Errorf("an unsupported answer reached the audit: %s", a.ID)
		}
	}
	if w.State != StateBlocked || len(synths) != 2 || !strings.Contains(synths[1].Reason, "C1") {
		t.Fatalf("state %s, syntheses %+v", w.State, synths)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); !errors.Is(err, os.ErrNotExist) {
		t.Error("an unsupported answer was delivered")
	}
}

// --- the step budget holds reruns too --------------------------------------------

// The smallest budget, and the only job writes nothing the first time: it
// runs once more, and the analysis and the lead's decision give way to the
// synthesis and its audit.
func TestResearch_ARerunStaysWithinTheStepBudget(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.silent["researcher/web"] = 1
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1, MaxSteps: 6})
	w = h.run(w.ID, 100)
	atts := h.attempts(w.ID)
	if w.State != StateReady || len(atts) > 6 {
		t.Fatalf("state %s: %s, %d steps: %v", w.State, w.Reason, len(atts), crew.seen)
	}
	if crew.runs["researcher/web/explore"] != 2 {
		t.Errorf("the job ran %d times", crew.runs["researcher/web/explore"])
	}
	for _, a := range atts {
		if a.Role == RoleAnalyst || (a.Role == RoleLead && a.Phase == PhaseDirect) {
			t.Errorf("%s ran past the budget", a.ID)
		}
	}
	if res := h.researchResult(w); res.Stop.Code != StopBudget || res.Stop.By != "controller" || !strings.Contains(res.Stop.Detail, "6 steps") {
		t.Errorf("stop %+v", res.Stop)
	}
}

// The analysis writes nothing, and the budget has no room to run it again:
// the synthesis comes next, without the lead's decision.
func TestResearch_AnAnalysisPastTheBudgetGivesWayToTheSynthesis(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.silent["analyst/analyst"] = 1
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1, MaxSteps: 6})
	w = h.run(w.ID, 100)
	atts := h.attempts(w.ID)
	if w.State != StateReady || len(atts) != 5 {
		t.Fatalf("state %s: %s, %d steps: %v", w.State, w.Reason, len(atts), crew.seen)
	}
	var analyst *Attempt
	for _, a := range atts {
		switch {
		case a.Role == RoleAnalyst && analyst != nil:
			t.Errorf("the analysis ran again: %s", a.ID)
		case a.Role == RoleAnalyst:
			analyst = a
		case a.Role == RoleLead && a.Phase == PhaseDirect:
			t.Errorf("the lead's decision ran past the budget: %s", a.ID)
		}
	}
	res := h.researchResult(w)
	if analyst == nil || res.Stop.Code != StopBudget || res.Stop.By != "controller" || res.Stop.Step != analyst.ID {
		t.Errorf("stop %+v", res.Stop)
	}
}

// The lead's decision cannot be used, and the budget has no room to send it
// back: the synthesis comes next.
func TestResearch_ALeadDecisionPastTheBudgetGivesWayToTheSynthesis(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.directions = []DirectionReport{{Decision: "guess"}}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1, MaxSteps: 6})
	w = h.run(w.ID, 100)
	atts := h.attempts(w.ID)
	if w.State != StateReady || len(atts) != 6 {
		t.Fatalf("state %s: %s, %d steps: %v", w.State, w.Reason, len(atts), crew.seen)
	}
	var direct []*Attempt
	for _, a := range atts {
		if a.Role == RoleLead && a.Phase == PhaseDirect {
			direct = append(direct, a)
		}
	}
	res := h.researchResult(w)
	if len(direct) != 1 || res.Stop.Code != StopBudget || res.Stop.By != "controller" || res.Stop.Step != direct[0].ID ||
		!strings.Contains(res.Stop.Detail, "send it back") {
		t.Errorf("lead decisions %v, stop %+v", direct, res.Stop)
	}
}

// Three jobs write nothing the first time: the budget holds back the
// analysis and the lead's decision for two reruns, not for a third, and
// that job fails saying so.
func TestResearch_ARerunPastTheBudgetFailsTheJob(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = append(crew.jobs, JobRequest{Role: ResearchWeb, Question: "What do the release notes say about channel switches?",
		Sources: []string{"release notes"}, Subquestions: []string{"Q2"}})
	crew.silent["researcher/web"], crew.silent["researcher/code"] = 2, 1
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1, MaxParallel: 3, MaxJobs: 3, MaxSteps: 8})
	w = h.run(w.ID, 100)
	atts := h.attempts(w.ID)
	if w.State != StateReady || len(atts) != 8 {
		t.Fatalf("state %s: %s, %d steps: %v", w.State, w.Reason, len(atts), crew.seen)
	}
	if n := crew.runs["researcher/web/explore"] + crew.runs["researcher/code/explore"]; n != 5 {
		t.Errorf("%d researcher runs: %v", n, crew.runs)
	}
	evs, err := h.c.Store.View().Events(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for _, e := range evs {
		if e.Kind == "job_failed" && strings.Contains(e.Detail, "no room to run it again") {
			failed++
		}
	}
	if failed != 1 {
		t.Errorf("%d jobs failed for the budget", failed)
	}
}

// A retry the user asks for is held to the same budget.
func TestResearch_ARetryPastTheBudgetIsRefused(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.silent["researcher/web"] = 3
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1, MaxSteps: 6})
	w = h.run(w.ID, 100)
	if atts := h.attempts(w.ID); w.State != StateBlocked || len(atts) != 3 {
		t.Fatalf("state %s: %s, %d steps: %v", w.State, w.Reason, len(atts), crew.seen)
	}
	// One more run still leaves room for the synthesis and its audit.
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if w = h.run(w.ID, 100); w.State != StateBlocked || len(h.attempts(w.ID)) != 4 {
		t.Fatalf("after the first retry: state %s: %s", w.State, w.Reason)
	}
	_, err := h.c.Retry(context.Background(), w.ID, RetryOptions{})
	if err == nil || !strings.Contains(err.Error(), "6 steps") {
		t.Fatalf("retry past the budget: %v", err)
	}
	if atts := h.attempts(w.ID); len(atts) != 4 {
		t.Errorf("%d steps after a refused retry", len(atts))
	}
}

// --- a failed targeted wave ends on the evidence found before ----------------------

// The targeted wave's only job gives no report twice. The first wave found
// evidence, so the wave does not block: the analysis and the lead go on
// while the budget has room for them.
func TestResearch_AFailedTargetedWaveGoesOn(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{{
		Role: ResearchInternal, Question: "What contradicts the first observation?", Sources: []string{"internal"},
		Trigger: "E1.1", Why: "test the explanation", Resolves: "an independent source", Inputs: []string{"E1.1"},
	}}}}
	crew.silent["researcher/internal"] = 2
	w := h.createResearch(nil)
	w = h.run(w.ID, 100)
	if w.State != StateReady {
		t.Fatalf("state %s, phase %s: %s", w.State, w.Phase, w.Reason)
	}
	if crew.runs["analyst/analyst/analyze"] != 2 || crew.runs["lead/lead/direct"] != 2 {
		t.Errorf("runs %v: the analysis and the lead's decision follow the failed wave", crew.runs)
	}
	p, err := h.c.ResearchProgress(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Jobs) != 2 || p.Jobs[1].State != "failed" {
		t.Errorf("jobs %+v", p.Jobs)
	}
	if res := h.researchResult(w); res.Outcome != OutcomeAnswered || !res.Audit.Passed {
		t.Errorf("outcome %s, audit %+v", res.Outcome, res.Audit)
	}
}

// The same wave with room only for the synthesis and its audit: the answer
// rests on the first wave, and research stops for the budget, naming the
// wave that gave nothing.
func TestResearch_AFailedTargetedWavePastTheBudgetGoesToTheSynthesis(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{{
		Role: ResearchInternal, Question: "What contradicts the first observation?", Sources: []string{"internal"},
		Trigger: "E1.1", Why: "test the explanation", Resolves: "an independent source", Inputs: []string{"E1.1"},
	}}}}
	crew.silent["researcher/internal"] = 2
	w := h.createResearch(&ResearchOptions{MaxSteps: 9, MaxRevisions: -1})
	w = h.run(w.ID, 100)
	atts := h.attempts(w.ID)
	if w.State != StateReady || len(atts) > 9 {
		t.Fatalf("state %s, phase %s: %s, %d steps: %v", w.State, w.Phase, w.Reason, len(atts), crew.seen)
	}
	if crew.runs["analyst/analyst/analyze"] != 1 || crew.runs["synthesizer/synthesizer/synthesize"] != 1 || crew.runs["auditor/auditor/audit"] != 1 {
		t.Errorf("runs %v", crew.runs)
	}
	res := h.researchResult(w)
	if res.Stop.Code != StopBudget || res.Stop.By != "controller" || !strings.Contains(res.Stop.Detail, "wave 2") {
		t.Errorf("stop %+v", res.Stop)
	}
	if res.Outcome != OutcomeAnswered || !res.Audit.Passed || res.Used.Steps != len(atts) {
		t.Errorf("outcome %s, audit %+v, used %+v", res.Outcome, res.Audit, res.Used)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); err != nil {
		t.Error(err)
	}
}

// The first wave's only report says its source is unavailable, so nothing
// was observed, and the targeted wave after it gives no report: the
// research still ends, inconclusive, instead of waiting for a retry the
// budget refuses.
func TestResearch_AFailedWaveAfterOnlyBlockedReportsEndsInconclusive(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		r.Status, r.Summary = "blocked", "the only permitted source is unavailable"
		r.Sources[0].Access = "unavailable"
		r.Observations, r.Interpretations = nil, nil
		r.Searches = []Search{{Query: "firmware", Where: "permitted source", Outcome: "unavailable"}}
		return r
	}
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{{
		Role: ResearchInternal, Question: "Do the internal notes record the drop?", Sources: []string{"internal"},
		Trigger: "the web source is unavailable", Why: "it is the only other source", Resolves: "a recorded drop",
	}}}}
	crew.silent["researcher/internal"] = 2
	crew.synth = func(r *SynthesisReport, n int) {
		r.Outcome, r.Claims = OutcomeInconclusive, nil
		r.Coverage[0].Status, r.Coverage[0].Claims = "unanswered", nil
	}
	crew.audit = func(r *AuditReport, n int) { r.Checked, r.Reopened = nil, nil }
	w := h.createResearch(&ResearchOptions{MaxSteps: 9, MaxRevisions: -1})
	w = h.run(w.ID, 100)
	if w.State != StateReady {
		t.Fatalf("state %s, phase %s: %s", w.State, w.Phase, w.Reason)
	}
	res := h.researchResult(w)
	if res.Outcome != OutcomeInconclusive || res.Stop.Code != StopBudget || !strings.Contains(res.Stop.Detail, "wave 2") {
		t.Errorf("outcome %s, stop %+v", res.Outcome, res.Stop)
	}
}

// The first wave gives nothing and the budget has no room to run its job
// again: the block does not offer a retry the budget refuses.
func TestResearch_AFailedFirstWavePastTheBudgetOffersNoRetry(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.silent["researcher/web"] = 3
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1, MaxSteps: 6})
	w = h.run(w.ID, 100)
	if w.State != StateBlocked || !strings.Contains(w.Reason, "retry runs this job again") {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	if w.State != StateBlocked || !strings.Contains(w.Reason, "no job of wave 1 gave a usable report") ||
		strings.Contains(w.Reason, "retry runs") || !strings.Contains(w.Reason, "6 steps") {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil {
		t.Error("the budget's refusal and the block disagree")
	}
}

// --- an answer documents every significant contradiction ---------------------------

// The analyst records a significant contradiction. A synthesis that leaves
// it out is not accepted and runs once more, told why; the answer that
// documents it is audited and delivered, and result.json, the progress and
// result.md all show it.
func TestResearch_AnAnswerDocumentsEverySignificantContradiction(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	x1 := Contradiction{ID: "X1", Statement: "the second source records no reset", Evidence: []string{"E1.1"}, Status: "unresolved", Significant: true}
	syntheses := 0
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		crew.act(f, s)
		a := attemptForSession(t, h.c, s)
		path := filepath.Join(a.ArtifactsDir, ReportFile)
		switch a.Role {
		case RoleAnalyst:
			var r GapsReport
			if err := readJSONLoose(path, &r); err != nil {
				t.Fatal(err)
			}
			r.Contradictions = []Contradiction{x1}
			crew.write(path, r)
		case RoleSynthesizer:
			if syntheses++; syntheses == 1 {
				return // leaves X1 out
			}
			var r SynthesisReport
			if err := readJSONLoose(path, &r); err != nil {
				t.Fatal(err)
			}
			r.Contradictions = []Contradiction{x1}
			crew.write(path, r)
			b, err := os.ReadFile(draftPath(a))
			if err != nil {
				t.Fatal(err)
			}
			writeT(t, draftPath(a), string(b)+"\n## Contradictions\n\n- X1: the second source records no reset (unresolved).\n")
		}
	}
	w := h.createResearch(nil)
	w = h.run(w.ID, 100)
	if w.State != StateReady {
		t.Fatalf("state %s, phase %s: %s", w.State, w.Phase, w.Reason)
	}
	var synth []*Attempt
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleSynthesizer {
			synth = append(synth, a)
		}
	}
	if len(synth) != 2 || !strings.Contains(synth[0].Reason, "X1") {
		t.Fatalf("syntheses %d, the first: %s", len(synth), synth[0].Reason)
	}
	if prompt := crew.prompts[synth[1].ID]; !strings.Contains(prompt, synth[0].ID) || !strings.Contains(prompt, "X1") {
		t.Errorf("the rerun is not told why the first synthesis was refused:\n%s", prompt)
	}
	res := h.researchResult(w)
	p, err := h.c.ResearchProgress(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.UnresolvedContradictions != 1 || p.Contradictions != 1 {
		t.Errorf("unresolved contradictions: result %d, progress %d", res.UnresolvedContradictions, p.Contradictions)
	}
	body, err := os.ReadFile(h.c.ResultPath(w))
	if err != nil {
		t.Fatal(err)
	}
	answer, trailer, _ := strings.Cut(string(body), AuditTrailerMarker)
	if !strings.Contains(answer, "X1") || !strings.Contains(trailer, "X1") {
		t.Errorf("result.md does not document X1:\n%s", body)
	}
}

// --- sources that cannot be reached ------------------------------------------------

func TestResearch_UnavailableSourcesEndInconclusive(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		r.Status, r.Summary = "blocked", "the only permitted source is unavailable"
		r.Sources[0].Access = "unavailable"
		r.Observations, r.Interpretations = nil, nil
		r.Searches = []Search{{Query: "firmware", Where: "permitted source", Outcome: "unavailable"}}
		return r
	}
	crew.directions = []DirectionReport{{Decision: DecisionSynthesize, Stop: StopUnavailable, StopDetail: "the only permitted source is unavailable"}}
	crew.synth = func(r *SynthesisReport, n int) {
		r.Outcome, r.Claims = OutcomeInconclusive, nil
		r.Coverage[0].Status, r.Coverage[0].Claims = "unanswered", nil
	}
	crew.audit = func(r *AuditReport, n int) { r.Checked, r.Reopened = nil, nil }
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Restrict: "only this source"})
	w = h.run(w.ID, 100)
	if w.State != StateReady {
		t.Fatalf("state %s, phase %s: %s", w.State, w.Phase, w.Reason)
	}
	res := h.researchResult(w)
	if res.Outcome != OutcomeInconclusive || res.Stop.Code != StopUnavailable || res.Stop.By != "lead" || res.Availability["unavailable"] == 0 {
		t.Errorf("outcome %s stop %+v availability %v", res.Outcome, res.Stop, res.Availability)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); err != nil {
		t.Error(err)
	}
	if !slices.Contains(crew.seen, "analyst/analyst") {
		t.Error("the unavailable sources were not analysed")
	}
}

// --- a device stays leased while its session may still act ----------------------

type stopFails struct {
	*fakeSessions
	id   string
	fail bool
}

func (s *stopFails) Stop(ctx context.Context, id string) error {
	if id == s.id && s.fail {
		return errors.New("stop failed; the session still runs")
	}
	return s.fakeSessions.Stop(ctx, id)
}

func TestResearch_DeviceLeaseStaysWhileTheOldSessionRuns(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = []JobRequest{{Role: ResearchRuntime, Question: "observe the fixture", Sources: []string{"fixture"}, Targets: []string{"fixture"}, Active: true}}
	crew.inTurn["researcher/runtime"] = true
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		if n == 1 {
			r.Sources[0].Access = "invalid"
		}
		return r
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Hosts: []string{"fixture"}, AllowChanges: "run the fixture experiment"})
	h.run(w.ID, 5)
	atts := h.attempts(w.ID)
	if len(atts) != 2 || atts[1].ExecState != ExecRunning {
		t.Fatalf("steps %+v", atts)
	}
	old := atts[1]
	stop := &stopFails{fakeSessions: h.f, id: old.SessionID, fail: true}
	h.c.Sessions = stop
	stale := time.Now().Add(-reportSettle - time.Minute)
	if err := os.Chtimes(filepath.Join(old.ArtifactsDir, ReportFile), stale, stale); err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 5)
	atts = h.attempts(w.ID)
	leases := mustLeases(t, h.c)
	if len(leases) != 1 || leases[0].AttemptID != old.ID {
		t.Fatalf("the old session may still run, but the lease is %+v", leases)
	}
	if len(atts) != 3 || atts[2].ExecState != ExecQueued || !strings.Contains(atts[2].Reason, "device:fixture") {
		t.Fatalf("the rerun did not wait for the device: %+v", atts[len(atts)-1])
	}
	// Once the old session is stopped, its lease goes to the rerun.
	stop.fail = false
	h.run(w.ID, 3)
	if leases := mustLeases(t, h.c); len(leases) != 1 || leases[0].AttemptID != atts[2].ID {
		t.Fatalf("after the old session stopped: leases %+v", leases)
	}
	crew.inTurn["researcher/runtime"] = false
	for _, s := range h.f.sessions {
		if s.id != old.SessionID && strings.Contains(s.title, "-research-runtime") {
			s.info.Status = "waiting"
		}
	}
	if w = h.run(w.ID, 80); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Errorf("leases after the run: %+v", leases)
	}
}

// Cancel frees a lease a stopped step still held, once its session is gone.
func TestResearch_CancelFreesALeaseOfAnEndedStep(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = []JobRequest{{Role: ResearchRuntime, Question: "observe the fixture", Sources: []string{"fixture"}, Targets: []string{"fixture"}, Active: true}}
	crew.inTurn["researcher/runtime"] = true
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		r.Sources[0].Access = "invalid"
		return r
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Hosts: []string{"fixture"}, AllowChanges: "run the fixture experiment"})
	h.run(w.ID, 5)
	old := h.attempts(w.ID)[1]
	h.c.Sessions = &stopFails{fakeSessions: h.f, id: old.SessionID, fail: true}
	stale := time.Now().Add(-reportSettle - time.Minute)
	if err := os.Chtimes(filepath.Join(old.ArtifactsDir, ReportFile), stale, stale); err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 5)
	if leases := mustLeases(t, h.c); len(leases) != 1 || leases[0].AttemptID != old.ID {
		t.Fatalf("leases %+v", leases)
	}
	h.c.Sessions = h.f
	if _, err := h.c.Cancel(context.Background(), w.ID); err != nil {
		t.Fatal(err)
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Errorf("leases after cancel: %+v", leases)
	}
}

// A lease kept by a failed job whose session did not stop is freed once
// the session is gone, while the workflow is blocked on that job.
func TestResearch_AKeptLeaseIsFreedWhileTheWorkflowIsBlocked(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = []JobRequest{{Role: ResearchRuntime, Question: "observe the fixture", Sources: []string{"fixture"}, Targets: []string{"fixture"}, Active: true}}
	crew.inTurn["researcher/runtime"] = true
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		r.Sources[0].Access = "invalid"
		return r
	}
	settled := func(a *Attempt) {
		t.Helper()
		stale := time.Now().Add(-reportSettle - time.Minute)
		if err := os.Chtimes(filepath.Join(a.ArtifactsDir, ReportFile), stale, stale); err != nil {
			t.Fatal(err)
		}
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Hosts: []string{"fixture"}, AllowChanges: "run the fixture experiment"})
	h.run(w.ID, 5)
	settled(h.attempts(w.ID)[1])
	h.run(w.ID, 5)
	atts := h.attempts(w.ID)
	if len(atts) != 3 || atts[2].SessionID == "" {
		t.Fatalf("the job did not run again: %+v", atts[len(atts)-1])
	}
	rerun := atts[2]
	stop := &stopFails{fakeSessions: h.f, id: rerun.SessionID, fail: true}
	h.c.Sessions = stop
	settled(rerun)
	if w = h.run(w.ID, 5); w.State != StateBlocked {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	if leases := mustLeases(t, h.c); len(leases) != 1 || leases[0].AttemptID != rerun.ID {
		t.Fatalf("the rerun's session may still run, but the leases are %+v", leases)
	}
	stop.fail = false
	if err := h.c.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Errorf("leases once the session stopped: %+v", leases)
	}
	if w, _ = h.c.Store.View().Workflow(w.ID); w.State != StateBlocked {
		t.Errorf("state %s: %s", w.State, w.Reason)
	}
}

// --- accounts are fixed at creation -------------------------------------------------

func researchConfig(t *testing.T) func(defaultAccount string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(session.ClearUserConfigCache)
	path, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	personal, campus := t.TempDir(), t.TempDir()
	return func(defaultAccount string) {
		t.Helper()
		text := "[profiles.personal.claude]\nconfig_dir = \"" + personal + "\"\n[profiles.campus.claude]\nconfig_dir = \"" + campus + "\"\n"
		if defaultAccount != "" {
			text = "[claude]\ndefault_account = \"" + defaultAccount + "\"\n" + text
		}
		writeT(t, path, text)
		session.ClearUserConfigCache()
	}
}

func TestResearch_DefaultAccountIsFixedAtCreation(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	setDefault := researchConfig(t)
	setDefault("personal")
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion})
	if err != nil {
		t.Fatal(err)
	}
	setDefault("campus") // the user switches the default while the workflow runs
	if w = h.run(w.ID, 100); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	launched := map[string]LaunchSpec{}
	for _, l := range h.f.launches {
		launched[l.Title] = l
	}
	for _, a := range h.attempts(w.ID) {
		want := ""
		if a.Assignment.Tool == "claude" {
			want = "personal"
		}
		l, ok := launched[a.SessionTitle]
		if a.Role == RoleLead && !ok {
			continue // a later lead step goes to the same session
		}
		if a.Assignment.Account != want || l.Account != want {
			t.Errorf("%s (%s, %s) runs on %q, launched on %q, want %q", a.ID, researchLabel(a), a.Assignment.Tool, a.Assignment.Account, l.Account, want)
		}
		if want != "" && !slices.Contains(LaunchArgs(l), "--account") {
			t.Errorf("%s launched without --account: %v", a.ID, LaunchArgs(l))
		}
	}
}

// A workflow created without a default account never launches a Claude
// step on one that appears later: the step waits for the user.
func TestResearch_ANewDefaultAccountStopsTheLaunch(t *testing.T) {
	h, _ := newResearchHarness(t)
	setDefault := researchConfig(t)
	setDefault("")
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion})
	if err != nil {
		t.Fatal(err)
	}
	setDefault("campus")
	w = h.run(w.ID, 10)
	atts := h.attempts(w.ID)
	if w.State != StateBlocked || len(h.f.launches) != 0 || !strings.Contains(atts[0].Reason, `"campus"`) {
		t.Fatalf("state %s, %d launches, reason %q", w.State, len(h.f.launches), atts[0].Reason)
	}
}

// writeClaudeConfig writes the user's config and drops its cache.
func writeClaudeConfig(t *testing.T, text string) {
	t.Helper()
	path, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, path, text)
	session.ClearUserConfigCache()
}

// A Claude step with no account runs on the configuration directory new
// sessions got when the workflow was created; when the group's, the
// profile's or the global config_dir points elsewhere now, it waits for
// the user instead of running on another account.
func TestResearch_AChangedClaudeConfigDirStopsTheLaunch(t *testing.T) {
	for name, key := range map[string]string{"group": "[groups.fixture.claude]", "global": "[claude]"} {
		t.Run(name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[:1]
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Cleanup(session.ClearUserConfigCache)
			original, replacement := t.TempDir(), t.TempDir()
			writeClaudeConfig(t, key+"\nconfig_dir = \""+original+"\"\n")
			w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Group: "fixture", Kind: KindResearch, Goal: researchQuestion})
			if err != nil {
				t.Fatal(err)
			}
			writeClaudeConfig(t, key+"\nconfig_dir = \""+replacement+"\"\n")
			w = h.run(w.ID, 10)
			atts := h.attempts(w.ID)
			if w.State != StateBlocked || len(h.f.launches) != 0 || !strings.Contains(atts[0].Reason, replacement) {
				t.Fatalf("state %s, %d launches, reason %q", w.State, len(h.f.launches), atts[0].Reason)
			}
			// Put back, the step runs.
			writeClaudeConfig(t, key+"\nconfig_dir = \""+original+"\"\n")
			if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
				t.Fatal(err)
			}
			if w = h.run(w.ID, 100); w.State != StateReady {
				t.Fatalf("state %s: %s", w.State, w.Reason)
			}
		})
	}
}

// The directory is resolved as the launched session resolves it, without
// the CLAUDE_CONFIG_DIR of the process that creates the workflow: the
// driver and the launches never see that variable, so it must not stop
// them.
func TestResearch_AnAmbientClaudeConfigDirIsNotFrozen(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(session.ClearUserConfigCache)
	writeClaudeConfig(t, "")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if w = h.run(w.ID, 100); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
}

// A role's named account keeps the config dir it had when the workflow
// was created: when [profiles.<account>] points the same name at another
// directory later, the step waits for the user instead of running there.
// The same holds for a Codex account.
func TestResearch_ANamedAccountWhoseConfigDirChangedStopsTheLaunch(t *testing.T) {
	tests := map[string]struct {
		block, role string
		tool        string
	}{
		"claude": {"[profiles.personal.claude]", "lead", "claude"},
		"codex":  {"[profiles.personal.codex]", "code", "codex"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[1:] // the code job
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Cleanup(session.ClearUserConfigCache)
			original, replacement := t.TempDir(), t.TempDir()
			config := func(dir string) {
				writeClaudeConfig(t, tt.block+"\nconfig_dir = \""+dir+"\"\n[workflow.accounts.research]\n"+tt.role+" = \"personal\"\n")
			}
			config(original)
			w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion})
			if err != nil {
				t.Fatal(err)
			}
			config(replacement)
			w = h.run(w.ID, 20)
			for _, l := range h.f.launches {
				if l.Account == "personal" {
					t.Fatalf("%s launched on account personal after its config dir moved to %s", l.Title, replacement)
				}
			}
			var blocked *Attempt
			for _, a := range h.attempts(w.ID) {
				if a.ExecState == ExecBlocked {
					blocked = a
				}
			}
			if w.State != StateBlocked || blocked == nil || blocked.Assignment.Tool != tt.tool ||
				!strings.Contains(blocked.Reason, replacement) || !strings.Contains(blocked.Reason, `"personal"`) {
				t.Fatalf("state %s, blocked %+v", w.State, blocked)
			}
			// Put back, the step runs on its account.
			config(original)
			if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
				t.Fatal(err)
			}
			if w = h.run(w.ID, 100); w.State != StateReady {
				t.Fatalf("state %s: %s", w.State, w.Reason)
			}
			ran := false
			for _, l := range h.f.launches {
				ran = ran || (l.Account == "personal" && l.Tool == tt.tool)
			}
			if !ran {
				t.Errorf("no %s step ran on account personal", tt.tool)
			}
		})
	}
}

// A workflow stored before account dirs were recorded runs its named
// accounts as it did: nothing was frozen, so nothing can have moved.
func TestResearch_AccountDirsAreCheckedOnlyWhenRecorded(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(session.ClearUserConfigCache)
	dir := t.TempDir()
	writeClaudeConfig(t, "[profiles.personal.claude]\nconfig_dir = \""+dir+"\"\n")
	if why := accountMoved(nil, "claude", "personal", ""); why != "" {
		t.Errorf("no recorded dirs: %s", why)
	}
	recorded := map[string]string{accountKey("claude", "personal"): dir}
	if why := accountMoved(recorded, "claude", "personal", ""); why != "" {
		t.Errorf("unchanged: %s", why)
	}
	writeClaudeConfig(t, "[profiles.personal.claude]\nconfig_dir = \""+t.TempDir()+"\"\n")
	if why := accountMoved(recorded, "claude", "personal", ""); why == "" {
		t.Error("a moved config dir passed")
	}
	writeClaudeConfig(t, "")
	if why := accountMoved(recorded, "claude", "personal", ""); why == "" {
		t.Error("an account that is gone passed")
	}
}

// --- read only ------------------------------------------------------------------------

func TestResearch_SessionsRunReadOnlyInTheirOwnDirectory(t *testing.T) {
	h, _ := newResearchHarness(t)
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	if w = h.run(w.ID, 80); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	byTitle := map[string]*Attempt{}
	for _, a := range h.attempts(w.ID) {
		byTitle[a.SessionTitle] = a
	}
	for _, l := range h.f.launches {
		if !l.ReadOnly || !slices.Contains(LaunchArgs(l), "--read-only") {
			t.Errorf("%s launched without --read-only: %v", l.Title, LaunchArgs(l))
		}
		a := byTitle[l.Title]
		want := a.ArtifactsDir
		if a.Role == RoleLead {
			want = filepath.Join(h.c.Root, w.ID, "attempts")
		}
		if l.Path != want {
			t.Errorf("%s runs in %s, want %s", l.Title, l.Path, want)
		}
		if rel, err := filepath.Rel(l.Path, filepath.Join(a.ArtifactsDir, ReportFile)); err != nil || strings.HasPrefix(rel, "..") {
			t.Errorf("%s writes its report outside its directory: %s", l.Title, rel)
		}
		// Nothing waits for an approval: another write is refused.
		if b, err := os.ReadFile(filepath.Join(a.ArtifactsDir, PromptFile)); err != nil || strings.Contains(string(b), "approval") ||
			!strings.Contains(string(b), "anything else that writes is refused") {
			t.Errorf("%s: the prompt does not say other writes are refused (%v)", l.Title, err)
		}
	}
	if args := LaunchArgs(LaunchSpec{Title: "v", Command: "true", ReadOnly: true}); slices.Contains(args, "--read-only") {
		t.Errorf("a program session got --read-only: %v", args)
	}
}

// A read-only Claude step reads the workflow's own files, the directory
// the research started from and every source the user named, and nothing
// else; a document's directory stands for the document. Codex reads
// everywhere and gets none.
func TestResearch_ClaudeStepsReadTheirSources(t *testing.T) {
	h, _ := newResearchHarness(t)
	docs, other := t.TempDir(), t.TempDir()
	doc := filepath.Join(other, "spec.pdf")
	writeT(t, doc, "%PDF")
	writeT(t, filepath.Join(h.repo, "notes", "a.md"), "notes")
	// A relative path is read from the research's directory.
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Paths: []string{docs, doc, "notes"}, Repos: []string{h.repo}})
	if w = h.run(w.ID, 80); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	// A researcher reads the question, not the workflow's other files.
	want := []string{filepath.Join(h.c.Root, w.ID), h.repo, docs, other, filepath.Join(h.repo, "notes")}
	researcher := append([]string{filepath.Join(h.c.researchDir(w), "context")}, want[1:]...)
	claude := 0
	for _, l := range h.f.launches {
		if l.Tool != "claude" {
			if len(l.ReadDirs) != 0 {
				t.Errorf("%s (%s) reads %q", l.Title, l.Tool, l.ReadDirs)
			}
			continue
		}
		claude++
		w := want
		if strings.Contains(l.Title, "-research-") {
			w = researcher
		}
		if !slices.Equal(l.ReadDirs, w) {
			t.Errorf("%s reads %q, want %q", l.Title, l.ReadDirs, w)
		}
	}
	if claude == 0 {
		t.Fatal("no Claude step launched")
	}
}

// A job the user authorized to change a device is read only on this
// machine too: the authorization names what it may do, not a mode without
// checks.
func TestResearch_AnAuthorizedJobRunsReadOnlyToo(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = []JobRequest{{Role: ResearchRuntime, Question: "restart the radio and watch the link", Sources: []string{"dut1"},
		Targets: []string{"dut1"}, Active: true}, crew.jobs[0]}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Hosts: []string{"dut1"}, AllowChanges: "restart the radio"})
	if w = h.run(w.ID, 80); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	runtime := 0
	for _, l := range h.f.launches {
		if strings.Contains(l.Title, "-research-runtime") {
			runtime++
		}
		if !l.ReadOnly {
			t.Errorf("%s is not read only", l.Title)
		}
	}
	if runtime != 1 {
		t.Errorf("%d runtime launches", runtime)
	}
}
