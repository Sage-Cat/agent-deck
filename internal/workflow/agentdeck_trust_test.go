package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A read-only Claude step does not start on a directory Claude would ask
// about: nobody answers that question in its session.
func TestLaunch_ADirectoryClaudeDoesNotTrust(t *testing.T) {
	config, dir := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Cleanup(session.ClearUserConfigCache)
	ran := filepath.Join(t.TempDir(), "ran")
	exe := filepath.Join(t.TempDir(), "agent-deck")
	writeT(t, exe, "#!/bin/sh\necho x >> "+ran+"\necho '{\"success\": true, \"id\": \"s1\"}'\n")
	if err := os.Chmod(exe, 0o755); err != nil {
		t.Fatal(err)
	}
	s := &AgentDeckSessions{Exe: exe, Profile: "p"}
	launch := func(tool string) (LaunchResult, error) {
		return s.Launch(context.Background(), LaunchSpec{Path: t.TempDir(), Title: "lead", Tool: tool, Group: "g", ReadOnly: true, ReadDirs: []string{dir}})
	}
	writeClaudeConfig(t, "[security]\nauto_trust_folders = false\n")
	if _, err := launch("claude"); err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "trusted_folders") {
		t.Fatalf("launch on an untrusted directory: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the session was launched all the same")
	}
	writeClaudeConfig(t, "[security]\nauto_trust_folders = false\ntrusted_folders = [\""+dir+"\"]\n")
	if res, err := launch("claude"); err != nil || res.SessionID != "s1" {
		t.Fatalf("launch on a trusted directory: %+v, %v", res, err)
	}
}

// A read-only Codex step does not start where Codex cannot start its
// sandbox: every command it ran there would fail, and the step would end
// without a report and without saying why.
func TestLaunch_CodexCannotStartItsSandbox(t *testing.T) {
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "args")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(session.ClearUserConfigCache)
	session.ClearUserConfigCache()
	script := func(name, body string) string {
		path := filepath.Join(bin, name)
		writeT(t, path, "#!/bin/sh\n"+body+"\n")
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	s := &AgentDeckSessions{Exe: script("agent-deck", `echo '{"success": true, "id": "s1"}'`), Profile: "p"}
	for _, tt := range []struct {
		name, codex string
		readOnly    bool
		refused     bool
	}{
		{"the sandbox does not start", `echo "$@" > ` + log + `; echo "bwrap: setting up uid map: Permission denied" >&2; exit 1`, true, true},
		{"a session with no sandbox", `echo "bwrap: setting up uid map: Permission denied" >&2; exit 1`, false, false},
		{"it starts", `exit 0`, true, false},
		{"a codex without the command", `echo "error: unrecognized subcommand 'sandbox'" >&2; exit 2`, true, false},
	} {
		script("codex", tt.codex)
		_, err := s.Launch(context.Background(), LaunchSpec{Path: t.TempDir(), Title: "code", Tool: "codex", Group: "g", ReadOnly: tt.readOnly})
		if (err != nil) != tt.refused {
			t.Errorf("%s: launch: %v, want refused %v", tt.name, err, tt.refused)
		}
		if tt.refused && (err == nil || !strings.Contains(err.Error(), "setting up uid map: Permission denied") || !strings.Contains(err.Error(), "sandbox")) {
			t.Errorf("%s: the reason does not name the cause: %v", tt.name, err)
		}
	}
	if args, _ := os.ReadFile(log); !strings.HasPrefix(string(args), "sandbox ") || !strings.Contains(string(args), "workspace-write") {
		t.Errorf("codex was asked %q", args)
	}
}
