package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// writingCrew plays every agent of a writing workflow on the synthetic
// example in testdata/writing/example: a results fragment with an
// overclaimed, an underclaimed and an unsupported claim.
type writingCrew struct {
	t  *testing.T
	c  *Controller
	ex string // the example directory
	// findings each reviewer reports, by the label in its session title.
	findings map[string][]WritingFinding
	// stuck makes the agent with this label (or "lead/<phase>") misbehave:
	// "garbage" (a report that is not JSON), "silent" (nothing), "blocked"
	// (it reports it cannot go on); stuckRuns limits how many runs.
	stuck     map[string]string
	stuckRuns map[string]int
	// verdicts the validator gives, one per run; the last one repeats.
	verdicts []ValidationReport
	// skipDecision makes this many integrations leave one item undecided.
	skipDecision int
	// raiseClaim makes the draft raise C3 to verified in the registers.
	raiseClaim bool
	// keepText makes integrations decide without changing the text.
	keepText bool
	// incomplete makes the reviewer with this label report it could not
	// check everything.
	incomplete string
	// manuscript is the path of the manuscript; empty: paper.md.
	manuscript string
	// draftRegs changes the registers with the draft.
	draftRegs func(*Registers)
	// decide changes the decisions of the first integration.
	decide func([]Decision) []Decision
	// weakenRules makes integrations turn rule R1 soft.
	weakenRules bool
	// rules is what the intake writes as the rules; empty: the example's.
	rules string
	// after runs once after the agent of this "<role>/<phase>" wrote its
	// report: what the user does meanwhile.
	after map[string]func(a *Attempt)
	// inTurn keeps the agent of this "<role>/<phase>" in its turn after
	// its report.
	inTurn      map[string]bool
	validations int
	seen        []string // "<role>/<phase>" in the order the agents ran
}

func newWritingHarness(t *testing.T) (*harness, *writingCrew) {
	t.Helper()
	h := newHarness(t)
	ex, err := filepath.Abs(filepath.Join("testdata", "writing", "example"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"paper.md", "results.csv"} {
		b, err := os.ReadFile(filepath.Join(ex, f))
		if err != nil {
			t.Fatal(err)
		}
		writeT(t, filepath.Join(h.repo, f), string(b))
	}
	writeT(t, filepath.Join(h.repo, "rules.md"), "R1 (hard): no first person plural.\nR2 (soft): write edge caching without a hyphen.\n")
	gitT(t, h.repo, "add", ".")
	gitT(t, h.repo, "commit", "-q", "-m", "results fragment")
	crew := &writingCrew{t: t, c: h.c, ex: ex, stuck: map[string]string{}, stuckRuns: map[string]int{}, after: map[string]func(*Attempt){},
		inTurn: map[string]bool{},
		findings: map[string][]WritingFinding{
			"astra": {{ID: "F1", Location: "paper.md:7", Category: "novelty", Severity: SeverityMajor, ClaimID: "C3",
				Evidence: "no source in the registers", Explanation: "the novelty claim has no source", ProposedChange: "drop it", Confidence: "high"}},
			"sol": {
				{ID: "F1", Location: "paper.md:5", Category: "overclaim", Severity: SeverityCritical, ClaimID: "C1",
					Evidence: "results.csv:2-13: median 120 -> 98 ms", Explanation: "'always eliminates' goes beyond an 18% reduction in 12 runs",
					ProposedChange: "state the 18% reduction and its conditions", Confidence: "high"},
				{ID: "F2", Location: "paper.md:6", Category: "underclaim", Severity: SeverityMajor, ClaimID: "C2",
					Evidence: "results.csv:2-13: median 100 -> 209", Explanation: "a 2.1-fold gain is hedged as 'might perhaps slightly'",
					ProposedChange: "state the 2.1-fold gain", Confidence: "high"},
			},
			"sonnet": {{ID: "F1", Location: "paper.md:5", Category: "rule", Severity: SeverityMajor, RuleID: "R1",
				Evidence: "'Our method'", Explanation: "first person plural breaks R1", ProposedChange: "rephrase", Confidence: "high"}},
		},
		verdicts: []ValidationReport{{Verdict: "pass", Summary: "every claim matches its source"}}}
	h.f.agent = crew.act
	return h, crew
}

func (h *harness) createWriting(o CreateOptions) (*Workflow, error) {
	h.t.Helper()
	if o.Repo == "" {
		o.Repo = h.repo
	}
	if o.Kind == "" {
		o.Kind = KindWriting
	}
	if o.TargetRef == "" {
		o.TargetRef = "paper.md"
	}
	if o.Goal == "" {
		o.Goal = "edit the results so every claim is as strong as its evidence"
	}
	if o.Accounts == nil {
		o.Accounts = map[string]string{"opus": "home", "sonnet": "work"}
	}
	return h.c.Create(context.Background(), o)
}

func (h *harness) mustCreateWriting() *Workflow {
	h.t.Helper()
	w, err := h.createWriting(CreateOptions{Rules: "rules.md", Materials: []string{"results.csv"}})
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

func (r *writingCrew) copy(from, to string) {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.ex, from))
	if err != nil {
		r.t.Fatal(err)
	}
	writeT(r.t, to, string(b))
}

