package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The scientific-writing kind ("Writing publication"). The lead (Opus)
// reads the task and the rules while the evidence builder registers the
// sources and claims; the lead drafts the text on the workflow's branch;
// three reviewers check that one version in parallel, each in its own
// checkout; the lead integrates their findings and the programmatic checks;
// a fresh validator checks the result; failed text goes back to the lead at
// most writingRevisions times. Every version is a commit on the branch, and
// the gate judges only the branch head, with checks it computes itself.

// writingRevisions is how many times the text goes back to the lead after
// a failed validation.
const writingRevisions = 2

// sentBack prefixes the reason of a lead step whose output was not
// accepted and that went back to the lead once.
const sentBack = "sent back to the lead: "

// leadStuck prefixes the reason of a lead step that went back to the lead
// and still cannot be used: it waits for the user.
const leadStuck = "the lead's step went back to it once and still cannot be used: "

// writingPromptVersion is recorded with every writing workflow.
const writingPromptVersion = 1

func (c *Controller) writingDir(w *Workflow) string { return filepath.Join(c.Root, w.ID, "writing") }

func writingBranch(w *Workflow) string { return "wf/" + w.ID + "-writing" }

// nonTextManuscripts are formats the agents cannot edit as text and the
// checks cannot read: work on the text source instead.
var nonTextManuscripts = map[string]bool{".docx": true, ".doc": true, ".odt": true, ".rtf": true, ".pdf": true,
	".pages": true, ".dotx": true, ".epub": true}

