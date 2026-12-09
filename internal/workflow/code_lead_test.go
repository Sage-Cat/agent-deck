package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// leadImplementer plays the lead of a code workflow: on its launch and on
// every message it implements the workflow's newest implementer attempt.
func leadImplementer(t *testing.T, c *Controller, content string) func(*fakeSessions, *fakeSession) {
	return func(f *fakeSessions, s *fakeSession) {
		views, err := c.List()
		if err != nil {
			t.Fatal(err)
		}
		id := ""
		for _, v := range views {
			for _, x := range v.Attempts {
				if x.Role == RoleCode && x.SessionTitle == s.title {
					id = v.Workflow.ID
				}
			}
		}
		if id == "" {
			t.Fatalf("session %q is not a lead", s.title)
		}
		_, _, atts, err := c.load(id)
		if err != nil {
			t.Fatal(err)
		}
		var a *Attempt
		for _, x := range atts {
			if x.Role == RoleCode {
				a = x
			}
		}
		if a == nil {
			t.Fatal("no implementer attempt")
		}
		writeT(t, filepath.Join(a.Workspace, "feature.txt"), content)
		writeT(t, filepath.Join(a.Workspace, "attempt.txt"), a.ID+"\n")
		gitT(t, a.Workspace, "add", "feature.txt", "attempt.txt")
		gitT(t, a.Workspace, "commit", "-q", "-m", "feature "+a.ID)
		writeReport(t, a, ImplementationReport{SchemaVersion: 1, ReportType: "implementation", WorkflowID: a.WorkflowID,
			TaskID: a.TaskID, AttemptID: a.ID, Status: "done", Summary: "added feature.txt"})
		s.info.Status = "waiting"
	}
}

func (h *harness) createCode() *Workflow {
	h.t.Helper()
	w, err := h.c.Create(context.Background(), CreateOptions{Kind: KindCode, Repo: h.repo, Goal: "add feature.txt saying good",
		DoneWhen: "feature.txt contains good", Profile: Profile{Name: "test", Checks: []Check{goodCheck}}})
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

func TestCodeKind_LeadParentsEverySessionAndGetsFixesAsMessages(t *testing.T) {
	h := newHarness(t)
	h.f.agent = leadImplementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 1)
	w := h.createCode()
	w = h.run(w.ID, 40)
	if w.State != StateReady || w.ResultCommit == "" {
		t.Fatalf("state %s reason %q, want ready with a result commit", w.State, w.Reason)
	}
	v, err := h.c.Load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind != KindCode || v.LeadSessionID == "" || v.ResultPath != "" {
		t.Fatalf("view kind %q lead %q result %q", v.Kind, v.LeadSessionID, v.ResultPath)
	}
	k, _ := LookupKind(KindCode)
	lead := h.f.launches[0]
	if lead.Title != codeLeadTitle(w) || lead.Parent != "" || lead.Group != session.GroupPathForProject(w.RepoPath) ||
		lead.Model != k.Lead.Assignment.Model || lead.Tool != k.Lead.Assignment.Tool {
		t.Fatalf("lead launched as %+v, want a top-level %s session in the repository's group", lead, k.Lead.Assignment)
	}
	for _, l := range h.f.launches[1:] {
		if l.Parent != v.LeadSessionID || l.Group != "" {
			t.Fatalf("%s: parent %q group %q, want a sub-session of the lead %s", l.Title, l.Parent, l.Group, v.LeadSessionID)
		}
		if l.Title == lead.Title {
			t.Fatal("the lead was launched twice")
		}
		if strings.HasSuffix(l.Title, "-review") && l.Model != k.Peers[0].Assignment.Model {
			t.Fatalf("reviewer %s runs %s, want %s", l.Title, l.Model, k.Peers[0].Assignment.Model)
		}
	}
	// Verifier for the candidate, the fix and the integration; review of
	// the candidate and of the fix.
	if n := h.f.count("-verify"); n != 3 {
		t.Fatalf("verifier sessions = %d, want 3", n)
	}
	_, task, atts, _ := h.c.load(w.ID)
	if task.FixIterations != 1 {
		t.Fatalf("fix iterations %d, want 1", task.FixIterations)
	}
	var fix *Attempt
	for _, a := range atts {
		if a.Role == RoleCode && a.SessionID != v.LeadSessionID {
			t.Fatalf("implementer attempt %s ran in %s, not in the lead", a.ID, a.SessionID)
		}
		if a.Role == RoleCode && a.PrevAttemptID != "" {
			fix = a
		}
	}
	if fix == nil {
		t.Fatal("no fix attempt")
	}
	want := filepath.Join(fix.ArtifactsDir, PromptFile)
	if len(h.f.sends) != 1 || h.f.sends[0].id != v.LeadSessionID || h.f.sends[0].file != want {
		t.Fatalf("sends = %+v, want the fix prompt %s sent to the lead", h.f.sends, want)
	}
	prompt, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "You are the lead of this workflow") {
		t.Fatalf("fix prompt does not tell the lead its role:\n%s", prompt)
	}
	if info, _ := h.f.Info(context.Background(), v.LeadSessionID); sessionEnded(info) {
		t.Fatal("the lead was stopped for its fix")
	}
}

