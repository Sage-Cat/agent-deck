package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What a refactoring workflow takes for evidence: the cases a run reports
// rather than its exit code, a report the run wrote itself, a receipt of
// exactly the run that names it, every failure of a series, the original
// tests on the original data, and the checks of the tree that is delivered.

// A suite whose failure the command line swallows is still a failure.
func TestRefactoring_AFailedCaseIsNoPassWhateverTheExitCode(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) { p.Checks[0].Argv = []string{"sh", "-c", "sh tests/run.sh || true"} }
	crew.implement = func(ws string) { writeT(t, filepath.Join(ws, "lib.txt"), "broken implementation\n") }
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady) // the lead repaired what the check found
	st := h.refactorState(w.ID)
	f := st.finding("C1-V1")
	if f == nil || !strings.Contains(f.Finding.Claim, "p.TestValue") {
		t.Fatalf("the broken value raised no finding: %+v", st.Findings)
	}
	for _, g := range st.integration().DockerChecks {
		if hasFailure(g.Cases) || g.Class != ClassPassed {
			t.Fatalf("certified with %+v", g)
		}
	}
}

func TestClassifyGate_FailedCasesCountUnderThePassRule(t *testing.T) {
	pass := Receipt{Outcome: OutcomePass, Cases: []CaseResult{{ID: "p.T", Outcome: CasePass}}}
	masked := Receipt{Outcome: OutcomePass, Cases: []CaseResult{{ID: "p.T", Outcome: CaseFail, Signature: "s"}}}
	for _, tt := range []struct {
		name     string
		gate     string
		required int
		runs     []Receipt
		want     string
	}{
		{"all runs must pass", GateFinal, 2, []Receipt{pass, masked}, ClassRegression},
		{"one of two is enough", GateFinal, 1, []Receipt{pass, masked}, ClassFlaky},
		{"on the original code", GateBaseline, 1, []Receipt{masked}, ClassBaseFailure},
	} {
		sum := VerificationSummary{Verdict: VerdictPass, Checks: []CheckOutcome{{Name: "unit", Outcome: OutcomePass, Passed: len(tt.runs), Required: tt.required}}}
		for i := range tt.runs {
			sum.Checks[0].Runs = append(sum.Checks[0].Runs, RunRef{Run: i + 1, Outcome: OutcomePass})
		}
		v := classifyGate(tt.gate, []PlanCheck{{Name: "unit", Cases: casesGoTestJSON}}, &Baseline{}, sum, map[string][]Receipt{"unit": tt.runs}, "")
		if v.Checks[0].Class != tt.want {
			t.Errorf("%s: %s (%s), want %s", tt.name, v.Checks[0].Class, v.Checks[0].Note, tt.want)
		}
	}
}

// A failure approved on the baseline hides no other failure of a series:
// another signature of the same case, or a run that failed without a case.
func TestClassifyGate_AKnownFailureHidesNoOtherInTheSeries(t *testing.T) {
	known := CaseResult{ID: "p.T", Outcome: CaseFail, Signature: "approved"}
	first := Receipt{Run: 1, Outcome: OutcomeFail, Cases: []CaseResult{known}}
	base := &Baseline{Exceptions: []CaseFailure{{Check: "unit", Case: known.ID, Signature: known.Signature}}}
	for _, tt := range []struct {
		name   string
		second Receipt
		want   string
	}{
		{"the same failure", Receipt{Run: 2, Outcome: OutcomeFail, Cases: []CaseResult{known}}, ClassKnown},
		{"another signature", Receipt{Run: 2, Outcome: OutcomeFail, Cases: []CaseResult{{ID: "p.T", Outcome: CaseFail, Signature: "new"}}}, ClassRegression},
		{"a crash without a case", Receipt{Run: 2, Outcome: OutcomeFail, Signature: "crash", Cases: []CaseResult{{ID: "p.T", Outcome: CasePass}}}, ClassRegression},
	} {
		sum := VerificationSummary{Verdict: VerdictFail, Checks: []CheckOutcome{{Name: "unit", Outcome: OutcomeFail, Required: 2}}}
		receipts := map[string][]Receipt{"unit": {first, tt.second}}
		v := classifyGate(GateFinal, []PlanCheck{{Name: "unit", Cases: casesGoTestJSON}}, base, sum, receipts, "")
		if v.Checks[0].Class != tt.want {
			t.Errorf("%s: %s (%s), want %s", tt.name, v.Checks[0].Class, v.Checks[0].Note, tt.want)
		}
		// The baseline shows the user each of them to approve.
		b := classifyGate(GateBaseline, []PlanCheck{{Name: "unit", Cases: casesGoTestJSON}}, nil, sum, receipts, "")
		if want := len(runFailures("unit", receipts["unit"])); len(b.Unexpected) != want || (tt.want == ClassRegression && want != 2) {
			t.Errorf("%s: the baseline lists %+v", tt.name, b.Unexpected)
		}
	}
}

