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
			FailExitCodes: c.FailExitCodes, Resources: c.Resources, Preflight: c.Preflight, Environment: "host", Source: "user"}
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

// gateChecks are the effective checks of one gate, in plan order.
func gateChecks(plan TestPlan, user []PlanCheck, gate string) []PlanCheck {
	var out []PlanCheck
	for _, c := range effectiveChecks(plan, user) {
		if c.runsIn(gate) {
			out = append(out, c)
		}
	}
	return out
}

// gateProfile is the verifier's profile for one gate: each check records
// failure signatures, so a failure is compared by identity, not by name.
func gateProfile(plan TestPlan, user []PlanCheck, gate string) Profile {
	p := Profile{Name: "refactoring-" + gate}
	for _, c := range gateChecks(plan, user, gate) {
		p.Checks = append(p.Checks, Check{Name: c.Name, Argv: c.Argv, Timeout: c.Timeout, Phases: []string{"verify"},
			Resources: c.Resources, Preflight: c.Preflight, Repeat: c.Repeat, PassRule: c.PassRule, FailExitCodes: c.FailExitCodes,
			Cases: c.Cases, Signatures: true})
	}
	return p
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
		}
		if c.Identity && !device {
			add("check %s: only a device check proves the build identity", c.Name)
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
	for _, g := range []string{GateBaseline, "cycle1", "cycle2", "cycle3", GateFinal} {
		if need[g] == 0 {
			add("no check runs in the %s gate", g)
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
			for _, n := range cv.Checks {
				pc, ok := checks[n]
				switch {
				case !ok:
					add("criterion %s is covered by unknown check %q", c.ID, n)
				case !pc.runsIn(GateFinal) && !pc.runsIn(GateDevice):
					add("criterion %s is covered by check %s, which runs in neither the final nor the device gate", c.ID, n)
				}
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
	return out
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

// productionChanges are the paths changed from base to head outside the
// test paths: before the baseline the branch may change none.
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
		if !test {
			prod = append(prod, p)
		}
	}
	return prod, nil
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
// commands, resources and preflights, and the targets.
func deviceDigest(plan TestPlan, user []PlanCheck) string {
	b, _ := json.Marshal(struct {
		Checks  []PlanCheck    `json:"checks"`
		Targets []DeviceTarget `json:"targets"`
	}{gateChecks(plan, user, GateDevice), plan.Hardware.Targets})
	return BytesSHA256(b)
}

// failuresDigest is what a baseline approval names: the exact failures.
func failuresDigest(fs []CaseFailure) string {
	s := append([]CaseFailure{}, fs...)
	sort.Slice(s, func(i, j int) bool {
		if s[i].Check != s[j].Check {
			return s[i].Check < s[j].Check
		}
		return s[i].Case < s[j].Case
	})
	b, _ := json.Marshal(s)
	return BytesSHA256(b)
}
