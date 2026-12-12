package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// The acceptance contract and the test plan: what the program checks
// before it freezes them, and how it turns them into the verifier's runs.
// The lead and the test engineer write them; the program never runs a
// command the plan does not hold, and never drops a check the user gave.

// cycleGate is the gate name of cycle n: cycle1..cycle3; later cycles run
// what the third one runs.
func cycleGate(n int) string { return fmt.Sprintf("cycle%d", min(max(n, 1), 3)) }

// validGate reports whether g names a gate.
func validGate(g string) bool {
	switch g {
	case GateBaseline, GateCycle, "cycle1", "cycle2", "cycle3", GateFinal, GateDevice:
		return true
	}
	return false
}

// runsIn reports whether a plan check runs in a gate; a cycle gate takes
// the checks of every cycle too.
func (p PlanCheck) runsIn(gate string) bool {
	for _, g := range p.Gates {
		if g == gate || (g == GateCycle && strings.HasPrefix(gate, "cycle")) {
			return true
		}
	}
	return false
}

// deviceResourceName reports whether a resource names a device: those are
// leased only in the device gate, after the user approved it.
func deviceResourceName(r string) bool {
	r = strings.ToLower(r)
	return strings.HasPrefix(r, "dut:") || strings.HasPrefix(r, "device:")
}

// userChecks turns the checks the user gave (--check, --profile) into plan
// checks. Their phases map onto gates: baseline, verify (every cycle) and
// final_verify (final).
func userChecks(p Profile) []PlanCheck {
	var out []PlanCheck
	for _, c := range p.Checks {
		pc := PlanCheck{Name: c.Name, Argv: c.Argv, Timeout: c.Timeout, Cases: c.Cases, Repeat: c.Repeat, PassRule: c.PassRule,
			FailExitCodes: c.FailExitCodes, Resources: c.Resources, Preflight: c.Preflight, Environment: EnvHost, Source: "user"}
		phases := c.Phases
		if len(phases) == 0 {
			phases = []string{"baseline", "verify", "final_verify"}
		}
		for _, ph := range phases {
			switch ph {
			case "baseline":
				pc.Gates = append(pc.Gates, GateBaseline)
			case "verify":
				pc.Gates = append(pc.Gates, GateCycle)
			case "final_verify":
				pc.Gates = append(pc.Gates, GateFinal)
			}
		}
		out = append(out, pc)
	}
	return out
}

// effectiveChecks are the plan's checks with the user's added: nothing in
// the plan can drop or redefine a check the user gave.
func effectiveChecks(plan TestPlan, user []PlanCheck) []PlanCheck {
	out := append([]PlanCheck{}, user...)
	for _, c := range plan.Checks {
		if c.Source == "user" {
			continue
		}
		out = append(out, c)
	}
	return out
}

// runsInCycle reports whether a check runs in any cycle.
func (p PlanCheck) runsInCycle() bool {
	return p.runsIn("cycle1") || p.runsIn("cycle2") || p.runsIn("cycle3")
}

// gateChecks are the effective checks of one gate, in plan order. The final
// gate also runs every check of the cycles: the integrated tree holds the
// target's own changes and later repairs, which no cycle's run has seen.
// The device gate ends with each target's identity check.
func gateChecks(plan TestPlan, user []PlanCheck, gate string) []PlanCheck {
	var out []PlanCheck
	for _, c := range effectiveChecks(plan, user) {
		if c.runsIn(gate) || (gate == GateFinal && c.runsInCycle()) {
			out = append(out, c)
		}
	}
	if gate == GateDevice && len(out) > 0 {
		for _, t := range plan.Hardware.Targets {
			out = append(out, PlanCheck{Name: identityCheck(t), Argv: t.Identity, Gates: []string{GateDevice}, Timeout: "5m",
				Resources: []string{t.Resource}, Environment: EnvDevice, Identity: true, Source: "program"})
		}
	}
	return out
}

// identityCheck and restoreCheck name the program's own runs of a target's
// commands.
func identityCheck(t DeviceTarget) string { return "identity-" + t.Name }
func restoreCheck(t DeviceTarget) string  { return "restore-" + t.Name }

