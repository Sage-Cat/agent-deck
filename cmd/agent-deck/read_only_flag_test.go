package main

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// --read-only takes away whatever bypass the configuration gives a new
// session and puts the tool's own restricted mode in its place.
func TestApplyCLIReadOnly(t *testing.T) {
	claude := &session.Instance{Tool: "claude", ProjectPath: t.TempDir()}
	if err := claude.SetClaudeOptions(&session.ClaudeOptions{SkipPermissions: true, AutoMode: true, AllowSkipPermissions: true,
		AllowedTools: []string{"Bash"}}); err != nil {
		t.Fatal(err)
	}
	notes := t.TempDir()
	if err := applyCLIReadOnly(claude, true, []string{notes}, ""); err != nil {
		t.Fatal(err)
	}
	if o := claude.GetClaudeOptions(); o.SkipPermissions || o.AutoMode || o.AllowSkipPermissions || !o.Restricted ||
		o.PermissionMode != session.ClaudePermissionDontAsk || !slices.Equal(o.AllowedTools, session.ClaudeReadOnlyTools) ||
		!slices.Equal(o.Tools, session.ClaudeReadOnlyToolset) || !slices.Equal(o.ReadDirs, []string{notes}) {
		t.Errorf("claude options %+v", o)
	}
	codex := &session.Instance{Tool: "codex"}
	yes := true
	if err := codex.SetCodexOptions(&session.CodexOptions{YoloMode: &yes}); err != nil {
		t.Fatal(err)
	}
	if err := applyCLIReadOnly(codex, true, nil, ""); err != nil {
		t.Fatal(err)
	}
	if o := codex.GetCodexOptions(); o.YoloMode == nil || *o.YoloMode || o.Sandbox != session.CodexSandboxWorkspaceWrite {
		t.Errorf("codex options %+v", o)
	}
	if err := applyCLIReadOnly(&session.Instance{Tool: "gemini"}, true, nil, ""); err == nil {
		t.Error("--read-only on a tool without a restricted mode")
	}
	plain := &session.Instance{Tool: "claude"}
	if err := applyCLIReadOnly(plain, false, nil, ""); err != nil || plain.GetClaudeOptions() != nil {
		t.Errorf("without --read-only: %+v, %v", plain.GetClaudeOptions(), err)
	}
}

