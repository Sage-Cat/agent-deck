package send

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Codex 0.175 frames its composer with a bare rule above and below it, so
// the footer no longer ends the composer's cell: the bottom rule does. The
// draft must keep its last row.
func TestCodexComposerDraft_FramedComposer(t *testing.T) {
	rule := strings.Repeat("─", 96)
	frame := func(composer ...string) string {
		rows := append(lines("• Xxxx xxx xxxxxx.", "  Worked for 12s • 10:54 AM", "", rule), composer...)
		rows = append(rows, rule, codexFooter, "  ← for agents · ? for shortcuts")
		return strings.Join(rows, "\n") + "\n"
	}
	cases := []struct {
		name      string
		raw       string
		wantDraft string
	}{
		{"placeholder", frame("› Ask Codex to do anything"), ""},
		{"one-row draft", frame("› status of lane b"), "status of lane b"},
		{"wrapped draft", frame("› first visual row of a long", "  operator draft that wraps"), "first visual row of a long operator draft that wraps"},
		{"multi-line draft with blank line", frame("› line one", "", "  line three"), "line one line three"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			draft, visible := CodexComposerDraft(tc.raw, tmux.StripANSI)
			if draft != tc.wantDraft || !visible {
				t.Fatalf("CodexComposerDraft = (%q, %v), want (%q, true)", draft, visible, tc.wantDraft)
			}
		})
	}
}
