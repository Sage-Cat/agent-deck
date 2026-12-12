package workflow

import (
	"context"
	"errors"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// LaunchSpec is one session the controller asks for. Every agent field is
// explicit: an empty Account means the tool's default slot, recorded as
// such, never whatever the controller's own environment carries.
type LaunchSpec struct {
	Title       string
	Path        string
	Group       string
	Tool        string // claude, codex, ...; ignored when Command is set
	Account     string
	Model       string
	Effort      string
	Command     string // a program session (the verifier): full command line
	MessageFile string // the initial prompt of an agent session
	// Parent makes the session a sub-session of this session id, in the
	// parent's group, whose turns are not reported to the parent: the
	// parent is a workflow's lead and must not see a reviewer's work
	// before the workflow hands it over.
	Parent string
	// ReadOnly starts an agent session without any permission bypass, in
	// its tool's restricted mode: it may write only in Path (launch
	// --read-only).
	ReadOnly bool
	// ReadDirs are the directories a read-only Claude session may read
	// besides Path (launch --read-dir); Codex reads everywhere but what its
	// Profile hides.
	ReadDirs []string
	// Profile is the permission profile of a read-only Codex session, and
	// ProfileFile the file that holds it (launch --sandbox-spec).
	Profile     *session.CodexProfile
	ProfileFile string
}

// LaunchResult is what a launch observed.
type LaunchResult struct {
	SessionID      string
	MessagePending bool // the prompt was not confirmed as delivered
}

// SessionInfo is the observed state of one session.
type SessionInfo struct {
	ID       string
	Exists   bool
	Status   string // running, waiting, idle, error, stopped, starting, queued
	Substate string // interactive-menu, usage-limit, auth-401, ...
	Group    string // the agent-deck group it is in now; "" when unknown
	// What its next start runs, as agent-deck records it: the tool ("" when
	// agent-deck did not say), the account, the command, the wrapper and
	// the extra arguments.
	Tool      string
	Account   string
	Command   string
	Wrapper   string
	ExtraArgs []string
}

// ErrSessionExists is returned by Launch when a session with the title
// already exists; the controller then adopts it instead of launching twice.
var ErrSessionExists = errors.New("session title already exists")

// Sessions is the controller's only way to start, watch and stop agent and
// verifier sessions. The real implementation drives agent-deck itself; tests
// use a fake.
type Sessions interface {
	Launch(ctx context.Context, spec LaunchSpec) (LaunchResult, error)
	// Find returns the id of the session with exactly this title.
	Find(ctx context.Context, title string) (id string, ok bool, err error)
	Info(ctx context.Context, id string) (SessionInfo, error)
	// Stop stops one session by id. Stopping a stopped or missing session
	// is not an error.
	Stop(ctx context.Context, id string) error
	// Send delivers the message in a file to a running session as its next
	// prompt. An error leaves it unknown whether the message arrived.
	Send(ctx context.Context, id, messageFile string) error
}

// Session states the controller reacts to.
//
// A session has ended when it is gone, stopped, or its process exited. A
// session in "error" with a live pane has not: the agent may show an error
// and still be there, so it is a reason to look, not to move on.
func sessionEnded(i SessionInfo) bool {
	return !i.Exists || i.Status == "stopped" || i.Substate == "process-exited"
}

func sessionErrored(i SessionInfo) bool {
	return i.Exists && i.Status == "error" && !sessionEnded(i)
}

func sessionTurnOver(i SessionInfo) bool {
	return i.Exists && (i.Status == "waiting" || i.Status == "idle")
}

// blockingSubstate names a substate that blocks a step until the user acts
// on the account or model: quota, auth or model availability. It never
// triggers a change of account, model or billing route.
func blockingSubstate(sub string) bool {
	switch sub {
	case "usage-limit", "model-limit", "account-blocked", "auth-401", "model-unavailable":
		return true
	}
	return false
}