// resolvePath makes p absolute: as given when absolute, else under dir.
func resolvePath(dir, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

// realPath resolves the symlinks of the longest part of p that exists, so
// a path reached through a link compares with the repository's own.
func realPath(p string) string {
	for dir, rest := filepath.Clean(p), ""; ; {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// isText reports whether b reads as text: UTF-8 without NUL bytes, judged
// on its first 64 KiB.
func isText(b []byte) bool {
	if len(b) > 64<<10 {
		b = b[:64<<10]
		// The cut may split the last rune.
		for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
			b = b[:len(b)-1]
		}
	}
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// writingManuscript resolves the manuscript to a path in the repository and
// checks it can be worked on: a text file, committed as it is (the
// workflow works from the commit, so an uncommitted edit would be lost), or
// a new file.
func writingManuscript(ctx context.Context, repo, dir, target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", fmt.Errorf("a writing workflow needs the manuscript: a path in the repository, created when missing")
	}
	abs := realPath(resolvePath(dir, target))
	rel, err := filepath.Rel(realPath(repo), abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
		return "", fmt.Errorf("the manuscript %s is not a file inside the repository %s", target, repo)
	}
	if nonTextManuscripts[strings.ToLower(filepath.Ext(rel))] {
		return "", fmt.Errorf("the manuscript %s is not a text file: give its text source (LaTeX, Markdown or plain text) instead", rel)
	}
	b, err := os.ReadFile(abs)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return filepath.ToSlash(rel), nil
	case err != nil:
		return "", fmt.Errorf("reading the manuscript: %w", err)
	case !isText(b):
		return "", fmt.Errorf("the manuscript %s is not a text file: give its text source (LaTeX, Markdown or plain text) instead", rel)
	}
	dirt, err := gitCmd(ctx, repo, "status", "--porcelain", "--untracked-files=all", "--", filepath.ToSlash(rel))
	if err != nil {
		return "", err
	}
	if _, err := gitCmd(ctx, repo, "cat-file", "-e", "HEAD:"+filepath.ToSlash(rel)); dirt != "" || err != nil {
		return "", fmt.Errorf("the manuscript %s has changes that are not committed; commit them first, the workflow works from the commit", rel)
	}
	return filepath.ToSlash(rel), nil
}

// createWriting validates a writing workflow's inputs and stores it with
// its first two steps: the lead's intake and the evidence, both queued.
func (c *Controller) createWriting(ctx context.Context, o CreateOptions, k Kind) (*Workflow, error) {
	if strings.TrimSpace(o.Goal) == "" {
		return nil, fmt.Errorf("a workflow needs a goal")
	}
	repo, err := TopLevel(ctx, o.Repo)
	if err != nil {
		return nil, fmt.Errorf("%s is not inside a git repository: %w", o.Repo, err)
	}
	// The accounts come from the configuration unless the caller names
	// them; a slot from the configuration must exist there, since a
	// missing one would fall back to the tool's default account.
	given, fromConfig := o.Accounts, o.Accounts == nil
	if fromConfig {
		cfg, err := session.LoadUserConfig()
		if err != nil {
			return nil, fmt.Errorf("reading the configuration: %w", err)
		}
		if cfg != nil {
			given = cfg.Workflow.Accounts[k.ID]
		}
	}
	accounts := map[string]string{}
	for _, s := range append([]Slot{k.Lead, k.Evidence, k.Validator}, k.Peers...) {
		if !s.OwnAccount {
			continue
		}
		acct := strings.TrimSpace(given[s.Label])
		if acct == "" {
			return nil, fmt.Errorf("workflow %s runs %s on its own account: name it in [workflow.accounts.%s] as %s = \"<account>\"",
				k.ID, s.Label, k.ID, s.Label)
		}
		if fromConfig {
			if err := session.ValidateAccountSlot(acct, s.Assignment.Tool); err != nil {
				return nil, fmt.Errorf("workflow %s, agent %s: %w", k.ID, s.Label, err)
			}
		}
		accounts[s.Label] = acct
	}
	dir := o.Repo
	if !filepath.IsAbs(dir) {
		if dir, err = filepath.Abs(dir); err != nil {
			return nil, fmt.Errorf("resolving %s: %w", o.Repo, err)
		}
	}
	manuscript, err := writingManuscript(ctx, repo, dir, o.TargetRef)
	if err != nil {
		return nil, err
	}
	base, err := RevParse(ctx, repo, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("the repository %s has no commit to start from: %w", repo, err)
	}
	var rules []byte
	rulesPath := ""
	if strings.TrimSpace(o.Rules) != "" {
		rulesPath = resolvePath(dir, strings.TrimSpace(o.Rules))
		if rules, err = os.ReadFile(rulesPath); err != nil {
			return nil, fmt.Errorf("reading the rules: %w", err)
		}
		if !isText(rules) {
			return nil, fmt.Errorf("the rules %s are not a text file", rulesPath)
		}
	}
	var materials []string
	for _, m := range o.Materials {
		if m = strings.TrimSpace(m); m == "" {
			continue
		}
		p := resolvePath(dir, m)
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("material %s: %w", m, err)
		}
		materials = append(materials, p)
	}
	inventory, err := hashMaterials(materials)
	if err != nil {
		return nil, err
	}
	identity, err := RepoIdentity(ctx, repo)
	if err != nil {
		return nil, err
	}
	profileJSON, profileDigest, err := o.Profile.JSON()
	if err != nil {
		return nil, err
	}
	spec := TaskSpec{Goal: o.Goal, DoneWhen: o.DoneWhen, Kind: k.ID, Head: base, Group: strings.TrimSpace(o.Group),
		SourceDir: sourceDirectory(o.Repo, repo), Manuscript: manuscript, Rules: rulesPath, Materials: materials, Accounts: accounts}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("encoding task spec: %w", err)
	}
	id, err := newID("wf")
	if err != nil {
		return nil, err
	}
	if o.Title == "" {
		o.Title = firstLine(o.Goal, 60)
	}
	if o.Title, err = c.uniqueTitle(ctx, o.Title, k); err != nil {
		return nil, err
	}
	w := &Workflow{
		ID: id, Title: o.Title, RepoPath: repo, RepoIdentity: identity, TargetRef: manuscript, BaseCommit: base,
		Goal: o.Goal, DoneWhen: o.DoneWhen, ProfileName: o.ProfileName, ProfileJSON: profileJSON, ProfileDigest: profileDigest,
		State: StateActive, Phase: PhaseEvidence,
	}
	task := &Task{
		ID: id + "-t1", WorkflowID: id, Title: o.Title, Kind: k.ID, SpecJSON: string(specJSON), SpecDigest: BytesSHA256(specJSON),
		SpecVersion: 1, ExecState: ExecRunning, Phase: PhaseEvidence, Acceptance: AccPending,
	}
	// The inputs are frozen as they are now: the rules as given, and what
	// the materials held, so a later change is seen rather than mixed in.
	wdir := c.writingDir(w)
	if err := os.MkdirAll(wdir, 0o755); err != nil {
		return nil, fmt.Errorf("creating %s: %w", wdir, err)
	}
	if rules != nil {
		if err := atomicfile.WriteFileDurable(filepath.Join(wdir, rulesOriginalName(rulesPath)), rules, 0o644); err != nil {
			return nil, fmt.Errorf("keeping the rules: %w", err)
		}
	}
	if err := writeJSONFile(filepath.Join(wdir, "materials.json"), inventory); err != nil {
		return nil, err
	}
	lead := c.newKindAttempt(w, task, k, 1, RoleLead, PhaseIntake, k.Lead, base)
	lead.Branch = writingBranch(w)
	evidence := c.newKindAttempt(w, task, k, 2, RoleEvidence, PhaseEvidence, k.Evidence, base)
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
		for _, a := range []*Attempt{lead, evidence} {
			if err := tx.InsertAttempt(a); err != nil {
				return err
			}
		}
		return tx.AddEvent(id, "", "created", map[string]any{"repo": repo, "kind": k.ID, "manuscript": manuscript, "base": base,
			"rules": rulesPath, "materials": materials, "agents": k.Agents(), "prompt_version": writingPromptVersion})
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// rulesOriginalName is the name the user's rules file is kept under.
func rulesOriginalName(path string) string { return "rules-original" + filepath.Ext(path) }

