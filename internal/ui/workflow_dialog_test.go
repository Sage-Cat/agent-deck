package ui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func wfTestSettings() session.WorkflowSettings {
	limit := 3
	return session.WorkflowSettings{
		DefaultPreset: "claude-thinks-codex-codes",
		FixLimit:      &limit,
		Presets: map[string]session.WorkflowPreset{
			"claude-thinks-codex-codes": {
				Think:  &session.WorkflowRole{Tool: "claude", Account: "personal", Model: "opus-5.5", Effort: "high"},
				Code:   session.WorkflowRole{Tool: "codex", Model: "gpt-6.2-sol", Effort: "xhigh"},
				Review: session.WorkflowRole{Tool: "claude", Account: "personal", Model: "fable-5.2", Effort: "medium"},
			},
			"solo": {
				Code:   session.WorkflowRole{Tool: "codex"},
				Review: session.WorkflowRole{Tool: "claude"},
			},
		},
	}
}

func wfTypeInto(d *workflowDialog, f workflowDialogField, text string) {
	d.setFocus(wfIndexOfField(f))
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
	d := newWorkflowDialog(wfTestSettings(), "/repo/prplmesh")
	wfTypeInto(d, wfFieldTarget, "master")
	wfTypeInto(d, wfFieldGoal, "Fix band steering after agent reconnect")
	wfTypeInto(d, wfFieldDone, "tt test steering_reconnect passes on DEMO")
	wfTypeInto(d, wfFieldProfile, "prplmesh-demo")
	return d
}

func TestWorkflowDialog_BuildsCreateOptionsFromTheFormAndPreset(t *testing.T) {
	cfg := wfTestSettings()
	d := wfFilledDialog(t)
	req, err := d.request(cfg)
	if err != nil {
		t.Fatal(err)
	}
	prof := workflow.Profile{Name: "prplmesh-demo", Checks: []workflow.Check{{Name: "build", Argv: []string{"make"}}}}
	o := req.options(prof)

	if o.Repo != "/repo/prplmesh" || o.TargetRef != "master" || o.Kind != "feature" {
		t.Errorf("where: repo=%q target=%q kind=%q", o.Repo, o.TargetRef, o.Kind)
	}
	if o.Goal != "Fix band steering after agent reconnect" || o.DoneWhen != "tt test steering_reconnect passes on DEMO" {
		t.Errorf("what: goal=%q done=%q", o.Goal, o.DoneWhen)
	}
	if o.Preset != "claude-thinks-codex-codes" {
		t.Errorf("preset = %q", o.Preset)
	}
	wantThink := workflow.Assignment{Tool: "claude", Account: "personal", Model: "opus-5.5", Effort: "high"}
	if o.Roles.Think == nil || *o.Roles.Think != wantThink {
		t.Errorf("think = %+v", o.Roles.Think)
	}
	if want := (workflow.Assignment{Tool: "codex", Model: "gpt-6.2-sol", Effort: "xhigh"}); o.Roles.Code != want {
		t.Errorf("code = %+v, want %+v", o.Roles.Code, want)
	}
	if want := (workflow.Assignment{Tool: "claude", Account: "personal", Model: "fable-5.2", Effort: "medium"}); o.Roles.Review != want {
		t.Errorf("review = %+v, want %+v", o.Roles.Review, want)
	}
	if o.FixLimit == nil || *o.FixLimit != 3 {
		t.Errorf("fix limit = %v, want the configured 3", o.FixLimit)
	}
	if o.ProfileName != "prplmesh-demo" || len(o.Profile.Checks) != 1 {
		t.Errorf("profile = %q %+v", o.ProfileName, o.Profile)
	}
}

func TestWorkflowDialog_PresetCycleRefillsTheRoles(t *testing.T) {
	d := newWorkflowDialog(wfTestSettings(), "/r")
	if d.presetName() != "claude-thinks-codex-codes" {
		t.Fatalf("default preset = %q", d.presetName())
	}
	if d.think.Value() != "claude:personal:opus-5.5:high" || d.code.Value() != "codex::gpt-6.2-sol:xhigh" {
		t.Errorf("role fields not prefilled: think=%q code=%q", d.think.Value(), d.code.Value())
	}
	// An edit is overwritten by choosing a preset: the preset is the base.
	d.code.SetValue("something-else")
	d.setFocus(wfIndexOfField(wfFieldPreset))
	d.Update(tea.KeyMsg{Type: tea.KeyRight})
	if d.presetName() != "solo" || d.code.Value() != "codex" || d.review.Value() != "claude" {
		t.Fatalf("after ▶: preset=%q code=%q review=%q", d.presetName(), d.code.Value(), d.review.Value())
	}
	if d.think.Value() != "" {
		t.Errorf("a preset without a planner must clear think, got %q", d.think.Value())
	}
	d.Update(tea.KeyMsg{Type: tea.KeyRight}) // wraps
	d.Update(tea.KeyMsg{Type: tea.KeyLeft})
	if d.presetName() != "solo" {
		t.Errorf("◀ ▶ do not cycle both ways: %q", d.presetName())
	}
}

