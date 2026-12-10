package ui

import (
	"errors"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// TestAttachFailure pins which attach ends the deck reports. Enter on a
// session whose attach failed, or whose tmux client exited as it started, used
// to bring the list straight back and say nothing.
func TestAttachFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		end  tmux.AttachEnd
		want string // "" means nothing to report
	}{
		{
			name: "attach error",
			err:  errors.New("session agentdeck_x does not exist"),
			want: `attach to "x" failed: session agentdeck_x does not exist`,
		},
		{
			name: "detach key",
			end:  tmux.AttachEnd{ExitCode: -1, Lasted: 50 * time.Millisecond},
		},
		{
			name: "session ended after use",
			end:  tmux.AttachEnd{ClientExited: true, Lasted: time.Minute, LastLine: "[exited]"},
		},
		{
			name: "client ends at once",
			end:  tmux.AttachEnd{ClientExited: true, Lasted: 120 * time.Millisecond, LastLine: "[detached (from session agentdeck_x)]"},
			want: `attach to "x" ended after 120ms: [detached (from session agentdeck_x)]`,
		},
		{
			name: "client fails later",
			end:  tmux.AttachEnd{ClientExited: true, ExitCode: 1, Lasted: 30 * time.Second, LastLine: "[server exited]"},
			want: `attach to "x" ended after 30s: [server exited]`,
		},
		{
			name: "client fails without a message",
			end:  tmux.AttachEnd{ClientExited: true, ExitCode: 1, Lasted: 40 * time.Millisecond},
			want: `attach to "x" ended after 40ms: tmux exited with code 1`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := attachFailure("x", c.err, c.end)
			if c.want == "" {
				if got != nil {
					t.Fatalf("attachFailure = %q, want nil", got)
				}
				return
			}
			if got == nil || got.Error() != c.want {
				t.Fatalf("attachFailure = %v, want %q", got, c.want)
			}
		})
	}
}

// TestStatusUpdateShowsAttachFailure: the message an attach returns with puts
// its failure in the status line, which also writes it to the debug log.
func TestStatusUpdateShowsAttachFailure(t *testing.T) {
	h := NewHome()
	h.width, h.height = 120, 40
	failure := errors.New(`attach to "x" ended after 40ms: missing or unsuitable terminal: xterm-x`)

	h.Update(statusUpdateMsg{attachErr: failure})

	if h.err == nil || h.err.Error() != failure.Error() {
		t.Fatalf("status line error = %v, want %q", h.err, failure)
	}
}
