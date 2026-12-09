package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// The workflow e2e drives the real binary in a throwaway profile: real tmux,
// real `launch`, a Claude-like fake agent in each pane. The fake's actor
// reads the prompt the pane actually received (from the fake's transcript),
// then does what the prompt asks: commit, or review, and write the report.
// So the run proves the controller, the session adapter, prompt delivery and
// the verifier session together; it does not prove a live Claude or Codex.

// workflowFakeClaude is deliveryFakeClaude plus two things: it records the
// account environment it was started with, and starts the actor.
const workflowFakeClaude = `#!/bin/sh
sid=nosid
while [ $# -gt 0 ]; do
  case $1 in --session-id) sid=$2; shift 2 ;; *) shift ;; esac
done
here=$(cd "$(dirname "$0")" && pwd -P)
cwd=$(pwd -P)
proj="$HOME/.claude/projects/$(printf %s "$cwd" | sed 's/[^a-zA-Z0-9-]/-/g')"
mkdir -p "$proj" "$cwd/.fake"
t="$proj/$sid.jsonl"
: >> "$t"
printf '{"id":"idle","phase":"idle"}' > "$t.input-control.json"
printf '{"%s":"%s"}' "$cwd" "$t" > "$cwd/.fake/fake-running.json"
cp "$here/claude_like_fake.py" "$cwd/.fake/claude"
printf %s "$t" > "$cwd/.fake/transcript"
printf 'AGENTDECK_ACCOUNT=%s\nAGENTDECK_RESOLVED_CONFIG_DIR=%s\nAGENTDECK_RESOLVED_SOURCE=%s\n' "$AGENTDECK_ACCOUNT" "$AGENTDECK_RESOLVED_CONFIG_DIR" "$AGENTDECK_RESOLVED_SOURCE" > "$WF_E2E_LOG/$(basename "$cwd").env"
python3 -I "$here/workflow_actor.py" "$t" "$cwd" >> "$WF_E2E_LOG/actor.log" 2>&1 &
exec python3 -I "$cwd/.fake/claude"
`

// workflowActor waits for the first prompt in the transcript and does the
// role's work the way the prompt describes it.
const workflowActor = `import json, os, re, subprocess, sys, time
transcript, cwd = sys.argv[1], sys.argv[2]
deadline = time.time() + 120
prompt = None
while time.time() < deadline and prompt is None:
    try:
        for line in open(transcript):
            rec = json.loads(line)
            if rec.get('type') != 'user':
                continue
            msg = rec.get('message') or {}
            content = msg.get('content') if isinstance(msg, dict) else None
            if isinstance(content, list):
                content = ''.join(c.get('text', '') for c in content if isinstance(c, dict))
            if isinstance(content, str) and 'report_type' in content:
                prompt = content
                break
    except (OSError, ValueError):
        pass
    time.sleep(0.2)
if prompt is None:
    print('actor: no prompt in', transcript); sys.exit(1)
report = re.search(r'Write this JSON object to (\S+?):?\s', prompt).group(1)
template = re.search(r'(\{"schema_version": 1, "report_type": .*?\})\n', prompt, re.S)
ids = dict(re.findall(r'"(workflow_id|task_id|attempt_id|snapshot_id)": "([^"]*)"', prompt))
if '# Implementer task' in prompt:
    with open(os.path.join(cwd, 'feature.txt'), 'w') as f: f.write('good\n')
    subprocess.run(['git', 'add', 'feature.txt'], cwd=cwd, check=True)
    subprocess.run(['git', 'commit', '-q', '-m', 'add feature'], cwd=cwd, check=True)
    out = dict(schema_version=1, report_type='implementation', status='done', summary='added feature.txt', **ids)
else:
    out = dict(schema_version=1, report_type='review', verdict='pass', summary='looks right', findings=[], **ids)
with open(report + '.tmp', 'w') as f: json.dump(out, f)
os.rename(report + '.tmp', report)
print('actor: wrote', report)
`

// workflowE2E is a throwaway profile with fake Claude agents and a git
// repository on main with one commit.
type workflowE2E struct {
	*deliveryEnv
	t              *testing.T
	repo, logDir   string
	personal, work string
}