// Only a JUnit report the run wrote is its result.
func TestRunChecks_AJUnitReportFromBeforeTheRunIsNoResult(t *testing.T) {
	ctx := context.Background()
	h, _ := newRefactorHarness(t)
	const xml = `<testsuite name="s"><testcase classname="p" name="Required"/></testsuite>`
	saved := filepath.Join(h.repo, "tests", "saved.xml")
	writeT(t, saved, xml)
	gitT(t, h.repo, "add", "tests/saved.xml")
	gitT(t, h.repo, "commit", "-q", "-m", "a saved report")
	head := gitT(t, h.repo, "rev-parse", "HEAD")
	art := t.TempDir()
	write := "printf '%s' '" + xml + "' > "
	for _, tt := range []struct {
		name  string
		check Check
		runs  []int // cases each run shows
	}{
		{"committed", Check{Argv: []string{"true"}, Cases: "junit:{worktree}/tests/saved.xml"}, []int{0}},
		{"from the first run", Check{Argv: []string{"sh", "-c", "mkdir {build_dir}/once 2>/dev/null && " + write + "{build_dir}/r.xml || true"},
			Cases: "junit:{build_dir}/r.xml", Repeat: 2}, []int{1, 0}},
		{"written by every run", Check{Argv: []string{"sh", "-c", write + "{build_dir}/r.xml"}, Cases: "junit:{build_dir}/r.xml", Repeat: 2}, []int{1, 1}},
		{"written outside the attempt", Check{Argv: []string{"sh", "-c", write + filepath.Join(art, "r.xml")}, Cases: "junit:" + filepath.Join(art, "r.xml"), Repeat: 2}, []int{1, 1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.check.Name = "unit"
			spec := CheckRunSpec{WorkflowID: "wf", AttemptID: "wf-01", SnapshotID: "s", Phase: "verify", Worktree: h.repo, Candidate: head,
				Artifacts: t.TempDir(), Profile: Profile{Checks: []Check{tt.check}}}
			sum, err := RunChecks(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			rc, err := readReceipts(spec.Artifacts, sum)
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range tt.runs {
				if r := rc["unit"][i]; len(r.Cases) != want || (want == 0) != (r.CasesError != "") {
					t.Errorf("run %d: %d case(s), error %q; want %d", i+1, len(r.Cases), r.CasesError, want)
				}
			}
		})
	}
	if b, err := os.ReadFile(saved); err != nil || string(b) != xml {
		t.Fatalf("the program touched a file of the checkout: %v", err)
	}
}

// A receipt shows the one run it was written for.
func TestVerifyReceipts_AReceiptIsOfTheRunThatNamesIt(t *testing.T) {
	h, _ := newRefactorHarness(t)
	head := gitT(t, h.repo, "rev-parse", "HEAD")
	spec := CheckRunSpec{WorkflowID: "wf", AttemptID: "wf-01", SnapshotID: "s", Phase: "verify", Worktree: h.repo, Candidate: head, Artifacts: t.TempDir(),
		Profile: Profile{Checks: []Check{{Name: "smoke", Argv: []string{"true"}, Preflight: []string{"true"}, Repeat: 2}, {Name: "required", Argv: []string{"true"}}}}}
	sum, err := RunChecks(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyReceipts(spec.Artifacts, sum); err != nil {
		t.Fatalf("the runner's own summary is refused: %v", err)
	}
	for _, tt := range []struct {
		name string
		edit func(checks []CheckOutcome)
		want string
	}{
		{"another check's", func(cs []CheckOutcome) { cs[1].Runs = cs[0].Runs[1:2]; cs[0].Runs = cs[0].Runs[:1] }, "not of required run 1"},
		{"one run twice", func(cs []CheckOutcome) { cs[0].Runs[2] = cs[0].Runs[1] }, "named twice"},
		{"another run's", func(cs []CheckOutcome) { cs[0].Runs = cs[0].Runs[1:2]; cs[0].Runs[0].Run = 2 }, "not of smoke run 2"},
		{"a preflight's", func(cs []CheckOutcome) { cs[0].Runs = cs[0].Runs[:1]; cs[0].Runs[0].Run = 1 }, "is of preflight smoke"},
		{"another exit code", func(cs []CheckOutcome) { cs[0].Runs[1].ExitCode = 7 }, "not of smoke run 1"},
	} {
		bad := sum
		bad.Checks = nil
		for _, c := range sum.Checks {
			c.Runs = append([]RunRef{}, c.Runs...)
			bad.Checks = append(bad.Checks, c)
		}
		tt.edit(bad.Checks)
		if err := verifyReceipts(spec.Artifacts, bad); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
}

// The target's new commit may break what only a cycle checked: the final
// gate runs the cycles' checks on the tree it certifies.
func TestRefactoring_FinalGateRunsTheCyclesChecksOnTheIntegratedTree(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) {
		p.Checks = append(p.Checks, dockerCheck("compat", "test ! -f caller.conf", "cycle3"))
	}
	crew.audit = func(_ *RefactorAuditReport, _ *Attempt, n int) {
		if n == 1 { // the target moves while the first integration is audited
			writeT(t, filepath.Join(h.repo, "caller.conf"), "new consumer\n")
			gitT(t, h.repo, "add", "caller.conf")
			gitT(t, h.repo, "commit", "-q", "-m", "configure a new consumer")
		}
	}
	crew.fix = func(ws string, _ int) {
		gitT(t, ws, "merge", "-q", "main", "-m", "merge the target")
		gitT(t, ws, "rm", "-q", "caller.conf")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 500)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	var second []string
	for _, g := range st.Integrations[1].DockerChecks {
		second = append(second, g.Name+" "+g.Class)
	}
	if !strings.Contains(strings.Join(second, ", "), "compat "+ClassRegression) {
		t.Fatalf("the tree with the target's change was checked by %v", second)
	}
	if out, err := gitCmd(context.Background(), h.repo, "ls-tree", "--name-only", w.ResultCommit, "caller.conf"); err != nil || out != "" {
		t.Fatalf("certified a tree that holds caller.conf: %q %v", out, err)
	}
}

// Before the baseline the branch may add tests, not change the original
// ones: they could assert less under the same names.
func TestRefactoring_ChangedOriginalTestBeforeTheBaselineIsRefused(t *testing.T) {
	for name, edit := range map[string]func(ws string){
		"weakened": func(ws string) {
			writeT(t, filepath.Join(ws, "tests", "run.sh"), `echo '{"Action":"pass","Package":"p","Test":"TestExists"}'`+"\n"+`echo '{"Action":"pass","Package":"p","Test":"TestValue"}'`+"\n")
		},
		"removed": func(ws string) {
			if err := os.Remove(filepath.Join(ws, "tests", "run.sh")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, crew := newRefactorHarness(t)
			crew.freeze = func(ws string, n int) {
				if n == 1 {
					edit(ws)
					return
				}
				gitT(t, ws, "checkout", h.refactorBase(), "--", "tests/run.sh")
				writeT(t, filepath.Join(ws, "tests", "more.sh"), "true\n") // an added test is fine
			}
			w := h.createRefactoring()
			w = h.run(w.ID, 300)
			mustState(t, w, StateReady)
			refused := false
			for _, a := range h.attempts(w.ID) {
				refused = refused || (a.Phase == PhaseFreeze && strings.Contains(a.Reason, "changes or removes tests/run.sh"))
			}
			if !refused {
				t.Fatal("the baseline ran on a changed original test")
			}
		})
	}
}

// refactorBase is the commit the refactoring started from: the user's main.
func (h *harness) refactorBase() string { return gitT(h.t, h.repo, "rev-parse", "main") }

// The candidate is compared with a baseline that ran on the same data.
func TestRefactoring_InputChangedAfterTheBaselineIsRefused(t *testing.T) {
	h, crew := newRefactorHarness(t)
	fixture := filepath.Join(t.TempDir(), "fixture.txt")
	writeT(t, fixture, "v1\n")
	crew.plan = func(p *TestPlan) { p.Inputs = append(p.Inputs, PlanInput{Name: "fixture", Path: fixture}) }
	crew.implement = func(ws string) {
		writeT(t, fixture, "v2\n")
		writeT(t, filepath.Join(ws, "lib.txt"), "v2\n")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "input:fixture changed since the baseline")
	if st := h.refactorState(w.ID); len(st.Cycles) != 0 {
		t.Fatalf("a cycle opened on other data: %+v", st.Cycles)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 50)
	mustState(t, w, StateBlocked)
	writeT(t, fixture, "v1\n")
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
}

// An approval covers the device suite of one integrated tree: a repair that
// rewrites the script the command starts needs another.
func TestRefactoring_DeviceApprovalCoversTheScriptsItRuns(t *testing.T) {
	h, crew := newRefactorHarness(t)
	marker := filepath.Join(t.TempDir(), "changed-script-ran")
	writeT(t, filepath.Join(h.repo, "tests", "device.sh"), `echo '{"Action":"fail","Package":"dut","Test":"TestLink"}'`+"\nexit 1\n")
	gitT(t, h.repo, "add", "tests/device.sh")
	gitT(t, h.repo, "commit", "-q", "-m", "a device script")
	crew.plan = func(p *TestPlan) { hardwarePlan(p, crew.lab, "sh tests/device.sh") }
	crew.fix = func(ws string, _ int) {
		writeT(t, filepath.Join(ws, "tests", "device.sh"), "touch "+marker+"\n"+deviceOK+"\n")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 400)
	mustState(t, w, StateWaitingInput)
	reasonHas(t, w, "--gate device", "integrated commit "+short(h.refactorState(w.ID).integration().Commit))
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the rewritten device script ran under the earlier approval")
	}
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateReady)
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
}

