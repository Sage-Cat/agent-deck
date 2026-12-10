package tmux

import (
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// AttachEnd says how an attach ended, so the caller can report an attach
// that did not hold.
type AttachEnd struct {
	// ClientExited is true when the tmux client exited by itself, not ended
	// by the detach key or a cancelled context.
	ClientExited bool
	// ExitCode is the client's exit status; -1 when it did not exit by
	// itself or was killed by a signal.
	ExitCode int
	// Lasted is how long the client ran.
	Lasted time.Duration
	// LastLine is the last line the client printed, escape sequences
	// removed, only when ClientExited: tmux puts its reason there ("[exited]",
	// "[detached (from session x)]", "missing or unsuitable terminal: x").
	// After the detach key it would be pane text, so it stays empty.
	LastLine string
}

// attachClientExitCode is the exit status of a finished tmux client, -1 when
// it did not exit normally.
func attachClientExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// attachOutputTailSize bounds what attachOutputTail keeps: enough for the
// client's closing message after the escapes that restore the terminal.
const attachOutputTailSize = 1024

// attachLastLineWidth bounds AttachEnd.LastLine in terminal cells.
const attachLastLineWidth = 200

// attachOutputTail keeps the last bytes the attach client printed.
type attachOutputTail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *attachOutputTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(p) >= attachOutputTailSize {
		t.buf = append(t.buf[:0], p[len(p)-attachOutputTailSize:]...)
		return len(p), nil
	}
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - attachOutputTailSize; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

// lastLine returns the last non-blank line in the tail with escape
// sequences and control characters removed.
func (t *attachOutputTail) lastLine() string {
	t.mu.Lock()
	text := strings.ToValidUTF8(string(t.buf), "")
	t.mu.Unlock()
	lines := strings.FieldsFunc(ansi.Strip(text), func(r rune) bool { return r == '\n' || r == '\r' })
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, lines[i]))
		if line != "" {
			return ansi.Truncate(line, attachLastLineWidth, "…")
		}
	}
	return ""
}
