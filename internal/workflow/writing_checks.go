package workflow

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"
)

// Programmatic checks of the text of a writing workflow: rules the text
// must follow, terms to avoid, citations against the bibliography and
// claims against the registers. No agent takes part and nothing is read
// from the file system: the same input gives the same report.

const (
	checkPass = "pass"
	checkFail = "fail"
	checkSkip = "skip"

	checkHard = "hard"
	checkSoft = "soft"

	// excerptWidth is the width of a text excerpt in a check's detail.
	excerptWidth = 60
)

var (
	claimTypes    = map[string]bool{ClaimOwnResult: true, ClaimLiterature: true, ClaimInference: true, ClaimInterpretation: true, ClaimHypothesis: true}
	claimStatuses = map[string]bool{ClaimVerified: true, ClaimPartial: true, ClaimUnverified: true, ClaimContradicted: true, ClaimMissingSource: true}
	supportKinds  = map[string]bool{"full": true, "partial": true, "contradicts": true}
)

// ValidateRegisters returns what is structurally wrong with the registers.
func ValidateRegisters(r Registers) []string {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	sources := map[string]bool{}
	for _, s := range r.Sources {
		switch {
		case s.ID == "":
			add("source with an empty id")
		case sources[s.ID]:
			add("duplicate source id %q", s.ID)
		}
		sources[s.ID] = true
	}
	claims := map[string]bool{}
	for _, c := range r.Claims {
		switch {
		case c.ID == "":
			add("claim with an empty id")
		case claims[c.ID]:
			add("duplicate claim id %q", c.ID)
		}
		claims[c.ID] = true
		if !claimTypes[c.Type] {
			add("claim %s: unknown type %q", c.ID, c.Type)
		}
		if !claimStatuses[c.Status] {
			add("claim %s: unknown status %q", c.ID, c.Status)
		}
		backed := false
		for _, e := range c.Evidence {
			if !supportKinds[e.Supports] {
				add("claim %s: unknown supports %q", c.ID, e.Supports)
			}
			if !sources[e.SourceID] {
				add("claim %s: evidence from unknown source %q", c.ID, e.SourceID)
			}
			if strings.TrimSpace(e.Locator) != "" && e.Supports != "contradicts" {
				backed = true
			}
		}
		if (c.Status == ClaimVerified || c.Status == ClaimPartial) && !backed {
			add("claim %s: status %s needs evidence with a locator that does not contradict it", c.ID, c.Status)
		}
	}
	links := map[string]bool{}
	for _, l := range r.Links {
		switch {
		case l.ID == "":
			add("link with an empty id")
		case links[l.ID]:
			add("duplicate link id %q", l.ID)
		}
		links[l.ID] = true
		for _, id := range l.Claims {
			if !claims[id] {
				add("link %s: unknown claim %q", l.ID, id)
			}
		}
	}
	return errs
}

// ValidateRules returns what is structurally wrong with the rules (bad
// level, duplicate id, a pattern that does not compile).
func ValidateRules(r Rules) []string {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }
	seen := map[string]bool{}
	for _, rule := range r.Rules {
		switch {
		case rule.ID == "":
			add("empty rule id")
		case seen[rule.ID]:
			add("duplicate rule id %q", rule.ID)
		}
		seen[rule.ID] = true
		if rule.Level != checkHard && rule.Level != checkSoft {
			add("rule %s: unknown level %q", rule.ID, rule.Level)
		}
		for _, p := range rule.Forbid {
			if _, err := regexp.Compile(p); err != nil {
				add("rule %s: forbid pattern %q does not compile: %v", rule.ID, p, err)
			}
		}
		for _, p := range rule.Require {
			if _, err := regexp.Compile(p); err != nil {
				add("rule %s: require pattern %q does not compile: %v", rule.ID, p, err)
			}
		}
	}
	for i, t := range r.Terms {
		if strings.TrimSpace(t.Use) == "" {
			add("term %d: empty use", i+1)
		}
	}
	return errs
}

