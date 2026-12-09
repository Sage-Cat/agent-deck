package workflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// checkByID returns the check with the id, or false.
func checkByID(r CheckReport, id string) (CheckResult, bool) {
	for _, c := range r.Checks {
		if c.ID == id {
			return c, true
		}
	}
	return CheckResult{}, false
}

func wantCheck(t *testing.T, r CheckReport, id, status, severity string) CheckResult {
	t.Helper()
	c, ok := checkByID(r, id)
	if !ok {
		t.Fatalf("no check %q in %+v", id, r.Checks)
	}
	if c.Status != status || (severity != "" && c.Severity != severity) {
		t.Fatalf("check %q = %s/%s, want %s/%s (%s)", id, c.Status, c.Severity, status, severity, c.Detail)
	}
	return c
}

func goodRegisters() Registers {
	return Registers{
		SchemaVersion: 1,
		Sources:       []SourceEntry{{ID: "S1", Kind: "paper", Key: "alpha"}},
		Claims: []ClaimEntry{{
			ID: "C1", Type: ClaimLiterature, Status: ClaimVerified,
			Evidence: []ClaimEvidence{{SourceID: "S1", Locator: "p. 2", Supports: "full"}},
		}},
		Links: []LinkEntry{{ID: "L1", Claims: []string{"C1"}}},
	}
}

func TestValidateRegisters(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(r *Registers)
		want   string // substring of the one expected error; "" for none
	}{
		{"valid", func(r *Registers) {}, ""},
		{"duplicate source", func(r *Registers) { r.Sources = append(r.Sources, SourceEntry{ID: "S1"}) }, "duplicate source id"},
		{"duplicate claim", func(r *Registers) { r.Claims = append(r.Claims, r.Claims[0]) }, "duplicate claim id"},
		{"duplicate link", func(r *Registers) { r.Links = append(r.Links, r.Links[0]) }, "duplicate link id"},
		{"bad type", func(r *Registers) { r.Claims[0].Type = "rumour" }, "unknown type"},
		{"bad status", func(r *Registers) { r.Claims[0].Status = "maybe" }, "unknown status"},
		{"bad supports", func(r *Registers) { r.Claims[0].Evidence[0].Supports = "some" }, "unknown supports"},
		{"unknown source", func(r *Registers) { r.Claims[0].Evidence[0].SourceID = "S9" }, "unknown source"},
		{"verified without evidence", func(r *Registers) { r.Claims[0].Evidence = nil }, "needs evidence"},
		{"verified without locator", func(r *Registers) { r.Claims[0].Evidence[0].Locator = " " }, "needs evidence"},
		{"verified but contradicted", func(r *Registers) { r.Claims[0].Evidence[0].Supports = "contradicts" }, "needs evidence"},
		{"partial without evidence", func(r *Registers) { r.Claims[0].Status = ClaimPartial; r.Claims[0].Evidence = nil }, "needs evidence"},
		{"unverified without evidence", func(r *Registers) { r.Claims[0].Status = ClaimUnverified; r.Claims[0].Evidence = nil }, ""},
		{"unknown claim in link", func(r *Registers) { r.Links[0].Claims = []string{"C7"} }, "unknown claim"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := goodRegisters()
			tc.mutate(&r)
			got := ValidateRegisters(r)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("errors = %v, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Fatalf("errors = %v, want one with %q", got, tc.want)
			}
			if strings.HasSuffix(got[0], ".") || got[0] != strings.ToLower(got[0][:1])+got[0][1:] {
				t.Fatalf("error %q must be lowercase without a final period", got[0])
			}
		})
	}
}

func TestValidateRules(t *testing.T) {
	tests := []struct {
		name  string
		rules Rules
		want  string
	}{
		{"valid", Rules{Rules: []Rule{{ID: "R1", Level: "hard", Forbid: []string{`a+`}}}}, ""},
		{"bad level", Rules{Rules: []Rule{{ID: "R1", Level: "medium"}}}, "unknown level"},
		{"duplicate id", Rules{Rules: []Rule{{ID: "R1", Level: "soft"}, {ID: "R1", Level: "soft"}}}, "duplicate rule id"},
		{"bad forbid", Rules{Rules: []Rule{{ID: "R1", Level: "soft", Forbid: []string{`(`}}}}, "forbid pattern"},
		{"bad require", Rules{Rules: []Rule{{ID: "R1", Level: "soft", Require: []string{`[`}}}}, "require pattern"},
		{"empty id", Rules{Rules: []Rule{{Level: "soft"}}}, "empty rule id"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateRules(tc.rules)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("errors = %v, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Fatalf("errors = %v, want one with %q", got, tc.want)
			}
		})
	}
}

