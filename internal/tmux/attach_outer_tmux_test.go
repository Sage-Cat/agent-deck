//go:build !windows

package tmux

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A TUI started inside the user's tmux has $TMUX set, and an attach client
// inherits it. tmux then refuses the attach ("sessions should be nested with
// care, unset $TMUX to force") whenever the client's terminal has the name of
// a pane on the target server. A dead pane (remain-on-exit) keeps the name of
// a terminal that is already free, and the next PTY gets the lowest free
// number: the attach client's own. From then on every attach fails.

// outerTmuxEnv makes this process look like it runs in a pane of another tmux
// server, one that is not the user's (the isolation guard refuses that).
func outerTmuxEnv(t *testing.T) string {
	t.Helper()
	outer := filepath.Join(t.TempDir(), "outer")
	t.Setenv("TMUX", outer+",4242,0")
	t.Setenv("TMUX_PANE", "%7")
	return outer
}

// childEnvHas reports whether cmd's child gets key: a nil Env inherits this
// process's environment.
func childEnvHas(cmd *exec.Cmd, key string) bool {
	if cmd.Env == nil {
		_, ok := os.LookupEnv(key)
		return ok
	}
	return slices.ContainsFunc(cmd.Env, func(kv string) bool { return strings.HasPrefix(kv, key+"=") })
}

func TestAttachClients_DoNotPassTheOuterTmux(t *testing.T) {
	outer := outerTmuxEnv(t)
	builders := map[string]func(*Session) *exec.Cmd{
		"attach":    func(s *Session) *exec.Cmd { return s.attachCmd(context.Background()) },
		"read-only": func(s *Session) *exec.Cmd { return s.attachReadOnlyCmd(context.Background()) },
	}
	for name, build := range builders {
		for _, tc := range []struct {
			socket string
			server []string
		}{
			{socket: "agentdeck", server: []string{"-L", "agentdeck"}},
			// No socket name: $TMUX chose the server; the client names it.
			{socket: "", server: []string{"-S", outer}},
		} {
			t.Run(name+"/socket="+tc.socket, func(t *testing.T) {
				cmd := build(&Session{Name: "agentdeck_x_1234abcd", SocketName: tc.socket})
				for _, key := range []string{"TMUX", "TMUX_PANE"} {
					if childEnvHas(cmd, key) {
						t.Errorf("attach client env has %s; tmux refuses the attach when its terminal matches a pane", key)
					}
				}
				if got := cmd.Args[2:4]; !slices.Equal(got, tc.server) {
					t.Errorf("attach argv = %q, want the server %q after -u", cmd.Args, tc.server)
				}
			})
		}
	}
}

func TestAttach_InsideAnotherTmuxWithADeadPane(t *testing.T) {
	socket := allPanesDeadSocket(t)
	allPanesDeadTmux(t, socket, "new-session", "-d", "-s", "live", "sleep 6000")
	allPanesDeadTmux(t, socket, "set-option", "-gw", "remain-on-exit", "on")
	allPanesDeadTmux(t, socket, "new-session", "-d", "-s", "dead", "true")
	waitPaneDeadList(t, socket, "dead", "1")
	stale := allPanesDeadTmux(t, socket, "display-message", "-p", "-t", "dead", "#{pane_tty}")

	outerTmuxEnv(t)
	t.Setenv("TERM", "xterm-256color") // the client needs a real terminal type
	s := &Session{Name: "live", SocketName: socket}
	cmd := s.attachCmd(context.Background())
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	ptmx, err := StartAttachPTY(cmd, r)
	if err != nil {
		t.Fatalf("StartAttachPTY: %v", err)
	}
	var mu sync.Mutex
	var out bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			mu.Lock()
			out.Write(buf[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = ptmx.Close()
		<-done
	})

	tty := ""
	if f, ok := cmd.Stdin.(*os.File); ok {
		tty = f.Name()
	}
	if tty != stale {
		t.Skipf("the attach PTY is %s, not the dead pane's %s: the refusal cannot be set up here", tty, stale)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		clients, _ := exec.Command("tmux", "-L", socket, "list-clients", "-t", "live", "-F", "#{client_tty}").Output()
		if strings.TrimSpace(string(clients)) == tty {
			return
		}
		if time.Now().After(deadline) {
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("attach from %s (the dead pane's terminal) did not attach; client output: %q", tty, out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}
