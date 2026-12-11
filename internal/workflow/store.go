package workflow

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Store reads and writes the wf_* tables of one profile's statedb.
type Store struct {
	db  *statedb.StateDB
	now func() time.Time
}

// NewStore wraps an open, migrated statedb.
func NewStore(db *statedb.StateDB) *Store {
	return &Store{db: db, now: time.Now}
}

type queryer interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// Tx is a view of the tables, either inside one write transaction (Update)
// or straight on the database for reads (View).
type Tx struct {
	q   queryer
	now time.Time
}

// View returns a non-transactional reader.
func (s *Store) View() *Tx { return &Tx{q: s.db.DB(), now: s.now()} }

// Update runs fn in one write transaction. fn may run more than once when
// SQLite reports a busy database, so it must not act outside the database.
func (s *Store) Update(fn func(*Tx) error) error {
	return s.db.WithTx(func(tx *sql.Tx) error {
		return fn(&Tx{q: tx, now: s.now()})
	})
}

// ErrNotFound is returned for a missing row.
var ErrNotFound = errors.New("not found")

// ErrConflict means a row changed since it was read: another writer (the
// tick or a user action) got there first. Reload and decide again.
var ErrConflict = errors.New("changed by another writer")

// checkRev turns an update that matched no row into ErrConflict and
// advances the in-memory revision after a successful one.
func checkRev(res sql.Result, rev *int, what string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("updating %s: %w", what, err)
	}
	if n == 0 {
		return fmt.Errorf("updating %s: %w", what, ErrConflict)
	}
	*rev++
	return nil
}

// LeaseHeldError is returned when a resource already has an owner.
type LeaseHeldError struct {
	Resource, WorkflowID, AttemptID string
}

