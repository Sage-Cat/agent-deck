package session

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const exactFixtureUUID = "11111111-1111-4111-8111-111111111111"
const otherExactFixtureUUID = "22222222-2222-4222-8222-222222222222"

func TestExactResumeStartsOnlyBoundConversation(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for _, tool := range []string{"claude", "codex"} {
		t.Run(tool, func(t *testing.T) {
			project := t.TempDir()
			binDir := t.TempDir()
			launcher := filepath.Join(binDir, "native-stub")
			receipt := filepath.Join(binDir, "args")
			stub := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shellQuote(receipt) + "\nexec sleep 60\n"
			require.NoError(t, os.WriteFile(launcher, []byte(stub), 0o700))
			home := withIsolatedHomeAndConfig(t, "["+tool+"]\ncommand = "+tomlQuote(launcher)+"\n")
			t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
			storage, err := NewStorageWithProfile("default")
			require.NoError(t, err)
			t.Cleanup(func() { _ = storage.Close() })

			inst := NewInstanceWithTool("exact native", project, tool)
			inst.Command = tool
			inst.GroupPath = DefaultGroupPath
			if tool == "claude" {
				inst.ClaudeSessionID = exactFixtureUUID
			} else {
				inst.CodexSessionID = exactFixtureUUID
			}
			t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
			require.NoError(t, storage.SaveWithGroups([]*Instance{inst}, nil))

			group := inst.GroupPath
			binding := ExactResumeBinding{NativeID: exactFixtureUUID, Tool: tool, Account: "", Group: &group}
			_, err = storage.StartExactNativeSession(inst.ID, binding, time.Second)
			require.Error(t, err, "a missing transcript must not launch anything")

			writeExactNativeFixture(t, home, project, tool, exactFixtureUUID)
			if tool == "claude" {
				require.NoError(t, writeAuthHoldRecord(AuthHoldRecord{
					InstanceID: inst.ID, Tool: tool, Reason: AuthHoldReasonDeath, Timestamp: time.Now().Unix(),
				}))
				_, err = storage.StartExactNativeSession(inst.ID, binding, time.Second)
				require.ErrorContains(t, err, "held for authentication")
				require.NoFileExists(t, receipt)
				clearAuthHoldRecord(inst.ID)
			}
			started, err := storage.StartExactNativeSession(inst.ID, binding, time.Second)
			require.NoError(t, err)
			require.Equal(t, inst.tmuxSession.Name, started.tmuxSession.Name)
			var recorded []byte
			require.Eventually(t, func() bool {
				recorded, _ = os.ReadFile(receipt)
				return len(recorded) > 0
			}, 2*time.Second, 10*time.Millisecond)
			args := strings.Split(strings.TrimSpace(string(recorded)), "\n")
			verb := "resume"
			if tool == "claude" {
				verb = "--resume"
			}
			require.Contains(t, strings.Join(args, "\n"), verb+"\n"+exactFixtureUUID)
			for _, arg := range []string{"--session-id", "fork", "--fork-session", "--last"} {
				require.NotContains(t, args, arg)
			}
			_, err = storage.StartExactNativeSession(inst.ID, binding, time.Second)
			require.ErrorContains(t, err, "live tmux target")
		})
	}
}

func TestExactResumeRefusesLiveBindingOnAnotherProfilesSocket(t *testing.T) {
	skipIfNoTmuxBinary(t)
	withIsolatedHomeAndConfig(t, "")
	current, err := NewStorageWithProfile("default")
	require.NoError(t, err)
	t.Cleanup(func() { _ = current.Close() })
	other, err := NewStorageWithProfile("fixture-other")
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })

	inst := NewInstanceWithTool("exact native", t.TempDir(), "claude")
	peer := NewInstanceWithTool("native socket target", t.TempDir(), "shell")
	peer.TmuxSocketName = "fixture-" + peer.ID
	peer.tmuxSession.SocketName = peer.TmuxSocketName
	peer.tmuxSession.RunCommandAsInitialProcess = true
	t.Cleanup(func() { _ = peer.tmuxSession.Kill() })
	require.NoError(t, other.SaveWithGroups([]*Instance{peer}, nil))
	require.NoError(t, peer.tmuxSession.Start("sleep 60"))
	require.NoError(t, peer.tmuxSession.SetEnvironment("CLAUDE_SESSION_ID", exactFixtureUUID))

	err = current.refuseLiveExactBinding(inst, exactFixtureUUID, []*Instance{inst})
	require.ErrorContains(t, err, "live Agent Deck session")
	alive, err := peer.tmuxSession.ProbeExists()
	require.NoError(t, err)
	require.True(t, alive)
}

