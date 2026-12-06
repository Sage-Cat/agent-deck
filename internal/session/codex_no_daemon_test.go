package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Codex 0.171+ attaches every TUI to one shared managed daemon unless started
// with --no-daemon. Every Codex launch command Agent Deck builds must carry it.

func countNoDaemon(cmd string) int {
	n := 0
	for _, w := range strings.Fields(cmd) {
		if w == "--no-daemon" {
			n++
		}
	}
	return n
}

func TestCodexNoDaemonFlagHelper(t *testing.T) {
	cases := []struct {
		command string
		want    string
	}{
		{"codex", " --no-daemon"},
		{"/opt/bin/codex-v2", " --no-daemon"},
		{"codex --no-daemon", ""},
		{"codex --remote ws://host:1", ""},
		{"codex --remote=ws://host:1", ""},
		{"CODEX_HOME=/x codex --remote ws://h", ""},
	}
	for _, tc := range cases {
		if got := codexNoDaemonFlag(tc.command); got != tc.want {
			t.Errorf("codexNoDaemonFlag(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
}

func TestCodexLaunchCommandsCarryNoDaemon(t *testing.T) {
	inst, codexHome := newCodexGateInstance(t)
	inst.ProjectPath = "/tmp/project"

	mainSID := uniqueSID(t)
	childSID := uniqueSID(t)
	seedCodexRolloutWithMeta(t, codexHome, mainSID, "user", "", false)
	seedCodexRolloutWithMeta(t, codexHome, childSID, "subagent", mainSID, true)

	cases := []struct {
		name  string
		build func(t *testing.T) string
		want  int
	}{
		{"fresh", func(t *testing.T) string {
			i := cloneCodexInst(inst)
			i.CodexSessionID = ""
			return i.buildCodexCommand("codex")
		}, 1},
		{"resume", func(t *testing.T) string {
			i := cloneCodexInst(inst)
			i.CodexSessionID = mainSID
			return i.buildCodexCommand("codex")
		}, 1},
		{"subagent fork", func(t *testing.T) string {
			i := cloneCodexInst(inst)
			i.CodexSessionID = childSID
			return i.buildCodexCommand("codex")
		}, 1},
		{"fresh with prompt", func(t *testing.T) string {
			i := cloneCodexInst(inst)
			i.CodexSessionID = ""
			cmd, embedded := i.buildCodexCommandWithPrompt("codex", "do the thing")
			if !embedded {
				t.Fatalf("prompt not embedded: %q", cmd)
			}
			if !strings.HasSuffix(cmd, " 'do the thing'") {
				t.Fatalf("prompt must stay last: %q", cmd)
			}
			if strings.Index(cmd, "--no-daemon") > strings.Index(cmd, "'do the thing'") {
				t.Fatalf("--no-daemon must precede the positional prompt: %q", cmd)
			}
			return cmd
		}, 1},
		{"fork target", func(t *testing.T) string {
			parent := cloneCodexInst(inst)
			parent.CodexSessionID = mainSID
			target := cloneCodexInst(inst)
			cmd, err := parent.buildCodexForkCommandForTarget(target, "codex")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(cmd, " fork "+mainSID) {
				t.Fatalf("not a fork command: %q", cmd)
			}
			return cmd
		}, 1},
		{"exact resume", func(t *testing.T) string {
			i := cloneCodexInst(inst)
			cmd, err := i.buildExactCodexResumeCommand(mainSID)
			if err != nil {
				t.Fatal(err)
			}
			return cmd
		}, 1},
		{"remote command", func(t *testing.T) string {
			i := cloneCodexInst(inst)
			i.CodexSessionID = ""
			i.Tool = "my-codex"
			return i.buildCodexCommand("codex --remote ws://host:1")
		}, 0},
		{"existing no-daemon", func(t *testing.T) string {
			i := cloneCodexInst(inst)
			i.CodexSessionID = mainSID
			i.Tool = "my-codex"
			return i.buildCodexCommand("codex --no-daemon")
		}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := tc.build(t)
			if got := countNoDaemon(cmd); got != tc.want {
				t.Fatalf("--no-daemon count = %d, want %d in %q", got, tc.want, cmd)
			}
		})
	}
}

func TestCodexPassthroughKeepsUserCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	_ = os.MkdirAll(home, 0o755)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	i := &Instance{ID: "i1", Title: "t", Tool: "codex"}
	cmd := i.buildCodexCommand("my-wrapper --flag")
	if strings.Contains(cmd, "--no-daemon") {
		t.Fatalf("passthrough command must be left untouched: %q", cmd)
	}
}

func cloneCodexInst(src *Instance) *Instance {
	return &Instance{ID: src.ID, Title: src.Title, Tool: src.Tool, ProjectPath: src.ProjectPath, Command: src.Command}
}
