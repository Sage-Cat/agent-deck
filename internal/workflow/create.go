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

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// CreateOptions describe a new workflow.
type CreateOptions struct {
	Title string
	Repo  string // any directory inside the repository
	// TargetRef is, for a code workflow, the branch the result is meant
	// for (default: the checkout's current branch). For a review it is what
	// to review: a branch or commit, or any text naming files, logs,
	// artifacts, a pipeline or a hypothesis; empty is the whole project.
	TargetRef string
	Goal      string
	DoneWhen  string
	// Kind is a built-in catalog kind (code, review, review-deep), or
	// feature, bugfix, refactor or docs for an implementation workflow of
	// the older form: a session per step in a workflow group, no lead.
	// Kind code takes its roles from the catalog and refuses others.
	Kind        string
	Profile     Profile
	ProfileName string
	Roles       Roles
	Preset      string // preset the roles came from, for the record
	// FixLimit is the number of fix iterations allowed; nil means 2.
	FixLimit *int
	// Group is the agent-deck group the lead's session goes to: the one
	// the workflow was created from. "" is the repository's group.
	Group string
	// Rules and Materials are inputs of a writing workflow, as paths in
	// the repository: the file with the writing rules ("" when the goal
	// states them) and the research materials (empty: the whole
	// repository). Its TargetRef is the manuscript: the file to edit, or
	// to create when it does not exist.
	Rules     string
	Materials []string
	// Accounts names the account slot of each agent of a built-in kind
	// that runs on its own account, by the agent's label
	// ([workflow.accounts.<kind>] in config.toml).
	Accounts map[string]string
	// Research is the optional input of a research workflow; its Goal is
	// the question. Nil is every default.
	Research *ResearchOptions
}

// TaskSpec is the frozen requirement of a task; its digest is part of every
// snapshot, so changing it makes earlier evidence stale.
type TaskSpec struct {
	Goal      string `json:"goal"`
	DoneWhen  string `json:"done_when"`
	Kind      string `json:"kind"`
	Head      string `json:"head,omitempty"`       // a review: the commit the agents check out
	Against   string `json:"against,omitempty"`    // a review of a change: the base it is compared with
	Group     string `json:"group,omitempty"`      // where the lead goes; "" is the repository's group
	SourceDir string `json:"source_dir,omitempty"` // original --repo directory when narrower than the Git root
	// A writing workflow: the manuscript, rules and materials as paths in
	// the repository at the base commit.
	Manuscript string   `json:"manuscript,omitempty"`
	Rules      string   `json:"rules,omitempty"`
	Materials  []string `json:"materials,omitempty"`
	// Accounts is the account slot of each agent that runs on its own
	// account, by label, frozen at creation so reruns use the same one.
	Accounts map[string]string `json:"accounts,omitempty"`
	// Launch is what decided each agent's account, config dir, provider
	// and billing at creation (session.NewSessionLaunchIdentity), by
	// accountKey(tool, account), the account "" for an agent without one:
	// the agent runs only while a launch still resolves the same.
	Launch map[string]map[string]string `json:"launch,omitempty"`
	// ClaudeConfigDir, AccountDirs and ClaudeCommand are what a workflow
	// created before Launch recorded; they are checked only for one
	// without Launch. ClaudeConfigDir is the Claude config dir a new
	// session of the group got without an account, AccountDirs the config
	// dir of each account by accountKey, ClaudeCommand the Claude command.
	ClaudeConfigDir string            `json:"claude_config_dir,omitempty"`
	AccountDirs     map[string]string `json:"account_dirs,omitempty"`
	ClaudeCommand   string            `json:"claude_command,omitempty"`
	// Research is a research workflow's frozen input: the question
	// verbatim, the depth and budget, and the sources it may use.
	Research *ResearchSpec `json:"research,omitempty"`
}

// sourceDirectory preserves a project subdirectory for report routing.
func sourceDirectory(dir, repo string) string {
	absolute, err := filepath.Abs(dir)
	if err != nil || absolute == repo {
		return ""
	}
	return absolute
}

// leadGroup is the agent-deck group of the workflow's lead: the group it
// was created from, else the repository's group.
func leadGroup(w *Workflow, t *Task) string {
	if s, err := t.Spec(); err == nil && s.Group != "" {
		return s.Group
	}
	return session.GroupPathForProject(w.RepoPath)
}

