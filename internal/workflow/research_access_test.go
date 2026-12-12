package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/readcmd"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// readCommandsT configures read commands and puts their program, and a
// codex, on the machine.
func readCommandsT(t *testing.T, commands ...string) {
	t.Helper()
	bin := t.TempDir()
	for _, name := range []string{"forge", "codex"} {
		writeT(t, filepath.Join(bin, name), "#!/bin/sh\nexit 0\n")
		if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	configureResearchT(t, commands...)
}

func configureResearchT(t *testing.T, commands ...string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	cfg := &session.UserConfig{}
	cfg.Workflow.Research.ReadCommands = commands
	if err := session.SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
}

func covered(hide []string, path string) bool {
	return slices.ContainsFunc(hide, func(h string) bool {
		rel, err := filepath.Rel(h, path)
		return err == nil && filepath.IsLocal(rel)
	})
}

// A Codex step runs under its own permission profile: a researcher cannot
// read the plan or another step's report, nobody has a network, and the
// steps that need remote sources get the read commands.
func TestResearch_CodexStepsAreConfined(t *testing.T) {
	readCommandsT(t, "forge mr view")
	h, crew := newResearchHarness(t)
	crew.jobs = append(crew.jobs, JobRequest{Role: ResearchInternal, Question: "What did the tracker decide?", Sources: []string{"tracker"}, Subquestions: []string{"Q1"}})
	writeT(t, filepath.Join(filepath.Dir(h.c.Root), stateFile), "db")
	w := h.createResearch(nil)
	// A change of the configuration does not reach a running research.
	configureResearchT(t)
	if w = h.run(w.ID, 120); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	atts := map[string]*Attempt{}
	for _, a := range h.attempts(w.ID) {
		atts[a.ArtifactsDir] = a
	}
	plan := h.attempts(w.ID)[0]
	researchers, readers := 0, 0
	for _, l := range h.f.launches {
		a := atts[l.Path]
		if l.Tool != "codex" {
			if l.Profile != nil || l.ProfileFile != "" {
				t.Errorf("%s (%s) has a Codex profile", l.Title, l.Tool)
			}
			continue
		}
		if a == nil || l.Profile == nil {
			t.Fatalf("%s has no profile", l.Title)
		}
		if saved, err := session.ReadCodexProfile(l.ProfileFile); err != nil || !slices.Equal(saved.Hide, l.Profile.Hide) || !slices.Equal(saved.Server, l.Profile.Server) {
			t.Errorf("%s: the profile file holds %+v (%v)", l.Title, saved, err)
		}
		if rel, err := filepath.Rel(l.Path, l.ProfileFile); err == nil && filepath.IsLocal(rel) {
			t.Errorf("%s can write its own profile %s", l.Title, l.ProfileFile)
		}
		if l.Profile.Network {
			t.Errorf("%s has a network", l.Title)
		}
		if !covered(l.Profile.Hide, filepath.Join(filepath.Dir(h.c.Root), stateFile)) {
			t.Errorf("%s reads the workflow database: %v", l.Title, l.Profile.Hide)
		}
		prompt := crew.prompts[a.ID]
		isResearcher := a.Role == RoleResearcher
		for _, private := range []string{h.c.acceptedPath(w, plan), filepath.Join(plan.ArtifactsDir, ReportFile), h.c.LedgerPath(w), h.c.jobsPath(w)} {
			if covered(l.Profile.Hide, private) != isResearcher {
				t.Errorf("%s: %s hidden %v, want %v", l.Title, private, !isResearcher, isResearcher)
			}
			if isResearcher && strings.Contains(prompt, private) {
				t.Errorf("%s is told of %s", l.Title, private)
			}
		}
		if isResearcher {
			researchers++
			if !strings.Contains(prompt, filepath.Join(l.Path, "question.md")) {
				t.Errorf("%s has no question in its own directory", l.Title)
			}
			if b, err := os.ReadFile(filepath.Join(l.Path, "question.md")); err != nil || !strings.Contains(string(b), "backhaul") {
				t.Errorf("%s: question %s (%v)", l.Title, b, err)
			}
		}
		if a.Role == RoleAnalyst {
			if len(l.Profile.Server) != 0 || strings.Contains(prompt, readcmd.ToolName) {
				t.Errorf("the analyst reads remote sources: %v", l.Profile.Server)
			}
			continue
		}
		readers++
		if !strings.Contains(prompt, "empty temporary directory") {
			t.Errorf("%s is not told where its calls start", l.Title)
		}
		if len(l.Profile.Server) != 5 || !slices.Equal(l.Profile.Server[1:4], []string{"workflow", "read-commands", "--spec"}) {
			t.Fatalf("%s: server %q", l.Title, l.Profile.Server)
		}
		b, err := os.ReadFile(l.Profile.Server[4])
		if err != nil {
			t.Fatal(err)
		}
		var spec readcmd.Spec
		if err := json.Unmarshal(b, &spec); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(spec.Names(), []string{"forge mr view"}) || spec.Dir != l.Path || !slices.Equal(spec.Hide, l.Profile.Hide) || filepath.Base(spec.Codex) != "codex" {
			t.Errorf("%s: read commands %+v", l.Title, spec)
		}
		if !strings.Contains(prompt, "`forge mr view`") || !strings.Contains(prompt, "Only read with it") {
			t.Errorf("%s is not told of its read commands:\n%s", l.Title, prompt)
		}
	}
	if researchers < 2 || readers < 3 {
		t.Fatalf("%d Codex researchers, %d steps with read commands", researchers, readers)
	}
	if !strings.Contains(crew.prompts[plan.ID], "`forge mr view`") {
		t.Error("the lead does not know the read commands")
	}
	p, err := h.c.ResearchProgress(w.ID)
	if err != nil || !slices.Equal(p.ReadCommands, []string{"forge mr view"}) || !strings.Contains(strings.Join(p.Summary(), "\n"), "read commands: forge mr view") {
		t.Errorf("progress %v %v (%v)", p.ReadCommands, p.Summary(), err)
	}
}

// Without read commands a step has no way to a remote source, and its
// prompt, the lead's and the status say so.
func TestResearch_NoReadCommandsNoRemoteSources(t *testing.T) {
	configureResearchT(t)
	h, crew := newResearchHarness(t)
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	h.run(w.ID, 30)
	seen := false
	for _, l := range h.f.launches {
		if l.Tool != "codex" || !strings.Contains(l.Title, "-research-") {
			continue
		}
		seen = true
		if len(l.Profile.Server) != 0 || l.Profile.Network {
			t.Errorf("%s: profile %+v", l.Title, l.Profile)
		}
		if b, _ := os.ReadFile(l.MessageFile); !strings.Contains(string(b), `has the access "not_configured"`) {
			t.Errorf("%s is not told:\n%s", l.Title, b)
		}
	}
	if !seen {
		t.Fatal("no Codex researcher was launched")
	}
	if p := crew.prompts[h.attempts(w.ID)[0].ID]; !strings.Contains(p, "configured no read commands") {
		t.Error("the lead is not told")
	}
	p, err := h.c.ResearchProgress(w.ID)
	if err != nil || p.ReadCommands == nil || !strings.Contains(strings.Join(p.Summary(), "\n"), "read commands: none") {
		t.Errorf("status %q (%v)", p.Summary(), err)
	}
}

// Only an active job, which holds the lease of its targets, has a network.
func TestResearch_OnlyAnActiveJobHasTheNetwork(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = []JobRequest{
		{Role: ResearchRuntime, Question: "What does a channel switch do now?", Sources: []string{"dut1"}, Subquestions: []string{"Q1"}, Targets: []string{"dut1"}, Active: true},
		{Role: ResearchRuntime, Question: "Which firmware runs?", Sources: []string{"dut1"}, Subquestions: []string{"Q2"}, Targets: []string{"dut1"}},
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Hosts: []string{"dut1"}, AllowChanges: "switch the channel on dut1"})
	h.run(w.ID, 30)
	seen := map[bool]bool{}
	for _, l := range h.f.launches {
		if !strings.Contains(l.Title, "-research-") {
			continue
		}
		b, _ := os.ReadFile(l.MessageFile)
		active := strings.Contains(string(b), "authorized to change state")
		seen[active] = true
		if l.Profile.Network != active || strings.Contains(string(b), "gives them no network") == active {
			t.Errorf("%s: active %v, network %v", l.Title, active, l.Profile.Network)
		}
	}
	if !seen[true] || !seen[false] {
		t.Fatalf("launched %v", seen)
	}
}

