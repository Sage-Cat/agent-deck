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

// reviewCrew plays the agents of a review workflow in the fake sessions.
type reviewCrew struct {
	t *testing.T
	c *Controller
	// findings each peer reports, by the label in its session title.
	findings map[string][]PeerFinding
	// probes the lead asks for in its rulings.
	probes []Probe
	// blockPeer makes the peer with this label report it cannot review.
	blockPeer string
	// silent makes these labels write nothing.
	silent map[string]bool
	// stuck makes the peer with this label stop without a report: "ended"
	// (its process exits), "menu" (a prompt in its session), "limit" (a
	// usage limit) or "garbage" (a report that is not JSON).
	stuck map[string]string
	// stuckRuns, when set for a label, is how many runs stay stuck.
	stuckRuns map[string]int
	// blockProbe makes the targeted checks report they could not run.
	blockProbe bool
	// leadQuestion makes the lead stop at its risk map to ask the user.
	leadQuestion string
	// silentLead makes the lead write nothing at its risk map.
	silentLead bool
	// resultLate makes the lead write its rulings, but not the result, and
	// stay in its turn.
	resultLate bool
	// inTurn keeps these agents in their turn after they wrote their
	// report: "lead/<phase>" or "peer/<label>".
	inTurn map[string]bool
	seen   []string // "<role>/<phase>" in the order the agents ran
}

func newReviewHarness(t *testing.T) (*harness, *reviewCrew) {
	t.Helper()
	h := newHarness(t)
	gitT(t, h.repo, "checkout", "-q", "-b", "topic")
	writeT(t, filepath.Join(h.repo, "timer.c"), "void arm(void) {}\n")
	gitT(t, h.repo, "add", "timer.c")
	gitT(t, h.repo, "commit", "-q", "-m", "timer")
	crew := &reviewCrew{t: t, c: h.c, silent: map[string]bool{}, stuck: map[string]string{}, stuckRuns: map[string]int{},
		inTurn: map[string]bool{}, findings: map[string][]PeerFinding{
			"sol":    {{Claim: "the timer is armed twice on retry", Location: "timer.c:1", Trigger: "retry after failure"}},
			"sonnet": {{Claim: "arm() ignores the clear request", Location: "timer.c:1"}},
		}}
	h.f.agent = crew.act
	return h, crew
}

func (h *harness) createReview(kind string) *Workflow {
	h.t.Helper()
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: kind, TargetRef: "topic",
		Goal: "review the timer change", DoneWhen: "every significant finding has a status"})
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

// attemptForSession is the newest unfinished attempt behind a session title.
func attemptForSession(t *testing.T, c *Controller, s *fakeSession) *Attempt {
	t.Helper()
	views, err := c.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		for i := len(v.Attempts) - 1; i >= 0; i-- {
			if a := v.Attempts[i]; a.SessionTitle == s.title && !a.ExecState.Terminal() {
				return a
			}
		}
	}
	t.Fatalf("no unfinished attempt for session %q", s.title)
	return nil
}

func labelOf(title string) string { return title[strings.LastIndex(title, "-")+1:] }

func (r *reviewCrew) write(path string, v any) {
	r.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		r.t.Fatal(err)
	}
	writeT(r.t, path, string(b))
}

