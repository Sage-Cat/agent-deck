package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

func printWorkflowHelp() {
	fmt.Println(`Usage: agent-deck workflow <command> [options]

Run one task through a built-in workflow: a fixed set of agents under one
lead agent, whose session is the parent of the others (see "kinds"), or
through an implementer, a program-run verification and an independent review
with chosen roles. Code workflows end in a local integration commit with
evidence.

Commands:
  kinds        List the built-in workflows with their agents and rough price
  create       Create a workflow and start its driver;
               --kind scientific-writing --target <manuscript> --goal <text>
               [--rules <file>] [--materials <paths>] writes or edits a text
               (a paper, a report, a thesis chapter) from research materials;
               --kind review|review-deep --target <what> reviews a branch's
               change since its base (main, master or the branch it was
               rebased onto), or anything else --target names (files, logs,
               artifacts, a pipeline; empty: the whole project) as it is;
               --kind code --goal <text> --check NAME=CMD implements it;
               --kind refactoring --goal <text> --done-when <criteria>
               [--target <branch>] restructures existing code: maps it,
               freezes the criteria and tests, runs a baseline, at least
               three independent review cycles, a final audit and the full
               suite on the integrated commit (--check and --profile add
               mandatory checks; --goal-file, --done-when-file);
               --kind research --goal <question> answers a question with
               evidence, outside git (--depth quick|deep|exhaustive,
               --context, --repos, --paths, --urls, --tickets, --hosts,
               --period, --restrict, --format, --language, --allow-changes,
               --max-waves, --max-parallel, --max-jobs, --max-revisions,
               --max-steps; all optional)
  run [<id>]   Run a workflow's driver in the foreground until the workflow
               finishes (--once: one pass); without an id, start in the
               background the driver of every workflow that needs one
  list         List workflows
  status <id>  Show one workflow: phase, attempts, evidence, reason
  pause <id>   Stop new steps (running ones continue)
  resume <id>  Allow new steps again
  cancel <id>  Stop this workflow's sessions; keep worktrees, commits and evidence
  retry <id>   Start a new attempt of the blocked or waiting step
               (--code/--review/--think <assignment> to run it with another assignment;
               --step <attempt id> to pick one when several wait, or a research
               job that failed in the running wave); a refactoring workflow
               held at an exhausted limit gets one more of it
  approve <id> --gate baseline|device
               Refactoring: accept the original code's failures as known
               baseline failures, or allow the device suite to run
  assign <id> --role code|review|think <assignment>
               Change a role's assignment for steps that have not started
  report <id>  Export report.json and report.md (--out <dir>)
  release-lease <resource>
               Free a resource a verifier kept after ending without a summary,
               once you have checked that it is free
  presets      List the role presets from [workflow.presets]
  exec-check   Run a verification (started by the controller in its own session)
  read-commands
               Serve a research step the read commands of its workflow
               (started by the step's agent)

Role assignments are tool[:account[:model[:effort]]], for example
  --code codex::gpt-6.2-sol:xhigh   --review claude:personal`)
}

// The driver lock and the refusals name this build, in every command and
// the TUI.
func init() { workflow.BuildVersion = Version }

func handleWorkflow(profile string, args []string) {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printWorkflowHelp()
		return
	}
	var err error
	switch args[0] {
	case "create":
		err = workflowCreate(profile, args[1:])
	case "run":
		err = workflowRun(profile, args[1:])
	case "list", "ls":
		err = workflowList(profile, args[1:])
	case "status", "show":
		err = workflowStatus(profile, args[1:])
	case "pause", "resume":
		err = workflowOneID(profile, args[0], args[1:])
	case "cancel":
		err = workflowCancel(profile, args[1:])
	case "retry":
		err = workflowRetry(profile, args[1:])
	case "approve":
		err = workflowApprove(profile, args[1:])
	case "assign":
		err = workflowAssign(profile, args[1:])
	case "report", "export":
		err = workflowReport(profile, args[1:])
	case "release-lease":
		err = workflowReleaseLease(profile, args[1:])
	case "presets":
		err = workflowPresets(args[1:])
	case "kinds":
		err = workflowKinds(args[1:])
	case "exec-check":
		err = workflowExecCheck(args[1:])
	case "read-commands":
		err = workflowReadCommands(args[1:])
	default:
		err = fmt.Errorf("unknown workflow command %q (see agent-deck workflow help)", args[0])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
}

// openWorkflowController opens the profile's workflow state with a
// controller that drives this binary.
func openWorkflowController(profile string) (*workflow.Controller, func(), error) {
	return workflow.OpenController(profile, workflow.SelfExe())
}

// parseAssignment reads tool[:account[:model[:effort]]].
func parseAssignment(s string) (workflow.Assignment, error) { return workflow.ParseAssignment(s) }

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ", ") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// workflowProfilePath resolves a profile name to its file.
func workflowProfilePath(name string) (string, error) {
	dir, err := agentpaths.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "workflow-profiles", name+".toml"), nil
}

