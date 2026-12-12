package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// isolateLaunchConfig gives a test its own config.toml, profile _test and
// no CODEX_HOME of the process.
func isolateLaunchConfig(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AGENTDECK_PROFILE", "_test")
	t.Setenv("CODEX_HOME", "")
	t.Cleanup(session.ClearUserConfigCache)
}

// A [codex].command that sets CODEX_HOME after creation would move the
// Codex role to another home: the step stops and says so, and runs once
// the command is put back.
func TestResearch_ACodexCommandThatMovesTheHomeStopsTheStep(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[1:] // the code job, a Codex role
	isolateLaunchConfig(t)
	first, second := t.TempDir(), t.TempDir()
	setLauncherHome := func(home string) {
		t.Helper()
		writeClaudeConfig(t, fmt.Sprintf("[codex]\ncommand = %q\n", "CODEX_HOME="+home+" codex"))
	}
	resolve := func(account string) string {
		return (&session.Instance{Tool: "codex", Command: "codex", Account: account}).ResolvedCodexHome()
	}
	setLauncherHome(first)
	w := h.createResearch(nil)
	setLauncherHome(second)
	if got := resolve(""); got != second {
		t.Fatalf("fixture: want changed launch home %q, got %q", second, got)
	}
	w = h.run(w.ID, 30)
	for _, launch := range h.f.launches {
		if launch.Tool == "codex" {
			t.Fatalf("%s dispatched under changed home %q, want a blocked step", launch.Title, resolve(launch.Account))
		}
	}
	var blocked *Attempt
	for _, a := range h.attempts(w.ID) {
		if a.ExecState == ExecBlocked {
			blocked = a
		}
	}
	if w.State != StateBlocked || blocked == nil || blocked.Assignment.Tool != "codex" || !strings.Contains(blocked.Reason, second) {
		t.Fatalf("state %s, blocked %+v", w.State, blocked)
	}
	setLauncherHome(first)
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if w = h.run(w.ID, 100); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	codex := 0
	for _, launch := range h.f.launches {
		if launch.Tool == "codex" {
			codex++
			if got := resolve(launch.Account); got != first {
				t.Errorf("%s launched under %q, want %q", launch.Title, got, first)
			}
		}
	}
	if codex == 0 {
		t.Fatal("no Codex step ran")
	}
}

// codexKeyProvider is a config.toml whose provider takes its key from an
// environment variable of its own.
const codexKeyProvider = "model_provider = \"gateway\"\n[model_providers.gateway]\nbase_url = \"https://gateway.example.invalid/v1\"\nenv_key = \"GATEWAY_KEY\"\n"

