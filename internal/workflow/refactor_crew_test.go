package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// refactorCrew plays the agents of a refactoring workflow in the fake
// sessions: the lead, the test engineer, the reviewers, the closure
// verifiers, the auditor and the hardware engineer. Every behaviour can
// be replaced per test; the verifier is the real one.
type refactorCrew struct {
	t *testing.T
	c *Controller
	// contract and plan edit the defaults before they are written.
	contract func(ct *AcceptanceContract)
	plan     func(p *TestPlan)
	// freeze runs in the lead's checkout before the freeze is committed.
	freeze func(ws string, n int)
	// implement makes the change; the default rewrites lib.txt.
	implement func(ws string)
	// review returns a reviewer's findings; nil finds nothing.
	review func(a *Attempt, label string, n int) []RefactorFinding
	// reviewStatus overrides a review's status ("" is done).
	reviewStatus func(a *Attempt, label string, n int) string
	// snapshot overrides the snapshot id a review reports.
	snapshot func(a *Attempt) string
	// rule decides the lead's ruling on a finding; nil confirms and fixes
	// blocking ones and accepts the others as non-blocking.
	rule func(f leadRegister, n int) RefactorRuling
	// fix runs in the lead's checkout for a repair; the default writes
	// lib.txt back to its working value.
	fix func(ws string, n int)
	// closure decides a closure verdict; nil closes.
	closure func(id string, n int) ClosureVerdict
	// audit edits the final audit; n counts the audits.
	audit func(r *RefactorAuditReport, a *Attempt, n int)
	// device edits the hardware engineer's report.
	device func(r *RefactorDevicePlanReport, n int)
	// silent makes the agent of "role/label" write nothing this many times.
	silent map[string]int
	// leadBlocked makes the lead's next step of this phase ask the user.
	leadBlocked map[Phase]string
	// lab is the simulated device: the file holds the build it runs.
	lab     string
	runs    map[string]int
	prompts map[string]string
	seen    []string
	// runtimeLog has a line per container run: image, workdir, command.
	runtimeLog string
}

// testImage is the pinned image of the fixture's docker checks.
const testImage = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeRuntime stands in for the container runtime: it takes docker's run
// flags, logs the run and runs the command in the mounted checkout; its
// containers end with their command.
const fakeRuntime = `#!/bin/sh
case "$1" in
rm) exit 0;;
container) echo "Error response from daemon: No such container: $3" >&2; exit 1;;
run) ;;
*) echo "fake runtime: want run, got $1" >&2; exit 125;;
esac
shift
dir=
while [ $# -gt 0 ]; do
  case "$1" in
    --workdir=*) dir=${1#--workdir=}; shift;;
    --*) shift;;
    *) break;;
  esac
done
image=$1; shift
printf '%s\t%s\t%s\n' "$image" "$dir" "$*" >> "LOG"
cd "$dir" || exit 125
exec "$@"
`

// deviceOK is a device check's output: one passing case.
const deviceOK = `echo '{"Action":"pass","Package":"dut","Test":"TestLink"}'`

// refactorGoal and refactorDone are kept verbatim by the contract.
const (
	refactorGoal = "Replace the value store behind lib.txt with the new one.\nKeep every caller working."
	refactorDone = "- the unit tests pass\n- no caller changes behaviour"
)

// refactorTestScript is the project's test: go test -json style cases.
const refactorTestScript = `#!/bin/sh
v=$(cat lib.txt 2>/dev/null)
echo '{"Action":"run","Package":"p","Test":"TestExists"}'
if [ -f lib.txt ]; then echo '{"Action":"pass","Package":"p","Test":"TestExists"}'; else echo '{"Action":"fail","Package":"p","Test":"TestExists"}'; fi
echo '{"Action":"run","Package":"p","Test":"TestValue"}'
case "$v" in
broken*)
  echo '{"Action":"output","Package":"p","Test":"TestValue","Output":"lib_test.go:7: value is '"$v"'\n"}'
  echo '{"Action":"fail","Package":"p","Test":"TestValue"}'
  echo '{"Action":"fail","Package":"p"}'
  exit 1;;
esac
echo '{"Action":"pass","Package":"p","Test":"TestValue"}'
echo '{"Action":"pass","Package":"p"}'
`

