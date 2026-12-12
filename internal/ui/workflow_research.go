package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// The block of a research workflow: the question, depth, phase and wave,
// the agents, the jobs, how far the mandatory subquestions are answered,
// the unresolved contradictions, the sources that could not be reached,
// the steps that need the user, and the answer once it is ready. ←/→ picks
// one of its steps: o opens that step's session, r retries it when it is
// stuck or a failed job.

// workflowResearchSteps are the steps ←/→ walks: the newest attempt of
// every job, then every other step at work or waiting, in their order.
func workflowResearchSteps(v workflow.View, d workflowDetail) []*workflow.Attempt {
	byID := map[string]*workflow.Attempt{}
	for _, a := range v.Attempts {
		byID[a.ID] = a
	}
	var out []*workflow.Attempt
	seen := map[string]bool{}
	if d.Research != nil {
		for _, j := range d.Research.Jobs {
			if a := byID[j.Attempt]; a != nil && !seen[a.ID] {
				out = append(out, a)
				seen[a.ID] = true
			}
		}
	}
	for _, a := range v.Running {
		if !seen[a.ID] {
			out = append(out, a)
			seen[a.ID] = true
		}
	}
	return out
}

// workflowResearchSelected is the step ←/→ chose while it is still a step,
// else the first that needs the user, else the first.
func workflowResearchSelected(v workflow.View, d workflowDetail, sel string) *workflow.Attempt {
	steps := workflowResearchSteps(v, d)
	for _, a := range steps {
		if a.ID == sel {
			return a
		}
	}
	for _, a := range steps {
		if workflowStuck(a) {
			return a
		}
	}
	if len(steps) > 0 {
		return steps[0]
	}
	return nil
}

// workflowResearchRetryable reports whether r may rerun the step: it waits
// for the user, or it is a job that failed.
func workflowResearchRetryable(a *workflow.Attempt) bool {
	return workflowStuck(a) || (a.Role == workflow.RoleResearcher && a.ExecState == workflow.ExecFailed)
}

