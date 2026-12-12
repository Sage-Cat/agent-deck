package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// Check outcomes for one run and for a series.
const (
	OutcomePass      = "pass"
	OutcomeFail      = "fail"    // the product failed: exit code says so
	OutcomeInfra     = "infra"   // the run proves nothing about the product
	OutcomeTimeout   = "timeout" // treated as infra unless a spec says otherwise
	OutcomePreflight = "preflight_failed"
	OutcomeKnownBase = "known_baseline_failure"
)

// Verification verdicts.
const (
	VerdictPass         = "pass"
	VerdictFail         = "fail"
	VerdictInconclusive = "inconclusive"
	VerdictWaitInput    = "waiting_input" // a preflight said the resources are not usable
)

// Receipt is what the runner itself observed for one command run. It is
// written by the runner, never reconstructed from an agent's account.
type Receipt struct {
	SchemaVersion int       `json:"schema_version"`
	WorkflowID    string    `json:"workflow_id"`
	AttemptID     string    `json:"attempt_id"`
	SnapshotID    string    `json:"snapshot_id"`
	Check         string    `json:"check"`
	Kind          string    `json:"kind"` // "check" or "preflight"
	Run           int       `json:"run"`
	Argv          []string  `json:"argv"`
	Cwd           string    `json:"cwd"`
	StartedAt     time.Time `json:"started_at"`
	FinishedAt    time.Time `json:"finished_at"`
	ExitCode      int       `json:"exit_code"`
	Signal        string    `json:"signal,omitempty"`
	TimedOut      bool      `json:"timed_out"`
	StartError    string    `json:"start_error,omitempty"`
	Outcome       string    `json:"outcome"`
	StdoutPath    string    `json:"stdout_path"`
	StdoutSHA256  string    `json:"stdout_sha256"`
	StderrPath    string    `json:"stderr_path"`
	StderrSHA256  string    `json:"stderr_sha256"`
	Untracked     []string  `json:"untracked_after,omitempty"`
	// Survivors is set when processes of the check's group still lived
	// after it ended and a SIGKILL: its resources cannot be taken as free.
	Survivors bool `json:"survivors,omitempty"`
	// Cases are the test cases the run executed, read the way the check's
	// Cases says; CasesError is why they could not be read.
	Cases      []CaseResult `json:"cases,omitempty"`
	CasesError string       `json:"cases_error,omitempty"`
	// Signature is the normalised signature of a failing run, for a check
	// that records signatures.
	Signature string `json:"failure_signature,omitempty"`
	// Image and Container are the image and the container a containerised
	// run used.
	Image     string `json:"image,omitempty"`
	Container string `json:"container,omitempty"`
}

// RunRef points at one receipt from a summary.
type RunRef struct {
	Run           int    `json:"run"`
	Outcome       string `json:"outcome"`
	ExitCode      int    `json:"exit_code"`
	Receipt       string `json:"receipt"`
	ReceiptSHA256 string `json:"receipt_sha256"`
}

// CheckOutcome is the result of one check's series.
type CheckOutcome struct {
	Name     string   `json:"name"`
	Outcome  string   `json:"outcome"`
	PassRule string   `json:"pass_rule"`
	Required int      `json:"required"`
	Passed   int      `json:"passed"`
	Runs     []RunRef `json:"runs"`
	Reason   string   `json:"reason,omitempty"`

	survivors bool // a run left processes behind
}