func (r *reviewCrew) act(f *fakeSessions, s *fakeSession) {
	t := r.t
	a := attemptForSession(t, r.c, s)
	r.seen = append(r.seen, string(a.Role)+"/"+string(a.Phase))
	report := filepath.Join(a.ArtifactsDir, ReportFile)
	key := string(a.Role) + "/" + string(a.Phase)
	if a.Role == RolePeer {
		key = "peer/" + labelOf(s.title)
	}
	turnOver := !r.inTurn[key]
	defer func() {
		if turnOver {
			s.info.Status = "waiting"
		}
	}()
	switch {
	case a.Role == RolePeer:
		label := labelOf(s.title)
		if r.silent[label] {
			return
		}
		how := r.stuck[label]
		if n, limited := r.stuckRuns[label]; limited {
			if n <= 0 {
				how = ""
			}
			r.stuckRuns[label] = n - 1
		}
		switch how {
		case "ended":
			s.info.Substate = "process-exited"
			return
		case "menu":
			s.info.Substate = "interactive-menu"
			return
		case "limit":
			s.info.Substate = "usage-limit"
			return
		case "garbage":
			writeT(t, report, "{")
			return
		}
		rep := PeerReport{SchemaVersion: 1, ReportType: "peer_review", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done",
			Summary: "reviewed", Coverage: Coverage{Checked: "timer.c"}, Findings: r.findings[label]}
		if label == r.blockPeer {
			rep.Status, rep.Summary = "blocked", "cannot read the checkout"
		}
		r.write(report, rep)
	case a.Role == RoleLead && a.Phase == PhaseRiskmap:
		if r.silentLead {
			return
		}
		if r.leadQuestion != "" {
			r.write(report, StepReport{SchemaVersion: 1, ReportType: "riskmap", WorkflowID: a.WorkflowID, AttemptID: a.ID,
				Status: "blocked", Summary: r.leadQuestion})
			return
		}
		writeT(t, filepath.Join(a.ArtifactsDir, "riskmap.md"), "- timer lifetime\n")
		r.write(report, StepReport{SchemaVersion: 1, ReportType: "riskmap", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done"})
	case a.Role == RoleLead && a.Phase == PhaseArbitrate:
		var reg Register
		if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "register.json"), &reg); err != nil {
			t.Fatal(err)
		}
		rep := ArbitrationReport{SchemaVersion: 1, ReportType: "arbitration", WorkflowID: a.WorkflowID, AttemptID: a.ID,
			Status: "done", Summary: "ruled", Probes: r.probes}
		for _, f := range reg.Findings {
			rep.Findings = append(rep.Findings, Ruling{ID: f.ID, Status: RulingConfirmed, Significant: true, Reason: "seen in code"})
		}
		if len(r.probes) == 0 && !r.resultLate {
			writeT(t, r.c.ResultPath(&Workflow{ID: a.WorkflowID}), "1. Recommendation: fix F1\n")
		}
		turnOver = turnOver && !r.resultLate
		r.write(report, rep)
	case a.Role == RoleProbe && r.blockProbe:
		r.write(report, ProbeReport{SchemaVersion: 1, ReportType: "probe", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "blocked",
			Summary: "the board is not reachable"})
	case a.Role == RoleProbe:
		r.write(report, ProbeReport{SchemaVersion: 1, ReportType: "probe", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done",
			Results: []ProbeResult{{ID: "P1", Outcome: "confirmed", Answer: "armed twice"}}})
	case a.Role == RoleLead && a.Phase == PhaseReport:
		writeT(t, r.c.ResultPath(&Workflow{ID: a.WorkflowID}), "1. Recommendation: fix F1, confirmed by P1\n")
		r.write(report, StepReport{SchemaVersion: 1, ReportType: "final", WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done"})
	}
}

func launchesWithPrefix(f *fakeSessions, prefix string) []LaunchSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []LaunchSpec
	for _, l := range f.launches {
		if strings.HasPrefix(l.Title, prefix) {
			out = append(out, l)
		}
	}
	return out
}

func TestReview_LeadIsParentOfEveryOtherSession(t *testing.T) {
	h, crew := newReviewHarness(t)
	w := h.createReview(KindReview)
	if got := h.run(w.ID, 20); got.State != StateReady {
		t.Fatalf("state %s (%s), want ready", got.State, got.Reason)
	}
	v, err := h.c.Load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind != KindReview || v.LeadSessionID == "" {
		t.Fatalf("view kind %q lead %q", v.Kind, v.LeadSessionID)
	}
	h.f.mu.Lock()
	launches := append([]LaunchSpec(nil), h.f.launches...)
	sends := append([]fakeSend(nil), h.f.sends...)
	h.f.mu.Unlock()
	if len(launches) != 3 {
		t.Fatalf("%d launches, want the lead and two reviewers: %+v", len(launches), launches)
	}
	lead := launches[0]
	if lead.Parent != "" || lead.Group != session.GroupPathForProject(h.repo) || lead.Title != "Review - "+w.Title {
		t.Fatalf("lead launch %+v: want top level, in the repository's group, titled after the kind and the workflow", lead)
	}
	if lead.Model != "claude-opus-5-5" || lead.Effort != "xhigh" {
		t.Fatalf("lead runs %s/%s", lead.Model, lead.Effort)
	}
	models := map[string]bool{}
	for _, l := range launches[1:] {
		if l.Parent != v.LeadSessionID || l.Group != "" {
			t.Fatalf("reviewer %s: parent %q group %q, want a sub-session of %s", l.Title, l.Parent, l.Group, v.LeadSessionID)
		}
		models[l.Model] = true
	}
	if !models["gpt-6.2-sol"] || !models["claude-sonnet-5-5"] {
		t.Fatalf("reviewers %v", models)
	}
	if len(sends) != 1 || sends[0].id != v.LeadSessionID {
		t.Fatalf("sends %+v, want the rulings step sent to the lead", sends)
	}
	// The risk map comes before the rulings, the rulings after both reviews.
	if crew.seen[0] != "lead/riskmap" || crew.seen[len(crew.seen)-1] != "lead/arbitrate" {
		t.Fatalf("order %v", crew.seen)
	}
	b, err := os.ReadFile(v.ResultPath)
	if err != nil || !strings.Contains(string(b), "Recommendation") {
		t.Fatalf("result %q, %v", b, err)
	}
	// The lead stays open for questions about the result.
	if info, _ := h.f.Info(context.Background(), v.LeadSessionID); sessionEnded(info) {
		t.Fatal("the lead's session was stopped at ready")
	}
}

// The lead is "Deep_review - <title>": short, and still unique, since
// dispatch adopts a session by its title. A second workflow of the same
// title, or a session that already has the lead's title, moves the new
// title on to " (2)"; every lead step keeps the one title.
func TestReview_LeadTitleIsShortAndUnique(t *testing.T) {
	h, _ := newReviewHarness(t)
	create := func(title string) *Workflow {
		t.Helper()
		w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindReviewDeep, TargetRef: "topic",
			Title: title, Goal: "review the timer change"})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	first, second := create("timer"), create("timer")
	if first.Title != "timer" || second.Title != "timer (2)" {
		t.Fatalf("titles %q and %q, want timer and timer (2)", first.Title, second.Title)
	}
	h.f.mu.Lock()
	h.f.byTitle["Deep_review - mine"] = "someone-elses"
	h.f.mu.Unlock()
	if w := create("mine"); w.Title != "mine (2)" {
		t.Fatalf("title %q next to a session named Deep_review - mine, want mine (2)", w.Title)
	}
	if got := h.run(first.ID, 20); got.State != StateReady {
		t.Fatalf("state %s (%s), want ready", got.State, got.Reason)
	}
	v, err := h.c.Load(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	leads := 0
	for _, a := range v.Attempts {
		if a.Role == RoleLead {
			leads++
			if a.SessionTitle != "Deep_review - timer" || a.SessionID != v.LeadSessionID {
				t.Fatalf("lead step %s: session %q (%s), want Deep_review - timer (%s)", a.ID, a.SessionTitle, a.SessionID, v.LeadSessionID)
			}
		}
	}
	if leads < 2 {
		t.Fatalf("%d lead steps, want the risk map and the rulings", leads)
	}
}

// The lead goes to the group the workflow was created from; without one, to
// the repository's group.
func TestReview_LeadGoesToTheGroupItWasCreatedFrom(t *testing.T) {
	h, _ := newReviewHarness(t)
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindReview, TargetRef: "topic",
		Goal: "review the timer change", Group: "prpl"})
	if err != nil {
		t.Fatal(err)
	}
	h.run(w.ID, 2)
	lead := launchesWithPrefix(h.f, "Review - ")
	if len(lead) == 0 || lead[0].Group != "prpl" || lead[0].Parent != "" {
		t.Fatalf("lead launches %+v, want one top-level in prpl", lead)
	}
}

