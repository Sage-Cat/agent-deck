package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// AgentDeckSessions drives agent-deck itself for the controller: each
// operation is one run of the agent-deck binary (launch, list, session
// show, session stop) on the same profile, so a workflow session is
// created, validated and registered exactly like one the user launches.
type AgentDeckSessions struct {
	Exe     string
	Profile string
	// Env replaces ChildEnv() for the runs; nil in production.
	Env []string
}

// ChildEnv is the controller's environment without what would let
// the controller's own identity leak into a role: the account slot, the
// tool config dirs and the parent session. A role with no account gets the
// tool's configured default, never the account the controller runs under.
//
// API credentials and provider switches are dropped too: should a launch
// start the tmux server, they would otherwise reach every role and move it
// to API billing or another provider without anyone choosing that. A
// server that already holds them hands them to new panes; a read-only
// session's spawn command drops those (session.ProviderCredentialEnv).
func ChildEnv() []string {
	return childenv.ForSelfReexec(append([]string{"AGENTDECK_ACCOUNT", "CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR",
		"CODEX_HOME", "AGENTDECK_INSTANCE_ID"}, session.ProviderCredentialEnv...)...)
}

func (s *AgentDeckSessions) run(ctx context.Context, args ...string) ([]byte, []byte, error) {
	// #nosec G204 -- Exe is this agent-deck binary and args are its own subcommands.
	cmd := exec.CommandContext(ctx, s.Exe, append([]string{"-p", s.Profile}, args...)...)
	cmd.Env = s.Env
	if cmd.Env == nil {
		cmd.Env = ChildEnv()
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// LaunchArgs is the agent-deck command line that launches spec, without
// the binary and the profile.
func LaunchArgs(spec LaunchSpec) []string {
	args := []string{"launch", spec.Path, "-t", spec.Title, "--json"}
	if spec.Parent != "" {
		// --no-parent-dir: a step sees only its own checkout, never the lead's.
		args = append(args, "--parent", spec.Parent, "--no-parent-dir", "--no-transition-notify", "--no-tag")
		if spec.Group != "" {
			// The group the workflow was created in, wherever the lead is
			// now: the account and config dir the workflow checked are that
			// group's.
			args = append(args, "-g", spec.Group)
		} else {
			args = append(args, "--inherit-group")
		}
	} else {
		args = append(args, "-g", spec.Group, "--no-parent")
	}
	if spec.Command != "" {
		args = append(args, "-c", spec.Command)
	} else {
		args = append(args, "-c", spec.Tool)
		if spec.Account != "" {
			args = append(args, "--account", spec.Account)
		}
		if spec.Model != "" {
			args = append(args, "--model", spec.Model)
		}
		if spec.Effort != "" {
			args = append(args, "--effort", spec.Effort)
		}
		if spec.ReadOnly {
			if session.IsClaudeCompatible(spec.Tool) {
				args = append(args, "--skip-permissions=false")
				for _, d := range spec.ReadDirs {
					args = append(args, "--read-dir", d)
				}
			}
			if session.IsCodexCompatible(spec.Tool) && spec.ProfileFile != "" {
				args = append(args, "--sandbox-spec", spec.ProfileFile)
			}
			args = append(args, "--read-only")
		}
		if spec.MessageFile != "" {
			args = append(args, "--message-file", spec.MessageFile, "--no-assert-done")
		}
	}
	return args
}

// Launch starts a session. Two kinds are not started, since their step could
// only fail and would not say why: one that would stop at Claude's question
// whether to trust a directory it reads, which nobody answers there, and a
// read-only one whose Codex cannot start its sandbox on this machine or
// would not keep to its permission profile.
func (s *AgentDeckSessions) Launch(ctx context.Context, spec LaunchSpec) (LaunchResult, error) {
	if session.IsClaudeCompatible(spec.Tool) {
		if ask := session.UntrustedClaudeDirs(&session.Instance{Tool: spec.Tool, Account: spec.Account, GroupPath: spec.Group}, spec.ReadDirs); len(ask) > 0 {
			return LaunchResult{}, fmt.Errorf("launch %s: Claude does not trust %s yet and would stop to ask: add it to [security] trusted_folders in config.toml, or start claude there once and accept (your home directory takes only the first), then retry",
				spec.Title, strings.Join(ask, ", "))
		}
	}
	if spec.ReadOnly && session.IsCodexCompatible(spec.Tool) {
		why := session.CodexSandboxProblem(ctx, &session.Instance{Tool: spec.Tool, Account: spec.Account, GroupPath: spec.Group}, spec.Profile, spec.Path)
		if why != "" && spec.Profile != nil && !strings.HasPrefix(why, "bwrap: ") {
			return LaunchResult{}, fmt.Errorf("launch %s: Codex would not keep this step to reading: %s; fix that in its configuration, or update Codex, then retry", spec.Title, why)
		}
		if why != "" {
			return LaunchResult{}, fmt.Errorf("launch %s: Codex cannot start its sandbox on this machine, so a read-only step could run no command (%s): let bubblewrap create user namespaces (on Ubuntu, an AppArmor profile for bwrap), then retry",
				spec.Title, why)
		}
	}
	stdout, stderr, err := s.run(ctx, LaunchArgs(spec)...)
	var res struct {
		Success        bool   `json:"success"`
		ID             string `json:"id"`
		Code           string `json:"code"`
		Error          string `json:"error"`
		Message        string `json:"message"`
		MessagePending bool   `json:"message_pending"`
	}
	if jerr := json.Unmarshal(LastJSONObject(stdout), &res); jerr != nil {
		if err != nil {
			return LaunchResult{}, fmt.Errorf("launch %s: %w: %s", spec.Title, err, strings.TrimSpace(string(stderr)))
		}
		return LaunchResult{}, fmt.Errorf("launch %s: unreadable output: %w", spec.Title, jerr)
	}
	if res.Code == "ALREADY_EXISTS" {
		return LaunchResult{}, ErrSessionExists
	}
	if err != nil || !res.Success || res.ID == "" {
		msg := res.Error
		if msg == "" {
			msg = res.Message
		}
		if msg == "" {
			msg = strings.TrimSpace(string(stderr))
		}
		return LaunchResult{}, fmt.Errorf("launch %s: %s", spec.Title, msg)
	}
	return LaunchResult{SessionID: res.ID, MessagePending: res.MessagePending}, nil
}

// LastJSONObject returns the last JSON object in out, which may be indented
// over several lines and preceded by progress text.
func LastJSONObject(out []byte) []byte {
	out = bytes.TrimSpace(out)
	for start := bytes.LastIndexByte(out, '{'); start >= 0; start = bytes.LastIndexByte(out[:start], '{') {
		if start > 0 && out[start-1] != '\n' {
			continue // not at the start of a line: inside the object
		}
		var raw json.RawMessage
		dec := json.NewDecoder(bytes.NewReader(out[start:]))
		if err := dec.Decode(&raw); err == nil && !dec.More() {
			return raw
		}
	}
	return out
}

func (s *AgentDeckSessions) Find(ctx context.Context, title string) (string, bool, error) {
	stdout, stderr, err := s.run(ctx, "list", "--json")
	if err != nil {
		return "", false, fmt.Errorf("list: %w: %s", err, strings.TrimSpace(string(stderr)))
	}
	var rows []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &rows); err != nil {
		return "", false, fmt.Errorf("list: unreadable output: %w", err)
	}
	for _, r := range rows {
		if r.Title == title {
			return r.ID, true, nil
		}
	}
	return "", false, nil
}

func (s *AgentDeckSessions) Info(ctx context.Context, id string) (SessionInfo, error) {
	stdout, stderr, err := s.run(ctx, "session", "show", id, "--json")
	info := SessionInfo{ID: id}
	var res struct {
		ID        string   `json:"id"`
		Status    string   `json:"status"`
		Substate  string   `json:"substate"`
		Group     string   `json:"group"`
		Code      string   `json:"code"`
		Tool      string   `json:"tool"`
		Account   string   `json:"account"`
		Command   string   `json:"command"`
		Wrapper   string   `json:"wrapper"`
		ExtraArgs []string `json:"extra_args"`
	}
	if jerr := json.Unmarshal(LastJSONObject(stdout), &res); jerr != nil {
		if err != nil {
			return info, fmt.Errorf("session show %s: %w: %s", id, err, strings.TrimSpace(string(stderr)))
		}
		return info, fmt.Errorf("session show %s: unreadable output: %w", id, jerr)
	}
	// Only a real miss means gone: `session show` exits 2 with NOT_FOUND
	// for an unknown session but 1 when it could not load the sessions at
	// all, and a transient failure must not look like an ended session.
	var exit *exec.ExitError
	if res.Code == "NOT_FOUND" && errors.As(err, &exit) && exit.ExitCode() == 2 {
		return info, nil // gone
	}
	if err != nil || res.ID == "" {
		return info, fmt.Errorf("session show %s: %v: %s", id, err, strings.TrimSpace(string(stderr)))
	}
	info.Exists, info.Status, info.Substate, info.Group = true, res.Status, res.Substate, res.Group
	info.Tool, info.Account, info.Command, info.Wrapper, info.ExtraArgs = res.Tool, res.Account, res.Command, res.Wrapper, res.ExtraArgs
	return info, nil
}

func (s *AgentDeckSessions) Stop(ctx context.Context, id string) error {
	info, err := s.Info(ctx, id)
	if err != nil {
		return err
	}
	if !info.Exists || info.Status == "stopped" {
		return nil
	}
	if _, stderr, err := s.run(ctx, "session", "stop", id); err != nil {
		return fmt.Errorf("session stop %s: %w: %s", id, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// sendTimeout bounds how long a send waits for the target to be ready, so a
// busy lead cannot hold the controller lock for long.
const sendTimeout = 60 * time.Second

func (s *AgentDeckSessions) Send(ctx context.Context, id, messageFile string) error {
	_, stderr, err := s.run(ctx, "session", "send", id, "--message-file", messageFile, "--no-tag", "-q",
		"--timeout", sendTimeout.String())
	if err != nil {
		return fmt.Errorf("session send %s: %w: %s", id, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// SelfExe is the path of the running binary, for the controller to call
// agent-deck itself.
func SelfExe() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return os.Args[0]
}