// Every setting that decides a role's account, config dir, provider or
// billing stops the role's next step when it changes after creation, with
// a reason that names it and no secret in it; put back, the step runs.
// Another value of a credential is such a change: another key may be
// another account or payer. A variable that picks nothing changes nothing.
func TestResearch_EveryLaunchSettingThatMovesARoleStopsIt(t *testing.T) {
	for _, c := range []struct {
		name, tool    string
		before, after string // config.toml; %[1]s is a temp dir
		files         map[string][2]string
		want          string // in the reason; "" when nothing may stop
	}{
		{name: "codex env file adds an API key", tool: "codex", before: "[codex]\nenv_file = \"%[1]s/codex.env\"\n", after: "[codex]\nenv_file = \"%[1]s/codex.env\"\n",
			files: map[string][2]string{"codex.env": {"FOO=1\n", "OPENAI_API_KEY=sk-test-codex\n"}}, want: "OPENAI_API_KEY in"},
		{name: "init script moves the codex home", tool: "codex", before: "[shell]\ninit_script = \"%[1]s/init.sh\"\n", after: "[shell]\ninit_script = \"%[1]s/init.sh\"\n",
			files: map[string][2]string{"init.sh": {"", "export CODEX_HOME=/elsewhere\n"}}, want: "CODEX_HOME in"},
		{name: "codex config dir", tool: "codex", before: "", after: "[codex]\nconfig_dir = \"%[1]s/home\"\n", want: "/home"},
		{name: "claude env file sets the config dir", tool: "claude", before: "[claude]\nenv_file = \"%[1]s/claude.env\"\n", after: "[claude]\nenv_file = \"%[1]s/claude.env\"\n",
			files: map[string][2]string{"claude.env": {"FOO=1\n", "export CLAUDE_CONFIG_DIR=/elsewhere\n"}}, want: "CLAUDE_CONFIG_DIR in"},
		{name: "group env switches the provider", tool: "claude", before: "", after: "[groups.\"fixture\".claude.env]\nCLAUDE_CODE_USE_BEDROCK = \"1\"\n",
			want: "CLAUDE_CODE_USE_BEDROCK in"},
		{name: "shell env file moves the base URL", tool: "claude", before: "[shell]\nenv_files = [\"%[1]s/shell.env\"]\n", after: "[shell]\nenv_files = [\"%[1]s/shell.env\"]\n",
			files: map[string][2]string{"shell.env": {"ANTHROPIC_BASE_URL=https://a.example\n", "ANTHROPIC_BASE_URL=https://b.example\n"}}, want: "ANTHROPIC_BASE_URL"},
		{name: "group command", tool: "claude", before: "", after: "[groups.\"fixture\".claude]\ncommand = \"ANTHROPIC_API_KEY=sk-test-cmd claude --debug\"\n", want: "claude --debug"},
		{name: "another API key", tool: "claude", before: "[claude]\nenv_file = \"%[1]s/claude.env\"\n", after: "[claude]\nenv_file = \"%[1]s/claude.env\"\n",
			files: map[string][2]string{"claude.env": {"ANTHROPIC_API_KEY=sk-test-old\n", "ANTHROPIC_API_KEY=sk-test-new\n"}}, want: "ANTHROPIC_API_KEY in"},
		{name: "another API key in the command", tool: "codex", before: "[codex]\ncommand = \"OPENAI_API_KEY=sk-test-old codex\"\n", after: "[codex]\ncommand = \"OPENAI_API_KEY=sk-test-new codex\"\n",
			want: "OPENAI_API_KEY in"},
		{name: "another API key in the codex login", tool: "codex", before: "[codex]\nconfig_dir = \"%[1]s/home\"\n", after: "[codex]\nconfig_dir = \"%[1]s/home\"\n",
			files: map[string][2]string{"home/auth.json": {`{"auth_mode": "apikey", "OPENAI_API_KEY": "sk-test-old"}`, `{"auth_mode": "apikey", "OPENAI_API_KEY": "sk-test-new"}`}}, want: "OPENAI_API_KEY in"},
		{name: "another key the codex provider reads", tool: "codex", before: "[codex]\nconfig_dir = \"%[1]s/home\"\nenv_file = \"%[1]s/codex.env\"\n", after: "[codex]\nconfig_dir = \"%[1]s/home\"\nenv_file = \"%[1]s/codex.env\"\n",
			files: map[string][2]string{"home/config.toml": {codexKeyProvider, codexKeyProvider}, "codex.env": {"GATEWAY_KEY=sk-test-old\n", "GATEWAY_KEY=sk-test-new\n"}}, want: "GATEWAY_KEY in"},
		{name: "another API key in the claude login", tool: "claude", before: "[claude]\nconfig_dir = \"%[1]s/claude\"\n", after: "[claude]\nconfig_dir = \"%[1]s/claude\"\n",
			files: map[string][2]string{"claude/.claude.json": {`{"primaryApiKey": "sk-test-old"}`, `{"primaryApiKey": "sk-test-new"}`}}, want: "primaryApiKey in"},
		{name: "an unrelated variable", tool: "claude", before: "[claude]\nenv_file = \"%[1]s/claude.env\"\n", after: "[claude]\nenv_file = \"%[1]s/claude.env\"\n",
			files: map[string][2]string{"claude.env": {"ANTHROPIC_API_KEY=sk-test-old\nFOO=1\n", "ANTHROPIC_API_KEY=sk-test-old\nFOO=2\n"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[:1] // the web job, a Claude role
			if c.tool == "codex" {
				crew.jobs = []JobRequest{{Role: ResearchCode, Question: "How does the code handle a channel switch?", Sources: []string{"repository"}, Subquestions: []string{"Q2"}}}
			}
			isolateLaunchConfig(t)
			tmp := t.TempDir()
			configure := func(config string, i int) {
				for name, bodies := range c.files {
					writeT(t, filepath.Join(tmp, name), bodies[i])
				}
				writeClaudeConfig(t, strings.ReplaceAll(config, "%[1]s", tmp))
			}
			configure(c.before, 0)
			w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Group: "fixture", Kind: KindResearch, Goal: researchQuestion, Accounts: map[string]string{}})
			if err != nil {
				t.Fatal(err)
			}
			configure(c.after, 1)
			w = h.run(w.ID, 40)
			if c.want == "" {
				if w.State != StateReady {
					t.Fatalf("a variable that picks nothing stopped the workflow: %s: %s", w.State, w.Reason)
				}
				return
			}
			var blocked *Attempt
			for _, a := range h.attempts(w.ID) {
				if a.ExecState == ExecBlocked {
					blocked = a
				}
			}
			if w.State != StateBlocked || blocked == nil || blocked.Assignment.Tool != c.tool || !strings.Contains(blocked.Reason, c.want) {
				t.Fatalf("state %s, blocked %+v", w.State, blocked)
			}
			if strings.Contains(blocked.Reason, "sk-test") {
				t.Errorf("a secret in the reason: %s", blocked.Reason)
			}
			for _, l := range h.f.launches {
				if l.Tool == c.tool && c.tool == "codex" {
					t.Errorf("%s launched after the change", l.Title)
				}
			}
			if c.tool == "claude" && len(h.f.launches) != 0 {
				t.Errorf("%d launches after the change", len(h.f.launches))
			}
			configure(c.before, 0)
			if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
				t.Fatal(err)
			}
			if w = h.run(w.ID, 100); w.State != StateReady {
				t.Fatalf("put back: %s: %s", w.State, w.Reason)
			}
		})
	}
}