// Spec decodes the task's frozen requirement.
func (t *Task) Spec() (TaskSpec, error) {
	var s TaskSpec
	if err := json.Unmarshal([]byte(t.SpecJSON), &s); err != nil {
		return TaskSpec{}, fmt.Errorf("reading the spec of task %s: %w", t.ID, err)
	}
	return s, nil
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
	if k, ok := LookupKind(o.Kind); ok {
		if o.Research != nil && k.Family != FamilyResearch {
			return nil, fmt.Errorf("research options are for kind %s, not %s", KindResearch, k.ID)
		}
		switch k.Family {
		case FamilyWriting:
			return c.createWriting(ctx, o, k)
		case FamilyReview:
			return c.createReview(ctx, o, k)
		case FamilyResearch:
			return c.createResearch(ctx, o, k)
		case FamilyRefactoring:
			return c.createRefactoring(ctx, o, k)
		case FamilyCode:
			if o.Roles.Code.Tool != "" || o.Roles.Review.Tool != "" || o.Roles.Think != nil || o.Preset != "" {
				return nil, fmt.Errorf("workflow %s has fixed agents; for chosen roles use kind feature, bugfix, refactor or docs", k.ID)
			}
			o.Roles = k.roles()
		default:
			return nil, fmt.Errorf("workflow kind %s has no family this build can run", k.ID)
		}
	} else if o.Research != nil {
		return nil, fmt.Errorf("research options are for kind %s", KindResearch)
	}
	switch o.Kind {
	case "", KindCode, "feature", "bugfix", "refactor", "docs":
	default:
		return nil, fmt.Errorf("unknown workflow kind %q: want code, review, review-deep, scientific-writing, research, refactoring, feature, bugfix, refactor or docs", o.Kind)
	}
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
	for _, phase := range []string{"verify", "final_verify"} {
		n := 0
		for _, ch := range o.Profile.Checks {
			if ch.RunsIn(phase) {
				n++
			}
		}
		if n == 0 {
			return nil, fmt.Errorf("the workflow profile has no check for %s: give --check or a --profile with checks", phase)
		}
	}
	profileJSON, profileDigest, err := o.Profile.JSON()
	if err != nil {
		return nil, err
	}
	if o.Kind == "" {
		o.Kind = "feature"
	}
	spec, err := json.Marshal(TaskSpec{Goal: o.Goal, DoneWhen: o.DoneWhen, Kind: o.Kind, Group: strings.TrimSpace(o.Group), SourceDir: sourceDirectory(o.Repo, repo)})
	if err != nil {
		return nil, fmt.Errorf("encoding task spec: %w", err)
	}
	fixLimit := 2
	if o.FixLimit != nil {
		if *o.FixLimit < 0 || *o.FixLimit > 10 {
			return nil, fmt.Errorf("fix limit %d is outside 0..10", *o.FixLimit)
		}
		fixLimit = *o.FixLimit
	}
	id, err := newID("wf")
	if err != nil {
		return nil, err
	}
	if o.Title == "" {
		o.Title = firstLine(o.Goal, 60)
	}
	if k, ok := LookupKind(o.Kind); ok {
		// The lead's session is named after the title.
		if o.Title, err = c.uniqueTitle(ctx, o.Title, k); err != nil {
			return nil, err
		}
	}
	w := &Workflow{
		ID: id, Title: o.Title, RepoPath: repo, RepoIdentity: identity, TargetRef: o.TargetRef, BaseCommit: base,
		Goal: o.Goal, DoneWhen: o.DoneWhen, ProfileName: o.ProfileName, ProfileJSON: profileJSON, ProfileDigest: profileDigest,
		Roles: o.Roles, State: StateActive, Phase: PhaseImplement, FixLimit: fixLimit,
	}
	task := &Task{
		ID: id + "-t1", WorkflowID: id, Title: o.Title, Kind: o.Kind, SpecJSON: string(spec), SpecDigest: BytesSHA256(spec),
		SpecVersion: 1, ExecState: ExecQueued, Phase: PhaseImplement, Acceptance: AccPending,
	}
	var first *Attempt
	if o.Roles.Think != nil {
		w.Phase, task.Phase = PhasePlan, PhasePlan
		first = c.newAttempt(w, task, 1, RoleThink, PhasePlan)
		first.Workspace = c.attemptWorkspace(w, first)
		first.BaseCommit = base
	} else {
		first = c.newCodeAttempt(w, task, 1)
	}
	err = c.Store.Update(func(tx *Tx) error {
		if _, ok := LookupKind(o.Kind); ok {
			if err := titleStillUnique(tx, w); err != nil {
				return err
			}
		}
		if err := tx.InsertWorkflow(w); err != nil {
			return err
		}
		if err := tx.InsertTask(task); err != nil {
			return err
		}
		if err := tx.InsertAttempt(first); err != nil {
			return err
		}
		return tx.AddEvent(id, "", "created", map[string]any{"repo": repo, "target": o.TargetRef, "base": base, "preset": o.Preset,
			"roles": o.Roles, "fix_limit": fixLimit})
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
	if role == RoleCode && codeLeadMode(t) {
		// Every implementer attempt runs in the lead's one session.
		a.SessionTitle = codeLeadTitle(w)
	}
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

// newCodeAttempt is the first implementer attempt: the workflow's own
// branch and worktree, from the base commit.
func (c *Controller) newCodeAttempt(w *Workflow, t *Task, seq int) *Attempt {
	a := c.newAttempt(w, t, seq, RoleCode, PhaseImplement)
	a.Workspace = filepath.Join(c.Root, w.ID, "ws", "code")
	a.Branch = "wf/" + w.ID
	a.BaseCommit = w.BaseCommit
	return a
}
