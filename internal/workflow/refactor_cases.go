package workflow

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// CaseResult is one test case a run executed.
type CaseResult struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"` // pass, fail or skip
	// Signature is the normalised failure signature of a failed case.
	Signature string `json:"signature,omitempty"`
}

// Case outcomes.
const (
	CasePass = "pass"
	CaseFail = "fail"
	CaseSkip = "skip"
)

// Formats of a check's case list.
const (
	casesGoTestJSON = "go-test-json"
	casesJUnit      = "junit:"
)

// validCases checks a check's Cases setting.
func validCases(s string) error {
	switch {
	case s == "", s == casesGoTestJSON:
		return nil
	case strings.HasPrefix(s, casesJUnit) && strings.TrimSpace(strings.TrimPrefix(s, casesJUnit)) != "":
		return nil
	}
	return fmt.Errorf("unknown cases format %q: want %s or %s<path>", s, casesGoTestJSON, casesJUnit)
}

// maxSignatureLines is how much of a failure's output its signature covers.
const maxSignatureLines = 60

var (
	sigTime      = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?`)
	sigDuration  = regexp.MustCompile(`\b(\d+(\.\d+)?(ns|µs|us|ms|s|m|h))+\b`)
	sigHex       = regexp.MustCompile(`0x[0-9a-fA-F]+`)
	sigTemp      = regexp.MustCompile(`/tmp/[^\s:'"]*`)
	sigGoroutine = regexp.MustCompile(`\bgoroutine \d+`)
	sigPID       = regexp.MustCompile(`\bpid[ =:]?\d+`)
	sigPort      = regexp.MustCompile(`\b(127\.0\.0\.1|localhost|\[::1\]):\d+`)
	sigSpace     = regexp.MustCompile(`\s+`)
)

// failureSignature is a stable identity of a failure: its output with only
// what changes from run to run taken out (times, durations, addresses,
// temporary paths, goroutine and process ids, local ports), so the same
// failure on another run compares equal. Every other value stays: a test
// that fails with 403 where it failed with 503 fails otherwise. It
// identifies a failure; it proves nothing about its cause.
func failureSignature(lines []string) string {
	var keep []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "=== RUN") || strings.HasPrefix(l, "=== PAUSE") || strings.HasPrefix(l, "=== CONT") {
			continue
		}
		l = sigTime.ReplaceAllString(l, "T")
		l = sigDuration.ReplaceAllString(l, "D")
		l = sigHex.ReplaceAllString(l, "0xH")
		l = sigTemp.ReplaceAllString(l, "/tmp/P")
		l = sigGoroutine.ReplaceAllString(l, "goroutine N")
		l = sigPID.ReplaceAllString(l, "pid N")
		l = sigPort.ReplaceAllString(l, "$1:PORT")
		l = sigSpace.ReplaceAllString(l, " ")
		keep = append(keep, l)
		if len(keep) == maxSignatureLines {
			break
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(keep, "\n")))
	return "sig:" + hex.EncodeToString(sum[:8])
}

// tailLines is the last n lines of a file, nil when it cannot be read.
func tailLines(path string, n int) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// caseReport is the JUnit file a run is to write, and the file that stood
// at its path before the run: only a report the run wrote is its evidence.
type caseReport struct {
	path   string
	before os.FileInfo // nil: there was none
}

// newCaseReport looks at a check's JUnit path before its run. A report an
// earlier run left in the attempt's own directory is removed; a file
// anywhere else is not the program's to delete, so it is remembered.
func newCaseReport(c Check, spec CheckRunSpec, buildDir string) caseReport {
	if !strings.HasPrefix(c.Cases, casesJUnit) {
		return caseReport{}
	}
	r := caseReport{path: expand([]string{strings.TrimPrefix(c.Cases, casesJUnit)}, spec, buildDir)[0]}
	fi, err := os.Stat(r.path)
	if err != nil {
		return r
	}
	if rel, err := filepath.Rel(spec.Artifacts, r.path); err == nil && filepath.IsLocal(rel) && os.Remove(r.path) == nil {
		return r
	}
	r.before = fi
	return r
}

// cases reads the report, which the run must have written.
func (r caseReport) cases() ([]CaseResult, error) {
	if r.before != nil {
		if fi, err := os.Stat(r.path); err == nil && os.SameFile(fi, r.before) && fi.Size() == r.before.Size() && fi.ModTime().Equal(r.before.ModTime()) {
			return nil, fmt.Errorf("the JUnit report %s was there before the run, which did not write it", r.path)
		}
	}
	return junitCases(r.path)
}

