package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A tmux server that already holds an API key or a provider switch in its
// global environment hands it to every new pane. A read-only session's
// spawn command drops what it inherits that way, before the configured
// env layers, so a key the configuration sets for it still arrives.
func TestBuildEnvSourceCommand_ReadOnlyDropsInheritedCredentials(t *testing.T) {
	home := withIsolatedHomeAndConfig(t, "")
	envFile := filepath.Join(home, "claude.env")
	if err := os.WriteFile(envFile, []byte("export ANTHROPIC_API_KEY=configured\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeUserConfigForTest(t, home, "[claude]\nenv_file = \""+envFile+"\"\n")

	readOnlyClaude := NewInstanceWithGroupAndTool("ro-claude", t.TempDir(), "work", "claude")
	if err := readOnlyClaude.SetClaudeOptions(&ClaudeOptions{Restricted: true}); err != nil {
		t.Fatal(err)
	}
	readOnlyCodex := NewInstanceWithGroupAndTool("ro-codex", t.TempDir(), "work", "codex")
	if err := readOnlyCodex.SetCodexOptions(&CodexOptions{Sandbox: "workspace-write"}); err != nil {
		t.Fatal(err)
	}
	plainClaude := NewInstanceWithGroupAndTool("rw-claude", t.TempDir(), "work", "claude")

	inherited := []string{"ANTHROPIC_AUTH_TOKEN=inherited", "CLAUDE_CODE_USE_BEDROCK=1", "OPENAI_API_KEY=inherited", "CODEX_API_KEY=inherited"}
	for _, c := range []struct {
		inst *Instance
		gone []string
		kept []string
	}{
		{readOnlyClaude, []string{"ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK"}, []string{"ANTHROPIC_API_KEY=configured"}},
		{readOnlyCodex, []string{"OPENAI_API_KEY", "CODEX_API_KEY"}, nil},
		{plainClaude, nil, []string{"ANTHROPIC_AUTH_TOKEN=inherited", "ANTHROPIC_API_KEY=configured"}},
	} {
		env := spawnEnv(t, c.inst, inherited)
		for _, name := range c.gone {
			if _, ok := env[name]; ok {
				t.Errorf("%s: %s reached the pane from the tmux server's environment", c.inst.Title, name)
			}
		}
		for _, kv := range c.kept {
			name, want, _ := strings.Cut(kv, "=")
			if got, ok := env[name]; !ok || got != want {
				t.Errorf("%s: %s = %q (set %v), want %q", c.inst.Title, name, got, ok, want)
			}
		}
	}
}

// spawnEnv runs inst's spawn prelude in bash with inherited as the pane's
// environment and returns what the tool would start with.
func spawnEnv(t *testing.T, inst *Instance, inherited []string) map[string]string {
	t.Helper()
	prelude := inst.buildEnvSourceCommand()
	cmd := exec.Command("bash", "-c", prelude+"env")
	cmd.Env = append([]string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH")}, inherited...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: prelude %q: %v\n%s", inst.Title, prelude, err, out)
	}
	env := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			env[name] = value
		}
	}
	return env
}
