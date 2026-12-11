package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// --- fixtures ---------------------------------------------------------------

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitCmd(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// newRepo makes a repository with one commit on main, and sets a git
// identity for the test process (the merge uses the user's identity).
func newRepo(t *testing.T) string {
	t.Helper()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.invalid",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.invalid", "GIT_CONFIG_NOSYSTEM": "1"} {
		t.Setenv(k, v)
	}
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, repo, "init", "-q", "-b", "main")
	writeT(t, filepath.Join(repo, "README"), "base\n")
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", "base")
	return repo
}

func writeT(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := statedb.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	return NewStore(db)
}

// fakeSessions plays the agents and the verifier in-process. Each launched
// session gets a behaviour by role, read from the session title.
type fakeSessions struct {
	mu       sync.Mutex
	next     int
	byTitle  map[string]string
	sessions map[string]*fakeSession
	launches []LaunchSpec
	// behaviours; nil means the session just sits there idle.
	think  func(f *fakeSessions, s *fakeSession)
	code   func(f *fakeSessions, s *fakeSession)
	review func(f *fakeSessions, s *fakeSession)
	// kinds: a launch or a send of a catalog kind's agent; nil means the
	// session just sits there.
	agent   func(f *fakeSessions, s *fakeSession)
	sends   []fakeSend
	sendErr error
	// launchErr, when set, fails a launch after the session was created:
	// agent-deck killed before it could report the session.
	launchErr func(spec LaunchSpec) error
	// stopErr, when set, fails a stop of the session it returns an error for.
	stopErr func(id string) error
}

type fakeSend struct{ id, file string }

type fakeSession struct {
	id, title string
	spec      LaunchSpec
	info      SessionInfo
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{byTitle: map[string]string{}, sessions: map[string]*fakeSession{}}
}

func (f *fakeSessions) Launch(ctx context.Context, spec LaunchSpec) (LaunchResult, error) {
	f.mu.Lock()
	if _, ok := f.byTitle[spec.Title]; ok {
		f.mu.Unlock()
		return LaunchResult{}, ErrSessionExists
	}
	if p, ok := f.sessions[spec.Parent]; spec.Parent != "" && (!ok || !p.info.Exists) {
		// agent-deck refuses a sub-session of a session it does not have.
		f.mu.Unlock()
		return LaunchResult{}, fmt.Errorf("launch --parent %s: NOT_FOUND", spec.Parent)
	}
	f.next++
	s := &fakeSession{id: fmt.Sprintf("sess-%d", f.next), title: spec.Title, spec: spec}
	s.info = SessionInfo{ID: s.id, Exists: true, Status: "running"}
	f.byTitle[spec.Title] = s.id
	f.sessions[s.id] = s
	f.launches = append(f.launches, spec)
	f.mu.Unlock()
	if f.launchErr != nil {
		if err := f.launchErr(spec); err != nil {
			s.info.Status = "waiting"
			return LaunchResult{}, err
		}
	}
	switch {
	case spec.Command == "die" || spec.Command == "hang":
		// a verifier that dies before writing anything
	case spec.Command != "":
		specPath := strings.TrimPrefix(spec.Command, "run-checks ")
		var cs CheckRunSpec
		b, err := os.ReadFile(specPath)
		if err != nil {
			return LaunchResult{}, err
		}
		if err := json.Unmarshal(b, &cs); err != nil {
			return LaunchResult{}, err
		}
		if _, err := RunChecks(ctx, cs); err != nil {
			return LaunchResult{}, err
		}
		s.info.Status = "stopped"
	case strings.HasSuffix(spec.Title, "-think") && f.think != nil:
		f.think(f, s)
	case strings.HasSuffix(spec.Title, "-code") && f.code != nil:
		f.code(f, s)
	case strings.HasSuffix(spec.Title, "-review") && f.review != nil:
		f.review(f, s)
	case f.agent != nil:
		f.agent(f, s)
	}
	return LaunchResult{SessionID: s.id}, nil
}