func (r *writingCrew) readRegisters(w *Workflow) Registers {
	r.t.Helper()
	var regs Registers
	if err := readJSONLoose(filepath.Join(r.c.writingDir(w), WritingRegistersFile), &regs); err != nil {
		r.t.Fatal(err)
	}
	return regs
}

func (r *writingCrew) writeRegisters(w *Workflow, regs Registers) {
	r.t.Helper()
	b, err := json.Marshal(regs)
	if err != nil {
		r.t.Fatal(err)
	}
	writeT(r.t, filepath.Join(r.c.writingDir(w), WritingRegistersFile), string(b))
}

func (r *writingCrew) text() string {
	if r.manuscript != "" {
		return r.manuscript
	}
	return "paper.md"
}

func (r *writingCrew) commit(a *Attempt, msg string) string {
	r.t.Helper()
	gitT(r.t, a.Workspace, "add", r.text())
	if out := gitT(r.t, a.Workspace, "status", "--porcelain"); out != "" {
		gitT(r.t, a.Workspace, "commit", "-q", "-m", msg)
	}
	return strings.TrimSpace(gitT(r.t, a.Workspace, "rev-parse", "HEAD"))
}

// misbehaves applies the stuck knob of key, and reports whether it did;
// blocked writes the agent's report saying it cannot go on.
func (r *writingCrew) misbehaves(key, report string, blocked func()) bool {
	how := r.stuck[key]
	if n, limited := r.stuckRuns[key]; limited {
		if n <= 0 {
			how = ""
		}
		r.stuckRuns[key] = n - 1
	}
	switch how {
	case "garbage":
		writeT(r.t, report, "{")
	case "silent":
	case "blocked":
		blocked()
	default:
		return false
	}
	return true
}

func (r *writingCrew) act(f *fakeSessions, s *fakeSession) {
	t := r.t
	a := attemptForSession(t, r.c, s)
	w := &Workflow{ID: a.WorkflowID, BaseCommit: a.BaseCommit}
	key := string(a.Role) + "/" + string(a.Phase)
	r.seen = append(r.seen, key)
	report := filepath.Join(a.ArtifactsDir, ReportFile)
	defer func() {
		if !r.inTurn[key] {
			s.info.Status = "waiting"
		}
		if fn := r.after[key]; fn != nil {
			delete(r.after, key)
			fn(a)
		}
	}()
	head := func(typ, status string) map[string]any {
		return map[string]any{"schema_version": 1, "report_type": typ, "workflow_id": a.WorkflowID, "attempt_id": a.ID,
			"status": status, "summary": typ + " " + status}
	}
	write := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		writeT(t, report, string(b))
	}
	typ := map[Phase]string{PhaseIntake: "intake", PhaseEvidence: "evidence", PhaseDraft: "draft", PhaseReview: "writing_review",
		PhaseIntegrate: "integration", PhaseValidate: "validation"}[a.Phase]
	blocked := func() { write(head(typ, "blocked")) }
	switch {
	case a.Role == RoleLead && a.Phase == PhaseIntake:
		if r.misbehaves("lead/intake", report, blocked) {
			return
		}
		writeT(t, filepath.Join(r.c.writingDir(w), WritingBriefFile),
			`{"doc_type":"article section","language":"en","audience":"networking researchers","topic":"edge caching","aim":"results","size":"one paragraph","mode":"edit"}`)
		if r.rules != "" {
			writeT(t, filepath.Join(r.c.writingDir(w), WritingRulesFile), r.rules)
		} else {
			r.copy("rules.json", filepath.Join(r.c.writingDir(w), WritingRulesFile))
		}
		rep := head("intake", "done")
		rep["missing"] = []string{}
		write(rep)
	case a.Role == RoleEvidence:
		if r.misbehaves("evidence", report, blocked) {
			return
		}
		r.copy("registers.json", filepath.Join(a.ArtifactsDir, WritingRegistersFile))
		write(head("evidence", "done"))
	case a.Role == RoleLead && a.Phase == PhaseDraft:
		text, err := os.ReadFile(filepath.Join(a.Workspace, r.text()))
		if err != nil {
			t.Fatal(err)
		}
		writeT(t, filepath.Join(a.Workspace, r.text()),
			strings.Replace(string(text), "# Edge caching for sensor networks\n", "# Edge caching for sensor networks: results\n", 1))
		if r.raiseClaim {
			regs := r.readRegisters(w)
			regs.Claims[2].Status = ClaimVerified
			regs.Claims[2].Evidence = []ClaimEvidence{{SourceID: "S1", Locator: "results.csv:1", Supports: "full"}}
			r.writeRegisters(w, regs)
		}
		if r.draftRegs != nil {
			regs := r.readRegisters(w)
			r.draftRegs(&regs)
			r.writeRegisters(w, regs)
		}
		rep := head("draft", "done")
		rep["commit"] = r.commit(a, "Title the results section")
		write(rep)
	case a.Role == RolePeer:
		label := labelOf(s.title)
		if r.misbehaves(label, report, blocked) {
			return
		}
		rep := head("writing_review", "done")
		if label == r.incomplete {
			rep["status"] = "incomplete"
		}
		rep["coverage"] = Coverage{Checked: "paper.md"}
		rep["findings"] = r.findings[label]
		write(rep)
	case a.Role == RoleLead && a.Phase == PhaseIntegrate:
		if r.misbehaves("lead/integrate", report, blocked) {
			return
		}
		var reg writingRegister
		if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "register.json"), &reg); err != nil {
			t.Fatal(err)
		}
		var decisions []Decision
		for _, it := range reg.Items {
			decisions = append(decisions, Decision{Ref: it.Ref, Status: "accepted", Reason: "fixed in the text"})
		}
		if r.skipDecision > 0 && len(decisions) > 0 {
			r.skipDecision--
			decisions = decisions[1:]
		}
		if r.decide != nil {
			decisions, r.decide = r.decide(decisions), nil
		}
		if r.weakenRules {
			var rules Rules
			path := filepath.Join(r.c.writingDir(w), WritingRulesFile)
			if err := readJSONLoose(path, &rules); err != nil {
				t.Fatal(err)
			}
			rules.Rules[0].Level = "soft"
			b, _ := json.Marshal(rules)
			writeT(t, path, string(b))
		}
		if !r.keepText {
			r.copy("final.md", filepath.Join(a.Workspace, r.text()))
			regs := r.readRegisters(w)
			for i := range regs.Claims {
				if regs.Claims[i].ID == "C3" {
					regs.Claims[i].Location = ""
				}
			}
			r.writeRegisters(w, regs)
		}
		rep := head("integration", "done")
		rep["decisions"], rep["decisions_needed"] = decisions, []string{}
		rep["commit"] = r.commit(a, "Match every claim to its evidence")
		write(rep)
	case a.Role == RoleValidator:
		if r.misbehaves("validator", report, blocked) {
			return
		}
		v := r.verdicts[len(r.verdicts)-1]
		if r.validations < len(r.verdicts) {
			v = r.verdicts[r.validations]
		}
		r.validations++
		rep := head("validation", "done")
		rep["verdict"], rep["summary"], rep["findings"] = v.Verdict, v.Summary, v.Findings
		if v.Findings == nil {
			rep["findings"] = []WritingFinding{}
		}
		rep["register_checked"], rep["unregistered_claims"] = true, v.Unregistered
		rep["coverage"] = Coverage{Checked: "the whole text"}
		write(rep)
	default:
		t.Fatalf("no part for %s/%s", a.Role, a.Phase)
	}
}

