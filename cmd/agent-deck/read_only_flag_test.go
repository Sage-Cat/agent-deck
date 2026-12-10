package main

import (
	"flag"
	"slices"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// --read-only takes away whatever bypass the configuration gives a new
// session and puts the tool's own restricted mode in its place.
func TestApplyCLIReadOnly(t *testing.T) {
	claude := &session.Instance{Tool: "claude"}
	if err := claude.SetClaudeOptions(&session.ClaudeOptions{SkipPermissions: true, AutoMode: true, AllowSkipPermissions: true}); err != nil {
		t.Fatal(err)
	}
	if err := applyCLIReadOnly(claude, true); err != nil {
		t.Fatal(err)
	}
	if o := claude.GetClaudeOptions(); o.SkipPermissions || o.AutoMode || o.AllowSkipPermissions || o.PermissionMode != session.ClaudePermissionAcceptEdits ||
		!slices.Equal(o.AllowedTools, session.ClaudeReadOnlyTools) {
		t.Errorf("claude options %+v", o)
	}
	codex := &session.Instance{Tool: "codex"}
	yes := true
	if err := codex.SetCodexOptions(&session.CodexOptions{YoloMode: &yes}); err != nil {
		t.Fatal(err)
	}
	if err := applyCLIReadOnly(codex, true); err != nil {
		t.Fatal(err)
	}
	if o := codex.GetCodexOptions(); o.YoloMode == nil || *o.YoloMode || o.Sandbox != session.CodexSandboxWorkspaceWrite {
		t.Errorf("codex options %+v", o)
	}
	if err := applyCLIReadOnly(&session.Instance{Tool: "gemini"}, true); err == nil {
		t.Error("--read-only on a tool without a restricted mode")
	}
	plain := &session.Instance{Tool: "claude"}
	if err := applyCLIReadOnly(plain, false); err != nil || plain.GetClaudeOptions() != nil {
		t.Errorf("without --read-only: %+v, %v", plain.GetClaudeOptions(), err)
	}
}

func TestReadOnlyFlagConflicts(t *testing.T) {
	for _, args := range [][]string{{"--read-only", "--skip-permissions"}, {"--read-only", "--auto-mode"}, {"--read-only", "--yolo"}} {
		fs := flag.NewFlagSet("launch", flag.ContinueOnError)
		readOnly := fs.Bool("read-only", false, "")
		fs.Bool("skip-permissions", false, "")
		fs.Bool("auto-mode", false, "")
		fs.Bool("yolo", false, "")
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		if err := readOnlyConflict(fs, *readOnly); err == nil || !strings.Contains(err.Error(), args[1]) {
			t.Errorf("%v: %v", args, err)
		}
	}
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	readOnly := fs.Bool("read-only", false, "")
	fs.Bool("yolo", false, "")
	if err := fs.Parse([]string{"--read-only", "--yolo=false"}); err != nil {
		t.Fatal(err)
	}
	if err := readOnlyConflict(fs, *readOnly); err != nil {
		t.Errorf("--yolo=false with --read-only: %v", err)
	}
}

// The launch a workflow runs for a read-only step parses as launch flags,
// with --read-only on.
func TestWorkflowReadOnlyLaunchParses(t *testing.T) {
	for tool, wantSkip := range map[string]string{"claude": "false", "codex": ""} {
		var fs *flag.FlagSet
		handleLaunchCommand("_test", nil, func(f *flag.FlagSet) { fs = f })
		args := workflow.LaunchArgs(workflow.LaunchSpec{Title: "step", Path: t.TempDir(), Tool: tool, Parent: "lead-id",
			Model: "m", MessageFile: "prompt.md", ReadOnly: true})
		if err := fs.Parse(normalizeCreationArgs(fs, args[1:])); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if f := fs.Lookup("read-only"); f == nil || f.Value.String() != "true" {
			t.Errorf("%s: --read-only is not set by %v", tool, args)
		}
		// A Claude step also says outright that it skips no permission
		// check; the flag is Claude's only.
		set := ""
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "skip-permissions" {
				set = f.Value.String()
			}
		})
		if set != wantSkip {
			t.Errorf("%s: --skip-permissions given as %q, want %q: %v", tool, set, wantSkip, args)
		}
		if err := readOnlyConflict(fs, true); err != nil {
			t.Errorf("%s: %v", tool, err)
		}
	}
}