func workflowCreate(profile string, args []string) error {
	fs := flag.NewFlagSet("workflow create", flag.ContinueOnError)
	repo := fs.String("repo", ".", "Repository (any directory inside it). Research: the directory it starts from, read only; need not be a repository")
	target := fs.String("target", "", "Code: the branch the result is for (default: the repository's current branch). Review: what to review, a branch (compared with its base: main, master or the branch it was rebased onto) or any text naming files, logs, artifacts or a pipeline (default: the whole project). Writing: the manuscript, a path in the repository (required; created when missing). Refactoring: the branch the result is for (default: the current branch)")
	goal := fs.String("goal", "", "What to achieve. Research: the question, kept verbatim; the answer is in its language")
	goalFile := fs.String("goal-file", "", "Read the goal (research: the question) from a file")
	doneWhen := fs.String("done-when", "", "Acceptance criteria in words (refactoring: the success criteria, required)")
	doneWhenFile := fs.String("done-when-file", "", "Read the acceptance criteria from a file")
	kind := fs.String("kind", "feature", "A built-in workflow (code, review, review-deep, scientific-writing, research, refactoring; see `workflow kinds`), or feature, bugfix, refactor or docs for an implementation workflow with chosen roles")
	title := fs.String("title", "", "Short title (default: first line of the goal)")
	profName := fs.String("profile", "", "Workflow profile name (<config>/workflow-profiles/<name>.toml)")
	profFile := fs.String("profile-file", "", "Workflow profile file")
	preset := fs.String("preset", "", "Role preset from [workflow.presets] (default: [workflow] default_preset)")
	think := fs.String("think", "", "Planner: tool[:account[:model[:effort]]], or none (overrides the preset)")
	code := fs.String("code", "", "Implementer: tool[:account[:model[:effort]]] (overrides the preset)")
	review := fs.String("review", "", "Reviewer: tool[:account[:model[:effort]]] (overrides the preset)")
	fixLimit := fs.Int("fix-limit", -1, "Fix iterations allowed after the first review (default: [workflow] fix_limit, else 2)")
	group := fs.String("group", "", "Agent-deck group of the lead (default: the group of the session running this command, else the repository's)")
	noDriver := fs.Bool("no-driver", false, "Do not start the workflow's driver; start it with `agent-deck workflow run <id>`")
	jsonOut := fs.Bool("json", false, "Output as JSON")
	rules := fs.String("rules", "", "Writing only: file with the writing rules (default: the goal states them)")
	var materials stringList
	fs.Var(&materials, "materials", "Writing only: research materials, paths in the repository; repeatable or comma-separated (default: the whole repository)")
	var checks stringList
	fs.Var(&checks, "check", "Extra check NAME=SHELL-COMMAND, run by the verifier (repeatable)")
	rf := addResearchFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *goalFile != "" {
		b, err := os.ReadFile(*goalFile)
		if err != nil {
			return fmt.Errorf("reading goal file: %w", err)
		}
		*goal = string(b)
	}
	if *doneWhenFile != "" {
		if *doneWhen != "" {
			return fmt.Errorf("give --done-when or --done-when-file, not both")
		}
		b, err := os.ReadFile(*doneWhenFile)
		if err != nil {
			return fmt.Errorf("reading done-when file: %w", err)
		}
		*doneWhen = string(b)
	}
	mats, err := writingInputs(*kind, *target, *rules, materials)
	if err != nil {
		return err
	}
	research, err := rf.options(*kind)
	if err != nil {
		return err
	}
	var prof workflow.Profile
	path := *profFile
	if path == "" && *profName != "" {
		var err error
		if path, err = workflowProfilePath(*profName); err != nil {
			return err
		}
	}
	if path != "" {
		var err error
		if prof, err = workflow.LoadProfile(path); err != nil {
			return err
		}
	}
	if prof.Name == "" {
		prof.Name = *profName
	}
	for _, c := range checks {
		name, cmd, ok := strings.Cut(c, "=")
		if !ok {
			return fmt.Errorf("--check %q: want NAME=SHELL-COMMAND", c)
		}
		prof.Checks = append(prof.Checks, workflow.Check{Name: name, Argv: []string{"sh", "-c", cmd}})
	}
	k, builtIn := workflow.LookupKind(*kind)
	if builtIn && (*preset != "" || *think != "" || *code != "" || *review != "") {
		return fmt.Errorf("workflow %s has fixed agents: drop --preset, --think, --code and --review, or use --kind feature", k.ID)
	}
	if builtIn && k.Family != workflow.FamilyCode && k.Family != workflow.FamilyRefactoring {
		if k.Family == workflow.FamilyResearch && (len(checks) > 0 || path != "") {
			return fmt.Errorf("--kind %s runs no checks: drop --check, --profile and --profile-file", k.ID)
		}
		return workflowCreateKind(profile, k, *repo, *title, *target, *goal, *doneWhen, *rules, mats, research, workflowGroup(profile, *group), *noDriver, *jsonOut)
	}
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	var roles workflow.Roles
	presetUsed := ""
	if !builtIn {
		if roles, presetUsed, err = workflow.ResolveRoles(cfg.Workflow, workflow.RoleChoice{Preset: *preset, Think: *think, Code: *code, Review: *review}); err != nil {
			return err
		}
	}
	if *fixLimit < 0 {
		*fixLimit = workflow.DefaultFixLimit(cfg.Workflow)
	}
	limit := *fixLimit
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	repoAbs, err := filepath.Abs(*repo)
	if err != nil {
		return err
	}
	w, err := c.Create(context.Background(), workflow.CreateOptions{Title: *title, Repo: repoAbs, TargetRef: *target, Goal: *goal,
		DoneWhen: *doneWhen, Kind: *kind, Profile: prof, ProfileName: prof.Name, Roles: roles, Preset: presetUsed, FixLimit: &limit,
		Group: workflowGroup(profile, *group)})
	if err != nil {
		return err
	}
	if builtIn && k.Family == workflow.FamilyRefactoring {
		if *jsonOut {
			d, derr := createdDriver(c, w.ID, *noDriver)
			return printWorkflowJSON(map[string]any{"success": true, "id": w.ID, "kind": k.ID, "title": w.Title, "repo": w.RepoPath,
				"target": w.TargetRef, "base_commit": w.BaseCommit, "state": w.State, "agents": k.Agents(), "result": c.ResultPath(w),
				"user_checks": len(prof.Checks), "driver": driverJSON(d, derr)})
		}
		fmt.Printf("Created %s workflow %s (%s) on %s at %.12s\n", k.Title, w.ID, w.Title, w.TargetRef, w.BaseCommit)
		fmt.Printf("  agents: %s\n  result: %s\n", k.Agents(), c.ResultPath(w))
		printDriverStarted(c, w.ID, *noDriver)
		return nil
	}
	if *jsonOut {
		d, derr := createdDriver(c, w.ID, *noDriver)
		return printWorkflowJSON(map[string]any{"success": true, "id": w.ID, "title": w.Title, "repo": w.RepoPath,
			"target": w.TargetRef, "base_commit": w.BaseCommit, "state": w.State, "preset": presetUsed, "roles": w.Roles,
			"driver": driverJSON(d, derr)})
	}
	fmt.Printf("Created workflow %s (%s) on %s at %.12s\n", w.ID, w.Title, w.TargetRef, w.BaseCommit)
	if w.Roles.Think != nil {
		fmt.Printf("  think:  %s\n", w.Roles.Think)
	}
	fmt.Printf("  code:   %s\n  review: %s\n", w.Roles.Code, w.Roles.Review)
	printDriverStarted(c, w.ID, *noDriver)
	return nil
}

