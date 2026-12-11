package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Flags that would undo --read-only when a custom command or an extra
// argument passes them to the tool: for Claude also those that bring back
// settings files (and their allow rules), more tools or more allow rules.
var (
	claudeBypassFlags = []string{"--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "--permission-mode",
		"--settings", "--setting-sources", "--tools", "--allowedTools", "--allowed-tools"}
	codexBypassFlags = []string{"--dangerously-bypass-approvals-and-sandbox", "--yolo", "--full-auto", "--approve-for-me",
		"--sandbox", "-s", "--ask-for-approval", "-a"}
)

// readOnlyConflict refuses --read-only together with a flag that turns a
// bypass of the tool's checks on.
func readOnlyConflict(fs *flag.FlagSet, readOnly bool) error {
	if !readOnly {
		var err error
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "read-dir" {
				err = fmt.Errorf("--read-dir needs --read-only")
			}
		})
		return err
	}
	for _, name := range []string{"skip-permissions", "auto-mode", "yolo", "auto"} {
		if f := fs.Lookup(name); f != nil && f.Value.String() == "true" {
			return fmt.Errorf("--read-only cannot be combined with --%s", name)
		}
	}
	return nil
}

// applyCLIReadOnly makes a new session read only: it drops every bypass
// the configuration gives new sessions and starts the tool in its own
// restricted mode, stored with the session so a restart keeps it. Claude
// runs --restricted, without the settings files and their allow rules,
// with only the reading, web and file-writing tools, in --permission-mode
// dontAsk: it reads its directory and readDirs, writes only in its
// directory and refuses everything else without asking. Codex runs in the
// workspace-write sandbox and never asks for more. Other tools have no
// such mode.
func applyCLIReadOnly(inst *session.Instance, readOnly bool, readDirs []string) error {
	if inst == nil || !readOnly {
		return nil
	}
	if f := readOnlyBypass(inst); f != "" {
		return fmt.Errorf("--read-only cannot hold: the session's command or extra arguments pass %s", f)
	}
	switch {
	case session.IsClaudeCompatible(inst.Tool):
		opts := inst.GetClaudeOptions()
		if opts == nil {
			cfg, _ := session.LoadUserConfig()
			opts = session.NewClaudeOptions(cfg)
		}
		if dir := inst.EffectiveWorkingDir(); !session.ClaudeEditRuleFits(dir) {
			return fmt.Errorf("--read-only cannot hold: no Claude tool rule can let it write in %q only", dir)
		}
		dirs, err := readOnlyDirs(readDirs)
		if err != nil {
			return err
		}
		opts.SkipPermissions, opts.AllowSkipPermissions, opts.AutoMode = false, false, false
		opts.Restricted, opts.PermissionMode, opts.ReadDirs = true, session.ClaudePermissionDontAsk, dirs
		opts.Tools, opts.AllowedTools = slices.Clone(session.ClaudeReadOnlyToolset), slices.Clone(session.ClaudeReadOnlyTools)
		return inst.SetClaudeOptions(opts)
	case session.IsCodexCompatible(inst.Tool):
		if cmd := strings.TrimSpace(inst.Command); inst.Tool == "codex" && cmd != "" && cmd != "codex" {
			return fmt.Errorf("--read-only needs -c codex: a custom Codex command %q runs as it is, without the sandbox", cmd)
		}
		opts := inst.GetCodexOptions()
		if opts == nil {
			opts = &session.CodexOptions{}
		}
		off := false
		opts.YoloMode, opts.Sandbox = &off, session.CodexSandboxWorkspaceWrite
		return inst.SetCodexOptions(opts)
	}
	return fmt.Errorf("--read-only works with Claude or Codex sessions (tool is %q)", inst.Tool)
}

// readOnlyDirs are the --read-dir directories, absolute.
func readOnlyDirs(dirs []string) ([]string, error) {
	var out []string
	for _, d := range dirs {
		abs, err := filepath.Abs(d)
		if err != nil {
			return nil, fmt.Errorf("--read-dir %q: %w", d, err)
		}
		if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("--read-dir %q is not a directory", d)
		}
		out = append(out, abs)
	}
	return out, nil
}

// readOnlyBypass returns a bypass flag the session's own command, its
// configured command or its extra arguments pass, or "".
func readOnlyBypass(inst *session.Instance) string {
	words := strings.Fields(inst.Command)
	var flags []string
	switch {
	case session.IsClaudeCompatible(inst.Tool):
		words = append(words, strings.Fields(session.GetClaudeCommandForInstance(inst))...)
		words = append(words, inst.ExtraArgs...)
		flags = claudeBypassFlags
	case session.IsCodexCompatible(inst.Tool):
		words = append(words, strings.Fields(session.GetCodexCommand())...)
		flags = codexBypassFlags
	}
	for _, w := range words {
		for _, f := range flags {
			if w == f || strings.HasPrefix(w, f+"=") {
				return f
			}
		}
	}
	return ""
}
