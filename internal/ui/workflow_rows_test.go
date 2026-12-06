package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func TestWorkflowIDOfGroup(t *testing.T) {
	tests := []struct {
		path   string
		wantID string
		wantOK bool
	}{
		{"workflows/wfa1b2c3d4", "wfa1b2c3d4", true},
		{"workflows/wfa1b2c3d4/sub", "wfa1b2c3d4", true},
		{"workflows", "", false},
		{"workflows/", "", false},
		{"workflows//x", "", false},
		{"projects/workflows/wfa1", "", false},
		{"workflows-old/wfa1", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		id, ok := workflowIDOfGroup(tt.path)
		if id != tt.wantID || ok != tt.wantOK {
			t.Errorf("workflowIDOfGroup(%q) = %q, %v; want %q, %v", tt.path, id, ok, tt.wantID, tt.wantOK)
		}
	}
}

func TestWorkflowAttention_OnlyWorkflowsThatNeedTheUser(t *testing.T) {
	mk := func(id string, st workflow.WorkflowState) workflow.View {
		return workflow.View{Workflow: &workflow.Workflow{ID: id, State: st}}
	}
	got := workflowAttention([]workflow.View{
		mk("a", workflow.StateActive), mk("b", workflow.StateWaitingInput), mk("c", workflow.StateBlocked),
		mk("d", workflow.StateReady), mk("e", workflow.StateFailed), mk("f", workflow.StateCancelled),
	})
	if len(got) != 2 || !got["b"] || !got["c"] {
		t.Errorf("attention = %v, want b and c", got)
	}
	if workflowAttention(nil) != nil {
		t.Error("no workflows must give no map")
	}
}

func workflowRow(t *testing.T, h *Home, group string, listWidth int, title string) string {
	t.Helper()
	inst := session.NewInstanceWithTool(title, "/tmp/ws", "shell")
	inst.Status = session.StatusRunning
	inst.GroupPath = group
	state := sessionRenderState{status: session.StatusRunning, tool: "shell", title: inst.Title}
	var sb strings.Builder
	h.renderSessionItem(&sb, session.Item{Type: session.ItemTypeSession, Session: inst, Level: 1, Path: group, IsLastInGroup: true}, false, map[string]sessionRenderState{inst.ID: state}, listWidth)
	row := strings.TrimSuffix(stripAnsi(sb.String()), "\n")
	if w := cellWidth(row); w > listWidth {
		t.Errorf("row is %d cells wide, list is %d:\n%s", w, listWidth, row)
	}
	return row
}

func TestWorkflowRowBadge(t *testing.T) {
	forceTrueColorProfile()
	h := newSeamATestHome()
	h.width, h.height = 100, 30
	w := h.sessionsPaneWidth()

	plain := workflowRow(t, h, "projects", w, "api")
	if strings.Contains(plain, "wf") {
		t.Errorf("a plain session got a workflow badge: %q", plain)
	}
	// A workflow's session is recognisable...
	row := workflowRow(t, h, "workflows/wfa1", w, "wfa1-03-code")
	if !strings.Contains(row, " wf") || strings.Contains(row, "wf!") {
		t.Errorf("workflow session row = %q, want a wf badge without !", row)
	}
	// ...and shows ! once its workflow waits for the user.
	h.workflows.attention = map[string]bool{"wfa1": true}
	row = workflowRow(t, h, "workflows/wfa1", w, "wfa1-04-verify")
	if !strings.Contains(row, " wf!") {
		t.Errorf("waiting workflow session row = %q, want wf!", row)
	}
	// Another workflow's session is not marked.
	if row = workflowRow(t, h, "workflows/wfb2", w, "wfb2-01-code"); strings.Contains(row, "wf!") {
		t.Errorf("workflow wfb2 does not wait, row = %q", row)
	}
	// Rows of other groups render exactly as without any workflow state.
	if got := workflowRow(t, h, "projects", w, "api"); got != plain {
		t.Errorf("a plain row changed when a workflow waits:\n%q\n%q", got, plain)
	}
}

func TestWorkflowRowBadge_NarrowListKeepsTheTitle(t *testing.T) {
	forceTrueColorProfile()
	for _, termW := range []int{100, 80, 70, 48} {
		h := newSeamATestHome()
		h.width, h.height = termW, 40
		h.workflows.attention = map[string]bool{"wfa1": true}
		listW := h.sessionsPaneWidth()
		row := workflowRow(t, h, "workflows/wfa1", listW, "a genuinely long workflow session title that needs the room")
		if !strings.Contains(row, "a genu") {
			t.Errorf("terminal %d: the title lost its room to the badge: %q", termW, row)
		}
	}
	// The badge itself shrinks to ! and then drops, and never fits wider than asked.
	h := newSeamATestHome()
	h.workflows.attention = map[string]bool{"wfa1": true}
	inst := session.NewInstanceWithTool("x", "/tmp", "shell")
	inst.GroupPath = "workflows/wfa1"
	for budget, want := range map[int]string{-1: " wf!", 4: " wf!", 3: " !", 2: " !", 1: "", 0: ""} {
		text, width := h.workflowRowBadge(inst, false, budget)
		if stripAnsi(text) != want || width != cellWidth(want) {
			t.Errorf("budget %d = %q (%d), want %q", budget, stripAnsi(text), width, want)
		}
	}
	// A badge with nothing to flag drops entirely when it does not fit.
	h.workflows.attention = nil
	if text, width := h.workflowRowBadge(inst, false, 2); text != "" || width != 0 {
		t.Errorf("plain wf badge at budget 2 = %q (%d), want dropped", text, width)
	}
}

func TestWorkflowGroupMarker(t *testing.T) {
	forceTrueColorProfile()
	h := newSeamATestHome()
	if m := h.workflowGroupMarker("workflows", false); m != "" {
		t.Errorf("no waiting workflow, marker %q", m)
	}
	h.workflows.attention = map[string]bool{"wfa1": true}
	for path, want := range map[string]string{
		"workflows":      " !", // a collapsed parent hides the waiting one
		"workflows/wfa1": " !",
		"workflows/wfb2": "",
		"projects":       "",
	} {
		if got := stripAnsi(h.workflowGroupMarker(path, false)); got != want {
			t.Errorf("marker for %q = %q, want %q", path, got, want)
		}
	}
}

func TestHome_PollMarksWaitingWorkflows(t *testing.T) {
	h, _ := workflowTestHome(t)
	h.handleWorkflowMsg(h.workflowPollCmd()())
	if !h.workflows.attention["wfa1"] {
		t.Fatalf("attention = %v, want wfa1 (waiting_input)", h.workflows.attention)
	}
	// A failed read keeps what was known rather than clearing every marker.
	h.handleWorkflowMsg(workflowPolledMsg{gen: h.workflows.gen, err: errWorkflowNoState})
	if !h.workflows.attention["wfa1"] {
		t.Error("a failed poll cleared the ! markers")
	}
}
