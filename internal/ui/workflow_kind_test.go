package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func wfKindAttempt(id string, seq int, role workflow.Role, state workflow.ExecState, title, model string) *workflow.Attempt {
	return &workflow.Attempt{ID: id, Seq: seq, Role: role, ExecState: state, SessionTitle: title, Assignment: workflow.Assignment{Tool: "codex", Model: model, Effort: "xhigh"}}
}

// kindWorkflowView is a review under way: the lead runs, one peer runs, the
// other is blocked, a finished peer is no longer listed.
func kindWorkflowView() workflow.View {
	lead := wfKindAttempt("wfk1-01", 1, workflow.RoleLead, workflow.ExecRunning, "Review: auth (wfk1)", "claude-opus-5-5")
	lead.SessionID = "sess-lead"
	sol := wfKindAttempt("wfk1-02", 2, workflow.RolePeer, workflow.ExecRunning, "wfk1-02-review-sol", "gpt-6.2-sol")
	sonnet := wfKindAttempt("wfk1-03", 3, workflow.RolePeer, workflow.ExecBlocked, "", "claude-sonnet-5-5")
	sonnet.Reason = "session exited before writing its report"
	done := wfKindAttempt("wfk1-04", 4, workflow.RolePeer, workflow.ExecFinished, "x", "m")
	return workflow.View{
		Workflow: &workflow.Workflow{ID: "wfk1", Title: "auth rewrite", State: workflow.StateBlocked, Phase: workflow.PhaseReview,
			Reason: "a step needs you"},
		Task:          &workflow.Task{Kind: "review"},
		Kind:          "review",
		Attempts:      []*workflow.Attempt{lead, sol, sonnet, done},
		Running:       []*workflow.Attempt{lead, sol, sonnet},
		LeadSessionID: "sess-lead",
		ResultPath:    "/w/wfk1/result.md",
	}
}

func TestWorkflowKindBlock(t *testing.T) {
	blocked := kindWorkflowView()
	ready := kindWorkflowView()
	ready.Workflow.State, ready.Workflow.Phase, ready.Workflow.Reason = workflow.StateReady, workflow.PhaseDone, ""
	ready.Running = nil
	twoStuck := kindWorkflowView()
	twoStuck.Running[1].ExecState, twoStuck.Running[1].Reason = workflow.ExecWaitingInput, "asks a question"
	running := kindWorkflowView()
	running.Workflow.State, running.Workflow.Reason = workflow.StateActive, ""
	running.Running = running.Running[:2]

	tests := []struct {
		name string
		v    workflow.View
		sel  string
		want []string
	}{
		{"blocked step is listed with its reason", blocked, "", []string{
			"  a step needs you",
			"   ● lead  running  Opus 5.5 (xhigh) · Review: auth (wfk1)",
			"   ● peer  running  Sol 6.2 (xhigh) · wfk1-02-review-sol",
			"   ! peer  blocked: session exited before writing its report  Sonnet 5.5 (xhigh)",
		}},
		{"running steps only", running, "", []string{
			"   ● lead  running  Opus 5.5 (xhigh) · Review: auth (wfk1)",
			"   ● peer  running  Sol 6.2 (xhigh) · wfk1-02-review-sol",
		}},
		{"two stuck steps mark the one retry takes", twoStuck, "", []string{
			"  a step needs you",
			"   ● lead  running  Opus 5.5 (xhigh) · Review: auth (wfk1)",
			"   ! peer  waiting input: asks a question  Sol 6.2 (xhigh) · wfk1-02-review-sol",
			"  ›! peer  blocked: session exited before writing its report  Sonnet 5.5 (xhigh)",
		}},
		{"the chosen stuck step is the marked one", twoStuck, "wfk1-02", []string{
			"  ›! peer  waiting input: asks a question  Sol 6.2 (xhigh) · wfk1-02-review-sol",
			"   ! peer  blocked: session exited before writing its report  Sonnet 5.5 (xhigh)",
		}},
		{"ready shows the result path", ready, "", []string{
			"  result: /w/wfk1/result.md",
			"  o opens the lead session",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Join(wfRows(workflowBlockLinesFor(tt.v, workflowDetail{}, tt.sel, 90)), "\n")
			assertContains(t, got, tt.want...)
		})
	}
}

