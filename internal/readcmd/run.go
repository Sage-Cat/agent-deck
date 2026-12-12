package readcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/procowner"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Spec is what one step's server runs commands with. The step cannot write
// the file that holds it.
type Spec struct {
	Access
	// Codex is the program whose sandbox holds the commands, and CodexHome
	// its home, "" for the default.
	Codex     string `json:"codex"`
	CodexHome string `json:"codex_home,omitempty"`
	// Dir is the step's own directory. The commands may write there, so
	// that what one fetches stays for the step, but do not start there.
	Dir string `json:"dir"`
	// Hide are the files and directories the step cannot read either.
	Hide []string `json:"hide,omitempty"`
	// Log gets a line for every call: the command and how it ended, never
	// its output.
	Log string `json:"log"`
}

// Limits of one command.
const (
	commandTimeout = 2 * time.Minute
	maxOutput      = 256 << 10 // of each stream
	profileName    = "agentdeck_read"
)

// Result is how a command ended.
type Result struct {
	Stdout, Stderr string
	ExitCode       int
	// Problem says why it gave no exit code of its own: it ran out of time
	// or could not start.
	Problem string
}

// Run runs a call, or refuses it.
func (s *Spec) Run(ctx context.Context, argv []string) (Result, error) {
	run, err := s.Match(argv)
	if err != nil {
		s.log(argv, map[string]any{"refused": err.Error()})
		return Result{}, err
	}
	// The commands' only temporary directory; the rest of /tmp, with the
	// sockets in it, is hidden.
	tmp, err := os.MkdirTemp("", "read-command-")
	if err != nil {
		return Result{}, fmt.Errorf("creating the command's temporary directory: %w", err)
	}
	defer os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	// #nosec G204 -- the user's own list decides what runs (Match).
	cmd := exec.CommandContext(ctx, s.Codex, append(s.sandboxArgs(tmp), run...)...)
	cmd.Dir, cmd.Env = tmp, s.env(tmp)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killTree(cmd.Process.Pid) }
	cmd.WaitDelay = time.Second
	stdout, stderr := &capped{}, &capped{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	began := time.Now()
	err = cmd.Run()
	res := Result{Stdout: stdout.String(), Stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		res.ExitCode, res.Problem = -1, fmt.Sprintf("stopped after %s", time.Since(began).Round(time.Second))
	case errors.As(err, &exit):
		res.ExitCode = exit.ExitCode()
	case err != nil:
		res.ExitCode, res.Problem = -1, err.Error()
	}
	s.log(argv, map[string]any{"exit": res.ExitCode, "problem": res.Problem, "ms": time.Since(began).Milliseconds(), "stdout_bytes": stdout.n, "stderr_bytes": stderr.n})
	return res, nil
}

// killTree ends a command and everything it started. The sandbox puts the
// command in a session of its own, so its process group is not enough.
func killTree(pid int) error {
	p := procowner.NewProber()
	var tree []procowner.ProcInfo
	if root, err := p.Inspect(pid); err == nil {
		tree, _ = p.Descendants(root)
	}
	err := syscall.Kill(-pid, syscall.SIGKILL)
	for _, c := range tree {
		if now, ierr := p.Inspect(c.PID); ierr == nil && now.StartID == c.StartID {
			_ = syscall.Kill(c.PID, syscall.SIGKILL)
		}
	}
	return err
}

// sandboxArgs are codex's arguments before the command: a sandbox with
// network in which the command writes tmp, the step's directory and the
// cache directories only.
func (s *Spec) sandboxArgs(tmp string) []string {
	rules := session.ServiceSocketRules(s.WriteDirs)
	rules[":root"] = "read"
	for _, h := range s.Hide {
		rules[h] = "deny"
	}
	for _, d := range append([]string{tmp, s.Dir}, s.WriteDirs...) {
		rules[d] = "write"
	}
	return []string{"sandbox", "-c", "permissions." + profileName + ".filesystem=" + session.CodexFilesystemRules(rules),
		"-c", "permissions." + profileName + ".network.enabled=true", "-P", profileName, "-C", tmp, "--"}
}

// env is the commands' environment: the server's and the configured one,
// with their directories first in PATH.
func (s *Spec) env(tmp string) []string {
	var out []string
	path := os.Getenv("PATH")
	for _, kv := range childenv.ForLaunch("") {
		if name, _, _ := strings.Cut(kv, "="); !slices.Contains(reservedEnv, name) {
			out = append(out, kv)
		}
	}
	if len(s.Path) > 0 {
		path = strings.Join(append(append([]string{}, s.Path...), path), string(filepath.ListSeparator))
	}
	out = append(append(out, s.Env...), "PATH="+path, "TMPDIR="+tmp)
	if s.CodexHome != "" {
		out = append(out, "CODEX_HOME="+s.CodexHome)
	}
	return out
}

// log appends one line about a call; a log that cannot be written stops
// nothing.
func (s *Spec) log(argv []string, fields map[string]any) {
	if s.Log == "" {
		return
	}
	fields["time"], fields["argv"] = time.Now().UTC().Format(time.RFC3339), argv
	b, err := json.Marshal(fields)
	if err != nil {
		return
	}
	f, err := os.OpenFile(s.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// capped keeps the first maxOutput bytes written to it and counts the rest.
type capped struct {
	buf bytes.Buffer
	n   int
}

func (c *capped) Write(p []byte) (int, error) {
	c.n += len(p)
	if room := maxOutput - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (c *capped) String() string {
	out := strings.ToValidUTF8(c.buf.String(), "�")
	if c.n > c.buf.Len() {
		out += fmt.Sprintf("\n[cut: %d of %d bytes shown; narrow the command]", c.buf.Len(), c.n)
	}
	return out
}
