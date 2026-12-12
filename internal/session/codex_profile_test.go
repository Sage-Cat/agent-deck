package session

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// parseCodexSettings reads key=value settings the way Codex reads -c.
func parseCodexSettings(t *testing.T, settings []string) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := toml.Unmarshal([]byte(strings.Join(settings, "\n")), &out); err != nil {
		t.Fatalf("settings %q: %v", settings, err)
	}
	return out
}

func tomlAt(t *testing.T, v any, keys ...string) any {
	t.Helper()
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("no table at %v", keys)
		}
		v = m[k]
	}
	return v
}

// The profile lets commands read all but what it hides, write in the
// session's directory only and reach no network, and leaves the session no
// MCP server but its own.
func TestCodexProfile_Settings(t *testing.T) {
	p := &CodexProfile{Hide: []string{`/data/agent "deck"`}, Server: []string{"/bin/agent-deck", "workflow", "read-commands", "--spec", "/x y.json"}}
	got := parseCodexSettings(t, p.config("/data/agent/step", []string{"agentdeck", "mail", "odd.na me"}))
	fs := tomlAt(t, got, "permissions", "agentdeck_step", "filesystem")
	for path, want := range map[string]string{":root": "read", `/data/agent "deck"`: "deny", "/data/agent/step": "write"} {
		if v := tomlAt(t, fs, path); v != want {
			t.Errorf("%s: %v, want %s", path, v, want)
		}
	}
	if got["default_permissions"] != "agentdeck_step" || tomlAt(t, got, "permissions", "agentdeck_step", "network", "enabled") != false ||
		tomlAt(t, got, "shell_environment_policy", "set", "TMPDIR") != "/data/agent/step/.tmp" {
		t.Errorf("settings %v", got)
	}
	for _, f := range []string{"plugins", "apps", "browser_use", "computer_use"} {
		if tomlAt(t, got, "features", f) != false {
			t.Errorf("the feature %s stays on", f)
		}
	}
	if tomlAt(t, got, "agents", "enabled") != false {
		t.Error("subagents stay on")
	}
	if out := fmt.Sprint(tomlAt(t, got, "features", "code_mode", "excluded_tool_namespaces")); out != "[codex_tui]" {
		t.Errorf("namespaces the model is not offered: %s", out)
	}
	for _, name := range []string{"mail", "odd.na me", "codex_tui"} {
		if tomlAt(t, got, "mcp_servers", name, "enabled") != false {
			t.Errorf("the server %s stays on", name)
		}
	}
	own := tomlAt(t, got, "mcp_servers", "agentdeck")
	if tomlAt(t, own, "command") != "/bin/agent-deck" || tomlAt(t, own, "required") != true || tomlAt(t, own, "default_tools_approval_mode") != "approve" {
		t.Errorf("its own server: %v", own)
	}
	if plain := parseCodexSettings(t, (&CodexProfile{}).config("/s", nil)); tomlAt(t, plain, "mcp_servers", "agentdeck") != nil {
		t.Errorf("a profile without servers: %v", plain["mcp_servers"])
	}
	if off := parseCodexSettings(t, (&CodexProfile{}).config("/s", []string{"agentdeck"})); tomlAt(t, off, "mcp_servers", "agentdeck", "enabled") != false {
		t.Error("a user's server of the same name stays on")
	}
}