// stepWriting makes at most one transition of a writing workflow.
func (c *Controller) stepWriting(ctx context.Context, w *Workflow, t *Task, atts []*Attempt) (bool, error) {
	k, ok := LookupKind(t.Kind)
	if !ok {
		return false, fmt.Errorf("unknown workflow kind %q", t.Kind)
	}
	if changed, err := c.syncKindState(w, atts); changed || err != nil {
		return changed, err
	}
	for _, a := range atts {
		var progressed bool
		var err error
		switch a.ExecState {
		case ExecFinished, ExecFailed, ExecCancelled, ExecBlocked:
			continue
		case ExecQueued:
			if w.Paused {
				continue
			}
			progressed, err = c.startWriting(ctx, k, w, t, atts, a)
		default:
			progressed, err = c.observeWriting(ctx, k, w, t, atts, a)
		}
		if err != nil || progressed {
			return progressed, err
		}
	}
	return c.advanceWriting(ctx, k, w, t, atts)
}

// startWriting prepares a step's checkout and prompt and starts it: the
// lead's first step launches its session, later ones are sent to it; every
// other agent is a fresh sub-session of the lead in its own checkout.
func (c *Controller) startWriting(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	lead := leadSession(atts)
	if a.Role != RoleLead && lead == "" {
		return false, c.noteWaiting(a, "waiting for the lead's session")
	}
	if a.Role != RoleLead {
		info, err := c.Sessions.Info(ctx, lead)
		if err != nil {
			return false, err
		}
		if !info.Exists {
			return true, c.blockAttempt(w, a, ExecBlocked, errLeadDeleted.Error())
		}
	}
	spec, err := t.Spec()
	if err != nil {
		return false, err
	}
	if s := k.slotOf(a); s.OwnAccount && a.Assignment.Account == "" {
		return true, c.blockAttempt(w, a, ExecBlocked, "no account is set for the "+s.Label+" agent; it never runs on the default one (cancel and create the workflow again)")
	}
	if a.Role == RoleLead {
		err = EnsureBranchWorktree(ctx, w.RepoPath, a.Workspace, a.Branch, w.BaseCommit)
	} else {
		err = EnsureDetachedWorktree(ctx, w.RepoPath, a.Workspace, a.CandidateCommit)
	}
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the checkout: "+err.Error())
	}
	d, err := c.writingPrompt(ctx, k, w, t, spec, atts, a)
	if err != nil {
		return true, c.blockAttempt(w, a, ExecBlocked, "preparing the step: "+err.Error()+"; fix it, then retry")
	}
	prompt, err := renderWritingPrompt(d)
	if err != nil {
		return false, err
	}
	path, err := writePrompt(a, prompt)
	if err != nil {
		return false, err
	}
	if a.Role == RoleLead && lead != "" {
		return c.sendLead(ctx, w, a, lead, path)
	}
	ls := LaunchSpec{Path: a.Workspace, Tool: a.Assignment.Tool, Account: a.Assignment.Account, Model: a.Assignment.Model,
		Effort: a.Assignment.Effort, MessageFile: path, Parent: lead}
	if a.Role == RoleLead {
		ls.Parent, ls.Group = "", leadGroup(w, t)
	}
	return c.dispatch(ctx, w, a, ls)
}

