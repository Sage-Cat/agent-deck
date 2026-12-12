package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// The evidence of a research workflow. Agents report what they found; the
// controller alone builds the ledger from those reports, so every entry
// keeps where it came from (job, attempt, wave, source, place in the
// source) and an id that does not change when the ledger is built again.
// A source is one entry however many researchers used it, and sources that
// repeat the same original count as one original: agreement between agents
// is not independent confirmation.

// Ledger is the shared evidence model, research/evidence.json.
type Ledger struct {
	SchemaVersion  int                  `json:"schema_version"`
	WorkflowID     string               `json:"workflow_id"`
	Question       LedgerQuestion       `json:"question"`
	Jobs           []LedgerJob          `json:"jobs"`
	Sources        []LedgerSource       `json:"sources"`
	Evidence       []LedgerEvidence     `json:"evidence"`
	Searches       []LedgerSearch       `json:"searches"`
	Notes          []LedgerNote         `json:"notes"`
	Hypotheses     []LedgerHypothesis   `json:"hypotheses"`
	Claims         []Claim              `json:"claims"`
	Contradictions []Contradiction      `json:"contradictions"`
	OpenQuestions  []OpenQuestion       `json:"open_questions"`
	Gaps           []ResearchGap        `json:"gaps"`
	Coverage       []QuestionCoverage   `json:"coverage"`
	AuditFindings  []LedgerAuditFinding `json:"audit_findings"`
	// Availability counts the sources by access and the searches that
	// found nothing: read, unavailable, denied, not_configured, no_results.
	Availability map[string]int `json:"availability"`
	// Shared lists the originals more than one source or job relies on.
	Shared []SharedOriginal `json:"shared_originals"`
}

// LedgerQuestion is the research question: verbatim, with what the lead
// made of it.
type LedgerQuestion struct {
	Text         string        `json:"text"`
	Need         string        `json:"need,omitempty"`
	Language     string        `json:"language,omitempty"`
	Subquestions []Subquestion `json:"subquestions"`
}

