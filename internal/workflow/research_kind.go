package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/readcmd"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The research kind answers a question with evidence, outside Git: no
// branch, commit, diff, checkout or verification command, only plain
// directories for the agents and the workflow's own artifacts.
//
//	lead: plan ─▶ wave of research jobs ─▶ analyst: gaps ─▶ lead: direct ─┬─▶ next wave …
//	                                                                       └─▶ synthesis ─▶ fresh audit ─┬─▶ result.md
//	                                                                                                      ├─▶ revision ─▶ audit …
//	                                                                                                      └─▶ lead: targeted research …
//
// The lead is the workflow's controller agent and the parent of every
// other session. The jobs of a wave are rows of wf_research_jobs, each run
// by researcher attempts of the workflow's one task, so the controller runs
// them like any other step. Only the controller writes the evidence ledger,
// from the accepted report of the newest finished attempt of each job.

// researchPromptVersion is recorded with every research workflow.
const researchPromptVersion = 4

// ranOnceMore prefixes the reason of a step that ran once more.
const ranOnceMore = "runs once more: "

func (c *Controller) researchDir(w *Workflow) string { return filepath.Join(c.Root, w.ID, "research") }

// LedgerPath is where a research workflow keeps its evidence.
func (c *Controller) LedgerPath(w *Workflow) string {
	return filepath.Join(c.researchDir(w), "evidence.json")
}

// researchResultJSON is the machine-readable result of a research workflow.
func (c *Controller) researchResultJSON(w *Workflow) string {
	return filepath.Join(c.Root, w.ID, "result.json")
}

// acceptedPath is the controller's copy of a step's report, taken when it
// was accepted: what the agent writes later changes nothing.
func (c *Controller) acceptedPath(w *Workflow, a *Attempt) string {
	return filepath.Join(c.researchDir(w), "accepted", a.ID+".json")
}

// versionPath is the frozen copy of the answer a synthesis wrote.
func (c *Controller) versionPath(w *Workflow, synthID string) string {
	return filepath.Join(c.researchDir(w), "versions", synthID+".md")
}

func (c *Controller) stopPath(w *Workflow) string {
	return filepath.Join(c.researchDir(w), "stop.json")
}

// researchRef is what a research step works on, from its dispatch key: a
// researcher's job id, the wave of an analysis or a lead decision, the
// round of a synthesis, the synthesis an audit checks.
func researchRef(a *Attempt) string {
	if parts := strings.SplitN(a.DispatchKey, "/", 4); len(parts) == 4 {
		return parts[3]
	}
	return ""
}

// researchLabel is a research step's role label.
func researchLabel(a *Attempt) string {
	if parts := strings.SplitN(a.DispatchKey, "/", 4); len(parts) >= 3 {
		return parts[2]
	}
	return ""
}

// researchSlot is the slot a research attempt runs, by its role and the
// role label it carries: never by its model, which several roles share.
func (k Kind) researchSlot(a *Attempt) Slot {
	switch a.Role {
	case RoleLead:
		return k.Lead
	case RoleAnalyst:
		return k.Analyst
	case RoleSynthesizer:
		return k.Synthesizer
	case RoleAuditor:
		return k.Auditor
	}
	return k.researcher(researchLabel(a))
}

// researcher is the researcher slot of a role label.
func (k Kind) researcher(label string) Slot {
	for _, p := range k.Peers {
		if p.Label == label {
			return p
		}
	}
	return Slot{}
}

// newResearchAttempt builds a queued step of a research workflow: its
// role's assignment with the account frozen at creation, a plain
// directory to work in, a title that names the role and a dispatch key
// that carries the role label and what it works on.
func (c *Controller) newResearchAttempt(w *Workflow, t *Task, k Kind, seq int, role Role, phase Phase, s Slot, ref string) *Attempt {
	a := c.newKindAttempt(w, t, k, seq, role, phase, s, "")
	a.BaseCommit, a.CandidateCommit = "", ""
	// A step runs read only in its own directory, where it writes its
	// report; the lead's directory holds the directories of all its steps.
	a.Workspace = a.ArtifactsDir
	if role == RoleLead {
		a.Workspace = filepath.Dir(a.ArtifactsDir)
	}
	if spec, err := t.Spec(); err == nil && spec.Accounts[s.Label] != "" {
		a.Assignment.Account = spec.Accounts[s.Label]
	}
	switch role {
	case RoleResearcher:
		a.SessionTitle = fmt.Sprintf("%s-research-%s", a.ID, s.Label)
	case RoleAnalyst:
		a.SessionTitle = a.ID + "-gaps"
	case RoleSynthesizer:
		a.SessionTitle = a.ID + "-synthesis"
	case RoleAuditor:
		a.SessionTitle = a.ID + "-audit"
	}
	a.DispatchKey = a.ID + "/" + string(role) + "/" + s.Label
	if ref != "" {
		a.DispatchKey += "/" + ref
	}
	return a
}

// --- creation ---------------------------------------------------------------

