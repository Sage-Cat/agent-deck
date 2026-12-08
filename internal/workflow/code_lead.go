package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A code workflow of kind "code" has a lead: the implementer's one session,
// top-level in the repository's group. The first implementer attempt
// launches it; every later one (a fix, a retry) is a new message to it. The
// verifier and the reviewers are its sub-sessions. Workflows of the older
// kinds (feature, bugfix, refactor, docs) keep a session per attempt in a
// workflow group.

// codeLeadMode reports whether a task runs with a lead.
func codeLeadMode(t *Task) bool { return t.Kind == KindCode }

func codeLeadTitle(w *Workflow) string {
	k, _ := LookupKind(KindCode)
	return leadTitle(w, k)
}

// codeLead is the id of the lead's session: the session of the newest
// implementer attempt that got one, "" before it is launched. A lead the
// user deleted is replaced when the next step is the implementer's; a
// check or a review under it blocks instead.
func codeLead(atts []*Attempt) string {
	for i := len(atts) - 1; i >= 0; i-- {
		if a := atts[i]; a.Role == RoleCode && a.SessionID != "" {
			return a.SessionID
		}
	}
	return ""
}

// findCodeLead is the lead an implementer step must use: the recorded one
// unless it was deleted, or a session under the lead's title that an
// earlier attempt launched without recording it. "" means this attempt
// launches the lead itself.
func (c *Controller) findCodeLead(ctx context.Context, atts []*Attempt, a *Attempt) (string, error) {
	if lead := codeLead(atts); lead != "" {
		info, err := c.Sessions.Info(ctx, lead)
		if err != nil {
			return "", err
		}
		if info.Exists {
			return lead, nil
		}
	}
	if a.DispatchState != "" {
		// This attempt marked its own launch: a session found under the
		// title is that launch, adopted by dispatch.
		return "", nil
	}
	id, found, err := c.Sessions.Find(ctx, a.SessionTitle)
	if err != nil {
		return "", fmt.Errorf("looking for session %s: %w", a.SessionTitle, err)
	}
	if found {
		return id, nil
	}
	return "", nil
}

// markLaunch records that the attempt is about to launch the lead, so that
// after a crash a session under the shared title is known to be its own.
func (c *Controller) markLaunch(a *Attempt) error {
	return c.Store.Update(func(tx *Tx) error {
		a.DispatchState = DispatchUnknown
		return tx.UpdateAttempt(a)
	})
}

// errCodeLeadDeleted: the checks and the reviewer run under the lead, and
// agent-deck refuses a sub-session of a deleted session.
var errCodeLeadDeleted = errors.New("the lead's session was deleted and this step runs under it: cancel the workflow and create it again")

// placement is where dispatch puts a session that does not say: in a lead
// workflow the lead is top-level in the repository's group and every other
// session is its sub-session; otherwise every session goes to the
// workflow's own group.
func (c *Controller) placement(ctx context.Context, w *Workflow, a *Attempt) (parent, group string, err error) {
	_, t, atts, err := c.load(w.ID)
	if err != nil {
		return "", "", err
	}
	if !codeLeadMode(t) {
		return "", c.group(w), nil
	}
	if a.Role == RoleCode {
		return "", session.GroupPathForProject(w.RepoPath), nil
	}
	lead := codeLead(atts)
	if lead == "" {
		return "", "", fmt.Errorf("the lead of workflow %s has no session yet", w.ID)
	}
	info, err := c.Sessions.Info(ctx, lead)
	if err != nil {
		return "", "", err
	}
	if !info.Exists {
		return "", "", errCodeLeadDeleted
	}
	return lead, "", nil
}

// reviewFocus is what a code kind's reviewer looks at first, "" for the
// older kinds.
func reviewFocus(t *Task) string {
	if k, ok := LookupKind(t.Kind); ok && k.Code {
		return k.Peers[0].Focus
	}
	return ""
}
