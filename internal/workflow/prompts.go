package workflow

import (
	"bytes"
	"fmt"
	"text/template"
)

// PromptData fills the role prompts.
type PromptData struct {
	WorkflowID, TaskID, AttemptID, SnapshotID string
	Goal, DoneWhen                            string
	Workspace, Branch, Base, Candidate        string
	ReportPath                                string
	ContextDir                                string
	ScratchDir                                string
	FixCause                                  string // why this is a fix attempt
	FixEvidence                               string // file with the findings or the failed checks
}

var codePrompt = template.Must(template.New("code").Parse(`# Implementer task — workflow {{.WorkflowID}}, attempt {{.AttemptID}}

You are the implementer in a local agent-deck workflow. Work only in this git checkout:

    {{.Workspace}}

It is on branch {{.Branch}}, which started from {{.Base}}.

## Goal

{{.Goal}}

## Done when

{{.DoneWhen}}
{{if .FixCause}}
## This is a fix attempt

{{.FixCause}}

Read {{.FixEvidence}} and fix every blocking item. Explain in your report what you changed for each.
{{end}}
## Rules

- Commit your work on branch {{.Branch}} with git commit. Leave no uncommitted changes when you finish.
- Do not push, merge, rebase onto another branch, switch branches or touch other worktrees.
- Change nothing outside this checkout except the report file below.
- The workflow runs the build and the tests itself after you finish; your own runs are welcome but are not evidence.

## When you finish

Write this JSON object to {{.ReportPath}} (the file is outside the checkout):

    {"schema_version": 1, "report_type": "implementation", "workflow_id": "{{.WorkflowID}}", "task_id": "{{.TaskID}}", "attempt_id": "{{.AttemptID}}", "status": "done", "summary": "<what you changed and why, one paragraph>"}

If you cannot finish, write the same object with "status": "blocked" and the blocker in "summary".
`))

var reviewPrompt = template.Must(template.New("review").Parse(`# Independent review — workflow {{.WorkflowID}}, attempt {{.AttemptID}}

You are an independent reviewer in a local agent-deck workflow. You have not seen the implementer's notes and must not look for them. Judge the change only against the requirements.

- Checkout of the candidate (detached, read only): {{.Workspace}}
- Base commit: {{.Base}}
- Candidate commit: {{.Candidate}}
- Requirements: {{.ContextDir}}/task.md
- Diff from base to candidate: {{.ContextDir}}/diff.patch
- Results of the checks the workflow ran itself: {{.ContextDir}}/verification.json

## Rules

- Do not modify, commit or stage anything in the checkout. You may read code and run builds or tests.
- If you need a reproducer, put it under {{.ScratchDir}} and name it in the finding's evidence.
- Report a finding only with its location, the condition that triggers it, the expected and the actual behaviour, and your evidence. Keep confirmed defects, suspicions and recommendations apart.
- Mark a finding "blocking" only when the candidate must not be accepted with it.

## When you finish

Write this JSON object to {{.ReportPath}}:

    {"schema_version": 1, "report_type": "review", "workflow_id": "{{.WorkflowID}}", "task_id": "{{.TaskID}}", "attempt_id": "{{.AttemptID}}", "snapshot_id": "{{.SnapshotID}}",
     "verdict": "pass or changes_requested", "summary": "<one paragraph>",
     "findings": [{"id": "F1", "severity": "blocking or non_blocking", "kind": "confirmed_defect, suspicion or recommendation",
                   "file": "path", "line": 1, "condition": "...", "expected": "...", "actual": "...", "evidence": "...", "summary": "..."}]}

Use "verdict": "pass" only when there is no blocking finding. An empty "findings" list is fine.
`))

// RenderPrompt renders the prompt of an agent role.
func RenderPrompt(role Role, d PromptData) ([]byte, error) {
	var t *template.Template
	switch role {
	case RoleCode:
		t = codePrompt
	case RoleReview:
		t = reviewPrompt
	default:
		return nil, fmt.Errorf("no prompt for role %s", role)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, d); err != nil {
		return nil, fmt.Errorf("rendering %s prompt: %w", role, err)
	}
	return buf.Bytes(), nil
}
