package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 12.6: nothing produces success without real evidence: a check that
// executes no case, a missing or redefined user check, a dropped check of
// the test plan, a receipt changed after it was written, a device that does
// not run the candidate.
func TestRefactoring_12_6_ZeroExecutedCasesNeverPass(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) { p.Checks[0].Argv = []string{"sh", "-c", "true"} } // runs, executes no case
	w := h.createRefactoring()
	w = h.run(w.ID, 200)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "no trustworthy result", "executed 0 case(s)")
	if st := h.refactorState(w.ID); st.Baseline == nil || st.Baseline.Checks[0].Class != ClassInconclusive || len(st.Cycles) != 0 {
		t.Fatalf("baseline %+v cycles %d", st.Baseline, len(st.Cycles))
	}
}

func TestRefactoring_12_6_UserChecksCannotBeDroppedOrRedefined(t *testing.T) {
	h, crew := newRefactorHarness(t)
	user := Check{Name: "usercheck", Argv: []string{"sh", "-c", "grep -q v lib.txt"}, FailExitCodes: []int{1}}
	tries := 0
	crew.plan = func(p *TestPlan) {
		tries++
		if tries <= 2 { // the engineer's plan, then the lead's first freeze, redefine the user's check
			p.Checks = append(p.Checks, PlanCheck{Name: "usercheck", Argv: []string{"true"}, Gates: []string{GateBaseline, GateCycle, GateFinal}})
		}
	}
	w := h.createRefactoring(user)
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	atts := h.attempts(w.ID)
	refused := false
	for _, a := range atts {
		refused = refused || (a.Phase == PhaseFreeze && strings.Contains(a.Reason, "usercheck is the user's"))
	}
	if !refused {
		t.Fatal("a plan that redefines the user's check was frozen")
	}
	st := h.refactorState(w.ID)
	in := st.integration()
	ran := map[string]string{}
	for _, g := range in.DockerChecks {
		ran[g.Name] = g.Class
	}
	if ran["usercheck"] != ClassPassed || ran["unit"] != ClassPassed {
		t.Fatalf("the full suite ran %v; the user's check must run in it", ran)
	}
}

func TestRefactoring_12_6_DroppedPlanCheckIsSentBack(t *testing.T) {
	h, crew := newRefactorHarness(t)
	tries := 0
	crew.plan = func(p *TestPlan) {
		tries++
		if tries == 1 { // the engineer proposes a second check
			p.Checks = append(p.Checks, PlanCheck{Name: "callers", Argv: []string{"sh", "tests/run.sh"}, Gates: []string{GateBaseline, GateFinal},
				Cases: casesGoTestJSON, Criteria: []string{"AC2"}, Environment: "docker", Image: testImage, FailExitCodes: []int{1}})
		}
		if tries == 3 { // the second freeze excludes it with a reason
			p.Excluded = []ExcludedCheck{{Name: "callers", Reason: "the same cases as unit"}}
		}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	refused := false
	for _, a := range h.attempts(w.ID) {
		refused = refused || (a.Phase == PhaseFreeze && strings.Contains(a.Reason, "callers are neither in the plan nor excluded"))
	}
	if !refused {
		t.Fatal("the lead dropped the engineer's check without a reason")
	}
}

func TestRefactoring_12_6_ChangedReceiptFailsTheFinalGate(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.implement = func(ws string) {
		writeT(t, filepath.Join(ws, "lib.txt"), "v2\n")
		// Someone rewrites the baseline's output after it was recorded.
		matches, _ := filepath.Glob(filepath.Join(h.c.Root, "*", "attempts", "*", "checks", "unit", "check-1", "stdout.log"))
		if len(matches) == 0 {
			t.Fatal("no baseline output to change")
		}
		writeT(t, matches[0], "{\"Action\":\"pass\",\"Package\":\"p\",\"Test\":\"TestForged\"}\n")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "final gate refuses", "baseline's evidence no longer holds")
}

func TestRefactoring_12_6_DeviceMustReportTheCandidateBuild(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "stdout.log")
	candidate := "0123456789abcdef0123456789abcdef01234567"
	plan := []PlanCheck{{Name: "device", Identity: true}}
	sum := VerificationSummary{Checks: []CheckOutcome{{Name: "device", Outcome: OutcomePass, Passed: 1, Runs: []RunRef{{Run: 1, Outcome: OutcomePass}}}}}
	rc := map[string][]Receipt{"device": {{Kind: "check", Run: 1, Outcome: OutcomePass, StdoutPath: out}}}
	for _, tc := range []struct{ output, want string }{
		{"RUNNING_BUILD=fedcba987654\n", ClassInconclusive}, // an old build: no success
		{"", ClassInconclusive},
		// The candidate named anywhere else proves nothing about what runs.
		{"expected build " + candidate + "\nreported build stale-firmware\n", ClassInconclusive},
		{"RUNNING_BUILD=" + candidate[:12] + "\nRUNNING_BUILD=fedcba987654\n", ClassInconclusive},
		{"RUNNING_BUILD=" + candidate[:8] + "\n", ClassInconclusive}, // too short to tell builds apart
		{"boot ok\nRUNNING_BUILD=" + candidate[:12] + "\n", ClassPassed},
		{"  RUNNING_BUILD=" + candidate + "\n", ClassPassed},
	} {
		writeT(t, out, tc.output)
		v := classifyGate(GateDevice, plan, &Baseline{}, sum, rc, candidate)
		if v.Checks[0].Class != tc.want {
			t.Errorf("output %q: %s (%s), want %s", tc.output, v.Checks[0].Class, v.Checks[0].Note, tc.want)
		}
	}
}

