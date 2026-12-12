package workflow

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestFailureSignature_StableAcrossRunsDistinctAcrossFailures(t *testing.T) {
	a := failureSignature([]string{"=== RUN TestX", "x_test.go:12: got 0x7ffe12 at 2026-12-11T10:00:01Z (0.31s)", "/tmp/go-build123/x"})
	b := failureSignature([]string{"=== RUN TestX", "x_test.go:12: got 0xdeadbeef at 2026-12-12T11:00:02Z (1.2s)", "/tmp/go-build999/x"})
	c := failureSignature([]string{"x_test.go:12: want ok, got timeout"})
	if a != b {
		t.Errorf("the same failure has two signatures: %s %s", a, b)
	}
	if a == c {
		t.Error("two failures share a signature")
	}
}

func TestGoTestJSONCases(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "out.json")
	writeT(t, p, `not json
{"Action":"run","Package":"a/b","Test":"TestOK"}
{"Action":"pass","Package":"a/b","Test":"TestOK"}
{"Action":"output","Package":"a/b","Test":"TestBad","Output":"bad_test.go:3: boom\n"}
{"Action":"fail","Package":"a/b","Test":"TestBad"}
{"Action":"skip","Package":"a/b","Test":"TestSkip"}
{"Action":"fail","Package":"a/b"}
{"Action":"output","Package":"c.d/e","Output":"build failed\n"}
{"Action":"fail","Package":"c.d/e"}
`)
	cases, err := goTestJSONCases(p)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range cases {
		got[c.ID] = c.Outcome
		if c.Outcome == CaseFail && c.Signature == "" {
			t.Errorf("%s failed without a signature", c.ID)
		}
	}
	want := map[string]string{"a/b.TestOK": CasePass, "a/b.TestBad": CaseFail, "a/b.TestSkip": CaseSkip, "c.d/e": CaseFail}
	if len(got) != len(want) {
		t.Fatalf("cases %v, want %v", got, want)
	}
	for id, o := range want {
		if got[id] != o {
			t.Errorf("%s: %s, want %s", id, got[id], o)
		}
	}
	empty := filepath.Join(dir, "empty.json")
	writeT(t, empty, "no events at all\n")
	if _, err := goTestJSONCases(empty); err == nil {
		t.Error("output without events gave cases")
	}
}

func TestJUnitCases(t *testing.T) {
	p := filepath.Join(t.TempDir(), "junit.xml")
	writeT(t, p, `<testsuites><testsuite name="s"><testcase classname="pkg.A" name="ok"/>
<testcase classname="pkg.A" name="bad"><failure message="boom">trace</failure></testcase>
<testsuite name="inner"><testcase classname="pkg.B" name="skipped"><skipped/></testcase>
<testcase classname="pkg.B" name="err"><error message="x"/></testcase></testsuite></testsuite></testsuites>`)
	cases, err := junitCases(p)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range cases {
		got[c.ID] = c.Outcome
	}
	want := map[string]string{"pkg.A.ok": CasePass, "pkg.A.bad": CaseFail, "pkg.B.skipped": CaseSkip, "pkg.B.err": CaseFail}
	for id, o := range want {
		if got[id] != o {
			t.Errorf("%s: %q, want %s (all %v)", id, got[id], o, got)
		}
	}
	if err := validCases("junit:"); err == nil {
		t.Error("a junit format without a path is valid")
	}
}

// The plan is refused when it cannot show what it claims: an unmapped
// mandatory criterion, a narrowed user criterion, a device check outside
// the device gate or without a preflight, hardware left unexplained.
func TestPlanProblems(t *testing.T) {
	w := &Workflow{Goal: refactorGoal, DoneWhen: refactorDone}
	if p := planProblems(w, defaultContract(w), defaultPlan(), nil); len(p) != 0 {
		t.Fatalf("the default plan has problems: %v", p)
	}
	tests := []struct {
		name string
		edit func(ct *AcceptanceContract, p *TestPlan)
		want string
	}{
		{"goal rewritten", func(ct *AcceptanceContract, p *TestPlan) { ct.Goal = "something else" }, "goal verbatim"},
		{"user criterion narrowed", func(ct *AcceptanceContract, p *TestPlan) { ct.Criteria[0].Mandatory = false }, "only the user may narrow"},
		{"criterion without evidence", func(ct *AcceptanceContract, p *TestPlan) { p.Coverage = p.Coverage[:1] }, "AC2 has no evidence"},
		{"no baseline check", func(ct *AcceptanceContract, p *TestPlan) { p.Checks[0].Gates = []string{GateCycle, GateFinal} }, "not in the baseline"},
		{"device in docker", func(ct *AcceptanceContract, p *TestPlan) { p.Checks[0].Resources = []string{"dut:a"} }, "outside the device gate"},
		{"device without preflight", func(ct *AcceptanceContract, p *TestPlan) {
			hardwarePlan(p, "/lab/a", "true")
			p.Checks[1].Preflight = nil
		}, "needs the leased resources and a preflight"},
		{"hardware unexplained", func(ct *AcceptanceContract, p *TestPlan) { p.Hardware.Reason = "" }, "give the reason"},
		{"no test paths", func(ct *AcceptanceContract, p *TestPlan) { p.TestPaths = nil }, "test_paths"},
		{"unknown cases format", func(ct *AcceptanceContract, p *TestPlan) { p.Checks[0].Cases = "tap" }, "unknown cases format"},
	}
	for _, tt := range tests {
		ct, p := defaultContract(w), defaultPlan()
		tt.edit(&ct, &p)
		probs := planProblems(w, ct, p, nil)
		found := false
		for _, x := range probs {
			found = found || strings.Contains(x, tt.want)
		}
		if !found {
			t.Errorf("%s: problems %v do not say %q", tt.name, probs, tt.want)
		}
	}
}