func TestReview_RegisterIsNeutral(t *testing.T) {
	h, _ := newReviewHarness(t)
	w := h.createReview(KindReview)
	h.run(w.ID, 20)
	v, err := h.c.Load(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	arb := lastFinished(v.Attempts, RoleLead, PhaseArbitrate)
	b, err := os.ReadFile(filepath.Join(arb.ArtifactsDir, "register.json"))
	if err != nil {
		t.Fatal(err)
	}
	reg := string(b)
	for _, leak := range []string{"sol", "sonnet", "gpt", "claude", "opus"} {
		if strings.Contains(strings.ToLower(reg), leak) {
			t.Fatalf("register names %q: %s", leak, reg)
		}
	}
	if !strings.Contains(reg, `"F1"`) || !strings.Contains(reg, `"F2"`) || !strings.Contains(reg, `"R1"`) {
		t.Fatalf("register without neutral ids: %s", reg)
	}
	// Who found what is in the history, not in a file next to the lead's.
	events, err := h.c.Store.View().Events(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	var mapping string
	for _, e := range events {
		if e.Kind == "register" {
			mapping = e.Detail
		}
	}
	var m map[string]map[string]string
	if err := json.Unmarshal([]byte(mapping), &m); err != nil || m["F1"]["label"] == "" || m["R1"]["model"] == "" {
		t.Fatalf("register event %q: %v", mapping, err)
	}
	err = filepath.WalkDir(filepath.Join(h.c.Root, w.ID), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(strings.ToLower(d.Name()), "register-map") {
			t.Errorf("a register map file is on disk: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReview_ProbeRoundEndsWithFinalStep(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.probes = []Probe{{ID: "P1", Question: "is the timer armed twice after retry?", FindingIDs: []string{"F1"}}}
	w := h.createReview(KindReview)
	if got := h.run(w.ID, 30); got.State != StateReady {
		t.Fatalf("state %s (%s), want ready", got.State, got.Reason)
	}
	v, _ := h.c.Load(w.ID)
	probes := launchesWithPrefix(h.f, w.ID)
	var probe *LaunchSpec
	for i := range probes {
		if strings.Contains(probes[i].Title, "-check-") {
			probe = &probes[i]
		}
	}
	if probe == nil || probe.Parent != v.LeadSessionID || probe.Model != "gpt-6.2-astra" {
		t.Fatalf("probe launch %+v, want astra under the lead", probe)
	}
	if got := strings.Join(crew.seen[len(crew.seen)-3:], " "); got != "lead/arbitrate probe/probe lead/report" {
		t.Fatalf("last steps %q", got)
	}
	if len(h.f.sends) != 2 {
		t.Fatalf("%d sends, want rulings and final", len(h.f.sends))
	}
	b, _ := os.ReadFile(v.ResultPath)
	if !strings.Contains(string(b), "P1") {
		t.Fatalf("result %q is not the final one", b)
	}
}

func TestReview_DeepKindUsesAstraAsLead(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.findings["opus"] = crew.findings["sonnet"]
	w := h.createReview(KindReviewDeep)
	if got := h.run(w.ID, 20); got.State != StateReady {
		t.Fatalf("state %s (%s), want ready", got.State, got.Reason)
	}
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if l := h.f.launches[0]; l.Model != "gpt-6.2-astra" || l.Tool != "codex" || l.Parent != "" {
		t.Fatalf("deep lead %+v", l)
	}
}

// A step under the lead never waits for the user: a reviewer that stops
// without a usable review ends its step with the reason, and the lead rules
// on what the others found.
func TestReview_StuckReviewerEndsItsStepAndTheLeadRules(t *testing.T) {
	for _, tc := range []struct {
		name, stuck, reason string
	}{
		{"reports blocked", "blocked", "cannot read the checkout"},
		{"stops silent", "silent", "stopped without writing its report"},
		{"waits at a prompt", "menu", "stopped at a prompt"},
		{"process exits", "ended", "session ended without a report"},
		{"writes garbage", "garbage", "report is not valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, crew := newReviewHarness(t)
			h.c.TurnGrace = time.Nanosecond
			switch tc.stuck {
			case "blocked":
				crew.blockPeer = "sonnet"
			case "silent":
				crew.silent["sonnet"] = true
			default:
				crew.stuck["sonnet"] = tc.stuck
			}
			w := h.createReview(KindReview)
			if got := h.run(w.ID, 30); got.State != StateReady {
				t.Fatalf("state %s (%s), want ready without the user", got.State, got.Reason)
			}
			v, _ := h.c.Load(w.ID)
			var peer, arb *Attempt
			for _, a := range v.Attempts {
				if a.Role == RolePeer && strings.HasSuffix(a.SessionTitle, "-review-sonnet") {
					peer = a
				}
				if a.Role == RoleLead && a.Phase == PhaseArbitrate {
					arb = a
				}
			}
			if peer == nil || peer.ExecState != ExecFinished || peer.Verdict != AccInconclusive || !strings.Contains(peer.Reason, tc.reason) {
				t.Fatalf("stuck reviewer %+v, want finished without a verdict because %q", peer, tc.reason)
			}
			first := byID(v.Attempts, peer.PrevAttemptID)
			if first == nil || first.ExecState != ExecFailed || !strings.Contains(first.Reason, "runs once more") {
				t.Fatalf("first run %+v, want one more run before the step ends", first)
			}
			for _, a := range []*Attempt{first, peer} {
				if s := h.f.sessions[a.SessionID]; !sessionEnded(s.info) {
					t.Fatalf("session %s of a closed step still %s: it would wait in the tree", s.title, s.info.Status)
				}
			}
			var reg Register
			if err := readJSONLoose(filepath.Join(arb.ArtifactsDir, "register.json"), &reg); err != nil {
				t.Fatal(err)
			}
			missing := 0
			for _, c := range reg.Coverage {
				if !c.Complete && strings.Contains(c.NotChecked, tc.reason) {
					missing++
				}
			}
			if missing != 1 || len(reg.Findings) != 1 {
				t.Fatalf("register %+v, want the other reviewer's finding and why this one is missing", reg)
			}
		})
	}
}

// The lead's output is judged once its turn is over: rulings written before
// the result do not stop the workflow for the user while the lead goes on.
func TestReview_LeadStillWritingIsNotAskingTheUser(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.resultLate = true
	w := h.createReview(KindReview)
	if got := h.run(w.ID, 30); got.State != StateActive {
		t.Fatalf("state %s (%s) while the lead is still writing, want active", got.State, got.Reason)
	}
	v, _ := h.c.Load(w.ID)
	lead := h.f.sessions[v.LeadSessionID]
	writeT(t, h.c.ResultPath(w), "1. Recommendation: fix F1\n")
	h.f.mu.Lock()
	lead.info.Status = "waiting"
	h.f.mu.Unlock()
	if got := h.run(w.ID, 10); got.State != StateReady {
		t.Fatalf("state %s (%s) after the lead's turn, want ready", got.State, got.Reason)
	}
}

// A report is judged once its agent's turn is over: the lead's rulings do
// not end the workflow, and a reviewer's half-written report does not end
// its step, while the agent is still at work.
func TestReview_ReportIsJudgedWhenTheTurnIsOver(t *testing.T) {
	for _, tc := range []struct{ name, agent, stuck string }{
		{"the lead's rulings", "lead/arbitrate", ""},
		{"a reviewer's unreadable report", "peer/sonnet", "garbage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, crew := newReviewHarness(t)
			crew.inTurn[tc.agent] = true
			if tc.stuck != "" {
				crew.stuck["sonnet"] = tc.stuck
				crew.stuckRuns["sonnet"] = 1
			}
			w := h.createReview(KindReview)
			if got := h.run(w.ID, 30); got.State != StateActive {
				t.Fatalf("state %s (%s) while the agent is in its turn, want active", got.State, got.Reason)
			}
			v, _ := h.c.Load(w.ID)
			for _, a := range v.Attempts {
				if a.ExecState == ExecFailed || a.Phase == PhaseArbitrate && a.ExecState == ExecFinished {
					t.Fatalf("step %s %s/%s was judged in its agent's turn: %s", a.ID, a.Role, a.Phase, a.Reason)
				}
			}
			crew.inTurn[tc.agent] = false
			h.f.mu.Lock()
			for _, s := range h.f.sessions {
				s.info.Status = "waiting"
			}
			h.f.mu.Unlock()
			if got := h.run(w.ID, 60); got.State != StateReady {
				t.Fatalf("state %s (%s) after the turn, want ready", got.State, got.Reason)
			}
		})
	}
}

// A report left untouched while the session never settles is judged anyway.
func TestReview_UntouchedReportIsJudgedAnyway(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.inTurn["lead/arbitrate"] = true
	w := h.createReview(KindReview)
	h.run(w.ID, 30)
	v, _ := h.c.Load(w.ID)
	arb := v.Attempts[len(v.Attempts)-1]
	old := time.Now().Add(-reportSettle - time.Minute)
	if err := os.Chtimes(filepath.Join(arb.ArtifactsDir, ReportFile), old, old); err != nil {
		t.Fatal(err)
	}
	if got := h.run(w.ID, 10); got.State != StateReady {
		t.Fatalf("state %s (%s), want ready", got.State, got.Reason)
	}
}

// A lead whose turn ends without the result needs the user.
func TestReview_LeadTurnOverWithoutTheResultWaits(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.resultLate = true
	w := h.createReview(KindReview)
	h.run(w.ID, 30)
	v, _ := h.c.Load(w.ID)
	lead := h.f.sessions[v.LeadSessionID]
	h.f.mu.Lock()
	lead.info.Status = "waiting"
	h.f.mu.Unlock()
	if got := h.run(w.ID, 10); got.State != StateWaitingInput || !strings.Contains(got.Reason, "missing or empty") {
		t.Fatalf("state %s (%s), want waiting for the missing result", got.State, got.Reason)
	}
}

// A reviewer that fails once runs once more, and its review counts.
func TestReview_ReviewerThatFailsOnceRunsOnceMore(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.stuck["sonnet"], crew.stuckRuns["sonnet"] = "ended", 1
	w := h.createReview(KindReview)
	if got := h.run(w.ID, 30); got.State != StateReady {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
	v, _ := h.c.Load(w.ID)
	arb := lastFinished(v.Attempts, RoleLead, PhaseArbitrate)
	var reg Register
	if err := readJSONLoose(filepath.Join(arb.ArtifactsDir, "register.json"), &reg); err != nil {
		t.Fatal(err)
	}
	if len(reg.Findings) != 2 || !reg.Coverage[0].Complete || !reg.Coverage[1].Complete {
		t.Fatalf("register %+v, want both reviews", reg)
	}
}

// With no usable review from any reviewer the workflow stops: a review
// without an independent review is not one. Retry runs the reviewer again.
func TestReview_NoUsableReviewStopsTheWorkflow(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.stuck["sonnet"], crew.stuck["sol"] = "ended", "garbage"
	w := h.createReview(KindReview)
	got := h.run(w.ID, 40)
	if got.State != StateBlocked || !strings.Contains(got.Reason, "no reviewer gave a usable review") {
		t.Fatalf("state %s (%s), want blocked without any review", got.State, got.Reason)
	}
	if len(h.f.sends) != 0 {
		t.Fatal("the lead got rulings to make without any review")
	}
	crew.stuck = map[string]string{}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := h.run(w.ID, 30); got.State != StateReady {
		t.Fatalf("after retry: state %s (%s)", got.State, got.Reason)
	}
}

// The turn grace runs from the first pass that saw a step stopped, not from
// its dispatch: a long review that pauses between two turns goes on.
func TestReview_PauseInALongReviewDoesNotEndIt(t *testing.T) {
	h, crew := newReviewHarness(t)
	clock := time.Now()
	h.c.Now = func() time.Time { return clock }
	crew.silent["sonnet"] = true
	w := h.createReview(KindReview)
	h.run(w.ID, 5)
	var s *fakeSession
	for _, x := range h.f.sessions {
		if strings.HasSuffix(x.title, "-review-sonnet") {
			s = x
		}
	}
	setStatus := func(st string) {
		h.f.mu.Lock()
		s.info.Status = st
		h.f.mu.Unlock()
	}
	setStatus("running")
	h.run(w.ID, 2)
	clock = clock.Add(10 * time.Minute)
	setStatus("waiting")
	h.run(w.ID, 2)
	if a := attemptForSession(t, h.c, s); a.ExecState.Terminal() {
		t.Fatalf("one pause ended the review: %+v", a)
	}
	crew.silent["sonnet"] = false
	crew.act(h.f, s)
	if got := h.run(w.ID, 30); got.State != StateReady {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
	v, _ := h.c.Load(w.ID)
	for _, a := range v.Attempts {
		if a.Role == RolePeer && a.Verdict == AccInconclusive {
			t.Fatalf("reviewer %s closed without its review", a.SessionTitle)
		}
	}
}

// The lead hears when the targeted checks gave no answers, and the review
// still ends.
func TestReview_UnansweredChecksReachTheLead(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.probes = []Probe{{ID: "P1", Question: "is the timer armed twice?"}}
	crew.blockProbe = true
	w := h.createReview(KindReview)
	if got := h.run(w.ID, 30); got.State != StateReady {
		t.Fatalf("state %s (%s), want ready", got.State, got.Reason)
	}
	v, _ := h.c.Load(w.ID)
	final := lastFinished(v.Attempts, RoleLead, PhaseReport)
	if final == nil {
		t.Fatal("no final step")
	}
	prompt, err := os.ReadFile(filepath.Join(final.ArtifactsDir, PromptFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "gave no answers") || !strings.Contains(string(prompt), "the board is not reachable") {
		t.Fatalf("final prompt does not say the checks gave no answers:\n%s", prompt)
	}
}

// Only the lead stops the workflow to ask the user, and a usage limit,
// which only the user can clear, still stops it.
func TestReview_OnlyTheLeadOrALimitStopsTheWorkflow(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.leadQuestion = "which version of the timer spec applies?"
	w := h.createReview(KindReview)
	if got := h.run(w.ID, 30); got.State != StateBlocked || !strings.Contains(got.Reason, crew.leadQuestion) ||
		!strings.Contains(got.Reason, "answer in its session, then retry") {
		t.Fatalf("state %s (%s), want blocked on the lead's question", got.State, got.Reason)
	}
	crew.leadQuestion = ""
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := h.run(w.ID, 30); got.State != StateReady {
		t.Fatalf("after the answer: state %s (%s)", got.State, got.Reason)
	}

	h, crew = newReviewHarness(t)
	crew.stuck["sonnet"] = "limit"
	w = h.createReview(KindReview)
	got := h.run(w.ID, 20)
	if got.State != StateBlocked || !strings.Contains(got.Reason, "usage-limit") {
		t.Fatalf("state %s (%s), want blocked by the reviewer's usage limit", got.State, got.Reason)
	}
	v, _ := h.c.Load(w.ID)
	if v.Workflow.Phase != PhaseReview || len(h.f.sends) != 0 {
		t.Fatal("the rulings started without every review")
	}
	crew.stuck = map[string]string{}
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if next.Role != RolePeer || !strings.HasSuffix(next.SessionTitle, "-review-sonnet") || next.Assignment.Model != "claude-sonnet-5-5" {
		t.Fatalf("retried %+v", next)
	}
	if got := h.run(w.ID, 20); got.State != StateReady {
		t.Fatalf("after retry: state %s (%s)", got.State, got.Reason)
	}
	if n := len(launchesWithPrefix(h.f, next.ID)); n != 1 {
		t.Fatalf("retried reviewer launched %d times", n)
	}
}

func mustKind(t *testing.T, id string) Kind {
	t.Helper()
	k, ok := LookupKind(id)
	if !ok {
		t.Fatalf("no kind %s", id)
	}
	return k
}

func TestReview_WaitingAndBlockedStepsDeriveTheWorkflowState(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.stuck["sonnet"] = "limit"
	crew.silentLead = true
	h.c.TurnGrace = time.Nanosecond // a lead turn that ends without a report needs the user at once
	w := h.createReview(KindReview)
	got := h.run(w.ID, 20)
	if got.State != StateBlocked {
		t.Fatalf("state %s, want blocked (one reviewer at its limit, the lead waiting)", got.State)
	}
	// Retrying the blocked one leaves the waiting lead: the workflow still
	// needs the user, it must not look active.
	crew.stuck = map[string]string{}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := h.run(w.ID, 20); got.State != StateWaitingInput {
		t.Fatalf("state %s (%s), want waiting for the silent lead", got.State, got.Reason)
	}
	// A step can be picked by id; a finished one cannot.
	v, _ := h.c.Load(w.ID)
	var done, waiting *Attempt
	for _, a := range v.Attempts {
		switch a.ExecState {
		case ExecFinished:
			done = a
		case ExecWaitingInput:
			waiting = a
		}
	}
	if done == nil || waiting == nil || waiting.Role != RoleLead {
		t.Fatalf("attempts %+v, want a finished reviewer and the waiting lead", v.Attempts)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Attempt: done.ID}); err == nil {
		t.Fatal("retried a finished step")
	}
	next, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Attempt: waiting.ID})
	if err != nil || next.PrevAttemptID != waiting.ID {
		t.Fatalf("retry by id: %+v, %v", next, err)
	}
}

func TestReview_CancelStopsEverySessionOfTheWorkflow(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.silent["sol"] = true
	w := h.createReview(KindReview)
	h.run(w.ID, 5)
	v, _ := h.c.Load(w.ID)
	if lastFinished(v.Attempts, RoleLead, PhaseRiskmap) == nil {
		t.Fatal("the risk map did not finish")
	}
	res, err := h.c.Cancel(context.Background(), w.ID)
	if err != nil {
		t.Fatal(err)
	}
	for id, s := range h.f.sessions {
		if !sessionEnded(s.info) {
			t.Fatalf("session %s (%s) still runs after cancel", id, s.title)
		}
	}
	if len(res.Stopped) != 3 {
		t.Fatalf("stopped %v, want the idle lead, the finished and the running reviewer", res.Stopped)
	}
}

func TestReview_RestartAdoptsSessionsInsteadOfLaunchingTwice(t *testing.T) {
	h, _ := newReviewHarness(t)
	w := h.createReview(KindReview)
	v, _ := h.c.Load(w.ID)
	// A previous controller launched the lead and crashed before recording it.
	if _, err := h.f.Launch(context.Background(), LaunchSpec{Title: v.Attempts[0].SessionTitle}); err != nil {
		t.Fatal(err)
	}
	if got := h.run(w.ID, 20); got.State != StateReady {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
	if n := len(launchesWithPrefix(h.f, v.Attempts[0].SessionTitle)); n != 1 {
		t.Fatalf("lead launched %d times", n)
	}
}

func TestReview_FailedSendBlocksAndIsNeverRepeatedAlone(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.f.sendErr = errors.New("delivery unconfirmed")
	w := h.createReview(KindReview)
	got := h.run(w.ID, 20)
	if got.State != StateBlocked || !strings.Contains(got.Reason, "may not have arrived") {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
	h.run(w.ID, 5)
	if len(h.f.sends) != 0 {
		t.Fatal("a failed send was repeated without the user")
	}
	h.f.sendErr = nil
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := h.run(w.ID, 20); got.State != StateReady {
		t.Fatalf("after retry: state %s (%s)", got.State, got.Reason)
	}
}

func TestReview_EndedLeadBlocksTheNextStep(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.silent["sol"] = true
	w := h.createReview(KindReview)
	h.run(w.ID, 5)
	v, _ := h.c.Load(w.ID)
	h.f.mu.Lock()
	h.f.sessions[v.LeadSessionID].info.Status = "stopped"
	h.f.mu.Unlock()
	// The silent reviewer finishes now.
	sol := v.Attempts[1]
	crew.silent["sol"] = false
	crew.act(h.f, h.f.sessions[sol.SessionID])
	got := h.run(w.ID, 20)
	if got.State != StateBlocked || !strings.Contains(got.Reason, "lead's session has ended") {
		t.Fatalf("state %s (%s)", got.State, got.Reason)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil {
		t.Fatal("retry sent a step to an ended lead")
	}
}

func TestReview_DeletedLeadSaysTheReviewMustStartAgain(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.silent["sol"] = true
	w := h.createReview(KindReview)
	h.run(w.ID, 5)
	v, _ := h.c.Load(w.ID)
	h.f.mu.Lock()
	delete(h.f.byTitle, h.f.sessions[v.LeadSessionID].title)
	h.f.sessions[v.LeadSessionID].info = SessionInfo{ID: v.LeadSessionID}
	h.f.mu.Unlock()
	sol := v.Attempts[1]
	crew.silent["sol"] = false
	crew.act(h.f, h.f.sessions[sol.SessionID])
	got := h.run(w.ID, 20)
	if got.State != StateBlocked || !strings.Contains(got.Reason, "deleted") || strings.Contains(got.Reason, "start it again") {
		t.Fatalf("state %s (%s), want blocked on the deleted lead", got.State, got.Reason)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("retry with the lead deleted: %v", err)
	}
}

func TestReview_DeletedLeadBlocksTheProbeUnderIt(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.probes = []Probe{{ID: "P1", Question: "is the timer armed twice after retry?", FindingIDs: []string{"F1"}}}
	act := h.f.agent
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		act(f, s)
		if crew.seen[len(crew.seen)-1] == "lead/arbitrate" {
			f.mu.Lock()
			delete(f.byTitle, s.title)
			s.info = SessionInfo{ID: s.id}
			f.mu.Unlock()
		}
	}
	w := h.createReview(KindReview)
	got := h.run(w.ID, 30)
	if got.State != StateBlocked || !strings.Contains(got.Reason, "deleted") {
		t.Fatalf("state %s (%s), want the probe blocked on the deleted lead", got.State, got.Reason)
	}
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err == nil || !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("retry with the lead deleted: %v", err)
	}
}

func TestReview_ArbitrationMustRuleOnEveryFinding(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		a := attemptForSession(t, h.c, s)
		if a.Role == RoleLead && a.Phase == PhaseArbitrate {
			writeT(t, h.c.ResultPath(&Workflow{ID: a.WorkflowID}), "result\n")
			b, _ := json.Marshal(ArbitrationReport{SchemaVersion: 1, ReportType: "arbitration", WorkflowID: a.WorkflowID,
				AttemptID: a.ID, Status: "done", Findings: []Ruling{{ID: "F1", Status: RulingRefuted}}})
			writeT(t, filepath.Join(a.ArtifactsDir, ReportFile), string(b))
			s.info.Status = "waiting"
			return
		}
		(&reviewCrew{t: t, c: h.c, silent: map[string]bool{}, findings: map[string][]PeerFinding{
			"sol": {{Claim: "a", Location: "timer.c:1"}}, "sonnet": {{Claim: "b", Location: "timer.c:1"}}}}).act(f, s)
	}
	w := h.createReview(KindReview)
	got := h.run(w.ID, 20)
	if got.State != StateWaitingInput || !strings.Contains(got.Reason, "no ruling on F2") {
		t.Fatalf("state %s (%s), want waiting for the missing ruling", got.State, got.Reason)
	}
}

func TestReview_CreateRefusesAnEmptyChange(t *testing.T) {
	h := newHarness(t)
	gitT(t, h.repo, "checkout", "-q", "-b", "topic")
	_, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindReview, TargetRef: "topic", Goal: "review"})
	if err == nil || !strings.Contains(err.Error(), "nothing to review") {
		t.Fatalf("err %v", err)
	}
}

func TestReview_RetryRefusesReassignment(t *testing.T) {
	h, crew := newReviewHarness(t)
	crew.stuck["sol"] = "limit"
	w := h.createReview(KindReview)
	h.run(w.ID, 20)
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{Assignment: &Assignment{Tool: "claude"}}); err == nil {
		t.Fatal("a built-in workflow's step was reassigned")
	}
}

