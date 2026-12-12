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
// and that nothing internal goes into a web search.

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

// researchHidden are the files the commands of a Codex step cannot read:
// the conversations, terminal logs and workflow database, where the plan
// and the other steps' findings are too, Codex's login and, for a
// researcher, the workflow's own directory. Conversations the user named as
// a source stay readable but for this workflow's. left are the sources the
// user named that lie in what is hidden.
func (c *Controller) researchHidden(w *Workflow, spec TaskSpec, run *researchRun, a *Attempt, group string) (hide, left []string) {
	own := resolvedPath(filepath.Join(c.Root, w.ID))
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
	add := func(paths ...string) {
		for _, p := range paths {
			if _, err := os.Lstat(p); err != nil {
				continue
			}
			if p = resolvedPath(p); !slices.Contains(hide, p) && !inside(resolvedPath(a.Workspace), p) {
				hide = append(hide, p)
			}
		}
	}
	// conversations hides dir, or only what narrow finds there when the
	// user named a source in it.
	conversations := func(dir string, narrow ...string) {
		if real := resolvedPath(dir); slices.ContainsFunc(sources, func(s string) bool { return inside(resolvedPath(s), real) }) {
			add(narrow...)
			return
		}
		add(dir)
	}
	if a.Role == RoleResearcher {
		hide = append(hide, own)
	}
	profileDir := filepath.Dir(c.Root)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		add(filepath.Join(profileDir, stateFile+suffix))
	}
	if c.ProfilesDir != "" {
		data := filepath.Dir(c.ProfilesDir)
		add(filepath.Join(data, "logs"), filepath.Join(data, "output"), filepath.Join(data, "runtime"))
	}
	if cache, err := agentpaths.CacheDir(); err == nil {
		add(cache)
	}
	accounts := []string{""}
	for _, name := range spec.Accounts {
		if !slices.Contains(accounts, name) {
			accounts = append(accounts, name)
		}
	}
	slices.Sort(accounts)
	for _, name := range accounts {
		projects := filepath.Join(session.NewSessionClaudeConfigDirForAccount(group, name), "projects")
		steps, _ := filepath.Glob(filepath.Join(projects, session.ConvertToClaudeDirName(filepath.Join(c.Root, w.ID))+"*"))
		conversations(projects, steps...)
		if home := (&session.Instance{Tool: "codex", Account: name, GroupPath: group}).ResolvedCodexHome(); home != "" {
			conversations(filepath.Join(home, "sessions"))
			conversations(filepath.Join(home, "archived_sessions"))
			add(filepath.Join(home, "history.jsonl"), filepath.Join(home, "auth.json"))
			bases, _ := filepath.Glob(filepath.Join(home, "*.sqlite*"))
			add(bases...)
		}
	}
	for _, s := range sources {
		if slices.ContainsFunc(hide, func(h string) bool { return inside(resolvedPath(s), h) }) && !slices.Contains(left, s) {
			left = append(left, s)
		}
	}
	return hide, left
}

// resolvedPath is p with its links resolved, p when that fails.
func resolvedPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}