func TestWorkflowDialog_RoleOverridesAndNoPlanner(t *testing.T) {
	cfg := wfTestSettings()
	presetThink := workflow.Assignment{Tool: "claude", Account: "personal", Model: "opus-5.5", Effort: "high"}
	tests := []struct {
		name      string
		edit      func(d *workflowDialog)
		wantThink *workflow.Assignment
		wantCode  workflow.Assignment
		wantErr   string
	}{
		{"override code only", func(d *workflowDialog) { wfTypeInto(d, wfFieldCode, "gemini:work:flash:low") },
			&presetThink, workflow.Assignment{Tool: "gemini", Account: "work", Model: "flash", Effort: "low"}, ""},
		{"empty think drops the planner", func(d *workflowDialog) { wfTypeInto(d, wfFieldThink, "") },
			nil, workflow.Assignment{Tool: "codex", Model: "gpt-6.2-sol", Effort: "xhigh"}, ""},
		{"tool alone", func(d *workflowDialog) { wfTypeInto(d, wfFieldCode, "codex") },
			&presetThink, workflow.Assignment{Tool: "codex"}, ""},
		{"empty code is refused", func(d *workflowDialog) { wfTypeInto(d, wfFieldCode, "") }, nil, workflow.Assignment{}, "implementer"},
		{"role without a tool", func(d *workflowDialog) { wfTypeInto(d, wfFieldReview, ":acct") }, nil, workflow.Assignment{}, "no tool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := wfFilledDialog(t)
			tt.edit(d)
			req, err := d.request(cfg)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.wantThink == nil && req.Roles.Think != nil:
				t.Errorf("think = %+v, want no planner", *req.Roles.Think)
			case tt.wantThink != nil && (req.Roles.Think == nil || *req.Roles.Think != *tt.wantThink):
				t.Errorf("think = %+v, want %+v", req.Roles.Think, *tt.wantThink)
			}
			if req.Roles.Code != tt.wantCode {
				t.Errorf("code = %+v, want %+v", req.Roles.Code, tt.wantCode)
			}
		})
	}
}

func TestWorkflowDialog_ChecksProfileAndFixLimit(t *testing.T) {
	cfg := wfTestSettings()
	tests := []struct {
		name    string
		edit    func(d *workflowDialog)
		check   string // expected ad-hoc check name, "" for none
		limit   int
		wantErr string
	}{
		{"profile only", func(d *workflowDialog) {}, "", 3, ""},
		{"ad hoc check without a profile", func(d *workflowDialog) {
			wfTypeInto(d, wfFieldProfile, "")
			wfTypeInto(d, wfFieldCheck, "unit=go test ./...")
		}, "unit", 3, ""},
		{"nothing to verify with", func(d *workflowDialog) { wfTypeInto(d, wfFieldProfile, "") }, "", 0, "profile or a check"},
		{"malformed check", func(d *workflowDialog) { wfTypeInto(d, wfFieldCheck, "no-equals-sign") }, "", 0, "NAME=SHELL-COMMAND"},
		{"empty command", func(d *workflowDialog) { wfTypeInto(d, wfFieldCheck, "unit=") }, "", 0, "NAME=SHELL-COMMAND"},
		{"fix limit", func(d *workflowDialog) { wfTypeInto(d, wfFieldFixLimit, "0") }, "", 0, ""},
		{"fix limit too high", func(d *workflowDialog) { wfTypeInto(d, wfFieldFixLimit, "11") }, "", 0, "0 to 10"},
		{"fix limit not a number", func(d *workflowDialog) { wfTypeInto(d, wfFieldFixLimit, "x") }, "", 0, "0 to 10"},
		{"no goal", func(d *workflowDialog) { wfTypeInto(d, wfFieldGoal, "  \n ") }, "", 0, "needs a goal"},
		{"no project", func(d *workflowDialog) { wfTypeInto(d, wfFieldProject, "") }, "", 0, "project"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := wfFilledDialog(t)
			tt.edit(d)
			req, err := d.request(cfg)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if req.FixLimit != tt.limit {
				t.Errorf("fix limit = %d, want %d", req.FixLimit, tt.limit)
			}
			switch {
			case tt.check == "" && len(req.Checks) != 0:
				t.Errorf("unexpected checks %+v", req.Checks)
			case tt.check != "":
				c := req.Checks[0]
				if c.Name != tt.check || len(c.Argv) != 3 || c.Argv[0] != "sh" || c.Argv[1] != "-c" || c.Argv[2] != "go test ./..." {
					t.Errorf("check = %+v", c)
				}
			}
		})
	}
}

