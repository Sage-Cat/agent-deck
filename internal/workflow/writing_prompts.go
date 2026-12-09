package workflow

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// writingPromptData is what a writing step's prompt names.
type writingPromptData struct {
	WorkflowID, AttemptID string
	Role                  Role
	Phase                 Phase
	Duty, Focus           string
	Workspace, Branch     string
	Project               string
	Manuscript            string // path in the repository
	Version               string // the commit the step starts from or judges
	WritingDir            string
	TaskPath              string
	BriefPath, RulesPath  string
	RulesOriginal         string // the user's rules file as given; "" when the goal states them
	RegistersPath         string // the lead's working copy, or the evidence builder's output
	RegistersVersion      string // the registers recorded with Version (read only)
	Materials             []string
	ArtifactsDir          string
	ScratchDir            string
	ReportPath            string
	PlanPath              string
	RegisterPath          string // what an integration decides on
	ChecksPath            string
	Revision              bool   // the integration answers a failed validation
	Correction            string // why the previous try of this step was sent back
	NotReviewed           []string
}

// writingPrompt writes the files a step reads besides the repository (the
// task, and for an integration or validation its register and checks) and
// returns what its prompt names.
func (c *Controller) writingPrompt(ctx context.Context, k Kind, w *Workflow, t *Task, spec TaskSpec, atts []*Attempt, a *Attempt) (writingPromptData, error) {
	dir := c.writingDir(w)
	scratch := filepath.Join(a.ArtifactsDir, "scratch")
	for _, p := range []string{dir, scratch} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return writingPromptData{}, fmt.Errorf("creating %s: %w", p, err)
		}
	}
	task := fmt.Sprintf("# Writing task\n\nProject: %s\nManuscript: %s (path in the repository; created when missing)\nBase commit: %s\n\n## Goal\n\n%s\n\n## Done when\n\n%s\n",
		w.RepoPath, spec.Manuscript, w.BaseCommit, w.Goal, orNone(w.DoneWhen))
	taskPath := filepath.Join(dir, "task.md")
	if err := atomicfile.WriteFileDurable(taskPath, []byte(task), 0o644); err != nil {
		return writingPromptData{}, fmt.Errorf("writing the task: %w", err)
	}
	slot := k.slotOf(a)
	d := writingPromptData{WorkflowID: w.ID, AttemptID: a.ID, Role: a.Role, Phase: a.Phase, Duty: slot.Duty, Focus: slot.Focus,
		Workspace: a.Workspace, Branch: a.Branch, Project: w.RepoPath, Manuscript: spec.Manuscript, Version: a.CandidateCommit,
		WritingDir: dir, TaskPath: taskPath, BriefPath: filepath.Join(dir, WritingBriefFile), RulesPath: filepath.Join(dir, WritingRulesFile),
		RegistersPath: filepath.Join(dir, WritingRegistersFile), RegistersVersion: filepath.Join(c.versionDir(w, a.CandidateCommit), WritingRegistersFile),
		Materials: spec.Materials, ArtifactsDir: a.ArtifactsDir, ScratchDir: scratch, ReportPath: filepath.Join(a.ArtifactsDir, ReportFile),
		PlanPath: filepath.Join(a.ArtifactsDir, "plan.md")}
	if spec.Rules != "" {
		d.RulesOriginal = filepath.Join(dir, rulesOriginalName(spec.Rules))
	}
	if len(d.Materials) == 0 {
		d.Materials = []string{w.RepoPath + " (the whole project)"}
	}
	if p := byID(atts, a.PrevAttemptID); p != nil {
		for _, prefix := range []string{sentBack, leadStuck} {
			if strings.HasPrefix(p.Reason, prefix) {
				d.Correction = strings.TrimPrefix(p.Reason, prefix)
			}
		}
	}
	switch {
	case a.Role == RoleEvidence:
		d.RegistersPath = filepath.Join(a.ArtifactsDir, WritingRegistersFile)
	case a.Role == RoleLead && a.Phase == PhaseIntegrate:
		reg, checks, err := c.buildWritingRegister(ctx, k, w, t, atts, a)
		if err != nil {
			return d, err
		}
		d.RegisterPath, d.ChecksPath = filepath.Join(a.ArtifactsDir, "register.json"), filepath.Join(a.ArtifactsDir, "checks.json")
		if err := writeJSONFile(d.RegisterPath, reg); err != nil {
			return d, err
		}
		if err := writeJSONFile(d.ChecksPath, checks); err != nil {
			return d, err
		}
		d.NotReviewed = reg.NotReviewed
		val := lastFinished(atts, RoleValidator, PhaseValidate)
		d.Revision = val != nil && val.CandidateCommit == a.CandidateCommit
	case a.Role == RoleValidator:
		checks, err := c.versionChecks(ctx, w, t, a.CandidateCommit)
		if err != nil {
			return d, err
		}
		d.ChecksPath = filepath.Join(a.ArtifactsDir, "checks.json")
		if err := writeJSONFile(d.ChecksPath, checks); err != nil {
			return d, err
		}
	}
	return d, nil
}

