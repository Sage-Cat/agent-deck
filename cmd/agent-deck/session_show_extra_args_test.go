package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// `session show --json` reports the extra claude arguments a session's
// next start passes, and leaves the key out when it has none: a workflow
// reads it to tell whether its lead's session was changed since launch.
func TestSessionShowJSON_ReportsExtraArgs(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	projectDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	show := func(id string) map[string]any {
		t.Helper()
		stdout, stderr, code := runAgentDeck(t, home, "session", "show", id, "--json")
		if code != 0 {
			t.Fatalf("session show failed (exit %d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("parse show response: %v\nstdout: %s", err, stdout)
		}
		return out
	}
	add := func(title string, extra ...string) string {
		t.Helper()
		args := append([]string{"add", "-t", title, "-c", "claude", "--no-parent", "--json"}, extra...)
		stdout, stderr, code := runAgentDeck(t, home, append(args, projectDir)...)
		if code != 0 {
			t.Fatalf("add failed (exit %d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		var res struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(stdout), &res); err != nil {
			t.Fatalf("parse add response: %v\nstdout: %s", err, stdout)
		}
		return res.ID
	}
	if got, ok := show(add("plain"))["extra_args"]; ok {
		t.Errorf("a session without extra arguments reports %v", got)
	}
	got, ok := show(add("with-extra", "--extra-arg", "--debug"))["extra_args"]
	if list, _ := got.([]any); !ok || len(list) != 1 || list[0] != "--debug" {
		t.Errorf("extra_args = %v (present %v), want [--debug]", got, ok)
	}
}