// A read-only Claude session takes no flag that brings back the user's
// settings, their allow rules or more tools, reads only the directories it
// is given and writes only where a rule can name its directory.
func TestApplyCLIReadOnly_Claude(t *testing.T) {
	for _, extra := range []string{"--settings=/x.json", "--setting-sources", "--tools=Bash", "--allowedTools", "--allowed-tools=Bash",
		"--permission-mode=auto"} {
		inst := &session.Instance{Tool: "claude", ProjectPath: t.TempDir(), ExtraArgs: []string{extra}}
		if err := applyCLIReadOnly(inst, true, nil, ""); err == nil || !strings.Contains(err.Error(), strings.SplitN(extra, "=", 2)[0]) {
			t.Errorf("%s: %v", extra, err)
		}
	}
	inst := &session.Instance{Tool: "claude", ProjectPath: t.TempDir(), ExtraArgs: []string{"--add-dir", "/elsewhere"}}
	if err := applyCLIReadOnly(inst, true, nil, ""); err != nil {
		t.Errorf("--add-dir, which only reads: %v", err)
	}
	file := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"missing": filepath.Join(t.TempDir(), "gone"), "a file": file} {
		inst := &session.Instance{Tool: "claude", ProjectPath: t.TempDir()}
		if err := applyCLIReadOnly(inst, true, []string{dir}, ""); err == nil || !strings.Contains(err.Error(), "--read-dir") {
			t.Errorf("%s: %v", name, err)
		}
	}
	odd := filepath.Join(t.TempDir(), "a,b")
	if err := os.Mkdir(odd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := applyCLIReadOnly(&session.Instance{Tool: "claude", ProjectPath: odd}, true, nil, ""); err == nil || !strings.Contains(err.Error(), odd) {
		t.Errorf("a directory no rule can name: %v", err)
	}
	// A relative directory is read from the current one.
	t.Chdir(t.TempDir())
	if err := os.Mkdir("docs", 0o755); err != nil {
		t.Fatal(err)
	}
	inst = &session.Instance{Tool: "claude", ProjectPath: t.TempDir()}
	if err := applyCLIReadOnly(inst, true, []string{"docs"}, ""); err != nil {
		t.Fatal(err)
	}
	if got := inst.GetClaudeOptions().ReadDirs; len(got) != 1 || !filepath.IsAbs(got[0]) || filepath.Base(got[0]) != "docs" {
		t.Errorf("read dirs %q", got)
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
	fs = flag.NewFlagSet("launch", flag.ContinueOnError)
	readOnly = fs.Bool("read-only", false, "")
	fs.Func("read-dir", "", func(string) error { return nil })
	if err := fs.Parse([]string{"--read-dir", "/docs"}); err != nil {
		t.Fatal(err)
	}
	if err := readOnlyConflict(fs, *readOnly); err == nil || !strings.Contains(err.Error(), "--read-dir") {
		t.Errorf("--read-dir without --read-only: %v", err)
	}
}

// The launch a workflow runs for a read-only step parses as launch flags,
// with --read-only on.
func TestWorkflowReadOnlyLaunchParses(t *testing.T) {
	for tool, wantSkip := range map[string]string{"claude": "false", "codex": ""} {
		var fs *flag.FlagSet
		handleLaunchCommand("_test", nil, func(f *flag.FlagSet) { fs = f })
		args := workflow.LaunchArgs(workflow.LaunchSpec{Title: "step", Path: t.TempDir(), Tool: tool, Parent: "lead-id",
			Model: "m", MessageFile: "prompt.md", ReadOnly: true, ReadDirs: []string{"/docs", "/w/research"}})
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
		var dirs []string
		for i, a := range args {
			if a == "--read-dir" {
				dirs = append(dirs, args[i+1])
			}
		}
		if want := map[string][]string{"claude": {"/docs", "/w/research"}}[tool]; !slices.Equal(dirs, want) {
			t.Errorf("%s: read dirs %q, want %q", tool, dirs, want)
		}
		if err := readOnlyConflict(fs, true); err != nil {
			t.Errorf("%s: %v", tool, err)
		}
	}
}

// A read-only session runs its command under a wrapper only when the
// wrapper keeps that command ({command}) and passes no bypass of its own.
func TestApplyCLIReadOnly_AWrapperKeepsTheCommand(t *testing.T) {
	for _, c := range []struct {
		tool, wrapper, refusal string
	}{
		{"claude", "nice -n 5 {command}", ""},
		{"codex", "nice {command}", ""},
		{"claude", "my-sandbox --run", "{command}"},
		{"codex", "codex --yolo", "{command}"},
		{"claude", "{command} --dangerously-skip-permissions", "--dangerously-skip-permissions"},
		{"claude", "{command} --permission-mode=bypassPermissions", "--permission-mode"},
		{"codex", "{command} --yolo", "--yolo"},
	} {
		inst := &session.Instance{Tool: c.tool, ProjectPath: t.TempDir(), Wrapper: c.wrapper}
		err := applyCLIReadOnly(inst, true, nil, "")
		switch {
		case c.refusal == "" && err != nil:
			t.Errorf("%s under %q: %v", c.tool, c.wrapper, err)
		case c.refusal != "" && (err == nil || !strings.Contains(err.Error(), c.refusal)):
			t.Errorf("%s under %q: %v, want a refusal naming %s", c.tool, c.wrapper, err, c.refusal)
		}
	}
}

// A step under a lead starts in the group the workflow was created in,
// wherever the lead is now; without a group it inherits the lead's.
func TestWorkflowLaunchArgs_AStepStartsInTheWorkflowsGroup(t *testing.T) {
	var fs *flag.FlagSet
	handleLaunchCommand("_test", nil, func(f *flag.FlagSet) { fs = f })
	args := workflow.LaunchArgs(workflow.LaunchSpec{Title: "step", Path: t.TempDir(), Tool: "claude", Parent: "lead-id", Group: "research/team",
		ReadOnly: true})
	if err := fs.Parse(normalizeCreationArgs(fs, args[1:])); err != nil {
		t.Fatal(err)
	}
	if f := fs.Lookup("g"); f == nil || f.Value.String() != "research/team" || slices.Contains(args, "--inherit-group") {
		t.Errorf("args %v", args)
	}
	if !slices.Contains(args, "--parent") || !slices.Contains(args, "--no-parent-dir") {
		t.Errorf("the step is no longer the lead's child: %v", args)
	}
	// launch places the step in the -g group, not the lead's: an explicit
	// group outranks the parent's.
	if inherit := shouldInheritParentGroup(true, false, func() bool { return true }); inherit {
		t.Error("an explicit group still inherits the parent's")
	}
	if got := resolveGroupSelection("research/team", "cwd-group", "lead-moved-here", true, false); got != "research/team" {
		t.Errorf("launch places the step in %q", got)
	}
	// A research step starts on this machine, without a sandbox, a remote
	// host or a wrapper of the launch's own.
	for _, f := range []string{"sandbox", "sandbox-image", "ssh", "wrapper"} {
		if fl := fs.Lookup(f); fl != nil && fl.Value.String() != fl.DefValue {
			t.Errorf("--%s=%s", f, fl.Value.String())
		}
	}
	inherit := workflow.LaunchArgs(workflow.LaunchSpec{Title: "step", Path: t.TempDir(), Tool: "claude", Parent: "lead-id"})
	if !slices.Contains(inherit, "--inherit-group") || slices.Contains(inherit, "-g") {
		t.Errorf("without a group: %v", inherit)
	}
}

// --sandbox-spec gives a read-only Codex session the profile of the file;
// any other tool, and a file that does not say one, is refused.
func TestApplyCLIReadOnly_SandboxSpec(t *testing.T) {
	spec := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(spec, []byte(`{"hide": ["/data/plan"], "server": ["agent-deck"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	inst := &session.Instance{Tool: "codex", ProjectPath: t.TempDir()}
	if err := applyCLIReadOnly(inst, true, nil, spec); err != nil {
		t.Fatal(err)
	}
	if o := inst.GetCodexOptions(); o == nil || o.Profile == nil || len(o.Profile.Hide) != 1 || o.Profile.Network || !inst.ReadOnly() {
		t.Errorf("options %+v", o)
	}
	if err := applyCLIReadOnly(&session.Instance{Tool: "claude", ProjectPath: t.TempDir()}, true, nil, spec); err == nil || !strings.Contains(err.Error(), "--sandbox-spec") {
		t.Errorf("claude: %v", err)
	}
	if err := applyCLIReadOnly(&session.Instance{Tool: "codex", ProjectPath: t.TempDir()}, true, nil, spec+".gone"); err == nil {
		t.Error("a missing file passes")
	}
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	fs.String("sandbox-spec", "", "")
	if err := fs.Parse([]string{"--sandbox-spec", spec}); err != nil {
		t.Fatal(err)
	}
	if err := readOnlyConflict(fs, false); err == nil || !strings.Contains(err.Error(), "--read-only") {
		t.Errorf("without --read-only: %v", err)
	}
}
