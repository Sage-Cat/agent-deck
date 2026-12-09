package workflow

import (
	"fmt"
	"strings"
)

// Readers of the reports of a writing workflow. Each checks the header and
// what a later step relies on; a report that fails is sent back (the lead)
// or rerun (an agent under it), never half-used.

var (
	writingSeverities  = []string{SeverityCritical, SeverityMajor, SeverityMinor}
	writingConfidences = []string{"high", "medium", "low"}
	writingFixes       = []string{"text", "evidence", "decision"}
	decisionStatuses   = []string{"accepted", "rejected", "unresolved"}
)

func oneOf(v string, allowed []string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

// ReadIntakeReport reads the lead's intake.
func ReadIntakeReport(path string, a *Attempt) (IntakeReport, error) {
	var r IntakeReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, "intake", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked"); err != nil {
		return r, err
	}
	return r, nil
}

// ReadDraftReport reads the lead's draft.
func ReadDraftReport(path string, a *Attempt) (DraftReport, error) {
	var r DraftReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, "draft", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked"); err != nil {
		return r, err
	}
	if r.Status == "done" && strings.TrimSpace(r.Commit) == "" {
		return r, fmt.Errorf("the report names no commit")
	}
	return r, nil
}

// ReadIntegrationReport reads the lead's integration or revision.
func ReadIntegrationReport(path string, a *Attempt) (IntegrationReport, error) {
	var r IntegrationReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, "integration", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked"); err != nil {
		return r, err
	}
	if r.Status != "done" {
		return r, nil
	}
	if strings.TrimSpace(r.Commit) == "" {
		return r, fmt.Errorf("the report names no commit")
	}
	for i, d := range r.Decisions {
		if strings.TrimSpace(d.Ref) == "" {
			return r, fmt.Errorf("decision %d has no ref", i+1)
		}
		if !oneOf(d.Status, decisionStatuses) {
			return r, fmt.Errorf("decision %s has status %q, want accepted, rejected or unresolved", d.Ref, d.Status)
		}
		if d.Status != "accepted" && strings.TrimSpace(d.Reason) == "" {
			return r, fmt.Errorf("decision %s is %s without a reason", d.Ref, d.Status)
		}
	}
	return r, nil
}

func checkWritingFindings(fs []WritingFinding, validator bool) error {
	seen := map[string]bool{}
	for i, f := range fs {
		switch {
		case strings.TrimSpace(f.ID) == "":
			return fmt.Errorf("finding %d has no id", i+1)
		case seen[f.ID]:
			return fmt.Errorf("finding id %s is used twice", f.ID)
		case strings.TrimSpace(f.Location) == "" || strings.TrimSpace(f.Explanation) == "":
			return fmt.Errorf("finding %s has no location or no explanation", f.ID)
		case !oneOf(f.Severity, writingSeverities):
			return fmt.Errorf("finding %s has severity %q, want critical, major or minor", f.ID, f.Severity)
		case !oneOf(f.Confidence, writingConfidences):
			return fmt.Errorf("finding %s has confidence %q, want high, medium or low", f.ID, f.Confidence)
		case validator && f.Significant() && !oneOf(f.Fix, writingFixes):
			return fmt.Errorf("finding %s has fix %q, want text, evidence or decision", f.ID, f.Fix)
		}
		seen[f.ID] = true
	}
	return nil
}

// ReadWritingReviewReport reads one reviewer's report.
func ReadWritingReviewReport(path string, a *Attempt) (WritingReviewReport, error) {
	var r WritingReviewReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, "writing_review", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "incomplete", "blocked"); err != nil {
		return r, err
	}
	return r, checkWritingFindings(r.Findings, false)
}

// ReadValidationReport reads the validator's verdict.
func ReadValidationReport(path string, a *Attempt) (ValidationReport, error) {
	var r ValidationReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	if err := checkHeader(a, "validation", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked"); err != nil {
		return r, err
	}
	if r.Status != "done" {
		return r, nil
	}
	if r.Verdict != "pass" && r.Verdict != "fail" {
		return r, fmt.Errorf("verdict %q, want pass or fail", r.Verdict)
	}
	if !r.RegisterChecked {
		return r, fmt.Errorf("register_checked is false: go through the whole text for significant claims the register lacks")
	}
	if err := checkWritingFindings(r.Findings, true); err != nil {
		return r, err
	}
	if r.Verdict == "pass" {
		for _, f := range r.Findings {
			if f.Significant() {
				return r, fmt.Errorf("verdict pass with %s finding %s", f.Severity, f.ID)
			}
		}
	}
	return r, nil
}
