package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The acceptance tests of the refactoring workflow, numbered after the
// acceptance list of its specification (section 12).

// 12.3: three cycles run even when nobody finds anything and the tree
// never changes, without dummy commits; every cycle has several peers and
// a real verification of its own.
func TestRefactoring_12_3_ThreeCyclesWithoutFindingsOrChanges(t *testing.T) {
	h, _ := newRefactorHarness(t)
	w := h.createRefactoring()
	w = h.run(w.ID, 200)
	mustState(t, w, StateReady)
	if w.Verification != VerifPassed || w.ResultBranch == "" || w.ResultCommit == "" {
		t.Fatalf("ready with verification %q on %q %q", w.Verification, w.ResultBranch, w.ResultCommit)
	}
	st := h.refactorState(w.ID)
	if len(st.Cycles) != 3 || st.passedCycles() != 3 {
		t.Fatalf("%d cycles, %d passed; want exactly 3", len(st.Cycles), st.passedCycles())
	}
	atts := h.attempts(w.ID)
	impl := stepsOf(atts, RoleLead, "")
	for _, cy := range st.Cycles {
		if cy.Candidate != st.Cycles[0].Candidate || cy.Round != 0 {
			t.Fatalf("cycle %d judged %s in %d rounds; the tree never changed", cy.N, short(cy.Candidate), cy.Round)
		}
		if len(cy.Reviews) != 4 || len(cy.Verifications) != 1 {
			t.Fatalf("cycle %d: %d reviews, %d verifications; want 4 and 1", cy.N, len(cy.Reviews), len(cy.Verifications))
		}
		labels := map[string]bool{}
		for _, id := range cy.Reviews {
			labels[researchLabel(byID(atts, id))] = true
		}
		if len(labels) != 4 {
			t.Fatalf("cycle %d reviews come from %v; want four roles", cy.N, labels)
		}
		v := byID(atts, cy.Verifications[0])
		if v.Role != RoleVerify || v.Verdict != AccAccepted || v.SnapshotID != cy.SnapshotID {
			t.Fatalf("cycle %d verification %+v", cy.N, v)
		}
		if len(cy.Checks) == 0 || cy.Checks[0].Executed != 2 {
			t.Fatalf("cycle %d checks %+v; want the unit cases executed", cy.N, cy.Checks)
		}
	}
	for _, a := range impl {
		if a.Phase == PhaseRepair {
			t.Fatalf("a repair %s ran without any finding", a.ID)
		}
	}
	// No dummy commit: the branch holds the implementation only.
	if n := gitT(t, h.repo, "rev-list", "--count", w.BaseCommit+"..wf/"+w.ID); n != "1" {
		t.Fatalf("the workflow branch has %s commits past the base; want the one implementation commit", n)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); err != nil {
		t.Fatal(err)
	}
	var res RefactorResult
	if err := readJSONLoose(h.c.refactorResultJSON(w), &res); err != nil {
		t.Fatal(err)
	}
	if res.Device.State != "not_applicable" || res.Device.Reason == "" || len(res.Criteria) != 2 {
		t.Fatalf("result %+v", res)
	}
	for _, cr := range res.Criteria {
		if cr.Result != "shown" {
			t.Fatalf("criterion %s: %s (%s)", cr.ID, cr.Result, cr.Note)
		}
	}
	// The user's checkout is untouched.
	if got := gitT(t, h.repo, "rev-parse", "main"); got != w.BaseCommit {
		t.Fatalf("main moved to %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(h.repo, "lib.txt")); strings.TrimSpace(string(b)) != "v1" {
		t.Fatalf("the user's lib.txt changed: %q", b)
	}
	_ = context.Background()
}

// 12.1: the kind is in the catalog the TUI picker lists, is created from a
// goal and success criteria without any check, refuses an empty goal or
// empty criteria, and the older "refactor" kind keeps its roles and checks.
func TestRefactoring_12_1_DiscoverableAndCreatedFromGoalAndCriteria(t *testing.T) {
	k, ok := LookupKind(KindRefactoring)
	if !ok || k.Title != "Refactoring" || k.Family != FamilyRefactoring || !RunsSteps(KindRefactoring) || !IsRefactoringKind(KindRefactoring) {
		t.Fatalf("refactoring kind: %+v %v", k, ok)
	}
	found := false
	for _, c := range Catalog() {
		found = found || c.ID == KindRefactoring
	}
	if !found {
		t.Fatal("refactoring is not in the catalog the picker lists")
	}
	h, _ := newRefactorHarness(t)
	h.f.agent = nil // nobody answers: only the creation is checked
	for _, tc := range []struct{ goal, done, want string }{
		{"", refactorDone, "needs a goal"},
		{"  \n", refactorDone, "needs a goal"},
		{refactorGoal, "", "success criteria"},
		{refactorGoal, " \n ", "success criteria"},
	} {
		_, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindRefactoring, Goal: tc.goal, DoneWhen: tc.done})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("goal %q done %q: err %v, want %q", tc.goal, tc.done, err, tc.want)
		}
	}
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindRefactoring, Goal: refactorGoal, DoneWhen: refactorDone})
	if err != nil {
		t.Fatalf("created without a check: %v", err)
	}
	if w.Goal != refactorGoal || w.DoneWhen != refactorDone || w.Phase != PhaseDiscover || w.TargetRef != "main" {
		t.Fatalf("workflow %+v", w)
	}
	atts := h.attempts(w.ID)
	if len(atts) != 1 || atts[0].Role != RoleLead || atts[0].Phase != PhaseDiscover || atts[0].Assignment != k.Lead.Assignment {
		t.Fatalf("first step %+v", atts[0])
	}
	st := h.refactorState(w.ID)
	if st.Limits != defaultRefactorLimits || len(st.UserChecks) != 0 {
		t.Fatalf("state %+v", st)
	}
	// The older kind keeps its roles, its required checks and no catalog entry.
	if _, ok := LookupKind("refactor"); ok || IsRefactoringKind("refactor") || RunsSteps("refactor") {
		t.Fatal("the older refactor kind became a built-in workflow")
	}
	old, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: "refactor", Goal: "tidy", DoneWhen: "tidy",
		Profile: Profile{Name: "test", Checks: []Check{goodCheck}}, Roles: Roles{Code: Assignment{Tool: "codex"}, Review: Assignment{Tool: "claude"}}})
	if err != nil {
		t.Fatal(err)
	}
	oatts := h.attempts(old.ID)
	if len(oatts) != 1 || oatts[0].Role != RoleCode || old.Roles.Code.Tool != "codex" {
		t.Fatalf("legacy refactor: %+v %+v", old, oatts[0])
	}
}

