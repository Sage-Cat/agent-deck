package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The verifier's runs of a refactoring workflow: the baseline on the
// original code, the checks of every cycle, the full suite and the device
// suite on the integrated commit. The verifier is the program, not an
// agent: it runs exactly the frozen plan's commands and writes receipts.
// The controller then classifies every check against the baseline by the
// identity of its failures, never by its name alone.

// verifyGate is the gate a verifier attempt runs.
func verifyGate(a *Attempt) string {
	switch a.Phase {
	case PhaseBaseline:
		return GateBaseline
	case PhaseFinalVerify:
		return GateFinal
	case PhaseDevice:
		return GateDevice
	}
	n, _ := refCycle(refactorRef(a))
	return cycleGate(n)
}

// refCycle reads the cycle and round of a ref "c<n>r<round>" or "c<n>".
func refCycle(ref string) (n, round int) {
	if _, err := fmt.Sscanf(ref, "c%dr%d", &n, &round); err == nil {
		return n, round
	}
	_, _ = fmt.Sscanf(ref, "c%d", &n)
	return n, 0
}

// startRefactorVerify starts the verifier on a frozen snapshot: the gate's
// checks of the newest frozen plan, with all their resources leased first.
func (c *Controller) startRefactorVerify(ctx context.Context, w *Workflow, t *Task, st *RefactorState, atts []*Attempt, a *Attempt) (bool, error) {
	_, plan, err := c.frozenPlan(st)
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "the frozen plan cannot be read: "+err.Error())
	}
	gate := verifyGate(a)
	if gate == GateDevice {
		// The device gate never runs without the user's approval of exactly
		// these commands and targets on exactly this tree.
		tree, err := TreeOf(ctx, w.RepoPath, a.CandidateCommit)
		if err != nil {
			return false, err
		}
		if !st.approved("device", deviceDigest(plan, st.UserChecks, tree)) {
			return true, c.blockAttempt(w, a, ExecWaitingInput, "the device tests need your approval: agent-deck workflow approve "+w.ID+" --gate device")
		}
	}
	profile := gateProfile(plan, st.UserChecks, gate)
	if len(profile.Checks) == 0 {
		return true, c.blockAttempt(w, a, ExecBlocked, "the frozen plan has no check for the "+gate+" gate")
	}
	names := gateResources(plan, profile, gate)
	err = c.Store.Update(func(tx *Tx) error {
		for _, r := range names {
			if err := tx.AcquireLease(r, w.ID, a.ID, "refactoring "+gate+" check"); err != nil {
				return err
			}
		}
		return nil
	})
	var held *LeaseHeldError
	if errors.As(err, &held) {
		return false, c.noteWaiting(a, "waiting for "+held.Error())
	} else if err != nil {
		return false, err
	}
	if err := EnsureDetachedWorktree(ctx, w.RepoPath, a.Workspace, a.CandidateCommit); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the verifier's checkout: "+err.Error())
	}
	if err := c.containerize(ctx, &profile, plan, a.Workspace); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the containers: "+err.Error())
	}
	man, err := BuildManifest(ctx, w.RepoPath, w.RepoIdentity, a.BaseCommit, a.CandidateCommit, t.SpecDigest, w.ProfileDigest,
		planInputs(st.plan(), plan))
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "pinning the snapshot: "+err.Error())
	}
	snap, err := man.ID()
	if err != nil {
		return false, err
	}
	if a.SnapshotID != "" && a.SnapshotID != snap {
		return true, c.blockAttempt(w, a, ExecBlocked, "the snapshot changed since the step was planned (a pinned input changed); retry plans it again")
	}
	a.SnapshotID = snap
	spec := CheckRunSpec{WorkflowID: w.ID, TaskID: t.ID, AttemptID: a.ID, SnapshotID: snap, Phase: "verify",
		Worktree: a.Workspace, Candidate: a.CandidateCommit, Artifacts: a.ArtifactsDir, Profile: profile, Manifest: man}
	if gate == GateDevice {
		spec.Restore, spec.Leave = deviceEnd(plan)
	}
	if err := os.MkdirAll(a.ArtifactsDir, 0o755); err != nil {
		return false, fmt.Errorf("creating artifacts dir: %w", err)
	}
	if err := writeJSONFile(filepath.Join(a.ArtifactsDir, "snapshot.json"), man); err != nil {
		return false, err
	}
	specPath := filepath.Join(a.ArtifactsDir, SpecFile)
	if err := writeJSONFile(specPath, spec); err != nil {
		return false, err
	}
	if err := c.Store.Update(func(tx *Tx) error { return tx.UpdateAttempt(a) }); err != nil {
		return false, err
	}
	parent, group := c.refactorPlacement(ctx, w, atts)
	return c.dispatch(ctx, w, a, LaunchSpec{Path: a.Workspace, Command: c.RunnerCommand(specPath), Parent: parent, Group: group})
}

