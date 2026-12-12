package workflow

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The ledger's one rule: a later report adds to what the ledger holds and
// never takes it away. A contradiction keeps its significance, its
// statement and every piece of evidence any report gave it; an
// observation keeps the original its own report named; an audit answers
// for every claim that cites evidence.

// --- contradictions ------------------------------------------------------------

func TestMergeContradictions_ALaterReportAddsAndNeverTakesAway(t *testing.T) {
	x1 := Contradiction{ID: "X1", Statement: "the logs disagree", Evidence: []string{"E1.1", "E2.1"}, Status: "unresolved", Significant: true}
	for _, c := range []struct {
		name   string
		base   []Contradiction
		update []Contradiction
		want   []Contradiction
	}{
		{"restated empty and not significant", []Contradiction{x1},
			[]Contradiction{{ID: "X1", Status: "explained", Explanation: "different conditions"}},
			[]Contradiction{{ID: "X1", Statement: "the logs disagree", Evidence: []string{"E1.1", "E2.1"}, Status: "explained",
				Explanation: "different conditions", Significant: true}}},
		{"more evidence", []Contradiction{x1},
			[]Contradiction{{ID: "X1", Evidence: []string{"E2.1", "E3.1"}, Status: "unresolved"}},
			[]Contradiction{{ID: "X1", Statement: "the logs disagree", Evidence: []string{"E1.1", "E2.1", "E3.1"}, Status: "unresolved", Significant: true}}},
		{"a new statement", []Contradiction{x1},
			[]Contradiction{{ID: "X1", Statement: "the logs disagree on the time", Status: "unresolved"}},
			[]Contradiction{{ID: "X1", Statement: "the logs disagree on the time", Evidence: []string{"E1.1", "E2.1"}, Status: "unresolved", Significant: true}}},
		{"an empty status keeps the earlier one", []Contradiction{x1},
			[]Contradiction{{ID: "X1"}},
			[]Contradiction{x1}},
		{"a new one", []Contradiction{x1},
			[]Contradiction{{ID: "X2", Statement: "versions disagree", Evidence: []string{"E3.1"}, Status: "unresolved"}},
			[]Contradiction{x1, {ID: "X2", Statement: "versions disagree", Evidence: []string{"E3.1"}, Status: "unresolved"}}},
		{"one that becomes significant", []Contradiction{{ID: "X1", Statement: "s", Status: "unresolved"}},
			[]Contradiction{{ID: "X1", Significant: true}},
			[]Contradiction{{ID: "X1", Statement: "s", Status: "unresolved", Significant: true}}},
	} {
		got := mergeContradictions(c.base, c.update)
		if !slices.EqualFunc(got, c.want, sameContradiction) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
	// The base is not changed in place.
	if x1.Evidence[1] != "E2.1" || len(x1.Evidence) != 2 {
		t.Errorf("the merge changed its input: %+v", x1)
	}
}

func sameContradiction(a, b Contradiction) bool {
	return a.ID == b.ID && a.Statement == b.Statement && slices.Equal(a.Evidence, b.Evidence) && a.Status == b.Status &&
		a.Explanation == b.Explanation && a.Significant == b.Significant
}

// Every path into the ledger merges the same way: an earlier analysis,
// the latest one, then the synthesis.
func TestBuildLedger_ContradictionsKeepWhatEveryReportGave(t *testing.T) {
	l := buildLedger(ledgerInput{
		earlierGaps: []*GapsReport{{Contradictions: []Contradiction{{ID: "X1", Statement: "the logs disagree", Evidence: []string{"E1.1", "E2.1"},
			Status: "unresolved", Significant: true}}}},
		gaps: &GapsReport{Contradictions: []Contradiction{{ID: "X1", Evidence: []string{"E3.1"}, Status: "unresolved", Significant: false}}},
		synthesis: &SynthesisReport{Contradictions: []Contradiction{{ID: "X1", Status: "explained", Explanation: "different firmware",
			Significant: false}}},
	})
	want := Contradiction{ID: "X1", Statement: "the logs disagree", Evidence: []string{"E1.1", "E2.1", "E3.1"}, Status: "explained",
		Explanation: "different firmware", Significant: true}
	if len(l.Contradictions) != 1 || !sameContradiction(l.Contradictions[0], want) {
		t.Errorf("contradictions %+v, want %+v", l.Contradictions, want)
	}
}

// The answer names every contradiction the ledger holds significant, even
// one its own synthesis restates as not significant.
func TestContradictionsNamed_UsesTheLedgersSignificance(t *testing.T) {
	ledger := []Contradiction{{ID: "X1", Statement: "s", Evidence: []string{"E1.1"}, Status: "unresolved", Significant: true},
		{ID: "X2", Statement: "minor", Status: "unresolved"}}
	report := SynthesisReport{Contradictions: []Contradiction{{ID: "X1", Status: "explained", Explanation: "e", Significant: false}}}
	merged := mergeContradictions(ledger, report.Contradictions)
	for _, c := range []struct {
		body string
		ok   bool
	}{
		{"## Contradictions\n\nNone that matter.\n", false},
		{"## Contradictions\n\nX10 is something else.\n", false},
		{"## Contradictions\n\nX1: explained by different conditions.\n", true},
		{"## Contradictions\n\n(X1) explained.\n", true},
	} {
		err := contradictionsNamed([]byte(c.body), merged)
		if (err == nil) != c.ok {
			t.Errorf("%q: err %v, want ok %v", c.body, err, c.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "X1") {
			t.Errorf("%q: the refusal does not name X1: %v", c.body, err)
		}
	}
}

// A synthesis that restates a significant contradiction as not significant,
// with no statement and no evidence, neither wipes it from the ledger nor
// keeps it out of the answer: an answer that does not name it runs again.
func TestResearch_ASignificantContradictionKeepsItsEvidenceAndItsPlaceInTheAnswer(t *testing.T) {
	h, crew := newResearchHarness(t)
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
			r.Contradictions = []Contradiction{{ID: "X1", Statement: "the second source records no reset",
				Evidence: []string{"E1.1", "E2.1"}, Status: "unresolved", Significant: true}}
			crew.write(path, r)
		case RoleSynthesizer:
			syntheses++
			var r SynthesisReport
			if err := readJSONLoose(path, &r); err != nil {
				t.Fatal(err)
			}
			r.Contradictions = []Contradiction{{ID: "X1", Status: "explained", Explanation: "different operating conditions", Significant: false}}
			crew.write(path, r)
			if syntheses > 1 { // the second answer names it
				draft, err := os.ReadFile(draftPath(a))
				if err != nil {
					t.Fatal(err)
				}
				writeT(t, draftPath(a), string(draft)+"\n## Contradictions\n\nX1: explained by different operating conditions.\n")
			}
		}
	}
	w := h.run(h.createResearch(nil).ID, 100)
	if w.State != StateReady {
		t.Fatalf("workflow %s: %s", w.State, w.Reason)
	}
	var first *Attempt
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleSynthesizer {
			first = a
			break
		}
	}
	if first == nil || first.ExecState != ExecFailed || !strings.Contains(first.Reason, "X1") {
		t.Errorf("the answer without X1 was not sent back: %+v", first)
	}
	result, err := os.ReadFile(h.c.ResultPath(w))
	if err != nil {
		t.Fatal(err)
	}
	var ledger Ledger
	if err := readJSONLoose(h.c.LedgerPath(w), &ledger); err != nil {
		t.Fatal(err)
	}
	if len(ledger.Contradictions) != 1 || len(ledger.Contradictions[0].Evidence) != 2 || !ledger.Contradictions[0].Significant ||
		ledger.Contradictions[0].Statement == "" || !strings.Contains(string(result), "X1") {
		t.Errorf("result names X1: %v; ledger contradictions %+v", strings.Contains(string(result), "X1"), ledger.Contradictions)
	}
}