// VerificationSummary is the runner's machine-readable report.
type VerificationSummary struct {
	SchemaVersion int            `json:"schema_version"`
	ReportType    string         `json:"report_type"`
	WorkflowID    string         `json:"workflow_id"`
	TaskID        string         `json:"task_id"`
	AttemptID     string         `json:"attempt_id"`
	SnapshotID    string         `json:"snapshot_id"`
	Phase         string         `json:"phase"`
	Candidate     string         `json:"candidate_commit"`
	Verdict       string         `json:"verdict"`
	Reason        string         `json:"reason,omitempty"`
	Checks        []CheckOutcome `json:"checks"`
	// Survivors names checks whose processes outlived them: the leases of
	// this verification must stay held until the user releases them.
	Survivors []string `json:"survivors,omitempty"`
	// Restore are the runs of the spec's Restore commands.
	Restore []CheckOutcome `json:"restore,omitempty"`
	// Unsettled names what the checks touched and nothing shows to be in
	// its agreed end state: a Restore command that did not pass or did not
	// run, a Leave entry of a run that stopped early.
	Unsettled  []string  `json:"unsettled,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

// CheckRunSpec is everything the runner needs; the controller writes it
// next to the attempt before launching the runner.
type CheckRunSpec struct {
	WorkflowID string   `json:"workflow_id"`
	TaskID     string   `json:"task_id"`
	AttemptID  string   `json:"attempt_id"`
	SnapshotID string   `json:"snapshot_id"`
	Phase      string   `json:"phase"`
	Worktree   string   `json:"worktree"`
	Candidate  string   `json:"candidate_commit"`
	Artifacts  string   `json:"artifacts_dir"`
	Profile    Profile  `json:"profile"`
	Manifest   Manifest `json:"manifest"`
	// KnownBaselineFailures names checks that failed on the base commit.
	KnownBaselineFailures []string `json:"known_baseline_failures,omitempty"`
	// Restore run after the checks, whatever their result, once one of them
	// started: each puts back what the checks changed outside this machine
	// (a device) and passes only when it has seen that state.
	Restore []Check `json:"restore,omitempty"`
	// Leave names what stays as the checks left it, by agreement.
	Leave []string `json:"leave,omitempty"`
}

// Artifact file names inside an attempt directory.
const (
	SpecFile    = "check-spec.json"
	SummaryFile = "verification.json"
	ReportFile  = "report.json"
	PlanFile    = "plan.md"
	PromptFile  = "prompt.md"
)

// killGrace is how long a timed-out check's process group gets between
// SIGTERM and SIGKILL.
var killGrace = 5 * time.Second

// RunChecks runs every check of spec.Phase in order and writes receipts and
// the summary under spec.Artifacts. A check whose preflight fails stops the
// run with VerdictWaitInput: nothing is reset or retried here.
func RunChecks(ctx context.Context, spec CheckRunSpec) (VerificationSummary, error) {
	sum := VerificationSummary{
		SchemaVersion: 1, ReportType: "verification",
		WorkflowID: spec.WorkflowID, TaskID: spec.TaskID, AttemptID: spec.AttemptID,
		SnapshotID: spec.SnapshotID, Phase: spec.Phase, Candidate: spec.Candidate,
		StartedAt: time.Now().UTC(),
	}
	known := map[string]bool{}
	for _, n := range spec.KnownBaselineFailures {
		known[n] = true
	}
	verdict := VerdictPass
	ran, complete := 0, true
	for _, c := range spec.Profile.Checks {
		if !c.RunsIn(spec.Phase) {
			continue
		}
		if ctx.Err() != nil {
			verdict, sum.Reason, complete = VerdictInconclusive, "verification cancelled", false
			break
		}
		ran++
		if reason := integrity(ctx, spec); reason != "" {
			verdict, sum.Reason, complete = VerdictInconclusive, reason, false
			break
		}
		out, err := runSeries(ctx, spec, c)
		if err != nil {
			return sum, err
		}
		if out.Outcome == OutcomeFail && c.AllowBaselineFailures && known[c.Name] {
			out.Outcome = OutcomeKnownBase
		}
		sum.Checks = append(sum.Checks, out)
		if out.survivors {
			sum.Survivors = append(sum.Survivors, c.Name)
			verdict, sum.Reason, complete = VerdictInconclusive, fmt.Sprintf("processes of check %s outlived it; its resources stay leased", c.Name), false
			break
		}
		if ctx.Err() != nil {
			verdict, sum.Reason, complete = VerdictInconclusive, "verification cancelled", false
			break
		}
		if out.Outcome == OutcomePreflight {
			verdict, sum.Reason, complete = VerdictWaitInput, fmt.Sprintf("preflight of %s failed: %s", c.Name, out.Reason), false
			break
		}
		if reason := integrity(ctx, spec); reason != "" {
			verdict, sum.Reason, complete = VerdictInconclusive, reason+" (after "+c.Name+")", false
			break
		}
		switch out.Outcome {
		case OutcomeFail:
			verdict = VerdictFail
		case OutcomeInfra, OutcomeTimeout:
			if verdict == VerdictPass {
				verdict = VerdictInconclusive
				sum.Reason = fmt.Sprintf("check %s did not produce a product verdict", c.Name)
			}
		}
	}
	if ran == 0 && verdict == VerdictPass {
		// No evidence is not a pass.
		verdict, sum.Reason = VerdictInconclusive, "no check runs in phase "+spec.Phase
	}
	if err := settle(ctx, spec, &sum, complete); err != nil {
		return sum, err
	}
	if len(sum.Survivors) > 0 {
		verdict = VerdictInconclusive
	}
	sum.Verdict = verdict
	sum.FinishedAt = time.Now().UTC()
	b, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		return sum, fmt.Errorf("encoding verification summary: %w", err)
	}
	if err := atomicfile.WriteFileDurable(filepath.Join(spec.Artifacts, SummaryFile), b, 0o644); err != nil {
		return sum, fmt.Errorf("writing verification summary: %w", err)
	}
	return sum, nil
}

// settle runs the spec's Restore commands once a check has started, and
// records what is not shown to be in its agreed end state. Nothing runs
// after a cancel or while processes of a check still live: what they
// touched is then unknown and stays unsettled.
func settle(ctx context.Context, spec CheckRunSpec, sum *VerificationSummary, complete bool) error {
	started := false
	for _, out := range sum.Checks {
		for _, r := range out.Runs {
			started = started || r.Run > 0
		}
	}
	if !started {
		return nil
	}
	for _, c := range spec.Restore {
		if ctx.Err() != nil || len(sum.Survivors) > 0 {
			sum.Unsettled = append(sum.Unsettled, c.Name)
			continue
		}
		out, err := runSeries(ctx, spec, c)
		if err != nil {
			return err
		}
		sum.Restore = append(sum.Restore, out)
		if out.survivors {
			sum.Survivors = append(sum.Survivors, c.Name)
			sum.Reason = fmt.Sprintf("processes of %s outlived it; its resources stay leased", c.Name)
		}
		if out.Outcome != OutcomePass || out.survivors {
			sum.Unsettled = append(sum.Unsettled, c.Name)
		}
	}
	if !complete {
		sum.Unsettled = append(sum.Unsettled, spec.Leave...)
	}
	return nil
}

// integrity checks that the checkout is still exactly the candidate and that
// pinned external inputs did not change. A non-empty reason voids the run.
func integrity(ctx context.Context, spec CheckRunSpec) string {
	head := worktreeHead(ctx, spec.Worktree)
	if head != spec.Candidate {
		return fmt.Sprintf("workspace HEAD is %q, want candidate %s", head, spec.Candidate)
	}
	dirt, err := TrackedDirt(ctx, spec.Worktree)
	if err != nil {
		return "reading workspace status: " + err.Error()
	}
	if len(dirt) > 0 {
		return "tracked files changed in the workspace: " + strings.Join(dirt, "; ")
	}
	if name := spec.Manifest.VerifyInputs(); name != "" {
		return "pinned input changed: " + name
	}
	return ""
}

func runSeries(ctx context.Context, spec CheckRunSpec, c Check) (CheckOutcome, error) {
	required, err := c.required()
	if err != nil {
		return CheckOutcome{}, err
	}
	rule := c.PassRule
	if rule == "" {
		rule = "all"
	}
	out := CheckOutcome{Name: c.Name, PassRule: rule, Required: required}
	dir := filepath.Join(spec.Artifacts, "checks", c.Name)
	if len(c.Preflight) > 0 {
		r, ref, err := runOne(ctx, spec, c, dir, "preflight", 0, c.Preflight)
		if err != nil {
			return out, err
		}
		if r.Survivors {
			out.survivors = true
			out.Outcome = OutcomeInfra
			out.Runs = append(out.Runs, ref)
			return out, nil
		}
		if r.Outcome != OutcomePass {
			out.Outcome = OutcomePreflight
			out.Runs = append(out.Runs, ref)
			out.Reason = fmt.Sprintf("exit %d, see %s", r.ExitCode, r.StdoutPath)
			return out, nil
		}
		out.Runs = append(out.Runs, ref)
	}
	fails, infra := 0, 0
	for i := 1; i <= c.Runs() && ctx.Err() == nil; i++ {
		r, ref, err := runOne(ctx, spec, c, dir, "check", i, c.Argv)
		if err != nil {
			return out, err
		}
		out.Runs = append(out.Runs, ref)
		if r.Survivors {
			out.survivors = true
			out.Outcome = OutcomeInfra
			return out, nil
		}
		switch r.Outcome {
		case OutcomePass:
			out.Passed++
		case OutcomeFail:
			fails++
		default:
			infra++
		}
	}
	switch {
	case out.Passed >= required:
		out.Outcome = OutcomePass
	case infra == 0:
		out.Outcome = OutcomeFail
	case fails > 0 && c.Runs()-fails < required:
		out.Outcome = OutcomeFail // enough product failures that the rule cannot pass
	default:
		out.Outcome = OutcomeInfra
	}
	return out, nil
}

func expand(argv []string, spec CheckRunSpec, buildDir string) []string {
	r := strings.NewReplacer("{worktree}", spec.Worktree, "{build_dir}", buildDir,
		"{artifacts}", spec.Artifacts, "{candidate}", spec.Candidate)
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = r.Replace(a)
	}
	return out
}

func runOne(ctx context.Context, spec CheckRunSpec, c Check, dir, kind string, run int, argv []string) (Receipt, RunRef, error) {
	name := fmt.Sprintf("%s-%d", kind, run)
	runDir := filepath.Join(dir, name)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return Receipt{}, RunRef{}, fmt.Errorf("creating run directory: %w", err)
	}
	buildDir := filepath.Join(spec.Artifacts, "build", c.Name)
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		return Receipt{}, RunRef{}, fmt.Errorf("creating build directory: %w", err)
	}
	timeout, _ := c.TimeoutDuration()
	r := Receipt{
		SchemaVersion: 1, WorkflowID: spec.WorkflowID, AttemptID: spec.AttemptID, SnapshotID: spec.SnapshotID,
		Check: c.Name, Kind: kind, Run: run, Argv: expand(argv, spec, buildDir), Cwd: spec.Worktree,
		StdoutPath: filepath.Join(runDir, "stdout.log"), StderrPath: filepath.Join(runDir, "stderr.log"),
	}
	if c.Outside {
		empty, err := os.MkdirTemp("", "check-")
		if err != nil {
			return r, RunRef{}, fmt.Errorf("creating the directory of %s: %w", c.Name, err)
		}
		defer os.RemoveAll(empty)
		r.Cwd = empty
	}
	if ct := c.Container; ct != nil {
		r.Image, r.Container = ct.Image, containerName(spec, c, kind, run)
		r.Argv = ct.argv(r.Container, spec, r.Argv)
	}
	var report caseReport
	if kind == "check" {
		report = newCaseReport(c, spec, buildDir)
	}
	stdout, err := os.Create(r.StdoutPath)
	if err != nil {
		return r, RunRef{}, fmt.Errorf("creating stdout log: %w", err)
	}
	stderr, err := os.Create(r.StderrPath)
	if err != nil {
		stdout.Close()
		return r, RunRef{}, fmt.Errorf("creating stderr log: %w", err)
	}
	r.StartedAt = time.Now().UTC()
	r.ExitCode, r.Signal, r.TimedOut, r.StartError, r.Survivors = execGroup(ctx, r.Argv, r.Cwd, timeout, stdout, stderr)
	runtimeFailed := c.Container != nil && (runtimeExit(r.ExitCode) || stoppedExit(c, r.ExitCode))
	if c.Container != nil && r.StartError == "" && (r.Survivors || r.TimedOut || r.Signal != "" || runtimeFailed) {
		// Killing the runtime's client does not stop its container: remove
		// it, and count one that may stay as a survivor. A runtime that did
		// not start made no container.
		if c.Container.remove(r.Container, stderr) {
			r.Survivors = true
		}
	}
	r.FinishedAt = time.Now().UTC()
	stdout.Close()
	stderr.Close()
	switch {
	case r.StartError != "", r.Survivors, runtimeFailed:
		r.Outcome = OutcomeInfra
	case r.TimedOut:
		r.Outcome = OutcomeTimeout
	case r.Signal != "":
		r.Outcome = OutcomeInfra
	case r.ExitCode == 0:
		r.Outcome = OutcomePass
	case kind == "preflight":
		r.Outcome = OutcomeFail
	case c.IsProductFailure(r.ExitCode):
		r.Outcome = OutcomeFail
	default:
		r.Outcome = OutcomeInfra
	}
	if r.StdoutSHA256, err = FileSHA256(r.StdoutPath); err != nil {
		return r, RunRef{}, fmt.Errorf("hashing stdout log: %w", err)
	}
	if r.StderrSHA256, err = FileSHA256(r.StderrPath); err != nil {
		return r, RunRef{}, fmt.Errorf("hashing stderr log: %w", err)
	}
	if dirt, err := Dirt(ctx, spec.Worktree); err == nil {
		for _, d := range dirt {
			if strings.HasPrefix(d, "??") {
				r.Untracked = append(r.Untracked, strings.TrimSpace(d[2:]))
			}
		}
	}
	if kind == "check" {
		readCases(&r, c, report)
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return r, RunRef{}, fmt.Errorf("encoding receipt: %w", err)
	}
	path := filepath.Join(runDir, "receipt.json")
	if err := atomicfile.WriteFileDurable(path, b, 0o644); err != nil {
		return r, RunRef{}, fmt.Errorf("writing receipt: %w", err)
	}
	rel, _ := filepath.Rel(spec.Artifacts, path)
	return r, RunRef{Run: run, Outcome: r.Outcome, ExitCode: r.ExitCode, Receipt: rel, ReceiptSHA256: BytesSHA256(b)}, nil
}

// execGroup runs argv in its own process group, so a timeout or a cancel
// stops everything the check started, not only its first process. On every
// exit path whatever is left of the group is killed; survivors reports
// processes that still lived after that.
func execGroup(ctx context.Context, argv []string, cwd string, timeout time.Duration, stdout, stderr *os.File) (code int, signal string, timedOut bool, startErr string, survivors bool) {
	// #nosec G204 -- argv is a check from the workflow profile the user wrote; running it is the point.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = gitEnv()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return -1, "", false, err.Error(), false
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var err error
	select {
	case err = <-done:
	case <-timer.C:
		timedOut = true
		err = stopGroup(pgid, done)
	case <-ctx.Done():
		err = stopGroup(pgid, done)
		signal = "cancelled"
	}
	survivors = reapGroup(pgid)
	if err == nil {
		return 0, signal, timedOut, "", survivors
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			if signal == "" {
				signal = ws.Signal().String()
			}
			return -1, signal, timedOut, "", survivors
		}
		return exit.ExitCode(), signal, timedOut, "", survivors
	}
	return -1, signal, timedOut, err.Error(), survivors
}

// reapWait is how long the rest of a check's group gets to die after the
// SIGKILL that follows its leader's exit.
var reapWait = 2 * time.Second

// reapGroup kills what is left of a check's process group once its leader
// has ended (background jobs, children that ignored SIGTERM) and reports
// whether anything still lives after reapWait.
func reapGroup(pgid int) bool {
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	deadline := time.Now().Add(reapWait)
	for groupAlive(pgid) {
		if time.Now().After(deadline) {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return false
}

// stopGroup sends SIGTERM to the process group, then SIGKILL after
// killGrace, and returns the Wait result. The waiter goroutine always ends
// because the group is killed.
func stopGroup(pid int, done <-chan error) error {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case err := <-done:
		return err
	case <-time.After(killGrace):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return <-done
	}
}
