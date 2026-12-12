package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/git"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// workflowDialog is the form of one built-in workflow: where (repository,
// what to review or the branch a code workflow's result is for, and the
// check a code workflow is verified by) and what (goal, done-when). A
// research workflow asks only for its question, with its depth, context,
// hosts and directory. Who runs the steps is fixed by the kind. It builds
// workflow.CreateOptions; it creates nothing itself.
type workflowDialog struct {
	width, height int

	kind workflow.Kind
	// group is the agent-deck group the form was opened from; the lead
	// goes there.
	group string

	project, target, check, done textinput.Model
	// rules and materials are a writing workflow's inputs.
	rules, materials textinput.Model
	// depth, context and hosts are a research workflow's optional inputs.
	depth, context, hosts textinput.Model
	// order is the fields in tab order; it depends on the kind.
	order []workflowDialogField
	goal  textarea.Model
	// criteria is a refactoring workflow's success criteria: several
	// lines, required.
	criteria textarea.Model
	focus    int // index into workflowDialogOrder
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
	wfFieldCheck
	wfFieldGoal
	wfFieldDone
	wfFieldRules
	wfFieldMaterials
	wfFieldDepth
	wfFieldContext
	wfFieldHosts
	wfFieldCriteria
)

// workflowDialogOrder is the tab order of a review's form; a code workflow
// also asks for its check.
var workflowDialogOrder = []workflowDialogField{
	wfFieldProject, wfFieldTarget, wfFieldGoal, wfFieldDone,
}

var workflowCodeDialogOrder = []workflowDialogField{
	wfFieldProject, wfFieldTarget, wfFieldCheck, wfFieldGoal, wfFieldDone,
}

// workflowWritingDialogOrder is the tab order of a writing workflow's form:
// the target is the manuscript.
var workflowWritingDialogOrder = []workflowDialogField{
	wfFieldProject, wfFieldTarget, wfFieldRules, wfFieldMaterials, wfFieldGoal, wfFieldDone,
}

// workflowRefactoringDialogOrder is the tab order of a refactoring
// workflow's form: where, then the goal and the success criteria, both
// several lines and both required.
var workflowRefactoringDialogOrder = []workflowDialogField{
	wfFieldProject, wfFieldTarget, wfFieldGoal, wfFieldCriteria,
}

// workflowResearchDialogOrder is the tab order of a research workflow's
// form: the question first, the only field it needs.
var workflowResearchDialogOrder = []workflowDialogField{
	wfFieldGoal, wfFieldDepth, wfFieldContext, wfFieldHosts, wfFieldProject,
}

