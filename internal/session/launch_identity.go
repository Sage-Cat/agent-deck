package session

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// launchIdentityEnv are the variables that pick a Claude or Codex
// session's account, config dir, provider or billing, the ones a workflow
// launch drops from its own environment. A credential (true) counts only
// by whether it is set: a new value of the same key is the same account.
var launchIdentityEnv = map[string]bool{
	"AGENTDECK_ACCOUNT":               false,
	"CLAUDE_CONFIG_DIR":               false,
	"CLAUDE_SECURESTORAGE_CONFIG_DIR": false,
	"CODEX_HOME":                      false,
	"CLAUDE_CODE_USE_BEDROCK":         false,
	"CLAUDE_CODE_USE_VERTEX":          false,
	"CLAUDE_CODE_USE_FOUNDRY":         false,
	"ANTHROPIC_BASE_URL":              false,
	"OPENAI_BASE_URL":                 false,
	"ANTHROPIC_API_KEY":               true,
	"ANTHROPIC_AUTH_TOKEN":            true,
	"CLAUDE_CODE_OAUTH_TOKEN":         true,
	"OPENAI_API_KEY":                  true,
}

// launchVar tells whether key picks the account of a tool session, and
// whether it is a credential: CLAUDE_* and ANTHROPIC_* for Claude,
// CODEX_HOME and OPENAI_* for Codex, AGENTDECK_ACCOUNT for both.
func launchVar(tool, key string) (credential, ok bool) {
	credential, ok = launchIdentityEnv[key]
	switch {
	case !ok || key == "AGENTDECK_ACCOUNT":
	case strings.HasPrefix(key, "CLAUDE_") || strings.HasPrefix(key, "ANTHROPIC_"):
		ok = IsClaudeCompatible(tool)
	default:
		ok = IsCodexCompatible(tool)
	}
	return credential, ok
}

// Keys of NewSessionLaunchIdentity besides the variables of the env
// layers.
const (
	LaunchAccount   = "account"
	LaunchConfigDir = "config_dir"
	LaunchCommand   = "command"
	// LaunchConfigFiles marks an identity that holds what the config dir's
	// files pick (ConfigFileIdentity); one recorded before has none of it.
	LaunchConfigFiles = "config_files"
)

// NewSessionLaunchIdentity is what decides the account, the config dir,
// the provider and the billing of a new session of tool on account ("" for
// none) in group, as a launch resolves it now from a process that passes
// none of those variables on (a workflow's), whatever path starts it
// later: a start, a resume or a fork builds its command from the same
// settings. Its keys:
//
//   - "account": for Claude without an account, the account a new session
//     of the group gets;
//   - "config_dir": the config dir or Codex home it runs in: the one the
//     configured command sets, else the account's, the group's, the
//     profile's or the global one;
//   - "command": the configured command ([claude].command or the group's,
//     [codex].command), secrets redacted;
//   - one key per account variable that an env layer of the launch sets
//     (the tool's env_file, a Claude group's env, [shell].env_files and
//     [shell].init_script, and Claude's managed settings), naming the
//     variable and the layer. A path or a flag is kept as it is, a URL as a
//     digest, and a credential as "set";
//   - what in the config dir picks the provider and the account: Codex's
//     model_provider and profile, the provider's definition, the login
//     methods config.toml forces and the login in auth.json; Claude's
//     login in .claude.json and the key helper and login method its
//     managed settings force. An account id is a digest.
//
// Nil for any other tool. Nothing in it is a secret.
func NewSessionLaunchIdentity(tool, account, group string) map[string]string {
	account = strings.TrimSpace(account)
	cfg, _ := LoadUserConfig()
	inst := &Instance{Tool: tool, GroupPath: group, Account: account}
	out := map[string]string{}
	switch {
	case IsClaudeCompatible(tool):
		command := GetClaudeCommandForInstance(inst)
		out[LaunchCommand] = RedactLaunchText(command)
		dir := commandEnvValue(command, "CLAUDE_CONFIG_DIR")
		if dir == "" {
			dir = NewSessionClaudeConfigDirForAccount(group, account)
		}
		out[LaunchConfigDir] = dir
		if account == "" && cfg != nil {
			acct, _ := ResolveNewSessionAccountWithoutEnv(cfg, "claude", group)
			out[LaunchAccount] = acct
		}
		if cfg != nil {
			addEnvMapIdentity(out, tool, fmt.Sprintf("the env of group %q", group), cfg.GetGroupClaudeEnv(group))
		}
		addClaudeLoginIdentity(out, tool, dir)
		out[LaunchConfigFiles] = "recorded"
	case IsCodexCompatible(tool):
		command := GetCodexCommand()
		out[LaunchCommand] = RedactLaunchText(command)
		home := codexHomeFromCommand(command)
		if home == "" {
			home = NewSessionCodexHome(account)
		}
		out[LaunchConfigDir] = home
		addCodexHomeIdentity(out, home)
		out[LaunchConfigFiles] = "recorded"
	default:
		return nil
	}
	if f := strings.TrimSpace(inst.getToolEnvFile()); f != "" {
		addEnvFileIdentity(out, tool, "env_file", f)
	}
	if cfg != nil {
		for _, f := range cfg.Shell.EnvFiles {
			addEnvFileIdentity(out, tool, "[shell].env_files", f)
		}
		if s := strings.TrimSpace(cfg.Shell.InitScript); s != "" {
			if isFilePath(s) {
				addEnvFileIdentity(out, tool, "[shell].init_script", s)
			} else {
				out["[shell].init_script"] = RedactLaunchText(s)
			}
		}
	}
	return out
}

