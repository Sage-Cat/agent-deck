package main

import (
	"flag"
	"slices"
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

// Nor does it inherit an API credential of the controller: it would bill
// another account, and no launch setting the workflow recorded names it.
func TestWorkflowChildEnv_DropsCredentials(t *testing.T) {
	credentials := []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
		"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN"}
	for _, name := range credentials {
		t.Setenv(name, "sk-test")
	}
	for _, kv := range workflow.ChildEnv() {
		if name, _, _ := strings.Cut(kv, "="); slices.Contains(credentials, name) {
			t.Errorf("child env keeps %s", name)
		}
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

func TestWorkflowWritingFlags(t *testing.T) {
	mats, err := writingInputs(workflow.KindWriting, "paper/main.tex", "rules.md", stringList{"a.md, b.md", "", " c.csv ,"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(mats, "|"); got != "a.md|b.md|c.csv" {
		t.Errorf("materials = %q, want a.md|b.md|c.csv", got)
	}
	if mats, err := writingInputs(workflow.KindWriting, "paper/main.tex", "", nil); err != nil || len(mats) != 0 {
		t.Errorf("no materials: %v, %v", mats, err)
	}
	for _, kind := range []string{workflow.KindReview, workflow.KindCode, "feature"} {
		if _, err := writingInputs(kind, "x", "rules.md", nil); err == nil || !strings.Contains(err.Error(), "--kind scientific-writing") {
			t.Errorf("%s with --rules: err = %v, want one naming scientific-writing", kind, err)
		}
		if _, err := writingInputs(kind, "x", "", stringList{"m"}); err == nil || !strings.Contains(err.Error(), "--kind scientific-writing") {
			t.Errorf("%s with --materials: err = %v", kind, err)
		}
		if _, err := writingInputs(kind, "x", "", nil); err != nil {
			t.Errorf("%s without writing flags: %v", kind, err)
		}
	}
	if _, err := writingInputs(workflow.KindWriting, " ", "", nil); err == nil || !strings.Contains(err.Error(), "--target") {
		t.Errorf("writing without --target: err = %v, want one naming --target", err)
	}
}

func TestWorkflowWritingSummary(t *testing.T) {
	for in, want := range map[string]string{
		"completed": "completed", "evidence_gaps: 3 claims lack a source": "evidence_gaps",
		"rule_conflict two rules disagree": "rule_conflict", "": "",
	} {
		if got := writingSummary(in); got != want {
			t.Errorf("writingSummary(%q) = %q, want %q", in, got, want)
		}
	}
}
