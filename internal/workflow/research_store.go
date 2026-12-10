package workflow

import (
	"encoding/json"
	"fmt"
	"time"
)

// ResearchJob is one row of wf_research_jobs: what one research job
// investigates. It never changes once written; its state is that of its
// newest attempt.
type ResearchJob struct {
	ID         string
	WorkflowID string
	TaskID     string
	Seq        int
	Wave       int
	Role       string // web, internal, code or runtime
	// Origin is the step that asked for the job and its place in that
	// step's list: "<attempt id>#<n>".
	Origin string
	// DedupeKey is the job's content (role, question, sources, targets,
	// what changed): the same job is never run twice.
	DedupeKey string
	Request   JobRequest
	CreatedAt time.Time
}

const researchJobCols = `id, workflow_id, task_id, seq, wave, role, origin, dedupe_key, question, spec_json, created_at`

// InsertResearchJob adds a job row. A second job from the same origin, or
// with the same content, violates a unique index.
func (t *Tx) InsertResearchJob(j *ResearchJob) error {
	spec, err := json.Marshal(j.Request)
	if err != nil {
		return fmt.Errorf("encoding research job %s: %w", j.ID, err)
	}
	j.CreatedAt = t.now
	if _, err := t.q.Exec(`INSERT INTO wf_research_jobs (`+researchJobCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		j.ID, j.WorkflowID, j.TaskID, j.Seq, j.Wave, j.Role, j.Origin, j.DedupeKey, j.Request.Question, string(spec), ms(j.CreatedAt)); err != nil {
		return fmt.Errorf("inserting research job %s: %w", j.ID, err)
	}
	return nil
}

// ResearchJobs returns the jobs of a workflow in the order they were asked for.
func (t *Tx) ResearchJobs(workflowID string) ([]*ResearchJob, error) {
	rows, err := t.q.Query(`SELECT `+researchJobCols+` FROM wf_research_jobs WHERE workflow_id=? ORDER BY seq`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("listing research jobs of workflow %s: %w", workflowID, err)
	}
	defer rows.Close()
	var out []*ResearchJob
	for rows.Next() {
		var j ResearchJob
		var question, spec string
		var created int64
		if err := rows.Scan(&j.ID, &j.WorkflowID, &j.TaskID, &j.Seq, &j.Wave, &j.Role, &j.Origin, &j.DedupeKey, &question, &spec, &created); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(spec), &j.Request); err != nil {
			return nil, fmt.Errorf("decoding research job %s: %w", j.ID, err)
		}
		j.CreatedAt = fromMS(created)
		out = append(out, &j)
	}
	return out, rows.Err()
}
