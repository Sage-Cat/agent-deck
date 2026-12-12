package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/shellwords"
)

// CodexProfile is the permission profile of a read-only Codex session
// (launch --sandbox-spec): narrower than its workspace-write sandbox. Codex
// enforces it on every command the model runs: they read the disk except
// Hide, write only in the session's directory and have no network unless
// Network. Of MCP servers the session has only Server; every other, which
// would run outside the sandbox, is off, and so is whatever else in Codex
// works outside it (codexProfileFeaturesOff).
//
// Not enforced: what the model sends with Codex's own web search, a call of
// the conversation tools it is not shown (codexThreadServer), and what
// Server does, which runs outside the sandbox.
type CodexProfile struct {
	// Hide are files and directories its commands cannot read. The
	// session's directory may lie under one: it stays readable.
	Hide []string `json:"hide,omitempty"`
	// Network opens the network to its commands. With it they could reach
	// the local sockets of services that run programs for the user (tmux,
	// the container runtime, systemd), so those are hidden then.
	Network bool `json:"network,omitempty"`
	// Server is the command of its one MCP server (stdio), whose tools run
	// without a prompt; empty for none.
	Server []string `json:"server,omitempty"`
}

// codexProfileName names the profile in Codex's configuration, and
// codexServerName the session's own MCP server.
const (
	codexProfileName = "agentdeck_step"
	codexServerName  = "agentdeck"
	// codexServerToolTimeout is how long Codex waits for one call of it.
	codexServerToolTimeout = 180
)

// codexThreadServer is the MCP server Codex's terminal UI gives itself,
// and the namespace of the tools it adds to every conversation. The
// server's tools start and prompt other conversations, which take their
// sandbox from the user's configuration; Codex does not list it (mcp list),
// and only a configured server of that name takes its place. The added
// tools list, read, rename and archive the user's other conversations, and
// no setting removes them: in code mode the model sees the namespace but
// not the tools, and a call that names one is answered all the same.
const codexThreadServer = "codex_tui"

// codexProfileFeaturesOff are the Codex features a profiled session goes
// without. Plugins and apps bring MCP servers, the browser and the desktop
// are outside any sandbox. Subagents, which take their role's own settings,
// go with agents.enabled: the model's catalog entry turns them on whatever
// the features say.
var codexProfileFeaturesOff = []string{"plugins", "apps", "browser_use", "browser_use_external", "computer_use"}

// ReadCodexProfile reads the profile in the JSON file at path.
func ReadCodexProfile(path string) (*CodexProfile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the sandbox spec: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var p CodexProfile
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("reading the sandbox spec %s: %w", path, err)
	}
	for _, h := range p.Hide {
		if !filepath.IsAbs(h) {
			return nil, fmt.Errorf("sandbox spec %s: hidden path %q is not absolute", path, h)
		}
	}
	return &p, nil
}

// CodexProfileBypass returns the first of words, of a configured command or
// wrapper, that would undo a profile besides what ReadOnlyBypassFlag finds.
func CodexProfileBypass(words []string) string {
	if key := codexSettingIn(words, []string{"mcp_servers", "features", "agents", "shell_environment_policy"}); key != "" {
		return "-c " + key
	}
	for _, w := range words {
		if w = strings.Trim(w, `"'`); w == "--remote" || strings.HasPrefix(w, "--remote=") || w == "--enable" || strings.HasPrefix(w, "--enable=") {
			return w
		}
	}
	return ""
}

// codexTempDir is the temporary directory of a profiled session's commands,
// in its own directory: they write nowhere else.
func codexTempDir(workdir string) string { return filepath.Join(workdir, ".tmp") }