// 12.2: the architecture map, the frozen contract and plan and the baseline
// on the original code come before any production write; a production
// change before the baseline is sent back; baseline failures are matched
// by case and failure signature, never by the check's name.
func TestRefactoring_12_2_ArchitectureAndBaselineBeforeProductionWrites(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.freeze = func(ws string, n int) {
		if n == 1 { // the first try changes production code too early
			writeT(t, filepath.Join(ws, "lib.txt"), "v2\n")
		} else { // and the second takes it back in a new commit
			writeT(t, filepath.Join(ws, "lib.txt"), "v1\n")
		}
		writeT(t, filepath.Join(ws, "tests", "extra.sh"), "true\n")
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 200)
	mustState(t, w, StateReady)
	atts := h.attempts(w.ID)
	st := h.refactorState(w.ID)
	var sentBackFreeze, baseline, implement *Attempt
	for _, a := range atts {
		switch {
		case a.Role == RoleLead && a.Phase == PhaseFreeze && strings.HasPrefix(a.Reason, sentBack):
			sentBackFreeze = a
		case a.Role == RoleVerify && a.Phase == PhaseBaseline:
			baseline = a
		case a.Role == RoleLead && a.Phase == PhaseImplement:
			implement = a
		}
	}
	if sentBackFreeze == nil || !strings.Contains(sentBackFreeze.Reason, "only test paths") {
		t.Fatal("a production change before the baseline was not sent back")
	}
	if baseline == nil || implement == nil || baseline.Seq > implement.Seq || baseline.CandidateCommit != st.FreezeCommit {
		t.Fatalf("the baseline %+v must run on the frozen commit before the implementation %+v", baseline, implement)
	}
	if prod, err := productionChanges(context.Background(), h.repo, w.BaseCommit, st.FreezeCommit, []string{"tests/**"}); err != nil || len(prod) > 0 {
		t.Fatalf("the frozen commit changes production code: %v %v", prod, err)
	}
	if got := gitT(t, h.repo, "show", st.FreezeCommit+":lib.txt"); got != "v1" {
		t.Fatalf("the baseline ran on lib.txt %q, not the original", got)
	}
	for _, f := range []string{ArchitectureFile, ImpactMapFile, ContractFile, TestPlanFile} {
		if _, err := os.Stat(filepath.Join(st.plan().Dir, f)); err != nil {
			t.Fatalf("frozen %s: %v", f, err)
		}
	}
	if st.Baseline.State != "passed" || len(st.Baseline.Checks) != 1 || st.Baseline.Checks[0].Executed != 2 {
		t.Fatalf("baseline %+v", st.Baseline)
	}
}

