package ui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// fakeWorkflowSource records calls and returns canned answers, so the panel
// is exercised without a database, git or sessions.
type fakeWorkflowSource struct {
	mu      sync.Mutex
	calls   []string
	views   []workflow.View
	details map[string]workflowDetail
	diff    string
	err     error
	ctx     context.Context
	created []workflow.CreateOptions
}

func (f *fakeWorkflowSource) record(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeWorkflowSource) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeWorkflowSource) List() ([]workflow.View, error) {
	f.record("list")
	return f.views, f.err
}

func (f *fakeWorkflowSource) Detail(v workflow.View) workflowDetail {
	f.record("detail:" + v.Workflow.ID)
	return f.details[v.Workflow.ID]
}
func (f *fakeWorkflowSource) Pause(id string) error  { f.record("pause:" + id); return f.err }
func (f *fakeWorkflowSource) Resume(id string) error { f.record("resume:" + id); return f.err }
func (f *fakeWorkflowSource) Cancel(ctx context.Context, id string) (workflow.CancelResult, error) {
	f.ctx = ctx
	f.record("cancel:" + id)
	return workflow.CancelResult{}, f.err
}

func (f *fakeWorkflowSource) Retry(ctx context.Context, id, attempt string) (*workflow.Attempt, error) {
	f.ctx = ctx
	f.record("retry:" + id + attempt)
	return &workflow.Attempt{ID: id + "-05", Role: workflow.RoleVerify}, f.err
}

func (f *fakeWorkflowSource) Export(id string) (string, string, error) {
	f.record("export:" + id)
	return "/w/report.json", "/w/report.md", f.err
}

func (f *fakeWorkflowSource) Diff(_ context.Context, v workflow.View) (string, error) {
	f.record("diff:" + v.Workflow.ID)
	return f.diff, f.err
}

func (f *fakeWorkflowSource) Create(ctx context.Context, o workflow.CreateOptions) (*workflow.Workflow, error) {
	f.ctx = ctx
	f.record("create")
	f.created = append(f.created, o)
	if f.err != nil {
		return nil, f.err
	}
	return &workflow.Workflow{ID: "wfnew", Title: o.Title}, nil
}

func wfAttempt(id string, seq int, role workflow.Role, state workflow.ExecState) *workflow.Attempt {
	return &workflow.Attempt{ID: id, Seq: seq, Role: role, ExecState: state}
}

// runningWorkflowView is the "while running" mockup: attempt 2 of 3, the
// implementation done, the verification waiting for the user, the review not
// started, and a first review that asked for changes.
func runningWorkflowView() (workflow.View, workflowDetail) {
	think := wfAttempt("wfa1-01", 1, workflow.RoleThink, workflow.ExecFinished)
	think.Assignment = workflow.Assignment{Tool: "claude", Account: "personal"}
	review1 := wfAttempt("wfa1-02", 2, workflow.RoleReview, workflow.ExecFinished)
	review1.Verdict = workflow.AccNeedsChanges
	code := wfAttempt("wfa1-03", 3, workflow.RoleCode, workflow.ExecFinished)
	code.Assignment = workflow.Assignment{Tool: "codex"}
	code.Branch = "wf/steering-fix-a2"
	code.CandidateCommit = "a1b2c3d4e5f60718"
	verify := wfAttempt("wfa1-04", 4, workflow.RoleVerify, workflow.ExecWaitingInput)
	verify.Reason = "DEMO: ag2 is dirty, waiting for you"
	verify.CandidateCommit = "a1b2c3d4e5f60718"
	verify.SnapshotID = "7f3e9c0011223344"
	atts := []*workflow.Attempt{think, review1, code, verify}
	v := workflow.View{
		Workflow: &workflow.Workflow{
			ID: "wfa1", Title: "steering-fix", State: workflow.StateWaitingInput, Phase: workflow.PhaseVerify,
			FixLimit: 2, TargetRef: "master", Reason: "DEMO: ag2 is dirty, waiting for you",
			Roles: workflow.Roles{
				Think:  &workflow.Assignment{Tool: "claude", Account: "personal"},
				Code:   workflow.Assignment{Tool: "codex"},
				Review: workflow.Assignment{Tool: "claude", Account: "personal"},
			},
		},
		Task:     &workflow.Task{FixIterations: 1},
		Attempts: atts,
		Live:     verify,
	}
	d := workflowDetail{
		ID: "wfa1", VerifyAttempt: "wfa1-04",
		Checks: []workflowCheckLine{
			{Name: "build", Outcome: workflow.OutcomePass, Passed: 1, Required: 1, ExitCode: 0},
			{Name: "unit tests", Outcome: workflow.OutcomePass, Passed: 1, Required: 1, ExitCode: 0},
			{Name: "DEMO", Outcome: workflow.OutcomePreflight, Reason: "ag2 needs reset"},
		},
		Reviews: []workflowReviewLine{{AttemptID: "wfa1-02", Seq: 1, State: workflow.ExecFinished, Verdict: workflow.AccNeedsChanges, Findings: 2, Blocking: 2}},
	}
	return v, d
}

