package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// WorkflowPanel shows the catalog of built-in workflows above the profile's
// workflows. Enter on a catalog row opens that workflow's form. The selected
// workflow is shown in full: its unfinished steps (or, for the older
// implementation workflows, its steps, the newest check results and the
// findings of its reviews) and the result when it is ready. It acts on the
// selected workflow: pause or resume, cancel (after a confirm), retry, export,
// open the live session and, for implementation workflows, show the diff.
//
// The panel renders from what it holds and never reads the database or git in
// View or Update. Reads and actions run as tea.Cmds and come back as the
// workflow*Msg values below; Home routes them here.
type WorkflowPanel struct {
	visible bool
	width   int
	height  int
	src     workflowSource
	// ctx is the context actions run under (the controller runtime's, so
	// quitting aborts a cancel that waits for sessions to stop).
	ctx      func() context.Context
	closeKey string

	views   []workflow.View
	details map[string]workflowDetail
	loaded  bool
	loadErr string
	cursor  int
	selID   string

	// catalog is the list of built-in workflows; catCursor the highlighted
	// one. inList says the keys act on the workflow list, not the catalog.
	catalog   []workflow.Kind
	catCursor int
	inList    bool
	// stepSel is the stuck step of the selected built-in workflow that a
	// retry acts on; "" means the first.
	stepSel string

	// driverErr is why this TUI could not start a workflow's driver.
	driverErr string

	status    string
	statusErr bool
	acting    bool

	mode         workflowPanelMode
	confirmID    string
	confirmTitle string

	diffTitle  string
	diffLines  []string
	diffScroll int

	// The workflow form. repoDefault is the project it starts with,
	// groupDefault the group its lead goes to.
	dialog       *workflowDialog
	repoDefault  string
	groupDefault string
	// fixLimit reads the [workflow] fix_limit a code workflow starts with;
	// tests swap it.
	fixLimit func() int
}

type workflowPanelMode int

const (
	workflowModeList workflowPanelMode = iota
	workflowModeDiff
	workflowModeConfirmCancel
	workflowModeCreate
)

const (
	workflowPollVisible = 2 * time.Second
	workflowPollHidden  = 10 * time.Second
	// workflowDiffMaxLines bounds what the diff view keeps of a huge patch.
	workflowDiffMaxLines = 20000
)

// workflowTickMsg asks Home for the next read of the workflows.
type workflowTickMsg struct{ gen int }

// workflowPolledMsg is the result of one read: every workflow, and the
// evidence of the one the panel had selected.
type workflowPolledMsg struct {
	gen    int
	views  []workflow.View
	detail *workflowDetail
	err    error
}

// workflowDetailMsg carries the evidence of one workflow after the selection
// moved to it.
type workflowDetailMsg struct{ detail workflowDetail }

// workflowActionMsg is the result of a pause, resume, cancel, retry or export.
type workflowActionMsg struct {
	verb string
	text string
	err  error
}

// workflowDiffMsg is the result of reading a workflow's diff.
type workflowDiffMsg struct {
	id    string
	title string
	text  string
	err   error
}

// workflowJumpMsg asks Home to select the session of a workflow's live
// attempt in the session list.
type workflowJumpMsg struct {
	sessionID string
	title     string
}

// NewWorkflowPanel creates the panel over src. ctx supplies the context for
// actions; nil means context.Background.
func NewWorkflowPanel(src workflowSource, ctx func() context.Context) *WorkflowPanel {
	if ctx == nil {
		ctx = context.Background
	}
	return &WorkflowPanel{src: src, ctx: ctx, details: map[string]workflowDetail{}, catalog: workflow.Catalog(), fixLimit: workflowFixLimitFromConfig}
}

// actionCtx is the context of an action; a panel built without one acts
// under context.Background.
func (p *WorkflowPanel) actionCtx() context.Context {
	if p.ctx == nil {
		return context.Background()
	}
	return p.ctx()
}

// SetRepoDefault sets the project a new workflow starts with.
func (p *WorkflowPanel) SetRepoDefault(dir string) {
	if p != nil {
		p.repoDefault = dir
	}
}

// SetGroupDefault sets the group a new workflow's lead goes to: the one
// the user is in.
func (p *WorkflowPanel) SetGroupDefault(group string) {
	if p != nil {
		p.groupDefault = group
	}
}

