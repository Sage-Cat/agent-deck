package workflow

import (
	"fmt"
	"strings"
)

// ResearchJobView is one research job as the CLI and the TUI show it.
type ResearchJobView struct {
	ID       string `json:"id"`
	Wave     int    `json:"wave"`
	Role     string `json:"role"`
	Question string `json:"question"`
	// State: queued, running, waiting, blocked, done, incomplete, stopped
	// (the researcher could not go on), failed or cancelled.
	State        string `json:"state"`
	Attempt      string `json:"attempt,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
	Reason       string `json:"reason,omitempty"`
	// Findings is the accepted report of the job's newest finished attempt.
	Findings string `json:"findings,omitempty"`
	Active   bool   `json:"active,omitempty"`
}

// ResearchAgent is one research role and what it runs.
type ResearchAgent struct {
	Label   string `json:"label"`
	Role    string `json:"role"`
	Tool    string `json:"tool"`
	Model   string `json:"model"`
	Effort  string `json:"effort"`
	Account string `json:"account,omitempty"` // "" is the tool's default account
}

// ResearchStep is a step that needs the user.
type ResearchStep struct {
	Attempt string `json:"attempt"`
	Role    string `json:"role"`
	State   string `json:"state"`
	Reason  string `json:"reason"`
}

// ResearchProgress is the state of a research workflow for the CLI and
// the TUI.
type ResearchProgress struct {
	Question string         `json:"question"`
	Depth    string         `json:"depth"`
	Budget   ResearchBudget `json:"budget"`
	// ReadCommands are the commands it may read remote sources with.
	ReadCommands []string          `json:"read_commands"`
	Used         ResearchUsed      `json:"used"`
	Phase        Phase             `json:"phase"`
	Wave         int               `json:"wave"`
	Agents       []ResearchAgent   `json:"agents"`
	Jobs         []ResearchJobView `json:"jobs"`
	// Directions are the questions of the jobs at work.
	Directions []string `json:"active_directions"`
	// Mandatory is how many mandatory subquestions are answered, of all.
	MandatoryAnswered int `json:"mandatory_answered"`
	MandatoryTotal    int `json:"mandatory_total"`
	// Contradictions counts significant unresolved contradictions.
	Contradictions int            `json:"unresolved_contradictions"`
	Availability   map[string]int `json:"source_availability"`
	Blocked        []ResearchStep `json:"needs_user"`
	// Set once the workflow is ready.
	Outcome string `json:"outcome,omitempty"`
	Stop    string `json:"stop_reason,omitempty"`
	Audit   string `json:"audit,omitempty"`
	// Paths.
	Result   string `json:"result"`
	Evidence string `json:"evidence"`
	Data     string `json:"result_json"`
}

// jobView is a job and its newest attempt.
func jobView(c *Controller, w *Workflow, j *ResearchJob, atts []*Attempt) ResearchJobView {
	jf := jobFindings{job: j}
	ja := jobAttempts(atts, j.ID)
	if len(ja) > 0 {
		jf.latest = ja[len(ja)-1]
	}
	v := ResearchJobView{ID: j.ID, Wave: j.Wave, Role: j.Role, Question: j.Request.Question, Active: j.Request.Active}
	for i := len(ja) - 1; i >= 0; i-- {
		var f FindingsReport
		if ja[i].ExecState == ExecFinished && readJSONLoose(c.acceptedPath(w, ja[i]), &f) == nil {
			jf.from, jf.findings = ja[i], &f
			v.Findings = c.acceptedPath(w, ja[i])
			break
		}
	}
	v.State, v.Attempt, v.Reason = researchJobState(jf)
	if jf.latest != nil {
		v.SessionID, v.SessionTitle = jf.latest.SessionID, jf.latest.SessionTitle
	}
	return v
}

// ResearchProgress reports the state of a research workflow: its question,
// depth and budget, phase and wave, agents, jobs, coverage, contradictions,
// source availability, the steps that need the user and, once it is done,
// its outcome and stop reason.
func (c *Controller) ResearchProgress(id string) (ResearchProgress, error) {
	w, t, atts, err := c.load(id)
	if err != nil {
		return ResearchProgress{}, err
	}
	if !IsResearchKind(t.Kind) {
		return ResearchProgress{}, fmt.Errorf("workflow %s is not a research workflow", id)
	}
	run, err := c.loadResearch(t)
	if err != nil {
		return ResearchProgress{}, err
	}
	k, _ := LookupKind(t.Kind)
	spec, err := t.Spec()
	if err != nil {
		return ResearchProgress{}, err
	}
	p := ResearchProgress{Question: run.spec.Question, Depth: run.spec.Depth, Budget: run.spec.Budget, ReadCommands: append([]string{}, run.spec.ReadAccess.Names()...), Phase: w.Phase, Wave: run.wave(),
		Jobs: []ResearchJobView{}, Directions: []string{}, Agents: []ResearchAgent{}, Blocked: []ResearchStep{},
		Used:   ResearchUsed{Waves: run.wave(), Jobs: len(run.jobs), Steps: len(atts), Revisions: max(0, synthRounds(atts)-1)},
		Result: c.ResultPath(w), Evidence: c.LedgerPath(w), Data: c.researchResultJSON(w)}
	for _, s := range append([]Slot{k.Lead}, append(append([]Slot{}, k.Peers...), k.Analyst, k.Synthesizer, k.Auditor)...) {
		p.Agents = append(p.Agents, ResearchAgent{Label: s.Label, Role: s.Name, Tool: s.Assignment.Tool, Model: s.Assignment.Model,
			Effort: s.Assignment.Effort, Account: spec.Accounts[s.Label]})
	}
	for _, j := range run.jobs {
		v := jobView(c, w, j, atts)
		p.Jobs = append(p.Jobs, v)
		if v.State == "running" || v.State == "queued" || v.State == "waiting" {
			p.Directions = append(p.Directions, j.Request.Question)
		}
	}
	for _, a := range atts {
		if a.ExecState == ExecBlocked || a.ExecState == ExecWaitingInput {
			p.Blocked = append(p.Blocked, ResearchStep{Attempt: a.ID, Role: k.slotOf(a).Name, State: string(a.ExecState), Reason: a.Reason})
		}
	}
	l := c.researchLedger(w, run, atts)
	p.Availability = l.Availability
	answered := map[string]bool{}
	for _, cv := range l.Coverage {
		answered[cv.Subquestion] = cv.Status == "answered"
	}
	for _, q := range l.Question.Subquestions {
		if q.Mandatory {
			p.MandatoryTotal++
			if answered[q.ID] {
				p.MandatoryAnswered++
			}
		}
	}
	for _, x := range l.Contradictions {
		if x.Significant && x.Status == "unresolved" {
			p.Contradictions++
		}
	}
	if w.State == StateReady {
		var res ResearchResult
		if readJSONLoose(c.researchResultJSON(w), &res) == nil {
			p.Outcome, p.Stop = res.Outcome, res.Stop.Code
			p.Audit = res.Audit.Verdict
			switch {
			case res.Audit.Passed:
				p.Audit = "passed"
			case res.Audit.nothingVerified():
				p.Audit = auditNothingVerified
			default:
				p.Audit = "not passed"
			}
		}
	}
	return p, nil
}

// Summary is the progress in a few short lines, for the CLI's status.
func (p ResearchProgress) Summary() []string {
	remote := "none: researchers reach no tracker, CI server or machine ([workflow.research] read_commands was empty)"
	if len(p.ReadCommands) > 0 {
		remote = strings.Join(p.ReadCommands, "; ")
	}
	lines := []string{
		fmt.Sprintf("depth %s · phase %s · wave %d of %d · jobs %d of %d · steps %d of %d",
			p.Depth, p.Phase, p.Wave, p.Budget.MaxWaves, p.Used.Jobs, p.Budget.MaxJobs, p.Used.Steps, p.Budget.MaxSteps),
		fmt.Sprintf("mandatory subquestions answered %d of %d · unresolved significant contradictions %d",
			p.MandatoryAnswered, p.MandatoryTotal, p.Contradictions),
		"read commands: " + remote,
	}
	var avail []string
	for _, k := range []string{"read", "unavailable", "denied", "not_configured", "no_results"} {
		if n := p.Availability[k]; n > 0 {
			avail = append(avail, fmt.Sprintf("%s %d", strings.ReplaceAll(k, "_", " "), n))
		}
	}
	if len(avail) > 0 {
		lines = append(lines, "sources: "+strings.Join(avail, ", "))
	}
	if p.Outcome != "" {
		lines = append(lines, fmt.Sprintf("outcome %s · stopped: %s · audit %s", p.Outcome, p.Stop, p.Audit))
	}
	return lines
}
