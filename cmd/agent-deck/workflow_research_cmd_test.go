package main

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func TestWorkflowResearchFlags(t *testing.T) {
	parse := func(args ...string) *researchFlags {
		t.Helper()
		fs := flag.NewFlagSet("create", flag.ContinueOnError)
		r := addResearchFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := parse("--depth", "quick", "--context", "the DUT is an extender", "--repos", "/a, /b", "--repos", "/c",
		"--hosts", "dut1,,dut2 ", "--urls", "https://example.org/x", "--tickets", "ABC-1", "--paths", "notes.md",
		"--period", "2024..2026", "--restrict", "no forums", "--format", "a table", "--language", "uk",
		"--allow-changes", "restart the radio", "--max-waves", "3", "--max-parallel", "5", "--max-jobs", "9",
		"--max-revisions", "1", "--max-steps", "40")
	o, err := r.options(workflow.KindResearch)
	if err != nil {
		t.Fatal(err)
	}
	want := workflow.ResearchOptions{Depth: "quick", Context: "the DUT is an extender", Period: "2024..2026", Restrict: "no forums",
		Format: "a table", Language: "uk", AllowChanges: "restart the radio",
		Repos: []string{"/a", "/b", "/c"}, Paths: []string{"notes.md"}, URLs: []string{"https://example.org/x"}, Tickets: []string{"ABC-1"},
		Hosts: []string{"dut1", "dut2"}, MaxWaves: 3, MaxParallel: 5, MaxJobs: 9, MaxRevisions: 1, MaxSteps: 40}
	got, _ := json.Marshal(o)
	exp, _ := json.Marshal(want)
	if string(got) != string(exp) {
		t.Errorf("options\n got %s\nwant %s", got, exp)
	}
	if o, err := parse().options(workflow.KindResearch); err != nil || o == nil || o.Depth != "" {
		t.Errorf("no research flags: %+v, %v", o, err)
	}
	// --max-revisions 0 allows none (the options' zero keeps the depth's).
	if o, err := parse("--max-revisions", "0").options(workflow.KindResearch); err != nil || o.MaxRevisions != -1 {
		t.Errorf("--max-revisions 0: %+v, %v", o, err)
	}
	if o, _ := parse().options(workflow.KindResearch); o.MaxRevisions != 0 {
		t.Errorf("no --max-revisions: %d", o.MaxRevisions)
	}
	for _, kind := range []string{workflow.KindReview, workflow.KindCode, workflow.KindWriting, "feature"} {
		_, err := parse("--depth", "quick", "--hosts", "dut1").options(kind)
		if err == nil || !strings.Contains(err.Error(), "--depth, --hosts are for --kind research") {
			t.Errorf("%s with research flags: %v", kind, err)
		}
		if o, err := parse().options(kind); err != nil || o != nil {
			t.Errorf("%s without research flags: %+v, %v", kind, o, err)
		}
	}
}

// The real binary creates a research workflow in a directory that is not
// a repository, from --goal or --goal-file, and status shows it.
func TestWorkflowCreateResearchCLI(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(t.TempDir(), "notes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	question := "Чому падає backhaul після зміни каналу?\nІ з якої версії?\n"
	qfile := filepath.Join(t.TempDir(), "question.md")
	if err := os.WriteFile(qfile, []byte(question), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := runAgentDeck(t, home, "workflow", "create", "--kind", "research", "--goal-file", qfile,
		"--repo", dir, "--depth", "quick", "--no-driver", "--json")
	if code != 0 {
		t.Fatalf("create: exit %d\n%s\n%s", code, out, errOut)
	}
	var created struct {
		ID, Kind, Directory, Question, Depth, Result string
		Budget                                       workflow.ResearchBudget
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	quick, _ := workflow.DepthBudget(workflow.DepthQuick)
	if created.Kind != workflow.KindResearch || created.Question != question || created.Directory != dir ||
		created.Depth != workflow.DepthQuick || created.Budget != quick || !strings.HasSuffix(created.Result, "result.md") {
		t.Fatalf("created %+v", created)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Error("create made the directory a repository")
	}
	out, errOut, code = runAgentDeck(t, home, "workflow", "status", created.ID, "--json")
	if code != 0 {
		t.Fatalf("status: exit %d\n%s", code, errOut)
	}
	var status struct {
		Kind     string                     `json:"kind"`
		Research *workflow.ResearchProgress `json:"research"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil || status.Kind != workflow.KindResearch || status.Research == nil ||
		status.Research.Phase != workflow.PhasePlan || len(status.Research.Agents) != 8 {
		t.Fatalf("status %+v, %v\n%s", status, err, out)
	}
	out, _, code = runAgentDeck(t, home, "workflow", "status", created.ID)
	for _, want := range []string{"(research, outside git)", "kind     research", "depth quick", "evidence"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("status text lacks %q:\n%s", want, out)
		}
	}
	out, errOut, code = runAgentDeck(t, home, "workflow", "create", "--kind", "research", "--goal", "Що змінилося?",
		"--repo", dir, "--no-driver", "--json")
	if code != 0 || !strings.Contains(out, `"depth": "deep"`) {
		t.Errorf("create with --goal: exit %d\n%s\n%s", code, out, errOut)
	}
	for name, args := range map[string][]string{
		"no question":       {"--kind", "research", "--repo", dir},
		"a check":           {"--kind", "research", "--goal", "q", "--repo", dir, "--check", "t=true"},
		"a target":          {"--kind", "research", "--goal", "q", "--repo", dir, "--target", "main"},
		"depth on a review": {"--kind", "review", "--goal", "q", "--repo", dir, "--depth", "quick"},
		"unknown depth":     {"--kind", "research", "--goal", "q", "--repo", dir, "--depth", "huge"},
	} {
		out, errOut, code := runAgentDeck(t, home, append([]string{"workflow", "create", "--no-driver"}, args...)...)
		if code == 0 {
			t.Errorf("%s: created\n%s", name, out)
		} else if errOut == "" && out == "" {
			t.Errorf("%s: refused without saying why", name)
		}
	}
	out, _, code = runAgentDeck(t, home, "workflow", "kinds", "--json")
	var kinds []struct {
		ID     string                `json:"id"`
		Family workflow.Family       `json:"family"`
		Needs  workflow.Requirements `json:"needs"`
	}
	if err := json.Unmarshal([]byte(out), &kinds); err != nil || code != 0 {
		t.Fatalf("kinds: %v\n%s", err, out)
	}
	found := false
	for _, k := range kinds {
		if k.ID == workflow.KindResearch {
			found = k.Family == workflow.FamilyResearch && k.Needs == (workflow.Requirements{})
		}
	}
	if !found || !strings.Contains(out, `"git": true`) {
		t.Errorf("kinds:\n%s", out)
	}
}

// A research workflow has fixed agents: an agent flag is refused before
// anything is created.
func TestWorkflowCreateResearch_RefusesAgentFlags(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	for _, flagArgs := range [][]string{
		{"--think", "codex::gpt-6.2-astra:xhigh"},
		{"--code", "claude::claude-opus-5-5"},
		{"--review", "claude::claude-opus-5-5"},
		{"--preset", "default"},
	} {
		args := append([]string{"workflow", "create", "--kind", "research", "--repo", dir, "--goal", "What changed?", "--no-driver", "--json"}, flagArgs...)
		out, errOut, code := runAgentDeck(t, home, args...)
		if code == 0 {
			t.Fatalf("%s: created a research workflow:\n%s", flagArgs[0], out)
		}
		if !strings.Contains(errOut+out, "fixed agents") || !strings.Contains(errOut+out, flagArgs[0]) {
			t.Errorf("%s: refused for another reason: %s%s", flagArgs[0], out, errOut)
		}
	}
	out, _, code := runAgentDeck(t, home, "workflow", "list", "--json")
	if code != 0 || strings.Contains(out, "What changed?") {
		t.Errorf("a refused research workflow was created: %s", out)
	}
}