func (p *WorkflowPanel) Show() {
	if p == nil {
		return
	}
	p.visible = true
	p.mode = workflowModeList
	p.inList = false
	p.status, p.statusErr = "", false
}

func (p *WorkflowPanel) Hide() {
	if p != nil {
		p.visible = false
		p.mode = workflowModeList
	}
}

func (p *WorkflowPanel) IsVisible() bool { return p != nil && p.visible }

func (p *WorkflowPanel) SetSize(width, height int) {
	if p != nil {
		p.width, p.height = width, height
		if p.dialog != nil {
			p.dialog.setSize(width, height)
		}
	}
}

// SetCloseKey sets the key that opened the panel, which also closes it.
func (p *WorkflowPanel) SetCloseKey(key string) {
	if p != nil {
		p.closeKey = key
	}
}

// SetDriver records why this TUI could not start a workflow's driver, nil
// when it could.
func (p *WorkflowPanel) SetDriver(err error) {
	if p == nil {
		return
	}
	p.driverErr = ""
	if err != nil {
		// One line in the summary, even for several joined errors.
		p.driverErr = strings.Join(strings.Fields(err.Error()), " ")
	}
}

// SelectedID is the id of the highlighted workflow, "" when there is none.
func (p *WorkflowPanel) SelectedID() string {
	if v := p.selected(); v != nil {
		return v.Workflow.ID
	}
	return ""
}

func (p *WorkflowPanel) selected() *workflow.View {
	if p == nil || p.cursor < 0 || p.cursor >= len(p.views) {
		return nil
	}
	return &p.views[p.cursor]
}

// SetViews replaces the workflows with a fresh read and keeps the highlight
// on the same workflow. It returns the command that reads the evidence of a
// newly highlighted workflow.
func (p *WorkflowPanel) SetViews(views []workflow.View, err error) tea.Cmd {
	if p == nil {
		return nil
	}
	if err != nil {
		p.loadErr = err.Error()
		return nil
	}
	p.loadErr = ""
	p.loaded = true
	p.views = views
	p.cursor = 0
	if len(views) == 0 {
		p.inList = false
	}
	for i, v := range views {
		if v.Workflow.ID == p.selID {
			p.cursor = i
			break
		}
	}
	live := map[string]bool{}
	for _, v := range views {
		live[v.Workflow.ID] = true
	}
	for id := range p.details {
		if !live[id] {
			delete(p.details, id)
		}
	}
	return p.syncSelection()
}

// syncSelection records the highlighted id and, when its evidence has not
// been read, returns the command that reads it.
func (p *WorkflowPanel) syncSelection() tea.Cmd {
	v := p.selected()
	if v == nil {
		p.selID = ""
		return nil
	}
	if p.selID != v.Workflow.ID {
		p.stepSel = ""
	}
	p.selID = v.Workflow.ID
	if _, ok := p.details[p.selID]; ok || p.src == nil {
		return nil
	}
	return p.detailCmd(*v)
}

func (p *WorkflowPanel) detailCmd(v workflow.View) tea.Cmd {
	src := p.src
	if src == nil {
		return nil
	}
	return func() tea.Msg { return workflowDetailMsg{detail: src.Detail(v)} }
}

// SetDetail stores the evidence of a workflow.
func (p *WorkflowPanel) SetDetail(d workflowDetail) {
	if p != nil {
		p.details[d.ID] = d
	}
}

// workflowFixLimitFromConfig is the fix limit `workflow create` would use.
func workflowFixLimitFromConfig() int {
	var cfg session.WorkflowSettings
	if c, err := session.LoadUserConfig(); err == nil && c != nil {
		cfg = c.Workflow
	}
	return workflow.DefaultFixLimit(cfg)
}

// move moves the highlight by delta rows in the focused part. Past the last
// catalog row it enters the list, and above the first list row it returns to
// the catalog.
func (p *WorkflowPanel) move(delta int) tea.Cmd {
	if !p.inList {
		next := p.catCursor + delta
		if next >= len(p.catalog) && len(p.views) > 0 && delta > 0 {
			p.inList, p.cursor = true, 0
			return p.syncSelection()
		}
		p.catCursor = max(0, min(len(p.catalog)-1, next))
		return nil
	}
	if len(p.views) == 0 || (p.cursor == 0 && delta < 0) {
		p.inList, p.catCursor = false, max(len(p.catalog)-1, 0)
		return nil
	}
	p.cursor = max(0, min(len(p.views)-1, p.cursor+delta))
	return p.syncSelection()
}