func TestCodeKind_EndedLeadBlocksTheFixUntilItIsBackAndRetried(t *testing.T) {
	h := newHarness(t)
	h.f.agent = leadImplementer(t, h.c, "good\n")
	rejectOnce := reviewer(t, h.c, 1)
	first := true
	h.f.review = func(f *fakeSessions, s *fakeSession) {
		rejectOnce(f, s)
		if first {
			first = false
			// The user closes the lead while the reviewer works.
			for _, x := range f.sessions {
				if x.spec.Parent == "" && x.spec.Command == "" {
					x.info.Status = "stopped"
				}
			}
		}
	}
	w := h.createCode()
	w = h.run(w.ID, 40)
	if w.State != StateBlocked || !strings.Contains(w.Reason, "lead's session has ended") {
		t.Fatalf("state %s reason %q, want blocked on the ended lead", w.State, w.Reason)
	}
	if len(h.f.sends) != 0 {
		t.Fatalf("sends = %+v, want none to an ended lead", h.f.sends)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "has ended") {
		t.Fatalf("retry with the lead still ended: %v", err)
	}
	v, _ := h.c.Load(w.ID)
	h.f.sessions[v.LeadSessionID].info.Status = "waiting" // started again by the user
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 40)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q, want ready once the lead is back", w.State, w.Reason)
	}
	if len(h.f.sends) != 1 || h.f.sends[0].id != v.LeadSessionID {
		t.Fatalf("sends = %+v, want one fix to the lead", h.f.sends)
	}
	if n := h.f.count(codeLeadTitle(w)); n != 1 {
		t.Fatalf("lead launches = %d, want 1", n)
	}
}

func TestCodeKind_AgentsAreFixed(t *testing.T) {
	h := newHarness(t)
	h.f.agent = leadImplementer(t, h.c, "good\n")
	base := CreateOptions{Kind: KindCode, Repo: h.repo, Goal: "g", Profile: Profile{Name: "test", Checks: []Check{goodCheck}}}
	for name, o := range map[string]CreateOptions{
		"roles":  func() CreateOptions { o := base; o.Roles = Roles{Code: Assignment{Tool: "codex"}}; return o }(),
		"preset": func() CreateOptions { o := base; o.Preset = "cheap"; return o }(),
	} {
		if _, err := h.c.Create(context.Background(), o); err == nil || !strings.Contains(err.Error(), "fixed agents") {
			t.Fatalf("%s: create = %v, want refused", name, err)
		}
	}
	w := h.createCode()
	for _, role := range []Role{RoleCode, RoleReview} {
		if err := h.c.Assign(w.ID, role, Assignment{Tool: "codex"}); err == nil || !strings.Contains(err.Error(), "fixed agents") {
			t.Fatalf("assign %s = %v, want refused", role, err)
		}
	}
	// The lead ends its turn without a report: its step waits for the user.
	h.f.agent = func(f *fakeSessions, s *fakeSession) { s.info.Status = "waiting" }
	h.c.TurnGrace = time.Nanosecond
	w = h.run(w.ID, 10)
	if w.State != StateWaitingInput {
		t.Fatalf("state %s reason %q, want waiting for the silent lead", w.State, w.Reason)
	}
	as := Assignment{Tool: "codex"}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Assignment: &as}); err == nil {
		t.Fatal("retry moved the lead's step to another agent")
	}
}

