package workflow

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// A check whose command reports that it was stopped by SIGTERM or SIGKILL
// (exit 143 or 137) did not judge the product: a closed session, a docker
// stop or an OOM kill ended it. Only fail_exit_codes can make such a code a
// product failure.
func TestRunChecks_StoppedCheckIsNoProductVerdict(t *testing.T) {
	cases := []struct {
		name    string
		exit    string
		codes   []int
		outcome string
		verdict string
	}{
		{"sigterm", "143", nil, OutcomeInfra, VerdictInconclusive},
		{"sigkill", "137", nil, OutcomeInfra, VerdictInconclusive},
		{"ordinary failure", "1", nil, OutcomeFail, VerdictFail},
		{"crash", "139", nil, OutcomeFail, VerdictFail},
		{"listed as a product failure", "143", []int{143}, OutcomeFail, VerdictFail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newRepo(t)
			head := gitT(t, repo, "rev-parse", "HEAD")
			spec := CheckRunSpec{WorkflowID: "wf", AttemptID: "wf-01", SnapshotID: "s", Phase: "verify", Worktree: repo, Candidate: head,
				Artifacts: filepath.Join(t.TempDir(), "art"), Profile: Profile{Checks: []Check{
					{Name: "suite", Argv: []string{"sh", "-c", "exit " + tc.exit}, FailExitCodes: tc.codes},
				}}}
			sum, err := RunChecks(context.Background(), spec)
			if err != nil {
				t.Fatal(err)
			}
			if got := sum.Checks[0].Runs[0].Outcome; got != tc.outcome {
				t.Fatalf("run outcome %s, want %s", got, tc.outcome)
			}
			if sum.Verdict != tc.verdict {
				t.Fatalf("verdict %s (%s), want %s", sum.Verdict, sum.Reason, tc.verdict)
			}
		})
	}
}

// A verification whose check was stopped from outside asks for no fix: the
// workflow waits for a retry, which checks the same candidate again.
func TestController_StoppedCheckIsRetriedOnTheSameCandidate(t *testing.T) {
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 0)
	marker := filepath.Join(t.TempDir(), "stopped-once")
	stopped := Check{Name: "content", Argv: []string{"sh", "-c",
		"if [ ! -e " + marker + " ]; then touch " + marker + "; exit 143; fi; grep -qx good feature.txt"}}
	w := h.create(stopped)
	if w = h.run(w.ID, 30); w.State != StateBlocked || !strings.Contains(w.Reason, "inconclusive") {
		t.Fatalf("state %s reason %q, want blocked as inconclusive", w.State, w.Reason)
	}
	events, err := h.c.Store.View().Events(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Kind == "fix_requested" {
			t.Fatalf("a stopped check requested a fix: %+v", e)
		}
	}
	_, task, atts, err := h.c.load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if task.FixIterations != 0 {
		t.Fatalf("fix iterations %d, want 0", task.FixIterations)
	}
	verified := atts[len(atts)-1]
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if next.Role != RoleVerify || next.CandidateCommit != verified.CandidateCommit {
		t.Fatalf("retry started %s on %s, want verify on %s", next.Role, next.CandidateCommit, verified.CandidateCommit)
	}
	if w = h.run(w.ID, 30); w.State != StateReady {
		t.Fatalf("state %s reason %q, want ready", w.State, w.Reason)
	}
}