// readyWorkflowView is the "result" mockup.
func readyWorkflowView() (workflow.View, workflowDetail) {
	code := wfAttempt("wfb2-01", 1, workflow.RoleCode, workflow.ExecFinished)
	review := wfAttempt("wfb2-03", 3, workflow.RoleReview, workflow.ExecFinished)
	review.Verdict = workflow.AccAccepted
	v := workflow.View{
		Workflow: &workflow.Workflow{
			ID: "wfb2", Title: "steering-fix", State: workflow.StateReady, Phase: workflow.PhaseDone, FixLimit: 2,
			TargetRef: "master", ResultCommit: "9d4e21f0aabbccdd", ResultBranch: "wf/steering-fix-integration",
			Roles: workflow.Roles{Code: workflow.Assignment{Tool: "codex"}, Review: workflow.Assignment{Tool: "claude"}},
		},
		Task:     &workflow.Task{},
		Attempts: []*workflow.Attempt{code, review},
	}
	d := workflowDetail{
		ID: "wfb2",
		Checks: []workflowCheckLine{
			{Name: "build", Outcome: workflow.OutcomePass, Passed: 1, Required: 1},
			{Name: "unit", Outcome: workflow.OutcomePass, Passed: 142, Required: 142},
			{Name: "DEMO steering_reconnect", Outcome: workflow.OutcomePass, Passed: 3, Required: 3},
		},
		Reviews: []workflowReviewLine{{AttemptID: "wfb2-03", Seq: 1, State: workflow.ExecFinished, Verdict: workflow.AccAccepted}},
	}
	return v, d
}

func wfPlain(lines []string) string { return stripAnsi(strings.Join(lines, "\n")) }

