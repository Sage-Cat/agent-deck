package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Profile says how to check work in one kind of project: which commands
// build and test it, on which resources (a build slot, a port, a device),
// with what preflight. Nothing in it is specific to a language or a
// testbed: firmware on a device testbed is one profile, a Go CLI another.
type Profile struct {
	Name   string  `toml:"name" json:"name"`
	Checks []Check `toml:"checks" json:"checks"`
}

// Check is one command the verifier runs itself.
//
// Argv may use the placeholders {worktree} (the checkout under test),
// {build_dir} (a build directory private to this run), {artifacts} (the
// attempt's evidence directory) and {candidate} (the commit under test).
type Check struct {
	Name string   `toml:"name" json:"name"`
	Argv []string `toml:"argv" json:"argv"`
	// Timeout is a Go duration ("30m"). Default 30m.
	Timeout string `toml:"timeout,omitempty" json:"timeout,omitempty"`
	// Phases the check runs in: "baseline", "verify", "final_verify".
	// Default: verify and final_verify.
	Phases []string `toml:"phases,omitempty" json:"phases,omitempty"`
	// Resources are exclusive leases held while the check runs, e.g.
	// "dut:demo-agent1". A check never runs while another attempt holds
	// one, in this profile or another.
	Resources []string `toml:"resources,omitempty" json:"resources,omitempty"`
	// Preflight runs before the check; a non-zero exit means the resources
	// are not in a usable state and the step waits for the user instead of
	// running (it never resets anything itself).
	Preflight []string `toml:"preflight,omitempty" json:"preflight,omitempty"`
	// Repeat runs the check N times (flaky series). Default 1.
	Repeat int `toml:"repeat,omitempty" json:"repeat,omitempty"`
	// PassRule decides a series, fixed before it runs: "all" (default),
	// "any", or "at_least:K".
	PassRule string `toml:"pass_rule,omitempty" json:"pass_rule,omitempty"`
	// FailExitCodes are exit codes that mean "the product failed". Any
	// other non-zero code is an infrastructure failure, never a product
	// verdict. Empty: every non-zero code is a product failure except 137
	// and 143, a command stopped by SIGKILL or SIGTERM from outside.
	FailExitCodes []int `toml:"fail_exit_codes,omitempty" json:"fail_exit_codes,omitempty"`
	// AllowBaselineFailures lets a check that also fails on the base commit
	// pass the gate as a known baseline failure instead of a regression.
	AllowBaselineFailures bool `toml:"allow_baseline_failures,omitempty" json:"allow_baseline_failures,omitempty"`
	// Cases is how the verifier reads the test cases a run executed, so a
	// result can be compared case by case: "go-test-json" (go test -json
	// on stdout) or "junit:<path>" (a JUnit XML file; placeholders work).
	// Empty: the run is judged by its exit code alone.
	Cases string `toml:"cases,omitempty" json:"cases,omitempty"`
	// Signatures records a normalised signature of every failing run, so
	// a failure can be told apart from another failure of the same check.
	Signatures bool `toml:"signatures,omitempty" json:"signatures,omitempty"`
	// Container runs the check in a fresh container instead of on this
	// machine. A workflow sets it from its plan; a profile file cannot.
	Container *Container `toml:"-" json:"container,omitempty"`
	// Outside runs the check in an empty directory instead of the
	// checkout: what it prints then comes from elsewhere, not from the code
	// under test. Set by a workflow, like Container.
	Outside bool `toml:"-" json:"outside,omitempty"`
}

var checkNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// LoadProfile reads a profile file (TOML).
func LoadProfile(path string) (Profile, error) {
	var p Profile
	data, err := os.ReadFile(path)
	if err != nil {
		return p, fmt.Errorf("reading workflow profile: %w", err)
	}
	md, err := toml.Decode(string(data), &p)
	if err != nil {
		return p, fmt.Errorf("parsing workflow profile %s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return p, fmt.Errorf("workflow profile %s: unknown key %s", path, undecoded[0].String())
	}
	return p, p.Validate()
}

// Validate checks names, commands and rules.
func (p Profile) Validate() error {
	seen := map[string]bool{}
	for i, c := range p.Checks {
		if !checkNameRE.MatchString(c.Name) {
			return fmt.Errorf("check %d: invalid name %q", i+1, c.Name)
		}
		if seen[c.Name] {
			return fmt.Errorf("check %q is defined twice", c.Name)
		}
		seen[c.Name] = true
		if len(c.Argv) == 0 || strings.TrimSpace(c.Argv[0]) == "" {
			return fmt.Errorf("check %q: argv is empty", c.Name)
		}
		if _, err := c.TimeoutDuration(); err != nil {
			return fmt.Errorf("check %q: %w", c.Name, err)
		}
		for _, ph := range c.Phases {
			switch ph {
			case "baseline", "verify", "final_verify":
			default:
				return fmt.Errorf("check %q: unknown phase %q", c.Name, ph)
			}
		}
		if c.Repeat < 0 {
			return fmt.Errorf("check %q: repeat must not be negative", c.Name)
		}
		if _, err := c.required(); err != nil {
			return fmt.Errorf("check %q: %w", c.Name, err)
		}
		for _, r := range c.Resources {
			if strings.TrimSpace(r) == "" {
				return fmt.Errorf("check %q: empty resource name", c.Name)
			}
		}
		if err := validCases(c.Cases); err != nil {
			return fmt.Errorf("check %q: %w", c.Name, err)
		}
	}
	return nil
}

// JSON is the canonical encoding stored with a workflow.
func (p Profile) JSON() (string, string, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return "", "", fmt.Errorf("encoding workflow profile: %w", err)
	}
	sum := sha256.Sum256(b)
	return string(b), "sha256:" + hex.EncodeToString(sum[:]), nil
}

// ProfileFromJSON decodes a stored profile.
func ProfileFromJSON(s string) (Profile, error) {
	var p Profile
	if s == "" {
		return p, nil
	}
	if err := json.Unmarshal([]byte(s), &p); err != nil {
		return p, fmt.Errorf("decoding workflow profile: %w", err)
	}
	return p, nil
}

// TimeoutDuration is the check's timeout, default 30 minutes.
func (c Check) TimeoutDuration() (time.Duration, error) {
	if c.Timeout == "" {
		return 30 * time.Minute, nil
	}
	d, err := time.ParseDuration(c.Timeout)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid timeout %q", c.Timeout)
	}
	return d, nil
}

// RunsIn reports whether the check belongs to a phase.
func (c Check) RunsIn(phase string) bool {
	if len(c.Phases) == 0 {
		return phase == "verify" || phase == "final_verify"
	}
	for _, p := range c.Phases {
		if p == phase {
			return true
		}
	}
	return false
}

// Runs is the size of the series.
func (c Check) Runs() int {
	if c.Repeat <= 0 {
		return 1
	}
	return c.Repeat
}

// required is how many passing runs the series needs.
func (c Check) required() (int, error) {
	n := c.Runs()
	switch rule := c.PassRule; {
	case rule == "" || rule == "all":
		return n, nil
	case rule == "any":
		return 1, nil
	case strings.HasPrefix(rule, "at_least:"):
		k, err := strconv.Atoi(strings.TrimPrefix(rule, "at_least:"))
		if err != nil || k < 1 || k > n {
			return 0, fmt.Errorf("invalid pass_rule %q for %d runs", rule, n)
		}
		return k, nil
	}
	return 0, fmt.Errorf("invalid pass_rule %q", c.PassRule)
}

// IsProductFailure reports whether a non-zero exit code is a product
// failure (true) or an infrastructure failure (false).
func (c Check) IsProductFailure(code int) bool {
	if len(c.FailExitCodes) == 0 {
		return !stoppedBySignalExit(code)
	}
	for _, f := range c.FailExitCodes {
		if f == code {
			return true
		}
	}
	return false
}

// stoppedBySignalExit reports whether an exit code is a shell's or a
// container client's report that its command got SIGKILL (137) or SIGTERM
// (143): a closed session, a docker stop or an OOM kill ended the run
// before it judged the product. A crash (134, 139) is still a verdict.
func stoppedBySignalExit(code int) bool { return code == 137 || code == 143 }
