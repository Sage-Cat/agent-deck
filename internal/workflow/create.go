package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mattn/go-runewidth"
)

// CreateOptions describe a new workflow.
type CreateOptions struct {
	Title       string
	Repo        string // any directory inside the repository
	TargetRef   string // branch the result is meant for; default: the checkout's current branch
	Goal        string
	DoneWhen    string
	Kind        string // feature, bugfix, refactor, docs
	Profile     Profile
	ProfileName string
	Roles       Roles
	FixLimit    int // default 2
}

// TaskSpec is the frozen requirement of a task; its digest is part of every
// snapshot, so changing it makes earlier evidence stale.
type TaskSpec struct {
	Goal     string `json:"goal"`
	DoneWhen string `json:"done_when"`
	Kind     string `json:"kind"`
}

func newID(prefix string) (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generating id: %w", err)
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

// AttemptID names attempt seq of a workflow.
func AttemptID(workflowID string, seq int) string { return fmt.Sprintf("%s-%02d", workflowID, seq) }

// SessionTitle is the deterministic title of an attempt's session. It is
// the dispatch's idempotency key on the agent-deck side: launch refuses a
// second session with the same explicit title.
func SessionTitle(a *Attempt) string { return fmt.Sprintf("%s-%s", a.ID, a.Role) }

// Create validates the options and stores a new workflow with its task and
// first attempt, queued. It touches nothing in the user's checkout.
func (c *Controller) Create(ctx context.Context, o CreateOptions) (*Workflow, error) {
	if strings.TrimSpace(o.Goal) == "" {
		return nil, fmt.Errorf("a workflow needs a goal")
	}
	if o.Roles.Code.Tool == "" || o.Roles.Review.Tool == "" {
		return nil, fmt.Errorf("a workflow needs a code and a review assignment")
	}
	if err := o.Profile.Validate(); err != nil {
		return nil, err
	}
	repo, err := TopLevel(ctx, o.Repo)
	if err != nil {
		return nil, fmt.Errorf("%s is not inside a git repository: %w", o.Repo, err)
	}
	if o.TargetRef == "" {
		o.TargetRef, err = gitCmd(ctx, repo, "symbolic-ref", "--short", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("no target branch given and the checkout is not on a branch: %w", err)
		}
	}
	base, err := RevParse(ctx, repo, o.TargetRef)
	if err != nil {
		return nil, fmt.Errorf("target %s does not resolve to a commit: %w", o.TargetRef, err)
	}
	identity, err := RepoIdentity(ctx, repo)
	if err != nil {
		return nil, err
	}
	profileJSON, profileDigest, err := o.Profile.JSON()
	if err != nil {
		return nil, err
	}
	if o.Kind == "" {
		o.Kind = "feature"
	}
	spec, err := json.Marshal(TaskSpec{Goal: o.Goal, DoneWhen: o.DoneWhen, Kind: o.Kind})
	if err != nil {
		return nil, fmt.Errorf("encoding task spec: %w", err)
	}
	if o.FixLimit <= 0 {
		o.FixLimit = 2
	}
	id, err := newID("wf")
	if err != nil {
		return nil, err
	}
	if o.Title == "" {
		o.Title = firstLine(o.Goal, 60)
	}
	w := &Workflow{
		ID: id, Title: o.Title, RepoPath: repo, RepoIdentity: identity, TargetRef: o.TargetRef, BaseCommit: base,
		Goal: o.Goal, DoneWhen: o.DoneWhen, ProfileName: o.ProfileName, ProfileJSON: profileJSON, ProfileDigest: profileDigest,
		Roles: o.Roles, State: StateActive, Phase: PhaseImplement, FixLimit: o.FixLimit,
	}
	task := &Task{
		ID: id + "-t1", WorkflowID: id, Title: o.Title, Kind: o.Kind, SpecJSON: string(spec), SpecDigest: BytesSHA256(spec),
		SpecVersion: 1, ExecState: ExecQueued, Phase: PhaseImplement, Acceptance: AccPending,
	}
	first := c.newAttempt(w, task, 1, RoleCode, PhaseImplement)
	first.Workspace = filepath.Join(c.Root, id, "ws", "code")
	first.Branch = "wf/" + id
	first.BaseCommit = base
	err = c.Store.Update(func(tx *Tx) error {
		if err := tx.InsertWorkflow(w); err != nil {
			return err
		}
		if err := tx.InsertTask(task); err != nil {
			return err
		}
		if err := tx.InsertAttempt(first); err != nil {
			return err
		}
		return tx.AddEvent(id, "", "created", map[string]string{"repo": repo, "target": o.TargetRef, "base": base})
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// newAttempt builds a queued attempt row with its deterministic ids.
func (c *Controller) newAttempt(w *Workflow, t *Task, seq int, role Role, phase Phase) *Attempt {
	a := &Attempt{
		ID: AttemptID(w.ID, seq), WorkflowID: w.ID, TaskID: t.ID, Seq: seq, Role: role, Phase: phase,
		ExecState: ExecQueued, Verdict: AccPending,
	}
	if as, ok := w.Roles.For(role); ok {
		a.Assignment = as
	}
	a.ArtifactsDir = filepath.Join(c.Root, w.ID, "attempts", fmt.Sprintf("%02d-%s", seq, role))
	a.DispatchKey = a.ID + "/" + string(role)
	a.SessionTitle = SessionTitle(a)
	return a
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return runewidth.Truncate(s, max, "…")
}

// attemptWorkspace is the private checkout of a verify or review attempt.
func (c *Controller) attemptWorkspace(w *Workflow, a *Attempt) string {
	return filepath.Join(c.Root, w.ID, "ws", fmt.Sprintf("%02d-%s", a.Seq, a.Role))
}
