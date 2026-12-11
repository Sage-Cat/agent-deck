package workflow

import (
	"errors"
	"os"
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
