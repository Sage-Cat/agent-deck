package workflow

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The lead's words that may not reach the first wave.
var leadOnly = []string{"SECRET-HYPOTHESIS", "TRIGGER-TEXT", "WHY-TEXT", "RESOLVES-TEXT", "CHANGED-TEXT"}

func withLeadOnlyFields(jobs []JobRequest) []JobRequest {
	out := make([]JobRequest, len(jobs))
	for i, j := range jobs {
		j.Trigger, j.Why, j.Resolves, j.Changed = "TRIGGER-TEXT the driver resets the backhaul", "WHY-TEXT", "RESOLVES-TEXT", "CHANGED-TEXT"
		out[i] = j
	}
	return out
}

// Everything that reaches a first-wave researcher's session is neutral:
// its prompt, its job file and, for Claude, the directories it may read
// carry none of the lead's plan, hypotheses, triggers or reasons, and no
// earlier evidence. A user source whose directory holds the workflow's
// files (a document in it, a link to it) is left out, and the prompt
// says so. A Codex researcher reads the machine as its sandbox allows:
// for it the prompt is the limit.
func TestResearch_EverythingAFirstWaveResearcherGetsIsNeutral(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = withLeadOnlyFields(crew.jobs)
	if err := os.MkdirAll(h.c.Root, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(h.c.Root, "source.txt")
	writeT(t, doc, "user-provided source")
	link := filepath.Join(t.TempDir(), "workflows-link")
	if err := os.Symlink(h.c.Root, link); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	w := h.createResearch(&ResearchOptions{Paths: []string{doc, link, other}})
	h.run(w.ID, 12)
	atts := h.attempts(w.ID)
	plan := atts[0]
	forbidden := []string{h.c.acceptedPath(w, plan), filepath.Join(plan.ArtifactsDir, ReportFile), h.c.LedgerPath(w), h.c.jobsPath(w)}
	if body, err := os.ReadFile(forbidden[0]); err != nil || !strings.Contains(string(body), "SECRET-HYPOTHESIS") || !strings.Contains(string(body), "TRIGGER-TEXT") {
		t.Fatalf("fixture: the accepted plan has no hypothesis or trigger: %v", err)
	}
	allowed := map[string]bool{"id": true, "wave": true, "role": true, "question": true, "scope": true, "sources": true, "subquestions": true, "targets": true, "active": true}
	seen := map[string]bool{}
	for _, a := range atts {
		if a.Role != RoleResearcher || a.SessionID == "" {
			continue
		}
		seen[researchLabel(a)] = true
		body, err := os.ReadFile(filepath.Join(a.ArtifactsDir, "job.json"))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		for k := range fields {
			if !allowed[k] {
				t.Errorf("%s: job.json has %q: %s", a.ID, k, body)
			}
		}
		prompt := crew.prompts[a.ID]
		if prompt == "" {
			t.Fatalf("%s: no prompt", a.ID)
		}
		for _, word := range leadOnly {
			if strings.Contains(string(body), word) || strings.Contains(prompt, word) {
				t.Errorf("%s: %s reached the first wave", a.ID, word)
			}
		}
		for _, p := range forbidden {
			if strings.Contains(prompt, p) {
				t.Errorf("%s: the prompt names %s", a.ID, p)
			}
		}
		if _, err := os.Stat(filepath.Join(a.ArtifactsDir, "inputs.json")); err == nil {
			t.Errorf("%s: earlier evidence for the first wave", a.ID)
		}
		if rel, err := filepath.Rel(a.Workspace, forbidden[0]); err == nil && filepath.IsLocal(rel) {
			t.Errorf("%s works in %s, which holds the plan", a.ID, a.Workspace)
		}
		if researchLabel(a) == ResearchWeb && (!strings.Contains(prompt, doc) || !strings.Contains(prompt, link)) {
			t.Errorf("%s: the prompt does not say which sources it does not get: %s", a.ID, prompt)
		}
	}
	if !seen[ResearchWeb] || !seen[ResearchCode] {
		t.Fatalf("fixture: researchers launched: %v", seen)
	}
	claude := 0
	for _, l := range h.f.launches {
		if !strings.Contains(l.Title, "-research-web") {
			continue
		}
		claude++
		if !containsPath(l.ReadDirs, other) {
			t.Errorf("the user's directory %s is not readable: %v", other, l.ReadDirs)
		}
		for _, dir := range l.ReadDirs {
			for _, p := range forbidden {
				if rel, err := filepath.Rel(dir, p); err == nil && filepath.IsLocal(rel) {
					t.Errorf("read dir %s holds %s", dir, p)
				}
			}
			_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				b, _ := os.ReadFile(path)
				for _, word := range leadOnly {
					if strings.Contains(string(b), word) {
						t.Errorf("read dir %s: %s holds %s", dir, path, word)
					}
				}
				return nil
			})
		}
	}
	if claude == 0 {
		t.Fatal("fixture: no Claude researcher launched")
	}
}

