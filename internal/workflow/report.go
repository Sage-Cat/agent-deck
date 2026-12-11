package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// Report is the exportable account of a workflow: what was asked, who did
// what with which assignment, what the verifier observed, what the review
// found, and what the result is. It is built from the authoritative state
// and points at evidence files by path and hash.
type Report struct {
	SchemaVersion int       `json:"schema_version"`
	ReportType    string    `json:"report_type"`
	GeneratedAt   time.Time `json:"generated_at"`
	WorkflowID    string    `json:"workflow_id"`
	Title         string    `json:"title"`
	Repo          string    `json:"repo"`
	SourceDir     string    `json:"source_dir,omitempty"`
	Target        string    `json:"target"`
	BaseCommit    string    `json:"base_commit"`
	Goal          string    `json:"goal"`
	DoneWhen      string    `json:"done_when,omitempty"`
	Profile       string    `json:"profile,omitempty"`
	ProfileDigest string    `json:"profile_digest"`
	Roles         Roles     `json:"roles"`
	// Kind is set for a built-in workflow, ResultFile for a built-in
	// review: the result its lead wrote.
	Kind          string          `json:"kind,omitempty"`
	ResultFile    string          `json:"result_file,omitempty"`
	State         WorkflowState   `json:"state"`
	Phase         Phase           `json:"phase"`
	Verification  Verification    `json:"verification,omitempty"`
	Reason        string          `json:"reason,omitempty"`
	ResultCommit  string          `json:"result_commit,omitempty"`
	ResultBranch  string          `json:"result_branch,omitempty"`
	FixIterations int             `json:"fix_iterations"`
	Attempts      []ReportAttempt `json:"attempts"`
	Events        []Event         `json:"events"`
}

// ReportAttempt is one attempt with its evidence.
type ReportAttempt struct {
	ID              string       `json:"id"`
	Role            Role         `json:"role"`
	Phase           Phase        `json:"phase"`
	ExecState       ExecState    `json:"exec_state"`
	Verdict         Acceptance   `json:"verdict"`
	Reason          string       `json:"reason,omitempty"`
	Assignment      Assignment   `json:"assignment"`
	SessionID       string       `json:"session_id,omitempty"`
	SessionTitle    string       `json:"session_title,omitempty"`
	CandidateCommit string       `json:"candidate_commit,omitempty"`
	SnapshotID      string       `json:"snapshot_id,omitempty"`
	Independence    string       `json:"independence,omitempty"`
	ArtifactsDir    string       `json:"artifacts_dir"`
	Receipts        []ReceiptRow `json:"receipts,omitempty"`
	Findings        []FindingRow `json:"findings,omitempty"`
	StartedAt       time.Time    `json:"started_at"`
	FinishedAt      time.Time    `json:"finished_at"`
}

// BuildReport assembles the report of one workflow.
func (c *Controller) BuildReport(id string) (Report, error) {
	w, t, atts, err := c.load(id)
	if err != nil {
		return Report{}, err
	}
	v := c.Store.View()
	events, err := v.Events(id)
	if err != nil {
		return Report{}, err
	}
	r := Report{SchemaVersion: 1, ReportType: "workflow", GeneratedAt: c.now().UTC(), WorkflowID: w.ID, Title: w.Title,
		Repo: w.RepoPath, Target: w.TargetRef, BaseCommit: w.BaseCommit, Goal: w.Goal, DoneWhen: w.DoneWhen,
		Profile: w.ProfileName, ProfileDigest: w.ProfileDigest, Roles: w.Roles, State: w.State, Phase: w.Phase,
		Verification: w.Verification, Reason: w.Reason, ResultCommit: w.ResultCommit, ResultBranch: w.ResultBranch,
		FixIterations: t.FixIterations, Events: events}
	if spec, err := t.Spec(); err == nil {
		r.SourceDir = spec.SourceDir
	}
	if IsCatalogKind(t.Kind) {
		r.Kind = t.Kind
	}
	if RunsSteps(t.Kind) {
		r.ResultFile = c.ResultPath(w)
	}
	for _, a := range atts {
		ra := ReportAttempt{ID: a.ID, Role: a.Role, Phase: a.Phase, ExecState: a.ExecState, Verdict: a.Verdict, Reason: a.Reason,
			Assignment: a.Assignment, SessionID: a.SessionID, SessionTitle: a.SessionTitle, CandidateCommit: a.CandidateCommit,
			SnapshotID: a.SnapshotID, Independence: a.Independence, ArtifactsDir: a.ArtifactsDir,
			StartedAt: a.StartedAt, FinishedAt: a.FinishedAt}
		if ra.Receipts, err = v.Receipts(a.ID); err != nil {
			return Report{}, err
		}
		if ra.Findings, err = v.Findings(a.ID); err != nil {
			return Report{}, err
		}
		r.Attempts = append(r.Attempts, ra)
	}
	return r, nil
}

