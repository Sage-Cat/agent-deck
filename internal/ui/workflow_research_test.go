package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func wfResearchKind(t *testing.T) workflow.Kind {
	t.Helper()
	k, ok := workflow.LookupKind(workflow.KindResearch)
	if !ok || k.Family != workflow.FamilyResearch {
		t.Fatal("no research kind in the catalog")
	}
	return k
}

const wfResearchQuestion = "Чому DUT втрачає backhaul після зміни каналу, і з якої версії прошивки це почалося — і чи це стосується всіх моделей?"

// researchWorkflowView is a research workflow in its first wave: the web
// job done, the code job running, the runtime job failed.
func researchWorkflowView() (workflow.View, workflowDetail) {
	lead := wfKindAttempt("wfr1-01", 1, workflow.RoleLead, workflow.ExecFinished, "Research - backhaul", "claude-opus-5-5")
	lead.SessionID = "sess-lead"
	web := wfKindAttempt("wfr1-02", 2, workflow.RoleResearcher, workflow.ExecFinished, "wfr1-02-research-web", "claude-opus-5-5")
	web.SessionID = "sess-web"
	code := wfKindAttempt("wfr1-03", 3, workflow.RoleResearcher, workflow.ExecRunning, "wfr1-03-research-code", "gpt-6.2-astra")
	code.SessionID = "sess-code"
	rt := wfKindAttempt("wfr1-04", 4, workflow.RoleResearcher, workflow.ExecFailed, "wfr1-04-research-runtime", "gpt-6.2-astra")
	rt.SessionID, rt.Reason = "sess-rt", "the job failed: it stopped without writing its report"
	b, _ := workflow.DepthBudget(workflow.DepthDeep)
	v := workflow.View{
		Workflow: &workflow.Workflow{ID: "wfr1", Title: "backhaul", State: workflow.StateActive, Phase: workflow.PhaseExplore},
		Task:     &workflow.Task{Kind: workflow.KindResearch}, Kind: workflow.KindResearch,
		Attempts: []*workflow.Attempt{lead, web, code, rt}, Running: []*workflow.Attempt{code},
		LeadSessionID: "sess-lead", ResultPath: "/w/wfr1/result.md",
	}
	p := &workflow.ResearchProgress{Question: wfResearchQuestion, Depth: workflow.DepthDeep, Budget: b, Phase: workflow.PhaseExplore, Wave: 1,
		Used: workflow.ResearchUsed{Waves: 1, Jobs: 3, Steps: 4},
		Agents: []workflow.ResearchAgent{{Label: "lead", Role: "research lead", Tool: "claude", Model: "claude-opus-5-5", Effort: "xhigh"},
			{Label: "web", Role: "web and literature research", Tool: "claude", Model: "claude-opus-5-5", Effort: "xhigh", Account: "work"}},
		Jobs: []workflow.ResearchJobView{
			{ID: "wfr1-j01", Wave: 1, Role: "web", Question: "what the standard says", State: "done", Attempt: "wfr1-02", Findings: "/w/wfr1/research/accepted/wfr1-02.json"},
			{ID: "wfr1-j02", Wave: 1, Role: "code", Question: "how the switch is handled", State: "running", Attempt: "wfr1-03"},
			{ID: "wfr1-j03", Wave: 1, Role: "runtime", Question: "what dut1 logs", State: "failed", Attempt: "wfr1-04", Reason: rt.Reason},
		},
		Directions:        []string{"how the switch is handled"},
		MandatoryAnswered: 1, MandatoryTotal: 3, Contradictions: 1,
		Availability: map[string]int{"read": 4, "denied": 1, "no_results": 2},
		Blocked:      []workflow.ResearchStep{}, Result: "/w/wfr1/result.md", Evidence: "/w/wfr1/research/evidence.json",
	}
	return v, workflowDetail{ID: "wfr1", Research: p}
}

