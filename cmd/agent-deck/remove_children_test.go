package main

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// `remove` and `session remove` take a session's sub-sessions with it, and
// --keep-children keeps them as top-level sessions.

type removeChildrenResult struct {
	Success          bool     `json:"success"`
	ID               string   `json:"id"`
	RemovedChildren  []string `json:"removed_children"`
	PromotedChildren []string `json:"promoted_children"`
}

func setupFamily(t *testing.T, home string) (parent, kidA, kidB, other string) {
	t.Helper()
	parent = addOpenTestSession(t, home, "fam-parent")
	kidA = addOpenTestSession(t, home, "fam-kid-a")
	kidB = addOpenTestSession(t, home, "fam-kid-b")
	other = addOpenTestSession(t, home, "fam-other")
	for _, kid := range []string{kidA, kidB} {
		if stdout, stderr, code := runAgentDeck(t, home, "session", "set-parent", kid, parent); code != 0 {
			t.Fatalf("set-parent: exit %d\n%s\n%s", code, stdout, stderr)
		}
	}
	return parent, kidA, kidB, other
}

func TestRemove_RemovesSubSessionsWithParent(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	for _, rc := range removeCommands {
		t.Run(rc.name, func(t *testing.T) {
			home := t.TempDir()
			parent, kidA, kidB, other := setupFamily(t, home)

			stdout, stderr, code := runAgentDeck(t, home, rc.args(parent, "--json")...)
			if code != 0 {
				t.Fatalf("%s: exit %d\n%s\n%s", rc.name, code, stdout, stderr)
			}
			var res removeChildrenResult
			if err := json.Unmarshal([]byte(stdout), &res); err != nil {
				t.Fatalf("not JSON: %v\n%s", err, stdout)
			}
			got := append([]string(nil), res.RemovedChildren...)
			want := []string{kidA, kidB}
			sort.Strings(got)
			sort.Strings(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("removed_children = %v, want %v", got, want)
			}
			listed := readSessionsJSON(t, home)
			for _, gone := range []string{parent, kidA, kidB} {
				if strings.Contains(listed, gone) {
					t.Errorf("%s is still listed after removing its parent", gone)
				}
			}
			if !strings.Contains(listed, other) {
				t.Errorf("unrelated session %s was removed", other)
			}
		})
	}
}

func TestRemove_KeepChildrenPromotesThem(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	for _, rc := range removeCommands {
		t.Run(rc.name, func(t *testing.T) {
			home := t.TempDir()
			parent, kidA, kidB, _ := setupFamily(t, home)

			stdout, stderr, code := runAgentDeck(t, home, rc.args(parent, "--keep-children", "--json")...)
			if code != 0 {
				t.Fatalf("%s --keep-children: exit %d\n%s\n%s", rc.name, code, stdout, stderr)
			}
			var res removeChildrenResult
			if err := json.Unmarshal([]byte(stdout), &res); err != nil {
				t.Fatalf("not JSON: %v\n%s", err, stdout)
			}
			if len(res.RemovedChildren) != 0 || len(res.PromotedChildren) != 2 {
				t.Errorf("removed_children = %v, promoted_children = %v", res.RemovedChildren, res.PromotedChildren)
			}
			listed := readSessionsJSON(t, home)
			if strings.Contains(listed, parent) {
				t.Errorf("parent %s is still listed", parent)
			}
			for _, kid := range []string{kidA, kidB} {
				if !strings.Contains(listed, kid) {
					t.Errorf("sub-session %s was removed despite --keep-children", kid)
				}
				out, _, _ := runAgentDeck(t, home, "session", "show", kid, "--json")
				if strings.Contains(out, parent) {
					t.Errorf("sub-session %s still points at the removed parent:\n%s", kid, out)
				}
			}
		})
	}
}
