package session

import (
	"path/filepath"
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
	want := "--sandbox workspace-write --ask-for-approval never --config sandbox_workspace_write.writable_roots=[]"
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
	if !strings.Contains(cmd, " --sandbox workspace-write --ask-for-approval never --config 'sandbox_workspace_write.writable_roots=[]' --config sandbox_workspace_write.network_access=true") ||
		strings.Contains(cmd, "--yolo") {
		t.Errorf("command: %s", cmd)
	}
}

// The sandbox opens the network only when no Codex configuration the
// session reads decides it; one that cannot be read counts as one that
// does.
func TestCodexSandbox_TheUserDecidesTheNetwork(t *testing.T) {
	for _, c := range []struct {
		name, config, project, command string
		open                           bool
	}{
		{"nothing configured", "", "", "codex", true},
		{"other settings", "model = \"m\"\n[sandbox_workspace_write]\nexclude_slash_tmp = true\n", "", "codex", true},
		{"closed", "[sandbox_workspace_write]\nnetwork_access = false\n", "", "codex", false},
		{"opened", "[sandbox_workspace_write]\nnetwork_access = true\n", "", "codex", false},
		{"a dotted key", "sandbox_workspace_write.network_access = false\n", "", "codex", false},
		{"in a profile", "[profiles.work.sandbox_workspace_write]\nnetwork_access = false\n", "", "codex", false},
		{"in the project", "", "[sandbox_workspace_write]\nnetwork_access = false\n", "codex", false},
		{"in the command", "", "", "codex -c sandbox_workspace_write.network_access=false", false},
		{"unreadable", "[sandbox_workspace_write\n", "", "codex", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := withTempHome(t)
			codexHome := filepath.Join(home, ".codex")
			t.Setenv("CODEX_HOME", codexHome)
			ClearUserConfigCache()
			t.Cleanup(ClearUserConfigCache)
			project := t.TempDir()
			if c.config != "" {
				writeFileT(t, filepath.Join(codexHome, "config.toml"), c.config)
			}
			if c.project != "" {
				writeFileT(t, filepath.Join(project, ".codex", "config.toml"), c.project)
			}
			inst := &Instance{ID: "ro1", Title: "read-only", Tool: "codex", ProjectPath: project}
			no := false
			if err := inst.SetCodexOptions(&CodexOptions{YoloMode: &no, Sandbox: CodexSandboxWorkspaceWrite}); err != nil {
				t.Fatal(err)
			}
			flags := inst.resolveCodexSandboxFlag(c.command)
			if !strings.Contains(flags, "--sandbox workspace-write") || !strings.Contains(flags, "writable_roots=[]") {
				t.Errorf("flags %q", flags)
			}
			if got := strings.Contains(flags, "network_access=true"); got != c.open {
				t.Errorf("network opened %v, want %v: %q", got, c.open, flags)
			}
		})
	}
}

// A read-only Codex session keeps its sandbox when it is resumed exactly or
// forked: those commands, too, override a wider sandbox in Codex's config.
func TestCodexResumeAndForkKeepTheSandbox(t *testing.T) {
	inst, codexHome := newCodexGateInstance(t)
	inst.ProjectPath = "/tmp/project"
	sid := uniqueSID(t)
	seedCodexRolloutWithMeta(t, codexHome, sid, "user", "", false)
	readOnly := func() *Instance {
		i := cloneCodexInst(inst)
		no := false
		if err := i.SetCodexOptions(&CodexOptions{YoloMode: &no, Sandbox: CodexSandboxWorkspaceWrite}); err != nil {
			t.Fatal(err)
		}
		return i
	}
	exact, err := readOnly().buildExactCodexResumeCommand(sid)
	if err != nil {
		t.Fatal(err)
	}
	parent := readOnly()
	parent.CodexSessionID = sid
	fork, err := parent.buildCodexForkCommandForTarget(readOnly(), "codex")
	if err != nil {
		t.Fatal(err)
	}
	for name, cmd := range map[string]string{"exact resume": exact, "fork": fork} {
		if !strings.Contains(cmd, " --sandbox workspace-write --ask-for-approval never") {
			t.Errorf("%s: %s", name, cmd)
		}
	}
}
