package session

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"al.essio.dev/pkg/shellescape"
	"github.com/BurntSushi/toml"
)

// codexNetworkKey is the Codex setting that lets the workspace-write
// sandbox reach the network.
const codexNetworkKey = "sandbox_workspace_write.network_access"

// resolveCodexSandboxFlag returns the flags of the session's own sandbox
// (CodexOptions.Sandbox), or "" when it has none or runs with --yolo. It
// opens the network only when no Codex configuration the command reads
// decides that itself (codexNetworkConfigured).
func (i *Instance) resolveCodexSandboxFlag(command string) string {
	opts := i.GetCodexOptions()
	if opts == nil || opts.Sandbox == "" {
		return ""
	}
	network := !codexNetworkConfigured(i.codexHomeForCommand(command), i.EffectiveWorkingDir(), command)
	var out string
	for _, a := range opts.sandboxArgs(i.resolveCodexYoloFlag() != "", network) {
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