func TestWorkflowDialog_ResearchAsksForTheQuestionOnly(t *testing.T) {
	d := newWorkflowDialog(wfResearchKind(t), "/home/u/notes")
	if want := []workflowDialogField{wfFieldGoal, wfFieldDepth, wfFieldContext, wfFieldHosts, wfFieldProject}; len(d.order) != len(want) || d.order[0] != wfFieldGoal {
		t.Fatalf("order %v, want %v", d.order, want)
	}
	if d.field() != wfFieldGoal {
		t.Error("the form does not start on the question")
	}
	if _, err := d.options(); err == nil || !strings.Contains(err.Error(), "question") {
		t.Errorf("an empty question: %v", err)
	}
	q := "  Why does it drop?\nSince when?  "
	wfTypeInto(d, wfFieldGoal, q)
	o, err := d.options()
	if err != nil {
		t.Fatal(err)
	}
	if o.Kind != workflow.KindResearch || o.Goal != q || o.Repo != "/home/u/notes" || o.Research == nil || o.Research.Depth != "" ||
		o.TargetRef != "" || o.Profile.Checks != nil {
		t.Fatalf("options %+v (research %+v)", o, o.Research)
	}
	wfTypeInto(d, wfFieldDepth, "Exhaustive")
	wfTypeInto(d, wfFieldContext, "the DUT is an extender")
	if o, err = d.options(); err != nil || o.Research.Depth != workflow.DepthExhaustive || o.Research.Context != "the DUT is an extender" {
		t.Errorf("options %+v, %v", o.Research, err)
	}
	wfTypeInto(d, wfFieldDepth, "huge")
	if _, err := d.options(); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Errorf("an unknown depth: %v", err)
	}
	d.setSize(120, 40)
	view := stripAnsi(d.View())
	assertContains(t, view, "Research", "Question", "Depth", "Context", "Hosts", "Directory")
	for _, absent := range []string{"Target", "Done when", "Check", "Manuscript"} {
		if strings.Contains(view, absent+" ") {
			t.Errorf("the research form shows %q", absent)
		}
	}
}

// The research form takes, like --hosts, the machines and devices the
// research may inspect, comma-separated; empty, it names none. The
// question stays the only field it needs.
func TestWorkflowDialog_ResearchTakesHosts(t *testing.T) {
	d := newWorkflowDialog(wfResearchKind(t), "/home/u/notes")
	wfTypeInto(d, wfFieldHosts, "dut1")
	if _, err := d.options(); err == nil || !strings.Contains(err.Error(), "question") {
		t.Errorf("hosts without a question: %v", err)
	}
	wfTypeInto(d, wfFieldGoal, "Why does dut1 drop the link?")
	o, err := d.options()
	if err != nil || len(o.Research.Hosts) != 1 || o.Research.Hosts[0] != "dut1" {
		t.Fatalf("one host: %+v, %v", o.Research, err)
	}
	wfTypeInto(d, wfFieldHosts, " dut1, lab-router ,, ")
	if o, err = d.options(); err != nil || strings.Join(o.Research.Hosts, "|") != "dut1|lab-router" {
		t.Fatalf("two hosts: %+v, %v", o.Research, err)
	}
	wfTypeInto(d, wfFieldHosts, "")
	if o, err = d.options(); err != nil || o.Research.Hosts != nil || o.Research.AllowChanges != "" {
		t.Fatalf("no host: %+v, %v", o.Research, err)
	}
}

func TestWorkflowCatalog_ShowsResearch(t *testing.T) {
	k := wfResearchKind(t)
	cat := workflow.Catalog()
	i := len(cat) - 1
	if cat[i].ID != workflow.KindResearch {
		t.Fatalf("research is not the last catalog row: %s", cat[i].ID)
	}
	got := stripAnsi(strings.Join(workflowCatalogRows(cat, i, true, 300, true), "\n"))
	assertContains(t, got, "› "+k.Title, k.Price, k.Agents(), "answers a question with evidence")
	p, _ := panelWith(t, nil, nil)
	p.SetRepoDefault("/repo")
	p.catCursor = i
	if _, cmd := p.Update(wfKey("enter")); cmd != nil || p.dialog == nil || p.dialog.kind.ID != workflow.KindResearch {
		t.Fatalf("enter on research: dialog %v cmd %v", p.dialog, cmd)
	}
}