// createResearch validates a research workflow's inputs and stores it with
// its first step, the lead's plan. Nothing here needs Git: the directory
// may be any directory.
func (c *Controller) createResearch(ctx context.Context, o CreateOptions, k Kind) (*Workflow, error) {
	question := o.Goal
	if strings.TrimSpace(question) == "" {
		return nil, fmt.Errorf("a research workflow needs a question")
	}
	switch {
	case !k.Needs.Target && strings.TrimSpace(o.TargetRef) != "":
		return nil, fmt.Errorf("a research workflow has no target: ask the question and name its sources instead")
	case strings.TrimSpace(o.Rules) != "" || len(o.Materials) > 0:
		return nil, fmt.Errorf("rules and materials are for a writing workflow; name a research workflow's documents as paths")
	case o.Roles.Code.Tool != "" || o.Roles.Review.Tool != "" || o.Roles.Think != nil || o.Preset != "":
		return nil, fmt.Errorf("workflow %s has fixed agents; its roles cannot be chosen", k.ID)
	}
	var ro ResearchOptions
	if o.Research != nil {
		ro = *o.Research
	}
	depth := strings.ToLower(strings.TrimSpace(ro.Depth))
	if depth == "" {
		depth = DepthDeep
	}
	budget, ok := DepthBudget(depth)
	if !ok {
		return nil, fmt.Errorf("research depth %q is not quick, deep or exhaustive", ro.Depth)
	}
	for _, l := range []struct {
		v   int
		dst *int
	}{{ro.MaxWaves, &budget.MaxWaves}, {ro.MaxParallel, &budget.MaxParallel}, {ro.MaxJobs, &budget.MaxJobs},
		{ro.MaxRevisions, &budget.MaxRevisions}, {ro.MaxSteps, &budget.MaxSteps}} {
		if l.v != 0 {
			*l.dst = l.v
		}
	}
	if ro.MaxRevisions < 0 {
		budget.MaxRevisions = 0
	}
	if err := budget.validate(); err != nil {
		return nil, err
	}
	dir := strings.TrimSpace(o.Repo)
	if dir == "" {
		dir = "."
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", o.Repo, err)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("the research directory %s is not a directory", dir)
	}
	spec := &ResearchSpec{Question: question, Context: strings.TrimSpace(ro.Context), Depth: depth, Budget: budget, Directory: dir,
		URLs: trimmed(ro.URLs), Tickets: trimmed(ro.Tickets), Hosts: trimmed(ro.Hosts), Period: strings.TrimSpace(ro.Period),
		Restrict: strings.TrimSpace(ro.Restrict), Format: strings.TrimSpace(ro.Format), Language: strings.TrimSpace(ro.Language),
		AllowChanges: strings.TrimSpace(ro.AllowChanges)}
	if spec.AllowChanges != "" && len(spec.Hosts) == 0 {
		return nil, fmt.Errorf("changes are authorized only on named machines or devices: name them as hosts")
	}
	for _, p := range trimmed(ro.Paths) {
		abs := resolvePath(dir, p)
		if _, err := os.Stat(abs); err != nil {
			return nil, fmt.Errorf("research path %s: %w", p, err)
		}
		spec.Paths = append(spec.Paths, abs)
	}
	for _, r := range trimmed(ro.Repos) {
		spec.Repos = append(spec.Repos, researchRepo(ctx, r, dir))
	}
	// The read commands are the ones configured now: a later change of the
	// configuration does not reach a running research.
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return nil, fmt.Errorf("reading the configuration: %w", err)
	}
	if cfg != nil {
		r := cfg.Workflow.Research
		if spec.ReadAccess, err = readcmd.Resolve(readcmd.Settings{Commands: r.ReadCommands, Path: r.ReadPath, WriteDirs: r.ReadWriteDirs, Env: r.ReadEnv}, session.ExpandPath); err != nil {
			return nil, fmt.Errorf("[workflow.research] %w", err)
		}
	}
	group := strings.TrimSpace(o.Group)
	if group == "" {
		group = session.GroupPathForProject(dir)
	}
	accounts, err := kindAccounts(o, k, group, append(append([]Slot{k.Lead}, k.Peers...), k.Analyst, k.Synthesizer, k.Auditor))
	if err != nil {
		return nil, err
	}
	// A role whose account keeps its login in one dir, while its tool would
	// run in another, could never run on that account.
	for _, s := range append([]Slot{k.Lead, k.Analyst, k.Synthesizer, k.Auditor}, k.Peers...) {
		if why := session.CredentialDirConflict(s.Assignment.Tool, accounts[s.Label], group); why != "" {
			return nil, fmt.Errorf("research role %s: %s, so it would not run on that account: assign it another account or point that setting at the account's dir", s.Label, why)
		}
	}
	profileJSON, profileDigest, err := o.Profile.JSON()
	if err != nil {
		return nil, err
	}
	specJSON, err := json.Marshal(TaskSpec{Goal: question, DoneWhen: o.DoneWhen, Kind: k.ID, Group: strings.TrimSpace(o.Group),
		Accounts: accounts, Launch: launchIdentities(k, accounts, group), Research: spec})
	if err != nil {
		return nil, fmt.Errorf("encoding task spec: %w", err)
	}
	id, err := newID("wf")
	if err != nil {
		return nil, err
	}
	if o.Title == "" {
		o.Title = firstLine(question, 60)
	}
	if o.Title, err = c.uniqueTitle(ctx, o.Title, k); err != nil {
		return nil, err
	}
	w := &Workflow{
		ID: id, Title: o.Title, RepoPath: dir, Goal: question, DoneWhen: o.DoneWhen, ProfileName: o.ProfileName,
		ProfileJSON: profileJSON, ProfileDigest: profileDigest, State: StateActive, Phase: PhasePlan,
	}
	task := &Task{
		ID: id + "-t1", WorkflowID: id, Title: o.Title, Kind: k.ID, SpecJSON: string(specJSON), SpecDigest: BytesSHA256(specJSON),
		SpecVersion: 1, ExecState: ExecRunning, Phase: PhasePlan, Acceptance: AccPending,
	}
	lead := c.newResearchAttempt(w, task, k, 1, RoleLead, PhasePlan, k.Lead, "")
	err = c.Store.Update(func(tx *Tx) error {
		if err := titleStillUnique(tx, w); err != nil {
			return err
		}
		if err := tx.InsertWorkflow(w); err != nil {
			return err
		}
		if err := tx.InsertTask(task); err != nil {
			return err
		}
		if err := tx.InsertAttempt(lead); err != nil {
			return err
		}
		return tx.AddEvent(id, "", "created", map[string]any{"directory": dir, "kind": k.ID, "question": question, "depth": depth,
			"budget": budget, "agents": k.Agents(), "prompt_version": researchPromptVersion})
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

func trimmed(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// researchRepo records a repository the user named with the revision it
// is at now, so evidence from it can be tied to a commit. It reads the
// repository and changes nothing; a directory outside Git is kept as it is.
func researchRepo(ctx context.Context, r, dir string) ResearchRepo {
	if strings.Contains(r, "://") || strings.HasPrefix(r, "git@") {
		return ResearchRepo{Path: r}
	}
	repo := ResearchRepo{Path: resolvePath(dir, r)}
	if rev, err := gitCmd(ctx, repo.Path, "rev-parse", "--verify", "--quiet", "HEAD"); err == nil {
		repo.Revision = strings.TrimSpace(rev)
		if b, err := gitCmd(ctx, repo.Path, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
			repo.Branch = strings.TrimSpace(b)
		}
	}
	return repo
}

// kindAccounts are the accounts of a built-in kind's roles (slots, in the
// order its error lists them): the one [workflow.accounts.<kind>] names for
// a role label, else for a Claude role the account a new session of the
// workflow's group gets now (defaultResearchAccount). They are frozen at
// creation, so neither a rerun nor a later change of the default runs a
// role on another account.
func kindAccounts(o CreateOptions, k Kind, group string, roles []Slot) (map[string]string, error) {
	cfg, cfgErr := session.LoadUserConfig()
	given, fromConfig := o.Accounts, o.Accounts == nil
	if fromConfig {
		if cfgErr != nil {
			return nil, fmt.Errorf("reading the configuration: %w", cfgErr)
		}
		if cfg != nil {
			given = cfg.Workflow.Accounts[k.ID]
		}
	}
	slots := map[string]Slot{}
	var labels []string
	for _, s := range roles {
		if _, dup := slots[s.Label]; !dup {
			labels = append(labels, s.Label)
		}
		slots[s.Label] = s
	}
	out := map[string]string{}
	for label, acct := range given {
		s, ok := slots[label]
		if !ok {
			return nil, fmt.Errorf("[workflow.accounts.%s] names %q, which is not a %s role (%s)", k.ID, label, k.ID, strings.Join(labels, ", "))
		}
		if acct = strings.TrimSpace(acct); acct == "" {
			continue
		}
		if fromConfig {
			if err := session.ValidateAccountSlot(acct, s.Assignment.Tool); err != nil {
				return nil, fmt.Errorf("workflow %s, role %s: %w", k.ID, label, err)
			}
		}
		out[label] = acct
	}
	if def := defaultResearchAccount(cfg, group); def != "" {
		for label, s := range slots {
			if out[label] == "" && s.Assignment.Tool == "claude" {
				out[label] = def
			}
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// defaultResearchAccount is the account `agent-deck launch` gives a new
// Claude session of the group when none is named: [claude].default_account,
// or the logged-in account when the default configuration has no login
// (session.ResolveNewSessionAccount); "" when it starts the session on the
// default configuration.
func defaultResearchAccount(cfg *session.UserConfig, group string) string {
	if cfg == nil {
		return ""
	}
	acct, err := session.ResolveNewSessionAccountWithoutEnv(cfg, "claude", group)
	if err != nil {
		return "" // launch starts it on the default configuration too
	}
	return acct
}

// claudeAccountMoved says why a Claude step created without an account
// would now run on another one, "" when it would not: new sessions of its
// group got no account and the config dir dir at creation.
func claudeAccountMoved(group, dir string) string {
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return "" // launch reads no account from an unreadable configuration either
	}
	if now := defaultResearchAccount(cfg, group); now != "" {
		return fmt.Sprintf("new Claude sessions now get account %q, and this workflow was created when they got none", now)
	}
	if now := session.NewSessionClaudeConfigDir(group); dir != "" && now != dir {
		return fmt.Sprintf("new Claude sessions now start from config dir %s, and this workflow was created when they started from %s", now, dir)
	}
	return ""
}

// accountKey keys AccountDirs: a slot may name Claude and Codex dirs.
func accountKey(tool, account string) string {
	return tool + ":" + account
}

// accountDir is the config dir a new session of tool on account ("" for
// none) starts from, as its launch resolves it: Claude's through the same
// chain as a session (the slot's config_dir, else the group's and below),
// Codex's home (the slot's config_dir, else the profile's or the global
// one). "" for any other tool.
func accountDir(tool, account, group string) string {
	switch {
	case session.IsClaudeCompatible(tool):
		return session.NewSessionClaudeConfigDirForAccount(group, account)
	case session.IsCodexCompatible(tool):
		return session.NewSessionCodexHome(account)
	}
	return ""
}

// launchIdentities records at creation what decides the account, the
// config dir, the provider and the billing of every Claude or Codex role,
// with its account or without one, so a setting changed later moves no
// step: it stops it.
func launchIdentities(k Kind, accounts map[string]string, group string) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, s := range append([]Slot{k.Lead, k.Analyst, k.Synthesizer, k.Auditor}, k.Peers...) {
		tool := s.Assignment.Tool
		if id := session.NewSessionLaunchIdentity(tool, accounts[s.Label], group); id != nil {
			out[accountKey(tool, accounts[s.Label])] = id
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// launchMoved says why a step of tool on account ("" for none) in group
// would now start on another account, config dir, provider or billing
// than at creation, "" when it would not or nothing was recorded for it.
// It names the first setting that differs, never a secret.
func launchMoved(recorded map[string]map[string]string, tool, account, group string) string {
	was, ok := recorded[accountKey(tool, account)]
	if !ok {
		return ""
	}
	now := session.NewSessionLaunchIdentity(tool, account, group)
	// An identity recorded by an earlier version lacks what the config
	// files and the command's or an inline init script's assignments pick,
	// and holds a credential as "set": it is compared on the rest, and
	// "set" stands for any value.
	// The version before this one lacked only some API keys, and is held to
	// the rest.
	legacy := was[session.LaunchConfigFiles] != now[session.LaunchConfigFiles]
	if legacy {
		for _, k := range session.LaunchKeySettings(tool, now) {
			delete(now, k)
		}
	}
	if legacy && was[session.LaunchConfigFiles] == session.LaunchRecordedNoKeys {
		legacy = false
		delete(now, session.LaunchConfigFiles)
		was = maps.Clone(was)
		delete(was, session.LaunchConfigFiles)
	}
	if legacy {
		was = maps.Clone(was)
		for k := range session.ConfigFileIdentity(tool, now[session.LaunchConfigDir]) {
			delete(now, k)
			delete(was, k)
		}
		delete(now, session.LaunchConfigFiles)
		delete(was, session.LaunchConfigFiles)
	}
	who := "new " + tool + " sessions"
	if account != "" {
		who = fmt.Sprintf("%s on account %q", who, account)
	}
	shown := func(v string) string {
		switch {
		case v == "":
			return "not set"
		case strings.HasPrefix(v, "sha256:"):
			return "another value"
		}
		return fmt.Sprintf("%q", v)
	}
	for _, k := range []string{session.LaunchAccount, session.LaunchConfigDir, session.LaunchCommand} {
		if was[k] == now[k] {
			continue
		}
		switch k {
		case session.LaunchAccount:
			if was[k] == "" {
				return fmt.Sprintf("%s now get account %q, and this workflow was created when they got none", who, now[k])
			}
			return fmt.Sprintf("%s now get account %q, and this workflow was created when they got %q", who, now[k], was[k])
		case session.LaunchConfigDir:
			return fmt.Sprintf("%s now start from %s, and this workflow was created when they started from %s", who, dirName(now[k]), dirName(was[k]))
		default:
			return fmt.Sprintf("%s now run the command %q, and this workflow was created when they ran %q", who, now[k], was[k])
		}
	}
	var keys []string
	for k := range was {
		keys = append(keys, k)
	}
	for k := range now {
		if _, ok := was[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		if was[k] == now[k] {
			continue
		}
		if _, recorded := was[k]; legacy && (was[k] == "set" && now[k] != "" ||
			!recorded && (strings.HasSuffix(k, " in the command") || strings.HasSuffix(k, " in [shell].init_script"))) {
			continue
		}
		if strings.HasPrefix(now[k], "sha256:") && strings.HasPrefix(was[k], "sha256:") {
			return fmt.Sprintf("%s now launch with another %s than when this workflow was created", who, k)
		}
		return fmt.Sprintf("%s now launch with %s %s, and this workflow was created when it was %s", who, k, shown(now[k]), shown(was[k]))
	}
	return ""
}

func dirName(dir string) string {
	if dir == "" {
		return "no config dir of their own"
	}
	return "config dir " + dir
}

// accountMoved says why a step of tool on account ("" for none) would now
// run on another configuration than at creation, "" when it would not or
// nothing was recorded for it (a workflow stored before AccountDirs).
func accountMoved(dirs map[string]string, tool, account, group string) string {
	was, ok := dirs[accountKey(tool, account)]
	if !ok {
		return ""
	}
	now := accountDir(tool, account, group)
	if now == was {
		return ""
	}
	name := func(dir string) string {
		if dir == "" {
			return "no config dir of its own"
		}
		return "config dir " + dir
	}
	if account == "" {
		return fmt.Sprintf("new %s sessions now start from %s, and this workflow was created when they started from %s", tool, name(now), name(was))
	}
	return fmt.Sprintf("account %q now starts %s from %s, and this workflow was created when it started from %s", account, tool, name(now), name(was))
}

// newClaudeCommand is the Claude command a new session of group runs.
func newClaudeCommand(group string) string {
	return session.GetClaudeCommandForInstance(&session.Instance{Tool: "claude", GroupPath: group})
}

// claudeCommandMoved says why a Claude step on account ("" for none)
// cannot run as the workflow was created, "" when it can: a launcher that
// picks the account itself cannot hold a named one, and a command that
// became or stopped being a launcher since creation would move the step to
// another account.
func claudeCommandMoved(was, account, group string) string {
	now := newClaudeCommand(group)
	if was != "" && now != was && (!session.PlainClaudeCommand(now) || !session.PlainClaudeCommand(was)) {
		return fmt.Sprintf("new Claude sessions now run the command %q, and this workflow was created when they ran %q",
			session.RedactLaunchText(now), session.RedactLaunchText(was))
	}
	return launcherConflict(now, account)
}

// launcherConflict says why a Claude step on account ("" for none) would
// not run on it under the configured command cmd, "" when it would: a
// launcher that does not read the config dir agent-deck chose picks the
// account itself.
func launcherConflict(cmd, account string) string {
	if account == "" || session.ClaudeCommandTakesAccount(cmd) {
		return ""
	}
	return fmt.Sprintf("the Claude command %q is a launcher that does not read %s, so it picks the account itself and account %q cannot hold",
		session.RedactLaunchText(cmd), session.ResolvedConfigDirVar, account)
}

// roleMoved says why a step of tool on account would start on another
// account, config dir, provider or billing than the workflow was created
// with in group, "" when it would not, and what the user can do about it.
// A named account cannot hold under a Claude launcher command that picks
// the account itself, nor when the command or an env layer sets the
// tool's login dir to another dir than the account's: creation refuses
// that, and a workflow recorded with it can only be created again.
func roleMoved(spec TaskSpec, tool, account, group string) (why, fix string) {
	if why = roleSettingsMoved(spec, tool, account, group); why != "" {
		return why, "undo that change and retry, or cancel"
	}
	if conflict := session.CredentialDirConflict(tool, account, group); conflict != "" {
		return conflict + ", so a step would not run on that account",
			"undo a change made since the workflow was created and retry, or cancel and create the workflow again"
	}
	return "", ""
}

// roleSettingsMoved says why a step would start on other settings than the
// ones recorded at creation, or under a Claude launcher that picks the
// account itself, "" when it would not.
func roleSettingsMoved(spec TaskSpec, tool, account, group string) string {
	if spec.Launch != nil {
		why := launchMoved(spec.Launch, tool, account, group)
		if why == "" && session.IsClaudeCompatible(tool) {
			why = launcherConflict(newClaudeCommand(group), account)
		}
		return why
	}
	why := ""
	if account == "" && tool == "claude" {
		why = claudeAccountMoved(group, spec.ClaudeConfigDir)
	}
	if why == "" {
		why = accountMoved(spec.AccountDirs, tool, account, group)
	}
	if why == "" && session.IsClaudeCompatible(tool) {
		why = claudeCommandMoved(spec.ClaudeCommand, account, group)
	}
	return why
}

// --- the run ----------------------------------------------------------------

// researchRun is what a research step needs besides the attempts: the
// frozen input and the jobs asked for so far.
type researchRun struct {
	spec *ResearchSpec
	jobs []*ResearchJob
	byID map[string]*ResearchJob
}

func (c *Controller) loadResearch(t *Task) (*researchRun, error) {
	spec, err := t.Spec()
	if err != nil {
		return nil, err
	}
	if spec.Research == nil {
		return nil, fmt.Errorf("task %s of kind research has no research input", t.ID)
	}
	jobs, err := c.Store.View().ResearchJobs(t.WorkflowID)
	if err != nil {
		return nil, err
	}
	run := &researchRun{spec: spec.Research, jobs: jobs, byID: map[string]*ResearchJob{}}
	for _, j := range jobs {
		run.byID[j.ID] = j
	}
	return run, nil
}

// wave is the newest wave of jobs, 0 before the first.
func (r *researchRun) wave() int {
	n := 0
	for _, j := range r.jobs {
		n = max(n, j.Wave)
	}
	return n
}

// jobAttempts are a job's attempts, oldest first.
func jobAttempts(atts []*Attempt, jobID string) []*Attempt {
	var out []*Attempt
	for _, a := range atts {
		if a.Role == RoleResearcher && researchRef(a) == jobID {
			out = append(out, a)
		}
	}
	return out
}

// stepResearch makes at most one transition of a research workflow.
func (c *Controller) stepResearch(ctx context.Context, w *Workflow, t *Task, atts []*Attempt) (bool, error) {
	k, ok := LookupKind(t.Kind)
	if !ok {
		return false, fmt.Errorf("unknown workflow kind %q", t.Kind)
	}
	if changed, err := c.syncKindState(w, atts); changed || err != nil {
		return changed, err
	}
	if released, err := c.releaseEndedLeases(ctx, w, atts); released || err != nil {
		return released, err
	}
	run, err := c.loadResearch(t)
	if err != nil {
		return false, err
	}
	if ended, err := c.endBlockPastBudget(ctx, k, w, t, run, atts); ended || err != nil {
		return ended, err
	}
	for _, a := range atts {
		var progressed bool
		switch a.ExecState {
		case ExecFinished, ExecFailed, ExecCancelled, ExecBlocked:
			continue
		case ExecQueued:
			if w.Paused {
				continue
			}
			progressed, err = c.startResearch(ctx, k, w, t, run, atts, a)
		default:
			progressed, err = c.observeResearch(ctx, k, w, t, run, atts, a)
		}
		if err != nil || progressed {
			return progressed, err
		}
	}
	return c.advanceResearch(ctx, k, w, t, run, atts)
}

// startResearch prepares a step's directory and prompt and starts it: the
// lead's first step launches its session, its later steps are sent to it;
// every other step is a fresh sub-session of the lead. A job that changes
// a device's state first takes the device's lease.
func (c *Controller) startResearch(ctx context.Context, k Kind, w *Workflow, t *Task, run *researchRun, atts []*Attempt, a *Attempt) (bool, error) {
	lead := leadSession(atts)
	if a.Role != RoleLead && lead == "" {
		return false, c.noteWaiting(a, "waiting for the lead's session")
	}
	if a.Role == RoleLead && lead == "" && a.PrevAttemptID != "" {
		// A lead whose launch got no answer may have started all the same:
		// the retry sends its step to that session instead of adopting it
		// without a message.
		id, found, err := c.Sessions.Find(ctx, a.SessionTitle)
		if err != nil {
			return false, fmt.Errorf("looking for session %s: %w", a.SessionTitle, err)
		}
		if found {
			lead = id
		}
	}
	var leadInfo SessionInfo
	if lead != "" {
		info, err := c.Sessions.Info(ctx, lead)
		if err != nil {
			return false, err
		}
		if !info.Exists && a.Role != RoleLead {
			return true, c.blockAttempt(w, a, ExecBlocked, errLeadDeleted.Error())
		}
		leadInfo = info
	}
	// A default, a config dir, an account's config dir or a Claude
	// launcher set since creation would move this step onto another
	// account: a new session starts in the workflow's group, a step sent
	// to the lead runs in the lead's session wherever it is now.
	spec, err := t.Spec()
	if err != nil {
		return false, err
	}
	group, why, fix := leadGroup(w, t), "", ""
	if a.Role == RoleLead && lead != "" && leadInfo.Group != "" && leadInfo.Group != group {
		if why, _ = roleMoved(spec, a.Assignment.Tool, a.Assignment.Account, leadInfo.Group); why != "" {
			why, fix = fmt.Sprintf("the lead's session was moved to group %q, where %s", leadInfo.Group, why), "undo that change and retry, or cancel"
		}
	} else {
		why, fix = roleMoved(spec, a.Assignment.Tool, a.Assignment.Account, group)
	}
	if why != "" {
		return true, c.blockAttempt(w, a, ExecBlocked, why+"; it does not change accounts: "+fix)
	}
	if a.Role == RoleLead && lead != "" {
		// Launched without an account, the lead got the one new sessions
		// got then: the one recorded at creation, which roleMoved has kept.
		account, known := a.Assignment.Account, true
		if account == "" {
			id, ok := spec.Launch[accountKey(a.Assignment.Tool, "")]
			account, known = id[session.LaunchAccount], ok
		}
		if why := leadSessionChanged(leadInfo, a.Assignment.Tool, account, known); why != "" {
			return true, c.blockAttempt(w, a, ExecBlocked, why+"; its next step would run there: undo that change (session set) and retry, or cancel")
		}
	}
	if err := os.MkdirAll(a.Workspace, 0o755); err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the step's directory: "+err.Error())
	}
	if a.Role == RoleResearcher {
		job := run.byID[researchRef(a)]
		if job == nil {
			return true, c.blockAttempt(w, a, ExecBlocked, "its research job "+researchRef(a)+" is missing; cancel the workflow")
		}
		if wait := c.researcherWait(ctx, run.spec.Budget, atts, a); wait != "" {
			return false, c.noteWaiting(a, wait)
		}
		if job.Request.Active {
			if wait, err := c.takeDeviceLeases(w, a, job); err != nil || wait != "" {
				if err != nil {
					return false, err
				}
				return false, c.noteWaiting(a, wait)
			}
		}
	}
	prompt, err := c.researchPrompt(k, w, t, run, atts, a)
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the step: "+err.Error()+"; fix it, then retry")
	}
	path, err := writePrompt(a, prompt)
	if err != nil {
		return false, err
	}
	if a.Role == RoleLead && lead != "" {
		return c.sendLead(ctx, w, a, lead, path)
	}
	ls := LaunchSpec{Path: a.Workspace, Tool: a.Assignment.Tool, Account: a.Assignment.Account, Model: a.Assignment.Model,
		Effort: a.Assignment.Effort, MessageFile: path, Parent: lead, Group: group, ReadOnly: true}
	switch {
	case session.IsClaudeCompatible(ls.Tool):
		ls.ReadDirs, _ = c.researchReadDirs(w, run, a)
	case session.IsCodexCompatible(ls.Tool):
		if ls.Profile, ls.ProfileFile, err = c.codexAccess(w, spec, run, a, group); err != nil {
			return true, c.blockAttempt(w, a, ExecBlocked, "preparing what the step may reach: "+err.Error()+"; fix it, then retry")
		}
	}
	if a.Role == RoleLead {
		ls.Parent = ""
	}
	return c.dispatch(ctx, w, a, ls)
}

// leadSessionChanged says why the lead's own session would run its next
// step on another account or configuration than the workflow launched it
// with (tool on account, when the account is known): a tool, an account,
// a command, a wrapper or extra arguments set on it since (session set),
// which its next restart runs. "" when none was, or agent-deck did not
// say.
func leadSessionChanged(info SessionInfo, tool, launched string, known bool) string {
	account := func(a string) string {
		if a == "" {
			return "no account of its own"
		}
		return fmt.Sprintf("account %q", a)
	}
	switch {
	case info.Tool == "":
		return ""
	case info.Tool != tool:
		return fmt.Sprintf("the lead's session now runs %s, and the workflow launched it with %s", info.Tool, tool)
	case known && info.Account != launched:
		return fmt.Sprintf("the lead's session is now on %s, and the workflow launched it on %s", account(info.Account), account(launched))
	case info.Command != "" && info.Command != tool:
		return fmt.Sprintf("the lead's session now runs the command %q, and the workflow launched it with %s", session.RedactLaunchText(info.Command), tool)
	case info.Wrapper != "":
		return fmt.Sprintf("the lead's session now runs under the wrapper %q", session.RedactLaunchText(info.Wrapper))
	case len(info.ExtraArgs) > 0:
		return fmt.Sprintf("the lead's session now passes the extra arguments %q", session.RedactLaunchText(strings.Join(info.ExtraArgs, " ")))
	}
	return ""
}

// researchReadDirs are the directories a read-only Claude step reads
// besides its own, a document by its directory; one that is gone is left
// out, as Claude does not start with it. A researcher reads the question
// and the sources the user named: the directory the research started
// from, the repositories and the paths, never the workflow's own files
// (the lead's plan with its hypotheses, the other jobs, the evidence). In
// the first wave a source whose directory holds the workflow's files,
// links resolved, is left out too, and returned in left. Every other step
// reads the workflow's files as well.
func (c *Controller) researchReadDirs(w *Workflow, run *researchRun, a *Attempt) (dirs, left []string) {
	own := filepath.Join(c.Root, w.ID)
	var paths []string
	if a.Role == RoleResearcher {
		paths = append(paths, filepath.Join(c.researchDir(w), "context"))
	} else {
		paths = append(paths, own)
	}
	firstWave := false
	if job := run.byID[researchRef(a)]; a.Role == RoleResearcher && job != nil {
		firstWave = job.Wave == 1
	}
	if spec := run.spec; spec != nil {
		paths = append(paths, spec.Directory)
		for _, r := range spec.Repos {
			paths = append(paths, r.Path)
		}
		paths = append(paths, spec.Paths...)
	}
	ownReal := resolvedPath(own)
	for i, p := range paths {
		fi, err := os.Stat(p)
		if err != nil || !filepath.IsAbs(p) {
			continue
		}
		dir := p
		if !fi.IsDir() {
			dir = filepath.Dir(p)
		}
		dir = filepath.Clean(dir)
		if firstWave && i > 0 {
			if rel, err := filepath.Rel(resolvedPath(dir), ownReal); err == nil && filepath.IsLocal(rel) {
				if !slices.Contains(left, p) {
					left = append(left, p)
				}
				continue
			}
		}
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs, left
}

// researcherWait says why a researcher must wait before it starts, "" when
// it may: at most max_parallel researchers work at once, and every
// researcher counts until it is known to be done. A running one counts; a
// finished one while its agent is still in its turn (a report read once it
// settled); one that failed or was cancelled while its session could not
// be stopped (a rerun's predecessor, a job the user retries), which this
// stops again on every pass; a blocked one whose session is not gone; and
// any whose session cannot be told.
func (c *Controller) researcherWait(ctx context.Context, b ResearchBudget, atts []*Attempt, a *Attempt) string {
	var busy []string
	for _, p := range atts {
		if p.ID == a.ID || p.Role != RoleResearcher {
			continue
		}
		switch p.ExecState {
		case ExecQueued:
			continue
		case ExecFinished:
			if c.stepIdle(ctx, p) {
				continue
			}
		case ExecFailed, ExecCancelled:
			if c.stepGone(ctx, p) || c.stopStep(ctx, p) {
				continue
			}
		case ExecBlocked:
			if c.stepGone(ctx, p) {
				continue
			}
		}
		busy = append(busy, p.ID)
	}
	if len(busy) < max(b.MaxParallel, 1) {
		return ""
	}
	return fmt.Sprintf("waiting for a researcher's place: at most %d work at once, and %s %s not known to be done (in its turn, or its session not stopped)",
		b.MaxParallel, strings.Join(busy, ", "), map[bool]string{true: "is", false: "are"}[len(busy) == 1])
}

// deviceResource is the lease of a machine or device.
func deviceResource(target string) string {
	return "device:" + strings.ToLower(strings.TrimSpace(target))
}

// takeDeviceLeases takes the lease of every target of a job that changes
// their state, all or none. It returns why the job must wait when another
// step holds one.
func (c *Controller) takeDeviceLeases(w *Workflow, a *Attempt, job *ResearchJob) (string, error) {
	var devices []string
	for _, target := range job.Request.Targets {
		devices = append(devices, deviceResource(target))
	}
	return c.takeLeases(w, a, "research job "+job.ID+" changes its state", devices)
}

// observeResearch reads the report of a running step once its agent's turn
// is over and accepts it when it holds up against the evidence. A lead
// step that cannot be used goes back to the lead once; any other step runs
// once more, then a job fails and a step the workflow cannot go without
// blocks it.
func (c *Controller) observeResearch(ctx context.Context, k Kind, w *Workflow, t *Task, run *researchRun, atts []*Attempt, a *Attempt) (bool, error) {
	if settling, err := c.reportSettling(ctx, a); err != nil || settling {
		return false, err
	}
	path := filepath.Join(a.ArtifactsDir, ReportFile)
	var status, summary, why string
	var accepted any
	var err error
	switch {
	case a.Role == RoleResearcher:
		var r FindingsReport
		r, err = ReadFindingsReport(path, a)
		if err == nil {
			err = checkFindings(r, run.byID[researchRef(a)])
		}
		if err == nil {
			err = checkReach(r, run.spec)
		}
		status, summary, accepted = r.Status, r.Summary, r
	case a.Role == RoleAnalyst:
		var r GapsReport
		r, err = ReadGapsReport(path, a)
		if err == nil && r.Status == "done" {
			err = checkGaps(r, c.researchLedger(w, run, atts), run.spec)
		}
		status, summary, accepted = r.Status, r.Summary, r
	case a.Role == RoleSynthesizer:
		var r SynthesisReport
		r, err = ReadSynthesisReport(path, a)
		if err == nil && r.Status == "done" {
			l := c.researchLedger(w, run, atts)
			if err = checkSynthesis(r, l); err == nil {
				err = c.freezeVersion(w, run, a, l, mergeContradictions(l.Contradictions, r.Contradictions))
			}
		}
		status, summary, accepted = r.Status, r.Summary, r
	case a.Role == RoleAuditor:
		var r AuditReport
		r, err = ReadAuditReport(path, a)
		if err == nil && r.Status != "blocked" {
			err = c.checkAuditOf(w, run, atts, a, r)
		}
		status, summary, accepted = r.Status, r.Summary, r
	case a.Phase == PhasePlan:
		var r ResearchPlanReport
		r, err = ReadResearchPlanReport(path, a)
		if err == nil && r.Status == "done" {
			why = checkPlan(r, run.spec)
		}
		status, summary, accepted = r.Status, r.Summary, r
	case a.Phase == PhaseDirect:
		var r DirectionReport
		r, err = ReadDirectionReport(path, a)
		if err == nil && r.Status == "done" {
			why = checkDirection(r, run.spec, c.researchLedger(w, run, atts))
		}
		status, summary, accepted = r.Status, r.Summary, r
	default:
		return false, fmt.Errorf("no research step for %s in phase %s", a.Role, a.Phase)
	}
	if a.Role != RoleLead {
		end := func(reason string) error {
			return c.closeResearchStep(ctx, k, w, t, run.spec.Budget, atts, a, reason, true)
		}
		switch {
		case errors.Is(err, ErrNoReport):
			return c.watchSubAgent(ctx, w, a, end)
		case err != nil:
			return true, end("its report is not valid: " + err.Error())
		case status == "blocked" && a.Role != RoleResearcher:
			// The agent saw why it cannot go on; running it again would
			// meet the same wall.
			return true, c.closeResearchStep(ctx, k, w, t, run.spec.Budget, atts, a, "it could not go on: "+summary, false)
		}
	} else {
		switch {
		case errors.Is(err, ErrNoReport):
			return c.watchAgent(ctx, w, a)
		case err != nil:
			return c.sendBack(ctx, k, w, t, atts, a, "the report is not valid: "+err.Error())
		case status == "blocked":
			return true, c.blockAttempt(w, a, ExecBlocked, "the lead asks: "+summary+"; answer in its session, then retry")
		case why != "":
			return c.sendBack(ctx, k, w, t, atts, a, why)
		}
	}
	if err := os.MkdirAll(filepath.Dir(c.acceptedPath(w, a)), 0o755); err != nil {
		return false, fmt.Errorf("creating the accepted reports directory: %w", err)
	}
	if err := writeJSONFile(c.acceptedPath(w, a), accepted); err != nil {
		return false, err
	}
	verdict, reason := AccAccepted, ""
	switch {
	case status == "incomplete":
		verdict, reason = AccInconclusive, "incomplete: "+summary
	case status == "blocked": // a researcher that could not go on: what it found still counts
		verdict, reason = AccInconclusive, "it could not go on: "+summary
	}
	// A job that changes a device keeps its lease while its agent is still
	// in its turn (a report read once it settled): releaseEndedLeases frees
	// it when the turn is over.
	free := true
	if job := run.byID[researchRef(a)]; a.Role == RoleResearcher && job != nil && job.Request.Active {
		free = c.stepIdle(ctx, a)
	}
	err = c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFinished, verdict, c.now(), reason
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if err := releaseOrKeep(tx, w, a, !free, "its agent is still in its turn"); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "finished", map[string]any{"role": a.Role, "phase": a.Phase, "ref": researchRef(a),
			"status": status, "summary": summary})
	})
	if err != nil {
		return false, err
	}
	c.writeLedger(w, run, atts)
	return true, nil
}

// closeResearchStep ends a step under the lead that gave no usable report
// and stops its session. It runs once more when rerun allows, it has not
// already and the step budget has room for it; after that a job fails (the
// wave goes on without it), an analysis the budget cannot repeat gives way
// to the synthesis, and any other step blocks the workflow: it cannot go
// on without it. A device lease stays with the step until its session is
// known to be gone (releaseEndedLeases).
func (c *Controller) closeResearchStep(ctx context.Context, k Kind, w *Workflow, t *Task, b ResearchBudget, atts []*Attempt, a *Attempt, reason string, rerun bool) error {
	stopped := c.stopStep(ctx, a)
	release := func(tx *Tx) error {
		return releaseOrKeep(tx, w, a, !stopped, "its session is not known to be stopped")
	}
	// A step the budget cannot run again (a retry included) does not wait
	// for one: the research ends with what it has (finishWithin).
	noRoom := !rerunFits(b, atts, a)
	if noRoom {
		reason += fmt.Sprintf("; the budget's %d steps leave no room to run it again", b.MaxSteps)
	}
	if rerun && !researchRanTwice(atts, a) && !noRoom {
		next := c.newResearchAttempt(w, t, k, len(atts)+1, a.Role, a.Phase, k.slotOf(a), researchRef(a))
		next.PrevAttemptID, next.SubjectAttemptID = a.ID, a.SubjectAttemptID
		return c.Store.Update(func(tx *Tx) error {
			a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), ranOnceMore+reason
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			if err := release(tx); err != nil {
				return err
			}
			if err := tx.InsertAttempt(next); err != nil {
				return err
			}
			return tx.AddEvent(w.ID, next.ID, "rerun", map[string]any{"of": a.ID, "why": reason})
		})
	}
	switch {
	case a.Role == RoleResearcher:
		return c.Store.Update(func(tx *Tx) error {
			a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), "the job failed: "+reason
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			if err := release(tx); err != nil {
				return err
			}
			return tx.AddEvent(w.ID, a.ID, "job_failed", map[string]any{"job": researchRef(a), "why": reason})
		})
	case noRoom:
		return c.finishWithin(ctx, k, w, t, atts, a, reason, release)
	}
	return c.blockAttempt(w, a, ExecBlocked, "the "+k.slotOf(a).Name+" step gave no usable report ("+reason+"); retry runs it again, or cancel")
}

// endBlockPastBudget ends a blocked step that the budget has no room to
// run again: a retry would be refused, so the research does not wait for
// one, whatever blocked it (a usage limit, a moved account, a question).
// A step whose agent ended its turn without a report waits for a retry
// the same way, and ends the same way. A researcher's job fails and its
// wave goes on; any other step ends as finishWithin says.
func (c *Controller) endBlockPastBudget(ctx context.Context, k Kind, w *Workflow, t *Task, run *researchRun, atts []*Attempt) (bool, error) {
	b := run.spec.Budget
	for _, a := range atts {
		silent := a.ExecState == ExecWaitingInput && a.Reason == reasonNoReport
		if (a.ExecState != ExecBlocked && !silent) || waveBlocked(a) || rerunFits(b, atts, a) {
			continue
		}
		reason := "it was blocked (" + a.Reason + ")"
		if silent {
			reason = "it waited for a retry (" + a.Reason + ")"
		}
		if a.Role == RoleLead {
			return true, c.finishWithin(ctx, k, w, t, atts, a, reason+fmt.Sprintf("; the budget's %d steps leave no room to run it again", b.MaxSteps), nil)
		}
		return true, c.closeResearchStep(ctx, k, w, t, b, atts, a, reason, false)
	}
	return false, nil
}

// stepsAfter is how many steps must still fit after a's step for the
// workflow to reach an audited answer: the synthesis and its audits, after
// the plan a job and after the analysis the lead's decision. The analysis
// and the lead's decision are not needed: when they do not fit, the
// synthesis comes first.
func stepsAfter(b ResearchBudget, atts []*Attempt, a *Attempt) int {
	left := reserveLeft(b, atts)
	switch {
	case a.Role == RoleLead && a.Phase == PhasePlan, a.Role == RoleAnalyst:
		return 1 + left
	case a.Role == RoleSynthesizer: // its round is in the reserve
		return max(0, left-1)
	}
	return left
}

// rerunFits reports whether a's step may run once more within the step
// budget.
func rerunFits(b ResearchBudget, atts []*Attempt, a *Attempt) bool {
	return len(atts)+1+stepsAfter(b, atts, a) <= b.MaxSteps
}

// skipToSynthesis ends a step the synthesis can go without (the analysis
// or the lead's decision) that the budget cannot run again, and starts the
// synthesis, recording why research stopped.
func (c *Controller) skipToSynthesis(k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt, reason string) error {
	a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), reason
	stop := &researchStop{Code: StopBudget, By: "controller", Step: a.ID,
		Detail: "the " + k.slotOf(a).Name + " step gave no usable report (" + reason + ")"}
	next := c.newResearchAttempt(w, t, k, len(atts)+1, RoleSynthesizer, PhaseSynthesize, k.Synthesizer, fmt.Sprintf("r%d", synthRounds(atts)+1))
	_, err := c.nextResearch(w, t, PhaseSynthesize, stop, next, a)
	return err
}

// stopStep stops a step's session and reports whether it is known to be
// gone.
func (c *Controller) stopStep(ctx context.Context, a *Attempt) bool {
	id, ok := c.stepSession(ctx, a)
	if !ok {
		return false
	}
	if id == "" {
		return true
	}
	if err := c.Sessions.Stop(ctx, id); err != nil {
		wfLog.Warn("workflow_substep_stop_failed", slog.String("attempt", a.ID), slog.String("error", err.Error()))
		return false
	}
	return c.stepState(ctx, a, id, sessionEnded)
}

// stepIdle reports whether a finished step's agent is done: its turn is
// over or its session gone.
func (c *Controller) stepIdle(ctx context.Context, a *Attempt) bool {
	id, ok := c.stepSession(ctx, a)
	if !ok {
		return false
	}
	return id == "" || c.stepState(ctx, a, id, func(i SessionInfo) bool { return sessionEnded(i) || sessionTurnOver(i) })
}

// stepGone reports whether a step's session is gone, without stopping it.
func (c *Controller) stepGone(ctx context.Context, a *Attempt) bool {
	id, ok := c.stepSession(ctx, a)
	if !ok {
		return false
	}
	return id == "" || c.stepState(ctx, a, id, sessionEnded)
}

// stepSession is the id of a step's session: the one its launch returned,
// else the one with its title, which a launch that failed after creating
// the session leaves behind; "" when there is none. ok is false when it
// cannot be told.
func (c *Controller) stepSession(ctx context.Context, a *Attempt) (id string, ok bool) {
	if a.SessionID != "" || a.SessionTitle == "" {
		return a.SessionID, true
	}
	id, found, err := c.Sessions.Find(ctx, a.SessionTitle)
	if err != nil {
		wfLog.Warn("workflow_substep_find_failed", slog.String("attempt", a.ID), slog.String("error", err.Error()))
		return "", false
	}
	if !found {
		return "", true
	}
	return id, true
}

func (c *Controller) stepState(ctx context.Context, a *Attempt, id string, test func(SessionInfo) bool) bool {
	info, err := c.Sessions.Info(ctx, id)
	if err != nil {
		wfLog.Warn("workflow_substep_info_failed", slog.String("attempt", a.ID), slog.String("error", err.Error()))
		return false
	}
	return test(info)
}

// releaseOrKeep releases a step's leases or, when keep, records each one
// it keeps for releaseEndedLeases.
func releaseOrKeep(tx *Tx, w *Workflow, a *Attempt, keep bool, why string) error {
	if !keep {
		return releaseLeases(tx, a.ID)
	}
	leases, err := tx.Leases()
	if err != nil {
		return err
	}
	for _, l := range leases {
		if l.AttemptID == a.ID {
			if err := tx.AddEvent(w.ID, a.ID, "lease_kept", map[string]any{"resource": l.Resource, "why": why}); err != nil {
				return err
			}
		}
	}
	return nil
}

// releaseEndedLeases releases a device lease that a research step kept
// after it ended, once its agent can no longer act: a finished step's turn
// is over, any other step's session is stopped. Until then it stops that
// session again on every pass, except the session of a launch that gave no
// answer: that one waits for the user's retry or cancel, which stop it. It
// runs while the workflow is ready or blocked too; Cancel takes over after
// that.
func (c *Controller) releaseEndedLeases(ctx context.Context, w *Workflow, atts []*Attempt) (bool, error) {
	leases, err := c.Store.View().Leases()
	if err != nil {
		return false, err
	}
	for _, l := range leases {
		a := byID(atts, l.AttemptID)
		if l.WorkflowID != w.ID || a == nil || (!a.ExecState.Terminal() && a.ExecState != ExecBlocked) {
			continue
		}
		gone := false
		switch {
		case a.ExecState == ExecFinished:
			gone = c.stepIdle(ctx, a)
		case a.ExecState == ExecBlocked && a.SessionID == "":
			gone = c.stepGone(ctx, a)
		default:
			gone = c.stopStep(ctx, a)
		}
		if !gone {
			continue
		}
		return true, c.Store.Update(func(tx *Tx) error {
			if err := releaseLeases(tx, a.ID); err != nil {
				return err
			}
			return tx.AddEvent(w.ID, a.ID, "lease_released", map[string]any{"why": "its agent can no longer act"})
		})
	}
	return false, nil
}

// researchRanTwice reports whether a's step already ran once more: the same
// role on the same job, wave, round or version.
func researchRanTwice(atts []*Attempt, a *Attempt) bool {
	for _, p := range atts {
		if p.ID != a.ID && p.Role == a.Role && p.Phase == a.Phase && researchRef(p) == researchRef(a) &&
			p.ExecState == ExecFailed && strings.HasPrefix(p.Reason, ranOnceMore) {
			return true
		}
	}
	return false
}

// --- checks of the lead's steps ---------------------------------------------

// checkPlan checks the lead's plan: the question kept verbatim, what is
// actually needed, the subquestions with at least one mandatory, every
// hypothesis with what would contradict it, completion criteria, and a
// first wave of jobs that each hold up.
func checkPlan(r ResearchPlanReport, spec *ResearchSpec) string {
	if strings.TrimSpace(r.Question) != strings.TrimSpace(spec.Question) {
		return "the plan must keep the question verbatim, and its question differs from the user's"
	}
	if strings.TrimSpace(r.Need) == "" {
		return "the plan does not say what information the user actually needs"
	}
	if strings.TrimSpace(r.Language) == "" {
		return "the plan does not name the language of the answer"
	}
	if spec.Language != "" && !strings.EqualFold(strings.TrimSpace(r.Language), spec.Language) {
		return "the user asked for the answer in " + spec.Language + ", and the plan names " + r.Language
	}
	ids := map[string]bool{}
	mandatory := false
	for i, q := range r.Subquestions {
		if strings.TrimSpace(q.ID) == "" || ids[q.ID] || strings.TrimSpace(q.Text) == "" {
			return fmt.Sprintf("subquestion %d has no text, or a missing or repeated id", i+1)
		}
		ids[q.ID] = true
		mandatory = mandatory || q.Mandatory
	}
	if !mandatory {
		return "the plan has no mandatory subquestion: say what the answer cannot go without"
	}
	for i, h := range r.Hypotheses {
		if strings.TrimSpace(h.ID) == "" || strings.TrimSpace(h.Statement) == "" || strings.TrimSpace(h.Disconfirming) == "" {
			return fmt.Sprintf("hypothesis %d needs an id, a statement and the evidence that would contradict it", i+1)
		}
	}
	if len(trimmed(r.Completion)) == 0 {
		return "the plan has no completion criteria"
	}
	if len(r.Jobs) == 0 {
		return "the plan asks for no research jobs"
	}
	for i, j := range r.Jobs {
		if err := checkJobRequest(j, false, spec, nil); err != nil {
			return fmt.Sprintf("job %d: %s", i+1, err.Error())
		}
		if h := hypothesisIn(j.Question+"\n"+j.Scope, r.Hypotheses); h != "" {
			return fmt.Sprintf("job %d gives the first wave hypothesis %s in its question or scope: state the job neutrally, so the first wave explores independently", i+1, h)
		}
		for _, src := range j.Sources {
			if h := hypothesisIn(src, r.Hypotheses); h != "" {
				return fmt.Sprintf("job %d spells hypothesis %s in its source %q: name only where to look, so the first wave explores independently", i+1, h, src)
			}
		}
		for _, q := range j.Subquestions {
			if !ids[q] {
				return fmt.Sprintf("job %d serves subquestion %q, which the plan does not have", i+1, q)
			}
		}
	}
	return ""
}

// hypothesisIn is the id of the first hypothesis text names, by its id or
// by its statement, "" when it names none. Words count whatever separates
// them ("the-driver-resets" names "the driver resets"). An id without a
// letter, or a statement of fewer than three words, is too common to tell.
func hypothesisIn(text string, hs []PlanHypothesis) string {
	words := func(s string) string {
		return " " + strings.Join(strings.Fields(strings.ToLower(strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return ' '
		}, s))), " ") + " "
	}
	in := words(text)
	for _, h := range hs {
		id := strings.TrimSpace(h.ID)
		if strings.IndexFunc(id, unicode.IsLetter) >= 0 && strings.Contains(in, words(id)) {
			return id
		}
		if st := words(h.Statement); len(strings.Fields(st)) >= 3 && strings.Contains(in, strings.TrimSpace(st)) {
			return id
		}
	}
	return ""
}

