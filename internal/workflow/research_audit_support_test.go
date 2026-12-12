package workflow

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A claim counts as verified only when the auditor checked it and reopened
// an observation that supports it (one it cites, or one under an
// interpretation it cites) or the source or original of one: an
// interpretation is a reading, and reopening it alone, what contradicts
// the claim, or evidence it does not rest on verifies nothing. A
// contradicted claim rests on what contradicts it. A pass needs every
// claim that cites evidence verified.
func TestAudit_AClaimIsVerifiedOnlyByItsSupport(t *testing.T) {
	l := Ledger{
		Sources: []LedgerSource{{ID: "S1", Original: "S1"}, {ID: "S2", Original: "S2"}, {ID: "S3", Original: "S1"}, {ID: "S4", Original: "S4"}},
		Evidence: []LedgerEvidence{
			{ID: "E1.1", Kind: "observation", Source: "S1"},
			{ID: "E1.2", Kind: "interpretation", Based: []string{"E1.1"}},
			{ID: "E2.1", Kind: "observation", Source: "S2"},
			{ID: "E3.1", Kind: "observation", Source: "S3"},
			{ID: "E4.1", Kind: "observation", Source: "S4"},
		},
	}
	confirmed := Claim{ID: "C1", Class: ClassConfirmed, Supports: []string{"E1.2"}, Contradicts: []string{"E2.1"}}
	contradicted := Claim{ID: "C1", Class: ClassContradicted, Supports: []string{"E4.1"}, Contradicts: []string{"E2.1"}}
	minor := []AuditFinding{{ID: "F1", Claim: "C1", Problem: "citation", Fix: "synthesis"}}
	for _, c := range []struct {
		name     string
		claim    Claim
		checked  []string
		reopened []string
		findings []AuditFinding
		ok       bool
	}{
		{"checked, only the interpretation it cites reopened", confirmed, []string{"C1"}, []string{"E1.2"}, nil, false},
		{"checked, the interpretation and the observation under it reopened", confirmed, []string{"C1"}, []string{"E1.2", "E1.1"}, nil, true},
		{"checked, the observation it cites reopened", Claim{ID: "C1", Class: ClassConfirmed, Supports: []string{"E4.1"}}, []string{"C1"}, []string{"E4.1"}, nil, true},
		{"checked, the observation under it reopened", confirmed, []string{"C1"}, []string{"E1.1"}, nil, true},
		{"checked, the source of its support reopened", confirmed, []string{"C1"}, []string{"S1"}, nil, true},
		{"checked, another copy of its original reopened", confirmed, []string{"C1"}, []string{"S3"}, nil, false},
		{"checked, support and counterevidence reopened", confirmed, []string{"C1"}, []string{"E1.1", "E2.1"}, nil, true},
		{"checked, only the counterevidence reopened", confirmed, []string{"C1"}, []string{"E2.1"}, nil, false},
		{"checked, only the source of the counterevidence reopened", confirmed, []string{"C1"}, []string{"S2"}, nil, false},
		{"checked, unrelated evidence reopened", confirmed, []string{"C1"}, []string{"E4.1"}, nil, false},
		{"checked, nothing reopened", confirmed, []string{"C1"}, nil, nil, false},
		{"its support reopened, but not checked", confirmed, nil, []string{"E1.1"}, nil, false},
		{"its support reopened, a minor finding, not checked", confirmed, nil, []string{"E1.1"}, minor, false},
		{"checked with a minor finding, its support reopened", confirmed, []string{"C1"}, []string{"E1.1"}, minor, true},
		{"contradicted: what contradicts it reopened", contradicted, []string{"C1"}, []string{"E2.1"}, nil, true},
		{"contradicted: only what supports it reopened", contradicted, []string{"C1"}, []string{"E4.1"}, nil, false},
		// A hypothesis that cites only counterevidence rests on it.
		{"hypothesis on counterevidence: it reopened", Claim{ID: "C1", Class: ClassHypothesis, Contradicts: []string{"E2.1"}}, []string{"C1"}, []string{"E2.1"}, nil, true},
		{"hypothesis with support: only counterevidence reopened", Claim{ID: "C1", Class: ClassHypothesis, Supports: []string{"E4.1"}, Contradicts: []string{"E2.1"}},
			[]string{"C1"}, []string{"E2.1"}, nil, false},
		// A confirmed claim without support (which the synthesis check
		// refuses) cannot pass either.
		{"confirmed on counterevidence only", Claim{ID: "C1", Class: ClassConfirmed, Contradicts: []string{"E2.1"}}, []string{"C1"}, []string{"E2.1"}, nil, false},
	} {
		r := AuditReport{Status: "done", Verdict: AuditPass, ReportSHA256: "v1", Checked: c.checked, Reopened: c.reopened, Findings: c.findings}
		err := checkAudit(r, "v1", []Claim{c.claim}, l)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
		if got := auditVerified(r, c.claim, l); got != c.ok {
			t.Errorf("%s: verified %v, want %v", c.name, got, c.ok)
		}
	}
	// One piece of evidence for one claim and against another verifies
	// only the first: the second needs what supports it.
	two := []Claim{{ID: "C1", Class: ClassConfirmed, Supports: []string{"E2.1"}}, {ID: "C2", Class: ClassLikely, Supports: []string{"E4.1"}, Contradicts: []string{"E2.1"}}}
	for _, c := range []struct {
		reopened []string
		ok       bool
	}{{[]string{"E2.1"}, false}, {[]string{"E2.1", "E4.1"}, true}} {
		r := AuditReport{Status: "done", Verdict: AuditPass, ReportSHA256: "v1", Checked: []string{"C1", "C2"}, Reopened: c.reopened}
		if err := checkAudit(r, "v1", two, l); (err == nil) != c.ok {
			t.Errorf("two claims, reopened %v: err %v, want ok %v", c.reopened, err, c.ok)
		} else if err != nil && (!strings.Contains(err.Error(), "C2") || strings.Contains(err.Error(), "C1")) {
			t.Errorf("two claims, reopened %v: %v names the wrong claim", c.reopened, err)
		}
	}
	// A failed audit need not verify anything: it answers for each claim by
	// a check or a finding.
	fail := AuditReport{Status: "done", Verdict: AuditFail, ReportSHA256: "v1", Reopened: []string{"E2.1"},
		Findings: []AuditFinding{{ID: "F1", Claim: "C1", Problem: "unsupported", Fix: "research", Significant: true}}}
	if err := checkAudit(fail, "v1", []Claim{confirmed}, l); err != nil {
		t.Errorf("a failed audit with a finding: %v", err)
	}
}

