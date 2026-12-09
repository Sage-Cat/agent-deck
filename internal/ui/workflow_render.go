package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// Rendering of one workflow as the panel shows it. Everything here is pure:
// a View and its workflowDetail in, lines out, so View() never reads the
// database, git or the clock.

const (
	workflowRoleCol  = 7  // width of the role name column
	workflowCheckCol = 14 // narrowest width of the check name column
)

var workflowRoleOrder = []workflow.Role{workflow.RoleThink, workflow.RoleCode, workflow.RoleVerify, workflow.RoleReview}

// shortHash is the first seven characters of a commit or snapshot id.
func shortHash(s string) string {
	s = strings.TrimPrefix(s, "sha256:")
	return truncateDisplay(s, 7, "")
}

func workflowAttemptText(v workflow.View) string {
	if v.Task == nil || v.Workflow == nil {
		return ""
	}
	return fmt.Sprintf("attempt %d of %d", v.Task.FixIterations+1, v.Workflow.FixLimit+1)
}

// workflowStatusText is the state, as the header's right-hand side says it.
func workflowStatusText(v workflow.View) string {
	w := v.Workflow
	attempt := ""
	if !workflow.IsReviewKind(v.Kind) {
		attempt = workflowAttemptText(v)
	}
	with := func(label string) string {
		if attempt == "" {
			if workflow.IsReviewKind(v.Kind) && w.Phase != "" {
				return label + " · " + string(w.Phase)
			}
			return label
		}
		return label + " · " + attempt
	}
	switch {
	case w.State == workflow.StateReady:
		return "ready for you"
	case w.State == workflow.StateCancelled:
		return "cancelled"
	case w.State == workflow.StateFailed:
		return "failed"
	case w.State == workflow.StateWaitingInput:
		return with("waiting for you")
	case w.State == workflow.StateBlocked:
		return with("blocked")
	case w.Paused:
		return with("paused")
	}
	text := attempt
	if workflow.IsReviewKind(v.Kind) {
		text = "running"
	}
	if w.Phase != "" {
		if text != "" {
			text += " · "
		}
		text += string(w.Phase)
	}
	return text
}

// workflowGlyph is the marker at the head of a workflow's line: what needs
// the user comes first, then the end states, then the fold marker.
func workflowGlyph(v workflow.View, selected bool) (string, lipgloss.Color) {
	w := v.Workflow
	switch {
	case v.NeedsUser():
		return "!", ColorYellow
	case w.State == workflow.StateReady:
		return "✔", ColorGreen
	case w.State == workflow.StateFailed:
		return "✗", ColorRed
	case w.State == workflow.StateCancelled:
		return "⊘", ColorTextDim
	case w.Paused:
		return "‖", ColorTextDim
	case selected:
		return "▼", ColorAccent
	}
	return "▶", ColorTextDim
}

// workflowHeaderLine is the one-line summary of a workflow: marker, title on
// the left, state on the right, `width` columns in all.
func workflowHeaderLine(v workflow.View, selected bool, width int) string {
	glyph, color := workflowGlyph(v, selected)
	status := truncateDisplay(workflowStatusText(v), max(width/2, 12), "…")
	statusW := lipgloss.Width(status)
	prefix := "wf"
	if v.Kind != "" {
		prefix = workflowKindTitle(v.Kind)
	}
	titleRoom := width - 2 - lipgloss.Width(prefix) - 1 - statusW - 2 // glyph+space, prefix+space, gap
	title := truncateDisplay(v.Workflow.Title, max(titleRoom, 8), "…")
	left := prefix + " " + title
	gap := max(width-2-lipgloss.Width(left)-statusW, 2)
	title = lipgloss.NewStyle().Foreground(ColorText).Render(left)
	if selected {
		title = lipgloss.NewStyle().Bold(true).Foreground(ColorAccent).Render(left)
	}
	return truncateDisplay(lipgloss.NewStyle().Foreground(color).Render(glyph)+" "+title+
		strings.Repeat(" ", gap)+lipgloss.NewStyle().Foreground(ColorTextDim).Render(status), width, "…")
}

type workflowStep struct {
	glyph string
	color lipgloss.Color
	text  string
	extra string // branch of a code step, shown after the text
}

