package session

import "testing"

func TestDescendantsOf(t *testing.T) {
	mk := func(id, parent string) *Instance { return &Instance{ID: id, ParentSessionID: parent} }
	all := []*Instance{mk("root", ""), mk("a", "root"), mk("b", "root"), mk("a1", "a"), mk("a1x", "a1"), mk("other", ""), mk("o1", "other")}
	var ids []string
	for _, inst := range DescendantsOf(all, "root") {
		ids = append(ids, inst.ID)
	}
	want := []string{"a1x", "a1", "a", "b"}
	if len(ids) != len(want) {
		t.Fatalf("got %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("got %v, want %v (children before their parents)", ids, want)
		}
	}
	if got := DescendantsOf(all, ""); got != nil {
		t.Errorf("empty id: got %v", got)
	}
	if got := DescendantsOf(all, "o1"); len(got) != 0 {
		t.Errorf("leaf: got %v", got)
	}
	// A cycle is walked once and never includes the root.
	cyc := []*Instance{mk("x", "y"), mk("y", "x")}
	if got := DescendantsOf(cyc, "x"); len(got) != 1 || got[0].ID != "y" {
		t.Errorf("cycle: got %v", got)
	}
}