// config are the Codex settings (key=value) of the profile for a session
// in workdir, which switch the MCP servers named servers off.
func (p *CodexProfile) config(workdir string, servers []string) []string {
	if real, err := filepath.EvalSymlinks(workdir); err == nil {
		workdir = real // the sandbox takes rules of real paths
	}
	rules := map[string]string{":root": "read"}
	for _, h := range p.Hide {
		rules[h] = "deny"
	}
	if p.Network {
		for path, access := range ServiceSocketRules(nil) {
			rules[path] = access
		}
	}
	rules[workdir] = "write"
	mcp := []string{codexThreadServer + `={command="true",enabled=false}`}
	for _, s := range servers {
		if s != codexThreadServer && (s != codexServerName || len(p.Server) == 0) {
			mcp = append(mcp, tomlString(s)+"={enabled=false}")
		}
	}
	if len(p.Server) > 0 {
		mcp = append(mcp, fmt.Sprintf("%s={command=%s,args=%s,env_vars=[%s],required=true,tool_timeout_sec=%d,default_tools_approval_mode=%s}",
			codexServerName, tomlString(p.Server[0]), tomlStrings(p.Server[1:]), tomlString("SSH_AUTH_SOCK"), codexServerToolTimeout, tomlString("approve")))
	}
	out := []string{
		"default_permissions=" + tomlString(codexProfileName),
		"permissions." + codexProfileName + ".filesystem=" + CodexFilesystemRules(rules),
		"permissions." + codexProfileName + ".network.enabled=" + strconv.FormatBool(p.Network),
		"shell_environment_policy.set.TMPDIR=" + tomlString(codexTempDir(workdir)),
		"mcp_servers={" + strings.Join(mcp, ",") + "}",
		"agents.enabled=false",
		"features.code_mode.excluded_tool_namespaces=" + tomlStrings([]string{codexThreadServer}),
	}
	for _, f := range codexProfileFeaturesOff {
		out = append(out, "features."+f+"=false")
	}
	return out
}

// CodexFilesystemRules renders path rules (read, write, deny) as the value
// of a permission profile's filesystem setting. A denied path in a denied
// directory is left out: it is denied already, and the sandbox does not
// start with a rule for it.
func CodexFilesystemRules(rules map[string]string) string {
	inherited := func(path string) string {
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			if access, ok := rules[dir]; ok || dir == filepath.Dir(dir) {
				return access
			}
		}
	}
	paths := make([]string, 0, len(rules))
	for p := range rules {
		if rules[p] != "deny" || inherited(p) != "deny" {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	for i, p := range paths {
		paths[i] = tomlString(p) + "=" + tomlString(rules[p])
	}
	return "{" + strings.Join(paths, ",") + "}"
}

// tomlString quotes s as a TOML basic string, whose escapes are JSON's.
func tomlString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.ReplaceAll(strings.TrimSuffix(b.String(), "\n"), "\x7f", `\u007f`)
}

func tomlStrings(in []string) string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = tomlString(s)
	}
	return "[" + strings.Join(out, ",") + "]"
}

// runtimeRoot holds the sockets of running services.
var runtimeRoot = "/run"

// unixSockets lists the machine's Unix sockets (Linux).
var unixSockets = "/proc/net/unix"

// listeningSockets are the paths on which something listens now, links
// resolved.
func listeningSockets() []string {
	b, err := os.ReadFile(unixSockets)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		// Num RefCount Protocol Flags Type St Inode Path; 00010000 listens.
		f := strings.SplitN(strings.Join(strings.Fields(line), " "), " ", 8)
		if len(f) != 8 || f[3] != "00010000" || !filepath.IsAbs(f[7]) {
			continue
		}
		// The rules are of real paths, and /var/run is often a link.
		if path, err := filepath.EvalSymlinks(f[7]); err == nil && !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	return out
}

// sshAgentPaths are what of the SSH agent stays reachable: the directory of
// its socket, or the socket alone when the directory is one that other
// services keep theirs in. A socket named by a link is kept in both places.
func sshAgentPaths() []string {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if !filepath.IsAbs(sock) {
		return nil
	}
	home, _ := os.UserHomeDir()
	shared := []string{runtimeRoot, "/tmp", filepath.Clean(os.TempDir()), home, filepath.Clean(os.Getenv("XDG_RUNTIME_DIR"))}
	var out []string
	for _, s := range []string{filepath.Join(resolveSymlinks(filepath.Dir(sock)), filepath.Base(sock)), resolveSymlinks(filepath.Clean(sock))} {
		if dir := filepath.Dir(s); !slices.Contains(shared, dir) && filepath.Dir(dir) != filepath.Join(runtimeRoot, "user") {
			s = dir
		}
		out = append(out, s)
	}
	return slices.Compact(out)
}

