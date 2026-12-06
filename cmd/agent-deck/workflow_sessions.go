package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// workflowSessions drives agent-deck itself for the workflow controller: each
// operation is one run of this binary (launch, list, session show, session
// stop) on the same profile, so a workflow session is created, validated and
// registered exactly like one the user launches.
type workflowSessions struct {
	exe     string
	profile string
}

// workflowChildEnv is the controller's environment without what would let
// the controller's own identity leak into a role: the account slot, the
// tool config dirs and the parent session. A role with no account gets the
// tool's configured default, never the account the controller runs under.
func workflowChildEnv() []string {
	return childenv.ForSelfReexec("AGENTDECK_ACCOUNT", "CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR",
		"CODEX_HOME", "AGENTDECK_INSTANCE_ID")
}

func (s *workflowSessions) run(ctx context.Context, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, s.exe, append([]string{"-p", s.profile}, args...)...)
	cmd.Env = workflowChildEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func (s *workflowSessions) Launch(ctx context.Context, spec workflow.LaunchSpec) (workflow.LaunchResult, error) {
	args := []string{"launch", spec.Path, "-t", spec.Title, "-g", spec.Group, "--no-parent", "--json"}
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
		if spec.MessageFile != "" {
			args = append(args, "--message-file", spec.MessageFile, "--no-assert-done")
		}
	}
	stdout, stderr, err := s.run(ctx, args...)
	var res struct {
		Success        bool   `json:"success"`
		ID             string `json:"id"`
		Code           string `json:"code"`
		Error          string `json:"error"`
		Message        string `json:"message"`
		MessagePending bool   `json:"message_pending"`
	}
	if jerr := json.Unmarshal(lastJSONObject(stdout), &res); jerr != nil {
		if err != nil {
			return workflow.LaunchResult{}, fmt.Errorf("launch %s: %w: %s", spec.Title, err, strings.TrimSpace(string(stderr)))
		}
		return workflow.LaunchResult{}, fmt.Errorf("launch %s: unreadable output: %w", spec.Title, jerr)
	}
	if res.Code == "ALREADY_EXISTS" {
		return workflow.LaunchResult{}, workflow.ErrSessionExists
	}
	if err != nil || !res.Success || res.ID == "" {
		msg := res.Error
		if msg == "" {
			msg = res.Message
		}
		if msg == "" {
			msg = strings.TrimSpace(string(stderr))
		}
		return workflow.LaunchResult{}, fmt.Errorf("launch %s: %s", spec.Title, msg)
	}
	return workflow.LaunchResult{SessionID: res.ID, MessagePending: res.MessagePending}, nil
}

// lastJSONObject returns the last JSON object in out, which may be indented
// over several lines and preceded by progress text.
func lastJSONObject(out []byte) []byte {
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

func (s *workflowSessions) Find(ctx context.Context, title string) (string, bool, error) {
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

func (s *workflowSessions) Info(ctx context.Context, id string) (workflow.SessionInfo, error) {
	stdout, stderr, err := s.run(ctx, "session", "show", id, "--json")
	info := workflow.SessionInfo{ID: id}
	var res struct {
		ID       string `json:"id"`
		Status   string `json:"status"`
		Substate string `json:"substate"`
		Code     string `json:"code"`
	}
	if jerr := json.Unmarshal(lastJSONObject(stdout), &res); jerr != nil {
		if err != nil {
			return info, fmt.Errorf("session show %s: %w: %s", id, err, strings.TrimSpace(string(stderr)))
		}
		return info, fmt.Errorf("session show %s: unreadable output: %w", id, jerr)
	}
	if res.Code == "NOT_FOUND" || (err != nil && res.ID == "") {
		return info, nil // gone
	}
	info.Exists, info.Status, info.Substate = true, res.Status, res.Substate
	return info, nil
}

func (s *workflowSessions) Stop(ctx context.Context, id string) error {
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

// selfExe is the path of this binary, for the controller to call itself.
func selfExe() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return os.Args[0]
}
