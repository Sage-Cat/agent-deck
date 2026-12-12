package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// researchCrew plays the agents of a research workflow in the fake
// sessions: the lead, the researchers, the analyst, the synthesizer and
// the auditors. Every behaviour can be replaced per test.
type researchCrew struct {
	t *testing.T
	c *Controller
	// jobs is the plan's first wave.
	jobs []JobRequest
	// plan edits the lead's plan before it is written.
	plan func(r *ResearchPlanReport, n int)
	// directions are the lead's decisions, in order; past the end it
	// synthesizes with criteria_met.
	directions []DirectionReport
	// findings returns a researcher's report; nil writes the default.
	findings func(job *ResearchJob, a *Attempt, n int) *FindingsReport
	// synth edits the synthesis before it is written.
	synth func(r *SynthesisReport, n int)
	// draft is the answer a synthesis writes; nil writes the default.
	draft func(a *Attempt) string
	// audit edits an audit before it is written; n counts the audits.
	audit func(r *AuditReport, n int)
	// silent makes the agent of "role/label" write nothing this many times.
	silent map[string]int
	// inTurn keeps "role/label" in its turn after it wrote.
	inTurn map[string]bool
	// prompts are the prompts each step got, by attempt id.
	prompts map[string]string
	// runs counts each "role/label"'s runs.
	runs map[string]int
	seen []string
}

const researchQuestion = "  Why does the DUT drop the backhaul link after a channel switch?\nAnd since which firmware?  "

func newResearchHarness(t *testing.T) (*harness, *researchCrew) {
	t.Helper()
	f := newFakeSessions()
	h := &harness{t: t, repo: t.TempDir(), f: f}
	h.c = &Controller{Store: newStore(t), Sessions: f, Root: filepath.Join(t.TempDir(), "workflows"), TurnGrace: time.Nanosecond}
	crew := &researchCrew{t: t, c: h.c, silent: map[string]int{}, inTurn: map[string]bool{}, prompts: map[string]string{}, runs: map[string]int{},
		jobs: []JobRequest{
			{Role: ResearchWeb, Question: "What do the standard and the vendors say about link loss on a channel switch?", Sources: []string{"web"}, Subquestions: []string{"Q1"}},
			{Role: ResearchCode, Question: "How does the code handle a channel switch, and how did it change?", Sources: []string{"repository"}, Subquestions: []string{"Q2"}},
		}}
	f.agent = crew.act
	return h, crew
}

func (h *harness) createResearch(ro *ResearchOptions) *Workflow {
	h.t.Helper()
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion,
		Research: ro, Accounts: map[string]string{}})
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

func (r *researchCrew) write(path string, v any) {
	r.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		r.t.Fatal(err)
	}
	writeT(r.t, path, string(b))
}

func (r *researchCrew) job(a *Attempt) *ResearchJob {
	r.t.Helper()
	jobs, err := r.c.Store.View().ResearchJobs(a.WorkflowID)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, j := range jobs {
		if j.ID == researchRef(a) {
			return j
		}
	}
	r.t.Fatalf("no job %s", researchRef(a))
	return nil
}

func defaultFindings(job *ResearchJob, a *Attempt) *FindingsReport {
	src := FoundSource{Ref: "s1", Kind: "web", Title: "source of " + job.ID, Locator: "https://example.org/" + job.Role + "/" + job.ID,
		Boundary: "external", Access: "read"}
	obs := Observation{Ref: "o1", Source: "s1", Locator: "section 1", Excerpt: "quoted", Statement: "observed by " + job.ID}
	switch job.Role {
	case ResearchCode:
		src.Kind, src.Locator, src.Boundary, src.Revision = "commit", "/src/repo@abc123:switch.c", "internal", "abc123"
	case ResearchInternal:
		src.Kind, src.Boundary = "issue", "internal"
	case ResearchRuntime:
		src.Kind, src.Locator, src.Boundary = "host", job.Request.Targets[0], "internal"
		obs.Target, obs.Version, obs.Command, obs.Observed = job.Request.Targets[0], "fw 4.2.1", "iw dev", "2026-12-01T10:00:00Z"
	}
	return &FindingsReport{SchemaVersion: 1, ReportType: "research_findings", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done",
		Summary: "found", Sources: []FoundSource{src}, Observations: []Observation{obs},
		Interpretations: []Interpretation{{Ref: "i1", Statement: "it means something", Observations: []string{"o1"}}},
		Searches:        []Search{{Query: "channel switch link loss", Where: "web", Outcome: "results"}, {Query: "rare term", Where: "wiki", Outcome: "no_results"}},
		Limitations:     []string{"one source"}, Alternatives: []string{"driver bug"}, Unresolved: []string{}}
}

func (r *researchCrew) act(f *fakeSessions, s *fakeSession) {
	t := r.t
	a := attemptForSession(t, r.c, s)
	if b, err := os.ReadFile(filepath.Join(a.ArtifactsDir, PromptFile)); err == nil {
		r.prompts[a.ID] = string(b)
	}
	key := string(a.Role) + "/" + researchLabel(a)
	r.seen = append(r.seen, key)
	// Runs are counted by role and phase: the lead's plan and its
	// decisions apart.
	r.runs[key+"/"+string(a.Phase)]++
	n := r.runs[key+"/"+string(a.Phase)]
	if !r.inTurn[key] {
		defer func() { s.info.Status = "waiting" }()
	}
	_ = n
	if r.silent[key] > 0 {
		r.silent[key]--
		return
	}
	report := filepath.Join(a.ArtifactsDir, ReportFile)
	switch {
	case a.Role == RoleLead && a.Phase == PhasePlan:
		p := ResearchPlanReport{SchemaVersion: 1, ReportType: "research_plan", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done",
			Summary: "planned", Question: researchQuestion, Need: "the cause and the first firmware", Language: "en",
			Subquestions: []Subquestion{{ID: "Q1", Text: "what drops the link", Mandatory: true}, {ID: "Q2", Text: "since when", Mandatory: false}},
			Terms:        []string{"CSA", "channel switch announcement"},
			Hypotheses:   []PlanHypothesis{{ID: "H1", Statement: "SECRET-HYPOTHESIS the driver resets the backhaul", Disconfirming: "the link survives a reset"}},
			Criteria:     []string{"reproduced"}, Sources: []string{"web", "repo"}, Completion: []string{"Q1 answered"}, Jobs: r.jobs}
		if r.plan != nil {
			r.plan(&p, n)
		}
		r.write(report, p)
	case a.Role == RoleLead && a.Phase == PhaseDirect:
		d := DirectionReport{Decision: DecisionSynthesize, Stop: StopCriteriaMet, StopDetail: "Q1 is answered"}
		if i := n - 1; i < len(r.directions) {
			d = r.directions[i]
		}
		d.SchemaVersion, d.ReportType, d.WorkflowID, d.AttemptID, d.Status, d.Summary = 1, "research_direction", a.WorkflowID, a.ID, "done", "decided"
		r.write(report, d)
	case a.Role == RoleResearcher:
		job := r.job(a)
		var rep *FindingsReport
		if r.findings != nil {
			rep = r.findings(job, a, n)
		}
		if rep == nil {
			rep = defaultFindings(job, a)
		}
		r.write(report, rep)
	case a.Role == RoleAnalyst:
		r.write(report, GapsReport{SchemaVersion: 1, ReportType: "research_gaps", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done",
			Summary: "no significant gap", Gaps: []ResearchGap{}, Contradictions: []Contradiction{},
			Coverage: []QuestionCoverage{{Subquestion: "Q1", Status: "answered"}}})
	case a.Role == RoleSynthesizer:
		body := "# Backhaul loss\n\n" + quoteBlock(researchQuestion) + "\n\n## Direct answer\n\nThe driver resets it (" + a.ID + ").\n"
		if r.draft != nil {
			body = r.draft(a)
		}
		writeT(t, draftPath(a), body)
		s := SynthesisReport{SchemaVersion: 1, ReportType: "research_synthesis", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done",
			Summary: "answered", Outcome: OutcomeAnswered, Language: "en",
			Claims:   []Claim{{ID: "C1", Statement: "the driver resets the backhaul", Class: ClassConfirmed, Supports: []string{"E1.1"}, Basis: "observed directly", Subquestions: []string{"Q1"}}},
			Coverage: []QuestionCoverage{{Subquestion: "Q1", Status: "answered", Claims: []string{"C1"}}},
			Open:     []OpenQuestion{{ID: "O1", Question: "since which firmware", Why: "no history found"}}}
		if r.synth != nil {
			r.synth(&s, n)
		}
		r.write(report, s)
	case a.Role == RoleAuditor:
		w, err := r.c.Store.View().Workflow(a.WorkflowID)
		if err != nil {
			t.Fatal(err)
		}
		sha, _, err := r.c.versionSHA(w, a.SubjectAttemptID)
		if err != nil {
			t.Fatal(err)
		}
		// It reopens the evidence the answer's claims cite.
		var syn SynthesisReport
		if err := readJSONLoose(r.c.acceptedPath(w, &Attempt{ID: a.SubjectAttemptID}), &syn); err != nil {
			t.Fatal(err)
		}
		reopened := []string{}
		for _, c := range syn.Claims {
			reopened = append(reopened, c.Supports...)
		}
		au := AuditReport{SchemaVersion: 1, ReportType: "research_audit", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done",
			Summary: "checked", Verdict: AuditPass, ReportSHA256: sha, Checked: []string{"C1"}, Reopened: reopened, Findings: []AuditFinding{}}
		if r.audit != nil {
			r.audit(&au, n)
		}
		r.write(report, au)
	}
}