// workflowCreateKind creates a built-in workflow: its agents are fixed, so
// it takes only the task and what to work on.
func workflowCreateKind(profile string, k workflow.Kind, repo, title, target, goal, doneWhen, rules string, materials []string,
	research *workflow.ResearchOptions, group string, noDriver, jsonOut bool) error {
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	repoAbs, err := filepath.Abs(repo)
	if err != nil {
		return err
	}
	w, err := c.Create(context.Background(), workflow.CreateOptions{Title: title, Repo: repoAbs, TargetRef: target,
		Goal: goal, DoneWhen: doneWhen, Kind: k.ID, Group: group, Rules: rules, Materials: materials, Research: research})
	if err != nil {
		return err
	}
	if k.Family == workflow.FamilyResearch {
		return printResearchCreated(c, k, w, noDriver, jsonOut)
	}
	var spec workflow.TaskSpec
	if v, err := c.Load(w.ID); err == nil && v.Task != nil {
		spec, _ = v.Task.Spec()
	}
	if jsonOut {
		d, derr := createdDriver(c, w.ID, noDriver)
		out := map[string]any{"success": true, "id": w.ID, "kind": k.ID, "title": w.Title, "repo": w.RepoPath,
			"target": w.TargetRef, "base_ref": spec.Against, "head": spec.Head, "base_commit": w.BaseCommit, "state": w.State,
			"agents": k.Agents(), "result": c.ResultPath(w), "driver": driverJSON(d, derr)}
		if k.Family == workflow.FamilyWriting {
			out["manuscript"], out["rules"], out["materials"] = w.TargetRef, spec.Rules, spec.Materials
		}
		return printWorkflowJSON(out)
	}
	if k.Family == workflow.FamilyWriting {
		fmt.Printf("Created %s workflow %s (%s): manuscript %s\n", k.Title, w.ID, w.Title, w.TargetRef)
		fmt.Printf("  agents: %s\n  result: %s\n", k.Agents(), c.ResultPath(w))
		printDriverStarted(c, w.ID, noDriver)
		return nil
	}
	if w.BaseCommit != "" {
		fmt.Printf("Created %s workflow %s (%s): %s since its base %s (merge base %.12s)\n", k.Title, w.ID, w.Title, w.TargetRef, spec.Against, w.BaseCommit)
	} else {
		fmt.Printf("Created %s workflow %s (%s): %s, reviewed as it is at %.12s (no diff)\n", k.Title, w.ID, w.Title,
			workflow.ReviewSubject(w.TargetRef), spec.Head)
	}
	fmt.Printf("  agents: %s\n  result: %s\n", k.Agents(), c.ResultPath(w))
	printDriverStarted(c, w.ID, noDriver)
	return nil
}