// dockerCheck is a docker check of the fixture: one case that passes
// while the shell condition holds and fails otherwise.
func dockerCheck(name, cond string, gates ...string) PlanCheck {
	ok := `echo '{"Action":"pass","Package":"p","Test":"Test` + name + `"}'`
	bad := `echo '{"Action":"fail","Package":"p","Test":"Test` + name + `"}'`
	return PlanCheck{Name: name, Argv: []string{"sh", "-c", "if " + cond + "; then " + ok + "; else " + bad + "; exit 1; fi"}, Gates: gates,
		Cases: casesGoTestJSON, Criteria: []string{"AC1"}, Environment: "docker", Image: testImage, FailExitCodes: []int{1}}
}

// hardwarePlan adds a required device suite on dut:a, which the file lab
// plays: its check installs the candidate there and runs script, the
// identity command reads the build from it and the restore command removes
// it.
func hardwarePlan(p *TestPlan, lab, script string) {
	p.Checks = append(p.Checks, PlanCheck{Name: "device", Argv: []string{"sh", "-c", "echo {candidate} > " + lab + "; " + script}, Gates: []string{GateDevice},
		Resources: []string{"dut:a"}, Preflight: []string{"true"}, Criteria: []string{"AC1"}, Environment: "device",
		Cases:         casesGoTestJSON,
		FailExitCodes: []int{1}})
	p.Coverage[0].Checks = append(p.Coverage[0].Checks, "device")
	p.Hardware = HardwarePlan{Required: true, Reason: "the store runs on the router", Targets: []DeviceTarget{labTarget("a", lab)}}
}

// labTarget is a target the file lab plays.
func labTarget(name, lab string) DeviceTarget {
	return DeviceTarget{Name: name, Resource: "dut:" + name, Access: lab, Identity: []string{"sh", "-c", "echo RUNNING_BUILD=$(cat " + lab + ")"},
		Restore: []string{"sh", "-c", "rm -f " + lab + " && test ! -e " + lab}}
}