// toggleFocus switches between the catalog and the workflow list.
func (p *WorkflowPanel) toggleFocus() tea.Cmd {
	if p.inList || len(p.views) == 0 {
		p.inList = false
		return nil
	}
	p.inList = true
	return p.syncSelection()
}

// moveStep picks the next stuck step of the selected built-in workflow;
// in a research workflow, the next of its steps: its jobs and every step
// at work or waiting.
func (p *WorkflowPanel) moveStep(v workflow.View, delta int) {
	if workflow.IsResearchKind(v.Kind) {
		steps := workflowResearchSteps(v, p.details[v.Workflow.ID])
		if len(steps) == 0 {
			return
		}
		cur := workflowResearchSelected(v, p.details[v.Workflow.ID], p.stepSel)
		for i, a := range steps {
			if a == cur {
				p.stepSel = steps[(i+delta+len(steps))%len(steps)].ID
				return
			}
		}
		p.stepSel = steps[0].ID
		return
	}
	stuck := workflowStuckSteps(v)
	if len(stuck) < 2 {
		return
	}
	cur := workflowSelectedStep(v, p.stepSel)
	for i, a := range stuck {
		if a == cur {
			p.stepSel = stuck[(i+delta+len(stuck))%len(stuck)].ID
			return
		}
	}
}

func (p *WorkflowPanel) setStatus(text string, isErr bool) {
	p.status, p.statusErr = text, isErr
}

// Update handles a key.
func (p *WorkflowPanel) Update(msg tea.Msg) (*WorkflowPanel, tea.Cmd) {
	if p == nil || !p.visible {
		return p, nil
	}
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return p, nil
	}
	switch p.mode {
	case workflowModeDiff:
		return p, p.updateDiff(key)
	case workflowModeConfirmCancel:
		return p, p.updateConfirm(key)
	case workflowModeCreate:
		return p, p.updateDialog(key)
	}
	return p, p.updateList(key)
}

func (p *WorkflowPanel) updateList(key tea.KeyMsg) tea.Cmd {
	k := key.String()
	if k == "esc" || k == "q" || (p.closeKey != "" && k == p.closeKey) {
		p.Hide()
		return nil
	}
	p.status, p.statusErr = "", false
	switch k {
	case "j", "down", "ctrl+n":
		return p.move(1)
	case "k", "up", "ctrl+p":
		return p.move(-1)
	case "tab", "shift+tab":
		return p.toggleFocus()
	case "g", "home":
		if !p.inList {
			p.catCursor = 0
			return nil
		}
		p.cursor = 0
		return p.syncSelection()
	case "G", "end":
		if !p.inList {
			p.catCursor = max(len(p.catalog)-1, 0)
			return nil
		}
		return p.move(len(p.views))
	}
	if !p.inList {
		if k == "enter" && p.catCursor < len(p.catalog) {
			return p.openDialog(p.catalog[p.catCursor])
		}
		return nil
	}
	v := p.selected()
	if v == nil {
		return nil
	}
	switch k {
	case "p":
		return p.pauseResumeCmd(*v)
	case "x":
		switch v.Workflow.State {
		case workflow.StateCancelled, workflow.StateFailed, workflow.StateReady:
			p.setStatus("this workflow has ended; nothing to cancel", true)
			return nil
		}
		p.mode = workflowModeConfirmCancel
		p.confirmID, p.confirmTitle = v.Workflow.ID, v.Workflow.Title
	case "r":
		return p.retryCmd(*v)
	case "e":
		return p.exportCmd(*v)
	case "o", "enter":
		return p.jumpCmd(*v)
	case "d":
		return p.diffCmd(*v)
	case "left", "h":
		p.moveStep(*v, -1)
	case "right", "l":
		p.moveStep(*v, 1)
	}
	return nil
}

// begin marks an action as running; it returns false (with a status) when
// another one still runs.
func (p *WorkflowPanel) begin(text string) bool {
	if p.src == nil {
		p.setStatus(errWorkflowNoState.Error(), true)
		return false
	}
	if p.acting {
		p.setStatus("another action is still running", true)
		return false
	}
	p.acting = true
	p.setStatus(text, false)
	return true
}