func TestWorkflowKindHeader(t *testing.T) {
	mk := func(edit func(w *workflow.Workflow)) workflow.View {
		v := kindWorkflowView()
		edit(v.Workflow)
		return v
	}
	tests := []struct {
		name string
		v    workflow.View
		want []string
	}{
		{"blocked needs the user", kindWorkflowView(), []string{"! Review auth rewrite", "blocked · review"}},
		{"running shows the phase", mk(func(w *workflow.Workflow) { w.State, w.Phase = workflow.StateActive, workflow.PhaseReview }), []string{"Review auth rewrite", "running · review"}},
		{"ready", mk(func(w *workflow.Workflow) { w.State = workflow.StateReady }), []string{"✔ Review auth rewrite", "ready for you"}},
		{"paused", mk(func(w *workflow.Workflow) { w.State, w.Paused = workflow.StateActive, true }), []string{"‖ Review auth rewrite", "paused · review"}},
		{"deep kind", func() workflow.View { v := kindWorkflowView(); v.Kind = "review-deep"; return v }(), []string{"Deep review auth rewrite"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripAnsi(workflowHeaderLine(tt.v, false, 70))
			assertContains(t, got, tt.want...)
			if strings.Contains(got, "attempt ") {
				t.Errorf("a built-in workflow has no fix attempts: %q", got)
			}
		})
	}
}

func TestWorkflowCatalogNames(t *testing.T) {
	cat := workflow.Catalog()
	rows := workflowCatalogNames(cat, 1, true, 100)
	if len(rows) != len(cat) {
		t.Fatalf("%d rows for %d kinds, want one each", len(rows), len(cat))
	}
	got := stripAnsi(strings.Join(rows, "\n"))
	for _, k := range cat {
		assertContains(t, got, k.Title, k.Price)
	}
	assertContains(t, got, "› Deep review")
	for _, width := range []int{30, 50, 80} {
		for _, r := range workflowCatalogNames(cat, 0, false, width) {
			if w := cellWidth(r); w > width {
				t.Errorf("width %d: row is %d cells wide: %q", width, w, stripAnsi(r))
			}
		}
	}
}

// TestWorkflowPanel_TabsShowOnlyTheirPart: the catalog tab is the built-in
// workflows by name and price, nothing about their agents and no list of
// workflows; the workflows tab is that list without the catalog.
func TestWorkflowPanel_TabsShowOnlyTheirPart(t *testing.T) {
	run, rd := runningWorkflowView()
	p, _ := panelWith(t, []workflow.View{run}, map[string]workflowDetail{"wfa1": rd})
	p.inList = false

	got := stripAnsi(p.View())
	for _, k := range p.catalog {
		assertContains(t, got, k.Title, k.Price)
		if strings.Contains(got, k.Agents()) {
			t.Errorf("the catalog shows the agents of %s", k.ID)
		}
		if first := strings.SplitN(k.Summary, ";", 2)[0]; strings.Contains(got, first) {
			t.Errorf("the catalog shows the summary of %s", k.ID)
		}
	}
	for _, unwanted := range []string{"Prices are rough estimates", "wf steering-fix"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("the catalog tab shows %q", unwanted)
		}
	}

	p.Update(wfKey("tab"))
	got = stripAnsi(p.View())
	assertContains(t, got, "wf steering-fix")
	for _, k := range p.catalog {
		if strings.Contains(got, k.Price) {
			t.Errorf("the workflows tab shows the catalog row of %s", k.ID)
		}
	}
}

func TestWorkflowPanel_CatalogNavigation(t *testing.T) {
	run, rd := runningWorkflowView()
	p, _ := panelWith(t, []workflow.View{run}, map[string]workflowDetail{"wfa1": rd})
	p.inList = false // opened on the catalog
	last := len(p.catalog) - 1
	type navStep struct {
		key      string
		inList   bool
		catCurs  int
		selected string
	}
	var steps []navStep
	for i := 1; i <= last; i++ {
		steps = append(steps, navStep{"down", false, i, ""})
	}
	steps = append(steps,
		navStep{"down", true, last, "wfa1"}, // past the last kind: into the list
		navStep{"up", false, last, ""},      // above the first workflow: back to the catalog
	)
	for i := last - 1; i >= 0; i-- {
		steps = append(steps, navStep{"k", false, i, ""})
	}
	steps = append(steps, []navStep{
		{"k", false, 0, ""}, // stays on the first
		{"tab", true, 0, "wfa1"},
		{"tab", false, 0, ""},
		{"G", false, last, ""},
		{"g", false, 0, ""},
		{"tab", true, 0, "wfa1"},
		{"g", true, 0, "wfa1"}, // g on the first workflow stays in the list
		{"G", true, 0, "wfa1"},
		{"tab", false, 0, ""},
	}...)
	for i, s := range steps {
		cmd := p.Update
		_, c := cmd(wfKey(s.key))
		if c != nil {
			_, _ = p.Handle(c())
		}
		if p.inList != s.inList || p.catCursor != s.catCurs {
			t.Fatalf("step %d (%s): inList=%v catalog=%d, want %v %d", i, s.key, p.inList, p.catCursor, s.inList, s.catCurs)
		}
		if s.inList && p.SelectedID() != s.selected {
			t.Fatalf("step %d (%s): selected %q, want %q", i, s.key, p.SelectedID(), s.selected)
		}
	}
	// Workflow actions do nothing while the catalog has the focus.
	_, cmd := p.Update(wfKey("x"))
	if cmd != nil || p.mode != workflowModeList {
		t.Error("x acted on a workflow while the catalog had the focus")
	}
	// Without workflows the list cannot take the focus.
	empty, _ := panelWith(t, nil, nil)
	empty.Update(wfKey("tab"))
	empty.Update(wfKey("down"))
	empty.Update(wfKey("down"))
	if empty.inList {
		t.Error("the focus entered an empty list")
	}
	// A list that empties out while it has the focus hands it back.
	run2, _ := runningWorkflowView()
	p2, _ := panelWith(t, []workflow.View{run2}, nil)
	p2.SetViews(nil, nil)
	if p2.inList {
		t.Error("the focus stayed in a list that emptied")
	}
}

