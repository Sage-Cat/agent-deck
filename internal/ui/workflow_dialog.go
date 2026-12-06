package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/git"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// workflowDialog is the "New workflow" form: where (repository, target
// branch), what (goal, done-when), how it is checked (a workflow profile
// and/or one ad-hoc check) and who does it (a preset of roles that can be
// overridden role by role). It builds workflow.CreateOptions; it creates
// nothing itself.
type workflowDialog struct {
	width, height int

	project, target, done, profile, check textinput.Model
	think, code, review, fixLimit         textinput.Model
	goal                                  textarea.Model

	presets         []workflow.Preset
	presetIdx       int // -1: no presets configured
	defaultFixLimit int

	focus int // index into workflowDialogOrder
	// targetAuto is true while the target holds the repository's current
	// branch that the dialog filled in, so a changed project may replace it.
	targetAuto bool
	creating   bool
	err        string
}

type workflowDialogField int

const (
	wfFieldProject workflowDialogField = iota
	wfFieldTarget
	wfFieldGoal
	wfFieldDone
	wfFieldProfile
	wfFieldCheck
	wfFieldPreset
	wfFieldThink
	wfFieldCode
	wfFieldReview
	wfFieldFixLimit
)

var workflowDialogOrder = []workflowDialogField{
	wfFieldProject, wfFieldTarget, wfFieldGoal, wfFieldDone, wfFieldProfile, wfFieldCheck,
	wfFieldPreset, wfFieldThink, wfFieldCode, wfFieldReview, wfFieldFixLimit,
}

// workflowBranchMsg carries the current branch of a repository, read in a
// command, for the dialog's target field.
type workflowBranchMsg struct {
	repo   string
	branch string
}

// workflowCreatedMsg is the result of creating a workflow.
type workflowCreatedMsg struct {
	id    string
	title string
	err   error
}

func newWorkflowInput(placeholder string, limit int) textinput.Model {
	ti := textinput.New()
	ti.Placeholder = placeholder
	ti.CharLimit = limit
	ti.Prompt = ""
	return ti
}

// newWorkflowDialog builds the form with the repository to use and the
// configured presets. The default preset (else the first) fills the roles.
func newWorkflowDialog(cfg session.WorkflowSettings, repo string) *workflowDialog {
	d := &workflowDialog{
		project:  newWorkflowInput("path inside the git repository", 512),
		target:   newWorkflowInput("branch the result is meant for (default: current branch)", 200),
		done:     newWorkflowInput("how you will know it is done", 500),
		profile:  newWorkflowInput("workflow profile name (optional)", 100),
		check:    newWorkflowInput("one more check, NAME=SHELL-COMMAND (optional)", 500),
		think:    newWorkflowInput("none: the goal goes to the implementer as written", 200),
		code:     newWorkflowInput("tool[:account[:model[:effort]]]", 200),
		review:   newWorkflowInput("tool[:account[:model[:effort]]]", 200),
		fixLimit: newWorkflowInput("", 2),
		goal:     textarea.New(),

		defaultFixLimit: workflow.DefaultFixLimit(cfg),
		presetIdx:       -1,
	}
	d.goal.ShowLineNumbers = false
	d.goal.Prompt = ""
	d.goal.Placeholder = "what to achieve"
	d.goal.SetHeight(3)
	d.goal.CharLimit = 0
	d.project.SetValue(repo)
	d.fixLimit.SetValue(strconv.Itoa(d.defaultFixLimit))

	presets, err := workflow.PresetsFrom(cfg)
	if err != nil {
		d.err = err.Error()
	}
	d.presets = presets
	if len(presets) > 0 {
		d.presetIdx = 0
		for i, p := range presets {
			if p.Name == cfg.DefaultPreset {
				d.presetIdx = i
			}
		}
		d.applyPreset()
	}
	d.setSize(0, 0)
	d.setFocus(0)
	return d
}

// applyPreset fills the role fields from the current preset.
func (d *workflowDialog) applyPreset() {
	if d.presetIdx < 0 || d.presetIdx >= len(d.presets) {
		return
	}
	r := d.presets[d.presetIdx].Roles
	d.think.SetValue("")
	if r.Think != nil {
		d.think.SetValue(r.Think.String())
	}
	d.code.SetValue(r.Code.String())
	d.review.SetValue(r.Review.String())
}

func (d *workflowDialog) presetName() string {
	if d.presetIdx < 0 || d.presetIdx >= len(d.presets) {
		return ""
	}
	return d.presets[d.presetIdx].Name
}

func (d *workflowDialog) cyclePreset(delta int) {
	if len(d.presets) == 0 {
		return
	}
	d.presetIdx = (d.presetIdx + delta + len(d.presets)) % len(d.presets)
	d.applyPreset()
}