// containerize completes the containers of a gate's docker checks: the
// runtime, and the repository's git directory and the plan's inputs
// mounted read only, so git and the pinned inputs work inside.
func (c *Controller) containerize(ctx context.Context, profile *Profile, plan TestPlan, ws string) error {
	runtime := c.ContainerRuntime
	if runtime == "" {
		runtime = "docker"
	}
	var ro []string
	for _, ch := range profile.Checks {
		if ch.Container == nil {
			continue
		}
		if ro == nil {
			common, err := gitCmd(ctx, ws, "rev-parse", "--path-format=absolute", "--git-common-dir")
			if err != nil {
				return fmt.Errorf("finding the repository's git directory: %w", err)
			}
			ro = append(ro, common)
			for _, in := range plan.Inputs {
				ro = append(ro, in.Path)
			}
		}
		ch.Container.Runtime, ch.Container.ReadOnly = runtime, ro
	}
	return nil
}

// readReceipts reads the receipts a verified summary names, by check.
func readReceipts(dir string, sum VerificationSummary) (map[string][]Receipt, error) {
	out := map[string][]Receipt{}
	for _, ch := range sum.Checks {
		for _, r := range ch.Runs {
			b, err := os.ReadFile(filepath.Join(dir, r.Receipt))
			if err != nil {
				return nil, fmt.Errorf("receipt %s: %w", r.Receipt, err)
			}
			var rc Receipt
			if err := json.Unmarshal(b, &rc); err != nil {
				return nil, fmt.Errorf("receipt %s: %w", r.Receipt, err)
			}
			if rc.Kind == "check" {
				out[ch.Name] = append(out[ch.Name], rc)
			}
		}
	}
	return out, nil
}

// gateVerdict is the result of one gate run.
type gateVerdict struct {
	Checks  []GateCheck
	Verdict string // pass, fail, inconclusive, waiting_input
	Reason  string
	// Unexpected are a baseline's failures the plan did not expect.
	Unexpected []CaseFailure
	Known      bool // a known baseline failure was accepted
}