var (
	bibLineComment = regexp.MustCompile(`(?m)^[ \t]*%.*$`)
	bibEntry       = regexp.MustCompile(`@\s*([A-Za-z]+)\s*[{(]\s*([^,\s{}()]+)\s*[,}]`)
)

var bibCommentStart = regexp.MustCompile(`(?i)@\s*comment\s*[{(]`)

// stripBibComments removes the @comment{...} entries, which may hold text
// that looks like entries.
func stripBibComments(b string) string {
	for {
		loc := bibCommentStart.FindStringIndex(b)
		if loc == nil {
			return b
		}
		depth, end := 1, len(b)
		for i := loc[1]; i < len(b); i++ {
			switch b[i] {
			case '{', '(':
				depth++
			case '}', ')':
				depth--
			}
			if depth == 0 {
				end = i + 1
				break
			}
		}
		b = b[:loc[0]] + b[end:]
	}
}

// BibliographyKeys returns the entry keys of BibTeX/BibLaTeX texts.
// @comment, @string and @preamble are not entries.
func BibliographyKeys(bibs ...string) map[string]bool {
	keys := map[string]bool{}
	for _, b := range bibs {
		b = stripBibComments(bibLineComment.ReplaceAllString(b, ""))
		for _, m := range bibEntry.FindAllStringSubmatch(b, -1) {
			switch strings.ToLower(m[1]) {
			case "comment", "string", "preamble":
				continue
			}
			keys[m[2]] = true
		}
	}
	return keys
}

// CitedKey is one citation key in a text, with its 1-based line.
type CitedKey struct {
	Key  string
	Line int
}

var (
	latexCite = regexp.MustCompile(`\\(?:[Cc]ite[pt]?|[Pp]arencite|[Tt]extcite|[Aa]utocite|[Ff]ootcite)\*?(?:\s*\[[^\]]*\])*\s*\{([^}]*)\}`)
	// pandocGroup is a bracketed group without nested brackets, not a link.
	pandocGroup = regexp.MustCompile(`\[([^\[\]]*@[^\[\]]*)\](?:[^(]|$)`)
	pandocKey   = regexp.MustCompile(`(?:^|[\s;\-])@([\p{L}\p{N}_](?:[\p{L}\p{N}_:.#$%&+?<>~/-]*[\p{L}\p{N}_])?)`)
)