func TestCatalog_AgentsShowModelVersionAndEffort(t *testing.T) {
	want := map[string]string{
		KindReview:     "lead Opus 5.5 (xhigh), review Sol 6.2 (xhigh), review Sonnet 5.5 (xhigh), checks Astra 6.2 (xhigh)",
		KindReviewDeep: "lead Astra 6.2 (xhigh), review Sol 6.2 (xhigh), review Opus 5.5 (xhigh), checks Opus 5.5 (xhigh)",
		KindCode:       "lead and code Opus 5.5 (xhigh), review Sol 6.2 (xhigh), checks by the agent-deck verifier",
		KindWriting: "lead: writer and integrator Opus 5.5 (xhigh, own account), evidence Sol 6.2 (xhigh), science review Astra 6.2 (xhigh), " +
			"claims review Sol 6.2 (xhigh), editing review Sonnet 5.5 (xhigh, own account), validation Astra 6.2 (xhigh)",
		KindResearch: "lead Opus 5.5 (xhigh), web and literature research Opus 5.5 (xhigh), internal research Astra 6.2 (xhigh), " +
			"code and history research Astra 6.2 (xhigh), runtime research Astra 6.2 (xhigh), gaps and contradictions Astra 6.2 (xhigh), " +
			"synthesis Opus 5.5 (xhigh), evidence audit Astra 6.2 (xhigh)",
		KindRefactoring: "lead and implementer Opus 5.5 (xhigh), architecture review Astra 6.2 (xhigh), regression review Sol 6.2 (xhigh), " +
			"reliability review Sonnet 5.5 (xhigh), test engineering Astra 6.2 (xhigh), final audit Astra 6.2 (xhigh), hardware tests Sol 6.2 (xhigh), " +
			"checks by the agent-deck verifier",
	}
	for _, k := range Catalog() {
		if got := k.Agents(); got != want[k.ID] {
			t.Errorf("%s agents = %q, want %q", k.ID, got, want[k.ID])
		}
	}
}