func (d *workflowDialog) field() workflowDialogField { return workflowDialogOrder[d.focus] }

func (d *workflowDialog) input(f workflowDialogField) *textinput.Model {
	switch f {
	case wfFieldProject:
		return &d.project
	case wfFieldTarget:
		return &d.target
	case wfFieldDone:
		return &d.done
	case wfFieldProfile:
		return &d.profile
	case wfFieldCheck:
		return &d.check
	case wfFieldThink:
		return &d.think
	case wfFieldCode:
		return &d.code
	case wfFieldReview:
		return &d.review
	case wfFieldFixLimit:
		return &d.fixLimit
	}
	return nil
}

func (d *workflowDialog) setFocus(i int) {
	d.focus = (i + len(workflowDialogOrder)) % len(workflowDialogOrder)
	for _, f := range workflowDialogOrder {
		if in := d.input(f); in != nil {
			in.Blur()
		}
	}
	d.goal.Blur()
	if f := d.field(); f == wfFieldGoal {
		d.goal.Focus()
	} else if in := d.input(f); in != nil {
		in.Focus()
	}
}

// move changes the focused field; leaving the project field asks for the
// target's default again.
func (d *workflowDialog) move(delta int) tea.Cmd {
	from := d.field()
	d.setFocus(d.focus + delta)
	if from == wfFieldProject {
		return d.branchCmd()
	}
	return nil
}

// branchCmd reads the project's current branch when the target is empty or
// still the one filled in earlier.
func (d *workflowDialog) branchCmd() tea.Cmd {
	repo := strings.TrimSpace(d.project.Value())
	if repo == "" || (strings.TrimSpace(d.target.Value()) != "" && !d.targetAuto) {
		return nil
	}
	return workflowBranchCmd(repo)
}

// workflowBranchCmd reads the current branch of the repository at repo.
func workflowBranchCmd(repo string) tea.Cmd {
	return func() tea.Msg {
		branch, err := git.GetCurrentBranch(expandWorkflowPath(repo))
		if err != nil || branch == "HEAD" { // not a repository, or a detached HEAD
			return workflowBranchMsg{repo: repo}
		}
		return workflowBranchMsg{repo: repo, branch: branch}
	}
}

// SetBranch fills the target with the repository's current branch when the
// answer is still for the project shown and the user has not typed a target.
func (d *workflowDialog) SetBranch(m workflowBranchMsg) {
	if m.branch == "" || strings.TrimSpace(d.project.Value()) != m.repo {
		return
	}
	if cur := strings.TrimSpace(d.target.Value()); cur != "" && !d.targetAuto {
		return
	}
	d.target.SetValue(m.branch)
	d.targetAuto = true
}

// workflowCreateRequest is what the form asks for, checked but not yet
// joined with the profile file.
type workflowCreateRequest struct {
	Repo        string
	Target      string
	Goal        string
	DoneWhen    string
	ProfileName string
	Checks      []workflow.Check
	Roles       workflow.Roles
	Preset      string
	FixLimit    int
}

// request checks the form and returns what to create. Roles resolve through
// the same function as `agent-deck workflow create`, so a preset, an
// override, "none" for no planner and the error messages behave the same.
func (d *workflowDialog) request(cfg session.WorkflowSettings) (workflowCreateRequest, error) {
	var r workflowCreateRequest
	r.Goal = strings.TrimSpace(d.goal.Value())
	if r.Goal == "" {
		return r, fmt.Errorf("a workflow needs a goal")
	}
	r.Repo = expandWorkflowPath(strings.TrimSpace(d.project.Value()))
	if r.Repo == "" {
		return r, fmt.Errorf("a workflow needs a project directory")
	}
	r.Target = strings.TrimSpace(d.target.Value())
	r.DoneWhen = strings.TrimSpace(d.done.Value())
	r.ProfileName = strings.TrimSpace(d.profile.Value())
	if c := strings.TrimSpace(d.check.Value()); c != "" {
		name, cmd, ok := strings.Cut(c, "=")
		name, cmd = strings.TrimSpace(name), strings.TrimSpace(cmd)
		if !ok || name == "" || cmd == "" {
			return r, fmt.Errorf("check %q: want NAME=SHELL-COMMAND", c)
		}
		r.Checks = append(r.Checks, workflow.Check{Name: name, Argv: []string{"sh", "-c", cmd}})
	}
	if r.ProfileName == "" && len(r.Checks) == 0 {
		return r, fmt.Errorf("add a workflow profile or a check: the verifier needs something to run")
	}
	r.FixLimit = d.defaultFixLimit
	if v := strings.TrimSpace(d.fixLimit.Value()); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 10 {
			return r, fmt.Errorf("fix limit %q: want a number from 0 to 10", v)
		}
		r.FixLimit = n
	}
	think := strings.TrimSpace(d.think.Value())
	if think == "" {
		think = "none" // an empty field is "no planner", not "from the preset"
	}
	// An emptied field is an error, not "take the preset's": ResolveRoles
	// reads an empty override as "from the preset", and a role must never be
	// assigned by something the form no longer shows.
	for _, role := range []struct{ name, val string }{{"implementer (code)", d.code.Value()}, {"reviewer (review)", d.review.Value()}} {
		if strings.TrimSpace(role.val) == "" {
			return r, fmt.Errorf("assign the %s: tool[:account[:model[:effort]]]", role.name)
		}
	}
	roles, preset, err := workflow.ResolveRoles(cfg, workflow.RoleChoice{
		Preset: d.presetName(),
		Think:  think,
		Code:   strings.TrimSpace(d.code.Value()),
		Review: strings.TrimSpace(d.review.Value()),
	})
	if err != nil {
		return r, err
	}
	r.Roles, r.Preset = roles, preset
	return r, nil
}