func (h *harness) attempts(id string) []*Attempt {
	h.t.Helper()
	_, _, atts, err := h.c.load(id)
	if err != nil {
		h.t.Fatal(err)
	}
	return atts
}

func (h *harness) researchResult(w *Workflow) ResearchResult {
	h.t.Helper()
	var r ResearchResult
	if err := readJSONLoose(h.c.researchResultJSON(w), &r); err != nil {
		h.t.Fatal(err)
	}
	return r
}

// --- the kind and its requirements -------------------------------------------

func TestKinds_FamilyAndRequirementsAreExplicit(t *testing.T) {
	tests := []struct {
		id     string
		family Family
		needs  Requirements
		review bool
		steps  bool
	}{
		{KindReview, FamilyReview, Requirements{Git: true, Target: true}, true, true},
		{KindReviewDeep, FamilyReview, Requirements{Git: true, Target: true}, true, true},
		{KindCode, FamilyCode, Requirements{Git: true, Target: true, Checks: true, Commit: true}, false, false},
		{KindWriting, FamilyWriting, Requirements{Git: true, Target: true, Commit: true}, false, true},
		{KindResearch, FamilyResearch, Requirements{}, false, true},
		{KindRefactoring, FamilyRefactoring, Requirements{Git: true, Target: true, Checks: true, Commit: true}, false, true},
	}
	if len(tests) != len(Catalog()) {
		t.Fatalf("the catalog has %d kinds, the test %d: state the new kind's family and needs", len(Catalog()), len(tests))
	}
	for _, tt := range tests {
		k, ok := LookupKind(tt.id)
		if !ok || k.Family != tt.family || k.Needs != tt.needs {
			t.Errorf("%s: family %q needs %+v, want %q %+v", tt.id, k.Family, k.Needs, tt.family, tt.needs)
		}
		if IsReviewKind(tt.id) != tt.review || RunsSteps(tt.id) != tt.steps {
			t.Errorf("%s: review %v steps %v, want %v %v", tt.id, IsReviewKind(tt.id), RunsSteps(tt.id), tt.review, tt.steps)
		}
		if IsResearchKind(tt.id) != (tt.family == FamilyResearch) || IsCodeKind(tt.id) != (tt.family == FamilyCode) {
			t.Errorf("%s: research/code predicates disagree with the family", tt.id)
		}
	}
	for _, tt := range tests {
		if KindNeeds(tt.id) != tt.needs {
			t.Errorf("KindNeeds(%s) = %+v, want %+v", tt.id, KindNeeds(tt.id), tt.needs)
		}
	}
	for _, id := range []string{"feature", "bugfix", ""} {
		if IsReviewKind(id) || RunsSteps(id) || IsResearchKind(id) || familyOf(id) != "" {
			t.Errorf("%q is not a built-in kind", id)
		}
		// A workflow with chosen roles works on a branch, checks it and commits.
		if KindNeeds(id) != (Requirements{Git: true, Target: true, Checks: true, Commit: true}) {
			t.Errorf("KindNeeds(%q) = %+v", id, KindNeeds(id))
		}
	}
}

// Every role of the research kind has its own identity, whatever model it
// shares with another, and runs at xhigh.
func TestResearchKind_RolesHaveTheirOwnIdentity(t *testing.T) {
	k, _ := LookupKind(KindResearch)
	want := map[string]Assignment{
		ResearchLead: agentOpus, ResearchWeb: agentOpus, ResearchInternal: agentAstra, ResearchCode: agentAstra,
		ResearchRuntime: agentAstra, ResearchAnalyst: agentAstra, ResearchSynthesizer: agentOpus, ResearchAuditor: agentAstra,
	}
	slots := append([]Slot{k.Lead, k.Analyst, k.Synthesizer, k.Auditor}, k.Peers...)
	names := map[string]bool{}
	for _, s := range slots {
		if s.Assignment != want[s.Label] || s.Assignment.Effort != "xhigh" {
			t.Errorf("%s runs %+v, want %+v", s.Label, s.Assignment, want[s.Label])
		}
		if s.Name == "" || names[s.Name] {
			t.Errorf("%s: missing or repeated role name %q", s.Label, s.Name)
		}
		names[s.Name] = true
		a := &Attempt{Role: RoleResearcher, DispatchKey: "x/researcher/" + s.Label + "/j1", Assignment: s.Assignment}
		switch s.Label {
		case ResearchLead:
			a.Role = RoleLead
		case ResearchAnalyst:
			a.Role = RoleAnalyst
		case ResearchSynthesizer:
			a.Role = RoleSynthesizer
		case ResearchAuditor:
			a.Role = RoleAuditor
		}
		if got := k.slotOf(a); got.Label != s.Label {
			t.Errorf("an attempt of %s maps to slot %s", s.Label, got.Label)
		}
	}
	if len(slots) != len(want) {
		t.Errorf("%d research roles, want %d", len(slots), len(want))
	}
}

