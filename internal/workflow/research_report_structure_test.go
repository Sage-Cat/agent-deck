package workflow

import (
	"strings"
	"testing"
)

// The synthesizer writes the report in the structure the user gave, in its
// order, and puts the evidence next to what it supports.
func TestSynthesisPrompt_HasTheReportStructure(t *testing.T) {
	h, r := newResearchHarness(t)
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	h.run(w.ID, 80)
	var prompt, audit string
	for _, a := range h.attempts(w.ID) {
		switch a.Role {
		case RoleSynthesizer:
			prompt = r.prompts[a.ID]
		case RoleAuditor:
			audit = r.prompts[a.ID]
		}
	}
	at := 0
	for _, s := range []string{"1. Executive Summary", "2. Direct Answer", "3. Current State", "4. Historical Evolution", "5. Technical Details",
		"6. Supporting Evidence", "7. Alternative Perspectives", "8. Contradictions", "9. Uncertainty and Limitations",
		"10. Conclusions and Recommendations", "11. References"} {
		i := strings.Index(prompt[at:], "\n"+s)
		if i < 0 {
			t.Fatalf("the synthesis prompt lacks section %q after the one before it", s)
		}
		at += i
	}
	for _, want := range []string{"always write 1, 2, 9 and 11", "[E1.2]", "translated into the answer's language"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the synthesis prompt lacks %q", want)
		}
	}
	for _, old := range []string{"Competing explanations.", "Evidence and claims", "Outcome: answered, partial or inconclusive, and why", "Sources: every source cited"} {
		if strings.Contains(prompt, old) {
			t.Errorf("the synthesis prompt still names the old section %q", old)
		}
	}
	for _, want := range []string{"next to the statement it supports", "references"} {
		if !strings.Contains(audit, want) {
			t.Errorf("the audit prompt lacks %q", want)
		}
	}
}

// Every piece of evidence the answer cites is one of the ledger, and the
// answer's last section, its references, names it.
func TestAnswer_CitesEvidenceItsReferencesResolve(t *testing.T) {
	l := Ledger{Evidence: []LedgerEvidence{{ID: "E1.1"}, {ID: "E2.1"}, {ID: "E1.10"}}}
	refs := "\n## Джерела\n\n- [E1.1] Release notes, https://example.org/notes\n"
	for name, c := range map[string]struct {
		body, lacks string
	}{
		"cited and listed":                    {"## Пряма відповідь\n\nThe driver resets it [E1.1].\n" + refs, ""},
		"a subsection of the references":      {"## Answer\n\nIt resets [E1.1].\n\n## References\n\n### Internal\n\n- E1.1: notes\n", ""},
		"a heading inside a code block":       {"## Answer\n\nIt resets [E1.1].\n\n## References\n\n- E1.1: notes\n\n```\n## not a heading\n```\n", ""},
		"nothing cited":                       {"## Answer\n\nUnknown.\n\n## References\n\nNone.\n", ""},
		"not in the references":               {"## Answer\n\nIt resets [E1.1], and the link drops [E2.1].\n" + refs, "E2.1"},
		"one id the start of another":         {"## Answer\n\nIt resets [E1.10].\n" + refs, "E1.10"},
		"not in the ledger":                   {"## Answer\n\nIt resets [E7.3].\n\n## References\n\n- E7.3: made up\n", "E7.3"},
		"one of two not in the ledger":        {"## Answer\n\nIt resets [E1.1, E7.3].\n" + refs, "E7.3"},
		"listed in the references, not known": {"## Answer\n\nIt resets [E1.1].\n\n## References\n\n- [E1.1]: notes\n- [E9.9]: made up\n", "E9.9"},
		"a name that looks like an id":        {"## Answer\n\nThe E5.2 connector resets [E1.1].\n" + refs, ""},
		"no section at all":                   {"It resets [E1.1].\n", "references"},
	} {
		err := citationsResolve([]byte(c.body), l)
		if (err == nil) != (c.lacks == "") {
			t.Errorf("%s: %v", name, err)
		} else if err != nil && !strings.Contains(err.Error(), c.lacks) {
			t.Errorf("%s: %v does not name %s", name, err, c.lacks)
		}
	}
}

// An answer that cites evidence its references do not list is not
// accepted: the synthesis runs once more, told why.
func TestSynthesis_ACitationWithoutAReferenceIsSentBack(t *testing.T) {
	h, r := newResearchHarness(t)
	runs := 0
	r.draft = func(a *Attempt) string {
		runs++
		body := "# Backhaul loss\n\n" + quoteBlock(researchQuestion) + "\n\n## Direct answer\n\nThe driver resets it [E1.1].\n\n## References\n\n"
		if runs > 1 {
			body += "- [E1.1] the source\n"
		}
		return body
	}
	w := h.createResearch(&ResearchOptions{Depth: DepthQuick})
	h.run(w.ID, 80)
	if runs != 2 {
		t.Fatalf("the synthesis ran %d times, want 2", runs)
	}
	told := false
	for _, a := range h.attempts(w.ID) {
		told = told || a.Role == RoleSynthesizer && a.PrevAttemptID != "" && strings.Contains(r.prompts[a.ID], "E1.1") && strings.Contains(r.prompts[a.ID], "references")
	}
	if !told {
		t.Error("the second synthesis is not told which citation its references lack")
	}
}
