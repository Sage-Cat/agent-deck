package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// ExactResumeBinding identifies the native conversation and optionally pins
// its provider and account as observed by the caller. An empty Tool leaves
// both optional fields unspecified; an empty Account may be required.
type ExactResumeBinding struct {
	NativeID string
	Tool     string
	Account  string
	Group    *string
}

// StartExactNativeSession starts only an existing, locally verifiable native
// conversation. Unlike Start, this entry point deliberately has no recovery
// path that can select a different conversation or create one.
func (s *Storage) StartExactNativeSession(id string, binding ExactResumeBinding, verifyWait time.Duration) (_ *Instance, startErr error) {
	if !uuidBareRegex.MatchString(binding.NativeID) {
		return nil, errors.New("expected native ID must be a UUID")
	}
	release, err := acquireInstanceSpawnLock(id)
	if err != nil {
		return nil, err
	}
	defer release()

	instances, groups, err := s.LoadWithGroups()
	if err != nil {
		return nil, fmt.Errorf("load stored sessions for exact resume: %w", err)
	}
	inst, err := exactResumeTarget(instances, id, binding)
	if err != nil {
		return nil, err
	}
	nativeID := binding.NativeID
	if inst.storageSnapshot == nil || inst.storageSnapshot.stored == nil || inst.tmuxSession == nil ||
		inst.storageSnapshot.stored.TmuxSession == "" {
		return nil, errors.New("exact resume cannot verify the stored session's tmux target")
	}
	expectedRow := inst.storageSnapshot.stored
	// A native UUID can be visible to more than one profile. Exact starters
	// serialize its check and publication as well as the individual row.
	releaseNative, err := acquireInstanceSpawnLock("exact-native-" + inst.Tool + "-" + nativeID)
	if err != nil {
		return nil, err
	}
	defer releaseNative()
	if hold, err := readAuthHoldRecord(id); err != nil {
		return nil, fmt.Errorf("cannot verify authentication hold: %w", err)
	} else if hold != nil {
		return nil, fmt.Errorf("session is held for authentication: %s", hold.Remedy())
	}
	if alive, err := inst.tmuxSession.ProbeExists(); err != nil || alive {
		if err != nil {
			return nil, fmt.Errorf("cannot verify that the session is stopped: %w", err)
		}
		return nil, errors.New("session already has a live tmux target")
	}
	if err := inst.guardOwnedProcessesBeforeSpawn("exact resume"); err != nil {
		return nil, err
	}
	tree := NewGroupTreeWithGroups(instances, groups)
	if ShouldQueue(instances, inst.GroupPath, GroupMaxConcurrent(tree, inst.GroupPath)) {
		return nil, errors.New("exact resume cannot launch while the session's group is at its concurrency cap")
	}
	if err := inst.ValidateAccount(); err != nil {
		return nil, err
	}
	if err := s.refuseLiveExactBinding(inst, nativeID, instances); err != nil {
		return nil, err
	}
	// Secret launch env files built with the command: removed at once when
	// the start fails, handed to a timed delete when it succeeds, as Start
	// does (the instance's spawn lock is held).
	defer func() { inst.finishSecretLaunchEnvFiles(startErr) }()
	command, err := inst.buildExactResumeCommand(nativeID)
	if err != nil {
		return nil, err
	}

	inst.recordSpawnAttempt()
	var recordErr error
	if err := inst.spawnStartCommand(command, func(prepared string) error {
		started, err := s.db.SpawnExactSession(expectedRow, func() error {
			return inst.tmuxSession.StartExact(prepared)
		})
		if !started {
			return err
		}
		// Claim process ownership even if tmux accepted the launch and its
		// registry write then failed.
		recordErr = err
		return nil
	}, false); err != nil { // exact resume is Claude or Codex, never an Antigravity fork
		return nil, err
	}
	recordInstanceSpawn(id)
	if err := inst.VerifySpawned(verifyWait); err != nil {
		return nil, err
	}
	if recordErr != nil {
		return nil, fmt.Errorf("exact resume launched but its outcome could not be recorded: %w", recordErr)
	}
	return inst, nil
}