func (e *LeaseHeldError) Error() string {
	return fmt.Sprintf("resource %s is held by attempt %s of workflow %s", e.Resource, e.AttemptID, e.WorkflowID)
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

const workflowCols = `id, title, repo_path, repo_identity, target_ref, base_commit, goal, done_when,
	profile_name, profile_json, profile_digest, roles_json, state, phase, verification, reason,
	fix_limit, paused, result_commit, result_branch, created_at, updated_at, rev`

// InsertWorkflow adds a new workflow row.
func (t *Tx) InsertWorkflow(w *Workflow) error {
	roles, err := json.Marshal(w.Roles)
	if err != nil {
		return fmt.Errorf("encoding workflow roles: %w", err)
	}
	w.CreatedAt, w.UpdatedAt = t.now, t.now
	_, err = t.q.Exec(`INSERT INTO wf_workflows (`+workflowCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		w.ID, w.Title, w.RepoPath, w.RepoIdentity, w.TargetRef, w.BaseCommit, w.Goal, w.DoneWhen,
		w.ProfileName, w.ProfileJSON, w.ProfileDigest, string(roles), w.State, w.Phase, w.Verification, w.Reason,
		w.FixLimit, b2i(w.Paused), w.ResultCommit, w.ResultBranch, ms(w.CreatedAt), ms(w.UpdatedAt), w.Rev)
	if err != nil {
		return fmt.Errorf("inserting workflow %s: %w", w.ID, err)
	}
	return nil
}

// UpdateWorkflow writes back the mutable fields of a workflow.
func (t *Tx) UpdateWorkflow(w *Workflow) error {
	roles, err := json.Marshal(w.Roles)
	if err != nil {
		return fmt.Errorf("encoding workflow roles: %w", err)
	}
	w.UpdatedAt = t.now
	res, err := t.q.Exec(`UPDATE wf_workflows SET title=?, roles_json=?, state=?, phase=?, verification=?, reason=?,
		fix_limit=?, paused=?, result_commit=?, result_branch=?, updated_at=?, rev=rev+1 WHERE id=? AND rev=?`,
		w.Title, string(roles), w.State, w.Phase, w.Verification, w.Reason,
		w.FixLimit, b2i(w.Paused), w.ResultCommit, w.ResultBranch, ms(w.UpdatedAt), w.ID, w.Rev)
	if err != nil {
		return fmt.Errorf("updating workflow %s: %w", w.ID, err)
	}
	return checkRev(res, &w.Rev, "workflow "+w.ID)
}

func scanWorkflow(sc interface{ Scan(...any) error }) (*Workflow, error) {
	var w Workflow
	var roles string
	var paused int
	var created, updated int64
	if err := sc.Scan(&w.ID, &w.Title, &w.RepoPath, &w.RepoIdentity, &w.TargetRef, &w.BaseCommit, &w.Goal, &w.DoneWhen,
		&w.ProfileName, &w.ProfileJSON, &w.ProfileDigest, &roles, &w.State, &w.Phase, &w.Verification, &w.Reason,
		&w.FixLimit, &paused, &w.ResultCommit, &w.ResultBranch, &created, &updated, &w.Rev); err != nil {
		return nil, err
	}
	if roles != "" {
		if err := json.Unmarshal([]byte(roles), &w.Roles); err != nil {
			return nil, fmt.Errorf("decoding roles of workflow %s: %w", w.ID, err)
		}
	}
	w.Paused = paused != 0
	w.CreatedAt, w.UpdatedAt = fromMS(created), fromMS(updated)
	return &w, nil
}

// Workflow returns one workflow, or ErrNotFound.
func (t *Tx) Workflow(id string) (*Workflow, error) {
	w, err := scanWorkflow(t.q.QueryRow(`SELECT `+workflowCols+` FROM wf_workflows WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("workflow %s: %w", id, ErrNotFound)
	}
	return w, err
}

// Workflows returns every workflow, newest first.
func (t *Tx) Workflows() ([]*Workflow, error) {
	rows, err := t.q.Query(`SELECT ` + workflowCols + ` FROM wf_workflows ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("listing workflows: %w", err)
	}
	defer rows.Close()
	var out []*Workflow
	for rows.Next() {
		w, err := scanWorkflow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

const taskCols = `id, workflow_id, title, kind, spec_json, spec_digest, spec_version, depends_on, exec_state, phase,
	acceptance, fix_iterations, candidate_attempt_id, reason, created_at, updated_at, rev`

// InsertTask adds a task row.
func (t *Tx) InsertTask(k *Task) error {
	k.CreatedAt, k.UpdatedAt = t.now, t.now
	_, err := t.q.Exec(`INSERT INTO wf_tasks (`+taskCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		k.ID, k.WorkflowID, k.Title, k.Kind, k.SpecJSON, k.SpecDigest, k.SpecVersion, k.DependsOn, k.ExecState, k.Phase,
		k.Acceptance, k.FixIterations, k.CandidateAttemptID, k.Reason, ms(k.CreatedAt), ms(k.UpdatedAt), k.Rev)
	if err != nil {
		return fmt.Errorf("inserting task %s: %w", k.ID, err)
	}
	return nil
}

// UpdateTask writes back the mutable fields of a task.
func (t *Tx) UpdateTask(k *Task) error {
	k.UpdatedAt = t.now
	res, err := t.q.Exec(`UPDATE wf_tasks SET spec_json=?, spec_digest=?, spec_version=?, exec_state=?, phase=?, acceptance=?,
		fix_iterations=?, candidate_attempt_id=?, reason=?, updated_at=?, rev=rev+1 WHERE id=? AND rev=?`,
		k.SpecJSON, k.SpecDigest, k.SpecVersion, k.ExecState, k.Phase, k.Acceptance,
		k.FixIterations, k.CandidateAttemptID, k.Reason, ms(k.UpdatedAt), k.ID, k.Rev)
	if err != nil {
		return fmt.Errorf("updating task %s: %w", k.ID, err)
	}
	return checkRev(res, &k.Rev, "task "+k.ID)
}

// Tasks returns the tasks of a workflow in creation order.
func (t *Tx) Tasks(workflowID string) ([]*Task, error) {
	rows, err := t.q.Query(`SELECT `+taskCols+` FROM wf_tasks WHERE workflow_id=? ORDER BY created_at, id`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("listing tasks of workflow %s: %w", workflowID, err)
	}
	defer rows.Close()
	var out []*Task
	for rows.Next() {
		var k Task
		var created, updated int64
		if err := rows.Scan(&k.ID, &k.WorkflowID, &k.Title, &k.Kind, &k.SpecJSON, &k.SpecDigest, &k.SpecVersion, &k.DependsOn,
			&k.ExecState, &k.Phase, &k.Acceptance, &k.FixIterations, &k.CandidateAttemptID, &k.Reason, &created, &updated, &k.Rev); err != nil {
			return nil, err
		}
		k.CreatedAt, k.UpdatedAt = fromMS(created), fromMS(updated)
		out = append(out, &k)
	}
	return out, rows.Err()
}

const attemptCols = `id, workflow_id, task_id, seq, role, phase, prev_attempt_id, subject_attempt_id, tool, account, model, effort,
	exec_state, verdict, reason, workspace, branch, base_commit, candidate_commit, candidate_tree, snapshot_id,
	dispatch_key, dispatch_state, dispatch_at, session_id, session_title, artifacts_dir, independence,
	started_at, finished_at, created_at, updated_at, rev`

// InsertAttempt adds an attempt row. A second attempt with the same
// non-empty dispatch key violates the unique index: that is the guard
// against dispatching one step twice.
func (t *Tx) InsertAttempt(a *Attempt) error {
	a.CreatedAt, a.UpdatedAt = t.now, t.now
	_, err := t.q.Exec(`INSERT INTO wf_attempts (`+attemptCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.ID, a.WorkflowID, a.TaskID, a.Seq, a.Role, a.Phase, a.PrevAttemptID, a.SubjectAttemptID,
		a.Assignment.Tool, a.Assignment.Account, a.Assignment.Model, a.Assignment.Effort,
		a.ExecState, a.Verdict, a.Reason, a.Workspace, a.Branch, a.BaseCommit, a.CandidateCommit, a.CandidateTree, a.SnapshotID,
		a.DispatchKey, a.DispatchState, ms(a.DispatchAt), a.SessionID, a.SessionTitle, a.ArtifactsDir, a.Independence,
		ms(a.StartedAt), ms(a.FinishedAt), ms(a.CreatedAt), ms(a.UpdatedAt), a.Rev)
	if err != nil {
		return fmt.Errorf("inserting attempt %s: %w", a.ID, err)
	}
	return nil
}

// UpdateAttempt writes back the mutable fields of an attempt.
func (t *Tx) UpdateAttempt(a *Attempt) error {
	a.UpdatedAt = t.now
	res, err := t.q.Exec(`UPDATE wf_attempts SET exec_state=?, verdict=?, reason=?, workspace=?, branch=?, base_commit=?,
		candidate_commit=?, candidate_tree=?, snapshot_id=?, dispatch_state=?, dispatch_at=?, session_id=?, session_title=?,
		artifacts_dir=?, independence=?, started_at=?, finished_at=?, updated_at=?, rev=rev+1 WHERE id=? AND rev=?`,
		a.ExecState, a.Verdict, a.Reason, a.Workspace, a.Branch, a.BaseCommit,
		a.CandidateCommit, a.CandidateTree, a.SnapshotID, a.DispatchState, ms(a.DispatchAt), a.SessionID, a.SessionTitle,
		a.ArtifactsDir, a.Independence, ms(a.StartedAt), ms(a.FinishedAt), ms(a.UpdatedAt), a.ID, a.Rev)
	if err != nil {
		return fmt.Errorf("updating attempt %s: %w", a.ID, err)
	}
	return checkRev(res, &a.Rev, "attempt "+a.ID)
}

func scanAttempt(sc interface{ Scan(...any) error }) (*Attempt, error) {
	var a Attempt
	var dispatchAt, started, finished, created, updated int64
	if err := sc.Scan(&a.ID, &a.WorkflowID, &a.TaskID, &a.Seq, &a.Role, &a.Phase, &a.PrevAttemptID, &a.SubjectAttemptID,
		&a.Assignment.Tool, &a.Assignment.Account, &a.Assignment.Model, &a.Assignment.Effort,
		&a.ExecState, &a.Verdict, &a.Reason, &a.Workspace, &a.Branch, &a.BaseCommit, &a.CandidateCommit, &a.CandidateTree, &a.SnapshotID,
		&a.DispatchKey, &a.DispatchState, &dispatchAt, &a.SessionID, &a.SessionTitle, &a.ArtifactsDir, &a.Independence,
		&started, &finished, &created, &updated, &a.Rev); err != nil {
		return nil, err
	}
	a.DispatchAt, a.StartedAt, a.FinishedAt = fromMS(dispatchAt), fromMS(started), fromMS(finished)
	a.CreatedAt, a.UpdatedAt = fromMS(created), fromMS(updated)
	return &a, nil
}

// Attempt returns one attempt, or ErrNotFound.
func (t *Tx) Attempt(id string) (*Attempt, error) {
	a, err := scanAttempt(t.q.QueryRow(`SELECT `+attemptCols+` FROM wf_attempts WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("attempt %s: %w", id, ErrNotFound)
	}
	return a, err
}

// Attempts returns the attempts of a task in sequence order.
func (t *Tx) Attempts(taskID string) ([]*Attempt, error) {
	rows, err := t.q.Query(`SELECT `+attemptCols+` FROM wf_attempts WHERE task_id=? ORDER BY seq, created_at`, taskID)
	if err != nil {
		return nil, fmt.Errorf("listing attempts of task %s: %w", taskID, err)
	}
	defer rows.Close()
	var out []*Attempt
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AddEvent appends to the workflow's history.
func (t *Tx) AddEvent(workflowID, attemptID, kind string, detail any) error {
	var text string
	switch d := detail.(type) {
	case nil:
	case string:
		text = d
	default:
		b, err := json.Marshal(d)
		if err != nil {
			return fmt.Errorf("encoding event %s: %w", kind, err)
		}
		text = string(b)
	}
	if _, err := t.q.Exec(`INSERT INTO wf_events (workflow_id, attempt_id, ts, kind, detail) VALUES (?,?,?,?,?)`,
		workflowID, attemptID, ms(t.now), kind, text); err != nil {
		return fmt.Errorf("recording event %s: %w", kind, err)
	}
	return nil
}

// Event is one history entry.
type Event struct {
	ID         int64     `json:"id"`
	WorkflowID string    `json:"workflow_id"`
	AttemptID  string    `json:"attempt_id,omitempty"`
	TS         time.Time `json:"ts"`
	Kind       string    `json:"kind"`
	Detail     string    `json:"detail,omitempty"`
}

// Events returns the history of a workflow, oldest first.
func (t *Tx) Events(workflowID string) ([]Event, error) {
	rows, err := t.q.Query(`SELECT id, workflow_id, attempt_id, ts, kind, detail FROM wf_events WHERE workflow_id=? ORDER BY id`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("listing events of workflow %s: %w", workflowID, err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var ts int64
		if err := rows.Scan(&e.ID, &e.WorkflowID, &e.AttemptID, &ts, &e.Kind, &e.Detail); err != nil {
			return nil, err
		}
		e.TS = fromMS(ts)
		out = append(out, e)
	}
	return out, rows.Err()
}

// LastEventID returns the id of workflowID's newest event of kind, 0 when
// it has none. Event ids grow with time, so they order events without
// relying on the clock.
func (t *Tx) LastEventID(workflowID, kind string) (int64, error) {
	var id int64
	if err := t.q.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM wf_events WHERE workflow_id=? AND kind=?`, workflowID, kind).Scan(&id); err != nil {
		return 0, fmt.Errorf("reading the last %s event of workflow %s: %w", kind, workflowID, err)
	}
	return id, nil
}

// ReceiptRow indexes one check run whose receipt file holds the evidence.
type ReceiptRow struct {
	AttemptID     string `json:"attempt_id"`
	SnapshotID    string `json:"snapshot_id"`
	CheckName     string `json:"check"`
	RunIndex      int    `json:"run"`
	Outcome       string `json:"outcome"`
	ExitCode      int    `json:"exit_code"`
	ReceiptPath   string `json:"receipt_path"`
	ReceiptSHA256 string `json:"receipt_sha256"`
}

// InsertReceipt indexes a receipt.
func (t *Tx) InsertReceipt(r ReceiptRow) error {
	if _, err := t.q.Exec(`INSERT INTO wf_receipts (attempt_id, snapshot_id, check_name, run_index, outcome, exit_code,
		receipt_path, receipt_sha256, created_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		r.AttemptID, r.SnapshotID, r.CheckName, r.RunIndex, r.Outcome, r.ExitCode, r.ReceiptPath, r.ReceiptSHA256, ms(t.now)); err != nil {
		return fmt.Errorf("indexing receipt of %s: %w", r.CheckName, err)
	}
	return nil
}

// Receipts returns the indexed receipts of an attempt.
func (t *Tx) Receipts(attemptID string) ([]ReceiptRow, error) {
	rows, err := t.q.Query(`SELECT attempt_id, snapshot_id, check_name, run_index, outcome, exit_code, receipt_path, receipt_sha256
		FROM wf_receipts WHERE attempt_id=? ORDER BY id`, attemptID)
	if err != nil {
		return nil, fmt.Errorf("listing receipts of attempt %s: %w", attemptID, err)
	}
	defer rows.Close()
	var out []ReceiptRow
	for rows.Next() {
		var r ReceiptRow
		if err := rows.Scan(&r.AttemptID, &r.SnapshotID, &r.CheckName, &r.RunIndex, &r.Outcome, &r.ExitCode, &r.ReceiptPath, &r.ReceiptSHA256); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FindingRow indexes one review finding.
type FindingRow struct {
	AttemptID  string `json:"attempt_id"`
	SnapshotID string `json:"snapshot_id"`
	FindingID  string `json:"id"`
	Severity   string `json:"severity"`
	Kind       string `json:"kind"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Summary    string `json:"summary"`
	Status     string `json:"status"`
}

// InsertFinding indexes a finding.
func (t *Tx) InsertFinding(f FindingRow) error {
	if f.Status == "" {
		f.Status = "open"
	}
	if _, err := t.q.Exec(`INSERT INTO wf_findings (attempt_id, snapshot_id, finding_id, severity, kind, file, line, summary, status, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)`, f.AttemptID, f.SnapshotID, f.FindingID, f.Severity, f.Kind, f.File, f.Line, f.Summary, f.Status, ms(t.now)); err != nil {
		return fmt.Errorf("indexing finding %s: %w", f.FindingID, err)
	}
	return nil
}

// Findings returns the findings of an attempt.
func (t *Tx) Findings(attemptID string) ([]FindingRow, error) {
	rows, err := t.q.Query(`SELECT attempt_id, snapshot_id, finding_id, severity, kind, file, line, summary, status
		FROM wf_findings WHERE attempt_id=? ORDER BY id`, attemptID)
	if err != nil {
		return nil, fmt.Errorf("listing findings of attempt %s: %w", attemptID, err)
	}
	defer rows.Close()
	var out []FindingRow
	for rows.Next() {
		var f FindingRow
		if err := rows.Scan(&f.AttemptID, &f.SnapshotID, &f.FindingID, &f.Severity, &f.Kind, &f.File, &f.Line, &f.Summary, &f.Status); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Lease is one held resource.
type Lease struct {
	Resource   string    `json:"resource"`
	WorkflowID string    `json:"workflow_id"`
	AttemptID  string    `json:"attempt_id"`
	AcquiredAt time.Time `json:"acquired_at"`
	Note       string    `json:"note,omitempty"`
}

// AcquireLease takes a resource for an attempt. Taking a resource the same
// attempt already holds succeeds (a retried tick); another owner gets a
// *LeaseHeldError.
func (t *Tx) AcquireLease(resource, workflowID, attemptID, note string) error {
	var holderWF, holderAttempt string
	err := t.q.QueryRow(`SELECT workflow_id, attempt_id FROM wf_leases WHERE resource=?`, resource).Scan(&holderWF, &holderAttempt)
	switch {
	case err == nil:
		if holderAttempt == attemptID {
			return nil
		}
		return &LeaseHeldError{Resource: resource, WorkflowID: holderWF, AttemptID: holderAttempt}
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("reading lease %s: %w", resource, err)
	}
	if _, err := t.q.Exec(`INSERT INTO wf_leases (resource, workflow_id, attempt_id, acquired_at, note) VALUES (?,?,?,?,?)`,
		resource, workflowID, attemptID, ms(t.now), note); err != nil {
		return fmt.Errorf("taking lease %s: %w", resource, err)
	}
	return nil
}

// ReleaseLease frees a resource, only when attemptID still holds it.
func (t *Tx) ReleaseLease(resource, attemptID string) error {
	if _, err := t.q.Exec(`DELETE FROM wf_leases WHERE resource=? AND attempt_id=?`, resource, attemptID); err != nil {
		return fmt.Errorf("releasing lease %s: %w", resource, err)
	}
	return nil
}

// Leases returns every held resource.
func (t *Tx) Leases() ([]Lease, error) {
	rows, err := t.q.Query(`SELECT resource, workflow_id, attempt_id, acquired_at, note FROM wf_leases ORDER BY resource`)
	if err != nil {
		return nil, fmt.Errorf("listing leases: %w", err)
	}
	defer rows.Close()
	var out []Lease
	for rows.Next() {
		var l Lease
		var at int64
		if err := rows.Scan(&l.Resource, &l.WorkflowID, &l.AttemptID, &at, &l.Note); err != nil {
			return nil, err
		}
		l.AcquiredAt = fromMS(at)
		out = append(out, l)
	}
	return out, rows.Err()
}

// UpdateAttemptAssignment rewrites the assignment of an attempt that has
// not been dispatched yet.
func (t *Tx) UpdateAttemptAssignment(a *Attempt) error {
	a.UpdatedAt = t.now
	res, err := t.q.Exec(`UPDATE wf_attempts SET tool=?, account=?, model=?, effort=?, updated_at=?, rev=rev+1
		WHERE id=? AND rev=? AND session_id=''`,
		a.Assignment.Tool, a.Assignment.Account, a.Assignment.Model, a.Assignment.Effort, ms(a.UpdatedAt), a.ID, a.Rev)
	if err != nil {
		return fmt.Errorf("updating assignment of attempt %s: %w", a.ID, err)
	}
	return checkRev(res, &a.Rev, "assignment of attempt "+a.ID)
}
