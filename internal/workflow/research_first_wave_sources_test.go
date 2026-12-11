package workflow

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A first-wave job's sources say only where to look: a URL, a path, a
// DOI, a host or an identifier, or a source the user named as given. A
// search phrase or a statement is free text that could carry the lead's
// view, in plain words or in a URL's query, so the plan goes back to the
// lead naming the entry; so does a source that spells a hypothesis. A
// targeted job may describe its sources in words.
func TestPlan_FirstWaveSourcesAreLocatorsOnly(t *testing.T) {
	spec := &ResearchSpec{Question: "Why?", Paths: []string{"/home/u/My Docs"}, Directory: "/srv/work dir"}
	base := ResearchPlanReport{Question: "Why?", Need: "why", Language: "en", Subquestions: []Subquestion{{ID: "Q1", Text: "why", Mandatory: true}},
		Hypotheses: []PlanHypothesis{{ID: "H1", Statement: "the driver resets the backhaul", Disconfirming: "it survives"}}, Completion: []string{"Q1"}}
	for _, c := range []struct {
		source string
		ok     bool
	}{
		{"web", true},
		{"https://example.org/spec/802.11h.pdf", true},
		{"https://example.org/search?q=channel", true},
		{"10.1000/xyz123", true},
		{"doi:10.1000/xyz123", true},
		{"/srv/repo", true},
		{"./notes.md", true},
		{"dut1", true},
		{"JIRA-123", true},
		{"github.com/org/repo", true},
		{"/home/u/My Docs", true},
		{"/home/u/My Docs/notes.md", true},
		{"/srv/work dir/logs", true},
		{"web search for the driver resets the backhaul", false},
		{"repository history", false},
		{"https://www.google.com/search?q=the+driver+resets+the+backhaul", false},
		{"https://example.org/why%20the%20link%20drops", false},
		{"/home/u/My Docs/the driver resets it", false},
		{"https://example.org/the-driver-resets-the-backhaul", false},
		{"  ", false},
	} {
		r := base
		r.Jobs = []JobRequest{{Role: ResearchWeb, Question: "What do the vendors say about link loss?", Sources: []string{"web", c.source}, Subquestions: []string{"Q1"}}}
		why := checkPlan(r, spec)
		if c.ok != (why == "") {
			t.Errorf("source %q: %q", c.source, why)
		}
		if !c.ok && strings.TrimSpace(c.source) != "" && !strings.Contains(why, c.source) {
			t.Errorf("source %q: the reason does not name it: %q", c.source, why)
		}
	}
	targeted := JobRequest{Role: ResearchWeb, Question: "q", Sources: []string{"repository history"}, Trigger: "E1.1", Why: "w", Resolves: "r"}
	if err := checkJobRequest(targeted, true, spec, nil); err != nil {
		t.Errorf("a targeted job's sources in words: %v", err)
	}
}

// The review's case: the lead keeps the question and the scope neutral
// but writes its hypothesis into a first-wave job's sources as a search.
// The plan goes back to the lead, saying which entry; no researcher gets
// the hypothesis, and once the lead names only where to look the research
// runs.
func TestResearch_FirstWaveSourcesStayNeutral(t *testing.T) {
	const hypothesis = "the driver resets the backhaul"
	for _, fixed := range []bool{false, true} {
		name := "the lead keeps the search"
		if fixed {
			name = "the lead names the source"
		}
		t.Run(name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[:1]
			crew.plan = func(r *ResearchPlanReport, n int) {
				if n == 1 || !fixed {
					r.Jobs = slices.Clone(r.Jobs)
					r.Jobs[0].Sources = []string{"web search for " + hypothesis}
				}
			}
			w := h.createResearch(nil)
			w = h.run(w.ID, 40)
			atts := h.attempts(w.ID)
			if atts[0].Role != RoleLead || !strings.Contains(atts[0].Reason, "web search for") {
				t.Fatalf("the plan was not sent back naming the source: %+v", atts[0])
			}
			researchers := 0
			for _, a := range atts {
				if a.Role != RoleResearcher {
					continue
				}
				researchers++
				body, err := os.ReadFile(filepath.Join(a.ArtifactsDir, "job.json"))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(body), hypothesis) {
					t.Fatalf("a first-wave researcher got the lead's hypothesis in job.json: %s", body)
				}
			}
			if !fixed {
				if researchers != 0 || w.State == StateReady {
					t.Fatalf("state %s with %d researchers on a plan that kept the search", w.State, researchers)
				}
				return
			}
			if w.State != StateReady || researchers == 0 {
				t.Fatalf("state %s: %s, %d researchers", w.State, w.Reason, researchers)
			}
		})
	}
}