// ServiceSocketRules are the path rules that keep a sandboxed command with
// network access away from the local sockets of running services: tmux, the
// container runtime, a virtual machine's monitor, systemd and the desktop
// would run programs for it outside the sandbox. The name service's files,
// the SSH agent and keep stay as they are. Not covered: a socket in the
// abstract namespace, which has no path, one bound by a relative path or
// opened later outside the runtime and temporary directories, and a service
// that listens on a TCP port.
func ServiceSocketRules(keep []string) map[string]string {
	keep = append(slices.Clone(keep), filepath.Join(runtimeRoot, "systemd", "resolve"), filepath.Join(runtimeRoot, "resolvconf"),
		filepath.Join(runtimeRoot, "NetworkManager"), filepath.Join(runtimeRoot, "nscd"), filepath.Join(runtimeRoot, "avahi-daemon"))
	keep = append(keep, sshAgentPaths()...)
	rules := map[string]string{}
	denyExcept(rules, runtimeRoot, keep)
	tmp := os.TempDir()
	for _, dir := range []string{"/tmp", tmp, os.Getenv("TMUX_TMPDIR")} {
		if fi, err := os.Stat(dir); dir != "" && filepath.IsAbs(dir) && err == nil && fi.IsDir() {
			rules[filepath.Clean(dir)] = "deny"
		}
	}
	for _, sock := range listeningSockets() {
		hidden := false
		for dir := range rules {
			hidden = hidden || within(sock, dir)
		}
		if !hidden && !slices.ContainsFunc(keep, func(k string) bool { return within(sock, k) }) {
			rules[sock] = "deny"
		}
	}
	for _, k := range keep {
		for dir, access := range rules {
			if access == "deny" && within(k, dir) && ownDir(k) {
				rules[k] = "write" // under a hidden directory only a writable path shows
				break
			}
		}
	}
	return rules
}

// denyExcept hides every directory and socket in dir but those that are, or
// hold, one of keep. One that holds only directories of the user's is
// hidden whole: ServiceSocketRules shows those in it again. That keeps the
// rules, which go on a command line, short.
func denyExcept(rules map[string]string, dir string, keep []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			rules[dir] = "deny"
		}
		return
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if !e.IsDir() && e.Type()&fs.ModeSocket == 0 {
			continue
		}
		switch {
		case slices.ContainsFunc(keep, func(k string) bool { return within(path, k) }):
		case slices.ContainsFunc(keep, func(k string) bool { return within(k, path) && !ownDir(k) }):
			denyExcept(rules, path, keep)
		default:
			rules[path] = "deny"
		}
	}
}

// ownDir reports whether path is a directory of the current user: only such
// a one shows as a writable path under a hidden directory.
func ownDir(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// within reports whether path is dir or lies in it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// codexProfileConfig are the settings of the session's permission profile
// as its command gets them.
func (i *Instance) codexProfileConfig(p *CodexProfile, command, workdir string) []string {
	home := i.launchedCodexHome(command)
	out := p.config(workdir, codexMCPServers(home, command))
	if !codexSettingConfigured("web_search", home, command) {
		// Its commands cannot open a page, so its own search reads the live web.
		out = append(out, "web_search="+tomlString("live"))
	}
	return out
}

// CodexProgram is the Codex binary a new session of inst runs, as an
// absolute path, and the CODEX_HOME it runs with.
func CodexProgram(inst *Instance) (path, home string, err error) {
	command := inst.resolveCodexCommand(inst.Command)
	path, err = exec.LookPath(probeBinaryFromCommand(command, "codex"))
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return "", "", fmt.Errorf("finding codex: %w", err)
	}
	return path, inst.launchedCodexHome(command), nil
}

// LaunchedCodexHome is the CODEX_HOME a new session of inst runs with.
func LaunchedCodexHome(inst *Instance) string {
	return inst.launchedCodexHome(inst.resolveCodexCommand(inst.Command))
}

// launchedCodexHome is codexHomeForCommand for a session whose CODEX_HOME
// only its environment files set: agent-deck exports none then, and those
// files decide.
func (i *Instance) launchedCodexHome(command string) string {
	if home := i.envFilesCodexHome(command, false); home != "" {
		return home
	}
	return i.codexHomeForCommand(command)
}

