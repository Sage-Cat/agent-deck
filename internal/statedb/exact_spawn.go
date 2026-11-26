package statedb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"
)

// SpawnExactSession checks the launch fields against the caller's snapshot and
// keeps other registry writers out through tmux acceptance and the launch write.
// launch must not access the registry. The boolean reports whether it succeeded
// even if the subsequent database write failed.
func (s *StateDB) SpawnExactSession(expected *InstanceRow, launch func() error) (bool, error) {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return false, fmt.Errorf("lock stored session for exact resume: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	row, err := loadInstanceByID(conn.QueryRowContext, expected.ID)
	if err != nil {
		return false, fmt.Errorf("reload stored session for exact resume: %w", err)
	}
	if row == nil || row.Tool != expected.Tool || row.Command != expected.Command || row.Wrapper != expected.Wrapper ||
		row.Account != expected.Account || row.Title != expected.Title || row.GroupPath != expected.GroupPath ||
		row.TmuxSession != expected.TmuxSession || row.TmuxSocketName != expected.TmuxSocketName ||
		row.ProjectPath != expected.ProjectPath || row.WorktreePath != expected.WorktreePath ||
		row.ParentSessionID != expected.ParentSessionID || row.IsConductor != expected.IsConductor ||
		row.Status != expected.Status || !row.ArchivedAt.IsZero() || !bytes.Equal(row.ToolData, expected.ToolData) {
		return false, errors.New("stored session changed during exact resume; launch was refused")
	}
	if err := launch(); err != nil {
		return false, err
	}
	const recordLaunch = `UPDATE instances SET status = 'starting',
		tool_data = json_set(` + launchClearedToolData + `, '$.last_started_at', ?) WHERE id = ?`
	if _, err := conn.ExecContext(ctx, recordLaunch, row.Tool, row.TmuxSession, time.Now().Unix(), row.ID); err != nil {
		return true, err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return true, err
	}
	committed = true
	if err := conn.Close(); err != nil {
		return true, err
	}
	return true, s.Touch()
}
