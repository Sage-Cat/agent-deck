package ui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// A built-in workflow's lead is an ordinary top-level session of the
// repository's group, and its other agents are the lead's sub-sessions; an
// implementation workflow's sessions live in the group workflows/<id>. The
// session list marks the lead (or the implementation workflow's sessions),
// and shows a ! on a workflow that waits for the user (waiting_input or
// blocked), from the read model the poll keeps: render never reads the
// database.

// workflowGroupRoot is the group workflow sessions live under.
const workflowGroupRoot = "workflows"

// workflowIDOfGroup returns the workflow id of a group path workflows/<id>
// (or a group below it), and false for any other group.
func workflowIDOfGroup(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, workflowGroupRoot+"/")
	if !ok || rest == "" {
		return "", false
	}
	id, _, _ := strings.Cut(rest, "/")
	return id, id != ""
}

// workflowLeads maps the lead session of every built-in workflow to whether
// the workflow waits for the user.
func workflowLeads(views []workflow.View) map[string]bool {
	var out map[string]bool
	for _, v := range views {
		if v.Kind == "" || v.LeadSessionID == "" {
			continue
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[v.LeadSessionID] = v.NeedsUser()
	}
	return out
}

// workflowAttention maps the ids of the implementation workflows that wait
// for the user, for their group markers. Built-in workflows have no group of
// their own; their lead row carries the mark.
func workflowAttention(views []workflow.View) map[string]bool {
	var out map[string]bool
	for _, v := range views {
		if v.Kind == "" && v.NeedsUser() {
			if out == nil {
				out = map[string]bool{}
			}
			out[v.Workflow.ID] = true
		}
	}
	return out
}

// workflowRowBadge is the badge of a session row: " wf" on a built-in
// workflow's lead session or on a session of an implementation workflow,
// " wf!" when its workflow waits for the user, and nothing (width 0) on every
// other row (the lead's sub-sessions included), so those rows render as
// before. budget is the room the
// badges may take (-1: unlimited); the badge shrinks to " !" and then drops.
func (h *Home) workflowRowBadge(inst *session.Instance, selected bool, budget int) (string, int) {
	if inst == nil {
		return "", 0
	}
	needs, lead := h.workflows.leads[inst.ID]
	if !lead {
		id, ok := workflowIDOfGroup(inst.GroupPath)
		if !ok {
			return "", 0
		}
		needs = h.workflows.attention[id]
	}
	text := " wf"
	if needs {
		text = " wf!"
	}
	if budget >= 0 && lipgloss.Width(text) > budget {
		if !needs || budget < 2 {
			return "", 0
		}
		text = " !"
	}
	style := DimStyle
	switch {
	case selected:
		style = SessionStatusSelStyle
	case needs:
		style = lipgloss.NewStyle().Foreground(ColorYellow).Bold(true)
	}
	return style.Render(text), lipgloss.Width(text)
}

// workflowGroupMarker is the " !" on the header of the workflows group (or of
// one workflow's group) when a workflow below it waits for the user; a
// collapsed group would otherwise hide it.
func (h *Home) workflowGroupMarker(path string, selected bool) string {
	needs := false
	if path == workflowGroupRoot {
		needs = len(h.workflows.attention) > 0
	} else if id, ok := workflowIDOfGroup(path); ok {
		needs = h.workflows.attention[id]
	}
	if !needs {
		return ""
	}
	if selected {
		return SessionStatusSelStyle.Render(" !")
	}
	return lipgloss.NewStyle().Foreground(ColorYellow).Bold(true).Render(" !")
}
