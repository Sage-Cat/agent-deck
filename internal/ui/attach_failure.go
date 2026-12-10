package ui

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// attachQuickExit: a tmux client that exits by itself sooner than this did
// not hold, whatever its exit code. Later, a zero exit is the session ending
// or a detach from tmux, which is how an attach usually ends.
const attachQuickExit = 2 * time.Second

// attachFailure says why the attach to the session titled title did not
// hold, or returns nil when it ended the usual way. Without it Enter just
// brought the list back: the client prints its reason on the terminal the
// list is redrawn over.
func attachFailure(title string, err error, end tmux.AttachEnd) error {
	if err != nil {
		return fmt.Errorf("attach to %q failed: %w", title, err)
	}
	if !end.ClientExited || (end.ExitCode == 0 && end.Lasted >= attachQuickExit) {
		return nil
	}
	reason := end.LastLine
	if reason == "" {
		reason = fmt.Sprintf("tmux exited with code %d", end.ExitCode)
	}
	return fmt.Errorf("attach to %q ended after %s: %s", title, end.Lasted.Round(10*time.Millisecond), reason)
}

// logAttachEnd writes one debug-log line per attach on how it ended, so an
// attach that did not hold can be explained afterwards.
func logAttachEnd(sessionID string, err error, end tmux.AttachEnd) {
	attrs := []any{
		slog.String("session_id", sessionID),
		slog.Bool("client_exited", end.ClientExited),
		slog.Int("exit_code", end.ExitCode),
		slog.Int64("lasted_ms", end.Lasted.Milliseconds()),
	}
	if end.LastLine != "" {
		attrs = append(attrs, slog.String("last_line", end.LastLine))
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	uiLog.Info("attach_ended", attrs...)
}