func (f *fakeSessions) Send(ctx context.Context, id, file string) error {
	f.mu.Lock()
	s, ok := f.sessions[id]
	if f.sendErr != nil {
		f.mu.Unlock()
		return f.sendErr
	}
	f.sends = append(f.sends, fakeSend{id: id, file: file})
	if ok {
		s.info.Status = "running"
	}
	f.mu.Unlock()
	if !ok {
		return fmt.Errorf("no session %s", id)
	}
	if f.agent != nil {
		f.agent(f, s)
	}
	return nil
}

func (f *fakeSessions) Find(ctx context.Context, title string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.byTitle[title]
	return id, ok, nil
}

func (f *fakeSessions) Info(ctx context.Context, id string) (SessionInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return SessionInfo{ID: id}, nil
	}
	return s.info, nil
}

func (f *fakeSessions) Stop(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopErr != nil {
		if err := f.stopErr(id); err != nil {
			return err
		}
	}
	if s, ok := f.sessions[id]; ok {
		s.info.Status = "stopped"
	}
	return nil
}

func (f *fakeSessions) count(suffix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, l := range f.launches {
		if strings.HasSuffix(l.Title, suffix) {
			n++
		}
	}
	return n
}

// attemptOf reads the attempt behind a fake session by its title.
func attemptOf(t *testing.T, c *Controller, s *fakeSession) *Attempt {
	t.Helper()
	id := s.title[:strings.LastIndex(s.title, "-")]
	a, err := c.Store.View().Attempt(id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// implementer commits feature.txt with content and writes its report.
func implementer(t *testing.T, c *Controller, content string) func(*fakeSessions, *fakeSession) {
	return func(f *fakeSessions, s *fakeSession) {
		a := attemptOf(t, c, s)
		writeT(t, filepath.Join(a.Workspace, "feature.txt"), content)
		writeT(t, filepath.Join(a.Workspace, "attempt.txt"), a.ID+"\n")
		gitT(t, a.Workspace, "add", "feature.txt", "attempt.txt")
		gitT(t, a.Workspace, "commit", "-q", "-m", "feature "+a.ID)
		writeReport(t, a, ImplementationReport{SchemaVersion: 1, ReportType: "implementation", WorkflowID: a.WorkflowID,
			TaskID: a.TaskID, AttemptID: a.ID, Status: "done", Summary: "added feature.txt"})
		s.info.Status = "waiting"
	}
}

// reviewer passes, or requests changes for the first `reject` reviews.
func reviewer(t *testing.T, c *Controller, reject int) func(*fakeSessions, *fakeSession) {
	n := 0
	return func(f *fakeSessions, s *fakeSession) {
		a := attemptOf(t, c, s)
		n++
		r := ReviewReport{SchemaVersion: 1, ReportType: "review", WorkflowID: a.WorkflowID, TaskID: a.TaskID, AttemptID: a.ID,
			SnapshotID: a.SnapshotID, Verdict: "pass", Summary: "fine", Findings: []Finding{}}
		if n <= reject {
			r.Verdict = "changes_requested"
			r.Findings = []Finding{{ID: "F1", Severity: "blocking", Kind: "confirmed_defect", File: "feature.txt", Line: 1,
				Summary: "wrong content", Expected: "good", Actual: "bad", Evidence: "cat feature.txt"}}
		}
		writeReport(t, a, r)
		s.info.Status = "waiting"
	}
}

func writeReport(t *testing.T, a *Attempt, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(a.ArtifactsDir, ReportFile), string(b))
}

type harness struct {
	t    *testing.T
	repo string
	c    *Controller
	f    *fakeSessions
}

func newHarness(t *testing.T, checks ...Check) *harness {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	h := &harness{t: t, repo: newRepo(t), f: newFakeSessions()}
	h.c = &Controller{Store: newStore(t), Sessions: h.f, Root: filepath.Join(t.TempDir(), "workflows"),
		RunnerCommand: func(p string) string { return "run-checks " + p }}
	return h
}

func (h *harness) create(checks ...Check) *Workflow {
	h.t.Helper()
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Goal: "add feature.txt saying good",
		DoneWhen: "feature.txt contains good", Profile: Profile{Name: "test", Checks: checks},
		Roles: Roles{Code: Assignment{Tool: "codex"}, Review: Assignment{Tool: "claude", Account: "personal"}}})
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