// options joins the request with the loaded profile.
func (r workflowCreateRequest) options(prof workflow.Profile) workflow.CreateOptions {
	limit := r.FixLimit
	return workflow.CreateOptions{
		Repo: r.Repo, TargetRef: r.Target, Goal: r.Goal, DoneWhen: r.DoneWhen, Kind: "feature",
		Profile: prof, ProfileName: prof.Name, Roles: r.Roles, Preset: r.Preset, FixLimit: &limit,
	}
}

// loadWorkflowProfile reads the named profile file and adds the ad-hoc
// checks, as the CLI does. path maps a profile name to its file.
func loadWorkflowProfile(name string, adhoc []workflow.Check, path func(string) (string, error)) (workflow.Profile, error) {
	var prof workflow.Profile
	if name != "" {
		p, err := path(name)
		if err != nil {
			return prof, err
		}
		if prof, err = workflow.LoadProfile(p); err != nil {
			return prof, err
		}
		if prof.Name == "" {
			prof.Name = name
		}
	}
	prof.Checks = append(prof.Checks, adhoc...)
	return prof, nil
}

// workflowProfileFile is where a named profile lives:
// <config dir>/workflow-profiles/<name>.toml, the place the CLI reads.
func workflowProfileFile(name string) (string, error) {
	if strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return "", fmt.Errorf("workflow profile name %q must not contain a path", name)
	}
	dir, err := agentpaths.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "workflow-profiles", name+".toml"), nil
}