// Markdown renders the report for a person: what is proven, what is not.
func (r Report) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Workflow %s — %s\n\n", r.WorkflowID, r.Title)
	switch {
	case !KindNeeds(r.Kind).Git:
		fmt.Fprintf(&b, "- Directory: `%s` (%s needs no repository)\n", r.Repo, r.Kind)
	case r.BaseCommit == "" && IsReviewKind(r.Kind):
		fmt.Fprintf(&b, "- Repository: `%s`, subject: %s (reviewed as it is, no diff)\n", r.Repo, ReviewSubject(r.Target))
	default:
		fmt.Fprintf(&b, "- Repository: `%s`, target `%s`, base `%s`\n", r.Repo, r.Target, short(r.BaseCommit))
	}
	fmt.Fprintf(&b, "- State: **%s** (phase %s)", r.State, r.Phase)
	if r.Verification != "" {
		fmt.Fprintf(&b, ", verification **%s**", r.Verification)
	}
	b.WriteString("\n")
	if r.Reason != "" {
		fmt.Fprintf(&b, "- Reason: %s\n", r.Reason)
	}
	if r.ResultCommit != "" {
		fmt.Fprintf(&b, "- Result: `%s` on branch `%s` (local; not merged into %s, not pushed)\n", short(r.ResultCommit), r.ResultBranch, r.Target)
	}
	k, builtIn := LookupKind(r.Kind)
	review := builtIn && k.Family != FamilyCode && k.Family != FamilyRefactoring
	switch {
	case builtIn && k.Family == FamilyRefactoring:
		fmt.Fprintf(&b, "- Workflow: %s (%s); result: `%s`\n- Profile: %s (`%s`)\n\n", k.Title, k.ID, r.ResultFile, orDash(r.Profile), r.ProfileDigest)
	case review:
		fmt.Fprintf(&b, "- Workflow: %s (%s); result: `%s`\n\n", k.Title, k.ID, r.ResultFile)
	case builtIn:
		fmt.Fprintf(&b, "- Workflow: %s (%s)\n", k.Title, k.ID)
		fallthrough
	default:
		fmt.Fprintf(&b, "- Fix iterations: %d\n- Profile: %s (`%s`)\n\n", r.FixIterations, orDash(r.Profile), r.ProfileDigest)
	}
	fmt.Fprintf(&b, "## Goal\n\n%s\n\n", r.Goal)
	if r.DoneWhen != "" {
		fmt.Fprintf(&b, "## Done when\n\n%s\n\n", r.DoneWhen)
	}
	if builtIn {
		fmt.Fprintf(&b, "## Agents\n\n%s\n\n", k.Agents())
	} else {
		b.WriteString("## Roles\n\n")
		if r.Roles.Think != nil {
			fmt.Fprintf(&b, "- think: %s\n", assignmentText(*r.Roles.Think))
		}
		fmt.Fprintf(&b, "- code: %s\n- review: %s\n- verify: the agent-deck verifier (no model)\n\n", assignmentText(r.Roles.Code), assignmentText(r.Roles.Review))
	}
	b.WriteString("## Attempts\n\n| # | Role | Phase | State | Verdict | Who | Candidate | Evidence |\n|---|---|---|---|---|---|---|---|\n")
	for i, a := range r.Attempts {
		who := "verifier"
		if a.Assignment.Tool != "" {
			who = assignmentText(a.Assignment)
		}
		if a.Role == RoleIntegrate {
			who = "controller (git)"
		}
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | `%s` | `%s` |\n", i+1, a.Role, a.Phase, a.ExecState, a.Verdict, who,
			short(a.CandidateCommit), a.ArtifactsDir)
	}
	b.WriteString("\n")
	for _, a := range r.Attempts {
		if len(a.Receipts) == 0 && len(a.Findings) == 0 && a.Reason == "" && a.Independence == "" {
			continue
		}
		fmt.Fprintf(&b, "### %s (%s, %s)\n\n", a.ID, a.Role, a.Phase)
		if a.SnapshotID != "" {
			fmt.Fprintf(&b, "Snapshot `%s`.\n\n", a.SnapshotID)
		}
		if a.Reason != "" {
			fmt.Fprintf(&b, "Reason: %s\n\n", a.Reason)
		}
		if a.Independence != "" {
			fmt.Fprintf(&b, "Review independence: %s (see context/manifest.json).\n\n", a.Independence)
		}
		for _, rc := range a.Receipts {
			fmt.Fprintf(&b, "- check `%s` run %d: **%s** (exit %d), receipt `%s` `%s`\n", rc.CheckName, rc.RunIndex, rc.Outcome, rc.ExitCode,
				rc.ReceiptPath, rc.ReceiptSHA256)
		}
		for _, f := range a.Findings {
			loc := f.File
			if f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", f.File, f.Line)
			}
			fmt.Fprintf(&b, "- finding %s [%s, %s] %s: %s\n", f.FindingID, f.Severity, f.Kind, orDash(loc), f.Summary)
		}
		b.WriteString("\n")
	}
	b.WriteString("## Limits\n\n")
	if builtIn && k.Family == FamilyResearch {
		b.WriteString("- Each researcher's independence and the neutral first wave are kept by the prompts and by what each agent is given, not by a sandbox.\n")
		b.WriteString("- The answer is only as good as the sources the agents could reach; result.json says which were unavailable or denied.\n")
		b.WriteString("- The audit checks the delivered version of the answer; an audit that did not pass is marked as such, never counted as verification.\n")
		return b.String()
	}
	if builtIn && k.Family == FamilyRefactoring {
		b.WriteString("- Checks were run by the verifier itself from the frozen test plan; an agent's own test runs are not counted.\n")
		b.WriteString("- The reviewers' independence and the neutral findings register are kept by the prompts and by what each agent is given, not by a sandbox.\n")
		b.WriteString("- Hashes detect accidental change of evidence; they are not protection against a process with full access to this machine.\n")
		b.WriteString("- No finding is not proof of the absence of defects; refactoring/report.json records every gate, finding and ruling.\n")
		return b.String()
	}
	if review {
		b.WriteString("- The reviewers' independence and the neutral register are kept by the prompts and by what each agent is given, not by a sandbox.\n")
		b.WriteString("- No finding is not proof of the absence of defects; an incomplete review is marked as such.\n")
		return b.String()
	}
	b.WriteString("- Checks were run by the verifier itself; an agent's own test runs are not counted.\n")
	b.WriteString("- Review independence is procedural: a fresh session with a neutral context package, not a sandbox.\n")
	b.WriteString("- Hashes detect accidental change of evidence; they are not protection against a process with full access to this machine.\n")
	b.WriteString("- No review finding is not proof of the absence of defects.\n")
	return b.String()
}

func assignmentText(a Assignment) string {
	s := a.Tool + " / account " + orDefault(a.Account)
	if a.Model != "" {
		s += " / " + a.Model
	}
	if a.Effort != "" {
		s += " / effort " + a.Effort
	}
	return s
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ExportReport writes report.json and report.md into dir (default: the
// workflow's own directory) and returns their paths.
func (c *Controller) ExportReport(id, dir string) (string, string, error) {
	r, err := c.BuildReport(id)
	if err != nil {
		return "", "", err
	}
	if dir == "" {
		dir = filepath.Join(c.Root, id)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("creating report dir: %w", err)
	}
	jsonPath, mdPath := filepath.Join(dir, "report.json"), filepath.Join(dir, "report.md")
	if err := writeJSONFile(jsonPath, r); err != nil {
		return "", "", err
	}
	if err := atomicfile.WriteFileDurable(mdPath, []byte(r.Markdown()), 0o644); err != nil {
		return "", "", fmt.Errorf("writing report.md: %w", err)
	}
	return jsonPath, mdPath, nil
}
