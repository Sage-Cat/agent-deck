package ui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func openTempWorkflowDB(t *testing.T, dir string) *statedb.StateDB {
	t.Helper()
	db, err := statedb.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.BindProfile(statedb.ProfileNameForDir(dir)); err != nil {
		t.Fatal(err)
	}
	return db
}

// The controller lock lives under Root. If the TUI built a different Root
// than `agent-deck workflow` does for the same profile, the lock would not
// exclude a second driver and two controllers would run the same workflows.
func TestNewWorkflowController_SharesTheCLIsRoot(t *testing.T) {
	prev := statedb.GetGlobal()
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	statedb.SetGlobal(nil)
	if _, err := newWorkflowController(""); err == nil {
		t.Fatal("a controller was built without a state database")
	}

	statedb.SetGlobal(openTempWorkflowDB(t, t.TempDir()))
	got, err := newWorkflowController("")
	if err != nil {
		t.Fatal(err)
	}
	cli, closeCLI, err := workflow.OpenController("", workflow.SelfExe())
	if err != nil {
		t.Fatal(err)
	}
	defer closeCLI()
	if got.Root != cli.Root {
		t.Errorf("TUI controller root %q differs from the CLI's %q", got.Root, cli.Root)
	}
}

type idleSessions struct{}

func (idleSessions) Launch(context.Context, workflow.LaunchSpec) (workflow.LaunchResult, error) {
	return workflow.LaunchResult{}, nil
}

func (idleSessions) Find(context.Context, string) (string, bool, error) { return "", false, nil }

func (idleSessions) Info(context.Context, string) (workflow.SessionInfo, error) {
	return workflow.SessionInfo{}, nil
}
func (idleSessions) Stop(context.Context, string) error         { return nil }
func (idleSessions) Send(context.Context, string, string) error { return nil }

func wfGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// The real source on a real store: what the panel and the form call, end to
// end, with only the agent sessions faked.
func TestControllerSource_CreateListDetailExportCancel(t *testing.T) {
	dir := t.TempDir()
	c := workflow.NewController(openTempWorkflowDB(t, dir), dir, "p", "agent-deck")
	c.Sessions = idleSessions{}
	src := controllerSource{c: c}
	ctx := context.Background()

	repo := t.TempDir()
	wfGit(t, repo, "init", "-q", "-b", "master")
	wfGit(t, repo, "commit", "-q", "--allow-empty", "-m", "init")

	// An implementation workflow, which only the CLI creates now, still
	// lists, pauses, exports and cancels through the panel's source.
	fix := 1
	w, err := src.Create(ctx, workflow.CreateOptions{
		Repo: repo, Goal: "Fix band steering after agent reconnect\nand keep the rest", Kind: "feature", FixLimit: &fix,
		Profile: workflow.Profile{Checks: []workflow.Check{{Name: "unit", Argv: []string{"sh", "-c", "true"}}}},
		Roles: workflow.Roles{
			Code:   workflow.Assignment{Tool: "codex"},
			Review: workflow.Assignment{Tool: "claude", Account: "personal"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The form leaves the title empty and the target to Create.
	if w.Title != "Fix band steering after agent reconnect" || w.TargetRef != "master" {
		t.Errorf("created title %q target %q", w.Title, w.TargetRef)
	}

	views, err := src.List()
	if err != nil || len(views) != 1 || views[0].Workflow.ID != w.ID {
		t.Fatalf("List = %d views, err %v", len(views), err)
	}
	v := views[0]
	if v.Task == nil || len(v.Attempts) != 1 || v.Workflow.FixLimit != 1 {
		t.Fatalf("view = task %v attempts %d fix limit %d", v.Task, len(v.Attempts), v.Workflow.FixLimit)
	}
	if got := workflowHeaderLine(v, true, 80); got == "" {
		t.Error("a real view did not render")
	}

	d := src.Detail(v)
	if d.ID != w.ID || d.Err != "" || len(d.Checks) != 0 || len(d.Reviews) != 0 {
		t.Errorf("detail of a new workflow = %+v", d)
	}
	if _, err := src.Diff(ctx, v); err == nil {
		t.Error("a workflow with no candidate has no diff")
	}

	if err := src.Pause(w.ID); err != nil {
		t.Fatal(err)
	}
	if views, _ = src.List(); !views[0].Workflow.Paused {
		t.Error("Pause did not stick")
	}
	if err := src.Resume(w.ID); err != nil {
		t.Fatal(err)
	}

	jsonPath, mdPath, err := src.Export(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{jsonPath, mdPath} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("export wrote no %s: %v", p, err)
		}
	}

	if _, err := src.Cancel(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	views, _ = src.List()
	if views[0].Workflow.State != workflow.StateCancelled {
		t.Errorf("state after cancel = %s", views[0].Workflow.State)
	}
}

func TestChecksFromReceipts(t *testing.T) {
	rows := []workflow.ReceiptRow{
		{CheckName: "build", Outcome: workflow.OutcomePass, ExitCode: 0},
		{CheckName: "DEMO", Outcome: workflow.OutcomePass},
		{CheckName: "unit", Outcome: workflow.OutcomeFail, ExitCode: 2},
		{CheckName: "DEMO", Outcome: workflow.OutcomeFail, ExitCode: 1},
		{CheckName: "DEMO", Outcome: workflow.OutcomePass},
	}
	got := checksFromReceipts(rows)
	want := []workflowCheckLine{
		{Name: "build", Outcome: workflow.OutcomePass, Passed: 1, Required: 1},
		{Name: "DEMO", Outcome: workflow.OutcomePass, Passed: 2, Required: 3},
		{Name: "unit", Outcome: workflow.OutcomeFail, Passed: 0, Required: 1, ExitCode: 2},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if checksFromReceipts(nil) != nil {
		t.Error("no receipts must give no lines")
	}
}