func readResult(t *testing.T, c *Controller, w *Workflow) writingResult {
	t.Helper()
	var r writingResult
	if err := readJSONLoose(filepath.Join(c.Root, w.ID, "result.json"), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// The example run: the reviewers find the overclaim, the underclaim and
// the unsupported novelty claim; the lead fixes them on the workflow's
// branch; a fresh validator passes the result.
func TestWriting_ExampleRunFixesTheThreeClaims(t *testing.T) {
	h, crew := newWritingHarness(t)
	w := h.mustCreateWriting()
	got := h.run(w.ID, 200)
	if got.State != StateReady || !strings.HasPrefix(got.Reason, OutcomeCompleted) {
		t.Fatalf("state %s (%s), want ready and completed", got.State, got.Reason)
	}
	want := []string{"lead/intake", "evidence/evidence", "lead/draft", "peer/review", "peer/review", "peer/review", "lead/integrate", "validator/validate"}
	if strings.Join(crew.seen, " ") != strings.Join(want, " ") {
		t.Errorf("steps %v, want %v", crew.seen, want)
	}
	if got.ResultBranch != "wf/"+w.ID+"-writing" || got.ResultCommit == "" {
		t.Fatalf("result %s on %q", got.ResultCommit, got.ResultBranch)
	}
	text := gitT(t, h.repo, "show", got.ResultCommit+":paper.md")
	for _, gone := range []string{"proves", "always eliminates", "might perhaps", "first method", "Our "} {
		if strings.Contains(text, gone) {
			t.Errorf("the final text still says %q:\n%s", gone, text)
		}
	}
	for _, kept := range []string{"18%", "2.1-fold", "12 runs"} {
		if !strings.Contains(text, kept) {
			t.Errorf("the final text lost %q:\n%s", kept, text)
		}
	}
	if main := gitT(t, h.repo, "show", "main:paper.md"); !strings.Contains(main, "proves") {
		t.Errorf("the user's branch changed:\n%s", main)
	}
	res := readResult(t, h.c, got)
	if res.Outcome != OutcomeCompleted || res.Commit != got.ResultCommit || res.Validation.Verdict != "pass" || len(res.FailedChecks) != 0 {
		t.Errorf("result.json %+v", res)
	}
	accepted := map[string]bool{}
	for _, d := range res.Decisions {
		if d.Status == "accepted" {
			accepted[d.Ref] = true
		}
	}
	for _, ref := range []string{"R1-F1", "R2-F1", "R2-F2", "R3-F1", "rule:R1", "claim:C3"} {
		if !accepted[ref] {
			t.Errorf("no accepted decision on %s: %+v", ref, res.Decisions)
		}
	}
	for _, f := range []string{res.Files["diff"], res.Files["registers"], res.Files["text"], res.Files["checks"], h.c.ResultPath(got)} {
		if fi, err := os.Stat(f); err != nil || fi.Size() == 0 {
			t.Errorf("result file %s is missing or empty", f)
		}
	}
	report, _ := os.ReadFile(h.c.ResultPath(got))
	if !strings.Contains(string(report), "completed") || !strings.Contains(string(report), got.ResultCommit) {
		t.Errorf("result.md:\n%s", report)
	}
}

// Every agent of the workflow runs at xhigh on its own model, a rerun
// included, and the agents that need their own account get it.
func TestWriting_EveryAgentRunsXhighOnItsAccount(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.stuck["sonnet"], crew.stuckRuns["sonnet"] = "garbage", 1
	w := h.mustCreateWriting()
	if got := h.run(w.ID, 200); got.State != StateReady {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
	k := mustKind(t, KindWriting)
	want := map[string]Assignment{}
	for _, s := range append([]Slot{k.Lead, k.Evidence, k.Validator}, k.Peers...) {
		as := s.Assignment
		if s.Label == "opus" {
			as.Account = "home"
		}
		if s.Label == "sonnet" {
			as.Account = "work"
		}
		want[as.Model+"/"+as.Account] = as
	}
	sonnets := 0
	for _, l := range h.f.launches {
		as := Assignment{Tool: l.Tool, Account: l.Account, Model: l.Model, Effort: l.Effort}
		if l.Effort != "xhigh" || want[l.Model+"/"+l.Account] != as {
			t.Errorf("launch %s runs %+v", l.Title, as)
		}
		if args := LaunchArgs(l); !strings.Contains(strings.Join(args, " "), "--effort xhigh --message-file") {
			t.Errorf("launch %s passes %v", l.Title, args)
		}
		if l.Model == "claude-sonnet-5-5" {
			sonnets++
		}
	}
	if sonnets != 2 {
		t.Errorf("%d Sonnet launches, want the review and its rerun", sonnets)
	}
}

// The three reviewers review one version, each in its own checkout, and
// none of them is told where another one works or reports.
func TestWriting_ReviewersAreIsolatedOnOneVersion(t *testing.T) {
	h, _ := newWritingHarness(t)
	w := h.mustCreateWriting()
	h.run(w.ID, 200)
	v, err := h.c.Load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	var peers []*Attempt
	for _, a := range v.Attempts {
		if a.Role == RolePeer {
			peers = append(peers, a)
		}
	}
	if len(peers) != 3 {
		t.Fatalf("%d reviews, want 3", len(peers))
	}
	draft := lastFinished(v.Attempts, RoleLead, PhaseDraft)
	seen := map[string]bool{}
	for _, p := range peers {
		if p.CandidateCommit != draft.CandidateCommit {
			t.Errorf("review %s checks %s, want the draft %s", p.ID, p.CandidateCommit, draft.CandidateCommit)
		}
		if seen[p.Workspace] {
			t.Errorf("two reviews share the checkout %s", p.Workspace)
		}
		seen[p.Workspace] = true
		prompt, err := os.ReadFile(filepath.Join(p.ArtifactsDir, PromptFile))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(prompt), draft.CandidateCommit) {
			t.Errorf("review %s is not told its version", p.ID)
		}
		for _, q := range peers {
			if q != p && (strings.Contains(string(prompt), q.ArtifactsDir) || strings.Contains(string(prompt), q.Workspace)) {
				t.Errorf("review %s is told where %s works", p.ID, q.ID)
			}
		}
	}
	val := lastFinished(v.Attempts, RoleValidator, PhaseValidate)
	prompt, _ := os.ReadFile(filepath.Join(val.ArtifactsDir, PromptFile))
	for _, p := range peers {
		if strings.Contains(string(prompt), p.ArtifactsDir) {
			t.Errorf("the validator is told where review %s reported", p.ID)
		}
	}
	if val.SessionID == leadSession(v.Attempts) {
		t.Errorf("the validator runs in the lead's session")
	}
}

// A broken hard rule and a stated claim without a source fail the gate
// even when the validator passes the text: the text goes back to the lead,
// and what is left after the last revision is reported, not completed.
func TestWriting_GateFailsOnAHardRuleOrAMissingSource(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.keepText = true // the lead decides but never fixes the text
	w := h.mustCreateWriting()
	got := h.run(w.ID, 300)
	if got.State != StateReady || !strings.HasPrefix(got.Reason, OutcomeRoundsExhausted) {
		t.Fatalf("state %s (%s), want ready with %s", got.State, got.Reason, OutcomeRoundsExhausted)
	}
	res := readResult(t, h.c, got)
	failed := map[string]bool{}
	for _, ch := range res.FailedChecks {
		failed[ch.ID] = true
	}
	if !failed["rule:R1"] || !failed["claim:C3"] {
		t.Errorf("failed checks %+v, want rule:R1 and claim:C3", res.FailedChecks)
	}
	if res.Revisions != writingRevisions || crew.validations != writingRevisions+1 {
		t.Errorf("%d revisions and %d validations, want %d and %d", res.Revisions, crew.validations, writingRevisions, writingRevisions+1)
	}
}

// An integration that leaves an item undecided goes back to the lead once
// and is accepted when the lead fixes it.
func TestWriting_IntegratorErrorGoesBackForAFix(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.skipDecision = 1
	w := h.mustCreateWriting()
	if got := h.run(w.ID, 200); got.State != StateReady || !strings.HasPrefix(got.Reason, OutcomeCompleted) {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
	v, _ := h.c.Load(w.ID)
	var back *Attempt
	for _, a := range v.Attempts {
		if a.Phase == PhaseIntegrate && strings.HasPrefix(a.Reason, sentBack) {
			back = a
		}
	}
	if back == nil || !strings.Contains(back.Reason, "no decision on") {
		t.Fatalf("no integration was sent back for its missing decision")
	}
	var fix *Attempt
	for _, a := range v.Attempts {
		if a.PrevAttemptID == back.ID {
			fix = a
		}
	}
	prompt, _ := os.ReadFile(filepath.Join(fix.ArtifactsDir, PromptFile))
	if !strings.Contains(string(prompt), "was not accepted") || !strings.Contains(string(prompt), "no decision on") {
		t.Errorf("the fix step is not told what to fix:\n%s", prompt)
	}
}

// A second unusable integration waits for the user.
func TestWriting_IntegratorErrorTwiceWaitsForTheUser(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.skipDecision = 2
	w := h.mustCreateWriting()
	if got := h.run(w.ID, 200); got.State != StateWaitingInput || !strings.Contains(got.Reason, "no decision on") {
		t.Fatalf("state %s (%s), want waiting for the missing decision", got.State, got.Reason)
	}
	// The user's retry tells the lead what was wrong.
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.run(w.ID, 200); got.State != StateReady {
		t.Fatalf("after the retry: state %s (%s)", got.State, got.Reason)
	}
	prompt, _ := os.ReadFile(filepath.Join(next.ArtifactsDir, PromptFile))
	if !strings.Contains(string(prompt), "was not accepted") || !strings.Contains(string(prompt), "no decision on") {
		t.Errorf("the retried step is not told what to fix:\n%s", prompt)
	}
}

// An integration decides on every item exactly once, with a reason for
// anything it does not accept; otherwise it goes back to the lead.
func TestWriting_IntegrationDecidesEachItemOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		decide func([]Decision) []Decision
		back   string
	}{
		{"an unknown item", func(d []Decision) []Decision {
			return append(d, Decision{Ref: "R9-F9", Status: "accepted", Reason: "fixed"})
		}, "refs the register does not have: R9-F9"},
		{"two decisions on one item", func(d []Decision) []Decision {
			return append(d, Decision{Ref: d[0].Ref, Status: "rejected", Reason: "not needed"})
		}, "more than one decision on "},
		{"a rejection without a reason", func(d []Decision) []Decision {
			d[0].Status, d[0].Reason = "rejected", ""
			return d
		}, "without a reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, crew := newWritingHarness(t)
			crew.decide = tc.decide
			w := h.mustCreateWriting()
			got := h.run(w.ID, 200)
			v, _ := h.c.Load(w.ID)
			var back *Attempt
			for _, a := range v.Attempts {
				if a.Phase == PhaseIntegrate && strings.HasPrefix(a.Reason, sentBack) {
					back = a
				}
			}
			if back == nil || !strings.Contains(back.Reason, tc.back) {
				t.Fatalf("state %s (%s): no integration was sent back for %q", got.State, got.Reason, tc.back)
			}
			if got.State != StateReady || !strings.HasPrefix(got.Reason, OutcomeCompleted) {
				t.Errorf("state %s (%s) after the fix", got.State, got.Reason)
			}
		})
	}
}

