package ui

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// workflowSource is what the workflow panel and dialog need of the workflow
// package. The real one wraps the controller; tests use a fake, so the panel
// renders and acts without a database or git.
//
// Every method may touch the database, git or sessions, so callers run them
// in tea.Cmds, never in Update or View.
type workflowSource interface {
	// List reads every workflow, newest first.
	List() ([]workflow.View, error)
	// Detail reads the evidence of one workflow: check outcomes of its
	// newest verification and the findings of its reviews.
	Detail(v workflow.View) workflowDetail
	Pause(id string) error
	Resume(id string) error
	Cancel(ctx context.Context, id string) (workflow.CancelResult, error)
	// Retry reruns the step attempt of a built-in workflow; "" takes the
	// default step.
	Retry(ctx context.Context, id, attempt string) (*workflow.Attempt, error)
	// Export writes report.json and report.md into the workflow's directory.
	Export(id string) (jsonPath, mdPath string, err error)
	// Diff is the patch from the workflow's base to its candidate commit.
	Diff(ctx context.Context, v workflow.View) (string, error)
	Create(ctx context.Context, o workflow.CreateOptions) (*workflow.Workflow, error)
}

// workflowCheckLine is the outcome of one check of a verification.
type workflowCheckLine struct {
	Name     string
	Outcome  string // workflow.Outcome*
	Passed   int
	Required int
	ExitCode int
	Reason   string
}

// workflowReviewLine is one review attempt's result.
type workflowReviewLine struct {
	AttemptID string
	Seq       int // 1-based position among the workflow's reviews
	State     workflow.ExecState
	Verdict   workflow.Acceptance
	Findings  int
	Blocking  int
}

// workflowDetail is the evidence a workflow's block shows besides its rows.
type workflowDetail struct {
	ID string
	// VerifyAttempt is the verification the checks come from.
	VerifyAttempt string
	Checks        []workflowCheckLine
	Reviews       []workflowReviewLine
	// Research is a research workflow's progress.
	Research *workflow.ResearchProgress
	// Err is why the evidence could not be read; the block still renders.
	Err string
}

// controllerSource is the real workflowSource.
type controllerSource struct {
	c *workflow.Controller
}

func (s controllerSource) List() ([]workflow.View, error) { return s.c.List() }
func (s controllerSource) Pause(id string) error          { return s.c.Pause(id) }
func (s controllerSource) Resume(id string) error         { return s.c.Resume(id) }

func (s controllerSource) Cancel(ctx context.Context, id string) (workflow.CancelResult, error) {
	return s.c.Cancel(ctx, id)
}

func (s controllerSource) Retry(ctx context.Context, id, attempt string) (*workflow.Attempt, error) {
	return s.c.Retry(ctx, id, workflow.RetryOptions{Attempt: attempt})
}

func (s controllerSource) Export(id string) (string, string, error) {
	return s.c.ExportReport(id, "")
}

func (s controllerSource) Create(ctx context.Context, o workflow.CreateOptions) (*workflow.Workflow, error) {
	return s.c.Create(ctx, o)
}

func (s controllerSource) Diff(ctx context.Context, v workflow.View) (string, error) {
	if !workflow.KindNeeds(v.Kind).Git {
		return "", errors.New("a research workflow works outside git and has no diff; its answer is " + v.ResultPath)
	}
	cand := workflowCandidate(v)
	if cand == "" {
		return "", errors.New("no candidate commit yet")
	}
	return workflow.DiffPatch(ctx, v.Workflow.RepoPath, v.Workflow.BaseCommit, cand)
}

// Detail reads the receipts of the newest verification and the findings of
// each review. A verification that has written its summary is read from it
// (series counts, reasons); one still running is read from the receipts
// indexed so far.
func (s controllerSource) Detail(v workflow.View) workflowDetail {
	d := workflowDetail{ID: v.Workflow.ID}
	if workflow.IsResearchKind(v.Kind) {
		p, err := s.c.ResearchProgress(v.Workflow.ID)
		if err != nil {
			d.Err = err.Error()
			return d
		}
		d.Research = &p
		return d
	}
	if workflowBuiltIn(v.Kind) { // built-in workflows have no checks to show
		return d
	}
	tx := s.c.Store.View()
	if a := newestAttempt(v.Attempts, workflow.RoleVerify); a != nil {
		d.VerifyAttempt = a.ID
		sum, err := workflow.ReadVerificationSummary(filepath.Join(a.ArtifactsDir, workflow.SummaryFile), a)
		switch {
		case err == nil:
			for _, c := range sum.Checks {
				line := workflowCheckLine{Name: c.Name, Outcome: c.Outcome, Passed: c.Passed, Required: c.Required, Reason: c.Reason}
				if n := len(c.Runs); n > 0 {
					line.ExitCode = c.Runs[n-1].ExitCode
				}
				d.Checks = append(d.Checks, line)
			}
		case errors.Is(err, workflow.ErrNoReport):
			rows, rerr := tx.Receipts(a.ID)
			if rerr != nil {
				d.Err = rerr.Error()
				break
			}
			d.Checks = checksFromReceipts(rows)
		default:
			d.Err = err.Error()
		}
	}
	n := 0
	for _, a := range v.Attempts {
		if a.Role != workflow.RoleReview {
			continue
		}
		n++
		line := workflowReviewLine{AttemptID: a.ID, Seq: n, State: a.ExecState, Verdict: a.Verdict}
		rows, err := tx.Findings(a.ID)
		if err != nil {
			d.Err = err.Error()
		}
		for _, f := range rows {
			line.Findings++
			if f.Severity == "blocking" {
				line.Blocking++
			}
		}
		d.Reviews = append(d.Reviews, line)
	}
	return d
}

// checksFromReceipts folds receipt rows into one line per check, in the
// order the checks first ran; the latest run of a check decides its outcome.
func checksFromReceipts(rows []workflow.ReceiptRow) []workflowCheckLine {
	var out []workflowCheckLine
	idx := map[string]int{}
	for _, r := range rows {
		i, ok := idx[r.CheckName]
		if !ok {
			i = len(out)
			idx[r.CheckName] = i
			out = append(out, workflowCheckLine{Name: r.CheckName})
		}
		out[i].Outcome = r.Outcome
		out[i].ExitCode = r.ExitCode
		out[i].Required++
		if r.Outcome == workflow.OutcomePass {
			out[i].Passed++
		}
	}
	return out
}

// newestAttempt is the attempt of role with the highest sequence number.
func newestAttempt(atts []*workflow.Attempt, role workflow.Role) *workflow.Attempt {
	var best *workflow.Attempt
	for _, a := range atts {
		if a.Role == role && (best == nil || a.Seq > best.Seq) {
			best = a
		}
	}
	return best
}

// workflowCandidate is the commit under test or delivered: the result commit
// of a ready workflow, else the newest attempt's candidate commit.
func workflowCandidate(v workflow.View) string {
	if v.Workflow.ResultCommit != "" {
		return v.Workflow.ResultCommit
	}
	var best *workflow.Attempt
	for _, a := range v.Attempts {
		if a.CandidateCommit != "" && (best == nil || a.Seq > best.Seq) {
			best = a
		}
	}
	if best == nil {
		return ""
	}
	return best.CandidateCommit
}

var _ workflowSource = controllerSource{}
