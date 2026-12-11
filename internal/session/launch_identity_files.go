package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// ConfigFileIdentity is the part of a launch identity of tool on config
// dir dir that the files in and around it give (NewSessionLaunchIdentity):
// what an identity recorded without LaunchConfigFiles lacks.
func ConfigFileIdentity(tool, dir string) map[string]string {
	out := map[string]string{}
	switch {
	case IsClaudeCompatible(tool):
		addClaudeLoginIdentity(out, tool, dir)
	case IsCodexCompatible(tool):
		addCodexHomeIdentity(out, dir)
	}
	return out
}

// codexHomeDir is the Codex home a session runs in: the configured one, or
// Codex's own default.
func codexHomeDir(home string) string {
	if home != "" {
		return home
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".codex")
	}
	return ""
}

// claudeStateFiles are the files where Claude keeps the login of a config
// dir, as the login probe reads them: .claude.json inside it, and for the
// default ~/.claude (or none) ~/.claude.json, where Claude keeps it then.
func claudeStateFiles(dir string) []string {
	home, err := os.UserHomeDir()
	switch {
	case err != nil && dir == "":
		return nil
	case err != nil:
		return []string{filepath.Join(dir, ".claude.json")}
	case dir == "":
		return []string{filepath.Join(home, ".claude.json")}
	case filepath.Clean(dir) == filepath.Join(home, ".claude"):
		return []string{filepath.Join(dir, ".claude.json"), filepath.Join(home, ".claude.json")}
	}
	return []string{filepath.Join(dir, ".claude.json")}
}

// readTOMLObject reads a TOML file through a link, as the agent does.
func readTOMLObject(path string) (map[string]any, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- a config file of the user's agent
	if err != nil {
		return nil, err
	}
	raw := map[string]any{}
	if err := toml.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// digest names a value without giving it away.
func digest(v string) string {
	sum := sha256.Sum256([]byte(v))
	return "sha256:" + hex.EncodeToString(sum[:6])
}

// readJSONObject reads a JSON object; ok is false when the file is not
// there. A file that cannot be read or parsed is an error once a second
// and a third read agree: a running agent may be rewriting it.
func readJSONObject(path string) (map[string]any, bool, error) {
	var err error
	for try := range 3 {
		if try > 0 {
			time.Sleep(20 * time.Millisecond)
		}
		var b []byte
		b, err = os.ReadFile(path) // #nosec G304 -- a config file of the user's agent
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			continue
		}
		var m map[string]any
		if err = json.Unmarshal(b, &m); err == nil {
			return m, true, nil
		}
	}
	return nil, true, err
}

// providerShape is a Codex provider definition with its credentials (a
// header's or a query parameter's value, a token, a key) replaced by
// their digests: another credential may be another account.
func providerShape(v any, parent string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(m))
	for k, x := range m {
		lk := strings.ToLower(k)
		switch {
		case parent == "http_headers" || parent == "query_params",
			strings.Contains(lk, "token"), strings.Contains(lk, "secret"), strings.Contains(lk, "password"),
			strings.Contains(lk, "bearer"), lk == "api_key" || lk == "apikey" || lk == "authorization":
			out[k] = digest(fmt.Sprint(x))
		default:
			out[k] = providerShape(x, lk)
		}
	}
	return out
}