// The review's case: a confirmed claim with support and counterevidence,
// audited by reopening only the counterevidence, is no pass: the audit is
// refused and runs again, and no answer goes out as verified. Reopening
// its support passes.
func TestResearch_AuditRequiresIndependentCheckOfSupport(t *testing.T) {
	for _, c := range []struct {
		name     string
		reopened []string
		pass     bool
	}{
		{"only the counterevidence", []string{"E2.1"}, false},
		{"the support", []string{"E1.1", "E2.1"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.synth = func(r *SynthesisReport, _ int) { r.Claims[0].Contradicts = []string{"E2.1"} }
			crew.audit = func(r *AuditReport, _ int) { r.Reopened = c.reopened }
			w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1})
			w = h.run(w.ID, 100)
			if c.pass {
				if res := h.researchResult(w); w.State != StateReady || !res.Audit.Passed || res.Outcome != OutcomeAnswered {
					t.Fatalf("state %s: %s; result %+v", w.State, w.Reason, res)
				}
				return
			}
			if w.State == StateReady {
				res := h.researchResult(w)
				t.Fatalf("a confirmed claim was verified by reopening only its counterevidence: outcome %s, audit %+v", res.Outcome, res.Audit)
			}
			var audits []*Attempt
			for _, a := range h.attempts(w.ID) {
				if a.Role == RoleAuditor {
					audits = append(audits, a)
				}
			}
			if len(audits) == 0 || !strings.Contains(audits[0].Reason, "C1") || !strings.Contains(audits[0].Reason, "support") {
				t.Fatalf("the audit was not refused for C1's support: %+v", audits)
			}
			if _, err := os.Stat(h.c.ResultPath(w)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("an answer was delivered: %v", err)
			}
		})
	}
}

