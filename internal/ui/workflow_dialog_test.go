package ui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func wfReviewKind(t *testing.T) workflow.Kind {
	t.Helper()
	k, ok := workflow.LookupKind(workflow.KindReview)
	if !ok {
		t.Fatal("no review kind in the catalog")
	}
	return k
}

func wfTypeInto(d *workflowDialog, f workflowDialogField, text string) {
	d.setFocus(d.indexOf(f))
	if f == wfFieldGoal {
		d.goal.SetValue(text)
		return
	}
	d.input(f).SetValue(text)
}

func wfIndexOfField(f workflowDialogField) int {
	for i, o := range workflowDialogOrder {
		if o == f {
			return i
		}
	}
	return -1
}

func wfFilledDialog(t *testing.T) *workflowDialog {
	t.Helper()
	d := newWorkflowDialog(wfReviewKind(t), "/repo/prplmesh")
	wfTypeInto(d, wfFieldTarget, "feature/steering")
	wfTypeInto(d, wfFieldGoal, "Review the band steering fix")
	wfTypeInto(d, wfFieldDone, "every finding has a ruling")
	return d
}

func TestWorkflowDialog_Options(t *testing.T) {
	tests := []struct {
		name    string
		edit    func(d *workflowDialog)
		want    workflow.CreateOptions
		wantErr string
	}{
		{"filled form", func(d *workflowDialog) {}, workflow.CreateOptions{
			Kind: "review", Repo: "/repo/prplmesh", TargetRef: "feature/steering",
			Goal: "Review the band steering fix", DoneWhen: "every finding has a ruling"}, ""},
		{"an empty target stays empty", func(d *workflowDialog) {
			wfTypeInto(d, wfFieldTarget, "  ")
		}, workflow.CreateOptions{Kind: "review", Repo: "/repo/prplmesh", Goal: "Review the band steering fix", DoneWhen: "every finding has a ruling"}, ""},
		{"done when is optional", func(d *workflowDialog) { wfTypeInto(d, wfFieldDone, "") }, workflow.CreateOptions{
			Kind: "review", Repo: "/repo/prplmesh", TargetRef: "feature/steering", Goal: "Review the band steering fix"}, ""},
		{"goal is required", func(d *workflowDialog) { wfTypeInto(d, wfFieldGoal, "  ") }, workflow.CreateOptions{}, "needs a goal"},
		{"project is required", func(d *workflowDialog) { wfTypeInto(d, wfFieldProject, "") }, workflow.CreateOptions{}, "project directory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := wfFilledDialog(t)
			tt.edit(d)
			got, err := d.options()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind != tt.want.Kind || got.Repo != tt.want.Repo || got.TargetRef != tt.want.TargetRef ||
				got.Goal != tt.want.Goal || got.DoneWhen != tt.want.DoneWhen {
				t.Errorf("options = %+v, want %+v", got, tt.want)
			}
			if got.Roles.Code.Tool != "" || got.Profile.Name != "" || got.FixLimit != nil {
				t.Errorf("a built-in workflow is not configured by the form: %+v", got)
			}
		})
	}
}

func TestWorkflowDialog_Keys(t *testing.T) {
	d := newWorkflowDialog(wfReviewKind(t), "/r")
	tests := []struct {
		name       string
		focus      workflowDialogField
		key        tea.KeyMsg
		wantSubmit bool
		wantClose  bool
		wantField  workflowDialogField
	}{
		{"esc closes", wfFieldProject, tea.KeyMsg{Type: tea.KeyEsc}, false, true, wfFieldProject},
		{"enter submits from a line field", wfFieldDone, tea.KeyMsg{Type: tea.KeyEnter}, true, false, wfFieldDone},
		{"enter in the goal is a newline", wfFieldGoal, tea.KeyMsg{Type: tea.KeyEnter}, false, false, wfFieldGoal},
		{"ctrl+s submits from the goal", wfFieldGoal, tea.KeyMsg{Type: tea.KeyCtrlS}, true, false, wfFieldGoal},
		{"tab moves on", wfFieldTarget, tea.KeyMsg{Type: tea.KeyTab}, false, false, wfFieldGoal},
		{"down moves on", wfFieldProject, tea.KeyMsg{Type: tea.KeyDown}, false, false, wfFieldTarget},
		{"shift+tab moves back", wfFieldDone, tea.KeyMsg{Type: tea.KeyShiftTab}, false, false, wfFieldGoal},
		{"tab wraps", wfFieldDone, tea.KeyMsg{Type: tea.KeyTab}, false, false, wfFieldProject},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d.setFocus(wfIndexOfField(tt.focus))
			submit, closeForm, _ := d.Update(tt.key)
			if submit != tt.wantSubmit || closeForm != tt.wantClose || d.field() != tt.wantField {
				t.Errorf("submit=%v close=%v field=%v, want %v %v %v", submit, closeForm, d.field(), tt.wantSubmit, tt.wantClose, tt.wantField)
			}
		})
	}
	d.creating = true
	if submit, closeForm, cmd := d.Update(tea.KeyMsg{Type: tea.KeyEsc}); submit || closeForm || cmd != nil {
		t.Error("a form that is creating must ignore keys")
	}
}

