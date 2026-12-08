package main

import (
	"flag"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// A role launched by the controller must never inherit the controller's own
// account: with no account assigned it gets the tool's configured default.
func TestWorkflowChildEnv_DropsControllerIdentity(t *testing.T) {
	for _, kv := range []string{"AGENTDECK_ACCOUNT=personal", "CLAUDE_CONFIG_DIR=/x/personal",
		"CLAUDE_SECURESTORAGE_CONFIG_DIR=/x/personal", "CODEX_HOME=/x/codex", "AGENTDECK_INSTANCE_ID=abc"} {
		name, value, _ := strings.Cut(kv, "=")
		t.Setenv(name, value)
	}
	t.Setenv("WORKFLOW_KEEP_ME", "1")
	env := workflow.ChildEnv()
	kept := false
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "AGENTDECK_ACCOUNT", "CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR", "CODEX_HOME", "AGENTDECK_INSTANCE_ID":
			t.Errorf("child env keeps %s", kv)
		case "WORKFLOW_KEEP_ME":
			kept = true
		}
	}
	if !kept {
		t.Error("child env dropped an unrelated variable")
	}
}

func TestParseAssignment(t *testing.T) {
	cases := []struct {
		in, tool, account, model, effort string
		bad                              bool
	}{
		{in: "claude:personal", tool: "claude", account: "personal"},
		{in: "codex::gpt-6.2-sol:xhigh", tool: "codex", model: "gpt-6.2-sol", effort: "xhigh"},
		{in: "claude", tool: "claude"},
		{in: "", bad: true},
		{in: ":personal", bad: true},
	}
	for _, c := range cases {
		a, err := parseAssignment(c.in)
		if (err != nil) != c.bad {
			t.Errorf("%q: err %v", c.in, err)
			continue
		}
		if !c.bad && (a.Tool != c.tool || a.Account != c.account || a.Model != c.model || a.Effort != c.effort) {
			t.Errorf("%q parsed as %+v", c.in, a)
		}
	}
}

func TestLastJSONObject(t *testing.T) {
	out := "Starting...\nwaiting for agent\n{\n  \"success\": true,\n  \"id\": \"x1\",\n  \"nested\": {\"a\": 1}\n}\n"
	if got := string(workflow.LastJSONObject([]byte(out))); !strings.Contains(got, `"id": "x1"`) || !strings.HasPrefix(got, "{") {
		t.Fatalf("got %q", got)
	}
	if got := string(workflow.LastJSONObject([]byte(`{"a":1}`))); got != `{"a":1}` {
		t.Fatalf("single line: %q", got)
	}
}

// A flag after the workflow id keeps its value: "retry <id> --step <a>"
// must not hand the id to --step.
func TestWorkflowArgsKeepFlagValuesAfterTheID(t *testing.T) {
	for _, args := range [][]string{
		{"wf1", "--step", "wf1-03", "--json"},
		{"--step", "wf1-03", "wf1", "--json"},
		{"wf1", "--step=wf1-03", "--json"},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		step := fs.String("step", "", "")
		jsonOut := fs.Bool("json", false, "")
		if err := fs.Parse(reorderPositionalLast(fs, args)); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if *step != "wf1-03" || !*jsonOut || fs.NArg() != 1 || fs.Arg(0) != "wf1" {
			t.Fatalf("%v: step %q json %v args %v", args, *step, *jsonOut, fs.Args())
		}
	}
}