func execGlyph(s workflow.ExecState) (string, lipgloss.Color) {
	switch s {
	case workflow.ExecRunning:
		return "●", ColorGreen
	case workflow.ExecQueued:
		return "○", ColorText
	case workflow.ExecWaitingInput, workflow.ExecBlocked:
		return "!", ColorYellow
	case workflow.ExecFinished:
		return "✓", ColorGreen
	case workflow.ExecFailed:
		return "✗", ColorRed
	case workflow.ExecCancelled:
		return "⊘", ColorTextDim
	}
	return "·", ColorTextDim
}

func assignmentLabel(a workflow.Assignment) string {
	if a.Account != "" {
		return a.Tool + "/" + a.Account
	}
	return a.Tool
}

// workflowSteps lists the steps of the current iteration: the roles that
// take part, each with its newest attempt, or "after <step>" when it has not
// started. A verify or review older than the newest implementation belongs
// to an earlier iteration and counts as not started.
func workflowSteps(v workflow.View) []struct {
	role workflow.Role
	step workflowStep
} {
	var out []struct {
		role workflow.Role
		step workflowStep
	}
	code := newestAttempt(v.Attempts, workflow.RoleCode)
	prev := ""
	for _, role := range workflowRoleOrder {
		if role == workflow.RoleThink {
			if _, ok := v.Workflow.Roles.For(role); !ok {
				continue
			}
		}
		a := newestAttempt(v.Attempts, role)
		if a != nil && code != nil && (role == workflow.RoleVerify || role == workflow.RoleReview) && a.Seq < code.Seq {
			a = nil
		}
		st := workflowStep{glyph: "·", color: ColorTextDim}
		if a == nil {
			if prev != "" {
				st.text = "after " + prev
			}
		} else {
			st.glyph, st.color = execGlyph(a.ExecState)
			st.text = workflowStepText(a, v.Workflow.Roles)
			if role == workflow.RoleCode && a.Branch != "" && !a.ExecState.Terminal() {
				st.extra = a.Branch
			}
		}
		out = append(out, struct {
			role workflow.Role
			step workflowStep
		}{role, st})
		prev = string(role)
	}
	return out
}

// workflowStepText says what an attempt is doing: why it waits or stopped
// when it has a reason, else who runs it.
func workflowStepText(a *workflow.Attempt, roles workflow.Roles) string {
	switch a.ExecState {
	case workflow.ExecWaitingInput, workflow.ExecBlocked, workflow.ExecFailed:
		if a.Reason != "" {
			return a.Reason
		}
	}
	if a.Role == workflow.RoleVerify {
		switch a.ExecState {
		case workflow.ExecRunning:
			return "running checks"
		case workflow.ExecQueued:
			return "checks queued"
		case workflow.ExecFinished:
			if a.Verdict == workflow.AccAccepted {
				return "passed"
			}
			return "did not pass"
		}
		return string(a.ExecState)
	}
	as := a.Assignment
	if as.Tool == "" {
		as, _ = roles.For(a.Role)
	}
	return assignmentLabel(as)
}

func checkIcon(outcome string) string {
	switch outcome {
	case workflow.OutcomePass:
		return "✅"
	case workflow.OutcomeFail:
		return "❌"
	}
	return "!"
}

func checkDetail(c workflowCheckLine) string {
	switch c.Outcome {
	case workflow.OutcomePass:
		if c.Required > 1 {
			return fmt.Sprintf("%d/%d passed", c.Passed, c.Required)
		}
		return fmt.Sprintf("exit %d", c.ExitCode)
	case workflow.OutcomeFail:
		if c.Required > 1 {
			return fmt.Sprintf("%d/%d passed", c.Passed, c.Required)
		}
		return fmt.Sprintf("exit %d", c.ExitCode)
	}
	if c.Reason != "" {
		return c.Reason
	}
	return strings.ReplaceAll(c.Outcome, "_", " ")
}

func issuesText(n int) string {
	if n == 1 {
		return "1 issue"
	}
	return fmt.Sprintf("%d issues", n)
}

