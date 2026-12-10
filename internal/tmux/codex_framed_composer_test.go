package tmux

import (
	"strings"
	"testing"
)

// Codex 0.175 frames its composer with a full-width rule above and below
// ("────", then "› Ask Codex to do anything", then "────" and the footer), and
// ends a turn with an indented "Worked for 6m 51s • 10:54 AM" row instead of
// the "─ Worked for … ─" rule. The live status line now sits above the top
// rule, so the live slot must look past that rule, and only past a bare one.
var codexFrameRule = strings.Repeat("─", 96)

// While Codex streams a turn's final message it shows no live status line;
// the footer's hint reads "esc to interrupt" instead of "? for shortcuts".
func codexFramedTailWithHint(hint string) string {
	return codexFrameRule + "\n› Ask Codex to do anything\n" + codexFrameRule + "\n" +
		"  gpt-6-sol xhigh · /private/tmp/x · weekly 99% left\n" +
		"  ← for agents · " + hint + "\n"
}

func TestCodexLiveStatusLine_FramedComposer(t *testing.T) {
	const streaming = "• Ran xxxx\n  └ xxxx\n\n• 1. Xxxx xxxxxxx xxxx\n     xxxx xxxx\n\n"
	cases := []struct {
		name  string
		above string
		hint  string // the footer's hint; "" is "? for shortcuts"
		want  bool
	}{
		{"working-blank-then-rule", "• Working (1m 03s • esc to interrupt)\n\n", "", true},
		{"working-right-above-rule", "• Working (3m 09s • esc to interrupt)\n", "", true},
		{"working-with-background-terminal", "• Working (3m 14s • esc to interrupt) · 1 background terminal running · /ps to view · /stop to close\n\n", "", true},
		{"named-step-with-details", "• Xxxxxxxxxx xxx xxxxxxxxx (4m 27s • esc to interrupt)\n  └ xxxx xxxxx\n\n", "", true},
		{"streaming-final-message", streaming, "esc to interrupt", true},
		{"idle-worked-for-row", "• Xxxx xxx xxxxxx.\n  Xxxxx xxxx xxxxx.\n  Worked for 6m 51s • 10:54 AM\n\n", "", false},
		{"idle-quoted-status-then-worked-for", "• Xxxx \"Working (9m 41s • esc to interrupt)\" xxxx\n  Worked for 2m 07s • 10:54 AM\n\n", "", false},
		{"historical-status-then-worked-for-rule", "• Working (9m 41s • esc to interrupt)\n\n─ Worked for 9m 41s ──────────\n\n", "", false},
		{"footer-hint-quoted-above-composer", "• Xxxx \"← for agents · esc to interrupt\"\n  ← for agents · esc to interrupt\n  Worked for 12s • 10:54 AM\n\n", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hint := c.hint
			if hint == "" {
				hint = "? for shortcuts"
			}
			frame := c.above + codexFramedTailWithHint(hint)
			if got := codexLiveStatusLine(frame); got != c.want {
				t.Fatalf("codexLiveStatusLine = %v, want %v\n%s", got, c.want, frame)
			}
			if got := CodexTurnRunning(frame); got != c.want {
				t.Fatalf("CodexTurnRunning = %v, want %v", got, c.want)
			}
			if ready := NewPromptDetector("codex").HasPrompt(frame); ready == c.want {
				t.Fatalf("HasPrompt = %v on a frame whose turn running is %v", ready, c.want)
			}
			if busy := (&Session{Command: "codex"}).hasBusyIndicator(frame); busy != c.want {
				t.Fatalf("hasBusyIndicator = %v, want %v", busy, c.want)
			}
			if active := ClassifyPaneFrame("codex", frame) == FrameActive; active != c.want {
				t.Fatalf("ClassifyPaneFrame active = %v, want %v", active, c.want)
			}
		})
	}
}

// Only a bare rule is the composer's border: a rule with text in it is
// transcript, and a status line above it is history.
func TestCodexFrameRule(t *testing.T) {
	for line, want := range map[string]bool{
		codexFrameRule:              true,
		codexFrameRule + "   ":      true,
		"─":                         true,
		"─ Worked for 9m 41s ─────": false,
		"":                          false,
		"   ":                       false,
		"  " + codexFrameRule:       false,
		"--------":                  false,
	} {
		if got := CodexFrameRule(line); got != want {
			t.Errorf("CodexFrameRule(%q) = %v, want %v", line, got, want)
		}
	}
}
