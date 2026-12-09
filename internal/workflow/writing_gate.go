package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// Versions, programmatic checks, the registers guard, the gate and the
// result of a writing workflow. The gate trusts nothing an agent wrote
// about the text it judges: it reads the text from the branch head and runs
// the checks itself, and the lead may not strengthen the registers.

// materialFile is one file of the materials as it was when the workflow
// was created.
type materialFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// materialsInventory is what the materials held at creation.
type materialsInventory struct {
	// Paths are the materials as given; empty means the whole repository,
	// pinned by the base commit.
	Paths []string       `json:"paths"`
	Files []materialFile `json:"files"`
	// Truncated says the inventory stopped at maxMaterialFiles.
	Truncated bool `json:"truncated,omitempty"`
}

const maxMaterialFiles = 5000

// hashMaterials lists and hashes the files of the materials. Version
// control metadata is left out.
func hashMaterials(paths []string) (materialsInventory, error) {
	inv := materialsInventory{Paths: paths, Files: []materialFile{}}
	for _, root := range paths {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if len(inv.Files) >= maxMaterialFiles {
				inv.Truncated = true
				return filepath.SkipAll
			}
			sum, size, err := fileSHA256(p)
			if err != nil {
				return err
			}
			inv.Files = append(inv.Files, materialFile{Path: p, SHA256: sum, Size: size})
			return nil
		})
		if err != nil {
			return inv, fmt.Errorf("reading the materials in %s: %w", root, err)
		}
	}
	return inv, nil
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path) // #nosec G304 -- a material the user named
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// materialsChanged lists the material files that changed, vanished or
// appeared since the workflow was created.
func (c *Controller) materialsChanged(w *Workflow) []string {
	var then materialsInventory
	if err := readJSONLoose(filepath.Join(c.writingDir(w), "materials.json"), &then); err != nil {
		return []string{"the materials inventory cannot be read: " + err.Error()}
	}
	now, err := hashMaterials(then.Paths)
	if err != nil {
		return []string{err.Error()}
	}
	old := map[string]string{}
	for _, f := range then.Files {
		old[f.Path] = f.SHA256
	}
	var out []string
	for _, f := range now.Files {
		sum, ok := old[f.Path]
		switch {
		case !ok:
			out = append(out, "new: "+f.Path)
		case sum != f.SHA256:
			out = append(out, "changed: "+f.Path)
		}
		delete(old, f.Path)
	}
	for p := range old {
		out = append(out, "gone: "+p)
	}
	sort.Strings(out)
	return out
}

// versionDir holds what the workflow recorded about one version of the
// text: the registers as the lead left them with it.
func (c *Controller) versionDir(w *Workflow, commit string) string {
	return filepath.Join(c.writingDir(w), "versions", commit)
}

// checkEvidenceRegisters checks the registers the evidence builder wrote.
func checkEvidenceRegisters(path string) error {
	var r Registers
	if err := readJSONLoose(path, &r); err != nil {
		if errors.Is(err, ErrNoReport) {
			return fmt.Errorf("the report is written but %s is missing", path)
		}
		return err
	}
	if errs := ValidateRegisters(r); len(errs) > 0 {
		return fmt.Errorf("the registers are not valid: %s", strings.Join(errs, "; "))
	}
	return nil
}

// adoptRegisters makes the evidence builder's registers the lead's working
// copy and the record of the base version.
func (c *Controller) adoptRegisters(w *Workflow, ev *Attempt) error {
	b, err := os.ReadFile(filepath.Join(ev.ArtifactsDir, WritingRegistersFile))
	if err != nil {
		return fmt.Errorf("reading the evidence registers: %w", err)
	}
	dir := c.versionDir(w, w.BaseCommit)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	if err := atomicfile.WriteFileDurable(filepath.Join(dir, WritingRegistersFile), b, 0o644); err != nil {
		return fmt.Errorf("recording the registers: %w", err)
	}
	return atomicfile.WriteFileDurable(filepath.Join(c.writingDir(w), WritingRegistersFile), b, 0o644)
}

