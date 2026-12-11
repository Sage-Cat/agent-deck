package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// Rendering and step selection of the built-in (catalog) workflows. They
// have no checks or fix iterations: the block is the list of unfinished
// steps, then the result when it is ready.

const workflowKindRoleCol = 5 // lead, peer, probe

// workflowKindTitle is the catalog title of a kind id; the id for an unknown
// one.
func workflowKindTitle(id string) string {
	if k, ok := workflow.LookupKind(id); ok {
		return k.Title
	}
	return id
}

// workflowBuiltIn reports whether a task kind is a built-in workflow run by a
// lead (a review, writing or research workflow): its steps are the
// controller's unfinished attempts and a retry names one of them.
func workflowBuiltIn(kind string) bool {
	return workflow.RunsSteps(kind)
}

// workflowStuck reports whether the step waits for the user.
func workflowStuck(a *workflow.Attempt) bool {
	return a.ExecState == workflow.ExecBlocked || a.ExecState == workflow.ExecWaitingInput
}

// workflowStuckSteps lists the unfinished steps that wait for the user:
// blocked ones first, then those waiting for input, the order a retry
// without a chosen step takes them.
func workflowStuckSteps(v workflow.View) []*workflow.Attempt {
	var blocked, waiting []*workflow.Attempt
	for _, a := range v.Running {
		switch a.ExecState {
		case workflow.ExecBlocked:
			blocked = append(blocked, a)
		case workflow.ExecWaitingInput:
			waiting = append(waiting, a)
		}
	}
	return append(blocked, waiting...)
}

// workflowSelectedStep is the stuck step the retry acts on: the one chosen
// (sel) while it is still stuck, else the first.
func workflowSelectedStep(v workflow.View, sel string) *workflow.Attempt {
	stuck := workflowStuckSteps(v)
	for _, a := range stuck {
		if a.ID == sel {
			return a
		}
	}
	if len(stuck) > 0 {
		return stuck[0]
	}
	return nil
}

// workflowStepLabel names a step: its agent with model version and effort
// ("Opus 5.5 (high)"), then its session title.
func workflowStepLabel(a *workflow.Attempt) string {
	agent := a.Assignment.Tool
	if a.Assignment.Model != "" {
		agent = workflow.ModelName(a.Assignment.Model)
	}
	if a.Assignment.Effort != "" {
		agent += " (" + a.Assignment.Effort + ")"
	}
	switch {
	case agent == "":
		return a.SessionTitle
	case a.SessionTitle == "":
		return agent
	}
	return agent + " · " + a.SessionTitle
}

// workflowLeadTitle is the title of the lead's session, "" before it has one.
func workflowLeadTitle(v workflow.View) string {
	for _, a := range v.Attempts {
		if a.SessionTitle != "" && (a.Role == workflow.RoleLead || (v.LeadSessionID != "" && a.SessionID == v.LeadSessionID)) {
			return a.SessionTitle
		}
	}
	return ""
}

// workflowKindRows is the block of a built-in workflow: why it waits, its
// unfinished steps (the one a retry would act on is marked ›), and the result
// when it is ready.
func workflowKindRows(v workflow.View, d workflowDetail, sel string, width int) []string {
	if workflow.IsResearchKind(v.Kind) {
		return workflowResearchRows(v, d, sel, width)
	}
	w := v.Workflow
	var out []string
	add := func(indent, s string) {
		for _, row := range wrapRows(s, max(width-lipgloss.Width(indent), 1)) {
			out = append(out, indent+row)
		}
	}
	yellow := lipgloss.NewStyle().Foreground(ColorYellow)
	if w.State == workflow.StateReady {
		add("  ", "result: "+v.ResultPath)
		if workflow.IsWritingKind(v.Kind) {
			if w.ResultCommit != "" {
				text := "commit " + shortHash(w.ResultCommit)
				if w.ResultBranch != "" {
					text += " on " + w.ResultBranch
				}
				add("  ", text)
			}
			if w.Reason != "" && !strings.HasPrefix(w.Reason, "completed") {
				add("  ", yellow.Render(w.Reason))
			}
		}
		add("  ", lipgloss.NewStyle().Foreground(ColorTextDim).Render("o opens the lead session"))
		return out
	}
	if w.Reason != "" && (v.NeedsUser() || w.State == workflow.StateFailed || w.State == workflow.StateCancelled) {
		add("  ", yellow.Render(w.Reason))
	}
	if p := v.Refactor; p != nil {
		for _, row := range workflowRefactorRows(*p) {
			add("  ", row)
		}
	}
	chosen := workflowSelectedStep(v, sel)
	for _, a := range v.Running {
		glyph, color := execGlyph(a.ExecState)
		mark := " "
		if chosen != nil && a.ID == chosen.ID && len(workflowStuckSteps(v)) > 1 {
			mark = "›"
		}
		// State and reason first: a long session title must not push them out.
		text := strings.ReplaceAll(string(a.ExecState), "_", " ")
		if a.Reason != "" {
			text += ": " + a.Reason
		}
		text += "  " + workflowStepLabel(a)
		style := lipgloss.NewStyle()
		if workflowStuck(a) {
			style = yellow
		}
		out = append(out, fmt.Sprintf("  %s%s %s %s", mark, lipgloss.NewStyle().Foreground(color).Render(glyph),
			padRight(string(a.Role), workflowKindRoleCol),
			style.Render(truncateDisplay(text, max(width-2-1-2-workflowKindRoleCol-1, 8), "…"))))
	}
	if len(v.Running) == 0 && len(out) == 0 {
		out = append(out, "  "+lipgloss.NewStyle().Foreground(ColorTextDim).Render("no unfinished steps"))
	}
	return out
}

