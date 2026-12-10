package session

import (
	"strings"
	"testing"
)

// A session that must only read gets the tool's own permission mode on its
// command line, which beats the mode in the tool's settings; a bypass the
// session itself asked for still wins.
func TestClaudeOptions_PermissionMode(t *testing.T) {
	o := &ClaudeOptions{PermissionMode: "acceptEdits", AllowSkipPermissions: true, AutoMode: true, AllowedTools: []string{"Read", "WebFetch"}}
	for name, args := range map[string][]string{"ToArgs": o.ToArgs(), "ToArgsForFork": o.ToArgsForFork()} {
		got := strings.Join(args, " ")
		if !strings.HasSuffix(got, "--allowedTools=Read,WebFetch --permission-mode acceptEdits") || strings.Contains(got, "skip-permissions") ||
			strings.Contains(got, "auto") {
			t.Errorf("%s = %q, want --permission-mode acceptEdits, the allowed tools and no bypass", name, got)
		}
	}
	o.SkipPermissions = true
	if got := strings.Join(o.ToArgs(), " "); strings.Contains(got, "--permission-mode") || !strings.HasSuffix(got, "--dangerously-skip-permissions") {
		t.Errorf("with SkipPermissions: %q", got)
	}
	// The allowed tools are one word: a word after them is not a tool.
	only := &ClaudeOptions{AllowedTools: []string{"Read", "Grep"}}
	if got := only.ToArgs(); len(got) != 1 || got[0] != "--allowedTools=Read,Grep" {
		t.Errorf("allowed tools alone: %q", got)
	}
}

func TestClaudeCommand_PermissionMode(t *testing.T) {
	home := isolatedHomeDir(t)
	inst := newGuardInstance(t, home)
	yes := true
	opts := NewClaudeOptions(&UserConfig{Claude: ClaudeSettings{DangerousMode: &yes, AutoMode: true}})
	opts.SkipPermissions, opts.AutoMode, opts.PermissionMode, opts.AllowedTools = false, false, "acceptEdits", ClaudeReadOnlyTools
	if err := inst.SetClaudeOptions(opts); err != nil {
		t.Fatal(err)
	}
	cmd := inst.buildClaudeCommand("claude")
	if !strings.Contains(cmd, "--allowedTools=Read,Glob,Grep,WebSearch,WebFetch --permission-mode acceptEdits") || strings.Contains(cmd, "--dangerously-skip-permissions") ||
		strings.Contains(cmd, "--permission-mode auto") {
		t.Errorf("command: %s", cmd)
	}
}

func TestCodexOptions_Sandbox(t *testing.T) {
	no := false
	o := &CodexOptions{YoloMode: &no, Sandbox: CodexSandboxWorkspaceWrite}
	want := "--sandbox workspace-write --ask-for-approval never --config sandbox_workspace_write.network_access=true"
	if got := strings.Join(o.ToArgs(), " "); got != want {
		t.Errorf("ToArgs = %q, want %q", got, want)
	}
	yes := true
	o.YoloMode = &yes
	if got := strings.Join(o.ToArgs(), " "); strings.Contains(got, "--sandbox") {
		t.Errorf("yolo and a sandbox: %q", got)
	}
}

func TestCodexCommand_Sandbox(t *testing.T) {
	withTempHome(t)
	t.Setenv("CODEX_HOME", "")
	if err := SaveUserConfig(&UserConfig{Codex: CodexSettings{YoloMode: true}}); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	inst := &Instance{ID: "ro1", Title: "read-only", Tool: "codex", Command: "codex"}
	no := false
	if err := inst.SetCodexOptions(&CodexOptions{YoloMode: &no, Sandbox: CodexSandboxWorkspaceWrite}); err != nil {
		t.Fatal(err)
	}
	cmd := inst.buildCodexCommand("codex")
	if !strings.Contains(cmd, " --sandbox workspace-write --ask-for-approval never --config sandbox_workspace_write.network_access=true") ||
		strings.Contains(cmd, "--yolo") {
		t.Errorf("command: %s", cmd)
	}
}