// The review's case: a likely claim that rests on a researcher's
// interpretation alone, audited by reopening only that interpretation, is
// no pass: the audit is refused, saying what to open, and no answer goes
// out as verified. Reopening the observation under it passes.
func TestResearch_AuditDoesNotVerifyFromAnInterpretationAlone(t *testing.T) {
	for _, c := range []struct {
		name     string
		reopened []string
		pass     bool
	}{
		{"only the interpretation", []string{"E1.2"}, false},
		{"the observation under it", []string{"E1.2", "E1.1"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.synth = func(r *SynthesisReport, _ int) {
				r.Claims[0].Class = ClassLikely
				r.Claims[0].Supports = []string{"E1.2"}
				r.Claims[0].Basis = "inferred in the researcher's interpretation"
			}
			crew.audit = func(r *AuditReport, _ int) { r.Reopened = c.reopened }
			w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1})
			w = h.run(w.ID, 120)
			if c.pass {
				if res := h.researchResult(w); w.State != StateReady || !res.Audit.Passed || res.Outcome != OutcomeAnswered {
					t.Fatalf("state %s: %s; result %+v", w.State, w.Reason, res)
				}
				return
			}
			if w.State == StateReady {
				if res := h.researchResult(w); res.Outcome == OutcomeAnswered || res.Audit.Passed {
					t.Fatalf("outcome %s, audit passed %t, reopened %v: the audit read the interpretation alone", res.Outcome, res.Audit.Passed, res.Audit.Reopened)
				}
			}
			var audits []*Attempt
			for _, a := range h.attempts(w.ID) {
				if a.Role == RoleAuditor {
					audits = append(audits, a)
				}
			}
			if len(audits) == 0 || !strings.Contains(audits[0].Reason, "C1") || !strings.Contains(audits[0].Reason, "interpretation") {
				t.Fatalf("the audit was not refused for C1's interpretation: %+v", audits)
			}
		})
	}
}

// The review's case and its class: an answer none of whose claims cites
// evidence (none listed at all, or one that cites nothing) states a number
// in its text, and the audit passes it having verified nothing. The answer
// is delivered, but never as audited with success, anywhere it is shown.
// A pass that did not check the claim at all is refused.
func TestResearch_APassThatVerifiedNothingIsNoPassedAudit(t *testing.T) {
	const number = "Exactly 79% of switch events cause a disconnect."
	for _, c := range []struct {
		name    string
		claims  []Claim
		checked []string
		passed  bool
		refused bool
	}{
		{"no claim listed, nothing checked", nil, nil, false, false},
		{"a claim that cites no evidence, not checked", []Claim{{ID: "C1", Statement: number, Class: ClassUnknown, Basis: "nothing was found"}}, nil, false, true},
		{"a claim that cites no evidence, checked", []Claim{{ID: "C1", Statement: number, Class: ClassHypothesis, Basis: "nothing was found"}}, []string{"C1"}, false, false},
		{"control: a claim verified by its evidence", []Claim{{ID: "C1", Statement: number, Class: ClassHypothesis, Supports: []string{"E1.1"}, Basis: "one observation"}}, []string{"C1"}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[:1]
			if !c.passed {
				crew.findings = func(job *ResearchJob, a *Attempt, _ int) *FindingsReport {
					r := defaultFindings(job, a)
					r.Status, r.Summary = "incomplete", "found no sources"
					r.Sources, r.Observations, r.Interpretations = nil, nil, nil
					return r
				}
			}
			crew.synth = func(r *SynthesisReport, _ int) {
				r.Outcome, r.Claims = OutcomeInconclusive, c.claims
				r.Coverage = []QuestionCoverage{{Subquestion: "Q1", Status: "unanswered"}}
			}
			crew.audit = func(r *AuditReport, _ int) { r.Checked = c.checked }
			h.f.agent = func(f *fakeSessions, s *fakeSession) {
				crew.act(f, s)
				if a := attemptForSession(t, h.c, s); a.Role == RoleSynthesizer {
					writeT(t, draftPath(a), quoteBlock(researchQuestion)+"\n\n"+number+"\n")
				}
			}
			w := h.createResearch(nil)
			w = h.run(w.ID, 90)
			if c.refused {
				if w.State != StateBlocked || w.Phase != PhaseAudit || !strings.Contains(w.Reason, "did not check claims C1") {
					t.Fatalf("state %s, phase %s: %s; want the pass refused for leaving C1 unchecked", w.State, w.Phase, w.Reason)
				}
				return
			}
			if w.State != StateReady {
				t.Fatalf("state %s: %s", w.State, w.Reason)
			}
			res := h.researchResult(w)
			if res.Outcome != OutcomeInconclusive || res.Audit.Verdict != AuditPass || res.Audit.Passed != c.passed {
				t.Fatalf("outcome %s, audit %+v, want passed %v", res.Outcome, res.Audit, c.passed)
			}
			body, err := os.ReadFile(h.c.ResultPath(w))
			if err != nil || !strings.Contains(string(body), number) {
				t.Fatalf("result.md (%v):\n%s", err, body)
			}
			p, err := h.c.ResearchProgress(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			events, err := h.c.Store.View().Events(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			ready := events[len(events)-1]
			if c.passed {
				if !strings.Contains(string(body), "**passed**") || !strings.Contains(w.Reason, "passed") || p.Audit != "passed" || !strings.Contains(ready.Detail, `"audit":"pass"`) {
					t.Errorf("a verified answer is not shown as passed: reason %q, progress %q, event %s\n%s", w.Reason, p.Audit, ready.Detail, body)
				}
				return
			}
			for where, text := range map[string]string{"result.md": string(body), "the reason": w.Reason, "the progress": p.Audit} {
				if !strings.Contains(text, "nothing") || !strings.Contains(text, "verified") || strings.Contains(text, "**passed**") || strings.Contains(text, "answer passed") {
					t.Errorf("%s does not say that nothing was verified:\n%s", where, text)
				}
			}
			if ready.Kind != "ready" || strings.Contains(ready.Detail, `"audit":"pass"`) {
				t.Errorf("the ready event calls it a pass: %s %s", ready.Kind, ready.Detail)
			}
		})
	}
}

// What the audit verifies is the claims listed with their evidence: the
// synthesizer is told that every number and fact of its text belongs to
// one, and the auditor that one left out is a significant finding.
func TestResearch_TheTextsNumbersBelongToClaims(t *testing.T) {
	h, crew := newResearchHarness(t)
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	if w = h.run(w.ID, 80); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	for _, a := range h.attempts(w.ID) {
		want := ""
		switch a.Role {
		case RoleSynthesizer:
			want = "Every number and factual statement in the answer belongs to a claim listed in the report with its evidence"
		case RoleAuditor:
			want = "A number or factual statement in the answer that no listed claim carries is a significant finding"
		default:
			continue
		}
		b, err := os.ReadFile(filepath.Join(a.ArtifactsDir, PromptFile))
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s (%v) is not told: %s", a.ID, err, want)
		}
	}
	if len(crew.prompts) == 0 {
		t.Fatal("fixture: no step ran")
	}
}

