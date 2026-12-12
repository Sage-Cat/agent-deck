package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/BurntSushi/toml"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

// codexNetworkKey is the Codex setting that lets the workspace-write
// sandbox reach the network.
const codexNetworkKey = "sandbox_workspace_write.network_access"

// resolveCodexSandboxFlag returns the flags of the session's own sandbox
// (CodexOptions.Sandbox, or the Profile in its place), or "" when it has
// none or runs with --yolo. Without a profile it opens the network only
// when no Codex configuration the command reads decides that itself
// (codexNetworkConfigured).
func (i *Instance) resolveCodexSandboxFlag(command string) string {
	opts := i.GetCodexOptions()
	if opts == nil || opts.Sandbox == "" {
		return ""
	}
	yolo := i.resolveCodexYoloFlag() != ""
	var args []string
	if opts.Profile != nil && !yolo {
		dir := i.EffectiveWorkingDir()
		if err := os.MkdirAll(codexTempDir(dir), 0o700); err != nil {
			sessionLog.Warn("codex_profile_tmp_mkdir_failed", slog.String("error", err.Error()))
		}
		args = []string{"--ask-for-approval", "never"}
		for _, c := range i.codexProfileConfig(opts.Profile, command, dir) {
			args = append(args, "--config", c)
		}
	} else {
		args = opts.sandboxArgs(yolo, !codexNetworkConfigured(i.codexHomeForCommand(command), i.EffectiveWorkingDir(), command))
	}
	var out string
	for _, a := range args {
		out += " " + shellescape.Quote(a)
	}
	return out
}

// codexNetworkConfigured reports whether the user decides the network
// access of Codex's workspace-write sandbox: the command sets it, or
// config.toml under home or the project's .codex/config.toml sets it, at
// the top or in a profile. A config that cannot be read counts as one that
// does, so a session never opens a network the user may have closed.
func codexNetworkConfigured(home, workdir, command string) bool {
	if strings.Contains(command, "sandbox_workspace_write") {
		return true
	}
	var layers []string
	if home != "" {
		layers = append(layers, filepath.Join(home, "config.toml"))
	}
	if workdir != "" {
		layers = append(layers, filepath.Join(workdir, ".codex", "config.toml"))
	}
	for _, path := range layers {
		raw, err := readCodexConfigRaw(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || setsCodexNetwork(raw) {
			return true
		}
		profiles, _ := raw["profiles"].(map[string]any)
		for _, p := range profiles {
			if m, ok := p.(map[string]any); ok && setsCodexNetwork(m) {
				return true
			}
		}
	}
	return false
}

// codexSandboxProbeTimeout bounds CodexSandboxProblem's run of codex.
const codexSandboxProbeTimeout = 15 * time.Second

// codexProbeWaitDelay bounds the wait for a killed probe's output.
const codexProbeWaitDelay = 100 * time.Millisecond

// CodexSandboxProblem says why Codex cannot start its sandbox for a session
// of inst in dir, or "" when it can. With a profile it also says when Codex
// would not keep to it (codexProfileProblem). Without one it runs nothing
// but true in the workspace-write sandbox: a host that denies bubblewrap
// its user namespace (Ubuntu's AppArmor does by default) fails every
// command of such a session. Anything else that goes wrong then is not the
// sandbox's answer and reads as "": the session itself shows it.
func CodexSandboxProblem(ctx context.Context, inst *Instance, profile *CodexProfile, dir string) string {
	if profile != nil {
		return codexProfileProblem(ctx, inst, profile, dir)
	}
	command := inst.resolveCodexCommand(inst.Command)
	args := []string{"sandbox", "-c", "sandbox_mode=" + CodexSandboxWorkspaceWrite}
	if !codexNetworkConfigured(inst.codexHomeForCommand(command), dir, command) {
		args = append(args, "-c", codexNetworkKey+"=true")
	}
	ctx, cancel := context.WithTimeout(ctx, codexSandboxProbeTimeout)
	defer cancel()
	// #nosec G204 -- the binary is the codex command the user configured.
	cmd := exec.CommandContext(ctx, probeBinaryFromCommand(command, "codex"), append(args, "--", "true")...)
	cmd.Dir = dir
	cmd.Env = childenv.ForLaunch("")
	if home := inst.codexHomeToExport(); home != "" {
		cmd.Env = append(cmd.Env, "CODEX_HOME="+home)
	}
	cmd.Env = append(cmd.Env, probeEnvFromCommand(command)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = codexProbeWaitDelay
	if cmd.Run() == nil {
		return ""
	}
	for _, line := range strings.Split(stderr.String(), "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "bwrap: ") {
			return line
		}
	}
	return ""
}

func setsCodexNetwork(layer map[string]any) bool {
	if _, ok := layer[codexNetworkKey]; ok { // a dotted key written quoted
		return true
	}
	t, ok := layer["sandbox_workspace_write"].(map[string]any)
	if !ok {
		return false
	}
	_, ok = t["network_access"]
	return ok
}

// readCodexConfigRaw parses one Codex config file, read within its own
// directory (the traversal-safe sink codexConfigReadWithinRoot uses).
func readCodexConfigRaw(path string) (map[string]any, error) {
	dir, name := filepath.Split(filepath.Clean(path))
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	f, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	raw := map[string]any{}
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}
