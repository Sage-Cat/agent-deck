package main

import (
	"fmt"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// removeFamilyPlan is what `remove` and `session remove` do with the
// sub-sessions of the session being removed. By default they go with it;
// with --keep-children they stay and become top-level sessions.
type removeFamilyPlan struct {
	// doomed are the sub-sessions to remove at any depth, deepest first.
	doomed []*session.Instance
	// promoted are the direct sub-sessions made top-level (--keep-children).
	promoted []*session.Instance
}

// planFamilyRemoval picks the sub-sessions of root and applies the running
// guard to every one that will be removed, so a refusal happens before any
// session is touched. With keepChildren it detaches the direct sub-sessions
// and saves them, again before anything is removed: a failed save then leaves
// the registry as it was.
func planFamilyRemoval(out *CLIOutput, storage *session.Storage, root *session.Instance,
	instances []*session.Instance, groups []*session.GroupData, keepChildren, force bool) removeFamilyPlan {
	var plan removeFamilyPlan
	if keepChildren {
		tree := session.NewGroupTreeWithGroups(instances, groups)
		for _, inst := range instances {
			if inst.ParentSessionID == root.ID {
				tree.PromoteSession(inst)
				plan.promoted = append(plan.promoted, inst)
			}
		}
		if len(plan.promoted) > 0 {
			if err := storage.PersistRecoveredInstances(plan.promoted); err != nil {
				out.Error(fmt.Sprintf("failed to keep sub-sessions: %v", err), ErrCodeInvalidOperation)
				exitCLI(1)
			}
		}
		return plan
	}
	plan.doomed = session.DescendantsOf(instances, root.ID)
	// The guard reads the status list shows, not the stored one.
	refreshLiveStatus(plan.doomed)
	for _, kid := range plan.doomed {
		refuseRunningRemoval(out, kid, force)
	}
	return plan
}

// removeFamilySubSessions removes the planned sub-sessions through the bulk
// removal shared with `session remove --all-errored`, before the parent goes.
// It returns the instances still registered (the sub-sessions dropped) and
// the removed ids.
func removeFamilySubSessions(out *CLIOutput, storage *session.Storage, plan removeFamilyPlan,
	instances []*session.Instance, groups []*session.GroupData, pruneWorktree bool,
	guard *worktreeRemovalGuard, force bool) (remaining []*session.Instance, removedIDs []string) {
	removedIDs = []string{}
	if len(plan.doomed) == 0 {
		return instances, removedIDs
	}
	rows := bulkRemoveSessions(out, storage, instances, groups, plan.doomed, pruneWorktree, guard, force)
	gone := make(map[string]bool, len(rows))
	for _, row := range rows {
		if id, ok := row["id"].(string); ok {
			gone[id] = true
			removedIDs = append(removedIDs, id)
		}
	}
	remaining = make([]*session.Instance, 0, len(instances))
	for _, inst := range instances {
		if !gone[inst.ID] {
			remaining = append(remaining, inst)
		}
	}
	return remaining, removedIDs
}

// promotedIDs lists the ids of the sub-sessions kept as top-level sessions.
func (p removeFamilyPlan) promotedIDs() []string {
	ids := make([]string, 0, len(p.promoted))
	for _, inst := range p.promoted {
		ids = append(ids, inst.ID)
	}
	return ids
}