// run ticks until the workflow stops changing state or limit ticks pass.
func (h *harness) run(id string, limit int) *Workflow {
	h.t.Helper()
	var w *Workflow
	for i := 0; i < limit; i++ {
		if err := h.c.Tick(context.Background()); err != nil {
			h.t.Fatal(err)
		}
		var err error
		if w, err = h.c.Store.View().Workflow(id); err != nil {
			h.t.Fatal(err)
		}
		if w.State != StateActive {
			return w
		}
	}
	return w
}

var goodCheck = Check{Name: "content", Argv: []string{"sh", "-c", "grep -qx good feature.txt"}, FailExitCodes: []int{1}}

// --- tests ------------------------------------------------------------------

// An implementer that writes its report before it commits is judged once
// its turn is over, not sent to the user while it is still committing.
func TestController_ReportIsJudgedWhenTheTurnIsOver(t *testing.T) {
	h := newHarness(t)
	var busy *fakeSession
	h.f.code = func(f *fakeSessions, s *fakeSession) {
		a := attemptOf(t, h.c, s)
		writeReport(t, a, ImplementationReport{SchemaVersion: 1, ReportType: "implementation", WorkflowID: a.WorkflowID,
			TaskID: a.TaskID, AttemptID: a.ID, Status: "done", Summary: "added feature.txt"})
		writeT(t, filepath.Join(a.Workspace, "feature.txt"), "good\n")
		busy = s
	}
	h.f.review = reviewer(t, h.c, 0)
	w := h.create(goodCheck)
	if got := h.run(w.ID, 10); got.State != StateActive {
		t.Fatalf("state %s (%s) while the implementer is committing, want active", got.State, got.Reason)
	}
	a := attemptOf(t, h.c, busy)
	gitT(t, a.Workspace, "add", "feature.txt")
	gitT(t, a.Workspace, "commit", "-q", "-m", "feature")
	h.f.mu.Lock()
	busy.info.Status = "waiting"
	h.f.mu.Unlock()
	if got := h.run(w.ID, 30); got.State != StateReady {
		t.Fatalf("state %s (%s) after the turn, want ready", got.State, got.Reason)
	}
}

func TestController_HappyPathReachesReadyWithoutTouchingTarget(t *testing.T) {
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 0)
	targetBefore := gitT(t, h.repo, "rev-parse", "main")
	w := h.create(goodCheck)

	w = h.run(w.ID, 20)
	if w.State != StateReady || w.Verification != VerifPassed {
		t.Fatalf("state %s/%s reason %q, want ready_for_user/passed", w.State, w.Verification, w.Reason)
	}
	if got := gitT(t, h.repo, "rev-parse", "main"); got != targetBefore {
		t.Fatalf("target branch moved from %s to %s", targetBefore, got)
	}
	if dirt, _ := Dirt(context.Background(), h.repo); len(dirt) != 0 {
		t.Fatalf("user checkout changed: %v", dirt)
	}
	if got := gitT(t, h.repo, "rev-parse", w.ResultBranch); got != w.ResultCommit {
		t.Fatalf("result branch %s at %s, want %s", w.ResultBranch, got, w.ResultCommit)
	}
	// The verifier ran twice (candidate and integration), the review once:
	// the integrated tree equals the reviewed one, so no final review.
	if n := h.f.count("-verify"); n != 2 {
		t.Fatalf("verifier sessions = %d, want 2", n)
	}
	if n := h.f.count("-review"); n != 1 {
		t.Fatalf("review sessions = %d, want 1", n)
	}
	_, task, atts, err := h.c.load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Acceptance != AccAccepted || task.FixIterations != 0 {
		t.Fatalf("task acceptance %s, fixes %d", task.Acceptance, task.FixIterations)
	}
	for _, a := range atts {
		if a.Role == RoleVerify {
			rs, _ := h.c.Store.View().Receipts(a.ID)
			if len(rs) != 1 || rs[0].Outcome != OutcomePass {
				t.Fatalf("receipts of %s = %+v", a.ID, rs)
			}
		}
		if a.Role == RoleReview && a.Independence != "procedural" {
			t.Fatalf("codex implementer + claude reviewer: independence %q", a.Independence)
		}
	}
}

