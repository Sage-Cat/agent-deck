package workflow

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The review's case and its class: a role assigned an account could never
// run on it when the configured command or an env layer of the launch sets
// the tool's login dir (CODEX_HOME, CLAUDE_CONFIG_DIR) to another dir than
// the account's, so creation refuses it, naming the role, the setting and
// both dirs, and stores nothing. On the account's own dir it runs, on that
// account's home.
func TestResearch_ALoginDirOtherThanTheAccountsIsRefused(t *testing.T) {
	for _, c := range []struct {
		name, tool, label string
		config            string // %[1]s is a temp dir
		files             map[string]string
		want              string // in the refusal; "" when it runs
	}{
		{name: "codex command", tool: "codex", label: "code", config: "[codex]\ncommand = \"CODEX_HOME=%[1]s/personal codex\"\n", want: "CODEX_HOME"},
		{name: "codex env file", tool: "codex", label: "code", config: "[codex]\nenv_file = \"%[1]s/codex.env\"\n",
			files: map[string]string{"codex.env": "CODEX_HOME=%[1]s/personal\n"}, want: "CODEX_HOME in"},
		{name: "shell env file", tool: "codex", label: "code", config: "[shell]\nenv_files = [\"%[1]s/shell.env\"]\n",
			files: map[string]string{"shell.env": "export CODEX_HOME=%[1]s/personal\n"}, want: "CODEX_HOME in"},
		{name: "claude env file", tool: "claude", label: "web", config: "[claude]\nenv_file = \"%[1]s/claude.env\"\n",
			files: map[string]string{"claude.env": "CLAUDE_CONFIG_DIR=%[1]s/personal\n"}, want: "CLAUDE_CONFIG_DIR in"},
		{name: "codex command on the account's home", tool: "codex", label: "code", config: "[codex]\ncommand = \"CODEX_HOME=%[1]s/work codex\"\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[:1] // the web job, a Claude role
			if c.tool == "codex" {
				crew.jobs = []JobRequest{{Role: ResearchCode, Question: "How does the code handle a channel switch?", Sources: []string{"repository"}, Subquestions: []string{"Q2"}}}
			}
			isolateLaunchConfig(t)
			tmp := t.TempDir()
			fill := func(s string) string { return strings.ReplaceAll(s, "%[1]s", tmp) }
			for name, body := range c.files {
				writeT(t, filepath.Join(tmp, name), fill(body))
			}
			writeClaudeConfig(t, fill(c.config+workAccount(c.label)))
			w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion})
			if c.want != "" {
				if err == nil {
					t.Fatalf("created %s with a role whose login dir is not its account's", w.ID)
				}
				for _, part := range []string{c.label, c.want, filepath.Join(tmp, "personal"), filepath.Join(tmp, "work")} {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("the refusal %q does not name %q", err, part)
					}
				}
				if wfs, err := h.c.Store.View().Workflows(); err != nil || len(wfs) != 0 {
					t.Errorf("a refused workflow was stored: %d, %v", len(wfs), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if w = h.run(w.ID, 40); w.State != StateReady {
				t.Fatalf("state %s: %s", w.State, w.Reason)
			}
			assertRanOnWork(t, h, c.tool, c.label, filepath.Join(tmp, "work"))
		})
	}
}

// A login dir set to another dir than the account's after creation stops
// the role's next step, naming the setting; put back, the step runs on the
// account's home.
func TestResearch_ALoginDirMovedAfterCreationStopsTheStep(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = []JobRequest{{Role: ResearchCode, Question: "How does the code handle a channel switch?", Sources: []string{"repository"}, Subquestions: []string{"Q2"}}}
	isolateLaunchConfig(t)
	tmp := t.TempDir()
	env := filepath.Join(tmp, "codex.env")
	writeT(t, env, "FOO=1\n")
	writeClaudeConfig(t, strings.ReplaceAll("[codex]\nenv_file = \"%[1]s/codex.env\"\n"+workAccount("code"), "%[1]s", tmp))
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion})
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, env, "CODEX_HOME="+filepath.Join(tmp, "personal")+"\n")
	w = h.run(w.ID, 40)
	var blocked *Attempt
	for _, a := range h.attempts(w.ID) {
		if a.ExecState == ExecBlocked {
			blocked = a
		}
	}
	if w.State != StateBlocked || blocked == nil || blocked.Assignment.Tool != "codex" || !strings.Contains(blocked.Reason, "CODEX_HOME in") {
		t.Fatalf("state %s, blocked %+v", w.State, blocked)
	}
	for _, l := range h.f.launches {
		if l.Tool == "codex" {
			t.Fatalf("%s launched after its login dir moved", l.Title)
		}
	}
	writeT(t, env, "FOO=1\n")
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if w = h.run(w.ID, 100); w.State != StateReady {
		t.Fatalf("put back: %s: %s", w.State, w.Reason)
	}
	assertRanOnWork(t, h, "codex", "code", filepath.Join(tmp, "work"))
}

// A workflow recorded before creation refused the conflict (no launch
// identity) still stops at the step, and the reason says it can only be
// created again.
func TestResearch_AnOlderWorkflowWithALoginDirConflictStops(t *testing.T) {
	isolateLaunchConfig(t)
	tmp := t.TempDir()
	writeClaudeConfig(t, strings.ReplaceAll("[codex]\ncommand = \"CODEX_HOME=%[1]s/personal codex\"\n"+workAccount("code"), "%[1]s", tmp))
	why, fix := roleMoved(TaskSpec{}, "codex", "work", "research")
	if !strings.Contains(why, "CODEX_HOME") || !strings.Contains(why, filepath.Join(tmp, "work")) || !strings.Contains(fix, "create the workflow again") {
		t.Fatalf("why %q, fix %q", why, fix)
	}
	if why, _ := roleMoved(TaskSpec{}, "codex", "", "research"); why != "" {
		t.Errorf("a role without an account: %s", why)
	}
}

// workAccount is config.toml giving account work a Claude and a Codex dir
// under %[1]s/work, assigned to the research role label.
func workAccount(label string) string {
	return "[profiles.work.codex]\nconfig_dir = \"%[1]s/work\"\n[profiles.work.claude]\nconfig_dir = \"%[1]s/work\"\n" +
		"[workflow.accounts.research]\n" + label + " = \"work\"\n"
}

func assertRanOnWork(t *testing.T, h *harness, tool, label, home string) {
	t.Helper()
	ran := false
	for _, l := range h.f.launches {
		if l.Tool != tool || !strings.HasSuffix(l.Title, "-research-"+label) {
			continue
		}
		ran = true
		if l.Account != "work" {
			t.Errorf("%s launched on account %q", l.Title, l.Account)
		}
		if got := (&session.Instance{Tool: "codex", Command: "codex", Account: l.Account}).ResolvedCodexHome(); tool == "codex" && got != home {
			t.Errorf("%s launched on home %s, want %s", l.Title, got, home)
		}
	}
	if !ran {
		t.Fatal("the role never ran")
	}
}
