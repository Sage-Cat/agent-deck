package workflow

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// refactorPromptData is what a refactoring step's prompt names.
type refactorPromptData struct {
	WorkflowID, AttemptID string
	Role                  Role
	Phase                 Phase
	Label, Name, Focus    string
	ReportType            string
	Workspace, Branch     string
	Project               string
	Base, Target          string
	Candidate             string // the commit the step starts from or judges
	SnapshotID            string
	TaskPath              string
	ArtifactsDir          string
	ReportPath            string
	ContextDir            string
	DiscoveryDir          string // the lead's discovery: architecture, impact map, draft contract
	TestPlanDir           string // the test engineer's plan and patch
	FrozenDir             string // the frozen contract and plan
	RecordPath            string // the workflow's record, without who raised what
	RegisterPath          string // the findings this step rules on or checks
	ClosuresPath          string
	FreezeCommit          string
	Cycle, MinCycles      int
	MaxCycles, Round      int
	CycleFocus            string
	Correction            string
	SchemaVersion         int
	UserChecks            []PlanCheck
	PlanVersion           int
	DevicePlanPath        string
}

// pendingWork splits the findings that are not closed into those the lead
// must rule on (open, or blocking and unresolved) and those an independent
// closure check must confirm, by the label that checks them.
func pendingWork(k Kind, st *RefactorState) (unruled []*RegFinding, close map[string][]*RegFinding) {
	close = map[string][]*RegFinding{}
	for _, f := range st.Findings {
		if f.Status == FindingClosed {
			continue
		}
		switch {
		case f.Status == FindingOpen, f.Status == FindingUnresolved && f.Severity == SeverityBlocking:
			unruled = append(unruled, f)
		case f.Severity == SeverityBlocking && closable(f):
			l := closureLabel(k, f)
			close[l] = append(close[l], f)
		}
	}
	return unruled, close
}

