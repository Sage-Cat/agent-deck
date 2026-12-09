package session

// DescendantsOf returns every session below rootID, following ParentSessionID
// links at any depth, children before their own parents (deepest first), so a
// caller that removes them in order never removes a parent before its
// children. rootID itself is not included. A cycle in the links is walked
// once.
func DescendantsOf(instances []*Instance, rootID string) []*Instance {
	if rootID == "" {
		return nil
	}
	byParent := make(map[string][]*Instance)
	for _, inst := range instances {
		if inst != nil && inst.ParentSessionID != "" {
			byParent[inst.ParentSessionID] = append(byParent[inst.ParentSessionID], inst)
		}
	}
	seen := map[string]bool{rootID: true}
	var out []*Instance
	var walk func(id string)
	walk = func(id string) {
		for _, child := range byParent[id] {
			if seen[child.ID] {
				continue
			}
			seen[child.ID] = true
			walk(child.ID)
			out = append(out, child)
		}
	}
	walk(rootID)
	return out
}