func TestCodeKind_CancelStopsTheLeadAndItsSubSessions(t *testing.T) {
	h := newHarness(t)
	h.f.agent = leadImplementer(t, h.c, "good\n")
	h.f.review = func(*fakeSessions, *fakeSession) {} // the reviewer is still at work
	w := h.createCode()
	h.run(w.ID, 10)
	if _, err := h.c.Cancel(context.Background(), w.ID); err != nil {
		t.Fatal(err)
	}
	for id, s := range h.f.sessions {
		if !sessionEnded(s.info) {
			t.Fatalf("session %s (%s) still runs after cancel", id, s.title)
		}
	}
}

func TestController_OlderKindsKeepTheirGroupAndStopThePreviousWriter(t *testing.T) {
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 1)
	w := h.create(goodCheck)
	w = h.run(w.ID, 30)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	for _, l := range h.f.launches {
		if l.Parent != "" || l.Group != "workflows/"+w.ID {
			t.Fatalf("%s: parent %q group %q, want the workflow's group", l.Title, l.Parent, l.Group)
		}
	}
	if len(h.f.sends) != 0 {
		t.Fatalf("sends = %+v, want a session per implementer attempt", h.f.sends)
	}
	if n := h.f.count("-code"); n != 2 {
		t.Fatalf("implementer sessions = %d, want 2", n)
	}
	first := h.f.sessions[h.f.byTitle[h.f.launches[0].Title]]
	if !sessionEnded(first.info) {
		t.Fatal("the first implementer was not stopped before its fix")
	}
}

func TestCodeKind_DeletedLeadIsReplacedByTheNextStep(t *testing.T) {
	h := newHarness(t)
	h.f.agent = leadImplementer(t, h.c, "good\n")
	rejectOnce := reviewer(t, h.c, 1)
	first, deleted := true, ""
	h.f.review = func(f *fakeSessions, s *fakeSession) {
		rejectOnce(f, s)
		if first {
			first = false
			// The user deletes the lead while the reviewer works.
			deleted = s.spec.Parent
			delete(f.byTitle, f.sessions[deleted].title)
			f.sessions[deleted].info = SessionInfo{ID: deleted}
		}
	}
	w := h.createCode()
	w = h.run(w.ID, 40)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q, want ready with a new lead", w.State, w.Reason)
	}
	v, _ := h.c.Load(w.ID)
	if v.LeadSessionID == "" || v.LeadSessionID == deleted {
		t.Fatalf("lead %q, want the replacement of %s", v.LeadSessionID, deleted)
	}
	if n := h.f.count(codeLeadTitle(w)); n != 2 {
		t.Fatalf("lead launches = %d, want 2", n)
	}
	last := h.f.launches[len(h.f.launches)-1]
	if last.Parent != v.LeadSessionID {
		t.Fatalf("%s: parent %q, want the new lead %s", last.Title, last.Parent, v.LeadSessionID)
	}
}