// checkDirection checks the lead's decision after a wave or an audit.
func checkDirection(r DirectionReport, spec *ResearchSpec, l Ledger) string {
	switch r.Decision {
	case DecisionResearch:
		if len(r.Jobs) == 0 {
			return "the decision is research but it asks for no jobs"
		}
		ev := evidenceSet(l)
		for i, j := range r.Jobs {
			if err := checkJobRequest(j, true, spec, ev); err != nil {
				return fmt.Sprintf("job %d: %s", i+1, err.Error())
			}
		}
	case DecisionSynthesize:
		if !stopReasons[r.Stop] {
			return "say why research stops: stop is one of " + strings.ReplaceAll(stopReasonsByTheLeads, " ", ", ")
		}
	default:
		return fmt.Sprintf("decision %q is neither research nor synthesize", r.Decision)
	}
	return ""
}

// --- versions and the audit -------------------------------------------------

// draftPath is where a synthesis writes its version of the answer.
func draftPath(a *Attempt) string { return filepath.Join(a.ArtifactsDir, ResultFile) }

// freezeVersion copies a synthesis's draft to the workflow's versions: the
// audit checks that copy, and the delivered answer is that copy.
func (c *Controller) freezeVersion(w *Workflow, run *researchRun, a *Attempt, l Ledger, xs []Contradiction) error {
	b, err := os.ReadFile(draftPath(a))
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return fmt.Errorf("the answer %s is missing or empty", draftPath(a))
	}
	for _, line := range strings.Split(run.spec.Question, "\n") {
		if line = strings.TrimSpace(line); line != "" && !bytes.Contains(b, []byte(line)) {
			return fmt.Errorf("the answer must quote the question verbatim, and it lacks %q", line)
		}
	}
	if err := contradictionsNamed(b, xs); err != nil {
		return err
	}
	if err := citationsResolve(b, l); err != nil {
		return err
	}
	path := c.versionPath(w, a.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating the versions directory: %w", err)
	}
	if err := atomicfile.WriteFileDurable(path, b, 0o644); err != nil {
		return fmt.Errorf("keeping the version: %w", err)
	}
	return nil
}