// classifyFixture is a gate run of check "unit" whose cases are given.
func classifyFixture(t *testing.T, outcome string, cases ...CaseResult) (VerificationSummary, map[string][]Receipt) {
	sum := VerificationSummary{Checks: []CheckOutcome{{Name: "unit", Outcome: outcome, Passed: 1, Runs: []RunRef{{Run: 1, Outcome: outcome}}}}}
	sig := ""
	for _, c := range cases {
		if c.Outcome == CaseFail {
			sig = c.Signature
		}
	}
	return sum, map[string][]Receipt{"unit": {{Kind: "check", Check: "unit", Run: 1, Outcome: outcome, Cases: cases, Signature: sig}}}
}

// Baseline failures are matched by case and signature: the same check
// failing another case, or the same case failing otherwise, is a
// regression; only the approved case with its signature is known.
func TestRefactoring_12_2_BaselineFailuresMatchCaseAndSignature(t *testing.T) {
	plan := []PlanCheck{{Name: "unit", Cases: casesGoTestJSON, MinCases: 2}}
	base := &Baseline{State: "approved", Checks: []GateCheck{{Name: "unit", Executed: 2, Cases: []CaseResult{
		{ID: "p.TestExists", Outcome: CasePass}, {ID: "p.TestValue", Outcome: CaseFail, Signature: "sig:a"}}}},
		Exceptions: []CaseFailure{{Check: "unit", Case: "p.TestValue", Signature: "sig:a"}}}
	tests := []struct {
		name  string
		cases []CaseResult
		want  string
	}{
		{"the approved failure", []CaseResult{{ID: "p.TestExists", Outcome: CasePass}, {ID: "p.TestValue", Outcome: CaseFail, Signature: "sig:a"}}, ClassKnown},
		{"the same case failing otherwise", []CaseResult{{ID: "p.TestExists", Outcome: CasePass}, {ID: "p.TestValue", Outcome: CaseFail, Signature: "sig:b"}}, ClassRegression},
		{"another case of the same check", []CaseResult{{ID: "p.TestExists", Outcome: CaseFail, Signature: "sig:a"}, {ID: "p.TestValue", Outcome: CaseFail, Signature: "sig:a"}}, ClassRegression},
		{"a passing case that no longer runs", []CaseResult{{ID: "p.TestValue", Outcome: CaseFail, Signature: "sig:a"}, {ID: "p.Other", Outcome: CasePass}}, ClassRegression},
	}
	for _, tt := range tests {
		sum, rc := classifyFixture(t, OutcomeFail, tt.cases...)
		v := classifyGate(GateFinal, plan, base, sum, rc, "")
		if got := v.Checks[0].Class; got != tt.want {
			t.Errorf("%s: class %s (%s), want %s", tt.name, got, v.Checks[0].Note, tt.want)
		}
	}
}

// A failure of the original code the plan did not expect holds the
// workflow until the user approves exactly those failures; the result then
// says it passed with known baseline failures.
func TestRefactoring_12_2_UnexpectedBaselineFailureNeedsApproval(t *testing.T) {
	h, crew := newRefactorHarness(t)
	writeT(t, filepath.Join(h.repo, "lib.txt"), "broken old\n")
	gitT(t, h.repo, "commit", "-q", "-am", "the old store is broken")
	crew.implement = func(ws string) { writeT(t, filepath.Join(ws, "other.txt"), "the new store keeps the old value\n") }
	w := h.createRefactoring()
	w = h.run(w.ID, 200)
	mustState(t, w, StateWaitingInput)
	reasonHas(t, w, "approve", "--gate baseline", "unit p.TestValue")
	if _, err := h.c.Approve(context.Background(), w.ID, "device"); err == nil {
		t.Fatal("approved the wrong gate")
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil {
		t.Fatal("retry gave an approval")
	}
	if _, err := h.c.Approve(context.Background(), w.ID, "baseline"); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 200)
	mustState(t, w, StateReady)
	if w.Verification != VerifPassedKnownBaseline {
		t.Fatalf("verification %s", w.Verification)
	}
	st := h.refactorState(w.ID)
	if len(st.Baseline.Exceptions) != 1 || st.Baseline.Exceptions[0].Case != "p.TestValue" || len(st.Approvals) != 1 {
		t.Fatalf("baseline %+v approvals %+v", st.Baseline, st.Approvals)
	}
}

