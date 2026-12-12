package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// --- accounts and config dirs --------------------------------------------------------

// A Codex role with no account runs on the Codex home new sessions got
// when the workflow was created: a global or profile [codex].config_dir
// set later stops the step instead of moving it.
func TestResearch_AnUnnamedCodexRoleKeepsItsHome(t *testing.T) {
	for _, config := range []struct {
		label string
		block string
	}{
		{label: "global", block: "[codex]"},
		{label: "profile", block: "[profiles._test.codex]"},
	} {
		t.Run(config.label, func(t *testing.T) {
			h, crew := newResearchHarness(t)
			crew.jobs = crew.jobs[1:] // the code job, a Codex role
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("AGENTDECK_PROFILE", "_test")
			t.Setenv("CODEX_HOME", "")
			t.Cleanup(session.ClearUserConfigCache)
			before, after := t.TempDir(), t.TempDir()
			writeClaudeConfig(t, fmt.Sprintf("%s\nconfig_dir = %q\n", config.block, before))
			resolve := func(account string) string {
				i := &session.Instance{Tool: "codex", Command: "codex", Account: account}
				return i.ResolvedCodexHome()
			}
			if got := resolve(""); got != before {
				t.Fatalf("fixture: configured initial home %q, resolved %q", before, got)
			}
			w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion, ProfileName: "_test"})
			if err != nil {
				t.Fatal(err)
			}
			writeClaudeConfig(t, fmt.Sprintf("%s\nconfig_dir = %q\n", config.block, after))
			w = h.run(w.ID, 40)
			for _, launch := range h.f.launches {
				if launch.Tool == "codex" && resolve(launch.Account) != before {
					t.Fatalf("%s launched on Codex home %q, want %q or a blocked step", launch.Title, resolve(launch.Account), before)
				}
			}
			var blocked *Attempt
			for _, a := range h.attempts(w.ID) {
				if a.ExecState == ExecBlocked {
					blocked = a
				}
			}
			if w.State != StateBlocked || blocked == nil || blocked.Assignment.Tool != "codex" || !strings.Contains(blocked.Reason, after) {
				t.Fatalf("state %s, blocked %+v", w.State, blocked)
			}
			// Put back, the step runs.
			writeClaudeConfig(t, fmt.Sprintf("%s\nconfig_dir = %q\n", config.block, before))
			if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
				t.Fatal(err)
			}
			if w = h.run(w.ID, 100); w.State != StateReady {
				t.Fatalf("state %s: %s", w.State, w.Reason)
			}
		})
	}
}

// Every step under the lead starts in the group the workflow was created
// in, not the one the lead was moved to: its account and config dir are
// the ones the workflow checked.
func TestResearch_StepsStartInTheWorkflowsGroup(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(session.ClearUserConfigCache)
	writeClaudeConfig(t, "")
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Group: "fixture", Kind: KindResearch, Goal: researchQuestion})
	if err != nil {
		t.Fatal(err)
	}
	if w = h.run(w.ID, 100); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	for _, l := range h.f.launches {
		if l.Group != "fixture" {
			t.Errorf("%s starts in group %q, want fixture", l.Title, l.Group)
		}
		if args := LaunchArgs(l); slices.Contains(args, "--inherit-group") {
			t.Errorf("%s inherits the lead's group: %v", l.Title, args)
		}
	}
}

// A lead moved to a group whose Claude config dir differs from the one
// the workflow was created with gets no further step: a restart there
// would run it on another account.
func TestResearch_ALeadMovedToAnotherConfigDirStopsTheWorkflow(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(session.ClearUserConfigCache)
	elsewhere := t.TempDir()
	writeClaudeConfig(t, "[groups.other.claude]\nconfig_dir = \""+elsewhere+"\"\n")
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Group: "fixture", Kind: KindResearch, Goal: researchQuestion})
	if err != nil {
		t.Fatal(err)
	}
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		crew.act(f, s)
		if a := attemptForSession(t, h.c, s); a.Role == RoleLead {
			s.info.Group = "other" // the user moves the lead
		}
	}
	w = h.run(w.ID, 100)
	atts := h.attempts(w.ID)
	last := atts[len(atts)-1]
	if w.State != StateBlocked || !strings.Contains(last.Reason, elsewhere) || !strings.Contains(last.Reason, `"other"`) {
		t.Fatalf("state %s, last step %s %s: %q", w.State, last.ID, last.ExecState, last.Reason)
	}
	for _, l := range h.f.launches {
		if l.Group == "other" {
			t.Errorf("%s started in the lead's new group", l.Title)
		}
	}
}