func TestWorkflowPanel_EnterOpensTheFormOfTheHighlightedKind(t *testing.T) {
	p, _ := panelWith(t, nil, nil)
	p.SetRepoDefault("/repo")
	p.Update(wfKey("down"))
	_, cmd := p.Update(wfKey("enter"))
	if p.mode != workflowModeCreate || p.dialog == nil || p.dialog.kind.ID != workflow.KindReviewDeep {
		t.Fatalf("mode=%v dialog=%v", p.mode, p.dialog)
	}
	if cmd != nil {
		t.Error("a review's form must not read the current branch: its target is not a branch")
	}
	assertContains(t, stripAnsi(p.View()), "Deep review", workflow.Catalog()[1].Price)
	if p.openDialog(wfCodeKind(t)) == nil {
		t.Error("a code workflow's form must start the read of the current branch")
	}
}

// The form is opened from a group, and the workflow it creates puts its lead
// there: the form says which group, and the create options carry it.
func TestWorkflowPanel_FormKeepsTheGroupItWasOpenedFrom(t *testing.T) {
	p, _ := panelWith(t, nil, nil)
	p.SetRepoDefault("/repo")
	p.SetGroupDefault("prpl")
	p.openDialog(workflow.Catalog()[1])
	p.dialog.goal.SetValue("review the timer change")
	o, err := p.dialog.options()
	if err != nil {
		t.Fatal(err)
	}
	if o.Group != "prpl" {
		t.Fatalf("create options group %q, want prpl", o.Group)
	}
	assertContains(t, stripAnsi(p.View()), "Group: prpl")
}

func TestWorkflowPanel_NoOldFormKey(t *testing.T) {
	p, _ := panelWith(t, nil, nil)
	if _, cmd := p.Update(wfKey("n")); cmd != nil || p.mode != workflowModeList {
		t.Error("n must no longer open a form")
	}
}

func TestWorkflowPanel_KindWorkflowActions(t *testing.T) {
	v := kindWorkflowView()
	v.Running[1].ExecState, v.Running[1].Reason = workflow.ExecWaitingInput, "asks a question"
	p, src := panelWith(t, []workflow.View{v}, nil)

	// Retry acts on the first stuck step (the blocked one) until another is chosen.
	_, cmd := p.Update(wfKey("r"))
	_, _ = p.Handle(cmd())
	if got := src.called(); got[len(got)-1] != "retry:wfk1wfk1-03" {
		t.Fatalf("calls = %v", got)
	}
	p.Update(wfKey("right"))
	if p.stepSel != "wfk1-02" {
		t.Fatalf("stepSel = %q after right", p.stepSel)
	}
	_, cmd = p.Update(wfKey("r"))
	_, _ = p.Handle(cmd())
	if got := src.called(); got[len(got)-1] != "retry:wfk1wfk1-02" {
		t.Fatalf("calls = %v", got)
	}
	p.Update(wfKey("left"))
	if p.stepSel != "wfk1-03" {
		t.Errorf("stepSel = %q after left", p.stepSel)
	}

	// Nothing stuck: nothing to retry, and the source is not called.
	run := kindWorkflowView()
	run.Workflow.State = workflow.StateActive
	run.Running = run.Running[:2]
	p, src = panelWith(t, []workflow.View{run}, nil)
	n := len(src.called())
	if _, cmd = p.Update(wfKey("r")); cmd != nil || !p.statusErr || len(src.called()) != n {
		t.Errorf("retry with no stuck step: cmd=%v status=%q", cmd != nil, p.status)
	}

	// A review has no diff.
	if _, cmd = p.Update(wfKey("d")); cmd != nil || !p.statusErr {
		t.Error("d on a built-in workflow must refuse")
	}

	// o and enter go to the lead's session.
	for _, k := range []string{"o", "enter"} {
		_, cmd = p.Update(wfKey(k))
		got, ok := cmd().(workflowJumpMsg)
		if !ok || got.sessionID != "sess-lead" || got.title != "Review: auth (wfk1)" {
			t.Fatalf("%s produced %#v", k, got)
		}
	}
	run.LeadSessionID = ""
	p, _ = panelWith(t, []workflow.View{run}, nil)
	if _, cmd = p.Update(wfKey("o")); cmd != nil || !p.statusErr {
		t.Error("o before the lead has a session must say so")
	}
}

