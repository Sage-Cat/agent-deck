package ui

import (
	"errors"
	"log/slog"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// workflowHome is the Home's workflow state: the controller, the read model
// the panel and the session list draw from, and the panel.
type workflowHome struct {
	rt    *workflowRuntime
	src   workflowSource
	panel *WorkflowPanel

	// gen identifies the live read loop; opening the panel starts a new one
	// so the loop runs fast while the panel is open.
	gen    int
	views  []workflow.View
	loaded bool
	// attention holds the ids of workflows that wait for the user, for the
	// ! on the session list; replaced whole on the Update goroutine.
	attention map[string]bool
	// leads maps the lead session of each built-in workflow to whether it
	// waits for the user, for the wf badge on the session list.
	leads map[string]bool
}

// startWorkflows starts the supervisor of the workflows' drivers and the
// loop that reads the workflows. It does nothing for a headless Home (no TUI keeps it alive),
// in tests that disable background workers, or without a state database.
func (h *Home) startWorkflows() tea.Cmd {
	if h.headless || !homeBackgroundWorkersEnabled || h.workflows.rt != nil {
		return nil
	}
	c, err := newWorkflowController(h.profile)
	if err != nil {
		if !errors.Is(err, errWorkflowNoState) {
			uiLog.Warn("workflow_controller_unavailable", slog.String("error", err.Error()))
		}
		return nil
	}
	h.workflows.rt = startWorkflowRuntime(processSupervisor{c: c, start: c.ProcessStarter()}, workflowTickInterval)
	h.workflows.src = controllerSource{c: c}
	return h.workflowPollCmd()
}

// stopWorkflows joins the supervisor goroutine started by startWorkflows;
// the drivers keep running.
func (h *Home) stopWorkflows(wait time.Duration) {
	if !h.workflows.rt.Stop(wait) {
		uiLog.Warn("workflow_supervisor_stop_timeout")
	}
}

// workflowPanel returns the panel, creating it on first use; nil without a
// workflow source.
func (h *Home) workflowPanel() *WorkflowPanel {
	if h.workflows.panel == nil && h.workflows.src != nil {
		p := NewWorkflowPanel(h.workflows.src, h.workflows.rt.Context)
		p.SetSize(h.width, h.height)
		h.workflows.panel = p
	}
	return h.workflows.panel
}

// openWorkflowPanel shows the panel on what is cached and reads again at
// once.
func (h *Home) openWorkflowPanel() tea.Cmd {
	p := h.workflowPanel()
	if p == nil {
		h.setError(errWorkflowNoState)
		return nil
	}
	p.Show()
	p.SetSize(h.width, h.height)
	p.SetCloseKey(h.actionKey(hotkeyWorkflows))
	p.SetDriver(h.workflows.rt.Err())
	p.SetRepoDefault(h.workflowRepoDefault())
	p.SetGroupDefault(h.workflowGroupDefault())
	var cmds []tea.Cmd
	if h.workflows.loaded {
		cmds = append(cmds, p.SetViews(h.workflows.views, nil))
	}
	h.workflows.gen++
	return tea.Batch(append(cmds, h.workflowPollCmd())...)
}

// workflowRepoDefault is the project of the selected session, the repository a
// new workflow starts in; "" when none is selected. A session of a workflow
// works in the workflow's own checkout, so it stands for the workflow's
// repository instead.
func (h *Home) workflowRepoDefault() string {
	sel := h.getSelectedSession()
	if sel == nil {
		return ""
	}
	for _, v := range h.workflows.views {
		for _, a := range v.Attempts {
			if a.SessionID != "" && a.SessionID == sel.ID && v.Workflow != nil {
				return v.Workflow.RepoPath
			}
		}
	}
	return sel.ProjectPath
}

// workflowGroupDefault is the group the user is in: the selected session's
// or the selected group; "" when nothing is selected.
func (h *Home) workflowGroupDefault() string {
	if sel := h.getSelectedSession(); sel != nil {
		return sel.GroupPath
	}
	if h.cursor < len(h.flatItems) {
		if item := h.flatItems[h.cursor]; item.Type == session.ItemTypeGroup {
			return item.Path
		}
	}
	return ""
}

// workflowPollCmd reads every workflow, and the evidence of the one the
// panel has selected when it is open, off the Update goroutine.
func (h *Home) workflowPollCmd() tea.Cmd {
	src := h.workflows.src
	if src == nil {
		return nil
	}
	gen := h.workflows.gen
	sel := ""
	if h.workflows.panel.IsVisible() {
		sel = h.workflows.panel.SelectedID()
	}
	return func() tea.Msg {
		views, err := src.List()
		msg := workflowPolledMsg{gen: gen, views: views, err: err}
		if err == nil && sel != "" {
			for _, v := range views {
				if v.Workflow.ID == sel {
					d := src.Detail(v)
					msg.detail = &d
					break
				}
			}
		}
		return msg
	}
}

func (h *Home) workflowNextTick() tea.Cmd {
	gen, wait := h.workflows.gen, workflowPollHidden
	if h.workflows.panel.IsVisible() {
		wait = workflowPollVisible
	}
	return tea.Tick(wait, func(time.Time) tea.Msg { return workflowTickMsg{gen: gen} })
}

// handleWorkflowMsg routes the workflow read loop and the panel's command
// results.
func (h *Home) handleWorkflowMsg(msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case workflowTickMsg:
		if m.gen != h.workflows.gen {
			return nil
		}
		return h.workflowPollCmd()
	case workflowPolledMsg:
		var cmds []tea.Cmd
		if m.err == nil {
			h.workflows.views, h.workflows.loaded = m.views, true
			h.workflows.attention = workflowAttention(m.views)
			h.workflows.leads = workflowLeads(m.views)
		}
		if p := h.workflows.panel; p != nil {
			p.SetDriver(h.workflows.rt.Err())
			if m.detail != nil {
				p.SetDetail(*m.detail)
			}
			cmds = append(cmds, p.SetViews(m.views, m.err))
		}
		if m.gen == h.workflows.gen {
			cmds = append(cmds, h.workflowNextTick())
		}
		return tea.Batch(cmds...)
	case workflowJumpMsg:
		h.jumpToWorkflowSession(m)
		return nil
	}
	p := h.workflows.panel
	handled, cmd := p.Handle(msg)
	if !handled {
		return nil
	}
	switch msg.(type) {
	case workflowActionMsg, workflowCreatedMsg:
		// An action changed workflow state: show it now, not at the next tick.
		return tea.Batch(cmd, h.workflowPollCmd())
	}
	return cmd
}

// jumpToWorkflowSession selects a workflow attempt's session in the list.
func (h *Home) jumpToWorkflowSession(m workflowJumpMsg) {
	var found *session.Instance
	h.instancesMu.RLock()
	for _, inst := range h.instances {
		if inst != nil && ((m.sessionID != "" && inst.ID == m.sessionID) || inst.Title == m.title) {
			found = inst
			break
		}
	}
	h.instancesMu.RUnlock()
	p := h.workflows.panel
	if found == nil {
		p.SetNote("session "+m.title+" is not in the list (it has not started, or was removed)", true)
		return
	}
	p.Hide()
	h.revealParentFold(found)
	if !h.jumpToSessionByID(found.ID, found.GroupPath) {
		h.setError(errors.New("session " + m.title + " is hidden by the active filter"))
	}
}
