package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `session stop --dead-only` marks a session whose tmux session is gone as
// stopped, never kills, and leaves a live session alone. Both the default
// (core) and the legacy (AGENT_DECK_CORE_REGISTRY=0) paths are covered.

var deadOnlyPaths = map[string][]string{
	"core":   nil,
	"legacy": {"AGENT_DECK_CORE_REGISTRY=0"},
}

func deadOnlyEnv(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("AGENTDECK_PROFILE", "_test")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
}

func deadOnlySetStatus(t *testing.T, id string, status session.Status) {
	t.Helper()
	storage, err := session.NewStorageWithProfile("_test")
	require.NoError(t, err)
	defer storage.Close()
	require.NoError(t, storage.GetDB().WriteStatus(id, string(status), "shell"))
}

func deadOnlyRowStatus(t *testing.T, id string) string {
	t.Helper()
	storage, err := session.NewStorageWithProfile("_test")
	require.NoError(t, err)
	defer storage.Close()
	row, err := storage.GetDB().LoadInstanceByID(id)
	require.NoError(t, err)
	require.NotNil(t, row)
	return row.Status
}

func TestSessionStopDeadOnly_DeadSessionBecomesStopped(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	for name, env := range deadOnlyPaths {
		for _, prior := range []session.Status{session.StatusError, session.StatusRunning} {
			t.Run(name+"_"+string(prior), func(t *testing.T) {
				home := t.TempDir()
				id := addExitStatusSession(t, home, "dead-"+name, "#!/bin/sh\nsleep 600\n")
				deadOnlyEnv(t, home)
				deadOnlySetStatus(t, id, prior)

				stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "-p", "_test", "session", "stop", id, "--dead-only", "--json")
				require.Zero(t, code, "%s %s", stdout, stderr)
				var got map[string]interface{}
				require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
				require.Equal(t, true, got["success"])
				require.Equal(t, id, got["id"])
				require.Equal(t, "stopped", got["status"])
				require.Equal(t, string(prior), got["previous_status"])
				require.Equal(t, "stopped", deadOnlyRowStatus(t, id))
			})
		}
	}
}

func TestSessionStopDeadOnly_AlreadyStoppedIsSuccessWithoutWrite(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	id := addExitStatusSession(t, home, "dead-already", "#!/bin/sh\nsleep 600\n")
	deadOnlyEnv(t, home)
	deadOnlySetStatus(t, id, session.StatusStopped)

	stdout, stderr, code := runAgentDeck(t, home, "-p", "_test", "session", "stop", id, "--dead-only", "--json")
	require.Zero(t, code, "%s %s", stdout, stderr)
	var got map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
	require.Equal(t, "stopped", got["previous_status"])
	require.Equal(t, "stopped", got["status"])
	require.Equal(t, "stopped", deadOnlyRowStatus(t, id))
}

func TestSessionStopDeadOnly_LiveSessionIsRefusedAndNotKilled(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	for name, env := range deadOnlyPaths {
		t.Run(name, func(t *testing.T) {
			home, id := defect317StartedSession(t, "dead-live-"+name)
			before := issue2806RowStatus(t, id)
			stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "-p", "_test", "session", "stop", id, "--dead-only", "--json")
			require.Equal(t, 1, code, "%s %s", stdout, stderr)
			require.Contains(t, stdout+stderr, "never stops a live session")
			var got map[string]interface{}
			require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
			require.Equal(t, true, got["running"], stdout)
			require.Equal(t, before, issue2806RowStatus(t, id))

			storage, instances, _, err := loadSessionData("_test")
			require.NoError(t, err)
			defer storage.Close()
			inst, msg, _ := ResolveSession(id, instances)
			require.NotNil(t, inst, msg)
			require.True(t, inst.Exists(), "--dead-only must not kill a live session")
		})
	}
}

func TestSessionStopDeadOnly_ArchivedIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	id := addExitStatusSession(t, home, "dead-archived", "#!/bin/sh\nsleep 600\n")
	deadOnlyEnv(t, home)
	stdout, stderr, code := runAgentDeck(t, home, "-p", "_test", "session", "archive", id)
	require.Zero(t, code, "%s %s", stdout, stderr)
	deadOnlySetStatus(t, id, session.StatusError)

	stdout, stderr, code = runAgentDeck(t, home, "-p", "_test", "session", "stop", id, "--dead-only", "--json")
	require.Equal(t, 1, code, "%s %s", stdout, stderr)
	require.NotContains(t, stdout, "running")
	require.Equal(t, "error", deadOnlyRowStatus(t, id))
}

// Without the flag a stop of a session with no tmux session is unchanged.
func TestSessionStopDeadOnly_WithoutFlagKeepsOldBehavior(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	for name, env := range deadOnlyPaths {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			id := addExitStatusSession(t, home, "dead-plain-"+name, "#!/bin/sh\nsleep 600\n")
			deadOnlyEnv(t, home)
			deadOnlySetStatus(t, id, session.StatusError)

			stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "-p", "_test", "session", "stop", id, "--json")
			require.Equal(t, 1, code, "%s %s", stdout, stderr)
			require.Contains(t, stdout+stderr, "not running")
			require.Equal(t, "error", deadOnlyRowStatus(t, id))
		})
	}
}

// A probe that cannot prove absence (here a tmux that answers Permission
// denied) is refused as indeterminate, never written and never "running".
func TestSessionStopDeadOnly_IndeterminateProbeIsRefusedWithoutWrite(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	for name, env := range deadOnlyPaths {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			id := addExitStatusSession(t, home, "dead-indet-"+name, "#!/bin/sh\nsleep 600\n")
			deadOnlyEnv(t, home)
			deadOnlySetStatus(t, id, session.StatusError)

			fake := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(fake, "tmux"), []byte("#!/bin/sh\necho 'error connecting to /tmp/tmux-0/default (Permission denied)' >&2\nexit 1\n"), 0o755))
			env = append(append([]string{}, env...), "PATH="+fake+":/usr/bin:/bin")
			stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "-p", "_test", "session", "stop", id, "--dead-only", "--json")
			require.Equal(t, 1, code, "%s %s", stdout, stderr)
			var got map[string]interface{}
			require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
			require.Equal(t, false, got["success"])
			require.Equal(t, "INVALID_OPERATION", got["code"])
			require.Equal(t, true, got["indeterminate"])
			require.NotContains(t, got, "running")
			require.Equal(t, "error", deadOnlyRowStatus(t, id))
		})
	}
}

// A row that changes between the read and the write is refused, not retried.
func TestMarkDeadStopped_RowChangedAfterProbeIsRefusedWithoutWrite(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	id := addExitStatusSession(t, home, "dead-changed", "#!/bin/sh\nsleep 600\n")
	deadOnlyEnv(t, home)
	deadOnlySetStatus(t, id, session.StatusError)

	storage, instances, _, err := loadSessionData("_test")
	require.NoError(t, err)
	defer storage.Close()
	inst, msg, _ := ResolveSession(id, instances)
	require.NotNil(t, inst, msg)

	session.DeadStopAfterProbeHook = func(id string) {
		require.NoError(t, storage.GetDB().WriteStatus(id, string(session.StatusRunning), "shell"))
	}
	t.Cleanup(func() { session.DeadStopAfterProbeHook = nil })

	_, err = session.MarkDeadStopped(storage, inst)
	var refusal *session.DeadStopError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, session.DeadStopChanged, refusal.Kind)
	require.Equal(t, "running", deadOnlyRowStatus(t, id))
}