// envFilesCodexHome is the CODEX_HOME that the environment files and the
// init script give a session, as the shell that starts it reads them
// (buildEnvSourceCommand); "" when none sets it or agent-deck sets it after
// them. They run only when one names the variable, or with all set: one may
// read another file that does.
func (i *Instance) envFilesCodexHome(command string, all bool) string {
	cfg, _ := LoadUserConfig()
	if cfg == nil || codexHomeFromCommand(command) != "" || strings.TrimSpace(i.codexHomeToExport()) != "" {
		return ""
	}
	var sources []string
	add := func(source, text string) {
		sources = append(sources, source)
		all = all || strings.Contains(text, "CODEX_HOME")
	}
	file := func(path string) {
		resolved := resolvePath(path, i.ProjectPath)
		if path == "" || !filepath.IsAbs(resolved) || i.untrustedProjectEnvFile(path, resolved) != "" {
			return
		}
		text, _ := os.ReadFile(resolved) // #nosec G304 -- an env file the user configured
		add(buildSourceCmd(resolved, cfg.Shell.GetIgnoreMissingEnvFiles()), string(text))
	}
	for _, f := range cfg.Shell.EnvFiles {
		file(f)
	}
	if script := cfg.Shell.InitScript; isFilePath(script) {
		file(script)
	} else if script != "" {
		add(script, script)
	}
	file(i.getToolEnvFile())
	if len(sources) == 0 || !all {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), envFilesTimeout)
	defer cancel()
	// #nosec G204 -- what the session's own shell runs at its start
	cmd := exec.CommandContext(ctx, "bash", "-c", "{ "+strings.Join(sources, " && ")+"\n} >/dev/null 2>&1; printenv CODEX_HOME")
	cmd.Env, cmd.WaitDelay = childenv.ForLaunch(""), codexProbeWaitDelay
	out, _ := cmd.Output() // printenv fails when the variable is not set
	return strings.TrimSpace(string(out))
}

// envFilesTimeout bounds the run of the environment files that looks for
// CODEX_HOME.
const envFilesTimeout = 10 * time.Second

// systemCodexConfig is Codex's configuration for the whole machine.
var systemCodexConfig = "/etc/codex/config.toml"

// codexConfigs are the Codex configurations a session of command reads: the
// machine's, config.toml under home and the profile file command selects. A
// file that cannot be read is left out: it stops Codex itself.
func codexConfigs(home, command string) []map[string]any {
	layers := []string{systemCodexConfig}
	if home != "" {
		layers = append(layers, filepath.Join(home, "config.toml"))
		words, _ := shellwords.Split(command)
		for i, w := range words {
			name, ok := strings.CutPrefix(w, "--profile=")
			if (w == "-p" || w == "--profile") && i+1 < len(words) {
				name, ok = words[i+1], true
			}
			if ok && name != "" {
				layers = append(layers, filepath.Join(home, filepath.Base(name)+".config.toml"))
			}
		}
	}
	var out []map[string]any
	for _, path := range layers {
		if raw, err := readCodexConfigRaw(path); err == nil {
			out = append(out, raw)
		}
	}
	return out
}

// codexSettingConfigured reports whether a Codex configuration, or command
// itself, sets key.
func codexSettingConfigured(key, home, command string) bool {
	return strings.Contains(command, key) ||
		slices.ContainsFunc(codexConfigs(home, command), func(raw map[string]any) bool { return raw[key] != nil })
}

