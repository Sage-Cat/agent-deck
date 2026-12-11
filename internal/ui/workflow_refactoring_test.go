package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// The refactoring form asks for the project, the target branch, the goal
// and the success criteria, both on several lines and both required; it
// needs no check.
func TestWorkflowDialog_RefactoringAsksForGoalAndCriteria(t *testing.T) {
	k, ok := workflow.LookupKind(workflow.KindRefactoring)
	if !ok {
		t.Fatal("no refactoring kind in the catalog")
	}
	d := newWorkflowDialog(k, "/repo/store")
	want := []workflowDialogField{wfFieldProject, wfFieldTarget, wfFieldGoal, wfFieldCriteria}
	if len(d.order) != len(want) {
		t.Fatalf("order %v, want %v", d.order, want)
	}
	for i := range want {
		if d.order[i] != want[i] {
			t.Fatalf("order %v, want %v", d.order, want)
		}
	}
	if !d.targetIsBranch() {
		t.Error("the refactoring target is not taken as a branch")
	}
	wfTypeInto(d, wfFieldGoal, "Replace the store.\nKeep the callers.")
	if _, err := d.options(); err == nil || !strings.Contains(err.Error(), "success criteria") {
		t.Fatalf("empty criteria: %v", err)
	}
	d.setFocus(d.indexOf(wfFieldCriteria))
	for _, key := range []string{"a", "enter", "b"} {
		if submit, _, _ := d.Update(wfKey(key)); submit {
			t.Fatalf("%q in the criteria submitted the form", key)
		}
	}
	o, err := d.options()
	if err != nil {
		t.Fatal(err)
	}
	if o.Kind != workflow.KindRefactoring || o.Goal != "Replace the store.\nKeep the callers." || o.DoneWhen != "a\nb" ||
		o.Repo != "/repo/store" || len(o.Profile.Checks) != 0 {
		t.Fatalf("options %+v", o)
	}
	d.setSize(120, 40)
	assertContains(t, stripAnsi(d.View()), "Refactoring", "Project", "Target", "Goal", "Done when")
	if strings.Contains(stripAnsi(d.View()), "Check ") {
		t.Error("the refactoring form asks for a check")
	}
}

// The block of a refactoring workflow shows the phase, the cycles against
// their minimum, the baseline, the findings, the gates and the device.
func TestWorkflowKindRows_RefactoringProgress(t *testing.T) {
	lead := wfKindAttempt("wfx-01", 1, workflow.RoleLead, workflow.ExecRunning, "Refactoring - store", "claude-opus-5-5")
	v := workflow.View{
		Workflow: &workflow.Workflow{ID: "wfx", Title: "store", State: workflow.StateActive, Phase: workflow.PhaseCycle},
		Task:     &workflow.Task{Kind: workflow.KindRefactoring}, Kind: workflow.KindRefactoring,
		Attempts: []*workflow.Attempt{lead}, Running: []*workflow.Attempt{lead}, ResultPath: "/w/wfx/result.md",
		Refactor: &workflow.RefactorProgress{Phase: workflow.PhaseCycle, Cycle: 2, CyclesPassed: 1, MinCycles: 3, MaxCycles: 6, Round: 1,
			Repairs: 3, Candidate: "0123456789abcdef", Baseline: "passed on 0123456789ab, 0 exception(s)", Coverage: "plan v1 frozen, validated",
			Findings: map[string]int{workflow.FindingClosed: 2}, Open: 1, Gates: []string{"integration 1 superseded"}, Device: "not_applicable",
			Hold: "limit repairs_per_cycle is exhausted", Agents: []workflow.ResearchAgent{
				{Label: "lead", Model: "claude-opus-5-5", Effort: "xhigh", Account: "personal"},
				{Label: "regression", Model: "gpt-6.2-sol", Effort: "xhigh"}}},
	}
	got := stripAnsi(strings.Join(workflowKindRows(v, workflowDetail{}, "", 160), "\n"))
	assertContains(t, got, "cycle 2 (passed 1/3, max 6)", "repair 1/3", "candidate 0123456", "baseline passed", "plan v1 frozen",
		"findings: 1 open, 2 closed", "device not applicable", "blocker: limit repairs_per_cycle is exhausted",
		"lead Opus 5.5 (xhigh, personal)", "regression Sol 6.2 (xhigh)")
}

// The refactoring form keeps the goal and the criteria as typed: the
// contract quotes them verbatim, as `workflow create` passes them.
func TestWorkflowDialog_RefactoringKeepsTheTextVerbatim(t *testing.T) {
	k, _ := workflow.LookupKind(workflow.KindRefactoring)
	d := newWorkflowDialog(k, "/repo/store")
	goal, criteria := "  Replace the store\n", "    an indented block first\n- the tests pass\n"
	d.goal.SetValue(goal)
	d.criteria.SetValue(criteria)
	o, err := d.options()
	if err != nil {
		t.Fatal(err)
	}
	if o.Goal != goal || o.DoneWhen != criteria {
		t.Fatalf("goal %q, criteria %q; want %q, %q", o.Goal, o.DoneWhen, goal, criteria)
	}
	d.criteria.SetValue("  \n ")
	if _, err := d.options(); err == nil || !strings.Contains(err.Error(), "success criteria") {
		t.Fatalf("blank criteria: %v", err)
	}
}

// A hold of a whole refactoring workflow (a spent limit) is retried from
// the panel even when no single step waits: the controller lifts it.
func TestWorkflowPanel_RetriesARefactoringHold(t *testing.T) {
	src := &fakeWorkflowSource{}
	p := WorkflowPanel{src: src}
	v := workflow.View{Kind: workflow.KindRefactoring,
		Workflow: &workflow.Workflow{ID: "wf-hold", State: workflow.StateBlocked, Phase: workflow.PhaseCycle},
		Refactor: &workflow.RefactorProgress{Hold: "the limit repairs_per_cycle is spent"}}
	cmd := p.retryCmd(v)
	if cmd == nil {
		t.Fatal("no retry for a held workflow")
	}
	cmd()
	if got := src.called(); len(got) != 1 || got[0] != "retry:wf-hold" {
		t.Fatalf("calls %v; want a retry of the workflow", got)
	}
	v.Refactor.Hold = ""
	if p.retryCmd(v) != nil {
		t.Fatal("a retry with nothing to retry")
	}
}
