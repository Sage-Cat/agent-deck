package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A launched Claude child gets its parent's folder (--add-dir) unless
// --no-parent-dir keeps it to its own; the parent link stays either way.
// Workflows use the flag so an independent reviewer never sees the lead's
// checkout or stops on its folder-trust prompt.
func TestLaunchNoParentDirKeepsTheLinkWithoutTheFolder(t *testing.T) {
	home := t.TempDir()
	bin, parentDir, childDir := filepath.Join(home, "bin"), filepath.Join(home, "parent"), filepath.Join(home, "child")
	for _, d := range []string{bin, parentDir, childDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A stand-in claude that records its arguments, one file per run.
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > '" + home + "/args.$$'\nsleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "add", "-t", "parent", "-c", "shell", parentDir, "--no-parent", "--json")
	if code != 0 {
		t.Fatalf("add parent exit %d: %s %s", code, stdout, stderr)
	}
	var parent struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stdout), &parent); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		title   string
		flags   []string
		wantDir bool
	}{
		{"with-dir", nil, true},
		{"without-dir", []string{"--no-parent-dir"}, false},
	} {
		args := append([]string{"launch", childDir, "-t", tc.title, "-c", "claude", "--parent", "parent", "--json"}, tc.flags...)
		if stdout, stderr, code := runAgentDeckEnv(t, home, "", env, args...); code != 0 {
			t.Fatalf("launch %s exit %d: %s %s", tc.title, code, stdout, stderr)
		}
		got := waitArgs(t, home, tc.title)
		if has := strings.Contains(got, "--add-dir\n"+parentDir+"\n"); has != tc.wantDir {
			t.Errorf("%s: --add-dir %s in the claude command = %v, want %v; args:\n%s", tc.title, parentDir, has, tc.wantDir, got)
		}
		stdout, stderr, code := runAgentDeck(t, home, "session", "show", tc.title, "--json")
		if code != 0 {
			t.Fatalf("show %s exit %d: %s %s", tc.title, code, stdout, stderr)
		}
		var shown struct {
			Parent string `json:"parent_session_id"`
		}
		if err := json.Unmarshal([]byte(stdout), &shown); err != nil || shown.Parent != parent.ID {
			t.Errorf("%s: parent %q (%v), want %q", tc.title, shown.Parent, err, parent.ID)
		}
		_, _, _ = runAgentDeck(t, home, "session", "stop", tc.title)
	}
}

// waitArgs returns the arguments the stand-in claude of session title got.
func waitArgs(t *testing.T, dir, title string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		files, _ := filepath.Glob(filepath.Join(dir, "args.*"))
		for _, f := range files {
			if data, err := os.ReadFile(f); err == nil && strings.Contains(string(data), "--name\n"+title+"\n") {
				return string(data)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the stand-in claude of %s never ran (%d argument files)", title, len(files))
		}
		time.Sleep(100 * time.Millisecond)
	}
}
