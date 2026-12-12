package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func depthOptions(t *testing.T, repo, kind, depth string) CreateOptions {
	t.Helper()
	o := CreateOptions{Repo: repo, Kind: kind, Goal: "review the timer change", TargetRef: "topic"}
	// Go ignores the future option on the old build. Observe Create's
	// effects, so a dropped depth is a product failure, not a build error.
	b, err := json.Marshal(map[string]string{"Depth": depth})
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestReviewDepthSlots(t *testing.T) {
	sol := Slot{Label: "sol", Assignment: Assignment{Tool: "codex", Model: "gpt-6.2-sol", Effort: "xhigh"}}
	sonnet := Slot{Label: "sonnet", Assignment: Assignment{Tool: "claude", Model: "claude-sonnet-5-5", Effort: "xhigh"}}
	opus := Slot{Label: "opus", Assignment: Assignment{Tool: "claude", Model: "claude-opus-5-5", Effort: "xhigh"}}
	astra := Slot{Label: "astra", Assignment: Assignment{Tool: "codex", Model: "gpt-6.2-astra", Effort: "xhigh"}}
	for _, tc := range []struct {
		id, title, summary, price string
		lead, second, check       Slot
	}{
		{"review", "Review", "Sol and Sonnet review independently; Opus maps the risks first, rules on every finding and writes the report",
			"~$0.80, +$0.36 with targeted checks", opus, sonnet, astra},
		{"review-deep", "Deep review", "for state machines, timers, concurrency and recovery: Sol and Opus review independently; Astra maps the risks, rules and writes the report",
			"~$1.30, +$0.18 with targeted checks", astra, opus, opus},
	} {
		k, ok := LookupKind(tc.id)
		first, second := sol, tc.second
		first.Focus = "states, the order of events, object lifetime, resource cleanup and repeated calls"
		second.Focus = "contracts between components, assumptions about the environment, failures, recovery, and whether it meets the real need"
		sameSlot := func(a, b Slot) bool { return a.Label == b.Label && a.Assignment == b.Assignment && a.Focus == b.Focus }
		if !ok || k.Title != tc.title || k.Summary != tc.summary || k.Price != tc.price || !sameSlot(k.Lead, tc.lead) || !sameSlot(k.Probe, tc.check) || !slices.EqualFunc(k.Peers, []Slot{first, second}, sameSlot) {
			t.Fatalf("%s title, summary, price or slots changed: %+v", tc.id, k)
		}
	}
}

func TestReviewDepthChangeCreate(t *testing.T) {
	for _, tc := range []struct{ name, kind, input, want string }{
		{"default", "review", "", "regular"}, {"regular", "review", " REGULAR ", "regular"}, {"deep", "review", " DeEp ", "deep"},
		{"alias", "review-deep", "", "deep"}, {"agree", "review-deep", " DEEP ", "deep"},
		{"contradiction", "review-deep", "regular", ""}, {"unknown-alias", "review-deep", "extra", ""},
		{"quick", "review", "quick", ""}, {"exhaustive", "review", "exhaustive", ""}, {"unknown", "review", "unknown", ""},
		{"code", "code", "regular", ""}, {"writing", "scientific-writing", "deep", ""}, {"refactoring", "refactoring", "deep", ""},
		{"feature", "feature", "deep", ""}, {"bugfix", "bugfix", "regular", ""}, {"refactor", "refactor", "deep", ""}, {"docs", "docs", "regular", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, crew := newReviewHarness(t)
			o := depthOptions(t, h.repo, tc.kind, tc.input)
			w, err := h.c.Create(context.Background(), o)
			if tc.want == "" {
				if err == nil || !strings.Contains(strings.ToLower(err.Error()), "depth") {
					t.Fatalf("expected a depth error, got %v", err)
				}
				ws, e := h.c.Store.View().Workflows()
				if e != nil || len(ws) != 0 {
					t.Errorf("stored after refusal: %v %v", ws, e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			v, err := h.c.Load(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			id, prefix := "review", "Review - "
			if tc.want == "deep" {
				id, prefix = "review-deep", "Deep_review - "
			}
			var spec map[string]any
			if err := json.Unmarshal([]byte(v.Task.SpecJSON), &spec); err != nil {
				t.Fatal(err)
			}
			if v.Task.Kind != id || v.Task.SpecVersion != 1 || spec["depth"] != tc.want {
				t.Errorf("stored kind=%s, version=%d, spec=%s", v.Task.Kind, v.Task.SpecVersion, v.Task.SpecJSON)
			}
			k, ok := LookupKind(id)
			if !ok || len(k.Peers) != 2 || len(v.Attempts) != 3 {
				t.Fatalf("missing review: %+v", v)
			}
			for i, s := range []Slot{k.Lead, k.Peers[0], k.Peers[1]} {
				a := v.Attempts[i]
				if a.Assignment != s.Assignment || filepath.Base(a.DispatchKey) != s.Label {
					t.Errorf("step %d: %+v", i, a)
				}
			}
			if v.Attempts[0].SessionTitle != prefix+w.Title {
				t.Errorf("lead title: %s", v.Attempts[0].SessionTitle)
			}
			crew.findings["opus"] = crew.findings["sonnet"]
			crew.probes = []Probe{{ID: "P1", Question: "which order?", FindingIDs: []string{"F1"}}}
			if end := h.run(w.ID, 40); end.State != StateReady {
				t.Fatalf("review ended in %s: %s", end.State, end.Reason)
			}
			v, err = h.c.Load(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			probe := lastFinished(v.Attempts, RoleProbe, PhaseProbe)
			if probe == nil || probe.Assignment != k.Probe.Assignment {
				t.Errorf("wrong checks agent: %+v", probe)
			}
			if b, err := os.ReadFile(v.ResultPath); err != nil || !strings.Contains(string(b), "P1") {
				t.Errorf("missing check in the final result: %s (%v)", b, err)
			}
		})
	}
}

// Tests of new catalog types supply this binding in another _test.go file.
// It appends a depth to the real catalog as data and restores it in Cleanup.
var addTestReviewDepth func(t *testing.T, name string, configuration Kind)

func TestReviewDepthChangeConfiguredCourse(t *testing.T) {
	for _, name := range []string{"single", "three", "no-checks", "same-model"} {
		t.Run(name, func(t *testing.T) {
			k, _ := LookupKind("review")
			k.Peers = slices.Clone(k.Peers)
			switch name {
			case "single":
				k.Peers = k.Peers[:1]
			case "three":
				extra := k.Peers[0]
				extra.Label, extra.Focus, extra.Assignment = "extra", "check ordering", k.Lead.Assignment
				k.Peers = append(k.Peers, extra)
			case "no-checks":
				k.Probe = Slot{}
			case "same-model":
				k.Peers[1].Assignment = k.Peers[0].Assignment
			}
			if addTestReviewDepth != nil {
				addTestReviewDepth(t, name, k)
			}
			h, crew := newReviewHarness(t)
			// A depth is chosen by --depth alone: how its rows are named in
			// the store gives it no second name to create it by.
			if _, err := h.c.Create(context.Background(), depthOptions(t, h.repo, "review-"+name, "")); err == nil || !strings.Contains(err.Error(), "unknown workflow kind") {
				t.Errorf("--kind review-%s: %v", name, err)
			}
			for _, p := range k.Peers {
				crew.findings[p.Label] = []PeerFinding{{Claim: p.Focus, Location: "timer.c:1"}}
				if name == "same-model" {
					crew.stuck[p.Label], crew.stuckRuns[p.Label] = "garbage", 1
				}
			}
			if name == "single" {
				crew.blockPeer = k.Peers[0].Label
			}
			// A configuration without a checks agent gets the same request:
			// the workflow must not start one or lose the review over it.
			crew.probes = []Probe{{ID: "P1", Question: "which order?", FindingIDs: []string{"F1"}}}
			h.f.agent = func(f *fakeSessions, s *fakeSession) {
				a := attemptForSession(t, h.c, s)
				crew.act(f, s)
				// Every reviewer covers something of its own.
				path := filepath.Join(a.ArtifactsDir, ReportFile)
				if rep, err := ReadPeerReport(path, a); a.Role == RolePeer && err == nil && rep.Status == "done" {
					label := filepath.Base(a.DispatchKey)
					rep.Coverage = reviewerCoverage(label)
					crew.write(path, rep)
				}
			}
			w, err := h.c.Create(context.Background(), depthOptions(t, h.repo, "review", name))
			if err != nil {
				t.Fatal(err)
			}
			v, err := h.c.Load(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains([]string{"", "review", "review-deep", "code", "refactoring", "research", "scientific-writing", "feature", "bugfix", "docs", "refactor"}, v.Task.Kind) {
				t.Fatalf("base build recognises %q for an unknown depth", v.Task.Kind)
			}
			result := h.run(w.ID, 40)
			if name == "single" {
				if result.State != StateBlocked {
					t.Fatalf("two failed reviews: %s %s", result.State, result.Reason)
				}
				crew.blockPeer = ""
				if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
					t.Fatal(err)
				}
				result = h.run(w.ID, 40)
			}
			if name == "no-checks" {
				if result.State != StateWaitingInput || !strings.Contains(result.Reason, "asks for checks this workflow cannot run") {
					t.Fatalf("checks nobody can run: %s %s", result.State, result.Reason)
				}
				crew.probes = nil
				if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
					t.Fatal(err)
				}
				result = h.run(w.ID, 40)
			}
			if result.State != StateReady {
				t.Fatalf("state %s: %s", result.State, result.Reason)
			}
			v, err = h.c.Load(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			arb := lastFinished(v.Attempts, RoleLead, PhaseArbitrate)
			if arb == nil {
				t.Fatal("missing rulings")
			}
			var reg Register
			if err := readJSONLoose(filepath.Join(arb.ArtifactsDir, "register.json"), &reg); err != nil {
				t.Fatal(err)
			}
			if len(reg.Coverage) != len(k.Peers) || len(reg.Findings) != len(k.Peers) {
				t.Fatalf("register %+v", reg)
			}
			assertRegisterSources(t, h, w.ID, arb.ID, k, reg)
			claims := map[string]int{}
			runs := map[string]int{}
			for _, f := range reg.Findings {
				claims[f.Claim]++
			}
			for _, a := range v.Attempts {
				prompt, err := os.ReadFile(filepath.Join(a.ArtifactsDir, PromptFile))
				if err != nil {
					t.Fatal(err)
				}
				if a.Role == RolePeer {
					label := filepath.Base(a.DispatchKey)
					runs[label]++
					for _, p := range k.Peers {
						if label == p.Label && !strings.Contains(string(prompt), p.Focus) {
							t.Errorf("%s prompt lacks %q", a.ID, p.Focus)
						}
					}
				}
				if name == "no-checks" && (a.Role == RoleProbe || a.Role == RoleLead && len(offeredReviewChecks(string(prompt))) > 0) {
					t.Errorf("checks offered or started at %s: %q", a.ID, offeredReviewChecks(string(prompt)))
				}
			}
			for _, p := range k.Peers {
				want := 1
				if name == "single" {
					want = 3
				}
				if name == "same-model" {
					want = 2
				}
				if claims[p.Focus] != 1 || runs[p.Label] != want {
					t.Errorf("%s: %d findings, %d attempts, want 1 and %d", p.Label, claims[p.Focus], runs[p.Label], want)
				}
			}
			if b, err := os.ReadFile(v.ResultPath); err != nil || len(b) == 0 {
				t.Errorf("result: %s %v", b, err)
			}
		})
	}
}

func reviewerCoverage(label string) Coverage {
	return Coverage{Checked: "read by " + label, NotChecked: "left by " + label, Assumptions: "assumed by " + label}
}

// assertRegisterSources checks that the lead sees every reviewer's coverage
// once, whole and under its own neutral name, and that the history gives
// each finding and each coverage to the reviewer who wrote it.
func assertRegisterSources(t *testing.T, h *harness, workflowID, arbitration string, k Kind, reg Register) {
	t.Helper()
	events, err := h.c.Store.View().Events(workflowID)
	if err != nil {
		t.Fatal(err)
	}
	var sources map[string]struct{ Reviewer, Attempt, Label string }
	for _, e := range events {
		if e.Kind == "register" && e.AttemptID == arbitration {
			sources = nil
			if err := json.Unmarshal([]byte(e.Detail), &sources); err != nil {
				t.Fatal(err)
			}
		}
	}
	focus := map[string]string{}
	for _, p := range k.Peers {
		focus[p.Label] = p.Focus
	}
	covered := map[string]string{}
	for _, c := range reg.Coverage {
		label := sources[c.Reviewer].Label
		if c.Reviewer == "" || covered[label] != "" || focus[label] == "" || !c.Complete || c.Coverage != reviewerCoverage(label) {
			t.Errorf("coverage %+v belongs to %q", c, label)
		}
		covered[label] = c.Reviewer
	}
	if len(covered) != len(k.Peers) {
		t.Errorf("coverage of %v, want each of %d reviewers", covered, len(k.Peers))
	}
	for _, f := range reg.Findings {
		if src := sources[f.ID]; f.Claim != focus[src.Label] || src.Reviewer != covered[src.Label] {
			t.Errorf("finding %s %q is attributed to %+v", f.ID, f.Claim, src)
		}
	}
}

var reviewCheckWords = regexp.MustCompile(`(?i)\bprobes?\b|"question"|targeted|\b(ask|asks|asking|asked|request|propose|suggest|want|order)\b[^.]*\bchecks?\b|\bround of checks\b|\btheir answers\b`)

// offeredReviewChecks are the passages of a lead's prompt that speak of
// checks by another agent.
func offeredReviewChecks(prompt string) []string { return reviewCheckWords.FindAllString(prompt, -1) }

// Without a checks agent the lead is told to rule and to write the result,
// and nothing else is added to what it is told anyway.
func TestReviewDepthChangeNoCheckPrompt(t *testing.T) {
	k, _ := LookupKind("review")
	render := func(phase Phase) string {
		t.Helper()
		b, err := renderKindPrompt(&Attempt{Role: RoleLead, Phase: phase}, kindPromptData{Kind: k, WorkflowID: "w", AttemptID: "a",
			Workspace: "ws", ReportPath: "/out/report.json", ResultPath: "/out/result.md", RiskmapPath: "/out/riskmap.md", RegisterPath: "/out/register.json"})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	with := render(PhaseRiskmap) + render(PhaseArbitrate)
	k.Probe = Slot{}
	for _, phase := range []Phase{PhaseRiskmap, PhaseArbitrate} {
		prompt := render(phase)
		if got := offeredReviewChecks(prompt); len(got) > 0 {
			t.Errorf("%s offers checks with no checks agent: %q", phase, got)
		}
		for _, line := range strings.Split(prompt, "\n") {
			known := strings.Contains(with, line+"\n")
			if !known && !strings.Contains(line, "final result") && !strings.HasPrefix(strings.TrimSpace(line), `"gaps": `) {
				t.Errorf("%s adds %q", phase, line)
			}
		}
	}
	prompt := render(PhaseArbitrate)
	told := false
	for _, sentence := range regexp.MustCompile(`\.\s`).Split(prompt, -1) {
		if strings.Contains(sentence, "/out/result.md") && strings.Contains(strings.ToLower(sentence), "write the final result to") {
			told = true
			if regexp.MustCompile(`(?i)\b(if|unless|when|once)\b`).MatchString(sentence) {
				t.Errorf("the result depends on a condition: %q", sentence)
			}
		}
	}
	if !told {
		t.Error("the lead is not told to write the final result")
	}
	// The example of its report is a whole object without checks.
	start := strings.Index(prompt, `{"schema_version"`)
	if start < 0 {
		t.Fatal("the report has no example")
	}
	var example map[string]any
	if err := json.NewDecoder(strings.NewReader(prompt[start:])).Decode(&example); err != nil {
		t.Fatalf("the example of the report: %v", err)
	}
	var fields []string
	for f := range example {
		fields = append(fields, f)
	}
	slices.Sort(fields)
	if want := []string{"attempt_id", "findings", "gaps", "report_type", "schema_version", "status", "summary", "workflow_id"}; !slices.Equal(fields, want) {
		t.Errorf("the example has the fields %v, want %v", fields, want)
	}
}

func TestReviewDepthChangePeerIdentity(t *testing.T) {
	k, _ := LookupKind("review")
	k.Peers = slices.Clone(k.Peers)
	k.Peers[1].Assignment = k.Peers[0].Assignment
	atts := []*Attempt{}
	for _, p := range k.Peers {
		a := &Attempt{ID: p.Label, Role: RolePeer, Assignment: p.Assignment, ExecState: ExecFinished, DispatchKey: p.Label + "/peer/" + p.Label}
		atts = append(atts, a)
		if got := k.slotOf(a); got.Label != p.Label || got.Focus != p.Focus {
			t.Errorf("slot for %s = %+v", p.Label, got)
		}
	}
	if !slices.Equal(peerResults(k, atts), atts) {
		t.Error("a finished report was replaced by another from the same model")
	}
}

// The report delivered by this build says which review it was, although the
// workflow ended without a driver.
func TestReviewDepthChangeDelivery(t *testing.T) {
	for _, tc := range []struct{ name, kind, depth, want string }{
		{"regular", "review", "", "regular"}, {"deep", "review", "deep", "deep"}, {"alias", "review-deep", "", "deep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newReviewHarness(t)
			w, err := h.c.Create(context.Background(), depthOptions(t, h.repo, tc.kind, tc.depth))
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "delivered.json")
			h.c.ReportCommand = []string{"/bin/sh", "-c", `cat > "$1"`, "report", out}
			if _, err := h.c.Cancel(context.Background(), w.ID); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			var r map[string]any
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			if r["kind"] != "review" || r["depth"] != tc.want {
				t.Errorf("delivered kind %v depth %v, want review %s", r["kind"], r["depth"], tc.want)
			}
		})
	}
}