// The rules are what the intake set: a later step that weakens them goes
// back to the lead.
func TestWriting_RulesStayAsTheIntakeSetThem(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.weakenRules, crew.keepText = true, true
	w := h.mustCreateWriting()
	got := h.run(w.ID, 300)
	v, _ := h.c.Load(w.ID)
	for _, a := range v.Attempts {
		if a.Phase == PhaseIntegrate && strings.HasPrefix(a.Reason, sentBack) && strings.Contains(a.Reason, "rules") {
			return
		}
	}
	t.Fatalf("state %s (%s): an integration that turned a hard rule soft was accepted", got.State, got.Reason)
}

// Rules the lead wrote with empty lists are the rules of the intake: no
// version goes back for them.
func TestWriting_RulesWithEmptyListsAreUnchanged(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.rules = `{"schema_version": 1, "rules": [{"id": "R1", "level": "hard", "scope": "all", "text": "no first person plural", "forbid": ["(?i)\\b(we|our|us)\\b"], "require": []}], "terms": [{"use": "edge caching", "avoid": []}], "conflicts": []}`
	w := h.mustCreateWriting()
	got := h.run(w.ID, 200)
	v, _ := h.c.Load(w.ID)
	for _, a := range v.Attempts {
		if strings.HasPrefix(a.Reason, sentBack) {
			t.Fatalf("sent back: %s", a.Reason)
		}
	}
	if got.State != StateReady || !strings.HasPrefix(got.Reason, OutcomeCompleted) {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
}

// The registers' guard: a claim the lead removes goes back to it; evidence
// written as null instead of [] is no change.
func TestWriting_LeadKeepsEveryClaim(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Registers)
		back string
	}{
		{"a removed claim", func(r *Registers) { r.Claims = r.Claims[:2] }, "claim C3 was removed"},
		{"evidence written as null", func(r *Registers) {
			for i := range r.Claims {
				if len(r.Claims[i].Evidence) == 0 {
					r.Claims[i].Evidence = nil
				}
			}
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, crew := newWritingHarness(t)
			crew.draftRegs = tc.edit
			w := h.mustCreateWriting()
			got := h.run(w.ID, 200)
			v, _ := h.c.Load(w.ID)
			var back *Attempt
			for _, a := range v.Attempts {
				if strings.HasPrefix(a.Reason, sentBack) {
					back = a
				}
			}
			switch {
			case tc.back == "" && back != nil:
				t.Fatalf("sent back: %s", back.Reason)
			case tc.back == "" && (got.State != StateReady || !strings.HasPrefix(got.Reason, OutcomeCompleted)):
				t.Fatalf("state %s (%s)", got.State, got.Reason)
			case tc.back != "" && (back == nil || !strings.Contains(back.Reason, tc.back)):
				t.Fatalf("state %s (%s): not sent back for %q", got.State, got.Reason, tc.back)
			}
		})
	}
}

