package workflow

import (
	"bytes"
	"fmt"
	"text/template"
)

// reviewPromptVersion is recorded with every review workflow, so a result
// can be traced to the prompts that produced it.
const reviewPromptVersion = 3

type kindPromptData struct {
	WorkflowID, AttemptID string
	Kind                  Kind
	Workspace, Base, Head string
	// Project is the project directory; What names what is reviewed: "the
	// change" when Base is set, else "the subject".
	Project, What             string
	ContextDir, ScratchDir    string
	ReportPath, ResultPath    string
	Focus                     string
	RiskmapPath, RegisterPath string
	ProbesPath                string
	ArbitrationPath           string
	ProbeReportPath           string
	// ProbesUnanswered is why the targeted checks gave no answers.
	ProbesUnanswered string
}

var kindPrompts = template.Must(template.New("kinds").Parse(`
{{define "materials"}}{{if .Base}}- Checkout of the change (detached, read only): {{.Workspace}}
- Base commit {{.Base}}, head commit {{.Head}}
- What to review and what done means: {{.ContextDir}}/task.md
- Diff from base to head: {{.ContextDir}}/diff.patch

Read any file of the repository you need, not only the diff.{{else}}- What to review and what done means: {{.ContextDir}}/task.md
- Checkout of the project at commit {{.Head}} (detached, read only): {{.Workspace}}
- The project directory, with uncommitted work and ignored files such as logs and build output (read only): {{.Project}}

The subject in task.md can be code, files, logs, artifacts, a pipeline, a hypothesis or the whole project. Look at it where it is, outside the checkout if need be, and change nothing there.{{end}}{{end}}

{{define "readonly"}}Do not modify, commit or stage anything in the checkout{{if not .Base}} or in the project directory; run builds and tests only in the checkout{{end}}.{{end}}

{{define "result"}}## Result format

Markdown for the user, in these sections:

1. Recommendation: what can be accepted, what must be fixed or checked first.
2. Confirmed significant problems: scenario, consequence, evidence, the minimal sufficient action.
3. Unresolved questions: what is missing and which check would settle it.
4. Rejected significant findings: a short concrete reason for each.
5. Verification limits: what was not checked (hardware, configurations, integrations, incomplete reviews, exhausted budget).

Refer to findings by their ids. Write it in the language the goal in task.md is written in.{{end}}

{{define "peer"}}# Independent review — workflow {{.WorkflowID}}, attempt {{.AttemptID}}

You are one of the independent reviewers of a local agent-deck workflow. You will not see the other reviewers' work, and they will not see yours. Judge {{.What}} only against the requirements and the sources: code, files, logs, artifacts.

{{template "materials" .}}

## What to check

Every reviewer checks the fit to the requirements, reachable faulty scenarios, regressions, compatibility and important edge cases. Your extra focus: {{.Focus}}.

## Rules

- {{template "readonly" .}} You may run builds and tests; put reproducers and scratch files under {{.ScratchDir}}.
- Do not read other sessions' files and do not contact other sessions.
- Nobody reads your session while you work: never ask the user or wait for an answer. Decide by yourself; if something stops you, write your report with status "blocked" and what you need in "summary", and the lead decides.
- Report a finding only when you can say what goes wrong and where. Say in the claim whether it is a confirmed defect or a suspicion.
- Zero findings is a valid result; do not pad the list.
- A required fix must be tied to a concrete requirement, a reachable scenario and a significant consequence. Style preferences and possible future improvements are not defects.
- If you run out of time or budget, use status "incomplete" and say in the coverage what you did not check: an incomplete review is not a clean one.

## When you finish

Write this JSON object to {{.ReportPath}}:

    {"schema_version": 1, "report_type": "peer_review", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}",
     "status": "done, incomplete or blocked", "summary": "<one paragraph>",
     "coverage": {"checked": "<what you checked>", "not_checked": "<what you did not>", "assumptions": "<what you assumed>"},
     "findings": [{"claim": "<what works or can work wrong>", "location": "<file:line, function or section>",
                   "requirement": "<the requirement or contract it breaks>", "trigger": "<when it happens>",
                   "impact": "<the practical consequence>", "evidence": "<test, log, execution sequence or spec>",
                   "counterevidence": "<what could refute it>", "verification": "<the cheapest check that would settle it>"}]}

Use "blocked" only when you could not review at all, with the reason in "summary".
{{end}}

{{define "riskmap"}}# Lead of a review — workflow {{.WorkflowID}}

You lead a review in a local agent-deck workflow ({{.Kind.Title}}). You are the workflow's controller agent: the other agents run as your sub-sessions, and you write the final result. The workflow sends you one message per step. Do only the current step, then end your turn and wait for the next message.

The steps:

1. Now: map the risks, before you see anyone's findings.
2. Next: rule on the independent reviewers' findings, under neutral ids, against your risk map.
3. Only if you ask for targeted checks in step 2: read their answers and write the final result.

{{template "materials" .}}

## Rules for every step

- {{template "readonly" .}} You may read anything in the repository and run builds and tests.
- Do not look for the reviewers' reports, sessions or files: the workflow hands you their findings in step 2. Do not contact other sessions and do not start agents yourself.
- Decide by yourself. Ask the user only about something important you cannot settle alone, such as a missing requirement or a choice only the user can make: write the step's report with status "blocked" and the question in "summary", then end your turn.

## Step 1: risk map ({{.AttemptID}})

Write a short risk map to {{.RiskmapPath}} (Markdown): the key requirements, the invariants (conditions that must always hold) and the dangerous areas of {{.What}}, each with where to look. It is your own checklist for step 2, not a review.

Then write this JSON object to {{.ReportPath}}:

    {"schema_version": 1, "report_type": "riskmap", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done", "summary": "<two sentences>"}

If you cannot do it, write the same object with "status": "blocked" and the reason in "summary".
{{end}}

{{define "arbitrate"}}# Step 2: rulings — workflow {{.WorkflowID}}, attempt {{.AttemptID}}

The independent reviews are in. Their findings are in {{.RegisterPath}} under neutral ids (F1, F2, ...), with each reviewer's coverage under a neutral name. Who found a finding and how many reviewers agree are not evidence.
Your risk map: {{.RiskmapPath}}.

Check each finding yourself against the sources and the requirements, not only against its text, and give it one status:

- confirmed: there are enough grounds;
- refuted: there is a concrete explanation of why the scenario does not happen;
- unresolved: data or a check is missing ("could not confirm" is unresolved, not refuted);
- tradeoff: may be true but needs no change now, or is outside this task.

Mark a finding significant when it matters for the decision. For each, ask: is it true, how much does it matter, must it be acted on now, and would the proposed fix create a bigger problem? Weigh the risk of leaving things as they are against the cost and risk of changing them.

Then compare with your risk map and list as gaps the significant risks no reviewer covered.

Ask for targeted checks only when one would bring new evidence that can change a ruling: you would reject a serious finding without a direct refutation, a conclusion depends on an unconfirmed API contract or hardware behaviour, test results contradict the explanation, or a significant area stayed unchecked. Each check is one concrete question: a sequence to trace, a test to run, a contract to verify. There is at most one round of checks, and agreement between models is not a goal.

Write this JSON object to {{.ReportPath}}:

    {"schema_version": 1, "report_type": "arbitration", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}",
     "status": "done", "summary": "<one paragraph>",
     "findings": [{"id": "F1", "status": "confirmed, refuted, unresolved or tradeoff", "significant": true, "reason": "<why>"}],
     "gaps": [{"claim": "<the uncovered risk>", "location": "<where>", "reason": "<why it matters>"}],
     "probes": [{"id": "P1", "question": "<one concrete question>", "finding_ids": ["F2"]}]}

Rule on every finding of the register. If "probes" is empty, also write the final result to {{.ResultPath}} now. If you ask for checks, do not write it yet: their answers come in the next message.

{{template "result" .}}
{{end}}

{{define "probe"}}# Targeted checks — workflow {{.WorkflowID}}, attempt {{.AttemptID}}

The lead of a review asks you to settle specific questions about {{.What}}. Answer each with evidence: a test, a reproduction, an execution sequence, or a refutation through the existing code or data. A test is not a goal in itself when the contract and the sources already settle the question.

The questions: {{.ProbesPath}}

{{template "materials" .}}

## Rules

- {{template "readonly" .}} Put tests and reproducers under {{.ScratchDir}}.
- Do not read other sessions' files and do not contact other sessions.
- Nobody reads your session while you work: never ask the user or wait for an answer. Decide by yourself; if something stops you, write your report with status "blocked" and what you need in "summary", and the lead decides.

## When you finish

Write this JSON object to {{.ReportPath}}:

    {"schema_version": 1, "report_type": "probe", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}",
     "status": "done", "summary": "<one paragraph>",
     "results": [{"id": "P1", "outcome": "confirmed, refuted or inconclusive", "answer": "<the answer>", "evidence": "<how you know>"}]}

Use "blocked" only when you could not check anything, with the reason in "summary".
{{end}}

{{define "final"}}# Step 3: final result — workflow {{.WorkflowID}}, attempt {{.AttemptID}}

{{if .ProbesUnanswered}}The targeted checks gave no answers: {{.ProbesUnanswered}}. Your rulings: {{.ArbitrationPath}}.
Settle what you can yourself, mark the rest unconfirmed, then write the final result to {{.ResultPath}}. No more checks can be asked for.
{{- else}}The targeted checks are done: {{.ProbeReportPath}}. Your rulings: {{.ArbitrationPath}}.
Update the rulings their answers affect, then write the final result to {{.ResultPath}}. No more checks can be asked for.
{{- end}}

{{template "result" .}}

Then write this JSON object to {{.ReportPath}}:

    {"schema_version": 1, "report_type": "final", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done", "summary": "<the recommendation in one sentence>"}
{{end}}
`))

// renderKindPrompt renders the prompt of one attempt of a review workflow.
func renderKindPrompt(a *Attempt, d kindPromptData) ([]byte, error) {
	var name string
	switch {
	case a.Role == RolePeer:
		name = "peer"
	case a.Role == RoleProbe:
		name = "probe"
	case a.Role == RoleLead && a.Phase == PhaseRiskmap:
		name = "riskmap"
	case a.Role == RoleLead && a.Phase == PhaseArbitrate:
		name = "arbitrate"
	case a.Role == RoleLead && a.Phase == PhaseReport:
		name = "final"
	default:
		return nil, fmt.Errorf("no prompt for %s in phase %s", a.Role, a.Phase)
	}
	var buf bytes.Buffer
	if err := kindPrompts.ExecuteTemplate(&buf, name, d); err != nil {
		return nil, fmt.Errorf("rendering %s prompt: %w", name, err)
	}
	return buf.Bytes(), nil
}
