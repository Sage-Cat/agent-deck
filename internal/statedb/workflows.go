package statedb

import (
	"database/sql"
	"fmt"
)

// Workflow tables: the authoritative state of a local agent workflow (a task
// carried from implementation through an independent review and a
// program-run verification to a local integration commit). internal/workflow
// owns the rows; this file only creates the tables. All of them are additive
// (CREATE TABLE IF NOT EXISTS), so SchemaVersion does not move, and a profile
// that never creates a workflow keeps empty tables and its old behaviour.
var workflowSchemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS wf_workflows (
		id             TEXT PRIMARY KEY,
		title          TEXT NOT NULL DEFAULT '',
		repo_path      TEXT NOT NULL,
		repo_identity  TEXT NOT NULL DEFAULT '',
		target_ref     TEXT NOT NULL,
		base_commit    TEXT NOT NULL,
		goal           TEXT NOT NULL DEFAULT '',
		done_when      TEXT NOT NULL DEFAULT '',
		profile_name   TEXT NOT NULL DEFAULT '',
		profile_json   TEXT NOT NULL DEFAULT '',
		profile_digest TEXT NOT NULL DEFAULT '',
		roles_json     TEXT NOT NULL DEFAULT '',
		state          TEXT NOT NULL,
		phase          TEXT NOT NULL DEFAULT '',
		verification   TEXT NOT NULL DEFAULT '',
		reason         TEXT NOT NULL DEFAULT '',
		fix_limit      INTEGER NOT NULL DEFAULT 2,
		paused         INTEGER NOT NULL DEFAULT 0,
		result_commit  TEXT NOT NULL DEFAULT '',
		result_branch  TEXT NOT NULL DEFAULT '',
		created_at     INTEGER NOT NULL,
		updated_at     INTEGER NOT NULL,
		rev            INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE TABLE IF NOT EXISTS wf_tasks (
		id             TEXT PRIMARY KEY,
		workflow_id    TEXT NOT NULL,
		title          TEXT NOT NULL DEFAULT '',
		kind           TEXT NOT NULL DEFAULT 'feature',
		spec_json      TEXT NOT NULL DEFAULT '',
		spec_digest    TEXT NOT NULL DEFAULT '',
		spec_version   INTEGER NOT NULL DEFAULT 1,
		depends_on     TEXT NOT NULL DEFAULT '',
		exec_state     TEXT NOT NULL,
		phase          TEXT NOT NULL,
		acceptance     TEXT NOT NULL DEFAULT 'pending',
		fix_iterations INTEGER NOT NULL DEFAULT 0,
		candidate_attempt_id TEXT NOT NULL DEFAULT '',
		reason         TEXT NOT NULL DEFAULT '',
		created_at     INTEGER NOT NULL,
		updated_at     INTEGER NOT NULL,
		rev            INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_wf_tasks_workflow ON wf_tasks(workflow_id)`,
	`CREATE TABLE IF NOT EXISTS wf_attempts (
		id               TEXT PRIMARY KEY,
		workflow_id      TEXT NOT NULL,
		task_id          TEXT NOT NULL,
		seq              INTEGER NOT NULL,
		role             TEXT NOT NULL,
		phase            TEXT NOT NULL,
		prev_attempt_id  TEXT NOT NULL DEFAULT '',
		subject_attempt_id TEXT NOT NULL DEFAULT '',
		tool             TEXT NOT NULL DEFAULT '',
		account          TEXT NOT NULL DEFAULT '',
		model            TEXT NOT NULL DEFAULT '',
		effort           TEXT NOT NULL DEFAULT '',
		exec_state       TEXT NOT NULL,
		verdict          TEXT NOT NULL DEFAULT '',
		reason           TEXT NOT NULL DEFAULT '',
		workspace        TEXT NOT NULL DEFAULT '',
		branch           TEXT NOT NULL DEFAULT '',
		base_commit      TEXT NOT NULL DEFAULT '',
		candidate_commit TEXT NOT NULL DEFAULT '',
		candidate_tree   TEXT NOT NULL DEFAULT '',
		snapshot_id      TEXT NOT NULL DEFAULT '',
		dispatch_key     TEXT NOT NULL DEFAULT '',
		dispatch_state   TEXT NOT NULL DEFAULT '',
		dispatch_at      INTEGER NOT NULL DEFAULT 0,
		session_id       TEXT NOT NULL DEFAULT '',
		session_title    TEXT NOT NULL DEFAULT '',
		artifacts_dir    TEXT NOT NULL DEFAULT '',
		independence     TEXT NOT NULL DEFAULT '',
		started_at       INTEGER NOT NULL DEFAULT 0,
		finished_at      INTEGER NOT NULL DEFAULT 0,
		created_at       INTEGER NOT NULL,
		updated_at       INTEGER NOT NULL,
		rev            INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_wf_attempts_task ON wf_attempts(task_id, seq)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_wf_attempts_dispatch_key ON wf_attempts(dispatch_key) WHERE dispatch_key != ''`,
	`CREATE TABLE IF NOT EXISTS wf_receipts (
		id             INTEGER PRIMARY KEY AUTOINCREMENT,
		attempt_id     TEXT NOT NULL,
		snapshot_id    TEXT NOT NULL DEFAULT '',
		check_name     TEXT NOT NULL,
		run_index      INTEGER NOT NULL DEFAULT 0,
		outcome        TEXT NOT NULL,
		exit_code      INTEGER NOT NULL DEFAULT 0,
		receipt_path   TEXT NOT NULL DEFAULT '',
		receipt_sha256 TEXT NOT NULL DEFAULT '',
		created_at     INTEGER NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_wf_receipts_run ON wf_receipts(attempt_id, check_name, run_index)`,
	`CREATE TABLE IF NOT EXISTS wf_findings (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		attempt_id   TEXT NOT NULL,
		snapshot_id  TEXT NOT NULL DEFAULT '',
		finding_id   TEXT NOT NULL DEFAULT '',
		severity     TEXT NOT NULL DEFAULT '',
		kind         TEXT NOT NULL DEFAULT '',
		file         TEXT NOT NULL DEFAULT '',
		line         INTEGER NOT NULL DEFAULT 0,
		summary      TEXT NOT NULL DEFAULT '',
		status       TEXT NOT NULL DEFAULT 'open',
		created_at   INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_wf_findings_attempt ON wf_findings(attempt_id)`,
	`CREATE TABLE IF NOT EXISTS wf_leases (
		resource     TEXT PRIMARY KEY,
		workflow_id  TEXT NOT NULL,
		attempt_id   TEXT NOT NULL,
		acquired_at  INTEGER NOT NULL,
		note         TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE IF NOT EXISTS wf_events (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		workflow_id  TEXT NOT NULL,
		attempt_id   TEXT NOT NULL DEFAULT '',
		ts           INTEGER NOT NULL,
		kind         TEXT NOT NULL,
		detail       TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_wf_events_workflow ON wf_events(workflow_id, id)`,
	// One row per job of a research workflow: what to investigate, asked
	// for by which step, in which wave. A job is a definition and never
	// changes; how it ran is its attempts (one task, so the controller
	// runs them like any other step). origin is the asking step and the
	// job's place in its list, so asking twice never makes two jobs.
	`CREATE TABLE IF NOT EXISTS wf_research_jobs (
		id           TEXT PRIMARY KEY,
		workflow_id  TEXT NOT NULL,
		task_id      TEXT NOT NULL,
		seq          INTEGER NOT NULL,
		wave         INTEGER NOT NULL,
		role         TEXT NOT NULL,
		origin       TEXT NOT NULL,
		dedupe_key   TEXT NOT NULL,
		question     TEXT NOT NULL DEFAULT '',
		spec_json    TEXT NOT NULL DEFAULT '',
		created_at   INTEGER NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_wf_research_jobs_origin ON wf_research_jobs(workflow_id, origin)`,
	`CREATE INDEX IF NOT EXISTS idx_wf_research_jobs_dedupe ON wf_research_jobs(workflow_id, dedupe_key)`,
	`CREATE INDEX IF NOT EXISTS idx_wf_research_jobs_workflow ON wf_research_jobs(workflow_id, seq)`,
	// One row per refactoring workflow: the program's record of its gates
	// (the frozen acceptance contract and test plan versions, the baseline,
	// the review cycles with their findings, the integration, the final
	// audit and the device gate) and its limits. The controller rewrites
	// the whole record in the transaction that makes a transition, with
	// the row revision guarding against a stale writer, so a cycle is
	// counted once however often a step is seen.
	`CREATE TABLE IF NOT EXISTS wf_refactorings (
		workflow_id  TEXT PRIMARY KEY,
		state_json   TEXT NOT NULL DEFAULT '',
		created_at   INTEGER NOT NULL,
		updated_at   INTEGER NOT NULL,
		rev          INTEGER NOT NULL DEFAULT 0
	)`,
}

func migrateWorkflowTables(e execer) error {
	for _, stmt := range workflowSchemaStatements {
		if _, err := e.Exec(stmt); err != nil {
			return fmt.Errorf("statedb: create workflow tables: %w", err)
		}
	}
	return nil
}

// WithTx runs fn in one write transaction and commits it, retrying the whole
// transaction on SQLITE_BUSY. fn must therefore be safe to run more than once:
// it may only read and write through tx, never act outside the database.
func (s *StateDB) WithTx(fn func(*sql.Tx) error) error {
	return withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	})
}
