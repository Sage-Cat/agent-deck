package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// The TUI session list reads the substate its status pass cached
// (CachedSubstate), never a live capture. A Claude session that waits on a
// permission dialog or a question stays on the hook fast path for minutes, so
// the frame that pass probes after blockingHookGrace is the only one it sees:
// it must cache interactive-menu, or the row never shows that the agent asks
// for an action. Once the menu is gone (answered or dismissed with Esc, which
// fires no hook), the cache must drop it, or the mark sticks.
func TestRequestAction_TUIPassCachesMenuOnHookPath(t *testing.T) {
	testutil.SkipShort(t, "drives real tmux panes for several seconds; runs in CI without -short")
	cases := []struct {
		name, fixture, event string
	}{
		{"PermissionRequest over permission dialog", "workflow-permission-menu.txt", "PermissionRequest"},
		{"Notification over AskUserQuestion", "workflow-ask-question.txt", "Notification"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			turnFacts = &turnFactsCache{entries: map[string]turnFactsCacheEntry{}}
			inst, cleanup := startHookLagInstance(t, "req-action", loadPaneFixture(t, c.fixture))
			defer cleanup()
			writeHookWaitingEventAged(t, inst.ID, c.event, 20*time.Second)

			RefreshInstancesForCLIStatus([]*Instance{inst})
			if err := inst.UpdateStatus(); err != nil {
				t.Fatalf("update status: %v", err)
			}
			if status, sub := inst.GetStatusThreadSafe(), inst.CachedSubstate(); status != StatusWaiting || sub != SubstateInteractiveMenu {
				t.Fatalf("menu open, %s 20s old: TUI pass cached %q/%q, want waiting/interactive-menu", c.event, status, sub)
			}

			// Esc closes the dialog without a hook: the event stays, the frame changes.
			showPaneFrame(t, inst, auditConductorIdlePane)
			time.Sleep(time.Second) // past the background-work probe cache
			if err := inst.UpdateStatus(); err != nil {
				t.Fatalf("update status: %v", err)
			}
			if sub := inst.CachedSubstate(); sub == SubstateInteractiveMenu {
				t.Fatalf("menu dismissed: TUI pass still caches %q", sub)
			}
		})
	}
}

// showPaneFrame replaces the pane of a startHookLagInstance session with a
// fresh rendering of frame, scrollback cleared.
func showPaneFrame(t *testing.T, inst *Instance, frame string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "frame.txt")
	if err := os.WriteFile(path, []byte(frame), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := fmt.Sprintf(`sh -c "printf '\033[3J\033[2J\033[H'; cat %q; exec sleep 3600"`, path)
	if err := inst.tmuxSession.RespawnPane(cmd); err != nil {
		t.Fatalf("respawn pane: %v", err)
	}
	time.Sleep(500 * time.Millisecond)
}