func (p *WorkflowPanel) pauseResumeCmd(v workflow.View) tea.Cmd {
	switch v.Workflow.State {
	case workflow.StateCancelled, workflow.StateFailed, workflow.StateReady:
		p.setStatus("this workflow has ended; nothing to pause", true)
		return nil
	}
	id, resume := v.Workflow.ID, v.Workflow.Paused
	verb := "pause"
	if resume {
		verb = "resume"
	}
	if !p.begin(verb + "…") {
		return nil
	}
	src := p.src
	return func() tea.Msg {
		var err error
		if resume {
			err = src.Resume(id)
		} else {
			err = src.Pause(id)
		}
		text := "paused; running steps keep running"
		if resume {
			text = "resumed"
		}
		return workflowActionMsg{verb: verb, text: text, err: err}
	}
}

func (p *WorkflowPanel) retryCmd(v workflow.View) tea.Cmd {
	attempt := "" // a code workflow lets the controller pick the step
	if workflow.IsResearchKind(v.Kind) {
		step := workflowResearchSelected(v, p.details[v.Workflow.ID], p.stepSel)
		if step == nil || !workflowResearchRetryable(step) {
			step = workflowSelectedStep(v, "")
		}
		if step == nil {
			p.setStatus("no step waits for you and no job failed; nothing to retry", true)
			return nil
		}
		attempt = step.ID
	} else if workflowBuiltIn(v.Kind) {
		step := workflowSelectedStep(v, p.stepSel)
		switch {
		case step != nil:
			attempt = step.ID
		case v.Refactor != nil && v.Refactor.Hold != "":
			// A hold of the whole workflow (a spent limit, a refused gate):
			// the controller lifts it and picks the step.
		default:
			p.setStatus("no step waits for you; nothing to retry", true)
			return nil
		}
	}
	if !p.begin("retrying…") {
		return nil
	}
	src, ctx, id := p.src, p.actionCtx(), v.Workflow.ID
	return func() tea.Msg {
		a, err := src.Retry(ctx, id, attempt)
		text := ""
		if a != nil {
			text = fmt.Sprintf("retry started: %s (%s)", a.ID, a.Role)
			if a.SessionTitle != "" {
				text = fmt.Sprintf("retry started: %s", a.SessionTitle)
			}
		}
		return workflowActionMsg{verb: "retry", text: text, err: err}
	}
}

func (p *WorkflowPanel) exportCmd(v workflow.View) tea.Cmd {
	if !p.begin("exporting…") {
		return nil
	}
	src, id := p.src, v.Workflow.ID
	return func() tea.Msg {
		j, m, err := src.Export(id)
		return workflowActionMsg{verb: "export", text: "report written: " + m + " and " + j, err: err}
	}
}

func (p *WorkflowPanel) jumpCmd(v workflow.View) tea.Cmd {
	if workflow.IsResearchKind(v.Kind) {
		// The selected step's own session, when it has one: a researcher,
		// the analyst, the synthesizer or an auditor.
		if a := workflowResearchSelected(v, p.details[v.Workflow.ID], p.stepSel); a != nil && a.SessionID != "" && a.Role != workflow.RoleLead {
			msg := workflowJumpMsg{sessionID: a.SessionID, title: a.SessionTitle}
			return func() tea.Msg { return msg }
		}
	}
	if v.Kind != "" {
		if v.LeadSessionID == "" {
			p.setStatus("the lead session has not started yet", true)
			return nil
		}
		msg := workflowJumpMsg{sessionID: v.LeadSessionID, title: workflowLeadTitle(v)}
		return func() tea.Msg { return msg }
	}
	hasSession := func(a *workflow.Attempt) bool { return a.SessionID != "" || a.SessionTitle != "" }
	a := v.Live
	if a == nil || !hasSession(a) {
		a = nil
		for _, c := range v.Attempts {
			if c.Role != workflow.RoleVerify && hasSession(c) && (a == nil || c.Seq > a.Seq) {
				a = c
			}
		}
	}
	if a == nil {
		p.setStatus("no session started yet", true)
		return nil
	}
	title := a.SessionTitle
	if title == "" {
		title = workflow.SessionTitle(a)
	}
	return func() tea.Msg { return workflowJumpMsg{sessionID: a.SessionID, title: title} }
}