// A commit added to the workflow's branch outside a step is held to what
// a version of the lead must keep.
func TestWriting_MovedHeadIsCheckedLikeAVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		move func(t *testing.T, crew *writingCrew, w *Workflow, ws string)
		want string
	}{
		{"a raised claim", func(t *testing.T, crew *writingCrew, w *Workflow, ws string) {
			regs := crew.readRegisters(w)
			regs.Claims[2].Status = ClaimVerified
			regs.Claims[2].Evidence = []ClaimEvidence{{SourceID: "S1", Locator: "results.csv:1", Supports: "full"}}
			crew.writeRegisters(w, regs)
			writeT(t, filepath.Join(ws, "paper.md"), "Edge caching is the first method of its kind.\n")
			gitT(t, ws, "commit", "-q", "-am", "late edit")
		}, "evidence of claim C3"},
		{"another file", func(t *testing.T, crew *writingCrew, w *Workflow, ws string) {
			writeT(t, filepath.Join(ws, "notes.txt"), "notes\n")
			gitT(t, ws, "add", "notes.txt")
			gitT(t, ws, "commit", "-q", "-m", "notes")
		}, "changes notes.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, crew := newWritingHarness(t)
			crew.after["validator/validate"] = func(a *Attempt) {
				tc.move(t, crew, &Workflow{ID: a.WorkflowID, BaseCommit: a.BaseCommit}, filepath.Join(h.c.Root, a.WorkflowID, "ws", "lead"))
			}
			w := h.mustCreateWriting()
			got := h.run(w.ID, 200)
			if got.State != StateBlocked || !strings.Contains(got.Reason, "outside a step") || !strings.Contains(got.Reason, tc.want) {
				t.Fatalf("state %s (%s), want blocked: %s outside a step", got.State, got.Reason, tc.want)
			}
		})
	}
}

