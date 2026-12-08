// Package workflow runs a local agent workflow: one task carried from
// implementation in its own git worktree, through a program-run verification
// and an independent review by a fresh session, to a local integration commit
// with evidence. The controller owns every state transition; agents only
// produce artifacts (commits, report files) that the controller checks.
//
// Authoritative state lives in the profile's statedb (wf_* tables). Files
// under the workflow's artifact directory are evidence and exports.
package workflow

import "time"

// ExecState is how far one task or attempt got technically. It says nothing
// about whether the result is good: that is Acceptance.
type ExecState string

const (
	ExecQueued       ExecState = "queued"
	ExecRunning      ExecState = "running"
	ExecWaitingInput ExecState = "waiting_input"
	ExecBlocked      ExecState = "blocked"
	ExecFinished     ExecState = "finished"
	ExecFailed       ExecState = "failed"
	ExecCancelled    ExecState = "cancelled"
)

// Phase is the step of the task's life an attempt belongs to.
type Phase string

const (
	PhasePlan        Phase = "plan"
	PhaseReproduce   Phase = "reproduce"
	PhaseImplement   Phase = "implement"
	PhaseVerify      Phase = "verify"
	PhaseReview      Phase = "review"
	PhaseIntegrate   Phase = "integrate"
	PhaseFinalVerify Phase = "final_verify"
	PhaseFinalReview Phase = "final_review"
	PhaseDone        Phase = "done"

	// Phases of a review workflow. The risk map and the independent
	// reviews run in parallel in PhaseReview.
	PhaseRiskmap   Phase = "riskmap"
	PhaseArbitrate Phase = "arbitrate"
	PhaseProbe     Phase = "probe"
	PhaseReport    Phase = "report"
)

// Acceptance is the verdict on a candidate, kept apart from ExecState: a
// review that ran fine and found defects is ExecFinished + NeedsChanges.
type Acceptance string

const (
	AccPending      Acceptance = "pending"
	AccAccepted     Acceptance = "accepted"
	AccNeedsChanges Acceptance = "needs_changes"
	AccInconclusive Acceptance = "inconclusive"
	AccStale        Acceptance = "stale"
)

// WorkflowState is the overall state shown to the user.
type WorkflowState string

const (
	StateActive       WorkflowState = "active"
	StateWaitingInput WorkflowState = "waiting_input"
	StateBlocked      WorkflowState = "blocked"
	StateReady        WorkflowState = "ready_for_user"
	StateCancelled    WorkflowState = "cancelled"
	StateFailed       WorkflowState = "failed"
)

// Verification summarises the final checks of a ready result.
type Verification string

const (
	VerifPassed              Verification = "passed"
	VerifPassedKnownBaseline Verification = "passed_with_known_baseline_failures"
	VerifIncomplete          Verification = "incomplete"
)

// Role is who produces an attempt.
type Role string

const (
	RoleThink     Role = "think"
	RoleCode      Role = "code"
	RoleReview    Role = "review"
	RoleVerify    Role = "verify"
	RoleIntegrate Role = "integrate"

	// Roles of a review workflow. The lead is the workflow's controller
	// agent: one session that every other agent session is a sub-session
	// of, which maps the risks, rules on the findings and writes the result.
	RoleLead  Role = "lead"
	RolePeer  Role = "peer"  // an independent reviewer
	RoleProbe Role = "probe" // targeted checks the lead asks for
)

// Assignment is the explicit choice for one agent role. Every field is
// recorded on each attempt it produces; nothing falls back silently.
type Assignment struct {
	Tool    string `json:"tool"`
	Account string `json:"account,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

// Roles holds the agent roles of a workflow. Think is optional: without it
// the user's goal goes to the implementer as written.
type Roles struct {
	Think  *Assignment `json:"think,omitempty"`
	Code   Assignment  `json:"code"`
	Review Assignment  `json:"review"`
}

// For returns the assignment of an agent role, or false for a role that is
// not an agent (verify, integrate) or is unassigned.
func (r Roles) For(role Role) (Assignment, bool) {
	switch role {
	case RoleThink:
		if r.Think == nil {
			return Assignment{}, false
		}
		return *r.Think, true
	case RoleCode:
		return r.Code, r.Code.Tool != ""
	case RoleReview:
		return r.Review, r.Review.Tool != ""
	}
	return Assignment{}, false
}

// Workflow is one row of wf_workflows.
type Workflow struct {
	ID            string
	Title         string
	RepoPath      string
	RepoIdentity  string
	TargetRef     string
	BaseCommit    string
	Goal          string
	DoneWhen      string
	ProfileName   string
	ProfileJSON   string
	ProfileDigest string
	Roles         Roles
	State         WorkflowState
	Phase         Phase
	Verification  Verification
	Reason        string
	FixLimit      int
	Paused        bool
	ResultCommit  string
	ResultBranch  string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	// Rev is the row revision: an update of a stale copy fails with
	// ErrConflict instead of overwriting another writer.
	Rev int
}

// Task is one row of wf_tasks. The first version runs one task per workflow;
// DependsOn is kept so a task graph needs no new table.
type Task struct {
	ID                 string
	WorkflowID         string
	Title              string
	Kind               string
	SpecJSON           string
	SpecDigest         string
	SpecVersion        int
	DependsOn          string
	ExecState          ExecState
	Phase              Phase
	Acceptance         Acceptance
	FixIterations      int
	CandidateAttemptID string
	Reason             string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	// Rev is the row revision: an update of a stale copy fails with
	// ErrConflict instead of overwriting another writer.
	Rev int
}

// Attempt is one row of wf_attempts: one try at one phase of a task by one
// producer (an agent session or the program verifier).
type Attempt struct {
	ID               string
	WorkflowID       string
	TaskID           string
	Seq              int
	Role             Role
	Phase            Phase
	PrevAttemptID    string // the attempt this one retries or fixes
	SubjectAttemptID string // the code attempt whose candidate this one checks
	Assignment       Assignment
	ExecState        ExecState
	Verdict          Acceptance
	Reason           string
	Workspace        string
	Branch           string
	BaseCommit       string
	CandidateCommit  string
	CandidateTree    string
	SnapshotID       string
	DispatchKey      string
	DispatchState    string
	DispatchAt       time.Time
	SessionID        string
	SessionTitle     string
	ArtifactsDir     string
	Independence     string
	StartedAt        time.Time
	FinishedAt       time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
	// Rev is the row revision: an update of a stale copy fails with
	// ErrConflict instead of overwriting another writer.
	Rev int
}

// Dispatch states. They follow the evidence vocabulary of internal/comms
// receipts: a state is never stronger than what was observed.
const (
	DispatchIntent   = "durable"            // intent committed, nothing launched yet
	DispatchLaunched = "transport_accepted" // launch returned a session id
	DispatchUnknown  = "unknown"            // launch outcome not observed
	DispatchFailed   = "failed"
)

// Terminal reports whether an attempt state never changes again.
func (s ExecState) Terminal() bool {
	switch s {
	case ExecFinished, ExecFailed, ExecCancelled:
		return true
	}
	return false
}
