package workflow

// Readers of the reports a research workflow's agents write. Each checks
// the header (type, workflow, attempt, status); the content is checked
// against the evidence by the controller.

// ReadResearchPlanReport reads the lead's plan.
func ReadResearchPlanReport(path string, a *Attempt) (ResearchPlanReport, error) {
	var r ResearchPlanReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	return r, checkHeader(a, "research_plan", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked")
}

// ReadFindingsReport reads a researcher's findings.
func ReadFindingsReport(path string, a *Attempt) (FindingsReport, error) {
	var r FindingsReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	return r, checkHeader(a, "research_findings", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "incomplete", "blocked")
}

// ReadGapsReport reads the analyst's report.
func ReadGapsReport(path string, a *Attempt) (GapsReport, error) {
	var r GapsReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	return r, checkHeader(a, "research_gaps", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked")
}

// ReadDirectionReport reads the lead's decision after a wave or an audit.
func ReadDirectionReport(path string, a *Attempt) (DirectionReport, error) {
	var r DirectionReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	return r, checkHeader(a, "research_direction", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked")
}

// ReadSynthesisReport reads the synthesizer's report.
func ReadSynthesisReport(path string, a *Attempt) (SynthesisReport, error) {
	var r SynthesisReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	return r, checkHeader(a, "research_synthesis", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "blocked")
}

// ReadAuditReport reads the auditor's report.
func ReadAuditReport(path string, a *Attempt) (AuditReport, error) {
	var r AuditReport
	if err := readJSONLoose(path, &r); err != nil {
		return r, err
	}
	return r, checkHeader(a, "research_audit", r.ReportType, r.WorkflowID, r.AttemptID, r.Status, "done", "incomplete", "blocked")
}
