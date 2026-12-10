//go:build !windows

package tmux

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

// TestAttachReportsHowItEnded attaches on a real pty and checks what the
// caller learns about the end of the attach. A tmux client that exits by
// itself the moment it starts prints its reason on the terminal, where the
// TUI redraws its list right after: before AttachEnd, the attach returned no
// error and the reason was lost, so Enter on a session seemed to do nothing.
func TestAttachReportsHowItEnded(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	cases := []struct {
		name    string
		term    string
		command string                                         // the session's program
		act     func(ptmx *os.File, socket, name string) error // run once the client is listed
		exited  bool
		code    int
		line    string // substring of AttachEnd.LastLine
	}{
		{
			name:    "unusable terminal",
			term:    "agentdeck-no-such-term",
			command: "sleep 60",
			exited:  true,
			code:    1,
			line:    "missing or unsuitable terminal",
		},
		{
			name:    "session killed",
			term:    "xterm-256color",
			command: "sleep 60",
			act: func(_ *os.File, socket, name string) error {
				return exec.Command("tmux", "-L", socket, "kill-session", "-t", name).Run()
			},
			exited: true,
			code:   0,
			line:   "[exited]",
		},
		{
			name:    "detach key",
			term:    "xterm-256color",
			command: "sleep 60",
			act: func(ptmx *os.File, _, _ string) error {
				_, err := ptmx.Write([]byte{0x11}) // Ctrl+Q
				return err
			},
			exited: false,
			code:   -1,
		},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			socket := fmt.Sprintf("adeck-attach-end-%d-%d", os.Getpid(), i)
			name := "agentdeck_attach_end_probe"
			for _, s := range []struct{ name, cmd string }{{"keepalive", "sleep 60"}, {name, c.command}} {
				if out, err := exec.Command("tmux", "-L", socket, "-f", "/dev/null", "new-session", "-d", "-s", s.name, "-x", "80", "-y", "24", s.cmd).CombinedOutput(); err != nil {
					t.Fatalf("start isolated tmux: %v: %s", err, out)
				}
			}
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

			// Every case ends the attach well within sharedAttachSettle: past
			// it, the attach's finishSharedAttach goroutine, which nothing
			// joins, reads the tty's size, and closing the tty at cleanup
			// would race with that read.
			ptmx, shown := attachOnPty(t, c.term)
			sess := &Session{Name: name, SocketName: socket}
			var end AttachEnd
			opts := AttachOptions{Ended: &end}
			if c.act != nil {
				opts.OnClientStarted = func(int) {
					go func() {
						for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
							if out, _ := exec.Command("tmux", "-L", socket, "list-clients", "-t", name).Output(); len(out) > 0 {
								break
							}
						}
						if err := c.act(ptmx, socket, name); err != nil {
							t.Errorf("act: %v", err)
						}
					}()
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := sess.AttachWithOptions(ctx, opts)
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("attach returned %v; terminal showed %s", err, shown())
				}
			case <-time.After(10 * time.Second):
				cancel()
				<-done
				t.Fatalf("attach did not end; terminal showed %s", shown())
			}

			if end.ClientExited != c.exited || end.ExitCode != c.code {
				t.Fatalf("AttachEnd = %+v, want ClientExited=%v ExitCode=%d; terminal showed %s", end, c.exited, c.code, shown())
			}
			if c.line != "" && !strings.Contains(end.LastLine, c.line) {
				t.Fatalf("AttachEnd.LastLine = %q, want it to contain %q; terminal showed %s", end.LastLine, c.line, shown())
			}
			if !c.exited && end.LastLine != "" {
				t.Fatalf("AttachEnd.LastLine = %q after the detach key, want none (it would be pane text)", end.LastLine)
			}
			if end.Lasted <= 0 {
				t.Fatalf("AttachEnd.Lasted = %v, want > 0", end.Lasted)
			}
		})
	}
}

// attachOnPty points os.Stdin and os.Stdout at a fresh pty for one attach,
// with TERM set to term, and returns the pty's master and a func that shows
// what the terminal displayed, for failure messages.
func attachOnPty(t *testing.T, term string) (*os.File, func() string) {
	t.Helper()
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	if err := pty.Setsize(tty, &pty.Winsize{Cols: 80, Rows: 24}); err != nil {
		t.Fatalf("pty.Setsize: %v", err)
	}
	t.Setenv("TERM", term)
	t.Setenv("TMUX", "") // restored after the test
	_ = os.Unsetenv("TMUX")
	var screen bytes.Buffer
	var screenMu sync.Mutex
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			screenMu.Lock()
			screen.Write(buf[:n])
			screenMu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = tty, tty
	t.Cleanup(func() {
		os.Stdin, os.Stdout = oldIn, oldOut
		_ = tty.Close()
		_ = ptmx.Close()
		<-drained
	})
	return ptmx, func() string {
		screenMu.Lock()
		defer screenMu.Unlock()
		b := screen.Bytes()
		if len(b) > 2000 {
			b = b[len(b)-2000:]
		}
		return fmt.Sprintf("%q", b)
	}
}
