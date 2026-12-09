package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A step launched under the lead is linked to it but does not get the lead's
// folder: an independent reviewer must not see the lead's checkout, and
// Claude would stop on a trust prompt for it.
func TestAgentDeckSessions_ChildDoesNotGetTheParentsFolder(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	exe := filepath.Join(dir, "agent-deck")
	writeT(t, exe, "#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+argsFile+"'\necho '{\"success\":true,\"id\":\"x\"}'\n")
	if err := os.Chmod(exe, 0o755); err != nil {
		t.Fatal(err)
	}
	s := &AgentDeckSessions{Exe: exe, Profile: "p"}
	for _, tc := range []struct {
		spec LaunchSpec
		want bool
	}{
		{LaunchSpec{Path: dir, Title: "child", Tool: "claude", Parent: "lead"}, true},
		{LaunchSpec{Path: dir, Title: "lead", Tool: "claude", Group: "g"}, false},
	} {
		if _, err := s.Launch(context.Background(), tc.spec); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(strings.TrimSpace(string(data)), "\n")
		got := false
		for _, a := range args {
			got = got || a == "--no-parent-dir"
		}
		if got != tc.want {
			t.Errorf("%s: --no-parent-dir passed = %v, want %v; args %q", tc.spec.Title, got, tc.want, args)
		}
	}
}