func TestCodeKind_RetryAfterAnUnreportedLaunchSendsToThatSession(t *testing.T) {
	h := newHarness(t)
	h.f.agent = leadImplementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 0)
	h.f.launchErr = func(spec LaunchSpec) error {
		if spec.Parent == "" {
			return errors.New("launch interrupted")
		}
		return nil
	}
	w := h.createCode()
	w = h.run(w.ID, 10)
	if w.State != StateBlocked || !strings.Contains(w.Reason, "launch failed") {
		t.Fatalf("state %s reason %q, want blocked on the launch", w.State, w.Reason)
	}
	h.f.launchErr = nil
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 30)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q, want ready", w.State, w.Reason)
	}
	if n := h.f.count(codeLeadTitle(w)); n != 1 {
		t.Fatalf("lead launches = %d, want 1", n)
	}
	want := filepath.Join(next.ArtifactsDir, PromptFile)
	if len(h.f.sends) != 1 || h.f.sends[0].file != want {
		t.Fatalf("sends = %+v, want the retry's prompt %s sent to the session found", h.f.sends, want)
	}
}

func TestCodeKind_OwnLaunchIsAdoptedAfterACrash(t *testing.T) {
	h := newHarness(t)
	w := h.createCode()
	_, _, atts, _ := h.c.load(w.ID)
	a := atts[0]
	// The controller marked the launch, agent-deck started the session with
	// the prompt, and the controller died before recording it.
	a.DispatchState = DispatchUnknown
	if err := h.c.Store.Update(func(tx *Tx) error { return tx.UpdateAttempt(a) }); err != nil {
		t.Fatal(err)
	}
	h.f.byTitle[a.SessionTitle] = "sess-crash"
	h.f.sessions["sess-crash"] = &fakeSession{id: "sess-crash", title: a.SessionTitle,
		info: SessionInfo{ID: "sess-crash", Exists: true, Status: "running"}}
	h.run(w.ID, 2)
	_, _, atts, _ = h.c.load(w.ID)
	if atts[0].SessionID != "sess-crash" || len(h.f.launches) != 0 || len(h.f.sends) != 0 {
		t.Fatalf("session %q, launches %d, sends %d: want its own launch adopted without a second prompt",
			atts[0].SessionID, len(h.f.launches), len(h.f.sends))
	}
}

func TestCodeKind_ReportAndPromptsNameTheKind(t *testing.T) {
	h := newHarness(t)
	h.f.agent = leadImplementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 0)
	w := h.createCode()
	w = h.run(w.ID, 30)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	jsonPath, mdPath, err := h.c.ExportReport(w.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	var r Report
	b, _ := os.ReadFile(jsonPath)
	if err := json.Unmarshal(b, &r); err != nil || r.Kind != KindCode || r.ResultFile != "" {
		t.Fatalf("report kind %q result file %q (%v)", r.Kind, r.ResultFile, err)
	}
	md, _ := os.ReadFile(mdPath)
	for _, want := range []string{"- Workflow: Code (code)", "## Agents", "Checks were run by the verifier"} {
		if !strings.Contains(string(md), want) {
			t.Fatalf("report.md lacks %q:\n%s", want, md)
		}
	}
	if strings.Contains(string(md), "result: `") {
		t.Fatalf("report.md names a result file for a code workflow:\n%s", md)
	}
	k, _ := LookupKind(KindCode)
	_, _, atts, _ := h.c.load(w.ID)
	for _, a := range atts {
		if a.Role != RoleReview {
			continue
		}
		p, _ := os.ReadFile(filepath.Join(a.ArtifactsDir, PromptFile))
		if !strings.Contains(string(p), k.Peers[0].Focus) {
			t.Fatalf("review prompt of %s lacks the reviewer's focus:\n%s", a.ID, p)
		}
	}
}