// workflowDialogFields is every field a form may have.
var workflowDialogFields = []workflowDialogField{
	wfFieldProject, wfFieldTarget, wfFieldCheck, wfFieldGoal, wfFieldDone, wfFieldRules, wfFieldMaterials,
	wfFieldDepth, wfFieldContext, wfFieldHosts,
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

// newWorkflowDialog builds the form of kind, starting in repo.
func newWorkflowDialog(kind workflow.Kind, repo string) *workflowDialog {
	d := &workflowDialog{
		kind:      kind,
		project:   newWorkflowInput("path inside the git repository", 512),
		target:    newWorkflowInput("empty: the project's current branch", 200),
		check:     newWorkflowInput("shell command that must pass, e.g. go test ./...", 500),
		done:      newWorkflowInput("how you will know it is done", 500),
		rules:     newWorkflowInput("file with the writing rules; empty: the goal states them", 500),
		materials: newWorkflowInput("research materials, comma-separated paths; empty: the whole repository", 2000),
		depth:     newWorkflowInput("quick, deep or exhaustive; empty: deep", 20),
		context:   newWorkflowInput("optional: context, instructions, sources to use or avoid", 4000),
		hosts:     newWorkflowInput("optional: machines and devices it may inspect, read only, comma-separated", 1000),
		goal:      textarea.New(),
		criteria:  textarea.New(),
	}
	d.order = workflowDialogOrder
	switch kind.Family {
	case workflow.FamilyWriting:
		d.order = workflowWritingDialogOrder
		d.target = newWorkflowInput("path of the text in the repository; created when missing", 500)
	case workflow.FamilyCode:
		d.order = workflowCodeDialogOrder
	case workflow.FamilyRefactoring:
		d.order = workflowRefactoringDialogOrder
	case workflow.FamilyResearch:
		d.order = workflowResearchDialogOrder
		d.project = newWorkflowInput("directory the research starts from, read only (default: the current one); need not be a repository", 512)
	default:
		// A review looks at anything, not only a branch; a branch is
		// compared with its base.
		d.target = newWorkflowInput("what to review: branch, files, logs, artifacts, pipeline… (empty: whole project)", 500)
	}
	d.goal.ShowLineNumbers = false
	d.goal.Prompt = ""
	d.goal.Placeholder = "what to achieve"
	switch kind.Family {
	case workflow.FamilyWriting:
		d.goal.Placeholder = "document type, language, audience, topic, aim, size"
	case workflow.FamilyResearch:
		d.goal.Placeholder = "the question to answer; the answer is written in its language"
	case workflow.FamilyRefactoring:
		d.goal.Placeholder = "the architectural change and what it should achieve"
	}
	d.goal.SetHeight(3)
	d.goal.CharLimit = 0
	d.criteria.ShowLineNumbers = false
	d.criteria.Prompt = ""
	d.criteria.Placeholder = "the requirements, the tests that must pass and how they are run"
	d.criteria.SetHeight(3)
	d.criteria.CharLimit = 0
	d.project.SetValue(repo)
	d.setSize(0, 0)
	d.setFocus(0)
	return d
}

func (d *workflowDialog) field() workflowDialogField { return d.order[d.focus] }

// indexOf is the position of f in the tab order, -1 when the form lacks it.
func (d *workflowDialog) indexOf(f workflowDialogField) int {
	for i, o := range d.order {
		if o == f {
			return i
		}
	}
	return -1
}

func (d *workflowDialog) input(f workflowDialogField) *textinput.Model {
	switch f {
	case wfFieldProject:
		return &d.project
	case wfFieldTarget:
		return &d.target
	case wfFieldCheck:
		return &d.check
	case wfFieldDone:
		return &d.done
	case wfFieldRules:
		return &d.rules
	case wfFieldMaterials:
		return &d.materials
	case wfFieldDepth:
		return &d.depth
	case wfFieldContext:
		return &d.context
	case wfFieldHosts:
		return &d.hosts
	}
	return nil
}

func (d *workflowDialog) setFocus(i int) {
	d.focus = (i + len(d.order)) % len(d.order)
	for _, f := range workflowDialogFields {
		if in := d.input(f); in != nil {
			in.Blur()
		}
	}
	d.goal.Blur()
	d.criteria.Blur()
	if f := d.field(); f == wfFieldGoal {
		d.goal.Focus()
	} else if f == wfFieldCriteria {
		d.criteria.Focus()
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
// still the one filled in earlier. Only a code workflow's target is a
// branch; a review's is left as the user wrote it.
func (d *workflowDialog) branchCmd() tea.Cmd {
	repo := strings.TrimSpace(d.project.Value())
	if !d.targetIsBranch() || repo == "" || (strings.TrimSpace(d.target.Value()) != "" && !d.targetAuto) {
		return nil
	}
	return workflowBranchCmd(repo)
}

// targetIsBranch reports whether the form's target is the branch the result
// is for: a code or refactoring workflow's.
func (d *workflowDialog) targetIsBranch() bool {
	return d.kind.Family == workflow.FamilyCode || d.kind.Family == workflow.FamilyRefactoring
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
	if !d.targetIsBranch() || m.branch == "" || strings.TrimSpace(d.project.Value()) != m.repo {
		return
	}
	if cur := strings.TrimSpace(d.target.Value()); cur != "" && !d.targetAuto {
		return
	}
	d.target.SetValue(m.branch)
	d.targetAuto = true
}

// options checks the form and returns what to create. An empty target is
// left empty: for code the controller takes the project's current branch,
// for a review it is the whole project.
func (d *workflowDialog) options() (workflow.CreateOptions, error) {
	o := workflow.CreateOptions{Kind: d.kind.ID, Group: d.group}
	if d.kind.Family == workflow.FamilyResearch {
		return d.researchOptions(o)
	}
	o.Goal = strings.TrimSpace(d.goal.Value())
	if o.Goal == "" {
		return o, fmt.Errorf("a workflow needs a goal")
	}
	o.Repo = expandWorkflowPath(strings.TrimSpace(d.project.Value()))
	if o.Repo == "" {
		return o, fmt.Errorf("a workflow needs a project directory")
	}
	o.TargetRef = strings.TrimSpace(d.target.Value())
	if d.kind.Family == workflow.FamilyWriting {
		if o.TargetRef == "" {
			return o, fmt.Errorf("a writing workflow needs a manuscript: the path of the text in the repository")
		}
		o.Rules = strings.TrimSpace(d.rules.Value())
		for _, m := range strings.Split(d.materials.Value(), ",") {
			if m = strings.TrimSpace(m); m != "" {
				o.Materials = append(o.Materials, m)
			}
		}
	}
	if d.kind.Family == workflow.FamilyCode {
		cmd := strings.TrimSpace(d.check.Value())
		if cmd == "" {
			return o, fmt.Errorf("a code workflow needs a check: the shell command that must pass")
		}
		// Built the way `agent-deck workflow create --check` builds it.
		o.Profile = workflow.Profile{Checks: []workflow.Check{{Name: "check", Argv: []string{"sh", "-c", cmd}}}}
	}
	o.DoneWhen = strings.TrimSpace(d.done.Value())
	if d.kind.Family == workflow.FamilyRefactoring {
		// The contract keeps the goal and the criteria verbatim, as
		// `workflow create` takes them: leading indentation can be markup.
		o.Goal, o.DoneWhen = d.goal.Value(), d.criteria.Value()
		if strings.TrimSpace(o.DoneWhen) == "" {
			return o, fmt.Errorf("a refactoring workflow needs its success criteria: the requirements and the tests that must show them")
		}
	}
	return o, nil
}

// researchOptions builds a research workflow's options: the question as
// typed (it is kept verbatim), the depth, the context, the hosts (as
// --hosts takes them, comma-separated) and the directory, all but the
// question optional.
func (d *workflowDialog) researchOptions(o workflow.CreateOptions) (workflow.CreateOptions, error) {
	o.Goal = d.goal.Value()
	if strings.TrimSpace(o.Goal) == "" {
		return o, fmt.Errorf("a research workflow needs a question")
	}
	// An empty directory is the current one, as for `workflow create`.
	o.Repo = expandWorkflowPath(strings.TrimSpace(d.project.Value()))
	depth := strings.ToLower(strings.TrimSpace(d.depth.Value()))
	if _, ok := workflow.DepthBudget(depth); depth != "" && !ok {
		return o, fmt.Errorf("depth is quick, deep or exhaustive, not %q", d.depth.Value())
	}
	o.Research = &workflow.ResearchOptions{Depth: depth, Context: strings.TrimSpace(d.context.Value())}
	for _, h := range strings.Split(d.hosts.Value(), ",") {
		if h = strings.TrimSpace(h); h != "" {
			o.Research.Hosts = append(o.Research.Hosts, h)
		}
	}
	return o, nil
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
		if f != wfFieldGoal && f != wfFieldCriteria {
			return true, false, nil
		}
	case "down":
		if f != wfFieldGoal && f != wfFieldCriteria {
			return false, false, d.move(1)
		}
	case "up":
		if f != wfFieldGoal && f != wfFieldCriteria {
			return false, false, d.move(-1)
		}
	}
	d.err = ""
	if f == wfFieldGoal {
		d.goal, cmd = d.goal.Update(key)
		return false, false, cmd
	}
	if f == wfFieldCriteria {
		d.criteria, cmd = d.criteria.Update(key)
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

// workflowDialogLabelW is the width of the label column; the writing form's
// "Manuscript" needs one more.
const workflowDialogLabelW = 10

func (d *workflowDialog) labelW() int {
	if d.kind.Family == workflow.FamilyWriting {
		return workflowDialogLabelW + 1
	}
	return workflowDialogLabelW
}

func (d *workflowDialog) boxWidth() int {
	return fitDialogWidth(104, 60, d.width)
}

// fieldWidth is the room an input has beside its label.
func (d *workflowDialog) fieldWidth() int {
	return max(d.boxWidth()-4-d.labelW()-1, 10)
}

// setSize records the screen size and sizes the real inputs to the box, so a
// value longer than the field scrolls inside it instead of widening the row.
func (d *workflowDialog) setSize(width, height int) {
	d.width, d.height = width, height
	fieldW := d.fieldWidth()
	for _, f := range workflowDialogFields {
		if in := d.input(f); in != nil {
			in.Width = max(fieldW-2, 5) // the cursor takes a cell
		}
	}
	d.goal.SetWidth(fieldW)
	d.criteria.SetWidth(fieldW)
}

// workflowPriceNote explains the price shown next to a workflow's name.
const workflowPriceNote = "Price is a rough estimate at list API prices; subscription use is not billed this way."

// View renders the form.
func (d *workflowDialog) View() string {
	boxW := d.boxWidth()
	style := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(ColorAccent).Padding(0, 1).Width(boxW)
	inner := boxW - 4
	label := lipgloss.NewStyle().Foreground(ColorTextDim)
	focusLabel := lipgloss.NewStyle().Foreground(ColorAccent).Bold(true)
	labelW := d.labelW()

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
	goalLabel := "Goal"
	if d.kind.Family == workflow.FamilyResearch {
		goalLabel = "Question"
	}
	goalRows := strings.Split(d.goal.View(), "\n")
	goalRows[0] = row(wfFieldGoal, goalLabel, goalRows[0])
	for i := 1; i < len(goalRows); i++ {
		goalRows[i] = strings.Repeat(" ", labelW) + goalRows[i]
	}
	if d.kind.Family == workflow.FamilyResearch {
		add(wfFieldGoal, strings.Join(goalRows, "\n"))
		add(wfFieldDepth, row(wfFieldDepth, "Depth", in(wfFieldDepth)))
		add(wfFieldContext, row(wfFieldContext, "Context", in(wfFieldContext)))
		add(wfFieldHosts, row(wfFieldHosts, "Hosts", in(wfFieldHosts)))
		add(wfFieldProject, row(wfFieldProject, "Directory", in(wfFieldProject)))
	} else {
		d.addWhereRows(add, row, in)
		add(wfFieldGoal, strings.Join(goalRows, "\n"))
		if d.kind.Family == workflow.FamilyRefactoring {
			critRows := strings.Split(d.criteria.View(), "\n")
			critRows[0] = row(wfFieldCriteria, "Done when", critRows[0])
			for i := 1; i < len(critRows); i++ {
				critRows[i] = strings.Repeat(" ", labelW) + critRows[i]
			}
			add(wfFieldCriteria, strings.Join(critRows, "\n"))
		} else {
			add(wfFieldDone, row(wfFieldDone, "Done when", in(wfFieldDone)))
		}
	}

	title := lipgloss.NewStyle().Bold(true).Foreground(ColorAccent).Render(truncateDisplay(d.kind.Title, max(inner-lipgloss.Width(d.kind.Price)-2, 8), "…"))
	head := []string{title + "  " + lipgloss.NewStyle().Foreground(ColorYellow).Render(d.kind.Price)}
	for _, r := range wrapRows(d.kind.Agents(), inner) {
		head = append(head, label.Render(r))
	}
	if d.group != "" {
		head = append(head, label.Render(truncateDisplay("Group: "+d.group, inner, "…")))
	}
	head = append(head, "")
	foot := []string{""}
	if d.err != "" {
		foot = append(foot, lipgloss.NewStyle().Foreground(ColorRed).Render(strings.Join(wrapRows(d.err, inner), "\n")))
	}
	hint := "Tab next · Enter start · ctrl+s start (from " + goalLabel + ") · Esc cancel"
	if d.creating {
		hint = "creating…"
	}
	foot = append(foot, label.Render(truncateDisplay(hint, inner, "…")))
	for _, r := range wrapRows(workflowPriceNote, inner) {
		foot = append(foot, label.Render(r))
	}
	box := renderFittedDialog(style, centeredDialogHeight(d.height), dialogSections{head: head, body: body, focus: focusRow, foot: foot})
	if d.width <= 0 || d.height <= 0 {
		return box
	}
	return centerInScreen(box, d.width, d.height)
}

// addWhereRows adds the rows that say where a review, code or writing
// workflow works: the project, its target and, for code, the check.
func (d *workflowDialog) addWhereRows(add func(workflowDialogField, string), row func(workflowDialogField, string, string) string,
	in func(workflowDialogField) string) {
	add(wfFieldProject, row(wfFieldProject, "Project", in(wfFieldProject)))
	if d.kind.Family == workflow.FamilyWriting {
		add(wfFieldTarget, row(wfFieldTarget, "Manuscript", in(wfFieldTarget)))
		add(wfFieldRules, row(wfFieldRules, "Rules", in(wfFieldRules)))
		add(wfFieldMaterials, row(wfFieldMaterials, "Materials", in(wfFieldMaterials)))
	} else {
		add(wfFieldTarget, row(wfFieldTarget, "Target", in(wfFieldTarget)))
	}
	if d.kind.Family == workflow.FamilyCode {
		add(wfFieldCheck, row(wfFieldCheck, "Check", in(wfFieldCheck)))
	}
}
