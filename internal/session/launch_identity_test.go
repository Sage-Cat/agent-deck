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
// dir, provider or billing changes NewSessionLaunchIdentity, another value
// of a credential too (another key may be another account or payer), and
// no value of a secret is in it.
func TestLaunchIdentity_EverySettingThatMovesTheAccount(t *testing.T) {
	providerKey := "model_provider = \"gateway\"\n[model_providers.gateway]\nbase_url = \"https://gateway.example.invalid/v1\"\nenv_key = \"GATEWAY_KEY\"\n" +
		"env_http_headers = { \"X-Team\" = \"GATEWAY_TEAM\" }\n[model_providers.other]\nbase_url = \"https://other.example.invalid/v1\"\nenv_key = \"OTHER_KEY\"\n"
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
		// Another value of the same credential may be another account.
		{name: "another key in an env file", tool: "claude", before: "[claude]\nenv_file = \"%[1]s/claude.env\"\n", after: "[claude]\nenv_file = \"%[1]s/claude.env\"\n",
			files: map[string][2]string{"claude.env": {"ANTHROPIC_API_KEY=sk-secret-3\n", "ANTHROPIC_API_KEY=sk-secret-4\n"}}, key: "ANTHROPIC_API_KEY in"},
		{name: "another key in the command", tool: "claude", before: "[claude]\ncommand = \"ANTHROPIC_API_KEY=sk-secret-5 claude\"\n",
			after: "[claude]\ncommand = \"ANTHROPIC_API_KEY=sk-secret-6 claude\"\n", key: "ANTHROPIC_API_KEY in"},
		{name: "another key in a shell env file", tool: "codex", before: "[shell]\nenv_files = [\"%[1]s/shell.env\"]\n", after: "[shell]\nenv_files = [\"%[1]s/shell.env\"]\n",
			files: map[string][2]string{"shell.env": {"export OPENAI_API_KEY='sk-secret-7'\n", "export OPENAI_API_KEY='sk-secret-8'\n"}}, key: "OPENAI_API_KEY in"},
		{name: "another key in an inline init script", tool: "claude", before: "[shell]\ninit_script = 'export ANTHROPIC_AUTH_TOKEN=sk-secret-9'\n",
			after: "[shell]\ninit_script = 'export ANTHROPIC_AUTH_TOKEN=sk-secret-10'\n", key: "ANTHROPIC_AUTH_TOKEN in"},
		{name: "another secret ref in a group env", tool: "claude", before: "[groups.\"research\".claude.env]\nANTHROPIC_API_KEY = \"secret:work\"\n",
			after: "[groups.\"research\".claude.env]\nANTHROPIC_API_KEY = \"secret:personal\"\n", key: "ANTHROPIC_API_KEY in"},
		{name: "another key in a group env", tool: "claude", before: "[groups.\"research\".claude.env]\nANTHROPIC_API_KEY = \"sk-secret-11\"\n",
			after: "[groups.\"research\".claude.env]\nANTHROPIC_API_KEY = \"sk-secret-12\"\n", key: "ANTHROPIC_API_KEY in"},
		// A Codex provider names the variables its credentials are in.
		{name: "another key the provider reads", tool: "codex", before: "[codex]\nconfig_dir = \"%[1]s\"\nenv_file = \"%[1]s/codex.env\"\n", after: "[codex]\nconfig_dir = \"%[1]s\"\nenv_file = \"%[1]s/codex.env\"\n",
			files: map[string][2]string{"config.toml": {providerKey, providerKey}, "codex.env": {"GATEWAY_KEY=sk-secret-20\n", "GATEWAY_KEY=sk-secret-21\n"}}, key: "GATEWAY_KEY in"},
		{name: "another header the provider reads", tool: "codex", before: "[codex]\nconfig_dir = \"%[1]s\"\ncommand = \"GATEWAY_TEAM=sk-secret-22 codex\"\n", after: "[codex]\nconfig_dir = \"%[1]s\"\ncommand = \"GATEWAY_TEAM=sk-secret-23 codex\"\n",
			files: map[string][2]string{"config.toml": {providerKey, providerKey}}, key: "GATEWAY_TEAM in"},
		{name: "another header in an inline init script", tool: "codex", before: "[codex]\nconfig_dir = \"%[1]s\"\n[shell]\ninit_script = \"export GATEWAY_TEAM=sk-secret-26\"\n", after: "[codex]\nconfig_dir = \"%[1]s\"\n[shell]\ninit_script = \"export GATEWAY_TEAM=sk-secret-27\"\n",
			files: map[string][2]string{"config.toml": {providerKey, providerKey}}, key: "GATEWAY_TEAM in"},
		{name: "a key of a provider that is not used", tool: "codex", before: "[codex]\nconfig_dir = \"%[1]s\"\nenv_file = \"%[1]s/codex.env\"\n", after: "[codex]\nconfig_dir = \"%[1]s\"\nenv_file = \"%[1]s/codex.env\"\n",
			files: map[string][2]string{"config.toml": {providerKey, providerKey}, "codex.env": {"OTHER_KEY=sk-secret-24\n", "OTHER_KEY=sk-secret-25\n"}}},
		{name: "another codex access token", tool: "codex", before: "[codex]\nenv_file = \"%[1]s/codex.env\"\n", after: "[codex]\nenv_file = \"%[1]s/codex.env\"\n",
			files: map[string][2]string{"codex.env": {"CODEX_ACCESS_TOKEN=at-sk-secret-1\n", "CODEX_ACCESS_TOKEN=at-sk-secret-2\n"}}, key: "CODEX_ACCESS_TOKEN in"},
		// A variable that picks nothing changes nothing.
		{name: "an unrelated variable", tool: "claude", before: "[claude]\nenv_file = \"%[1]s/claude.env\"\n", after: "[claude]\nenv_file = \"%[1]s/claude.env\"\n",
			files: map[string][2]string{"claude.env": {"ANTHROPIC_API_KEY=sk-secret-13\nFOO=1\n", "ANTHROPIC_API_KEY=sk-secret-13\nFOO=2\n"}}},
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
				t.Errorf("a setting that picks nothing changed %v: %v -> %v", changed, before, after)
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

// What inside a config dir picks the provider or the account changes the
// launch identity too: Codex's model_provider (its profile's included),
// the provider's definition, the login methods it forces and the login in
// auth.json; Claude's login in .claude.json and the managed settings it
// cannot opt out of. A refreshed token, a model or other settings change
// nothing, and no credential is in it.
func TestLaunchIdentity_ProviderAndAccountInsideTheConfigDir(t *testing.T) {
	providers := "[model_providers.a]\nname = \"A\"\nbase_url = \"https://a.example.invalid/v1\"\n" +
		"[model_providers.b]\nname = \"B\"\nbase_url = \"https://b.example.invalid/v1\"\n"
	chatgpt := func(account, token string) string {
		return `{"OPENAI_API_KEY": null, "tokens": {"id_token": "` + token + `", "access_token": "` + token + `", "refresh_token": "` + token + `", "account_id": "` + account + `"}}`
	}
	claudeLogin := func(account, org string) string {
		return `{"numStartups": 3, "oauthAccount": {"accountUuid": "` + account + `", "organizationUuid": "` + org + `", "emailAddress": "user@example.invalid"}}`
	}
	for _, c := range []struct {
		name, tool string
		files      map[string][2]string // under the temp dir: before, after
		key        string               // a key that must change; "" when none may
	}{
		{"codex provider", "codex", map[string][2]string{"codex/config.toml": {"model_provider = \"a\"\n" + providers, "model_provider = \"b\"\n" + providers}}, "model_provider in"},
		{"codex provider set", "codex", map[string][2]string{"codex/config.toml": {providers, "model_provider = \"b\"\n" + providers}}, "model_provider in"},
		{"codex profile", "codex", map[string][2]string{"codex/config.toml": {
			"profile = \"p1\"\n[profiles.p1]\nmodel_provider = \"a\"\n[profiles.p2]\nmodel_provider = \"b\"\n" + providers,
			"profile = \"p2\"\n[profiles.p1]\nmodel_provider = \"a\"\n[profiles.p2]\nmodel_provider = \"b\"\n" + providers}}, "profile in"},
		{"codex profile's provider", "codex", map[string][2]string{"codex/config.toml": {
			"profile = \"p1\"\n[profiles.p1]\nmodel_provider = \"a\"\n" + providers,
			"profile = \"p1\"\n[profiles.p1]\nmodel_provider = \"b\"\n" + providers}}, "model_provider in"},
		{"codex provider's definition", "codex", map[string][2]string{"codex/config.toml": {
			"model_provider = \"a\"\n" + providers,
			"model_provider = \"a\"\n" + strings.Replace(providers, "a.example.invalid", "c.example.invalid", 1)}}, "model_providers.a in"},
		// Another token in the provider's definition may be another account.
		{"codex provider's other credentials", "codex", map[string][2]string{"codex/config.toml": {
			"model_provider = \"a\"\n" + strings.Replace(providers, "base_url = \"https://a.example.invalid/v1\"\n", "base_url = \"https://a.example.invalid/v1\"\nexperimental_bearer_token = \"tok-secret-3\"\nhttp_headers = { \"X-Api-Key\" = \"sk-secret-9\" }\n", 1),
			"model_provider = \"a\"\n" + strings.Replace(providers, "base_url = \"https://a.example.invalid/v1\"\n", "base_url = \"https://a.example.invalid/v1\"\nexperimental_bearer_token = \"tok-secret-4\"\nhttp_headers = { \"X-Api-Key\" = \"sk-secret-10\" }\n", 1)}}, "model_providers.a in"},
		{"codex forced login", "codex", map[string][2]string{"codex/config.toml": {"", "forced_login_method = \"api\"\n"}}, "forced_login_method in"},
		{"codex login account", "codex", map[string][2]string{"codex/auth.json": {chatgpt("acct-1", "tok-secret-1"), chatgpt("acct-2", "tok-secret-1")}}, "account in"},
		{"codex API key login", "codex", map[string][2]string{"codex/auth.json": {chatgpt("acct-1", "tok-secret-1"), `{"OPENAI_API_KEY": "sk-secret-7"}`}}, "login in"},
		{"codex API key replaced", "codex", map[string][2]string{"codex/auth.json": {
			`{"auth_mode": "apikey", "OPENAI_API_KEY": "sk-secret-13"}`, `{"auth_mode": "apikey", "OPENAI_API_KEY": "sk-secret-14"}`}}, "OPENAI_API_KEY in"},
		{"codex access token replaced", "codex", map[string][2]string{"codex/auth.json": {
			`{"personal_access_token": "at-secret-1"}`, `{"personal_access_token": "at-secret-2"}`}}, "personal_access_token in"},
		{"codex Bedrock key replaced", "codex", map[string][2]string{"codex/auth.json": {
			`{"bedrock_api_key": {"api_key": "bk-secret-1", "region": "r"}}`, `{"bedrock_api_key": {"api_key": "bk-secret-2", "region": "r"}}`}}, "bedrock_api_key in"},
		{"codex key in the home's .env", "codex", map[string][2]string{"codex/.env": {"OPENAI_API_KEY=sk-secret-15\n", "OPENAI_API_KEY=sk-secret-16\n"}}, "OPENAI_API_KEY in"},
		// Codex ignores its own CODEX_ variables there.
		{"codex home in the home's .env", "codex", map[string][2]string{"codex/.env": {"", "CODEX_HOME=/elsewhere\n"}}, ""},
		{"codex login rewritten with the same key", "codex", map[string][2]string{"codex/auth.json": {
			`{"OPENAI_API_KEY": "sk-secret-17", "last_refresh": "2026-01-01T00:00:00Z"}`, `{"OPENAI_API_KEY": "sk-secret-17", "last_refresh": "2026-01-02T00:00:00Z"}`}}, ""},
		{"codex refreshed token", "codex", map[string][2]string{"codex/auth.json": {chatgpt("acct-1", "tok-secret-1"), chatgpt("acct-1", "tok-secret-2")}}, ""},
		{"codex model", "codex", map[string][2]string{"codex/config.toml": {"model_provider = \"a\"\n" + providers, "model = \"m2\"\nmodel_provider = \"a\"\n" + providers}}, ""},
		{"claude login account", "claude", map[string][2]string{"claude/.claude.json": {claudeLogin("u-1", "o-1"), claudeLogin("u-2", "o-1")}}, "account in"},
		{"claude login organization", "claude", map[string][2]string{"claude/.claude.json": {claudeLogin("u-1", "o-1"), claudeLogin("u-1", "o-2")}}, "account in"},
		{"claude API key login", "claude", map[string][2]string{"claude/.claude.json": {claudeLogin("u-1", "o-1"), `{"primaryApiKey": "sk-secret-8"}`}}, "account in"},
		{"claude API key replaced", "claude", map[string][2]string{"claude/.claude.json": {`{"primaryApiKey": "sk-secret-18"}`, `{"primaryApiKey": "sk-secret-19"}`}}, "primaryApiKey in"},
		{"claude other state", "claude", map[string][2]string{"claude/.claude.json": {claudeLogin("u-1", "o-1"), strings.Replace(claudeLogin("u-1", "o-1"), "3", "4", 1)}}, ""},
		{"claude managed provider", "claude", map[string][2]string{"managed-settings.json": {`{}`, `{"env": {"CLAUDE_CODE_USE_BEDROCK": "1"}}`}}, "CLAUDE_CODE_USE_BEDROCK in"},
		{"claude managed key helper", "claude", map[string][2]string{"managed-settings.json": {`{}`, `{"apiKeyHelper": "/usr/local/bin/key"}`}}, "apiKeyHelper in"},
		{"claude managed key helper replaced", "claude", map[string][2]string{"managed-settings.json": {`{"apiKeyHelper": "/usr/local/bin/key"}`, `{"apiKeyHelper": "/usr/local/bin/other-key"}`}}, "apiKeyHelper in"},
		{"claude managed env key replaced", "claude", map[string][2]string{"managed-settings.json": {`{"env": {"ANTHROPIC_API_KEY": "sk-secret-11"}}`, `{"env": {"ANTHROPIC_API_KEY": "sk-secret-12"}}`}}, "ANTHROPIC_API_KEY in"},
		{"claude managed login", "claude", map[string][2]string{"managed-settings.json": {`{}`, `{"forceLoginMethod": "console"}`}}, "forceLoginMethod in"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tmp := t.TempDir()
			withIsolatedHomeAndConfig(t, fmt.Sprintf("[codex]\nconfig_dir = %q\n[claude]\nconfig_dir = %q\n", filepath.Join(tmp, "codex"), filepath.Join(tmp, "claude")))
			t.Setenv("AGENTDECK_PROFILE", "_test")
			t.Setenv("CODEX_HOME", "")
			managed := claudeManagedSettingsPath
			claudeManagedSettingsPath = filepath.Join(tmp, "managed-settings.json")
			t.Cleanup(func() { claudeManagedSettingsPath = managed })
			identity := func(i int) map[string]string {
				for name, bodies := range c.files {
					p := filepath.Join(tmp, name)
					if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(p, []byte(bodies[i]), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				ClearUserConfigCache()
				return NewSessionLaunchIdentity(c.tool, "", "research")
			}
			before, after := identity(0), identity(1)
			var changed []string
			for k, v := range after {
				if before[k] != v {
					changed = append(changed, k)
				}
			}
			for k, v := range before {
				if _, ok := after[k]; !ok && v != "" {
					changed = append(changed, k)
				}
			}
			found := false
			for _, k := range changed {
				found = found || strings.HasPrefix(k, c.key)
			}
			switch {
			case c.key == "" && len(changed) > 0:
				t.Errorf("changed %v: %v -> %v", changed, before, after)
			case c.key != "" && !found:
				t.Errorf("no change of %q: %v -> %v", c.key, before, after)
			}
			for _, id := range []map[string]string{before, after} {
				for k, v := range id {
					if strings.Contains(k+v, "secret") || strings.Contains(k+v, "acct-") || strings.Contains(k+v, "u-1") {
						t.Errorf("a credential or account id in the identity: %s = %s", k, v)
					}
				}
			}
		})
	}
}

// The config files count wherever the session finds them: a Codex
// config.toml that links out of the home is read through the link, and
// without a configured dir Codex's ~/.codex and Claude's ~/.claude.json
// count. Claude's login counts as the login probe sees it: a credentials
// file and a key helper in .claude.json too.
func TestLaunchIdentity_ConfigFilesThroughLinksAndInDefaultDirs(t *testing.T) {
	provider := func(p string) string {
		return fmt.Sprintf("model_provider = %q\n[model_providers.%s]\nbase_url = \"https://%s.example.invalid/v1\"\n", p, p, p)
	}
	login := func(account string) string {
		return `{"oauthAccount": {"accountUuid": "` + account + `", "organizationUuid": "o"}}`
	}
	for _, c := range []struct {
		name, tool, config string
		link               [2]string            // under the temp dir: a link and where it points
		files              map[string][2]string // "~/" under HOME, else under the temp dir: before, after
		key                string
	}{
		{name: "codex config linked out of its home", tool: "codex", config: "[codex]\nconfig_dir = %q\n",
			link:  [2]string{"codex/config.toml", "elsewhere/config.toml"},
			files: map[string][2]string{"elsewhere/config.toml": {provider("a"), provider("b")}}, key: "model_provider in"},
		{name: "default codex home", tool: "codex", files: map[string][2]string{"~/.codex/config.toml": {provider("a"), provider("b")}}, key: "model_provider in"},
		{name: "default claude login", tool: "claude", files: map[string][2]string{"~/.claude.json": {login("u-1"), login("u-2")}}, key: "account in"},
		{name: "claude credentials file", tool: "claude", config: "[claude]\nconfig_dir = %q\n",
			files: map[string][2]string{"claude/.credentials.json": {"", `{"claudeAiOauth": {"accessToken": "tok-secret-5"}}`}}, key: "login in"},
		{name: "claude key helper", tool: "claude", config: "[claude]\nconfig_dir = %q\n",
			files: map[string][2]string{"claude/.claude.json": {`{}`, `{"apiKeyHelper": "/usr/local/bin/key"}`}}, key: "apiKeyHelper in"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tmp := t.TempDir()
			config := ""
			if c.config != "" {
				config = fmt.Sprintf(c.config, filepath.Join(tmp, c.tool))
			}
			home := withIsolatedHomeAndConfig(t, config)
			t.Setenv("AGENTDECK_PROFILE", "_test")
			t.Setenv("CODEX_HOME", "")
			managed := claudeManagedSettingsPath
			claudeManagedSettingsPath = filepath.Join(tmp, "none.json")
			t.Cleanup(func() { claudeManagedSettingsPath = managed })
			path := func(name string) string {
				if rest, ok := strings.CutPrefix(name, "~/"); ok {
					return filepath.Join(home, rest)
				}
				return filepath.Join(tmp, name)
			}
			if c.link[0] != "" {
				if err := os.MkdirAll(filepath.Dir(path(c.link[0])), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path(c.link[1]), path(c.link[0])); err != nil {
					t.Fatal(err)
				}
			}
			identity := func(i int) map[string]string {
				for name, bodies := range c.files {
					p := path(name)
					if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
						t.Fatal(err)
					}
					if bodies[i] == "" {
						continue
					}
					if err := os.WriteFile(p, []byte(bodies[i]), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				ClearUserConfigCache()
				return NewSessionLaunchIdentity(c.tool, "", "research")
			}
			before, after := identity(0), identity(1)
			found := false
			for k, v := range after {
				found = found || (before[k] != v && strings.HasPrefix(k, c.key))
			}
			if !found {
				t.Errorf("no change of %q: %v -> %v", c.key, before, after)
			}
			for _, id := range []map[string]string{before, after} {
				if id[LaunchConfigFiles] == "" {
					t.Errorf("no %s mark: %v", LaunchConfigFiles, id)
				}
				for k, v := range id {
					if strings.Contains(k+v, "secret") || strings.Contains(k+v, "u-1") {
						t.Errorf("a credential or account id in the identity: %s = %s", k, v)
					}
				}
			}
		})
	}
}

// A named account keeps its login in its own config dir or Codex home. A
// command or an env layer of the launch that sets the tool's login dir to
// another dir would start the session on another login, so it is a
// conflict, named with both dirs; the account's own dir, a variable that
// picks nothing, or no account at all is none.
func TestCredentialDirConflict(t *testing.T) {
	for _, c := range []struct {
		name, tool, account string
		config              string // %[1]s is a temp dir; the account's dir is %[1]s/work
		files               map[string]string
		want                string // in the conflict; "" for none
	}{
		{"codex command", "codex", "work", "[codex]\ncommand = \"CODEX_HOME=%[1]s/personal codex\"\n", nil, "CODEX_HOME"},
		{"codex command on the account's home", "codex", "work", "[codex]\ncommand = \"CODEX_HOME=%[1]s/work codex\"\n", nil, ""},
		{"codex env file", "codex", "work", "[codex]\nenv_file = \"%[1]s/codex.env\"\n", map[string]string{"codex.env": "CODEX_HOME=%[1]s/personal\n"}, "CODEX_HOME in"},
		{"codex env file on the account's home", "codex", "work", "[codex]\nenv_file = \"%[1]s/codex.env\"\n", map[string]string{"codex.env": "CODEX_HOME=%[1]s/work\n"}, ""},
		{"shell env file", "codex", "work", "[shell]\nenv_files = [\"%[1]s/shell.env\"]\n", map[string]string{"shell.env": "export CODEX_HOME=%[1]s/personal\n"}, "CODEX_HOME in"},
		{"init script file", "codex", "work", "[shell]\ninit_script = \"%[1]s/init.sh\"\n", map[string]string{"init.sh": "export CODEX_HOME=%[1]s/personal\n"}, "CODEX_HOME in"},
		{"inline init script", "codex", "work", "[shell]\ninit_script = 'export CODEX_HOME=%[1]s/personal'\n", nil, "CODEX_HOME in"},
		{"codex command without an account", "codex", "", "[codex]\ncommand = \"CODEX_HOME=%[1]s/personal codex\"\n", nil, ""},
		{"claude env file", "claude", "work", "[claude]\nenv_file = \"%[1]s/claude.env\"\n", map[string]string{"claude.env": "CLAUDE_CONFIG_DIR=%[1]s/personal\n"}, "CLAUDE_CONFIG_DIR in"},
		{"claude secure storage dir", "claude", "work", "[claude]\nenv_file = \"%[1]s/claude.env\"\n", map[string]string{"claude.env": "CLAUDE_SECURESTORAGE_CONFIG_DIR=%[1]s/personal\n"}, "CLAUDE_SECURESTORAGE_CONFIG_DIR in"},
		{"claude group env", "claude", "work", "[groups.\"research\".claude.env]\nCLAUDE_CONFIG_DIR = \"%[1]s/personal\"\n", nil, "CLAUDE_CONFIG_DIR in"},
		{"claude command", "claude", "work", "[claude]\ncommand = \"CLAUDE_CONFIG_DIR=%[1]s/personal claude\"\n", nil, "CLAUDE_CONFIG_DIR"},
		{"claude env file on the account's dir", "claude", "work", "[claude]\nenv_file = \"%[1]s/claude.env\"\n", map[string]string{"claude.env": "CLAUDE_CONFIG_DIR=%[1]s/work\n"}, ""},
		{"an unrelated variable", "claude", "work", "[claude]\nenv_file = \"%[1]s/claude.env\"\n", map[string]string{"claude.env": "FOO=%[1]s/personal\n"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			tmp := t.TempDir()
			fill := func(s string) string { return strings.ReplaceAll(s, "%[1]s", tmp) }
			accounts := fill("[profiles.work.codex]\nconfig_dir = \"%[1]s/work\"\n[profiles.work.claude]\nconfig_dir = \"%[1]s/work\"\n")
			withIsolatedHomeAndConfig(t, fill(c.config)+accounts)
			t.Setenv("AGENTDECK_PROFILE", "_test")
			t.Setenv("CODEX_HOME", "")
			for name, body := range c.files {
				if err := os.WriteFile(filepath.Join(tmp, name), []byte(fill(body)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got := CredentialDirConflict(c.tool, c.account, "research")
			if c.want == "" {
				if got != "" {
					t.Fatalf("a conflict where there is none: %s", got)
				}
				return
			}
			for _, part := range []string{c.want, filepath.Join(tmp, "personal"), filepath.Join(tmp, "work"), `"work"`} {
				if !strings.Contains(got, part) {
					t.Errorf("the conflict %q does not name %q", got, part)
				}
			}
		})
	}
}