func (p *WorkflowPanel) diffCmd(v workflow.View) tea.Cmd {
	if workflow.IsReviewKind(v.Kind) {
		p.setStatus("a review has no diff of its own; its result lists the findings", true)
		return nil
	}
	if !workflow.KindNeeds(v.Kind).Git {
		p.setStatus("a research workflow works outside git and has no diff; its answer is result.md", true)
		return nil
	}
	if !p.begin("reading diff…") {
		return nil
	}
	src, ctx := p.src, p.actionCtx()
	title := v.Workflow.Title
	return func() tea.Msg {
		text, err := src.Diff(ctx, v)
		return workflowDiffMsg{id: v.Workflow.ID, title: title, text: text, err: err}
	}
}

// openDialog shows the form of kind and starts the read of the project's
// current branch.
func (p *WorkflowPanel) openDialog(kind workflow.Kind) tea.Cmd {
	if p.src == nil {
		p.setStatus(errWorkflowNoState.Error(), true)
		return nil
	}
	d := newWorkflowDialog(kind, p.repoDefault)
	d.group = p.groupDefault
	d.setSize(p.width, p.height)
	p.dialog, p.mode = d, workflowModeCreate
	return d.branchCmd()
}

func (p *WorkflowPanel) updateDialog(key tea.KeyMsg) tea.Cmd {
	d := p.dialog
	submit, closeForm, cmd := d.Update(key)
	switch {
	case closeForm:
		p.dialog, p.mode = nil, workflowModeList
		return nil
	case submit:
		o, err := d.options()
		if err != nil {
			d.err = err.Error()
			return nil
		}
		d.err, d.creating = "", true
		return p.createCmd(o)
	}
	return cmd
}

// createCmd creates the workflow off the Update goroutine.
func (p *WorkflowPanel) createCmd(o workflow.CreateOptions) tea.Cmd {
	src, ctx, fixLimit := p.src, p.actionCtx(), p.fixLimit
	return func() tea.Msg {
		if k, ok := workflow.LookupKind(o.Kind); ok && k.Family == workflow.FamilyCode && fixLimit != nil {
			n := fixLimit() // reads the config file: off the Update goroutine
			o.FixLimit = &n
		}
		w, err := src.Create(ctx, o)
		if err != nil {
			return workflowCreatedMsg{err: err}
		}
		return workflowCreatedMsg{id: w.ID, title: w.Title}
	}
}

func (p *WorkflowPanel) updateConfirm(key tea.KeyMsg) tea.Cmd {
	switch key.String() {
	case "y", "Y", "enter":
		p.mode = workflowModeList
		if !p.begin("cancelling… (stopping its sessions can take a while)") {
			return nil
		}
		src, ctx, id := p.src, p.actionCtx(), p.confirmID
		return func() tea.Msg {
			res, err := src.Cancel(ctx, id)
			text := "cancelled; worktrees, branches and artifacts are kept"
			if len(res.Kept) > 0 {
				text += "; leases kept: " + strings.Join(res.Kept, ", ")
			}
			return workflowActionMsg{verb: "cancel", text: text, err: err}
		}
	case "n", "N", "esc", "q":
		p.mode = workflowModeList
	}
	return nil
}

func (p *WorkflowPanel) updateDiff(key tea.KeyMsg) tea.Cmd {
	page := p.diffRows()
	switch key.String() {
	case "esc", "q", "h", "backspace":
		p.mode = workflowModeList
	case "j", "down", "ctrl+n":
		p.diffScroll++
	case "k", "up", "ctrl+p":
		p.diffScroll--
	case "pgdown", "ctrl+d", " ":
		p.diffScroll += page
	case "pgup", "ctrl+u":
		p.diffScroll -= page
	case "g", "home":
		p.diffScroll = 0
	case "G", "end":
		p.diffScroll = len(p.diffLines)
	}
	p.diffScroll = max(0, min(p.diffScroll, max(len(p.diffLines)-page, 0)))
	return nil
}