// shortDir is a directory for sockets, whose paths have a limit, outside
// /tmp, which the rules hide whole.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "ad")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// With the network open, the sockets of services that run programs for the
// user are hidden; the name service and the SSH agent are not.
func TestServiceSocketRules(t *testing.T) {
	// access is what the rules give path: those of the nearest directory.
	access := func(rules map[string]string, path string) string {
		for ; ; path = filepath.Dir(path) {
			if rule, ok := rules[path]; ok || path == "/" {
				return rule
			}
		}
	}
	root := shortDir(t)
	old := runtimeRoot
	runtimeRoot = root
	t.Cleanup(func() { runtimeRoot = old })
	for _, d := range []string{"systemd/resolve", "systemd/private", "user/1000/keyring", "user/1000/bus", "user/1000/other-agent", "dbus"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("unix", filepath.Join(root, "docker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	writeFileT(t, filepath.Join(root, "motd"), "hello")
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(root, "user/1000/keyring/ssh"))
	t.Setenv("TMUX_TMPDIR", "")
	rules := ServiceSocketRules([]string{filepath.Join(root, "user/1000/other-agent")})
	for path, want := range map[string]string{
		"docker.sock": "deny", "dbus": "deny", "systemd/private": "deny", "user/1000/bus": "deny",
		"systemd/resolve": "write", "user/1000/keyring": "write", "user/1000/other-agent": "write", "motd": "",
	} {
		if got := access(rules, filepath.Join(root, path)); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	if rules["/tmp"] != "deny" {
		t.Errorf("/tmp, where tmux keeps its sockets: %q", rules["/tmp"])
	}
}

// An agent whose socket lies straight in the user's runtime directory does
// not open that directory.
func TestServiceSocketRules_AnAgentAmongOtherServices(t *testing.T) {
	root := shortDir(t)
	old, oldSockets := runtimeRoot, unixSockets
	runtimeRoot, unixSockets = root, filepath.Join(t.TempDir(), "unix")
	t.Cleanup(func() { runtimeRoot, unixSockets = old, oldSockets })
	user := filepath.Join(root, "user", "1000")
	if err := os.MkdirAll(filepath.Join(user, "systemd"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent", "bus"} {
		l, err := net.Listen("unix", filepath.Join(user, name))
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
	}
	home := shortDir(t)
	monitor, closed := filepath.Join(home, "vm", "qmp.sock"), filepath.Join(home, "closed.sock")
	writeFileT(t, monitor, "")
	writeFileT(t, closed, "")
	writeFileT(t, unixSockets, "Num       RefCount Protocol Flags    Type St Inode Path\n"+
		"0: 00000002 00000000 00010000 0001 01 1 "+monitor+"\n"+
		"0: 00000002 00000000 00010000 0001 01 2 "+filepath.Join(user, "agent")+"\n"+
		"0: 00000002 00000000 00010000 0001 01 3 @abstract\n"+
		"0: 00000002 00000000 00010000 0001 01 4 "+filepath.Join(home, "gone.sock")+"\n"+
		"0: 00000003 00000000 00000000 0001 03 5 "+closed+"\n")
	// A socket named through a link, as /var/run is, counts by its real path.
	link := filepath.Join(home, "var-run")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	linked, err := os.ReadFile(unixSockets)
	if err != nil {
		t.Fatal(err)
	}
	writeFileT(t, unixSockets, string(linked)+"0: 00000002 00000000 00010000 0001 01 6 "+filepath.Join(link, "user", "1000", "bus")+"\n")
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(user, "agent"))
	t.Setenv("XDG_RUNTIME_DIR", user)
	t.Setenv("TMUX_TMPDIR", "")
	rules := ServiceSocketRules(nil)
	for path, want := range map[string]string{user: "", filepath.Join(user, "bus"): "deny", filepath.Join(user, "systemd"): "deny",
		filepath.Join(user, "agent"): "", filepath.Dir(user): "", monitor: "deny", closed: "", filepath.Join(home, "gone.sock"): ""} {
		if rules[path] != want {
			t.Errorf("%s: %q, want %q", path, rules[path], want)
		}
	}
	for path := range rules {
		if strings.HasPrefix(path, link) {
			t.Errorf("a rule of a path through a link: %s", path)
		}
	}
	// An agent named by a link stays reachable where it listens.
	agent := filepath.Join(shortDir(t), "agent")
	if err := os.Symlink(monitor, agent); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_AUTH_SOCK", agent)
	if got := ServiceSocketRules(nil)[monitor]; got != "" {
		t.Errorf("the agent behind a link: %q", got)
	}
}

// The sandbox does not start with a rule for a path in a hidden directory,
// such as a socket on which the agent-deck daemon listens there.
func TestCodexFilesystemRules_NoneInsideAHiddenDirectory(t *testing.T) {
	home := shortDir(t)
	old := unixSockets
	unixSockets = filepath.Join(t.TempDir(), "unix")
	t.Cleanup(func() { unixSockets = old })
	step, sock, open := filepath.Join(home, "wf", "step"), filepath.Join(home, "wf", "run", "daemon.sock"), filepath.Join(home, "vm.sock")
	for _, f := range []string{filepath.Join(step, "x"), sock, open} {
		writeFileT(t, f, "")
	}
	writeFileT(t, unixSockets, "Num       RefCount Protocol Flags    Type St Inode Path\n"+
		"0: 00000002 00000000 00010000 0001 01 1 "+sock+"\n0: 00000002 00000000 00010000 0001 01 2 "+open+"\n")
	p := &CodexProfile{Hide: []string{filepath.Join(home, "wf"), filepath.Join(home, "wf", "plan"), filepath.Join(step, "secret")}, Network: true}
	rules, _ := tomlAt(t, parseCodexSettings(t, p.config(step, nil)), "permissions", codexProfileName, "filesystem").(map[string]any)
	for path, want := range map[string]any{filepath.Join(home, "wf"): "deny", filepath.Join(home, "wf", "plan"): nil, sock: nil, open: "deny",
		step: "write", filepath.Join(step, "secret"): "deny"} {
		if rules[path] != want {
			t.Errorf("%s: %v, want %v", path, rules[path], want)
		}
	}
}

// CODEX_HOME set only in an environment file is the home whose servers are
// switched off and which the launch probe asks.
func TestCodexProfile_AHomeFromAnEnvFile(t *testing.T) {
	home := withTempHome(t)
	t.Setenv("CODEX_HOME", "")
	other := filepath.Join(t.TempDir(), "other")
	writeFileT(t, filepath.Join(home, ".codex", "config.toml"), "[mcp_servers.here]\ncommand=\"a\"\n")
	writeFileT(t, filepath.Join(other, "config.toml"), "[mcp_servers.there]\ncommand=\"a\"\n")
	env := filepath.Join(t.TempDir(), "codex.env")
	writeFileT(t, env, "export CODEX_HOME="+other+"\n")
	if err := SaveUserConfig(&UserConfig{Codex: CodexSettings{EnvFile: env}}); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	inst := &Instance{ID: "e1", Title: "e", Tool: "codex", ProjectPath: t.TempDir()}
	got := strings.Join(inst.codexProfileConfig(&CodexProfile{}, "codex", inst.ProjectPath), " ")
	if LaunchedCodexHome(inst) != other || !strings.Contains(got, `"there"={enabled=false}`) || strings.Contains(got, `"here"`) {
		t.Errorf("home %s, settings %s", LaunchedCodexHome(inst), got)
	}
	if h := inst.launchedCodexHome("CODEX_HOME=/x codex"); h != "/x" {
		t.Errorf("the command's own home: %s", h)
	}
	// The file is shell, not a list of assignments.
	for _, text := range []string{"[ -d " + other + " ] && export CODEX_HOME=" + other, "export A=1 CODEX_HOME=" + other, "CODEX_HOME=" + other + "; export CODEX_HOME",
		"export CODEX_HOME=" + other + " # work", `BASE=` + filepath.Dir(other) + `; echo hi; export CODEX_HOME="${CODEX_HOME:-$BASE/other}"`} {
		writeFileT(t, env, text+"\n")
		if h := LaunchedCodexHome(inst); h != other {
			t.Errorf("%s: home %s", text, h)
		}
	}
	// One that only reads another file is noticed before the launch.
	nested := filepath.Join(t.TempDir(), "nested.env")
	writeFileT(t, nested, "export CODEX_HOME="+other+"\n")
	writeFileT(t, env, "source "+nested+"\n")
	if got := CodexSandboxProblem(context.Background(), inst, &CodexProfile{}, t.TempDir()); !strings.Contains(got, "sets CODEX_HOME="+other) {
		t.Errorf("problem %q", got)
	}
}

func TestReadCodexProfile_RefusesWhatItDoesNotKnow(t *testing.T) {
	for body, ok := range map[string]bool{
		`{"hide": ["/a"], "network": true, "server": ["x"]}`: true,
		`{"hide": ["a"]}`:    false,
		`{"hidden": ["/a"]}`: false,
		`not json`:           false,
	} {
		path := filepath.Join(t.TempDir(), "p.json")
		writeFileT(t, path, body)
		if _, err := ReadCodexProfile(path); (err == nil) != ok {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// A profiled session gets its profile, never the workspace-write sandbox
// beside it (Codex would drop the profile), on a start, an exact resume
// and a fork alike, and with every configured MCP server off.
func TestCodexCommands_KeepTheProfile(t *testing.T) {
	inst, codexHome := newCodexGateInstance(t)
	inst.ProjectPath = t.TempDir()
	writeFileT(t, filepath.Join(codexHome, "config.toml"), "[mcp_servers.mail]\ncommand = \"mail\"\n")
	sid := uniqueSID(t)
	rollout := seedCodexRolloutWithMeta(t, codexHome, sid, "user", "", false)
	b, err := os.ReadFile(rollout)
	if err != nil {
		t.Fatal(err)
	}
	writeFileT(t, rollout, strings.ReplaceAll(string(b), "/tmp/project", inst.ProjectPath)) // where the session runs
	profiled := func() *Instance {
		i := cloneCodexInst(inst)
		no := false
		if err := i.SetCodexOptions(&CodexOptions{YoloMode: &no, Sandbox: CodexSandboxWorkspaceWrite, Profile: &CodexProfile{Hide: []string{"/data/plan"}}}); err != nil {
			t.Fatal(err)
		}
		return i
	}
	cmds := map[string]string{"start": profiled().buildCodexCommand("codex")}
	parent := profiled()
	parent.CodexSessionID = sid
	fork, err := parent.buildCodexForkCommandForTarget(profiled(), "codex")
	if err != nil {
		t.Fatal(err)
	}
	cmds["fork"] = fork
	if cmds["exact resume"], err = profiled().buildExactCodexResumeCommand(sid); err != nil {
		t.Fatal(err)
	}
	if !profiled().ReadOnly() {
		t.Error("a profiled session does not count as read only")
	}
	for name, cmd := range cmds {
		for _, want := range []string{" --ask-for-approval never", `default_permissions="agentdeck_step"`, `"/data/plan"="deny"`, `"` + inst.ProjectPath + `"="write"`,
			"network.enabled=false", `"mail"={enabled=false}`} {
			if !strings.Contains(cmd, want) {
				t.Errorf("%s lacks %s: %s", name, want, cmd)
			}
		}
		if strings.Contains(cmd, "--sandbox") || strings.Contains(cmd, "network_access") {
			t.Errorf("%s passes the workspace-write sandbox too: %s", name, cmd)
		}
	}
}

// A fork of a profiled session keeps the profile.
func TestCodexFork_KeepsTheProfile(t *testing.T) {
	inst, codexHome := newCodexGateInstance(t)
	inst.ProjectPath = t.TempDir()
	inst.CodexSessionID = uniqueSID(t)
	seedCodexRolloutWithMeta(t, codexHome, inst.CodexSessionID, "user", "", false)
	no := false
	if err := inst.SetCodexOptions(&CodexOptions{YoloMode: &no, Sandbox: CodexSandboxWorkspaceWrite, Profile: &CodexProfile{Hide: []string{"/data/plan"}}}); err != nil {
		t.Fatal(err)
	}
	forked, cmd, err := inst.CreateForkedCodexInstanceWithOptions("child", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if o := forked.GetCodexOptions(); o == nil || o.Profile == nil || len(o.Profile.Hide) != 1 || !strings.Contains(cmd, `"/data/plan"="deny"`) {
		t.Errorf("options %+v, command %s", forked.GetCodexOptions(), cmd)
	}
}

func TestCodexMCPServers_OfEveryConfigurationTheCommandReads(t *testing.T) {
	home := t.TempDir()
	old := systemCodexConfig
	systemCodexConfig = filepath.Join(t.TempDir(), "config.toml")
	t.Cleanup(func() { systemCodexConfig = old })
	writeFileT(t, systemCodexConfig, "[mcp_servers.machine]\ncommand=\"a\"\n")
	writeFileT(t, filepath.Join(home, "config.toml"), "[mcp_servers.\"my mail\"]\ncommand=\"a\"\n")
	writeFileT(t, filepath.Join(home, "work.config.toml"), "[mcp_servers.work]\ncommand=\"a\"\n")
	for command, want := range map[string]string{"codex": "machine,my mail", "codex -p work": "machine,my mail,work", "X=1 codex --profile=work": "machine,my mail,work"} {
		if got := strings.Join(codexMCPServers(home, command), ","); got != want {
			t.Errorf("%s: %s, want %s", command, got, want)
		}
	}
}

// Before a launch, the Codex that will run is asked whether it keeps to the
// profile: its MCP servers, then what a command in the sandbox can do.
func TestCodexSandboxProblem_OfAProfile(t *testing.T) {
	for _, c := range []struct{ name, servers, sandbox, want string }{
		{"it holds", `[{"name":"agentdeck","enabled":true},{"name":"mail","enabled":false}]`, "echo checked", ""},
		{"another server stays on", `[{"name":"mail","enabled":true}]`, "echo checked", "MCP servers mail"},
		{"a command writes outside", `[]`, `echo "can write outside its directory"`, "can write outside its directory"},
		{"a command reads the plan", `[]`, `echo "can read /data/plan"; echo checked`, "can read /data/plan"},
		{"the sandbox does not start", `[]`, `echo "bwrap: setting up uid map: Permission denied" >&2; exit 1`, "bwrap: setting up uid map: Permission denied"},
		{"the settings are unknown", "", "echo checked", "unknown configuration field"},
	} {
		t.Run(c.name, func(t *testing.T) {
			withTempHome(t)
			bin, log := t.TempDir(), filepath.Join(t.TempDir(), "calls")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			list := "echo '" + c.servers + "'"
			if c.servers == "" {
				list = `echo "Error: unknown configuration field" >&2; exit 1`
			}
			writeFileT(t, filepath.Join(bin, "codex"), "#!/bin/sh\necho \"$@\" >> "+log+"\nif [ \"$1\" = sandbox ]; then "+c.sandbox+"; exit; fi\n"+list+"\n")
			if err := os.Chmod(filepath.Join(bin, "codex"), 0o755); err != nil {
				t.Fatal(err)
			}
			got := CodexSandboxProblem(context.Background(), &Instance{Tool: "codex"}, &CodexProfile{Hide: []string{"/data/plan"}, Server: []string{"agent-deck"}}, t.TempDir())
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Errorf("problem %q, want %q", got, c.want)
			}
			calls, _ := os.ReadFile(log)
			if c.want == "" && (!strings.Contains(string(calls), "mcp list --json") || !strings.Contains(string(calls), "-P agentdeck_step") || strings.Count(string(calls), `"/data/plan"="deny"`) != 2) {
				t.Errorf("codex was asked %s", calls)
			}
		})
	}
}

// What a configured Codex command may not pass to a read-only session.
func TestReadOnlyBypassFlag_Codex(t *testing.T) {
	for command, want := range map[string]string{
		"codex --model m -p work":                                  "",
		"codex -c model_reasoning_effort=high":                     "",
		"codex --add-dir /repo":                                    "--add-dir",
		"codex --add-dir=/repo":                                    "--add-dir",
		"codex -C /repo":                                           "-C",
		"codex -C/repo":                                            "-C",
		"codex --cd /repo":                                         "--cd",
		"codex -sdanger-full-access":                               "-s",
		"codex -c sandbox_mode=danger-full-access":                 "-c sandbox_mode",
		`codex -c 'sandbox_mode="danger-full-access"'`:             "-c sandbox_mode",
		"codex --config=default_permissions=:danger-full-access":   "-c default_permissions",
		"codex -cpermissions.x.network.enabled=true":               "-c permissions",
		"codex --config sandbox_workspace_write.writable_roots=[]": "-c sandbox_workspace_write",
	} {
		if got := ReadOnlyBypassFlag("codex", strings.Fields(command)); got != want {
			t.Errorf("%s: %q, want %q", command, got, want)
		}
	}
	if got := ReadOnlyBypassFlag("claude", []string{"claude", "-C", "x", "-c"}); got != "" {
		t.Errorf("claude: %q", got)
	}
	for command, want := range map[string]string{"codex -p work -m x": "", "codex --enable plugins": "--enable", "{command} -c mcp_servers.x.command=a": "-c mcp_servers",
		"codex -cfeatures.apps=true": "-c features", "codex --remote ws://h": "--remote", "codex -c agents.enabled=true": "-c agents"} {
		if got := CodexProfileBypass(strings.Fields(command)); got != want {
			t.Errorf("profile, %s: %q, want %q", command, got, want)
		}
	}
}