func newRefactorHarness(t *testing.T) (*harness, *refactorCrew) {
	t.Helper()
	h := newHarness(t)
	writeT(t, filepath.Join(h.repo, "lib.txt"), "v1\n")
	writeT(t, filepath.Join(h.repo, "tests", "run.sh"), refactorTestScript)
	gitT(t, h.repo, "add", ".")
	gitT(t, h.repo, "commit", "-q", "-m", "lib and its test")
	h.c.TurnGrace = time.Nanosecond
	bin := t.TempDir()
	crew := &refactorCrew{t: t, c: h.c, silent: map[string]int{}, leadBlocked: map[Phase]string{}, runs: map[string]int{}, prompts: map[string]string{},
		runtimeLog: filepath.Join(bin, "runtime.log"), lab: filepath.Join(t.TempDir(), "dut-a")}
	h.c.ContainerRuntime = filepath.Join(bin, "fake-runtime")
	writeT(t, h.c.ContainerRuntime, strings.ReplaceAll(fakeRuntime, "LOG", crew.runtimeLog))
	if err := os.Chmod(h.c.ContainerRuntime, 0o755); err != nil {
		t.Fatal(err)
	}
	h.f.agent = crew.act
	return h, crew
}

func (h *harness) createRefactoring(checks ...Check) *Workflow {
	h.t.Helper()
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindRefactoring, Goal: refactorGoal, DoneWhen: refactorDone,
		Profile: Profile{Name: "test", Checks: checks}})
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

func defaultContract(w *Workflow) AcceptanceContract {
	return AcceptanceContract{SchemaVersion: 1, Goal: w.Goal, DoneWhen: w.DoneWhen, Criteria: []Criterion{
		{ID: "AC1", Source: "user", Mandatory: true, Text: "the unit tests pass", Predicate: "check unit passes", Where: []string{WhereDocker}},
		{ID: "AC2", Source: "user", Mandatory: true, Text: "no caller changes behaviour", Predicate: "no caller reads another value", Where: []string{WhereReview}},
	}}
}

func defaultPlan() TestPlan {
	return TestPlan{SchemaVersion: 1, TestPaths: []string{"tests/**"},
		Checks: []PlanCheck{{Name: "unit", Argv: []string{"sh", "tests/run.sh"}, Gates: []string{GateBaseline, GateCycle, GateFinal},
			Cases: casesGoTestJSON, MinCases: 2, Criteria: []string{"AC1"}, Environment: "docker", Image: testImage, FailExitCodes: []int{1}}},
		Coverage: []PlanCoverage{{Criterion: "AC1", Checks: []string{"unit"}, Evidence: "check"},
			{Criterion: "AC2", Evidence: "review", Note: "callers are read; the change keeps the value"}},
		Hardware: HardwarePlan{Required: false, Reason: "a library change no device runs"}}
}

func (r *refactorCrew) write(path string, v any) {
	r.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		r.t.Fatal(err)
	}
	writeT(r.t, path, string(b))
}

func (r *refactorCrew) commit(ws, msg string) string {
	gitT(r.t, ws, "add", "-A")
	if out, _ := gitCmd(context.Background(), ws, "status", "--porcelain"); out != "" {
		gitT(r.t, ws, "commit", "-q", "-m", msg)
	}
	return gitT(r.t, ws, "rev-parse", "HEAD")
}

// register reads the findings a step was given.
func (r *refactorCrew) register(a *Attempt) []leadRegister {
	var reg struct {
		Findings []leadRegister `json:"findings"`
	}
	if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "context", RegisterFile), &reg); err != nil {
		r.t.Fatalf("%s: reading the register: %v", a.ID, err)
	}
	return reg.Findings
}

