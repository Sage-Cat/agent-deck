package statedb

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExactSpawnRefusesRegistryChange(t *testing.T) {
	db := newTestDB(t)
	old := &InstanceRow{ID: "exact-fixture", Title: "fixture", Tool: "codex", GroupPath: "fixture-group", ToolData: json.RawMessage("{}")}
	require.NoError(t, db.InsertInstanceRow(old))
	expected, err := db.LoadInstanceByID(old.ID)
	require.NoError(t, err)

	calls := 0
	launch := func() error {
		calls++
		return nil
	}
	started, err := db.SpawnExactSession(expected, launch)
	require.NoError(t, err)
	require.True(t, started)
	expected, err = db.LoadInstanceByID(old.ID)
	require.NoError(t, err)
	require.Equal(t, "starting", expected.Status)
	require.Contains(t, string(expected.ToolData), "\"last_started_at\"")
	transitioned := CloneInstanceRow(expected)
	transitioned.Status = "stopped"
	require.NoError(t, db.InsertInstanceRow(transitioned))
	started, err = db.SpawnExactSession(expected, launch)
	require.ErrorContains(t, err, "stored session changed")
	require.False(t, started)

	changedAccount := CloneInstanceRow(expected)
	changedAccount.Account = "different-account"
	require.NoError(t, db.InsertInstanceRow(changedAccount))
	started, err = db.SpawnExactSession(expected, launch)
	require.ErrorContains(t, err, "stored session changed")
	require.False(t, started)
	require.Equal(t, 1, calls)
}