// A code workflow's target is the branch its result goes to: it starts as
// the project's current branch.
func TestWorkflowDialog_TargetDefaultsToTheCurrentBranch(t *testing.T) {
	d := newWorkflowDialog(wfCodeKind(t), "/repo")
	// The branch read answers for another project (the user retyped it): ignored.
	d.SetBranch(workflowBranchMsg{repo: "/elsewhere", branch: "main"})
	if d.target.Value() != "" {
		t.Fatalf("a stale answer filled the target: %q", d.target.Value())
	}
	d.SetBranch(workflowBranchMsg{repo: "/repo", branch: "master"})
	if d.target.Value() != "master" || !d.targetAuto {
		t.Fatalf("target = %q auto=%v", d.target.Value(), d.targetAuto)
	}
	// A new project may replace what was filled in; what the user typed stays.
	d.SetBranch(workflowBranchMsg{repo: "/repo", branch: "develop"})
	if d.target.Value() != "develop" {
		t.Errorf("auto target not refreshed: %q", d.target.Value())
	}
	d.setFocus(wfIndexOfField(wfFieldTarget))
	d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	d.SetBranch(workflowBranchMsg{repo: "/repo", branch: "other"})
	if !strings.Contains(d.target.Value(), "x") || d.targetAuto {
		t.Errorf("a typed target was overwritten: %q", d.target.Value())
	}
}

// A review's target is whatever the user names: the form neither reads nor
// fills in a branch, and says what an empty target and base mean.
func TestWorkflowDialog_ReviewTargetIsNotABranch(t *testing.T) {
	d := newWorkflowDialog(wfReviewKind(t), "/repo")
	if d.branchCmd() != nil {
		t.Error("a review's form read the current branch")
	}
	d.SetBranch(workflowBranchMsg{repo: "/repo", branch: "master"})
	if d.target.Value() != "" || d.targetAuto {
		t.Fatalf("a review's target was filled in: %q", d.target.Value())
	}
	if !strings.Contains(d.target.Placeholder, "whole project") {
		t.Errorf("placeholder %q", d.target.Placeholder)
	}
	if strings.Contains(stripAnsi(d.View()), "Against") {
		t.Error("the form still asks what to compare with: a branch's base is found from its history")
	}
	wfTypeInto(d, wfFieldTarget, "CI logs of run 4821")
	wfTypeInto(d, wfFieldGoal, "why does the build hang")
	o, err := d.options()
	if err != nil || o.TargetRef != "CI logs of run 4821" {
		t.Fatalf("options %+v, %v", o, err)
	}
}

func TestWorkflowDialog_ViewFitsAndShowsTheForm(t *testing.T) {
	d := wfFilledDialog(t)
	k := wfReviewKind(t)
	for _, size := range [][2]int{{120, 40}, {80, 24}, {64, 18}} {
		d.setSize(size[0], size[1])
		out := d.View()
		plainOut := stripAnsi(out)
		if size[1] >= 24 {
			assertContains(t, plainOut, k.Title, k.Price, "lead Opus 5.5 (xhigh)", "Project", "/repo/prplmesh", "Target", "feature/steering",
				"Goal", "Review the band", "Done when", "every finding", "Enter start", "rough estimate")
		}
		if h := len(strings.Split(strings.TrimSuffix(out, "\n"), "\n")); h > size[1] {
			t.Errorf("%dx%d: dialog is %d rows", size[0], size[1], h)
		}
		for _, row := range strings.Split(out, "\n") {
			if w := cellWidth(row); w > size[0] {
				t.Errorf("%dx%d: row is %d cells wide", size[0], size[1], w)
			}
		}
	}
	d.err = "feature/x and main have no common history"
	d.setSize(120, 40)
	assertContains(t, stripAnsi(d.View()), "no common history")
}

// panelWithDialog opens the form of the first catalog kind on a panel over a
// fake source.
func panelWithDialog(t *testing.T) (*WorkflowPanel, *fakeWorkflowSource) {
	t.Helper()
	src := &fakeWorkflowSource{}
	p := NewWorkflowPanel(src, nil)
	p.SetSize(120, 40)
	p.SetRepoDefault("/repo/prplmesh")
	p.Show()
	p.SetViews(nil, nil)
	p.Update(wfKey("enter"))
	if p.mode != workflowModeCreate || p.dialog == nil {
		t.Fatalf("enter on the catalog did not open the form: mode=%v", p.mode)
	}
	return p, src
}