// 12.7: a failed full suite keeps the devices untouched; a device failure
// goes back to the lead and through a complete revalidation; a required
// device that is unavailable blocks; a task without hardware says N/A.
func TestRefactoring_12_7_FullSuiteFailureKeepsDevicesUntouched(t *testing.T) {
	h, crew := newRefactorHarness(t)
	sentinel := filepath.Join(t.TempDir(), "full-fails")
	crew.plan = func(p *TestPlan) {
		p.Checks = append(p.Checks, dockerCheck("full", "test ! -f "+sentinel, GateBaseline, GateFinal))
		hardwarePlan(p, crew.lab, deviceOK)
	}
	crew.audit = func(r *RefactorAuditReport, a *Attempt, n int) {
		if n == 1 {
			writeT(t, sentinel, "x") // the full suite fails on the first integrated commit
		}
	}
	crew.fix = func(ws string, n int) {
		_ = os.Remove(sentinel)
		writeT(t, filepath.Join(ws, "fix.txt"), "fixed\n")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 400)
	mustState(t, w, StateWaitingInput)
	reasonHas(t, w, "approve", "--gate device")
	atts := h.attempts(w.ID)
	for _, a := range stepsOf(atts, RoleHardware, "") {
		if refactorRef(a) == "i1" {
			t.Fatal("the hardware engineer started although the full suite failed")
		}
	}
	for _, a := range atts {
		if a.Phase == PhaseDevice {
			t.Fatal("the device suite ran before its approval")
		}
	}
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	if len(st.Cycles) != 4 || st.Cycles[3].Cause == "" || len(st.Integrations) != 2 || st.Device.State != "passed" {
		t.Fatalf("cycles %d (cause %q), integrations %d, device %s", len(st.Cycles), st.Cycles[len(st.Cycles)-1].Cause, len(st.Integrations), st.Device.State)
	}
	if f := st.finding("I1-V1"); f == nil || f.Status != FindingClosed {
		t.Fatalf("the full-suite finding %+v", f)
	}
}

func TestRefactoring_12_7_AuditAndFullSuiteFailTogether(t *testing.T) {
	h, crew := newRefactorHarness(t)
	sentinel := filepath.Join(t.TempDir(), "full-fails")
	crew.plan = func(p *TestPlan) {
		p.Checks = append(p.Checks, dockerCheck("full", "test ! -f "+sentinel, GateBaseline, GateFinal))
	}
	crew.audit = func(r *RefactorAuditReport, a *Attempt, n int) {
		if n == 1 {
			writeT(t, sentinel, "x")
			r.Verdict = "fail"
			r.Checks.CallersPreserved = false
			r.Findings = []RefactorFinding{blocking("A1", "a caller in tools/ still reads the old store")}
		}
	}
	crew.fix = func(ws string, n int) {
		_ = os.Remove(sentinel)
		writeT(t, filepath.Join(ws, "fix.txt"), "fixed\n")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 400)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	if len(st.Cycles) != 4 || len(st.Integrations) != 2 || st.Integrations[0].Audit != "failed" || st.Integrations[0].Docker != "failed" {
		t.Fatalf("cycles %d integrations %+v", len(st.Cycles), st.Integrations)
	}
	var audit, suite int
	for _, f := range st.Findings {
		switch f.Origin.Kind {
		case "audit":
			audit++
		case "final":
			suite++
		default:
			continue
		}
		if f.Status != FindingClosed {
			t.Errorf("finding %+v is not closed", f)
		}
	}
	if audit == 0 || suite == 0 {
		t.Fatalf("%d audit and %d full-suite findings", audit, suite)
	}
}

func TestRefactoring_12_7_DeviceFailureGoesThroughFullRevalidation(t *testing.T) {
	h, crew := newRefactorHarness(t)
	sentinel := filepath.Join(t.TempDir(), "device-fails")
	crew.plan = func(p *TestPlan) {
		hardwarePlan(p, crew.lab, "if test -f "+sentinel+`; then echo '{"Action":"fail","Package":"dut","Test":"TestLink"}'; exit 1; fi; `+deviceOK)
	}
	crew.device = func(r *RefactorDevicePlanReport, n int) {
		if n == 1 {
			writeT(t, sentinel, "x")
		}
	}
	crew.fix = func(ws string, n int) {
		_ = os.Remove(sentinel)
		writeT(t, filepath.Join(ws, "fix.txt"), "fixed\n")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 400)
	mustState(t, w, StateWaitingInput)
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 400)
	mustState(t, w, StateWaitingInput) // the repaired commit is another suite to approve
	reasonHas(t, w, "--gate device")
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	if len(st.Cycles) != 4 || len(st.Integrations) != 2 || st.Integrations[0].Device != "failed" || st.Integrations[1].Device != "passed" {
		t.Fatalf("cycles %d, integrations %+v", len(st.Cycles), st.Integrations)
	}
	if st.Integrations[1].Audit != "passed" || st.Integrations[1].Docker != "passed" {
		t.Fatal("the repaired candidate skipped the audit or the full suite")
	}
	if f := st.finding("I1-D1"); f == nil || f.Status != FindingClosed {
		t.Fatalf("device finding %+v", f)
	}
}