// workflowCatalogRows draws the catalog: a line per kind with its price and
// its agents dim below; with summary, the highlighted kind's summary too.
// focused says whether the cursor is in the catalog.
func workflowCatalogRows(cat []workflow.Kind, cursor int, focused bool, width int, summary bool) []string {
	dim := lipgloss.NewStyle().Foreground(ColorTextDim)
	var out []string
	for i, k := range cat {
		out = append(out, workflowCatalogName(k, i == cursor && focused, width))
		out = append(out, "  "+dim.Render(truncateDisplay(k.Agents(), width-2, "…")))
		if summary && i == cursor {
			for _, r := range wrapRows(k.Summary, width-2) {
				out = append(out, "  "+dim.Render(r))
			}
		}
	}
	return out
}

// workflowCatalogNames is the catalog with a line per kind only.
func workflowCatalogNames(cat []workflow.Kind, cursor int, focused bool, width int) []string {
	var out []string
	for i, k := range cat {
		out = append(out, workflowCatalogName(k, i == cursor && focused, width))
	}
	return out
}

// workflowCatalogName is the line of one kind: its title and, right-aligned,
// its price.
func workflowCatalogName(k workflow.Kind, on bool, width int) string {
	mark, name := "  ", lipgloss.NewStyle().Foreground(ColorText)
	if on {
		mark, name = lipgloss.NewStyle().Foreground(ColorAccent).Render("› "), lipgloss.NewStyle().Bold(true).Foreground(ColorAccent)
	}
	price := truncateDisplay(k.Price, max(width/2, 10), "…")
	title := truncateDisplay(k.Title, max(width-2-lipgloss.Width(price)-2, 6), "…")
	gap := max(width-2-lipgloss.Width(title)-lipgloss.Width(price), 2)
	return truncateDisplay(mark+name.Render(title)+strings.Repeat(" ", gap)+lipgloss.NewStyle().Foreground(ColorYellow).Render(price), width, "…")
}

// workflowRefactorRows is a refactoring workflow's progress: the cycle
// against its minimum, the repair round, the candidate, the baseline, the
// findings and the gates.
func workflowRefactorRows(p workflow.RefactorProgress) []string {
	cycle := fmt.Sprintf("phase %s · cycle %d (passed %d/%d, max %d) · repair %d/%d", strings.ReplaceAll(string(p.Phase), "_", " "),
		p.Cycle, p.CyclesPassed, p.MinCycles, p.MaxCycles, p.Round, p.Repairs)
	if p.Candidate != "" {
		cycle += " · candidate " + shortHash(p.Candidate)
	}
	rows := []string{cycle, "baseline " + p.Baseline + " · " + p.Coverage}
	open := fmt.Sprintf("findings: %d open", p.Open)
	if n := p.Findings[workflow.FindingClosed]; n > 0 {
		open += fmt.Sprintf(", %d closed", n)
	}
	gates := append([]string{}, p.Gates...)
	gates = append(gates, "device "+strings.ReplaceAll(p.Device, "_", " "))
	rows = append(rows, open+" · "+strings.Join(gates, " · "))
	if p.Hold != "" {
		rows = append(rows, "blocker: "+p.Hold)
	}
	var agents []string
	for _, a := range p.Agents {
		s := a.Label + " " + workflow.ModelName(a.Model) + " (" + a.Effort
		if a.Account != "" {
			s += ", " + a.Account
		}
		agents = append(agents, s+")")
	}
	if len(agents) > 0 {
		rows = append(rows, "agents: "+strings.Join(agents, " · "))
	}
	return rows
}