// Handle takes the results of the panel's commands. It returns true when the
// message was one of them and false (with no effect) otherwise, and a
// command to run next.
func (p *WorkflowPanel) Handle(msg tea.Msg) (bool, tea.Cmd) {
	if p == nil {
		return false, nil
	}
	switch m := msg.(type) {
	case workflowDetailMsg:
		p.SetDetail(m.detail)
	case workflowActionMsg:
		p.acting = false
		if m.err != nil {
			p.setStatus(m.verb+" failed: "+m.err.Error(), true)
		} else {
			p.setStatus(m.text, false)
		}
	case workflowDiffMsg:
		p.acting = false
		switch {
		case m.err != nil:
			p.setStatus("diff failed: "+m.err.Error(), true)
		case strings.TrimSpace(m.text) == "":
			p.setStatus("the candidate has no changes against the base", false)
		default:
			p.status, p.statusErr = "", false
			p.mode = workflowModeDiff
			p.diffTitle = m.title
			p.diffScroll = 0
			lines := strings.Split(strings.ReplaceAll(m.text, "\t", "    "), "\n")
			if len(lines) > workflowDiffMaxLines {
				lines = append(lines[:workflowDiffMaxLines], fmt.Sprintf("… %d more lines not shown", len(lines)-workflowDiffMaxLines))
			}
			p.diffLines = lines
		}
	case workflowBranchMsg:
		if p.dialog != nil {
			p.dialog.SetBranch(m)
		}
	case workflowCreatedMsg:
		switch {
		case p.dialog == nil:
		case m.err != nil:
			p.dialog.creating = false
			p.dialog.err = m.err.Error()
		default:
			p.dialog, p.mode = nil, workflowModeList
			p.selID, p.inList = m.id, true
			p.setStatus(fmt.Sprintf("created %s (%s); its first step starts within a few seconds", m.title, m.id), false)
		}
	default:
		return false, nil
	}
	return true, nil
}

// SetNote shows a one-line message in the footer.
func (p *WorkflowPanel) SetNote(text string, isErr bool) {
	if p != nil {
		p.setStatus(text, isErr)
	}
}

// View renders the panel.
func (p *WorkflowPanel) View() string {
	if p == nil || !p.visible {
		return ""
	}
	width := min(max(p.width-4, 40), 140)
	inner := width - 4 // border + padding
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(ColorBorder).Padding(0, 1).Width(width)
	switch p.mode {
	case workflowModeDiff:
		return box.Render(strings.Join(p.renderDiff(inner, p.diffRows()), "\n"))
	case workflowModeConfirmCancel:
		return box.Render(strings.Join(p.renderConfirm(inner), "\n"))
	case workflowModeCreate:
		return p.dialog.View()
	}
	return box.Render(strings.Join(p.renderList(inner), "\n"))
}

// workflowChromeRows is what the list and the diff spend besides their body:
// the border (2), the title, the rule above the body, the rule below it and
// the key hints. The status rows come on top, up to workflowStatusRows.
const (
	workflowChromeRows = 6
	workflowStatusRows = 3
)

// listRows is how many body rows the list may use beside statusRows of status.
func (p *WorkflowPanel) listRows(statusRows int) int {
	if p.height <= 0 {
		return 30
	}
	return max(p.height-workflowChromeRows-statusRows, 3)
}

// diffRows is how many diff lines fit on screen.
func (p *WorkflowPanel) diffRows() int {
	if p.height <= 0 {
		return 30
	}
	return max(p.height-workflowChromeRows, 3)
}

func (p *WorkflowPanel) titleLine(width int) string {
	needs := 0
	for _, v := range p.views {
		if v.NeedsUser() {
			needs++
		}
	}
	summary := fmt.Sprintf("%d workflows", len(p.views))
	if len(p.views) == 1 {
		summary = "1 workflow"
	}
	if needs > 0 {
		summary += fmt.Sprintf(" · %d need you", needs)
	}
	stalled := 0
	for _, v := range p.views {
		if workflowStalled(v) {
			stalled++
		}
	}
	switch {
	case p.driverErr != "":
		summary += " · cannot start a driver: " + p.driverErr
	case stalled > 0:
		summary += fmt.Sprintf(" · %d not running", stalled)
	}
	title := lipgloss.NewStyle().Bold(true).Foreground(ColorAccent).Render("WORKFLOWS")
	return title + "  " + lipgloss.NewStyle().Foreground(ColorTextDim).Render(truncateDisplay(summary, max(width-12, 10), "…"))
}