func TestRefactoring_12_7_RequiredUnavailableDeviceBlocks(t *testing.T) {
	h, crew := newRefactorHarness(t)
	no := false
	crew.plan = func(p *TestPlan) {
		p.Hardware = HardwarePlan{Required: true, Available: &no, Reason: "the only router is at the vendor",
			Targets: []DeviceTarget{{Name: "a", Resource: "dut:a"}}}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "require a real device that is unavailable", "the only router is at the vendor")
	if len(stepsOf(h.attempts(w.ID), RoleHardware, "")) != 0 || w.ResultCommit != "" {
		t.Fatal("an unavailable device produced a result")
	}
}

func TestRefactoring_12_7_NoHardwareTaskReportsNotApplicable(t *testing.T) {
	h, _ := newRefactorHarness(t)
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	b, err := os.ReadFile(h.c.ResultPath(w))
	if err != nil || !strings.Contains(string(b), "Device tests: not_applicable (a library change no device runs)") {
		t.Fatalf("result.md: %v\n%s", err, b)
	}
}

// 12.8: devices are touched only with their leases, after the approval and
// a passing preflight; a cancel and an unknown end keep nothing running and
// free nothing that may still be in use.
func TestRefactoring_12_8_LeaseConflictWaits(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) { hardwarePlan(p, crew.lab, deviceOK) }
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	if err := h.c.Store.Update(func(tx *Tx) error { return tx.AcquireLease("dut:a", "someone-else", "other-01", "a lab session") }); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 30)
	mustState(t, w, StateActive)
	for _, a := range h.attempts(w.ID) {
		if a.Phase == PhaseDevice && (a.SessionID != "" || !strings.Contains(a.Reason, "dut:a")) {
			t.Fatalf("device step %+v ran while dut:a was held by another", a)
		}
	}
	if err := h.c.ReleaseLease("dut:a"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateReady)
	if leases, _ := h.c.Store.View().Leases(); len(leases) != 0 {
		t.Fatalf("leases left: %+v", leases)
	}
}

func TestRefactoring_12_8_PreflightFailureWaitsAndFreesTheDevice(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) {
		hardwarePlan(p, crew.lab, deviceOK)
		p.Checks[len(p.Checks)-1].Preflight = []string{"false"}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	if _, err := h.c.Approve(context.Background(), w.ID, "baseline"); err == nil {
		t.Fatal("approved a gate the workflow does not wait for")
	}
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateWaitingInput)
	reasonHas(t, w, "make the resources usable")
	if leases, _ := h.c.Store.View().Leases(); len(leases) != 0 {
		t.Fatalf("a failed preflight kept %+v", leases)
	}
	if w.ResultCommit != "" {
		t.Fatal("a failed preflight produced a result")
	}
}

func TestRefactoring_12_8_UnknownDeviceStateKeepsTheLease(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) { hardwarePlan(p, crew.lab, deviceOK) }
	runner := h.c.RunnerCommand
	h.c.RunnerCommand = func(p string) string {
		if b, _ := os.ReadFile(p); strings.Contains(string(b), `"refactoring-device"`) {
			return "die" // the verifier vanishes mid-run: the device state is unknown
		}
		return runner(p)
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 20)
	mustState(t, w, StateActive)
	stopped := 0
	for _, s := range h.f.sessions {
		if s.spec.Command == "die" {
			s.info.Status = "stopped"
			stopped++
		}
	}
	if stopped != 1 {
		t.Fatalf("%d device verifiers", stopped)
	}
	w = h.run(w.ID, 20)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "without a summary", "release-lease")
	if leases, _ := h.c.Store.View().Leases(); len(leases) != 1 || leases[0].Resource != "dut:a" {
		t.Fatalf("leases %+v; the device must stay leased", leases)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "release-lease") {
		t.Fatalf("retry with the device leased: %v", err)
	}
	if err := h.c.ReleaseLease("dut:a"); err != nil {
		t.Fatal(err)
	}
	h.c.RunnerCommand = runner
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 100)
	mustState(t, w, StateReady)
}