func TestWorkflowPanel_KindWorkflowSharesPauseExportCancel(t *testing.T) {
	v := kindWorkflowView()
	p, src := panelWith(t, []workflow.View{v}, nil)
	for key, call := range map[string]string{"p": "pause:wfk1", "e": "export:wfk1"} {
		_, cmd := p.Update(wfKey(key))
		_, _ = p.Handle(cmd())
		if got := src.called(); got[len(got)-1] != call {
			t.Errorf("%s: calls = %v", key, got)
		}
	}
	p.Update(wfKey("x"))
	if p.mode != workflowModeConfirmCancel {
		t.Error("x must ask before cancelling")
	}
}

func TestWorkflowPanel_KindViewShowsStepsResultAndHints(t *testing.T) {
	v := kindWorkflowView()
	ready := kindWorkflowView()
	ready.Workflow.ID, ready.Workflow.State, ready.Running = "wfk2", workflow.StateReady, nil
	p, _ := panelWith(t, []workflow.View{v, ready}, nil)
	got := stripAnsi(p.View())
	assertContains(t, got, "blocked: session exited", "r retry", "o open")
	if strings.Contains(got, "d diff") {
		t.Error("a built-in workflow has no diff key")
	}
	p.move(1)
	assertContains(t, stripAnsi(p.View()), "result: /w/wfk1/result.md")
	p.inList = false
	got = stripAnsi(p.View())
	assertContains(t, got, "enter start", "tab workflows")
	if strings.Contains(got, "result:") {
		t.Error("the list block stays folded while the catalog has the focus")
	}
}

func TestWorkflowPanel_FitsSmallScreensWithTheCatalog(t *testing.T) {
	v := kindWorkflowView()
	for _, size := range [][2]int{{80, 24}, {50, 16}, {120, 40}, {64, 20}} {
		for _, inList := range []bool{false, true} {
			p, _ := panelWith(t, []workflow.View{v}, nil)
			p.SetSize(size[0], size[1])
			p.setStatus("a status line", false)
			p.inList = inList
			out := p.View()
			if h := strings.Count(out, "\n") + 1; h > size[1] {
				t.Errorf("%dx%d inList=%v: %d rows", size[0], size[1], inList, h)
			}
			for _, row := range strings.Split(out, "\n") {
				if w := cellWidth(row); w > size[0] {
					t.Errorf("%dx%d: row is %d cells wide: %q", size[0], size[1], w, stripAnsi(row))
				}
			}
			if inList {
				assertContains(t, stripAnsi(out), "auth rewrite")
			} else {
				assertContains(t, stripAnsi(out), "Review", "Deep review")
			}
		}
	}
}

func TestWorkflowRowBadge_LeadSession(t *testing.T) {
	forceTrueColorProfile()
	h := newSeamATestHome()
	h.width, h.height = 100, 30
	w := h.sessionsPaneWidth()
	h.workflows.leads = map[string]bool{"lead-1": false, "lead-2": true}

	row := func(id, group string) string {
		inst := session.NewInstanceWithTool("title-"+id, "/tmp/ws", "shell")
		inst.ID, inst.GroupPath, inst.Status = id, group, session.StatusRunning
		state := sessionRenderState{status: session.StatusRunning, tool: "shell", title: inst.Title}
		var sb strings.Builder
		h.renderSessionItem(&sb, session.Item{Type: session.ItemTypeSession, Session: inst, Level: 1, Path: group, IsLastInGroup: true}, false, map[string]sessionRenderState{inst.ID: state}, w)
		return strings.TrimSuffix(stripAnsi(sb.String()), "\n")
	}
	if got := row("lead-1", "projects/api"); !strings.Contains(got, " wf") || strings.Contains(got, "wf!") {
		t.Errorf("lead row = %q, want wf", got)
	}
	if got := row("lead-2", "projects/api"); !strings.Contains(got, " wf!") {
		t.Errorf("lead row of a waiting workflow = %q, want wf!", got)
	}
	// Its sub-sessions, in the same group, get no badge.
	if got := row("peer-1", "projects/api"); strings.Contains(got, "wf") {
		t.Errorf("sub-session row = %q, want no badge", got)
	}
	// The group match still marks an implementation workflow's session.
	h.workflows.attention = map[string]bool{"wfa1": true}
	if got := row("code-1", "workflows/wfa1"); !strings.Contains(got, " wf!") {
		t.Errorf("implementation workflow row = %q, want wf!", got)
	}
}