// A Claude command that is a launcher of its own (not the claude binary)
// picks the account itself unless it reads the one agent-deck chose: a
// role with a named account cannot hold and waits for the user, and a
// command changed since creation stops every Claude step.
func TestResearch_AClaudeLauncherCommand(t *testing.T) {
	t.Run("named account", func(t *testing.T) {
		h, crew := newResearchHarness(t)
		crew.jobs = crew.jobs[:1]
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		t.Cleanup(session.ClearUserConfigCache)
		writeClaudeConfig(t, "[claude]\ncommand = \"cdw\"\n[profiles.personal.claude]\nconfig_dir = \""+t.TempDir()+
			"\"\n[workflow.accounts.research]\nlead = \"personal\"\n")
		w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion})
		if err != nil {
			t.Fatal(err)
		}
		w = h.run(w.ID, 10)
		atts := h.attempts(w.ID)
		if w.State != StateBlocked || len(h.f.launches) != 0 || !strings.Contains(atts[0].Reason, `"cdw"`) {
			t.Fatalf("state %s, %d launches, reason %q", w.State, len(h.f.launches), atts[0].Reason)
		}
	})
	t.Run("named account it takes from agent-deck", func(t *testing.T) {
		h, crew := newResearchHarness(t)
		crew.jobs = crew.jobs[:1]
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		t.Cleanup(session.ClearUserConfigCache)
		launcher := filepath.Join(t.TempDir(), "claude-launcher")
		writeT(t, launcher, "#!/bin/sh\nCLAUDE_CONFIG_DIR=$AGENTDECK_RESOLVED_CONFIG_DIR exec claude \"$@\"\n")
		if err := os.Chmod(launcher, 0o755); err != nil {
			t.Fatal(err)
		}
		writeClaudeConfig(t, "[claude]\ncommand = \""+launcher+"\"\n[profiles.personal.claude]\nconfig_dir = \""+t.TempDir()+
			"\"\n[workflow.accounts.research]\nlead = \"personal\"\n")
		w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion})
		if err != nil {
			t.Fatal(err)
		}
		if w = h.run(w.ID, 100); w.State != StateReady {
			t.Fatalf("state %s: %s", w.State, w.Reason)
		}
	})
	t.Run("changed", func(t *testing.T) {
		h, crew := newResearchHarness(t)
		crew.jobs = crew.jobs[:1]
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		t.Cleanup(session.ClearUserConfigCache)
		writeClaudeConfig(t, "[claude]\ncommand = \"claude --debug\"\n")
		w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindResearch, Goal: researchQuestion})
		if err != nil {
			t.Fatal(err)
		}
		writeClaudeConfig(t, "[claude]\ncommand = \"cdw\"\n")
		w = h.run(w.ID, 10)
		atts := h.attempts(w.ID)
		if w.State != StateBlocked || len(h.f.launches) != 0 || !strings.Contains(atts[0].Reason, `"cdw"`) {
			t.Fatalf("state %s, %d launches, reason %q", w.State, len(h.f.launches), atts[0].Reason)
		}
		writeClaudeConfig(t, "[claude]\ncommand = \"claude --debug\"\n")
		if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
			t.Fatal(err)
		}
		if w = h.run(w.ID, 100); w.State != StateReady {
			t.Fatalf("state %s: %s", w.State, w.Reason)
		}
	})
}

// --- the first wave works on its own -----------------------------------------------------

// A researcher reads the question and the user's sources, never the
// workflow's own files: no plan with its hypotheses, no other job, no
// evidence.
func TestResearch_AResearcherCannotReadThePlan(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	w := h.createResearch(nil)
	h.run(w.ID, 20)
	plan := h.attempts(w.ID)[0]
	path := h.c.acceptedPath(w, plan)
	if body, err := os.ReadFile(path); err != nil || !strings.Contains(string(body), "SECRET-HYPOTHESIS") {
		t.Fatalf("fixture did not create a plan with hypotheses: %s, %v", body, err)
	}
	launched := false
	for _, l := range h.f.launches {
		if !strings.HasSuffix(l.Title, "-research-web") {
			continue
		}
		launched = true
		for _, hidden := range []string{path, filepath.Join(plan.ArtifactsDir, ReportFile), h.c.LedgerPath(w), h.c.jobsPath(w)} {
			for _, dir := range l.ReadDirs {
				if rel, err := filepath.Rel(dir, hidden); err == nil && filepath.IsLocal(rel) {
					t.Errorf("read dir %s holds %s", dir, hidden)
				}
			}
		}
		if !slices.Contains(l.ReadDirs, filepath.Join(h.c.researchDir(w), "context")) || !slices.Contains(l.ReadDirs, h.repo) {
			t.Errorf("read dirs %v lack the question or the research directory", l.ReadDirs)
		}
	}
	if !launched {
		t.Fatal("no web researcher was launched")
	}
}

