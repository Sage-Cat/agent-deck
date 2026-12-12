package workflow

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func codexProviderConfig(provider string) string {
	return fmt.Sprintf("model_provider = %q\n[model_providers.fixture_a]\nname = \"A\"\nbase_url = \"https://a.example.invalid/v1\"\n"+
		"[model_providers.fixture_b]\nname = \"B\"\nbase_url = \"https://b.example.invalid/v1\"\n", provider)
}

// A provider changed inside the Codex home after creation stops the Codex
// step before it starts, naming the setting, and a retry while it stays
// changed starts nothing; put back, the retry runs.
func TestResearch_ChangingProviderInPlaceBlocksDispatch(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[1:] // the code job, a Codex role
	isolateLaunchConfig(t)
	codexHome := t.TempDir()
	writeClaudeConfig(t, fmt.Sprintf("[codex]\nconfig_dir = %q\n", codexHome))
	config := filepath.Join(codexHome, "config.toml")
	writeT(t, config, codexProviderConfig("fixture_a"))
	w := h.createResearch(nil)
	writeT(t, config, codexProviderConfig("fixture_b"))
	codexLaunches := func() int {
		n := 0
		for _, l := range h.f.launches {
			if l.Tool == "codex" {
				n++
			}
		}
		return n
	}
	w = h.run(w.ID, 70)
	if n := codexLaunches(); n != 0 {
		t.Fatalf("provider changed in the configured Codex home, but %d Codex steps were dispatched (state %s)", n, w.State)
	}
	blocked := func() *Attempt {
		for _, a := range h.attempts(w.ID) {
			if a.ExecState == ExecBlocked {
				return a
			}
		}
		return nil
	}
	if b := blocked(); w.State != StateBlocked || b == nil || b.Assignment.Tool != "codex" || !strings.Contains(b.Reason, "model_provider") ||
		!strings.Contains(b.Reason, "fixture_b") {
		t.Fatalf("state %s, blocked %+v", w.State, b)
	}
	// Retry with the provider still changed: blocked again, nothing runs.
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if w = h.run(w.ID, 30); w.State != StateBlocked || codexLaunches() != 0 {
		t.Fatalf("a retry under the changed provider: state %s, %d Codex launches", w.State, codexLaunches())
	}
	writeT(t, config, codexProviderConfig("fixture_a"))
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if w = h.run(w.ID, 100); w.State != StateReady || codexLaunches() == 0 {
		t.Fatalf("put back: state %s: %s, %d Codex launches", w.State, w.Reason, codexLaunches())
	}
}

// The lead's next step runs in its existing session: a login to another
// account in the config dir it runs on stops that step before it is sent;
// put back, the retry sends it.
func TestResearch_ALoginToAnotherAccountStopsTheLeadsNextStep(t *testing.T) {
	h, crew := newResearchHarness(t)
	crew.jobs = crew.jobs[1:] // only Codex researchers: the lead is the only Claude session before the synthesis
	isolateLaunchConfig(t)
	claudeDir := t.TempDir()
	writeClaudeConfig(t, fmt.Sprintf("[claude]\nconfig_dir = %q\n", claudeDir))
	login := func(account string) {
		writeT(t, filepath.Join(claudeDir, ".claude.json"), `{"oauthAccount": {"accountUuid": "`+account+`", "organizationUuid": "org"}}`)
	}
	login("first")
	h.f.agent = func(f *fakeSessions, s *fakeSession) {
		crew.act(f, s)
		if a := attemptForSession(t, h.c, s); a.Role == RoleLead && a.Phase == PhasePlan {
			login("second")
		}
	}
	w := h.createResearch(nil)
	w = h.run(w.ID, 60)
	atts := h.attempts(w.ID)
	last := atts[len(atts)-1]
	if w.State != StateBlocked || last.Role != RoleLead || last.Phase != PhaseDirect || !strings.Contains(last.Reason, ".claude.json") {
		t.Fatalf("state %s, last step %s %s %s: %q", w.State, last.ID, last.Role, last.Phase, last.Reason)
	}
	claude := 0
	for _, l := range h.f.launches {
		if l.Tool == "claude" {
			claude++
		}
	}
	if claude != 1 {
		t.Fatalf("%d Claude launches, want only the lead's", claude)
	}
	login("first")
	if _, err := h.c.Retry(context.Background(), w.ID, RetryOptions{}); err != nil {
		t.Fatal(err)
	}
	if w = h.run(w.ID, 100); w.State != StateReady {
		t.Fatalf("put back: %s: %s", w.State, w.Reason)
	}
}

// A workflow stored before the config files counted has none of their
// keys and no mark: they are not compared, so its next step does not
// block on a change nobody made; one stored with them is held to them.
func TestResearch_LaunchIdentityStoredBeforeTheConfigFilesCounted(t *testing.T) {
	isolateLaunchConfig(t)
	codexHome := t.TempDir()
	writeClaudeConfig(t, fmt.Sprintf("[codex]\nconfig_dir = %q\n", codexHome))
	config := filepath.Join(codexHome, "config.toml")
	writeT(t, config, codexProviderConfig("fixture_a"))
	now := session.NewSessionLaunchIdentity("codex", "", "research")
	if now[session.LaunchConfigFiles] == "" {
		t.Fatalf("no mark: %v", now)
	}
	old := map[string]string{}
	files := session.ConfigFileIdentity("codex", now[session.LaunchConfigDir])
	for k, v := range now {
		if _, ok := files[k]; !ok && k != session.LaunchConfigFiles {
			old[k] = v
		}
	}
	if len(files) == 0 || len(old) == len(now)-1 {
		t.Fatalf("fixture: no config file keys in %v", now)
	}
	key := accountKey("codex", "")
	if why := launchMoved(map[string]map[string]string{key: old}, "codex", "", "research"); why != "" {
		t.Fatalf("an identity stored before the config files counted blocks: %s", why)
	}
	writeT(t, config, codexProviderConfig("fixture_b"))
	if why := launchMoved(map[string]map[string]string{key: old}, "codex", "", "research"); why != "" {
		t.Errorf("the config files were compared for an identity that has none: %s", why)
	}
	if why := launchMoved(map[string]map[string]string{key: now}, "codex", "", "research"); !strings.Contains(why, "model_provider") {
		t.Errorf("a stored identity with the config files missed the provider change: %q", why)
	}
}