// --- originals -----------------------------------------------------------------

// A roundup that repeats one study in one report and another study in
// another: each observation rests on the original its own report named.
func TestBuildLedger_EachObservationKeepsTheOriginalItsReportNamed(t *testing.T) {
	f := func(locator, primary, statement string) *FindingsReport {
		return &FindingsReport{
			Sources:      []FoundSource{{Ref: "s1", Kind: "web", Locator: locator, Primary: primary, Boundary: "external", Access: "read"}},
			Observations: []Observation{{Ref: "o1", Source: "s1", Locator: "results", Excerpt: statement, Statement: statement}},
		}
	}
	const roundup = "https://example.org/roundup"
	const first = "https://study.example.org/first"
	const second = "https://study.example.org/second"
	jobs := []jobFindings{
		findingsFrom(1, ResearchWeb, f(roundup, first, "The first study found zero failures.")),
		findingsFrom(2, ResearchWeb, f(first, "", "The first study found zero failures.")),
		findingsFrom(3, ResearchWeb, f(roundup, second, "The second study found four failures.")),
		findingsFrom(4, ResearchWeb, f(second, "", "The second study found four failures.")),
	}
	for _, job := range jobs {
		if err := checkFindings(*job.findings, job.job); err != nil {
			t.Fatal(err)
		}
	}
	l := buildLedger(ledgerInput{jobs: jobs})
	id := func(locator string) string {
		for _, s := range l.Sources {
			if s.Locator == locator {
				return s.ID
			}
		}
		t.Fatalf("no source %s in %+v", locator, l.Sources)
		return ""
	}
	original := map[string]string{}
	for _, e := range l.Evidence {
		original[e.ID] = e.Original
	}
	if original["E1.1"] != id(first) || original["E3.1"] != id(second) || original["E2.1"] != id(first) || original["E4.1"] != id(second) {
		t.Errorf("originals %v; first %s, second %s", original, id(first), id(second))
	}
	for _, c := range []struct {
		ids  []string
		want int
	}{
		{[]string{"E1.1", "E2.1"}, 1}, // the roundup's copy of the first study and the study
		{[]string{"E3.1", "E4.1"}, 1},
		{[]string{"E1.1", "E3.1"}, 2}, // one roundup, two studies
		{[]string{"E2.1", "E3.1"}, 2},
	} {
		if got := independentOriginals(l, c.ids); got != c.want {
			t.Errorf("independentOriginals(%v) = %d, want %d", c.ids, got, c.want)
		}
	}
	// An audit of a claim that rests on the roundup's copy of the second
	// study reopens the second study, not the first.
	grounds := claimGrounds(l, Claim{ID: "C1", Supports: []string{"E3.1"}})
	if !grounds[id(second)] || grounds[id(first)] {
		t.Errorf("grounds of E3.1: %v", grounds)
	}
	// Both studies are shared: each by the roundup and its own source.
	shared := map[string][]string{}
	for _, s := range l.Shared {
		shared[s.Original] = s.Sources
	}
	for _, study := range []string{first, second} {
		if got := shared[id(study)]; !slices.Contains(got, id(roundup)) || !slices.Contains(got, id(study)) {
			t.Errorf("shared originals %v lack the roundup and %s", shared, study)
		}
	}
}