func renderWritingPrompt(d writingPromptData) ([]byte, error) {
	name := ""
	switch {
	case d.Role == RoleEvidence:
		name = "evidence"
	case d.Role == RolePeer:
		name = "review"
	case d.Role == RoleValidator:
		name = "validate"
	case d.Phase == PhaseIntake:
		name = "intake"
	case d.Phase == PhaseDraft:
		name = "draft"
	case d.Phase == PhaseIntegrate:
		name = "integrate"
	default:
		return nil, fmt.Errorf("no prompt for %s in phase %s", d.Role, d.Phase)
	}
	var b bytes.Buffer
	if err := writingPrompts.ExecuteTemplate(&b, name, d); err != nil {
		return nil, fmt.Errorf("rendering the %s prompt: %w", name, err)
	}
	return b.Bytes(), nil
}

var writingPrompts = template.Must(template.New("writing").Parse(`
{{define "standing"}}Your standing instructions (CLAUDE.md, AGENTS.md and the skills they name) apply, and where they conflict with this prompt they win. The rules of this text are the user's rules for this one text.{{end}}

{{define "policy"}}## Quality policy

- State every claim as strongly as its evidence allows, and no stronger: catch overclaiming (a result stated beyond its sample, conditions, baseline or significance; correlation as cause; "first", "novel", "proves" without support) and needless weakening of what the evidence does establish.
- Never invent a source, a citation, a number, a quotation, a result or a detail of a method. What the materials do not settle stays a gap, named as such.
- Severity (how much a problem matters: critical, major, minor) and confidence (how sure the evidence is: high, medium, low) are separate.{{end}}

{{define "inputs"}}- The task: {{.TaskPath}}
- The brief (document type, language, audience, aim, size, mode): {{.BriefPath}}
- The rules as the lead read them (ids, hard or soft, scope): {{.RulesPath}}{{if .RulesOriginal}}
- The user's rules as given: {{.RulesOriginal}}; where the two differ, the user's wording wins{{end}}
- The research materials (read where they are, change nothing):{{range .Materials}}
  - {{.}}{{end}}{{end}}

{{define "nobodyreads"}}Nobody reads your session while you work: never ask the user or wait for an answer. Decide by yourself; if something stops you, write your report with status "blocked" and say why in its summary.{{end}}

{{define "finding"}}Each finding: {"id": "F1", "location": "<section, paragraph or line>", "category": "<science, method, number, citation, novelty, overclaim, underclaim, clarity, coherence, terminology, repetition, rule or register>", "severity": "critical|major|minor", "claim_id": "<C id, if any>", "rule_id": "<rule id, if any>", "evidence": "<the passage, source locator or check that shows it>", "explanation": "<what is wrong and why it matters>", "proposed_change": "<the smallest change that fixes it>", "confidence": "high|medium|low"}{{end}}

{{define "correction"}}{{if .Correction}}
## Your previous try of this step was not accepted

{{.Correction}}

Fix this and write the report again for attempt {{.AttemptID}}.
{{end}}{{end}}

{{define "intake"}}# Writing workflow {{.WorkflowID}}, attempt {{.AttemptID}}: intake

You are the lead of a local agent-deck writing workflow: the architect and writer of the text, later the integrator of its reviews. Other agents build the evidence, review your text and validate it; you receive their work through this session.

{{template "standing" .}}

Decide by yourself. Ask the user only about something important you cannot settle alone, such as an input without which the text cannot be written: then write your report with status "blocked" and the question in its summary.
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- Your checkout, on branch {{.Branch}} at the base commit {{.Version}}: {{.Workspace}}; the manuscript is {{.Manuscript}} there (missing when the text is new)

## This step

Read the task, the manuscript if it exists, the rules and enough of the materials to know what the text needs. An evidence builder is cataloguing the sources and claims at the same time; do not write the text yet.

1. Write the brief to {{.BriefPath}}: {"doc_type": "...", "language": "...", "audience": "...", "topic": "...", "aim": "...", "size": "...", "mode": "new|edit"}. Take each from the task and the rules; where neither says, choose what the materials and the manuscript imply.
2. Write the rules to {{.RulesPath}}: {"schema_version": 1, "rules": [{"id": "...", "level": "hard|soft", "scope": "all|<section>|terms|...", "text": "...", "forbid": ["<Go regexp>"], "require": ["<Go regexp>"]}], "terms": [{"use": "...", "avoid": ["..."]}], "conflicts": [{"rules": ["..."], "issue": "...", "decision": "<what the user has to decide>"}]}. Keep the user's rule ids; number the others R1, R2, ... A rule the user states as a must is hard. Give forbid or require patterns only where a program can check the rule exactly; never weaken a hard rule. Record rules that cannot all hold, or a rule the evidence cannot satisfy, as a conflict.

## Report

Write {{.ReportPath}}: {"schema_version": 1, "report_type": "intake", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "summary": "...", "brief": <the brief>, "missing": ["<inputs the text needs and does not have>"]}
Write the report last, after the brief and the rules.{{end}}

{{define "evidence"}}# Writing workflow {{.WorkflowID}}, attempt {{.AttemptID}}: evidence

You build the evidence of a local agent-deck writing workflow: the registers every other agent works from. A lead writes the text from them; reviewers and a validator check the text against them and against the sources.

{{template "standing" .}}

{{template "nobodyreads" .}}

## Inputs

- The task: {{.TaskPath}}{{if .RulesOriginal}}
- The user's rules: {{.RulesOriginal}}{{end}}
- The research materials (read where they are, change nothing):{{range .Materials}}
  - {{.}}{{end}}
- A checkout of the project at {{.Version}} (read only): {{.Workspace}}; the manuscript, if it exists, is {{.Manuscript}} there

## This step

Write the registers to {{.RegistersPath}}:
{"schema_version": 1,
 "sources": [{"id": "S1", "kind": "paper|book|standard|dataset|experiment|file|web|other", "citation": "...", "key": "<bibliography key>", "origin": "<project file, DOI or URL>", "read": true, "note": "..."}],
 "claims": [{"id": "C1", "type": "own_result|literature|inference|interpretation|hypothesis", "statement": "...", "evidence": [{"source_id": "S1", "locator": "<page, section, table, file:line, run id>", "quote": "<the passage or value>", "supports": "full|partial|contradicts"}], "conditions": "<sample, setting, assumptions, baseline>", "limits": "...", "status": "verified|partial|unverified|contradicted|missing_source", "location": "<where the manuscript states it, or empty>"}],
 "links": [{"id": "L1", "aim": "...", "method": "...", "result": "...", "claims": ["C1"], "conclusion": "..."}],
 "gaps": ["<what the materials do not settle>"]}

- Register every significant claim the manuscript makes (with its location) and every result the materials support that the text will need.
- Read the relevant part of each source yourself and give an exact locator; set "read": false and say why in "note" when you could not. A claim is "verified" only when the passage you quote says it within its conditions; "partial" when it supports part of it or under narrower conditions; "unverified" when nobody could check; "missing_source" when nothing supports it.
- Numbers come with the record they come from (file and line, table, run id).
- Write nothing else: no edits in the checkout or the project.

{{template "policy" .}}

## Report

Write {{.ReportPath}} after the registers: {"schema_version": 1, "report_type": "evidence", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "summary": "<what was registered, what could not be read>"}{{end}}

{{define "leadregisters"}}The registers at {{.RegistersPath}} are your working copy. You may set a claim's location, reword a claim you reworded in the text, weaken a status, clear the location of a claim the text no longer makes (keep the claim itself), and add a claim the text makes as "unverified" or "missing_source". Only the evidence builder adds sources or evidence or raises a status: the workflow refuses a version whose registers do that, or that changes the rules at {{.RulesPath}}, which stay as the intake set them.{{end}}

{{define "commit"}}Commit the manuscript, and nothing else, on your branch {{.Branch}} in {{.Workspace}}, with a plain message saying what changed and no trailers. Leave the checkout clean. Never push, never touch another branch.{{end}}

{{define "draft"}}# Writing workflow {{.WorkflowID}}, attempt {{.AttemptID}}: draft
{{template "correction" .}}
The evidence is ready. Write the text.

## Inputs

{{template "inputs" .}}
- The registers (sources, claims, links, gaps): {{.RegistersPath}}
- Your checkout on branch {{.Branch}}: {{.Workspace}}; the manuscript is {{.Manuscript}}

## This step

1. Write the argument plan to {{.PlanPath}}: the aim, the structure, the point of each section, and which claims (by id) carry each point, from the aim through method and results to the conclusion.
2. Write the text in {{.Manuscript}}, or edit it when it exists: in the brief's language, for its audience and within its size, following the rules. Base every significant claim on the registers; cite sources as the manuscript does.
3. {{template "leadregisters" .}}
4. {{template "commit" .}}

{{template "policy" .}}

## Report

Write {{.ReportPath}} last: {"schema_version": 1, "report_type": "draft", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "summary": "...", "commit": "<the commit id of the version>"}{{end}}

{{define "review"}}# Writing workflow {{.WorkflowID}}, attempt {{.AttemptID}}: {{.Duty}} review

You are one of three independent reviewers of a local agent-deck writing workflow. You will not see the other reviewers' work, and they will not see yours. All three review the same version, commit {{.Version}}.

{{template "standing" .}}

{{template "nobodyreads" .}}

## Inputs

{{template "inputs" .}}
- The registers recorded with this version (read only): {{.RegistersVersion}}
- A checkout of the version (read only): {{.Workspace}}; the text is {{.Manuscript}} there

## Your duty

{{if eq .Duty "science"}}Scientific soundness: whether the method supports the results, whether the numbers match their records, whether citations say what the text attributes to them, whether the novelty holds, whether aims, methods, results and conclusions agree, and the problems nobody raised.{{else if eq .Duty "claims"}}Claim strength: check each significant claim against its register entry and its source passage. Report every overclaim (stronger than the evidence, beyond its conditions or sample) and every underclaim (weaker than what the evidence establishes, a result buried in hedges), every claim without a source and every number without a record.{{else}}Editing: readability, coherence of the argument from paragraph to paragraph, terminology (one term per concept, as the rules fix it), repetition, and every rule of the rules file.{{end}} Focus: {{.Focus}}.

Read the text in full. Check against the sources and the materials, not only against the registers: they help you find your way and are not evidence.

{{template "policy" .}}

## Report

Write {{.ReportPath}}: {"schema_version": 1, "report_type": "writing_review", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|incomplete|blocked", "summary": "...", "coverage": {"checked": "...", "not_checked": "<what you could not check, and why>"}, "findings": [...]}
{{template "finding" .}}
Report what matters; leave out matters of taste. "incomplete" means you could not check everything: say what in not_checked. Change nothing in the checkout or the project.{{end}}

{{define "integrate"}}# Writing workflow {{.WorkflowID}}, attempt {{.AttemptID}}: {{if .Revision}}revision{{else}}integration{{end}}
{{template "correction" .}}
{{if .Revision}}A fresh validator checked version {{.Version}} and did not pass it. Fix what it found.{{else}}Three independent reviewers checked version {{.Version}}. Integrate their findings.{{end}}

## Inputs

{{template "inputs" .}}
- What to decide on, each item with its ref: {{.RegisterPath}}
- The programmatic checks of the version: {{.ChecksPath}} (their failures are in the register too)
- The registers: {{.RegistersPath}}
- Your checkout on branch {{.Branch}}: {{.Workspace}}; the manuscript is {{.Manuscript}}{{if .NotReviewed}}
- These reviews gave no report: {{range .NotReviewed}}{{.}}; {{end}}{{end}}

## This step

1. Decide on every item of the register: "accepted" (you change the text), "rejected" (the finding is wrong or not worth the change: say why) or "unresolved" (it needs material the workflow does not have or the user's choice: say which). Judge each against the text and the sources; a finding is not right because a reviewer wrote it. Never weaken a hard rule to settle a finding.
2. Edit the text for what you accepted. {{template "leadregisters" .}}
3. {{template "commit" .}} If you accepted nothing, report the version you started from.

{{template "policy" .}}

## Report

Write {{.ReportPath}} last: {"schema_version": 1, "report_type": "integration", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "summary": "...", "decisions": [{"ref": "<the item's ref>", "status": "accepted|rejected|unresolved", "reason": "..."}], "decisions_needed": ["<a choice only the user can make>"], "commit": "<the commit id of the new version>"}
Every ref of the register needs exactly one decision; a rejected or unresolved one needs a reason.{{end}}

{{define "validate"}}# Writing workflow {{.WorkflowID}}, attempt {{.AttemptID}}: validation

You validate a text in a fresh session of a local agent-deck writing workflow. You did not write or review it, and you see none of its discussion: judge the text as it stands at commit {{.Version}}.

{{template "standing" .}}

{{template "nobodyreads" .}}

## Inputs

{{template "inputs" .}}
- The registers recorded with this version (read only): {{.RegistersVersion}}
- The programmatic checks of this version: {{.ChecksPath}}
- A checkout of the version (read only): {{.Workspace}}; the text is {{.Manuscript}} there

## This step

1. Read the text in full. Check every significant claim against its source passage and the materials, the numbers against their records, the rules (a broken hard rule is a critical finding), and the consistency of aims, methods, results, novelty, abstract and conclusions.
2. Go through the whole text for significant claims the claim register does not have and list them; the register is written by the agents you check. A claim of the register without a location is one the text should no longer make: if the text makes it, list it too.
3. Give the verdict: "pass" only when no critical or major finding remains.

{{template "policy" .}}

## Report

Write {{.ReportPath}}: {"schema_version": 1, "report_type": "validation", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "verdict": "pass|fail", "summary": "...", "coverage": {"checked": "...", "not_checked": "..."}, "findings": [...], "consistency": "<how aims, methods, results and conclusions agree>", "register_checked": true, "unregistered_claims": ["<a significant claim the register lacks, with its location>"]}
{{template "finding" .}} A critical or major finding also gets "fix": "text" (an edit can close it), "evidence" (it needs material the workflow does not have) or "decision" (it needs the user's choice).
Change nothing in the checkout or the project.{{end}}
`))