// exactResumeTarget accepts only a full Deck ID and the UUID from that row.
func exactResumeTarget(instances []*Instance, id string, binding ExactResumeBinding) (*Instance, error) {
	var inst *Instance
	for _, candidate := range instances {
		if candidate.ID == id {
			if inst != nil {
				return nil, errors.New("ambiguous Agent Deck session ID")
			}
			inst = candidate
		}
	}
	if inst == nil {
		return nil, errors.New("no session matches the full Agent Deck ID")
	}
	if inst.IsArchived() || inst.SupersededBy != "" || inst.leftQueue() || inst.IsForkAwaitingStart {
		return nil, errors.New("exact resume requires an unarchived, current session without a queued start or pending fork")
	}
	if inst.IsSSH() || inst.IsSandboxed() || inst.hasEffectiveWrapper() || inst.IsConductor {
		return nil, errors.New("exact resume requires a local Claude or Codex session without a command wrapper or conductor")
	}
	if binding.Tool != "" && (inst.Tool != binding.Tool || inst.Account != binding.Account) {
		return nil, errors.New("stored session does not match the expected provider and account")
	}
	if binding.Group != nil && inst.GroupPath != *binding.Group {
		return nil, errors.New("stored session does not match the expected group")
	}
	nativeID := binding.NativeID
	switch inst.Tool {
	case "claude":
		if inst.ClaudeSessionID != nativeID || !inst.resumeIdentityAllowed(nativeID).Allow {
			return nil, errors.New("expected native UUID does not match the stored Claude session")
		}
	case "codex":
		if inst.CodexSessionID != nativeID {
			return nil, errors.New("expected native UUID does not match the stored Codex session")
		}
	default:
		return nil, errors.New("exact resume supports Claude and Codex sessions")
	}
	for _, peer := range instances {
		if peer.ID == id {
			continue
		}
		if (inst.Tool == "claude" && IsClaudeCompatible(peer.Tool) && peer.ClaudeSessionID == nativeID) ||
			(inst.Tool == "codex" && IsCodexCompatible(peer.Tool) && peer.CodexSessionID == nativeID) {
			return nil, errors.New("the expected native UUID is bound to multiple sessions in this profile")
		}
	}
	return inst, nil
}

func (s *Storage) refuseLiveExactBinding(i *Instance, nativeID string, instances []*Instance) error {
	readBindings := tmux.ListAgentDeckClaudeSessionIDsOnSocket
	if i.Tool == "codex" {
		readBindings = tmux.ListAgentDeckCodexSessionIDsOnSocket
	}
	sockets, err := s.exactResumeSockets(i.tmuxSession.SocketName, instances)
	if err != nil {
		return err
	}
	for _, socket := range sockets {
		bindings, err := readBindings(socket)
		if err != nil {
			return fmt.Errorf("cannot check live native UUID bindings: %w", err)
		}
		for _, peerNativeID := range bindings {
			if peerNativeID == nativeID {
				return errors.New("the expected native UUID is bound to a live Agent Deck session")
			}
		}
	}
	return nil
}

// A profile can retain a socket that was selected before a configuration
// change. Read other profiles' stored routes without opening them for writes.
func (s *Storage) exactResumeSockets(targetSocket string, instances []*Instance) ([]string, error) {
	sockets := map[string]bool{"": true, tmux.DefaultSocketName(): true, targetSocket: true}
	for _, inst := range instances {
		sockets[inst.TmuxSocketName] = true
	}
	profiles, err := ListProfiles()
	if err != nil {
		return nil, fmt.Errorf("find tmux routes for exact resume: %w", err)
	}
	for _, profile := range profiles {
		if profile == s.profile {
			continue
		}
		peer, err := NewLiveReadOnlyStorageWithProfile(profile)
		if err != nil {
			return nil, fmt.Errorf("open profile %q to check its tmux routes: %w", profile, err)
		}
		rows, err := peer.db.LoadInstances()
		_ = peer.Close()
		if err != nil {
			return nil, fmt.Errorf("read tmux routes for profile %q: %w", profile, err)
		}
		for _, row := range rows {
			sockets[row.TmuxSocketName] = true
		}
	}
	list := make([]string, 0, len(sockets))
	for socket := range sockets {
		list = append(list, socket)
	}
	sort.Strings(list)
	return list, nil
}

// Allow a configured executable (including an argv-preserving launcher) but
// do not append the native selector to shell syntax or an unrelated command.
var exactResumeExecutable = regexp.MustCompile(`^[A-Za-z0-9_./][A-Za-z0-9_./+-]*$`)

func (i *Instance) buildExactResumeCommand(nativeID string) (string, error) {
	command := strings.TrimSpace(i.Command)
	if command != "" && command != i.Tool {
		return "", errors.New("exact resume cannot use a custom session command")
	}
	if len(i.ExtraArgs) != 0 {
		return "", errors.New("exact resume cannot verify custom session arguments")
	}

	switch i.Tool {
	case "claude":
		return i.buildExactClaudeResumeCommand(nativeID)
	case "codex":
		return i.buildExactCodexResumeCommand(nativeID)
	default:
		return "", errors.New("exact resume supports Claude and Codex sessions")
	}
}

