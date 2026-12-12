// Package readcmd runs the commands with which the steps of a research
// read remote sources ([workflow.research] read_commands). A step's own
// commands run in a sandbox without network; what it reads from a tracker,
// a forge, a CI server or a machine it reads through this package's MCP
// server (Serve), which runs outside that sandbox.
//
// Enforced here: only a command that begins with the words of a listed one
// runs, without a shell, and it runs in a sandbox of its own: the disk is
// read-only but for the step's directory and the listed cache directories,
// the files hidden from the step are hidden from it, and the local sockets of services that run
// programs for the user are out of reach. What follows an ssh entry cannot
// be an option of the local ssh.
//
// Not enforced: that a listed command only reads the remote system. Its
// credentials allow what they allow, and `ssh host` runs any command there.
// The list, the prompt and the remote account's own rights decide that.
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

// Resolve reads the configured commands and directories. expand resolves
// ~ and variables in a path. No commands give no access, nil.
func Resolve(commands, path, writeDirs []string, expand func(string) string) (*Access, error) {
	a := &Access{}
	for _, l := range []struct {
		key  string
		dirs []string
		dst  *[]string
	}{{"read_path", path, &a.Path}, {"read_write_dirs", writeDirs, &a.WriteDirs}} {
		for _, d := range l.dirs {
			abs := filepath.Clean(expand(strings.TrimSpace(d)))
			if fi, err := os.Stat(abs); !filepath.IsAbs(abs) || err != nil || !fi.IsDir() {
				return nil, fmt.Errorf("%s: %q is not an absolute path of a directory", l.key, d)
			}
			*l.dst = append(*l.dst, abs)
		}
	}
	for _, line := range commands {
		argv, ok := shellwords.Split(line)
		if !ok {
			return nil, fmt.Errorf("read_commands: %q is not a command line", line)
		}
		if len(argv) == 0 {
			continue
		}
		if filepath.Base(argv[0]) == "ssh" && len(argv) < 2 {
			return nil, fmt.Errorf("read_commands: %q names no host: every host would be open", line)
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
		if rest := argv[n:]; filepath.Base(c.Program) == "ssh" && len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
			return nil, fmt.Errorf("%q: what follows %q is the remote command and cannot begin with an option of ssh", strings.Join(argv, " "), c)
		}
		return append([]string{c.Program}, argv[1:]...), nil
	}
	return nil, fmt.Errorf("%q is not a listed read command; listed: %s (a call begins with exactly these words)", strings.Join(argv, " "), strings.Join(a.Names(), "; "))
}