// LedgerJob is one research job and how it went.
type LedgerJob struct {
	ID       string `json:"id"`
	Wave     int    `json:"wave"`
	Role     string `json:"role"`
	Question string `json:"question"`
	State    string `json:"state"` // queued, running, waiting, blocked, done, incomplete, failed, cancelled
	Attempt  string `json:"attempt,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// LedgerSource is one source, however many researchers used it.
type LedgerSource struct {
	ID      string `json:"id"`  // S-<hash of key>
	Key     string `json:"key"` // the normalized locator
	Kind    string `json:"kind"`
	Title   string `json:"title,omitempty"`
	Locator string `json:"locator"`
	// Original is the source this one repeats, followed to the end: its
	// own id when it is an original.
	Original  string   `json:"original"`
	Boundary  string   `json:"boundary,omitempty"`
	Access    string   `json:"access"`
	Revisions []string `json:"revisions,omitempty"`
	Published string   `json:"published,omitempty"`
	Status    string   `json:"status,omitempty"`
	DOI       string   `json:"doi,omitempty"`
	FoundBy   []string `json:"found_by"` // job ids
	Notes     []string `json:"notes,omitempty"`
}

// LedgerEvidence is one observation or interpretation, with provenance.
type LedgerEvidence struct {
	ID      string `json:"id"`   // E<job seq>.<n>
	Kind    string `json:"kind"` // observation or interpretation
	Source  string `json:"source,omitempty"`
	Job     string `json:"job"`
	Attempt string `json:"attempt"`
	Wave    int    `json:"wave"`
	// Recorded is when the researcher's report was accepted.
	Recorded   time.Time `json:"recorded"`
	Statement  string    `json:"statement"`
	Locator    string    `json:"locator,omitempty"`
	Excerpt    string    `json:"excerpt,omitempty"`
	Observed   string    `json:"observed,omitempty"`
	Version    string    `json:"version,omitempty"`
	Target     string    `json:"target,omitempty"`
	Command    string    `json:"command,omitempty"`
	Conditions string    `json:"conditions,omitempty"`
	Limits     string    `json:"limits,omitempty"`
	Based      []string  `json:"based_on,omitempty"` // an interpretation's observations
	// Original is the source an observation rests on: the original its
	// own report said its source repeats, followed to the end, else the
	// original of its source.
	Original string `json:"original,omitempty"`
}

// LedgerSearch is one search of one job.
type LedgerSearch struct {
	Job string `json:"job"`
	Search
}

// LedgerNote is a limitation, an alternative explanation or an unresolved
// question a researcher reported.
type LedgerNote struct {
	Job  string `json:"job"`
	Kind string `json:"kind"` // limitation, alternative or unresolved
	Text string `json:"text"`
}

// LedgerHypothesis is a planned hypothesis and where it ended.
type LedgerHypothesis struct {
	PlanHypothesis
	Class  string   `json:"class,omitempty"`
	Claims []string `json:"claims,omitempty"`
}

// LedgerAuditFinding is an audit finding with the audit and the version
// it belongs to.
type LedgerAuditFinding struct {
	AuditFinding
	Attempt string `json:"attempt"`
	Version string `json:"version"` // sha256 of the audited answer
}

// SharedOriginal is an original several sources or jobs rely on.
type SharedOriginal struct {
	Original string   `json:"original"`
	Sources  []string `json:"sources"`
	Jobs     []string `json:"jobs"`
}

// jobFindings is one job with its newest attempt and the findings of its
// newest finished attempt, nil when it has none.
type jobFindings struct {
	job      *ResearchJob
	latest   *Attempt // newest attempt, nil before the first
	from     *Attempt // the attempt the findings come from
	findings *FindingsReport
}

// researchJobState is a job's state for the ledger and the progress view:
// the state of its newest attempt, and for a finished one how its report
// ended.
func researchJobState(jf jobFindings) (state, attempt, reason string) {
	a := jf.latest
	if a == nil {
		return "queued", "", ""
	}
	switch a.ExecState {
	case ExecQueued:
		return "queued", a.ID, a.Reason
	case ExecRunning:
		return "running", a.ID, ""
	case ExecWaitingInput:
		return "waiting", a.ID, a.Reason
	case ExecBlocked:
		return "blocked", a.ID, a.Reason
	case ExecCancelled:
		return "cancelled", a.ID, a.Reason
	case ExecFailed:
		return "failed", a.ID, a.Reason
	}
	if jf.findings != nil && jf.from == a {
		switch jf.findings.Status {
		case "done":
			return "done", a.ID, ""
		case "incomplete":
			return "incomplete", a.ID, jf.findings.Summary
		}
		return "stopped", a.ID, a.Reason
	}
	return "done", a.ID, a.Reason
}

// ledgerInput is what the ledger is built from.
type ledgerInput struct {
	workflowID string
	question   string
	plan       *ResearchPlanReport
	jobs       []jobFindings
	gaps       *GapsReport
	// earlierGaps are the analyses before gaps, oldest first: their
	// contradictions stay unless a later report restates them.
	earlierGaps []*GapsReport
	synthesis   *SynthesisReport
	audit       *AuditReport
	auditOf     *Attempt
}

// sourceID is the stable id of a source key.
func sourceID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "S-" + hex.EncodeToString(sum[:])[:8]
}

// evidenceID is the stable id of the n-th evidence entry (from 1) of a job.
func evidenceID(job *ResearchJob, n int) string { return fmt.Sprintf("E%d.%d", job.Seq, n) }

// normDOI returns a DOI in one form, "" when s is not one.
func normDOI(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	for _, p := range []string{"https://doi.org/", "http://doi.org/", "https://dx.doi.org/", "http://dx.doi.org/", "doi:"} {
		s = strings.TrimPrefix(s, p)
	}
	if !strings.HasPrefix(s, "10.") || !strings.Contains(s, "/") {
		return ""
	}
	return s
}

// sourceKey is a locator in one form, so the same document found by two
// researchers, or by one twice, is one source: a DOI however written, a
// URL without its scheme, default port, fragment or trailing slash, a host
// name in lower case, a path cleaned.
func sourceKey(kind, locator, doi string) string {
	if d := normDOI(doi); d != "" {
		return "doi:" + d
	}
	if d := normDOI(locator); d != "" {
		return "doi:" + d
	}
	loc := strings.TrimSpace(locator)
	if u, err := url.Parse(loc); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		host := strings.ToLower(u.Hostname())
		if p := u.Port(); p != "" && !(u.Scheme == "http" && p == "80") && !(u.Scheme == "https" && p == "443") {
			host += ":" + p
		}
		key := "url:" + host + strings.TrimRight(u.EscapedPath(), "/")
		if u.RawQuery != "" {
			key += "?" + u.RawQuery
		}
		return key
	}
	if kind == "host" {
		return "host:" + strings.ToLower(loc)
	}
	if filepath.IsAbs(loc) {
		loc = filepath.Clean(loc)
	}
	return "loc:" + loc
}

// accessRank orders accesses: a source counts as read when anyone read it.
var accessRank = map[string]int{"read": 4, "denied": 3, "not_configured": 2, "unavailable": 1}

// buildLedger builds the ledger from the plan, the newest finished attempt
// of every job and the latest analysis, synthesis and audit. Nothing else
// goes in: a report of an attempt that was retried or replaced is never
// read.
func buildLedger(in ledgerInput) Ledger {
	l := Ledger{SchemaVersion: 1, WorkflowID: in.workflowID, Question: LedgerQuestion{Text: in.question, Subquestions: []Subquestion{}},
		Jobs: []LedgerJob{}, Sources: []LedgerSource{}, Evidence: []LedgerEvidence{}, Searches: []LedgerSearch{}, Notes: []LedgerNote{},
		Hypotheses: []LedgerHypothesis{}, Claims: []Claim{}, Contradictions: []Contradiction{}, OpenQuestions: []OpenQuestion{},
		Gaps: []ResearchGap{}, Coverage: []QuestionCoverage{}, AuditFindings: []LedgerAuditFinding{}, Availability: map[string]int{},
		Shared: []SharedOriginal{}}
	if in.plan != nil {
		l.Question.Need, l.Question.Language = in.plan.Need, in.plan.Language
		l.Question.Subquestions = append(l.Question.Subquestions, in.plan.Subquestions...)
		for _, h := range in.plan.Hypotheses {
			l.Hypotheses = append(l.Hypotheses, LedgerHypothesis{PlanHypothesis: h})
		}
	}
	// The names of one document meet through any report that gives two of
	// them, whatever the order of the reports: a paper found by its URL,
	// then by its DOI, then by both is one source. Every name is grouped
	// before any source is made, and a group is known by the name found
	// first, so a source keeps the id it had before another name joined it.
	names := newKeyGroups()
	for _, jf := range in.jobs {
		if jf.findings == nil {
			continue
		}
		for _, s := range jf.findings.Sources {
			names.join(sourceKeys(s))
		}
	}
	// byKey maps every key a source is known by to its index.
	byKey := map[string]int{}
	byGroup := map[string]int{}
	addSource := func(keys []string, s FoundSource, job string) int {
		group := names.find(keys[0])
		i, ok := byGroup[group]
		if !ok {
			id := sourceID(group)
			l.Sources = append(l.Sources, LedgerSource{ID: id, Key: group, Kind: s.Kind, Title: s.Title, Locator: strings.TrimSpace(s.Locator),
				Original: id, Boundary: s.Boundary, Access: s.Access, Published: s.Published, Status: s.Status, DOI: normDOI(s.DOI), FoundBy: []string{}})
			i = len(l.Sources) - 1
			byGroup[group] = i
		}
		for _, k := range keys {
			byKey[k] = i
		}
		src := &l.Sources[i]
		if src.DOI == "" {
			src.DOI = normDOI(s.DOI)
		}
		if job != "" && !contains(src.FoundBy, job) {
			src.FoundBy = append(src.FoundBy, job)
		}
		if accessRank[s.Access] > accessRank[src.Access] {
			src.Access = s.Access
		}
		if s.Revision != "" && !contains(src.Revisions, s.Revision) {
			src.Revisions = append(src.Revisions, s.Revision)
		}
		if src.Title == "" {
			src.Title = s.Title
		}
		if src.Kind == "" || src.Kind == "other" {
			src.Kind = s.Kind
		}
		if s.Note != "" && !contains(src.Notes, s.Note) {
			src.Notes = append(src.Notes, s.Note)
		}
		return i
	}
	// primaryOf is the original a source repeats, as the first report that
	// names one says; an observation keeps the one its own report named.
	primaryOf := map[int]string{} // source index -> key of the original it repeats
	var primaries []string        // every original named, in order
	type origin struct {
		evidence, source int    // indexes into l.Evidence and l.Sources
		primary          string // the key of the original its report named
	}
	var origins []origin
	for _, jf := range in.jobs {
		state, attempt, reason := researchJobState(jf)
		l.Jobs = append(l.Jobs, LedgerJob{ID: jf.job.ID, Wave: jf.job.Wave, Role: jf.job.Role, Question: jf.job.Request.Question,
			State: state, Attempt: attempt, Reason: reason})
		f := jf.findings
		if f == nil {
			continue
		}
		local := map[string]int{}       // the researcher's ref -> source index
		revision := map[string]string{} // the researcher's ref -> the revision it read
		primary := map[string]string{}  // the researcher's ref -> the original it repeats
		for _, s := range f.Sources {
			keys := sourceKeys(s)
			i := addSource(keys, s, jf.job.ID)
			local[s.Ref], revision[s.Ref] = i, strings.TrimSpace(s.Revision)
			if p := strings.TrimSpace(s.Primary); p != "" {
				if pk := sourceKey("", p, p); !contains(keys, pk) {
					if _, ok := primaryOf[i]; !ok {
						primaryOf[i] = pk
					}
					primary[s.Ref] = pk
					primaries = append(primaries, pk)
				}
			}
		}
		n := 0
		obsID := map[string]string{}
		recorded := jf.from.FinishedAt.UTC()
		for _, o := range f.Observations {
			n++
			id := evidenceID(jf.job, n)
			obsID[o.Ref] = id
			// An observation is of the revision its source was read at,
			// unless it names its own.
			version := strings.TrimSpace(o.Version)
			if version == "" {
				version = revision[o.Source]
			}
			src, ok := local[o.Source]
			sourceID := ""
			if ok {
				sourceID = l.Sources[src].ID
				origins = append(origins, origin{evidence: len(l.Evidence), source: src, primary: primary[o.Source]})
			}
			l.Evidence = append(l.Evidence, LedgerEvidence{ID: id, Kind: "observation", Source: sourceID, Job: jf.job.ID,
				Attempt: jf.from.ID, Wave: jf.job.Wave, Recorded: recorded, Statement: o.Statement, Locator: o.Locator, Excerpt: o.Excerpt,
				Observed: o.Observed, Version: version, Target: o.Target, Command: o.Command, Conditions: o.Conditions, Limits: o.Limits})
		}
		for _, it := range f.Interpretations {
			n++
			var based []string
			for _, r := range it.Observations {
				based = append(based, obsID[r])
			}
			l.Evidence = append(l.Evidence, LedgerEvidence{ID: evidenceID(jf.job, n), Kind: "interpretation", Job: jf.job.ID,
				Attempt: jf.from.ID, Wave: jf.job.Wave, Recorded: recorded, Statement: it.Statement, Limits: it.Limits, Based: based})
		}
		for _, s := range f.Searches {
			l.Searches = append(l.Searches, LedgerSearch{Job: jf.job.ID, Search: s})
			if s.Outcome != "results" {
				l.Availability[s.Outcome]++
			}
		}
		for _, n := range []struct {
			kind  string
			texts []string
		}{{"limitation", f.Limitations}, {"alternative", f.Alternatives}, {"unresolved", f.Unresolved}} {
			for _, t := range n.texts {
				l.Notes = append(l.Notes, LedgerNote{Job: jf.job.ID, Kind: n.kind, Text: t})
			}
		}
	}
	// An original named only as what another source repeats gets an entry
	// of its own: nobody read it, but it is what the repeats rest on.
	for _, pk := range primaries {
		if _, ok := byKey[pk]; !ok {
			loc := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(pk, "url:"), "doi:"), "loc:")
			addSource([]string{pk}, FoundSource{Kind: "other", Locator: loc, Note: "named as the original of another source; not read itself"}, "")
		}
	}
	for i := range l.Sources {
		l.Sources[i].Original = l.Sources[originalIndex(l.Sources, byKey, primaryOf, i)].ID
	}
	for _, o := range origins {
		e := &l.Evidence[o.evidence]
		e.Original = l.Sources[o.source].Original
		if j, ok := byKey[o.primary]; ok && o.primary != "" {
			e.Original = l.Sources[originalIndex(l.Sources, byKey, primaryOf, j)].ID
		}
	}
	for _, s := range l.Sources {
		l.Availability[s.Access]++
	}
	l.Shared = sharedOriginals(l.Sources, l.Evidence)
	for _, g := range in.earlierGaps {
		if g != nil {
			l.Contradictions = mergeContradictions(l.Contradictions, g.Contradictions)
		}
	}
	if in.gaps != nil {
		l.Gaps = append(l.Gaps, in.gaps.Gaps...)
		l.Contradictions = mergeContradictions(l.Contradictions, in.gaps.Contradictions)
		l.Coverage = append(l.Coverage, in.gaps.Coverage...)
	}
	if s := in.synthesis; s != nil {
		l.Claims = append(l.Claims, s.Claims...)
		for i := range l.Claims {
			l.Claims[i].Independent = independentOriginals(l, l.Claims[i].Supports)
		}
		// The synthesis restates what it explains or answers; what it
		// leaves out stays as the analysis found it.
		l.Contradictions = mergeContradictions(l.Contradictions, s.Contradictions)
		l.Coverage = mergeByID(l.Coverage, s.Coverage, func(c QuestionCoverage) string { return c.Subquestion })
		l.OpenQuestions = append(l.OpenQuestions, s.Open...)
		for _, h := range s.Hypotheses {
			for i := range l.Hypotheses {
				if l.Hypotheses[i].ID == h.ID {
					l.Hypotheses[i].Class, l.Hypotheses[i].Claims = h.Class, h.Claims
				}
			}
		}
	}
	if in.audit != nil && in.auditOf != nil {
		for _, f := range in.audit.Findings {
			l.AuditFindings = append(l.AuditFindings, LedgerAuditFinding{AuditFinding: f, Attempt: in.auditOf.ID, Version: in.audit.ReportSHA256})
		}
	}
	return l
}

// mergeByID returns base with each entry of update in place of the base
// entry of the same id, and update's other entries after it.
func mergeByID[T any](base, update []T, id func(T) string) []T {
	out := append([]T{}, base...)
	at := map[string]int{}
	for i, x := range out {
		at[id(x)] = i
	}
	for _, x := range update {
		if i, ok := at[id(x)]; ok {
			out[i] = x
			continue
		}
		at[id(x)] = len(out)
		out = append(out, x)
	}
	return out
}

// keyGroups groups the keys that name one document: a union of the keys
// each report gives together, each group known by its key seen first.
type keyGroups struct {
	parent map[string]string
	order  map[string]int
}

func newKeyGroups() *keyGroups {
	return &keyGroups{parent: map[string]string{}, order: map[string]int{}}
}

// find is the group of key k; a key never seen is a group of its own.
func (g *keyGroups) find(k string) string {
	if _, ok := g.parent[k]; !ok {
		g.parent[k], g.order[k] = k, len(g.order)
		return k
	}
	root := k
	for g.parent[root] != root {
		root = g.parent[root]
	}
	for k != root {
		next := g.parent[k]
		g.parent[k] = root
		k = next
	}
	return root
}

// join puts keys in one group, known by the earliest of their groups.
func (g *keyGroups) join(keys []string) {
	for _, k := range keys {
		g.find(k)
	}
	for _, k := range keys[1:] {
		a, b := g.find(keys[0]), g.find(k)
		if a == b {
			continue
		}
		if g.order[b] < g.order[a] {
			a, b = b, a
		}
		g.parent[b] = a
	}
}

// mergeContradictions restates contradictions by id under the ledger's
// one rule: a later report adds to what is recorded and never takes it
// away. One it leaves out stays as recorded. One it names again keeps
// every piece of evidence any report gave it and stays significant once
// it was (a report may explain it, not wave it away); its statement,
// status and explanation are the later report's where it gives them.
func mergeContradictions(base, update []Contradiction) []Contradiction {
	out := make([]Contradiction, 0, len(base)+len(update))
	at := map[string]int{}
	for _, x := range append(slices.Clone(base), update...) {
		i, ok := at[x.ID]
		if !ok {
			x.Evidence = slices.Clone(x.Evidence)
			at[x.ID] = len(out)
			out = append(out, x)
			continue
		}
		was := &out[i]
		if strings.TrimSpace(x.Statement) != "" {
			was.Statement = x.Statement
		}
		for _, e := range x.Evidence {
			if !contains(was.Evidence, e) {
				was.Evidence = append(was.Evidence, e)
			}
		}
		if x.Status != "" {
			was.Status, was.Explanation = x.Status, x.Explanation
		}
		was.Significant = was.Significant || x.Significant
	}
	return out
}

// sourceKeys are the keys a found source is known by: its key, and for a
// source with a DOI the key of its locator too, so a report that gives the
// same document without the DOI finds it.
func sourceKeys(s FoundSource) []string {
	keys := []string{sourceKey(s.Kind, s.Locator, s.DOI)}
	if loc := sourceKey(s.Kind, s.Locator, ""); loc != keys[0] && strings.TrimSpace(s.Locator) != "" {
		keys = append(keys, loc)
	}
	return keys
}

// originalIndex follows a source's "repeats" links to the original, and
// stops at a loop.
func originalIndex(srcs []LedgerSource, byKey map[string]int, primaryOf map[int]string, i int) int {
	seen := map[int]bool{}
	for !seen[i] {
		seen[i] = true
		pk, ok := primaryOf[i]
		if !ok {
			return i
		}
		j, ok := byKey[pk]
		if !ok {
			return i
		}
		i = j
	}
	return i
}

// sharedOriginals lists the originals that more than one source repeats or
// more than one job relies on: through a source's own original, or through
// the original an observation's report named.
func sharedOriginals(srcs []LedgerSource, ev []LedgerEvidence) []SharedOriginal {
	byOrig := map[string]*SharedOriginal{}
	var order []string
	add := func(original, source string, jobs ...string) {
		o, ok := byOrig[original]
		if !ok {
			o = &SharedOriginal{Original: original, Sources: []string{}, Jobs: []string{}}
			byOrig[original] = o
			order = append(order, original)
		}
		if !contains(o.Sources, source) {
			o.Sources = append(o.Sources, source)
		}
		for _, j := range jobs {
			if !contains(o.Jobs, j) {
				o.Jobs = append(o.Jobs, j)
			}
		}
	}
	for _, s := range srcs {
		add(s.Original, s.ID, s.FoundBy...)
	}
	for _, e := range ev {
		if e.Original != "" && e.Source != "" {
			add(e.Original, e.Source, e.Job)
		}
	}
	out := []SharedOriginal{}
	for _, id := range order {
		if o := byOrig[id]; len(o.Sources) > 1 || len(o.Jobs) > 1 {
			out = append(out, *o)
		}
	}
	return out
}

// independentOriginals counts the distinct originals behind evidence: a
// fact repeated by several agents or sources that all rest on one original
// counts once.
func independentOriginals(l Ledger, ids []string) int {
	ev := map[string]LedgerEvidence{}
	for _, e := range l.Evidence {
		ev[e.ID] = e
	}
	orig := map[string]string{}
	for _, s := range l.Sources {
		orig[s.ID] = s.Original
	}
	seen := map[string]bool{}
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		e, ok := ev[id]
		if !ok || depth > 8 {
			return
		}
		if e.Kind == "interpretation" {
			for _, b := range e.Based {
				walk(b, depth+1)
			}
			return
		}
		if e.Original != "" {
			seen[e.Original] = true
		} else if o := orig[e.Source]; o != "" {
			seen[o] = true
		}
	}
	for _, id := range ids {
		walk(id, 0)
	}
	return len(seen)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// jobDedupeKey is a job's content in one form: the same role, question,
// scope, sources and targets, with the same stated change, is the same job.
// Case counts only where it can name another thing: in a path, and in a
// URL past its host.
func jobDedupeKey(r JobRequest) string {
	norm := func(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }
	var srcs, targets []string
	for _, s := range r.Sources {
		srcs = append(srcs, jobSourceKey(s, norm))
	}
	for _, s := range r.Targets {
		targets = append(targets, norm(s))
	}
	sort.Strings(srcs)
	sort.Strings(targets)
	sum := sha256.Sum256([]byte(strings.Join([]string{r.Role, norm(r.Question), norm(r.Scope), strings.Join(srcs, "\x1f"),
		strings.Join(targets, "\x1f"), fmt.Sprint(r.Active), norm(r.Changed)}, "\x1e")))
	return hex.EncodeToString(sum[:16])
}

// jobSourceKey is a job's source in one form: a URL with its scheme and
// host in lower case and the rest kept; a path (one with a separator, from
// home, or a file name with an extension) cleaned with its case kept;
// anything else (a word such as "web") by norm.
func jobSourceKey(s string, norm func(string) string) string {
	t := strings.TrimSpace(s)
	if u, err := url.Parse(t); err == nil && u.Scheme != "" && u.Host != "" {
		u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
		return u.String()
	}
	fileName := !strings.ContainsAny(t, " \t") && len(filepath.Ext(t)) > 1
	if strings.ContainsAny(t, "/\\") || strings.HasPrefix(t, "~") || fileName {
		return filepath.Clean(t)
	}
	return norm(t)
}

// --- report checks ----------------------------------------------------------

// checkJobRequest checks one job the lead or the analyst asks for. A
// targeted job must say what triggered it, why it matters and what would
// resolve it; a first-wave job names its sources only by where to look
// (sourceLocator); a runtime job may only reach the machines the user
// named, and changes their state only when the user authorized changes
// there (hostsNamed).
func checkJobRequest(j JobRequest, targeted bool, spec *ResearchSpec, evidence map[string]bool) error {
	if !isResearcherRole(j.Role) {
		return fmt.Errorf("role %q is not one of %s", j.Role, strings.Join(researcherRoles, ", "))
	}
	if strings.TrimSpace(j.Question) == "" {
		return fmt.Errorf("it has no question")
	}
	if len(j.Sources) == 0 {
		return fmt.Errorf("it names no sources it may use")
	}
	if targeted {
		for name, v := range map[string]string{"trigger": j.Trigger, "why": j.Why, "resolves": j.Resolves} {
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("a targeted job needs %q: the evidence that triggered it, why it matters and what would resolve it", name)
			}
		}
		for _, id := range j.Inputs {
			if !evidence[id] {
				return fmt.Errorf("input %s is not in the evidence", id)
			}
		}
	} else {
		if len(j.Inputs) > 0 {
			return fmt.Errorf("a job of the first wave gets no earlier findings")
		}
		for _, src := range j.Sources {
			if !sourceLocator(src, spec) {
				return fmt.Errorf("its source %q is no locator: a first-wave source is one token without spaces that says where to look (web, repository, https://…, /path, 10.1000/x, dut1, ABC-123) or a source the user named, written as given, never a search phrase or a statement, so the first wave explores independently", src)
			}
		}
	}
	if j.Role != ResearchRuntime && (len(j.Targets) > 0 || j.Active) {
		return fmt.Errorf("only a runtime job has targets")
	}
	if j.Role == ResearchRuntime {
		if len(j.Targets) == 0 {
			return fmt.Errorf("a runtime job names its targets")
		}
		for _, t := range j.Targets {
			if !containsFold(spec.Hosts, t) {
				return fmt.Errorf("target %q is not a machine or device the user named (%s)", t, orNoneList(spec.Hosts))
			}
		}
		if j.Active && strings.TrimSpace(spec.AllowChanges) == "" {
			return fmt.Errorf("it changes the state of %s, and the user authorized no changes: research is read only", strings.Join(j.Targets, ", "))
		}
		if named := hostsNamed(spec.AllowChanges, spec.Hosts); j.Active && len(named) > 0 {
			for _, t := range j.Targets {
				if !containsFold(named, t) {
					return fmt.Errorf("it changes the state of %s, and the user authorized changes only on %s", t, strings.Join(named, ", "))
				}
			}
		}
	}
	return nil
}

// hostsNamed are the hosts of hosts that an authorization names, each as
// a name of its own ("dut10" and "dut1.lan" do not name dut1), compared
// without case. An authorization that names some of the user's hosts
// covers only those; one that names none covers every host the user named.
func hostsNamed(allow string, hosts []string) []string {
	var out []string
	for _, h := range hosts {
		name := strings.TrimSpace(h)
		if name == "" {
			continue
		}
		// Before it no letter, digit, _, -, . or :; after it none but a
		// closing . or : that no letter or digit follows.
		re := regexp.MustCompile(`(?i)(?:^|[^\pL\pN_.:-])` + regexp.QuoteMeta(name) + `(?:$|[^\pL\pN_.:-]|[.:]+(?:$|[^\pL\pN]))`)
		if re.MatchString(allow) {
			out = append(out, h)
		}
	}
	return out
}

// sourceLocator reports whether s names only where to look: a URL, a path,
// a DOI, a host or an identifier, with no words of a search phrase or a
// statement in it, in plain text or encoded in a URL's path or query. A
// source the user named counts as given, and a path under one by what it
// adds.
func sourceLocator(s string, spec *ResearchSpec) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if spec != nil {
		named := append(slices.Concat(spec.Paths, spec.URLs, spec.Tickets, spec.Hosts), spec.Directory)
		for _, r := range spec.Repos {
			named = append(named, r.Path)
		}
		for _, n := range named {
			if n = strings.TrimRight(strings.TrimSpace(n), "/"); n == "" {
				continue
			}
			if s == n {
				return true
			}
			if rest, ok := strings.CutPrefix(s, n+"/"); ok {
				s = rest
				break
			}
		}
	}
	parts := []string{s}
	if u, err := url.Parse(s); err == nil && u.Scheme != "" {
		parts = append(parts, u.Path, u.Fragment)
		for k, vs := range u.Query() {
			parts = append(append(parts, k), vs...)
		}
	} else if p, err := url.PathUnescape(s); err == nil {
		parts = append(parts, p)
	}
	for _, p := range parts {
		if strings.IndexFunc(p, unicode.IsSpace) >= 0 {
			return false
		}
	}
	return true
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(s)) {
			return true
		}
	}
	return false
}

func orNoneList(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}

// checkFindings checks a researcher's report: every observation rests on a
// source the researcher could read, code evidence names its revision, and
// runtime evidence names its target, time, version and command.
func checkFindings(r FindingsReport, job *ResearchJob) error {
	refs := map[string]FoundSource{}
	for i, s := range r.Sources {
		switch {
		case strings.TrimSpace(s.Ref) == "" || refs[s.Ref].Ref != "":
			return fmt.Errorf("source %d: missing or repeated ref %q", i+1, s.Ref)
		case !sourceKinds[s.Kind]:
			return fmt.Errorf("source %s: kind %q is unknown", s.Ref, s.Kind)
		case strings.TrimSpace(s.Locator) == "":
			return fmt.Errorf("source %s has no locator", s.Ref)
		case s.Boundary != "internal" && s.Boundary != "external":
			return fmt.Errorf("source %s: boundary %q is neither internal nor external", s.Ref, s.Boundary)
		case !sourceAccess[s.Access]:
			return fmt.Errorf("source %s: access %q is not read, unavailable, denied or not_configured", s.Ref, s.Access)
		}
		refs[s.Ref] = s
	}
	obs := map[string]bool{}
	for i, o := range r.Observations {
		s, ok := refs[o.Source]
		switch {
		case strings.TrimSpace(o.Ref) == "" || obs[o.Ref]:
			return fmt.Errorf("observation %d: missing or repeated ref %q", i+1, o.Ref)
		case !ok:
			return fmt.Errorf("observation %s: source %q is not in the sources", o.Ref, o.Source)
		case s.Access != "read":
			return fmt.Errorf("observation %s rests on source %s, which was not read (%s)", o.Ref, s.Ref, s.Access)
		case strings.TrimSpace(o.Statement) == "":
			return fmt.Errorf("observation %s has no statement", o.Ref)
		}
		if (s.Kind == "repo" || s.Kind == "commit") && s.Revision == "" && o.Version == "" {
			return fmt.Errorf("observation %s is from %s without a revision: name the commit it holds for", o.Ref, s.Locator)
		}
		if s.Kind == "host" {
			if o.Target == "" || o.Version == "" || o.Command == "" || o.Observed == "" {
				return fmt.Errorf("runtime observation %s needs its target, time, software version and command", o.Ref)
			}
			if _, err := time.Parse(time.RFC3339, o.Observed); err != nil {
				return fmt.Errorf("runtime observation %s: time %q is not RFC 3339", o.Ref, o.Observed)
			}
			if job != nil && job.Role == ResearchRuntime && !containsFold(job.Request.Targets, o.Target) {
				return fmt.Errorf("runtime observation %s is from %s, which is not a target of its job", o.Ref, o.Target)
			}
		}
		obs[o.Ref] = true
	}
	for i, it := range r.Interpretations {
		if strings.TrimSpace(it.Statement) == "" || len(it.Observations) == 0 {
			return fmt.Errorf("interpretation %d has no statement or no observations", i+1)
		}
		for _, ref := range it.Observations {
			if !obs[ref] {
				return fmt.Errorf("interpretation %d rests on %q, which is not an observation of this report", i+1, ref)
			}
		}
	}
	for i, s := range r.Searches {
		if !searchOutcomes[s.Outcome] {
			return fmt.Errorf("search %d: outcome %q is not results, no_results, unavailable, denied or not_configured", i+1, s.Outcome)
		}
	}
	return nil
}

// checkReach refuses evidence of a machine the research may not reach:
// whatever the job's role, an observation of a host source, or one that
// names a target, must be of a machine the user named (--hosts).
func checkReach(r FindingsReport, spec *ResearchSpec) error {
	var hosts []string
	if spec != nil {
		hosts = spec.Hosts
	}
	kinds := map[string]string{}
	for _, s := range r.Sources {
		kinds[s.Ref] = s.Kind
	}
	for _, o := range r.Observations {
		target := strings.TrimSpace(o.Target)
		switch {
		case kinds[o.Source] == "host" && target == "":
			return fmt.Errorf("observation %s is of a machine but names no target", o.Ref)
		case target != "" && !containsFold(hosts, target):
			return fmt.Errorf("observation %s is of %s, which the research may not reach: it reaches only the machines named (%s)", o.Ref, target, orNoneList(hosts))
		}
	}
	return nil
}

// checkGaps checks the analyst's report against the evidence.
func checkGaps(r GapsReport, l Ledger, spec *ResearchSpec) error {
	ev := evidenceSet(l)
	for i, g := range r.Gaps {
		if !gapKinds[g.Kind] || strings.TrimSpace(g.Statement) == "" {
			return fmt.Errorf("gap %d: kind %q unknown or no statement", i+1, g.Kind)
		}
		if err := knownEvidence(ev, g.Evidence); err != nil {
			return fmt.Errorf("gap %s: %w", g.ID, err)
		}
		if g.Proposal != nil {
			if err := checkJobRequest(*g.Proposal, true, spec, ev); err != nil {
				return fmt.Errorf("gap %s: its proposed job: %w", g.ID, err)
			}
		}
	}
	if err := contradictionIDs(r.Contradictions); err != nil {
		return err
	}
	for _, x := range r.Contradictions {
		if x.Status != "unresolved" && x.Status != "explained" {
			return fmt.Errorf("contradiction %s: status %q is neither unresolved nor explained", x.ID, x.Status)
		}
		if err := knownEvidence(ev, x.Evidence); err != nil {
			return fmt.Errorf("contradiction %s: %w", x.ID, err)
		}
	}
	return checkCoverage(r.Coverage, l, false)
}

// contradictionIDs checks that every contradiction has an id of its own:
// the ledger merges them by id, and the answer names them by it.
func contradictionIDs(xs []Contradiction) error {
	seen := map[string]bool{}
	for i, x := range xs {
		if strings.TrimSpace(x.ID) == "" || seen[x.ID] {
			return fmt.Errorf("contradiction %d: missing or repeated id %q", i+1, x.ID)
		}
		seen[x.ID] = true
	}
	return nil
}

func evidenceSet(l Ledger) map[string]bool {
	ev := map[string]bool{}
	for _, e := range l.Evidence {
		ev[e.ID] = true
	}
	return ev
}

func knownEvidence(ev map[string]bool, ids []string) error {
	for _, id := range ids {
		if !ev[id] {
			return fmt.Errorf("evidence %s is not in the ledger", id)
		}
	}
	return nil
}

// checkCoverage checks the coverage of the subquestions; all says every
// mandatory one must be there.
func checkCoverage(cov []QuestionCoverage, l Ledger, all bool) error {
	sub := map[string]Subquestion{}
	for _, q := range l.Question.Subquestions {
		sub[q.ID] = q
	}
	seen := map[string]bool{}
	for _, c := range cov {
		if _, ok := sub[c.Subquestion]; !ok {
			return fmt.Errorf("coverage names %q, which is not a subquestion of the plan", c.Subquestion)
		}
		if !coverageStates[c.Status] {
			return fmt.Errorf("coverage of %s: status %q is not answered, partial or unanswered", c.Subquestion, c.Status)
		}
		seen[c.Subquestion] = true
	}
	if all {
		for _, q := range l.Question.Subquestions {
			if q.Mandatory && !seen[q.ID] {
				return fmt.Errorf("mandatory subquestion %s has no coverage", q.ID)
			}
		}
	}
	return nil
}

// checkSynthesis checks the synthesis against the evidence: every claim has
// a class and rests on evidence that exists; a confirmed claim rests on at
// least one direct observation; the coverage cites only claims the answer
// makes that serve that subquestion (when a claim names the ones it
// serves), an answered subquestion a confirmed or likely one; answered needs
// every mandatory subquestion answered, and answered or partial at least
// one confirmed or likely claim.
func checkSynthesis(r SynthesisReport, l Ledger) error {
	switch r.Outcome {
	case OutcomeAnswered, OutcomePartial, OutcomeInconclusive:
	default:
		return fmt.Errorf("outcome %q is not answered, partial or inconclusive", r.Outcome)
	}
	ev := map[string]LedgerEvidence{}
	for _, e := range l.Evidence {
		ev[e.ID] = e
	}
	set := evidenceSet(l)
	ids := map[string]bool{}
	for i, c := range r.Claims {
		switch {
		case strings.TrimSpace(c.ID) == "" || ids[c.ID]:
			return fmt.Errorf("claim %d: missing or repeated id %q", i+1, c.ID)
		case strings.TrimSpace(c.Statement) == "":
			return fmt.Errorf("claim %s has no statement", c.ID)
		case !claimClasses[c.Class]:
			return fmt.Errorf("claim %s: class %q is not confirmed, likely, hypothesis, contradicted or unknown", c.ID, c.Class)
		case strings.TrimSpace(c.Basis) == "":
			return fmt.Errorf("claim %s has no basis: say how strong and how limited its evidence is", c.ID)
		}
		ids[c.ID] = true
		if err := knownEvidence(set, append(append([]string{}, c.Supports...), c.Contradicts...)); err != nil {
			return fmt.Errorf("claim %s: %w", c.ID, err)
		}
		switch c.Class {
		case ClassConfirmed, ClassLikely:
			if len(c.Supports) == 0 {
				return fmt.Errorf("claim %s is %s without supporting evidence", c.ID, c.Class)
			}
		case ClassContradicted:
			if len(c.Contradicts) == 0 {
				return fmt.Errorf("claim %s is contradicted without contradicting evidence", c.ID)
			}
		}
		if c.Class == ClassConfirmed {
			direct := false
			for _, id := range c.Supports {
				direct = direct || ev[id].Kind == "observation"
			}
			if !direct {
				return fmt.Errorf("claim %s is confirmed by interpretations only: it needs a direct observation", c.ID)
			}
		}
	}
	for _, h := range r.Hypotheses {
		if !claimClasses[h.Class] {
			return fmt.Errorf("hypothesis %s: class %q is not a claim class", h.ID, h.Class)
		}
	}
	if err := contradictionIDs(r.Contradictions); err != nil {
		return err
	}
	listed := map[string]bool{}
	for _, x := range r.Contradictions {
		if x.Status != "unresolved" && x.Status != "explained" {
			return fmt.Errorf("contradiction %s: status %q is neither unresolved nor explained", x.ID, x.Status)
		}
		if x.Status == "explained" && strings.TrimSpace(x.Explanation) == "" {
			return fmt.Errorf("contradiction %s is explained without an explanation", x.ID)
		}
		if err := knownEvidence(set, x.Evidence); err != nil {
			return fmt.Errorf("contradiction %s: %w", x.ID, err)
		}
		listed[x.ID] = true
	}
	var left []string
	for _, x := range l.Contradictions {
		if x.Significant && !listed[x.ID] {
			left = append(left, x.ID)
		}
	}
	if len(left) > 0 {
		return fmt.Errorf("the evidence records significant contradictions %s, which the synthesis leaves out: list each under its id, explained with its explanation or unresolved", strings.Join(left, ", "))
	}
	if err := checkCoverage(r.Coverage, l, true); err != nil {
		return err
	}
	strong := map[string]bool{}
	serves := map[string][]string{}
	for _, c := range r.Claims {
		strong[c.ID] = c.Class == ClassConfirmed || c.Class == ClassLikely
		serves[c.ID] = c.Subquestions
	}
	for _, cv := range r.Coverage {
		supported := false
		for _, id := range cv.Claims {
			if !ids[id] {
				return fmt.Errorf("coverage of %s names claim %s, which the answer does not make", cv.Subquestion, id)
			}
			// A claim that names the subquestions it serves covers only those.
			if qs := serves[id]; len(qs) > 0 && !slices.Contains(qs, cv.Subquestion) {
				return fmt.Errorf("coverage of %s names claim %s, which serves %s: a subquestion is covered only by claims that serve it", cv.Subquestion, id, strings.Join(qs, ", "))
			}
			supported = supported || strong[id]
		}
		switch {
		case cv.Status == "answered" && !supported:
			return fmt.Errorf("coverage of %s is answered without a confirmed or likely claim", cv.Subquestion)
		case cv.Status == "partial" && len(cv.Claims) == 0:
			return fmt.Errorf("coverage of %s is partial without a claim", cv.Subquestion)
		}
	}
	if r.Outcome == OutcomeAnswered || r.Outcome == OutcomePartial {
		supported := false
		for _, ok := range strong {
			supported = supported || ok
		}
		if !supported {
			return fmt.Errorf("the outcome is %s without a confirmed or likely claim; with no supported claim it is inconclusive", r.Outcome)
		}
	}
	if r.Outcome == OutcomeAnswered {
		for _, c := range r.Coverage {
			if mandatory(l, c.Subquestion) && c.Status != "answered" {
				return fmt.Errorf("the outcome is answered but mandatory subquestion %s is %s", c.Subquestion, c.Status)
			}
		}
	}
	return nil
}

// contradictionsNamed checks that the answer names every significant
// contradiction by its id, as a word of its own, so the delivered answer
// documents each one the audit reads. xs are the ledger's contradictions
// with the synthesis merged in: a synthesis that calls a significant one
// insignificant does not make it so.
func contradictionsNamed(body []byte, xs []Contradiction) error {
	var missing []string
	for _, x := range xs {
		if !x.Significant {
			continue
		}
		if !regexp.MustCompile(`(^|[^\pL\pN_])` + regexp.QuoteMeta(x.ID) + `($|[^\pL\pN_])`).Match(body) {
			missing = append(missing, x.ID)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the answer does not name significant contradictions %s: document each under its id in its contradictions section", strings.Join(missing, ", "))
	}
	return nil
}

var (
	evidenceCited = regexp.MustCompile(`(?:^|[^\pL\pN_.-])(E\d+\.\d+)\b`)
	// evidenceInBrackets is the form the synthesizer is asked for: what
	// looks like an id elsewhere in the text may be something else.
	evidenceInBrackets = regexp.MustCompile(`\[E\d+\.\d+(?:[ ,;]+E\d+\.\d+)*\]`)
	answerSection      = regexp.MustCompile(`^ {0,3}##[ \t]+\S`)
	codeFence          = regexp.MustCompile("^ {0,3}(```|~~~)")
)

