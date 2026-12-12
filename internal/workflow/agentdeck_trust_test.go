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
