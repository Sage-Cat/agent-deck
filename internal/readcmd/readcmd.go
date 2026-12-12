// Package readcmd runs the commands with which the steps of a research
// read remote sources ([workflow.research] read_commands). A step's own
// commands run in a sandbox without network; what it reads from a tracker,
// a forge, a CI server or a machine it reads through this package's MCP
// server (Serve), which runs outside that sandbox.
//
// Enforced here: only a command that begins with the words of a listed one
// runs, without a shell, and it runs in a sandbox of its own: the disk is
// read-only but for the step's directory and the listed cache directories,
// the files hidden from the step are hidden from it, and the local sockets
// of services that run programs for the user are out of reach. It starts in
// an empty directory, so a step cannot leave it a configuration to find.
// What follows an ssh entry's host cannot be an option of the local ssh.
//
// Not enforced: that a listed command only reads. Its credentials allow
// what they allow on the remote system, `ssh host` runs any command there,
// and a program whose options name another program to run (git's -c, a
// pager, a hook) runs it here, in that sandbox with its network. The list,
// the prompt and the remote account's own rights decide that.
package readcmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/shellwords"
)

// Command is one listed command: a call that begins with its words runs.
type Command struct {
	// Argv are its words, as configured.
	Argv []string `json:"argv"`
	// Program is the absolute path of Argv[0] when the workflow was created.
	Program string `json:"program"`
}

func (c Command) String() string { return strings.Join(c.Argv, " ") }

// Access is what a research may run, fixed when it is created.
type Access struct {
	Commands []Command `json:"commands"`
	// Path are directories the commands find programs in, before PATH.
	Path []string `json:"path,omitempty"`
	// WriteDirs are the directories the commands may write: their caches.
	WriteDirs []string `json:"write_dirs,omitempty"`
	// Env are variables the commands get besides the basic ones (NAME=value).
	Env []string `json:"env,omitempty"`
}

// Names are the listed commands as configured.
func (a *Access) Names() []string {
	if a == nil {
		return nil
	}
	out := make([]string, len(a.Commands))
	for i, c := range a.Commands {
		out[i] = c.String()
	}
	return out
}

// Settings are the configured commands and what they need, as written.
type Settings struct {
	Commands, Path, WriteDirs []string
	Env                       map[string]string
}

// reservedEnv are the variables the server sets itself.
var reservedEnv = []string{"PATH", "TMPDIR", "CODEX_HOME"}

// Resolve reads the settings. expand resolves ~ and variables in a path
// and in a variable's value. No commands give no access, nil.
func Resolve(s Settings, expand func(string) string) (*Access, error) {
	a := &Access{}
	for name, value := range s.Env {
		if name == "" || strings.ContainsAny(name, "= \t\n\x00") || strings.ContainsRune(value, 0) || slices.Contains(reservedEnv, name) {
			return nil, fmt.Errorf("read_env: %q cannot be set", name)
		}
		a.Env = append(a.Env, name+"="+expand(value))
	}
	slices.Sort(a.Env)
	for _, l := range []struct {
		key  string
		dirs []string
		dst  *[]string
	}{{"read_path", s.Path, &a.Path}, {"read_write_dirs", s.WriteDirs, &a.WriteDirs}} {
		for _, d := range l.dirs {
			abs := filepath.Clean(expand(strings.TrimSpace(d)))
			if fi, err := os.Stat(abs); !filepath.IsAbs(abs) || err != nil || !fi.IsDir() {
				return nil, fmt.Errorf("%s: %q is not an absolute path of a directory", l.key, d)
			}
			*l.dst = append(*l.dst, abs)
		}
	}
	for _, line := range s.Commands {
		argv, ok := shellwords.Split(line)
		if !ok {
			return nil, fmt.Errorf("read_commands: %q is not a command line", line)
		}
		if len(argv) == 0 {
			continue
		}
		if i := slices.IndexFunc(argv, isSSH); i > 0 {
			return nil, fmt.Errorf("read_commands: %q: ssh must come first, so that its options can be told from the remote command", line)
		} else if i == 0 {
			switch host, _, whole := sshWords(argv); {
			case host == 0:
				return nil, fmt.Errorf("read_commands: %q names no host: every host would be open", line)
			case !whole:
				return nil, fmt.Errorf("read_commands: %q ends in an option without its value", line)
			}
		}
		program, err := find(expand(argv[0]), a.Path)
		if err != nil {
			return nil, fmt.Errorf("read_commands: %q: %w", line, err)
		}
		a.Commands = append(a.Commands, Command{Argv: argv, Program: program})
	}
	if len(a.Commands) == 0 {
		return nil, nil
	}
	return a, nil
}

func isSSH(word string) bool { return filepath.Base(word) == "ssh" }

// sshWords finds the host and the first word of the remote command in the
// words of an ssh command, 0 for what they do not name. whole is false when
// they end in an option that still needs its value.
func sshWords(argv []string) (host, command int, whole bool) {
	const withValue = "BbcDEeFIiJLlmOoPpQRSWw" // ssh(1)
	for i := 1; i < len(argv); i++ {
		w := argv[i]
		if !strings.HasPrefix(w, "-") {
			if host > 0 {
				return host, i, true
			}
			host = i
			continue
		}
		for j, letter := range w[1:] {
			if strings.ContainsRune(withValue, letter) {
				if j == len(w)-2 {
					i++ // the value is the next word
				}
				break
			}
		}
		if i >= len(argv) {
			return host, 0, false
		}
	}
	return host, 0, true
}

// find is the absolute path of a program in dirs, else in PATH.
func find(name string, dirs []string) (string, error) {
	if !strings.ContainsRune(name, filepath.Separator) {
		for _, d := range dirs {
			if p, err := exec.LookPath(filepath.Join(d, name)); err == nil {
				return p, nil
			}
		}
	}
	p, err := exec.LookPath(name)
	if err == nil {
		p, err = filepath.Abs(p)
	}
	if err != nil {
		return "", fmt.Errorf("%s is neither in read_path nor in PATH", name)
	}
	return p, nil
}

// Match finds the listed command that argv begins with and returns what to
// run, or why argv is refused.
func (a *Access) Match(argv []string) ([]string, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("no command was given")
	}
	if slices.ContainsFunc(argv, func(w string) bool { return strings.ContainsRune(w, 0) }) {
		return nil, fmt.Errorf("a word of the command holds a zero byte")
	}
	for _, c := range a.Commands {
		n := len(c.Argv)
		if len(argv) < n || argv[0] != c.Argv[0] && argv[0] != c.Program || !slices.Equal(argv[1:n], c.Argv[1:]) {
			continue
		}
		// ssh reads options after the host too, up to the remote command.
		if _, command, _ := sshWords(c.Argv); isSSH(c.Argv[0]) && command == 0 && n < len(argv) && strings.HasPrefix(argv[n], "-") {
			return nil, fmt.Errorf("%q: what follows %q is the remote command and cannot begin with an option of ssh", strings.Join(argv, " "), c)
		}
		return append([]string{c.Program}, argv[1:]...), nil
	}
	return nil, fmt.Errorf("%q is not a listed read command; listed: %s (a call begins with exactly these words)", strings.Join(argv, " "), strings.Join(a.Names(), "; "))
}