// observeWriting reads the report of a running step once its agent's turn
// is over. A lead step with output the workflow cannot use goes back to the
// lead once; an agent under the lead never waits for the user: it runs once
// more, then its step ends, and a step the workflow cannot go without
// blocks it.
func (c *Controller) observeWriting(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (bool, error) {
	if settling, err := c.reportSettling(ctx, a); err != nil || settling {
		return false, err
	}
	path := filepath.Join(a.ArtifactsDir, ReportFile)
	var status, summary, version string
	var err error
	var why string // the lead's output cannot be used
	verdict := AccAccepted
	switch {
	case a.Role == RolePeer:
		var r WritingReviewReport
		r, err = ReadWritingReviewReport(path, a)
		status, summary = r.Status, r.Summary
		if status == "incomplete" {
			verdict = AccInconclusive
		}
	case a.Role == RoleEvidence:
		var r StepReport
		r, err = ReadStepReport(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" {
			err = checkEvidenceRegisters(filepath.Join(a.ArtifactsDir, WritingRegistersFile))
		}
	case a.Role == RoleValidator:
		var r ValidationReport
		r, err = ReadValidationReport(path, a)
		status, summary = r.Status, r.Summary
	case a.Phase == PhaseIntake:
		var r IntakeReport
		r, err = ReadIntakeReport(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" {
			why = c.checkIntake(w)
		}
	case a.Phase == PhaseDraft:
		var r DraftReport
		r, err = ReadDraftReport(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" {
			version, why = c.acceptVersion(ctx, w, t, a, r.Commit)
		}
	case a.Phase == PhaseIntegrate:
		var r IntegrationReport
		r, err = ReadIntegrationReport(path, a)
		status, summary = r.Status, r.Summary
		if err == nil && status == "done" {
			if why = c.checkDecisions(a, r); why == "" {
				version, why = c.acceptVersion(ctx, w, t, a, r.Commit)
			}
		}
	default:
		return false, fmt.Errorf("no step for %s in phase %s", a.Role, a.Phase)
	}
	if a.Role != RoleLead {
		end := func(reason string) error { return c.closeWritingStep(ctx, k, w, t, atts, a, reason, true) }
		switch {
		case errors.Is(err, ErrNoReport):
			return c.watchSubAgent(ctx, w, a, end)
		case err != nil:
			return true, end("its report is not valid: " + err.Error())
		case status == "blocked":
			// The agent saw why it cannot go on; running it again would
			// meet the same wall.
			return true, c.closeWritingStep(ctx, k, w, t, atts, a, "it could not go on: "+summary, false)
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
	return true, c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFinished, verdict, c.now(), ""
		if verdict == AccInconclusive {
			a.Reason = "the review is incomplete: " + summary
		}
		if version != "" {
			a.CandidateCommit = version
		}
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "finished", map[string]any{"role": a.Role, "phase": a.Phase, "status": status,
			"summary": summary, "commit": version})
	})
}

// sendBack returns a lead step whose output cannot be used to the lead,
// once, as a new step that says what is wrong. A step that was itself sent
// back waits for the user instead: the lead did not manage it alone.
func (c *Controller) sendBack(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt, why string) (bool, error) {
	if p := byID(atts, a.PrevAttemptID); p != nil && strings.HasPrefix(p.Reason, sentBack) {
		return c.setWaiting(w, a, leadStuck+why)
	}
	next := c.newKindAttempt(w, t, k, len(atts)+1, RoleLead, a.Phase, k.Lead, a.CandidateCommit)
	if k.Family == FamilyResearch {
		run, err := c.loadResearch(t)
		if err != nil {
			return false, err
		}
		if b := run.spec.Budget; !rerunFits(b, atts, a) {
			why += fmt.Sprintf("; the budget's %d steps leave no room to send it back", b.MaxSteps)
			if a.Phase == PhaseDirect {
				return true, c.skipToSynthesis(k, w, t, atts, a, why)
			}
			return true, c.blockAttempt(w, a, ExecBlocked, "the lead's step cannot be used ("+why+"); cancel, or create the research again with more steps")
		}
		next = c.newResearchAttempt(w, t, k, len(atts)+1, RoleLead, a.Phase, k.Lead, researchRef(a))
	}
	next.Workspace, next.Branch, next.PrevAttemptID = a.Workspace, a.Branch, a.ID
	return true, c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), sentBack+why
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		if err := tx.InsertAttempt(next); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, next.ID, "sent_back", map[string]any{"of": a.ID, "why": why})
	})
}