// --- the audit -----------------------------------------------------------------

// An audit answers for every claim that cites evidence, whatever its
// class: a contradicted claim rests on what contradicts it. A pass checks
// the claim that cites none (C4) too.
func TestAudit_EveryClaimThatCitesEvidenceIsChecked(t *testing.T) {
	l := Ledger{
		Sources:  []LedgerSource{{ID: "S1", Original: "S1"}, {ID: "S2", Original: "S2"}},
		Evidence: []LedgerEvidence{{ID: "E1.1", Kind: "observation", Source: "S1"}, {ID: "E2.1", Kind: "observation", Source: "S2"}},
	}
	claims := []Claim{{ID: "C1", Class: ClassConfirmed, Supports: []string{"E1.1"}},
		{ID: "C2", Class: ClassContradicted, Contradicts: []string{"E2.1"}},
		{ID: "C3", Class: ClassHypothesis, Supports: []string{"E2.1"}},
		{ID: "C4", Class: ClassUnknown}}
	for _, c := range []struct {
		name     string
		checked  []string
		findings []AuditFinding
		reopened []string
		ok       bool
	}{
		{"only the supported claim", []string{"C1", "C4"}, nil, []string{"E1.1"}, false},
		{"C2 checked, its evidence not reopened", []string{"C1", "C2", "C3", "C4"}, nil, []string{"E1.1"}, false},
		{"every claim", []string{"C1", "C2", "C3", "C4"}, nil, []string{"E1.1", "E2.1"}, true},
		{"every claim with evidence, C4 unchecked", []string{"C1", "C2", "C3"}, nil, []string{"E1.1", "E2.1"}, false},
		{"the source of what contradicts C2", []string{"C1", "C2", "C3", "C4"}, nil, []string{"E1.1", "S2"}, true},
		// A finding answers for a claim, but a pass verifies every claim
		// that cites evidence: C2 was not checked.
		{"C2 with a finding", []string{"C1", "C3", "C4"}, []AuditFinding{{ID: "F1", Claim: "C2", Problem: "citation", Fix: "synthesis"}},
			[]string{"E1.1", "E2.1"}, false},
		{"C2 checked with a finding", []string{"C1", "C2", "C3", "C4"}, []AuditFinding{{ID: "F1", Claim: "C2", Problem: "citation", Fix: "synthesis"}},
			[]string{"E1.1", "E2.1"}, true},
	} {
		r := AuditReport{Status: "done", Verdict: AuditPass, ReportSHA256: "v1", Checked: c.checked, Reopened: c.reopened, Findings: c.findings}
		err := checkAudit(r, "v1", claims, l)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// A contradicted claim the synthesis adds is part of what the audit must
// answer for: a pass that neither checked it nor reopened its evidence
// runs again.
func TestResearch_TheAuditAnswersForAContradictedClaim(t *testing.T) {
	h, crew := newResearchHarness(t)
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		crew.act(f, s)
		a := attemptForSession(t, h.c, s)
		if a.Role != RoleSynthesizer {
			return
		}
		path := filepath.Join(a.ArtifactsDir, ReportFile)
		var r SynthesisReport
		if err := readJSONLoose(path, &r); err != nil {
			t.Fatal(err)
		}
		r.Claims = append(r.Claims, Claim{ID: "C2", Class: ClassContradicted, Contradicts: []string{"E2.1"},
			Basis: "the dated release record contradicts the attribution", Statement: "The firmware released on 2025-01-02 introduced the regression"})
		crew.write(path, r)
		draft, err := os.ReadFile(draftPath(a))
		if err != nil {
			t.Fatal(err)
		}
		writeT(t, draftPath(a), string(draft)+"\nThe firmware released on 2025-01-02 did not introduce the regression (C2).\n")
	}
	crew.audit = func(r *AuditReport, n int) {
		if n > 1 {
			r.Checked = append(r.Checked, "C2")
			r.Reopened = append(r.Reopened, "E2.1")
		}
	}
	w := h.run(h.createResearch(nil).ID, 100)
	if w.State != StateReady {
		t.Fatalf("workflow %s: %s", w.State, w.Reason)
	}
	var first *Attempt
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleAuditor {
			first = a
			break
		}
	}
	if first == nil || first.ExecState != ExecFailed || !strings.Contains(first.Reason, "C2") {
		t.Errorf("the pass that skipped C2 was accepted: %+v", first)
	}
	r := h.researchResult(w)
	if !r.Audit.Passed || !contains(r.Audit.Checked, "C2") || !contains(r.Audit.Reopened, "E2.1") {
		t.Errorf("outcome %s, audit %+v", r.Outcome, r.Audit)
	}
}