// refactorPromptData writes the files a step reads besides its checkout
// and returns what its prompt names.
func (c *Controller) refactorPromptData(ctx context.Context, k Kind, w *Workflow, t *Task, st *RefactorState, atts []*Attempt, a *Attempt) (refactorPromptData, error) {
	dir := c.refactorDir(w)
	ctxDir := filepath.Join(a.ArtifactsDir, "context")
	for _, p := range []string{dir, ctxDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return refactorPromptData{}, fmt.Errorf("creating %s: %w", p, err)
		}
	}
	var checks strings.Builder
	for _, u := range st.UserChecks {
		fmt.Fprintf(&checks, "- %s: `%s` (gates %s)\n", u.Name, strings.Join(u.Argv, " "), strings.Join(u.Gates, ", "))
	}
	if checks.Len() == 0 {
		checks.WriteString("None: the test plan defines every check.\n")
	}
	task := fmt.Sprintf("# Refactoring task\n\nProject: %s\nTarget branch: %s\nBase commit: %s\n\n## Goal\n\n%s\n\n## Success criteria (done when)\n\n%s\n\n## Checks the user gave (mandatory, never dropped)\n\n%s",
		w.RepoPath, w.TargetRef, w.BaseCommit, w.Goal, w.DoneWhen, checks.String())
	taskPath := filepath.Join(dir, "task.md")
	if err := atomicfile.WriteFileDurable(taskPath, []byte(task), 0o644); err != nil {
		return refactorPromptData{}, fmt.Errorf("writing the task: %w", err)
	}
	slot := k.slotOf(a)
	d := refactorPromptData{WorkflowID: w.ID, AttemptID: a.ID, Role: a.Role, Phase: a.Phase, Label: slot.Label, Name: slot.Name,
		Focus: slot.Focus, Workspace: a.Workspace, Branch: a.Branch, Project: w.RepoPath, Base: w.BaseCommit, Target: w.TargetRef,
		Candidate: a.CandidateCommit, SnapshotID: a.SnapshotID, TaskPath: taskPath, ArtifactsDir: a.ArtifactsDir,
		ReportPath: filepath.Join(a.ArtifactsDir, ReportFile), ContextDir: ctxDir, FreezeCommit: st.FreezeCommit,
		MinCycles: st.Limits.MinCycles, MaxCycles: st.Limits.MaxCycles, SchemaVersion: refactorSchemaVersion, UserChecks: st.UserChecks,
		DevicePlanPath: filepath.Join(a.ArtifactsDir, DevicePlanFile)}
	if disc := lastFinished(atts, RoleLead, PhaseDiscover); disc != nil {
		d.DiscoveryDir = disc.ArtifactsDir
	}
	if tp := lastFinished(atts, RoleTester, PhasePlanReview); tp != nil {
		d.TestPlanDir = tp.ArtifactsDir
	}
	if v := st.plan(); v != nil {
		d.FrozenDir, d.PlanVersion = v.Dir, v.Version
	}
	if cy := st.current(); cy != nil {
		d.Cycle, d.Round, d.CycleFocus = cy.N, cy.Round, cy.Focus
	}
	if p := byID(atts, a.PrevAttemptID); p != nil {
		for _, prefix := range []string{sentBack, leadStuck, ranOnceMore} {
			if strings.HasPrefix(p.Reason, prefix) {
				d.Correction = strings.TrimPrefix(p.Reason, prefix)
			}
		}
	}
	switch a.Role {
	case RoleLead:
		d.ReportType = leadReportType(a.Phase)
		rec, err := c.writeLeadView(w, st, ctxDir)
		if err != nil {
			return d, err
		}
		d.RecordPath = rec
		var given []*RegFinding
		switch a.Phase {
		case PhaseFreeze:
			for _, f := range st.Findings {
				if f.Cycle == 0 && f.Status == FindingOpen {
					given = append(given, f)
				}
			}
		case PhaseRepair:
			given, _ = pendingWork(k, st)
		}
		if a.Phase == PhaseFreeze || a.Phase == PhaseRepair {
			if err := writeRegister(ctxDir, given); err != nil {
				return d, err
			}
			d.RegisterPath = filepath.Join(ctxDir, RegisterFile)
		}
	case RoleTester:
		d.ReportType = reportTestPlan
	case RoleCloser:
		d.ReportType = reportClosure
		_, close := pendingWork(k, st)
		fs := close[researchLabel(a)]
		ids := make([]string, 0, len(fs))
		for _, f := range fs {
			ids = append(ids, f.ID)
		}
		sort.Strings(ids)
		if err := writeRegister(ctxDir, fs); err != nil {
			return d, err
		}
		d.RegisterPath, d.ClosuresPath = filepath.Join(ctxDir, RegisterFile), filepath.Join(ctxDir, "closures.json")
		if err := writeJSONFile(d.ClosuresPath, map[string]any{"ids": ids}); err != nil {
			return d, err
		}
	case RoleAuditor:
		d.ReportType = reportAudit
		rec, err := c.writeLeadView(w, st, ctxDir)
		if err != nil {
			return d, err
		}
		d.RecordPath = rec
	case RoleHardware:
		d.ReportType = reportDevicePlan
	default:
		d.ReportType = reportReview
		if a.Phase == PhaseValidatePlan {
			if err := writeRegister(ctxDir, cycleZero(st)); err != nil {
				return d, err
			}
			d.RegisterPath = filepath.Join(ctxDir, RegisterFile)
		}
	}
	return d, nil
}

// cycleZero are the findings raised on the plan, with the lead's rulings.
func cycleZero(st *RefactorState) []*RegFinding {
	var out []*RegFinding
	for _, f := range st.Findings {
		if f.Cycle == 0 {
			out = append(out, f)
		}
	}
	return out
}