// checkIntake checks what the lead's intake must leave, the brief and the
// rules as it read them, and keeps a copy of those rules: the checks and
// the gate apply that copy, and no later step may change them.
func (c *Controller) checkIntake(w *Workflow) string {
	dir := c.writingDir(w)
	var b Brief
	if err := readJSONLoose(filepath.Join(dir, WritingBriefFile), &b); err != nil {
		return "the report is written but the brief is missing or unreadable: " + err.Error()
	}
	if strings.TrimSpace(b.DocType) == "" || strings.TrimSpace(b.Language) == "" || (b.Mode != "new" && b.Mode != "edit") {
		return "the brief needs doc_type, language and mode (new or edit)"
	}
	var r Rules
	if err := readJSONLoose(filepath.Join(dir, WritingRulesFile), &r); err != nil {
		return "the report is written but the rules are missing or unreadable: " + err.Error()
	}
	if errs := ValidateRules(r); len(errs) > 0 {
		return "the rules are not valid: " + strings.Join(errs, "; ")
	}
	if err := writeJSONFile(filepath.Join(dir, WritingRulesIntakeFile), r); err != nil {
		return "the rules cannot be recorded: " + err.Error()
	}
	return ""
}

// claimStrength orders claim statuses: the lead may keep or weaken a
// status, never raise it.
var claimStrength = map[string]int{ClaimVerified: 3, ClaimPartial: 2, ClaimUnverified: 1, ClaimMissingSource: 0, ClaimContradicted: 0}

// guardRegisters lists what the lead changed in the registers that only
// the evidence may change: the sources, a claim's evidence, a claim's
// status upwards, a new claim with evidence or a status above unverified.
func guardRegisters(prev, cur Registers) []string {
	var out []string
	sources := func(r Registers) map[string]SourceEntry {
		m := map[string]SourceEntry{}
		for _, s := range r.Sources {
			m[s.ID] = s
		}
		return m
	}
	ps, cs := sources(prev), sources(cur)
	for id, s := range cs {
		if p, ok := ps[id]; !ok {
			out = append(out, "source "+id+" was added")
		} else if p != s {
			out = append(out, "source "+id+" was changed")
		}
	}
	for id := range ps {
		if _, ok := cs[id]; !ok {
			out = append(out, "source "+id+" was removed")
		}
	}
	claims := map[string]ClaimEntry{}
	for _, cl := range prev.Claims {
		claims[cl.ID] = cl
	}
	for _, cl := range cur.Claims {
		p, ok := claims[cl.ID]
		switch {
		case !ok && len(cl.Evidence) > 0:
			out = append(out, "new claim "+cl.ID+" has evidence")
		case !ok && cl.Status != ClaimUnverified && cl.Status != ClaimMissingSource:
			out = append(out, "new claim "+cl.ID+" is "+cl.Status+", want unverified or missing_source")
		case ok && (len(p.Evidence) > 0 || len(cl.Evidence) > 0) && !reflect.DeepEqual(p.Evidence, cl.Evidence):
			out = append(out, "the evidence of claim "+cl.ID+" was changed")
		case ok && claimStrength[cl.Status] > claimStrength[p.Status]:
			out = append(out, "claim "+cl.ID+" was raised from "+p.Status+" to "+cl.Status)
		}
		delete(claims, cl.ID)
	}
	for id := range claims {
		out = append(out, "claim "+id+" was removed (keep it and clear its location when the text no longer makes it)")
	}
	sort.Strings(out)
	return out
}