// 12.4: a confirmed regression is fixed by the lead and its closure is
// checked by a fresh session of the reviewer that raised it; an
// unresolved blocker never lets the cycle pass; a failed or incomplete
// peer never makes a clean cycle.
func TestRefactoring_12_4_ConfirmedRegressionIsFixedAndClosedIndependently(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.review = func(a *Attempt, label string, n int) []RefactorFinding {
		if label == RefactorRegression && refactorRef(a) == "c1" {
			return []RefactorFinding{blocking("R1", "a caller reads the old value")}
		}
		return nil
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	f := st.finding("C1-F1")
	if f == nil || f.Status != FindingClosed || f.Ruling != FindingConfirmed || f.FixedIn == "" {
		t.Fatalf("finding %+v", f)
	}
	atts := h.attempts(w.ID)
	closer := byID(atts, f.ClosedBy)
	review := byID(atts, f.Origin.Attempt)
	if closer == nil || closer.Role != RoleCloser || researchLabel(closer) != RefactorRegression || closer.SessionID == review.SessionID ||
		closer.CandidateCommit != f.FixedIn {
		t.Fatalf("closed by %+v, raised by %+v", closer, review)
	}
	if cy := st.cycle(1); cy.Round != 1 || len(cy.Closures) != 1 || len(cy.Verifications) != 2 {
		t.Fatalf("cycle 1 %+v: want one repair round, its closure and its checks", cy)
	}
}

// A repair in the last mandatory cycle: the cycle passes on the repaired
// candidate once its closure and its checks hold there, and the final gate
// accepts that candidate, not the snapshot the cycle's reviews judged.
func TestRefactoring_12_4_RepairInTheLastCycle(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.review = func(a *Attempt, label string, n int) []RefactorFinding {
		if label == RefactorReliability && refactorRef(a) == "c3" {
			return []RefactorFinding{blocking("L1", "a leak on reload")}
		}
		return nil
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	cy := st.cycle(3)
	if len(st.Cycles) != 3 || cy.Round != 1 || cy.PassedOn == "" || cy.PassedOn == cy.Candidate {
		t.Fatalf("cycles %d; cycle 3 reviewed %s, passed on %q in %d round(s)", len(st.Cycles), short(cy.Candidate), cy.PassedOn, cy.Round)
	}
	if in := st.integration(); in.Candidate != cy.PassedOn {
		t.Fatalf("integrated %s, cycle 3 passed on %s", short(in.Candidate), short(cy.PassedOn))
	}
	if f := st.finding("C3-F1"); f == nil || f.Status != FindingClosed || f.FixedIn != cy.PassedOn {
		t.Fatalf("finding %+v", f)
	}
	b, err := os.ReadFile(h.c.ResultPath(w))
	if err != nil || !strings.Contains(string(b), "passed on "+short(cy.PassedOn)+" (reviewed "+short(cy.Candidate)+")") {
		t.Fatalf("result.md: %v\n%s", err, b)
	}
}

func TestRefactoring_12_4_UnresolvedBlockerNeverPasses(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.review = func(a *Attempt, label string, n int) []RefactorFinding {
		if label == RefactorReliability && refactorRef(a) == "c1" {
			return []RefactorFinding{blocking("X1", "a race on shutdown")}
		}
		return nil
	}
	crew.rule = func(f leadRegister, n int) RefactorRuling {
		return RefactorRuling{Finding: f.ID, Ruling: FindingUnresolved, Reason: "cannot reproduce yet"}
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	reasonHas(t, w, "repairs_per_cycle")
	st := h.refactorState(w.ID)
	if st.passedCycles() != 0 || st.cycle(1).State != "open" {
		t.Fatalf("a cycle passed with an unresolved blocker: %+v", st.Cycles)
	}
	if st.Hold == nil || st.Hold.Kind != HoldLimit {
		t.Fatalf("hold %+v", st.Hold)
	}
}

func TestRefactoring_12_4_FailedOrIncompletePeerIsNotACleanCycle(t *testing.T) {
	t.Run("silent twice", func(t *testing.T) {
		h, crew := newRefactorHarness(t)
		w := h.createRefactoring()
		// The architecture reviewer of cycle 1 ends its turn without a report, twice.
		h.f.agent = func(f *fakeSessions, s *fakeSession) {
			a := attemptForSession(t, h.c, s)
			if a.Role == RolePeer && researchLabel(a) == RefactorArchitecture && refactorRef(a) == "c1" {
				s.info.Status = "waiting"
				return
			}
			crew.act(f, s)
		}
		w = h.run(w.ID, 300)
		mustState(t, w, StateBlocked)
		reasonHas(t, w, "no usable result twice")
		if st := h.refactorState(w.ID); st.passedCycles() != 0 {
			t.Fatalf("cycle passed without the architecture review: %+v", st.Cycles)
		}
	})
	t.Run("incomplete", func(t *testing.T) {
		h, crew := newRefactorHarness(t)
		crew.reviewStatus = func(a *Attempt, label string, n int) string {
			if label == RefactorTests && refactorRef(a) == "c1" {
				return "incomplete"
			}
			return ""
		}
		w := h.createRefactoring()
		w = h.run(w.ID, 300)
		mustState(t, w, StateBlocked)
		reasonHas(t, w, "did not finish its work")
		if h.refactorState(w.ID).passedCycles() != 0 {
			t.Fatal("an incomplete review made a clean cycle")
		}
	})
}

// 12.5: evidence for another snapshot is refused; a duplicate pass, a
// restart of the controller and a retried step never count a cycle twice.
func TestRefactoring_12_5_StaleEvidenceAndDuplicatesNeverCountTwice(t *testing.T) {
	h, crew := newRefactorHarness(t)
	stale := 0
	crew.snapshot = func(a *Attempt) string {
		if researchLabel(a) == RefactorReliability && refactorRef(a) == "c2" && stale == 0 {
			stale++
			return "stale-snapshot"
		}
		return a.SnapshotID
	}
	w := h.createRefactoring()
	// Run part of the way, then restart the controller on the same store.
	for i := 0; i < 15; i++ {
		if err := h.c.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	h.c = &Controller{Store: h.c.Store, Sessions: h.f, Root: h.c.Root, RunnerCommand: h.c.RunnerCommand, TurnGrace: h.c.TurnGrace}
	crew.c = h.c
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	// More passes change nothing.
	for i := 0; i < 5; i++ {
		if err := h.c.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	st := h.refactorState(w.ID)
	if len(st.Cycles) != 3 || st.passedCycles() != 3 {
		t.Fatalf("%d cycles, %d passed", len(st.Cycles), st.passedCycles())
	}
	atts := h.attempts(w.ID)
	var refused *Attempt
	for _, a := range atts {
		if a.Role == RolePeer && researchLabel(a) == RefactorReliability && refactorRef(a) == "c2" && a.ExecState == ExecFailed {
			refused = a
		}
	}
	if refused == nil || !strings.Contains(refused.Reason, "snapshot_id") {
		t.Fatal("a review of another snapshot was not refused")
	}
	for _, cy := range st.Cycles {
		if len(cy.Reviews) != 4 {
			t.Fatalf("cycle %d counted %d reviews", cy.N, len(cy.Reviews))
		}
		for _, id := range cy.Reviews {
			if id == refused.ID {
				t.Fatal("the refused review counted")
			}
		}
	}
	events, err := h.c.Store.View().Events(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	opened := 0
	for _, e := range events {
		if e.Kind == "cycle_opened" {
			opened++
		}
	}
	if opened != 3 {
		t.Fatalf("%d cycles opened", opened)
	}
}

// A retried review replaces the blocked one in its cycle; the cycle counts
// once.
func TestRefactoring_12_5_RetriedReviewCountsOnce(t *testing.T) {
	h, crew := newRefactorHarness(t)
	crew.reviewStatus = func(a *Attempt, label string, n int) string {
		if label == RefactorRegression && refactorRef(a) == "c1" && n == 1 {
			return "blocked"
		}
		return ""
	}
	w := h.createRefactoring()
	w = h.run(w.ID, 300)
	mustState(t, w, StateBlocked)
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{})
	if err != nil || next == nil || researchLabel(next) != RefactorRegression || refactorRef(next) != "c1" {
		t.Fatalf("retry %+v %v", next, err)
	}
	w = h.run(w.ID, 300)
	mustState(t, w, StateReady)
	st := h.refactorState(w.ID)
	if len(st.Cycles) != 3 || len(st.cycle(1).Reviews) != 4 {
		t.Fatalf("cycles %+v", st.Cycles)
	}
}