func TestRefactoring_12_8_CancelAtTheDeviceGate(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) { hardwarePlan(p, crew.lab, deviceOK) }
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateWaitingInput)
	if _, err := h.c.Cancel(context.Background(), w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err == nil {
		t.Fatal("approved a cancelled workflow")
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil {
		t.Fatal("retried a cancelled workflow")
	}
	w = h.run(w.ID, 20)
	if w.State != StateCancelled {
		t.Fatalf("state %s", w.State)
	}
	for _, a := range h.attempts(w.ID) {
		if a.Phase == PhaseDevice {
			t.Fatal("a device step ran after the cancel")
		}
	}
	for _, s := range h.f.sessions {
		if !sessionEnded(s.info) {
			t.Fatalf("session %s still runs after the cancel", s.title)
		}
	}
}

// 12.9: the user's checkout is never changed; a moved target or a conflict
// leads to a new integration that is checked from scratch; a failed final
// audit goes back through a full cycle.
func TestRefactoring_12_9_MovedTargetIsIntegratedAgain(t *testing.T) {
	h, crew := newRefactorHarness(t)
	var moved string
	crew.audit = func(r *RefactorAuditReport, a *Attempt, n int) {
		if n == 1 { // the target moves while the first integration is audited
			writeT(t, filepath.Join(h.repo, "news.txt"), "news\n")
			gitT(t, h.repo, "add", "news.txt")
			gitT(t, h.repo, "commit", "-q", "-m", "news")
			moved = gitT(t, h.repo, "rev-parse", "HEAD")
		}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	if len(st.Integrations) != 2 || st.Integrations[1].TargetTip != moved || st.Gate.TargetTip != moved {
		t.Fatalf("integrations %+v", st.Integrations)
	}
	if ok, _ := IsAncestor(context.Background(), h.repo, moved, w.ResultCommit); !ok {
		t.Fatal("the result does not contain the moved target")
	}
	audits := stepsOf(h.attempts(w.ID), RoleAuditor, "")
	if len(audits) != 2 || audits[1].CandidateCommit != w.ResultCommit {
		t.Fatalf("audits %d; the second must judge the new integrated commit", len(audits))
	}
	if got := gitT(t, h.repo, "rev-parse", "main"); got != moved {
		t.Fatalf("main is %s, the user left it at %s", got, moved)
	}
	if dirt, _ := Dirt(context.Background(), h.repo); len(dirt) != 0 {
		t.Fatalf("the user's checkout changed: %v", dirt)
	}
}

func TestRefactoring_12_9_IntegrationConflictGoesBackToTheLead(t *testing.T) {
	h, crew := newRefactorHarness(t)
	conflicted := false
	crew.review = func(a *Attempt, label string, n int) []RefactorFinding {
		if refactorRef(a) == "c3" && !conflicted { // the target changes the same line meanwhile
			conflicted = true
			writeT(t, filepath.Join(h.repo, "lib.txt"), "v1 patched\n")
			gitT(t, h.repo, "commit", "-q", "-am", "patch lib")
		}
		return nil
	}
	crew.fix = func(ws string, n int) {
		gitT(t, ws, "merge", "-q", "-X", "ours", "main", "-m", "merge the target")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 400)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	if len(st.Integrations) != 2 || st.Integrations[0].State != "failed" || len(st.Cycles) != 4 {
		t.Fatalf("integrations %+v, cycles %d", st.Integrations, len(st.Cycles))
	}
	if f := st.finding("I1-M1"); f == nil || f.Status != FindingClosed {
		t.Fatalf("conflict finding %+v", f)
	}
	if got := strings.TrimSpace(gitT(t, h.repo, "show", "main:lib.txt")); got != "v1 patched" {
		t.Fatalf("the target's lib.txt changed: %q", got)
	}
}

func TestRefactoring_12_9_FailedAuditNeedsRevalidation(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.audit = func(r *RefactorAuditReport, a *Attempt, n int) {
		if n == 1 {
			r.Verdict = "fail"
			r.Checks.CallersPreserved = false
			r.Findings = []RefactorFinding{blocking("A1", "a caller in tools/ still reads the old store")}
		}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 400)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	if len(st.Cycles) != 4 || len(st.Integrations) != 2 || st.Integrations[0].Audit != "failed" {
		t.Fatalf("cycles %d integrations %+v", len(st.Cycles), st.Integrations)
	}
	atts := h.attempts(w.ID)
	var closed int
	for _, f := range st.Findings {
		if f.Origin.Kind == "audit" {
			if f.Status != FindingClosed {
				t.Fatalf("audit finding %+v", f)
			}
			if c := byID(atts, f.ClosedBy); c == nil || c.Role != RoleCloser || researchLabel(c) != RefactorAudit {
				t.Fatalf("audit finding %s closed by %+v", f.ID, c)
			}
			closed++
		}
	}
	if closed != 2 { // the finding and the question answered no
		t.Fatalf("%d audit findings closed", closed)
	}
}

// 12.10: an exhausted limit stops the workflow with a clear blocker; retry
// extends it by one, recorded, and the workflow goes on.
func TestRefactoring_12_10_ExhaustedLimitBlocksAndExtends(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.review = func(a *Attempt, label string, n int) []RefactorFinding {
		if label == RefactorArchitecture && refactorRef(a) == "c1" {
			return []RefactorFinding{blocking("B1", "the new store bypasses the cache")}
		}
		return nil
	}
	crew.rule = func(f leadRegister, n int) RefactorRuling {
		if n <= 3 {
			return RefactorRuling{Finding: f.ID, Ruling: FindingUnresolved, Reason: "needs more analysis"}
		}
		return RefactorRuling{Finding: f.ID, Ruling: FindingConfirmed, Reason: "found it", Fixed: true}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "repairs_per_cycle", "retry allows one more")
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	if len(st.Extensions) != 1 || st.Extensions[0].Limit != "repairs_per_cycle" || st.Extensions[0].To != 4 || st.Limits.RepairsPerCycle != 4 {
		t.Fatalf("extensions %+v limits %+v", st.Extensions, st.Limits)
	}
	if st.cycle(1).Round != 4 {
		t.Fatalf("cycle 1 took %d rounds", st.cycle(1).Round)
	}
}

// 12.11: the attempts show each role's stable identity, its model and
// xhigh, its own account, one persistent lead and fresh reviewers.
func TestRefactoring_12_11_AttemptsShowIdentityModelAndIsolation(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.plan = func(p *TestPlan) { hardwarePlan(p, crew.lab, deviceOK) }
	crew.review = func(a *Attempt, label string, n int) []RefactorFinding {
		if label == RefactorReliability && refactorRef(a) == "c2" {
			return []RefactorFinding{blocking("L1", "a leak on reload")}
		}
		return nil
	}
	// Each role may run on its own account slot, fixed at creation.
	accounts := map[string]string{RefactorLead: "personal", RefactorReliability: "work", RefactorRegression: "codex-b"}
	if _, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindRefactoring, Goal: refactorGoal,
		DoneWhen: refactorDone, Accounts: map[string]string{"web": "x"}}); err == nil || !strings.Contains(err.Error(), "not a refactoring role") {
		t.Fatalf("an account for an unknown role: %v", err)
	}
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindRefactoring, Goal: refactorGoal, DoneWhen: refactorDone,
		Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 300)
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Assignment: &Assignment{Tool: "claude", Account: "other"}}); err == nil {
		t.Fatal("a refactoring step was moved to another assignment")
	}
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	k, _ := LookupKind(KindRefactoring)
	p, err := h.c.RefactorProgress(w)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Agents) != 7 {
		t.Fatalf("progress shows %d agents: %+v", len(p.Agents), p.Agents)
	}
	for _, ag := range p.Agents {
		if ag.Effort != "xhigh" || ag.Account != accounts[ag.Label] {
			t.Errorf("progress agent %+v", ag)
		}
	}
	want := map[string]Assignment{RefactorLead: agentOpus, RefactorArchitecture: agentAstra, RefactorRegression: agentSol,
		RefactorReliability: agentSonnet, RefactorTests: agentAstra, RefactorAudit: agentAstra, RefactorHardware: agentSol}
	atts := h.attempts(w.ID)
	leadSession := ""
	sessions := map[string]string{}
	seen := map[string]bool{}
	for _, a := range atts {
		if a.Role == RoleVerify || a.Role == RoleIntegrate {
			if a.Assignment.Tool != "" {
				t.Fatalf("the program's step %s has an agent", a.ID)
			}
			continue
		}
		label := researchLabel(a)
		seen[label] = true
		if a.Assignment.Account != accounts[label] {
			t.Errorf("%s (%s) runs on account %q, want %q", a.ID, label, a.Assignment.Account, accounts[label])
		}
		got := a.Assignment
		got.Account = ""
		if got != want[label] || a.Assignment.Effort != "xhigh" || got != k.slotOf(a).Assignment {
			t.Errorf("%s (%s %s) runs %+v, want %+v", a.ID, a.Role, label, a.Assignment, want[label])
		}
		if !strings.Contains(a.DispatchKey, "/"+label+"/") {
			t.Errorf("%s dispatch key %q does not name its role", a.ID, a.DispatchKey)
		}
		if a.Role == RoleLead {
			if leadSession == "" {
				leadSession = a.SessionID
			}
			if a.SessionID != leadSession {
				t.Errorf("lead step %s ran in session %s, not the lead's %s", a.ID, a.SessionID, leadSession)
			}
			continue
		}
		if other, dup := sessions[a.SessionID]; dup {
			t.Errorf("%s reuses the session of %s", a.ID, other)
		}
		sessions[a.SessionID] = a.ID
	}
	for label := range want {
		if !seen[label] {
			t.Errorf("no attempt of %s", label)
		}
	}
	byTitle := map[string]*Attempt{}
	for _, a := range atts {
		if a.SessionTitle != "" {
			byTitle[a.SessionTitle] = a
		}
	}
	launched := 0
	for _, l := range h.f.launches {
		if a := byTitle[l.Title]; a == nil || l.Account != a.Assignment.Account || l.Model != a.Assignment.Model || l.Effort != a.Assignment.Effort {
			t.Errorf("launch %s (%s %s %s) does not match its attempt %+v", l.Title, l.Account, l.Model, l.Effort, a)
		}
		if l.Title == leadTitle(w, k) {
			launched++
		}
		if l.Title != leadTitle(w, k) && l.Command == "" && l.Parent != leadSession {
			t.Errorf("%s runs outside the lead (parent %q)", l.Title, l.Parent)
		}
	}
	if launched != 1 || len(h.f.sends) == 0 {
		t.Fatalf("the lead was launched %d times and sent %d steps", launched, len(h.f.sends))
	}
}