func newWorkflowE2E(t *testing.T) *workflowE2E {
	t.Helper()
	for _, tool := range []string{"git", "tmux", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("requires %s", tool)
		}
	}
	e := newDeliveryEnv(t)
	bin := filepath.Join(e.root, "fakebin")
	writeFile(t, filepath.Join(bin, "claude"), workflowFakeClaude, 0o700)
	writeFile(t, filepath.Join(bin, "workflow_actor.py"), workflowActor, 0o600)
	w := &workflowE2E{deliveryEnv: e, t: t, logDir: filepath.Join(e.root, "wflog"),
		personal: filepath.Join(e.root, "claude-personal"), work: filepath.Join(e.root, "claude-work"),
		repo: filepath.Join(e.root, "proj", "repo")}
	for _, d := range []string{w.logDir, w.personal, w.work, w.repo} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := fmt.Sprintf("[claude]\ncommand = %q\n\n[profiles.personal.claude]\nconfig_dir = %q\n\n[profiles.work.claude]\nconfig_dir = %q\n",
		filepath.Join(bin, "claude"), w.personal, w.work)
	writeFile(t, filepath.Join(e.root, "config", "agent-deck", "config.toml"), cfg, 0o600)
	e.env = append(e.env, "WF_E2E_LOG="+w.logDir, "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	w.git("init", "-q", "-b", "main")
	writeFile(t, filepath.Join(w.repo, "README"), "base\n", 0o600)
	w.git("add", ".")
	w.git("commit", "-q", "-m", "base")
	// The fake agent keeps its own files in its cwd; real agents do not.
	writeFile(t, filepath.Join(w.repo, ".git", "info", "exclude"), ".fake\n.fake-*\n", 0o600)
	return w
}

func (w *workflowE2E) git(args ...string) string {
	w.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = w.repo, w.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// create makes a workflow and returns its id.
func (w *workflowE2E) create(args ...string) string {
	w.t.Helper()
	out := w.mustRun(append([]string{"workflow", "create", "--repo", w.repo, "--no-driver", "--json"}, args...)...)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.ID == "" {
		w.t.Fatalf("workflow create: %v\n%s", err, out)
	}
	return created.ID
}

// driver starts `workflow run <id>` with extra environment; it is killed
// at cleanup. The returned builder holds its output.
func (w *workflowE2E) driver(id string, extraEnv ...string) *strings.Builder {
	w.t.Helper()
	run := exec.Command(w.bin, "-p", deliveryE2EProfile, "workflow", "run", id, "--interval", "1s")
	run.Env = append(append([]string{}, w.env...), extraEnv...)
	var log strings.Builder
	run.Stdout, run.Stderr = &log, &log
	if err := run.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = run.Process.Kill(); _ = run.Wait() })
	return &log
}