func (r *refactorCrew) act(f *fakeSessions, s *fakeSession) {
	t := r.t
	a := attemptForSession(t, r.c, s)
	if b, err := os.ReadFile(filepath.Join(a.ArtifactsDir, PromptFile)); err == nil {
		r.prompts[a.ID] = string(b)
	}
	label := researchLabel(a)
	key := string(a.Role) + "/" + label
	r.seen = append(r.seen, key+"/"+refactorRef(a))
	r.runs[key+"/"+string(a.Phase)]++
	n := r.runs[key+"/"+string(a.Phase)]
	defer func() { s.info.Status = "waiting" }()
	if r.silent[key] > 0 {
		r.silent[key]--
		return
	}
	w, err := r.c.Store.View().Workflow(a.WorkflowID)
	if err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(a.ArtifactsDir, ReportFile)
	lead := func(status, summary, commit string, rulings []RefactorRuling) {
		r.write(report, RefactorLeadReport{SchemaVersion: 1, ReportType: leadReportType(a.Phase), WorkflowID: a.WorkflowID, AttemptID: a.ID,
			Status: status, Summary: summary, Commit: commit, Rulings: rulings})
	}
	if q, ok := r.leadBlocked[a.Phase]; ok && a.Role == RoleLead {
		delete(r.leadBlocked, a.Phase)
		lead("blocked", q, "", nil)
		return
	}
	switch {
	case a.Role == RoleLead && a.Phase == PhaseDiscover:
		writeT(t, filepath.Join(a.ArtifactsDir, ArchitectureFile), "# Architecture\n\nlib.txt is read by its callers.\n")
		writeT(t, filepath.Join(a.ArtifactsDir, ImpactMapFile), `{"schema_version":1,"areas":[{"path":"lib.txt","risk":"high"}]}`)
		r.write(filepath.Join(a.ArtifactsDir, ContractFile), r.contractFor(w))
		lead("done", "mapped", "", nil)
	case a.Role == RoleTester:
		r.write(filepath.Join(a.ArtifactsDir, TestPlanFile), r.planFor())
		r.write(report, RefactorTestPlanReport{SchemaVersion: 1, ReportType: reportTestPlan, WorkflowID: a.WorkflowID, AttemptID: a.ID,
			Status: "done", Summary: "planned"})
	case a.Role == RoleLead && a.Phase == PhaseFreeze:
		writeT(t, filepath.Join(a.ArtifactsDir, ArchitectureFile), "# Architecture\n\nlib.txt is read by its callers.\n")
		writeT(t, filepath.Join(a.ArtifactsDir, ImpactMapFile), `{"schema_version":1,"areas":[{"path":"lib.txt","risk":"high"}]}`)
		r.write(filepath.Join(a.ArtifactsDir, ContractFile), r.contractFor(w))
		r.write(filepath.Join(a.ArtifactsDir, TestPlanFile), r.planFor())
		if r.freeze != nil {
			r.freeze(a.Workspace, n)
		}
		head := r.commit(a.Workspace, "tests for the refactoring")
		lead("done", "frozen", head, r.rulings(r.register(a)))
	case a.Role == RoleLead && a.Phase == PhaseImplement:
		if r.implement != nil {
			r.implement(a.Workspace)
		} else {
			writeT(t, filepath.Join(a.Workspace, "lib.txt"), "v2\n")
		}
		lead("done", "implemented", r.commit(a.Workspace, "new value store"), nil)
	case a.Role == RoleLead && a.Phase == PhaseRepair:
		reg := r.register(a)
		rulings := r.rulings(reg)
		fixed := false
		for _, x := range rulings {
			fixed = fixed || x.Fixed
		}
		if fixed {
			if r.fix != nil {
				r.fix(a.Workspace, n)
			} else {
				writeT(t, filepath.Join(a.Workspace, "lib.txt"), "v2\n")
				writeT(t, filepath.Join(a.Workspace, "fix-"+a.ID+".txt"), "fixed\n")
			}
		}
		lead("done", "ruled", r.commit(a.Workspace, "fix "+a.ID), rulings)
	case a.Role == RolePeer:
		var fs []RefactorFinding
		if r.review != nil {
			fs = r.review(a, label, n)
		}
		status := "done"
		if r.reviewStatus != nil {
			if st := r.reviewStatus(a, label, n); st != "" {
				status = st
			}
		}
		snap := a.SnapshotID
		if r.snapshot != nil {
			snap = r.snapshot(a)
		}
		r.write(report, RefactorReviewReport{SchemaVersion: 1, ReportType: reportReview, WorkflowID: a.WorkflowID, AttemptID: a.ID,
			SnapshotID: snap, Status: status, Summary: "reviewed", Coverage: Coverage{Checked: "the whole change"}, Findings: nonNilFindings(fs),
			Criteria: []CriterionCheck{{Criterion: "AC2", Verdict: "verified"}}})
	case a.Role == RoleCloser:
		var asked struct {
			IDs []string `json:"ids"`
		}
		if err := readJSONLoose(filepath.Join(a.ArtifactsDir, "context", "closures.json"), &asked); err != nil {
			t.Fatal(err)
		}
		var vs []ClosureVerdict
		for _, id := range asked.IDs {
			v := ClosureVerdict{Finding: id, Verdict: FindingClosed, Reason: "the fix removes it"}
			if r.closure != nil {
				v = r.closure(id, n)
			}
			vs = append(vs, v)
		}
		r.write(report, RefactorClosureReport{SchemaVersion: 1, ReportType: reportClosure, WorkflowID: a.WorkflowID, AttemptID: a.ID,
			SnapshotID: a.SnapshotID, Status: "done", Summary: "checked", Verdicts: vs, Findings: []RefactorFinding{}})
	case a.Role == RoleAuditor:
		rep := RefactorAuditReport{SchemaVersion: 1, ReportType: reportAudit, WorkflowID: a.WorkflowID, AttemptID: a.ID, SnapshotID: a.SnapshotID,
			Status: "done", Verdict: "pass", Summary: "audited",
			Checks:   AuditChecks{TestsIntact: true, CallersPreserved: true, CyclesComplete: true, ContractCovered: true},
			Criteria: []CriterionCheck{{Criterion: "AC1", Verdict: "verified"}, {Criterion: "AC2", Verdict: "verified"}}, Findings: []RefactorFinding{}}
		if r.audit != nil {
			r.audit(&rep, a, n)
		}
		r.write(report, rep)
	case a.Role == RoleHardware:
		writeT(t, filepath.Join(a.ArtifactsDir, DevicePlanFile), "# Device plan\n\nflash dut:a, run the device suite\n")
		rep := RefactorDevicePlanReport{SchemaVersion: 1, ReportType: reportDevicePlan, WorkflowID: a.WorkflowID, AttemptID: a.ID, Status: "done",
			Ready: true, Summary: "the lab is ready"}
		if r.device != nil {
			r.device(&rep, n)
		}
		r.write(report, rep)
	default:
		t.Fatalf("no behaviour for %s in %s", key, a.Phase)
	}
}

