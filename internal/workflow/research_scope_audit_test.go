package workflow

import (
	"os"
	"strings"
	"testing"
)

// --- an authorization that names hosts covers only them ---------------------------

func TestCheckJobRequest_AnAuthorizationThatNamesHostsCoversOnlyThem(t *testing.T) {
	hosts := []string{"lab-a", "lab-b", "dut1", "dut10", "lab router"}
	for _, c := range []struct {
		name    string
		allow   string
		targets []string
		ok      bool
	}{
		{"it names no host: every host the user named", "restart the radio", []string{"lab-b"}, true},
		{"the host it names", "restart the radio on lab-a only", []string{"lab-a"}, true},
		{"another host", "restart the radio on lab-a only", []string{"lab-b"}, false},
		{"one of two targets outside it", "restart the radio on lab-a only", []string{"lab-a", "lab-b"}, false},
		{"both hosts it names", "restart the radio on lab-a and lab-b", []string{"lab-a", "lab-b"}, true},
		{"a host whose name only begins like the one it names", "reboot dut10", []string{"dut1"}, false},
		{"case and punctuation around the name", "Reboot LAB-A, then wait.", []string{"lab-a"}, true},
		{"the name at the end of the sentence", "Wait, then reboot lab-a.", []string{"lab-b"}, false},
		{"a longer host name around it", "reboot dut1.lan and nothing else", []string{"lab-b"}, true},
		{"a name with a space", "reboot Lab Router only", []string{"lab-b"}, false},
	} {
		spec := &ResearchSpec{Hosts: hosts, AllowChanges: c.allow}
		j := JobRequest{Role: ResearchRuntime, Question: "restart the radio", Sources: c.targets, Targets: c.targets, Active: true}
		err := checkJobRequest(j, false, spec, nil)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
	// A job that only reads may reach any host the user named.
	spec := &ResearchSpec{Hosts: hosts, AllowChanges: "restart the radio on lab-a only"}
	j := JobRequest{Role: ResearchRuntime, Question: "read the log", Sources: []string{"lab-b"}, Targets: []string{"lab-b"}}
	if err := checkJobRequest(j, false, spec, nil); err != nil {
		t.Errorf("a read-only job on lab-b: %v", err)
	}
}

// The review's case: the user named lab-a and lab-b and authorized a
// radio restart on lab-a only; the plan's active job on lab-b never gets a
// session.
func TestResearch_AnActiveJobOutsideTheAuthorizationNeverStarts(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = []JobRequest{{
		Role: ResearchRuntime, Question: "restart the radio on lab-b",
		Sources: []string{"lab-b"}, Targets: []string{"lab-b"}, Active: true,
	}}
	w := h.createResearch(&ResearchOptions{
		Depth: DepthQuick, Hosts: []string{"lab-a", "lab-b"},
		AllowChanges: "restart the radio on lab-a only",
	})
	h.run(w.ID, 8)
	refused := false
	for _, a := range h.attempts(w.ID) {
		if a.Role == RoleResearcher && a.SessionID != "" {
			t.Fatalf("the active job on lab-b got session %s, though the user authorized changes on lab-a only", a.SessionID)
		}
		refused = refused || (a.Role == RoleLead && strings.Contains(a.Reason, "only on lab-a"))
	}
	if !refused {
		t.Fatalf("no lead step was refused for the job on lab-b: %+v", h.attempts(w.ID))
	}
}

// --- coverage counts only the claims of that subquestion ----------------------------

// The review's case: mandatory Q1 (the cause) is marked answered by C1,
// which says it serves Q2 (the first affected version) only.
func TestResearch_CoverageCountsOnlyClaimsOfThatSubquestion(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.synth = func(r *SynthesisReport, _ int) {
		r.Claims[0] = Claim{
			ID: "C1", Statement: "The first affected firmware version was 4.2.",
			Class: ClassConfirmed, Supports: []string{"E2.1"}, Basis: "observed directly", Subquestions: []string{"Q2"},
		}
	}
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		crew.act(f, s)
		if a := attemptForSession(t, h.c, s); a.Role == RoleSynthesizer {
			writeT(t, draftPath(a), quoteBlock(researchQuestion)+"\n\nC1: The first affected firmware version was 4.2 (E2.1). The cause is unknown.\n")
		}
	}
	w := h.run(h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1}).ID, 100)
	if w.State != StateBlocked || w.Phase != PhaseSynthesize || !strings.Contains(w.Reason, "coverage of Q1 names claim C1, which serves Q2") {
		t.Fatalf("state %s, phase %s: %s; want the synthesis refused for covering Q1 with a claim of Q2", w.State, w.Phase, w.Reason)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); err == nil {
		t.Fatal("an answer was delivered")
	}
}

// --- an audit pass checks every claim and what each part rests on -------------------

// The review's case: the answer states a figure as claim C2, of class
// unknown and without evidence, and the audit passes without checking it.
func TestResearch_AnAuditPassThatSkipsAClaimWithoutEvidenceIsRefused(t *testing.T) {
	h, crew := newResearchHarness(t)
	const fact = "Exactly 79% of switches lose the link."
	crew.synth = func(r *SynthesisReport, _ int) {
		r.Claims = append(r.Claims, Claim{ID: "C2", Statement: fact, Class: ClassUnknown, Basis: "no measurement found"})
	}
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		crew.act(f, s)
		if a := attemptForSession(t, h.c, s); a.Role == RoleSynthesizer {
			writeT(t, draftPath(a), quoteBlock(researchQuestion)+"\n\nThe driver resets the backhaul (C1). "+fact+" (C2)\n")
		}
	}
	w := h.run(h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1}).ID, 100)
	if w.State != StateBlocked || w.Phase != PhaseAudit || !strings.Contains(w.Reason, "did not check claims C2") {
		t.Fatalf("state %s, phase %s: %s; want the pass refused for leaving C2 unchecked", w.State, w.Phase, w.Reason)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); err == nil {
		t.Fatal("an answer was delivered with C2 unchecked")
	}
}

// The review's case: C1 joins two facts, each with its own evidence, and
// the audit reopened only the evidence of the first.
func TestResearch_AnAuditPassThatReopensOneOfTwoSupportsIsRefused(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.synth = func(r *SynthesisReport, _ int) {
		r.Claims[0].Statement = "The switch resets the link, and this happens in 79% of switches."
		r.Claims[0].Supports = []string{"E1.1", "E2.1"}
	}
	crew.audit = func(r *AuditReport, _ int) { r.Reopened = []string{"E1.1"} }
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		crew.act(f, s)
		if a := attemptForSession(t, h.c, s); a.Role == RoleSynthesizer {
			writeT(t, draftPath(a), quoteBlock(researchQuestion)+"\n\nC1: The switch resets the link (E1.1), and this happens in 79% of switches (E2.1).\n\n## References\n\n- E1.1, E2.1: the driver and the field report.\n")
		}
	}
	w := h.run(h.createResearch(&ResearchOptions{Depth: DepthQuick, MaxRevisions: -1}).ID, 100)
	if w.State != StateBlocked || w.Phase != PhaseAudit || !strings.Contains(w.Reason, "for claims C1 it did not reopen") {
		t.Fatalf("state %s, phase %s: %s; want the pass refused for leaving E2.1, the source of the 79%% figure, unopened", w.State, w.Phase, w.Reason)
	}
	if _, err := os.Stat(h.c.ResultPath(w)); err == nil {
		t.Fatal("an answer was delivered with E2.1 unopened")
	}
}