func TestWorkflowLeadsAndAttention(t *testing.T) {
	kind := func(id, lead string, st workflow.WorkflowState) workflow.View {
		v := kindWorkflowView()
		v.Workflow.ID, v.Workflow.State, v.LeadSessionID = id, st, lead
		return v
	}
	legacy := workflow.View{Workflow: &workflow.Workflow{ID: "old", State: workflow.StateWaitingInput}}
	views := []workflow.View{
		kind("a", "s-a", workflow.StateActive), kind("b", "s-b", workflow.StateWaitingInput),
		kind("c", "", workflow.StateBlocked), legacy,
	}
	leads := workflowLeads(views)
	if len(leads) != 2 || leads["s-a"] || !leads["s-b"] {
		t.Errorf("leads = %v, want s-a calm and s-b waiting; no entry for a lead without a session", leads)
	}
	att := workflowAttention(views)
	if len(att) != 1 || !att["old"] {
		t.Errorf("attention = %v: built-in workflows have no group to mark", att)
	}
	if workflowLeads(nil) != nil {
		t.Error("no workflows must give no map")
	}
}

func TestHome_PollMarksLeadSessions(t *testing.T) {
	h, src := workflowTestHome(t)
	src.views = []workflow.View{kindWorkflowView()}
	h.handleWorkflowMsg(h.workflowPollCmd()())
	if needs, ok := h.workflows.leads["sess-lead"]; !ok || !needs {
		t.Fatalf("leads = %v, want the blocked workflow's lead marked", h.workflows.leads)
	}
}