// acceptVersion checks the version a lead step reports and records it: the
// commit is the head of the workflow's branch and the checkout is clean,
// and the version keeps what checkVersion holds it to. It returns the full
// commit id, or why the version cannot be used.
func (c *Controller) acceptVersion(ctx context.Context, w *Workflow, t *Task, a *Attempt, commit string) (string, string) {
	spec, err := t.Spec()
	if err != nil {
		return "", err.Error()
	}
	full, err := RevParse(ctx, a.Workspace, strings.TrimSpace(commit))
	if err != nil || full == "" {
		return "", "the reported commit " + commit + " does not exist"
	}
	head, err := RevParse(ctx, w.RepoPath, "refs/heads/"+a.Branch)
	if err != nil || head != full {
		return "", "the reported commit " + commit + " is not the head of branch " + a.Branch
	}
	if dirt, err := Dirt(ctx, a.Workspace); err != nil {
		return "", err.Error()
	} else if len(dirt) > 0 {
		return "", "the checkout has changes that are not committed: " + strings.Join(dirt, "; ")
	}
	if why := c.checkVersion(ctx, w, spec, a.CandidateCommit, full); why != "" {
		return "", why
	}
	return full, ""
}

// checkVersion holds a new version of the text to what only the lead may
// change, and records its registers: it follows the previous version,
// changes only the manuscript, which stays a text file; the rules are
// those of the intake and the registers are only changed where the lead
// may change them. It returns why the version cannot be used.
func (c *Controller) checkVersion(ctx context.Context, w *Workflow, spec TaskSpec, prev, full string) string {
	if ok, err := IsAncestor(ctx, w.RepoPath, prev, full); err != nil || !ok {
		return "the commit does not follow the previous version " + prev
	}
	if full != prev {
		changed, err := gitPaths(ctx, w.RepoPath, "diff", "--name-only", "-z", prev, full)
		if err != nil {
			return err.Error()
		}
		for _, f := range changed {
			if f != spec.Manuscript {
				return "the version changes " + f + "; change only the manuscript " + spec.Manuscript
			}
		}
	}
	text, err := manuscriptAt(ctx, w.RepoPath, full, spec.Manuscript)
	if err != nil {
		return "the version has no manuscript " + spec.Manuscript
	}
	if !isText([]byte(text)) {
		return "the manuscript is no longer a text file"
	}
	dir := c.writingDir(w)
	var rules, intake Rules
	if err := readJSONLoose(filepath.Join(dir, WritingRulesFile), &rules); err != nil {
		return "the rules cannot be read: " + err.Error()
	}
	if err := readJSONLoose(filepath.Join(dir, WritingRulesIntakeFile), &intake); err != nil {
		return "the rules of the intake cannot be read: " + err.Error()
	}
	if !reflect.DeepEqual(normalRules(rules), normalRules(intake)) {
		return "the rules were changed after the intake; they stay as the intake set them: restore " + filepath.Join(dir, WritingRulesFile)
	}
	var old, cur Registers
	if err := readJSONLoose(filepath.Join(c.versionDir(w, prev), WritingRegistersFile), &old); err != nil {
		return "the registers of the previous version cannot be read: " + err.Error()
	}
	b, err := os.ReadFile(filepath.Join(dir, WritingRegistersFile))
	if err != nil {
		return "the registers cannot be read: " + err.Error()
	}
	if err := json.Unmarshal(b, &cur); err != nil {
		return "the registers are not valid JSON: " + err.Error()
	}
	if errs := ValidateRegisters(cur); len(errs) > 0 {
		return "the registers are not valid: " + strings.Join(errs, "; ")
	}
	if bad := guardRegisters(old, cur); len(bad) > 0 {
		return "the registers were changed where only the evidence may change them: " + strings.Join(bad, "; ")
	}
	vdir := c.versionDir(w, full)
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		return err.Error()
	}
	if err := atomicfile.WriteFileDurable(filepath.Join(vdir, WritingRegistersFile), b, 0o644); err != nil {
		return err.Error()
	}
	return ""
}