func TestController_ReviewFindingsStartFixThenAccept(t *testing.T) {
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 1)
	w := h.create(goodCheck)
	w = h.run(w.ID, 30)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q, want ready", w.State, w.Reason)
	}
	_, task, atts, _ := h.c.load(w.ID)
	if task.FixIterations != 1 {
		t.Fatalf("fix iterations %d, want 1", task.FixIterations)
	}
	var rejected *Attempt
	for _, a := range atts {
		if a.Role == RoleReview && a.Verdict == AccNeedsChanges {
			rejected = a
		}
	}
	// A review with blocking findings finished fine: needs_changes, not failed.
	if rejected == nil || rejected.ExecState != ExecFinished {
		t.Fatalf("rejected review = %+v, want finished + needs_changes", rejected)
	}
	fs, _ := h.c.Store.View().Findings(rejected.ID)
	if len(fs) != 1 || fs[0].Severity != "blocking" {
		t.Fatalf("findings = %+v", fs)
	}
	// The fix attempt reused the implementer's branch and stopped its session first.
	codes := 0
	for _, a := range atts {
		if a.Role == RoleCode {
			codes++
			if a.Branch != "wf/"+w.ID {
				t.Fatalf("code attempt %s on branch %s", a.ID, a.Branch)
			}
		}
	}
	if codes != 2 {
		t.Fatalf("code attempts = %d, want 2", codes)
	}
}

func TestController_FixLimitBlocks(t *testing.T) {
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	h.f.review = reviewer(t, h.c, 100)
	w := h.create(goodCheck)
	w = h.run(w.ID, 40)
	if w.State != StateBlocked || !strings.Contains(w.Reason, "limit") {
		t.Fatalf("state %s reason %q, want blocked at the fix limit", w.State, w.Reason)
	}
	_, task, _, _ := h.c.load(w.ID)
	if task.FixIterations != 2 || task.Acceptance != AccNeedsChanges {
		t.Fatalf("fixes %d acceptance %s", task.FixIterations, task.Acceptance)
	}
}

func TestController_FailedCheckRequestsFix(t *testing.T) {
	h := newHarness(t)
	n := 0
	h.f.code = func(f *fakeSessions, s *fakeSession) {
		n++
		content := "bad\n"
		if n > 1 {
			content = "good\n"
		}
		implementer(t, h.c, content)(f, s)
	}
	h.f.review = reviewer(t, h.c, 0)
	w := h.create(goodCheck)
	w = h.run(w.ID, 30)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q, want ready", w.State, w.Reason)
	}
	_, task, _, _ := h.c.load(w.ID)
	if task.FixIterations != 1 {
		t.Fatalf("fix iterations %d, want 1", task.FixIterations)
	}
}

