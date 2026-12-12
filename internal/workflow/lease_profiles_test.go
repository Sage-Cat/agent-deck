package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// profileStore opens a migrated state database as the one of profile name
// under profiles.
func profileStore(t *testing.T, profiles, name string) *Store {
	t.Helper()
	dir := filepath.Join(profiles, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	return NewStore(db)
}

func profileController(t *testing.T, profiles, name string) *Controller {
	t.Helper()
	return &Controller{Store: profileStore(t, profiles, name), Root: filepath.Join(profiles, name, "workflows"), ProfilesDir: profiles, Profile: name}
}

// Two workflows in different profiles never hold one device at once: the
// second waits for the first, told which profile holds it.
func TestTakeLeases_ADeviceHeldInAnotherProfileIsWaitedFor(t *testing.T) {
	profiles := t.TempDir()
	lab, home := profileController(t, profiles, "lab"), profileController(t, profiles, "home")
	w1, a1 := &Workflow{ID: "wf1"}, &Attempt{ID: "wf1-02"}
	w2, a2 := &Workflow{ID: "wf2"}, &Attempt{ID: "wf2-05"}
	if wait, err := lab.takeLeases(w1, a1, "test", []string{"device:dut1"}); err != nil || wait != "" {
		t.Fatalf("the free device: wait %q, %v", wait, err)
	}
	if wait, err := lab.takeLeases(w1, a1, "test", []string{"device:dut1"}); err != nil || wait != "" {
		t.Fatalf("the step's own device again: wait %q, %v", wait, err)
	}
	wait, err := home.takeLeases(w2, a2, "test", []string{"device:dut0", "device:dut1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"device:dut1", "wf1-02", `profile "lab"`, "agent-deck -p lab workflow release-lease device:dut1"} {
		if !strings.Contains(wait, want) {
			t.Errorf("wait %q lacks %q", wait, want)
		}
	}
	if held, err := home.Store.View().Leases(); err != nil || len(held) != 0 {
		t.Fatalf("a step that waits holds %v, %v; want all leases or none", held, err)
	}
	if wait, err := home.takeLeases(w2, a2, "test", []string{"device:dut0"}); err != nil || wait != "" {
		t.Fatalf("another device: wait %q, %v", wait, err)
	}
	if err := lab.Store.Update(func(tx *Tx) error { return tx.ReleaseLease("device:dut1", a1.ID) }); err != nil {
		t.Fatal(err)
	}
	if wait, err := home.takeLeases(w2, a2, "test", []string{"device:dut0", "device:dut1"}); err != nil || wait != "" {
		t.Fatalf("after the release: wait %q, %v", wait, err)
	}
}

// Profiles without workflow tables or without a database hold nothing; one
// whose database cannot be read might hold the device, so the step waits.
func TestTakeLeases_OtherProfilesThatHoldNothingOrCannotBeRead(t *testing.T) {
	profiles := t.TempDir()
	c := profileController(t, profiles, "home")
	old, err := statedb.Open(filepath.Join(mkdir(t, profiles, "old"), stateFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.DB().Exec(`CREATE TABLE something (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	mkdir(t, profiles, "empty")
	w, a := &Workflow{ID: "wf1"}, &Attempt{ID: "wf1-02"}
	if wait, err := c.takeLeases(w, a, "test", []string{"device:dut1"}); err != nil || wait != "" {
		t.Fatalf("wait %q, %v; want the device", wait, err)
	}
	if err := os.WriteFile(filepath.Join(mkdir(t, profiles, "broken"), stateFile), []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	wait, err := c.takeLeases(w, a, "test", []string{"device:dut2"})
	if err != nil || !strings.Contains(wait, `profile "broken"`) {
		t.Fatalf("wait %q, %v; want the step to wait for the profile that cannot be read", wait, err)
	}
}

func mkdir(t *testing.T, parts ...string) string {
	t.Helper()
	dir := filepath.Join(parts...)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// An active experiment waits while a workflow of another profile holds its
// device, and runs once that one released it.
func TestResearch_AnActiveJobWaitsForADeviceOfAnotherProfile(t *testing.T) {
	h, crew := newResearchHarness(t)
	profiles := t.TempDir()
	h.c.ProfilesDir = profiles
	lab := profileStore(t, profiles, "lab")
	if err := lab.Update(func(tx *Tx) error { return tx.AcquireLease("device:dut1", "wfother", "wfother-04", "a lab session") }); err != nil {
		t.Fatal(err)
	}
	crew.jobs = []JobRequest{{Role: ResearchRuntime, Question: "Does the DUT drop the link when its channel is changed by hand?", Sources: []string{"dut1"},
		Subquestions: []string{"Q1"}, Targets: []string{"dut1"}, Active: true}}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Hosts: []string{"dut1"}, AllowChanges: "change the channel of dut1"})
	h.run(w.ID, 12)
	job := func() *Attempt {
		for _, a := range h.attempts(w.ID) {
			if a.Role == RoleResearcher {
				return a
			}
		}
		t.Fatal("no researcher was planned")
		return nil
	}
	if a := job(); a.SessionID != "" || !strings.Contains(a.Reason, `profile "lab"`) {
		t.Fatalf("researcher: session %q, reason %q; want it to wait for the device held in the other profile", a.SessionID, a.Reason)
	}
	if err := lab.Update(func(tx *Tx) error { return tx.ReleaseLease("device:dut1", "wfother-04") }); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6 && job().SessionID == ""; i++ {
		if err := h.c.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if job().SessionID == "" {
		t.Fatalf("researcher did not start after the release: %q", job().Reason)
	}
}