// 12.12: the other built-in workflows and the kinds with chosen roles keep
// their families, their order in the picker and their requirements.
func TestRefactoring_12_12_OtherKindsKeepTheirBehaviour(t *testing.T) {
	want := []struct {
		id     string
		family Family
	}{{KindReview, FamilyReview}, {KindReviewDeep, FamilyReview}, {KindCode, FamilyCode}, {KindWriting, FamilyWriting},
		{KindRefactoring, FamilyRefactoring}, {KindResearch, FamilyResearch}}
	cat := Catalog()
	if len(cat) != len(want) {
		t.Fatalf("catalog has %d kinds", len(cat))
	}
	for i, k := range cat {
		if k.ID != want[i].id || k.Family != want[i].family {
			t.Fatalf("catalog[%d] = %s (%s), want %s (%s)", i, k.ID, k.Family, want[i].id, want[i].family)
		}
		if k.ID != KindRefactoring && (IsRefactoringKind(k.ID) || k.Tester.Label != "" || k.Hardware.Label != "") {
			t.Fatalf("%s picked up the refactoring roles", k.ID)
		}
	}
	for _, id := range []string{"feature", "bugfix", "refactor", "docs"} {
		if familyOf(id) != "" || RunsSteps(id) || IsRefactoringKind(id) {
			t.Fatalf("%s is no longer a kind with chosen roles", id)
		}
	}
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 0)
	w := h.create(goodCheck)
	w = h.run(w.ID, 50)
	mustState(t, w, StateReady)
	if w.Verification != VerifPassed {
		t.Fatalf("a feature workflow ends %s", w.Verification)
	}
}