// deviceEnd is how a device gate ends for its targets: the commands that
// restore one, and the names of those that keep the candidate.
func deviceEnd(plan TestPlan) (restore []Check, leave []string) {
	for _, t := range plan.Hardware.Targets {
		if len(t.Restore) > 0 {
			restore = append(restore, Check{Name: restoreCheck(t), Argv: t.Restore, Resources: []string{t.Resource}})
		} else {
			leave = append(leave, t.Name)
		}
	}
	return restore, leave
}

// gateProfile is the verifier's profile for one gate: each check records
// failure signatures, so a failure is compared by identity, not by name.
func gateProfile(plan TestPlan, user []PlanCheck, gate string) Profile {
	p := Profile{Name: "refactoring-" + gate}
	for _, c := range gateChecks(plan, user, gate) {
		ch := Check{Name: c.Name, Argv: c.Argv, Timeout: c.Timeout, Phases: []string{"verify"},
			Resources: c.Resources, Preflight: c.Preflight, Repeat: c.Repeat, PassRule: c.PassRule, FailExitCodes: c.FailExitCodes,
			Cases: c.Cases, Signatures: true, Outside: c.Identity}
		if c.Environment == EnvDocker {
			ch.Container = &Container{Image: c.Image, Network: c.Network}
		}
		p.Checks = append(p.Checks, ch)
	}
	return p
}

// Where a plan check runs.
const (
	EnvDocker = "docker"
	EnvDevice = "device"
	EnvHost   = "host"
)

// checkEnvironment is where a check ran, as a gate records it and a known
// baseline failure is compared: "docker <image>", "device" or "host".
func checkEnvironment(c PlanCheck) string {
	if c.Environment == EnvDocker {
		return EnvDocker + " " + c.Image
	}
	return c.Environment
}

