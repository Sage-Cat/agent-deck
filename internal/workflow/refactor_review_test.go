package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Regression tests of the defects an independent review found in the
// refactoring workflow: evidence that is not what it claims to be must
// never make a workflow ready.

// A docker check runs in its pinned image through the container runtime,
// with no network unless the plan asks for one, never as a plain command
// on the verifier's machine.
func TestRefactoring_DockerChecksRunInThePinnedImage(t *testing.T) {
	h, crew := newRefactorHarness(t)
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	in := h.refactorState(w.ID).integration()
	if g := in.DockerChecks[0]; g.Environment != "docker "+testImage {
		t.Fatalf("the full suite ran in %q", g.Environment)
	}
	a := byID(h.attempts(w.ID), in.DockerAttempt)
	var rc Receipt
	if err := readJSON(filepath.Join(a.ArtifactsDir, "checks", "unit", "check-1", "receipt.json"), &rc); err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(rc.Argv, " ")
	for _, want := range []string{h.c.ContainerRuntime + " run ", "--network=none", "--workdir=" + a.Workspace, " " + testImage + " sh tests/run.sh"} {
		if !strings.Contains(argv, want) {
			t.Fatalf("the full suite ran %q, which lacks %q", argv, want)
		}
	}
	log, err := os.ReadFile(crew.runtimeLog)
	if err != nil {
		t.Fatal(err)
	}
	// The baseline, three cycles and the full suite.
	if n := strings.Count(string(log), testImage); n < 5 {
		t.Fatalf("the runtime ran %d checks:\n%s", n, log)
	}
}

// A check that lists no case is no evidence: the plan is refused, and so
// is a plan whose only evidence for a criterion is a check of the user's
// that lists no case.
func TestRefactoring_CheckWithoutCasesIsNoEvidence(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) {
		p.Checks[0].Argv = []string{"sh", "-c", "pwd"}
		p.Checks[0].Cases, p.Checks[0].MinCases = "", 0
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	reasonHas(t, w, "unit needs a case list")
	if st := h.refactorState(w.ID); st.Baseline != nil {
		t.Fatalf("a baseline ran on a plan without cases: %+v", st.Baseline)
	}

	w2 := &Workflow{Goal: refactorGoal, DoneWhen: refactorDone}
	user := userChecks(Profile{Checks: []Check{{Name: "make-test", Argv: []string{"make", "test"}}}})
	ct, p := defaultContract(w2), defaultPlan()
	p.Coverage[0].Checks = []string{"make-test"}
	found := false
	for _, x := range planProblems(w2, ct, p, user) {
		found = found || strings.Contains(x, "AC1 needs a check that lists its cases")
	}
	if !found {
		t.Fatalf("a criterion shown only by an exit code was accepted: %v", planProblems(w2, ct, p, user))
	}

	// The user's own checks do not replace the Docker suite of a gate.
	p = defaultPlan()
	p.Checks = nil
	p.Coverage[0] = PlanCoverage{Criterion: "AC1", Evidence: "review", Note: "the user's check runs"}
	found = false
	for _, x := range planProblems(w2, ct, p, user) {
		found = found || strings.Contains(x, "no docker check with cases runs in the baseline gate")
	}
	if !found {
		t.Fatalf("gates of the user's host checks alone were accepted: %v", planProblems(w2, ct, p, user))
	}
}

// A run the verifier voided (a check changed the checkout) is never
// accepted, whatever the exit codes said.
func TestRefactoring_VoidedRunIsNotAccepted(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) {
		c := p.Checks[0]
		c.Name, c.Gates = "final-integrity", []string{GateBaseline, GateFinal}
		c.Argv = []string{"sh", "-c", `sh tests/run.sh || exit $?; if grep -qx v2 lib.txt; then printf 'modified\n' >lib.txt; fi`}
		p.Checks = append(p.Checks, c)
		p.Coverage[0].Checks = append(p.Coverage[0].Checks, c.Name)
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "tracked files changed")
	in := h.refactorState(w.ID).integration()
	if a := byID(h.attempts(w.ID), in.DockerAttempt); a == nil || a.Verdict == AccAccepted {
		t.Fatalf("the voided full suite was accepted: %+v", a)
	}
}