// RedactLaunchText is a command, a wrapper or a shell line with the values
// of secret-shaped variables and options replaced, safe to store and show.
func RedactLaunchText(s string) string {
	return redactSpawnFailureDiagnostic(s)
}

// commandEnvValue is the value a leading assignment of key in command
// gives it ("CLAUDE_CONFIG_DIR=~/x claude"), expanded; "" when none does.
func commandEnvValue(command, key string) string {
	rest := strings.TrimSpace(command)
	for rest != "" {
		token, remainder, ok := nextShellWord(rest)
		if !ok || !isShellEnvAssignment(token) {
			return ""
		}
		k, v, _ := strings.Cut(token, "=")
		if k == key && strings.TrimSpace(v) != "" {
			return ExpandPath(strings.TrimSpace(v))
		}
		rest = strings.TrimLeft(remainder, " \t\r\n")
	}
	return ""
}

// identityValue is how a value of an account variable is recorded.
func identityValue(key, value string) string {
	switch {
	case launchIdentityEnv[key]:
		if strings.TrimSpace(value) == "" {
			return ""
		}
		return "set"
	case strings.HasSuffix(key, "_URL"):
		sum := sha256.Sum256([]byte(value))
		return "sha256:" + hex.EncodeToString(sum[:6])
	}
	return value
}

// addEnvMapIdentity records the account variables of tool an inline env
// map sets.
func addEnvMapIdentity(out map[string]string, tool, layer string, env map[string]string) {
	for k, v := range env {
		if _, ok := launchVar(tool, k); ok {
			if strings.HasPrefix(v, "secret:") {
				v = "set"
			}
			out[k+" in "+layer] = identityValue(k, v)
		}
	}
}

// addEnvFileIdentity records the account variables of tool an env file of
// layer assigns, line by line (KEY=value, export KEY=value). A file that
// is not there, or a relative path, sets none.
func addEnvFileIdentity(out map[string]string, tool, layer, path string) {
	p := ExpandPath(strings.TrimSpace(path))
	if !filepath.IsAbs(p) {
		return
	}
	f, err := os.Open(p) // #nosec G304 -- an env file the user configured
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		credential, known := launchVar(tool, k)
		if !known {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		if !credential && !strings.HasSuffix(k, "_URL") {
			v = ExpandPath(v)
		}
		out[fmt.Sprintf("%s in %s (%s)", k, p, layer)] = identityValue(k, v)
	}
}
