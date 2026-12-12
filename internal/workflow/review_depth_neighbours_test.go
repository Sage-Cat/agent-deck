package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReviewDepthResearchPresets(t *testing.T) {
	for _, tc := range []struct {
		input, want string
		budget      ResearchBudget
	}{
		{"", "deep", ResearchBudget{MaxWaves: 2, MaxParallel: 4, MaxJobs: 8, MaxRevisions: 2, MaxSteps: 28}},
		{" QUIck ", "quick", ResearchBudget{MaxWaves: 1, MaxParallel: 2, MaxJobs: 2, MaxRevisions: 2, MaxSteps: 14}},
		{" DeEp ", "deep", ResearchBudget{MaxWaves: 2, MaxParallel: 4, MaxJobs: 8, MaxRevisions: 2, MaxSteps: 28}},
		{" EXHAUSTIVE ", "exhaustive", ResearchBudget{MaxWaves: 4, MaxParallel: 6, MaxJobs: 16, MaxRevisions: 2, MaxSteps: 48}},
		{"regular", "", ResearchBudget{}}, {"other", "", ResearchBudget{}},
	} {
		h, _ := newResearchHarness(t)
		w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: "What changed?", Research: &ResearchOptions{Depth: tc.input}})
		if tc.want == "" {
			want := fmt.Sprintf("research depth %q is not quick, deep or exhaustive", tc.input)
			if err == nil || err.Error() != want {
				t.Errorf("%q error: %v", tc.input, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		p, err := h.c.ResearchProgress(w.ID)
		if err != nil || p.Budget != tc.budget || p.Depth != tc.want {
			t.Errorf("%q -> %+v: %v", tc.input, p, err)
		}
	}
}

// Isolate the fields the shared creation/agent helpers control. Only
// temporary paths, random row ids and the test repository's SHA vary.
func TestReviewDepthOtherKinds(t *testing.T) {
	for _, kind := range []string{"code", "refactoring", "research", "scientific-writing", "feature", "bugfix", "refactor", "docs"} {
		t.Run(kind, func(t *testing.T) {
			h := newHarness(t)
			o := CreateOptions{Kind: kind, Repo: h.repo, Goal: "Inspect", DoneWhen: "Record the result"}
			switch kind {
			case KindCode, KindRefactoring:
				o.Profile = Profile{Name: "test", Checks: []Check{goodCheck}}
			case KindResearch:
			case KindWriting:
				o.TargetRef = "paper.md"
				o.Accounts = map[string]string{"opus": "fixture", "sonnet": "fixture"}
			default:
				o.Profile = Profile{Name: "test", Checks: []Check{goodCheck}}
				o.Roles = Roles{Code: Assignment{Tool: "codex"}, Review: Assignment{Tool: "claude"}}
			}
			w, err := h.c.Create(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			v, err := h.c.Load(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			history, err := h.c.Store.View().Events(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			var created json.RawMessage
			for _, e := range history {
				if e.Kind == "created" {
					created = json.RawMessage(e.Detail)
				}
			}
			if len(created) == 0 {
				t.Fatal("no created event")
			}
			type step struct {
				Role       Role
				Key, Title string
				Assignment Assignment
			}
			var atts []step
			for _, a := range v.Attempts {
				atts = append(atts, step{a.Role, a.DispatchKey, a.SessionTitle, a.Assignment})
			}
			out := map[string]any{"kind": v.Task.Kind, "roles": w.Roles, "steps": atts, "created": created, "spec": json.RawMessage(v.Task.SpecJSON)}
			b, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			head := gitT(t, h.repo, "rev-parse", "HEAD")
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			actual := strings.NewReplacer(w.ID, "[id]", h.repo, "[repo]", head, "[head]", home, "[home]").Replace(string(b))
			path := filepath.Join("testdata", "review-depth", kind+".json")
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var old, now any
			if err = json.Unmarshal(want, &old); err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal([]byte(actual), &now); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(old, now) {
				t.Errorf("%s creation changed:\n%s\nwant:\n%s", kind, actual, want)
			}
		})
	}
}