func nonNilFindings(fs []RefactorFinding) []RefactorFinding {
	if fs == nil {
		return []RefactorFinding{}
	}
	return fs
}

func (r *refactorCrew) contractFor(w *Workflow) AcceptanceContract {
	ct := defaultContract(w)
	if r.contract != nil {
		r.contract(&ct)
	}
	return ct
}

func (r *refactorCrew) planFor() TestPlan {
	p := defaultPlan()
	if r.plan != nil {
		r.plan(&p)
	}
	return p
}

func (r *refactorCrew) rulings(reg []leadRegister) []RefactorRuling {
	var out []RefactorRuling
	for _, f := range reg {
		x := RefactorRuling{Finding: f.ID, Ruling: FindingNonblocking, Reason: "a remark"}
		if f.Severity == SeverityBlocking {
			x = RefactorRuling{Finding: f.ID, Ruling: FindingConfirmed, Reason: "reproduced", Fixed: true}
		}
		if r.rule != nil {
			x = r.rule(f, r.runs["lead/"+RefactorLead+"/"+string(PhaseRepair)])
		}
		out = append(out, x)
	}
	return out
}

// blocking is a blocking finding a reviewer raises.
func blocking(id, claim string) RefactorFinding {
	return RefactorFinding{ID: id, Severity: SeverityBlocking, Category: "regression", Location: "lib.txt:1", Claim: claim,
		Evidence: "cat lib.txt"}
}

// refactorState reads the program's record.
func (h *harness) refactorState(id string) *RefactorState {
	h.t.Helper()
	st, err := h.c.Store.View().RefactorState(id)
	if err != nil {
		h.t.Fatal(err)
	}
	return st
}

// stepsOf lists the attempts of a role (and label, if given).
func stepsOf(atts []*Attempt, role Role, label string) []*Attempt {
	var out []*Attempt
	for _, a := range atts {
		if a.Role == role && (label == "" || researchLabel(a) == label) {
			out = append(out, a)
		}
	}
	return out
}

// mustState fails unless the workflow is in state.
func mustState(t *testing.T, w *Workflow, state WorkflowState) {
	t.Helper()
	if w.State != state {
		t.Fatalf("workflow is %s (phase %s): %s; want %s", w.State, w.Phase, w.Reason, state)
	}
}

func reasonHas(t *testing.T, w *Workflow, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(w.Reason, p) {
			t.Fatalf("reason %q does not say %q", w.Reason, p)
		}
	}
}