func expandWorkflowPath(p string) string {
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// Update handles a key. It reports whether the form should be submitted or
// closed, and returns a command to run.
func (d *workflowDialog) Update(key tea.KeyMsg) (submit, closeForm bool, cmd tea.Cmd) {
	if d.creating {
		return false, false, nil
	}
	k := key.String()
	f := d.field()
	switch k {
	case "esc":
		return false, true, nil
	case "ctrl+s":
		return true, false, nil
	case "tab", "ctrl+n":
		return false, false, d.move(1)
	case "shift+tab", "ctrl+p":
		return false, false, d.move(-1)
	case "enter":
		if f != wfFieldGoal {
			return true, false, nil
		}
	case "down":
		if f != wfFieldGoal {
			return false, false, d.move(1)
		}
	case "up":
		if f != wfFieldGoal {
			return false, false, d.move(-1)
		}
	case "left", "right":
		if f == wfFieldPreset {
			delta := 1
			if k == "left" {
				delta = -1
			}
			d.cyclePreset(delta)
			return false, false, nil
		}
	}
	if f == wfFieldPreset {
		return false, false, nil
	}
	d.err = ""
	if f == wfFieldGoal {
		d.goal, cmd = d.goal.Update(key)
		return false, false, cmd
	}
	in := d.input(f)
	before := in.Value()
	*in, cmd = in.Update(key)
	if f == wfFieldTarget && in.Value() != before {
		d.targetAuto = false
	}
	return false, false, cmd
}

// workflowDialogLabelW is the width of the label column.
const workflowDialogLabelW = 10

func (d *workflowDialog) boxWidth() int {
	return fitDialogWidth(104, 60, d.width)
}

// fieldWidth is the room an input has beside its label.
func (d *workflowDialog) fieldWidth() int {
	return max(d.boxWidth()-4-workflowDialogLabelW-1, 10)
}

// setSize records the screen size and sizes the real inputs to the box, so a
// value longer than the field scrolls inside it instead of widening the row.
func (d *workflowDialog) setSize(width, height int) {
	d.width, d.height = width, height
	fieldW := d.fieldWidth()
	for _, f := range workflowDialogOrder {
		if in := d.input(f); in != nil {
			in.Width = max(fieldW-2, 5) // the cursor takes a cell
		}
	}
	d.goal.SetWidth(fieldW)
}

// View renders the form.
func (d *workflowDialog) View() string {
	boxW := d.boxWidth()
	style := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(ColorAccent).Padding(0, 1).Width(boxW)
	inner := boxW - 4
	label := lipgloss.NewStyle().Foreground(ColorTextDim)
	focusLabel := lipgloss.NewStyle().Foreground(ColorAccent).Bold(true)
	const labelW = workflowDialogLabelW
	fieldW := d.fieldWidth()

	row := func(f workflowDialogField, name, content string) string {
		st := label
		if d.field() == f {
			st = focusLabel
		}
		return st.Render(padRight(name, labelW)) + content
	}
	in := func(f workflowDialogField) string { return d.input(f).View() }

	var body []string
	focusRow := 0
	add := func(f workflowDialogField, s string) {
		if d.field() == f {
			focusRow = len(body)
		}
		body = append(body, s)
	}
	add(wfFieldProject, row(wfFieldProject, "Project", in(wfFieldProject)))
	add(wfFieldTarget, row(wfFieldTarget, "Target", in(wfFieldTarget)))
	goalRows := strings.Split(d.goal.View(), "\n")
	goalRows[0] = row(wfFieldGoal, "Goal", goalRows[0])
	for i := 1; i < len(goalRows); i++ {
		goalRows[i] = strings.Repeat(" ", labelW) + goalRows[i]
	}
	add(wfFieldGoal, strings.Join(goalRows, "\n"))
	add(wfFieldDone, row(wfFieldDone, "Done when", in(wfFieldDone)))
	add(wfFieldProfile, row(wfFieldProfile, "Profile", in(wfFieldProfile)))
	add(wfFieldCheck, row(wfFieldCheck, "Check", in(wfFieldCheck)))
	body = append(body, "")

	preset := "none configured: type the roles below"
	arrows := ""
	if len(d.presets) > 0 {
		preset = "preset: " + d.presetName()
		arrows = "◀ ▶"
	}
	presetText := truncateDisplay(preset, max(fieldW-lipgloss.Width(arrows)-1, 8), "…")
	pad := max(fieldW-lipgloss.Width(presetText)-lipgloss.Width(arrows), 1)
	add(wfFieldPreset, row(wfFieldPreset, "Roles", presetText+strings.Repeat(" ", pad)+arrows))
	add(wfFieldThink, row(wfFieldThink, "  think", in(wfFieldThink)))
	add(wfFieldCode, row(wfFieldCode, "  code", in(wfFieldCode)))
	add(wfFieldReview, row(wfFieldReview, "  review", in(wfFieldReview)))
	body = append(body, label.Render(padRight("  verify", labelW))+truncateDisplay(d.verifySummary(), fieldW, "…"))
	add(wfFieldFixLimit, row(wfFieldFixLimit, "Fix limit", in(wfFieldFixLimit)))

	head := []string{lipgloss.NewStyle().Bold(true).Foreground(ColorAccent).Render("New workflow"), ""}
	var foot []string
	foot = append(foot, "")
	if d.err != "" {
		foot = append(foot, lipgloss.NewStyle().Foreground(ColorRed).Render(strings.Join(wrapRows(d.err, inner), "\n")))
	}
	hint := "Tab next · Enter start · ctrl+s start (from Goal) · ◀ ▶ preset · Esc cancel"
	if d.creating {
		hint = "creating…"
	}
	foot = append(foot, label.Render(truncateDisplay(hint, inner, "…")),
		label.Render(truncateDisplay("roles: tool[:account[:model[:effort]]]; empty think = no planner", inner, "…")))
	box := renderFittedDialog(style, centeredDialogHeight(d.height), dialogSections{head: head, body: body, focus: focusRow, foot: foot})
	if d.width <= 0 || d.height <= 0 {
		return box
	}
	return centerInScreen(box, d.width, d.height)
}

// verifySummary says what the verifier will run, from the form alone.
func (d *workflowDialog) verifySummary() string {
	var parts []string
	if n := strings.TrimSpace(d.profile.Value()); n != "" {
		parts = append(parts, "profile "+n)
	}
	if c := strings.TrimSpace(d.check.Value()); c != "" {
		name, _, _ := strings.Cut(c, "=")
		parts = append(parts, "check "+strings.TrimSpace(name))
	}
	if len(parts) == 0 {
		return "nothing yet: add a profile or a check"
	}
	return strings.Join(parts, " + ")
}