// workflowReviewNow is the review of the current iteration, nil when none
// has started since the newest implementation.
func workflowReviewNow(v workflow.View, d workflowDetail) (*workflow.Attempt, workflowReviewLine) {
	a := newestAttempt(v.Attempts, workflow.RoleReview)
	if a == nil {
		return nil, workflowReviewLine{}
	}
	if code := newestAttempt(v.Attempts, workflow.RoleCode); code != nil && a.Seq < code.Seq {
		return nil, workflowReviewLine{}
	}
	for _, r := range d.Reviews {
		if r.AttemptID == a.ID {
			return a, r
		}
	}
	return a, workflowReviewLine{AttemptID: a.ID, State: a.ExecState, Verdict: a.Verdict}
}

// workflowReviewResult is the review's icon and words.
func workflowReviewResult(a *workflow.Attempt, r workflowReviewLine) (string, string) {
	switch a.ExecState {
	case workflow.ExecFinished:
		switch a.Verdict {
		case workflow.AccAccepted:
			if r.Findings > r.Blocking {
				return "✅", fmt.Sprintf("no blockers, %d note(s)", r.Findings-r.Blocking)
			}
			return "✅", "no blockers"
		case workflow.AccNeedsChanges:
			return "❌", issuesText(r.Blocking) + " to fix"
		}
		return "!", "inconclusive"
	case workflow.ExecWaitingInput, workflow.ExecBlocked, workflow.ExecFailed:
		if a.Reason != "" {
			return "!", a.Reason
		}
		return "!", string(a.ExecState)
	case workflow.ExecRunning:
		return "⏳", "running"
	}
	return "⏳", "pending"
}

func wrapRows(s string, width int) []string {
	if width < 1 {
		return nil
	}
	return strings.Split(ansi.Wrap(s, width, ""), "\n")
}

// workflowBlockLines is the detail of one workflow, `width` columns wide: the
// live steps and the evidence of the newest check run (mockup of a running
// workflow), or the delivered result (mockup of a ready one).
func workflowBlockLines(v workflow.View, d workflowDetail, width int) []string {
	return workflowBlockLinesFor(v, d, "", width)
}

// workflowBlockLinesFor is workflowBlockLines with step, the attempt a
// built-in workflow's retry would act on, marked.
func workflowBlockLinesFor(v workflow.View, d workflowDetail, step string, width int) []string {
	out := append(workflowDriverRows(v, width), workflowBlockRows(v, d, step, width)...)
	for i, row := range out {
		out[i] = truncateDisplay(row, width, "…")
	}
	return out
}

func workflowBlockRows(v workflow.View, d workflowDetail, step string, width int) []string {
	if v.Workflow == nil {
		return nil
	}
	if workflow.IsReviewKind(v.Kind) {
		return workflowKindRows(v, step, width)
	}
	dim := lipgloss.NewStyle().Foreground(ColorTextDim)
	var out []string
	add := func(indent, s string) {
		for _, row := range wrapRows(s, max(width-lipgloss.Width(indent), 1)) {
			out = append(out, indent+row)
		}
	}
	w := v.Workflow
	if w.State == workflow.StateReady {
		return workflowReadyLines(v, d, width)
	}
	steps := workflowSteps(v)
	if w.Reason != "" && (w.State == workflow.StateWaitingInput || w.State == workflow.StateBlocked || w.State == workflow.StateFailed) {
		shown := false
		for _, s := range steps {
			shown = shown || s.step.text == w.Reason
		}
		if !shown {
			add("  ", lipgloss.NewStyle().Foreground(ColorYellow).Render(w.Reason))
		}
	}
	for _, s := range steps {
		text := truncateDisplay(s.step.text, max(width-3-2-workflowRoleCol-1-lipgloss.Width(s.step.extra)-2, 8), "…")
		line := fmt.Sprintf("   %s %s %s",
			lipgloss.NewStyle().Foreground(s.step.color).Render(s.step.glyph),
			padRight(string(s.role), workflowRoleCol),
			text)
		if s.step.extra != "" {
			line += "  " + dim.Render(s.step.extra)
		}
		out = append(out, line)
	}
	cand := workflowCandidate(v)
	if cand != "" || len(d.Checks) > 0 {
		out = append(out, "")
	}
	if cand != "" {
		snap := ""
		if a := newestAttempt(v.Attempts, workflow.RoleVerify); a != nil && a.SnapshotID != "" {
			snap = " · snapshot " + truncateDisplay(strings.TrimPrefix(a.SnapshotID, "sha256:"), 6, "")
		}
		out = append(out, " "+dim.Render("Candidate "+shortHash(cand)+snap))
	}
	nameW := workflowCheckCol
	for _, c := range d.Checks {
		nameW = max(nameW, lipgloss.Width(c.Name)+2)
	}
	nameW = min(nameW, max(width/2, workflowCheckCol))
	for _, c := range d.Checks {
		line := fmt.Sprintf(" %s %s %s", padRight(checkIcon(c.Outcome), 2), padRight(truncateDisplay(c.Name, nameW-1, "…"), nameW), checkDetail(c))
		out = append(out, truncateDisplay(line, width, "…"))
	}
	cur, curLine := workflowReviewNow(v, d)
	switch {
	case cur != nil:
		icon, words := workflowReviewResult(cur, curLine)
		out = append(out, truncateDisplay(fmt.Sprintf(" %s %s %s", padRight(icon, 2), padRight("review", nameW), words), width, "…"))
	case w.State == workflow.StateActive || v.NeedsUser():
		out = append(out, truncateDisplay(fmt.Sprintf(" %s %s %s", padRight("⏳", 2), padRight("review", nameW), "pending"), width, "…"))
	}
	for _, r := range d.Reviews {
		if (cur != nil && r.AttemptID == cur.ID) || r.Verdict != workflow.AccNeedsChanges {
			continue
		}
		out = append(out, truncateDisplay(fmt.Sprintf(" attempt %d: review found %s → needs changes", r.Seq, issuesText(r.Blocking)), width, "…"))
	}
	if d.Err != "" {
		add(" ", lipgloss.NewStyle().Foreground(ColorRed).Render("evidence unavailable: "+d.Err))
	}
	return out
}