// closeWritingStep ends a step under the lead that gave no usable report.
// It runs once more when rerun allows and it has not run twice at this
// version; after that a reviewer's step ends without a review, unless no
// reviewer gave one, and the evidence or the validation, which the
// workflow cannot go without, blocks it.
func (c *Controller) closeWritingStep(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt, reason string, rerun bool) error {
	if a.SessionID != "" {
		if err := c.Sessions.Stop(ctx, a.SessionID); err != nil {
			wfLog.Warn("workflow_substep_stop_failed", "workflow", w.ID, "attempt", a.ID, "error", err.Error())
		}
	}
	if rerun && !ranTwice(k, atts, a) {
		next := c.newKindAttempt(w, t, k, len(atts)+1, a.Role, a.Phase, k.slotOf(a), a.CandidateCommit)
		next.PrevAttemptID = a.ID
		return c.Store.Update(func(tx *Tx) error {
			a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFailed, AccInconclusive, c.now(), "runs once more: "+reason
			if err := tx.UpdateAttempt(a); err != nil {
				return err
			}
			if err := tx.InsertAttempt(next); err != nil {
				return err
			}
			return tx.AddEvent(w.ID, next.ID, "rerun", map[string]any{"of": a.ID, "why": reason})
		})
	}
	switch {
	case a.Role == RoleEvidence:
		return c.blockAttempt(w, a, ExecBlocked, "the evidence builder gave no usable registers ("+reason+"); retry runs it again, or cancel")
	case a.Role == RoleValidator:
		return c.blockAttempt(w, a, ExecBlocked, "the validator gave no usable verdict ("+reason+"); retry runs it again, or cancel")
	case noUsableWritingReview(k, atts, a):
		return c.blockAttempt(w, a, ExecBlocked, "no reviewer gave a usable review (this one: "+reason+"); retry runs it again, or cancel")
	}
	return c.Store.Update(func(tx *Tx) error {
		a.ExecState, a.Verdict, a.FinishedAt, a.Reason = ExecFinished, AccInconclusive, c.now(), reason
		if err := tx.UpdateAttempt(a); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, a.ID, "closed_without_report", map[string]any{"reason": reason})
	})
}

// noUsableWritingReview reports whether, with a closed, no reviewer of its
// version gave a usable review, an incomplete one included, and none is
// still at work.
func noUsableWritingReview(k Kind, atts []*Attempt, a *Attempt) bool {
	for _, p := range atts {
		if p.ID == a.ID || p.Role != RolePeer || p.CandidateCommit != a.CandidateCommit {
			continue
		}
		if !p.ExecState.Terminal() {
			return false
		}
		if _, ok := usableReview(p); ok {
			return false
		}
	}
	return true
}

// usableReview is the review a finished reviewer gave, complete or not; a
// reviewer that could not go on gave none.
func usableReview(p *Attempt) (WritingReviewReport, bool) {
	if p.ExecState != ExecFinished {
		return WritingReviewReport{}, false
	}
	r, err := ReadWritingReviewReport(filepath.Join(p.ArtifactsDir, ReportFile), p)
	return r, err == nil && (r.Status == "done" || r.Status == "incomplete")
}

