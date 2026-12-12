package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/readcmd"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// What a Codex step of a research can reach. Enforced, by Codex's sandbox
// and the read-command server: its commands write in the step's directory
// only; they have no network, unless the step is an active job that holds
// the lease of its targets; they do not see the files hidden here; no MCP
// server of the user's runs. Remote sources are read through the commands
// the research was created with (readcmd.Access), and only by the roles
// that need them. Resting on the prompt: that such a command, or the shell
// of an active job, does on the remote side only what the research allows,
// that the step leaves Codex's tools for other conversations alone, and
// that nothing internal goes into a web search.

// accessDir holds what the steps' sessions are confined with and the log of
// the read commands they ran. No step can write it.
func (c *Controller) accessDir(w *Workflow) string { return filepath.Join(c.researchDir(w), "access") }

// readsRemote reports whether a step is offered the research's read
// commands: the roles whose sources are internal or runtime ones, and the
// auditor, who reopens their evidence.
func readsRemote(run *researchRun, a *Attempt) bool {
	if !session.IsCodexCompatible(a.Assignment.Tool) || run.spec == nil || run.spec.ReadAccess == nil {
		return false
	}
	if a.Role == RoleAuditor {
		return true
	}
	job := run.byID[researchRef(a)]
	return a.Role == RoleResearcher && job != nil && slices.Contains([]string{ResearchInternal, ResearchCode, ResearchRuntime}, job.Role)
}

// codexAccess writes the permission profile of a Codex step that starts in
// group, and returns it with its file.
func (c *Controller) codexAccess(w *Workflow, spec TaskSpec, run *researchRun, a *Attempt, group string) (*session.CodexProfile, string, error) {
	inst := &session.Instance{Tool: a.Assignment.Tool, Account: a.Assignment.Account, GroupPath: group}
	hide, _ := c.researchHidden(w, spec, run, a, group)
	profile := &session.CodexProfile{Hide: hide}
	if job := run.byID[researchRef(a)]; a.Role == RoleResearcher && job != nil {
		profile.Network = job.Request.Active
	}
	dir := c.accessDir(w)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("creating %s: %w", dir, err)
	}
	if readsRemote(run, a) {
		program, home, err := session.CodexProgram(inst)
		if err != nil {
			return nil, "", err
		}
		commands := filepath.Join(dir, a.ID+".commands.json")
		if err := writeJSONFile(commands, readcmd.Spec{Access: *run.spec.ReadAccess, Codex: program, CodexHome: home,
			Dir: a.Workspace, Hide: hide, Log: filepath.Join(dir, a.ID+".commands.log")}); err != nil {
			return nil, "", err
		}
		profile.Server = []string{c.Exe, "workflow", "read-commands", "--spec", commands}
	}
	path := filepath.Join(dir, a.ID+".profile.json")
	if err := writeJSONFile(path, profile); err != nil {
		return nil, "", err
	}
	return profile, path, nil
}

// claudePrivate are the parts of a Claude config dir a step does not read
// when the user named a source in that dir: conversations, the files
// agents wrote (file-history holds old versions of every report) and the
// login.
var claudePrivate = []string{"file-history", "history.jsonl", ".credentials.json", ".claude.json", "plans", "todos", "tasks", "paste-cache", "shell-snapshots"}

// codexOpen are the parts of its Codex home a step's commands read: the
// program and the links it starts its sandbox by, the shell's snapshots,
// the skills and the instructions. The rest is conversations, lists of
// them, logs, the login and control sockets.
var codexOpen = []string{"packages", "tmp", "shell_snapshots", "skills", "vendor_imports", "prompts", "rules", "AGENTS.md", "AGENTS.override.md"}

// codexPrivate are the parts that stay hidden also when the user named a
// source in them, and before they exist.
var codexPrivate = []string{"sessions", "archived_sessions", "history.jsonl", "session_index.jsonl", "auth.json", "app-server-control", "app-server-daemon", "ipc", "memories"}