// citationsResolve checks the citations of an answer, whatever its
// language: every evidence id in brackets is one of the ledger, and each
// of the ledger's ids named before the last section, the references, is
// named there too.
func citationsResolve(body []byte, l Ledger) error {
	known := map[string]bool{}
	for _, e := range l.Evidence {
		known[e.ID] = true
	}
	lines, refs, fence := strings.Split(string(body), "\n"), -1, ""
	for i, line := range lines {
		if m := codeFence.FindStringSubmatch(line); m != nil {
			switch fence {
			case "":
				fence = m[1]
			case m[1]:
				fence = ""
			}
		} else if fence == "" && answerSection.MatchString(line) {
			refs = i
		}
	}
	// cited are the evidence ids in text, those of the ledger or not.
	cited := func(text string) []string {
		var ids []string
		for _, m := range evidenceCited.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(ids, m[1]) {
				ids = append(ids, m[1])
			}
		}
		return ids
	}
	var unknown, unlisted []string
	for _, group := range evidenceInBrackets.FindAllString(string(body), -1) {
		for _, id := range cited(group) {
			if !known[id] && !slices.Contains(unknown, id) {
				unknown = append(unknown, id)
			}
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("the answer cites %s, which the evidence does not have", strings.Join(unknown, ", "))
	}
	var listed []string
	if refs < 0 {
		refs = len(lines)
	} else {
		listed = cited(strings.Join(lines[refs:], "\n"))
	}
	for _, id := range cited(strings.Join(lines[:refs], "\n")) {
		if known[id] && !slices.Contains(listed, id) {
			unlisted = append(unlisted, id)
		}
	}
	if len(unlisted) > 0 {
		return fmt.Errorf("the answer cites %s, which its last section (the last level-two heading), the references, does not list", strings.Join(unlisted, ", "))
	}
	return nil
}