// A spec of an existing kind encodes exactly as before: the research input
// is left out when there is none.
func TestTaskSpec_ExistingKindsEncodeAsBefore(t *testing.T) {
	b, err := json.Marshal(TaskSpec{Goal: "g", DoneWhen: "d", Kind: KindReview, Head: "h"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"goal":"g","done_when":"d","kind":"review","head":"h"}`; string(b) != want {
		t.Fatalf("spec = %s, want %s", b, want)
	}
}

// --- creation -----------------------------------------------------------------

func TestResearch_CreateOutsideGit(t *testing.T) {
	h, _ := newResearchHarness(t)
	if _, err := os.Stat(filepath.Join(h.repo, ".git")); err == nil {
		t.Fatal("the test directory must not be a repository")
	}
	w := h.createResearch(nil)
	if w.RepoPath != h.repo || w.BaseCommit != "" || w.TargetRef != "" || w.Phase != PhasePlan {
		t.Fatalf("workflow = %+v", w)
	}
	_, task, atts, err := h.c.load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := task.Spec()
	if err != nil {
		t.Fatal(err)
	}
	r := spec.Research
	if r == nil || r.Question != researchQuestion || spec.Goal != researchQuestion {
		t.Fatalf("the question is not kept verbatim: %+v", r)
	}
	if want, _ := DepthBudget(DepthDeep); r.Depth != DepthDeep || r.Budget != want {
		t.Errorf("default depth %s %+v, want deep %+v", r.Depth, r.Budget, want)
	}
	if len(atts) != 1 || atts[0].Role != RoleLead || atts[0].Phase != PhasePlan || atts[0].Assignment != agentOpus ||
		atts[0].BaseCommit != "" || atts[0].CandidateCommit != "" || atts[0].Branch != "" {
		t.Fatalf("first step = %+v", atts[0])
	}
}

func TestResearch_CreateRefusals(t *testing.T) {
	h, _ := newResearchHarness(t)
	ctx := context.Background()
	for name, o := range map[string]CreateOptions{
		"no question":          {Kind: KindResearch, Goal: "  \n"},
		"a target":             {Kind: KindResearch, Goal: "q", TargetRef: "main"},
		"writing materials":    {Kind: KindResearch, Goal: "q", Materials: []string{"x"}},
		"unknown depth":        {Kind: KindResearch, Goal: "q", Research: &ResearchOptions{Depth: "huge"}},
		"too few steps":        {Kind: KindResearch, Goal: "q", Research: &ResearchOptions{MaxSteps: 5}},
		"too many researchers": {Kind: KindResearch, Goal: "q", Research: &ResearchOptions{MaxParallel: 99}},
		"changes without host": {Kind: KindResearch, Goal: "q", Research: &ResearchOptions{AllowChanges: "reboot"}},
		"missing path":         {Kind: KindResearch, Goal: "q", Research: &ResearchOptions{Paths: []string{"no/such/file"}}},
		"chosen roles":         {Kind: KindResearch, Goal: "q", Preset: "fast"},
		"options on a review":  {Kind: KindReview, Goal: "q", Research: &ResearchOptions{}},
		"options on feature":   {Kind: "feature", Goal: "q", Research: &ResearchOptions{}},
		"unknown account role": {Kind: KindResearch, Goal: "q", Accounts: map[string]string{"writer": "work"}},
	} {
		o.Repo = h.repo
		if o.Accounts == nil {
			o.Accounts = map[string]string{}
		}
		if _, err := h.c.Create(ctx, o); err == nil {
			t.Errorf("%s: created", name)
		}
	}
	if ws, _ := h.c.Store.View().Workflows(); len(ws) != 0 {
		t.Errorf("a refused create stored %d workflows", len(ws))
	}
}

// The accounts are frozen at creation, by role: a researcher runs on its
// role's account, every other role on the tool's default.
func TestResearch_AccountsByRole(t *testing.T) {
	h, _ := newResearchHarness(t)
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion,
		Accounts: map[string]string{ResearchWeb: "work", ResearchLead: "personal"}})
	if err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 6)
	want := map[string]string{ResearchWeb: "work", ResearchLead: "personal", ResearchCode: ""}
	seen := map[string]bool{}
	for _, a := range h.attempts(w.ID) {
		label := researchLabel(a)
		seen[label] = true
		if a.Assignment.Account != want[label] {
			t.Errorf("%s (%s) runs on account %q, want %q", a.ID, label, a.Assignment.Account, want[label])
		}
	}
	for label := range want {
		if !seen[label] {
			t.Errorf("no %s step ran: %v", label, h.attempts(w.ID))
		}
	}
	launched := map[string]string{}
	for _, l := range h.f.launches {
		launched[l.Title] = l.Account
	}
	for _, a := range h.attempts(w.ID) {
		if acct, ok := launched[a.SessionTitle]; !ok || acct != want[researchLabel(a)] {
			t.Errorf("%s launched on account %q (launched %v), want %q", a.SessionTitle, acct, ok, want[researchLabel(a)])
		}
	}
}

// --- a whole run ----------------------------------------------------------------

func TestResearch_RunAnswersTheQuestionOutsideGit(t *testing.T) {
	h, crew := newResearchHarness(t)
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	w = h.run(w.ID, 80)
	if w.State != StateReady || w.Phase != PhaseDone {
		t.Fatalf("state %s phase %s: %s (seen %v)", w.State, w.Phase, w.Reason, crew.seen)
	}
	_, task, atts, _ := h.c.load(w.ID)
	if task.Acceptance != AccAccepted || !strings.HasPrefix(w.Reason, "answered") {
		t.Errorf("acceptance %s reason %q", task.Acceptance, w.Reason)
	}
	want := []string{"lead/lead", "researcher/web", "researcher/code", "analyst/analyst", "lead/lead", "synthesizer/synthesizer", "auditor/auditor"}
	if strings.Join(crew.seen, " ") != strings.Join(want, " ") {
		t.Errorf("steps %v, want %v", crew.seen, want)
	}
	// Every step under the lead, the lead in the workflow's group; xhigh.
	var lead string
	for _, l := range h.f.launches {
		if strings.HasPrefix(l.Title, "Research - ") {
			lead = h.f.byTitle[l.Title]
			if l.Parent != "" || l.Group == "" {
				t.Errorf("the lead launched with parent %q group %q", l.Parent, l.Group)
			}
		}
	}
	for _, l := range h.f.launches {
		if !strings.HasPrefix(l.Title, "Research - ") && l.Parent != lead {
			t.Errorf("%s launched with parent %q, want the lead %q", l.Title, l.Parent, lead)
		}
		if l.Effort != "xhigh" {
			t.Errorf("%s runs at effort %q", l.Title, l.Effort)
		}
	}
	// Nothing of Git: no checkout, no branch, no commit anywhere.
	err := filepath.WalkDir(h.c.Root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == ".git" {
			t.Errorf("a git checkout at %s", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range atts {
		if a.Branch != "" || a.CandidateCommit != "" || a.BaseCommit != "" {
			t.Errorf("%s has git state: %+v", a.ID, a)
		}
	}
	// The answer is the audited version byte for byte, then the trailer.
	res := h.researchResult(w)
	body, err := os.ReadFile(res.Files["audited_version"])
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(h.c.ResultPath(w))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(doc, body) || !strings.HasPrefix(string(doc[len(body):]), AuditTrailerMarker) {
		t.Fatalf("result.md is not the audited version and the trailer:\n%s", doc)
	}
	if BytesSHA256(body) != res.Audit.Version || !res.Audit.Passed || res.Outcome != OutcomeAnswered {
		t.Errorf("audit %+v outcome %s", res.Audit, res.Outcome)
	}
	if res.Stop.Code != StopCriteriaMet || res.Stop.By != "lead" || res.Question != researchQuestion {
		t.Errorf("stop %+v question %q", res.Stop, res.Question)
	}
	if res.Availability["read"] != 2 || res.Availability["no_results"] != 2 {
		t.Errorf("availability %v", res.Availability)
	}
	// The ledger: provenance and independence.
	var l Ledger
	if err := readJSONLoose(h.c.LedgerPath(w), &l); err != nil {
		t.Fatal(err)
	}
	if len(l.Jobs) != 2 || len(l.Sources) != 2 || len(l.Evidence) != 4 || len(l.Claims) != 1 || l.Claims[0].Independent != 1 {
		t.Fatalf("ledger: %d jobs %d sources %d evidence %d claims %+v", len(l.Jobs), len(l.Sources), len(l.Evidence), len(l.Claims), l.Claims)
	}
	for _, e := range l.Evidence {
		if e.Job == "" || e.Attempt == "" || e.Wave != 1 || e.Recorded.IsZero() {
			t.Errorf("evidence without provenance: %+v", e)
		}
	}
	if l.Hypotheses[0].ID != "H1" || len(l.Question.Subquestions) != 2 || len(l.OpenQuestions) != 1 {
		t.Errorf("ledger question %+v hypotheses %+v", l.Question, l.Hypotheses)
	}
}

// A researcher of the first wave sees the question and its own job only:
// no plan, no hypothesis, no other job, no evidence.
func TestResearch_FirstWaveIsIndependent(t *testing.T) {
	h, crew := newResearchHarness(t)
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Context: "the DUT is a mesh extender"})
	h.run(w.ID, 80)
	n := 0
	for _, a := range h.attempts(w.ID) {
		if a.Role != RoleResearcher {
			continue
		}
		n++
		p := crew.prompts[a.ID]
		job := crew.job(a)
		if !strings.Contains(p, filepath.Join(a.ArtifactsDir, "job.json")) || !strings.Contains(p, "question.md") {
			t.Errorf("%s does not get its job and the question", a.ID)
		}
		for _, leak := range []string{"SECRET-HYPOTHESIS", "evidence.json", "accepted", "inputs.json"} {
			if strings.Contains(p, leak) {
				t.Errorf("a first-wave researcher sees %q", leak)
			}
		}
		for _, other := range crew.jobs {
			if other.Question != job.Request.Question && strings.Contains(p, other.Question) {
				t.Errorf("%s sees another job", a.ID)
			}
		}
		var j struct {
			JobRequest
		}
		if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "job.json"), &j); err != nil || j.Question != job.Request.Question {
			t.Errorf("job file %+v, %v", j, err)
		}
	}
	if n != 2 {
		t.Fatalf("%d researchers", n)
	}
	q, err := os.ReadFile(filepath.Join(h.c.researchDir(w), "context", "question.md"))
	if err != nil || !strings.Contains(string(q), "mesh extender") || strings.Contains(string(q), "SECRET-HYPOTHESIS") {
		t.Errorf("question file: %s, %v", q, err)
	}
}

// --- waves, jobs and budgets ----------------------------------------------------

func TestResearch_TargetedWaveGetsEarlierEvidence(t *testing.T) {
	h, crew := newResearchHarness(t)
	repeat := crew.jobs[0] // a repeat of a job that ran: dropped
	repeat.Trigger, repeat.Why, repeat.Resolves = "E1.1", "to be sure", "the same answer"
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{
		{Role: ResearchInternal, Question: "Which ticket reports the drop first?", Sources: []string{"tracker"}, Trigger: "E1.1 shows a reset",
			Why: "dates the regression", Resolves: "a ticket with a firmware version", Inputs: []string{"E1.1"}},
		repeat,
		{Role: ResearchInternal, Question: "Which ticket reports the drop first?", Sources: []string{"tracker"}, Trigger: "E1.1 shows a reset",
			Why: "dates the regression", Resolves: "a ticket with a firmware version", Inputs: []string{"E1.1"}}, // asked twice: dropped
	}}}
	w := h.createResearch(nil)
	w = h.run(w.ID, 120)
	if w.State != StateReady {
		t.Fatalf("state %s: %s (seen %v)", w.State, w.Reason, crew.seen)
	}
	jobs, err := h.c.Store.View().ResearchJobs(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 || jobs[2].Wave != 2 || jobs[2].Role != ResearchInternal || jobs[0].Wave != 1 {
		t.Fatalf("jobs %+v", jobs)
	}
	var targeted *Attempt
	for _, a := range h.attempts(w.ID) {
		if researchRef(a) == jobs[2].ID {
			targeted = a
		}
	}
	var in struct {
		Evidence []LedgerEvidence `json:"evidence"`
	}
	if err := readJSONLoose(filepath.Join(targeted.ArtifactsDir, "inputs.json"), &in); err != nil || len(in.Evidence) != 1 || in.Evidence[0].ID != "E1.1" {
		t.Fatalf("inputs %+v, %v", in, err)
	}
	if !strings.Contains(crew.prompts[targeted.ID], "inputs.json") {
		t.Error("the targeted job's prompt does not name its inputs")
	}
	res := h.researchResult(w)
	if len(res.DroppedJobs) != 2 || !strings.Contains(res.DroppedJobs[0].Why, "repeats job "+jobs[0].ID) ||
		!strings.Contains(res.DroppedJobs[1].Why, "asked twice") {
		t.Errorf("dropped %+v", res.DroppedJobs)
	}
	if res.Used.Waves != 2 || res.Used.Jobs != 3 {
		t.Errorf("used %+v", res.Used)
	}
}

func TestResearch_BudgetCutsJobsAndWaves(t *testing.T) {
	h, crew := newResearchHarness(t)
	for i := 0; i < 3; i++ {
		crew.jobs = append(crew.jobs, JobRequest{Role: ResearchWeb, Question: fmt.Sprintf("extra question %d", i), Sources: []string{"web"}})
	}
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{{Role: ResearchWeb, Question: "more",
		Sources: []string{"web"}, Trigger: "E1.1", Why: "w", Resolves: "r"}}}}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	w = h.run(w.ID, 120)
	if w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	jobs, _ := h.c.Store.View().ResearchJobs(w.ID)
	if len(jobs) != 2 {
		t.Fatalf("quick runs at most 2 researchers in its one wave, ran %d jobs", len(jobs))
	}
	res := h.researchResult(w)
	if res.Stop.Code != StopBudget || res.Stop.By != "controller" {
		t.Errorf("stop %+v, want budget_exhausted by the controller", res.Stop)
	}
	over := 0
	for _, d := range res.DroppedJobs {
		if strings.Contains(d.Why, "over the budget") {
			over++
		}
	}
	if over != 4 {
		t.Errorf("dropped %+v, want 3 plan jobs and 1 later job over the budget", res.DroppedJobs)
	}
	if res.Used.Steps > res.Budget.MaxSteps {
		t.Errorf("used %d steps of %d", res.Used.Steps, res.Budget.MaxSteps)
	}
}

func TestResearch_Admission(t *testing.T) {
	b, _ := DepthBudget(DepthDeep)
	run := &researchRun{spec: &ResearchSpec{Budget: b}}
	atts := []*Attempt{{}} // the plan
	// max_parallel bounds the researchers at work, not the wave: the jobs
	// of the budget make the first wave.
	if n, _ := admission(b, run, atts, 1); n != b.MaxJobs {
		t.Errorf("first wave %d, want %d", n, b.MaxJobs)
	}
	if n, why := admission(b, run, atts, b.MaxWaves+1); n != 0 || !strings.Contains(why, "waves") {
		t.Errorf("past the last wave: %d %q", n, why)
	}
	for i := 0; i < b.MaxJobs-1; i++ {
		run.jobs = append(run.jobs, &ResearchJob{})
	}
	if n, _ := admission(b, run, atts, 2); n != 1 {
		t.Errorf("one job left: %d", n)
	}
	run.jobs = nil
	many := make([]*Attempt, b.MaxSteps-2-b.reserve()-1)
	for i := range many {
		many[i] = &Attempt{}
	}
	if n, why := admission(b, run, many, 2); n != 1 || !strings.Contains(why, "steps") {
		t.Errorf("one step left before the reserve: %d %q", n, why)
	}
	// The analysis and the decision give way to one job, not to none.
	for _, c := range []struct{ room, want int }{{2, 1}, {1, 1}, {0, 0}} {
		atts := make([]*Attempt, b.MaxSteps-b.reserve()-c.room)
		for i := range atts {
			atts[i] = &Attempt{}
		}
		if n, _ := admission(b, run, atts, 2); n != c.want {
			t.Errorf("%d steps before the reserve: %d jobs, want %d", c.room, n, c.want)
		}
	}
}

func TestDepthBudgets(t *testing.T) {
	for depth, want := range map[string][3]int{DepthQuick: {1, 2, 2}, DepthDeep: {2, 4, 8}, DepthExhaustive: {4, 6, 16}} {
		b, ok := DepthBudget(depth)
		if !ok || [3]int{b.MaxWaves, b.MaxParallel, b.MaxJobs} != want || b.validate() != nil {
			t.Errorf("%s = %+v, want waves/parallel/jobs %v", depth, b, want)
		}
		// The reserve always leaves room for a wave of one job.
		if b.MaxSteps < 4+b.reserve() {
			t.Errorf("%s leaves no room for a job", depth)
		}
	}
	if _, ok := DepthBudget("medium"); ok {
		t.Error("unknown depth")
	}
}

// --- outcomes and the audit -------------------------------------------------------

func TestResearch_FailedAuditRevisesWithAFreshAuditor(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.audit = func(r *AuditReport, n int) {
		if n == 1 {
			r.Verdict = AuditFail
			r.Findings = []AuditFinding{{ID: "A1", Claim: "C1", Problem: "overclaim", Detail: "too strong", Fix: "synthesis", Significant: true}}
		}
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	w = h.run(w.ID, 120)
	if w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	var audits, synths []*Attempt
	for _, a := range h.attempts(w.ID) {
		switch a.Role {
		case RoleAuditor:
			audits = append(audits, a)
		case RoleSynthesizer:
			synths = append(synths, a)
		}
	}
	if len(audits) != 2 || len(synths) != 2 || audits[0].SessionID == audits[1].SessionID || audits[1].SubjectAttemptID != synths[1].ID {
		t.Fatalf("audits %+v synths %+v", audits, synths)
	}
	for _, s := range h.f.sends {
		if s.id != h.attempts(w.ID)[0].SessionID {
			t.Errorf("a step was sent to session %s, not the lead's", s.id)
		}
	}
	if !strings.Contains(crew.prompts[synths[1].ID], "This is a revision") {
		t.Error("the revision does not get the audit's findings")
	}
	res := h.researchResult(w)
	if !res.Audit.Passed || res.Audit.Attempt != audits[1].ID || res.Audit.Rounds != 2 || res.Outcome != OutcomeAnswered {
		t.Errorf("result %+v", res.Audit)
	}
	if sha, _, _ := h.c.versionSHA(w, synths[1].ID); sha != res.Audit.Version {
		t.Error("the delivered version is not the one the last audit passed")
	}
}

func TestResearch_AuditThatNeverPassesIsNotVerified(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.audit = func(r *AuditReport, n int) {
		r.Verdict = AuditFail
		r.Findings = []AuditFinding{{ID: "A1", Claim: "C1", Problem: "unsupported", Detail: "the source says otherwise", Fix: "synthesis", Significant: true}}
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: 1})
	w = h.run(w.ID, 120)
	if w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	_, task, _, _ := h.c.load(w.ID)
	res := h.researchResult(w)
	if res.Outcome != OutcomePartial || res.SynthesisOutcome != OutcomeAnswered || res.Audit.Passed || res.Stop.Code != StopAuditRounds {
		t.Errorf("outcome %s (synthesis %s), audit %+v, stop %+v", res.Outcome, res.SynthesisOutcome, res.Audit, res.Stop)
	}
	if task.Acceptance == AccAccepted || !strings.Contains(w.Reason, "did not pass") {
		t.Errorf("acceptance %s reason %q", task.Acceptance, w.Reason)
	}
	doc, _ := os.ReadFile(h.c.ResultPath(w))
	if !strings.Contains(string(doc), "**not passed**") || !strings.Contains(string(doc), "Nothing above is verified") {
		t.Errorf("result.md presents an unverified answer as verified:\n%s", doc)
	}
}

func TestResearch_InconclusiveIsAnOutcome(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.synth = func(r *SynthesisReport, n int) {
		r.Outcome = OutcomeInconclusive
		r.Claims[0].Class, r.Coverage[0].Status = ClassHypothesis, "unanswered"
	}
	// The hypothesis cites evidence, so the audit still checks it.
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	w = h.run(w.ID, 80)
	_, task, _, _ := h.c.load(w.ID)
	res := h.researchResult(w)
	if w.State != StateReady || task.ExecState != ExecFinished || res.Outcome != OutcomeInconclusive || task.Acceptance != AccInconclusive {
		t.Errorf("state %s exec %s outcome %s acceptance %s", w.State, task.ExecState, res.Outcome, task.Acceptance)
	}
}

func TestResearch_AuditFindingThatNeedsEvidenceGoesBackToTheLead(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.audit = func(r *AuditReport, n int) {
		if n == 1 {
			r.Verdict = AuditFail
			r.Findings = []AuditFinding{{ID: "A1", Claim: "C1", Problem: "unsupported", Detail: "needs a second source", Fix: "research", Significant: true}}
		}
	}
	crew.directions = []DirectionReport{
		{Decision: DecisionSynthesize, Stop: StopCriteriaMet},
		{Decision: DecisionResearch, Jobs: []JobRequest{{Role: ResearchWeb, Question: "a second source for C1", Sources: []string{"web"},
			Trigger: "audit A1", Why: "C1 rests on one source", Resolves: "an independent source", Inputs: []string{"E1.1"}}}},
	}
	w := h.createResearch(nil)
	w = h.run(w.ID, 160)
	if w.State != StateReady {
		t.Fatalf("state %s: %s (seen %v)", w.State, w.Reason, crew.seen)
	}
	var direct []*Attempt
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleLead && a.Phase == PhaseDirect {
			direct = append(direct, a)
		}
	}
	if len(direct) != 3 || !strings.HasPrefix(researchRef(direct[1]), "audit-") {
		t.Fatalf("lead decisions %v", direct)
	}
	jobs, _ := h.c.Store.View().ResearchJobs(w.ID)
	if len(jobs) != 3 || jobs[2].Wave != 2 {
		t.Errorf("jobs %+v", jobs)
	}
}

// --- checks of what the agents report -------------------------------------------

func TestResearch_PlanMustKeepTheQuestionVerbatim(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.plan = func(r *ResearchPlanReport, n int) { r.Question = "Why does the link drop?" }
	w := h.createResearch(nil)
	w = h.run(w.ID, 20)
	atts := h.attempts(w.ID)
	if w.State != StateWaitingInput || len(atts) != 2 || !strings.HasPrefix(atts[0].Reason, sentBack) ||
		!strings.HasPrefix(atts[1].Reason, leadStuck) || !strings.Contains(atts[1].Reason, "verbatim") {
		t.Fatalf("state %s, steps %+v", w.State, atts)
	}
}

func TestResearch_RuntimeJobsAreAuthorizedAndLeased(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = []JobRequest{{Role: ResearchRuntime, Question: "does the link drop on dut1?", Sources: []string{"dut1"},
		Targets: []string{"dut1"}, Active: true}}
	spec := &ResearchSpec{Hosts: []string{"dut1"}}
	if err := checkJobRequest(crew.jobs[0], false, spec, nil); err == nil || !strings.Contains(err.Error(), "read only") {
		t.Errorf("an active job without authorization: %v", err)
	}
	if err := checkJobRequest(JobRequest{Role: ResearchRuntime, Question: "q", Sources: []string{"x"}, Targets: []string{"dut9"}}, false, spec, nil); err == nil {
		t.Error("a target the user did not name")
	}
	if err := checkJobRequest(JobRequest{Role: ResearchWeb, Question: "q", Sources: []string{"x"}, Inputs: []string{"E1.1"}}, false, spec, nil); err == nil {
		t.Error("a first-wave job with earlier evidence")
	}
	if err := checkJobRequest(JobRequest{Role: ResearchWeb, Question: "q", Sources: []string{"x"}}, true, spec, nil); err == nil {
		t.Error("a targeted job without trigger, why and resolves")
	}
	// Authorized: the job holds the device's lease while it runs.
	crew.inTurn["researcher/runtime"] = true
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick, Hosts: []string{"dut1"}, AllowChanges: "restart the radio"})
	h.run(w.ID, 6)
	leases, _ := h.c.Store.View().Leases()
	if len(leases) != 1 || leases[0].Resource != "device:dut1" {
		t.Fatalf("leases %+v", leases)
	}
	// A second workflow's job on the same device waits for it.
	h2 := &harness{t: t, repo: h.repo, c: h.c, f: h.f}
	w2 := h2.createResearch(&ResearchOptions{Depth: DepthQuick, Hosts: []string{"DUT1"}, AllowChanges: "restart"})
	crew.jobs[0].Targets = []string{"DUT1"}
	h.run(w2.ID, 6)
	for _, a := range h.attempts(w2.ID) {
		if a.Role == RoleResearcher && (a.ExecState != ExecQueued || !strings.Contains(a.Reason, "device:dut1")) {
			t.Errorf("the second job did not wait for the device: %s %q", a.ExecState, a.Reason)
		}
	}
	// The first job finishes: its lease is freed and the waiting job takes
	// it (and keeps it: its agent stays in its turn).
	for _, s := range h.f.sessions {
		if strings.Contains(s.title, w.ID) && strings.Contains(s.title, "-research-runtime") {
			s.info.Status = "waiting"
		}
	}
	if w = h.run(w.ID, 80); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	h.run(w2.ID, 6)
	if leases := mustLeases(t, h.c); len(leases) != 1 || leases[0].WorkflowID != w2.ID || leases[0].Resource != "device:dut1" {
		t.Fatalf("after the first job finished: leases %+v", leases)
	}
	// Cancel frees the device too.
	if _, err := h.c.Cancel(context.Background(), w2.ID); err != nil {
		t.Fatal(err)
	}
	if leases := mustLeases(t, h.c); len(leases) != 0 {
		t.Fatalf("after cancel: leases %+v", leases)
	}
	// So does a job that fails: it held the device while it ran.
	crew.inTurn["researcher/runtime"] = false
	crew.silent["researcher/runtime"] = 2
	w3 := h2.createResearch(&ResearchOptions{Depth: DepthQuick, Hosts: []string{"DUT1"}, AllowChanges: "restart"})
	if w3 = h.run(w3.ID, 30); w3.State != StateBlocked {
		t.Fatalf("a wave whose only job failed: %s: %s", w3.State, w3.Reason)
	}
	ran := 0
	for _, a := range h.attempts(w3.ID) {
		if a.Role == RoleResearcher {
			// The last one stands blocked for the wave: retry runs it again.
			if (a.ExecState != ExecFailed && a.ExecState != ExecBlocked) || a.SessionID == "" {
				t.Errorf("runtime step %s: %s, session %q", a.ID, a.ExecState, a.SessionID)
			}
			ran++
		}
	}
	if leases := mustLeases(t, h.c); ran != 2 || len(leases) != 0 {
		t.Errorf("%d runs of the failing job; leases %+v", ran, leases)
	}
}

func mustLeases(t *testing.T, c *Controller) []Lease {
	t.Helper()
	l, err := c.Store.View().Leases()
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestFindings_EvidenceRules(t *testing.T) {
	job := &ResearchJob{Role: ResearchRuntime, Request: JobRequest{Targets: []string{"dut1"}}}
	base := func() FindingsReport {
		return FindingsReport{Sources: []FoundSource{{Ref: "s1", Kind: "web", Locator: "https://x", Boundary: "external", Access: "read"}},
			Observations: []Observation{{Ref: "o1", Source: "s1", Statement: "x"}}, Searches: []Search{{Outcome: "results"}}}
	}
	if err := checkFindings(base(), nil); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*FindingsReport){
		"unread source":           func(r *FindingsReport) { r.Sources[0].Access = "denied" },
		"unknown access":          func(r *FindingsReport) { r.Sources[0].Access = "maybe" },
		"no boundary":             func(r *FindingsReport) { r.Sources[0].Boundary = "" },
		"unknown source":          func(r *FindingsReport) { r.Observations[0].Source = "s9" },
		"code without revision":   func(r *FindingsReport) { r.Sources[0].Kind = "repo" },
		"runtime without command": func(r *FindingsReport) { r.Sources[0].Kind = "host"; r.Observations[0].Target = "dut1" },
		"interpretation on air": func(r *FindingsReport) {
			r.Interpretations = []Interpretation{{Statement: "x", Observations: []string{"o7"}}}
		},
		"search without outcome":   func(r *FindingsReport) { r.Searches[0].Outcome = "" },
		"repeated observation ref": func(r *FindingsReport) { r.Observations = append(r.Observations, r.Observations[0]) },
	} {
		r := base()
		edit(&r)
		if err := checkFindings(r, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	r := base()
	r.Sources[0].Kind, r.Sources[0].Locator = "host", "dut2"
	r.Observations[0].Target, r.Observations[0].Version, r.Observations[0].Command, r.Observations[0].Observed = "dut2", "fw 1", "uptime", "2026-12-01T10:00:00Z"
	if err := checkFindings(r, nil); err != nil {
		t.Errorf("complete runtime evidence: %v", err)
	}
	if err := checkFindings(r, job); err == nil {
		t.Error("runtime evidence from a device outside the job")
	}
}

func TestSynthesisAndAudit_Integrity(t *testing.T) {
	l := Ledger{Question: LedgerQuestion{Subquestions: []Subquestion{{ID: "Q1", Mandatory: true}, {ID: "Q2"}}},
		Evidence: []LedgerEvidence{{ID: "E1.1", Kind: "observation"}, {ID: "E1.2", Kind: "interpretation"}}}
	good := func() SynthesisReport {
		return SynthesisReport{Outcome: OutcomeAnswered, Claims: []Claim{{ID: "C1", Statement: "s", Class: ClassConfirmed, Supports: []string{"E1.1"}, Basis: "b"}},
			Coverage: []QuestionCoverage{{Subquestion: "Q1", Status: "answered", Claims: []string{"C1"}}}}
	}
	if err := checkSynthesis(good(), l); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*SynthesisReport){
		"unknown evidence":          func(r *SynthesisReport) { r.Claims[0].Supports = []string{"E9.9"} },
		"confirmed by reading only": func(r *SynthesisReport) { r.Claims[0].Supports = []string{"E1.2"} },
		"likely without support":    func(r *SynthesisReport) { r.Claims[0].Class, r.Claims[0].Supports = ClassLikely, nil },
		"numeric confidence class":  func(r *SynthesisReport) { r.Claims[0].Class = "0.9" },
		"no basis":                  func(r *SynthesisReport) { r.Claims[0].Basis = "" },
		"answered with a gap":       func(r *SynthesisReport) { r.Coverage[0].Status = "partial" },
		"mandatory not covered":     func(r *SynthesisReport) { r.Coverage = nil },
		"unknown subquestion": func(r *SynthesisReport) {
			r.Coverage = append(r.Coverage, QuestionCoverage{Subquestion: "Q7", Status: "answered"})
		},
		"unknown outcome": func(r *SynthesisReport) { r.Outcome = "done" },
	} {
		r := good()
		edit(&r)
		if err := checkSynthesis(r, l); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	claims := good().Claims
	ok := AuditReport{Status: "done", Verdict: AuditPass, ReportSHA256: "v1", Checked: []string{"C1"}, Reopened: []string{"E1.1"}}
	if err := checkAudit(ok, "v1", claims, l); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*AuditReport){
		"another version":   func(r *AuditReport) { r.ReportSHA256 = "v0" },
		"claim not checked": func(r *AuditReport) { r.Checked = nil },
		"pass with significant": func(r *AuditReport) {
			r.Findings = []AuditFinding{{ID: "A1", Claim: "C1", Problem: "number", Fix: "synthesis", Significant: true}}
		},
		"unknown claim": func(r *AuditReport) {
			r.Findings = []AuditFinding{{ID: "A1", Claim: "C9", Problem: "number", Fix: "synthesis"}}
		},
		"unknown fix": func(r *AuditReport) {
			r.Findings = []AuditFinding{{ID: "A1", Claim: "C1", Problem: "number", Fix: "both"}}
		},
	} {
		r := ok
		edit(&r)
		if err := checkAudit(r, "v1", claims, l); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if (AuditReport{Status: "incomplete", Verdict: AuditPass}).Passed() {
		t.Error("an incomplete audit passed")
	}
}

func TestResearch_AuditOfAnotherVersionRunsAgainThenBlocks(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.audit = func(r *AuditReport, n int) { r.ReportSHA256 = strings.Repeat("0", 64) }
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	w = h.run(w.ID, 80)
	var audits []*Attempt
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleAuditor {
			audits = append(audits, a)
		}
	}
	if w.State != StateBlocked || len(audits) != 2 || !strings.HasPrefix(audits[0].Reason, ranOnceMore) ||
		audits[1].ExecState != ExecBlocked || !strings.Contains(audits[1].Reason, "not the version it was given") {
		t.Fatalf("state %s, audits %+v", w.State, audits)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); !errors.Is(err, os.ErrNotExist) {
		t.Error("an answer was delivered without an audit of it")
	}
}

// --- the ledger ---------------------------------------------------------------------

func TestLedger_RepeatsOfOneOriginalAreOneConfirmation(t *testing.T) {
	mk := func(seq int, id string, srcs ...FoundSource) jobFindings {
		job := &ResearchJob{ID: id, Seq: seq, Wave: 1, Role: ResearchWeb}
		a := &Attempt{ID: "a-" + id, ExecState: ExecFinished, FinishedAt: time.Unix(100, 0)}
		f := &FindingsReport{Status: "done", Sources: srcs}
		for i, s := range srcs {
			f.Observations = append(f.Observations, Observation{Ref: fmt.Sprintf("o%d", i+1), Source: s.Ref, Statement: "the same fact"})
		}
		return jobFindings{job: job, latest: a, from: a, findings: f}
	}
	paper := "https://doi.org/10.1000/XYZ.1"
	l := buildLedger(ledgerInput{workflowID: "wf", question: "q", jobs: []jobFindings{
		mk(1, "j1", FoundSource{Ref: "s1", Kind: "web", Locator: "https://blog.example.com/post/", Primary: paper, Access: "read"}),
		mk(2, "j2", FoundSource{Ref: "s1", Kind: "web", Locator: "http://news.example.net/a#top", Primary: "doi:10.1000/xyz.1", Access: "read"},
			FoundSource{Ref: "s2", Kind: "paper", Locator: "https://BLOG.example.com:443/post", Access: "read"}),
		mk(3, "j3", FoundSource{Ref: "s1", Kind: "standard", Locator: "https://std.example.org/spec", Access: "read"}),
	}, synthesis: &SynthesisReport{Claims: []Claim{
		{ID: "C1", Supports: []string{"E1.1", "E2.1", "E2.2"}},
		{ID: "C2", Supports: []string{"E1.1", "E3.1"}},
	}}})
	// The blog post found twice is one source; the paper is its original.
	if len(l.Sources) != 4 {
		t.Fatalf("%d sources, want blog, news, standard and the paper: %+v", len(l.Sources), l.Sources)
	}
	if l.Claims[0].Independent != 1 || l.Claims[1].Independent != 2 {
		t.Errorf("independent originals %d and %d, want 1 and 2", l.Claims[0].Independent, l.Claims[1].Independent)
	}
	if len(l.Shared) != 1 || len(l.Shared[0].Sources) != 3 || len(l.Shared[0].Jobs) != 2 {
		t.Errorf("shared originals %+v", l.Shared)
	}
	again := buildLedger(ledgerInput{workflowID: "wf", question: "q", jobs: []jobFindings{
		mk(1, "j1", FoundSource{Ref: "s1", Kind: "web", Locator: "https://blog.example.com/post/", Primary: paper, Access: "read"})}})
	if again.Sources[0].ID != l.Sources[0].ID || again.Evidence[0].ID != "E1.1" {
		t.Error("ids change when the ledger is built again")
	}
}

func TestSourceKeys(t *testing.T) {
	same := [][2]string{
		{"https://doi.org/10.1/ABC", "doi:10.1/abc"},
		{"https://Example.com:443/a/", "http://example.com/a"},
		{"https://example.com/a#frag", "https://example.com/a"},
	}
	for _, p := range same {
		if sourceKey("", p[0], "") != sourceKey("", p[1], "") {
			t.Errorf("%s and %s are different sources", p[0], p[1])
		}
	}
	if sourceKey("", "https://example.com/a?x=1", "") == sourceKey("", "https://example.com/a?x=2", "") {
		t.Error("different queries are one source")
	}
}

// --- reliability --------------------------------------------------------------------

func TestResearch_RepeatedDecisionMakesNoSecondWave(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = append(crew.jobs, crew.jobs[0]) // the same job twice in the plan
	w := h.createResearch(nil)
	h.run(w.ID, 2)
	w, task, atts, err := h.c.load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := h.c.loadResearch(task)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.jobs) != 2 {
		t.Fatalf("%d jobs from a plan asking for one twice", len(run.jobs))
	}
	plan := lastFinished(atts, RoleLead, PhasePlan)
	k, _ := LookupKind(KindResearch)
	// The same decision handled again (a duplicate event) adds nothing.
	if progressed, err := h.c.startWave(k, w, task, run, atts, 1, plan, crew.jobs); err != nil || progressed {
		t.Fatalf("second wave from the same step: %v %v", progressed, err)
	}
	err = h.c.Store.Update(func(tx *Tx) error {
		return tx.InsertResearchJob(&ResearchJob{ID: "x", WorkflowID: w.ID, TaskID: task.ID, Seq: 9, Wave: 1, Role: ResearchWeb,
			Origin: run.jobs[0].Origin, DedupeKey: "k", Request: JobRequest{}})
	})
	if err == nil {
		t.Error("a second job from the same origin was stored")
	}
	if jobs, _ := h.c.Store.View().ResearchJobs(w.ID); len(jobs) != 2 {
		t.Errorf("%d jobs", len(jobs))
	}
}

func TestResearch_RestartGoesOnWithoutDuplicates(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.inTurn["researcher/code"] = true
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	h.run(w.ID, 8)
	// A new controller on the same state: a restarted driver.
	h.c = &Controller{Store: h.c.Store, Sessions: h.f, Root: h.c.Root, TurnGrace: time.Nanosecond}
	crew.c = h.c
	for _, s := range h.f.sessions {
		if strings.Contains(s.title, "-research-code") {
			s.info.Status = "waiting"
		}
	}
	w = h.run(w.ID, 80)
	if w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	titles := map[string]int{}
	for _, l := range h.f.launches {
		titles[l.Title]++
	}
	for title, n := range titles {
		if n > 1 {
			t.Errorf("%s launched %d times", title, n)
		}
	}
	if jobs, _ := h.c.Store.View().ResearchJobs(w.ID); len(jobs) != 2 {
		t.Errorf("%d jobs after a restart", len(jobs))
	}
}

// A researcher whose first report cannot be used runs once more; what its
// first attempt writes later, or what either writes after it was accepted,
// changes nothing.
func TestResearch_LateReportsChangeNothing(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		if job.Role == ResearchWeb && n == 1 {
			r := defaultFindings(job, a)
			r.Observations[0].Source = "s9" // not a source of the report
			return r
		}
		return nil
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	w = h.run(w.ID, 80)
	if w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	var web []*Attempt
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleResearcher && researchLabel(a) == ResearchWeb {
			web = append(web, a)
		}
	}
	if len(web) != 2 || web[0].ExecState != ExecFailed || web[1].ExecState != ExecFinished {
		t.Fatalf("web attempts %+v", web)
	}
	before, _ := os.ReadFile(h.c.LedgerPath(w))
	for _, a := range web {
		late := defaultFindings(&ResearchJob{ID: "late", Role: ResearchWeb}, a)
		late.Observations[0].Statement = "LATE"
		crew.write(filepath.Join(a.ArtifactsDir, ReportFile), late)
	}
	_, task, atts, _ := h.c.load(w.ID)
	run, _ := h.c.loadResearch(task)
	l := h.c.researchLedger(w, run, atts)
	for _, e := range l.Evidence {
		if e.Statement == "LATE" {
			t.Fatal("a late report reached the evidence")
		}
		if e.Job == run.jobs[0].ID && e.Attempt != web[1].ID {
			t.Errorf("evidence of job %s from attempt %s, want the newest %s", e.Job, e.Attempt, web[1].ID)
		}
	}
	if len(before) == 0 {
		t.Error("no ledger was written")
	}
}

func TestResearch_FailedJobsAndRetry(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.silent["researcher/web"] = 2 // the web job fails: twice no report
	crew.inTurn["researcher/code"] = true
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	h.run(w.ID, 12)
	var failed *Attempt
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleResearcher && researchLabel(a) == ResearchWeb && a.ExecState == ExecFailed && strings.HasPrefix(a.Reason, "the job failed") {
			failed = a
		}
	}
	if failed == nil {
		t.Fatalf("no failed web job: %+v", h.attempts(w.ID))
	}
	p, err := h.c.ResearchProgress(w.ID)
	if err != nil || p.Jobs[0].State != "failed" || p.Phase != PhaseExplore {
		t.Fatalf("progress %+v, %v", p, err)
	}
	// While its wave explores, the failed job can be run again.
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Attempt: failed.ID})
	if err != nil || researchRef(next) != researchRef(failed) || next.Role != RoleResearcher {
		t.Fatalf("retry: %+v, %v", next, err)
	}
	crew.inTurn["researcher/code"] = false
	for _, s := range h.f.sessions {
		if strings.Contains(s.title, "-research-code") {
			s.info.Status = "waiting"
		}
	}
	w = h.run(w.ID, 80)
	if w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	// After its wave, it is not: the lead decides.
	h2, crew2 := newResearchHarness(t)
	crew2.silent["researcher/web"] = 2
	w2 := h2.createResearch(&ResearchOptions{Depth: DepthQuick})
	crew2.inTurn["analyst/analyst"] = true // the wave has ended; the analysis goes on
	h2.run(w2.ID, 30)
	tried := 0
	for _, a := range h2.attempts(w2.ID) {
		if a.Role == RoleResearcher && a.ExecState == ExecFailed && strings.HasPrefix(a.Reason, "the job failed") {
			tried++
			if _, err := h2.c.Retry(context.Background(), w2.ID, RetryOptions{Attempt: a.ID}); err == nil || !strings.Contains(err.Error(), "the lead decides") {
				t.Errorf("retry of a job of an ended wave: %v", err)
			}
		}
	}
	if w2, _ = h2.c.Store.View().Workflow(w2.ID); tried != 1 || w2.Phase != PhaseAnalyze {
		t.Errorf("%d failed jobs, phase %s", tried, w2.Phase)
	}
}

func TestResearch_WaveWithoutFindingsBlocksAndRetryRunsTheJob(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.silent["researcher/web"] = 2
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	w = h.run(w.ID, 30)
	if w.State != StateBlocked || !strings.Contains(w.Reason, "no job of wave 1 gave a usable report") {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 80)
	if w.State != StateReady {
		t.Fatalf("after retry: %s: %s", w.State, w.Reason)
	}
}

func TestResearch_PauseAndCancel(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.inTurn["researcher/web"] = true
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	if err := h.c.Pause(w.ID); err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 5)
	if len(h.f.launches) != 0 {
		t.Errorf("a paused workflow launched %d sessions", len(h.f.launches))
	}
	if err := h.c.Resume(w.ID); err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 6)
	if p, _ := h.c.ResearchProgress(w.ID); len(p.Jobs) != 2 || p.Jobs[0].State != "running" {
		t.Fatalf("after resume: %+v", p.Jobs)
	}
	if _, err := h.c.Cancel(context.Background(), w.ID); err != nil {
		t.Fatal(err)
	}
	p, err := h.c.ResearchProgress(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range p.Jobs {
		if j.State != "cancelled" && j.State != "done" {
			t.Errorf("job %s is %s after cancel", j.ID, j.State)
		}
	}
	for _, s := range h.f.sessions {
		if s.info.Status != "stopped" {
			t.Errorf("session %s still %s", s.title, s.info.Status)
		}
	}
}

func TestResearch_ProgressShowsTheRun(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.inTurn["researcher/code"] = true
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	h.run(w.ID, 10)
	p, err := h.c.ResearchProgress(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Question != researchQuestion || p.Depth != DepthQuick || p.Phase != PhaseExplore || p.Wave != 1 || len(p.Jobs) != 2 {
		t.Fatalf("progress %+v", p)
	}
	if len(p.Directions) != 1 || p.Directions[0] != crew.jobs[1].Question || p.Jobs[0].State != "done" || p.Jobs[0].Findings == "" {
		t.Errorf("directions %v jobs %+v", p.Directions, p.Jobs)
	}
	if len(p.Agents) != 8 || p.MandatoryTotal != 1 || p.Availability["read"] != 1 {
		t.Errorf("agents %d mandatory %d availability %v", len(p.Agents), p.MandatoryTotal, p.Availability)
	}
	for _, a := range p.Agents {
		if a.Effort != "xhigh" || a.Role == "" {
			t.Errorf("agent %+v", a)
		}
	}
	if s := strings.Join(p.Summary(), "\n"); !strings.Contains(s, "wave 1 of 1") || !strings.Contains(s, "no results 1") {
		t.Errorf("summary %q", s)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Assignment: &Assignment{Tool: "claude"}}); err == nil {
		t.Error("a research step was reassigned")
	}
}

func TestResearch_ReportNamesNoRepository(t *testing.T) {
	h, _ := newResearchHarness(t)
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	h.run(w.ID, 80)
	r, err := h.c.BuildReport(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	md := r.Markdown()
	if r.ResultFile != h.c.ResultPath(w) || !strings.Contains(md, "research needs no repository") || strings.Contains(md, "target ``") {
		t.Errorf("report:\n%s", md)
	}
}

// A job that failed may be asked for again, and so may a job that ran,
// with a changed method; the same job unchanged is not run twice.
func TestResearch_LeadAsksAgainForAFailedJob(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.silent["researcher/web"] = 2 // the web job of wave 1 fails
	again := crew.jobs[0]
	again.Trigger, again.Why, again.Resolves = "the web job failed", "Q1 has no external source", "a vendor statement"
	changed := crew.jobs[1]
	changed.Trigger, changed.Why, changed.Resolves, changed.Changed = "E2.1", "the history is thin", "the first bad commit", "search the history with git log -S"
	same := crew.jobs[1]
	same.Trigger, same.Why, same.Resolves = "E2.1", "to be sure", "the same answer"
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{again, changed, same}}}
	crew.synth = func(r *SynthesisReport, n int) { r.Claims[0].Supports = []string{"E2.1", "E3.1"} }
	w := h.createResearch(nil)
	w = h.run(w.ID, 160)
	if w.State != StateReady {
		t.Fatalf("state %s: %s (seen %v)", w.State, w.Reason, crew.seen)
	}
	jobs, err := h.c.Store.View().ResearchJobs(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 4 || jobs[2].DedupeKey != jobs[0].DedupeKey || jobs[3].Request.Changed == "" || jobs[2].Wave != 2 {
		t.Fatalf("jobs %d: %+v", len(jobs), jobs)
	}
	res := h.researchResult(w)
	if len(res.DroppedJobs) != 1 || !strings.Contains(res.DroppedJobs[0].Why, "repeats job "+jobs[1].ID) {
		t.Errorf("dropped %+v", res.DroppedJobs)
	}
}
