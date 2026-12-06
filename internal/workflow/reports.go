package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ImplementationReport is what the implementer writes when it stops. The
// controller trusts none of its claims: the candidate is read from git and
// checked by the verifier. Status "blocked" carries the agent's reason.
type ImplementationReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"`
	WorkflowID    string `json:"workflow_id"`
	TaskID        string `json:"task_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done or blocked
	Summary       string `json:"summary"`
}

// Finding is one review result. Severity "blocking" holds the candidate
// back; kind separates a confirmed defect from a suspicion or advice.
type Finding struct {
	ID        string `json:"id"`
	Severity  string `json:"severity"` // blocking, non_blocking
	Kind      string `json:"kind"`     // confirmed_defect, suspicion, recommendation
	File      string `json:"file,omitempty"`
	Line      int    `json:"line,omitempty"`
	Condition string `json:"condition,omitempty"`
	Expected  string `json:"expected,omitempty"`
	Actual    string `json:"actual,omitempty"`
	Evidence  string `json:"evidence,omitempty"`
	Summary   string `json:"summary"`
}

// ReviewReport is what the reviewer writes.
type ReviewReport struct {
	SchemaVersion int       `json:"schema_version"`
	ReportType    string    `json:"report_type"`
	WorkflowID    string    `json:"workflow_id"`
	TaskID        string    `json:"task_id"`
	AttemptID     string    `json:"attempt_id"`
	SnapshotID    string    `json:"snapshot_id"`
	Verdict       string    `json:"verdict"` // pass, changes_requested
	Summary       string    `json:"summary"`
	Findings      []Finding `json:"findings"`
}

// ErrNoReport means the report file does not exist yet.
var ErrNoReport = errors.New("no report yet")

// ReportMismatchError means a report exists but belongs to another attempt
// or snapshot: kept as evidence, never used for this attempt.
type ReportMismatchError struct{ Field, Got, Want string }

func (e *ReportMismatchError) Error() string {
	return fmt.Sprintf("report %s is %q, want %q", e.Field, e.Got, e.Want)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoReport
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid JSON in %s: %w", path, err)
	}
	return nil
}

func checkIDs(fields [][3]string) error {
	for _, f := range fields {
		if f[1] != f[2] {
			return &ReportMismatchError{Field: f[0], Got: f[1], Want: f[2]}
		}
	}
	return nil
}

// PlanReport is what the planner writes next to its plan file.
type PlanReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"`
	WorkflowID    string `json:"workflow_id"`
	TaskID        string `json:"task_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done or blocked
	Summary       string `json:"summary"`
}

// ReadPlanReport reads and validates the planner's report.
func ReadPlanReport(path string, a *Attempt) (PlanReport, error) {
	var r PlanReport
	if err := readJSON(path, &r); err != nil {
		return r, err
	}
	if err := checkIDs([][3]string{
		{"schema_version", fmt.Sprint(r.SchemaVersion), "1"},
		{"report_type", r.ReportType, "plan"},
		{"workflow_id", r.WorkflowID, a.WorkflowID},
		{"task_id", r.TaskID, a.TaskID},
		{"attempt_id", r.AttemptID, a.ID},
	}); err != nil {
		return r, err
	}
	if r.Status != "done" && r.Status != "blocked" {
		return r, fmt.Errorf("report status %q is neither done nor blocked", r.Status)
	}
	return r, nil
}

// ReadImplementationReport reads and validates the implementer's report.
func ReadImplementationReport(path string, a *Attempt) (ImplementationReport, error) {
	var r ImplementationReport
	if err := readJSON(path, &r); err != nil {
		return r, err
	}
	if err := checkIDs([][3]string{
		{"schema_version", fmt.Sprint(r.SchemaVersion), "1"},
		{"report_type", r.ReportType, "implementation"},
		{"workflow_id", r.WorkflowID, a.WorkflowID},
		{"task_id", r.TaskID, a.TaskID},
		{"attempt_id", r.AttemptID, a.ID},
	}); err != nil {
		return r, err
	}
	if r.Status != "done" && r.Status != "blocked" {
		return r, fmt.Errorf("report status %q is neither done nor blocked", r.Status)
	}
	return r, nil
}

// ReadReviewReport reads and validates the reviewer's report against the
// attempt and the snapshot it reviewed.
func ReadReviewReport(path string, a *Attempt) (ReviewReport, error) {
	var r ReviewReport
	if err := readJSON(path, &r); err != nil {
		return r, err
	}
	if err := checkIDs([][3]string{
		{"schema_version", fmt.Sprint(r.SchemaVersion), "1"},
		{"report_type", r.ReportType, "review"},
		{"workflow_id", r.WorkflowID, a.WorkflowID},
		{"task_id", r.TaskID, a.TaskID},
		{"attempt_id", r.AttemptID, a.ID},
		{"snapshot_id", r.SnapshotID, a.SnapshotID},
	}); err != nil {
		return r, err
	}
	if r.Verdict != "pass" && r.Verdict != "changes_requested" {
		return r, fmt.Errorf("review verdict %q is neither pass nor changes_requested", r.Verdict)
	}
	ids := map[string]bool{}
	blocking := 0
	for i, f := range r.Findings {
		if f.ID == "" || ids[f.ID] {
			return r, fmt.Errorf("finding %d: missing or duplicate id %q", i+1, f.ID)
		}
		ids[f.ID] = true
		switch f.Severity {
		case "blocking":
			blocking++
		case "non_blocking":
		default:
			return r, fmt.Errorf("finding %s: severity %q is neither blocking nor non_blocking", f.ID, f.Severity)
		}
		switch f.Kind {
		case "confirmed_defect", "suspicion", "recommendation":
		default:
			return r, fmt.Errorf("finding %s: unknown kind %q", f.ID, f.Kind)
		}
		if strings.TrimSpace(f.Summary) == "" {
			return r, fmt.Errorf("finding %s: empty summary", f.ID)
		}
	}
	if r.Verdict == "pass" && blocking > 0 {
		return r, fmt.Errorf("review verdict pass contradicts %d blocking finding(s)", blocking)
	}
	return r, nil
}

// BlockingFindings counts blocking findings.
func (r ReviewReport) BlockingFindings() int {
	n := 0
	for _, f := range r.Findings {
		if f.Severity == "blocking" {
			n++
		}
	}
	return n
}

// ReadVerificationSummary reads the runner's summary and checks it belongs
// to the attempt and snapshot.
func ReadVerificationSummary(path string, a *Attempt) (VerificationSummary, error) {
	var s VerificationSummary
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, ErrNoReport
	}
	if err != nil {
		return s, fmt.Errorf("reading %s: %w", path, err)
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("invalid JSON in %s: %w", path, err)
	}
	if err := checkIDs([][3]string{
		{"report_type", s.ReportType, "verification"},
		{"workflow_id", s.WorkflowID, a.WorkflowID},
		{"attempt_id", s.AttemptID, a.ID},
		{"snapshot_id", s.SnapshotID, a.SnapshotID},
		{"candidate_commit", s.Candidate, a.CandidateCommit},
	}); err != nil {
		return s, err
	}
	switch s.Verdict {
	case VerdictPass, VerdictFail, VerdictInconclusive, VerdictWaitInput:
	default:
		return s, fmt.Errorf("verification verdict %q is unknown", s.Verdict)
	}
	return s, nil
}