// The lead's next step runs in its own session: an account, a tool, a
// command, a wrapper or extra arguments set on that session since the
// workflow launched it (its next restart would run them) stop the step,
// with a reason that names the change and no secret; put back, it runs.
func TestResearch_ALeadSessionChangedSinceItsLaunchStopsItsNextStep(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*SessionInfo)
		want   string
	}{
		{"account", func(i *SessionInfo) { i.Account = "other" }, `account "other"`},
		{"tool", func(i *SessionInfo) { i.Tool = "codex" }, "now runs codex"},
		{"command", func(i *SessionInfo) { i.Command = "cdw" }, `"cdw"`},
		{"wrapper", func(i *SessionInfo) { i.Wrapper = "env ANTHROPIC_API_KEY=sk-test-wrap {command}" }, "wrapper"},
		{"extra args", func(i *SessionInfo) { i.ExtraArgs = []string{"--settings", "/x.json"} }, "extra arguments"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[:1]
			var lead *fakeSession
			var launched SessionInfo
			h.f.agent = func(f *fakeSessions, s *fakeSession) {
				crew.act(f, s)
				if a := attemptForSession(t, h.c, s); a.Role == RoleLead && a.Phase == PhasePlan {
					lead, launched = s, s.info
					c.change(&s.info)
				}
			}
			w := h.createResearch(nil)
			w = h.run(w.ID, 60)
			atts := h.attempts(w.ID)
			last := atts[len(atts)-1]
			if lead == nil || w.State != StateBlocked || last.Role != RoleLead || last.Phase != PhaseDirect || !strings.Contains(last.Reason, c.want) {
				t.Fatalf("state %s, last step %s %s %s: %q", w.State, last.ID, last.Role, last.Phase, last.Reason)
			}
			if strings.Contains(last.Reason, "sk-test") {
				t.Errorf("a secret in the reason: %s", last.Reason)
			}
			lead.info.Tool, lead.info.Account, lead.info.Command, lead.info.Wrapper, lead.info.ExtraArgs =
				launched.Tool, launched.Account, launched.Command, launched.Wrapper, launched.ExtraArgs
			if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
				t.Fatal(err)
			}
			if w = h.run(w.ID, 100); w.State != StateReady {
				t.Fatalf("put back: %s: %s", w.State, w.Reason)
			}
		})
	}
}