func TestCatalog_KindsHaveOneLeadAndAPrice(t *testing.T) {
	for _, k := range Catalog() {
		if k.Lead.Assignment.Tool == "" || len(k.Peers) == 0 || k.Price == "" || k.Title == "" {
			t.Fatalf("kind %s is incomplete: %+v", k.ID, k)
		}
		review, writing := k.Family == FamilyReview, k.Family == FamilyWriting
		if IsReviewKind(k.ID) != review || IsWritingKind(k.ID) != writing || (review && k.Probe.Assignment.Tool == "") {
			t.Fatalf("kind %s: a review needs a probe, code and writing are not reviews", k.ID)
		}
		if writing && (k.Evidence.Assignment.Tool == "" || k.Validator.Assignment.Tool == "") {
			t.Fatalf("kind %s: writing needs an evidence builder and a validator", k.ID)
		}
		if !IsCatalogKind(k.ID) || IsCatalogKind("feature") {
			t.Fatal("catalog lookup")
		}
		labels := map[string]bool{}
		for _, p := range k.Peers {
			if labels[p.Label] || p.Focus == "" {
				t.Fatalf("kind %s: peer %s repeats a label or has no focus", k.ID, p.Label)
			}
			labels[p.Label] = true
		}
	}
}

func TestReview_ExportedReportPointsAtTheResultAndLeavesIt(t *testing.T) {
	h, _ := newReviewHarness(t)
	w := h.createReview(KindReview)
	h.run(w.ID, 20)
	before, err := os.ReadFile(h.c.ResultPath(w))
	if err != nil {
		t.Fatal(err)
	}
	_, md, err := h.c.ExportReport(w.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(md)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), h.c.ResultPath(w)) || !strings.Contains(string(b), "## Agents") || strings.Contains(string(b), "## Roles") {
		t.Fatalf("report.md:\n%s", b)
	}
	after, _ := os.ReadFile(h.c.ResultPath(w))
	if string(after) != string(before) {
		t.Fatal("exporting the report changed the lead's result")
	}
}