// CitedKeys finds LaTeX (\cite, \citep, \citet, \parencite, \textcite,
// \autocite, \footcite, with optional [..] arguments and comma lists) and
// Pandoc ([@a; @b, p. 3], inside brackets) citation keys, in text order.
func CitedKeys(text string) []CitedKey {
	var out []CitedKey
	lineAt := lineIndex(text)
	for _, m := range latexCite.FindAllStringSubmatchIndex(text, -1) {
		start, end := m[2], m[3]
		list := text[start:end]
		pos := 0
		for _, part := range strings.Split(list, ",") {
			key := strings.TrimSpace(part)
			if key != "" {
				off := start + pos + strings.Index(part, key)
				out = append(out, CitedKey{Key: key, Line: lineAt(off)})
			}
			pos += len(part) + 1
		}
	}
	for _, m := range pandocGroup.FindAllStringSubmatchIndex(text, -1) {
		group := text[m[2]:m[3]]
		for _, k := range pandocKey.FindAllStringSubmatchIndex(group, -1) {
			out = append(out, CitedKey{Key: group[k[2]:k[3]], Line: lineAt(m[2] + k[2])})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}

// lineIndex returns a function from a byte offset of text to its 1-based line.
func lineIndex(text string) func(int) int {
	var starts []int
	for i, c := range text {
		if c == '\n' {
			starts = append(starts, i)
		}
	}
	return func(off int) int { return sort.SearchInts(starts, off) + 1 }
}

// heading is a section heading of the text.
type heading struct {
	line  int // 1-based
	level int
	title string
}

var (
	mdHeading    = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.*?)[ \t#]*$`)
	latexHeading = regexp.MustCompile(`^\s*\\(chapter|section|subsection|subsubsection)\*?\s*(?:\[[^\]]*\])?\s*\{(.*)\}`)
	latexLevels  = map[string]int{"chapter": 1, "section": 2, "subsection": 3, "subsubsection": 4}
)

func headingOf(line string, n int) (heading, bool) {
	if m := mdHeading.FindStringSubmatch(line); m != nil {
		return heading{line: n, level: len(m[1]), title: m[2]}, true
	}
	if m := latexHeading.FindStringSubmatch(line); m != nil {
		return heading{line: n, level: latexLevels[m[1]], title: m[2]}, true
	}
	return heading{}, false
}

// segment is a part of the text with the line it starts at.
type segment struct {
	text  string
	first int // 1-based line of its first line
}

// scopeSegments returns the parts of the text a scope names: all of it for
// "" and "all", otherwise every section whose heading contains the scope
// (without regard to case), up to the next heading of the same or a higher
// level. It returns nothing when no section matches.
func scopeSegments(lines []string, scope string) []segment {
	scope = strings.TrimSpace(scope)
	if scope == "" || strings.EqualFold(scope, "all") {
		return []segment{{text: strings.Join(lines, "\n"), first: 1}}
	}
	var heads []heading
	for i, l := range lines {
		if h, ok := headingOf(l, i+1); ok {
			heads = append(heads, h)
		}
	}
	want := strings.ToLower(scope)
	var segs []segment
	for i, h := range heads {
		if !strings.Contains(strings.ToLower(h.title), want) {
			continue
		}
		end := len(lines) + 1
		for _, next := range heads[i+1:] {
			if next.level <= h.level {
				end = next.line
				break
			}
		}
		segs = append(segs, segment{text: strings.Join(lines[h.line-1:end-1], "\n"), first: h.line})
	}
	return segs
}

// excerpt is a short one-line piece of text for a detail.
func excerpt(s string) string {
	return runewidth.Truncate(strings.Join(strings.Fields(s), " "), excerptWidth, "…")
}

// where formats the lines of a text as locations of the manuscript.
func where(manuscript string, lines []int) string {
	var parts []string
	for _, n := range lines {
		if manuscript == "" {
			parts = append(parts, fmt.Sprintf("line %d", n))
		} else {
			parts = append(parts, fmt.Sprintf("%s:%d", manuscript, n))
		}
	}
	return strings.Join(parts, ", ")
}

func uniqueSorted(lines []int) []int {
	sort.Ints(lines)
	out := lines[:0]
	for i, n := range lines {
		if i == 0 || n != lines[i-1] {
			out = append(out, n)
		}
	}
	return out
}

// RunWritingChecks runs every programmatic check of one version of a text.
//
// Checks come in the order register, rule, term, citation, claim, and by ID
// within a kind. A rule, term or cited key that fails in several places is
// one check with every line in its location, separated by commas. A source
// whose key is not in the bibliography is the check source:<id>, a claim's
// numbers the check claim:<id>:numbers.
func RunWritingChecks(in WritingCheckInput) CheckReport {
	var checks []CheckResult
	checks = append(checks, registerChecks(in)...)
	checks = append(checks, ruleChecks(in)...)
	checks = append(checks, termChecks(in)...)
	checks = append(checks, citationChecks(in)...)
	checks = append(checks, claimChecks(in)...)

	rank := map[string]int{"register": 0, "rule": 1, "term": 2, "citation": 3, "claim": 4}
	sort.SliceStable(checks, func(i, j int) bool {
		if ri, rj := rank[checks[i].Kind], rank[checks[j].Kind]; ri != rj {
			return ri < rj
		}
		return checks[i].ID < checks[j].ID
	})
	return CheckReport{SchemaVersion: 1, Manuscript: in.Manuscript, Commit: in.Commit, Checks: checks}
}

func registerChecks(in WritingCheckInput) []CheckResult {
	var out []CheckResult
	for i, e := range ValidateRegisters(in.Registers) {
		out = append(out, CheckResult{ID: fmt.Sprintf("register:%d", i+1), Kind: "register", Status: checkFail, Severity: checkHard, Detail: e})
	}
	for i, e := range ValidateRules(in.Rules) {
		out = append(out, CheckResult{ID: fmt.Sprintf("rules:%d", i+1), Kind: "register", Status: checkFail, Severity: checkHard, Detail: e})
	}
	if len(out) == 0 {
		out = append(out, CheckResult{ID: "register:ok", Kind: "register", Status: checkPass, Severity: checkSoft, Detail: "registers and rules are well formed"})
	}
	return out
}

func compileAll(patterns []string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, p := range patterns {
		if re, err := regexp.Compile(p); err == nil {
			out = append(out, re)
		}
	}
	return out
}

func ruleChecks(in WritingCheckInput) []CheckResult {
	lines := strings.Split(in.Text, "\n")
	var out []CheckResult
	for _, rule := range in.Rules.Rules {
		forbid, require := compileAll(rule.Forbid), compileAll(rule.Require)
		if len(forbid) == 0 && len(require) == 0 {
			continue
		}
		if len(forbid) != len(rule.Forbid) || len(require) != len(rule.Require) {
			continue // reported by ValidateRules
		}
		res := CheckResult{ID: "rule:" + rule.ID, Kind: "rule", Severity: rule.Level}
		segs := scopeSegments(lines, rule.Scope)
		if len(segs) == 0 {
			res.Status, res.Severity = checkSkip, checkSoft
			res.Detail = fmt.Sprintf("no section matches the scope %q", rule.Scope)
			out = append(out, res)
			continue
		}
		var hits []int
		var problems []string
		for _, re := range forbid {
			var first string
			for _, s := range segs {
				at := lineIndex(s.text)
				for _, m := range re.FindAllStringIndex(s.text, -1) {
					if m[1] == m[0] {
						continue
					}
					if first == "" {
						first = s.text[m[0]:m[1]]
					}
					hits = append(hits, s.first+at(m[0])-1)
				}
			}
			if first != "" {
				problems = append(problems, fmt.Sprintf("forbidden `%s` found: %s", re.String(), excerpt(first)))
			}
		}
		for _, re := range require {
			found := false
			for _, s := range segs {
				if re.MatchString(s.text) {
					found = true
					break
				}
			}
			if !found {
				problems = append(problems, fmt.Sprintf("required `%s` not found", re.String()))
			}
		}
		if len(problems) == 0 {
			res.Status, res.Detail = checkPass, "rule holds"
		} else {
			res.Status, res.Detail = checkFail, strings.Join(problems, "; ")
			res.Location = where(in.Manuscript, uniqueSorted(hits))
		}
		out = append(out, res)
	}
	return out
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }

// wordLines returns the lines on which the word occurs as a whole word,
// without regard to case. Unlike \b, the boundary knows every script.
func wordLines(lines []string, word string) []int {
	re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(word))
	var out []int
	for i, l := range lines {
		for _, m := range re.FindAllStringIndex(l, -1) {
			before, _ := utf8.DecodeLastRuneInString(l[:m[0]])
			after, _ := utf8.DecodeRuneInString(l[m[1]:])
			if (m[0] == 0 || !isWordRune(before)) && (m[1] == len(l) || !isWordRune(after)) {
				out = append(out, i+1)
				break
			}
		}
	}
	return out
}

func termChecks(in WritingCheckInput) []CheckResult {
	lines := strings.Split(in.Text, "\n")
	var out []CheckResult
	for _, t := range in.Rules.Terms {
		if strings.TrimSpace(t.Use) == "" {
			continue
		}
		var hits []int
		var found []string
		for _, avoid := range t.Avoid {
			if strings.TrimSpace(avoid) == "" {
				continue
			}
			if at := wordLines(lines, avoid); len(at) > 0 {
				hits = append(hits, at...)
				found = append(found, fmt.Sprintf("%q", avoid))
			}
		}
		res := CheckResult{ID: "term:" + t.Use, Kind: "term", Severity: checkSoft}
		if len(found) == 0 {
			res.Status, res.Detail = checkPass, "no variant to avoid"
		} else {
			res.Status = checkFail
			res.Detail = fmt.Sprintf("use %q instead of %s", t.Use, strings.Join(found, ", "))
			res.Location = where(in.Manuscript, uniqueSorted(hits))
		}
		out = append(out, res)
	}
	return out
}

func citationChecks(in WritingCheckInput) []CheckResult {
	if in.Bibliography == nil {
		return nil
	}
	var out []CheckResult
	missing := map[string][]int{}
	for _, c := range CitedKeys(in.Text) {
		if !in.Bibliography[c.Key] {
			missing[c.Key] = append(missing[c.Key], c.Line)
		}
	}
	for key, at := range missing {
		out = append(out, CheckResult{
			ID: "cite:" + key, Kind: "citation", Status: checkFail, Severity: checkHard,
			Location: where(in.Manuscript, uniqueSorted(at)),
			Detail:   fmt.Sprintf("cited key %q is not in the bibliography", key),
		})
	}
	if len(missing) == 0 {
		out = append(out, CheckResult{ID: "cite:ok", Kind: "citation", Status: checkPass, Severity: checkSoft, Detail: "every cited key is in the bibliography"})
	}
	for _, s := range in.Registers.Sources {
		if s.Key != "" && !in.Bibliography[s.Key] {
			out = append(out, CheckResult{
				ID: "source:" + s.ID, Kind: "citation", Status: checkFail, Severity: checkSoft,
				Detail: fmt.Sprintf("key %q of source %s is not in the bibliography", s.Key, s.ID),
			})
		}
	}
	return out
}

var numberRe = regexp.MustCompile(`\d+(?:[.,]\d+)?`)

// numbersOf returns the numbers of a text, with a decimal comma read as a
// point, in order of appearance.
func numbersOf(s string) []string {
	var out []string
	for _, n := range numberRe.FindAllString(s, -1) {
		out = append(out, strings.Replace(n, ",", ".", 1))
	}
	return out
}

func claimChecks(in WritingCheckInput) []CheckResult {
	inText := map[string]bool{}
	for _, n := range numbersOf(in.Text) {
		inText[n] = true
	}
	var out []CheckResult
	for _, c := range in.Registers.Claims {
		if c.Location == "" {
			continue
		}
		res := CheckResult{ID: "claim:" + c.ID, Kind: "claim", Location: c.Location}
		switch c.Status {
		case ClaimMissingSource, ClaimContradicted:
			res.Status, res.Severity = checkFail, checkHard
			res.Detail = fmt.Sprintf("the text states a claim whose status is %s", c.Status)
		case ClaimUnverified:
			res.Status, res.Severity = checkFail, checkSoft
			res.Detail = "the text states a claim that is not verified"
		case ClaimVerified, ClaimPartial:
			res.Status, res.Severity = checkPass, checkSoft
			res.Detail = "the claim is " + c.Status
		default:
			continue // reported by ValidateRegisters
		}
		out = append(out, res)
		if c.Status != ClaimVerified && c.Status != ClaimPartial {
			continue
		}
		var gone []string
		seen := map[string]bool{}
		for _, n := range numbersOf(c.Statement) {
			if !inText[n] && !seen[n] {
				seen[n] = true
				gone = append(gone, n)
			}
		}
		if len(gone) > 0 {
			out = append(out, CheckResult{
				ID: "claim:" + c.ID + ":numbers", Kind: "claim", Status: checkFail, Severity: checkSoft,
				Location: c.Location,
				Detail:   fmt.Sprintf("the claim states %s, which the text does not", strings.Join(gone, ", ")),
			})
		}
	}
	return out
}