// deviceGateRun runs a workflow with the device plan to the end of its
// approved device gate.
func deviceGateRun(t *testing.T, edit func(p *TestPlan, lab string)) (*harness, *refactorCrew, *Workflow) {
	t.Helper()
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) {
		hardwarePlan(p, crew.lab, deviceOK)
		edit(p, crew.lab)
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	return h, crew, h.run(w.ID, 100)
}

// A device is free only once it is seen restored, or by agreement keeps the
// candidate it was shown to run.
func TestRefactoring_DeviceIsFreedOnlyInItsAgreedState(t *testing.T) {
	for _, tt := range []struct {
		name   string
		edit   func(p *TestPlan, lab string)
		state  WorkflowState
		reason string
		leased bool
		onLab  bool // the candidate is still on the device
	}{
		{"restored", func(*TestPlan, string) {}, StateReady, "", false, false},
		{"restore fails", func(p *TestPlan, _ string) { p.Hardware.Targets[0].Restore = []string{"false"} }, StateBlocked, "restore-a", true, true},
		{"left by agreement", func(p *TestPlan, _ string) {
			p.Hardware.Targets[0].Restore, p.Hardware.Targets[0].Leave = nil, "the lab keeps the newest build"
		}, StateReady, "", false, true},
		{"left on an unknown build", func(p *TestPlan, lab string) {
			p.Hardware.Targets[0].Restore, p.Hardware.Targets[0].Leave = nil, "the lab keeps the newest build"
			p.Checks[1].Argv = []string{"sh", "-c", "echo fedcba9876543210 > " + lab + "; " + deviceOK}
		}, StateBlocked, "release-lease", true, true},
		{"restored after a voided run", func(p *TestPlan, lab string) {
			p.Checks[1].Argv = []string{"sh", "-c", "echo {candidate} > " + lab + "; echo x >> lib.txt; " + deviceOK}
		}, StateBlocked, "tracked files changed", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, crew, w := deviceGateRun(t, tt.edit)
			mustState(t, w, tt.state)
			reasonHas(t, w, tt.reason)
			if leases, _ := h.c.Store.View().Leases(); (len(leases) == 1) != tt.leased {
				t.Errorf("leases %+v, want the device leased: %v", leases, tt.leased)
			}
			if _, err := os.Stat(crew.lab); (err == nil) != tt.onLab {
				t.Errorf("the candidate is on the device: %v, want %v", err == nil, tt.onLab)
			}
		})
	}
}