func TestWorkflowPanel_NewWorkflowCreatesThroughTheSource(t *testing.T) {
	p, src := panelWithDialog(t)
	if p.dialog.kind.ID != workflow.KindReview {
		t.Fatalf("form kind = %q, want the highlighted catalog row", p.dialog.kind.ID)
	}
	wfTypeInto(p.dialog, wfFieldGoal, "Review the steering fix")
	wfTypeInto(p.dialog, wfFieldTarget, "master")

	_, cmd := p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !p.dialog.creating {
		t.Fatal("Enter did not start creating")
	}
	if len(src.created) != 0 {
		t.Fatal("Update itself called Create")
	}
	if _, again := p.Update(tea.KeyMsg{Type: tea.KeyEnter}); again != nil {
		t.Error("a second Enter while creating must do nothing")
	}
	msg := cmd()
	if len(src.created) != 1 {
		t.Fatalf("Create called %d times", len(src.created))
	}
	if o := src.created[0]; o.Kind != "review" || o.Repo != "/repo/prplmesh" || o.TargetRef != "master" || o.Goal != "Review the steering fix" {
		t.Errorf("CreateOptions = %+v", o)
	}
	_, _ = p.Handle(msg)
	if p.mode != workflowModeList || p.dialog != nil {
		t.Errorf("the form must close once created: mode=%v", p.mode)
	}
	assertContains(t, p.status, "created", "wfnew")
	if p.selID != "wfnew" || !p.inList {
		t.Errorf("the new workflow must be highlighted in the list, selID=%q inList=%v", p.selID, p.inList)
	}
}

func TestWorkflowPanel_NewWorkflowErrorsStayInTheForm(t *testing.T) {
	p, src := panelWithDialog(t)

	// A form error is shown at once and nothing is created.
	_, cmd := p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || len(src.created) != 0 {
		t.Fatal("an empty goal must not reach Create")
	}
	assertContains(t, stripAnsi(p.View()), "a workflow needs a goal")

	// An error from Create keeps what was typed and lets the user retry.
	wfTypeInto(p.dialog, wfFieldGoal, "g")
	wfTypeInto(p.dialog, wfFieldDone, "") // Enter submits from a line field, not from the goal
	src.err = errors.New("feature has no commits beyond main: nothing to review")
	_, cmd = p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	_, _ = p.Handle(cmd())
	if p.mode != workflowModeCreate || p.dialog.creating {
		t.Fatalf("mode=%v creating=%v after a failed create", p.mode, p.dialog.creating)
	}
	assertContains(t, stripAnsi(p.View()), "nothing to review")
	if p.dialog.goal.Value() != "g" {
		t.Errorf("the goal was lost: %q", p.dialog.goal.Value())
	}
	src.err = nil
	_, cmd = p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	_, _ = p.Handle(cmd())
	if p.mode != workflowModeList {
		t.Error("the retry did not succeed")
	}
}

func TestWorkflowPanel_NewWorkflowEscCancels(t *testing.T) {
	p, src := panelWithDialog(t)
	_, _ = p.Handle(workflowBranchMsg{repo: "/repo/prplmesh", branch: "master"})
	if p.dialog.target.Value() != "" {
		t.Errorf("a review's target was filled with a branch: %q", p.dialog.target.Value())
	}
	p.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if p.mode != workflowModeList || p.dialog != nil || len(src.created) != 0 {
		t.Error("Esc must close the form without creating")
	}
	// A late branch answer after the form closed is harmless.
	_, _ = p.Handle(workflowBranchMsg{repo: "/repo/prplmesh", branch: "master"})
}

// A value longer than its field scrolls inside the field: no row may outgrow
// the box and the form's height must not change as the user types.
func TestWorkflowDialog_LongValuesStayInsideTheBox(t *testing.T) {
	long := strings.Repeat("0123456789 ", 20)
	for _, size := range [][2]int{{120, 40}, {80, 24}, {64, 20}} {
		d := newWorkflowDialog(wfReviewKind(t), "")
		d.setSize(size[0], size[1])
		empty := d.View()
		rowsOf := func(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }

		wfTypeInto(d, wfFieldProject, "/"+strings.ReplaceAll(long, " ", "/"))
		wfTypeInto(d, wfFieldTarget, long)
		wfTypeInto(d, wfFieldGoal, long+"\n"+long+"\n"+long+"\n"+long)
		wfTypeInto(d, wfFieldDone, long)
		for focus := range d.order {
			d.setFocus(focus)
			full := d.View()
			if len(rowsOf(full)) != len(rowsOf(empty)) {
				t.Errorf("%dx%d focus %d: the dialog is %d rows with long values, %d when empty", size[0], size[1], focus, len(rowsOf(full)), len(rowsOf(empty)))
			}
			for _, row := range rowsOf(full) {
				if w := cellWidth(row); w > size[0] {
					t.Fatalf("%dx%d focus %d: row is %d cells wide: %q", size[0], size[1], focus, w, stripAnsi(row))
				}
			}
		}
	}
}

func TestWorkflowDialog_EmptyFormFitsNarrowScreens(t *testing.T) {
	for _, size := range [][2]int{{64, 18}, {60, 16}, {80, 24}} {
		d := newWorkflowDialog(wfReviewKind(t), "")
		d.setSize(size[0], size[1])
		for _, row := range strings.Split(strings.TrimSuffix(d.View(), "\n"), "\n") {
			if w := cellWidth(row); w > size[0] {
				t.Errorf("%dx%d: placeholder row is %d cells wide: %q", size[0], size[1], w, stripAnsi(row))
			}
		}
	}
}
