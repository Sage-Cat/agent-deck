package workflow

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// InsertRefactorState adds the record of a new refactoring workflow.
func (t *Tx) InsertRefactorState(s *RefactorState) error {
	b, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("encoding refactoring state %s: %w", s.WorkflowID, err)
	}
	if _, err := t.q.Exec(`INSERT INTO wf_refactorings (workflow_id, state_json, created_at, updated_at, rev) VALUES (?,?,?,?,?)`,
		s.WorkflowID, string(b), ms(t.now), ms(t.now), s.Rev); err != nil {
		return fmt.Errorf("inserting refactoring state %s: %w", s.WorkflowID, err)
	}
	return nil
}

// RefactorState reads the record of a refactoring workflow.
func (t *Tx) RefactorState(workflowID string) (*RefactorState, error) {
	var js string
	var rev int
	err := t.q.QueryRow(`SELECT state_json, rev FROM wf_refactorings WHERE workflow_id=?`, workflowID).Scan(&js, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("refactoring state of workflow %s: %w", workflowID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading refactoring state %s: %w", workflowID, err)
	}
	var s RefactorState
	if err := json.Unmarshal([]byte(js), &s); err != nil {
		return nil, fmt.Errorf("decoding refactoring state %s: %w", workflowID, err)
	}
	s.Rev = rev
	return &s, nil
}

// UpdateRefactorState writes the record back, only over the revision it
// was read at.
func (t *Tx) UpdateRefactorState(s *RefactorState) error {
	b, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("encoding refactoring state %s: %w", s.WorkflowID, err)
	}
	res, err := t.q.Exec(`UPDATE wf_refactorings SET state_json=?, updated_at=?, rev=rev+1 WHERE workflow_id=? AND rev=?`,
		string(b), ms(t.now), s.WorkflowID, s.Rev)
	if err != nil {
		return fmt.Errorf("updating refactoring state %s: %w", s.WorkflowID, err)
	}
	return checkRev(res, &s.Rev, "refactoring state "+s.WorkflowID)
}

// cycle returns cycle n, nil when it was never opened.
func (s *RefactorState) cycle(n int) *Cycle {
	for _, c := range s.Cycles {
		if c.N == n {
			return c
		}
	}
	return nil
}

// current is the newest cycle, nil before the first.
func (s *RefactorState) current() *Cycle {
	if len(s.Cycles) == 0 {
		return nil
	}
	return s.Cycles[len(s.Cycles)-1]
}

// passedCycles counts the cycles that passed every gate.
func (s *RefactorState) passedCycles() int {
	n := 0
	for _, c := range s.Cycles {
		if c.State == "passed" {
			n++
		}
	}
	return n
}

// plan is the newest frozen version, nil before the freeze.
func (s *RefactorState) plan() *PlanVersion {
	if len(s.Plans) == 0 {
		return nil
	}
	return &s.Plans[len(s.Plans)-1]
}

// integration is the newest integration, nil before the first.
func (s *RefactorState) integration() *Integration {
	if len(s.Integrations) == 0 {
		return nil
	}
	return s.Integrations[len(s.Integrations)-1]
}

// finding returns a register finding by id.
func (s *RefactorState) finding(id string) *RegFinding {
	for _, f := range s.Findings {
		if f.ID == id {
			return f
		}
	}
	return nil
}

// approved reports whether the user approved gate with this digest.
func (s *RefactorState) approved(gate, digest string) bool {
	for _, a := range s.Approvals {
		if a.Gate == gate && a.Digest == digest {
			return true
		}
	}
	return false
}

// pending are the findings that still hold the workflow: blocking ones not
// closed, and any finding without a ruling.
func (s *RefactorState) pending() []*RegFinding {
	var out []*RegFinding
	for _, f := range s.Findings {
		if f.Status == FindingClosed {
			continue
		}
		if f.Status == FindingOpen || f.Severity == SeverityBlocking {
			out = append(out, f)
		}
	}
	return out
}