// A pass checks every claim of the answer, one that cites no evidence too
// (that the answer words it no stronger than its class), and reopens what
// each piece of evidence a claim rests on rests on: a claim that joins two
// facts is not verified by the support of one.
func TestAudit_APassChecksEveryClaimAndEachSupport(t *testing.T) {
	l := Ledger{
		Sources:  []LedgerSource{{ID: "S1", Original: "S1"}, {ID: "S2", Original: "S2"}},
		Evidence: []LedgerEvidence{{ID: "E1.1", Kind: "observation", Source: "S1"}, {ID: "E2.1", Kind: "observation", Source: "S2"}},
	}
	one := Claim{ID: "C1", Class: ClassConfirmed, Supports: []string{"E1.1"}}
	two := Claim{ID: "C1", Class: ClassConfirmed, Supports: []string{"E1.1", "E2.1"}}
	bare := Claim{ID: "C2", Class: ClassUnknown, Basis: "no measurement found"}
	for _, c := range []struct {
		name     string
		claims   []Claim
		checked  []string
		reopened []string
		ok       bool
	}{
		{"two supports, one reopened", []Claim{two}, []string{"C1"}, []string{"E1.1"}, false},
		{"two supports, one and the source of the other reopened", []Claim{two}, []string{"C1"}, []string{"E1.1", "S2"}, true},
		{"two supports, both reopened", []Claim{two}, []string{"C1"}, []string{"E1.1", "E2.1"}, true},
		{"a claim without evidence left unchecked", []Claim{one, bare}, []string{"C1"}, []string{"E1.1"}, false},
		{"a claim without evidence checked", []Claim{one, bare}, []string{"C1", "C2"}, []string{"E1.1"}, true},
	} {
		r := AuditReport{Status: "done", Verdict: AuditPass, ReportSHA256: "v1", Checked: c.checked, Reopened: c.reopened}
		if err := checkAudit(r, "v1", c.claims, l); (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
	r := AuditReport{Status: "done", Verdict: AuditPass, ReportSHA256: "v1", Checked: []string{"C1"}, Reopened: []string{"E1.1"}}
	if auditVerified(r, two, l) {
		t.Error("a claim on two supports counted as verified with one reopened")
	}
	// A failing audit may leave the claim without evidence to its finding.
	fail := AuditReport{Status: "done", Verdict: AuditFail, ReportSHA256: "v1", Checked: []string{"C1"}, Reopened: []string{"E1.1"},
		Findings: []AuditFinding{{ID: "A1", Claim: "C2", Problem: "overclaim", Fix: "synthesis", Significant: true}}}
	if err := checkAudit(fail, "v1", []Claim{one, bare}, l); err != nil {
		t.Errorf("a failing audit with a finding on the claim without evidence: %v", err)
	}
}
