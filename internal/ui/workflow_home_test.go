package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func TestWorkflowHotkey_IsRegisteredAndRebindable(t *testing.T) {
	if got := defaultHotkeyBindings[hotkeyWorkflows]; got != "alt+f" {
		t.Fatalf("default binding = %q, want alt+f", got)
	}
	found := false
	for _, a := range hotkeyActionOrder {
		found = found || a == hotkeyWorkflows
	}
	if !found {
		t.Fatal("hotkeyWorkflows is missing from hotkeyActionOrder, so help and rebinding skip it")
	}
	for action, key := range defaultHotkeyBindings {
		if action != hotkeyWorkflows && key == defaultHotkeyBindings[hotkeyWorkflows] {
			t.Errorf("alt+f is also the default of %s", action)
		}
	}
	lookup, _ := buildHotkeyLookup(resolveHotkeys(nil))
	if lookup["alt+f"] != "alt+f" {
		t.Errorf("alt+f resolves to %q", lookup["alt+f"])
	}
	lookup, _ = buildHotkeyLookup(resolveHotkeys(map[string]string{"workflows": "ctrl+w"}))
	if lookup["ctrl+w"] != "alt+f" {
		t.Errorf("rebound key resolves to %q, want the canonical alt+f", lookup["ctrl+w"])
	}
}

// workflowTestHome is a Home with a fake workflow source and one workflow.
func workflowTestHome(t *testing.T) (*Home, *fakeWorkflowSource) {
	t.Helper()
	h := makeSearchJumpHome()
	run, rd := runningWorkflowView()
	src := &fakeWorkflowSource{views: []workflow.View{run}, details: map[string]workflowDetail{run.Workflow.ID: rd}}
	h.workflows.src = src
	return h, src
}

// deliver runs a command and feeds its message back, like the runtime.
func deliver(h *Home, cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return h.handleWorkflowMsg(cmd())
}

func TestHome_OpensTheWorkflowPanelFromItsHotkey(t *testing.T) {
	h, src := workflowTestHome(t)
	h.hotkeys = resolveHotkeys(nil)
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f"), Alt: true})
	if !h.workflows.panel.IsVisible() {
		t.Fatal("alt+f did not open the workflow panel")
	}
	if !h.hasModalVisible() {
		t.Error("the open panel must count as a modal (it blocks restarts and update prompts)")
	}
	if len(src.called()) != 0 {
		t.Fatalf("opening the panel read the source on the Update goroutine: %v", src.called())
	}
	// Run the read the open scheduled.
	deliver(h, h.workflowPollCmd())
	h.Update(tea.KeyMsg{Type: tea.KeyTab}) // from the catalog to the list
	assertContains(t, stripAnsi(h.View()), "WORKFLOWS", "! wf steering-fix", "DEMO: ag2 is dirty")

	// Keys go to the panel while it is open; esc closes it.
	h.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if h.workflows.panel.IsVisible() || h.hasModalVisible() {
		t.Error("esc did not close the panel")
	}
}

func TestHome_WorkflowHotkeyWithoutStateSaysSo(t *testing.T) {
	h := makeSearchJumpHome()
	h.hotkeys = resolveHotkeys(nil)
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f"), Alt: true})
	if h.workflows.panel.IsVisible() {
		t.Error("the panel opened with no workflow source")
	}
	if h.err == nil {
		t.Error("alt+f with no state database must say why nothing opened")
	}
}

func TestHome_WorkflowReadLoopIsGenerationGated(t *testing.T) {
	h, src := workflowTestHome(t)
	poll := h.workflowPollCmd()
	if len(src.called()) != 0 {
		t.Fatal("building the poll command read the source")
	}
	msg := poll()
	if next := h.handleWorkflowMsg(msg); next == nil {
		t.Error("a current poll must schedule the next tick")
	}
	if !h.workflows.loaded || len(h.workflows.views) != 1 {
		t.Fatalf("views not cached: loaded=%v n=%d", h.workflows.loaded, len(h.workflows.views))
	}
	// Opening the panel starts a new loop; the old loop's tick and result are
	// dropped so two loops never run side by side.
	h.workflows.gen++
	if next := h.handleWorkflowMsg(workflowTickMsg{gen: h.workflows.gen - 1}); next != nil {
		t.Error("a tick of an old loop must be ignored")
	}
	if next := h.handleWorkflowMsg(msg); next != nil {
		t.Error("a result of an old loop must not schedule another tick")
	}
	if next := h.handleWorkflowMsg(workflowTickMsg{gen: h.workflows.gen}); next == nil {
		t.Error("a current tick must start a read")
	}
}

func TestHome_WorkflowPollReadsEvidenceOnlyForTheOpenPanel(t *testing.T) {
	h, src := workflowTestHome(t)
	h.workflowPollCmd()()
	for _, c := range src.called() {
		if c == "detail:wfa1" {
			t.Fatal("the background poll read evidence nobody sees")
		}
	}
	h.hotkeys = resolveHotkeys(nil)
	h.openWorkflowPanel()
	h.workflows.panel.SetViews(src.views, nil)
	h.workflowPollCmd()()
	got := src.called()
	if got[len(got)-1] != "detail:wfa1" {
		t.Errorf("with the panel open the poll must read the selected workflow's evidence: %v", got)
	}
}

func TestHome_ActionResultTriggersAnImmediateRead(t *testing.T) {
	h, src := workflowTestHome(t)
	h.hotkeys = resolveHotkeys(nil)
	h.openWorkflowPanel()
	h.workflows.panel.SetViews(src.views, nil)
	next := h.handleWorkflowMsg(workflowActionMsg{verb: "pause", text: "paused"})
	if next == nil {
		t.Fatal("an action result must refresh the list")
	}
	assertContains(t, h.workflows.panel.status, "paused")
}

func TestHome_OpenJumpsToTheWorkflowSession(t *testing.T) {
	h, _ := workflowTestHome(t)
	h.hotkeys = resolveHotkeys(nil)
	h.openWorkflowPanel()
	h.instances = []*session.Instance{}
	for _, item := range h.flatItems {
		if item.Type == session.ItemTypeSession && item.Session != nil {
			h.instances = append(h.instances, item.Session)
		}
	}
	h.cursor = 0
	h.handleWorkflowMsg(workflowJumpMsg{sessionID: "dead", title: "wfa1-04-verify"})
	if got := cursorSessionID(h); got != "dead" {
		t.Errorf("cursor on %q, want the workflow's session", got)
	}
	if h.workflows.panel.IsVisible() {
		t.Error("the panel must close once it has jumped to the session")
	}

	// A session that is not in the list is reported in the panel, which stays.
	h.workflows.panel.Show()
	h.handleWorkflowMsg(workflowJumpMsg{sessionID: "nope", title: "wfa1-09-code"})
	if !h.workflows.panel.IsVisible() || !h.workflows.panel.statusErr {
		t.Error("a missing session must be reported in the open panel")
	}
	assertContains(t, h.workflows.panel.status, "wfa1-09-code")
}
