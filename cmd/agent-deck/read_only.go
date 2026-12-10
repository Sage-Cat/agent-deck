package main

import (
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Flags that would undo --read-only when a custom command or an extra
// argument passes them to the tool.
var (
	claudeBypassFlags = []string{"--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "--permission-mode"}
	codexBypassFlags  = []string{"--dangerously-bypass-approvals-and-sandbox", "--yolo", "--full-auto", "--approve-for-me",
		"--sandbox", "-s", "--ask-for-approval", "-a"}
)

// readOnlyConflict refuses --read-only together with a flag that turns a
// bypass of the tool's checks on.
func readOnlyConflict(fs *flag.FlagSet, readOnly bool) error {
	if !readOnly {
		return nil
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
// runs with --permission-mode acceptEdits (edits only in its working
// directories, asks before anything else) and runs only the reading and
// web tools without asking; Codex runs in the workspace-write sandbox with
// network access and never asks for more. Other tools have no such mode.
func applyCLIReadOnly(inst *session.Instance, readOnly bool) error {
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
		opts.SkipPermissions, opts.AllowSkipPermissions, opts.AutoMode = false, false, false
		opts.PermissionMode, opts.AllowedTools = session.ClaudePermissionAcceptEdits, slices.Clone(session.ClaudeReadOnlyTools)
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