// workflowReadyLines is the result of a workflow that is ready for the user:
// the commit and branch, and what was checked.
func workflowReadyLines(v workflow.View, d workflowDetail, width int) []string {
	w := v.Workflow
	var out []string
	add := func(s string) {
		for _, row := range wrapRows(s, max(width-2, 1)) {
			out = append(out, "  "+row)
		}
	}
	commit := shortHash(w.ResultCommit)
	if w.ResultBranch != "" {
		add(fmt.Sprintf("commit %s on %s   (%s untouched)", commit, w.ResultBranch, w.TargetRef))
	} else {
		add(fmt.Sprintf("commit %s   (%s untouched)", commit, w.TargetRef))
	}
	var tokens []string
	for _, c := range d.Checks {
		t := checkIcon(c.Outcome) + " " + c.Name
		if c.Required > 1 {
			t += fmt.Sprintf(" %d/%d", c.Passed, c.Required)
		}
		tokens = append(tokens, t)
	}
	if a, r := workflowReviewNow(v, d); a != nil {
		icon, words := workflowReviewResult(a, r)
		tokens = append(tokens, icon+" review: "+words)
	}
	if w.Verification == workflow.VerifPassedKnownBaseline {
		tokens = append(tokens, "(known baseline failures)")
	}
	if len(tokens) > 0 {
		out = append(out, strings.Split(wrapIndented(tokens, "  ", "  ", width), "\n")...)
	}
	if d.Err != "" {
		add(lipgloss.NewStyle().Foreground(ColorRed).Render("evidence unavailable: " + d.Err))
	}
	return out
}

// workflowStalled reports whether a workflow that is not finished has no
// driver running its steps.
func workflowStalled(v workflow.View) bool {
	if v.Workflow == nil || !v.Driver.Checked {
		return false
	}
	switch v.Workflow.State {
	case workflow.StateReady, workflow.StateCancelled, workflow.StateFailed:
		return false
	}
	return !v.Driver.Running && !v.Driver.Started
}

// workflowDriverRows says, in yellow, that nothing runs an unfinished
// workflow's steps and why; nothing while its driver runs.
func workflowDriverRows(v workflow.View, width int) []string {
	if !workflowStalled(v) {
		return nil
	}
	rows := wrapRows(lipgloss.NewStyle().Foreground(ColorYellow).Render("driver "+v.Driver.String()), max(width-2, 1))
	for i := range rows {
		rows[i] = "  " + rows[i]
	}
	return rows
}