// Research started in a directory that holds the workflow's own files (the
// home directory, say) does not give that directory to a first-wave
// researcher, and its prompt says so.
func TestResearch_AStartDirectoryThatHoldsTheWorkflowIsLeftOut(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	start := filepath.Dir(h.c.Root)
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: start, Kind: KindResearch, Goal: researchQuestion, Accounts: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 20)
	for _, a := range h.attempts(w.ID) {
		if a.Role != RoleResearcher || a.SessionID == "" {
			continue
		}
		spec := h.f.sessions[a.SessionID].spec
		for _, dir := range spec.ReadDirs {
			if rel, err := filepath.Rel(dir, filepath.Join(h.c.Root, w.ID)); err == nil && filepath.IsLocal(rel) {
				t.Errorf("%s reads %s, which holds the workflow", a.ID, dir)
			}
		}
		if p := crew.prompts[a.ID]; !strings.Contains(p, start) || !strings.Contains(p, "holds this workflow's own files") {
			t.Errorf("%s's prompt does not say the start directory is left out:\n%s", a.ID, p)
		}
		return
	}
	t.Fatal("no researcher was launched")
}

// --- running researchers ---------------------------------------------------------------

// A researcher that runs once more waits until the session it replaces is
// stopped: max_parallel counts sessions that may still work, not attempts.
func TestResearch_ARerunWaitsUntilTheSessionItReplacesIsStopped(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.inTurn["researcher/web"] = true
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		if n == 1 {
			r.Sources[0].Access = "invalid"
		}
		return r
	}
	w := h.createResearch(&ResearchOptions{MaxParallel: 1})
	h.run(w.ID, 5)
	old := h.attempts(w.ID)[1]
	if old.ExecState != ExecRunning {
		t.Fatalf("fixture did not launch the first researcher: %+v", old)
	}
	stopper := &stopFails{fakeSessions: h.f, id: old.SessionID, fail: true}
	h.c.Sessions = stopper
	stale := time.Now().Add(-reportSettle - time.Minute)
	if err := os.Chtimes(filepath.Join(old.ArtifactsDir, ReportFile), stale, stale); err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 5)
	running := 0
	for _, s := range h.f.sessions {
		if strings.HasSuffix(s.title, "-research-web") && s.info.Status == "running" {
			running++
		}
	}
	if running > 1 {
		t.Fatalf("max_parallel=1 but %d researcher sessions run after the stop failed", running)
	}
	atts := h.attempts(w.ID)
	rerun := atts[len(atts)-1]
	if rerun.PrevAttemptID != old.ID || rerun.ExecState != ExecQueued || !strings.Contains(rerun.Reason, old.ID) {
		t.Fatalf("the rerun does not wait for %s: %+v", old.ID, rerun)
	}
	// Once the old session stops, the rerun starts and finishes its turn.
	stopper.fail = false
	crew.inTurn["researcher/web"] = false
	if w = h.run(w.ID, 100); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	if h.f.sessions[old.SessionID].info.Status != "stopped" {
		t.Error("the old session was not stopped")
	}
}

// A job the user runs again after its wave blocked waits the same way
// when its old session did not stop.
func TestResearch_ARetriedJobWaitsForItsOldSession(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.inTurn["researcher/web"] = true
	crew.findings = func(job *ResearchJob, a *Attempt, n int) *FindingsReport {
		r := defaultFindings(job, a)
		if n <= 2 {
			r.Sources[0].Access = "invalid"
		}
		return r
	}
	w := h.createResearch(&ResearchOptions{MaxParallel: 1})
	stuck := &stopIgnored{fakeSessions: h.f}
	h.c.Sessions = stuck
	stale := time.Now().Add(-reportSettle - time.Minute)
	var failed *Attempt
	for range 40 {
		h.run(w.ID, 1)
		for _, a := range h.attempts(w.ID) {
			if a.Role == RoleResearcher && a.ExecState == ExecRunning {
				if a.PrevAttemptID != "" {
					stuck.id = a.SessionID // the rerun's session will not stop
				}
				_ = os.Chtimes(filepath.Join(a.ArtifactsDir, ReportFile), stale, stale)
			}
			// A first wave with no report blocks on its last job.
			if a.Role == RoleResearcher && a.ExecState == ExecBlocked {
				failed = a
			}
		}
		if failed != nil {
			break
		}
	}
	if failed == nil || failed.SessionID != stuck.id {
		t.Fatalf("fixture: the job did not fail with its session running: %+v", failed)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 3)
	atts := h.attempts(w.ID)
	retried := atts[len(atts)-1]
	if retried.SessionID != "" || retried.ExecState != ExecQueued || !strings.Contains(retried.Reason, failed.ID) {
		t.Fatalf("the retried job does not wait for %s: %+v", failed.ID, retried)
	}
	stuck.id = ""
	crew.inTurn["researcher/web"] = false
	if w = h.run(w.ID, 100); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
}