// versionSHA is the hash of a frozen version.
func (c *Controller) versionSHA(w *Workflow, synthID string) (string, []byte, error) {
	b, err := os.ReadFile(c.versionPath(w, synthID))
	if err != nil {
		return "", nil, fmt.Errorf("reading version %s: %w", synthID, err)
	}
	return BytesSHA256(b), b, nil
}

// checkAuditOf checks an audit against the version it was given.
func (c *Controller) checkAuditOf(w *Workflow, run *researchRun, atts []*Attempt, a *Attempt, r AuditReport) error {
	synth := byID(atts, a.SubjectAttemptID)
	if synth == nil {
		return fmt.Errorf("the synthesis %s it audits is missing", a.SubjectAttemptID)
	}
	sha, _, err := c.versionSHA(w, synth.ID)
	if err != nil {
		return err
	}
	var s SynthesisReport
	if err := readJSONLoose(c.acceptedPath(w, synth), &s); err != nil {
		return fmt.Errorf("reading the synthesis it audits: %w", err)
	}
	return checkAudit(r, sha, s.Claims, c.researchLedger(w, run, atts))
}

// --- the ledger -------------------------------------------------------------

// researchLedger builds the ledger from the accepted reports: the plan,
// the newest finished attempt of every job, and the latest analysis,
// synthesis and audit.
func (c *Controller) researchLedger(w *Workflow, run *researchRun, atts []*Attempt) Ledger {
	in := ledgerInput{workflowID: w.ID, question: run.spec.Question}
	read := func(a *Attempt, v any) bool {
		return a != nil && readJSONLoose(c.acceptedPath(w, a), v) == nil
	}
	var plan ResearchPlanReport
	if read(lastFinished(atts, RoleLead, PhasePlan), &plan) {
		in.plan = &plan
	}
	for _, j := range run.jobs {
		jf := jobFindings{job: j}
		ja := jobAttempts(atts, j.ID)
		if len(ja) > 0 {
			jf.latest = ja[len(ja)-1]
		}
		for i := len(ja) - 1; i >= 0; i-- {
			var f FindingsReport
			if ja[i].ExecState == ExecFinished && read(ja[i], &f) {
				jf.from, jf.findings = ja[i], &f
				break
			}
		}
		in.jobs = append(in.jobs, jf)
	}
	latest := lastFinished(atts, RoleAnalyst, PhaseAnalyze)
	for _, a := range atts {
		if a.Role != RoleAnalyst || a.Phase != PhaseAnalyze || a.ExecState != ExecFinished || a == latest {
			continue
		}
		var g GapsReport
		if read(a, &g) {
			in.earlierGaps = append(in.earlierGaps, &g)
		}
	}
	var gaps GapsReport
	if read(latest, &gaps) {
		in.gaps = &gaps
	}
	var synth SynthesisReport
	if read(lastFinished(atts, RoleSynthesizer, PhaseSynthesize), &synth) {
		in.synthesis = &synth
	}
	var audit AuditReport
	if au := lastFinished(atts, RoleAuditor, PhaseAudit); read(au, &audit) {
		in.audit, in.auditOf = &audit, au
	}
	return buildLedger(in)
}

