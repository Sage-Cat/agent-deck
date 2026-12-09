package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestPreAcceptCodexWorkspaceTrust_SeedsHostConfig(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	// An install from before the FX-8 safe defaults (auto_trust_folders on);
	// the new-install side is in folder_trust_policy_test.go.
	defer SetInstallKindForTest(InstallKindExisting)()
	codexHome := filepath.Join(tmpHome, ".codex")
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatalf("mkdir codex home: %v", err)
	}
	projectDir := filepath.Join(tmpHome, "my-repo")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	inst := NewInstance("codex-trust", projectDir)
	inst.Tool = "codex"
	inst.Command = "codex"

	inst.preAcceptCodexWorkspaceTrust()

	configPath := GetCodexConfigPath(codexHome)
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read %s: %v", configPath, err)
	}
	cfg := map[string]any{}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	projects, ok := cfg["projects"].(map[string]any)
	if !ok {
		t.Fatalf("projects key missing or wrong type: %T", cfg["projects"])
	}
	absProject, err := filepath.Abs(projectDir)
	if err != nil {
		t.Fatalf("abs project: %v", err)
	}
	entry, ok := projects[absProject].(map[string]any)
	if !ok {
		t.Fatalf("no trust entry for project dir %q in %s", absProject, configPath)
	}
	if entry["trust_level"] != codexTrustLevelTrusted {
		t.Fatalf("trust_level = %v, want %s", entry["trust_level"], codexTrustLevelTrusted)
	}
}

func TestPreAcceptCodexWorkspaceTrust_SkipsSandbox(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	projectDir := filepath.Join(tmpHome, "sandbox-repo")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	inst := NewInstance("codex-sandbox", projectDir)
	inst.Tool = "codex"
	inst.Command = "codex"
	inst.Sandbox = &SandboxConfig{Enabled: true, Image: "example/sandbox:latest"}

	inst.preAcceptCodexWorkspaceTrust()

	configPath := GetCodexConfigPath(filepath.Join(tmpHome, ".codex"))
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("sandbox preAccept should not write host config, stat err=%v", err)
	}
}

// Both spawn paths seed Codex workspace trust before they build the command.
// StartWithMessage is the one launch -m and workflows use; without the seed a
// Codex session stops on the trust dialog and its prompt, which rides the
// command line, waits in the composer for a keypress.
func TestCodexWorkspaceTrustSeededOnEverySpawnPath(t *testing.T) {
	for _, fn := range []string{"Start", "StartWithMessage"} {
		body := extractFuncBodyInstance(fn)
		if body == "" {
			t.Fatalf("%s body not found", fn)
		}
		seed := strings.Index(body, "i.preAcceptCodexWorkspaceTrust()")
		build := strings.Index(body, "i.buildCodexCommand")
		if seed < 0 {
			t.Errorf("%s does not seed Codex workspace trust", fn)
			continue
		}
		if build >= 0 && seed > build {
			t.Errorf("%s seeds Codex workspace trust after building the command", fn)
		}
	}
}