func (i *Instance) buildExactClaudeResumeCommand(nativeID string) (string, error) {
	launcher := strings.TrimSpace(GetClaudeCommandForInstance(i))
	if !exactResumeExecutable.MatchString(launcher) {
		return "", errors.New("exact resume requires a single Claude executable or launcher")
	}
	cfgDir := GetClaudeConfigDirForInstance(i)
	workDir := i.EffectiveWorkingDir()
	path := exactClaudeTranscriptPath(cfgDir, workDir, nativeID)
	if path == "" || !claudeTranscriptHasExactMessage(path, nativeID, workDir) {
		return "", errors.New("the expected Claude conversation has no verified transcript in this account and working directory")
	}
	if continuedInSuccessor(filepath.Join(cfgDir, "projects"), path) != "" {
		return "", errors.New("the expected Claude conversation has a continuation; exact resume cannot follow it")
	}

	opts := i.GetClaudeOptions()
	if opts == nil {
		cfg, _ := LoadUserConfig()
		opts = NewClaudeOptions(cfg)
	}
	env := i.buildEnvSourceCommand() + "{ " + i.buildBashExportPrefix(launcher != "claude")
	deckHome := i.configDirShellExpr(cfgDir)
	// Pin the home checked above after loading shell environment files. An
	// argv-preserving account launcher still receives the normal account hint.
	if launcher == "claude" {
		env += "export CLAUDE_CONFIG_DIR=" + deckHome + "; "
	}
	env += exactArtifactGuard(path)
	if flags := telegramExecEnvStripFlags(i); flags != "" {
		env += "env " + flags + " "
	}
	i.launchesFresh.Store(false)
	return env + shellescape.Quote(launcher) + " --resume " + shellescape.Quote(nativeID) + i.buildClaudeExtraFlags(opts) + "; }", nil
}

func claudeTranscriptHasExactMessage(path, nativeID, workDir string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	scanner := bufio.NewScanner(io.LimitReader(f, 16*1024*1024))
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var record struct {
			Type        string `json:"type"`
			SessionID   string `json:"sessionId"`
			Cwd         string `json:"cwd"`
			IsSidechain bool   `json:"isSidechain"`
		}
		if json.Unmarshal(scanner.Bytes(), &record) != nil || record.IsSidechain ||
			(record.Type != "user" && record.Type != "assistant") || record.SessionID == "" {
			continue
		}
		if record.SessionID != nativeID {
			return false
		}
		if record.Cwd != "" {
			return sameClaudeCWD(record.Cwd, workDir)
		}
	}
	return false
}

func (i *Instance) buildExactCodexResumeCommand(nativeID string) (string, error) {
	launcher := strings.TrimSpace(i.resolveCodexCommand(i.Command))
	if !exactResumeExecutable.MatchString(launcher) {
		return "", errors.New("exact resume requires a single Codex executable or launcher")
	}
	home := i.codexHomeForCommand(launcher)
	pattern := filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+nativeID+".jsonl")
	paths, err := filepath.Glob(pattern)
	if err != nil || len(paths) != 1 {
		return "", errors.New("the expected Codex conversation does not have a unique rollout in this account")
	}
	path := paths[0]
	head, ok := readCodexRolloutHead(path)
	meta := readCodexRolloutThreadMeta(path)
	if !ok || head.ID != nativeID || canonicalDir(head.Cwd) != canonicalDir(i.EffectiveWorkingDir()) ||
		!meta.valid || head.Subagent || codexNonUserThread(meta) || meta.Source == "exec" {
		return "", errors.New("the expected Codex rollout is not a resumable conversation in this working directory")
	}

	env := i.buildEnvSourceCommand() + exactArtifactGuard(path) + i.agentDeckEnvAssignments("codex") +
		"CODEX_HOME=" + shellescape.Quote(home) + " "
	flags := codexNoDaemonFlag(launcher) + i.resolveCodexYoloFlag() + i.resolveCodexSandboxFlag(launcher) + i.resolveCodexModelFlag() + i.resolveCodexReasoningEffortFlag() +
		i.codexIdentityFlag(home, i.EffectiveWorkingDir())
	return env + shellescape.Quote(launcher) + flags + " resume " + shellescape.Quote(nativeID), nil
}

func exactArtifactGuard(path string) string {
	quoted := shellescape.Quote(path)
	return "{ [ -f " + quoted + " ] && [ -s " + quoted + " ]; } && "
}
