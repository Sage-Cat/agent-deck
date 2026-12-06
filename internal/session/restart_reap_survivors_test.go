package session

import (
	"fmt"
	"os"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
)

// dyingSignaler records signals and, unlike countingSignaler, makes the target
// disappear from the fake process table, as a process that obeys SIGTERM does.
// Pids in stubborn survive every signal.
type dyingSignaler struct {
	mu       sync.Mutex
	prober   *sessionFakeProber
	calls    []signalRecord
	stubborn map[int]bool
}

func (d *dyingSignaler) Signal(pid int, sig syscall.Signal) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, signalRecord{pid: pid, sig: sig})
	if !d.stubborn[pid] {
		delete(d.prober.procs, pid)
	}
	return nil
}

// #2921 follow-up: a plain restart (the TUI's R) must reap identity-verified
// processes of the previous spawn that survived outside the pane, as
// RestartFresh does, instead of refusing forever with "Nothing was signalled".
func TestRestartReapsVerifiedSurvivorsOutsideThePane(t *testing.T) {
	skipIfNoTmuxBinary(t)
	prober := newSessionFakeProber()
	prober.alive(4242, "5000", os.Getuid())
	signaler := &dyingSignaler{prober: prober}
	restore := swapOwnershipProbe(t, prober, signaler)
	defer restore()

	inst := NewInstance("test-restart-reap-survivors", t.TempDir())
	inst.Tool = "customwrap1873"
	inst.Command = "sleep 30"
	writeTestReceipt(t, inst.ID, procowner.Member{PID: 4242, StartID: "5000", UID: os.Getuid(), Role: procowner.RoleLeader})
	t.Cleanup(func() { _ = inst.Kill() })

	status := inst.OwnershipStatus()
	require.NotEmpty(t, status.Survivors, "fixture: the receipt's process must be a survivor outside any pane")
	require.False(t, status.PaneAttached)

	require.NoError(t, inst.Restart(), "a restart must reap verified survivors and go on")
	require.NotEmpty(t, signaler.calls)
	for _, c := range signaler.calls {
		assert.Equal(t, 4242, c.pid, "only the pid+start identity from the receipt may be signalled")
	}
	_, alive := prober.procs[4242]
	assert.False(t, alive)
}

// Unknown verdicts and unreadable receipts stay refusals and signal nothing.
func TestRestartDoesNotReapWhenTheVerdictIsNotOwned(t *testing.T) {
	prober := newSessionFakeProber()
	prober.alive(4243, "5000", os.Getuid())
	prober.fail(4243, procowner.ErrUnreadable)
	signaler := &dyingSignaler{prober: prober}
	restore := swapOwnershipProbe(t, prober, signaler)
	defer restore()

	inst := NewInstance("test-restart-noreap-unknown", t.TempDir())
	writeTestReceipt(t, inst.ID, procowner.Member{PID: 4243, StartID: "5000", UID: os.Getuid(), Role: procowner.RoleLeader})

	inst.reapOwnedSurvivorsBeforeRestart()
	assert.Empty(t, signaler.calls, "an unverifiable process is never signalled")
	err := inst.guardOwnedProcessesBeforeSpawn("restart")
	require.Error(t, err)
	assert.True(t, IsOwnedProcessRecoveryRequired(err), fmt.Sprint(err))
}
