package session

import (
	"fmt"
	"strings"
)

// Flags that would undo a read-only session when its command, its
// configured command, its extra arguments or its wrapper pass them to the
// tool: for Claude also those that bring back settings files (and their
// allow rules), more tools or more allow rules.
var (
	claudeReadOnlyBypassFlags = []string{"--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "--permission-mode",
		"--settings", "--setting-sources", "--tools", "--allowedTools", "--allowed-tools"}
	codexReadOnlyBypassFlags = []string{"--dangerously-bypass-approvals-and-sandbox", "--yolo", "--full-auto", "--approve-for-me",
		"--sandbox", "-s", "--ask-for-approval", "-a"}
)

// ReadOnlyBypassFlag returns the first of words that would undo tool's
// read-only mode, or "".
func ReadOnlyBypassFlag(tool string, words []string) string {
	var flags []string
	switch {
	case IsClaudeCompatible(tool):
		flags = claudeReadOnlyBypassFlags
	case IsCodexCompatible(tool):
		flags = codexReadOnlyBypassFlags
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

// ReadOnly reports whether the session runs in its tool's restricted mode
// (launch --read-only): Claude --restricted, Codex in its sandbox.
func (i *Instance) ReadOnly() bool {
	switch {
	case i == nil:
		return false
	case IsClaudeCompatible(i.Tool):
		o := i.GetClaudeOptions()
		return o != nil && o.Restricted
	case IsCodexCompatible(i.Tool):
		o := i.GetCodexOptions()
		return o != nil && o.Sandbox != ""
	}
	return false
}

// ReadOnlyWrapperProblem says why a read-only session of tool cannot run
// under wrapper: one without {command} runs something else in its place,
// and one that passes a bypass flag undoes the restriction.
func ReadOnlyWrapperProblem(tool, wrapper string) error {
	if strings.TrimSpace(wrapper) == "" {
		return nil
	}
	if !strings.Contains(wrapper, wrapperPlaceholder) {
		return fmt.Errorf("a read-only session runs under a wrapper only when the wrapper runs its command ({command}); %q runs something else in its place", wrapper)
	}
	if f := ReadOnlyBypassFlag(tool, strings.Fields(wrapper)); f != "" {
		return fmt.Errorf("a read-only session cannot run under wrapper %q: it passes %s", wrapper, f)
	}
	return nil
}