// The final gate checks again the receipts of every cycle, not only the
// baseline's and the integrated commit's.
func TestRefactoring_FinalGateRechecksCycleEvidence(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.audit = func(r *RefactorAuditReport, a *Attempt, n int) {
		v := byID(h.attempts(a.WorkflowID), h.refactorState(a.WorkflowID).Cycles[0].Verifications[0])
		if err := os.Remove(filepath.Join(v.ArtifactsDir, "checks", "unit", "check-1", "receipt.json")); err != nil {
			t.Fatal(err)
		}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "final gate refuses", "cycle 1")
}

// A criterion that must be shown on a device is never shown by a docker
// check, and a plan that says no device is needed for it is refused.
func TestRefactoring_DeviceCriterionNeedsTheDeviceGate(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.contract = func(ct *AcceptanceContract) {
		ct.Criteria[0].Where = []string{WhereDevice}
		ct.Criteria[0].Text, ct.Criteria[0].Predicate = "the unit tests pass on the target", "unit passes on the target"
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	reasonHas(t, w, "AC1 must be shown on a device")
	if st := h.refactorState(w.ID); st.Device.State == "not_applicable" {
		t.Fatalf("device tests marked not applicable for a device criterion: %+v", st.Device)
	}
}

// The device suite counts only when the device itself reports the
// candidate's build: what a check prints about it proves nothing.
func TestRefactoring_DeviceMustReportTheRunningBuild(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) {
		hardwarePlan(p, crew.lab, `echo fedcba9876543210 > `+crew.lab+`; echo RUNNING_BUILD={candidate}; `+deviceOK)
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "RUNNING_BUILD")
}

// Every device the plan names is leased before any device command runs,
// whatever the device checks list.
func TestRefactoring_DeviceTargetsAreLeased(t *testing.T) {
	h, crew := newRefactorHarness(t)
	marker := filepath.Join(t.TempDir(), "device-command-ran")
	crew.plan = func(p *TestPlan) {
		hardwarePlan(p, crew.lab, `touch "$1"; `+deviceOK)
		c := &p.Checks[len(p.Checks)-1]
		c.Argv = append(c.Argv, "fixture", marker)
		b := labTarget("b", crew.lab)
		b.Restore, b.Leave = nil, "dut:b is the same device under its second name"
		p.Hardware.Targets = append(p.Hardware.Targets, b)
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	if err := h.c.Store.Update(func(tx *Tx) error { return tx.AcquireLease("dut:b", "someone-else", "other-01", "a lab session") }); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 30)
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("a device command ran while dut:b was held by another workflow (state %s)", w.State)
	}
	if err := h.c.ReleaseLease("dut:b"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateReady)
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the device suite never ran")
	}
}

// A device check that ends without a product verdict (a lost transport)
// leaves the device's state unknown: its lease stays held and retry is
// refused until the user releases it.
func TestRefactoring_DeviceTransportFailureKeepsTheLease(t *testing.T) {
	h, crew := newRefactorHarness(t)
	lost := filepath.Join(t.TempDir(), "lost-once")
	crew.plan = func(p *TestPlan) {
		hardwarePlan(p, crew.lab, "if [ -f "+lost+" ]; then "+deviceOK+"; else touch "+lost+"; exit 255; fi")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "release-lease")
	if leases, _ := h.c.Store.View().Leases(); len(leases) != 1 || leases[0].Resource != "dut:a" {
		t.Fatalf("leases %+v; dut:a must stay leased", leases)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "release-lease") {
		t.Fatalf("retry with the device in an unknown state: %v", err)
	}
	if err := h.c.ReleaseLease("dut:a"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateReady)
}