// writingInputs checks the flags that belong to the writing workflow: --rules
// and --materials only go with it, and it needs --target, the manuscript. It
// returns the materials, one path each: a value may list several, comma-separated.
func writingInputs(kind, target, rules string, materials stringList) ([]string, error) {
	var paths []string
	for _, m := range materials {
		for _, p := range strings.Split(m, ",") {
			if p = strings.TrimSpace(p); p != "" {
				paths = append(paths, p)
			}
		}
	}
	if kind != workflow.KindWriting {
		if strings.TrimSpace(rules) != "" || len(paths) > 0 {
			return nil, fmt.Errorf("--rules and --materials are for --kind %s", workflow.KindWriting)
		}
		return nil, nil
	}
	if strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("--kind %s needs --target: the manuscript, a path in the repository (created when missing)", workflow.KindWriting)
	}
	return paths, nil
}

// writingSummary is the outcome a finished writing workflow's reason starts
// with (completed, evidence_gaps, ...): its first word, without the colon.
func writingSummary(reason string) string {
	if i := strings.IndexAny(reason, ": "); i >= 0 {
		return reason[:i]
	}
	return reason
}

func workflowKinds(args []string) error {
	fs := flag.NewFlagSet("workflow kinds", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "Output as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	kinds := workflow.Catalog()
	if *jsonOut {
		out := []map[string]any{}
		for _, k := range kinds {
			out = append(out, map[string]any{"id": k.ID, "title": k.Title, "summary": k.Summary, "price": k.Price,
				"agents": k.Agents(), "lead": k.Lead.Assignment, "family": k.Family, "needs": k.Needs})
		}
		return printWorkflowJSON(out)
	}
	for _, k := range kinds {
		fmt.Printf("%-12s %s  %s\n  %s\n  agents: %s\n\n", k.ID, k.Title, k.Price, k.Summary, k.Agents())
	}
	fmt.Println("Prices are rough estimates at list API prices; subscription use is not billed this way.")
	return nil
}

func printWorkflowJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// workflowRun runs one workflow's driver in the foreground, under the
// workflow's own lock: a second driver of the same workflow exits at once.
// Without an id it starts the driver of every workflow that needs one.
func workflowRun(profile string, args []string) error {
	fs := flag.NewFlagSet("workflow run", flag.ContinueOnError)
	once := fs.Bool("once", false, "Run one pass and exit")
	interval := fs.Duration("interval", 5*time.Second, "Time between passes")
	if err := fs.Parse(reorderPositionalLast(fs, args)); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("usage: agent-deck workflow run [<id>] [--once] [--interval <duration>]")
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	if fs.NArg() == 0 {
		if *once {
			return fmt.Errorf("--once runs one pass of one workflow: give its id")
		}
		drivers, err := c.EnsureDrivers(c.ProcessStarter())
		ids := make([]string, 0, len(drivers))
		for id := range drivers {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			fmt.Printf("%s  driver %s\n", id, drivers[id])
		}
		if len(ids) == 0 {
			fmt.Println("No workflow needs a driver.")
		}
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = c.RunWorkflow(ctx, fs.Arg(0), *interval, *once)
	if errors.Is(err, workflow.ErrDriverBusy) {
		// Two starters raced (TUIs, create): the other one drives it.
		fmt.Fprintf(os.Stderr, "workflow %s already has a driver\n", fs.Arg(0))
		return nil
	}
	return err
}

// workflowGroup is the group a new workflow's lead goes to: the one given,
// else the group of the agent-deck session running this command (an agent
// that starts a workflow keeps it next to itself), else "" for the
// repository's group.
func workflowGroup(profile, given string) string {
	if g := strings.TrimSpace(given); g != "" {
		return g
	}
	id := strings.TrimSpace(os.Getenv("AGENTDECK_INSTANCE_ID"))
	if id == "" {
		return ""
	}
	_, instances, _, err := loadSessionData(profile)
	if err != nil {
		return ""
	}
	for _, inst := range instances {
		if inst.ID == id {
			return inst.GroupPath
		}
	}
	return ""
}

// createdDriver starts a new workflow's driver unless noDriver.
func createdDriver(c *workflow.Controller, id string, noDriver bool) (workflow.Driver, error) {
	if noDriver {
		w, t, err := c.WorkflowAndTask(id)
		if err != nil {
			return workflow.Driver{}, err
		}
		return c.DriverOf(w, t), nil
	}
	return c.EnsureDriver(id, c.ProcessStarter())
}

// printDriverStarted starts a new workflow's driver unless noDriver, and
// says what runs it.
func printDriverStarted(c *workflow.Controller, id string, noDriver bool) {
	if noDriver {
		fmt.Printf("Start its driver with `agent-deck workflow run %s`.\n", id)
		return
	}
	d, err := c.EnsureDriver(id, c.ProcessStarter())
	if err != nil {
		fmt.Printf("Its driver did not start (%v): run `agent-deck workflow run %s`.\n", err, id)
		return
	}
	fmt.Printf("  driver: %s, log %s\n", d, filepath.Join(c.Root, id, "driver.log"))
}

// ensureDriverAfter starts a workflow's driver again after an action that
// gives it work, such as a retry of a failed workflow.
func ensureDriverAfter(c *workflow.Controller, id string) {
	if _, err := c.EnsureDriver(id, c.ProcessStarter()); err != nil {
		fmt.Fprintf(os.Stderr, "Its driver did not start (%v): run `agent-deck workflow run %s`.\n", err, id)
	}
}

func driverJSON(d workflow.Driver, err error) map[string]any {
	out := map[string]any{"running": d.Running, "started": d.Started, "state": d.String()}
	if d.PID > 0 {
		out["pid"], out["version"] = d.PID, d.Version
	}
	if d.Blocked != "" {
		out["blocked"] = d.Blocked
	}
	if d.Done {
		out["finished"] = true
	}
	if err != nil {
		out["error"] = err.Error()
	}
	return out
}

func workflowList(profile string, args []string) error {
	fs := flag.NewFlagSet("workflow list", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "Output as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	wfs, err := c.Store.View().Workflows()
	if err != nil {
		return err
	}
	if *jsonOut {
		out := []map[string]any{}
		for _, w := range wfs {
			out = append(out, workflowJSON(w))
		}
		return printWorkflowJSON(out)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATE\tPHASE\tTITLE")
	for _, w := range wfs {
		state := string(w.State)
		if w.Paused {
			state += " (paused)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", w.ID, state, w.Phase, w.Title)
	}
	return tw.Flush()
}

func workflowJSON(w *workflow.Workflow) map[string]any {
	return map[string]any{
		"id": w.ID, "title": w.Title, "repo": w.RepoPath, "target": w.TargetRef, "base_commit": w.BaseCommit,
		"state": w.State, "phase": w.Phase, "paused": w.Paused, "reason": w.Reason, "verification": w.Verification,
		"result_commit": w.ResultCommit, "result_branch": w.ResultBranch, "roles": w.Roles,
		"profile": w.ProfileName, "profile_digest": w.ProfileDigest, "fix_limit": w.FixLimit,
		"created_at": w.CreatedAt, "updated_at": w.UpdatedAt,
	}
}

func workflowStatus(profile string, args []string) error {
	fs := flag.NewFlagSet("workflow status", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "Output as JSON")
	if err := fs.Parse(reorderPositionalLast(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: agent-deck workflow status <id> [--json]")
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	v := c.Store.View()
	w, err := v.Workflow(fs.Arg(0))
	if err != nil {
		return err
	}
	tasks, err := v.Tasks(w.ID)
	if err != nil {
		return err
	}
	var atts []*workflow.Attempt
	if len(tasks) > 0 {
		if atts, err = v.Attempts(tasks[0].ID); err != nil {
			return err
		}
	}
	reportError := c.ReportDeliveryError(w.ID)
	if *jsonOut {
		out := workflowJSON(w)
		if reportError != "" {
			out["report_delivery_error"] = reportError
		}
		var list []map[string]any
		for _, a := range atts {
			rs, _ := v.Receipts(a.ID)
			fsx, _ := v.Findings(a.ID)
			list = append(list, map[string]any{
				"id": a.ID, "seq": a.Seq, "role": a.Role, "phase": a.Phase, "exec_state": a.ExecState, "verdict": a.Verdict,
				"reason": a.Reason, "assignment": a.Assignment, "session_id": a.SessionID, "session_title": a.SessionTitle,
				"dispatch_state": a.DispatchState, "workspace": a.Workspace, "branch": a.Branch, "candidate_commit": a.CandidateCommit,
				"snapshot_id": a.SnapshotID, "independence": a.Independence, "artifacts_dir": a.ArtifactsDir,
				"receipts": rs, "findings": fsx,
			})
		}
		out["attempts"] = list
		if len(tasks) > 0 && workflow.IsReviewKind(tasks[0].Kind) {
			out["kind"], out["result"] = tasks[0].Kind, c.ResultPath(w)
			if spec, err := tasks[0].Spec(); err == nil {
				out["base_ref"], out["head"] = spec.Against, spec.Head
			}
		} else if len(tasks) > 0 && workflow.IsWritingKind(tasks[0].Kind) {
			out["kind"], out["result"], out["manuscript"] = tasks[0].Kind, c.ResultPath(w), w.TargetRef
			if w.State == workflow.StateReady {
				out["summary"] = writingSummary(w.Reason)
			}
			if spec, err := tasks[0].Spec(); err == nil {
				out["rules"], out["materials"] = spec.Rules, spec.Materials
			}
		} else if len(tasks) > 0 && workflow.IsResearchKind(tasks[0].Kind) {
			out["kind"], out["result"] = tasks[0].Kind, c.ResultPath(w)
			if p, err := c.ResearchProgress(w.ID); err == nil {
				out["research"] = p
			} else {
				out["research_error"] = err.Error()
			}
		} else if len(tasks) > 0 && workflow.IsRefactoringKind(tasks[0].Kind) {
			out["kind"], out["result"] = tasks[0].Kind, c.ResultPath(w)
			if p, err := c.RefactorProgress(w); err == nil {
				out["refactoring"] = p
			} else {
				out["refactoring_error"] = err.Error()
			}
		} else if len(tasks) > 0 && workflow.IsCatalogKind(tasks[0].Kind) {
			out["kind"] = tasks[0].Kind
		}
		if len(tasks) > 0 {
			out["task"] = map[string]any{"id": tasks[0].ID, "phase": tasks[0].Phase, "exec_state": tasks[0].ExecState,
				"acceptance": tasks[0].Acceptance, "fix_iterations": tasks[0].FixIterations}
			out["driver"] = driverJSON(c.DriverOf(w, tasks[0]), nil)
		}
		return printWorkflowJSON(out)
	}
	fmt.Printf("%s  %s\n", w.ID, w.Title)
	review := len(tasks) > 0 && workflow.IsReviewKind(tasks[0].Kind)
	var spec workflow.TaskSpec
	if review {
		spec, _ = tasks[0].Spec()
	}
	switch {
	case review && w.BaseCommit == "":
		fmt.Printf("  repo     %s  (subject: %s, no diff)\n", w.RepoPath, workflow.ReviewSubject(w.TargetRef))
	case review:
		fmt.Printf("  repo     %s  (target %s since its base %s, merge base %s)\n", w.RepoPath, w.TargetRef, spec.Against, shortCommit(w.BaseCommit))
	case len(tasks) > 0 && workflow.IsWritingKind(tasks[0].Kind):
		fmt.Printf("  repo     %s  (manuscript %s, base %s)\n", w.RepoPath, w.TargetRef, shortCommit(w.BaseCommit))
	case len(tasks) > 0 && !workflow.KindNeeds(tasks[0].Kind).Git:
		fmt.Printf("  dir      %s  (%s, outside git)\n", w.RepoPath, tasks[0].Kind)
	default:
		fmt.Printf("  repo     %s  (target %s, base %s)\n", w.RepoPath, w.TargetRef, shortCommit(w.BaseCommit))
	}
	state := string(w.State)
	if w.Paused {
		state += ", paused"
	}
	fmt.Printf("  state    %s, phase %s\n", state, w.Phase)
	if reportError != "" {
		fmt.Printf("  report delivery failed: %s\n", reportError)
	}
	if len(tasks) > 0 {
		fmt.Printf("  driver   %s\n", c.DriverOf(w, tasks[0]))
	}
	if w.Reason != "" {
		fmt.Printf("  reason   %s\n", w.Reason)
	}
	if w.ResultCommit != "" {
		if w.Verification == "" {
			fmt.Printf("  result   %s on %s\n", shortCommit(w.ResultCommit), w.ResultBranch)
		} else {
			fmt.Printf("  result   %s on %s (%s)\n", shortCommit(w.ResultCommit), w.ResultBranch, w.Verification)
		}
	}
	if len(tasks) > 0 && workflow.IsReviewKind(tasks[0].Kind) {
		fmt.Printf("  kind     %s\n  result   %s\n", tasks[0].Kind, c.ResultPath(w))
	} else if len(tasks) > 0 && workflow.IsWritingKind(tasks[0].Kind) {
		fmt.Printf("  kind     %s\n  report   %s\n", tasks[0].Kind, c.ResultPath(w))
		if w.State == workflow.StateReady {
			fmt.Printf("  summary  %s\n", writingSummary(w.Reason))
		}
		if spec, err := tasks[0].Spec(); err == nil {
			if spec.Rules != "" {
				fmt.Printf("  rules    %s\n", spec.Rules)
			}
			if len(spec.Materials) > 0 {
				fmt.Printf("  sources  %s\n", strings.Join(spec.Materials, ", "))
			}
		}
	} else if len(tasks) > 0 && workflow.IsResearchKind(tasks[0].Kind) {
		fmt.Printf("  kind     %s\n  result   %s\n", tasks[0].Kind, c.ResultPath(w))
		printResearchStatus(c, w)
	} else if len(tasks) > 0 && workflow.IsRefactoringKind(tasks[0].Kind) {
		fmt.Printf("  kind     %s\n  result   %s\n", tasks[0].Kind, c.ResultPath(w))
		printRefactoringStatus(c, w)
	} else if len(tasks) > 0 && workflow.IsCatalogKind(tasks[0].Kind) {
		fmt.Printf("  kind     %s\n", tasks[0].Kind)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "\n  #\tROLE\tPHASE\tSTATE\tVERDICT\tWHO\tCOMMIT\tSESSION")
	for _, a := range atts {
		who := "verifier"
		if a.Assignment.Tool != "" {
			who = a.Assignment.Tool + "/" + orDefaultAccount(a.Assignment.Account)
			if a.Assignment.Model != "" {
				who += "/" + a.Assignment.Model
			}
		}
		fmt.Fprintf(tw, "  %d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", a.Seq, a.Role, a.Phase, a.ExecState, a.Verdict, who,
			shortCommit(a.CandidateCommit), a.SessionTitle)
	}
	return tw.Flush()
}

func orDefaultAccount(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

func shortCommit(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return c
}

// reorderPositionalLast moves positional arguments after the flags, so
// "status <id> --json" parses like "status --json <id>". A flag that takes a
// value keeps it: "retry <id> --step <attempt>".
func reorderPositionalLast(fs *flag.FlagSet, args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if strings.Contains(name, "=") {
			continue
		}
		if f := fs.Lookup(name); f != nil && !isBoolFlag(f) && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	if len(pos) == 0 {
		return flags
	}
	return append(append(flags, "--"), pos...)
}

func isBoolFlag(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// workflowExecCheck is the verifier: it runs the checks of one spec file and
// writes receipts and the summary. The controller starts it in its own
// session so a closed TUI never kills a running build or testbed run.
func workflowExecCheck(args []string) error {
	fs := flag.NewFlagSet("workflow exec-check", flag.ContinueOnError)
	specPath := fs.String("spec", "", "Check spec file written by the controller")
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := os.ReadFile(*specPath)
	if err != nil {
		return fmt.Errorf("reading check spec: %w", err)
	}
	var spec workflow.CheckRunSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		return fmt.Errorf("decoding check spec: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	fmt.Printf("verifying %s (%s) for workflow %s\n", shortCommit(spec.Candidate), spec.Phase, spec.WorkflowID)
	sum, err := workflow.RunChecks(ctx, spec)
	if err != nil {
		return err
	}
	for _, c := range sum.Checks {
		fmt.Printf("  %-24s %s (%d/%d)\n", c.Name, c.Outcome, c.Passed, c.Required)
	}
	fmt.Printf("verdict: %s %s\n", sum.Verdict, sum.Reason)
	return nil
}

func workflowOneID(profile, verb string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: agent-deck workflow %s <id>", verb)
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	if verb == "pause" {
		err = c.Pause(args[0])
	} else {
		err = c.Resume(args[0])
	}
	if err == nil {
		fmt.Printf("%s: %sd\n", args[0], verb)
		if verb == "resume" {
			ensureDriverAfter(c, args[0])
		}
	}
	return err
}

func workflowCancel(profile string, args []string) error {
	fs := flag.NewFlagSet("workflow cancel", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "Output as JSON")
	if err := fs.Parse(reorderPositionalLast(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: agent-deck workflow cancel <id>")
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	res, err := c.Cancel(context.Background(), fs.Arg(0))
	if err != nil {
		return err
	}
	if *jsonOut {
		return printWorkflowJSON(res)
	}
	fmt.Printf("%s: cancelled; stopped %d session(s), released %d lease(s)\n", fs.Arg(0), len(res.Stopped), len(res.Released))
	if len(res.Kept) > 0 {
		fmt.Printf("kept leases (a session did not confirm the stop): %s\n", strings.Join(res.Kept, ", "))
	}
	fmt.Println("Worktrees, branches, commits and evidence are kept.")
	return nil
}

func workflowRetry(profile string, args []string) error {
	fs := flag.NewFlagSet("workflow retry", flag.ContinueOnError)
	var specs = map[string]*string{
		"code":   fs.String("code", "", "Run the retried implementer step with this assignment"),
		"review": fs.String("review", "", "Run the retried review step with this assignment"),
		"think":  fs.String("think", "", "Run the retried planning step with this assignment"),
	}
	step := fs.String("step", "", "The attempt id of the step to retry, when several are blocked or waiting")
	if err := fs.Parse(reorderPositionalLast(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: agent-deck workflow retry <id> [--code|--review|--think <assignment>]")
	}
	opts := workflow.RetryOptions{Attempt: *step}
	for _, v := range specs {
		if *v == "" {
			continue
		}
		if opts.Assignment != nil {
			return fmt.Errorf("give at most one new assignment")
		}
		as, err := parseAssignment(*v)
		if err != nil {
			return err
		}
		opts.Assignment = &as
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	a, err := c.Retry(context.Background(), fs.Arg(0), opts)
	if err != nil {
		return err
	}
	if a == nil {
		// A refactoring workflow's hold was lifted: a limit raised by one,
		// or a gate to check again.
		fmt.Printf("%s: the hold is lifted; the workflow goes on\n", fs.Arg(0))
		ensureDriverAfter(c, fs.Arg(0))
		return nil
	}
	fmt.Printf("%s: new attempt %s (%s, %s) queued\n", fs.Arg(0), a.ID, a.Role, a.Phase)
	ensureDriverAfter(c, fs.Arg(0))
	return nil
}

// workflowApprove records the user's approval of a refactoring gate.
func workflowApprove(profile string, args []string) error {
	fs := flag.NewFlagSet("workflow approve", flag.ContinueOnError)
	gate := fs.String("gate", "", "The gate to approve: baseline (the original code's failures become known baseline failures) or device (the device suite may run)")
	if err := fs.Parse(reorderPositionalLast(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 || (*gate != "baseline" && *gate != "device") {
		return fmt.Errorf("usage: agent-deck workflow approve <id> --gate baseline|device")
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	digest, err := c.Approve(context.Background(), fs.Arg(0), *gate)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s gate approved (digest %.16s)\n", fs.Arg(0), *gate, digest)
	ensureDriverAfter(c, fs.Arg(0))
	return nil
}

// printRefactoringStatus prints where a refactoring workflow is: the
// phase, the cycles against their minimum, the baseline, the findings, the
// gates and what holds it.
func printRefactoringStatus(c *workflow.Controller, w *workflow.Workflow) {
	p, err := c.RefactorProgress(w)
	if err != nil {
		fmt.Printf("  refactoring record unreadable: %v\n", err)
		return
	}
	fmt.Printf("  cycle    %d (passed %d / minimum %d, at most %d), repair round %d of %d\n", p.Cycle, p.CyclesPassed, p.MinCycles,
		p.MaxCycles, p.Round, p.Repairs)
	if p.Candidate != "" {
		fmt.Printf("  candidate %s\n", shortCommit(p.Candidate))
	}
	fmt.Printf("  baseline %s\n  plan     %s\n", p.Baseline, p.Coverage)
	keys := make([]string, 0, len(p.Findings))
	for k := range p.Findings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var fs []string
	for _, k := range keys {
		fs = append(fs, fmt.Sprintf("%d %s", p.Findings[k], k))
	}
	fmt.Printf("  findings %s; %d blocking or unruled open\n", orNoneText(strings.Join(fs, ", ")), p.Open)
	if len(p.Gates) > 0 {
		fmt.Printf("  gates    %s\n", strings.Join(p.Gates, ", "))
	}
	fmt.Printf("  device   %s\n", p.Device)
	if p.Hold != "" {
		fmt.Printf("  blocker  %s\n", p.Hold)
	}
	for _, n := range p.Notes {
		fmt.Printf("  note     %s\n", n)
	}
	for _, a := range p.Agents {
		account := a.Account
		if account == "" {
			account = "default account"
		}
		fmt.Printf("  agent    %-12s %s %s (%s, %s)\n", a.Label, a.Tool, workflow.ModelName(a.Model), a.Effort, account)
	}
}

func orNoneText(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func workflowAssign(profile string, args []string) error {
	fs := flag.NewFlagSet("workflow assign", flag.ContinueOnError)
	role := fs.String("role", "", "code, review or think")
	if err := fs.Parse(reorderPositionalLast(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return fmt.Errorf("usage: agent-deck workflow assign <id> --role code|review|think <tool[:account[:model[:effort]]]>")
	}
	as, err := parseAssignment(fs.Arg(1))
	if err != nil {
		return err
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	if err := c.Assign(fs.Arg(0), workflow.Role(*role), as); err != nil {
		return err
	}
	fmt.Printf("%s: %s is now %s\n", fs.Arg(0), *role, fs.Arg(1))
	ensureDriverAfter(c, fs.Arg(0))
	return nil
}

func workflowReport(profile string, args []string) error {
	fs := flag.NewFlagSet("workflow report", flag.ContinueOnError)
	out := fs.String("out", "", "Directory for report.json and report.md (default: the workflow's directory)")
	jsonOut := fs.Bool("json", false, "Print the report as JSON instead of writing files")
	if err := fs.Parse(reorderPositionalLast(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: agent-deck workflow report <id> [--out <dir>] [--json]")
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	if *jsonOut {
		r, err := c.BuildReport(fs.Arg(0))
		if err != nil {
			return err
		}
		return printWorkflowJSON(r)
	}
	jsonPath, mdPath, err := c.ExportReport(fs.Arg(0), *out)
	if err != nil {
		return err
	}
	fmt.Printf("%s\n%s\n", jsonPath, mdPath)
	return nil
}

func workflowReleaseLease(profile string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: agent-deck workflow release-lease <resource>")
	}
	c, done, err := openWorkflowController(profile)
	if err != nil {
		return err
	}
	defer done()
	if err := c.ReleaseLease(args[0]); err != nil {
		return err
	}
	fmt.Printf("released %s\n", args[0])
	return nil
}

func workflowPresets(args []string) error {
	fs := flag.NewFlagSet("workflow presets", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "Output as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	presets, err := workflow.PresetsFrom(cfg.Workflow)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printWorkflowJSON(map[string]any{"default": cfg.Workflow.DefaultPreset, "presets": presets})
	}
	if len(presets) == 0 {
		fmt.Println("No presets. Define them in config.toml under [workflow.presets.<name>].")
		return nil
	}
	for _, p := range presets {
		mark := " "
		if p.Name == cfg.Workflow.DefaultPreset {
			mark = "*"
		}
		think := "-"
		if p.Roles.Think != nil {
			think = p.Roles.Think.String()
		}
		fmt.Printf("%s %-20s think %-28s code %-28s review %s\n", mark, p.Name, think, p.Roles.Code, p.Roles.Review)
	}
	return nil
}