func TestWorkflowE2E_OneTaskToReadyWithExplicitAccounts(t *testing.T) {
	e := newWorkflowE2E(t)
	logDir, personal, work := e.logDir, e.personal, e.work
	gitE := e.git
	mainBefore := gitE("rev-parse", "main")
	id := e.create("--goal", "Add feature.txt containing the word good",
		"--check", "content=grep -qx good feature.txt", "--code", "claude:work", "--review", "claude:personal")

	// The controller runs as if inside a coordinator session on the other
	// account: the roles must still get exactly the accounts assigned.
	runLog := e.driver(id, "AGENTDECK_ACCOUNT=work", "CLAUDE_CONFIG_DIR="+work)
	var st struct {
		State        string `json:"state"`
		Reason       string `json:"reason"`
		Verification string `json:"verification"`
		ResultCommit string `json:"result_commit"`
		ResultBranch string `json:"result_branch"`
		Attempts     []struct {
			Role, Phase, ExecState, Verdict, SessionTitle, Workspace string
			Independence                                             string
		} `json:"attempts"`
	}
	deadline := time.Now().Add(150 * time.Second)
	for time.Now().Before(deadline) {
		raw := e.mustRun("workflow", "status", id, "--json")
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			t.Fatalf("status: %v\n%s", err, raw)
		}
		if st.State != "active" {
			break
		}
		time.Sleep(time.Second)
	}
	actorLog, _ := os.ReadFile(filepath.Join(logDir, "actor.log"))
	if st.State != "ready_for_user" || st.Verification != "passed" {
		raw := e.mustRun("workflow", "status", id)
		t.Fatalf("workflow %s: state %s (%s)\n%s\ncontroller:\n%s\nactor:\n%s", id, st.State, st.Reason, raw, runLog.String(), actorLog)
	}
	if got := gitE("rev-parse", "main"); got != mainBefore {
		t.Fatalf("main moved from %s to %s", mainBefore, got)
	}
	if got := gitE("rev-parse", st.ResultBranch); got != st.ResultCommit {
		t.Fatalf("result branch %s at %s, want %s", st.ResultBranch, got, st.ResultCommit)
	}
	if got := gitE("show", st.ResultCommit+":feature.txt"); got != "good" {
		t.Fatalf("result feature.txt = %q", got)
	}

	// Explicit accounts: the implementer ran on work, the reviewer on
	// personal, whatever the controller's own environment said.
	envOf := func(dir string) string {
		b, err := os.ReadFile(filepath.Join(logDir, filepath.Base(dir)+".env"))
		if err != nil {
			t.Fatalf("no env record for %s: %v", dir, err)
		}
		return string(b)
	}
	var codeWS, reviewWS string
	for _, a := range st.Attempts {
		switch {
		case a.Role == "code":
			codeWS = a.Workspace
		case a.Role == "review" && reviewWS == "":
			reviewWS = a.Workspace
		}
	}
	codeEnv, reviewEnv := envOf(codeWS), envOf(reviewWS)
	// With a custom claude command agent-deck leaves CLAUDE_CONFIG_DIR to
	// the command and exports the resolved account dir instead.
	for _, want := range []string{"AGENTDECK_ACCOUNT=work\n", "AGENTDECK_RESOLVED_CONFIG_DIR=" + work + "\n"} {
		if !strings.Contains(codeEnv, want) {
			t.Errorf("implementer env lacks %q:\n%s", strings.TrimSpace(want), codeEnv)
		}
	}
	for _, want := range []string{"AGENTDECK_ACCOUNT=personal\n", "AGENTDECK_RESOLVED_CONFIG_DIR=" + personal + "\n"} {
		if !strings.Contains(reviewEnv, want) {
			t.Errorf("reviewer env lacks %q:\n%s", strings.TrimSpace(want), reviewEnv)
		}
	}
	t.Logf("implementer env:\n%s\nreviewer env:\n%s", codeEnv, reviewEnv)
}

// procsWithCmdline returns the pids whose command line is exactly argv.
func procsWithCmdline(argv ...string) []string {
	want := strings.Join(argv, "\x00") + "\x00"
	entries, _ := os.ReadDir("/proc")
	var out []string
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || string(b) != want {
			continue
		}
		if st, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat")); err == nil {
			s := string(st)
			if f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:]); len(f) > 0 && f[0] == "Z" {
				continue
			}
		}
		out = append(out, e.Name())
	}
	return out
}