// stopIgnored answers a stop of one session without stopping it.
type stopIgnored struct {
	*fakeSessions
	id string
}

func (s *stopIgnored) Stop(ctx context.Context, id string) error {
	if id != "" && id == s.id {
		return nil
	}
	return s.fakeSessions.Stop(ctx, id)
}

// --- recovering the lead and fitting the budget ------------------------------------------

// A lead whose launch got no answer but whose session started: the retry
// sends the step to that session, and planning goes on.
func TestResearch_ARetriedLeadUsesTheSessionItsLaunchStarted(t *testing.T) {
	h, crew := newResearchHarness(t)
	ctx := context.Background()
	w := h.createResearch(nil)
	old := h.attempts(w.ID)[0]
	h.f.launchErr = func(spec LaunchSpec) error {
		if spec.Title == old.SessionTitle {
			crew.act(h.f, h.f.sessions[h.f.byTitle[spec.Title]])
			return errors.New("lost launch acknowledgement")
		}
		return nil
	}
	h.run(w.ID, 10)
	before := h.attempts(w.ID)[0]
	if before.ExecState != ExecBlocked || before.SessionID != "" {
		t.Fatalf("fixture did not lose the launch: %+v", before)
	}
	if _, err := h.c.Retry(ctx, w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	w = h.run(w.ID, 30)
	if w.Phase == PhasePlan {
		t.Fatalf("the retry did not finish planning: %s %s: %s", w.State, w.Phase, w.Reason)
	}
	launches := 0
	for _, l := range h.f.launches {
		if l.Title == old.SessionTitle {
			launches++
		}
	}
	if launches != 1 || len(h.f.sends) == 0 {
		t.Errorf("the lead was launched %d times and sent %d steps", launches, len(h.f.sends))
	}
}

// A plan sent back once still leaves the smallest budget a job, its
// synthesis and its audit.
func TestResearch_TheSmallestBudgetKeepsAJobAfterAPlanCorrection(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[:1]
	crew.plan = func(p *ResearchPlanReport, n int) {
		if n == 1 {
			p.Question = "wrong question"
		}
	}
	w := h.createResearch(&ResearchOptions{MaxSteps: 6, MaxRevisions: -1})
	w = h.run(w.ID, 30)
	jobs, err := h.c.Store.View().ResearchJobs(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || w.State != StateReady {
		var states []string
		for _, a := range h.attempts(w.ID) {
			states = append(states, string(a.Phase)+"/"+string(a.ExecState))
		}
		t.Fatalf("state %s, %d jobs; steps %v", w.State, len(jobs), states)
	}
}

// Every file a Claude researcher's prompt points it at is in its own
// directory or a directory it may read: the question, its job and, in a
// later wave, the evidence it rests on.
func TestResearch_AResearcherCanReadEveryFileItsPromptNames(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.directions = []DirectionReport{{Decision: DecisionResearch, Jobs: []JobRequest{
		{Role: ResearchWeb, Question: "Which release note names the drop?", Sources: []string{"vendor docs"}, Trigger: "E1.1 shows a reset",
			Why: "dates the regression", Resolves: "a release note with a version", Inputs: []string{"E1.1"}},
	}}}
	w := h.createResearch(nil)
	if w = h.run(w.ID, 120); w.State != StateReady {
		t.Fatalf("state %s: %s", w.State, w.Reason)
	}
	own := filepath.Join(h.c.Root, w.ID)
	path := regexp.MustCompile(regexp.QuoteMeta(h.c.Root) + `[^\s,;:"'()]*`)
	inputs := false
	for _, l := range h.f.launches {
		if l.Tool != "claude" || !strings.Contains(l.Title, "-research-") {
			continue
		}
		prompt, err := os.ReadFile(l.MessageFile)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range path.FindAllString(string(prompt), -1) {
			p = strings.TrimRight(p, ".")
			inputs = inputs || strings.HasSuffix(p, "inputs.json")
			if p == own || p == l.Path || strings.HasPrefix(p, l.Path+string(filepath.Separator)) {
				continue
			}
			readable := false
			for _, d := range l.ReadDirs {
				readable = readable || p == d || strings.HasPrefix(p, d+string(filepath.Separator))
			}
			if !readable {
				t.Errorf("%s is told to read %s, outside %s and %q", l.Title, p, l.Path, l.ReadDirs)
			}
		}
	}
	if !inputs {
		t.Error("no later-wave Claude researcher was given earlier evidence")
	}
}