// A built-in workflow on a real store: created from the form's options, listed
// with its kind, lead, result path and running steps; an empty change is
// refused with the controller's own words.
func TestControllerSource_CreatesBuiltInWorkflows(t *testing.T) {
	dir := t.TempDir()
	c := workflow.NewController(openTempWorkflowDB(t, dir), dir, "p", "agent-deck")
	c.Sessions = idleSessions{}
	src := controllerSource{c: c}
	ctx := context.Background()

	repo := t.TempDir()
	wfGit(t, repo, "init", "-q", "-b", "main")
	wfGit(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	wfGit(t, repo, "checkout", "-q", "-b", "feature")

	d := newWorkflowDialog(wfReviewKind(t), repo)
	wfTypeInto(d, wfFieldGoal, "Review the feature branch")
	wfTypeInto(d, wfFieldTarget, "feature")
	o, err := d.options()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Create(ctx, o); err == nil || !strings.Contains(err.Error(), "nothing to review") {
		t.Fatalf("an unchanged branch: err = %v, want nothing to review", err)
	}

	wfGit(t, repo, "commit", "-q", "--allow-empty", "-m", "change")
	w, err := src.Create(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	views, err := src.List()
	if err != nil || len(views) != 1 || views[0].Workflow.ID != w.ID {
		t.Fatalf("List = %d views, err %v", len(views), err)
	}
	v := views[0]
	if v.Kind != workflow.KindReview || v.ResultPath == "" || len(v.Running) != 3 {
		t.Fatalf("view: kind=%q result=%q running=%d, want a review with the lead and two peers", v.Kind, v.ResultPath, len(v.Running))
	}
	if d := src.Detail(v); d.ID != w.ID || len(d.Checks) != 0 || d.Err != "" {
		t.Errorf("detail = %+v", d)
	}
	got := stripAnsi(strings.Join(workflowBlockLinesFor(v, workflowDetail{}, "", 100), "\n"))
	assertContains(t, got, "lead", "peer", "queued")
	assertContains(t, stripAnsi(workflowHeaderLine(v, true, 80)), "Review Review the feature branch")
}

func wfCodeKind(t *testing.T) workflow.Kind {
	t.Helper()
	k, ok := workflow.LookupKind(workflow.KindCode)
	if !ok || k.Family != workflow.FamilyCode {
		t.Fatal("no code kind in the catalog")
	}
	return k
}

// codeWorkflowView is a code workflow: the lead's code step runs, the
// verification is blocked.
func codeWorkflowView() workflow.View {
	code := wfKindAttempt("wfc1-01", 1, workflow.RoleCode, workflow.ExecFinished, "wfc1-01-code", "claude-opus-5-5")
	code.SessionID = "sess-code"
	verify := wfKindAttempt("wfc1-02", 2, workflow.RoleVerify, workflow.ExecBlocked, "", "")
	verify.Reason = "check could not start"
	return workflow.View{
		Workflow: &workflow.Workflow{ID: "wfc1", Title: "add retries", State: workflow.StateBlocked, Phase: workflow.PhaseVerify,
			FixLimit: 2, TargetRef: "main", Roles: workflow.Roles{Code: code.Assignment, Review: code.Assignment}},
		Task: &workflow.Task{Kind: "code"}, Kind: "code", Attempts: []*workflow.Attempt{code, verify},
		Live: verify, Running: []*workflow.Attempt{verify}, LeadSessionID: "sess-code",
	}
}

func TestWorkflowDialog_CodeKindAsksForACheck(t *testing.T) {
	k := wfCodeKind(t)
	d := newWorkflowDialog(k, "/repo")
	wfTypeInto(d, wfFieldGoal, "Add retries")
	if _, err := d.options(); err == nil || !strings.Contains(err.Error(), "needs a check") {
		t.Fatalf("err = %v, want a missing check", err)
	}
	wfTypeInto(d, wfFieldCheck, "  go test ./...  ")
	o, err := d.options()
	if err != nil {
		t.Fatal(err)
	}
	if o.Kind != "code" || o.ProfileName != "" || o.Profile.Name != "" || len(o.Profile.Checks) != 1 {
		t.Fatalf("options = %+v", o)
	}
	if c := o.Profile.Checks[0]; c.Name != "check" || strings.Join(c.Argv, "|") != "sh|-c|go test ./..." {
		t.Errorf("check = %+v", c)
	}
	d.setSize(120, 40)
	assertContains(t, stripAnsi(d.View()), "Code", k.Price, "Check", "go test ./...")
	if strings.Contains(stripAnsi(d.View()), "Against") {
		t.Error("a code workflow has no base to compare against")
	}
}

func TestWorkflowPanel_CodeFormRefusesWithoutCheckThenCreates(t *testing.T) {
	src := &fakeWorkflowSource{}
	p := NewWorkflowPanel(src, nil)
	p.SetSize(120, 40)
	p.SetRepoDefault("/repo")
	p.Show()
	p.SetViews(nil, nil)
	for i, k := range p.catalog {
		if k.Family == workflow.FamilyCode {
			p.catCursor = i
		}
	}
	p.Update(wfKey("enter"))
	if p.dialog == nil || p.dialog.kind.Family != workflow.FamilyCode {
		t.Fatal("the code catalog row must open the code form")
	}
	wfTypeInto(p.dialog, wfFieldGoal, "Add retries")
	wfTypeInto(p.dialog, wfFieldDone, "")
	if _, cmd := p.Update(wfKey("enter")); cmd != nil || len(src.created) != 0 {
		t.Fatal("a form without a check must not reach Create")
	}
	assertContains(t, stripAnsi(p.View()), "needs a check")
	wfTypeInto(p.dialog, wfFieldCheck, "make test")
	_, cmd := p.Update(wfKey("enter"))
	_, _ = p.Handle(cmd())
	if len(src.created) != 1 || src.created[0].Kind != "code" || len(src.created[0].Profile.Checks) != 1 {
		t.Fatalf("created = %+v", src.created)
	}
}

func TestWorkflowCatalog_CodeRow(t *testing.T) {
	k := wfCodeKind(t)
	got := stripAnsi(strings.Join(workflowCatalogNames(workflow.Catalog(), 2, true, 100), "\n"))
	assertContains(t, got, "› "+k.Title, k.Price)
}

func TestWorkflowCodeView_StepsReadyAndActions(t *testing.T) {
	v := codeWorkflowView()
	assertContains(t, strings.Join(wfRows(workflowBlockLines(v, workflowDetail{}, 80)), "\n"), "! verify", "check could not start")
	assertContains(t, stripAnsi(workflowHeaderLine(v, false, 80)), "Code add retries", "attempt 1 of 3")

	ready := codeWorkflowView()
	ready.Workflow.State, ready.Workflow.Phase = workflow.StateReady, workflow.PhaseDone
	ready.Workflow.ResultCommit, ready.Workflow.ResultBranch = "9d4e21f0aabbccdd", "wf/add-retries-integration"
	assertContains(t, strings.Join(wfRows(workflowBlockLines(ready, workflowDetail{}, 90)), "\n"),
		"commit 9d4e21f on wf/add-retries-integration", "main untouched")

	p, src := panelWith(t, []workflow.View{v}, nil)
	// Retry leaves the step to the core; diff works as for implementation workflows.
	_, cmd := p.Update(wfKey("r"))
	_, _ = p.Handle(cmd())
	if got := src.called(); got[len(got)-1] != "retry:wfc1" {
		t.Errorf("calls = %v, want a retry without a chosen step", got)
	}
	v.Attempts[0].CandidateCommit = "abc"
	p, src = panelWith(t, []workflow.View{v}, nil)
	src.diff = "+x\n"
	_, cmd = p.Update(wfKey("d"))
	if cmd == nil {
		t.Fatal("d must read the diff of a code workflow")
	}
	_, _ = p.Handle(cmd())
	if p.mode != workflowModeDiff {
		t.Errorf("mode = %v, want diff", p.mode)
	}
	p.mode = workflowModeList
	assertContains(t, stripAnsi(p.View()), "d diff")
	// o goes to the code session at the top level.
	_, cmd = p.Update(wfKey("o"))
	if got, ok := cmd().(workflowJumpMsg); !ok || got.sessionID != "sess-code" || got.title != "wfc1-01-code" {
		t.Errorf("o produced %#v", got)
	}
}

func TestWorkflowRowBadge_CodeLead(t *testing.T) {
	h := newSeamATestHome()
	views := []workflow.View{codeWorkflowView()}
	h.workflows.leads = workflowLeads(views)
	inst := session.NewInstanceWithTool("wfc1-01-code", "/tmp", "shell")
	inst.ID = "sess-code"
	if text, _ := h.workflowRowBadge(inst, false, -1); !strings.Contains(stripAnsi(text), "wf!") {
		t.Errorf("badge = %q, want wf! on the blocked code workflow's lead", stripAnsi(text))
	}
	if att := workflowAttention(views); len(att) != 0 {
		t.Errorf("attention = %v: a code workflow has no group", att)
	}
}

// A code workflow takes the [workflow] fix_limit the way the CLI does, read
// when it is created, not on the Update goroutine.
func TestWorkflowPanel_CodeFormUsesTheConfiguredFixLimit(t *testing.T) {
	for _, tt := range []struct {
		name string
		kind int
		want *int
	}{{"code", 2, ptrInt(5)}, {"review", 0, nil}} {
		t.Run(tt.name, func(t *testing.T) {
			src := &fakeWorkflowSource{}
			p := NewWorkflowPanel(src, nil)
			p.SetSize(120, 40)
			p.SetRepoDefault("/repo")
			reads := 0
			p.fixLimit = func() int { reads++; return 5 }
			p.Show()
			p.SetViews(nil, nil)
			for i := 0; i < tt.kind; i++ {
				p.Update(wfKey("down"))
			}
			p.Update(wfKey("enter"))
			wfTypeInto(p.dialog, wfFieldGoal, "g")
			wfTypeInto(p.dialog, wfFieldCheck, "make test")
			wfTypeInto(p.dialog, wfFieldDone, "")
			_, cmd := p.Update(wfKey("enter"))
			if reads != 0 {
				t.Fatal("the config was read on the Update goroutine")
			}
			_ = cmd()
			got := src.created[0].FixLimit
			switch {
			case tt.want == nil && got != nil, tt.want != nil && (got == nil || *got != *tt.want):
				t.Errorf("FixLimit = %v, want %v", got, tt.want)
			}
		})
	}
}

func ptrInt(n int) *int { return &n }

func TestWorkflowPanel_NavigationLandsOnTheNeighbouringRow(t *testing.T) {
	mk := func(id string) workflow.View {
		v, _ := runningWorkflowView()
		w := *v.Workflow
		w.ID = id
		v.Workflow = &w
		return v
	}
	views := []workflow.View{mk("w1"), mk("w2"), mk("w3")}
	p, _ := panelWith(t, views, nil)
	p.inList, p.catCursor, p.cursor = false, len(p.catalog)-1, 2
	p.Update(wfKey("down"))
	if !p.inList || p.cursor != 0 {
		t.Fatalf("down from the last catalog row: inList=%v cursor=%d, want the first workflow", p.inList, p.cursor)
	}
	p.Update(wfKey("down"))
	p.Update(wfKey("up"))
	if !p.inList || p.cursor != 0 {
		t.Fatalf("up inside the list: inList=%v cursor=%d", p.inList, p.cursor)
	}
	p.catCursor = 0
	p.Update(wfKey("up"))
	if p.inList || p.catCursor != len(p.catalog)-1 {
		t.Fatalf("up from the first workflow: inList=%v catalog=%d, want the last catalog row", p.inList, p.catCursor)
	}
	// From the middle of the list up goes to the row above, not the catalog.
	p.inList, p.cursor = true, 2
	p.Update(wfKey("k"))
	if !p.inList || p.cursor != 1 {
		t.Fatalf("k from the third workflow: inList=%v cursor=%d", p.inList, p.cursor)
	}
	// An empty list gives the focus back, whichever key asks.
	p.views, p.inList, p.catCursor = nil, true, 0
	p.Update(wfKey("k"))
	if p.inList || p.catCursor != len(p.catalog)-1 {
		t.Errorf("k in an empty list: inList=%v catalog=%d", p.inList, p.catCursor)
	}
}

func TestWorkflowPanel_HintsDropInOrderOnNarrowScreens(t *testing.T) {
	v := kindWorkflowView()
	v.Running[1].ExecState = workflow.ExecWaitingInput
	p, _ := panelWith(t, []workflow.View{v}, nil)
	tests := []struct {
		width   int
		want    []string
		missing []string
	}{
		{200, []string{"←/→ step", "tab catalog", "r retry", "o open", "e export"}, nil},
		{76, []string{"r retry", "o open", "esc close"}, []string{"←/→ step", "tab catalog"}},
		{50, []string{"r retry", "o open", "esc close"}, []string{"←/→ step", "tab catalog"}},
	}
	for _, tt := range tests {
		got := stripAnsi(p.hints(p.selected(), tt.width))
		assertContains(t, got, tt.want...)
		for _, m := range tt.missing {
			if strings.Contains(got, m) {
				t.Errorf("width %d: %q should have been dropped: %s", tt.width, m, got)
			}
		}
	}
}

func TestWorkflowKindRows_StateAndReasonSurviveALongTitle(t *testing.T) {
	v := kindWorkflowView()
	v.Running[0].SessionTitle = "Review: " + strings.Repeat("a very long workflow title ", 5) + "(wfk1)"
	v.Running[2].SessionTitle = v.Running[0].SessionTitle
	got := strings.Join(wfRows(workflowBlockLines(v, workflowDetail{}, 60)), "\n")
	assertContains(t, got, "blocked: session exited")
	for _, row := range workflowBlockLines(v, workflowDetail{}, 60) {
		if w := cellWidth(row); w > 60 {
			t.Errorf("row is %d cells wide: %q", w, stripAnsi(row))
		}
	}
}

// The form opens with the group the user is in: the selected session's, or
// the selected group row's.
func TestHome_WorkflowGroupDefaultIsTheSelectedGroup(t *testing.T) {
	h := newTestHomeWithItems(100, 30, nil)
	defer h.cancel()
	inst := &session.Instance{ID: "s1", Title: "work", GroupPath: "prpl", ProjectPath: "/repo"}
	h.flatItems = []session.Item{
		{Type: session.ItemTypeGroup, Path: "research"},
		{Type: session.ItemTypeSession, Session: inst},
	}
	h.cursor = 1
	if got := h.workflowGroupDefault(); got != "prpl" {
		t.Errorf("on a session in prpl: %q", got)
	}
	h.cursor = 0
	if got := h.workflowGroupDefault(); got != "research" {
		t.Errorf("on the research group row: %q", got)
	}
	h.flatItems = nil
	if got := h.workflowGroupDefault(); got != "" {
		t.Errorf("with nothing selected: %q", got)
	}
}

// A workflow's session stands for the workflow's repository: a new workflow
// opened from it does not start in that session's checkout.
func TestHome_WorkflowRepoDefaultOfAWorkflowSessionIsItsRepository(t *testing.T) {
	h := newTestHomeWithItems(100, 30, nil)
	defer h.cancel()
	peer := &session.Instance{ID: "peer1", Title: "wf1-02-review-sol", ProjectPath: "/data/workflows/wf1/ws/02-peer"}
	mine := &session.Instance{ID: "mine", Title: "work", ProjectPath: "/repo/other"}
	h.flatItems = []session.Item{{Type: session.ItemTypeSession, Session: peer}, {Type: session.ItemTypeSession, Session: mine}}
	h.workflows.views = []workflow.View{{
		Workflow: &workflow.Workflow{ID: "wf1", RepoPath: "/repo/prplmesh"},
		Attempts: []*workflow.Attempt{{ID: "wf1-02", SessionID: "peer1"}},
	}}
	if got := h.workflowRepoDefault(); got != "/repo/prplmesh" {
		t.Errorf("on a workflow's reviewer: %q, want the workflow's repository", got)
	}
	h.cursor = 1
	if got := h.workflowRepoDefault(); got != "/repo/other" {
		t.Errorf("on an ordinary session: %q", got)
	}
}