func TestWorkflowResearchBlock(t *testing.T) {
	v, d := researchWorkflowView()
	for _, width := range []int{40, 70, 120} {
		rows := workflowBlockLines(v, d, width)
		for _, r := range rows {
			if w := cellWidth(r); w > width {
				t.Errorf("width %d: row is %d cells: %q", width, w, stripAnsi(r))
			}
		}
	}
	got := stripAnsi(strings.Join(workflowBlockLines(v, d, 200), "\n"))
	assertContains(t, got, "Q: Чому DUT втрачає backhaul", "depth deep · phase explore · wave 1 of 2 · jobs 3 of 8",
		"lead Opus 5.5 (xhigh)", "web Opus 5.5 (xhigh, work)", "mandatory subquestions answered 1 of 3", "unresolved contradictions 1",
		"read 4, denied 1, no results 2", "active: how the switch is handled", "w1 web", "w1 runtime", "failed: the job failed",
		"evidence of wfr1-j01")
	narrow := stripAnsi(strings.Join(workflowBlockLines(v, d, 40), "\n"))
	if !strings.Contains(narrow, "…") {
		t.Error("a long question is not cut at the display width")
	}
	ready, rd := researchWorkflowView()
	ready.Workflow.State, ready.Workflow.Phase = workflow.StateReady, workflow.PhaseDone
	rd.Research.Outcome, rd.Research.Audit, rd.Research.Stop = workflow.OutcomePartial, "not passed", workflow.StopAuditRounds
	assertContains(t, stripAnsi(strings.Join(workflowBlockLines(ready, rd, 200), "\n")), "result: /w/wfr1/result.md",
		"outcome partial · audit not passed · stopped: audit_rounds_exhausted", "evidence: /w/wfr1/research/evidence.json")
}

func TestWorkflowPanel_ResearchStepsOpenRetryAndNoDiff(t *testing.T) {
	v, d := researchWorkflowView()
	p, src := panelWith(t, []workflow.View{v}, map[string]workflowDetail{"wfr1": d})
	p.details["wfr1"] = d
	p.SetSize(180, 40)
	assertContains(t, stripAnsi(p.View()), "←/→ step")
	if strings.Contains(stripAnsi(p.View()), "d diff") {
		t.Error("a research workflow offers a diff")
	}
	// o opens the selected step's own session.
	p.Update(wfKey("l"))
	_, cmd := p.Update(wfKey("o"))
	if got, ok := cmd().(workflowJumpMsg); !ok || got.sessionID != "sess-code" {
		t.Fatalf("o opened %+v, want the code researcher's session", got)
	}
	// r on the failed job retries that job.
	p.Update(wfKey("l"))
	_, cmd = p.Update(wfKey("r"))
	if cmd == nil {
		t.Fatal("r did nothing on a failed job")
	}
	_, _ = p.Handle(cmd())
	if calls := strings.Join(src.called(), " "); !strings.Contains(calls, "retry:wfr1wfr1-04") {
		t.Errorf("calls %s, want a retry of wfr1-04", calls)
	}
	// r on a running job with nothing stuck does nothing.
	p.Update(wfKey("l"))
	p.Update(wfKey("l"))
	if _, cmd = p.Update(wfKey("r")); cmd != nil {
		t.Error("r retried a running job")
	}
	if _, cmd = p.Update(wfKey("d")); cmd != nil {
		t.Error("d read a diff of a research workflow")
	}
	assertContains(t, stripAnsi(p.View()), "no diff")
}

// With no session selected the directory is empty: the question alone
// creates the research, which starts from the current directory as the CLI
// does.
func TestWorkflowDialog_ResearchNeedsNoDirectory(t *testing.T) {
	d := newWorkflowDialog(wfResearchKind(t), "")
	wfTypeInto(d, wfFieldGoal, "What caused the change?")
	o, err := d.options()
	if err != nil {
		t.Fatalf("the question alone: %v", err)
	}
	if o.Repo != "" || o.Goal != "What caused the change?" {
		t.Errorf("options %+v", o)
	}
}

// In a list longer than the panel, the window follows the chosen job down
// and back up.
func TestWorkflowPanel_TheChosenResearchJobStaysInView(t *testing.T) {
	v, d := researchWorkflowView()
	base := d.Research.Jobs[0]
	for i := range 20 {
		job := base
		job.ID = fmt.Sprintf("j%02d", i+10)
		job.Attempt = fmt.Sprintf("wfr1-%02d", i+10)
		job.Question = fmt.Sprintf("question number %d", i+10)
		d.Research.Jobs = append(d.Research.Jobs, job)
		a := *v.Attempts[1]
		a.ID = job.Attempt
		v.Attempts = append(v.Attempts, &a)
	}
	p, _ := panelWith(t, []workflow.View{v}, map[string]workflowDetail{"wfr1": d})
	p.details["wfr1"] = d
	p.SetSize(100, 24)
	p.Update(wfKey("h")) // the last job
	if view := stripAnsi(p.View()); !strings.Contains(view, "question number 29") {
		t.Fatalf("the last job is out of view:\n%s", view)
	}
	p.Update(wfKey("l")) // back to the first
	if view := stripAnsi(p.View()); !strings.Contains(view, "Research") || !strings.Contains(view, d.Research.Jobs[0].Question) {
		t.Fatalf("the first job is out of view:\n%s", view)
	}
}

