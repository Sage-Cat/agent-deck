package workflow

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(runTestMain(m))
}

// runTestMain holds the real TestMain body so the cleanup defers run (os.Exit
// skips deferred calls).
func runTestMain(m *testing.M) int {
	// Workflow tests create profiles, worktrees and git repositories: keep
	// them under a temp HOME and off the user's tmux server.
	cleanupHome := testutil.IsolateHome()
	defer cleanupHome()
	cleanupTmux := testutil.IsolateTmuxSocket()
	defer cleanupTmux()
	os.Unsetenv("AGENTDECK_INSTANCE_ID")
	return m.Run()
}
