package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"
)

// newCascadeHome returns a Home holding a parent with two sub-sessions (one
// of them has a sub-session of its own) and an unrelated session, all stopped
// and saved to a throwaway profile.
func newCascadeHome(t *testing.T) *Home {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	prev := restartForUndo
	restartForUndo = func(*session.Instance) error { return nil }
	t.Cleanup(func() { restartForUndo = prev })

	h := NewHome()
	require.NotNil(t, h.storage)
	t.Cleanup(func() { _ = h.storage.Close() })
	h.width, h.height = 100, 30
	h.initialLoading = false
	mk := func(id, parent string) *session.Instance {
		return &session.Instance{ID: id, Title: id, Tool: "shell", Status: session.StatusStopped,
			ParentSessionID: parent, CreatedAt: time.Now()}
	}
	h.instances = []*session.Instance{mk("parent", ""), mk("kid-a", "parent"), mk("kid-b", "parent"),
		mk("grandkid", "kid-a"), mk("other", "")}
	h.instanceByID = map[string]*session.Instance{}
	for _, inst := range h.instances {
		h.instanceByID[inst.ID] = inst
	}
	h.groupTree = session.NewGroupTree(h.instances)
	h.rebuildFlatItems()
	require.NoError(t, h.storage.SaveWithGroups(h.instances, h.groupTree))
	return h
}

// runCascadeCmds runs cmd and any commands it batches, dropping their messages.
func runCascadeCmds(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			runCascadeCmds(c)
		}
	}
}

func cascadeStoredIDs(t *testing.T, h *Home) []string {
	t.Helper()
	insts, _, err := h.storage.LoadWithGroups()
	require.NoError(t, err)
	ids := make([]string, 0, len(insts))
	for _, inst := range insts {
		ids = append(ids, inst.ID)
	}
	return ids
}

func TestDeleteParentConfirmNamesSubSessions(t *testing.T) {
	h := newCascadeHome(t)
	for i, item := range h.flatItems {
		if item.Type == session.ItemTypeSession && item.Session.ID == "parent" {
			h.cursor = i
		}
	}
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	require.True(t, h.confirmDialog.IsVisible())
	require.Contains(t, h.confirmDialog.View(), "3 sub-session(s)")
}

func TestDeleteParentDeletesSubSessionsAndUndoRestoresFamily(t *testing.T) {
	h := newCascadeHome(t)

	cmd := h.deleteSession(h.instanceByID["parent"])
	require.NotNil(t, cmd)
	msg, ok := cmd().(sessionsDeletedMsg)
	require.True(t, ok, "a parent with sub-sessions deletes as one family")
	ids := make([]string, 0, len(msg.items))
	for _, item := range msg.items {
		ids = append(ids, item.deletedID)
	}
	require.Equal(t, []string{"grandkid", "kid-a", "kid-b", "parent"}, ids, "sub-sessions first, parent last")

	_, after := h.Update(msg)
	runCascadeCmds(after) // closes each undo entry's cleanupDone
	require.Len(t, h.instances, 1)
	require.Equal(t, "other", h.instances[0].ID)
	require.Equal(t, []string{"other"}, cascadeStoredIDs(t, h))
	require.Len(t, h.undoStack, 4)
	require.True(t, strings.Contains(h.err.Error(), "3 sub-session(s)"), "notice: %q", h.err.Error())

	// One ctrl+z brings the family back, parent first.
	_, undo := h.Update(tea.KeyMsg{Type: tea.KeyCtrlZ})
	require.NotNil(t, undo)
	restored, ok := undo().(sessionsRestoredMsg)
	require.True(t, ok)
	require.Equal(t, "parent", restored.items[0].instance.ID)
	require.Len(t, restored.items, 4)
	h.Update(restored)

	require.Empty(t, h.undoStack)
	require.Len(t, h.instances, 5)
	require.ElementsMatch(t, []string{"parent", "kid-a", "kid-b", "grandkid", "other"}, cascadeStoredIDs(t, h))
	require.Equal(t, "parent", h.instanceByID["kid-a"].ParentSessionID)
	require.Equal(t, "kid-a", h.instanceByID["grandkid"].ParentSessionID)
}

func TestDeleteSessionWithoutSubSessionsStaysSingle(t *testing.T) {
	h := newCascadeHome(t)
	msg := h.deleteSession(h.instanceByID["grandkid"])()
	got, ok := msg.(sessionDeletedMsg)
	require.True(t, ok)
	require.Equal(t, "grandkid", got.deletedID)
	require.Zero(t, got.family)
}

// The web delete takes a parent's sub-sessions too; undo brings the parent
// back first, then each sub-session, still linked to it.
func TestWebDeleteParentDeletesSubSessions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	prev := restartForUndo
	restartForUndo = func(*session.Instance) error { return nil }
	t.Cleanup(func() { restartForUndo = prev })
	h, storage := newHeadlessHomeForTest(t, "_test_web_cascade")
	parent := seedSession(t, storage, nil, "web-casc-parent", "parent")
	kid := seedSession(t, storage, []*session.Instance{parent}, "web-casc-kid", "kid")
	kid.ParentSessionID = parent.ID
	other := seedSession(t, storage, []*session.Instance{parent, kid}, "web-casc-other", "other")
	require.NoError(t, storage.SaveWithGroups([]*session.Instance{parent, kid, other},
		session.NewGroupTree([]*session.Instance{parent, kid, other})))
	m := NewWebMutator(h)

	require.NoError(t, m.DeleteSession(parent.ID))
	rows, _, err := storage.LoadLite()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, other.ID, rows[0].ID)

	id, err := m.UndoDelete()
	require.NoError(t, err)
	require.Equal(t, parent.ID, id, "the parent comes back first")
	id, err = m.UndoDelete()
	require.NoError(t, err)
	require.Equal(t, kid.ID, id)
	insts, _, err := storage.LoadWithGroups()
	require.NoError(t, err)
	require.Len(t, insts, 3)
	for _, inst := range insts {
		if inst.ID == kid.ID {
			require.Equal(t, parent.ID, inst.ParentSessionID)
		}
	}
}