// What the gate cannot judge blocks the workflow with the reason, instead
// of leaving it active.
func TestWriting_GateErrorBlocksWithItsReason(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.after["validator/validate"] = func(a *Attempt) {
		dir := h.c.writingDir(&Workflow{ID: a.WorkflowID})
		for _, f := range []string{WritingRulesFile, WritingRulesIntakeFile} {
			writeT(t, filepath.Join(dir, f), "{")
		}
	}
	w := h.mustCreateWriting()
	if got := h.run(w.ID, 100); got.State != StateBlocked || !strings.Contains(got.Reason, "rules") {
		t.Fatalf("state %s (%s), want blocked on the unreadable rules", got.State, got.Reason)
	}
}

// The result says which reviews are missing.
func TestWriting_ResultNamesTheMissingReviews(t *testing.T) {
	h, crew := newWritingHarness(t)
	h.c.TurnGrace = 1
	crew.stuck["astra"] = "garbage"
	w := h.mustCreateWriting()
	got := h.run(w.ID, 300)
	if got.State != StateReady || !strings.HasPrefix(got.Reason, OutcomeCompleted) || !strings.Contains(got.Reason, "science review") {
		t.Fatalf("state %s (%s), want completed naming the missing science review", got.State, got.Reason)
	}
	res := readResult(t, h.c, got)
	if len(res.NotReviewed) != 1 || !strings.HasPrefix(res.NotReviewed[0], "science review") {
		t.Errorf("not reviewed %v", res.NotReviewed)
	}
	md, _ := os.ReadFile(h.c.ResultPath(got))
	if !strings.Contains(string(md), "science review") {
		t.Errorf("result.md does not name the missing review:\n%s", md)
	}
}