// r on a step the user chose retries that step or says why it cannot; it
// never retries another step instead.
func TestWorkflowPanel_ResearchRetryKeepsTheChosenStep(t *testing.T) {
	v, d := researchWorkflowView()
	blocked := v.Attempts[3]
	blocked.ExecState = workflow.ExecBlocked
	v.Running = append(v.Running, blocked)
	d.Research.Jobs[2].State = "blocked"
	p, src := panelWith(t, []workflow.View{v}, map[string]workflowDetail{"wfr1": d})
	p.details["wfr1"] = d
	p.SetSize(180, 40)
	p.Update(wfKey("h"))
	if p.stepSel != v.Attempts[2].ID {
		t.Fatalf("selected %q, want %q", p.stepSel, v.Attempts[2].ID)
	}
	if _, cmd := p.Update(wfKey("r")); cmd != nil {
		msg := cmd()
		t.Fatalf("r on running step %s retried another step: %+v, calls %v", p.stepSel, msg, src.called())
	}
	assertContains(t, stripAnsi(p.View()), v.Attempts[2].ID)
	// With the blocked step chosen, r retries it.
	p.Update(wfKey("l"))
	if p.stepSel != blocked.ID {
		t.Fatalf("selected %q, want %q", p.stepSel, blocked.ID)
	}
	_, cmd := p.Update(wfKey("r"))
	if cmd == nil {
		t.Fatal("r did nothing on the blocked step")
	}
	_, _ = p.Handle(cmd())
	if calls := strings.Join(src.called(), " "); !strings.Contains(calls, "retry:wfr1"+blocked.ID) {
		t.Errorf("calls %s, want a retry of %s", calls, blocked.ID)
	}
}

// Every role's assignment shows on a wide panel: the agents wrap, never
// cut.
func TestWorkflowPanel_ResearchShowsEveryAgent(t *testing.T) {
	v, d := researchWorkflowView()
	k := wfResearchKind(t)
	d.Research.Agents = nil
	slots := append([]workflow.Slot{k.Lead}, k.Peers...)
	slots = append(slots, k.Analyst, k.Synthesizer, k.Auditor)
	for _, slot := range slots {
		d.Research.Agents = append(d.Research.Agents, workflow.ResearchAgent{
			Label: slot.Label, Role: slot.Name, Tool: slot.Assignment.Tool,
			Model: slot.Assignment.Model, Effort: slot.Assignment.Effort,
		})
	}
	p, _ := panelWith(t, []workflow.View{v}, map[string]workflowDetail{"wfr1": d})
	p.details["wfr1"] = d
	for _, width := range []int{220, 120} {
		p.SetSize(width, 40)
		got := stripAnsi(p.View())
		for _, slot := range slots {
			want := slot.Label + " " + workflow.ModelName(slot.Assignment.Model) + " (" + slot.Assignment.Effort + ")"
			if !strings.Contains(strings.Join(strings.Fields(strings.ReplaceAll(got, "│", " ")), " "), want) {
				t.Errorf("%d columns: %q is not shown:\n%s", width, want, got)
			}
		}
	}
}

// The evidence path of the chosen job can be read whole on a narrow
// panel: it wraps, never cut.
func TestWorkflowPanel_ResearchEvidencePathWraps(t *testing.T) {
	v, d := researchWorkflowView()
	d.Research.Jobs[0].Findings = "/home/example/.local/share/agent-deck/profiles/default/workflows/wfr1/research/accepted/wfr1-02.json"
	p, _ := panelWith(t, []workflow.View{v}, map[string]workflowDetail{"wfr1": d})
	p.details["wfr1"] = d
	p.SetSize(80, 40)
	got := stripAnsi(p.View())
	if !strings.Contains(got, "wfr1-02.json") {
		t.Fatalf("the evidence path is cut:\n%s", got)
	}
}