func stringAt(m map[string]any, keys ...string) string {
	var v any = m
	for _, k := range keys {
		mm, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = mm[k]
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// addCodexHomeIdentity records what in a Codex home picks the provider and
// the account: config.toml's model_provider (its active profile's
// included), that provider's definition, the login methods it forces, and
// the login in auth.json (by kind and account, never a token or a key).
func addCodexHomeIdentity(out map[string]string, home string) {
	home = codexHomeDir(home)
	if home == "" {
		return
	}
	config := filepath.Join(home, "config.toml")
	raw, err := readTOMLObject(config)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		out["config.toml in "+home] = "unreadable"
	default:
		at := " in " + config
		provider, profile := stringAt(raw, "model_provider"), stringAt(raw, "profile")
		if profile != "" {
			out["profile"+at] = profile
			if p := stringAt(raw, "profiles", profile, "model_provider"); p != "" {
				provider = p
			}
		}
		if provider != "" {
			out["model_provider"+at] = provider
			defs, _ := raw["model_providers"].(map[string]any)
			if def, ok := defs[provider]; ok {
				b, _ := json.Marshal(providerShape(def, ""))
				out["model_providers."+provider+at] = digest(string(b))
			}
		}
		for _, k := range []string{"forced_login_method", "forced_chatgpt_workspace_id", "preferred_auth_method", "cli_auth_credentials_store", "chatgpt_base_url"} {
			if v := stringAt(raw, k); v != "" {
				if strings.Contains(v, "://") || strings.HasSuffix(k, "_id") {
					v = digest(v)
				}
				out[k+at] = v
			}
		}
	}
	auth := filepath.Join(home, "auth.json")
	m, ok, err := readJSONObject(auth)
	switch {
	case !ok:
	case err != nil:
		out["login in "+auth] = "unreadable"
	default:
		var login []string
		if stringAt(m, "OPENAI_API_KEY") != "" {
			login = append(login, "api key")
		}
		if _, ok := m["tokens"].(map[string]any); ok {
			login = append(login, "chatgpt")
		}
		if mode := stringAt(m, "auth_mode"); mode != "" {
			login = append(login, mode)
		}
		out["login in "+auth] = strings.Join(login, ", ")
		if id := stringAt(m, "tokens", "account_id"); id != "" {
			out["account in "+auth] = digest(id)
		}
	}
}

// addClaudeLoginIdentity records what picks the provider and the account
// of a Claude session on config dir dir besides the env layers, as the
// login probe sees it: the login .claude.json records (by account and
// organization, never a key) and its key helper, whether a credentials
// file is there, and the managed settings' env, key helper and forced
// login.
func addClaudeLoginIdentity(out map[string]string, tool, dir string) {
	for _, state := range claudeStateFiles(dir) {
		m, ok, err := readJSONObject(state)
		switch {
		case !ok:
		case err != nil:
			out["account in "+state] = "unreadable"
		default:
			account := stringAt(m, "oauthAccount", "accountUuid") + "/" + stringAt(m, "oauthAccount", "organizationUuid")
			if stringAt(m, "primaryApiKey") != "" {
				account += "/api key"
			}
			if account != "/" {
				out["account in "+state] = digest(account)
			}
			if h := stringAt(m, "apiKeyHelper"); h != "" {
				out["apiKeyHelper in "+state] = digest(h)
			}
		}
	}
	// The credentials file counts by being there: its tokens refresh by
	// themselves, and the account they are of is in .claude.json.
	if dir != "" {
		creds := filepath.Join(dir, credentialsFileName)
		if st, err := os.Stat(creds); err == nil && st.Size() > 0 {
			out["login in "+creds] = "set"
		}
	}
	// Claude reads its managed settings whatever its flags: --restricted
	// ignores the user's, the project's and the local settings, not these.
	managed := claudeManagedSettingsPath
	m, ok, err := readJSONObject(managed)
	switch {
	case !ok:
	case err != nil:
		out["managed settings "+managed] = "unreadable"
	default:
		if env, ok := m["env"].(map[string]any); ok {
			vars := map[string]string{}
			for k, v := range env {
				if s, ok := v.(string); ok {
					vars[k] = s
				}
			}
			addEnvMapIdentity(out, tool, managed, vars)
		}
		if h := stringAt(m, "apiKeyHelper"); h != "" {
			out["apiKeyHelper in "+managed] = digest(h)
		}
		for _, k := range []string{"forceLoginMethod", "forceLoginOrgUUID"} {
			if v := stringAt(m, k); v != "" {
				if k == "forceLoginOrgUUID" {
					v = digest(v)
				}
				out[k+" in "+managed] = v
			}
		}
	}
}