// normalRules is r with every empty list as nil: JSON's [] and an omitted
// list say the same.
func normalRules(r Rules) Rules {
	strs := func(s []string) []string {
		if len(s) == 0 {
			return nil
		}
		return s
	}
	out := Rules{SchemaVersion: r.SchemaVersion}
	for _, x := range r.Rules {
		x.Forbid, x.Require = strs(x.Forbid), strs(x.Require)
		out.Rules = append(out.Rules, x)
	}
	for _, x := range r.Terms {
		x.Avoid = strs(x.Avoid)
		out.Terms = append(out.Terms, x)
	}
	for _, x := range r.Conflicts {
		x.Rules = strs(x.Rules)
		out.Conflicts = append(out.Conflicts, x)
	}
	return out
}

// gitPaths runs a git command that lists paths with -z: unquoted, whatever
// characters they hold.
func gitPaths(ctx context.Context, repo string, args ...string) ([]string, error) {
	out, err := gitCmd(ctx, repo, args...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// manuscriptAt reads the manuscript as committed.
func manuscriptAt(ctx context.Context, repo, commit, path string) (string, error) {
	return gitCmd(ctx, repo, "show", commit+":"+path)
}

// versionChecks runs the programmatic checks on one version, from the
// commit: never from a checkout or a stored result.
func (c *Controller) versionChecks(ctx context.Context, w *Workflow, t *Task, commit string) (CheckReport, error) {
	spec, err := t.Spec()
	if err != nil {
		return CheckReport{}, err
	}
	text, err := manuscriptAt(ctx, w.RepoPath, commit, spec.Manuscript)
	if err != nil {
		return CheckReport{}, fmt.Errorf("reading the manuscript at %s: %w", commit, err)
	}
	var rules Rules
	if err := readJSONLoose(filepath.Join(c.writingDir(w), WritingRulesIntakeFile), &rules); err != nil {
		return CheckReport{}, fmt.Errorf("reading the rules of the intake: %w", err)
	}
	var regs Registers
	if err := readJSONLoose(filepath.Join(c.versionDir(w, commit), WritingRegistersFile), &regs); err != nil {
		return CheckReport{}, fmt.Errorf("reading the registers of %s: %w", commit, err)
	}
	files, err := gitPaths(ctx, w.RepoPath, "ls-tree", "-r", "--name-only", "-z", commit)
	if err != nil {
		return CheckReport{}, err
	}
	var bibs []string
	for _, f := range files {
		if strings.HasSuffix(strings.ToLower(f), ".bib") {
			b, err := gitCmd(ctx, w.RepoPath, "show", commit+":"+f)
			if err != nil {
				return CheckReport{}, err
			}
			bibs = append(bibs, b)
		}
	}
	var bib map[string]bool
	if len(bibs) > 0 {
		bib = BibliographyKeys(bibs...)
	}
	return RunWritingChecks(WritingCheckInput{Manuscript: spec.Manuscript, Commit: commit, Text: text, Rules: rules,
		Registers: regs, Bibliography: bib}), nil
}

// registerItem is one thing the lead must decide on when it integrates: a
// reviewer's or the validator's finding, or a failed check.
type registerItem struct {
	Ref     string          `json:"ref"`
	From    string          `json:"from"` // science review, claims review, editing review, validation, check
	Finding *WritingFinding `json:"finding,omitempty"`
	Check   *CheckResult    `json:"check,omitempty"`
}

// writingRegister is what the lead integrates in one step.
type writingRegister struct {
	Version string         `json:"version"`
	Items   []registerItem `json:"items"`
	// NotReviewed names the reviews that gave no report.
	NotReviewed []string `json:"not_reviewed,omitempty"`
}

// buildWritingRegister collects what an integration step decides on: the
// reviews of the version (the first integration) or the last validation
// (a revision), and every failed check of the version.
func (c *Controller) buildWritingRegister(ctx context.Context, k Kind, w *Workflow, t *Task, atts []*Attempt, a *Attempt) (writingRegister, CheckReport, error) {
	reg := writingRegister{Version: a.CandidateCommit, Items: []registerItem{}}
	checks, err := c.versionChecks(ctx, w, t, a.CandidateCommit)
	if err != nil {
		return reg, checks, err
	}
	if val := lastFinished(atts, RoleValidator, PhaseValidate); val != nil && val.CandidateCommit == a.CandidateCommit {
		r, err := ReadValidationReport(filepath.Join(val.ArtifactsDir, ReportFile), val)
		if err != nil {
			return reg, checks, err
		}
		for i := range r.Findings {
			f := r.Findings[i]
			reg.Items = append(reg.Items, registerItem{Ref: "V-" + f.ID, From: "validation", Finding: &f})
		}
		for n, u := range r.Unregistered {
			f := WritingFinding{ID: fmt.Sprintf("U%d", n+1), Location: "the text", Category: "register", Severity: SeverityMajor,
				Explanation:    "a significant claim of the text is not in the claim register: " + u,
				ProposedChange: "register it (unverified or missing_source) or remove it from the text", Confidence: "high", Fix: "text"}
			reg.Items = append(reg.Items, registerItem{Ref: "V-" + f.ID, From: "validation", Finding: &f})
		}
	} else {
		for i, p := range k.Peers {
			var got *Attempt
			for j := len(atts) - 1; j >= 0; j-- {
				if q := atts[j]; q.Role == RolePeer && q.ExecState == ExecFinished && q.CandidateCommit == a.CandidateCommit && p.runs(q) {
					got = q
					break
				}
			}
			from := p.Duty + " review"
			if got == nil {
				reg.NotReviewed = append(reg.NotReviewed, from)
				continue
			}
			r, ok := usableReview(got)
			if !ok {
				reg.NotReviewed = append(reg.NotReviewed, from+" ("+got.Reason+")")
				continue
			}
			for j := range r.Findings {
				f := r.Findings[j]
				reg.Items = append(reg.Items, registerItem{Ref: fmt.Sprintf("R%d-%s", i+1, f.ID), From: from, Finding: &f})
			}
		}
	}
	for i := range checks.Checks {
		ch := checks.Checks[i]
		if ch.Status == "fail" {
			reg.Items = append(reg.Items, registerItem{Ref: ch.ID, From: "check", Check: &ch})
		}
	}
	return reg, checks, nil
}

// checkDecisions checks that the integration decided on every item of its
// register and on nothing else.
func (c *Controller) checkDecisions(a *Attempt, r IntegrationReport) string {
	var reg writingRegister
	if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "register.json"), &reg); err != nil {
		return "the register of this step cannot be read: " + err.Error()
	}
	want := map[string]bool{}
	for _, it := range reg.Items {
		want[it.Ref] = true
	}
	got := map[string]bool{}
	var unknown, twice []string
	for _, d := range r.Decisions {
		switch {
		case !want[d.Ref]:
			unknown = append(unknown, d.Ref)
		case got[d.Ref]:
			twice = append(twice, d.Ref)
		}
		got[d.Ref] = true
	}
	var missing []string
	for _, it := range reg.Items {
		if !got[it.Ref] {
			missing = append(missing, it.Ref)
		}
	}
	switch {
	case len(missing) > 0:
		return "no decision on " + strings.Join(missing, ", ")
	case len(unknown) > 0:
		return "decisions on refs the register does not have: " + strings.Join(unknown, ", ")
	case len(twice) > 0:
		return "more than one decision on " + strings.Join(twice, ", ") + "; decide each once"
	}
	return ""
}

