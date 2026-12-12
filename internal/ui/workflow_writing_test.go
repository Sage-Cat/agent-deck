package ui

import (
	"reflect"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func wfWritingKind(t *testing.T) workflow.Kind {
	t.Helper()
	k, ok := workflow.LookupKind(workflow.KindWriting)
	if !ok || k.Family != workflow.FamilyWriting {
		t.Fatal("no writing kind in the catalog")
	}
	return k
}

func writingWorkflowView() workflow.View {
	lead := wfKindAttempt("wfw1-01", 1, workflow.RoleLead, workflow.ExecRunning, "Writing: paper (wfw1)", "claude-opus-5-5")
	lead.SessionID = "sess-lead"
	ev := wfKindAttempt("wfw1-02", 2, workflow.RoleEvidence, workflow.ExecBlocked, "", "gpt-6.2-sol")
	ev.Reason = "sources unreadable"
	return workflow.View{
		Workflow: &workflow.Workflow{ID: "wfw1", Title: "paper", State: workflow.StateBlocked, Phase: workflow.PhaseEvidence,
			Reason: "a step needs you", ResultBranch: "wf/wfw1-writing", TargetRef: "paper/main.tex"},
		Task:          &workflow.Task{Kind: workflow.KindWriting},
		Kind:          workflow.KindWriting,
		Attempts:      []*workflow.Attempt{lead, ev},
		Running:       []*workflow.Attempt{lead, ev},
		LeadSessionID: "sess-lead",
		ResultPath:    "/w/wfw1/result.md",
	}
}

func TestWorkflowDialog_WritingFieldOrderAndOptions(t *testing.T) {
	d := newWorkflowDialog(wfWritingKind(t), "/repo/papers")
	want := []workflowDialogField{wfFieldProject, wfFieldTarget, wfFieldRules, wfFieldMaterials, wfFieldGoal, wfFieldDone}
	if !reflect.DeepEqual(d.order, want) {
		t.Fatalf("order = %v, want %v", d.order, want)
	}
	wfTypeInto(d, wfFieldTarget, "paper/main.tex")
	wfTypeInto(d, wfFieldRules, "rules/style.md")
	wfTypeInto(d, wfFieldMaterials, " a/one.md, ,b/two.csv ,")
	wfTypeInto(d, wfFieldGoal, "Journal article in English")
	wfTypeInto(d, wfFieldDone, "reviewers accept")
	d.group = "sci"
	o, err := d.options()
	if err != nil {
		t.Fatal(err)
	}
	exp := workflow.CreateOptions{Kind: workflow.KindWriting, Repo: "/repo/papers", TargetRef: "paper/main.tex",
		Rules: "rules/style.md", Materials: []string{"a/one.md", "b/two.csv"},
		Goal: "Journal article in English", DoneWhen: "reviewers accept", Group: "sci"}
	if !reflect.DeepEqual(o, exp) {
		t.Fatalf("options = %+v, want %+v", o, exp)
	}
	view := stripAnsi(d.View())
	assertContains(t, view, "Manuscript", "Rules", "Materials")
}

func TestWorkflowDialog_WritingNeedsAManuscript(t *testing.T) {
	d := newWorkflowDialog(wfWritingKind(t), "/repo")
	wfTypeInto(d, wfFieldGoal, "an article")
	_, err := d.options()
	if err == nil || !strings.Contains(err.Error(), "manuscript") {
		t.Fatalf("err = %v, want one naming the manuscript", err)
	}
}

func TestWorkflowDialog_OtherFormsHaveNoWritingFields(t *testing.T) {
	for _, k := range []workflow.Kind{wfReviewKind(t), wfCodeKind(t)} {
		d := newWorkflowDialog(k, "/r")
		if d.indexOf(wfFieldRules) >= 0 || d.indexOf(wfFieldMaterials) >= 0 {
			t.Errorf("%s form has writing fields: %v", k.ID, d.order)
		}
		wfTypeInto(d, wfFieldGoal, "g")
		wfTypeInto(d, wfFieldTarget, "t")
		if k.Family == workflow.FamilyCode {
			wfTypeInto(d, wfFieldCheck, "true")
		}
		o, err := d.options()
		if err != nil || o.Rules != "" || o.Materials != nil {
			t.Errorf("%s: options = %+v, %v", k.ID, o, err)
		}
	}
}

func TestWorkflowWritingBlock(t *testing.T) {
	running := writingWorkflowView()
	assertContains(t, strings.Join(wfRows(workflowBlockLinesFor(running, workflowDetail{}, "", 90)), "\n"),
		"lead", "evidenc", "blocked: sources unreadable")
	if got := workflowSelectedStep(running, ""); got == nil || got.Role != workflow.RoleEvidence {
		t.Errorf("retry step = %v, want the blocked evidence step", got)
	}

	ready := func(reason string) workflow.View {
		v := writingWorkflowView()
		v.Workflow.State, v.Workflow.Phase, v.Workflow.Reason = workflow.StateReady, workflow.PhaseDone, reason
		v.Workflow.ResultCommit = "abcdef1234567890"
		v.Running = nil
		return v
	}
	gaps := strings.Join(wfRows(workflowBlockLinesFor(ready("evidence_gaps: 3 claims lack a source"), workflowDetail{}, "", 90)), "\n")
	assertContains(t, gaps, "result: /w/wfw1/result.md", "commit abcdef1 on wf/wfw1-writing", "evidence_gaps: 3 claims lack a source")
	done := strings.Join(wfRows(workflowBlockLinesFor(ready("completed"), workflowDetail{}, "", 90)), "\n")
	assertContains(t, done, "result: /w/wfw1/result.md", "commit abcdef1")
	if strings.Contains(done, "completed") {
		t.Errorf("a completed text needs no summary: %q", done)
	}
	if strings.Contains(done, "checks") || strings.Contains(done, "Candidate") {
		t.Errorf("a writing workflow shows no code checks: %q", done)
	}
}

func TestWorkflowWritingHeader(t *testing.T) {
	v := writingWorkflowView()
	got := stripAnsi(workflowHeaderLine(v, false, 80))
	assertContains(t, got, "Writing publication paper", "blocked · evidence")
	if strings.Contains(got, "attempt ") {
		t.Errorf("a writing workflow has no fix attempts: %q", got)
	}
}