// mergeCases joins the cases of a series' runs: a case failed when any run
// failed it.
func mergeCases(runs []Receipt) ([]CaseResult, string, string) {
	byID := map[string]CaseResult{}
	sig, casesErr := "", ""
	for _, r := range runs {
		if r.Signature != "" && sig == "" {
			sig = r.Signature
		}
		if r.CasesError != "" {
			casesErr = r.CasesError
		}
		for _, cr := range r.Cases {
			old, seen := byID[cr.ID]
			if !seen || (old.Outcome != CaseFail && cr.Outcome == CaseFail) || (old.Outcome == CaseSkip && cr.Outcome == CasePass) {
				byID[cr.ID] = cr
			}
		}
	}
	out := make([]CaseResult, 0, len(byID))
	for _, cr := range byID {
		out = append(out, cr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, sig, casesErr
}

func executed(cases []CaseResult) int {
	n := 0
	for _, c := range cases {
		if c.Outcome != CaseSkip {
			n++
		}
	}
	return n
}

// runFailures are the distinct failures of a check's runs: each failing
// case with each signature it failed with, and a failed run none of whose
// cases failed under its whole signature. Every one counts, so a failure
// known from the baseline never hides another in a later run.
func runFailures(check string, runs []Receipt) []CaseFailure {
	var out []CaseFailure
	seen := map[CaseFailure]bool{}
	add := func(f CaseFailure) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, r := range runs {
		for _, cr := range r.Cases {
			if cr.Outcome == CaseFail {
				add(CaseFailure{Check: check, Case: cr.ID, Signature: cr.Signature})
			}
		}
		if r.Outcome == OutcomeFail && (r.CasesError != "" || !hasFailure(r.Cases)) {
			add(CaseFailure{Check: check, Signature: r.Signature})
		}
	}
	return out
}

// series is what a check's runs show together under its pass rule, once
// each run was judged by itself.
type series struct {
	CheckOutcome
	// noVerdict names a run that ended without judging the product (a
	// timeout, a lost link), unread one that exited 0 without showing
	// its cases, lost the cases that passed on the baseline and did not run.
	noVerdict, unread string
	lost              []string
}

// judgeSeries applies a check's pass rule to its runs. A run passes when it
// exited 0 and its own cases show it: no failing case, whatever swallowed
// the suite's status (a pipe, "|| true"), enough cases, and every case that
// passed on the baseline in each of its runs. What another run of the
// series shows does not count for it. A case only some baseline runs showed
// must pass in one run of the series at least.
func judgeSeries(pc PlanCheck, o CheckOutcome, runs []Receipt, baseline GateCheck) series {
	s := series{CheckOutcome: o}
	if len(runs) == 0 {
		return s
	}
	s.Passed = 0
	bad, lost := 0, map[string]bool{}
	lose := func(ids []string) {
		for _, id := range ids {
			if !lost[id] {
				lost[id] = true
				s.lost = append(s.lost, id)
			}
		}
	}
	for _, r := range runs {
		if r.Outcome != OutcomePass && r.Outcome != OutcomeFail {
			s.noVerdict = firstNonEmpty(s.noVerdict, fmt.Sprintf("run %d gave no product verdict (%s)", r.Run, r.Outcome))
			continue
		}
		missing := lostCases(pc, baseline, r.Cases)
		if r.Outcome == OutcomeFail && executed(r.Cases) == 0 {
			missing = nil // a crash before any case is judged as the failure it is
		}
		lose(missing)
		switch {
		case r.Outcome == OutcomeFail || hasFailure(r.Cases):
			bad++
		case pc.Cases != "" && (r.CasesError != "" || executed(r.Cases) < minCases(pc)):
			bad++
			s.unread = firstNonEmpty(s.unread, fmt.Sprintf("run %d executed %d case(s), needs at least %d%s",
				r.Run, executed(r.Cases), minCases(pc), noteSuffix(r.CasesError)))
		case len(missing) > 0:
			bad++
		default:
			s.Passed++
		}
	}
	required := max(o.Required, 1)
	switch {
	case s.Passed >= required:
		s.Outcome = OutcomePass
	case bad == 0 || (s.noVerdict != "" && len(runs)-bad >= required):
		if s.Outcome != OutcomeTimeout {
			s.Outcome = OutcomeInfra // the rule could still have passed
		}
	default:
		s.Outcome = OutcomeFail
	}
	ran, passed := map[string]bool{}, map[string]bool{}
	for _, r := range runs {
		for _, cr := range r.Cases {
			ran[cr.ID] = ran[cr.ID] || cr.Outcome != CaseSkip
			passed[cr.ID] = passed[cr.ID] || cr.Outcome == CasePass
		}
	}
	for _, cr := range baseline.Cases {
		if pc.Cases == "" || cr.Outcome != CasePass || passed[cr.ID] || !contains(baseline.Unsteady, cr.ID) {
			continue
		}
		switch {
		case s.noVerdict != "":
			if s.Outcome == OutcomePass {
				s.Outcome = OutcomeInfra // that run could have shown it
			}
		case s.Outcome == OutcomePass || s.Outcome == OutcomeFail:
			s.Outcome = OutcomeFail
			if !ran[cr.ID] {
				lose([]string{cr.ID})
			}
		}
	}
	return s
}

// unsteadyCases are the cases that ran in some of the judged runs only, or
// in none of them (a hung run showed them). A run that shows no case at all
// (it crashed, or left no report) says nothing about them.
func unsteadyCases(runs []Receipt) []string {
	judged, ran := 0, map[string]int{}
	for _, r := range runs {
		for _, cr := range r.Cases {
			if cr.Outcome != CaseSkip {
				ran[cr.ID] += 0
			}
		}
		if (r.Outcome != OutcomePass && r.Outcome != OutcomeFail) || r.CasesError != "" || executed(r.Cases) == 0 {
			continue
		}
		judged++
		here := map[string]bool{}
		for _, cr := range r.Cases {
			if cr.Outcome != CaseSkip && !here[cr.ID] {
				here[cr.ID] = true
				ran[cr.ID]++
			}
		}
	}
	var out []string
	for id, n := range ran {
		if n < judged {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// lostCases are the cases that passed in every run of the baseline and did
// not run.
func lostCases(pc PlanCheck, baseline GateCheck, cases []CaseResult) []string {
	if pc.Cases == "" {
		return nil
	}
	ran := map[string]bool{}
	for _, cr := range cases {
		ran[cr.ID] = ran[cr.ID] || cr.Outcome != CaseSkip
	}
	var lost []string
	for _, cr := range baseline.Cases {
		if cr.Outcome == CasePass && !ran[cr.ID] && !contains(baseline.Unsteady, cr.ID) {
			lost = append(lost, cr.ID)
		}
	}
	return lost
}

// minCases is how many cases a check with a case list must execute.
func minCases(pc PlanCheck) int {
	if pc.Cases == "" {
		return 0
	}
	return max(pc.MinCases, 1)
}

// classifyGate judges one verifier run of a gate against the plan and, for
// every gate after it, the baseline. Each check is one of: passed,
// regression, known_baseline_failure (the same case with the same failure
// signature failed on the baseline and the user approved it, and nothing
// else got worse), flaky (passed under its pass rule with failed runs),
// inconclusive (no product verdict, too few cases, no build identity),
// infrastructure_failure, blocked (a preflight). A check of the plan that
// did not run is never a pass.
func classifyGate(gate string, checks []PlanCheck, base *Baseline, sum VerificationSummary, receipts map[string][]Receipt, candidate string) gateVerdict {
	v := gateVerdict{Verdict: VerdictPass}
	outcomes := map[string]CheckOutcome{}
	for _, o := range sum.Checks {
		outcomes[o.Name] = o
	}
	var baseChecks map[string]GateCheck
	if base != nil {
		baseChecks = map[string]GateCheck{}
		for _, g := range base.Checks {
			baseChecks[g.Name] = g
		}
	}
	exception := map[CaseFailure]bool{}
	if base != nil {
		for _, e := range base.Exceptions {
			exception[e] = true
		}
	}
	var notes []string
	unshown := false // a device did not show that it runs the candidate
	for _, pc := range checks {
		g := GateCheck{Name: pc.Name, Environment: checkEnvironment(pc)}
		o, ran := outcomes[pc.Name]
		runs := receipts[pc.Name]
		s := judgeSeries(pc, o, runs, baseChecks[pc.Name])
		var casesErr string
		g.Cases, g.Signature, casesErr = mergeCases(runs)
		g.Executed = executed(g.Cases)
		g.Outcome = s.Outcome
		switch {
		case !ran:
			g.Class, g.Note = ClassInconclusive, "did not run: "+orDash(sum.Reason)
		case o.Outcome == OutcomePreflight:
			g.Class, g.Note = ClassBlocked, o.Reason
		case s.Outcome == OutcomeInfra || s.Outcome == OutcomeTimeout:
			g.Class, g.Note = ClassInfra, "no product verdict ("+s.Outcome+")"
		case gate == GateBaseline:
			classifyBaseline(&g, pc, s, runs, &v)
		case pc.Identity:
			classifyIdentity(&g, s, runs, candidate)
		case gate == GateDevice && s.Outcome != OutcomePass && s.noVerdict != "":
			// Whatever the other runs found, this one left the device in a
			// state nobody knows.
			g.Class, g.Note = ClassInfra, s.noVerdict
			var failed []string
			for _, f := range runFailures(pc.Name, runs) {
				failed = append(failed, firstNonEmpty(f.Case, "a whole run"))
			}
			if len(failed) > 0 {
				g.Note += "; failed next to it: " + strings.Join(limitList(failed, 8), ", ")
			}
		default:
			classifyCandidate(&g, pc, s, casesErr, baseChecks, exception, runs)
		}
		if g.Class == ClassKnown {
			v.Known = true
		}
		if pc.Identity && ran && g.Class != ClassPassed && g.Class != ClassBlocked {
			unshown = true
		}
		v.Checks = append(v.Checks, g)
	}
	rank := map[string]int{ClassRegression: 4, ClassBlocked: 3, ClassInfra: 2, ClassInconclusive: 2}
	worst := 0
	for _, g := range v.Checks {
		if rank[g.Class] > worst {
			worst = rank[g.Class]
		}
		if rank[g.Class] > 0 {
			notes = append(notes, g.Name+": "+g.Class+noteSuffix(g.Note))
		}
	}
	switch worst {
	case 4:
		v.Verdict = VerdictFail
	case 3:
		v.Verdict = VerdictWaitInput
	case 2:
		v.Verdict = VerdictInconclusive
	}
	if gate == GateBaseline && worst < 2 && len(v.Unexpected) > 0 {
		notes = append(notes, fmt.Sprintf("%d failure(s) on the original code the plan did not expect", len(v.Unexpected)))
	}
	if unshown {
		// What the suite found, a failure too, says nothing about the
		// candidate: the device may run another build.
		v.Verdict = VerdictInconclusive
	}
	if sum.Verdict == VerdictInconclusive {
		// The verifier voided the run (the checkout changed, a check left
		// processes behind, no product verdict): no check's result counts,
		// whatever its exit code said.
		v.Verdict = VerdictInconclusive
		notes = append([]string{"the verifier voided the run: " + orDash(sum.Reason)}, notes...)
	}
	v.Reason = strings.Join(notes, "; ")
	return v
}

func noteSuffix(n string) string {
	if n == "" {
		return ""
	}
	return " (" + n + ")"
}

// classifyBaseline judges a check on the original code: a failure the plan
// did not expect is recorded, case by case, for the user to approve or
// reject; a series with a run that executed no case, or gave no verdict
// next to a failed one, is no baseline.
func classifyBaseline(g *GateCheck, pc PlanCheck, s series, runs []Receipt, v *gateVerdict) {
	expect := pc.ExpectOnBase
	if expect == "" {
		expect = "pass"
	}
	switch {
	case s.Outcome == OutcomePass:
		g.Class = ClassPassed
		if expect == "fail" {
			g.Note = "the test of an intended change passes on the original code: it may not detect the change"
		}
	case s.unread != "":
		g.Class, g.Note = ClassInconclusive, s.unread
	case s.noVerdict != "":
		g.Class, g.Note = ClassInfra, s.noVerdict
	case expect != "pass":
		g.Class, g.Note = ClassPassed, "fails on the original code as the plan expects"
	default:
		g.Class = ClassBaseFailure
		v.Unexpected = append(v.Unexpected, seriesFailures(*g, runs)...)
		g.Note = "fails on the original code"
	}
	if g.Unsteady = unsteadyCases(runs); len(g.Unsteady) > 0 {
		note := "not every run showed " + strings.Join(limitList(g.Unsteady, 8), ", ")
		if g.Note != "" {
			note = g.Note + "; " + note
		}
		g.Note = note
	}
}

// seriesFailures are a failed series' failures, at least one.
func seriesFailures(g GateCheck, runs []Receipt) []CaseFailure {
	if fs := runFailures(g.Name, runs); len(fs) > 0 {
		return fs
	}
	return []CaseFailure{{Check: g.Name, Signature: g.Signature}}
}

// classifyIdentity judges a target's identity command: only the candidate
// named on its output passes. Anything else is no product failure but a
// suite that ran on an unknown build.
func classifyIdentity(g *GateCheck, s series, runs []Receipt, candidate string) {
	if s.Outcome != OutcomePass {
		g.Class, g.Note = ClassInconclusive, "the identity command failed: the device may not run the candidate"
		return
	}
	if why := reportedBuild(runs, candidate); why != "" {
		g.Class, g.Note = ClassInconclusive, why+": the device may not run the candidate"
		return
	}
	g.Class = ClassPassed
}

// classifyCandidate judges a check on a candidate against the baseline.
func classifyCandidate(g *GateCheck, pc PlanCheck, s series, casesErr string, baseChecks map[string]GateCheck,
	exception map[CaseFailure]bool, runs []Receipt) {
	if s.Outcome == OutcomePass {
		g.Class = ClassPassed
		if n := len(nonPreflight(s.Runs)); s.Passed < n {
			g.Class, g.Note = ClassFlaky, fmt.Sprintf("passed %d of %d runs under its pass rule %s", s.Passed, n, s.PassRule)
		}
		return
	}
	if len(s.lost) > 0 {
		// A case that passed on the original code and no longer runs is
		// lost coverage, whatever the exit code says.
		g.Class, g.Note = ClassRegression, "cases that passed on the baseline no longer run: "+strings.Join(limitList(s.lost, 8), ", ")+noteSuffix(casesErr)
		return
	}
	if pc.Cases != "" && (s.unread != "" || g.Executed < minCases(pc)) {
		g.Class, g.Note = ClassInconclusive, firstNonEmpty(s.unread, fmt.Sprintf("executed %d case(s), needs at least %d%s", g.Executed, minCases(pc), noteSuffix(casesErr)))
		if bc, ok := baseChecks[pc.Name]; ok && bc.Executed > 0 {
			g.Class = ClassRegression
		}
		return
	}
	if bc, ok := baseChecks[pc.Name]; ok && bc.Environment != g.Environment {
		// A known failure is known where it was seen: in another image the
		// same failure may have another cause.
		g.Class, g.Note = ClassRegression, fmt.Sprintf("failed in the environment %s, not %s where the baseline ran: its approved failures do not apply", orDash(g.Environment), orDash(bc.Environment))
		return
	}
	// A failure is known only when every failure of every run is one the
	// user approved on the baseline, with the same signature.
	var news []string
	for _, f := range seriesFailures(*g, runs) {
		if !exception[f] {
			news = append(news, firstNonEmpty(f.Case, "the whole run"))
		}
	}
	switch {
	case len(news) > 0 && casesErr != "":
		g.Class, g.Note = ClassRegression, "failed, and its cases could not be read: "+casesErr
	case len(news) > 0:
		g.Class, g.Note = ClassRegression, "new failures: "+strings.Join(limitList(news, 8), ", ")
	case s.noVerdict != "":
		// A hang next to a known failure is not known.
		g.Class, g.Note = ClassInfra, s.noVerdict
	default:
		g.Class, g.Note = ClassKnown, "only failures approved on the baseline, with the same signatures"
	}
}

func hasFailure(cases []CaseResult) bool {
	for _, c := range cases {
		if c.Outcome == CaseFail {
			return true
		}
	}
	return false
}

func nonPreflight(runs []RunRef) []RunRef {
	var out []RunRef
	for _, r := range runs {
		if r.Run > 0 {
			out = append(out, r)
		}
	}
	return out
}

// BuildMarker starts the line on which a target's identity command prints
// the build the device reports: RUNNING_BUILD=<commit id, 12 characters or
// more>.
const BuildMarker = "RUNNING_BUILD="

// reportedBuild checks the builds an identity command's runs report: every run
// prints at least one RUNNING_BUILD= line, and every such line names the
// candidate (12 characters of it at least). The candidate named anywhere
// else in the output proves nothing. It returns why not, or "".
func reportedBuild(runs []Receipt, candidate string) string {
	if len(runs) == 0 {
		return "no run reported the build"
	}
	want := strings.ToLower(candidate)
	for _, r := range runs {
		b, err := os.ReadFile(r.StdoutPath)
		if err != nil {
			return fmt.Sprintf("run %d: reading its output: %v", r.Run, err)
		}
		seen := 0
		for _, line := range strings.Split(string(b), "\n") {
			got, ok := strings.CutPrefix(strings.TrimSpace(line), BuildMarker)
			if !ok {
				continue
			}
			seen++
			got = strings.ToLower(strings.TrimSpace(got))
			if len(got) < 12 || !strings.HasPrefix(want, got) {
				return fmt.Sprintf("run %d reports %s%s, not the candidate %s", r.Run, BuildMarker, got, short(candidate))
			}
		}
		if seen == 0 {
			return fmt.Sprintf("run %d printed no %s line", r.Run, BuildMarker)
		}
	}
	return ""
}

func limitList(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return append(append([]string{}, s[:n]...), fmt.Sprintf("and %d more", len(s)-n))
}

// observeRefactorVerify reads the verifier's summary once it is written,
// checks every receipt against its hash and its snapshot, classifies the
// gate and records the result with the attempt in one transaction. Leases
// stay held when processes outlived a check or the verifier ended without
// a summary: nothing then proves the devices are free.
func (c *Controller) observeRefactorVerify(ctx context.Context, w *Workflow, t *Task, st *RefactorState, a *Attempt) (bool, error) {
	if a.SessionID == "" {
		return false, nil
	}
	sumPath := filepath.Join(a.ArtifactsDir, SummaryFile)
	sum, err := ReadVerificationSummary(sumPath, a)
	if errors.Is(err, ErrNoReport) {
		info, ierr := c.Sessions.Info(ctx, a.SessionID)
		if ierr != nil {
			return false, ierr
		}
		if !sessionEnded(info) {
			return false, nil
		}
		if sum, err = ReadVerificationSummary(sumPath, a); errors.Is(err, ErrNoReport) {
			return true, c.blockAttempt(w, a, ExecBlocked, "the verifier ended without a summary; its resources stay leased until you check them and release-lease")
		}
	}
	if err == nil {
		err = verifyReceipts(a.ArtifactsDir, sum)
	}
	var receipts map[string][]Receipt
	if err == nil {
		receipts, err = readReceipts(a.ArtifactsDir, sum)
	}
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "invalid verification evidence: "+err.Error())
	}
	_, plan, perr := c.frozenPlan(st)
	if perr != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "the frozen plan cannot be read: "+perr.Error())
	}
	gate := verifyGate(a)
	var base *Baseline
	if gate != GateBaseline {
		base = st.Baseline
	}
	v := classifyGate(gate, gateChecks(plan, st.UserChecks, gate), base, sum, receipts, a.CandidateCommit)
	if err := writeJSONFile(filepath.Join(a.ArtifactsDir, "classification.json"), v); err != nil {
		return false, err
	}
	return true, c.Store.Update(func(tx *Tx) error {
		for _, ch := range sum.Checks {
			for _, r := range ch.Runs {
				if err := tx.InsertReceipt(ReceiptRow{AttemptID: a.ID, SnapshotID: a.SnapshotID, CheckName: ch.Name, RunIndex: r.Run,
					Outcome: r.Outcome, ExitCode: r.ExitCode, ReceiptPath: filepath.Join(a.ArtifactsDir, r.Receipt), ReceiptSHA256: r.ReceiptSHA256}); err != nil {
					return err
				}
			}
		}
		a.FinishedAt = c.now()
		switch {
		case len(sum.Survivors) > 0:
			a.ExecState, a.Verdict, a.Reason = ExecBlocked, AccInconclusive, sum.Reason+"; check the processes, then release-lease"
		case gate == GateDevice && len(sum.Unsettled) > 0:
			a.ExecState, a.Verdict, a.Reason = ExecBlocked, AccInconclusive, "nothing shows the devices back in their agreed state ("+
				strings.Join(sum.Unsettled, ", ")+noteSuffix(firstNonEmpty(sum.Reason, v.Reason))+
				"): check them, release each with `agent-deck workflow release-lease <resource>`, then retry"
		case gate == GateDevice && deviceStateUnknown(plan, sum, v):
			// A device command that ended without a verdict (a lost link, a
			// timeout, a voided run) may have left the device in any state:
			// it stays leased until the user has looked at it.
			a.ExecState, a.Verdict, a.Reason = ExecBlocked, AccInconclusive, "the device suite ended without a product verdict ("+
				v.Reason+"); the devices' state is unknown: check them, release each with `agent-deck workflow release-lease <resource>`, then retry"
		default:
			if err := releaseLeases(tx, a.ID); err != nil {
				return err
			}
			switch {
			case sum.Verdict == VerdictWaitInput || v.Verdict == VerdictWaitInput:
				a.ExecState, a.Verdict, a.Reason = ExecWaitingInput, AccInconclusive, firstNonEmpty(sum.Reason, v.Reason)+"; make the resources usable, then retry"
			case v.Verdict == VerdictInconclusive:
				a.ExecState, a.Verdict, a.Reason = ExecBlocked, AccInconclusive, "no trustworthy result: "+v.Reason+"; retry runs the gate again"
			case v.Verdict == VerdictFail:
				a.ExecState, a.Verdict, a.Reason = ExecFinished, AccNeedsChanges, v.Reason
			default:
				a.ExecState, a.Verdict, a.Reason = ExecFinished, AccAccepted, v.Reason
			}
		}
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		fresh, err := tx.RefactorState(w.ID)
		if err != nil {
			return err
		}
		recordGate(fresh, a, gate, v)
		if err := tx.UpdateRefactorState(fresh); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "gate_"+gate, map[string]any{"verdict": v.Verdict, "reason": v.Reason, "snapshot": a.SnapshotID,
			"commit": a.CandidateCommit})
	})
}

