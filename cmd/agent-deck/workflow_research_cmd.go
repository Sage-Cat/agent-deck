package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/asheshgoplani/agent-deck/internal/readcmd"
	"github.com/asheshgoplani/agent-deck/internal/workflow"
)

// researchFlags are the optional inputs of `workflow create --kind research`.
type researchFlags struct {
	fs                                       *flag.FlagSet
	depth, context, period, restrict, format *string
	language, allowChanges                   *string
	repos, paths, urls, tickets, hosts       stringList
	maxWaves, maxParallel, maxJobs           *int
	maxRevisions, maxSteps                   *int
}

// researchFlagNames are the flags only a research workflow takes.
var researchFlagNames = []string{"depth", "context", "period", "restrict", "format", "language", "allow-changes",
	"repos", "paths", "urls", "tickets", "hosts", "max-waves", "max-parallel", "max-jobs", "max-revisions", "max-steps"}

func addResearchFlags(fs *flag.FlagSet) *researchFlags {
	r := &researchFlags{fs: fs}
	r.depth = fs.String("depth", "", "Research only: quick, deep or exhaustive (default deep)")
	r.context = fs.String("context", "", "Research only: additional context and instructions")
	r.period = fs.String("period", "", "Research only: the time period and software versions it is about")
	r.restrict = fs.String("restrict", "", "Research only: source restrictions, e.g. which sources not to use")
	r.format = fs.String("format", "", "Research only: the desired output format")
	r.language = fs.String("language", "", "Research only: the answer's language (default: the question's)")
	r.allowChanges = fs.String("allow-changes", "", "Research only: the state-changing operations authorized on --hosts, or only on the hosts of them it names (default: read only)")
	fs.Var(&r.repos, "repos", "Research only: repositories to investigate; repeatable or comma-separated")
	fs.Var(&r.paths, "paths", "Research only: local directories and documents; repeatable or comma-separated")
	fs.Var(&r.urls, "urls", "Research only: URLs to start from; repeatable or comma-separated")
	fs.Var(&r.tickets, "tickets", "Research only: issues, merge requests and CI jobs; repeatable or comma-separated")
	fs.Var(&r.hosts, "hosts", "Research only: machines and devices it may inspect; repeatable or comma-separated")
	r.maxWaves = fs.Int("max-waves", 0, "Research only: at most this many waves of jobs (default: the depth's)")
	r.maxParallel = fs.Int("max-parallel", 0, "Research only: at most this many researchers at once; a wave's other jobs wait their turn (default: the depth's)")
	r.maxJobs = fs.Int("max-jobs", 0, "Research only: at most this many research jobs (default: the depth's)")
	r.maxRevisions = fs.Int("max-revisions", 0, "Research only: at most this many revisions after a failed audit, 0 for none (default 2)")
	r.maxSteps = fs.Int("max-steps", 0, "Research only: at most this many agent steps in all (default: the depth's)")
	return r
}

