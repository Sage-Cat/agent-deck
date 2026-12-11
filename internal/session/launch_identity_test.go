package session

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// lastAssignment is the value the last assignment of key in a shell line
// gives it: the one the started process sees.
func lastAssignment(line, key string) string {
	m := regexp.MustCompile(`(?:^|[\s;&])`+key+`=('[^']*'|"[^"]*"|[^\s;&]+)`).FindAllStringSubmatch(line, -1)
	if len(m) == 0 {
		return ""
	}
	return strings.Trim(m[len(m)-1][1], `'"`)
}

// The config dir NewSessionLaunchIdentity records for a Codex session is
// the Codex home its start, its resume and its fork run in, whichever
// setting picks it: the configured command, the account's, the profile's
// or the global config_dir.
func TestLaunchIdentity_CodexHomeIsTheOneEveryPathRunsIn(t *testing.T) {
	const sid = "c1111111-2222-4333-8444-555555555552"
	for _, c := range []struct{ name, account, config string }{
		{"command", "", "[codex]\ncommand = \"CODEX_HOME=%s codex\"\n"},
		{"command over an account", "named", "[codex]\ncommand = \"CODEX_HOME=%s codex\"\n[profiles.named.codex]\nconfig_dir = \"/elsewhere/named\"\n"},
		{"named account", "named", "[profiles.named.codex]\nconfig_dir = %q\n"},
		{"profile", "", "[profiles._test.codex]\nconfig_dir = %q\n"},
		{"global", "", "[codex]\nconfig_dir = %q\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "codex-home")
			withIsolatedHomeAndConfig(t, fmt.Sprintf(c.config, dir))
			t.Setenv("CODEX_HOME", "")
			t.Setenv("AGENTDECK_PROFILE", "_test")
			id := NewSessionLaunchIdentity("codex", c.account, "")
			if id[LaunchConfigDir] != dir {
				t.Fatalf("recorded home %q, want %q", id[LaunchConfigDir], dir)
			}
			inst := &Instance{ID: "cx", Title: "codex", Tool: "codex", Command: "codex", Account: c.account, ProjectPath: t.TempDir()}
			paths := map[string]string{"start": inst.buildCodexCommand("codex")}
			writeCodexRollout(t, dir, sid)
			inst.CodexSessionID, inst.CodexDetectedAt = sid, time.Now()
			paths["resume"] = inst.buildCodexCommand("codex")
			forked, _, err := inst.CreateForkedCodexInstanceWithOptions("fork", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			paths["fork"] = forked.ForkStartCommand
			for name, line := range paths {
				if got := lastAssignment(line, "CODEX_HOME"); got != dir {
					t.Errorf("%s runs in CODEX_HOME %q, the workflow recorded %q: %s", name, got, dir, line)
				}
			}
		})
	}
}

// The config dir NewSessionLaunchIdentity records for a Claude session is
// the one its start, its resume and its fork export, whichever setting
// picks it: the account's, the group's, the profile's or the global one.
func TestLaunchIdentity_ClaudeConfigDirIsTheOneEveryPathRunsIn(t *testing.T) {
	const ownID = "abcdef01-2345-4678-8abc-def012345679"
	for _, c := range []struct{ name, account, config string }{
		{"named account", "named", "[profiles.named.claude]\nconfig_dir = %q\n"},
		{"group", "", "[groups.\"research\".claude]\nconfig_dir = %q\n"},
		{"profile", "", "[profiles._test.claude]\nconfig_dir = %q\n"},
		{"global", "", "[claude]\nconfig_dir = %q\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "claude-dir")
			withIsolatedHomeAndConfig(t, fmt.Sprintf(c.config, dir))
			t.Setenv("AGENTDECK_PROFILE", "_test")
			t.Setenv("CLAUDE_SECURESTORAGE_CONFIG_DIR", "")
			id := NewSessionLaunchIdentity("claude", c.account, "research")
			if id[LaunchConfigDir] != dir {
				t.Fatalf("recorded config dir %q, want %q", id[LaunchConfigDir], dir)
			}
			project := t.TempDir()
			newInst := func(title string) *Instance {
				return &Instance{ID: title, Title: title, Tool: "claude", Command: "claude", Account: c.account, GroupPath: "research", ProjectPath: project}
			}
			inst := newInst("c1")
			paths := map[string]string{"start": inst.buildClaudeCommand("claude")}
			stageConversationIn(t, dir, project, ownID)
			inst.ClaudeSessionID = ownID
			inst.markClaudeSessionIDVerified()
			paths["resume"] = inst.buildClaudeResumeCommand()
			parent := newInst("parent")
			parent.ClaudeSessionID, parent.ClaudeDetectedAt = ownID, time.Now()
			parent.markClaudeSessionIDVerified()
			_, fork, err := parent.CreateForkedInstance("child", "")
			if err != nil {
				t.Fatal(err)
			}
			paths["fork"] = fork
			for name, line := range paths {
				if got := lastAssignment(line, "CLAUDE_CONFIG_DIR"); got != dir {
					t.Errorf("%s runs in CLAUDE_CONFIG_DIR %q, the workflow recorded %q: %s", name, got, dir, line)
				}
			}
		})
	}
}