// writeLedger writes the ledger as it stands. It is rebuilt from the
// accepted reports every time, so a failed write is made good by the next.
func (c *Controller) writeLedger(w *Workflow, run *researchRun, atts []*Attempt) {
	path := c.LedgerPath(w)
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = writeJSONFile(path, c.researchLedger(w, run, atts))
	}
	if err != nil {
		wfLog.Warn("research_ledger_write_failed", slog.String("workflow", w.ID), slog.String("error", err.Error()))
	}
}

// --- moving on --------------------------------------------------------------

// researchStop is why research stopped, and who decided it.
type researchStop struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
	By     string `json:"by"`             // lead or controller
	Step   string `json:"step,omitempty"` // the step that decided it
}

// droppedJob is a job the controller did not run, and why.
type droppedJob struct {
	Step     string `json:"step"`
	Index    int    `json:"index"`
	Role     string `json:"role"`
	Question string `json:"question"`
	Why      string `json:"why"`
}

// synthRounds counts the syntheses that finished: the first and every
// revision, a rerun of the same round counted once.
func synthRounds(atts []*Attempt) int {
	rounds := map[string]bool{}
	for _, a := range atts {
		if a.Role == RoleSynthesizer && a.ExecState == ExecFinished {
			rounds[researchRef(a)] = true
		}
	}
	return len(rounds)
}