// Every agent under the lead is told never to ask or wait; the lead is told
// to decide alone and ask only about what it cannot settle.
func TestPrompts_OnlyTheLeadAsksTheUser(t *testing.T) {
	d := kindPromptData{WorkflowID: "wf", AttemptID: "wf-01", Kind: mustKind(t, KindReview), ReportPath: "/r", ScratchDir: "/s"}
	for _, a := range []*Attempt{{Role: RolePeer}, {Role: RoleProbe}} {
		p, err := renderKindPrompt(a, d)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(p), "never ask the user or wait for an answer") {
			t.Errorf("%s prompt lets the agent ask the user", a.Role)
		}
	}
	p, err := renderKindPrompt(&Attempt{Role: RoleLead, Phase: PhaseRiskmap}, d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(p), "Decide by yourself. Ask the user only about something important") {
		t.Error("the lead's prompt does not keep questions to the important ones")
	}
	for role, want := range map[Role]string{
		RoleReview: "Never ask in your session or wait for an answer",
		RoleThink:  "Never ask in your session or wait for an answer",
		RoleCode:   "Decide by yourself; nobody answers questions in your session",
	} {
		p, err := RenderPrompt(role, PromptData{WorkflowID: "wf", AttemptID: "wf-01"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(p), want) {
			t.Errorf("%s prompt lacks %q", role, want)
		}
	}
}

// Every agent of every built-in kind runs at xhigh on a full model id; the
// writing workflow's Claude agents run on accounts the configuration names.
func TestCatalog_EveryAgentRunsXhighOnAFullModelID(t *testing.T) {
	for _, k := range Catalog() {
		slots := append([]Slot{k.Lead, k.Probe, k.Evidence, k.Validator}, k.Peers...)
		for _, s := range slots {
			a := s.Assignment
			if a.Tool == "" {
				continue
			}
			if a.Effort != "xhigh" || !strings.Contains(a.Model, "-") || ModelName(a.Model) == a.Model {
				t.Errorf("kind %s slot %s: %+v, want xhigh on a known full model id", k.ID, s.Label, a)
			}
		}
	}
	k := mustKind(t, KindWriting)
	if !k.Lead.OwnAccount || k.Lead.Assignment.Model != "claude-opus-5-5" {
		t.Errorf("writing lead %+v, want Opus on its own account", k.Lead)
	}
	for _, p := range k.Peers {
		if p.Assignment.Tool == "claude" && (!p.OwnAccount || p.Assignment.Model != "claude-sonnet-5-5") {
			t.Errorf("writing reviewer %+v, want Sonnet on its own account", p)
		}
	}
}