// Before the baseline only test files may change: a catch-all test_paths
// glob is refused, and a production file matched by a glob is still
// production when its path does not look like a test.
func TestRefactoring_ProductionChangeBeforeBaselineIsRefused(t *testing.T) {
	for _, tc := range []struct{ glob, why string }{
		{"*", "too broad"},
		{"*.txt", "may change only test paths"},
	} {
		t.Run(tc.glob, func(t *testing.T) {
			h, crew := newRefactorHarness(t)
			crew.plan = func(p *TestPlan) { p.TestPaths = []string{tc.glob} }
			crew.freeze = func(ws string, n int) { writeT(t, filepath.Join(ws, "lib.txt"), "changed-before-baseline\n") }
			w := h.createRefactoring()
			w = h.run(w.ID, 300)
			mustState(t, w, StateWaitingInput)
			reasonHas(t, w, tc.why)
			if st := h.refactorState(w.ID); st.Baseline != nil {
				t.Fatalf("a baseline ran on %s", short(st.Baseline.Commit))
			}
		})
	}
	ctx := context.Background()
	h, _ := newRefactorHarness(t)
	base := gitT(t, h.repo, "rev-parse", "HEAD")
	writeT(t, filepath.Join(h.repo, "tests", "store_test.sh"), "true\n")
	writeT(t, filepath.Join(h.repo, "lib.txt"), "v2\n")
	gitT(t, h.repo, "add", ".")
	gitT(t, h.repo, "commit", "-q", "-m", "change")
	prod, err := productionChanges(ctx, h.repo, base, "HEAD", []string{"tests/**", "*.txt"})
	if err != nil || len(prod) != 1 || prod[0] != "lib.txt" {
		t.Fatalf("production changes %v, %v; want lib.txt", prod, err)
	}
	for p, want := range map[string]bool{
		"store/x_test.go": true, "tests/run.sh": true, "pkg/testdata/in.json": true, "test_store.py": true, "web/a.spec.ts": true,
		"web/a.test.js": true, "lib/store_spec.rb": true, "src/StoreTest.java": true, "web/__tests__/a.js": true,
		"latest.go": false, "contest.go": false, "inspect.go": false, "src/attest.c": false, "testament/main.go": false, "lib.txt": false,
	} {
		if looksLikeTest(p) != want {
			t.Errorf("looksLikeTest(%q) = %v", p, !want)
		}
	}
}

// A failure is the same failure only with the same values in it: a test
// that fails with 403 where it failed with 503 is another failure.
func TestFailureSignature_KeepsTheValuesATestChecks(t *testing.T) {
	if failureSignature([]string{"response returned 503, want 200"}) == failureSignature([]string{"response returned 403, want 200"}) {
		t.Fatal("503 and 403 share a signature")
	}
	if failureSignature([]string{"x_test.go:12: got 3 items"}) == failureSignature([]string{"x_test.go:12: got 4 items"}) {
		t.Fatal("3 and 4 items share a signature")
	}
	old := failureSignature([]string{"response returned 503, want 200"})
	worse := failureSignature([]string{"response returned 403, want 200"})
	b := &Baseline{Exceptions: []CaseFailure{{Check: "unit", Case: "p.TestHTTP", Signature: old}}}
	sum, receipts := classifyFixture(t, OutcomeFail, CaseResult{ID: "p.TestHTTP", Outcome: CaseFail, Signature: worse})
	if v := classifyGate(GateFinal, []PlanCheck{{Name: "unit", Cases: casesGoTestJSON}}, b, sum, receipts, ""); v.Verdict != VerdictFail ||
		v.Checks[0].Class != ClassRegression {
		t.Fatalf("a changed failure inherited the exception: %s %s", v.Verdict, v.Checks[0].Class)
	}
}