// writingGateResult is what stands between a version and completion, by
// what closes it.
type writingGateResult struct {
	Head       string
	Checks     CheckReport
	Validation ValidationReport
	Text       []string // the lead can fix it in the text
	Evidence   []string // needs material the workflow does not have
	Decisions  []string // needs the user's choice
	Conflicts  []string // rules that cannot all hold
}

// writingGate judges the validated head: the validation of exactly this
// version, the checks run now on its committed text, the rule conflicts
// and the decisions the lead left to the user.
func (c *Controller) writingGate(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, val *Attempt) (writingGateResult, error) {
	g := writingGateResult{Head: val.CandidateCommit}
	var err error
	if g.Checks, err = c.versionChecks(ctx, w, t, g.Head); err != nil {
		return g, err
	}
	if g.Validation, err = ReadValidationReport(filepath.Join(val.ArtifactsDir, ReportFile), val); err != nil {
		return g, err
	}
	for _, ch := range g.Checks.Failed(checkHard) {
		g.Text = append(g.Text, fmt.Sprintf("check %s failed: %s (%s)", ch.ID, ch.Detail, orNone(ch.Location)))
	}
	significant := 0
	for _, f := range g.Validation.Findings {
		if !f.Significant() {
			continue
		}
		significant++
		line := fmt.Sprintf("%s %s at %s: %s", f.Severity, f.ID, f.Location, f.Explanation)
		switch f.Fix {
		case "evidence":
			g.Evidence = append(g.Evidence, line)
		case "decision":
			g.Decisions = append(g.Decisions, line)
		default:
			g.Text = append(g.Text, line)
		}
	}
	for _, u := range g.Validation.Unregistered {
		g.Text = append(g.Text, "unregistered claim: "+u)
	}
	if g.Validation.Verdict != "pass" && significant == 0 && len(g.Validation.Unregistered) == 0 {
		g.Text = append(g.Text, "the validation failed the text: "+g.Validation.Summary)
	}
	if integ := lastFinished(atts, RoleLead, PhaseIntegrate); integ != nil {
		if r, err := ReadIntegrationReport(filepath.Join(integ.ArtifactsDir, ReportFile), integ); err == nil {
			g.Decisions = append(g.Decisions, r.DecisionsNeeded...)
		}
	}
	var rules Rules
	if err := readJSONLoose(filepath.Join(c.writingDir(w), WritingRulesIntakeFile), &rules); err == nil {
		for _, cf := range rules.Conflicts {
			g.Conflicts = append(g.Conflicts, fmt.Sprintf("%s: %s (decide: %s)", strings.Join(cf.Rules, ", "), cf.Issue, cf.Decision))
		}
	}
	return g, nil
}