func containsPath(dirs []string, p string) bool {
	for _, d := range dirs {
		if filepath.Clean(d) == filepath.Clean(p) {
			return true
		}
	}
	return false
}

// A trigger the lead put on a first-wave job does not reach its job file.
func TestResearch_FirstWaveGetsNoLeadHypothesisMetadata(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.jobs[0].Trigger = "preferred explanation: the driver resets the backhaul"
	w := h.createResearch(nil)
	h.run(w.ID, 12)
	launched := 0
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleResearcher && a.SessionID != "" {
			launched++
			body, err := os.ReadFile(filepath.Join(a.ArtifactsDir, "job.json"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), crew.jobs[0].Trigger) {
				t.Fatalf("first wave received the lead's hypothesis in job.json: %s", body)
			}
		}
	}
	if launched == 0 {
		t.Fatal("fixture: no researcher launched")
	}
}

// A document the user named whose directory holds the workflow's files
// is not granted to a first-wave researcher through that directory.
func TestResearch_FirstWaveLocalFileNoBroaderWorkflowDirectory(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	if err := os.MkdirAll(h.c.Root, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(h.c.Root, "source.txt")
	writeT(t, doc, "user-provided source")
	w := h.createResearch(&ResearchOptions{Paths: []string{doc}})
	h.run(w.ID, 10)
	plan := h.c.acceptedPath(w, h.attempts(w.ID)[0])
	for _, launched := range h.f.launches {
		if !strings.Contains(launched.Title, "-research-web") {
			continue
		}
		for _, dir := range launched.ReadDirs {
			if rel, err := filepath.Rel(dir, plan); err == nil && filepath.IsLocal(rel) {
				t.Fatalf("granting user-named source %s grants the first-wave researcher read directory %s containing the plan %s", doc, dir, plan)
			}
		}
		return
	}
	t.Fatal("fixture: first-wave researcher did not launch")
}

// A first-wave job whose question or scope names one of the plan's
// hypotheses, by its id or its statement, goes back to the lead.
func TestResearch_AFirstWaveJobThatNamesAHypothesisGoesBack(t *testing.T) {
	spec := &ResearchSpec{Question: "Why?"}
	base := ResearchPlanReport{Question: "Why?", Need: "why", Language: "en", Subquestions: []Subquestion{{ID: "Q1", Text: "why", Mandatory: true}},
		Hypotheses: []PlanHypothesis{{ID: "H1", Statement: "the driver resets the backhaul", Disconfirming: "it survives"}}, Completion: []string{"Q1"}}
	for question, named := range map[string]bool{
		"Is H1 right about the link?":                           true,
		"Check whether the driver resets the backhaul":          true,
		"Does the Driver  resets the BACKHAUL on a switch?":     true,
		"What do the vendors say about link loss on a switch?":  false,
		"What does 802.11h say about the channel switch, 2019?": false,
	} {
		r := base
		r.Jobs = []JobRequest{{Role: ResearchWeb, Question: question, Sources: []string{"web"}, Subquestions: []string{"Q1"}}}
		why := checkPlan(r, spec)
		if named != strings.Contains(why, "hypothesis H1") {
			t.Errorf("%q: %q", question, why)
		}
	}
	r := base
	r.Jobs = []JobRequest{{Role: ResearchWeb, Question: "What do the vendors say?", Scope: "confirm H1", Sources: []string{"web"}, Subquestions: []string{"Q1"}}}
	if why := checkPlan(r, spec); !strings.Contains(why, "hypothesis H1") {
		t.Errorf("a hypothesis in the scope: %q", why)
	}
}

// --- deduplication keeps distinct sources apart ---------------------------------

func TestResearch_DistinctCaseSensitiveSourceJobs(t *testing.T) {
	h, crew := newResearchHarness(t)
	first := crew.jobs[0]
	first.Sources = []string{filepath.Join(h.repo, "Spec.md")}
	second := first
	second.Sources = []string{filepath.Join(h.repo, "spec.md")}
	writeT(t, first.Sources[0], "version one")
	writeT(t, second.Sources[0], "version two")
	crew.jobs = []JobRequest{first, second}
	w := h.createResearch(nil)
	h.run(w.ID, 12)
	jobs, err := h.c.Store.View().ResearchJobs(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs with distinct case-sensitive source paths: got %d jobs, want 2", len(jobs))
	}
}

func TestJobDedupeKey_CaseCountsWhereItNamesAnotherThing(t *testing.T) {
	key := func(src string) string {
		return jobDedupeKey(JobRequest{Role: ResearchWeb, Question: "Q", Sources: []string{src}})
	}
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"/repo/Spec.md", "/repo/spec.md", false},
		{"docs/Spec.md", "docs/spec.md", false},
		{"Spec.md", "spec.md", false},
		{"~/notes/A.txt", "~/notes/a.txt", false},
		{"docs/spec.md", "docs//spec.md", true},
		{"/repo/spec.md", "/repo/./spec.md", true},
		{"https://Example.ORG/Docs/A", "https://example.org/Docs/A", true},
		{"https://example.org/Docs/A", "https://example.org/docs/a", false},
		{"Web", "web", true},
		{"repository  history", "Repository history", true},
	} {
		if got := key(c.a) == key(c.b); got != c.same {
			t.Errorf("%q and %q: same %v, want %v", c.a, c.b, got, c.same)
		}
	}
}

