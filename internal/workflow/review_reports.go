package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Reports of a review workflow. They are read leniently (unknown fields are
// kept out, not refused) but every finding must say what and where.

// PeerFinding is one finding of an independent reviewer.
type PeerFinding struct {
	Claim           string `json:"claim"`
	Location        string `json:"location"`
	Requirement     string `json:"requirement,omitempty"`
	Trigger         string `json:"trigger,omitempty"`
	Impact          string `json:"impact,omitempty"`
	Evidence        string `json:"evidence,omitempty"`
	Counterevidence string `json:"counterevidence,omitempty"`
	Verification    string `json:"verification,omitempty"`
}

// Coverage is what a reviewer checked, what not, and what it assumed.
type Coverage struct {
	Checked     string `json:"checked"`
	NotChecked  string `json:"not_checked,omitempty"`
	Assumptions string `json:"assumptions,omitempty"`
}

// PeerReport is what an independent reviewer writes. Status "incomplete"
// means it ran out of time or budget: not "no problems".
type PeerReport struct {
	SchemaVersion int           `json:"schema_version"`
	ReportType    string        `json:"report_type"`
	WorkflowID    string        `json:"workflow_id"`
	AttemptID     string        `json:"attempt_id"`
	Status        string        `json:"status"` // done, incomplete or blocked
	Summary       string        `json:"summary"`
	Coverage      Coverage      `json:"coverage"`
	Findings      []PeerFinding `json:"findings"`
}

// RegisterFinding is a finding under its neutral id.
type RegisterFinding struct {
	ID string `json:"id"`
	PeerFinding
}

// RegisterCoverage is a reviewer's coverage under a neutral name.
type RegisterCoverage struct {
	Reviewer string `json:"reviewer"`
	Complete bool   `json:"complete"`
	Coverage
}

// Register is what the lead rules on.
type Register struct {
	SchemaVersion int                `json:"schema_version"`
	Findings      []RegisterFinding  `json:"findings"`
	Coverage      []RegisterCoverage `json:"coverage"`
}

// Ruling statuses.
const (
	RulingConfirmed  = "confirmed"
	RulingRefuted    = "refuted"
	RulingUnresolved = "unresolved"
	RulingTradeoff   = "tradeoff"
)

// Ruling is the lead's status for one finding of the register.
type Ruling struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Significant bool   `json:"significant"`
	Reason      string `json:"reason"`
}

// Gap is something the lead's risk map holds that no reviewer reported.
type Gap struct {
	Claim    string `json:"claim"`
	Location string `json:"location,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Probe is one targeted check the lead asks for.
type Probe struct {
	ID         string   `json:"id"`
	Question   string   `json:"question"`
	FindingIDs []string `json:"finding_ids,omitempty"`
}

// ArbitrationReport is the lead's rulings on the register.
type ArbitrationReport struct {
	SchemaVersion int      `json:"schema_version"`
	ReportType    string   `json:"report_type"`
	WorkflowID    string   `json:"workflow_id"`
	AttemptID     string   `json:"attempt_id"`
	Status        string   `json:"status"` // done or blocked
	Summary       string   `json:"summary"`
	Findings      []Ruling `json:"findings"`
	Gaps          []Gap    `json:"gaps"`
	Probes        []Probe  `json:"probes"`
}

// ProbeResult answers one probe.
type ProbeResult struct {
	ID       string `json:"id"`
	Outcome  string `json:"outcome"` // confirmed, refuted or inconclusive
	Answer   string `json:"answer"`
	Evidence string `json:"evidence,omitempty"`
}

// ProbeReport is what the probe writes.
type ProbeReport struct {
	SchemaVersion int           `json:"schema_version"`
	ReportType    string        `json:"report_type"`
	WorkflowID    string        `json:"workflow_id"`
	AttemptID     string        `json:"attempt_id"`
	Status        string        `json:"status"` // done or blocked
	Summary       string        `json:"summary"`
	Results       []ProbeResult `json:"results"`
}

// StepReport closes a lead step that writes a file: the risk map or the
// final result.
type StepReport struct {
	SchemaVersion int    `json:"schema_version"`
	ReportType    string `json:"report_type"`
	WorkflowID    string `json:"workflow_id"`
	AttemptID     string `json:"attempt_id"`
	Status        string `json:"status"` // done or blocked
	Summary       string `json:"summary"`
}

// readJSONLoose reads a JSON file an agent wrote, ignoring fields it added.
func readJSONLoose(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoReport
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("invalid JSON in %s: %w", path, err)
	}
	return nil
}

func checkHeader(a *Attempt, typ, gotType, workflowID, attemptID, status string, statuses ...string) error {
	if err := checkIDs([][3]string{{"report_type", gotType, typ}, {"workflow_id", workflowID, a.WorkflowID},
		{"attempt_id", attemptID, a.ID}}); err != nil {
		return err
	}
	for _, s := range statuses {
		if status == s {
			return nil
		}
	}
	return fmt.Errorf("status %q is not one of %s", status, strings.Join(statuses, ", "))
}

// ReadPeerReport reads and checks an independent review.
func ReadPeerReport(path string, a *Attempt) (PeerReport, error) {
	var r PeerReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, "peer_review", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "incomplete", "blocked"); err != nil {
		return r, err
	}
	for i, f := range r.Findings {
		if strings.TrimSpace(f.Claim) == "" || strings.TrimSpace(f.Location) == "" {
			return r, fmt.Errorf("finding %d has no claim or no location", i+1)
		}
	}
	return r, nil
}

// ReadArbitrationReport reads and checks the lead's rulings.
func ReadArbitrationReport(path string, a *Attempt) (ArbitrationReport, error) {
	var r ArbitrationReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, "arbitration", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked"); err != nil {
		return r, err
	}
	for _, f := range r.Findings {
		switch f.Status {
		case RulingConfirmed, RulingRefuted, RulingUnresolved, RulingTradeoff:
		default:
			return r, fmt.Errorf("finding %s has status %q, want confirmed, refuted, unresolved or tradeoff", f.ID, f.Status)
		}
	}
	for i, p := range r.Probes {
		if strings.TrimSpace(p.Question) == "" {
			return r, fmt.Errorf("probe %d has no question", i+1)
		}
	}
	return r, nil
}

// ReadProbeReport reads and checks the probe's answers.
func ReadProbeReport(path string, a *Attempt) (ProbeReport, error) {
	var r ProbeReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	return r, checkHeader(a, "probe", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked")
}

// ReadStepReport reads and checks the report of a lead step.
func ReadStepReport(path string, a *Attempt) (StepReport, error) {
	var r StepReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	typ := "riskmap"
	switch a.Phase {
	case PhaseReport:
		typ = "final"
	case PhaseEvidence:
		typ = "evidence"
	}
	return r, checkHeader(a, typ, r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked")
}
