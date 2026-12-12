package session

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A read-only Claude session keeps its restriction, its account and its
// config dir on every path that starts it: a fresh start, a resume, a
// fork and a start under a wrapper, for a named account and for the
// group's default, with the plain claude binary as the configured command
// or with flags of its own. A wrapper that would replace the command is
// refused.
func TestReadOnlyClaude_EveryLaunchPathKeepsItsAccountAndRestriction(t *testing.T) {
	const ownID = "abcdef01-2345-4678-8abc-def012345678"
	for _, command := range []string{"claude", "claude --debug"} {
		for _, account := range []string{"named", ""} {
			t.Run(fmt.Sprintf("%s/%q", command, account), func(t *testing.T) {
				home := t.TempDir()
				named, group := filepath.Join(home, "named-dir"), filepath.Join(home, "group-dir")
				withIsolatedHomeAndConfig(t, fmt.Sprintf("[claude]\ncommand = %q\n\n[profiles.named.claude]\nconfig_dir = %q\n\n[groups.\"research\".claude]\nconfig_dir = %q\n",
					command, named, group))
				t.Setenv("CLAUDE_SECURESTORAGE_CONFIG_DIR", "")
				dir := group
				if account != "" {
					dir = named
				}
				project := t.TempDir()
				newInst := func(title, path string) *Instance {
					inst := &Instance{ID: title, Title: title, Tool: "claude", Command: "claude", Account: account, GroupPath: "research", ProjectPath: path}
					if err := inst.ValidateAccount(); err != nil {
						t.Fatal(err)
					}
					restrictedClaude(t, inst)
					return inst
				}
				inst := newInst("r1", project)
				if got := GetClaudeConfigDirForInstance(inst); got != dir {
					t.Fatalf("the session resolves %q, want %q", got, dir)
				}
				check := func(name, cmd string) {
					t.Helper()
					for _, part := range []string{"export CLAUDE_CONFIG_DIR=" + dir + ";", " --restricted ", " --permission-mode dontAsk", command + " "} {
						if !strings.Contains(cmd, part) {
							t.Errorf("%s: no %q in %s", name, part, cmd)
						}
					}
					if strings.Contains(cmd, "skip-permissions") || strings.Contains(cmd, "permission-mode auto") {
						t.Errorf("%s: a bypass in %s", name, cmd)
					}
				}
				start := inst.buildClaudeCommand("claude")
				check("start", start)

				stageConversationIn(t, dir, project, ownID)
				inst.ClaudeSessionID = ownID
				inst.markClaudeSessionIDVerified()
				resume := inst.buildClaudeResumeCommand()
				if !strings.Contains(resume, "--resume "+ownID) {
					t.Fatalf("not a resume: %s", resume)
				}
				check("resume", resume)

				parent := newInst("parent", project)
				parent.ClaudeSessionID, parent.ClaudeDetectedAt = ownID, time.Now()
				parent.markClaudeSessionIDVerified()
				fork, err := parent.buildClaudeForkCommandForTarget(newInst("child", t.TempDir()), parent.GetClaudeOptions())
				if err != nil {
					t.Fatal(err)
				}
				check("fork", fork)

				inst.ClaudeSessionID = ""
				inst.Wrapper = "nice -n 5 {command}"
				wrapped, _, err := inst.prepareCommand(inst.buildClaudeCommand("claude"))
				if err != nil {
					t.Fatalf("a wrapper around the command: %v", err)
				}
				check("wrapper", wrapped)
				if !strings.Contains(wrapped, "nice -n 5") {
					t.Errorf("the wrapper is gone: %s", wrapped)
				}
				inst.Wrapper = "my-sandbox --run"
				if got, _, err := inst.prepareCommand(inst.buildClaudeCommand("claude")); err == nil {
					t.Errorf("a wrapper that replaces a read-only command was accepted: %s", got)
				}
			})
		}
	}
}