// researchHidden are the files the commands of a Codex step cannot read:
// conversations, terminal logs and the workflow database, where the plan
// and the other steps' findings are too, the agents' logins and, for a
// researcher, the workflow's own directory. Claude conversations the user
// named as a source stay readable but for this workflow's. left are the
// sources the user named that lie in what is hidden.
func (c *Controller) researchHidden(w *Workflow, spec TaskSpec, run *researchRun, a *Attempt, group string) (hide, left []string) {
	var sources []string
	if run.spec != nil {
		sources = append(sources, run.spec.Directory)
		for _, r := range run.spec.Repos {
			sources = append(sources, r.Path)
		}
		sources = append(sources, run.spec.Paths...)
	}
	sources = slices.DeleteFunc(sources, func(s string) bool { return !filepath.IsAbs(s) })
	inside := func(path, dir string) bool {
		rel, err := filepath.Rel(dir, path)
		return err == nil && filepath.IsLocal(rel)
	}
	named := func(dir string) bool {
		dir = resolvedPath(dir)
		return slices.ContainsFunc(sources, func(s string) bool { return inside(resolvedPath(s), dir) })
	}
	workspace := resolvedPath(a.Workspace)
	// add hides a path whether or not it is there: one that appears while a
	// command runs is hidden from the next.
	add := func(paths ...string) {
		for _, p := range paths {
			p = resolvedPath(p)
			if !inside(workspace, p) && !slices.ContainsFunc(hide, func(h string) bool { return inside(p, h) }) {
				hide = append(hide, p)
			}
		}
	}
	if a.Role == RoleResearcher {
		hide = append(hide, resolvedPath(filepath.Join(c.Root, w.ID)))
	}
	state, _ := filepath.Glob(filepath.Join(filepath.Dir(c.Root), stateFile+"*")) // its backups too
	add(state...)
	if c.ProfilesDir != "" {
		data := filepath.Dir(c.ProfilesDir)
		add(filepath.Join(data, "logs"), filepath.Join(data, "output"), filepath.Join(data, "runtime"))
	}
	if cache, err := agentpaths.CacheDir(); err == nil {
		add(cache)
	}
	// Every account's: a login is worth hiding whoever the workflow runs as.
	accounts := []string{""}
	for _, name := range spec.Accounts {
		accounts = append(accounts, name)
	}
	if cfg, _ := session.LoadUserConfig(); cfg != nil {
		for name := range cfg.Profiles {
			accounts = append(accounts, name)
		}
	}
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)
	for _, name := range accounts {
		claude := session.NewSessionClaudeConfigDirForAccount(group, name)
		projects := filepath.Join(claude, "projects")
		switch {
		case !named(claude):
			add(claude)
		case named(projects):
			steps, _ := filepath.Glob(filepath.Join(projects, session.ConvertToClaudeDirName(filepath.Join(c.Root, w.ID))+"*"))
			add(steps...)
		default:
			add(projects)
		}
		for _, private := range claudePrivate {
			add(filepath.Join(claude, private))
		}
	}
	own := session.LaunchedCodexHome(&session.Instance{Tool: a.Assignment.Tool, Account: a.Assignment.Account, GroupPath: group})
	homes := []string{own}
	for _, name := range accounts {
		homes = append(homes, session.LaunchedCodexHome(&session.Instance{Tool: "codex", Account: name, GroupPath: group}))
	}
	for _, codex := range homes {
		if resolvedPath(codex) != resolvedPath(own) && !named(codex) {
			add(codex)
			continue
		}
		for _, private := range codexPrivate {
			add(filepath.Join(codex, private))
		}
		entries, _ := os.ReadDir(codex)
		for _, e := range entries {
			if path := filepath.Join(codex, e.Name()); !slices.Contains(codexOpen, e.Name()) && !named(path) {
				add(path)
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, ".claude.json"))
	}
	for _, s := range sources {
		if slices.ContainsFunc(hide, func(h string) bool { return inside(resolvedPath(s), h) }) && !slices.Contains(left, s) {
			left = append(left, s)
		}
	}
	return hide, left
}

// resolvedPath is p with its links resolved, as far as it exists.
func resolvedPath(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if filepath.Dir(p) == p {
		return p
	}
	return filepath.Join(resolvedPath(filepath.Dir(p)), filepath.Base(p))
}