// An approved baseline failure covers the same failure in the same
// environment only.
func TestKnownBaselineFailureNeedsTheSameEnvironment(t *testing.T) {
	sig := failureSignature([]string{"response returned 503, want 200"})
	other := "sha256:" + strings.Repeat("f", 64)
	b := &Baseline{Checks: []GateCheck{{Name: "unit", Environment: "docker " + other}},
		Exceptions: []CaseFailure{{Check: "unit", Case: "p.TestHTTP", Signature: sig}}}
	sum, receipts := classifyFixture(t, OutcomeFail, CaseResult{ID: "p.TestHTTP", Outcome: CaseFail, Signature: sig})
	pc := []PlanCheck{{Name: "unit", Cases: casesGoTestJSON, Environment: "docker", Image: testImage}}
	v := classifyGate(GateFinal, pc, b, sum, receipts, "")
	if v.Checks[0].Class != ClassRegression || !strings.Contains(v.Checks[0].Note, "environment") {
		t.Fatalf("a failure in another image inherited the exception: %s (%s)", v.Checks[0].Class, v.Checks[0].Note)
	}
	b.Checks[0].Environment = "docker " + testImage
	if v := classifyGate(GateFinal, pc, b, sum, receipts, ""); v.Checks[0].Class != ClassKnown {
		t.Fatalf("the same failure in the same image: %s (%s)", v.Checks[0].Class, v.Checks[0].Note)
	}
}

// containerRuntimeFixture is a runtime that runs the command locally, logs
// every call, keeps a container "alive" while the file STUCK exists and
// cannot be reached while DOWN exists.
const containerRuntimeFixture = `#!/bin/sh
echo "$*" >> "LOG"
case "$1" in
run) shift
  while [ $# -gt 0 ]; do case "$1" in --*) shift;; *) break;; esac; done
  shift; exec "$@";;
rm) exit 0;;
container) [ -f "STUCK" ] && exit 0
  [ -f "DOWN" ] && { echo "Cannot connect to the container daemon" >&2; exit 1; }
  echo "Error: No such container: $3" >&2; exit 1;;
esac
exit 125
`