func TestCodeKind_StepsCannotBeMovedToAnotherAgent(t *testing.T) {
	h := newHarness(t)
	h.f.agent = func(f *fakeSessions, s *fakeSession) { s.info.Status, s.info.Substate = "waiting", "usage-limit" }
	w := h.createCode()
	w = h.run(w.ID, 5)
	if w.State != StateBlocked || strings.Contains(w.Reason, "assignment") {
		t.Fatalf("state %s reason %q, want blocked without advice to reassign", w.State, w.Reason)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Attempt: "nope"}); err == nil {
		t.Fatal("retry accepted a step that is not the blocked one")
	}
	if _, err := h.c.Create(context.Background(), CreateOptions{Kind: "coed", Repo: h.repo, Goal: "g",
		Profile: Profile{Name: "test", Checks: []Check{goodCheck}}, Roles: Roles{Code: Assignment{Tool: "codex"}, Review: Assignment{Tool: "claude"}}}); err == nil {
		t.Fatal("create accepted an unknown kind")
	}
}

func TestCodeKind_DeletedLeadBlocksAStepThatRunsUnderIt(t *testing.T) {
	h := newHarness(t)
	h.f.agent = leadImplementer(t, h.c, "good\n")
	pass := reviewer(t, h.c, 0)
	deleted := ""
	h.f.review = func(f *fakeSessions, s *fakeSession) {
		pass(f, s)
		// The user deletes the lead while the reviewer works; the review
		// passes, so the next step is a check under the lead.
		deleted = s.spec.Parent
		delete(f.byTitle, f.sessions[deleted].title)
		f.sessions[deleted].info = SessionInfo{ID: deleted}
	}
	w := h.createCode()
	w = h.run(w.ID, 30)
	if w.State != StateBlocked || !strings.Contains(w.Reason, "deleted") {
		t.Fatalf("state %s reason %q, want blocked on the deleted lead", w.State, w.Reason)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("retry with the lead deleted: %v", err)
	}
	if _, err := h.c.Cancel(context.Background(), w.ID); err != nil {
		t.Fatalf("cancel with the lead deleted: %v", err)
	}
}

// The reviewer is under the lead and never waits for the user: a review that
// ends without a report runs once more; a second one stops the workflow, and
// an unfinished review never counts toward integration.
func TestCodeKind_ReviewWithoutAReportRunsOnceMore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fails int
		state WorkflowState
	}{
		{"once", 1, StateReady},
		{"twice", 2, StateBlocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.f.agent = leadImplementer(t, h.c, "good\n")
			pass := reviewer(t, h.c, 0)
			n := 0
			h.f.review = func(f *fakeSessions, s *fakeSession) {
				if n++; n <= tc.fails {
					s.info.Status, s.info.Substate = "waiting", "process-exited"
					return
				}
				pass(f, s)
			}
			w := h.run(h.createCode().ID, 40)
			if w.State != tc.state {
				t.Fatalf("state %s (%s), want %s", w.State, w.Reason, tc.state)
			}
			reviews := 0
			for _, l := range h.f.launches {
				if strings.HasSuffix(l.Title, "-review") {
					reviews++
				}
			}
			if reviews != 2 {
				t.Fatalf("%d review sessions, want the first and one more", reviews)
			}
			if tc.state == StateBlocked && (w.ResultCommit != "" || !strings.Contains(w.Reason, "did not finish twice")) {
				t.Fatalf("result %q reason %q, want no result and the reason", w.ResultCommit, w.Reason)
			}
		})
	}
}

// A code workflow's lead goes to the group it was created from.
func TestCodeKind_LeadGoesToTheGroupItWasCreatedFrom(t *testing.T) {
	h := newHarness(t)
	h.f.agent = leadImplementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 0)
	w, err := h.c.Create(context.Background(), CreateOptions{Kind: KindCode, Repo: h.repo, Goal: "add feature.txt saying good",
		Profile: Profile{Name: "test", Checks: []Check{goodCheck}}, Group: "prpl"})
	if err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 5)
	if lead := h.f.launches[0]; lead.Title != codeLeadTitle(w) || lead.Group != "prpl" || lead.Parent != "" {
		t.Fatalf("lead launched as %+v, want top-level in prpl", lead)
	}
}