// What a workflow records at creation names no secret: a credential in an
// env file or in the command is recorded as set, never by its value.
func TestResearch_TheRecordedLaunchHoldsNoSecret(t *testing.T) {
	h, _ := newResearchHarness(t)
	isolateLaunchConfig(t)
	tmp := t.TempDir()
	writeT(t, filepath.Join(tmp, "claude.env"), "ANTHROPIC_API_KEY=sk-test-file\n")
	writeClaudeConfig(t, "[claude]\ncommand = \"ANTHROPIC_API_KEY=sk-test-cmd claude\"\nenv_file = \""+tmp+"/claude.env\"\n")
	w := h.createResearch(nil)
	_, task, _, err := h.c.load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(task); strings.Contains(string(b), "sk-test") {
		t.Errorf("a secret in the stored task: %s", b)
	}
	spec, err := task.Spec()
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Launch) == 0 {
		t.Fatal("no launch recorded")
	}
	for k, id := range spec.Launch {
		for name, v := range id {
			if strings.Contains(name+v, "sk-test") {
				t.Errorf("%s: a secret recorded: %s = %s", k, name, v)
			}
		}
	}
}

// Info reads what a session's next start runs from `session show --json`.
func TestAgentDeckSessions_InfoReadsWhatTheNextStartRuns(t *testing.T) {
	p := filepath.Join(t.TempDir(), "show")
	writeT(t, p, "#!/bin/sh\necho '{\"id\":\"x\",\"status\":\"waiting\",\"group\":\"g\",\"tool\":\"claude\",\"account\":\"work\","+
		"\"command\":\"claude\",\"wrapper\":\"nice {command}\",\"extra_args\":[\"--debug\"]}'\n")
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := (&AgentDeckSessions{Exe: p, Profile: "p"}).Info(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	if info.Tool != "claude" || info.Account != "work" || info.Command != "claude" || info.Wrapper != "nice {command}" ||
		len(info.ExtraArgs) != 1 || info.ExtraArgs[0] != "--debug" {
		t.Fatalf("%+v", info)
	}
}

// The CODEX_HOME, CLAUDE_CONFIG_DIR and AGENTDECK_ACCOUNT of the process
// that creates the workflow, or of the one that drives it, play no part:
// the launches never see them, so what was recorded and what is checked
// before each step leave them out, and nothing blocks.
func TestResearch_AmbientAccountVariablesAreNotRecorded(t *testing.T) {
	h, _ := newResearchHarness(t)
	isolateLaunchConfig(t)
	personal := t.TempDir()
	writeClaudeConfig(t, "[profiles.personal.claude]\nconfig_dir = \""+personal+"\"\n")
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("AGENTDECK_ACCOUNT", "personal")
	w := h.createResearch(nil)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_ACCOUNT", "")
	if w = h.run(w.ID, 100); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	codex := 0
	for _, l := range h.f.launches {
		if l.Tool == "codex" {
			codex++
		}
	}
	if codex == 0 {
		t.Fatal("fixture: no Codex step ran")
	}
}