// outcome is why the workflow ends, the first that applies.
func (g writingGateResult) outcome() string {
	switch {
	case len(g.Conflicts) > 0:
		return OutcomeRuleConflict
	case len(g.Decisions) > 0:
		return OutcomeNeedsDecisions
	case len(g.Evidence) > 0:
		return OutcomeEvidenceGaps
	case len(g.Text) > 0:
		return OutcomeRoundsExhausted
	}
	return OutcomeCompleted
}

// writingResult is result.json: the machine-readable end of a writing
// workflow.
type writingResult struct {
	SchemaVersion    int                 `json:"schema_version"`
	WorkflowID       string              `json:"workflow_id"`
	Outcome          string              `json:"outcome"`
	Manuscript       string              `json:"manuscript"`
	Branch           string              `json:"branch"`
	Base             string              `json:"base"`
	Commit           string              `json:"commit"`
	Revisions        int                 `json:"revisions"`
	Validation       writingValidation   `json:"validation"`
	FailedChecks     []CheckResult       `json:"failed_checks"`
	ChecksRun        int                 `json:"checks_run"`
	Problems         map[string][]string `json:"problems"`
	Decisions        []writingDecision   `json:"decisions"`
	MaterialsChanged []string            `json:"materials_changed"`
	NotReviewed      []string            `json:"not_reviewed"`
	Files            map[string]string   `json:"files"`
}

type writingValidation struct {
	Attempt  string           `json:"attempt"`
	Verdict  string           `json:"verdict"`
	Summary  string           `json:"summary"`
	Findings []WritingFinding `json:"findings"`
}

// writingDecision is one ruling of the lead, with the step it was made in.
type writingDecision struct {
	Step string `json:"step"`
	Decision
}