// readCases fills a receipt's case list and failure signature from the
// run's output, the way the check says. It never changes the outcome: the
// controller compares the cases with the baseline.
func readCases(r *Receipt, c Check, report caseReport) {
	if c.Signatures && r.Outcome != OutcomePass {
		r.Signature = failureSignature(append(tailLines(r.StderrPath, maxSignatureLines/2), tailLines(r.StdoutPath, maxSignatureLines/2)...))
	}
	var err error
	switch {
	case c.Cases == casesGoTestJSON:
		r.Cases, err = goTestJSONCases(r.StdoutPath)
	case strings.HasPrefix(c.Cases, casesJUnit):
		r.Cases, err = report.cases()
	default:
		return
	}
	if err != nil {
		r.CasesError = err.Error()
	}
}

type goTestEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// goTestJSONCases reads the cases of go test -json output. A package that
// failed without a failing test (a build failure, a panic in TestMain) is
// a case of its own, named after the package.
func goTestJSONCases(path string) ([]CaseResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("reading go test output: %w", err)
	}
	defer f.Close()
	type state struct {
		outcome string
		out     []string
	}
	tests := map[string]*state{}
	var order []string
	get := func(id string) *state {
		s, ok := tests[id]
		if !ok {
			s = &state{}
			tests[id] = s
			order = append(order, id)
		}
		return s
	}
	failedTest := map[string]bool{}
	isPackage := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	parsed := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev goTestEvent
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Action == "" {
			continue
		}
		parsed++
		id := ev.Package
		if ev.Test != "" {
			id = ev.Package + "." + ev.Test
		} else {
			isPackage[id] = true
		}
		switch ev.Action {
		case "output":
			if s := get(id); len(s.out) < 4*maxSignatureLines {
				s.out = append(s.out, strings.TrimRight(ev.Output, "\n"))
			}
		case "pass", "fail", "skip":
			get(id).outcome = ev.Action
			if ev.Test != "" && ev.Action == "fail" {
				failedTest[ev.Package] = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading go test output: %w", err)
	}
	if parsed == 0 {
		return nil, errors.New("no go test -json events in the output")
	}
	var out []CaseResult
	for _, id := range order {
		s := tests[id]
		if s.outcome == "" {
			continue
		}
		if isPackage[id] && (s.outcome != "fail" || failedTest[id]) {
			// A package's own result only counts when no test explains it.
			continue
		}
		cr := CaseResult{ID: id, Outcome: s.outcome}
		if s.outcome == CaseFail {
			cr.Signature = failureSignature(s.out)
		}
		out = append(out, cr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

type junitFailure struct {
	Message string `xml:"message,attr"`
	Type    string `xml:"type,attr"`
	Text    string `xml:",chardata"`
}

type junitCase struct {
	Name      string        `xml:"name,attr"`
	Classname string        `xml:"classname,attr"`
	Failure   *junitFailure `xml:"failure"`
	Error     *junitFailure `xml:"error"`
	Skipped   *struct{}     `xml:"skipped"`
}

type junitSuite struct {
	Name   string       `xml:"name,attr"`
	Cases  []junitCase  `xml:"testcase"`
	Suites []junitSuite `xml:"testsuite"`
}

// junitCases reads the cases of a JUnit XML report: one <testsuites> or
// one <testsuite>, nested suites included.
func junitCases(path string) ([]CaseResult, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading JUnit report: %w", err)
	}
	var root struct {
		XMLName xml.Name
		junitSuite
	}
	if err := xml.Unmarshal(b, &root); err != nil {
		return nil, fmt.Errorf("parsing JUnit report %s: %w", path, err)
	}
	var out []CaseResult
	var walk func(s junitSuite)
	walk = func(s junitSuite) {
		for _, c := range s.Cases {
			id := c.Name
			switch {
			case c.Classname != "":
				id = c.Classname + "." + c.Name
			case s.Name != "":
				id = s.Name + "." + c.Name
			}
			cr := CaseResult{ID: id, Outcome: CasePass}
			switch f := c.Failure; {
			case f == nil && c.Error != nil:
				f = c.Error
				fallthrough
			case f != nil:
				cr.Outcome = CaseFail
				cr.Signature = failureSignature(append([]string{f.Type, f.Message}, strings.Split(f.Text, "\n")...))
			case c.Skipped != nil:
				cr.Outcome = CaseSkip
			}
			out = append(out, cr)
		}
		for _, sub := range s.Suites {
			walk(sub)
		}
	}
	walk(root.junitSuite)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