// stageConversationIn writes a conversation of projectPath under
// configDir, as stageConversation does under ~/.claude.
func stageConversationIn(t *testing.T, configDir, projectPath, sessionID string) {
	t.Helper()
	dir := claudeProjectDirForTest(t, configDir, projectPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","sessionId":"` + sessionID + `","text":"hello"}` + "\n" +
		`{"type":"assistant","sessionId":"` + sessionID + `","text":"hi"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, sessionID+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The configured command is a launcher only when its program is not the
// claude binary itself: flags after claude leave the account to agent-deck.
func TestPlainClaudeCommand(t *testing.T) {
	for cmd, plain := range map[string]bool{
		"claude": true, "claude --debug": true, "  claude   --model opus ": true, "claude --settings 'a b'": true,
		"cdw": false, "claude-work": false, "/opt/bin/claude": false, "CLAUDE_CONFIG_DIR=/x claude": false,
		"env FOO=1 claude": false, "fake-launcher launch claude --": false, "": false, "claude 'unterminated": false,
	} {
		if got := PlainClaudeCommand(cmd); got != plain {
			t.Errorf("PlainClaudeCommand(%q) = %v, want %v", cmd, got, plain)
		}
	}
}

// A launcher runs on the account agent-deck chose only when it reads the
// variable that names that account's config dir.
func TestClaudeCommandTakesAccount(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, body := range map[string]string{
		"takes-account": "#!/bin/sh\nexport CLAUDE_CONFIG_DIR=\"$AGENTDECK_RESOLVED_CONFIG_DIR\"\nexec claude \"$@\"\n",
		"own-account":   "#!/bin/sh\n# ignores AGENTDECK_RESOLVED_CONFIG_DIR\nCLAUDE_CONFIG_DIR=/x exec claude \"$@\"\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for cmd, want := range map[string]bool{
		"claude": true, "claude --debug": true, "takes-account": true, "takes-account --debug": true, filepath.Join(bin, "takes-account"): true,
		"CLAUDE_CONFIG_DIR=$AGENTDECK_RESOLVED_CONFIG_DIR claude": true,
		"own-account": false, "no-such-launcher": false, "CLAUDE_CONFIG_DIR=/x claude": false, "": false, "claude 'unterminated": false,
	} {
		if got := ClaudeCommandTakesAccount(cmd); got != want {
			t.Errorf("ClaudeCommandTakesAccount(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// A [claude].command that adds flags to the claude binary still runs the
// named account: agent-deck exports its config dir.
func TestNamedAccountWithFlagsInTheClaudeCommand(t *testing.T) {
	home := withTempHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CLAUDE_SECURESTORAGE_CONFIG_DIR", "")
	t.Cleanup(ClearUserConfigCache)
	chosen := filepath.Join(home, "named-profile")
	cfg := &UserConfig{Profiles: map[string]ProfileSettings{
		"named": {Claude: ProfileClaudeSettings{ConfigDir: chosen}},
	}}
	cfg.Claude.Command = "claude --debug"
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	inst := &Instance{ID: "r1", Title: "research", Tool: "claude", Command: "claude", Account: "named", ProjectPath: t.TempDir()}
	if err := inst.ValidateAccount(); err != nil {
		t.Fatal(err)
	}
	if err := inst.SetClaudeOptions(&ClaudeOptions{
		Model: "opus", Effort: "xhigh", Restricted: true, PermissionMode: ClaudePermissionDontAsk,
		Tools: slices.Clone(ClaudeReadOnlyToolset), AllowedTools: slices.Clone(ClaudeReadOnlyTools),
	}); err != nil {
		t.Fatal(err)
	}
	if got := GetClaudeConfigDirForInstance(inst); got != chosen {
		t.Fatalf("expected the account to resolve to %q, got %q", chosen, got)
	}
	cmd := inst.buildClaudeCommand("claude")
	if !strings.Contains(cmd, "claude --debug") || !strings.Contains(cmd, " --restricted ") {
		t.Fatalf("fixture: command override or restriction absent: %s", cmd)
	}
	if !strings.Contains(cmd, "export CLAUDE_CONFIG_DIR="+chosen+";") || !strings.Contains(cmd, "export CLAUDE_SECURESTORAGE_CONFIG_DIR="+chosen+";") {
		t.Errorf("the named account's config dir %q is not exported: %s", chosen, cmd)
	}
}

// A read-only Codex session keeps its sandbox under a wrapper and refuses
// one that would replace its command.
func TestReadOnlyCodex_AWrapperKeepsTheSandbox(t *testing.T) {
	withTempHome(t)
	t.Setenv("CODEX_HOME", "")
	t.Cleanup(ClearUserConfigCache)
	inst := &Instance{ID: "ro1", Title: "read-only", Tool: "codex", Command: "codex", ProjectPath: t.TempDir()}
	no := false
	if err := inst.SetCodexOptions(&CodexOptions{YoloMode: &no, Sandbox: CodexSandboxWorkspaceWrite}); err != nil {
		t.Fatal(err)
	}
	inst.Wrapper = "nice {command}"
	wrapped, _, err := inst.prepareCommand(inst.buildCodexCommand("codex"))
	if err != nil || !strings.Contains(wrapped, "--sandbox workspace-write") {
		t.Errorf("under a wrapper: %v %s", err, wrapped)
	}
	inst.Wrapper = "codex --yolo"
	if got, _, err := inst.prepareCommand(inst.buildCodexCommand("codex")); err == nil {
		t.Errorf("a wrapper that replaces a read-only command was accepted: %s", got)
	}
}

// A read-only Codex session starts and resumes in its sandbox and in the
// Codex home NewSessionCodexHome names for it, the one a workflow records
// at creation: the account's, the profile's or the global config_dir.
func TestReadOnlyCodex_StartAndResumeKeepTheSandboxAndTheHomeTheWorkflowRecords(t *testing.T) {
	const sid = "c1111111-2222-4333-8444-555555555551"
	for _, c := range []struct{ name, account, config string }{
		{"named account", "named", "[profiles.named.codex]\nconfig_dir = %q\n"},
		{"profile", "", "[profiles._test.codex]\nconfig_dir = %q\n"},
		{"global", "", "[codex]\nconfig_dir = %q\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "codex-home")
			withIsolatedHomeAndConfig(t, fmt.Sprintf(c.config, dir))
			t.Setenv("CODEX_HOME", "")
			t.Setenv("AGENTDECK_PROFILE", "_test")
			if got := NewSessionCodexHome(c.account); got != dir {
				t.Fatalf("NewSessionCodexHome(%q) = %q, want %q", c.account, got, dir)
			}
			inst := &Instance{ID: "ro-codex", Title: "read-only", Tool: "codex", Command: "codex", Account: c.account, ProjectPath: t.TempDir()}
			no := false
			if err := inst.SetCodexOptions(&CodexOptions{YoloMode: &no, Sandbox: CodexSandboxWorkspaceWrite}); err != nil {
				t.Fatal(err)
			}
			check := func(name, cmd string) {
				t.Helper()
				for _, part := range []string{"CODEX_HOME=" + dir + " ", "--sandbox workspace-write"} {
					if !strings.Contains(cmd, part) {
						t.Errorf("%s: no %q in %s", name, part, cmd)
					}
				}
				if strings.Contains(cmd, "--yolo") || strings.Contains(cmd, "danger-full-access") {
					t.Errorf("%s: a bypass in %s", name, cmd)
				}
			}
			check("start", inst.buildCodexCommand("codex"))
			writeCodexRollout(t, dir, sid)
			inst.CodexSessionID, inst.CodexDetectedAt = sid, time.Now()
			resume := inst.buildCodexCommand("codex")
			if !strings.Contains(resume, "resume "+sid) {
				t.Fatalf("not a resume: %s", resume)
			}
			check("resume", resume)
		})
	}
}
