package main

import (
	"regexp"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// An agent asked to start a workflow reads `agent-deck --help` first; the
// command has to be there, or it falls back to loose sessions.
func TestMainHelpListsWorkflow(t *testing.T) {
	stdout, stderr, _ := runAgentDeck(t, t.TempDir(), "--help")
	if !regexp.MustCompile(`(?m)^  workflow\s+\S`).MatchString(stdout + stderr) {
		t.Fatalf("agent-deck --help does not list the workflow command:\n%s%s", stdout, stderr)
	}
}

// A workflow's lead goes to --group, else to the group of the session that
// runs the command, else to the repository's group ("").
func TestWorkflowGroupPrefersTheFlagThenTheCaller(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	if got := workflowGroup("_test", " prpl "); got != "prpl" {
		t.Errorf("--group prpl gave %q", got)
	}
	if got := workflowGroup("_test", ""); got != "" {
		t.Errorf("outside a session gave %q, want the repository's group", got)
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", "no-such-session")
	if got := workflowGroup("_test", ""); got != "" {
		t.Errorf("an unknown caller gave %q", got)
	}
	storage, err := session.NewStorageWithProfile("_test")
	if err != nil {
		t.Fatal(err)
	}
	caller := session.NewInstanceWithGroup("caller", home, "prpl")
	err = storage.SaveWithGroups([]*session.Instance{caller}, nil)
	_ = storage.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", caller.ID)
	if got := workflowGroup("_test", ""); got != "prpl" {
		t.Errorf("a caller in prpl gave %q", got)
	}
	if got := workflowGroup("_test", "other"); got != "other" {
		t.Errorf("--group other from a caller in prpl gave %q", got)
	}
}
