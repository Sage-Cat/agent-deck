package workflow

import (
	"fmt"
	"testing"
)

// findingsFrom is one finished job with its report, for buildLedger.
func findingsFrom(seq int, role string, f *FindingsReport) jobFindings {
	job := &ResearchJob{ID: fmt.Sprintf("wf-j%02d", seq), Seq: seq, Role: role}
	a := &Attempt{ID: fmt.Sprintf("wf-%02d", seq), ExecState: ExecFinished}
	return jobFindings{job: job, latest: a, from: a, findings: f}
}

// --- an audit reopens what each claim rests on ------------------------------------

func TestAudit_APassReopensTheEvidenceOfEachClaim(t *testing.T) {
	l := Ledger{
		Sources: []LedgerSource{{ID: "S1", Original: "S1"}, {ID: "S2", Original: "S2"}, {ID: "S3", Original: "S1"}},
		Evidence: []LedgerEvidence{
			{ID: "E1.1", Kind: "observation", Source: "S1"},
			{ID: "E1.2", Kind: "interpretation", Based: []string{"E1.1"}},
			{ID: "E2.1", Kind: "observation", Source: "S2"},
			{ID: "E3.1", Kind: "observation", Source: "S3"},
		},
	}
	audit := func(reopened ...string) AuditReport {
		return AuditReport{Status: "done", Verdict: AuditPass, ReportSHA256: "v1", Checked: []string{"C1"}, Reopened: reopened}
	}
	for _, c := range []struct {
		name     string
		supports []string
		reopened []string
		ok       bool
	}{
		{"its own evidence", []string{"E1.1"}, []string{"E1.1"}, true},
		{"the source of its evidence", []string{"E1.1"}, []string{"S1"}, true},
		{"evidence of another source", []string{"E1.1"}, []string{"E2.1"}, false},
		{"another source", []string{"E1.1"}, []string{"S2"}, false},
		{"the observation under its interpretation", []string{"E1.2"}, []string{"E1.1"}, true},
		{"the source under its interpretation", []string{"E1.2"}, []string{"S1"}, true},
		{"the original its source repeats", []string{"E3.1"}, []string{"S1"}, true},
	} {
		claims := []Claim{{ID: "C1", Class: ClassConfirmed, Supports: c.supports}}
		err := checkAudit(audit(c.reopened...), "v1", claims, l)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
	// Every supported claim needs its own: reopening the evidence of one
	// does not pass the other.
	claims := []Claim{{ID: "C1", Class: ClassConfirmed, Supports: []string{"E1.1"}}, {ID: "C2", Class: ClassLikely, Supports: []string{"E2.1"}}}
	two := audit("E1.1")
	two.Checked = []string{"C1", "C2"}
	if err := checkAudit(two, "v1", claims, l); err == nil {
		t.Error("C2 passed with only the evidence of C1 reopened")
	}
	two.Reopened = []string{"E1.1", "S2"}
	if err := checkAudit(two, "v1", claims, l); err != nil {
		t.Errorf("both claims reopened: %v", err)
	}
}

// --- the synthesis cannot drop an open contradiction --------------------------------

func TestLedger_ContradictionsOfTheAnalysisStay(t *testing.T) {
	gaps := &GapsReport{Contradictions: []Contradiction{
		{ID: "X1", Significant: true, Status: "unresolved"},
		{ID: "X2", Significant: true, Status: "unresolved"},
	}, Coverage: []QuestionCoverage{{Subquestion: "Q1", Status: "partial"}, {Subquestion: "Q2", Status: "unanswered"}}}
	synth := &SynthesisReport{Contradictions: []Contradiction{{ID: "X2", Significant: true, Status: "explained"}, {ID: "X3", Status: "unresolved"}},
		Coverage: []QuestionCoverage{{Subquestion: "Q1", Status: "answered", Claims: []string{"C1"}}}}
	l := buildLedger(ledgerInput{gaps: gaps, synthesis: synth})
	got := map[string]string{}
	for _, x := range l.Contradictions {
		got[x.ID] = x.Status
	}
	if len(l.Contradictions) != 3 || got["X1"] != "unresolved" || got["X2"] != "explained" || got["X3"] != "unresolved" {
		t.Errorf("contradictions %+v", l.Contradictions)
	}
	cov := map[string]string{}
	for _, c := range l.Coverage {
		cov[c.Subquestion] = c.Status
	}
	if len(l.Coverage) != 2 || cov["Q1"] != "answered" || cov["Q2"] != "unanswered" {
		t.Errorf("coverage %+v", l.Coverage)
	}
}

// --- one document is one source -----------------------------------------------------

func TestLedger_OneURLIsOneSourceWithOrWithoutItsDOI(t *testing.T) {
	report := func(doi string) *FindingsReport {
		return &FindingsReport{
			Sources:      []FoundSource{{Ref: "s", Kind: "paper", Locator: "https://example.org/paper", DOI: doi, Access: "read"}},
			Observations: []Observation{{Ref: "o", Source: "s", Statement: "one result"}},
		}
	}
	for name, dois := range map[string][2]string{"the DOI first": {"10.1234/paper", ""}, "the DOI second": {"", "10.1234/paper"}} {
		l := buildLedger(ledgerInput{jobs: []jobFindings{findingsFrom(1, ResearchWeb, report(dois[0])), findingsFrom(2, ResearchWeb, report(dois[1]))}})
		if len(l.Sources) != 1 || independentOriginals(l, []string{"E1.1", "E2.1"}) != 1 {
			t.Errorf("%s: %d sources %+v", name, len(l.Sources), l.Sources)
			continue
		}
		if l.Sources[0].DOI != "10.1234/paper" || len(l.Sources[0].FoundBy) != 2 {
			t.Errorf("%s: source %+v", name, l.Sources[0])
		}
		if l.Evidence[0].Source != l.Evidence[1].Source {
			t.Errorf("%s: evidence on %s and %s", name, l.Evidence[0].Source, l.Evidence[1].Source)
		}
	}
	// A source that repeats the paper by its URL rests on the same original.
	repeat := &FindingsReport{
		Sources:      []FoundSource{{Ref: "s", Kind: "web", Locator: "https://news.example.com/item", Primary: "https://example.org/paper", Access: "read"}},
		Observations: []Observation{{Ref: "o", Source: "s", Statement: "a summary"}},
	}
	l := buildLedger(ledgerInput{jobs: []jobFindings{findingsFrom(1, ResearchWeb, report("10.1234/paper")), findingsFrom(2, ResearchWeb, repeat)}})
	if len(l.Sources) != 2 || independentOriginals(l, []string{"E1.1", "E2.1"}) != 1 {
		t.Errorf("a repeat by URL of a paper known by its DOI: sources %+v", l.Sources)
	}
}

// --- an observation keeps the revision it was read at ---------------------------------

func TestLedger_AnObservationKeepsItsSourceRevision(t *testing.T) {
	var jobs []jobFindings
	for i, rev := range []string{"commit1", "commit2"} {
		jobs = append(jobs, findingsFrom(i+1, ResearchCode, &FindingsReport{
			Sources:      []FoundSource{{Ref: "s", Kind: "repo", Locator: "https://example.org/repo", Revision: rev, Boundary: "internal", Access: "read"}},
			Observations: []Observation{{Ref: "o", Source: "s", Locator: "file.go:10", Statement: "at " + rev}, {Ref: "o2", Source: "s", Version: "v9", Statement: "its own"}},
		}))
	}
	l := buildLedger(ledgerInput{jobs: jobs})
	want := map[string]string{"E1.1": "commit1", "E1.2": "v9", "E2.1": "commit2", "E2.2": "v9"}
	for _, e := range l.Evidence {
		if e.Version != want[e.ID] {
			t.Errorf("%s: version %q, want %q", e.ID, e.Version, want[e.ID])
		}
	}
}

// --- jobs with different scopes are different jobs ----------------------------------------

func TestJobDedupeKey_TheScopeCounts(t *testing.T) {
	base := JobRequest{Role: ResearchCode, Question: "What versions support this feature?", Sources: []string{"local repository"}}
	current, history, again := base, base, base
	current.Scope, history.Scope, again.Scope = "inspect the current implementation", "inspect the release tags", "  Inspect the CURRENT implementation "
	if jobDedupeKey(current) == jobDedupeKey(history) {
		t.Error("two scopes give one key")
	}
	if jobDedupeKey(current) != jobDedupeKey(again) {
		t.Error("one scope written twice gives two keys")
	}
}

func TestResearch_JobsWithDifferentScopesBothRun(t *testing.T) {
	h, crew := newResearchHarness(t)
	base := JobRequest{Role: ResearchCode, Question: "What versions support this feature?", Sources: []string{"local repository"}}
	current, history := base, base
	current.Scope, history.Scope = "inspect the current implementation", "inspect the release tags"
	crew.jobs = []JobRequest{current, history}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	h.run(w.ID, 10)
	jobs, err := h.c.Store.View().ResearchJobs(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("%d jobs, want 2", len(jobs))
	}
}