func TestBibliographyKeys(t *testing.T) {
	bib := `% @article{commented, x}
@comment{@article{inside, title={x}}}
@String{pub = "P"}
@preamble{"x"}
@ARTICLE{Alpha2020,
  title = {One},
}
@Book {beta-21,
  title = {Two}}
@inproceedings{gamma:3 ,
  title = {Three}}
`
	got := BibliographyKeys(bib, "@misc{delta,\n title={x}}")
	want := map[string]bool{"Alpha2020": true, "beta-21": true, "gamma:3": true, "delta": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	if got := BibliographyKeys(); got == nil || len(got) != 0 {
		t.Fatalf("no texts: keys = %v, want an empty non-nil map", got)
	}
}

func TestCitedKeys(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []CitedKey
	}{
		{"latex plain", `see \cite{a}.`, []CitedKey{{"a", 1}}},
		{"latex list", "x\n\\citep{a, b ,c}", []CitedKey{{"a", 2}, {"b", 2}, {"c", 2}}},
		{"latex optional args", `\citet[see][p. 3]{a}`, []CitedKey{{"a", 1}}},
		{"latex starred", `\textcite*[p. 3]{a}`, []CitedKey{{"a", 1}}},
		{"latex variants", "\\parencite{a} \\autocite{b}\n\\footcite{c}", []CitedKey{{"a", 1}, {"b", 1}, {"c", 2}}},
		{"latex list over lines", "\\cite{a,\n b}", []CitedKey{{"a", 1}, {"b", 2}}},
		{"not a citation", `\citation{a} \ref{b}`, nil},
		{"pandoc", `text [@a; @b, p. 3] more`, []CitedKey{{"a", 1}, {"b", 1}}},
		{"pandoc suppress author", `[-@a, ch. 2]`, []CitedKey{{"a", 1}}},
		{"pandoc prefix", `[see @a:1, p. 4; also @b.]`, []CitedKey{{"a:1", 1}, {"b", 1}}},
		{"pandoc outside brackets is ignored", `mail me@host.org or @a`, nil},
		{"pandoc link is ignored", `[@a](http://x)`, nil},
		{"pandoc ukrainian", "речення\n[@ключ2020]", []CitedKey{{"ключ2020", 2}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CitedKeys(tc.text)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("CitedKeys = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWritingChecksRegister(t *testing.T) {
	ok := RunWritingChecks(WritingCheckInput{Manuscript: "m.md", Commit: "abc", Registers: goodRegisters()})
	if ok.SchemaVersion != 1 || ok.Manuscript != "m.md" || ok.Commit != "abc" {
		t.Fatalf("header = %+v", ok)
	}
	wantCheck(t, ok, "register:ok", "pass", "")

	r := goodRegisters()
	r.Claims[0].Type = "rumour"
	bad := RunWritingChecks(WritingCheckInput{Registers: r, Rules: Rules{Rules: []Rule{{ID: "R1", Level: "x"}}}})
	wantCheck(t, bad, "register:1", "fail", "hard")
	c := wantCheck(t, bad, "rules:1", "fail", "hard")
	if c.Kind != "register" {
		t.Fatalf("kind = %q, want register", c.Kind)
	}
	if _, found := checkByID(bad, "register:ok"); found {
		t.Fatal("register:ok next to errors")
	}
}

func TestWritingChecksRules(t *testing.T) {
	md := "# Title\n\nWe did it.\n\n## Methods\n\nWe used a toy.\nNo number.\n\n### Detail\n\nwe again\n\n## Results\n\nValue 0.91 here.\n"
	tex := "\\section{Intro}\nplain\n\\subsection{Aim}\nwe aim\n\\section{Results}\nvalue 7\n"
	tests := []struct {
		name         string
		text         string
		rule         Rule
		status       string
		severity     string
		location     string // substring
		detailSubstr string
	}{
		{"forbid all fails", md, Rule{ID: "R1", Level: "hard", Scope: "all", Forbid: []string{`\bWe\b`}}, "fail", "hard", "m.md:3, m.md:7", "We"},
		{"forbid empty scope soft", md, Rule{ID: "R1", Level: "soft", Forbid: []string{`\bWe\b`}}, "fail", "soft", "m.md:3, m.md:7", ""},
		{"forbid pass", md, Rule{ID: "R1", Level: "hard", Forbid: []string{`\bThey\b`}}, "pass", "", "", ""},
		{"forbid in md section", md, Rule{ID: "R1", Level: "hard", Scope: "methods", Forbid: []string{`(?i)\bwe\b`}}, "fail", "hard", "m.md:7, m.md:12", ""},
		{"forbid outside section passes", md, Rule{ID: "R1", Level: "hard", Scope: "Results", Forbid: []string{`(?i)\bwe\b`}}, "pass", "", "", ""},
		{"require in section pass", md, Rule{ID: "R1", Level: "soft", Scope: "Results", Require: []string{`0\.91`}}, "pass", "", "", ""},
		{"require missing fails", md, Rule{ID: "R1", Level: "soft", Scope: "Methods", Require: []string{`0\.91`}}, "fail", "soft", "", "required"},
		{"missing section skips", md, Rule{ID: "R1", Level: "hard", Scope: "Discussion", Forbid: []string{`x`}}, "skip", "", "", "Discussion"},
		{"latex section", tex, Rule{ID: "R1", Level: "hard", Scope: "intro", Forbid: []string{`we`}}, "fail", "hard", "m.md:4", ""},
		{"latex ends at same level", tex, Rule{ID: "R1", Level: "hard", Scope: "Results", Forbid: []string{`we`}}, "pass", "", "", ""},
		{"latex subsection", tex, Rule{ID: "R1", Level: "hard", Scope: "Aim", Require: []string{`aim`}}, "pass", "", "", ""},
		{"ukrainian forbid", "# Вступ\n\nМи зробили це.\n", Rule{ID: "R1", Level: "soft", Scope: "вступ", Forbid: []string{`Ми\s`}}, "fail", "soft", "m.md:3", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := RunWritingChecks(WritingCheckInput{Manuscript: "m.md", Text: tc.text, Rules: Rules{Rules: []Rule{tc.rule}}, Registers: goodRegisters()})
			c := wantCheck(t, rep, "rule:R1", tc.status, tc.severity)
			if c.Kind != "rule" {
				t.Fatalf("kind = %q", c.Kind)
			}
			if tc.location != "" && c.Location != tc.location {
				t.Fatalf("location = %q, want %q", c.Location, tc.location)
			}
			if !strings.Contains(c.Detail, tc.detailSubstr) {
				t.Fatalf("detail = %q, want %q in it", c.Detail, tc.detailSubstr)
			}
		})
	}

	t.Run("rule without patterns is not checked", func(t *testing.T) {
		rep := RunWritingChecks(WritingCheckInput{Text: md, Rules: Rules{Rules: []Rule{{ID: "R1", Level: "hard", Scope: "Nowhere"}}}})
		if _, found := checkByID(rep, "rule:R1"); found {
			t.Fatal("a rule without patterns was checked")
		}
	})
	t.Run("invalid pattern is not run", func(t *testing.T) {
		rep := RunWritingChecks(WritingCheckInput{Text: md, Rules: Rules{Rules: []Rule{{ID: "R1", Level: "hard", Forbid: []string{`(`}}}}})
		wantCheck(t, rep, "rules:1", "fail", "hard")
		if _, found := checkByID(rep, "rule:R1"); found {
			t.Fatal("a rule with a bad pattern was checked")
		}
	})
	t.Run("long excerpt is cut by runes", func(t *testing.T) {
		long := strings.Repeat("щ", 200)
		rep := RunWritingChecks(WritingCheckInput{Text: long, Rules: Rules{Rules: []Rule{{ID: "R1", Level: "soft", Forbid: []string{`щ+`}}}}})
		c := wantCheck(t, rep, "rule:R1", "fail", "soft")
		if !strings.Contains(c.Detail, "…") {
			t.Fatalf("detail = %q, want a cut excerpt", c.Detail)
		}
	})
}

func TestWritingChecksTerms(t *testing.T) {
	terms := Rules{Terms: []Term{{Use: "модель", Avoid: []string{"моделька"}}, {Use: "model", Avoid: []string{"modelling", "Models"}}}}
	tests := []struct {
		name   string
		text   string
		id     string
		status string
		loc    string
	}{
		{"english whole word", "We use modelling here.\n", "term:model", "fail", ":1"},
		{"english case insensitive", "line\nMODELS differ", "term:model", "fail", ":2"},
		{"english inside a word", "supermodelling and models", "term:model", "fail", ":1"}, // "models" is a whole word, "supermodelling" is not
		{"english only inside a word", "supermodellingx", "term:model", "pass", ""},
		{"ukrainian whole word", "Це моделька, а не інше.", "term:модель", "fail", ":1"},
		{"ukrainian inside a word", "перемоделькою", "term:модель", "pass", ""},
		{"ukrainian next to punctuation", "(Моделька)", "term:модель", "fail", ":1"},
		{"ukrainian with a neighbour letter after", "моделькам", "term:модель", "pass", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := RunWritingChecks(WritingCheckInput{Manuscript: "m.md", Text: tc.text, Rules: terms})
			c := wantCheck(t, rep, tc.id, tc.status, "")
			if tc.status == "fail" {
				if c.Severity != "soft" || c.Kind != "term" || !strings.HasSuffix(c.Location, tc.loc) {
					t.Fatalf("check = %+v", c)
				}
			}
		})
	}
	t.Run("a term never found as a prefix", func(t *testing.T) {
		rep := RunWritingChecks(WritingCheckInput{Text: "моделювання", Rules: Rules{Terms: []Term{{Use: "модель", Avoid: []string{"модел"}}}}})
		wantCheck(t, rep, "term:модель", "pass", "")
	})
}

func TestWritingChecksCitations(t *testing.T) {
	regs := goodRegisters()
	text := "First [@alpha].\nSecond \\cite{alpha,ghost}.\nThird \\citep[p. 2]{ghost}.\n"
	t.Run("missing key fails with lines", func(t *testing.T) {
		rep := RunWritingChecks(WritingCheckInput{Manuscript: "m.md", Text: text, Registers: regs, Bibliography: map[string]bool{"alpha": true}})
		c := wantCheck(t, rep, "cite:ghost", "fail", "hard")
		if c.Kind != "citation" || c.Location != "m.md:2, m.md:3" {
			t.Fatalf("check = %+v", c)
		}
		if _, found := checkByID(rep, "cite:alpha"); found {
			t.Fatal("a known key failed")
		}
	})
	t.Run("all known passes", func(t *testing.T) {
		rep := RunWritingChecks(WritingCheckInput{Text: text, Registers: regs, Bibliography: map[string]bool{"alpha": true, "ghost": true}})
		wantCheck(t, rep, "cite:ok", "pass", "")
	})
	t.Run("no bibliography is not checked", func(t *testing.T) {
		rep := RunWritingChecks(WritingCheckInput{Text: text, Registers: regs})
		for _, c := range rep.Checks {
			if c.Kind == "citation" {
				t.Fatalf("citation check without a bibliography: %+v", c)
			}
		}
	})
	t.Run("source key missing from the bibliography", func(t *testing.T) {
		rep := RunWritingChecks(WritingCheckInput{Text: "x", Registers: regs, Bibliography: map[string]bool{"other": true}})
		c := wantCheck(t, rep, "source:S1", "fail", "soft")
		if c.Kind != "citation" {
			t.Fatalf("kind = %q", c.Kind)
		}
	})
}

func TestWritingChecksClaims(t *testing.T) {
	text := "Intro.\nThe score grew by 12,5% and 3 п.п. over 4.2 runs.\n"
	mk := func(status, location, statement string) Registers {
		r := goodRegisters()
		r.Claims[0].Status = status
		r.Claims[0].Location = location
		r.Claims[0].Statement = statement
		return r
	}
	tests := []struct {
		name     string
		regs     Registers
		id       string
		status   string
		severity string
		absent   bool
	}{
		{"missing source in text", mk(ClaimMissingSource, "m.md:2", ""), "claim:C1", "fail", "hard", false},
		{"contradicted in text", mk(ClaimContradicted, "m.md:2", ""), "claim:C1", "fail", "hard", false},
		{"unverified in text", mk(ClaimUnverified, "m.md:2", ""), "claim:C1", "fail", "soft", false},
		{"verified in text", mk(ClaimVerified, "m.md:2", ""), "claim:C1", "pass", "", false},
		{"partial in text", mk(ClaimPartial, "m.md:2", ""), "claim:C1", "pass", "", false},
		{"missing source not in text", mk(ClaimMissingSource, "", ""), "claim:C1", "", "", true},
		{"unverified not in text", mk(ClaimUnverified, "", ""), "claim:C1", "", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := RunWritingChecks(WritingCheckInput{Manuscript: "m.md", Text: text, Registers: tc.regs})
			if tc.absent {
				for _, c := range rep.Checks {
					if c.Kind == "claim" {
						t.Fatalf("claim check for a claim not in the text: %+v", c)
					}
				}
				return
			}
			c := wantCheck(t, rep, tc.id, tc.status, tc.severity)
			if c.Kind != "claim" || c.Location != "m.md:2" {
				t.Fatalf("check = %+v", c)
			}
		})
	}

	numbers := []struct {
		name      string
		statement string
		status    string
		missing   string // "" when no number check should fail
	}{
		{"numbers present", "grew by 12.5% and 3 pp over 4.2 runs", ClaimVerified, ""},
		{"number missing", "grew by 15% in 9 runs", ClaimVerified, "15"},
		{"partial too", "grew by 15%", ClaimPartial, "15"},
		{"unverified is not number-checked", "grew by 15%", ClaimUnverified, ""},
		{"integer is not part of a longer number", "grew by 2", ClaimVerified, "2"},
	}
	for _, tc := range numbers {
		t.Run(tc.name, func(t *testing.T) {
			rep := RunWritingChecks(WritingCheckInput{Manuscript: "m.md", Text: text, Registers: mk(tc.status, "m.md:2", tc.statement)})
			c, found := checkByID(rep, "claim:C1:numbers")
			if tc.missing == "" {
				if found {
					t.Fatalf("unexpected number check %+v", c)
				}
				return
			}
			if !found || c.Status != "fail" || c.Severity != "soft" || !strings.Contains(c.Detail, tc.missing) {
				t.Fatalf("number check = %+v (found %v), want a soft fail naming %q", c, found, tc.missing)
			}
		})
	}
}

func TestWritingChecksDeterministicOrder(t *testing.T) {
	regs := goodRegisters()
	regs.Claims = append(regs.Claims, ClaimEntry{ID: "C0", Type: ClaimOwnResult, Status: ClaimMissingSource, Location: "m.md:1"})
	in := WritingCheckInput{
		Manuscript: "m.md", Commit: "c1",
		Text:      "# A\nmodelling [@zzz] \\cite{yyy}\nWe\n",
		Registers: regs, Bibliography: map[string]bool{},
		Rules: Rules{
			Rules: []Rule{{ID: "R2", Level: "soft", Forbid: []string{`We`}}, {ID: "R1", Level: "hard", Forbid: []string{`We`}}},
			Terms: []Term{{Use: "b", Avoid: []string{"modelling"}}, {Use: "a", Avoid: []string{"modelling"}}},
		},
	}
	a, b := RunWritingChecks(in), RunWritingChecks(in)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("two runs differ:\n%+v\n%+v", a, b)
	}
	rank := map[string]int{"register": 0, "rule": 1, "term": 2, "citation": 3, "claim": 4}
	var ids []string
	last := -1
	for _, c := range a.Checks {
		ids = append(ids, c.ID)
		if rank[c.Kind] < last {
			t.Fatalf("kinds out of order: %v", ids)
		}
		last = rank[c.Kind]
	}
	want := []string{"register:ok", "rule:R1", "rule:R2", "term:a", "term:b", "cite:yyy", "cite:zzz", "source:S1", "claim:C0"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
}

func TestWritingChecksFixtures(t *testing.T) {
	dir := filepath.Join("testdata", "writing")
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var rules Rules
	var regs Registers
	if err := json.Unmarshal(read("rules.json"), &rules); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(read("registers.json"), &regs); err != nil {
		t.Fatal(err)
	}
	rep := RunWritingChecks(WritingCheckInput{
		Manuscript:   "manuscript.md",
		Commit:       "fixture",
		Text:         string(read("manuscript.md")),
		Rules:        rules,
		Registers:    regs,
		Bibliography: BibliographyKeys(string(read("refs.bib"))),
	})
	wantCheck(t, rep, "register:ok", "pass", "")
	wantCheck(t, rep, "rule:R1", "fail", "hard")
	wantCheck(t, rep, "rule:R2", "pass", "")
	wantCheck(t, rep, "term:model", "fail", "soft")
	wantCheck(t, rep, "cite:ghost2022", "fail", "hard")
	if _, found := checkByID(rep, "cite:alpha2020"); found {
		t.Fatal("a listed key failed")
	}
	wantCheck(t, rep, "claim:C1", "pass", "")
	wantCheck(t, rep, "claim:C2", "fail", "hard")
	if _, found := checkByID(rep, "claim:C3"); found {
		t.Fatal("a claim outside the text failed")
	}
	if n := len(rep.Failed("hard")); n != 3 {
		t.Fatalf("hard failures = %d, want 3: %+v", n, rep.Failed("hard"))
	}
}
