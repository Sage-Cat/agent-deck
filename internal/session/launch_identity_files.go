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
	"slices"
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
		addClaudeLoginIdentity(out, launchVars(tool, ""), dir)
	case IsCodexCompatible(tool):
		addCodexHomeIdentity(out, launchVars(tool, dir), dir)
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

// codexProvider is the provider a Codex config.toml picks, its active
// profile's first, with that provider's definition, nil when it has none.
func codexProvider(raw map[string]any) (provider string, def map[string]any) {
	provider = stringAt(raw, "model_provider")
	if profile := stringAt(raw, "profile"); profile != "" {
		if p := stringAt(raw, "profiles", profile, "model_provider"); p != "" {
			provider = p
		}
	}
	defs, _ := raw["model_providers"].(map[string]any)
	def, _ = defs[provider].(map[string]any)
	return provider, def
}

// codexProviderVars are the environment variables the provider of a Codex
// home takes its API key (env_key) and its headers (env_http_headers) from.
func codexProviderVars(home string) []string {
	if home = codexHomeDir(home); home == "" {
		return nil
	}
	raw, err := readTOMLObject(filepath.Join(home, "config.toml"))
	if err != nil {
		return nil // recorded as unreadable by addCodexHomeIdentity
	}
	_, def := codexProvider(raw)
	var out []string
	if k := stringAt(def, "env_key"); k != "" {
		out = append(out, k)
	}
	headers, _ := def["env_http_headers"].(map[string]any)
	for name := range headers {
		if k := stringAt(headers, name); k != "" {
			out = append(out, k)
		}
	}
	return out
}

// codexLoginKeys are the fields of Codex's auth.json that hold a
// credential Codex does not refresh itself.
var codexLoginKeys = []string{"OPENAI_API_KEY", "personal_access_token", "bedrock_api_key", "bedrock_access_keys"}

// LaunchKeySettings are the settings of identity id of a tool session that
// one marked LaunchRecordedNoKeys lacks even when they were set: the keys
// in a login file, the variables of the Codex home's .env, Codex's own key
// variables and those its provider names.
func LaunchKeySettings(tool string, id map[string]string) []string {
	vars := launchVars(tool, id[LaunchConfigDir])
	before := toolLaunchVars(tool)
	delete(before, "CODEX_API_KEY")
	delete(before, "CODEX_ACCESS_TOKEN")
	var out []string
	for k := range id {
		name, layer, ok := strings.Cut(k, " in ")
		_, isVar := vars[name]
		_, wasVar := before[name]
		switch {
		case !ok:
		case isVar && !wasVar, strings.HasSuffix(layer, codexDotenvLayer),
			name == "primaryApiKey",
			slices.Contains(codexLoginKeys, name) && filepath.Base(layer) == "auth.json":
			out = append(out, k)
		}
	}
	return out
}

// codexDotenvLayer ends the name of a setting from the .env of a Codex home.
const codexDotenvLayer = "(Codex home)"

// addCodexHomeIdentity records what in a Codex home picks the provider and
// the account: config.toml's model_provider (its active profile's
// included), that provider's definition, the login methods it forces, the
// login in auth.json (by kind and account, an API key by its digest, a
// refreshing token never) and the account variables (vars) of the .env
// Codex loads from its home.
func addCodexHomeIdentity(out map[string]string, vars map[string]bool, home string) {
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
		if profile := stringAt(raw, "profile"); profile != "" {
			out["profile"+at] = profile
		}
		if provider, def := codexProvider(raw); provider != "" {
			out["model_provider"+at] = provider
			if def != nil {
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
		for _, k := range codexLoginKeys {
			switch v := m[k].(type) {
			case nil:
			case string:
				if strings.TrimSpace(v) != "" {
					out[k+" in "+auth] = digest(v)
				}
			default:
				b, _ := json.Marshal(v)
				out[k+" in "+auth] = digest(string(b))
			}
		}
	}
	// Codex ignores its own CODEX_ variables in that file.
	dotenv := map[string]bool{}
	for k, credential := range vars {
		if !strings.HasPrefix(k, "CODEX_") && k != "AGENTDECK_ACCOUNT" {
			dotenv[k] = credential
		}
	}
	addEnvFileIdentity(out, dotenv, strings.Trim(codexDotenvLayer, "()"), filepath.Join(home, ".env"))
}

// addClaudeLoginIdentity records what picks the provider and the account
// of a Claude session on config dir dir besides the env layers, as the
// login probe sees it: the login .claude.json records (by account and
// organization, an API key by its digest) and its key helper, whether a
// credentials file is there, and the managed settings' env (vars), key
// helper and forced login.
func addClaudeLoginIdentity(out map[string]string, vars map[string]bool, dir string) {
	for _, state := range claudeStateFiles(dir) {
		m, ok, err := readJSONObject(state)
		switch {
		case !ok:
		case err != nil:
			out["account in "+state] = "unreadable"
		default:
			account := stringAt(m, "oauthAccount", "accountUuid") + "/" + stringAt(m, "oauthAccount", "organizationUuid")
			if key := stringAt(m, "primaryApiKey"); key != "" {
				account += "/api key"
				out["primaryApiKey in "+state] = digest(key)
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
			set := map[string]string{}
			for k, v := range env {
				if s, ok := v.(string); ok {
					set[k] = s
				}
			}
			addEnvMapIdentity(out, vars, managed, set)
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