func TestExactResumeRefusesChangedBinding(t *testing.T) {
	inst := NewInstanceWithTool("exact native", t.TempDir(), "claude")
	inst.ClaudeSessionID = exactFixtureUUID
	inst.GroupPath = "fixture/project"
	inst.Account = "fixture-account"
	group := inst.GroupPath
	binding := ExactResumeBinding{NativeID: exactFixtureUUID, Tool: "claude", Account: inst.Account, Group: &group}
	instances := []*Instance{inst}
	got, err := exactResumeTarget(instances, inst.ID, binding)
	require.NoError(t, err)
	require.Same(t, inst, got)
	for _, change := range []func(*ExactResumeBinding){
		func(b *ExactResumeBinding) { b.NativeID = otherExactFixtureUUID },
		func(b *ExactResumeBinding) { b.Tool = "codex" },
		func(b *ExactResumeBinding) { b.Account = "" },
		func(b *ExactResumeBinding) { group := ""; b.Group = &group },
	} {
		mismatch := binding
		change(&mismatch)
		_, err := exactResumeTarget(instances, inst.ID, mismatch)
		require.Error(t, err)
	}
	_, err = exactResumeTarget(instances, inst.ID[:len(inst.ID)-1], binding)
	require.ErrorContains(t, err, "full Agent Deck ID")

	peer := NewInstanceWithTool("second exact native", inst.ProjectPath, "claude")
	peer.ClaudeSessionID = exactFixtureUUID
	_, err = exactResumeTarget([]*Instance{inst, peer}, inst.ID, binding)
	require.ErrorContains(t, err, "multiple sessions")

	inst.SetArchivedAtThreadSafe(time.Now())
	_, err = exactResumeTarget(instances, inst.ID, binding)
	require.ErrorContains(t, err, "unarchived")
	inst.SetArchivedAtThreadSafe(time.Time{})
	inst.IsForkAwaitingStart = true
	_, err = exactResumeTarget(instances, inst.ID, binding)
	require.ErrorContains(t, err, "pending fork")
	inst.IsForkAwaitingStart = false
	inst.MarkQueued("fixture prompt")
	_, err = exactResumeTarget(instances, inst.ID, binding)
	require.ErrorContains(t, err, "queued start")
}

func TestExactResumeRefusesClaudeProjectSlugCollision(t *testing.T) {
	home := withIsolatedHomeAndConfig(t, "")
	root := t.TempDir()
	project := filepath.Join(root, "project-folder")
	other := filepath.Join(root, "project", "folder")
	require.NoError(t, os.MkdirAll(project, 0o700))
	require.NoError(t, os.MkdirAll(other, 0o700))
	require.Equal(t, ConvertToClaudeDirName(project), ConvertToClaudeDirName(other))
	inst := NewInstanceWithTool("exact native", project, "claude")
	inst.ClaudeSessionID = exactFixtureUUID
	writeExactNativeFixture(t, home, other, "claude", exactFixtureUUID)

	_, err := inst.buildExactResumeCommand(exactFixtureUUID)
	require.ErrorContains(t, err, "no verified transcript")
}

func TestExactResumeRefusesCodexChildOrDisappearingArtifact(t *testing.T) {
	project := t.TempDir()
	dir := t.TempDir()
	launcher := filepath.Join(dir, "native-stub")
	receipt := filepath.Join(dir, "args")
	writeRecordingWrapper(t, launcher, receipt)
	home := withIsolatedHomeAndConfig(t, "[codex]\ncommand = "+tomlQuote(launcher)+"\n")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	inst := NewInstanceWithTool("exact native", project, "codex")
	inst.CodexSessionID = exactFixtureUUID
	artifact := writeExactNativeFixture(t, home, project, "codex", exactFixtureUUID)
	child := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q,"thread_source":"subagent","parent_thread_id":%q}}`, exactFixtureUUID, project, otherExactFixtureUUID)
	require.NoError(t, os.WriteFile(artifact, []byte(child+"\n"), 0o600))
	_, err := inst.buildExactResumeCommand(exactFixtureUUID)
	require.ErrorContains(t, err, "not a resumable conversation")

	writeExactNativeFixture(t, home, project, "codex", exactFixtureUUID)
	command, err := inst.buildExactResumeCommand(exactFixtureUUID)
	require.NoError(t, err)
	require.NoError(t, os.Remove(artifact))
	require.Error(t, exec.Command("bash", "-c", command).Run())
	require.NoFileExists(t, receipt)
}

func writeExactNativeFixture(t *testing.T, home, project, tool, nativeID string) string {
	t.Helper()
	path := filepath.Join(home, ".claude", "projects", ConvertToClaudeDirName(project), nativeID+".jsonl")
	record := fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":%q}`, nativeID, project)
	if tool == "codex" {
		path = filepath.Join(home, ".codex", "sessions", "2024", "01", "01", "rollout-example-"+nativeID+".jsonl")
		record = fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q,"thread_source":"user","source":"cli"}}`, nativeID, project)
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(record+"\n"), 0o600))
	return path
}

// Every spawn entry point that builds a launch command may write secret
// launch env files (secrets_env.go) and must settle them when it returns:
// removed at once on failure, handed to a timed delete on success. Start,
// StartWithMessage and restart defer finishSecretLaunchEnvFiles; the exact
// resume path builds its command with buildEnvSourceCommand too, so a failed
// exact start must not leave a file with secret values behind.
func TestExactResumeSettlesSecretLaunchEnvFiles(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "exact_resume.go", nil, 0)
	require.NoError(t, err)
	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		if d, ok := decl.(*ast.FuncDecl); ok && d.Name.Name == "StartExactNativeSession" {
			fn = d
		}
	}
	require.NotNil(t, fn, "StartExactNativeSession not found")
	deferred := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		d, ok := n.(*ast.DeferStmt)
		if !ok {
			return true
		}
		ast.Inspect(d.Call, func(m ast.Node) bool {
			if sel, ok := m.(*ast.SelectorExpr); ok && sel.Sel.Name == "finishSecretLaunchEnvFiles" {
				deferred = true
			}
			return true
		})
		return true
	})
	require.True(t, deferred, "StartExactNativeSession must defer finishSecretLaunchEnvFiles with its result error")
}