// An identity recorded before credentials counted by their value holds a
// credential as "set" and lacks the command's own assignments: neither
// stops a step, and a variable added since still does.
func TestResearch_AnIdentityWithCredentialsAsSetStillRuns(t *testing.T) {
	isolateLaunchConfig(t)
	env := filepath.Join(t.TempDir(), "claude.env")
	writeT(t, env, "ANTHROPIC_API_KEY=sk-test-1\n")
	writeClaudeConfig(t, fmt.Sprintf("[claude]\nenv_file = %q\n[codex]\ncommand = \"OPENAI_API_KEY=sk-test-2 codex\"\n", env))
	for _, tool := range []string{"claude", "codex"} {
		now := session.NewSessionLaunchIdentity(tool, "", "research")
		old, older := map[string]string{}, 0
		for k, v := range now {
			switch {
			case strings.HasSuffix(k, " in the command"):
				older++
			case strings.HasPrefix(k, "ANTHROPIC_API_KEY in"):
				old[k] = "set"
				older++
			default:
				old[k] = v
			}
		}
		old[session.LaunchConfigFiles] = "recorded"
		if older == 0 {
			t.Fatalf("fixture: nothing in the %s identity %v was recorded otherwise before", tool, now)
		}
		key := accountKey(tool, "")
		if why := launchMoved(map[string]map[string]string{key: old}, tool, "", "research"); why != "" {
			t.Errorf("%s: an identity recorded with credentials as set blocks: %s", tool, why)
		}
	}
	writeT(t, env, "ANTHROPIC_API_KEY=sk-test-1\nCLAUDE_CODE_USE_BEDROCK=1\n")
	now := session.NewSessionLaunchIdentity("claude", "", "research")
	old := map[string]string{session.LaunchConfigFiles: "recorded"}
	for k, v := range now {
		if !strings.HasPrefix(k, "CLAUDE_CODE_USE_BEDROCK") && k != session.LaunchConfigFiles {
			old[k] = v
		}
	}
	if why := launchMoved(map[string]map[string]string{accountKey("claude", ""): old}, "claude", "", "research"); !strings.Contains(why, "CLAUDE_CODE_USE_BEDROCK") {
		t.Errorf("a variable added since an older record was not seen: %q", why)
	}
}

// An identity recorded before the API keys in a login file and the
// variables a provider names counted lacks them although they were set:
// that stops no step, and what it did record is still held to.
func TestResearch_AnIdentityWithoutTheKeysStillRuns(t *testing.T) {
	isolateLaunchConfig(t)
	tmp := t.TempDir()
	home, claude, env := filepath.Join(tmp, "codex"), filepath.Join(tmp, "claude"), filepath.Join(tmp, "codex.env")
	login := func(account string) {
		writeT(t, filepath.Join(home, "auth.json"), `{"OPENAI_API_KEY": "sk-test-1", "tokens": {"account_id": "`+account+`"}}`)
		writeT(t, filepath.Join(claude, ".claude.json"), `{"primaryApiKey": "sk-test-2", "oauthAccount": {"accountUuid": "`+account+`"}}`)
	}
	login("first")
	writeT(t, filepath.Join(home, "config.toml"), codexKeyProvider)
	writeT(t, filepath.Join(home, ".env"), "OPENAI_API_KEY=sk-test-3\n")
	writeT(t, env, "GATEWAY_KEY=sk-test-4\nCODEX_API_KEY=sk-test-5\nOPENAI_API_KEY=sk-test-6\n")
	writeClaudeConfig(t, fmt.Sprintf("[claude]\nconfig_dir = %q\n[codex]\nconfig_dir = %q\nenv_file = %q\n", claude, home, env))
	for tool, keys := range map[string]int{"codex": 4, "claude": 1} {
		login("first")
		old := session.NewSessionLaunchIdentity(tool, "", "research")
		unrecorded := session.LaunchKeySettings(tool, old)
		if len(unrecorded) != keys {
			t.Fatalf("%s: settings not recorded before: %v, want %d", tool, unrecorded, keys)
		}
		for _, k := range unrecorded {
			delete(old, k)
		}
		old[session.LaunchConfigFiles] = session.LaunchRecordedNoKeys
		recorded := map[string]map[string]string{accountKey(tool, ""): old}
		if why := launchMoved(recorded, tool, "", "research"); why != "" {
			t.Errorf("%s: an identity recorded without the keys blocks: %s", tool, why)
		}
		login("second")
		if why := launchMoved(recorded, tool, "", "research"); !strings.Contains(why, "account in") {
			t.Errorf("%s: another account was not seen: %q", tool, why)
		}
	}
}
