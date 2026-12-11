package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// The real binary creates a refactoring workflow from --goal-file and
// --done-when-file without --check, refuses one without its goal or its
// success criteria, and status shows the cycles against their minimum.
func TestWorkflowCreateRefactoringCLI(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	home := t.TempDir()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "base")
	dir := t.TempDir()
	goal, done := "Replace the store.\nKeep every caller working.\n", "All tests pass.\nThe store is gone.\n"
	gfile, dfile := filepath.Join(dir, "goal.md"), filepath.Join(dir, "criteria.md")
	if err := os.WriteFile(gfile, []byte(goal), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dfile, []byte(done), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := runAgentDeck(t, home, "workflow", "create", "--kind", "refactoring", "--goal-file", gfile,
		"--done-when-file", dfile, "--repo", repo, "--no-driver", "--json")
	if code != 0 {
		t.Fatalf("create: exit %d\n%s\n%s", code, out, errOut)
	}
	var created struct {
		ID         string `json:"id"`
		Kind       string `json:"kind"`
		Target     string `json:"target"`
		UserChecks int    `json:"user_checks"`
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.Kind != workflow.KindRefactoring ||
		created.Target != "main" || created.UserChecks != 0 {
		t.Fatalf("created %+v, %v\n%s", created, err, out)
	}
	out, errOut, code = runAgentDeck(t, home, "workflow", "status", created.ID, "--json")
	var status struct {
		Kind        string                     `json:"kind"`
		Refactoring *workflow.RefactorProgress `json:"refactoring"`
	}
	if err := json.Unmarshal([]byte(out), &status); code != 0 || err != nil || status.Refactoring == nil ||
		status.Refactoring.Phase != workflow.PhaseDiscover || status.Refactoring.MinCycles != 3 {
		t.Fatalf("status %+v, %v\n%s\n%s", status, err, out, errOut)
	}
	out, _, code = runAgentDeck(t, home, "workflow", "status", created.ID)
	for _, want := range []string{"passed 0 / minimum 3", "device", "agent    lead", "Opus 5.5 (xhigh, ", "agent    hardware"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("status text lacks %q:\n%s", want, out)
		}
	}
	if out, errOut, code := runAgentDeck(t, home, "workflow", "approve", created.ID, "--gate", "device"); code == 0 ||
		!strings.Contains(errOut+out, "does not wait for an approval") {
		t.Errorf("approve with nothing to approve: exit %d %s", code, errOut)
	}
	for name, args := range map[string][]string{
		"no goal":           {"--kind", "refactoring", "--done-when", "x", "--repo", repo},
		"no criteria":       {"--kind", "refactoring", "--goal", "x", "--repo", repo},
		"blank criteria":    {"--kind", "refactoring", "--goal", "x", "--done-when", "  \n", "--repo", repo},
		"both criteria":     {"--kind", "refactoring", "--goal", "x", "--done-when", "y", "--done-when-file", dfile, "--repo", repo},
		"roles":             {"--kind", "refactoring", "--goal", "x", "--done-when", "y", "--repo", repo, "--code", "claude"},
		"research flags":    {"--kind", "refactoring", "--goal", "x", "--done-when", "y", "--repo", repo, "--depth", "quick"},
		"outside a git dir": {"--kind", "refactoring", "--goal", "x", "--done-when", "y", "--repo", dir},
	} {
		out, errOut, code := runAgentDeck(t, home, append([]string{"workflow", "create", "--no-driver"}, args...)...)
		if code == 0 {
			t.Errorf("%s: created\n%s", name, out)
		} else if errOut == "" && out == "" {
			t.Errorf("%s: refused without saying why", name)
		}
	}
}