// Every setting that can move a new session to another account, config
// dir, provider or billing changes NewSessionLaunchIdentity; a rotated
// credential does not, and no value of a secret is in it.
func TestLaunchIdentity_EverySettingThatMovesTheAccount(t *testing.T) {
	type change struct {
		name, tool, account string
		before, after       string // config.toml, %[1]s is a temp dir
		files               map[string][2]string
		key                 string // the key that must differ, "" when none may
	}
	for _, c := range []change{
		{name: "claude command", tool: "claude", before: "[claude]\ncommand = \"claude\"\n", after: "[claude]\ncommand = \"cdw\"\n", key: LaunchCommand},
		{name: "group command", tool: "claude", before: "", after: "[groups.\"research\".claude]\ncommand = \"cdp\"\n", key: LaunchCommand},
		{name: "claude command sets the config dir", tool: "claude", before: "", after: "[claude]\ncommand = \"CLAUDE_CONFIG_DIR=%[1]s/x claude\"\n", key: LaunchConfigDir},
		{name: "global config dir", tool: "claude", before: "", after: "[claude]\nconfig_dir = \"%[1]s/g\"\n", key: LaunchConfigDir},
		{name: "group config dir", tool: "claude", before: "", after: "[groups.\"research\".claude]\nconfig_dir = \"%[1]s/r\"\n", key: LaunchConfigDir},
		{name: "profile config dir", tool: "claude", before: "", after: "[profiles._test.claude]\nconfig_dir = \"%[1]s/p\"\n", key: LaunchConfigDir},
		{name: "named account's dir", tool: "claude", account: "named", before: "[profiles.named.claude]\nconfig_dir = \"%[1]s/a\"\n",
			after: "[profiles.named.claude]\nconfig_dir = \"%[1]s/b\"\n", key: LaunchConfigDir},
		{name: "a default account", tool: "claude", before: "[profiles.named.claude]\nconfig_dir = \"%[1]s/n\"\n",
			after: "[claude]\ndefault_account = \"named\"\n[profiles.named.claude]\nconfig_dir = \"%[1]s/n\"\n", key: LaunchAccount},
		{name: "env file sets the config dir", tool: "claude", before: "[claude]\nenv_file = \"%[1]s/claude.env\"\n", after: "[claude]\nenv_file = \"%[1]s/claude.env\"\n",
			files: map[string][2]string{"claude.env": {"FOO=1\n", "export CLAUDE_CONFIG_DIR=/other\n"}}, key: "CLAUDE_CONFIG_DIR in"},
		{name: "env file adds an API key", tool: "claude", before: "[claude]\nenv_file = \"%[1]s/claude.env\"\n", after: "[claude]\nenv_file = \"%[1]s/claude.env\"\n",
			files: map[string][2]string{"claude.env": {"", "ANTHROPIC_API_KEY=sk-secret-1\n"}}, key: "ANTHROPIC_API_KEY in"},
		{name: "group env switches the provider", tool: "claude", before: "", after: "[groups.\"research\".claude.env]\nCLAUDE_CODE_USE_BEDROCK = \"1\"\n",
			key: "CLAUDE_CODE_USE_BEDROCK in"},
		{name: "shell env file moves the base URL", tool: "claude", before: "[shell]\nenv_files = [\"%[1]s/shell.env\"]\n", after: "[shell]\nenv_files = [\"%[1]s/shell.env\"]\n",
			files: map[string][2]string{"shell.env": {"ANTHROPIC_BASE_URL=https://a.example\n", "ANTHROPIC_BASE_URL=https://b.example\n"}}, key: "ANTHROPIC_BASE_URL in"},
		{name: "inline init script", tool: "claude", before: "", after: "[shell]\ninit_script = 'export CLAUDE_CONFIG_DIR=/x'\n", key: "[shell].init_script"},
		{name: "init script file", tool: "codex", before: "[shell]\ninit_script = \"%[1]s/init.sh\"\n", after: "[shell]\ninit_script = \"%[1]s/init.sh\"\n",
			files: map[string][2]string{"init.sh": {"", "export CODEX_HOME=/x\n"}}, key: "CODEX_HOME in"},
		{name: "codex command", tool: "codex", before: "", after: "[codex]\ncommand = \"CODEX_HOME=%[1]s/h codex\"\n", key: LaunchConfigDir},
		{name: "codex config dir", tool: "codex", before: "", after: "[codex]\nconfig_dir = \"%[1]s/h\"\n", key: LaunchConfigDir},
		{name: "codex env file", tool: "codex", before: "[codex]\nenv_file = \"%[1]s/codex.env\"\n", after: "[codex]\nenv_file = \"%[1]s/codex.env\"\n",
			files: map[string][2]string{"codex.env": {"", "OPENAI_API_KEY=sk-secret-2\n"}}, key: "OPENAI_API_KEY in"},
		// A new value of the same credential is the same account.
		{name: "rotated key in an env file", tool: "claude", before: "[claude]\nenv_file = \"%[1]s/claude.env\"\n", after: "[claude]\nenv_file = \"%[1]s/claude.env\"\n",
			files: map[string][2]string{"claude.env": {"ANTHROPIC_API_KEY=sk-secret-3\n", "ANTHROPIC_API_KEY=sk-secret-4\n"}}},
		{name: "rotated key in the command", tool: "claude", before: "[claude]\ncommand = \"ANTHROPIC_API_KEY=sk-secret-5 claude\"\n",
			after: "[claude]\ncommand = \"ANTHROPIC_API_KEY=sk-secret-6 claude\"\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tmp := t.TempDir()
			home := withIsolatedHomeAndConfig(t, "")
			t.Setenv("AGENTDECK_PROFILE", "_test")
			t.Setenv("CODEX_HOME", "")
			identity := func(config string, i int) map[string]string {
				for name, bodies := range c.files {
					if err := os.WriteFile(filepath.Join(tmp, name), []byte(bodies[i]), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				config = strings.ReplaceAll(config, "%[1]s", tmp)
				if err := os.WriteFile(filepath.Join(home, ".agent-deck", "config.toml"), []byte(config), 0o600); err != nil {
					t.Fatal(err)
				}
				ClearUserConfigCache()
				return NewSessionLaunchIdentity(c.tool, c.account, "research")
			}
			before, after := identity(c.before, 0), identity(c.after, 1)
			var changed []string
			for k := range before {
				if before[k] != after[k] {
					changed = append(changed, k)
				}
			}
			for k := range after {
				if _, ok := before[k]; !ok && after[k] != "" {
					changed = append(changed, k)
				}
			}
			found := false
			for _, k := range changed {
				found = found || strings.HasPrefix(k, c.key)
			}
			switch {
			case c.key == "" && len(changed) > 0:
				t.Errorf("a rotated credential changed %v: %v -> %v", changed, before, after)
			case c.key != "" && !found:
				t.Errorf("no change of %q: %v -> %v", c.key, before, after)
			}
			for _, id := range []map[string]string{before, after} {
				for k, v := range id {
					if strings.Contains(k+v, "sk-secret") {
						t.Errorf("a secret in the identity: %s = %s", k, v)
					}
				}
			}
		})
	}
}

// A fork of a read-only session is read only too: the Claude fork keeps
// its restriction whatever options it is given, the Codex fork its sandbox.
func TestFork_OfAReadOnlySessionStaysReadOnly(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		const ownID = "abcdef01-2345-4678-8abc-def01234567a"
		dir := filepath.Join(t.TempDir(), "claude-dir")
		withIsolatedHomeAndConfig(t, fmt.Sprintf("[claude]\nconfig_dir = %q\n", dir))
		project := t.TempDir()
		parent := &Instance{ID: "p", Title: "parent", Tool: "claude", Command: "claude", ProjectPath: project}
		restrictedClaude(t, parent)
		stageConversationIn(t, dir, project, ownID)
		parent.ClaudeSessionID, parent.ClaudeDetectedAt = ownID, time.Now()
		parent.markClaudeSessionIDVerified()
		yes := true
		for name, opts := range map[string]*ClaudeOptions{
			"default options":      nil,
			"options that open it": NewClaudeOptions(&UserConfig{Claude: ClaudeSettings{DangerousMode: &yes}}),
		} {
			forked, cmd, err := parent.CreateForkedInstanceWithOptions("child "+name, "", opts)
			if err != nil {
				t.Fatal(err)
			}
			if !forked.ReadOnly() || !strings.Contains(cmd, " --restricted") || !strings.Contains(cmd, "--permission-mode dontAsk") ||
				strings.Contains(cmd, "skip-permissions") {
				t.Errorf("%s: the fork is not read only (%v): %s", name, forked.ReadOnly(), cmd)
			}
		}
	})
	t.Run("codex", func(t *testing.T) {
		const sid = "c1111111-2222-4333-8444-555555555553"
		home := filepath.Join(t.TempDir(), "codex-home")
		withIsolatedHomeAndConfig(t, fmt.Sprintf("[codex]\nconfig_dir = %q\n", home))
		t.Setenv("CODEX_HOME", "")
		parent := &Instance{ID: "p", Title: "parent", Tool: "codex", Command: "codex", ProjectPath: t.TempDir()}
		no := false
		if err := parent.SetCodexOptions(&CodexOptions{YoloMode: &no, Sandbox: CodexSandboxWorkspaceWrite}); err != nil {
			t.Fatal(err)
		}
		writeCodexRollout(t, home, sid)
		parent.CodexSessionID, parent.CodexDetectedAt = sid, time.Now()
		forked, cmd, err := parent.CreateForkedCodexInstanceWithOptions("child", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !forked.ReadOnly() || !strings.Contains(cmd, "--sandbox workspace-write") || strings.Contains(cmd, "--yolo") {
			t.Errorf("the fork is not read only (%v): %s", forked.ReadOnly(), cmd)
		}
	})
}