// A read command that cannot run is refused when the research is created.
func TestResearch_ReadCommandsAreCheckedAtCreation(t *testing.T) {
	configureResearchT(t, "nothere-xyz view")
	h, _ := newResearchHarness(t)
	_, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion, Accounts: map[string]string{}})
	if err == nil || !strings.Contains(err.Error(), "nothere-xyz") || !strings.Contains(err.Error(), "[workflow.research]") {
		t.Errorf("error %v", err)
	}
}

// A conversation the user named as a source stays readable, those of the
// workflow's own steps do not; a source that lies in what stays hidden is
// named to the step.
func TestResearch_HiddenConversationsAndTheUsersSources(t *testing.T) {
	configureResearchT(t)
	h, _ := newResearchHarness(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	projects := filepath.Join(home, ".claude", "projects")
	named := filepath.Join(projects, "-work", "one.jsonl")
	writeT(t, named, "{}")
	codexLogin := filepath.Join(home, ".codex", "auth.json")
	writeT(t, codexLogin, "{}")
	// An old version of a plan the lead wrote, and another account's login.
	plan := filepath.Join(home, ".claude", "file-history", "s", "report@v1")
	writeT(t, plan, "{}")
	backup := filepath.Join(filepath.Dir(h.c.Root), stateFile+".bak-1")
	writeT(t, backup, "db")
	skill := filepath.Join(home, ".claude", "skills", "s.md")
	writeT(t, skill, "skill")
	writeT(t, filepath.Join(home, ".codex", "sessions", "2026", "x.jsonl"), "{}")
	titles, codexSkill := filepath.Join(home, ".codex", "sqlite", "codex.db"), filepath.Join(home, ".codex", "skills", "s.md")
	for _, f := range []string{titles, codexSkill, filepath.Join(home, ".codex", ".codex-global-state.json")} {
		writeT(t, f, "{}")
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Paths: []string{named}})
	lead := filepath.Join(projects, session.ConvertToClaudeDirName(filepath.Join(h.c.Root, w.ID, "attempts")), "lead.jsonl")
	writeT(t, lead, "{}")
	tasks, err := h.c.Store.View().Tasks(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := tasks[0].Spec()
	if err != nil {
		t.Fatal(err)
	}
	run := &researchRun{spec: spec.Research}
	a := &Attempt{ID: "x", Role: RoleResearcher, Workspace: filepath.Join(h.c.Root, w.ID, "attempts", "02")}
	a.Assignment.Tool = "codex"
	hide, left := h.c.researchHidden(w, spec, run, a, "")
	for path, want := range map[string]bool{named: false, lead: true, codexLogin: true, plan: true, backup: true, skill: false,
		titles: true, codexSkill: false, filepath.Join(home, ".codex", ".codex-global-state.json"): true, filepath.Join(home, ".codex", "archived_sessions", "later.jsonl"): true,
		filepath.Join(home, ".codex", "sessions", "2026", "x.jsonl"): true, filepath.Join(h.c.Root, w.ID, "research", "jobs.json"): true} {
		if covered(hide, path) != want {
			t.Errorf("%s hidden %v, want %v (%v)", path, !want, want, hide)
		}
	}
	if len(left) != 0 {
		t.Errorf("left out %v", left)
	}
	// A source in the config dir that is no conversation opens none.
	run.spec.Paths = []string{skill}
	if hide, left = h.c.researchHidden(w, spec, run, a, ""); covered(hide, skill) || !covered(hide, named) || !covered(hide, plan) || len(left) != 0 {
		t.Errorf("with a skill as source: hidden %v, left out %v", hide, left)
	}
	run.spec.Paths = []string{filepath.Join(home, ".codex", "sessions", "2026", "x.jsonl")}
	if hide, left = h.c.researchHidden(w, spec, run, a, ""); !covered(hide, run.spec.Paths[0]) || len(left) != 1 || !covered(hide, skill) {
		t.Errorf("with a Codex conversation as source: hidden %v, left out %v", hide, left)
	}
	run.spec.Paths = []string{codexLogin}
	if hide, left = h.c.researchHidden(w, spec, run, a, ""); !slices.Equal(left, []string{codexLogin}) || !covered(hide, named) {
		t.Errorf("left out %v, hidden %v", left, hide)
	}
}

func TestLaunchArgs_TheProfileGoesToCodexOnly(t *testing.T) {
	spec := LaunchSpec{Path: "/w", Title: "s", Tool: "codex", Group: "g", ReadOnly: true, ProfileFile: "/a/p.json"}
	if args := strings.Join(LaunchArgs(spec), " "); !strings.Contains(args, "--sandbox-spec /a/p.json --read-only") {
		t.Errorf("args %s", args)
	}
	spec.Tool = "claude"
	if args := strings.Join(LaunchArgs(spec), " "); strings.Contains(args, "--sandbox-spec") {
		t.Errorf("args %s", args)
	}
}