// statusRows is the footer message, wrapped and cut to workflowStatusRows
// rows: the last action's result, else a failed read (the list stays as last
// read).
func (p *WorkflowPanel) statusRows(width int) []string {
	text, color := p.status, ColorGreen
	switch {
	case text != "" && p.statusErr:
		color = ColorRed
	case text == "" && p.loadErr != "" && p.loaded:
		text, color = "cannot read workflows (showing the last read): "+p.loadErr, ColorRed
	}
	if text == "" {
		return nil
	}
	rows := wrapRows(text, width)
	if len(rows) > workflowStatusRows {
		rows = rows[:workflowStatusRows]
	}
	for i, r := range rows {
		rows[i] = lipgloss.NewStyle().Foreground(color).Render(truncateDisplay(r, width, "…"))
	}
	return rows
}

// hints is the key line. On a narrow panel the least used keys drop out
// before the line is cut, so the ones that end or leave it stay.
func (p *WorkflowPanel) hints(v *workflow.View, width int) string {
	type hint struct {
		text string
		show bool
	}
	var all []hint // in display order
	var order []int
	var dropOrder []int // indices into all, first to go first; esc never goes
	switch {
	case !p.inList:
		all = []hint{{"g/G first/last", true}, {"tab workflows", len(p.views) > 0}, {"↑/↓ choose", true}, {"enter start", true}, {"esc close", true}}
		order = []int{2, 3, 1, 0, 4}
		dropOrder = []int{0, 1, 2, 3}
	default:
		pause := "p pause"
		if v != nil && v.Workflow.Paused {
			pause = "p resume"
		}
		kind := v != nil && workflowBuiltIn(v.Kind)
		diff := v != nil && !workflow.IsReviewKind(v.Kind) && workflow.KindNeeds(v.Kind).Git
		steps := v != nil && len(workflowStuckSteps(*v)) > 1
		if v != nil && workflow.IsResearchKind(v.Kind) {
			steps = len(workflowResearchSteps(*v, p.details[v.Workflow.ID])) > 1
		}
		have := v != nil
		all = []hint{{"e export", have}, {"r retry", have}, {"d diff", have && diff}, {"o open", have}, {"↑/↓ move", true},
			{pause, have}, {"x cancel", have}, {"tab catalog", true}, {"←/→ step", have && kind && steps}, {"esc close", true}}
		// Display order: movement and the per-workflow keys first, esc last.
		order = []int{4, 8, 3, 2, 5, 6, 1, 0, 7, 9}
		// The step key goes before retry, and the focus key before every
		// action on the workflow; retry and open stay longest.
		dropOrder = []int{8, 7, 5, 0, 2, 6, 1, 4, 3}
	}
	for drop := 0; ; drop++ {
		dropped := map[int]bool{}
		for _, i := range dropOrder[:min(drop, len(dropOrder))] {
			dropped[i] = true
		}
		var parts []string
		for _, i := range order {
			if dropped[i] || !all[i].show {
				continue
			}
			parts = append(parts, all[i].text)
		}
		line := strings.Join(parts, " · ")
		if lipgloss.Width(line) <= width || drop >= len(dropOrder) {
			return lipgloss.NewStyle().Foreground(ColorTextDim).Render(truncateDisplay(line, width, "…"))
		}
	}
}

// catalogRows draws the catalog in the richest form that leaves the list
// minListRows rows of the rows available: names, prices, agents and the
// highlighted summary, then without the summary, then names only.
func (p *WorkflowPanel) catalogRows(width, rows int) []string {
	const minListRows = 3
	note := lipgloss.NewStyle().Foreground(ColorTextDim)
	full := workflowCatalogRows(p.catalog, p.catCursor, !p.inList, width, true)
	for _, r := range wrapRows("Prices are rough estimates at list API prices; subscription use is not billed this way.", width-2) {
		full = append(full, "  "+note.Render(r))
	}
	if len(full)+1+minListRows <= rows {
		return full
	}
	if mid := workflowCatalogRows(p.catalog, p.catCursor, !p.inList, width, false); len(mid)+1+minListRows <= rows {
		return mid
	}
	names := workflowCatalogNames(p.catalog, p.catCursor, !p.inList, width)
	if room := max(rows-1-minListRows, 1); room < len(names) {
		// Too short even for the names: a window around the highlighted kind.
		start := min(max(p.catCursor-room/2, 0), len(names)-room)
		return names[start : start+room]
	}
	return names
}