// reserveLeft is how many steps the synthesis and the audit rounds still
// need.
func reserveLeft(b ResearchBudget, atts []*Attempt) int {
	return max(0, 2*(b.MaxRevisions+1-synthRounds(atts)))
}

// admission is how many jobs a new wave may have, and why no more.
func admission(b ResearchBudget, run *researchRun, atts []*Attempt, wave int) (int, string) {
	if wave > b.MaxWaves {
		return 0, fmt.Sprintf("the budget allows %d waves", b.MaxWaves)
	}
	left := b.MaxJobs - len(run.jobs)
	if left <= 0 {
		return 0, fmt.Sprintf("all %d jobs of the budget are used", b.MaxJobs)
	}
	// max_parallel bounds how many researchers work at once, not how many
	// jobs a wave has: the jobs past it wait their turn (researcherWait).
	n, why := left, fmt.Sprintf("%d of the budget's %d jobs are left", left, b.MaxJobs)
	// The wave, its analysis and the lead's decision, then the synthesis
	// and every audit round that may still come. The analysis and the
	// decision give way to one job: without a job they have nothing to
	// work on, and the synthesis comes first when they do not fit.
	if steps := b.MaxSteps - len(atts) - 2 - reserveLeft(b, atts); steps < n {
		if steps < 1 {
			steps = min(1, b.MaxSteps-len(atts)-reserveLeft(b, atts))
		}
		n, why = max(0, steps), fmt.Sprintf("the budget's %d steps are needed for the synthesis and its audits", b.MaxSteps)
	}
	return n, why
}

// advanceResearch moves a research workflow on once no step of the
// current phase is left running.
func (c *Controller) advanceResearch(ctx context.Context, k Kind, w *Workflow, t *Task, run *researchRun, atts []*Attempt) (bool, error) {
	for _, a := range atts {
		if !a.ExecState.Terminal() {
			return false, nil
		}
	}
	wave := run.wave()
	ref := func(prefix string, n int) string { return fmt.Sprintf("%s%d", prefix, n) }
	step := func(role Role, phase Phase, s Slot, r string) *Attempt {
		a := c.newResearchAttempt(w, t, k, len(atts)+1, role, phase, s, r)
		if role == RoleLead {
			a.Workspace = atts[0].Workspace
		}
		return a
	}
	switch w.Phase {
	case PhasePlan:
		plan := lastFinished(atts, RoleLead, PhasePlan)
		var rep ResearchPlanReport
		if plan == nil || readJSONLoose(c.acceptedPath(w, plan), &rep) != nil {
			return false, nil
		}
		return c.startWave(k, w, t, run, atts, 1, plan, rep.Jobs)
	case PhaseExplore:
		var last *Attempt
		usable, ran := 0, 0
		for _, j := range run.jobs {
			if j.Wave != wave {
				continue
			}
			ja := jobAttempts(atts, j.ID)
			if len(ja) == 0 {
				continue
			}
			last, ran = ja[len(ja)-1], ran+1
			// Every accepted report counts, a blocked one too: a source
			// that cannot be reached is a finding the analysis and the
			// lead weigh.
			if last.ExecState == ExecFinished {
				usable++
			}
		}
		b := run.spec.Budget
		failed := ""
		if usable == 0 && last != nil {
			// A later wave is a finding like any other: the analysis and the
			// lead weigh it, or the synthesis answers from the earlier waves,
			// which gave at least one report (else they had blocked). A
			// first wave that gave nothing waits for the user while a retry
			// fits the budget; past it, the synthesis says what could not be
			// found.
			if wave == 1 && rerunFits(b, atts, last) {
				next := "retry runs this job again, or cancel"
				if ran > 1 {
					next = "retry runs a job of the wave again (by default " + last.ID + "), or cancel"
				}
				return true, c.blockWave(w, last, fmt.Sprintf("no job of wave %d gave a usable report (the last: %s); %s",
					wave, orNone(last.Reason), next))
			}
			if wave == 1 {
				stop := &researchStop{Code: StopBudget, By: "controller", Step: last.ID,
					Detail: fmt.Sprintf("no job of wave 1 gave a usable report (the last: %s), and the budget's %d steps leave no room to run a job again; nothing was found to answer from", orNone(last.Reason), b.MaxSteps)}
				return c.nextResearch(w, t, PhaseSynthesize, stop, step(RoleSynthesizer, PhaseSynthesize, k.Synthesizer, ref("r", synthRounds(atts)+1)))
			}
			failed = fmt.Sprintf("no job of wave %d gave a usable report, and ", wave)
		}
		c.writeLedger(w, run, atts)
		if len(atts)+2+reserveLeft(b, atts) > b.MaxSteps {
			stop := &researchStop{Code: StopBudget, By: "controller", Step: last.ID,
				Detail: fmt.Sprintf("%sthe budget's %d steps leave no room for the analysis and the lead's decision before the synthesis and its audits; the answer rests on what was found", failed, b.MaxSteps)}
			return c.nextResearch(w, t, PhaseSynthesize, stop, step(RoleSynthesizer, PhaseSynthesize, k.Synthesizer, ref("r", synthRounds(atts)+1)))
		}
		return c.nextResearch(w, t, PhaseAnalyze, nil, step(RoleAnalyst, PhaseAnalyze, k.Analyst, ref("w", wave)))
	case PhaseAnalyze:
		if lastFinished(atts, RoleAnalyst, PhaseAnalyze) == nil {
			return false, nil
		}
		c.writeLedger(w, run, atts)
		return c.nextResearch(w, t, PhaseDirect, nil, step(RoleLead, PhaseDirect, k.Lead, ref("w", wave)))
	case PhaseDirect:
		d := lastFinished(atts, RoleLead, PhaseDirect)
		var rep DirectionReport
		if d == nil || readJSONLoose(c.acceptedPath(w, d), &rep) != nil {
			return false, nil
		}
		if rep.Decision == DecisionResearch {
			return c.startWave(k, w, t, run, atts, wave+1, d, rep.Jobs)
		}
		stop := &researchStop{Code: rep.Stop, Detail: rep.StopDetail, By: "lead", Step: d.ID}
		return c.nextResearch(w, t, PhaseSynthesize, stop, step(RoleSynthesizer, PhaseSynthesize, k.Synthesizer, ref("r", synthRounds(atts)+1)))
	case PhaseSynthesize:
		s := lastFinished(atts, RoleSynthesizer, PhaseSynthesize)
		if s == nil {
			return false, nil
		}
		au := step(RoleAuditor, PhaseAudit, k.Auditor, s.ID)
		au.SubjectAttemptID = s.ID
		return c.nextResearch(w, t, PhaseAudit, nil, au)
	case PhaseAudit:
		au := lastFinished(atts, RoleAuditor, PhaseAudit)
		var rep AuditReport
		if au == nil || readJSONLoose(c.acceptedPath(w, au), &rep) != nil {
			return false, nil
		}
		if rep.Passed() {
			return c.researchReady(ctx, w, t, run, atts, au, rep, nil)
		}
		b := run.spec.Budget
		rounds := synthRounds(atts)
		if rounds > b.MaxRevisions || len(atts)+2 > b.MaxSteps {
			return c.researchReady(ctx, w, t, run, atts, au, rep, &researchStop{Code: StopAuditRounds, By: "controller", Step: au.ID,
				Detail: fmt.Sprintf("the audit did not pass after %d revisions of the answer", rounds-1)})
		}
		research := false
		for _, f := range rep.Findings {
			research = research || (f.Significant && f.Fix == "research")
		}
		if n, _ := admission(b, run, atts, wave+1); research && n > 0 {
			return c.nextResearch(w, t, PhaseDirect, nil, step(RoleLead, PhaseDirect, k.Lead, "audit-"+au.ID))
		}
		return c.nextResearch(w, t, PhaseSynthesize, nil, step(RoleSynthesizer, PhaseSynthesize, k.Synthesizer, ref("r", rounds+1)))
	}
	return false, nil
}

// blockWave stops a wave none of whose jobs gave a usable report until the
// user retries one: the newest step of its last job holds the block, and
// keeps its own reason; the workflow says why. A retry of any job of the
// wave lifts it (waveBlocked).
func (c *Controller) blockWave(w *Workflow, last *Attempt, reason string) error {
	return c.Store.Update(func(tx *Tx) error {
		last.ExecState = ExecBlocked
		if err := tx.UpdateAttempt(last); err != nil {
			return err
		}
		w.State, w.Reason = StateBlocked, reason
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, last.ID, string(ExecBlocked), reason)
	})
}

// waveBlocked reports whether a holds the block of its wave (blockWave):
// a researcher's step that ended, then blocked.
func waveBlocked(a *Attempt) bool {
	return a.Role == RoleResearcher && a.ExecState == ExecBlocked && !a.FinishedAt.IsZero()
}

// nextResearch moves to a phase with its first step, recording why
// research stopped when it did; ended are steps whose end it writes in the
// same transaction.
func (c *Controller) nextResearch(w *Workflow, t *Task, phase Phase, stop *researchStop, a *Attempt, ended ...*Attempt) (bool, error) {
	if stop != nil {
		if err := c.writeStop(w, *stop); err != nil {
			return false, err
		}
	}
	return true, c.Store.Update(func(tx *Tx) error {
		for _, e := range ended {
			if err := tx.UpdateAttempt(e); err != nil {
				return err
			}
		}
		w.Phase, t.Phase = phase, phase
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		if err := tx.InsertAttempt(a); err != nil {
			return err
		}
		detail := map[string]any{"phase": phase}
		if stop != nil {
			detail["stop"] = stop
		}
		return tx.AddEvent(w.ID, a.ID, "phase", detail)
	})
}

func (c *Controller) writeStop(w *Workflow, s researchStop) error {
	if err := os.MkdirAll(c.researchDir(w), 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", c.researchDir(w), err)
	}
	return writeJSONFile(c.stopPath(w), s)
}