// --- a finish delivered while a lease keeps the driver ----------------------------

// A ready workflow cancelled while its driver waits for a device lease
// delivers the cancellation too.
func TestResearch_CancelChangesDeliveredFinishEvent(t *testing.T) {
	h, crew := newResearchHarness(t)
	activeFixtureJob(crew)
	crew.inTurn["researcher/runtime"] = true
	out := filepath.Join(t.TempDir(), "deliveries")
	h.c.ReportCommand = []string{"/bin/sh", "-c", `cat >> "$1"; printf '\n' >> "$1"`, "report", out}
	w := h.createResearch(fixtureOptions())
	h.run(w.ID, 3)
	ageReport(t, h.attempts(w.ID)[1])
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- h.c.RunWorkflow(ctx, w.ID, 10*time.Millisecond, false) }()
	defer func() {
		cancel()
		if done != nil {
			<-done
		}
	}()
	for {
		if _, err := os.Stat(h.c.reportDeliveredPath(w.ID)); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("fixture: no ready report delivered")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := h.c.Cancel(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		done = nil
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("driver did not finish after cancel")
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var states []WorkflowState
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		var r Report
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("delivered report: %v: %s", err, line)
		}
		states = append(states, r.State)
	}
	if len(states) != 2 || states[0] != StateReady || states[1] != StateCancelled {
		t.Fatalf("delivered %v, want one ready and then one cancelled", states)
	}
}