// refactorPromptName is the template of a step.
func refactorPromptName(a *Attempt) (string, error) {
	switch a.Role {
	case RoleLead:
		switch a.Phase {
		case PhaseDiscover:
			return "discover", nil
		case PhaseFreeze:
			return "freeze", nil
		case PhaseImplement:
			return "implement", nil
		case PhaseRepair:
			return "repair", nil
		}
	case RoleTester:
		return "testplan", nil
	case RoleCloser:
		return "closure", nil
	case RoleAuditor:
		return "audit", nil
	case RoleHardware:
		return "deviceplan", nil
	case RolePeer:
		switch a.Phase {
		case PhasePlanReview:
			return "design", nil
		case PhaseValidatePlan:
			return "validate", nil
		case PhaseCycle:
			return "cycle", nil
		}
	}
	return "", fmt.Errorf("no prompt for %s in phase %s", a.Role, a.Phase)
}

func renderRefactorPrompt(a *Attempt, d refactorPromptData) ([]byte, error) {
	name, err := refactorPromptName(a)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := refactorPrompts.ExecuteTemplate(&b, name, d); err != nil {
		return nil, fmt.Errorf("rendering the %s prompt: %w", name, err)
	}
	return b.Bytes(), nil
}

var refactorPrompts = template.Must(template.New("refactoring").Parse(`
{{define "standing"}}Your standing instructions (CLAUDE.md, AGENTS.md and the skills they name) apply, and where they conflict with this prompt they win. The project's own rules decide how it is built and tested.{{end}}

{{define "nobodyreads"}}Nobody reads your session while you work: never ask the user or wait for an answer. Decide by yourself; if something stops you, write your report with status "blocked" and say why in its summary.{{end}}

{{define "noruns"}}Do not start any workflow, agent session, paid model call, device access, flashing or deployment. Run only local, read-only commands and the project's own tests in the way its rules allow; the program runs every check of the plan itself.{{end}}

{{define "readonly"}}Your checkout is read only for you: write nothing there and nowhere else but {{.ArtifactsDir}}; the workflow refuses other writes.{{end}}

{{define "correction"}}{{if .Correction}}
## Your previous try of this step was not accepted

{{.Correction}}

Fix this and write the report again for attempt {{.AttemptID}}.
{{end}}{{end}}

{{define "finding"}}Each finding: {"id": "F1", "severity": "blocking|non_blocking", "category": "<architecture, semantics, regression, compatibility, reliability, test, contract, ...>", "criterion": "<criterion id, if any>", "location": "<file:line, function or interface>", "claim": "<what is wrong>", "scenario": "<the inputs or sequence that show it>", "evidence": "<the code, test output or diff that shows it>", "impact": "<what breaks for whom>", "reproduction": "<a command or test that reproduces it, if any>"}. Blocking means the change must not be accepted with it.{{end}}

{{define "reviewreport"}}Write {{.ReportPath}} last: {"schema_version": {{.SchemaVersion}}, "report_type": "{{.ReportType}}", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "snapshot_id": "{{.SnapshotID}}", "status": "done|incomplete|blocked", "summary": "...", "coverage": {"checked": "<what you examined>", "not_checked": "<what you could not>", "assumptions": "..."}, "findings": [...], "criteria": [{"criterion": "<id>", "verdict": "verified|not_verified|issue", "note": "..."}]}
{{template "finding" .}}
Status "incomplete" says you could not finish: it is never read as "no problems".{{end}}

{{define "inputs"}}- The task (goal and success criteria, verbatim): {{.TaskPath}}{{if .DiscoveryDir}}
- The lead's discovery (architecture.md, impact-map.json, the draft acceptance-contract.json): {{.DiscoveryDir}}{{end}}{{if .FrozenDir}}
- The frozen contract, test plan and maps, version {{.PlanVersion}} (read only): {{.FrozenDir}}{{end}}{{end}}

{{define "discover"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: discovery

You are the lead and the only implementer of a local agent-deck refactoring workflow: you change the code; independent reviewers, a test engineer, closure verifiers, a final auditor and the program's own verifier check your work. You receive each step in this session.

{{template "standing" .}}

Decide by yourself. Ask the user only about something important you cannot settle alone, such as a scope decision on a known defect: then write your report with status "blocked" and the question in its summary.
{{template "correction" .}}
## Inputs

- The task: {{.TaskPath}}
- Your checkout, on branch {{.Branch}} at the base commit {{.Base}}: {{.Workspace}}
- The workflow's record: {{.RecordPath}}

## This step

Map the existing system before anything changes. Do not change, commit or stage anything: the branch stays at {{.Base}} until the contract, the test plan and a baseline on the original code are frozen.

1. Write {{.ArtifactsDir}}/architecture.md: the modules, ownership and lifecycle, call graph and dependency direction, public interfaces, state and data flow, concurrency, error paths, configuration and the external consumers of what the goal changes; compare the intended architecture with the actual one.
2. Write {{.ArtifactsDir}}/impact-map.json: {"schema_version": {{.SchemaVersion}}, "areas": [{"path": "...", "role": "...", "consumers": ["..."], "risk": "high|medium|low", "tests": ["<existing tests that cover it>"], "gaps": ["<behaviour no test covers>"]}]}
3. Write {{.ArtifactsDir}}/acceptance-contract.json: {"schema_version": {{.SchemaVersion}}, "goal": <the task's goal, verbatim>, "done_when": <the success criteria, verbatim>, "criteria": [{"id": "AC1", "source": "user|inferred|diagnostic", "mandatory": true, "text": "...", "behavior": "...", "evidence": "...", "predicate": "<when it passes and when it fails>", "where": ["docker", "device", "review"]}], "intended_changes": [{"id": "IC1", "criterion": "AC1", "description": "<a behaviour change the goal asks for>"}], "known_defects": [{"id": "KD1", "description": "...", "impact": "...", "decision": "fix|keep|ask"}], "out_of_scope": ["..."]}
   Split every success criterion into criteria with stable ids; a criterion from the user's text is mandatory and keeps its meaning; never narrow it. Mark what you infer as "inferred" and diagnostics as "diagnostic". A behaviour change must be an intended change tied to a criterion.

## Report

Write {{.ReportPath}} last: {"schema_version": {{.SchemaVersion}}, "report_type": "{{.ReportType}}", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "summary": "..."}{{end}}

{{define "testplan"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: test plan

You are the test engineer of a local agent-deck refactoring workflow. The lead mapped the system and drafted an acceptance contract; you turn it into a test plan the program can run exactly, before any production code changes.

{{template "standing" .}}

{{template "nobodyreads" .}}

{{template "noruns" .}}
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- A checkout at the base commit {{.Candidate}}: {{.Workspace}}. You may add tests there, never production code, and commit nothing.

## This step

1. Build a coverage matrix: every criterion of the contract against the tests that show it; find behaviour that has no test and characterisation tests that would pin the old behaviour.
2. Write {{.ArtifactsDir}}/test-plan.json: {"schema_version": {{.SchemaVersion}}, "test_paths": ["<globs of test files, e.g. **/*_test.go>"], "checks": [{"name": "<letters, digits, - _ .>", "argv": ["<command>", "..."], "gates": ["baseline", "cycle", "cycle1|cycle2|cycle3", "final", "device"], "timeout": "20m", "cases": "go-test-json|junit:<path>", "min_cases": 1, "criteria": ["AC1"], "environment": "docker|device", "image": "<name>@sha256:<digest>", "network": false, "repeat": 1, "pass_rule": "all", "fail_exit_codes": [], "resources": ["<lease names>"], "preflight": ["<command>"], "expect_on_base": "pass|fail|any"}], "coverage": [{"criterion": "AC1", "checks": ["<check names>"], "evidence": "check|review", "note": "..."}], "inputs": [{"name": "...", "path": "<absolute path of an external file the checks read>"}], "known_failures": [{"check": "...", "case": "...", "reason": "..."}], "hardware": {"required": false, "available": true, "reason": "<why devices are or are not needed>", "targets": [{"name": "<letters, digits, - _ .>", "resource": "dut:<name>", "access": "<address the device is reached at>", "identity": ["<command>"], "restore": ["<command>"], "leave": "<instead of restore: why the candidate stays>"}]}, "notes": "...", "excluded": [{"name": "...", "reason": "..."}]}
   - A check that runs in "final" must also run in "baseline", so its result can be compared with the original code; a test of an intended change says "expect_on_base": "fail".
   - Every check gives "cases" (go test -json on stdout, or a JUnit file): failures are compared case by case and a run that executes no case never passes. A command judged by its exit code alone is no evidence, and a run that reports a failing case fails whatever its exit code says. A JUnit file counts only when that run wrote it: write it under {build_dir} or {artifacts}.
   - The final gate runs every check of the cycles again on the integrated commit, with the checks that name "final".
   - Every check outside the device gate is "environment": "docker" with a pinned "image" (name@sha256:<digest> or sha256:<image id>): the program runs it in a fresh container of that image, with the checkout mounted at its own path and no network unless "network" is true. Take the image the project's rules name and its digest from the registry or from docker image inspect; never invent a digest. A container killed or stopped before its suite ended (exit 137 or 143) gives no product verdict; list such a code in "fail_exit_codes" only when the suite itself fails the product that way (an out-of-memory kill under a memory limit a criterion sets).
   - "test_paths" name test files only (e.g. **/*_test.go, tests/**); a file added before the baseline counts as a test only if it also lives in a test directory or is named like a test.
   - A criterion whose "where" says "device" is shown by a device check, and "docker" by a docker check of the final gate.
   - Device checks are "environment": "device", run only in the "device" gate, lease the devices they reach as "dut:<name>" and name each of them in "hardware.targets", and give a preflight; the program leases every target before any device command runs.
   - Every target of a device suite gives an "identity" command, which the program runs itself after the device checks, outside the checkout: it names the target's "access", asks the device which build it runs and prints one line RUNNING_BUILD=<that commit id> (12 characters or more). It uses nothing of the checkout and cannot see the candidate's id: the build must record it on the device. A check never proves the build.
   - Every target also gives either "restore", a command the program runs after the suite whatever its result, which puts the device back and exits 0 only once it has seen the restored state, or "leave", the reason the candidate may stay on it.
   - The user's own checks are already mandatory: do not repeat them.
3. If tests are missing, write them in your checkout in new files (the original test files stay as they are until the baseline has run) and save them as {{.ArtifactsDir}}/tests.patch (git diff --binary from {{.Candidate}}); the lead applies it before the baseline.

## Report

Write {{.ReportPath}} last: {"schema_version": {{.SchemaVersion}}, "report_type": "{{.ReportType}}", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "summary": "..."}{{end}}

{{define "design"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: design review

You review the lead's discovery and draft contract of a local agent-deck refactoring workflow, independently, before any code changes: {{.Focus}}.

{{template "standing" .}}

{{template "nobodyreads" .}}

{{template "noruns" .}}

{{template "readonly" .}}
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- A checkout at the base commit {{.Candidate}}: {{.Workspace}}

## This step

Check the architecture map against the code: missed modules, consumers, lifecycle or concurrency; the contract against the user's criteria: every criterion kept, none narrowed, every behaviour change tied to a criterion; the risks the plan must test.

## Report

{{template "reviewreport" .}}{{end}}

{{define "freeze"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: freeze the contract and the test plan
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- The test engineer's plan and patch: {{.TestPlanDir}}
- The findings to rule on: {{.RegisterPath}}
- The workflow's record: {{.RecordPath}}
- Your checkout on branch {{.Branch}}: {{.Workspace}}

## This step

1. Rule on every finding of the register: "confirmed", "refuted", "unresolved" or "nonblocking", each with a reason; correct the contract or the plan for what you confirm.
2. Apply the test engineer's tests.patch, if any, and commit it: before the baseline the branch may only add test files (the plan's test_paths). Production code and the original tests change only after the baseline. Never rewrite the branch.
3. Write the final versions of architecture.md, impact-map.json, acceptance-contract.json and test-plan.json to {{.ArtifactsDir}}. Keep every check of the engineer's plan or list it in "excluded" with a reason; keep the goal and the success criteria verbatim; never weaken a mandatory check. The program checks all of this and freezes the files; an independent reviewer then validates them.

## Report

Write {{.ReportPath}} last: {"schema_version": {{.SchemaVersion}}, "report_type": "{{.ReportType}}", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "summary": "...", "commit": "<the branch head>", "rulings": [{"finding": "<id>", "ruling": "confirmed|refuted|unresolved|nonblocking", "reason": "...", "fixed": false}]}{{end}}

{{define "validate"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: validate the frozen plan

You validate, independently, the frozen acceptance contract and test plan of a local agent-deck refactoring workflow before the program runs any of its commands: {{.Focus}}.

{{template "standing" .}}

{{template "nobodyreads" .}}

{{template "noruns" .}}

{{template "readonly" .}}
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- The findings raised on the plan so far, with the lead's rulings: {{.RegisterPath}}
- A checkout at the frozen commit {{.Candidate}}: {{.Workspace}}

## This step

Check that every mandatory criterion has real evidence, that the checks detect what they claim (no assertion weakened, no test skipped or marked expected-to-fail without reason, enough cases), that no command is unsafe to run, that device access happens only in the device gate with leases and a preflight, and that the rulings are sound. A blocking finding sends the plan back to the lead.

## Report

{{template "reviewreport" .}}{{end}}

{{define "implement"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: implementation
{{template "correction" .}}
The contract and the test plan are frozen and the baseline on the original code is recorded.

## Inputs

{{template "inputs" .}}
- The workflow's record (baseline, plan versions): {{.RecordPath}}
- Your checkout on branch {{.Branch}} at {{.FreezeCommit}}: {{.Workspace}}

## This step

Implement the change incrementally, in small reviewable commits on {{.Branch}}, keeping the frozen tests and the build green; run the project's own checks as its rules allow. Never weaken, skip or delete a test of the plan; never rewrite the branch. At least {{.MinCycles}} independent review cycles follow, each a fresh review of the whole change.

## Report

Write {{.ReportPath}} last: {"schema_version": {{.SchemaVersion}}, "report_type": "{{.ReportType}}", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "summary": "...", "commit": "<the branch head>"}{{end}}

{{define "cycle"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: review cycle {{.Cycle}} ({{.Name}})

You are one of several independent reviewers of cycle {{.Cycle}} of a local agent-deck refactoring workflow. You will not see the other reviewers' work. Review the complete change from {{.Base}} to {{.Candidate}}, not only the latest commits.

This cycle's focus: {{.CycleFocus}}
Your own focus: {{.Focus}}

{{template "standing" .}}

{{template "nobodyreads" .}}

{{template "noruns" .}}

{{template "readonly" .}}
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- A checkout of the candidate {{.Candidate}}: {{.Workspace}}

## This step

Check every criterion of the contract against the candidate, old against new behaviour for the affected consumers, and significant regressions; report each problem with the evidence that shows it.

## Report

{{template "reviewreport" .}}{{end}}

{{define "repair"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: rulings and fixes
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- The findings to rule on (neutral ids; who raised them is not shown): {{.RegisterPath}}
- The workflow's record: {{.RecordPath}}
- Your checkout on branch {{.Branch}}: {{.Workspace}}

## This step

Rule on every finding of the register: "confirmed", "refuted", "unresolved" or "nonblocking", each with a reason. Fix every confirmed blocking finding in new commits on {{.Branch}} and mark it "fixed": true. A failing check is settled only when it passes again: fix it. An independent closure check and the program's checks follow; a refuted or downgraded blocking finding is checked too. Never weaken a test of the plan; never rewrite the branch.

## Report

Write {{.ReportPath}} last: {"schema_version": {{.SchemaVersion}}, "report_type": "{{.ReportType}}", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "summary": "...", "commit": "<the branch head>", "rulings": [{"finding": "<id>", "ruling": "confirmed|refuted|unresolved|nonblocking", "reason": "...", "fixed": true}]}{{end}}

{{define "closure"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: closure check ({{.Name}})

You check, independently and in a fresh session, whether the lead settled the findings listed in {{.ClosuresPath}} on the candidate {{.Candidate}} of a local agent-deck refactoring workflow.

{{template "standing" .}}

{{template "nobodyreads" .}}

{{template "noruns" .}}

{{template "readonly" .}}
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- The findings with the lead's rulings: {{.RegisterPath}}
- A checkout of the candidate {{.Candidate}}: {{.Workspace}}

## This step

For each listed finding: "closed" only when the fix removes the problem, or the refutation or downgrade is right; else "open". Report anything the fix broke as a new finding.

## Report

Write {{.ReportPath}} last: {"schema_version": {{.SchemaVersion}}, "report_type": "{{.ReportType}}", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "snapshot_id": "{{.SnapshotID}}", "status": "done|incomplete|blocked", "summary": "...", "verdicts": [{"finding": "<id>", "verdict": "closed|open", "reason": "...", "evidence": "..."}], "findings": [...]}
{{template "finding" .}}{{end}}

{{define "audit"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: final audit

You audit, independently and in a fresh session, the integrated commit {{.Candidate}} of a local agent-deck refactoring workflow: the candidate merged onto the target's tip. The program runs the full suite on the same commit at the same time.

{{template "standing" .}}

{{template "nobodyreads" .}}

{{template "noruns" .}}

{{template "readonly" .}}
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- The workflow's record (baseline, cycles, findings and rulings): {{.RecordPath}}
- A checkout of the integrated commit {{.Candidate}}: {{.Workspace}}

## This step

Answer each question with the evidence: were required tests omitted, weakened or misclassified; was an important caller or behaviour lost; did every mandatory cycle really complete; does every mandatory criterion have its evidence. Verify each criterion the plan leaves to review.

## Report

Write {{.ReportPath}} last: {"schema_version": {{.SchemaVersion}}, "report_type": "{{.ReportType}}", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "snapshot_id": "{{.SnapshotID}}", "status": "done|incomplete|blocked", "verdict": "pass|fail", "summary": "...", "checks": {"tests_intact": true, "callers_preserved": true, "cycles_complete": true, "contract_covered": true, "notes": "..."}, "criteria": [{"criterion": "<id>", "verdict": "verified|not_verified|issue", "note": "..."}], "findings": [...]}
{{template "finding" .}}{{end}}

{{define "deviceplan"}}# Refactoring workflow {{.WorkflowID}}, attempt {{.AttemptID}}: device test plan

You are the hardware test engineer of a local agent-deck refactoring workflow. The integrated commit {{.Candidate}} passed the final audit and the full suite; the user's criteria require real devices.

{{template "standing" .}}

{{template "nobodyreads" .}}

{{template "noruns" .}}

{{template "readonly" .}}
{{template "correction" .}}
## Inputs

{{template "inputs" .}}
- A checkout of the integrated commit: {{.Workspace}}

## This step

Prepare, without touching any device, {{.DevicePlanPath}}: the targets, how the build reaches them, the device checks of the frozen plan with their leases and preflights, how the build records its commit id on the device so that each target's identity command reports {{.Candidate}} (its RUNNING_BUILD= line), how a failure is told apart as product or infrastructure, and how each target is restored, or why it keeps the candidate. You certify nothing: the user approves the device commands for exactly this integrated commit, then the program runs them. Set "ready" to false when the lab or the plan is not ready, and say why.

## Report

Write {{.ReportPath}} last: {"schema_version": {{.SchemaVersion}}, "report_type": "{{.ReportType}}", "workflow_id": "{{.WorkflowID}}", "attempt_id": "{{.AttemptID}}", "status": "done|blocked", "ready": true, "summary": "..."}{{end}}
`))