// writingReady ends a writing workflow: result.json, result.md, the diff,
// the final text and registers, and the workflow's result commit on its
// branch. The user's branches are not touched.
func (c *Controller) writingReady(ctx context.Context, w *Workflow, t *Task, atts []*Attempt, val *Attempt, g writingGateResult) (bool, error) {
	spec, err := t.Spec()
	if err != nil {
		return false, err
	}
	dir := c.writingDir(w)
	files := map[string]string{
		"report": c.ResultPath(w), "result": filepath.Join(c.Root, w.ID, "result.json"),
		"diff": filepath.Join(dir, "diff.patch"), "registers": filepath.Join(dir, "registers.final.json"),
		"checks": filepath.Join(dir, "checks.json"), "text": filepath.Join(dir, "final"+filepath.Ext(spec.Manuscript)),
	}
	patch, err := DiffPatch(ctx, w.RepoPath, w.BaseCommit, g.Head)
	if err != nil {
		return false, err
	}
	text, err := manuscriptAt(ctx, w.RepoPath, g.Head, spec.Manuscript)
	if err != nil {
		return false, err
	}
	regs, err := os.ReadFile(filepath.Join(c.versionDir(w, g.Head), WritingRegistersFile))
	if err != nil {
		return false, fmt.Errorf("reading the final registers: %w", err)
	}
	res := writingResult{SchemaVersion: 1, WorkflowID: w.ID, Outcome: g.outcome(), Manuscript: spec.Manuscript,
		Branch: writingBranch(w), Base: w.BaseCommit, Commit: g.Head, Revisions: revisions(atts),
		Validation:   writingValidation{Attempt: val.ID, Verdict: g.Validation.Verdict, Summary: g.Validation.Summary, Findings: g.Validation.Findings},
		FailedChecks: g.Checks.Failed(""), ChecksRun: len(g.Checks.Checks),
		Problems:  map[string][]string{"text": g.Text, "evidence": g.Evidence, "decisions": g.Decisions, "rule_conflicts": g.Conflicts},
		Decisions: []writingDecision{}, MaterialsChanged: c.materialsChanged(w), Files: files}
	if res.FailedChecks == nil {
		res.FailedChecks = []CheckResult{}
	}
	res.NotReviewed = []string{}
	for _, a := range atts {
		if a.Role != RoleLead || a.Phase != PhaseIntegrate || a.ExecState != ExecFinished {
			continue
		}
		if len(res.Decisions) == 0 {
			// The first integration took the reviews.
			var reg writingRegister
			if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "register.json"), &reg); err == nil && len(reg.NotReviewed) > 0 {
				res.NotReviewed = reg.NotReviewed
			}
		}
		if r, err := ReadIntegrationReport(filepath.Join(a.ArtifactsDir, ReportFile), a); err == nil {
			for _, d := range r.Decisions {
				res.Decisions = append(res.Decisions, writingDecision{Step: a.ID, Decision: d})
			}
		}
	}
	for path, data := range map[string][]byte{files["diff"]: []byte(patch), files["text"]: []byte(text + "\n"), files["registers"]: regs} {
		if err := atomicfile.WriteFileDurable(path, data, 0o644); err != nil {
			return false, fmt.Errorf("writing %s: %w", filepath.Base(path), err)
		}
	}
	if err := writeJSONFile(files["checks"], g.Checks); err != nil {
		return false, err
	}
	if err := writeJSONFile(files["result"], res); err != nil {
		return false, err
	}
	if err := atomicfile.WriteFileDurable(files["report"], []byte(writingReport(res)), 0o644); err != nil {
		return false, fmt.Errorf("writing the report: %w", err)
	}
	headline := res.Outcome
	switch res.Outcome {
	case OutcomeCompleted:
		headline += ": the validation passed and no hard check fails"
		if soft := len(res.FailedChecks); soft > 0 {
			headline += "; " + plural(soft, "soft check") + " fail"
		}
	case OutcomeRuleConflict:
		headline += ": " + plural(len(g.Conflicts), "rule conflict") + " to decide"
	case OutcomeNeedsDecisions:
		headline += ": " + plural(len(g.Decisions), "decision") + " for the user"
	case OutcomeEvidenceGaps:
		headline += ": " + plural(len(g.Evidence), "problem") + " need material the workflow does not have"
	case OutcomeRoundsExhausted:
		headline += ": " + plural(len(g.Text), "problem") + " left after the last revision"
	}
	if len(res.NotReviewed) > 0 {
		headline += "; not reviewed: " + strings.Join(res.NotReviewed, ", ")
	}
	acc := AccAccepted
	if res.Outcome != OutcomeCompleted {
		acc = AccInconclusive
	}
	return true, c.Store.Update(func(tx *Tx) error {
		t.ExecState, t.Phase, t.Acceptance, t.Reason = ExecFinished, PhaseDone, acc, headline
		if err := tx.UpdateTask(t); err != nil {
			return err
		}
		w.State, w.Phase, w.Reason = StateReady, PhaseDone, headline
		w.ResultCommit, w.ResultBranch = g.Head, writingBranch(w)
		if err := tx.UpdateWorkflow(w); err != nil {
			return err
		}
		return tx.AddEvent(w.ID, val.ID, "ready", map[string]any{"result": c.ResultPath(w), "outcome": res.Outcome, "commit": g.Head})
	})
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// writingReport is result.md: the short report for the user.
func writingReport(r writingResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Writing workflow %s: %s\n\n", r.WorkflowID, r.Outcome)
	fmt.Fprintf(&b, "- Manuscript: %s\n- Result: commit %s on branch %s (from %s); your branches are unchanged.\n",
		r.Manuscript, r.Commit, r.Branch, r.Base)
	fmt.Fprintf(&b, "- Take it: `git diff %s %s` shows the change; `git merge %s` takes it.\n", r.Base, r.Commit, r.Branch)
	fmt.Fprintf(&b, "- Validation (%s): %s. %s\n", r.Validation.Attempt, r.Validation.Verdict, r.Validation.Summary)
	fmt.Fprintf(&b, "- Programmatic checks: %d run, %d failed.\n- Revisions after a failed validation: %d.\n",
		r.ChecksRun, len(r.FailedChecks), r.Revisions)
	if len(r.NotReviewed) > 0 {
		fmt.Fprintf(&b, "- Not reviewed (the reviewer gave no usable review): %s.\n", strings.Join(r.NotReviewed, "; "))
	}
	sections := []struct{ key, title string }{
		{"rule_conflicts", "Rule conflicts to decide"}, {"decisions", "Decisions for you"},
		{"evidence", "Problems that need material the workflow does not have"}, {"text", "Problems left in the text"},
	}
	for _, s := range sections {
		if items := r.Problems[s.key]; len(items) > 0 {
			fmt.Fprintf(&b, "\n## %s\n\n", s.title)
			for _, it := range items {
				fmt.Fprintf(&b, "- %s\n", it)
			}
		}
	}
	var accepted, rejected int
	var unresolved []string
	for _, d := range r.Decisions {
		switch d.Status {
		case "accepted":
			accepted++
		case "rejected":
			rejected++
		default:
			unresolved = append(unresolved, fmt.Sprintf("%s (%s): %s", d.Ref, d.Step, d.Reason))
		}
	}
	fmt.Fprintf(&b, "\n## Review findings\n\n%d accepted, %d rejected, %d unresolved (the full log with reasons is in result.json).\n",
		accepted, rejected, len(unresolved))
	for _, u := range unresolved {
		fmt.Fprintf(&b, "- Unresolved %s\n", u)
	}
	if len(r.MaterialsChanged) > 0 {
		fmt.Fprintf(&b, "\n## Materials changed while the workflow ran\n\nThe evidence was built from the earlier state.\n\n")
		for _, m := range r.MaterialsChanged {
			fmt.Fprintf(&b, "- %s\n", m)
		}
	}
	fmt.Fprintf(&b, "\n## Files\n\n")
	keys := make([]string, 0, len(r.Files))
	for k := range r.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "- %s: %s\n", k, r.Files[k])
	}
	return b.String()
}
