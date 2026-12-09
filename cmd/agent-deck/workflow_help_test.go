package main

import (
	"regexp"
	"testing"
)

// An agent asked to start a workflow reads `agent-deck --help` first; the
// command has to be there, or it falls back to loose sessions.
func TestMainHelpListsWorkflow(t *testing.T) {
	stdout, stderr, _ := runAgentDeck(t, t.TempDir(), "--help")
	if !regexp.MustCompile(`(?m)^  workflow\s+\S`).MatchString(stdout + stderr) {
		t.Fatalf("agent-deck --help does not list the workflow command:\n%s%s", stdout, stderr)
	}
}