// A manuscript whose path is not ASCII is worked on like any other.
func TestWriting_ManuscriptWithANonASCIIPath(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.manuscript = "розділ/результати.md"
	if err := os.MkdirAll(filepath.Join(h.repo, "розділ"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, h.repo, "mv", "paper.md", crew.manuscript)
	gitT(t, h.repo, "commit", "-q", "-m", "move")
	w, err := h.createWriting(CreateOptions{TargetRef: crew.manuscript, Rules: "rules.md", Materials: []string{"results.csv"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.run(w.ID, 200); got.State != StateReady || !strings.HasPrefix(got.Reason, OutcomeCompleted) {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
}

// An agent that needs its own account never starts on the default one.
func TestWriting_AnAgentWithoutItsAccountDoesNotStart(t *testing.T) {
	h, _ := newWritingHarness(t)
	w := h.mustCreateWriting()
	v, _ := h.c.Load(w.ID)
	lead := v.Attempts[0]
	if err := h.c.Store.Update(func(tx *Tx) error {
		lead.Assignment.Account = ""
		return tx.UpdateAttemptAssignment(lead)
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.run(w.ID, 50); got.State != StateBlocked || !strings.Contains(got.Reason, "account") {
		t.Fatalf("state %s (%s), want blocked for the missing account", got.State, got.Reason)
	}
	if len(h.f.launches) != 0 {
		t.Errorf("%d launches, want none", len(h.f.launches))
	}
}

// The lead may not raise a claim's status or give it evidence: such a
// version goes back to it.
func TestWriting_LeadCannotStrengthenTheRegisters(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.raiseClaim = true
	w := h.mustCreateWriting()
	got := h.run(w.ID, 200)
	v, _ := h.c.Load(w.ID)
	var back *Attempt
	for _, a := range v.Attempts {
		if a.Phase == PhaseDraft && strings.HasPrefix(a.Reason, sentBack) {
			back = a
		}
	}
	if back == nil || !strings.Contains(back.Reason, "evidence of claim C3") {
		t.Fatalf("state %s (%s): the raised claim was not sent back", got.State, got.Reason)
	}
}

// A driver that stops and starts again launches nothing twice, and a
// branch head that moved after the validation is validated again before
// the gate judges it.
func TestWriting_ResumeAndMovedHeadUseNoStaleWork(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.inTurn["validator/validate"] = true
	w := h.mustCreateWriting()
	if got := h.run(w.ID, 50); got.State != StateActive || got.Phase != PhaseValidate {
		t.Fatalf("state %s in phase %s (%s), want active in the validation", got.State, got.Phase, got.Reason)
	}
	launched := len(h.f.launches)
	// The driver restarts: a new controller over the same store and
	// sessions, while the validator finishes its turn.
	h.c = &Controller{Store: h.c.Store, Sessions: h.f, Root: h.c.Root, RunnerCommand: h.c.RunnerCommand}
	h.f.mu.Lock()
	for _, s := range h.f.sessions {
		s.info.Status = "waiting"
	}
	h.f.mu.Unlock()
	got := h.run(w.ID, 200)
	if len(h.f.launches) != launched {
		t.Errorf("%d launches after the restart, want none", len(h.f.launches)-launched)
	}
	if got.State != StateReady {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
	titles := map[string]int{}
	for _, l := range h.f.launches {
		titles[l.Title]++
		if titles[l.Title] > 1 {
			t.Errorf("%s launched twice", l.Title)
		}
	}
	v, _ := h.c.Load(w.ID)
	validated := lastFinished(v.Attempts, RoleValidator, PhaseValidate).CandidateCommit
	if validated != got.ResultCommit {
		t.Fatalf("validated %s, result %s", validated, got.ResultCommit)
	}

	// The gate itself: a head that moved after the validation is not
	// judged by that validation.
	h2, crew2 := newWritingHarness(t)
	crew2.after["validator/validate"] = func(a *Attempt) {
		ws := filepath.Join(h2.c.Root, a.WorkflowID, "ws", "lead")
		writeT(t, filepath.Join(ws, "paper.md"), "We changed it after the validation.\n")
		gitT(t, ws, "commit", "-q", "-am", "late edit")
	}
	w2 := h2.mustCreateWriting()
	got2 := h2.run(w2.ID, 200)
	v2, _ := h2.c.Load(w2.ID)
	n := 0
	for _, a := range v2.Attempts {
		if a.Role == RoleValidator && a.ExecState == ExecFinished {
			n++
		}
	}
	if n < 2 || got2.ResultCommit != lastFinished(v2.Attempts, RoleValidator, PhaseValidate).CandidateCommit {
		t.Fatalf("%d validations, result %s (%s): the moved head was not validated again", n, got2.ResultCommit, got2.Reason)
	}
}

// A reviewer that fails runs once more; the evidence and the validation
// cannot be skipped, so their second failure blocks the workflow, and a
// step that reports it cannot go on is not run again.
func TestWriting_StepsUnderTheLeadRerunOnceThenEnd(t *testing.T) {
	cases := []struct {
		name, key, how string
		runs           int
		state          WorkflowState
		reason         string
	}{
		{"a reviewer fails once", "astra", "garbage", 1, StateReady, OutcomeCompleted},
		{"a reviewer fails twice", "astra", "garbage", 2, StateReady, OutcomeCompleted},
		{"every reviewer stays silent", "", "garbage", 0, StateBlocked, "no reviewer gave a usable review"},
		{"every reviewer is blocked", "", "blocked", 0, StateBlocked, "no reviewer gave a usable review"},
		{"only an incomplete review is left", "*", "garbage", 0, StateReady, OutcomeCompleted},
		{"the evidence fails twice", "evidence", "garbage", 2, StateBlocked, "the evidence builder gave no usable registers"},
		{"the evidence is blocked", "evidence", "blocked", 1, StateBlocked, "the evidence builder gave no usable registers"},
		{"the validation fails twice", "validator", "silent", 2, StateBlocked, "the validator gave no usable verdict"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, crew := newWritingHarness(t)
			h.c.TurnGrace = 1
			switch tc.key {
			case "*":
				crew.stuck["sol"], crew.stuck["sonnet"] = tc.how, tc.how
				crew.incomplete = "astra"
			case "":
				for _, l := range []string{"astra", "sol", "sonnet"} {
					crew.stuck[l] = tc.how
				}
			default:
				crew.stuck[tc.key], crew.stuckRuns[tc.key] = tc.how, tc.runs
			}
			w := h.mustCreateWriting()
			got := h.run(w.ID, 300)
			if got.State != tc.state || !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("state %s (%s), want %s with %q", got.State, got.Reason, tc.state, tc.reason)
			}
		})
	}
}

// Create refuses what the workflow cannot work on, before anything runs.
func TestWriting_CreateRefusesWhatItCannotWorkOn(t *testing.T) {
	h, _ := newWritingHarness(t)
	writeT(t, filepath.Join(h.repo, "paper.docx"), "PK\x03\x04binary")
	writeT(t, filepath.Join(h.repo, "blob.md"), "text\x00binary")
	gitT(t, h.repo, "add", ".")
	gitT(t, h.repo, "commit", "-q", "-m", "more")
	writeT(t, filepath.Join(h.repo, "results.csv"), "changed\n")
	writeT(t, filepath.Join(h.repo, "draft.md"), "uncommitted\n")
	writeT(t, filepath.Join(h.repo, ".gitignore"), "ignored.md\n")
	writeT(t, filepath.Join(h.repo, "ignored.md"), "ignored\n")
	for _, tc := range []struct {
		name string
		o    CreateOptions
		want string
	}{
		{"a Word file", CreateOptions{TargetRef: "paper.docx"}, "not a text file"},
		{"a binary file", CreateOptions{TargetRef: "blob.md"}, "not a text file"},
		{"an uncommitted manuscript", CreateOptions{TargetRef: "draft.md"}, "not committed"},
		{"an ignored manuscript", CreateOptions{TargetRef: "ignored.md"}, "not committed"},
		{"outside the repository", CreateOptions{TargetRef: "../elsewhere.md"}, "not a file inside the repository"},
		{"a missing material", CreateOptions{Materials: []string{"nowhere"}}, "material nowhere"},
		{"no account for opus", CreateOptions{Accounts: map[string]string{"sonnet": "work"}}, "[workflow.accounts.scientific-writing] as opus"},
		{"no account for sonnet", CreateOptions{Accounts: map[string]string{"opus": "home"}}, "as sonnet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := h.createWriting(tc.o); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
	// A new manuscript is created by the workflow.
	if _, err := h.createWriting(CreateOptions{TargetRef: "chapters/new.md"}); err != nil {
		t.Fatalf("a new manuscript: %v", err)
	}
	// A repository reached through a symlink is the same repository.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(h.repo, link); err != nil {
		t.Fatal(err)
	}
	if _, err := h.createWriting(CreateOptions{Repo: link, TargetRef: "paper.md"}); err != nil {
		t.Fatalf("a repository reached through a symlink: %v", err)
	}
}

// Accounts from the configuration must be configured slots: a missing one
// would fall back to the tool's default account.
func TestWriting_ConfiguredAccountMustExist(t *testing.T) {
	h, _ := newWritingHarness(t)
	cfg, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, cfg, "[workflow.accounts.scientific-writing]\nopus = \"ghost\"\nsonnet = \"ghost\"\n")
	t.Cleanup(func() { _ = os.Remove(cfg) })
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	_, err = h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindWriting, TargetRef: "paper.md", Goal: "g"})
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("err %v, want the unconfigured account named", err)
	}
}

// A material that changes while the workflow runs is reported.
func TestWriting_ChangedMaterialIsReported(t *testing.T) {
	h, crew := newWritingHarness(t)
	crew.after["evidence/evidence"] = func(*Attempt) { writeT(t, filepath.Join(h.repo, "results.csv"), "run\n1\n") }
	w := h.mustCreateWriting()
	got := h.run(w.ID, 200)
	res := readResult(t, h.c, got)
	if len(res.MaterialsChanged) != 1 || !strings.Contains(res.MaterialsChanged[0], "changed: ") {
		t.Fatalf("materials changed %v", res.MaterialsChanged)
	}
}
