package session

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIssue1873_WrappedTreeIsReapedAfterPaneLossAndNeverDuplicatedOnRestart is
// the end-to-end acceptance test for #1873, written against seams that exist
// on pre-fix code so it fails there for the reasons the issue reports rather
// than failing to compile:
//
//   - a pane that dies during startup leaves the wrapped tree alive;
//   - a later restart must not put a second tree next to it;
//   - a deliberate stop must reap the tree even though its pane is long gone;
//   - a second fast-death/restart wave must leave exactly one tree, then none.
//
// It is deterministic, not timed. The wrapper is held alive until the receipt
// on disk names the escaped child, and the test FAILS if that handshake does
// not complete, so attribution can never lose a scheduling race to the pane's
// death. (Set AGENTDECK_1873_BASELINE=1 to run it against pre-fix code, where
// no receipt exists: the handshake is then allowed to expire and the test fails
// on the issue's own assertions instead.) The restart is judged by its outcome,
// not by a sleep: a restart that returns nil must have produced a recorded
// second child (the fixture fails loudly if it did not), and the live-tree
// count is asserted after that.
func TestIssue1873_WrappedTreeIsReapedAfterPaneLossAndNeverDuplicatedOnRestart(t *testing.T) {
	requireEscapedWrapperSupport(t)

	w := newSynchronisedEscapedWrapper(t)
	inst, wave1 := startEscapedInstance(t, w, "test-1873-pane-loss-reap")

	// --- Restart after pane loss: the survivor is reaped, never duplicated ---
	wave1b := restartReapsSurvivorAndReplaces(t, inst, w, wave1)
	assert.Equal(t, 1, liveWrappedTrees(w),
		"a restart after pane loss must replace the wrapped tree, not add a second one")

	// --- Stop after pane loss: the escaped tree is reaped --------------------
	stopEscapedInstance(t, inst, true)
	requireChildGone(t, wave1b, "a deliberate stop must reap the wrapped tree that escaped its pane")
	assert.Equal(t, 0, liveWrappedTrees(w), "nothing owned may survive a stop")

	// --- Wave 2: same shape, still exactly one tree, then none ---------------
	recorded := len(w.children())
	require.NoError(t, inst.Restart(), "restart must be admitted once nothing is owned")
	kids := w.waitForChildren(recorded+1, 15*time.Second)
	wave2 := kids[len(kids)-1]
	requireReceiptHandshake(t, inst.ID, wave2)
	w.release()
	require.True(t, paneGoneWithin(inst, 20*time.Second), "the second wave dies the same way")
	requireChildAlive(t, wave2, "the second wrapped tree escaped its pane too")
	assert.False(t, childAlive(wave1), "the first wave's tree must still be dead")
	assert.Equal(t, 1, liveWrappedTrees(w), "exactly one wrapped tree may be alive after two waves")

	wave2b := restartReapsSurvivorAndReplaces(t, inst, w, wave2)
	assert.Equal(t, 1, liveWrappedTrees(w), "the second wave's restart must not duplicate either")

	stopEscapedInstance(t, inst, true)
	requireChildGone(t, wave2b, "a stop must reap the replacement tree too")
	assert.Equal(t, 0, liveWrappedTrees(w), "no survivor from either wave is left behind")
}

// restartReapsSurvivorAndReplaces calls Restart on an instance whose pane is
// gone and whose wrapped tree survived (#2921): the survivor is reaped by the
// restart itself and exactly one replacement tree takes its place. It waits for
// the receipt to name the replacement and for that pane to die the same way, and
// returns the replacement child.
func restartReapsSurvivorAndReplaces(t *testing.T, inst *Instance, w *escapedWrapper, survivor escapedChild) escapedChild {
	t.Helper()
	recorded := len(w.children())
	require.NoError(t, inst.Restart(), "a restart must reap the verified survivor instead of refusing")
	requireChildGone(t, survivor, "the restart must reap the survivor of the earlier spawn")
	kids := w.waitForChildren(recorded+1, 15*time.Second)
	replacement := kids[len(kids)-1]
	requireReceiptHandshake(t, inst.ID, replacement)
	w.release()
	require.True(t, paneGoneWithin(inst, 20*time.Second), "the replacement dies the same way")
	requireChildAlive(t, replacement, "the replacement tree escaped its pane too")
	return replacement
}