// A [tools.claude] or [tools.codex] table, the only config wrapper and
// inline env a session can get, never reaches a built-in tool, and
// [claude].extra_args only prefills the TUI: none of them can move a
// started Claude or Codex session to another config dir, so the launch
// identity does not record them.
func TestLaunchIdentity_ToolTablesDoNotReachBuiltInTools(t *testing.T) {
	withIsolatedHomeAndConfig(t, "[claude]\nextra_args = [\"--settings\", \"/moved/settings.json\"]\n"+
		"[tools.claude]\ncommand = \"claude\"\nwrapper = \"env CLAUDE_CONFIG_DIR=/moved/claude {command}\"\nenv = { CLAUDE_CONFIG_DIR = \"/moved/claude-env\" }\n"+
		"[tools.codex]\ncommand = \"codex\"\nwrapper = \"env CODEX_HOME=/moved/codex {command}\"\nenv = { CODEX_HOME = \"/moved/codex-env\" }\n")
	t.Setenv("AGENTDECK_PROFILE", "_test")
	t.Setenv("CODEX_HOME", "")
	if _, err := LoadUserConfig(); err != nil {
		t.Fatalf("config: %v", err)
	}
	project := t.TempDir()
	claude := &Instance{ID: "c1", Title: "c1", Tool: "claude", Command: "claude", ProjectPath: project}
	codex := &Instance{ID: "x1", Title: "x1", Tool: "codex", Command: "codex", ProjectPath: project}
	for _, c := range []struct {
		inst *Instance
		base string
	}{{claude, claude.buildClaudeCommand("claude")}, {codex, codex.buildCodexCommand("codex")}} {
		line, _, err := c.inst.prepareCommand(c.base)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(line, "/moved") {
			t.Errorf("%s starts with a [tools.%s] or [claude] setting: %s", c.inst.Tool, c.inst.Tool, line)
		}
		for k, v := range NewSessionLaunchIdentity(c.inst.Tool, "", "") {
			if strings.Contains(v, "/moved") {
				t.Errorf("%s: %s recorded as %q", c.inst.Tool, k, v)
			}
		}
	}
}