// Cancel while the verifier runs a long check: the check's processes are
// gone afterwards, and only then is the device lease released.
func TestWorkflowE2E_CancelStopsARunningCheck(t *testing.T) {
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("requires /proc")
	}
	e := newWorkflowE2E(t)
	id := e.create("--goal", "Add feature.txt containing the word good", "--code", "claude", "--review", "claude:personal",
		"--profile-file", writeProfile(t, e.root, `
[[checks]]
name = "long"
argv = ["sleep", "307"]
resources = ["dut:e2e"]
`))
	log := e.driver(id)
	deadline := time.Now().Add(90 * time.Second)
	for len(procsWithCmdline("sleep", "307")) == 0 {
		if time.Now().After(deadline) {
			raw := e.mustRun("workflow", "status", id)
			t.Fatalf("the check never started\n%s\ncontroller:\n%s", raw, log.String())
		}
		time.Sleep(500 * time.Millisecond)
	}
	out := e.mustRun("workflow", "cancel", id, "--json")
	var res struct {
		Stopped  []string `json:"stopped_sessions"`
		Released []string `json:"released_leases"`
		Kept     []string `json:"kept_leases"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("cancel output: %v\n%s", err, out)
	}
	if left := procsWithCmdline("sleep", "307"); len(left) != 0 {
		t.Fatalf("check processes %v outlived the cancel (%s)", left, out)
	}
	if len(res.Released) != 1 || res.Released[0] != "dut:e2e" || len(res.Kept) != 0 {
		t.Fatalf("cancel %s: want the device released after the verifier settled", out)
	}
}

func writeProfile(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "profile.toml")
	writeFile(t, p, body, 0o600)
	return p
}

// A review workflow's lead is a top-level session in the repository's
// group; every other agent is its sub-session, kept in its group and not
// reporting its turns to it; a later lead step reaches the lead as a new
// message. This runs the session adapter against the real binary.
func TestWorkflowE2E_LeadParentsSubSessionsAndGetsLaterSteps(t *testing.T) {
	e := newWorkflowE2E(t)
	ctx := context.Background()
	s := &workflow.AgentDeckSessions{Exe: e.bin, Profile: deliveryE2EProfile, Env: e.env}
	dir := func(name string) string {
		d := filepath.Join(e.root, "proj", name)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	leadDir, childDir, msgDir := dir("lead"), dir("child"), dir("msgs")
	msg := func(name, text string) string {
		p := filepath.Join(msgDir, name)
		writeFile(t, p, text, 0o600)
		return p
	}
	t0 := time.Now()
	lead, err := s.Launch(ctx, workflow.LaunchSpec{Title: "Review: timer (wf00000001)", Path: leadDir, Group: "proj",
		Tool: "claude", MessageFile: msg("m1", "WFE2E-LEAD-STEP-1")})
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.Launch(ctx, workflow.LaunchSpec{Title: "wf00000001-02-review-sonnet", Path: childDir, Tool: "claude",
		MessageFile: msg("m2", "WFE2E-CHILD"), Parent: lead.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	// A code workflow's verifier is a command session, a sub-session too.
	verifier, err := s.Launch(ctx, workflow.LaunchSpec{Title: "wf00000001-03-verify", Path: dir("verify"),
		Command: "sleep 120", Parent: lead.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("three launches took %s", time.Since(t0))
	show := func(id string) map[string]any {
		var m map[string]any
		if err := json.Unmarshal([]byte(e.mustRun("session", "show", id, "--json")), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	l, c := show(lead.SessionID), show(child.SessionID)
	if l["parent_session_id"] != "" || l["group"] != "proj" {
		t.Fatalf("lead: parent %v group %v, want top level in proj", l["parent_session_id"], l["group"])
	}
	for name, m := range map[string]map[string]any{"child": c, "verifier": show(verifier.SessionID)} {
		if m["parent_session_id"] != lead.SessionID || m["group"] != "proj" || m["no_transition_notify"] != true {
			t.Fatalf("%s: parent %v group %v no_transition_notify %v", name, m["parent_session_id"], m["group"], m["no_transition_notify"])
		}
	}
	transcript := func() string {
		p, err := os.ReadFile(filepath.Join(leadDir, ".fake", "transcript"))
		if err != nil {
			return ""
		}
		b, _ := os.ReadFile(string(p))
		return string(b)
	}
	waitFor := func(what string) {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for !strings.Contains(transcript(), what) {
			if time.Now().After(deadline) {
				t.Fatalf("the lead never got %s; transcript:\n%s", what, transcript())
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	waitFor("WFE2E-LEAD-STEP-1")
	t.Logf("first prompt seen after %s", time.Since(t0))
	start := time.Now()
	if err := s.Send(ctx, lead.SessionID, msg("m3", "WFE2E-LEAD-STEP-2")); err != nil {
		t.Fatal(err)
	}
	t.Logf("send took %s", time.Since(start))
	waitFor("WFE2E-LEAD-STEP-2")
	if strings.Contains(transcript(), "WFE2E-CHILD") {
		t.Fatal("the child's prompt reached the lead")
	}

	// The user deletes the lead: the controller must see it gone, cancel
	// must still work, and agent-deck refuses a sub-session under it.
	e.mustRun("remove", lead.SessionID, "--force")
	if info, err := s.Info(ctx, lead.SessionID); err != nil || info.Exists {
		t.Fatalf("info of the deleted lead: %+v, %v", info, err)
	}
	if _, found, err := s.Find(ctx, "Review: timer (wf00000001)"); err != nil || found {
		t.Fatalf("find of the deleted lead: found %v, %v", found, err)
	}
	if err := s.Stop(ctx, lead.SessionID); err != nil {
		t.Fatalf("stop of the deleted lead: %v", err)
	}
	if _, err := s.Launch(ctx, workflow.LaunchSpec{Title: "wf00000001-04-verify", Path: dir("verify2"),
		Command: "sleep 120", Parent: lead.SessionID}); err == nil {
		t.Fatal("agent-deck launched a sub-session under a deleted lead")
	} else {
		t.Logf("launch under the deleted lead: %v", err)
	}
}