// --- the reach of the research ---------------------------------------------------

// Evidence of a machine is accepted only from the machines the user named,
// whatever the job's role.
func TestCheckReach_EvidenceOfAMachineComesFromTheNamedHosts(t *testing.T) {
	spec := &ResearchSpec{Hosts: []string{"dut1", "Allowed.example"}}
	report := func(kind, target string) FindingsReport {
		return FindingsReport{Sources: []FoundSource{{Ref: "s1", Kind: kind, Locator: "x"}},
			Observations: []Observation{{Ref: "o1", Source: "s1", Statement: "seen", Target: target}}}
	}
	for _, c := range []struct {
		name string
		r    FindingsReport
		spec *ResearchSpec
		ok   bool
	}{
		{"a named host", report("host", "dut1"), spec, true},
		{"a named host in another case", report("host", "allowed.example"), spec, true},
		{"a host not named", report("host", "unlisted.example"), spec, false},
		{"a host with no target", report("host", ""), spec, false},
		{"a web page naming a machine not named", report("web", "unlisted.example"), spec, false},
		{"a web page", report("web", ""), spec, true},
		{"any host when none is named", report("host", "dut1"), &ResearchSpec{}, false},
	} {
		err := checkReach(c.r, c.spec)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// A web job that reports a machine the user did not name is not accepted:
// its evidence stays out of the ledger.
func TestResearch_EvidenceFromAHostNotNamedIsRefused(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.findings = func(j *ResearchJob, a *Attempt, _ int) *FindingsReport {
		r := defaultFindings(j, a)
		if j.Role != ResearchWeb {
			return r
		}
		r.Sources[0].Kind, r.Sources[0].Locator, r.Sources[0].Boundary = "host", "unlisted.example", "internal"
		r.Observations[0].Target = "unlisted.example"
		r.Observations[0].Version = "firmware 1.0"
		r.Observations[0].Observed = "2026-12-01T10:00:00Z"
		r.Observations[0].Command = "read firmware version"
		return r
	}
	w := h.run(h.createResearch(&ResearchOptions{Hosts: []string{"allowed.example"}}).ID, 100)
	var l Ledger
	if err := readJSONLoose(h.c.LedgerPath(w), &l); err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Evidence {
		if e.Target == "unlisted.example" {
			t.Errorf("workflow %s kept evidence of a host not named: %s (job %s)", w.State, e.ID, e.Job)
		}
	}
	refused := false
	for _, a := range h.attempts(w.ID) {
		refused = refused || (a.Role == RoleResearcher && strings.Contains(a.Reason, "unlisted.example"))
	}
	if !refused {
		t.Error("no step says why the web job's report was refused")
	}
}

// The auditor is told the rule its report is held to: a pass checks every
// claim of the answer, one that cites no evidence for its wording, and
// verifies each that cites evidence by reopening what every piece of it
// rests on; a fail checks each of those or has a finding on it.
func TestAudit_ThePromptStatesWhichClaimsMustBeChecked(t *testing.T) {
	h, crew := newResearchHarness(t)
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	if w = h.run(w.ID, 80); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	audits := 0
	for _, a := range h.attempts(w.ID) {
		if a.Role != RoleAuditor {
			continue
		}
		audits++
		p := strings.Join(strings.Fields(crew.prompts[a.ID]), " ")
		for _, want := range []string{
			"Check every claim of the answer: one that cites evidence, for it or against it",
			"one that cites none for its wording, which must be no stronger than its class",
			"with a pass verdict every claim of the answer must be in it; with a fail verdict every claim that cites evidence must be in it or have a finding",
			"A claim counts as verified only when it is in \"checked\" and, for every piece of evidence it rests on, you reopened that observation",
			"Reopening only a claim's counterevidence, or evidence it does not rest on, verifies nothing",
			"reopening an interpretation alone verifies nothing: open the observation under it or its source",
			"A pass checks every claim and verifies every claim that cites evidence",
		} {
			if !strings.Contains(p, want) {
				t.Errorf("%s is not told %q", a.ID, want)
			}
		}
	}
	if audits == 0 {
		t.Fatal("no audit ran")
	}
}