func mandatory(l Ledger, id string) bool {
	for _, q := range l.Question.Subquestions {
		if q.ID == id {
			return q.Mandatory
		}
	}
	return false
}

// checkAudit checks an audit against the version it was given: it names
// that version's hash, every claim that cites evidence (whatever its
// class: a contradicted claim rests on what contradicts it) was checked
// or has a finding, it checked only claims the answer makes and reopened
// only sources and evidence of the ledger, and a pass has no significant
// finding, verified every such claim (auditVerified) and checked every
// other claim of the answer. A pass of an answer without such a claim
// holds here too, and verified nothing (ResearchAudit.nothingVerified).
func checkAudit(r AuditReport, version string, claims []Claim, l Ledger) error {
	if r.ReportSHA256 != version {
		return fmt.Errorf("it audited version %q, not the version it was given (%s)", r.ReportSHA256, version)
	}
	if r.Status == "done" && r.Verdict != AuditPass && r.Verdict != AuditFail {
		return fmt.Errorf("verdict %q is neither pass nor fail", r.Verdict)
	}
	known := map[string]bool{"report": true}
	for _, c := range claims {
		known[c.ID] = true
	}
	found := map[string]bool{}
	for _, f := range r.Findings {
		switch {
		case !known[f.Claim]:
			return fmt.Errorf("finding %s names claim %q, which the answer does not have", f.ID, f.Claim)
		case !auditProblems[f.Problem]:
			return fmt.Errorf("finding %s: problem %q is unknown", f.ID, f.Problem)
		case f.Fix != "synthesis" && f.Fix != "research":
			return fmt.Errorf("finding %s: fix %q is neither synthesis nor research", f.ID, f.Fix)
		case f.Significant && r.Verdict == AuditPass:
			return fmt.Errorf("the verdict is pass with significant finding %s", f.ID)
		}
		found[f.Claim] = true
	}
	checked := map[string]bool{}
	for _, id := range r.Checked {
		if !known[id] {
			return fmt.Errorf("it checked claim %q, which the answer does not have", id)
		}
		checked[id] = true
	}
	inLedger := map[string]bool{}
	for _, s := range l.Sources {
		inLedger[s.ID] = true
	}
	for _, e := range l.Evidence {
		inLedger[e.ID] = true
	}
	reopened := map[string]bool{}
	for _, id := range r.Reopened {
		if !inLedger[id] {
			return fmt.Errorf("it reopened %q, which is no source or evidence of the ledger", id)
		}
		reopened[id] = true
	}
	if r.Status != "done" {
		return nil
	}
	var missing, unchecked, unopened []string
	for _, c := range claims {
		if len(citedEvidence(c)) == 0 {
			// Nothing to reopen, yet a pass reads it too: an unknown or a
			// hypothesis the answer words as a fact is a finding.
			if r.Verdict == AuditPass && !checked[c.ID] {
				unchecked = append(unchecked, c.ID)
			}
			continue
		}
		if !checked[c.ID] && !found[c.ID] {
			missing = append(missing, c.ID)
		}
		if r.Verdict != AuditPass {
			continue
		}
		switch {
		case !checked[c.ID]:
			unchecked = append(unchecked, c.ID)
		case !reopensEach(reopened, l, c):
			unopened = append(unopened, c.ID)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("it did not check claims %s", strings.Join(missing, ", "))
	}
	if len(unchecked) > 0 {
		return fmt.Errorf("the verdict is pass, yet it did not check claims %s itself: a pass checks every claim of the answer, one that cites no evidence too, and verifies every claim that cites evidence", strings.Join(unchecked, ", "))
	}
	if len(unopened) > 0 {
		return fmt.Errorf("the verdict is pass, yet for claims %s it did not reopen the support of each piece of evidence they rest on: for every one, open the observation (for an interpretation, one under it) or its source; an interpretation alone, what contradicts a claim, or evidence it does not rest on does not verify it", strings.Join(unopened, ", "))
	}
	return nil
}

// auditVerified reports whether an audit verified claim c: it checked the
// claim itself and, for every piece of evidence the claim rests on,
// reopened that observation (or one under the interpretation it cites) or
// its source or original (reopensEach). Reopening only an interpretation,
// what contradicts the claim, or evidence it does not rest on verifies
// nothing.
func auditVerified(r AuditReport, c Claim, l Ledger) bool {
	if !slices.Contains(r.Checked, c.ID) {
		return false
	}
	reopened := map[string]bool{}
	for _, id := range r.Reopened {
		reopened[id] = true
	}
	return reopensEach(reopened, l, c)
}

// reopensEach reports whether reopened holds a ground (claimGrounds) of
// every piece of evidence c rests on (claimBasis): a claim that joins two
// observations is verified only when what each of them rests on was
// reopened.
func reopensEach(reopened map[string]bool, l Ledger, c Claim) bool {
	basis := claimBasis(c)
	if len(basis.Supports) == 0 {
		return false
	}
	for _, id := range basis.Supports {
		if !reopensAny(reopened, claimGrounds(l, Claim{ID: c.ID, Supports: []string{id}})) {
			return false
		}
	}
	return true
}

// claimBasis is the claim reduced to the evidence its class rests on: a
// contradicted claim on what contradicts it, any other on what supports
// it. A claim of another class that cites only counterevidence (a
// hypothesis, say) rests on that.
func claimBasis(c Claim) Claim {
	basis := Claim{ID: c.ID, Class: c.Class}
	switch {
	case c.Class == ClassContradicted, len(c.Supports) == 0 && c.Class != ClassConfirmed && c.Class != ClassLikely:
		basis.Supports = c.Contradicts
	default:
		basis.Supports = c.Supports
	}
	return basis
}

// claimGrounds are the ledger ids a claim rests on: the observations it
// cites (supporting or contradicting) and those under an interpretation it
// cites, and the sources of those observations with the originals they
// repeat. An interpretation is a researcher's reading, not a ground of its
// own.
func claimGrounds(l Ledger, c Claim) map[string]bool {
	ev := map[string]LedgerEvidence{}
	for _, e := range l.Evidence {
		ev[e.ID] = e
	}
	orig := map[string]string{}
	for _, s := range l.Sources {
		orig[s.ID] = s.Original
	}
	out, seen := map[string]bool{}, map[string]bool{}
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		if seen[id] || depth > 8 {
			return
		}
		seen[id] = true
		e, ok := ev[id]
		if !ok {
			return
		}
		if e.Kind != "interpretation" {
			out[id] = true
		}
		for _, b := range e.Based {
			walk(b, depth+1)
		}
		if e.Source != "" {
			out[e.Source] = true
		}
		switch {
		case e.Original != "": // the original its own report named
			out[e.Original] = true
		case orig[e.Source] != "":
			out[orig[e.Source]] = true
		}
	}
	for _, id := range citedEvidence(c) {
		walk(id, 0)
	}
	return out
}

// citedEvidence is the evidence a claim cites: what supports it and what
// contradicts it.
func citedEvidence(c Claim) []string {
	return append(slices.Clone(c.Supports), c.Contradicts...)
}

func reopensAny(reopened, grounds map[string]bool) bool {
	for id := range grounds {
		if reopened[id] {
			return true
		}
	}
	return false
}