// A container run that times out is removed; one that stays, or that the
// runtime cannot account for, counts as a survivor; and the runtime's own
// exit codes are never a product verdict.
func TestRunChecks_ContainerIsRemovedAndRuntimeFailuresAreInfra(t *testing.T) {
	old := killGrace
	killGrace = 200 * time.Millisecond
	t.Cleanup(func() { killGrace = old })
	repo := newRepo(t)
	head := gitT(t, repo, "rev-parse", "HEAD")
	dir := t.TempDir()
	log, stuck, rt := filepath.Join(dir, "calls.log"), filepath.Join(dir, "stuck.flag"), filepath.Join(dir, "runtime")
	down := filepath.Join(dir, "down.flag")
	writeT(t, rt, strings.NewReplacer("LOG", log, "STUCK", stuck, "DOWN", down).Replace(containerRuntimeFixture))
	if err := os.Chmod(rt, 0o755); err != nil {
		t.Fatal(err)
	}
	ct := &Container{Runtime: rt, Image: testImage}
	run := func(name string, argv ...string) VerificationSummary {
		t.Helper()
		spec := CheckRunSpec{WorkflowID: "wf", AttemptID: "wf-01", SnapshotID: "s", Phase: "verify", Worktree: repo, Candidate: head,
			Artifacts: filepath.Join(dir, name), Profile: Profile{Checks: []Check{{Name: name, Argv: argv, Timeout: "1s", Container: ct}}}}
		sum, err := RunChecks(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	if sum := run("slow", "sleep", "30"); sum.Checks[0].Runs[0].Outcome != OutcomeTimeout || len(sum.Survivors) != 0 {
		t.Fatalf("timed out: %+v", sum)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "rm --force wfcheck-wf-01-slow-check-1") {
		t.Fatalf("the timed-out container was not removed:\n%s", calls)
	}
	writeT(t, stuck, "x")
	if sum := run("stuck", "sleep", "30"); len(sum.Survivors) != 1 || sum.Verdict != VerdictInconclusive {
		t.Fatalf("a container that stays: %+v", sum)
	}
	_ = os.Remove(stuck)
	// A runtime that cannot say the container is gone leaves it unknown.
	writeT(t, down, "x")
	if sum := run("down", "sleep", "30"); len(sum.Survivors) != 1 {
		t.Fatalf("an unreachable runtime: %+v", sum)
	}
	_ = os.Remove(down)
	for _, code := range []string{"125", "126", "127"} {
		if sum := run("rt"+code, "sh", "-c", "exit "+code); sum.Checks[0].Outcome != OutcomeInfra || sum.Verdict != VerdictInconclusive {
			t.Fatalf("exit %s: %s, %s", code, sum.Checks[0].Outcome, sum.Verdict)
		}
	}
	if sum := run("product", "sh", "-c", "exit 1"); sum.Checks[0].Outcome != OutcomeFail {
		t.Fatalf("exit 1: %s", sum.Checks[0].Outcome)
	}
}

// A container stopped or killed from outside (the runtime reports 143 for
// SIGTERM, 137 for SIGKILL) ended before the suite could give a verdict:
// its partial output is not a regression and the lead gets no repair for
// it. A crash stays a product failure, a plan that names the code as a
// product failure is obeyed, and a check run on this machine follows the
// same rule.
func TestRunChecks_ContainerEndedBySignalIsNoProductVerdict(t *testing.T) {
	repo := newRepo(t)
	head := gitT(t, repo, "rev-parse", "HEAD")
	dir := t.TempDir()
	log, rt := filepath.Join(dir, "calls.log"), filepath.Join(dir, "runtime")
	writeT(t, rt, strings.NewReplacer("LOG", log, "STUCK", filepath.Join(dir, "stuck.flag"), "DOWN", filepath.Join(dir, "down.flag")).
		Replace(containerRuntimeFixture))
	if err := os.Chmod(rt, 0o755); err != nil {
		t.Fatal(err)
	}
	ct := &Container{Runtime: rt, Image: testImage}
	run := func(c Check) (VerificationSummary, map[string][]Receipt) {
		t.Helper()
		spec := CheckRunSpec{WorkflowID: "wf", AttemptID: "wf-01", SnapshotID: "s", Phase: "verify", Worktree: repo, Candidate: head,
			Artifacts: filepath.Join(dir, c.Name), Profile: Profile{Checks: []Check{c}}}
		sum, err := RunChecks(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		receipts, err := readReceipts(spec.Artifacts, sum)
		if err != nil {
			t.Fatal(err)
		}
		return sum, receipts
	}
	exit := func(code string) []string { return []string{"sh", "-c", "exit " + code} }
	for _, code := range []string{"143", "137"} {
		sum, _ := run(Check{Name: "ended" + code, Argv: exit(code), Timeout: "30s", Container: ct})
		if sum.Checks[0].Outcome != OutcomeInfra || sum.Verdict != VerdictInconclusive {
			t.Fatalf("a container ended with %s: %s, %s", code, sum.Checks[0].Outcome, sum.Verdict)
		}
		calls, _ := os.ReadFile(log)
		if !strings.Contains(string(calls), "rm --force wfcheck-wf-01-ended"+code+"-check-1") {
			t.Fatalf("the container ended with %s was not removed:\n%s", code, calls)
		}
	}
	for _, code := range []string{"134", "139"} {
		if sum, _ := run(Check{Name: "crash" + code, Argv: exit(code), Timeout: "30s", Container: ct}); sum.Checks[0].Outcome != OutcomeFail {
			t.Fatalf("a crash with %s: %s", code, sum.Checks[0].Outcome)
		}
	}
	if sum, _ := run(Check{Name: "named", Argv: exit("137"), Timeout: "30s", Container: ct, FailExitCodes: []int{137}}); sum.Checks[0].Outcome != OutcomeFail {
		t.Fatalf("a plan that names 137 a product failure: %s", sum.Checks[0].Outcome)
	}
	if sum, _ := run(Check{Name: "host", Argv: exit("143"), Timeout: "30s"}); sum.Checks[0].Outcome != OutcomeInfra {
		t.Fatalf("a check on this machine ended with 143: %s", sum.Checks[0].Outcome)
	}

	// The gate: half the suite ran before the container was stopped. The
	// cases that did not run are not lost coverage, and nothing is repaired.
	partial := `printf '%s\n' '{"Action":"run","Package":"p","Test":"TestA"}' '{"Action":"pass","Package":"p","Test":"TestA"}'; exit 143`
	sum, receipts := run(Check{Name: "unit", Argv: []string{"sh", "-c", partial}, Timeout: "30s", Container: ct, Cases: casesGoTestJSON})
	if got := len(receipts["unit"]); got != 1 || len(receipts["unit"][0].Cases) != 1 {
		t.Fatalf("the partial run's cases were not read: %+v", receipts["unit"])
	}
	base := &Baseline{State: "approved", Checks: []GateCheck{{Name: "unit", Executed: 2, Environment: "docker " + testImage,
		Cases: []CaseResult{{ID: "p.TestA", Outcome: CasePass}, {ID: "p.TestB", Outcome: CasePass}}}}}
	pc := []PlanCheck{{Name: "unit", Cases: casesGoTestJSON, Environment: "docker", Image: testImage}}
	v := classifyGate(GateFinal, pc, base, sum, receipts, head)
	if v.Verdict != VerdictInconclusive || v.Checks[0].Class != ClassInfra {
		t.Fatalf("a stopped container judged %s (%s: %s)", v.Verdict, v.Checks[0].Class, v.Checks[0].Note)
	}
}

// A device target says how the program asks it for its build, from the
// device alone, and how the suite leaves it.
func TestRefactoring_DeviceTargetsProveTheirBuildAndEnd(t *testing.T) {
	w := &Workflow{ID: "wf12345678", RepoPath: "/src/store", Goal: refactorGoal, DoneWhen: refactorDone}
	plan := func(edit func(p *TestPlan, d *DeviceTarget)) []string {
		ct, p := defaultContract(w), defaultPlan()
		hardwarePlan(&p, "/lab/a", deviceOK)
		edit(&p, &p.Hardware.Targets[0])
		return planProblems(w, ct, p, nil)
	}
	if probs := plan(func(*TestPlan, *DeviceTarget) {}); len(probs) != 0 {
		t.Fatalf("the device fixture is refused: %v", probs)
	}
	for _, tt := range []struct {
		name string
		edit func(p *TestPlan, d *DeviceTarget)
		want string
	}{
		{"no identity command", func(_ *TestPlan, d *DeviceTarget) { d.Identity = nil }, "a has no identity command"},
		{"no address", func(_ *TestPlan, d *DeviceTarget) { d.Access = "" }, "does not say how it is reached"},
		{"another device is asked", func(_ *TestPlan, d *DeviceTarget) { d.Access = "/lab/b" }, "does not name /lab/b"},
		{"the candidate is echoed", func(_ *TestPlan, d *DeviceTarget) {
			d.Identity = []string{"sh", "-c", "echo /lab/a; echo RUNNING_BUILD={candidate}"}
		}, "uses {candidate}"},
		{"the checkout is asked", func(_ *TestPlan, d *DeviceTarget) {
			d.Identity = []string{"sh", "-c", "echo /lab/a; git -C {worktree} rev-parse HEAD"}
		}, "uses {worktree}"},
		{"the repository is asked", func(_ *TestPlan, d *DeviceTarget) {
			d.Identity = []string{"sh", "-c", "echo /lab/a; git -C /src/store rev-parse HEAD"}
		}, "uses /src/store"},
		{"a check claims the identity", func(p *TestPlan, _ *DeviceTarget) { p.Checks[1].Identity = true }, "check device sets identity"},
		{"a check takes the program's name", func(p *TestPlan, _ *DeviceTarget) { p.Checks[0].Name = "restore-a" }, "a target's own command"},
		{"no end state", func(_ *TestPlan, d *DeviceTarget) { d.Restore = nil }, "either a restore command or the reason"},
		{"two end states", func(_ *TestPlan, d *DeviceTarget) { d.Leave = "it may stay" }, "either a restore command or the reason"},
	} {
		if probs := strings.Join(plan(tt.edit), "; "); !strings.Contains(probs, tt.want) {
			t.Errorf("%s: problems %q do not say %q", tt.name, probs, tt.want)
		}
	}
}