// A product failure on the device restores it too and goes to the lead.
func TestRefactoring_AFailedDeviceSuiteRestoresTheDevice(t *testing.T) {
	h, crew, w := deviceGateRun(t, func(p *TestPlan, lab string) {
		p.Checks[1].Argv = []string{"sh", "-c", "echo {candidate} > " + lab + `; echo '{"Action":"fail","Package":"dut","Test":"TestLink"}'; exit 1`}
	})
	if f := h.refactorState(w.ID).finding("I1-D1"); f == nil {
		t.Fatalf("the failure reached no finding (%s: %s)", w.State, w.Reason)
	}
	if leases, _ := h.c.Store.View().Leases(); len(leases) != 0 {
		t.Fatalf("leases %+v", leases)
	}
	if _, err := os.Stat(crew.lab); err == nil {
		t.Fatal("the failed candidate stayed on the device")
	}
}

// Stopping a device suite leaves the device as its last command left it:
// the summary says so, and a cancel keeps the lease.
func TestRunChecks_ACancelledRunLeavesItsDevicesUnsettled(t *testing.T) {
	h, _ := newRefactorHarness(t)
	head := gitT(t, h.repo, "rev-parse", "HEAD")
	ran, started := filepath.Join(t.TempDir(), "restored"), filepath.Join(t.TempDir(), "started")
	spec := CheckRunSpec{WorkflowID: "wf", AttemptID: "wf-01", SnapshotID: "s", Phase: "verify", Worktree: h.repo, Candidate: head,
		Artifacts: t.TempDir(), Profile: Profile{Checks: []Check{{Name: "device", Argv: []string{"sh", "-c", "touch " + started + "; sleep 60"}}}},
		Restore: []Check{{Name: "restore-a", Argv: []string{"touch", ran}}}, Leave: []string{"b"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	sum, err := RunChecks(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Verdict != VerdictInconclusive || strings.Join(sum.Unsettled, ",") != "restore-a,b" {
		t.Fatalf("verdict %s, unsettled %v", sum.Verdict, sum.Unsettled)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("a cancelled run went on to another device command")
	}
	a := &Attempt{ID: "wf-01", WorkflowID: "wf", SnapshotID: "s", CandidateCommit: head, ArtifactsDir: spec.Artifacts}
	if h.c.verifierSettled(context.Background(), a) {
		t.Fatal("a cancel takes the devices of the stopped suite for free")
	}

	// A preflight that refuses before any check started touched nothing.
	spec.Profile.Checks[0].Preflight, spec.Artifacts = []string{"false"}, t.TempDir()
	if sum, err = RunChecks(context.Background(), spec); err != nil || sum.Verdict != VerdictWaitInput || len(sum.Unsettled)+len(sum.Restore) != 0 {
		t.Fatalf("after a refused preflight: %s, unsettled %v, restore %v, %v", sum.Verdict, sum.Unsettled, sum.Restore, err)
	}
}

// A plan frozen without device commands cannot grow them: retry says so
// instead of leading to an empty device gate.
func TestRefactoring_APlanWithoutDeviceCommandsSaysWhatToDo(t *testing.T) {
	h, crew := newRefactorHarness(t)
	no := false
	crew.plan = func(p *TestPlan) {
		p.Hardware = HardwarePlan{Required: true, Available: &no, Reason: "temporarily unavailable", Targets: []DeviceTarget{{Name: "a", Resource: "dut:a"}}}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "create another once the device is available")
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "no device commands") {
		t.Fatalf("retry: %v", err)
	}
}

// Every run of a series is judged by itself: one that shows nothing, loses
// a case or hangs is not covered by what another run showed.
func TestClassifyGate_EveryRunIsJudgedByItself(t *testing.T) {
	pass := func(ids ...string) Receipt {
		r := Receipt{Outcome: OutcomePass}
		for _, id := range ids {
			r.Cases = append(r.Cases, CaseResult{ID: id, Outcome: CasePass})
		}
		return r
	}
	known := Receipt{Outcome: OutcomeFail, Cases: []CaseResult{{ID: "p.K", Outcome: CaseFail, Signature: "k"}, {ID: "p.A", Outcome: CasePass}}}
	base := &Baseline{Exceptions: []CaseFailure{{Check: "unit", Case: "p.K", Signature: "k"}},
		Checks: []GateCheck{{Name: "unit", Executed: 2, Cases: []CaseResult{{ID: "p.A", Outcome: CasePass}, {ID: "p.K", Outcome: CaseFail, Signature: "k"}}}}}
	unread := Receipt{Outcome: OutcomePass, CasesError: "no such file"}
	for _, tt := range []struct {
		name     string
		gate     string
		required int
		runs     []Receipt
		want     string
	}{
		{"both show it", GateFinal, 2, []Receipt{pass("p.A"), pass("p.A")}, ClassPassed},
		{"the second shows no case", GateFinal, 2, []Receipt{pass("p.A"), unread}, ClassRegression},
		{"the second shows no case, one run is enough", GateFinal, 1, []Receipt{pass("p.A"), unread}, ClassFlaky},
		{"the second loses a case", GateFinal, 2, []Receipt{pass("p.A"), pass("p.B")}, ClassRegression},
		{"a hang next to a known failure", GateFinal, 2, []Receipt{known, {Outcome: OutcomeTimeout}}, ClassInfra},
		{"a lost link next to a known failure", GateFinal, 2, []Receipt{known, {Outcome: OutcomeInfra}}, ClassInfra},
		{"known failures only", GateFinal, 2, []Receipt{known, known}, ClassKnown},
		{"a baseline that shows no case once", GateBaseline, 2, []Receipt{pass("p.A"), unread}, ClassInconclusive},
		{"a baseline that hangs once", GateBaseline, 2, []Receipt{known, {Outcome: OutcomeTimeout}}, ClassInfra},
	} {
		sum := VerificationSummary{Verdict: VerdictFail, Checks: []CheckOutcome{{Name: "unit", Required: tt.required, PassRule: "all", Outcome: OutcomeFail}}}
		if tt.runs[0].Outcome == OutcomePass {
			sum.Verdict, sum.Checks[0].Outcome = VerdictPass, OutcomePass
		}
		for i := range tt.runs {
			tt.runs[i].Run = i + 1
			sum.Checks[0].Runs = append(sum.Checks[0].Runs, RunRef{Run: i + 1, Outcome: tt.runs[i].Outcome})
		}
		v := classifyGate(tt.gate, []PlanCheck{{Name: "unit", Cases: casesGoTestJSON}}, base, sum, map[string][]Receipt{"unit": tt.runs}, "")
		if v.Checks[0].Class != tt.want {
			t.Errorf("%s: %s (%s), want %s", tt.name, v.Checks[0].Class, v.Checks[0].Note, tt.want)
		}
	}
}

// A candidate that hangs in the second run of a check whose failure is
// known from the baseline is not certified.
func TestRefactoring_AHangBehindAKnownFailureIsNotCertified(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) {
		c := dockerCheck("twice", "true", GateBaseline, GateCycle, GateFinal)
		c.Argv[2] = `if [ "$(cat lib.txt)" = v2 ] && ! mkdir {build_dir}/once 2>/dev/null; then sleep 30; fi; echo '{"Action":"output","Package":"q","Test":"T","Output":"boom"}'; echo '{"Action":"fail","Package":"q","Test":"T"}'; exit 1`
		c.Repeat, c.Timeout = 2, "1s"
		p.Checks = append(p.Checks, c)
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	if _, err := h.c.Approve(context.Background(), w.ID, "baseline"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "twice", "no product verdict")
}

// An input that changes while a cycle's reviewers work stops the workflow
// after the cycle; once its content is back, retry goes on.
func TestRefactoring_RetryGoesOnAfterAHoldBetweenCycles(t *testing.T) {
	h, crew := newRefactorHarness(t)
	fixture := filepath.Join(t.TempDir(), "fixture.txt")
	writeT(t, fixture, "v1\n")
	crew.plan = func(p *TestPlan) { p.Inputs = append(p.Inputs, PlanInput{Name: "fixture", Path: fixture}) }
	w := h.createRefactoring()
	ctx := context.Background()
	for i := 0; i < 300 && w.State == StateActive; i++ {
		w2, task, atts, err := h.c.load(w.ID)
		if err != nil {
			t.Fatal(err)
		}
		done := len(h.refactorState(w.ID).Cycles) == 1
		for _, a := range atts {
			done = done && a.ExecState.Terminal()
		}
		if done { // the cycle's checks have run: the input changes behind them
			writeT(t, fixture, "v2\n")
		}
		if _, err := h.c.stepRefactoring(ctx, w2, task, atts); err != nil {
			t.Fatal(err)
		}
		if w, err = h.c.Store.View().Workflow(w.ID); err != nil {
			t.Fatal(err)
		}
	}
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "input:fixture changed since the baseline")
	if st := h.refactorState(w.ID); st.passedCycles() != 1 {
		t.Fatalf("%d cycles passed, want the hold after the first", st.passedCycles())
	}
	writeT(t, fixture, "v1\n")
	if _, err := h.c.Retry(ctx, w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 400)
	mustState(t, w, StateReady)
	if st := h.refactorState(w.ID); st.passedCycles() != 3 || st.integration().N != 1 {
		t.Fatalf("%d cycles, integration %d", st.passedCycles(), st.integration().N)
	}
}

// Cancelling keeps the lease of a device the suite left in a state nobody
// agreed to, as the driver does.
func TestRefactoring_CancelKeepsADeviceInAnUnknownState(t *testing.T) {
	for name, check := range map[string]string{
		"link lost":     "echo {candidate} > LAB; exit 255",
		"unknown build": "echo fedcba9876543210 > LAB; " + deviceOK,
	} {
		t.Run(name, func(t *testing.T) {
			h, _, w := deviceGateRun(t, func(p *TestPlan, lab string) {
				p.Hardware.Targets[0].Restore, p.Hardware.Targets[0].Leave = nil, "the lab keeps the newest build"
				p.Checks[1].Argv = []string{"sh", "-c", strings.ReplaceAll(check, "LAB", lab)}
			})
			mustState(t, w, StateBlocked)
			h.c.CancelWait = 200 * time.Millisecond
			res, err := h.c.Cancel(context.Background(), w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if leases, _ := h.c.Store.View().Leases(); len(leases) != 1 || len(res.Kept) != 1 {
				t.Fatalf("released %v, kept %v, leases %+v", res.Released, res.Kept, leases)
			}
		})
	}
}

// The identity command runs where nothing names the candidate, and the
// approval shows it.
func TestRefactoring_TheIdentityCommandSeesNoCandidate(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) {
		hardwarePlan(p, crew.lab, deviceOK)
		p.Checks[1].Argv = []string{"sh", "-c", deviceOK} // installs nothing
		p.Hardware.Targets[0].Identity = []string{"sh", "-c", "host=" + crew.lab + `; echo RUNNING_BUILD=$(sed -n 's/^  "candidate_commit": "\(.*\)",$/\1/p' ../../../check-spec.json)`}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	reasonHas(t, w, "a shows its build by `sh -c host="+crew.lab, "restored by")
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "identity-a")
}

// A suite that failed on another build says nothing about the candidate:
// the lead gets no repair for it.
func TestRefactoring_AFailureOnAnotherBuildIsNoFinding(t *testing.T) {
	for _, tt := range []struct{ name, build, reason string }{
		{"another build", "echo fedcba9876543210 > ", "not the candidate"},
		{"no build shown", "rm -f ", "the identity command failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, _, w := deviceGateRun(t, func(p *TestPlan, lab string) {
				p.Checks[1].Argv = []string{"sh", "-c", tt.build + lab + `; echo '{"Action":"fail","Package":"dut","Test":"TestLink"}'; exit 1`}
				p.Hardware.Targets[0].Identity = []string{"sh", "-c", "b=$(cat " + lab + ") || exit 1; echo RUNNING_BUILD=$b"}
			})
			mustState(t, w, StateBlocked)
			reasonHas(t, w, tt.reason)
			if f := h.refactorState(w.ID).finding("I1-D1"); f != nil {
				t.Fatalf("a finding for the lead: %+v", f)
			}
		})
	}
}