func TestWorkflowDialog_NoPresetsMeansRolesAreTyped(t *testing.T) {
	d := newWorkflowDialog(session.WorkflowSettings{}, "/r")
	if d.presetIdx != -1 || d.code.Value() != "" {
		t.Fatalf("presetIdx=%d code=%q", d.presetIdx, d.code.Value())
	}
	wfTypeInto(d, wfFieldGoal, "g")
	wfTypeInto(d, wfFieldProfile, "p")
	if _, err := d.request(session.WorkflowSettings{}); err == nil || !strings.Contains(err.Error(), "implementer") {
		t.Errorf("err = %v, want the implementer/reviewer message", err)
	}
	wfTypeInto(d, wfFieldCode, "codex")
	wfTypeInto(d, wfFieldReview, "claude")
	req, err := d.request(session.WorkflowSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if req.Preset != "" || req.Roles.Code.Tool != "codex" || req.Roles.Think != nil || req.FixLimit != 2 {
		t.Errorf("request = %+v", req)
	}
	if !strings.Contains(stripAnsi(d.View()), "none configured") {
		t.Error("the dialog does not say that no preset is configured")
	}
}

func TestWorkflowDialog_Keys(t *testing.T) {
	d := newWorkflowDialog(wfTestSettings(), "/r")
	enter := tea.KeyMsg{Type: tea.KeyEnter}

	// In the goal, Enter is a newline (the notes editor works the same way);
	// ctrl+s starts from there.
	d.setFocus(wfIndexOfField(wfFieldGoal))
	d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("one")})
	if submit, _, _ := d.Update(enter); submit {
		t.Fatal("Enter in the goal must add a line, not start the workflow")
	}
	d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("two")})
	if got := d.goal.Value(); got != "one\ntwo" {
		t.Fatalf("goal = %q", got)
	}
	if submit, _, _ := d.Update(tea.KeyMsg{Type: tea.KeyCtrlS}); !submit {
		t.Error("ctrl+s must start the workflow from the goal")
	}

	// Anywhere else Enter starts it, Tab moves on, Esc closes.
	d.setFocus(wfIndexOfField(wfFieldDone))
	if submit, _, _ := d.Update(enter); !submit {
		t.Error("Enter on a single-line field must start the workflow")
	}
	d.Update(tea.KeyMsg{Type: tea.KeyTab})
	if d.field() != wfFieldProfile {
		t.Errorf("Tab went to %v", d.field())
	}
	d.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	d.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if d.field() != wfFieldGoal {
		t.Errorf("shift+Tab x2 went to %v", d.field())
	}
	if _, closed, _ := d.Update(tea.KeyMsg{Type: tea.KeyEsc}); !closed {
		t.Error("Esc must close the form")
	}

	// While creating, nothing is accepted: no second Create from a double Enter.
	d.creating = true
	if submit, closed, _ := d.Update(enter); submit || closed {
		t.Error("a key while creating must be ignored")
	}
}

func TestWorkflowDialog_TargetDefaultsToTheCurrentBranch(t *testing.T) {
	d := newWorkflowDialog(wfTestSettings(), "/repo")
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

func TestWorkflowDialog_LoadProfile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "demo.toml"), []byte("[[checks]]\nname = \"build\"\nargv = [\"make\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := func(name string) (string, error) { return filepath.Join(dir, name+".toml"), nil }
	adhoc := []workflow.Check{{Name: "unit", Argv: []string{"sh", "-c", "go test"}}}

	p, err := loadWorkflowProfile("demo", adhoc, path)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "demo" || len(p.Checks) != 2 || p.Checks[0].Name != "build" || p.Checks[1].Name != "unit" {
		t.Errorf("profile = %+v", p)
	}
	if _, err := loadWorkflowProfile("missing", nil, path); err == nil {
		t.Error("a missing profile file must be an error")
	}
	p, err = loadWorkflowProfile("", adhoc, path)
	if err != nil || len(p.Checks) != 1 {
		t.Errorf("ad hoc only: %+v %v", p, err)
	}
	if _, err := workflowProfileFile("../etc/passwd"); err == nil {
		t.Error("a profile name must not be a path")
	}
}