func assertContains(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func wfRows(lines []string) []string {
	rows := strings.Split(wfPlain(lines), "\n")
	for i := range rows {
		rows[i] = strings.TrimRight(rows[i], " ")
	}
	return rows
}

func assertRows(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows differ\n got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestWorkflowBlock_RunningMockup(t *testing.T) {
	v, d := runningWorkflowView()
	assertRows(t, wfRows(workflowBlockLines(v, d, 70)), []string{
		"   ✓ think   claude/personal",
		"   ✓ code    codex",
		"   ! verify  DEMO: ag2 is dirty, waiting for you",
		"   · review  after verify",
		"",
		" Candidate a1b2c3d · snapshot 7f3e9c",
		" ✅ build          exit 0",
		" ✅ unit tests     exit 0",
		" !  DEMO           ag2 needs reset",
		" ⏳ review         pending",
		" attempt 1: review found 2 issues → needs changes",
	})
}

func TestWorkflowBlock_QueuedCodeShowsItsBranch(t *testing.T) {
	v, _ := runningWorkflowView()
	v.Workflow.State, v.Workflow.Phase, v.Workflow.Reason = workflow.StateActive, workflow.PhaseImplement, ""
	code := wfAttempt("wfa1-05", 5, workflow.RoleCode, workflow.ExecQueued)
	code.Assignment = workflow.Assignment{Tool: "codex"}
	code.Branch = "wf/steering-fix-a2"
	v.Attempts = append(v.Attempts, code)
	v.Live = code
	rows := wfRows(workflowBlockLines(v, workflowDetail{}, 70))
	assertContains(t, strings.Join(rows, "\n"),
		"   ○ code    codex  wf/steering-fix-a2",
		// the verification and review of the older implementation are not this iteration's
		"   · verify  after code",
		"   · review  after verify",
	)
}

func TestWorkflowBlock_ReadyMockup(t *testing.T) {
	v, d := readyWorkflowView()
	assertRows(t, wfRows(workflowBlockLines(v, d, 90)), []string{
		"  commit 9d4e21f on wf/steering-fix-integration   (master untouched)",
		"  ✅ build  ✅ unit 142/142  ✅ DEMO steering_reconnect 3/3  ✅ review: no blockers",
	})
}

func TestWorkflowBlock_NarrowWidthNeverExceedsIt(t *testing.T) {
	v, d := runningWorkflowView()
	r, rd := readyWorkflowView()
	for _, width := range []int{24, 40, 60} {
		for _, rows := range [][]string{workflowBlockLines(v, d, width), workflowBlockLines(r, rd, width), {workflowHeaderLine(v, true, width)}} {
			for _, row := range rows {
				if w := cellWidth(row); w > width {
					t.Errorf("width %d: row is %d cells wide: %q", width, w, stripAnsi(row))
				}
			}
		}
	}
}

func TestWorkflowHeader_StatesAndMarker(t *testing.T) {
	run, _ := runningWorkflowView()
	ready, _ := readyWorkflowView()
	active := run
	w := *run.Workflow
	w.State, w.Phase = workflow.StateActive, workflow.PhaseImplement
	active.Workflow = &w
	paused := active
	pw := w
	pw.Paused = true
	paused.Workflow = &pw
	cancelled := active
	cw := w
	cw.State = workflow.StateCancelled
	cancelled.Workflow = &cw

	tests := []struct {
		name     string
		v        workflow.View
		selected bool
		want     []string
	}{
		{"waiting for the user gets the ! marker", run, true, []string{"! wf steering-fix", "waiting for you · attempt 2 of 3"}},
		{"ready", ready, false, []string{"✔ wf steering-fix", "ready for you"}},
		{"active selected shows attempt and phase", active, true, []string{"▼ wf steering-fix", "attempt 2 of 3 · implement"}},
		{"active collapsed", active, false, []string{"▶ wf steering-fix", "attempt 2 of 3 · implement"}},
		{"paused", paused, false, []string{"‖ wf steering-fix", "paused · attempt 2 of 3"}},
		{"cancelled", cancelled, false, []string{"⊘ wf steering-fix", "cancelled"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertContains(t, stripAnsi(workflowHeaderLine(tt.v, tt.selected, 70)), tt.want...)
		})
	}
}

func wfKey(s string) tea.KeyMsg {
	switch s {
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

// panelWith builds a visible panel over fake views and delivers a read, the
// way Home does.
func panelWith(t *testing.T, views []workflow.View, details map[string]workflowDetail) (*WorkflowPanel, *fakeWorkflowSource) {
	t.Helper()
	src := &fakeWorkflowSource{views: views, details: details}
	p := NewWorkflowPanel(src, nil)
	p.SetSize(100, 40)
	p.Show()
	p.inList = len(views) > 0 // the keys under test act on the workflow list
	if cmd := p.SetViews(views, nil); cmd != nil {
		_, _ = p.Handle(cmd())
	}
	return p, src
}

func TestWorkflowPanel_RendersListAndSelectedBlock(t *testing.T) {
	run, rd := runningWorkflowView()
	ready, readyd := readyWorkflowView()
	p, _ := panelWith(t, []workflow.View{run, ready}, map[string]workflowDetail{run.Workflow.ID: rd, ready.Workflow.ID: readyd})
	got := stripAnsi(p.View())
	assertContains(t, got, "WORKFLOWS", "2 workflows · 1 need you",
		"! wf steering-fix", "✔ wf steering-fix", "Candidate a1b2c3d", "DEMO", "o open · d diff · p pause · x cancel · r retry")
	if strings.Contains(got, "commit 9d4e21f") {
		t.Error("the unselected ready workflow showed its block")
	}
	// Moving the highlight collapses one block and opens the other, and the
	// evidence of the new selection is read in a command.
	cmd := p.move(1)
	if cmd == nil {
		t.Fatal("moving onto a workflow whose evidence was not read must return the command that reads it")
	}
	_, _ = p.Handle(cmd())
	got = stripAnsi(p.View())
	assertContains(t, got, "commit 9d4e21f on wf/steering-fix-integration")
	if strings.Contains(got, "Candidate a1b2c3d") {
		t.Error("the collapsed running workflow still showed its block")
	}
}

func TestWorkflowPanel_FitsTheScreen(t *testing.T) {
	run, rd := runningWorkflowView()
	var views []workflow.View
	for i := 0; i < 12; i++ {
		v := run
		w := *run.Workflow
		w.ID = "wf" + string(rune('a'+i))
		v.Workflow = &w
		views = append(views, v)
	}
	p, _ := panelWith(t, views, map[string]workflowDetail{})
	for _, id := range []string{"wfa", "wfg", "wfl"} {
		p.SetDetail(workflowDetail{ID: id, Checks: rd.Checks, Reviews: rd.Reviews})
	}
	long := "report written: /home/user/.agent-deck/profiles/default/workflows/wfa1b2c3d4/report.md and /home/user/.agent-deck/profiles/default/workflows/wfa1b2c3d4/report.json (more words to wrap onto three rows and beyond, so the footer is at its tallest)"
	for _, status := range []string{"", "paused", long} {
		for _, size := range [][2]int{{80, 24}, {120, 30}, {50, 16}} {
			p.SetSize(size[0], size[1])
			p.setStatus(status, false)
			for i := range views {
				p.cursor = i
				p.syncSelection()
				out := p.View()
				if h := strings.Count(out, "\n") + 1; h > size[1] {
					t.Fatalf("%dx%d cursor %d status %.10q: view is %d rows", size[0], size[1], i, status, h)
				}
				for _, row := range strings.Split(out, "\n") {
					if w := cellWidth(row); w > size[0] {
						t.Fatalf("%dx%d: row is %d cells wide: %q", size[0], size[1], w, stripAnsi(row))
					}
				}
				if !strings.Contains(stripAnsi(out), "wf steer") {
					t.Fatalf("%dx%d cursor %d: highlighted workflow scrolled out of view", size[0], size[1], i)
				}
				if !strings.Contains(stripAnsi(out), "esc close") && size[0] >= 80 {
					t.Fatalf("%dx%d: the key hints were cut off", size[0], size[1])
				}
			}
		}
	}
	// The diff fits the screen too.
	for _, size := range [][2]int{{80, 24}, {50, 16}} {
		p.SetSize(size[0], size[1])
		p.mode = workflowModeDiff
		p.diffTitle = "steering-fix"
		p.diffLines = nil
		for i := 0; i < 200; i++ {
			p.diffLines = append(p.diffLines, "+a long added line that does not fit in a narrow terminal and must be cut by display width, not bytes: ünïcödé")
		}
		out := p.View()
		if h := strings.Count(out, "\n") + 1; h > size[1] {
			t.Fatalf("diff %dx%d is %d rows", size[0], size[1], h)
		}
		for _, row := range strings.Split(out, "\n") {
			if w := cellWidth(row); w > size[0] {
				t.Fatalf("diff %dx%d: row is %d cells wide", size[0], size[1], w)
			}
		}
		p.mode = workflowModeList
	}
}

func TestWorkflowPanel_ActionsRunInCommands(t *testing.T) {
	run, rd := runningWorkflowView()
	p, src := panelWith(t, []workflow.View{run}, map[string]workflowDetail{run.Workflow.ID: rd})
	before := len(src.called())

	tests := []struct {
		name string
		key  string
		call string
		want string
	}{
		{"pause", "p", "pause:wfa1", "paused"},
		{"retry", "r", "retry:wfa1", "retry started: wfa1-05"},
		{"export", "e", "export:wfa1", "/w/report.md"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, cmd := p.Update(wfKey(tt.key))
			if cmd == nil {
				t.Fatal("no command returned")
			}
			if n := len(src.called()); n != before {
				t.Fatalf("Update itself called the workflow source: %v", src.called()[before:])
			}
			msg := cmd()
			if got := src.called(); got[len(got)-1] != tt.call {
				t.Fatalf("calls = %v, want last %s", got, tt.call)
			}
			_, _ = p.Handle(msg)
			if p.acting {
				t.Error("panel still busy after the result arrived")
			}
			assertContains(t, p.status, tt.want)
			before = len(src.called())
		})
	}
}

func TestWorkflowPanel_PauseTogglesToResume(t *testing.T) {
	run, _ := runningWorkflowView()
	run.Workflow.State, run.Workflow.Paused = workflow.StateActive, true
	p, src := panelWith(t, []workflow.View{run}, nil)
	_, cmd := p.Update(wfKey("p"))
	_ = cmd()
	if got := src.called(); got[len(got)-1] != "resume:wfa1" {
		t.Fatalf("calls = %v, want resume", got)
	}
}

func TestWorkflowPanel_ErrorsStayInThePanel(t *testing.T) {
	run, _ := runningWorkflowView()
	p, src := panelWith(t, []workflow.View{run}, nil)
	src.err = errors.New("workflow is busy")
	_, cmd := p.Update(wfKey("r"))
	_, _ = p.Handle(cmd())
	if !p.statusErr {
		t.Error("a failed action must show as an error")
	}
	assertContains(t, stripAnsi(p.View()), "retry failed: workflow is busy")
}

func TestWorkflowPanel_OneActionAtATime(t *testing.T) {
	run, _ := runningWorkflowView()
	p, src := panelWith(t, []workflow.View{run}, nil)
	_, first := p.Update(wfKey("r"))
	_, second := p.Update(wfKey("e"))
	if first == nil || second != nil {
		t.Fatalf("second action while one runs: first=%v second=%v", first != nil, second != nil)
	}
	_ = first()
	for _, c := range src.called() {
		if strings.HasPrefix(c, "export") {
			t.Errorf("export ran while retry was running: %v", src.called())
		}
	}
}

func TestWorkflowPanel_CancelAsksFirstAndUsesTheRuntimeContext(t *testing.T) {
	run, _ := runningWorkflowView()
	src := &fakeWorkflowSource{views: []workflow.View{run}}
	rt := startWorkflowRuntime(newFakeWorkflowSupervisor(nil), time.Hour)
	t.Cleanup(func() { rt.Stop(time.Second) })
	p := NewWorkflowPanel(src, rt.Context)
	p.Show()
	p.inList = true
	p.SetViews(src.views, nil)

	_, cmd := p.Update(wfKey("x"))
	if cmd != nil || p.mode != workflowModeConfirmCancel {
		t.Fatalf("x must open the confirm and run nothing (mode %v)", p.mode)
	}
	assertContains(t, stripAnsi(p.View()), "Cancel workflow “steering-fix”?", "y cancel the workflow · n keep it")

	// n and esc keep the workflow.
	for _, k := range []string{"n", "esc"} {
		p.mode = workflowModeConfirmCancel
		_, cmd = p.Update(key(k))
		if cmd != nil || p.mode != workflowModeList || len(src.called()) != 0 {
			t.Fatalf("%s: mode=%v calls=%v", k, p.mode, src.called())
		}
	}

	p.mode = workflowModeConfirmCancel
	_, cmd = p.Update(wfKey("y"))
	if cmd == nil || len(src.called()) != 0 {
		t.Fatalf("y must return a command and call nothing yet: calls=%v", src.called())
	}
	_ = cmd()
	if got := src.called(); len(got) != 1 || got[0] != "cancel:wfa1" {
		t.Fatalf("calls = %v", got)
	}
	if src.ctx != rt.Context() {
		t.Error("cancel did not run under the runtime's context; quitting would not abort it")
	}
}

func TestWorkflowPanel_EndedWorkflowsRefuseCancelAndPause(t *testing.T) {
	ready, rd := readyWorkflowView()
	p, src := panelWith(t, []workflow.View{ready}, map[string]workflowDetail{"wfb2": rd})
	before := len(src.called())
	for _, k := range []string{"x", "p"} {
		if _, cmd := p.Update(key(k)); cmd != nil || p.mode != workflowModeList || !p.statusErr {
			t.Errorf("%s on a ready workflow: cmd=%v mode=%v status=%q", k, cmd != nil, p.mode, p.status)
		}
	}
	if len(src.called()) != before {
		t.Errorf("source called: %v", src.called()[before:])
	}
}

func TestWorkflowPanel_OpenAsksHomeForTheLiveSession(t *testing.T) {
	run, _ := runningWorkflowView()
	run.Live.SessionID = "sess-1"
	run.Live.SessionTitle = "wfa1-04-verify"
	p, _ := panelWith(t, []workflow.View{run}, nil)
	_, cmd := p.Update(wfKey("o"))
	got, ok := cmd().(workflowJumpMsg)
	if !ok || got.sessionID != "sess-1" || got.title != "wfa1-04-verify" {
		t.Fatalf("o produced %#v", cmd())
	}

	// Without a live session it falls back to the newest attempt that has
	// one, and names it by the title the controller gives it.
	run.Live = nil
	run.Attempts[2].SessionID = "sess-code"
	p, _ = panelWith(t, []workflow.View{run}, nil)
	_, cmd = p.Update(wfKey("o"))
	got = cmd().(workflowJumpMsg)
	if got.sessionID != "sess-code" || got.title != "wfa1-03-code" {
		t.Fatalf("fallback produced %#v", got)
	}

	// A workflow that has started no session says so.
	empty, _ := runningWorkflowView()
	empty.Attempts = nil
	empty.Live = nil
	p, _ = panelWith(t, []workflow.View{empty}, nil)
	if _, cmd = p.Update(wfKey("o")); cmd != nil || !p.statusErr {
		t.Error("o with no session must set an error status and run nothing")
	}
}

func TestWorkflowPanel_DiffView(t *testing.T) {
	run, _ := runningWorkflowView()
	p, src := panelWith(t, []workflow.View{run}, nil)
	src.diff = "diff --git a/x b/x\n@@ -1 +1 @@\n-old\n+new\n"
	_, cmd := p.Update(wfKey("d"))
	_, _ = p.Handle(cmd())
	if p.mode != workflowModeDiff {
		t.Fatalf("mode = %v, want diff", p.mode)
	}
	assertContains(t, stripAnsi(p.View()), "DIFF", "steering-fix", "-old", "+new", "esc back")
	p.Update(wfKey("esc"))
	if p.mode != workflowModeList {
		t.Error("esc must return to the list")
	}

	// An empty patch is said, not shown as a blank screen.
	src.diff = "  \n"
	_, cmd = p.Update(wfKey("d"))
	_, _ = p.Handle(cmd())
	if p.mode != workflowModeList {
		t.Error("an empty diff must stay on the list")
	}
	assertContains(t, p.status, "no changes")
}

func TestWorkflowPanel_DiffScrollIsClamped(t *testing.T) {
	p := NewWorkflowPanel(&fakeWorkflowSource{}, nil)
	p.SetSize(80, 24)
	p.Show()
	p.mode = workflowModeDiff
	for i := 0; i < 100; i++ {
		p.diffLines = append(p.diffLines, "line")
	}
	for _, k := range []string{"G", "j", "j", "pgdown"} {
		p.Update(key(k))
	}
	if max := len(p.diffLines) - p.diffRows(); p.diffScroll != max {
		t.Errorf("scroll = %d, want clamped to %d", p.diffScroll, max)
	}
	for _, k := range []string{"g", "k", "pgup"} {
		p.Update(key(k))
	}
	if p.diffScroll != 0 {
		t.Errorf("scroll = %d, want 0", p.diffScroll)
	}
	// Rendering a scrolled view never reads past the end.
	p.diffScroll = len(p.diffLines)
	_ = p.View()
}

func TestWorkflowPanel_CloseKeys(t *testing.T) {
	p, _ := panelWith(t, nil, nil)
	p.SetCloseKey("alt+f")
	for _, msg := range []tea.KeyMsg{wfKey("esc"), wfKey("q"), {Type: tea.KeyRunes, Runes: []rune("f"), Alt: true}} {
		p.Show()
		p.Update(msg)
		if p.IsVisible() {
			t.Errorf("%q did not close the panel", msg.String())
		}
	}
}

func TestWorkflowPanel_EmptyLoadingAndUnreadable(t *testing.T) {
	p := NewWorkflowPanel(&fakeWorkflowSource{}, nil)
	p.SetSize(80, 24)
	p.Show()
	// The panel opens on the catalog, which needs no read.
	assertContains(t, stripAnsi(p.View()), "Review", "Deep review", "Code")
	p.SetViews(nil, nil)
	assertContains(t, stripAnsi(p.View()), "0 workflows", "Review", "enter start")
	p.SetDriver(errors.New("exec failed"))
	p.SetViews(nil, nil)
	assertContains(t, stripAnsi(p.View()), "cannot start a driver: exec failed")

	// Never read: the error is the body.
	fresh := NewWorkflowPanel(&fakeWorkflowSource{}, nil)
	fresh.SetSize(80, 24)
	fresh.Show()
	fresh.SetViews(nil, errors.New("database is locked"))
	assertContains(t, stripAnsi(fresh.View()), "cannot read workflows: database is locked")
}

func TestWorkflowPanel_AFailedReadKeepsTheList(t *testing.T) {
	run, rd := runningWorkflowView()
	p, _ := panelWith(t, []workflow.View{run}, map[string]workflowDetail{"wfa1": rd})
	p.SetViews(nil, errors.New("database is locked"))
	got := stripAnsi(p.View())
	assertContains(t, got, "! wf steering-fix", "cannot read workflows (showing the last read): database is locked")
	// An action's own message wins over the read error, and a good read clears it.
	p.setStatus("paused", false)
	assertContains(t, stripAnsi(p.View()), "paused")
	p.SetViews([]workflow.View{run}, nil)
	p.setStatus("", false)
	if strings.Contains(stripAnsi(p.View()), "cannot read") {
		t.Error("the read error outlived a good read")
	}
}

func TestWorkflowPanel_KeepsTheHighlightAcrossReads(t *testing.T) {
	run, _ := runningWorkflowView()
	ready, _ := readyWorkflowView()
	p, _ := panelWith(t, []workflow.View{run, ready}, nil)
	p.move(1)
	if p.SelectedID() != "wfb2" {
		t.Fatalf("selected %q", p.SelectedID())
	}
	// A new workflow appears first; the highlight stays on the same one.
	fresh := ready
	w := *ready.Workflow
	w.ID = "wfnew"
	fresh.Workflow = &w
	p.SetViews([]workflow.View{fresh, run, ready}, nil)
	if p.SelectedID() != "wfb2" {
		t.Errorf("highlight moved to %q", p.SelectedID())
	}
	// The workflow it was on disappears: fall back to the first.
	p.SetViews([]workflow.View{fresh, run}, nil)
	if p.SelectedID() != "wfnew" {
		t.Errorf("highlight = %q after its workflow vanished", p.SelectedID())
	}
}

func TestWorkflowPanel_ShortCatalogKeepsTheCursorInView(t *testing.T) {
	p, _ := panelWith(t, nil, nil)
	p.SetSize(80, 1) // the least rows a list gets
	for i, k := range p.catalog {
		p.catCursor = i
		if got := stripAnsi(p.View()); !strings.Contains(got, "› "+k.Title) {
			t.Errorf("kind %d: the highlighted %q is not in view:\n%s", i, k.Title, got)
		}
	}
}