// startWave turns the jobs a step asked for into a wave: each job a row
// and a queued researcher step, with the phase change, in one transaction.
// A job that repeats one that ran, or was asked twice, is dropped, and so
// is every job past the budget; each with its reason. When nothing is
// left, research stops and the synthesis starts. A step whose jobs were
// already created creates none again.
func (c *Controller) startWave(k Kind, w *Workflow, t *Task, run *researchRun, atts []*Attempt, wave int, origin *Attempt, reqs []JobRequest) (bool, error) {
	prefix := origin.ID + "#"
	for _, j := range run.jobs {
		if strings.HasPrefix(j.Origin, prefix) {
			return false, nil // created by an earlier pass; the phase moved with them
		}
	}
	limit, why := admission(run.spec.Budget, run, atts, wave)
	ran := map[string]string{} // content of a job that ran or runs -> its id
	for _, j := range run.jobs {
		if ja := jobAttempts(atts, j.ID); len(ja) == 0 || ja[len(ja)-1].ExecState != ExecFailed {
			ran[j.DedupeKey] = j.ID
		}
	}
	type pick struct {
		index int
		key   string
		req   JobRequest
	}
	var picked []pick
	var dropped []droppedJob
	repeats := 0
	asked := map[string]bool{}
	for i, r := range reqs {
		key := jobDedupeKey(r)
		reason := ""
		switch {
		case ran[key] != "":
			reason = "repeats job " + ran[key] + " without a change in method or evidence"
			repeats++
		case asked[key]:
			reason = "asked twice in the same step"
		case len(picked) >= limit:
			reason = "over the budget: " + why
		}
		if reason != "" {
			dropped = append(dropped, droppedJob{Step: origin.ID, Index: i + 1, Role: r.Role, Question: r.Question, Why: reason})
			continue
		}
		asked[key] = true
		picked = append(picked, pick{index: i + 1, key: key, req: r})
	}
	if len(picked) == 0 {
		stop := researchStop{Code: StopBudget, Detail: "no further research job fits the budget: " + why, By: "controller", Step: origin.ID}
		if repeats > 0 && repeats == len(reqs) {
			stop = researchStop{Code: StopDiminishing, Detail: "every job asked for repeats one that already ran", By: "controller", Step: origin.ID}
		}
		if err := c.recordDropped(w, origin, dropped); err != nil {
			return false, err
		}
		a := c.newResearchAttempt(w, t, k, len(atts)+1, RoleSynthesizer, PhaseSynthesize, k.Synthesizer, fmt.Sprintf("r%d", synthRounds(atts)+1))
		return c.nextResearch(w, t, PhaseSynthesize, &stop, a)
	}
	return true, c.Store.Update(func(tx *Tx) error {
		existing, err := tx.ResearchJobs(w.ID)
		if err != nil {
			return err
		}
		for _, j := range existing {
			if strings.HasPrefix(j.Origin, prefix) {
				return nil
			}
		}
		var ids []string
		for i, p := range picked {
			job := &ResearchJob{ID: fmt.Sprintf("%s-j%02d", w.ID, len(existing)+i+1), WorkflowID: w.ID, TaskID: t.ID,
				Seq: len(existing) + i + 1, Wave: wave, Role: p.req.Role, Origin: fmt.Sprintf("%s%d", prefix, p.index),
				DedupeKey: p.key, Request: p.req}
			if err := tx.InsertResearchJob(job); err != nil {
				return err
			}
			a := c.newResearchAttempt(w, t, k, len(atts)+1+i, RoleResearcher, PhaseExplore, k.researcher(p.req.Role), job.ID)
			if err := tx.InsertAttempt(a); err != nil {
				return err
			}
			ids = append(ids, job.ID)
		}
		w.Phase, t.Phase = PhaseExplore, PhaseExplore
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		if len(dropped) > 0 {
			if err := tx.AddEvent(w.ID, origin.ID, "research_jobs_dropped", dropped); err != nil {
				return err
			}
		}
		return tx.AddEvent(w.ID, origin.ID, "research_wave", map[string]any{"wave": wave, "jobs": ids})
	})
}

func (c *Controller) recordDropped(w *Workflow, origin *Attempt, dropped []droppedJob) error {
	if len(dropped) == 0 {
		return nil
	}
	return c.Store.Update(func(tx *Tx) error { return tx.AddEvent(w.ID, origin.ID, "research_jobs_dropped", dropped) })
}

// --- retry ------------------------------------------------------------------

// retryResearch reruns a step of a research workflow: one that is blocked
// or waits for the user (the first, or the one named), or a job of the
// running wave that failed, while its wave is still exploring. A job of an
// earlier wave is not rerun: the lead decides whether to ask for it again.
// A rerun is a new attempt in a fresh session; a lead step is sent to the
// lead's session again.
func (c *Controller) retryResearch(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, o RetryOptions) (*Attempt, error) {
	if o.Assignment != nil {
		return nil, errors.New("a built-in workflow has fixed agents; its steps cannot be reassigned")
	}
	k, ok := LookupKind(t.Kind)
	if !ok {
		return nil, fmt.Errorf("unknown workflow kind %q", t.Kind)
	}
	run, err := c.loadResearch(t)
	if err != nil {
		return nil, err
	}
	old := retryTarget(atts, o.Attempt)
	if old == nil && o.Attempt != "" {
		if a := byID(atts, o.Attempt); a != nil && a.Role == RoleResearcher && a.ExecState == ExecFailed {
			job := run.byID[researchRef(a)]
			ja := jobAttempts(atts, researchRef(a))
			switch {
			case job == nil || ja[len(ja)-1] != a:
				return nil, fmt.Errorf("step %s is not the newest attempt of its job", a.ID)
			case w.Phase != PhaseExplore || job.Wave != run.wave():
				return nil, fmt.Errorf("job %s failed in wave %d, which is over; the lead decides in its next step whether to ask for it again", job.ID, job.Wave)
			}
			old = a
		}
	}
	if old == nil {
		if o.Attempt != "" {
			return nil, fmt.Errorf("step %s of workflow %s is not blocked or waiting, nor a failed job of the running wave", o.Attempt, w.ID)
		}
		return nil, fmt.Errorf("workflow %s has no blocked or waiting step to retry", w.ID)
	}
	if lead := leadSession(atts); lead != "" {
		info, err := c.Sessions.Info(ctx, lead)
		if err != nil {
			return nil, err
		}
		if !info.Exists {
			return nil, errLeadDeleted
		}
		if old.Role == RoleLead && sessionEnded(info) {
			return nil, errors.New("the lead's session has ended; start it again in agent-deck (it keeps its conversation), then retry")
		}
	}
	if b := run.spec.Budget; !rerunFits(b, atts, old) {
		return nil, fmt.Errorf("the budget's %d steps leave no room to run step %s again and still synthesize and audit the answer; cancel, or create the research again with more steps",
			b.MaxSteps, old.ID)
	}
	stopped := true
	if old.Role != RoleLead {
		id, ok := c.stepSession(ctx, old)
		if !ok {
			return nil, fmt.Errorf("looking for the session %s", old.SessionTitle)
		}
		if id != "" {
			if err := c.Sessions.Stop(ctx, id); err != nil {
				return nil, fmt.Errorf("stopping %s: %w", old.SessionTitle, err)
			}
			info, err := c.Sessions.Info(ctx, id)
			if err != nil {
				return nil, fmt.Errorf("checking whether %s stopped: %w", old.SessionTitle, err)
			}
			stopped = sessionEnded(info)
		}
	}
	next := c.newResearchAttempt(w, t, k, len(atts)+1, old.Role, old.Phase, k.slotOf(old), researchRef(old))
	next.PrevAttemptID, next.SubjectAttemptID = old.ID, old.SubjectAttemptID
	if old.Role == RoleLead {
		next.Workspace = old.Workspace
	}
	err = c.Store.Update(func(tx *Tx) error {
		if old.ExecState != ExecFailed { // a failed job keeps its reason
			if !waveBlocked(old) {
				old.FinishedAt = c.now()
			}
			old.ExecState = ExecFailed
			if old.Reason == "" {
				old.Reason = "retried"
			}
			if err := tx.UpdateAttempt(old); err != nil {
				return err
			}
		}
		// A retry of any job of a wave that gave nothing lifts its block:
		// the wave waits for the retry, and blocks again if it gives
		// nothing either.
		if job := run.byID[researchRef(old)]; old.Role == RoleResearcher && job != nil {
			for _, b := range atts {
				if b != old && waveBlocked(b) {
					if bj := run.byID[researchRef(b)]; bj != nil && bj.Wave == job.Wave {
						b.ExecState = ExecFailed
						if err := tx.UpdateAttempt(b); err != nil {
							return err
						}
					}
				}
			}
		}
		if stopped { // else releaseEndedLeases frees it once the session is gone
			if err := releaseLeases(tx, old.ID); err != nil {
				return err
			}
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		w.State, w.Reason = StateActive, ""
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, next.ID, "retry", map[string]any{"of": old.ID, "ref": researchRef(old)})
	})
	if err != nil {
		return nil, err
	}
	return next, nil
}

// --- the result -------------------------------------------------------------

// ResearchResult is result.json of a research workflow.
type ResearchResult struct {
	SchemaVersion int    `json:"schema_version"`
	WorkflowID    string `json:"workflow_id"`
	Question      string `json:"question"`
	Language      string `json:"language,omitempty"`
	Depth         string `json:"depth"`
	// Outcome is how far the question is answered; answered only with a
	// passed audit of the delivered version.
	Outcome string `json:"outcome"`
	// SynthesisOutcome is what the synthesis said before the audit.
	SynthesisOutcome string             `json:"synthesis_outcome"`
	Stop             researchStop       `json:"stop_reason"`
	Audit            ResearchAudit      `json:"audit"`
	Claims           map[string]int     `json:"claims"` // by class
	Coverage         []QuestionCoverage `json:"coverage"`
	OpenQuestions    int                `json:"open_questions"`
	// UnresolvedContradictions counts the significant ones.
	UnresolvedContradictions int `json:"unresolved_contradictions"`
	// Contradictions are those significant unresolved contradictions.
	Contradictions []Contradiction   `json:"contradictions"`
	Availability   map[string]int    `json:"source_availability"`
	Budget         ResearchBudget    `json:"budget"`
	Used           ResearchUsed      `json:"used"`
	DroppedJobs    []droppedJob      `json:"dropped_jobs"`
	Files          map[string]string `json:"files"`
}

// ResearchAudit is the audit of the delivered version.
type ResearchAudit struct {
	Attempt string `json:"attempt"`
	Verdict string `json:"verdict"`
	// Passed is a pass that verified at least one claim by its evidence.
	Passed   bool           `json:"passed"`
	Status   string         `json:"status"`
	Version  string         `json:"version_sha256"`
	Checked  []string       `json:"checked"`
	Reopened []string       `json:"reopened"`
	Findings []AuditFinding `json:"findings"`
	Rounds   int            `json:"rounds"` // syntheses audited: the first and every revision
}

// nothingVerified reports whether the audit found no problem and verified
// nothing either: no claim of the answer cites evidence.
func (a ResearchAudit) nothingVerified() bool {
	return !a.Passed && a.Status == "done" && a.Verdict == AuditPass
}

// auditNothingVerified is how such an audit is shown instead of a pass.
const auditNothingVerified = "nothing verified"

// ResearchUsed is what the research used of its budget.
type ResearchUsed struct {
	Waves     int `json:"waves"`
	Jobs      int `json:"jobs"`
	Steps     int `json:"steps"`
	Revisions int `json:"revisions"`
}

// AuditTrailerMarker starts the part of result.md the controller adds
// after the audited answer.
const AuditTrailerMarker = "\n\n---\n\n## Audit (added by the workflow)\n"

// researchReady ends a research workflow with its answer: the audited
// version byte for byte, then the controller's audit trailer; result.json;
// the final ledger. Execution is over whatever the outcome; the outcome
// says how far the question is answered, and only a passed audit of the
// delivered version makes it answered.
func (c *Controller) researchReady(ctx context.Context, w *Workflow, t *Task, run *researchRun, atts []*Attempt, au *Attempt, rep AuditReport, forced *researchStop) (bool, error) {
	synth := byID(atts, au.SubjectAttemptID)
	if synth == nil {
		return true, c.blockAttempt(w, au, ExecBlocked, "the synthesis this audit checked is missing; cancel the workflow")
	}
	sha, body, err := c.versionSHA(w, synth.ID)
	if err != nil {
		return true, c.blockAttempt(w, au, ExecBlocked, "reading the audited answer: "+err.Error()+"; fix it, then retry")
	}
	if sha != rep.ReportSHA256 {
		return true, c.blockAttempt(w, au, ExecBlocked, "the audited answer changed after its audit; retry runs the audit again")
	}
	var s SynthesisReport
	if err := readJSONLoose(c.acceptedPath(w, synth), &s); err != nil {
		return true, c.blockAttempt(w, au, ExecBlocked, "reading the synthesis: "+err.Error()+"; fix it, then retry")
	}
	var stop researchStop
	if forced != nil {
		stop = *forced
	} else if err := readJSONLoose(c.stopPath(w), &stop); err != nil {
		stop = researchStop{Code: StopCriteriaMet, By: "controller", Detail: "no stop was recorded"}
	}
	// A pass that verified no claim by its evidence verified nothing: it is
	// no passed audit, whatever the text states.
	l := c.researchLedger(w, run, atts)
	verified := slices.ContainsFunc(s.Claims, func(cl Claim) bool { return auditVerified(rep, cl, l) })
	audit := ResearchAudit{Attempt: au.ID, Verdict: rep.Verdict, Passed: rep.Passed() && verified, Status: rep.Status, Version: sha,
		Checked: nonNil(rep.Checked), Reopened: nonNil(rep.Reopened), Findings: rep.Findings, Rounds: synthRounds(atts)}
	return true, c.deliverResearch(w, t, run, atts, au, synth, body, s, audit, stop, false, nil)
}