func TestWorkflowDialog_ViewFitsAndShowsTheForm(t *testing.T) {
	d := wfFilledDialog(t)
	for _, size := range [][2]int{{120, 40}, {80, 24}, {64, 18}} {
		d.setSize(size[0], size[1])
		out := d.View()
		plainOut := stripAnsi(out)
		if size[1] >= 24 {
			assertContains(t, plainOut, "New workflow", "Project", "/repo/prplmesh", "Target", "master",
				"Goal", "Fix band steering", "Done when", "Roles", "preset: claude-thinks-codex-codes", "◀ ▶",
				"think", "claude:personal:opus-5.5:high", "code", "review", "verify", "profile prplmesh-demo", "Enter start")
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
	d.err = "target nope does not resolve to a commit"
	d.setSize(120, 40)
	assertContains(t, stripAnsi(d.View()), "target nope does not resolve to a commit")
}

// panelWithDialog opens the form on a panel over a fake source.
func panelWithDialog(t *testing.T) (*WorkflowPanel, *fakeWorkflowSource) {
	t.Helper()
	src := &fakeWorkflowSource{}
	p := NewWorkflowPanel(src, nil)
	p.settings = wfTestSettings
	p.SetSize(120, 40)
	p.SetRepoDefault("/repo/prplmesh")
	p.Show()
	p.SetViews(nil, nil)
	_, cmd := p.Update(wfKey("n"))
	if cmd == nil || p.mode != workflowModeCreate || p.dialog == nil {
		t.Fatalf("n did not open the form: mode=%v cmd=%v", p.mode, cmd != nil)
	}
	return p, src
}

func TestWorkflowPanel_NewWorkflowCreatesThroughTheSource(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "prplmesh-demo.toml"), []byte("[[checks]]\nname = \"build\"\nargv = [\"make\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, src := panelWithDialog(t)
	p.profilePath = func(n string) (string, error) { return filepath.Join(dir, n+".toml"), nil }
	wfTypeInto(p.dialog, wfFieldGoal, "Fix band steering")
	wfTypeInto(p.dialog, wfFieldProfile, "prplmesh-demo")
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
	o := src.created[0]
	if o.Repo != "/repo/prplmesh" || o.TargetRef != "master" || o.Goal != "Fix band steering" || o.Preset != "claude-thinks-codex-codes" ||
		o.ProfileName != "prplmesh-demo" || len(o.Profile.Checks) != 1 || o.Roles.Code.Tool != "codex" || o.FixLimit == nil || *o.FixLimit != 3 {
		t.Errorf("CreateOptions = %+v", o)
	}
	_, _ = p.Handle(msg)
	if p.mode != workflowModeList || p.dialog != nil {
		t.Errorf("the form must close once created: mode=%v", p.mode)
	}
	assertContains(t, p.status, "created", "wfnew")
	if p.selID != "wfnew" {
		t.Errorf("the new workflow must be highlighted, selID=%q", p.selID)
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
	wfTypeInto(p.dialog, wfFieldCheck, "unit=go test")
	src.err = errors.New("target nope does not resolve to a commit")
	_, cmd = p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	_, _ = p.Handle(cmd())
	if p.mode != workflowModeCreate || p.dialog.creating {
		t.Fatalf("mode=%v creating=%v after a failed create", p.mode, p.dialog.creating)
	}
	assertContains(t, stripAnsi(p.View()), "target nope does not resolve to a commit")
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

func TestWorkflowPanel_NewWorkflowEscCancelsAndBranchFills(t *testing.T) {
	p, src := panelWithDialog(t)
	_, _ = p.Handle(workflowBranchMsg{repo: "/repo/prplmesh", branch: "master"})
	assertContains(t, stripAnsi(p.View()), "master")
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
		d := newWorkflowDialog(wfTestSettings(), "")
		d.setSize(size[0], size[1])
		empty := d.View()
		rowsOf := func(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }

		wfTypeInto(d, wfFieldProject, "/"+strings.ReplaceAll(long, " ", "/"))
		wfTypeInto(d, wfFieldTarget, long)
		wfTypeInto(d, wfFieldGoal, long+"\n"+long+"\n"+long+"\n"+long)
		wfTypeInto(d, wfFieldDone, long)
		wfTypeInto(d, wfFieldProfile, long)
		wfTypeInto(d, wfFieldCheck, long)
		wfTypeInto(d, wfFieldCode, long)
		wfTypeInto(d, wfFieldReview, long)
		for focus := range workflowDialogOrder {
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
		d := newWorkflowDialog(session.WorkflowSettings{}, "")
		d.setSize(size[0], size[1])
		for _, row := range strings.Split(strings.TrimSuffix(d.View(), "\n"), "\n") {
			if w := cellWidth(row); w > size[0] {
				t.Errorf("%dx%d: placeholder row is %d cells wide: %q", size[0], size[1], w, stripAnsi(row))
			}
		}
	}
}