// gateResources are what a gate leases before any of its commands runs:
// the checks' resources and, in the device gate, every device the plan
// names, whichever check reaches it.
func gateResources(plan TestPlan, profile Profile, gate string) []string {
	set := map[string]bool{}
	for _, ch := range profile.Checks {
		for _, r := range ch.Resources {
			set[r] = true
		}
	}
	if gate == GateDevice {
		for _, t := range plan.Hardware.Targets {
			if t.Resource != "" {
				set[t.Resource] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for r := range set {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// planProblems lists what makes a contract and a test plan unusable. An
// empty list means the program can freeze them; it says nothing about
// whether they are complete, which the independent validation judges.
func planProblems(w *Workflow, ct AcceptanceContract, plan TestPlan, user []PlanCheck) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	if ct.SchemaVersion != refactorSchemaVersion || plan.SchemaVersion != refactorSchemaVersion {
		add("the contract and the plan must have schema_version %d", refactorSchemaVersion)
	}
	if ct.Goal != w.Goal {
		add("the contract's goal is not the user's goal verbatim")
	}
	if ct.DoneWhen != w.DoneWhen {
		add("the contract's done_when is not the user's success criteria verbatim")
	}
	crit := map[string]Criterion{}
	userCriteria := 0
	for _, c := range ct.Criteria {
		switch {
		case strings.TrimSpace(c.ID) == "":
			add("a criterion has no id")
			continue
		case crit[c.ID].ID != "":
			add("criterion %s is defined twice", c.ID)
		}
		crit[c.ID] = c
		switch c.Source {
		case "user":
			userCriteria++
			if !c.Mandatory {
				add("criterion %s comes from the user's criteria and must be mandatory: only the user may narrow them", c.ID)
			}
		case "inferred", "diagnostic":
		default:
			add("criterion %s has source %q, want user, inferred or diagnostic", c.ID, c.Source)
		}
		if strings.TrimSpace(c.Text) == "" || strings.TrimSpace(c.Predicate) == "" {
			add("criterion %s needs its text and a pass/fail predicate", c.ID)
		}
		if len(c.Where) == 0 {
			add("criterion %s does not say where it is shown (docker, device or review)", c.ID)
		}
		for _, wh := range c.Where {
			if wh != WhereDocker && wh != WhereDevice && wh != WhereReview {
				add("criterion %s: unknown place %q", c.ID, wh)
			}
		}
	}
	if userCriteria == 0 {
		add("the contract has no criterion from the user's success criteria")
	}
	for _, ic := range ct.IntendedChanges {
		if crit[ic.Criterion].ID == "" {
			add("intended change %s names unknown criterion %q", ic.ID, ic.Criterion)
		}
	}
	for _, d := range ct.Defects {
		switch d.Decision {
		case "fix", "keep":
		case "ask":
			add("known defect %s needs the user's scope decision: ask in a blocked report", d.ID)
		default:
			add("known defect %s has decision %q, want fix, keep or ask", d.ID, d.Decision)
		}
	}
	userNames := map[string]bool{}
	for _, u := range user {
		userNames[u.Name] = true
	}
	targets, program := map[string]bool{}, map[string]bool{}
	for _, t := range plan.Hardware.Targets {
		if strings.TrimSpace(t.Resource) == "" {
			add("device target %q names no resource to lease", t.Name)
		}
		targets[t.Resource] = true
		program[identityCheck(t)], program[restoreCheck(t)] = true, true
	}
	checks := map[string]PlanCheck{}
	for _, c := range plan.Checks {
		if userNames[c.Name] {
			add("check %s is the user's: the plan may not redefine it", c.Name)
			continue
		}
		if c.Source == "user" {
			add("check %s claims to be the user's but the user gave no such check", c.Name)
		}
		if checks[c.Name].Name != "" {
			add("check %s is defined twice", c.Name)
		}
		checks[c.Name] = c
		if !checkNameRE.MatchString(c.Name) {
			add("check %q has an invalid name", c.Name)
		}
		if program[c.Name] {
			add("check %s has the name of a target's own command: the program runs that one itself", c.Name)
		}
		if len(c.Argv) == 0 || strings.TrimSpace(c.Argv[0]) == "" {
			add("check %s has no command", c.Name)
		}
		if len(c.Gates) == 0 {
			add("check %s runs in no gate", c.Name)
		}
		device := false
		for _, g := range c.Gates {
			if !validGate(g) {
				add("check %s: unknown gate %q", c.Name, g)
			}
			if g == GateDevice {
				device = true
			}
		}
		if device && len(c.Gates) > 1 {
			add("check %s: a device check runs only in the device gate", c.Name)
		}
		if device && (len(c.Resources) == 0 || len(c.Preflight) == 0) {
			add("check %s: a device check needs the leased resources and a preflight", c.Name)
		}
		for _, r := range c.Resources {
			if !device && deviceResourceName(r) {
				add("check %s holds device %s outside the device gate", c.Name, r)
			}
			if device && deviceResourceName(r) && !targets[r] {
				add("check %s holds device %s, which is not among the plan's targets", c.Name, r)
			}
		}
		switch {
		case device && c.Environment != EnvDevice:
			add("check %s runs in the device gate: its environment is device", c.Name)
		case !device && c.Environment != EnvDocker:
			add("check %s runs outside the device gate: give environment docker and a pinned image", c.Name)
		case !device && !PinnedImage(c.Image):
			add("check %s: image %q is not pinned: give name@sha256:<digest> or sha256:<id>", c.Name, c.Image)
		}
		if c.Environment != EnvDocker && (c.Image != "" || c.Network) {
			add("check %s: only a docker check has an image and a network", c.Name)
		}
		if c.Cases == "" {
			add("check %s needs a case list (cases: go-test-json or junit:<path>): a run judged by its exit code alone shows nothing", c.Name)
		}
		if c.MinCases < 0 {
			add("check %s: min_cases %d is negative", c.Name, c.MinCases)
		}
		if c.Identity {
			add("check %s sets identity: the build a device runs is shown by the identity command of its hardware target", c.Name)
		}
		if err := validCases(c.Cases); err != nil {
			add("check %s: %v", c.Name, err)
		}
		if _, err := (Check{Name: c.Name, Timeout: c.Timeout, Repeat: c.Repeat, PassRule: c.PassRule}).required(); err != nil {
			add("check %s: %v", c.Name, err)
		}
		if _, err := (Check{Timeout: c.Timeout}).TimeoutDuration(); err != nil {
			add("check %s: %v", c.Name, err)
		}
		switch c.ExpectOnBase {
		case "", "pass", "any":
		case "fail":
			if !c.runsIn(GateBaseline) {
				add("check %s expects to fail on the original code but does not run in the baseline", c.Name)
			}
		default:
			add("check %s: expect_on_base %q, want pass, fail or any", c.Name, c.ExpectOnBase)
		}
		for _, id := range c.Criteria {
			if crit[id].ID == "" {
				add("check %s names unknown criterion %q", c.Name, id)
			}
		}
		if c.runsIn(GateFinal) && !device && !c.runsIn(GateBaseline) && c.ExpectOnBase != "fail" {
			add("check %s runs in the final gate but not in the baseline: its result could not be compared", c.Name)
		}
	}
	for _, u := range user {
		checks[u.Name] = u
	}
	all := effectiveChecks(plan, user)
	need := map[string]int{GateBaseline: 0, "cycle1": 0, "cycle2": 0, "cycle3": 0, GateFinal: 0, GateDevice: 0}
	for g := range need {
		for _, c := range all {
			if c.runsIn(g) {
				need[g]++
			}
		}
	}
	if need[GateDevice] > 0 {
		out = append(out, targetProblems(w, plan.Hardware.Targets)...)
	}
	for _, g := range []string{GateBaseline, "cycle1", "cycle2", "cycle3", GateFinal} {
		docker := false
		for _, c := range all {
			docker = docker || (c.runsIn(g) && c.Environment == EnvDocker && c.Cases != "")
		}
		switch {
		case need[g] == 0:
			add("no check runs in the %s gate", g)
		case !docker:
			add("no docker check with cases runs in the %s gate: the user's own checks do not replace the Docker suite", g)
		}
	}
	covered := map[string]bool{}
	for _, cv := range plan.Coverage {
		c, ok := crit[cv.Criterion]
		if !ok {
			add("coverage names unknown criterion %q", cv.Criterion)
			continue
		}
		switch cv.Evidence {
		case "check":
			if len(cv.Checks) == 0 {
				add("criterion %s is covered by checks but names none", c.ID)
			}
			listed := false
			for _, n := range cv.Checks {
				pc, ok := checks[n]
				switch {
				case !ok:
					add("criterion %s is covered by unknown check %q", c.ID, n)
				case !pc.runsIn(GateFinal) && !pc.runsIn(GateDevice):
					add("criterion %s is covered by check %s, which runs in neither the final nor the device gate", c.ID, n)
				}
				listed = listed || (ok && pc.Cases != "")
			}
			if len(cv.Checks) > 0 && !listed {
				add("criterion %s needs a check that lists its cases: a check judged by its exit code alone shows nothing", c.ID)
			}
		case "review":
			if strings.TrimSpace(cv.Note) == "" {
				add("criterion %s is left to review: say why no command can show it", c.ID)
			}
		default:
			add("criterion %s has evidence %q, want check or review", c.ID, cv.Evidence)
		}
		covered[c.ID] = true
	}
	for _, c := range ct.Criteria {
		if c.Mandatory && !covered[c.ID] {
			add("mandatory criterion %s has no evidence in the plan's coverage", c.ID)
		}
	}
	hw := plan.Hardware
	unavailable := hw.Available != nil && !*hw.Available
	for _, cr := range ct.Criteria {
		cv, ok := coverage(plan, cr.ID)
		if !ok {
			continue
		}
		if shownIn(cr, WhereDevice) {
			switch {
			case !hw.Required:
				add("criterion %s must be shown on a device but the plan requires no device", cr.ID)
			case !unavailable && !coveredBy(cv, checks, func(pc PlanCheck) bool { return pc.runsIn(GateDevice) }):
				add("criterion %s must be shown on a device: cover it with a device check", cr.ID)
			}
		}
		if shownIn(cr, WhereDocker) && !coveredBy(cv, checks, func(pc PlanCheck) bool { return pc.Environment == EnvDocker && pc.runsIn(GateFinal) }) {
			add("criterion %s must be shown in docker: cover it with a docker check of the final gate", cr.ID)
		}
	}
	switch {
	case hw.Required && need[GateDevice] == 0 && (hw.Available == nil || *hw.Available):
		add("the plan requires devices but has no device check; if the device cannot be reached say available: false and why")
	case hw.Required && len(hw.Targets) == 0:
		add("the plan requires devices but names no target")
	case !hw.Required && need[GateDevice] > 0:
		add("the plan has device checks but says no device is required")
	case !hw.Required && strings.TrimSpace(hw.Reason) == "":
		add("the plan says no device is required: give the reason")
	}
	for _, in := range plan.Inputs {
		if !filepath.IsAbs(in.Path) {
			add("input %s: give an absolute path (files in the repository are pinned by the commit)", in.Name)
		} else if _, err := os.Stat(in.Path); err != nil {
			add("input %s: %v", in.Name, err)
		}
	}
	if len(plan.TestPaths) == 0 {
		add("the plan names no test_paths: say where tests live, so production code can be told apart")
	}
	for _, g := range plan.TestPaths {
		if catchAllGlob(g) {
			add("test_paths %q is too broad: it matches production files too; name the tests, e.g. **/*_test.go or tests/**", g)
		}
	}
	return out
}

// targetProblems lists what keeps a device suite from proving which build
// its targets ran and how it leaves them.
func targetProblems(w *Workflow, targets []DeviceTarget) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	names := map[string]bool{}
	for _, t := range targets {
		if !checkNameRE.MatchString(t.Name) {
			add("device target %q has an invalid name", t.Name)
		}
		if names[t.Name] {
			add("device target %s is defined twice", t.Name)
		}
		names[t.Name] = true
		access := strings.TrimSpace(t.Access)
		if access == "" {
			add("device target %s does not say how it is reached (access)", t.Name)
		}
		if len(t.Identity) == 0 || strings.TrimSpace(t.Identity[0]) == "" {
			add("device target %s has no identity command: it asks the device for its build and prints %s<commit id>", t.Name, BuildMarker)
		} else if cmd := strings.Join(t.Identity, " "); access != "" && !strings.Contains(cmd, access) {
			add("the identity command of %s does not name %s, the device it must ask", t.Name, access)
		} else {
			// The candidate's id is the program's to compare: a command
			// that can learn it here shows nothing about the device.
			for _, local := range []string{"{candidate}", "{worktree}", "{build_dir}", "{artifacts}", w.RepoPath, w.ID} {
				if local != "" && strings.Contains(cmd, local) {
					add("the identity command of %s uses %s: it may ask only the device", t.Name, local)
				}
			}
		}
		if (len(t.Restore) > 0) == (strings.TrimSpace(t.Leave) != "") {
			add("device target %s needs either a restore command or the reason the candidate stays on it (leave)", t.Name)
		}
	}
	return out
}

// shownIn reports whether a criterion must be shown in a place.
func shownIn(c Criterion, where string) bool {
	for _, w := range c.Where {
		if w == where {
			return true
		}
	}
	return false
}

// coverage is the plan's evidence for a criterion.
func coverage(plan TestPlan, id string) (PlanCoverage, bool) {
	for _, cv := range plan.Coverage {
		if cv.Criterion == id {
			return cv, true
		}
	}
	return PlanCoverage{}, false
}

// coveredBy reports whether a criterion's evidence includes a check that
// lists its cases and meets ok.
func coveredBy(cv PlanCoverage, checks map[string]PlanCheck, ok func(PlanCheck) bool) bool {
	if cv.Evidence != "check" {
		return false
	}
	for _, n := range cv.Checks {
		if pc, found := checks[n]; found && pc.Cases != "" && ok(pc) {
			return true
		}
	}
	return false
}

// catchAllGlob reports whether a test_paths glob matches ordinary
// production files of every kind: such a glob cannot tell tests apart.
func catchAllGlob(g string) bool {
	for _, p := range []string{"main.go", "src/lib/store.c", "README.md", "Makefile"} {
		if !globMatch(g, p) {
			return false
		}
	}
	return true
}

// globMatch reports whether a repository path matches a test_paths glob: a
// glob without a slash matches the base name anywhere, "dir/**" matches
// everything under dir, "**/x" matches x at any depth.
func globMatch(glob, p string) bool {
	glob = strings.TrimPrefix(glob, "./")
	if !strings.Contains(glob, "/") {
		ok, _ := path.Match(glob, path.Base(p))
		return ok
	}
	if strings.HasSuffix(glob, "/**") {
		prefix := strings.TrimSuffix(glob, "/**")
		if ok, _ := path.Match(prefix, p); ok {
			return true
		}
		parts := strings.Split(p, "/")
		for i := 1; i < len(parts); i++ {
			if ok, _ := path.Match(prefix, strings.Join(parts[:i], "/")); ok {
				return true
			}
		}
		return false
	}
	if strings.HasPrefix(glob, "**/") {
		rest := strings.TrimPrefix(glob, "**/")
		parts := strings.Split(p, "/")
		for i := range parts {
			if globMatch(rest, strings.Join(parts[i:], "/")) {
				return true
			}
		}
		return false
	}
	ok, _ := path.Match(glob, p)
	return ok
}

// testDirs are directory names that hold only tests and their data.
var testDirs = map[string]bool{"test": true, "tests": true, "testdata": true, "testing": true, "spec": true, "specs": true,
	"__tests__": true, "__mocks__": true, "fixtures": true, "e2e": true}

// looksLikeTest reports whether a path is a test by the conventions of the
// common languages: under a test directory, or a file named like a test
// (x_test.go, test_x.py, x.test.ts, x.spec.js, x_spec.rb, XTest.java,
// XTests.cs). A test_paths glob alone does not make a file a test, so a
// broad glob cannot let production code change before the baseline.
func looksLikeTest(p string) bool {
	parts := strings.Split(p, "/")
	for _, d := range parts[:len(parts)-1] {
		if testDirs[strings.ToLower(d)] {
			return true
		}
	}
	base := parts[len(parts)-1]
	stem := strings.TrimSuffix(base, path.Ext(base))
	lower := strings.ToLower(base)
	switch {
	case strings.Contains(lower, "_test."), strings.HasPrefix(lower, "test_"), strings.Contains(lower, ".test."),
		strings.Contains(lower, ".spec."), strings.Contains(lower, "_spec."), lower == "conftest.py":
		return true
	case strings.HasSuffix(stem, "Test"), strings.HasSuffix(stem, "Tests"):
		return true
	}
	return false
}

// productionChanges are the paths changed from base to head outside the
// test paths, or inside them but not named like a test: before the
// baseline the branch may change none.
func productionChanges(ctx context.Context, repo, base, head string, testPaths []string) ([]string, error) {
	if base == head {
		return nil, nil
	}
	out, err := gitCmd(ctx, repo, "diff", "--name-only", "--no-renames", base, head)
	if err != nil {
		return nil, err
	}
	var prod []string
	for _, p := range strings.Split(out, "\n") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		test := false
		for _, g := range testPaths {
			if globMatch(g, p) {
				test = true
				break
			}
		}
		if !test || !looksLikeTest(p) {
			prod = append(prod, p)
		}
	}
	return prod, nil
}

// changedTests are the files of base the branch changed or removed. The
// baseline must show what the original tests show of the original code, so
// before it the branch may only add files: a changed test could assert less
// under the same case names.
func changedTests(ctx context.Context, repo, base, head string) ([]string, error) {
	if base == head {
		return nil, nil
	}
	out, err := gitCmd(ctx, repo, "diff", "--name-only", "--no-renames", "--diff-filter=a", base, head)
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, p := range strings.Split(out, "\n") {
		if p = strings.TrimSpace(p); p != "" {
			changed = append(changed, p)
		}
	}
	return changed, nil
}

// planDir is where version v of the contract and the plan are kept.
func (c *Controller) planDir(w *Workflow, v int) string {
	return filepath.Join(c.refactorDir(w), "plan", fmt.Sprintf("v%d", v))
}

func (c *Controller) refactorDir(w *Workflow) string {
	return filepath.Join(c.Root, w.ID, "refactoring")
}

// readPlan reads a contract and a test plan from dir.
func readPlan(dir string) (AcceptanceContract, TestPlan, error) {
	var ct AcceptanceContract
	var plan TestPlan
	if err := readJSON(filepath.Join(dir, ContractFile), &ct); err != nil {
		return ct, plan, fmt.Errorf("%s: %w", ContractFile, err)
	}
	if err := readJSON(filepath.Join(dir, TestPlanFile), &plan); err != nil {
		return ct, plan, fmt.Errorf("%s: %w", TestPlanFile, err)
	}
	return ct, plan, nil
}

// frozenPlan reads the newest frozen version.
func (c *Controller) frozenPlan(st *RefactorState) (AcceptanceContract, TestPlan, error) {
	v := st.plan()
	if v == nil {
		return AcceptanceContract{}, TestPlan{}, fmt.Errorf("the contract and the test plan are not frozen yet")
	}
	ct, plan, err := readPlan(v.Dir)
	if err != nil {
		return ct, plan, err
	}
	// A frozen file is evidence: a changed one voids every later step.
	for name, want := range map[string]string{ContractFile: v.ContractSHA256, TestPlanFile: v.PlanSHA256} {
		if got, err := FileSHA256(filepath.Join(v.Dir, name)); err != nil || got != want {
			return ct, plan, fmt.Errorf("the frozen %s of version %d changed after it was frozen", name, v.Version)
		}
	}
	return ct, plan, nil
}

// freezePlan copies the contract, the plan and the lead's maps from a
// step's directory into the next version's directory and returns it. The
// copies are written once and never rewritten.
func (c *Controller) freezePlan(w *Workflow, st *RefactorState, from *Attempt) (PlanVersion, error) {
	v := PlanVersion{Version: len(st.Plans) + 1, FrozenBy: from.ID, FrozenAt: c.now().UTC()}
	v.Dir = c.planDir(w, v.Version)
	if err := os.MkdirAll(v.Dir, 0o755); err != nil {
		return v, fmt.Errorf("creating %s: %w", v.Dir, err)
	}
	for _, name := range []string{ContractFile, TestPlanFile, ArchitectureFile, ImpactMapFile} {
		b, err := os.ReadFile(filepath.Join(from.ArtifactsDir, name))
		if err != nil {
			return v, fmt.Errorf("reading %s: %w", name, err)
		}
		if err := atomicfile.WriteFileDurable(filepath.Join(v.Dir, name), b, 0o444); err != nil {
			return v, fmt.Errorf("freezing %s: %w", name, err)
		}
	}
	var err error
	if v.ContractSHA256, err = FileSHA256(filepath.Join(v.Dir, ContractFile)); err != nil {
		return v, err
	}
	if v.PlanSHA256, err = FileSHA256(filepath.Join(v.Dir, TestPlanFile)); err != nil {
		return v, err
	}
	return v, nil
}

// planInputs pins a plan version and the plan's external inputs into every
// snapshot: another version or a changed input gives another snapshot id.
func planInputs(v *PlanVersion, plan TestPlan) []Input {
	if v == nil {
		return nil
	}
	in := []Input{
		{Name: "acceptance-contract", Path: filepath.Join(v.Dir, ContractFile)},
		{Name: "test-plan", Path: filepath.Join(v.Dir, TestPlanFile)},
	}
	for _, x := range plan.Inputs {
		in = append(in, Input{Name: "input:" + x.Name, Path: x.Path})
	}
	return in
}

// deviceDigest is what a device approval names: the device checks, their
// commands, resources and preflights, the targets with what is run on them
// before and after, and the tree they run from. The commands start scripts
// of the checkout and install what it builds, so another tree is another
// suite, even under the same command lines.
func deviceDigest(plan TestPlan, user []PlanCheck, tree string) string {
	b, _ := json.Marshal(struct {
		Checks  []PlanCheck    `json:"checks"`
		Targets []DeviceTarget `json:"targets"`
		Tree    string         `json:"tree"`
	}{gateChecks(plan, user, GateDevice), plan.Hardware.Targets, tree})
	return BytesSHA256(b)
}

// failuresDigest is what a baseline approval names: the exact failures.
func failuresDigest(fs []CaseFailure) string {
	s := append([]CaseFailure{}, fs...)
	sort.Slice(s, func(i, j int) bool {
		if s[i].Check != s[j].Check {
			return s[i].Check < s[j].Check
		}
		if s[i].Case != s[j].Case {
			return s[i].Case < s[j].Case
		}
		return s[i].Signature < s[j].Signature
	})
	b, _ := json.Marshal(s)
	return BytesSHA256(b)
}