// splitList reads a repeatable, comma-separated flag.
func splitList(l stringList) []string {
	var out []string
	for _, v := range l {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// options returns the research options, or refuses research flags given
// with another kind.
func (r *researchFlags) options(kind string) (*workflow.ResearchOptions, error) {
	if !workflow.IsResearchKind(kind) {
		var given []string
		r.fs.Visit(func(f *flag.Flag) {
			for _, n := range researchFlagNames {
				if f.Name == n {
					given = append(given, "--"+n)
				}
			}
		})
		if len(given) > 0 {
			return nil, fmt.Errorf("%s are for --kind %s", strings.Join(given, ", "), workflow.KindResearch)
		}
		return nil, nil
	}
	revisions := *r.maxRevisions
	r.fs.Visit(func(f *flag.Flag) {
		if f.Name == "max-revisions" && revisions == 0 {
			revisions = -1 // none at all; the options' zero keeps the depth's
		}
	})
	return &workflow.ResearchOptions{Depth: *r.depth, Context: *r.context, Period: *r.period, Restrict: *r.restrict,
		Format: *r.format, Language: *r.language, AllowChanges: *r.allowChanges,
		Repos: splitList(r.repos), Paths: splitList(r.paths), URLs: splitList(r.urls), Tickets: splitList(r.tickets), Hosts: splitList(r.hosts),
		MaxWaves: *r.maxWaves, MaxParallel: *r.maxParallel, MaxJobs: *r.maxJobs, MaxRevisions: revisions, MaxSteps: *r.maxSteps}, nil
}

// printResearchCreated reports a new research workflow.
func printResearchCreated(c *workflow.Controller, k workflow.Kind, w *workflow.Workflow, noDriver, jsonOut bool) error {
	p, err := c.ResearchProgress(w.ID)
	if err != nil {
		return err
	}
	if jsonOut {
		d, derr := createdDriver(c, w.ID, noDriver)
		return printWorkflowJSON(map[string]any{"success": true, "id": w.ID, "kind": k.ID, "title": w.Title, "directory": w.RepoPath,
			"question": p.Question, "depth": p.Depth, "budget": p.Budget, "read_commands": p.ReadCommands, "state": w.State, "agents": k.Agents(),
			"result": p.Result, "evidence": p.Evidence, "driver": driverJSON(d, derr)})
	}
	fmt.Printf("Created %s workflow %s (%s), depth %s, in %s (outside git)\n", k.Title, w.ID, w.Title, p.Depth, w.RepoPath)
	fmt.Printf("  budget: %d waves, %d researchers at once, %d jobs, %d revisions, %d steps\n",
		p.Budget.MaxWaves, p.Budget.MaxParallel, p.Budget.MaxJobs, p.Budget.MaxRevisions, p.Budget.MaxSteps)
	remote := "none, so researchers reach no tracker, CI server or machine (set [workflow.research] read_commands)"
	if len(p.ReadCommands) > 0 {
		remote = strings.Join(p.ReadCommands, "; ")
	}
	fmt.Printf("  read commands: %s\n", remote)
	fmt.Printf("  agents: %s\n  result: %s\n", k.Agents(), p.Result)
	printDriverStarted(c, w.ID, noDriver)
	return nil
}

// printResearchStatus prints a research workflow's progress for `status`.
func printResearchStatus(c *workflow.Controller, w *workflow.Workflow) {
	p, err := c.ResearchProgress(w.ID)
	if err != nil {
		fmt.Printf("  research progress cannot be read: %v\n", err)
		return
	}
	fmt.Printf("  question %s\n", strings.Join(strings.Fields(p.Question), " "))
	for _, l := range p.Summary() {
		fmt.Printf("           %s\n", l)
	}
	for _, a := range p.Agents {
		account := a.Account
		if account == "" {
			account = "default account"
		}
		fmt.Printf("  agent    %-11s %s %s (%s, %s)\n", a.Label, a.Tool, workflow.ModelName(a.Model), a.Effort, account)
	}
	for _, j := range p.Jobs {
		line := fmt.Sprintf("  job      %s w%d %-8s %-10s %s", j.ID, j.Wave, j.Role, j.State, strings.Join(strings.Fields(j.Question), " "))
		if j.Reason != "" && j.State != "done" {
			line += " — " + j.Reason
		}
		if j.SessionTitle != "" {
			line += " [" + j.SessionTitle + "]"
		}
		fmt.Println(line)
	}
	for _, s := range p.Blocked {
		fmt.Printf("  needs you %s (%s, %s): %s\n", s.Attempt, s.Role, s.State, s.Reason)
	}
	fmt.Printf("  evidence %s\n", p.Evidence)
}

// workflowReadCommands serves a research step its read commands over stdio
// until the step's agent closes it.
func workflowReadCommands(args []string) error {
	fs := flag.NewFlagSet("workflow read-commands", flag.ContinueOnError)
	specPath := fs.String("spec", "", "Read-command spec file written by the controller")
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := os.ReadFile(*specPath)
	if err != nil {
		return fmt.Errorf("reading the read-command spec: %w", err)
	}
	var spec readcmd.Spec
	if err := json.Unmarshal(b, &spec); err != nil {
		return fmt.Errorf("decoding the read-command spec: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return readcmd.Serve(ctx, &spec, Version, os.Stdin, os.Stdout)
}
