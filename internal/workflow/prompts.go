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
	PlanPath                                  string // the planner's plan, when there is one
	Lead                                      bool   // the implementer is the workflow's lead
	Focus                                     string // what the reviewer looks at first
}

var codePrompt = template.Must(template.New("code").Parse(`# Implementer task — workflow {{.WorkflowID}}, attempt {{.AttemptID}}

You are the implementer in a local agent-deck workflow. Work only in this git checkout:

    {{.Workspace}}

It is on branch {{.Branch}}, which started from {{.Base}}.
{{if .Lead}}
You are the lead of this workflow: this session is its controller agent. The workflow runs the checks and an independent review in sub-sessions of yours, and when something must change it sends you a fix request as a new message here. Do not contact those sessions and do not start agents yourself.
{{end}}
## Goal

{{.Goal}}

## Done when

{{.DoneWhen}}
{{if .PlanPath}}
## Plan

A planner wrote a plan for this change: {{.PlanPath}}

Follow it unless it is wrong for the code you find; if you deviate, say where and why in your report summary.
{{end}}{{if .FixCause}}
## This is a fix attempt

{{.FixCause}}

Read {{.FixEvidence}} and fix every blocking item. Explain in your report what you changed for each.
{{end}}
## Rules

- Commit your work on branch {{.Branch}} with git commit. Leave no uncommitted changes when you finish.
- Do not push, merge, rebase onto another branch, switch branches or touch other worktrees.
- Change nothing outside this checkout except the report file below.
- The workflow runs the build and the tests itself after you finish; your own runs are welcome but are not evidence.
- Decide by yourself; nobody answers questions in your session. Stop only for something important you cannot settle alone, such as a missing requirement or a choice only the user can make: then write the report below with status "blocked" and the question in "summary".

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
{{- if .PlanPath}}
- The planner's design, for context only (the requirements prevail): {{.PlanPath}}
{{- end}}

## Rules

- Do not modify, commit or stage anything in the checkout. You may read code and run builds or tests.
- If you need a reproducer, put it under {{.ScratchDir}} and name it in the finding's evidence.
- Report a finding only with its location, the condition that triggers it, the expected and the actual behaviour, and your evidence. Keep confirmed defects, suspicions and recommendations apart.
- Mark a finding "blocking" only when the candidate must not be accepted with it.
- Never ask in your session or wait for an answer: nobody reads it while you work. Review what you can and say in the summary what you could not check.
{{- if .Focus}}
- Look first at {{.Focus}}; the rest of the change still counts.
{{- end}}

## When you finish

Write this JSON object to {{.ReportPath}}:

    {"schema_version": 1, "report_type": "review", "workflow_id": "{{.WorkflowID}}", "task_id": "{{.TaskID}}", "attempt_id": "{{.AttemptID}}", "snapshot_id": "{{.SnapshotID}}",
     "verdict": "pass or changes_requested", "summary": "<one paragraph>",
     "findings": [{"id": "F1", "severity": "blocking or non_blocking", "kind": "confirmed_defect, suspicion or recommendation",
                   "file": "path", "line": 1, "condition": "...", "expected": "...", "actual": "...", "evidence": "...", "summary": "..."}]}

Use "verdict": "pass" only when there is no blocking finding. An empty "findings" list is fine.
`))

var thinkPrompt = template.Must(template.New("think").Parse(`# Planning task — workflow {{.WorkflowID}}, attempt {{.AttemptID}}

You are the planner in a local agent-deck workflow. Another agent will implement the change after you, in its own checkout, following your plan. You do not implement anything.

- Checkout of the base commit {{.Base}} (detached, read only): {{.Workspace}}

## Goal

{{.Goal}}

## Done when

{{.DoneWhen}}

## Rules

- Do not modify, commit or stage anything in the checkout. Read code, history and docs as much as you need.
- Write the plan for the implementer: which files and functions change and how, the order of steps, the tests to add (and which must fail before the change), the risks and what must not change.
- Say what you could not determine instead of guessing.
- Never ask in your session or wait for an answer: nobody reads it while you work.

## When you finish

Write the plan as Markdown to {{.PlanPath}}, then write this JSON object to {{.ReportPath}}:

    {"schema_version": 1, "report_type": "plan", "workflow_id": "{{.WorkflowID}}", "task_id": "{{.TaskID}}", "attempt_id": "{{.AttemptID}}", "status": "done", "summary": "<the plan in two or three sentences>"}

If the goal cannot be planned (contradictory, missing information), write the same object with "status": "blocked" and the reason in "summary".
`))

// RenderPrompt renders the prompt of an agent role.
func RenderPrompt(role Role, d PromptData) ([]byte, error) {
	var t *template.Template
	switch role {
	case RoleCode:
		t = codePrompt
	case RoleReview:
		t = reviewPrompt
	case RoleThink:
		t = thinkPrompt
	default:
		return nil, fmt.Errorf("no prompt for role %s", role)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, d); err != nil {
		return nil, fmt.Errorf("rendering %s prompt: %w", role, err)
	}
	return buf.Bytes(), nil
}