// advanceWriting moves the workflow to its next phase once every step has
// ended.
func (c *Controller) advanceWriting(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt) (bool, error) {
	for _, a := range atts {
		if !a.ExecState.Terminal() {
			return false, nil
		}
	}
	leadAtt := atts[0]
	next := func(phase Phase, steps ...*Attempt) (bool, error) {
		return true, c.Store.Update(func(tx *Tx) error {
			w.Phase, t.Phase = phase, phase
			if err := tx.UpdateWorkflow(w); err != nil {
				return err
			}
			if err := tx.UpdateTask(t); err != nil {
				return err
			}
			for _, a := range steps {
				if err := tx.InsertAttempt(a); err != nil {
					return err
				}
			}
			return tx.AddEvent(w.ID, steps[0].ID, "phase", map[string]any{"phase": phase})
		})
	}
	leadStep := func(phase Phase, head string) *Attempt {
		a := c.newKindAttempt(w, t, k, len(atts)+1, RoleLead, phase, k.Lead, head)
		a.Workspace, a.Branch = leadAtt.Workspace, leadAtt.Branch
		return a
	}
	switch w.Phase {
	case PhaseEvidence:
		ev := lastFinished(atts, RoleEvidence, PhaseEvidence)
		if lastFinished(atts, RoleLead, PhaseIntake) == nil || ev == nil {
			return false, nil
		}
		if err := c.adoptRegisters(w, ev); err != nil {
			return true, c.blockAttempt(w, ev, ExecBlocked, err.Error()+"; fix it, then retry")
		}
		return next(PhaseDraft, leadStep(PhaseDraft, w.BaseCommit))
	case PhaseDraft:
		draft := lastFinished(atts, RoleLead, PhaseDraft)
		if draft == nil {
			return false, nil
		}
		var peers []*Attempt
		for i, p := range k.Peers {
			peers = append(peers, c.newKindAttempt(w, t, k, len(atts)+1+i, RolePeer, PhaseReview, p, draft.CandidateCommit))
		}
		return next(PhaseReview, peers...)
	case PhaseReview:
		draft := lastFinished(atts, RoleLead, PhaseDraft)
		return next(PhaseIntegrate, leadStep(PhaseIntegrate, draft.CandidateCommit))
	case PhaseIntegrate:
		integ := lastFinished(atts, RoleLead, PhaseIntegrate)
		if integ == nil {
			return false, nil
		}
		return next(PhaseValidate, c.newKindAttempt(w, t, k, len(atts)+1, RoleValidator, PhaseValidate, k.Validator, integ.CandidateCommit))
	case PhaseValidate:
		val := lastFinished(atts, RoleValidator, PhaseValidate)
		if val == nil {
			return false, nil
		}
		head, err := RevParse(ctx, w.RepoPath, "refs/heads/"+writingBranch(w))
		if err != nil {
			return false, fmt.Errorf("reading the head of %s: %w", writingBranch(w), err)
		}
		if head != val.CandidateCommit {
			// Someone moved the branch after the validation: only a
			// validation of the head counts, and the head is held to
			// what a version of the lead keeps.
			spec, err := t.Spec()
			if err != nil {
				return false, err
			}
			if why := c.checkVersion(ctx, w, spec, val.CandidateCommit, head); why != "" {
				return true, c.blockAttempt(w, val, ExecBlocked, fmt.Sprintf("branch %s moved outside a step to %s: %s; reset it to %s or fix it, then retry",
					writingBranch(w), short(head), why, short(val.CandidateCommit)))
			}
			return next(PhaseValidate, c.newKindAttempt(w, t, k, len(atts)+1, RoleValidator, PhaseValidate, k.Validator, head))
		}
		g, err := c.writingGate(ctx, w, t, atts, val)
		if err != nil {
			return true, c.blockAttempt(w, val, ExecBlocked, "the gate cannot judge "+short(head)+": "+err.Error()+"; fix it, then retry")
		}
		if len(g.Text) > 0 && revisions(atts) < writingRevisions {
			return next(PhaseIntegrate, leadStep(PhaseIntegrate, head))
		}
		ok, err := c.writingReady(ctx, w, t, atts, val, g)
		if err != nil {
			return true, c.blockAttempt(w, val, ExecBlocked, "writing the result: "+err.Error()+"; fix it, then retry")
		}
		return ok, nil
	}
	return false, nil
}

// revisions counts the lead's integration steps after a validation: the
// rounds the text went back after failing it.
func revisions(atts []*Attempt) int {
	n, validated := 0, false
	for _, a := range atts {
		switch {
		case a.Role == RoleValidator && a.ExecState == ExecFinished:
			validated = true
		case a.Role == RoleLead && a.Phase == PhaseIntegrate && a.ExecState == ExecFinished && validated:
			n++
		}
	}
	return n
}