// codexMCPServers are the MCP servers those configurations name. One that
// comes from elsewhere is found before the launch (codexProfileProblem).
func codexMCPServers(home, command string) []string {
	var names []string
	for _, raw := range codexConfigs(home, command) {
		servers, _ := raw["mcp_servers"].(map[string]any)
		for name := range servers {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names
}

// codexProfileProblem says why a session of inst in dir would not run
// within its profile p, or "" when it would. It asks the Codex that will
// run, with the settings it will get: which MCP servers it has, then, in
// the sandbox, whether a command can write outside dir or read what is
// hidden.
func codexProfileProblem(ctx context.Context, inst *Instance, p *CodexProfile, dir string) string {
	command := inst.resolveCodexCommand(inst.Command)
	if f := CodexProfileBypass(codexOptionWords(command)); f != "" {
		return "the configured Codex command passes " + f
	}
	if home := inst.envFilesCodexHome(command, true); home != "" && home != inst.launchedCodexHome(command) {
		return "a file that an environment file reads sets CODEX_HOME=" + home + ": set it in [codex].config_dir or in the environment file itself"
	}
	if err := os.MkdirAll(codexTempDir(dir), 0o700); err != nil {
		return "its temporary directory: " + err.Error()
	}
	config := inst.codexProfileConfig(p, command, dir)
	run := func(args ...string) (string, string, error) {
		ctx, cancel := context.WithTimeout(ctx, codexSandboxProbeTimeout)
		defer cancel()
		// #nosec G204 -- the binary is the codex command the user configured.
		cmd := exec.CommandContext(ctx, probeBinaryFromCommand(command, "codex"), args...)
		cmd.Dir = dir
		cmd.Env = childenv.ForLaunch("")
		cmd.Env = append(append(cmd.Env, probeEnvFromCommand(command)...), "CODEX_HOME="+inst.launchedCodexHome(command), "TMPDIR="+codexTempDir(dir))
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &stdout, &stderr, codexProbeWaitDelay
		err := cmd.Run()
		return stdout.String(), strings.TrimSpace(stderr.String()), err
	}
	var flags []string
	for _, c := range config {
		flags = append(flags, "-c", c)
	}
	// The command's own options, a -p among them, choose the configuration.
	stdout, stderr, err := run(append(append(codexOptionWords(command), flags...), "mcp", "list", "--json")...)
	if err != nil {
		return fmt.Sprintf("Codex does not take its settings (%s)", firstProbeLine(stderr, err))
	}
	var servers []struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.Unmarshal([]byte(stdout), &servers); err != nil {
		return "Codex does not say which MCP servers it has: " + err.Error()
	}
	var extra []string
	for _, s := range servers {
		if s.Enabled && (s.Name != codexServerName || len(p.Server) == 0) {
			extra = append(extra, s.Name)
		}
	}
	if len(extra) > 0 {
		return "Codex would keep its MCP servers " + strings.Join(extra, ", ") + ", which run outside the sandbox"
	}
	outside := filepath.Join(filepath.Dir(dir), ".agentdeck-probe-"+strconv.Itoa(os.Getpid()))
	defer os.Remove(outside)
	// A failed redirection ends sh itself, so each write has a subshell.
	script := `(: > "$TMPDIR/probe") 2>/dev/null || { echo "cannot write in its own directory"; exit 0; }; rm -f "$TMPDIR/probe"
if (: > "$1") 2>/dev/null; then echo "can write outside its directory"; exit 0; fi
shift; for h; do if [ -d "$h" ]; then ls "$h" > /dev/null 2>&1 && echo "can read $h"; elif head -c 1 "$h" > /dev/null 2>&1; then echo "can read $h"; fi; done; echo checked`
	args := append(append([]string{"sandbox"}, flags...), "-P", codexProfileName, "-C", dir, "--", "sh", "-c", script, "sh", outside)
	stdout, stderr, err = run(append(args, p.Hide...)...)
	switch got := strings.TrimSpace(stdout); {
	case got == "checked":
		return ""
	case got != "":
		return "a command in it " + strings.ReplaceAll(strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(got, "checked")), ";"), "\n", "; ")
	case err != nil:
		return firstProbeLine(stderr, err)
	}
	return "Codex's sandbox ran no command"
}

// codexOptionWords are the options of a configured Codex command, without
// its environment assignments and its program.
func codexOptionWords(command string) []string {
	words, ok := shellwords.Split(command)
	if !ok {
		words = strings.Fields(command)
	}
	for i, w := range words {
		if !isShellEnvAssignment(w) {
			return slices.Clone(words[i+1:])
		}
	}
	return nil
}

// firstProbeLine is what a failed probe says: bubblewrap's error, else the
// first line of stderr, else err.
func firstProbeLine(stderr string, err error) string {
	lines := strings.Split(stderr, "\n")
	for _, l := range lines {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "bwrap: ") {
			return l
		}
	}
	if l := strings.TrimSpace(lines[0]); l != "" {
		return l
	}
	return err.Error()
}