// A baseline whose own runs differ does not ask more of each candidate run
// than it showed itself; a case that passes in no run any more is still
// lost, and a baseline run that shows no case relaxes nothing.
func TestClassifyGate_ABaselineWhoseRunsDiffer(t *testing.T) {
	checks := []PlanCheck{{Name: "unit", Cases: casesGoTestJSON}}
	// A run is its cases, "!" before a failing one; "crash" failed without
	// showing any, "hang" gave no verdict, with cases it showed before.
	classify := func(gate, rule string, base *Baseline, runs ...string) gateVerdict {
		o := CheckOutcome{Name: "unit", Required: len(runs), PassRule: rule, Outcome: OutcomePass}
		if rule == "any" {
			o.Required = 1
		}
		var rs []Receipt
		for i, run := range runs {
			r := Receipt{Run: i + 1, Outcome: OutcomePass}
			for _, id := range strings.Fields(run) {
				switch id {
				case "crash", "crash2":
					r.Outcome, r.Signature = OutcomeFail, id
				case "hang":
					r.Outcome = OutcomeTimeout
				default:
					cr := CaseResult{ID: strings.TrimPrefix(id, "!"), Outcome: CasePass}
					if cr.ID != id {
						cr.Outcome, cr.Signature, r.Outcome = CaseFail, "boom", OutcomeFail
					}
					r.Cases = append(r.Cases, cr)
				}
			}
			rs = append(rs, r)
			o.Runs = append(o.Runs, RunRef{Run: i + 1, Outcome: r.Outcome})
		}
		return classifyGate(gate, checks, base, VerificationSummary{Verdict: VerdictPass, Checks: []CheckOutcome{o}}, map[string][]Receipt{"unit": rs}, "")
	}
	for _, tt := range []struct {
		name, rule string
		base, runs []string
		want, note string
	}{
		{"as the baseline", "all", []string{"A B", "A"}, []string{"A B", "A"}, ClassPassed, ""},
		{"every run shows both", "all", []string{"A B", "A"}, []string{"A B", "A B"}, ClassPassed, ""},
		{"a run loses the steady case", "all", []string{"A B", "A"}, []string{"B", "A B"}, ClassRegression, "no longer run: A"},
		{"no run shows the other one", "all", []string{"A B", "A"}, []string{"A", "A"}, ClassRegression, "no longer run: B"},
		{"the other one only fails", "any", []string{"A B", "A"}, []string{"A", "A !B"}, ClassRegression, "new failures: B"},
		{"the other one fails once and passes once", "any", []string{"A B", "A"}, []string{"A B", "A !B"}, ClassFlaky, ""},
		{"the run that could show it hangs", "any", []string{"A B", "A"}, []string{"A", "hang"}, ClassInfra, ""},
		{"a baseline run that crashed", "any", []string{"A B", "crash"}, []string{"A", "A B"}, ClassFlaky, ""},
		{"a baseline run that crashed, the only pass loses a case", "any", []string{"A B", "crash"}, []string{"A", "crash"}, ClassRegression, "no longer run: B"},
		{"the approved crash of the baseline", "all", []string{"A B", "crash"}, []string{"A B", "crash"}, ClassKnown, ""},
		{"another crash than the approved one", "all", []string{"A B", "crash"}, []string{"A B", "crash2"}, ClassRegression, "new failures: the whole run"},
		{"a lost case next to the approved crash", "all", []string{"A B", "crash"}, []string{"A", "crash"}, ClassRegression, "no longer run: B"},
		{"a case only the baseline's hung run showed", "any", []string{"A", "B hang"}, []string{"A", "B hang"}, ClassFlaky, ""},
	} {
		first := classify(GateBaseline, tt.rule, nil, tt.base...)
		if uneven := tt.base[1] == "A"; first.Verdict != VerdictPass || uneven && !strings.Contains(first.Checks[0].Note, "not every run showed B") {
			t.Errorf("%s: baseline %s, note %q", tt.name, first.Verdict, first.Checks[0].Note)
		}
		g := classify(GateFinal, tt.rule, &Baseline{Checks: first.Checks, Exceptions: first.Unexpected}, tt.runs...).Checks[0]
		if g.Class != tt.want || !strings.Contains(g.Note, tt.note) {
			t.Errorf("%s: %s (%s), want %s (%s)", tt.name, g.Class, g.Note, tt.want, tt.note)
		}
	}
}

// A device suite whose second run hangs leaves the device in a state nobody
// knows, also when its first run failed.
func TestRefactoring_AHangBehindANewDeviceFailureKeepsTheDevice(t *testing.T) {
	h, _, w := deviceGateRun(t, func(p *TestPlan, lab string) {
		p.Checks[1].Argv = []string{"sh", "-c", "echo {candidate} > " + lab +
			`; if mkdir {build_dir}/once 2>/dev/null; then echo '{"Action":"fail","Package":"dut","Test":"TestLink"}'; exit 1; fi; sleep 30`}
		p.Checks[1].Repeat, p.Checks[1].Timeout = 2, "1s"
	})
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "the devices' state is unknown", "release-lease", "dut.TestLink")
	if leases, _ := h.c.Store.View().Leases(); len(leases) != 1 {
		t.Fatalf("leases %+v, want the device kept", leases)
	}
}