// devicesSettled reports whether the summary of a stopped verifier shows
// the devices of its suite in their agreed state. Every other gate reaches
// no device.
func (c *Controller) devicesSettled(a *Attempt, sum VerificationSummary) bool {
	if a.Phase != PhaseDevice {
		return true
	}
	st, err := c.Store.View().RefactorState(a.WorkflowID)
	if err != nil {
		return false
	}
	_, plan, err := c.frozenPlan(st)
	if err != nil || verifyReceipts(a.ArtifactsDir, sum) != nil {
		return false
	}
	receipts, err := readReceipts(a.ArtifactsDir, sum)
	if err != nil {
		return false
	}
	return !deviceStateUnknown(plan, sum, classifyGate(GateDevice, gateChecks(plan, st.UserChecks, GateDevice), st.Baseline, sum, receipts, a.CandidateCommit))
}

// deviceStateUnknown reports whether a device gate run ended without a
// product verdict (the verifier voided it, or a check got none) or a
// device that keeps the candidate was not shown to run it.
func deviceStateUnknown(plan TestPlan, sum VerificationSummary, v gateVerdict) bool {
	if sum.Verdict == VerdictInconclusive {
		return true
	}
	ran := map[string]bool{}
	for _, o := range sum.Checks {
		ran[o.Name] = true
	}
	keeps := map[string]bool{}
	for _, t := range plan.Hardware.Targets {
		keeps[identityCheck(t)] = len(t.Restore) == 0
	}
	for _, g := range v.Checks {
		if g.Class == ClassInfra || (keeps[g.Name] && ran[g.Name] && g.Class != ClassPassed) {
			return true
		}
	}
	return false
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// recordGate keeps a gate's classified checks in the program's record.
func recordGate(st *RefactorState, a *Attempt, gate string, v gateVerdict) {
	switch gate {
	case GateBaseline:
		v.Unexpected = append([]CaseFailure{}, v.Unexpected...)
		st.Baseline = &Baseline{PlanVersion: len(st.Plans), AttemptID: a.ID, SnapshotID: a.SnapshotID, Commit: a.CandidateCommit,
			Checks: v.Checks, Unexpected: v.Unexpected, State: "recorded"}
	case GateFinal, GateDevice:
		if in := st.integration(); in != nil && in.Commit == a.CandidateCommit {
			if gate == GateFinal {
				in.DockerChecks = v.Checks
			} else {
				in.DeviceChecks = v.Checks
			}
		}
	default:
		if cy := st.current(); cy != nil {
			cy.Checks = v.Checks
		}
	}
}
