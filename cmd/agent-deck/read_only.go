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

// readOnlyConflict refuses --read-only together with a flag that turns a
// bypass of the tool's checks on.
func readOnlyConflict(fs *flag.FlagSet, readOnly bool) error {
	if !readOnly {
		var err error
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "read-dir" || f.Name == "sandbox-spec" {
				err = fmt.Errorf("--%s needs --read-only", f.Name)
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
// workspace-write sandbox, or under the narrower permission profile in
// the file sandboxSpec, and never asks for more. Other tools have no such
// mode. A wrapper, the session's or its tool's, must keep the
// command as {command} and pass no bypass, or the session does not start.
func applyCLIReadOnly(inst *session.Instance, readOnly bool, readDirs []string, sandboxSpec string) error {
	if inst == nil || !readOnly {
		return nil
	}
	if sandboxSpec != "" && !session.IsCodexCompatible(inst.Tool) {
		return fmt.Errorf("--sandbox-spec works with Codex sessions (tool is %q)", inst.Tool)
	}
	if f := readOnlyBypass(inst); f != "" {
		return fmt.Errorf("--read-only cannot hold: the session's command or extra arguments pass %s", f)
	}
	wrapper := inst.Wrapper
	if def := session.GetToolDef(inst.Tool); wrapper == "" && def != nil {
		wrapper = def.Wrapper
	}
	if err := session.ReadOnlyWrapperProblem(inst.Tool, wrapper); err != nil {
		return fmt.Errorf("--read-only cannot hold: %w", err)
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
		if sandboxSpec != "" {
			profile, err := session.ReadCodexProfile(sandboxSpec)
			if err != nil {
				return fmt.Errorf("--sandbox-spec: %w", err)
			}
			words := append(strings.Fields(session.GetCodexCommand()), strings.Fields(inst.Wrapper)...)
			if f := session.CodexProfileBypass(words); f != "" {
				return fmt.Errorf("--sandbox-spec cannot hold: the configured Codex command or wrapper passes %s", f)
			}
			opts.Profile = profile
		}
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
	switch {
	case session.IsClaudeCompatible(inst.Tool):
		words = append(words, strings.Fields(session.GetClaudeCommandForInstance(inst))...)
		words = append(words, inst.ExtraArgs...)
	case session.IsCodexCompatible(inst.Tool):
		words = append(words, strings.Fields(session.GetCodexCommand())...)
	}
	return session.ReadOnlyBypassFlag(inst.Tool, words)
}