func (p *WorkflowPanel) renderList(width int) []string {
	status := p.statusRows(width)
	rows := p.listRows(len(status))
	out := []string{p.titleLine(width), strings.Repeat("─", width)}
	cat := p.catalogRows(width, rows)
	out = append(out, cat...)
	out = append(out, strings.Repeat("─", width))
	rows = max(rows-len(cat)-1, 1)
	var body []string
	selHeader, selStep := 0, -1
	switch {
	case !p.loaded && p.loadErr != "":
		body = wrapRows(lipgloss.NewStyle().Foreground(ColorRed).Render("cannot read workflows: "+p.loadErr), width)
	case !p.loaded:
		body = []string{lipgloss.NewStyle().Foreground(ColorTextDim).Render("loading…")}
	case len(p.views) == 0:
		body = []string{lipgloss.NewStyle().Foreground(ColorTextDim).Render("No workflows yet. Pick one above and press Enter.")}
	default:
		for i, v := range p.views {
			selected := i == p.cursor && p.inList
			if selected {
				selHeader = len(body)
			}
			body = append(body, workflowHeaderLine(v, selected, width))
			if selected {
				block := workflowBlockLinesFor(v, p.details[v.Workflow.ID], p.stepSel, width)
				for j, row := range block {
					if strings.HasPrefix(ansi.Strip(row), "  ›") {
						selStep = len(body) + j
						break
					}
				}
				body = append(body, block...)
			}
		}
	}
	// Keep the highlighted workflow's line in view, and as much of its block
	// as fits below it, down to its chosen step.
	if len(body) > rows {
		start := min(selHeader, len(body)-rows)
		if selStep >= start+rows {
			start = min(selStep-rows+1, len(body)-rows)
		}
		out = append(out, body[start:start+rows]...)
	} else {
		out = append(out, body...)
	}
	out = append(out, strings.Repeat("─", width))
	out = append(out, status...)
	return append(out, p.hints(p.selected(), width))
}

func (p *WorkflowPanel) renderConfirm(width int) []string {
	warn := lipgloss.NewStyle().Bold(true).Foreground(ColorYellow)
	out := []string{
		p.titleLine(width), strings.Repeat("─", width), "",
		warn.Render("Cancel workflow “" + truncateDisplay(p.confirmTitle, max(width-24, 8), "…") + "”?"),
		"",
	}
	out = append(out, wrapRows("Its running sessions are stopped and its unfinished steps are marked cancelled. Worktrees, branches, commits and artifacts are kept.", width)...)
	out = append(out, "", lipgloss.NewStyle().Foreground(ColorTextDim).Render("y cancel the workflow · n keep it"))
	return out
}

func (p *WorkflowPanel) renderDiff(width, rows int) []string {
	title := lipgloss.NewStyle().Bold(true).Foreground(ColorAccent).Render("DIFF")
	head := title + "  " + lipgloss.NewStyle().Foreground(ColorTextDim).Render(truncateDisplay(p.diffTitle, max(width-8, 8), "…"))
	out := []string{head, strings.Repeat("─", width)}
	end := min(p.diffScroll+rows, len(p.diffLines))
	for _, l := range p.diffLines[min(p.diffScroll, end):end] {
		line := truncateDisplay(l, width, "…")
		switch {
		case strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++"):
			line = lipgloss.NewStyle().Foreground(ColorGreen).Render(line)
		case strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---"):
			line = lipgloss.NewStyle().Foreground(ColorRed).Render(line)
		case strings.HasPrefix(l, "@@"), strings.HasPrefix(l, "diff "):
			line = lipgloss.NewStyle().Foreground(ColorCyan).Render(line)
		}
		out = append(out, line)
	}
	out = append(out, strings.Repeat("─", width),
		lipgloss.NewStyle().Foreground(ColorTextDim).Render(truncateDisplay(fmt.Sprintf("%d/%d · j/k scroll · pgup/pgdn page · esc back", min(p.diffScroll+rows, len(p.diffLines)), len(p.diffLines)), width, "…")))
	return out
}