// auditNotRun is the audit status of an answer no audit checked.
const auditNotRun = "not_run"

// finishWithin ends a step that gave no usable report and that the
// budget cannot run again, a, without waiting for the user: the analysis
// and the lead's decision give way to the synthesis; any other step ends
// the research inconclusive, delivering the newest answer with its failed
// audit, unaudited, or, with none, saying that none was written. before
// runs in the same transaction.
func (c *Controller) finishWithin(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt, reason string, before func(*Tx) error) error {
	if a.Role == RoleAnalyst || (a.Role == RoleLead && a.Phase == PhaseDirect) {
		return c.skipToSynthesis(k, w, t, atts, a, reason)
	}
	run, err := c.loadResearch(t)
	if err != nil {
		return err
	}
	a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), reason
	stop := researchStop{Code: StopBudget, By: "controller", Step: a.ID,
		Detail: "the " + k.slotOf(a).Name + " step gave no usable report (" + reason + ")"}
	audit := ResearchAudit{Status: auditNotRun, Checked: []string{}, Reopened: []string{}, Rounds: synthRounds(atts)}
	var s SynthesisReport
	synth := lastFinished(atts, RoleSynthesizer, PhaseSynthesize)
	var body []byte
	if synth != nil {
		// A finished audit of this answer failed (a pass had delivered it):
		// it goes out with it.
		for _, p := range atts {
			var rep AuditReport
			if p.Role == RoleAuditor && p.ExecState == ExecFinished && p.SubjectAttemptID == synth.ID && readJSONLoose(c.acceptedPath(w, p), &rep) == nil {
				audit = ResearchAudit{Attempt: p.ID, Verdict: rep.Verdict, Passed: false, Status: rep.Status, Version: rep.ReportSHA256,
					Checked: nonNil(rep.Checked), Reopened: nonNil(rep.Reopened), Findings: rep.Findings, Rounds: synthRounds(atts)}
			}
		}
		var sha string
		if sha, body, err = c.versionSHA(w, synth.ID); err == nil {
			err = readJSONLoose(c.acceptedPath(w, synth), &s)
		}
		if err != nil {
			wfLog.Warn("research_answer_unreadable", slog.String("attempt", synth.ID), slog.String("error", err.Error()))
			synth, body, s = nil, nil, SynthesisReport{}
		} else if audit.Status == auditNotRun {
			audit.Version = sha
		}
	}
	if synth == nil {
		audit = ResearchAudit{Status: auditNotRun, Checked: []string{}, Reopened: []string{}, Rounds: synthRounds(atts)}
		body = []byte("# No answer\n\n" + quoteBlock(run.spec.Question) + "\n\nThe research ended with no answer: " + stop.Detail + ".\n")
	}
	return c.deliverResearch(w, t, run, atts, a, synth, body, s, audit, stop, true, func(tx *Tx) error {
		if before != nil {
			if err := before(tx); err != nil {
				return err
			}
		}
		return tx.UpdateAttempt(a)
	})
}

// deliverResearch ends a research workflow: it writes result.json, and
// result.md as the answer (synth's version body, nil for none) with what
// the controller adds after it, and makes the workflow ready. at is the
// step whose end delivers it; before runs in the same transaction. An
// answer is answered only with a passed audit, and inconclusive when no
// audit ran or the budget ended the research first (cut).
func (c *Controller) deliverResearch(w *Workflow, t *Task, run *researchRun, atts []*Attempt, at, synth *Attempt, body []byte, s SynthesisReport, audit ResearchAudit, stop researchStop, cut bool, before func(*Tx) error) error {
	passed := audit.Passed
	outcome := s.Outcome
	switch {
	case cut || audit.Status == auditNotRun || synth == nil:
		outcome = OutcomeInconclusive
	case !passed && outcome == OutcomeAnswered:
		outcome = OutcomePartial
	}
	ledger := c.researchLedger(w, run, atts)
	res := ResearchResult{SchemaVersion: 1, WorkflowID: w.ID, Question: run.spec.Question, Language: s.Language, Depth: run.spec.Depth,
		Outcome: outcome, SynthesisOutcome: s.Outcome, Stop: stop, Audit: audit,
		Claims: map[string]int{}, Coverage: s.Coverage, OpenQuestions: len(s.Open), Availability: ledger.Availability,
		Budget: run.spec.Budget, Used: ResearchUsed{Waves: run.wave(), Jobs: len(run.jobs), Steps: len(atts), Revisions: max(0, synthRounds(atts)-1)},
		DroppedJobs: []droppedJob{}, Contradictions: []Contradiction{},
		Files: map[string]string{"report": c.ResultPath(w), "result": c.researchResultJSON(w), "evidence": c.LedgerPath(w)}}
	if synth != nil {
		res.Files["versions"] = filepath.Dir(c.versionPath(w, synth.ID))
		if audit.Status != auditNotRun {
			res.Files["audited_version"] = c.versionPath(w, synth.ID)
		} else {
			res.Files["delivered_version"] = c.versionPath(w, synth.ID)
		}
	}
	if res.Audit.Findings == nil {
		res.Audit.Findings = []AuditFinding{}
	}
	if res.Coverage == nil {
		res.Coverage = []QuestionCoverage{}
	}
	for _, cl := range s.Claims {
		res.Claims[cl.Class]++
	}
	// Counted as the progress counts them: on the ledger, where what the
	// synthesis left out stays as the analysis recorded it.
	for _, x := range ledger.Contradictions {
		if x.Significant && x.Status == "unresolved" {
			res.UnresolvedContradictions++
			res.Contradictions = append(res.Contradictions, x)
		}
	}
	if events, err := c.Store.View().Events(w.ID); err == nil {
		for _, e := range events {
			if e.Kind != "research_jobs_dropped" {
				continue
			}
			var d []droppedJob
			if json.Unmarshal([]byte(e.Detail), &d) == nil {
				res.DroppedJobs = append(res.DroppedJobs, d...)
			}
		}
	}
	if err := writeJSONFile(c.LedgerPath(w), ledger); err != nil {
		return err
	}
	if err := writeJSONFile(res.Files["result"], res); err != nil {
		return err
	}
	doc := append(append([]byte{}, body...), []byte(auditTrailer(res))...)
	if err := atomicfile.WriteFileDurable(c.ResultPath(w), doc, 0o644); err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	headline := outcome + ": "
	switch {
	case synth == nil:
		headline += "no answer was written, so no audit ran"
	case audit.Status == auditNotRun:
		headline += "no audit of the delivered answer ran; nothing in it is verified by the audit"
	case passed:
		headline += "the audit of the delivered answer passed"
	case audit.nothingVerified():
		headline += "no claim of the delivered answer cites evidence, so its audit had nothing to verify; nothing in it is verified by the audit"
	default:
		headline += "the audit of the delivered answer did not pass; nothing in it is verified by the audit"
	}
	headline += "; stopped: " + stop.Code
	acc := AccInconclusive
	if outcome == OutcomeAnswered && passed {
		acc = AccAccepted
	}
	verdict := audit.Verdict
	switch {
	case audit.Status == auditNotRun:
		verdict = auditNotRun
	case audit.nothingVerified():
		verdict = auditNothingVerified
	}
	return c.Store.Update(func(tx *Tx) error {
		if before != nil {
			if err := before(tx); err != nil {
				return err
			}
		}
		t.ExecState, t.Phase, t.Acceptance, t.Reason = ExecFinished, PhaseDone, acc, headline
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		w.State, w.Phase, w.Reason = StateReady, PhaseDone, headline
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, at.ID, "ready", map[string]any{"result": c.ResultPath(w), "outcome": outcome, "stop": stop.Code,
			"audit": verdict, "version": audit.Version})
	})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// auditTrailer is what the controller adds after the audited answer: the
// outcome, why research stopped and what the audit found.
func auditTrailer(r ResearchResult) string {
	var b strings.Builder
	b.WriteString(AuditTrailerMarker + "\n")
	switch {
	case r.Audit.Status == auditNotRun && r.Audit.Version == "":
		b.WriteString("- Audit: **not run**: no answer was written to audit.\n")
	case r.Audit.Status == auditNotRun:
		fmt.Fprintf(&b, "- Audit: **not run** on this answer (sha256 %s): the budget left no step for it. Nothing above is verified by the audit.\n", r.Audit.Version)
	case r.Audit.Passed:
		fmt.Fprintf(&b, "- Audit: **passed**, by a fresh auditor (%s) of exactly this answer (sha256 %s): %d claims checked, %d sources reopened.\n",
			r.Audit.Attempt, r.Audit.Version, len(r.Audit.Checked), len(r.Audit.Reopened))
	case r.Audit.nothingVerified():
		fmt.Fprintf(&b, "- Audit: **nothing verified** (%s) of this answer (sha256 %s): no claim of it cites evidence, so the audit had nothing to verify. No number or statement above is verified.\n",
			r.Audit.Attempt, r.Audit.Version)
	default:
		fmt.Fprintf(&b, "- Audit: **not passed** (%s, %s) of this answer (sha256 %s). Nothing above is verified by the audit; read it with the findings below.\n",
			r.Audit.Attempt, orNone(r.Audit.Verdict), r.Audit.Version)
	}
	fmt.Fprintf(&b, "- Outcome: **%s**", r.Outcome)
	if r.SynthesisOutcome != "" && r.Outcome != r.SynthesisOutcome {
		fmt.Fprintf(&b, " (the synthesis said %s; an answer is answered only with a passed audit, and inconclusive without one)", r.SynthesisOutcome)
	}
	fmt.Fprintf(&b, ".\n- Research stopped: %s (by the %s)", r.Stop.Code, r.Stop.By)
	if r.Stop.Detail != "" {
		fmt.Fprintf(&b, ": %s", r.Stop.Detail)
	}
	fmt.Fprintf(&b, ".\n- Used: %d of %d waves, %d of %d jobs, %d of %d steps, %d of %d revisions.\n",
		r.Used.Waves, r.Budget.MaxWaves, r.Used.Jobs, r.Budget.MaxJobs, r.Used.Steps, r.Budget.MaxSteps, max(0, r.Used.Revisions), r.Budget.MaxRevisions)
	if n := len(r.DroppedJobs); n > 0 {
		fmt.Fprintf(&b, "- Jobs not run: %d (reasons in result.json).\n", n)
	}
	if len(r.Contradictions) > 0 {
		b.WriteString("\nSignificant contradictions left unresolved:\n\n")
		for _, x := range r.Contradictions {
			fmt.Fprintf(&b, "- %s: %s (evidence %s)\n", x.ID, x.Statement, orNoneList(x.Evidence))
		}
	}
	open := append([]AuditFinding{}, r.Audit.Findings...)
	sort.SliceStable(open, func(i, j int) bool { return open[i].Significant && !open[j].Significant })
	if len(open) > 0 {
		b.WriteString("\nAudit findings:\n\n")
		for _, f := range open {
			sig := ""
			if f.Significant {
				sig = " (significant)"
			}
			fmt.Fprintf(&b, "- %s on %s: %s%s — %s\n", f.ID, f.Claim, f.Problem, sig, f.Detail)
		}
	}
	fmt.Fprintf(&b, "\nEvidence: %s · result: %s\n", r.Files["evidence"], r.Files["result"])
	return b.String()
}