// Scenario 7: an agent that ends its turn (or exits 0) without a valid
// report never produces an accepted candidate.
func TestController_TurnEndWithoutReportWaitsForUser(t *testing.T) {
	h := newHarness(t)
	h.c.TurnGrace = time.Millisecond
	h.f.code = func(f *fakeSessions, s *fakeSession) {
		a := attemptOf(t, h.c, s)
		writeT(t, filepath.Join(a.Workspace, "feature.txt"), "good\n")
		gitT(t, a.Workspace, "add", ".")
		gitT(t, a.Workspace, "commit", "-q", "-m", "x")
		s.info.Status = "waiting" // "done", but no report
	}
	w := h.create(goodCheck)
	time.Sleep(5 * time.Millisecond)
	w = h.run(w.ID, 10)
	if w.State != StateWaitingInput || !strings.Contains(w.Reason, "without writing its report") {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	if n := h.f.count("-verify"); n != 0 {
		t.Fatalf("verifier started %d time(s) without a report", n)
	}
}

// Scenario 12: a report written for another attempt is not this attempt's.
func TestController_ReportOfAnotherAttemptIsRejected(t *testing.T) {
	h := newHarness(t)
	h.f.code = func(f *fakeSessions, s *fakeSession) {
		a := attemptOf(t, h.c, s)
		writeReport(t, a, ImplementationReport{SchemaVersion: 1, ReportType: "implementation", WorkflowID: a.WorkflowID,
			TaskID: a.TaskID, AttemptID: a.WorkflowID + "-99", Status: "done", Summary: "stale"})
		s.info.Status = "waiting"
	}
	w := h.create(goodCheck)
	w = h.run(w.ID, 10)
	if w.State != StateWaitingInput || !strings.Contains(w.Reason, "attempt_id") {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
}

// Scenario 2: quota, auth or model trouble blocks; nothing is switched.
func TestController_QuotaBlocksWithoutSwitching(t *testing.T) {
	h := newHarness(t)
	h.f.code = func(f *fakeSessions, s *fakeSession) { s.info.Status, s.info.Substate = "error", "usage-limit" }
	w := h.create(goodCheck)
	w = h.run(w.ID, 10)
	if w.State != StateBlocked || !strings.Contains(w.Reason, "usage-limit") {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	if n := len(h.f.launches); n != 1 {
		t.Fatalf("launches = %d, want 1 (no fallback)", n)
	}
	if got := h.f.launches[0]; got.Tool != "codex" || got.Account != "" {
		t.Fatalf("launch spec changed: %+v", got)
	}
}

// Scenario 9/10: a session already launched under the attempt's title (a
// crash after launch, before the record) is adopted, never launched twice.
func TestController_DispatchAdoptsExistingSession(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	_, _, atts, _ := h.c.load(w.ID)
	if _, err := h.f.Launch(context.Background(), LaunchSpec{Title: atts[0].SessionTitle}); err != nil {
		t.Fatal(err)
	}
	if err := h.c.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	a, _ := h.c.Store.View().Attempt(atts[0].ID)
	if a.SessionID != "sess-1" || a.ExecState != ExecRunning {
		t.Fatalf("attempt %+v, want adopted sess-1 running", a)
	}
	if n := h.f.count("-code"); n != 1 {
		t.Fatalf("code launches = %d, want 1", n)
	}
}

// Pause stops new dispatches.
func TestController_PausedWorkflowDispatchesNothing(t *testing.T) {
	h := newHarness(t)
	w := h.create(goodCheck)
	if err := h.c.Store.Update(func(tx *Tx) error { w.Paused = true; return tx.UpdateWorkflow(w) }); err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 3)
	if n := len(h.f.launches); n != 0 {
		t.Fatalf("paused workflow launched %d session(s)", n)
	}
}

// The integration branch is cut from the target's current tip: a target
// that moved gives a new tree, which needs a final review.
func TestController_MovedTargetNeedsFinalReview(t *testing.T) {
	h := newHarness(t)
	h.f.code = implementer(t, h.c, "good\n")
	reviews := 0
	h.f.review = func(f *fakeSessions, s *fakeSession) {
		reviews++
		if reviews == 1 { // the target moves while the review runs
			writeT(t, filepath.Join(h.repo, "OTHER"), "x\n")
			gitT(t, h.repo, "add", "OTHER")
			gitT(t, h.repo, "commit", "-q", "-m", "other work")
		}
		reviewer(t, h.c, 0)(f, s)
	}
	w := h.create(goodCheck)
	w = h.run(w.ID, 30)
	if w.State != StateReady {
		t.Fatalf("state %s reason %q", w.State, w.Reason)
	}
	if reviews != 2 {
		t.Fatalf("reviews = %d, want 2 (task review + final review of the new tree)", reviews)
	}
}

func TestController_StoreRoundTripAndLeases(t *testing.T) {
	s := newStore(t)
	err := s.Update(func(tx *Tx) error {
		if err := tx.AcquireLease("dut:a", "wf1", "a1", ""); err != nil {
			return err
		}
		if err := tx.AcquireLease("dut:a", "wf1", "a1", ""); err != nil {
			return fmt.Errorf("re-acquire by the holder: %w", err)
		}
		err := tx.AcquireLease("dut:a", "wf2", "b1", "")
		var held *LeaseHeldError
		if !errors.As(err, &held) || held.AttemptID != "a1" {
			return fmt.Errorf("second owner got %v", err)
		}
		if err := tx.ReleaseLease("dut:a", "b1"); err != nil {
			return err
		}
		ls, err := tx.Leases()
		if err != nil || len(ls) != 1 {
			return fmt.Errorf("a non-holder released the lease: %v %v", ls, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