// workflowResearchRows draws a research workflow's block.
func workflowResearchRows(v workflow.View, d workflowDetail, sel string, width int) []string {
	w := v.Workflow
	var out []string
	add := func(indent, s string) {
		for _, row := range wrapRows(s, max(width-lipgloss.Width(indent), 1)) {
			out = append(out, indent+row)
		}
	}
	dim := lipgloss.NewStyle().Foreground(ColorTextDim)
	yellow := lipgloss.NewStyle().Foreground(ColorYellow)
	line := func(s string) { out = append(out, "  "+truncateDisplay(s, max(width-2, 1), "…")) }
	p := d.Research
	if p == nil {
		if d.Err != "" {
			add("  ", yellow.Render("progress cannot be read: "+d.Err))
		}
		return append(out, workflowResearchStuckRows(v, sel, width)...)
	}
	line("Q: " + strings.Join(strings.Fields(p.Question), " "))
	line(dim.Render(fmt.Sprintf("depth %s · phase %s · wave %d of %d · jobs %d of %d · steps %d of %d",
		p.Depth, p.Phase, p.Wave, p.Budget.MaxWaves, p.Used.Jobs, p.Budget.MaxJobs, p.Used.Steps, p.Budget.MaxSteps)))
	var agents []string
	for _, a := range p.Agents {
		s := a.Label + " " + workflow.ModelName(a.Model) + " (" + a.Effort
		if a.Account != "" {
			s += ", " + a.Account
		}
		agents = append(agents, s+")")
	}
	// Every agent and every path is wrapped, never cut: the user reads each
	// role's assignment and opens the files by these names.
	add("  ", dim.Render("agents: "+strings.Join(agents, " · ")))
	status := fmt.Sprintf("mandatory subquestions answered %d of %d · unresolved contradictions %d", p.MandatoryAnswered, p.MandatoryTotal, p.Contradictions)
	if avail := workflowResearchAvailability(p.Availability); avail != "" {
		status += " · sources: " + avail
	}
	line(dim.Render(status))
	if w.State == workflow.StateReady {
		add("  ", "result: "+v.ResultPath)
		if p.Outcome != "" {
			text := fmt.Sprintf("outcome %s · audit %s · stopped: %s", p.Outcome, p.Audit, p.Stop)
			if p.Outcome == workflow.OutcomeAnswered && p.Audit == "passed" {
				line(text)
			} else {
				line(yellow.Render(text))
			}
		}
		add("  ", dim.Render("evidence: "+p.Evidence))
	} else if w.Reason != "" && (v.NeedsUser() || w.State == workflow.StateFailed || w.State == workflow.StateCancelled) {
		add("  ", yellow.Render(w.Reason))
	}
	if len(p.Directions) > 0 {
		line(dim.Render("active: " + strings.Join(p.Directions, " · ")))
	}
	chosen := workflowResearchSelected(v, d, sel)
	byID := map[string]*workflow.Attempt{}
	for _, a := range v.Attempts {
		byID[a.ID] = a
	}
	for _, j := range p.Jobs {
		a := byID[j.Attempt]
		state := workflow.ExecQueued
		if a != nil {
			state = a.ExecState
		}
		glyph, color := execGlyph(state)
		mark := " "
		if a != nil && chosen != nil && a.ID == chosen.ID {
			mark = "›"
		}
		text := j.State
		if j.Reason != "" && j.State != "done" {
			text += ": " + j.Reason
		}
		text += "  " + j.Question
		style := lipgloss.NewStyle()
		if a != nil && workflowStuck(a) {
			style = yellow
		}
		out = append(out, fmt.Sprintf("  %s%s %s %s", mark, lipgloss.NewStyle().Foreground(color).Render(glyph),
			padRight(truncateDisplay(fmt.Sprintf("w%d %s", j.Wave, j.Role), 12, "…"), 12),
			style.Render(truncateDisplay(text, max(width-2-1-2-12-1, 8), "…"))))
	}
	// The other steps at work or waiting: the lead, the analyst, the
	// synthesizer, an auditor.
	for _, a := range v.Running {
		if a.Role == workflow.RoleResearcher {
			continue
		}
		out = append(out, workflowResearchStepRow(a, chosen, width))
	}
	if chosen != nil && chosen.Role == workflow.RoleResearcher {
		for _, j := range p.Jobs {
			if j.Attempt == chosen.ID && j.Findings != "" {
				add("  ", dim.Render("evidence of "+j.ID+": "+j.Findings))
			}
		}
	}
	return out
}

// workflowResearchStuckRows lists the unfinished steps when the progress
// cannot be read.
func workflowResearchStuckRows(v workflow.View, sel string, width int) []string {
	var out []string
	chosen := workflowResearchSelected(v, workflowDetail{}, sel)
	for _, a := range v.Running {
		out = append(out, workflowResearchStepRow(a, chosen, width))
	}
	return out
}

func workflowResearchStepRow(a, chosen *workflow.Attempt, width int) string {
	glyph, color := execGlyph(a.ExecState)
	mark := " "
	if chosen != nil && a.ID == chosen.ID {
		mark = "›"
	}
	text := strings.ReplaceAll(string(a.ExecState), "_", " ")
	if a.Reason != "" {
		text += ": " + a.Reason
	}
	text += "  " + workflowStepLabel(a)
	style := lipgloss.NewStyle()
	if workflowStuck(a) {
		style = lipgloss.NewStyle().Foreground(ColorYellow)
	}
	return fmt.Sprintf("  %s%s %s %s", mark, lipgloss.NewStyle().Foreground(color).Render(glyph),
		padRight(truncateDisplay(string(a.Role), 12, "…"), 12), style.Render(truncateDisplay(text, max(width-2-1-2-12-1, 8), "…")))
}

// workflowResearchAvailability names the sources that could not be read
// and the searches that found nothing.
func workflowResearchAvailability(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	if n := m["read"]; n > 0 {
		parts = append(parts, fmt.Sprintf("read %d", n))
	}
	for _, k := range keys {
		if k != "read" && m[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", strings.ReplaceAll(k, "_", " "), m[k]))
		}
	}
	return strings.Join(parts, ", ")
}
