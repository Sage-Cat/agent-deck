package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
	"github.com/asheshgoplani/agent-deck/internal/workflow/testdata/reviewfixture"
)

func depthCLI(t *testing.T, home string, args ...string) string {
	t.Helper()
	out, stderr, rc := runAgentDeck(t, home, append([]string{"workflow"}, args...)...)
	if rc != 0 {
		t.Fatalf("%v: exit %d: %s%s", args, rc, out, stderr)
	}
	return out
}

func depthObject(t *testing.T, s string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(s), &obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func depthList(t *testing.T, home string, args ...string) []map[string]any {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal([]byte(depthCLI(t, home, args...)), &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func depthCLIStore(t *testing.T, home string) (*sql.DB, string) {
	t.Helper()
	depthCLI(t, home, "list", "--json")
	var paths []string
	err := filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "state.db" {
			paths = append(paths, path)
		}
		return err
	})
	if err != nil || len(paths) != 1 {
		t.Fatalf("temporary profile stores: %v (%v)", paths, err)
	}
	db, err := sql.Open("sqlite", paths[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, filepath.Join(filepath.Dir(paths[0]), "workflows")
}

// Compare every old field recursively, allowing a producer to add fields.
// The two variable parts of an isolated run are its location and time.
func depthSubset(t *testing.T, path string, want, got any) {
	t.Helper()
	switch expected := want.(type) {
	case map[string]any:
		actual, ok := got.(map[string]any)
		if !ok {
			t.Errorf("%s = %T, want object", path, got)
			return
		}
		for k, v := range expected {
			x, ok := actual[k]
			if !ok {
				t.Errorf("%s missing %s", path, k)
				continue
			}
			depthSubset(t, path+"."+k, v, x)
		}
	case []any:
		actual, ok := got.([]any)
		if !ok || len(actual) != len(expected) {
			t.Errorf("%s array differs: %v", path, got)
			return
		}
		for i, v := range expected {
			depthSubset(t, fmt.Sprintf("%s[%d]", path, i), v, actual[i])
		}
	default:
		if !reflect.DeepEqual(expected, got) {
			t.Errorf("%s = %v, want %v", path, got, expected)
		}
	}
}

func portableDepthJSON(t *testing.T, obj any, replace *strings.Replacer) any {
	t.Helper()
	switch v := obj.(type) {
	case string:
		if ts, err := time.Parse(time.RFC3339Nano, v); err == nil && !ts.IsZero() {
			return "<timestamp>"
		}
		return replace.Replace(v)
	case map[string]any:
		for k, x := range v {
			if k == "detail" {
				s, ok := x.(string)
				if !ok {
					t.Fatalf("event detail changed from JSON string to %T", x)
				}
				var d map[string]any
				if err := json.Unmarshal([]byte(s), &d); err != nil {
					t.Fatal(err)
				}
				x = d
			}
			v[k] = portableDepthJSON(t, x, replace)
		}
	case []any:
		for i, x := range v {
			v[i] = portableDepthJSON(t, x, replace)
		}
	}
	return obj
}

func reviewOutputs(t *testing.T, home, id string, created map[string]any) map[string]any {
	t.Helper()
	rows := depthList(t, home, "list", "--json")
	var row map[string]any
	for _, r := range rows {
		if r["id"] == id {
			row = r
		}
	}
	dir := t.TempDir()
	depthCLI(t, home, "report", id, "--out", dir)
	b, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"create": created, "list": row, "status": depthObject(t, depthCLI(t, home, "status", id, "--json")), "report": depthObject(t, string(b))}
}

func TestWorkflowReviewDepthChangeOutputs(t *testing.T) {
	for _, tc := range []struct {
		name, kind, depth, want string
		flag                    bool
	}{
		{"default", "review", "", "regular", false}, {"empty", "review", "", "regular", true}, {"blank", "review", "   ", "regular", true},
		{"regular", "review", " REGULAR ", "regular", true},
		{"deep", "review", "deep", "deep", true}, {"spaces", "review", " DeEp ", "deep", true}, {"case", "review", "Deep", "deep", true},
		{"alias", "review-deep", "", "deep", false}, {"alias-empty", "review-deep", "", "deep", true}, {"alias-agrees", "review-deep", " DEEP ", "deep", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, repo := t.TempDir(), creationRepo(t)
			_, root := depthCLIStore(t, home)
			args := []string{"create", "--no-driver", "--json", "--goal", "Inspect the change", "--repo", repo, "--kind", tc.kind}
			if tc.flag {
				args = append(args, "--depth", tc.depth)
			}
			created := depthObject(t, depthCLI(t, home, args...))
			id, _ := created["id"].(string)
			if id == "" {
				t.Fatal("create returned no id")
			}
			head := strings.TrimSpace(creationGit(t, repo, "rev-parse", "HEAD"))
			outputs := reviewOutputs(t, home, id, created)
			actual := portableDepthJSON(t, outputs, strings.NewReplacer(root, "<root>", repo, "<repo>", id, "<id>", head, "<head>")).(map[string]any)
			b, err := os.ReadFile(filepath.Join("testdata", "review-depth", tc.want+".json"))
			if err != nil {
				t.Fatal(err)
			}
			want := depthObject(t, string(b))
			for _, name := range []string{"create", "status", "list", "report"} {
				old := want[name].(map[string]any)
				old["kind"], old["depth"] = "review", tc.want
			}
			events := want["report"].(map[string]any)["events"].([]any)
			detail := events[0].(map[string]any)["detail"].(map[string]any)
			detail["kind"], detail["depth"] = "review", tc.want
			depthSubset(t, "workflow", want, actual)
			// Paths and the lead's title may hold the word too: ask for the
			// depth by name.
			depth := regexp.MustCompile(`(?i)\bdepth\b[:\s]+` + tc.want + `\b`)
			if out := depthCLI(t, home, "status", id); !depth.MatchString(out) {
				t.Errorf("status does not say depth %s:\n%s", tc.want, out)
			}
			if out := depthCLI(t, home, "list"); !strings.Contains(strings.ToLower(out), tc.want) {
				t.Errorf("list lacks %s:\n%s", tc.want, out)
			}
			dir := t.TempDir()
			depthCLI(t, home, "report", id, "--out", dir)
			md, err := os.ReadFile(filepath.Join(dir, "report.md"))
			if err != nil || !depth.Match(md) {
				t.Errorf("Markdown does not say depth %s: %v\n%s", tc.want, err, md)
			}
			if agents := want["create"].(map[string]any)["agents"].(string); !strings.Contains(string(md), agents) {
				t.Errorf("Markdown names other agents than %s:\n%s", agents, md)
			}
		})
	}
}

func TestWorkflowReviewDepthChangeCatalog(t *testing.T) {
	home := t.TempDir()
	var review map[string]any
	count := 0
	for _, kind := range depthList(t, home, "kinds", "--json") {
		if kind["family"] == "review" {
			count++
			if kind["id"] == "review" {
				review = kind
			}
		}
		if kind["id"] == "review-deep" {
			t.Error("separate deep entry in kinds JSON")
		}
	}
	if count != 1 || review["id"] != "review" {
		t.Errorf("found %d review kinds", count)
	}
	b, err := os.ReadFile(filepath.Join("testdata", "review-depth", "kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	old := depthObject(t, string(b))
	depthSubset(t, "review", old["review"], review)
	menu := depthCLI(t, home, "kinds")
	if regexp.MustCompile(`(?m)^review-deep\s`).MatchString(menu) || len(regexp.MustCompile(`(?m)^review\s`).FindAllStringIndex(menu, -1)) != 1 {
		t.Error("expected one selectable review")
	}
	if ix := strings.Index(menu, "\ncode "); ix >= 0 {
		menu = menu[:ix]
	}
	depths, ok := review["depths"].([]any)
	if !ok || len(depths) != 2 {
		t.Fatalf("depths = %v", review["depths"])
	}
	sections := depthSections(menu)
	seen := map[string]bool{}
	for _, raw := range depths {
		depth, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("depth = %v", raw)
		}
		name, _ := depth["name"].(string)
		if seen[name] || (name != "regular" && name != "deep") {
			t.Fatalf("unexpected depth %q", name)
		}
		seen[name] = true
		key := "review"
		if name == "deep" {
			key = "review-deep"
		}
		base := old[key].(map[string]any)
		for _, f := range []string{"agents", "price", "summary"} {
			depthSubset(t, name+"."+f, base[f], depth[f])
		}
		isDefault, _ := depth["default"].(bool)
		if isDefault != (name == "regular") {
			t.Errorf("%s default=%v", name, isDefault)
		}
		other := old["review"].(map[string]any)
		if name == "regular" {
			other = old["review-deep"].(map[string]any)
		}
		for _, f := range []string{"agents", "price", "summary"} {
			if !strings.Contains(sections[name], base[f].(string)) || strings.Contains(sections[name], other[f].(string)) {
				t.Errorf("the text under %s does not give its own %s: %q", name, f, sections[name])
			}
		}
	}
}

// depthSections is what a text says under the name of each depth: from a
// mention of one to the next mention of any, wrapped lines joined.
func depthSections(text string) map[string]string {
	text = strings.Join(strings.Fields(text), " ")
	names := regexp.MustCompile(`(?i)\b(regular|deep)\b`).FindAllStringIndex(text, -1)
	out := map[string]string{}
	for i, at := range names {
		end := len(text)
		if i+1 < len(names) {
			end = names[i+1][0]
		}
		out[strings.ToLower(text[at[0]:at[1]])] += text[at[1]:end]
	}
	return out
}

func depthStoredCounts(t *testing.T, db *sql.DB) []int {
	t.Helper()
	var counts []int
	for _, tbl := range []string{"wf_workflows", "wf_tasks", "wf_attempts", "wf_events"} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + tbl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		counts = append(counts, n)
	}
	return counts
}

// depthRefusal is a creation refused over its depth, or over a research flag
// given beside a valid one.
type depthRefusal struct {
	name, kind string
	args       []string
	words      []string // in the error
	absent     []string // not in it
}

func depthRefusals() []depthRefusal {
	var out []depthRefusal
	for _, s := range []string{"quick", "exhaustive", "other"} {
		out = append(out, depthRefusal{"unknown-" + s, "review", []string{"--depth", s}, []string{s, "regular", "deep"}, nil})
	}
	for _, kind := range []string{"code", "scientific-writing", "refactoring", "feature", "bugfix", "refactor", "docs"} {
		// A flag given without a value is given all the same.
		for _, d := range [][2]string{{"regular", "regular"}, {"deep", "deep"}, {"empty", ""}, {"blank", "   "}} {
			out = append(out, depthRefusal{kind + "-" + d[0], kind, []string{"--depth", d[1]}, []string{"--depth", "review", "research"}, nil})
		}
	}
	out = append(out, depthRefusal{"alias-regular", "review-deep", []string{"--depth", "regular"}, []string{"regular", "review-deep", "contradict"}, nil},
		depthRefusal{"alias-other", "review-deep", []string{"--depth", "other"}, []string{"other", "review-deep"}, nil})
	for _, f := range []string{"context", "period", "restrict", "format", "language", "allow-changes", "repos", "paths", "urls", "tickets", "hosts", "max-waves", "max-parallel", "max-jobs", "max-revisions", "max-steps"} {
		args := []string{"--depth", "deep", "--" + f, "1"}
		out = append(out, depthRefusal{f, "review", args, []string{"--" + f}, []string{"--depth"}},
			depthRefusal{"alias-" + f, "review-deep", args, []string{"--" + f}, []string{"--depth"}})
	}
	return out
}

func (r depthRefusal) check(t *testing.T, home, repo string) {
	t.Helper()
	flags := []string{"workflow", "create", "--kind", r.kind, "--repo", repo, "--goal", "Inspect", "--no-driver", "--json"}
	out, errOut, rc := runAgentDeck(t, home, append(flags, r.args...)...)
	// The paths carry the name of the test: they are not the message.
	msg := strings.ToLower(strings.NewReplacer(home, "<home>", repo, "<repo>").Replace(out + errOut))
	if rc == 0 {
		t.Errorf("accepted %s %v", r.kind, r.args)
	}
	for _, s := range r.words {
		if !strings.Contains(msg, s) {
			t.Errorf("error for %s %v lacks %q: %s", r.kind, r.args, s, msg)
		}
	}
	for _, s := range r.absent {
		if strings.Contains(msg, s) {
			t.Errorf("error blames %q: %s", s, msg)
		}
	}
}

func TestWorkflowReviewDepthChangeRefusals(t *testing.T) {
	home, repo := t.TempDir(), creationRepo(t)
	db, root := depthCLIStore(t, home)
	before := depthStoredCounts(t, db)
	worktrees := creationGit(t, repo, "worktree", "list", "--porcelain")
	dirs := profileFiles(t, root)
	for _, r := range depthRefusals() {
		t.Run(r.name, func(t *testing.T) {
			r.check(t, home, repo)
			if !reflect.DeepEqual(depthStoredCounts(t, db), before) || !reflect.DeepEqual(profileFiles(t, root), dirs) || creationGit(t, repo, "worktree", "list", "--porcelain") != worktrees {
				t.Fatal("refusal left persistent state")
			}
		})
	}
}

// profileFiles is the digest of every file under dir, by path; directories
// are listed too. A directory that is not there has none.
func profileFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || d.IsDir() {
			out[rel] = "directory"
			return err
		}
		b, err := os.ReadFile(path)
		out[rel] = fmt.Sprintf("%x", sha256.Sum256(b))
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

// olderProfile is a home whose store was last written by the schema before
// this one: opening it migrates it, which changes its file.
func olderProfile(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	depthCLI(t, home, "list", "--json")
	path := filepath.Join(home, profileStore)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow("SELECT value FROM metadata WHERE key='schema_version'").Scan(&version); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{fmt.Sprintf("UPDATE metadata SET value='%d' WHERE key='schema_version'", version-1), "PRAGMA wal_checkpoint(TRUNCATE)", "PRAGMA journal_mode=DELETE"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return home
}

var profileStore = filepath.Join(".local", "share", "agent-deck", "profiles", "ch_support_test", "state.db")

// Every refusal comes before the store is opened: opening it creates it in a
// fresh profile and migrates an older one.
func TestWorkflowReviewDepthChangeRefusalOpensNoStore(t *testing.T) {
	repo, older := creationRepo(t), olderProfile(t)
	profiles := filepath.Dir(filepath.Dir(profileStore))
	copyOf := func(t *testing.T) string {
		t.Helper()
		home := t.TempDir()
		if err := os.CopyFS(home, os.DirFS(older)); err != nil {
			t.Fatal(err)
		}
		// A copy loses the modes, and the program tightens them aloud.
		err := filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				err = os.Chmod(path, 0o700)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return home
	}
	before := profileFiles(t, filepath.Join(older, profiles))
	opened := copyOf(t)
	depthCLI(t, opened, "list", "--json")
	if reflect.DeepEqual(profileFiles(t, filepath.Join(opened, profiles)), before) {
		t.Fatal("opening the older store leaves no trace: the test cannot see it")
	}
	for _, r := range depthRefusals() {
		t.Run(r.name+"/fresh", func(t *testing.T) {
			home := t.TempDir()
			r.check(t, home, repo)
			for path := range profileFiles(t, home) {
				if name := filepath.Base(path); strings.HasPrefix(name, "state.db") || name == "workflows" {
					t.Errorf("the refusal created %s", path)
				}
			}
		})
		t.Run(r.name+"/older", func(t *testing.T) {
			home := copyOf(t)
			r.check(t, home, repo)
			if got := profileFiles(t, filepath.Join(home, profiles)); !reflect.DeepEqual(got, before) {
				t.Errorf("the refusal changed the older store: %v, was %v", got, before)
			}
		})
	}
}

// The profile is a fresh, empty test database. Install the base review
// tables and schema version before reopening it through the actual CLI.
func baseReviewSchema(t *testing.T, db *sql.DB) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "review-depth", "legacy-schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"wf_events", "wf_attempts", "wf_tasks", "wf_workflows"} {
		var n int
		if e := db.QueryRow("SELECT count(*) FROM " + tbl).Scan(&n); e != nil || n != 0 {
			t.Fatalf("expected empty fixture table %s, count=%d err=%v", tbl, n, e)
		}
		if _, err := db.Exec("DROP TABLE " + tbl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(string(b)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE metadata SET value='13' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertStoredReviewSchema(t *testing.T, db *sql.DB, want string) {
	t.Helper()
	var version string
	if err := db.QueryRow("SELECT value FROM metadata WHERE key='schema_version'").Scan(&version); err != nil || version != "13" {
		t.Errorf("stored schema version = %s (%v)", version, err)
	}
	rows, err := db.Query("SELECT sql FROM sqlite_master WHERE tbl_name IN ('wf_workflows','wf_tasks','wf_attempts','wf_events') AND sql IS NOT NULL ORDER BY type DESC,name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got strings.Builder
	for rows.Next() {
		var ddl string
		if err := rows.Scan(&ddl); err != nil {
			t.Fatal(err)
		}
		got.WriteString(ddl + ";\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got.String() != want {
		t.Error("opening the old review migrated its schema")
	}
}

func assertStoredReviewAttempts(t *testing.T, db *sql.DB, id string, obj map[string]any) {
	t.Helper()
	atts, ok := obj["attempts"].([]any)
	if !ok {
		t.Fatalf("stored attempts = %T", obj["attempts"])
	}
	rows, err := db.Query("SELECT id,role,phase,tool,model,effort,session_title FROM wf_attempts WHERE workflow_id=? ORDER BY seq", id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var aid, role, phase, tool, model, effort, title string
		if err := rows.Scan(&aid, &role, &phase, &tool, &model, &effort, &title); err != nil {
			t.Fatal(err)
		}
		if n >= len(atts) {
			t.Fatalf("stored attempt %s missing", aid)
		}
		depthSubset(t, aid, map[string]any{"id": aid, "role": role, "phase": phase, "session_title": title, "assignment": map[string]any{"tool": tool, "model": model, "effort": effort}}, atts[n])
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != len(atts) {
		t.Errorf("reported %d attempts, stored %d", len(atts), n)
	}
}
func TestWorkflowReviewDepthStoredViews(t *testing.T) {
	home, repo := t.TempDir(), creationRepo(t)
	db, root := depthCLIStore(t, home)
	schema := baseReviewSchema(t, db)
	head := strings.TrimSpace(creationGit(t, repo, "rev-parse", "HEAD"))
	for _, kind := range []string{"review", "review-deep"} {
		wantTitle := "Review"
		if kind == "review-deep" {
			wantTitle = "Deep review"
		}
		k, _ := workflow.LookupKind(kind)
		for _, state := range []string{"active", "waiting_input", "blocked", "ready_for_user", "cancelled", "paused"} {
			t.Run(kind+"/"+state, func(t *testing.T) {
				phase := "running"
				if state == "ready_for_user" {
					phase = "done"
				}
				id := "wf-" + kind + "-" + state
				reviewfixture.Load(t, db, kind, phase, id, root, repo, head, head)
				st := state
				if state == "paused" {
					st = "active"
				}
				if _, err := db.Exec("UPDATE wf_workflows SET state=?, paused=? WHERE id=?", st, state == "paused", id); err != nil {
					t.Fatal(err)
				}
				signature := func() string {
					var b strings.Builder
					for _, tbl := range []string{"wf_workflows", "wf_tasks", "wf_attempts", "wf_events"} {
						rows, err := db.Query("SELECT * FROM " + tbl + " ORDER BY rowid")
						if err != nil {
							t.Fatal(err)
						}
						cols, err := rows.Columns()
						if err != nil {
							t.Fatal(err)
						}
						for rows.Next() {
							vs := make([]any, len(cols))
							ptr := make([]any, len(cols))
							for i := range vs {
								ptr[i] = &vs[i]
							}
							if err := rows.Scan(ptr...); err != nil {
								t.Fatal(err)
							}
							fmt.Fprintln(&b, vs)
						}
						if err := rows.Err(); err != nil {
							t.Fatal(err)
						}
						_ = rows.Close()
					}
					return b.String()
				}
				before := signature()
				status := depthObject(t, depthCLI(t, home, "status", id, "--json"))
				report := depthObject(t, depthCLI(t, home, "report", id, "--json"))
				for _, obj := range []map[string]any{status, report} {
					assertStoredReviewAttempts(t, db, id, obj)
					if obj["kind"] != kind || obj["title"] != "review the timer change" || obj["state"] != st {
						t.Errorf("wrong stored identity: %v", obj)
					}
				}
				stText := depthCLI(t, home, "status", id)
				if !strings.Contains(stText, kind) || !strings.Contains(stText, "review the timer change") {
					t.Error("stored status changed")
				}
				rows := depthList(t, home, "list", "--json")
				found := false
				for _, r := range rows {
					if r["id"] == id {
						found = true
						if r["title"] != status["title"] || r["state"] != st {
							t.Errorf("stored list row: %+v", r)
						}
						if v, ok := r["kind"]; ok && v != kind {
							t.Errorf("stored kind = %v", v)
						}
					}
				}
				if !found {
					t.Error("old workflow missing")
				}
				dir := t.TempDir()
				depthCLI(t, home, "report", id, "--out", dir)
				b, e := os.ReadFile(filepath.Join(dir, "report.md"))
				if e != nil || !strings.Contains(string(b), wantTitle) || !strings.Contains(string(b), k.Agents()) {
					t.Errorf("old Markdown title or agents changed: %v", e)
				}
				assertStoredReviewSchema(t, db, schema)
				if signature() != before {
					t.Error("viewing the stored workflow rewrote rows")
				}
			})
		}
	}
}

func TestWorkflowReviewDepthChangeStoredList(t *testing.T) {
	home, repo := t.TempDir(), creationRepo(t)
	db, root := depthCLIStore(t, home)
	for i, k := range []string{"review", "review-deep"} {
		id := fmt.Sprintf("wf%d", i)
		reviewfixture.Load(t, db, k, "review", id, root, repo, "base", "head")
	}
	rows := depthList(t, home, "list", "--json")
	if len(rows) != 2 {
		t.Fatalf("list: %v", rows)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["id"].(string) < rows[j]["id"].(string) })
	lines := strings.Split(strings.TrimSpace(depthCLI(t, home, "list")), "\n")
	if len(lines) != 3 {
		t.Fatalf("list: %v", lines)
	}
	for i, r := range rows {
		kind, depth := "review", "regular"
		if i == 1 {
			kind, depth = "review-deep", "deep"
		}
		if r["kind"] != kind || r["depth"] != depth {
			t.Errorf("list identity: %v", r)
		}
		found := false
		for _, l := range lines[1:] {
			if !strings.HasPrefix(l, r["id"].(string)+" ") {
				continue
			}
			found = true
			cols := regexp.MustCompile(`\s{2,}`).Split(strings.TrimSpace(strings.ToLower(l)), -1)
			if len(cols) != 5 || cols[4] != "review the timer change" {
				t.Errorf("list columns: %s", l)
				continue
			}
			headers := strings.Fields(lines[0])
			for j, h := range headers {
				if j >= len(cols) || h == "ID" || h == "STATE" || h == "PHASE" || h == "TITLE" {
					continue
				}
				if strings.Contains(cols[j], "deep") != (depth == "deep") || (!strings.Contains(cols[j], depth) && !strings.Contains(cols[j], "review")) {
					t.Errorf("list configuration for %s: %s", depth, cols[j])
				}
			}
		}
		if !found {
			t.Errorf("stored row %v is absent from text list", r["id"])
		}
	}
	fields := strings.Fields(lines[0])
	var old []string
	for _, col := range fields {
		if col == "ID" || col == "STATE" || col == "PHASE" || col == "TITLE" {
			old = append(old, col)
		}
	}
	if len(fields) != 5 || fields[len(fields)-1] != "TITLE" || strings.Join(old, " ") != "ID STATE PHASE TITLE" {
		t.Errorf("list columns: %s", lines[0])
	}
}

func TestWorkflowReviewDepthReferenceMatchesHelp(t *testing.T) {
	home := t.TempDir()
	out, stderr, _ := runAgentDeck(t, home, "workflow", "create", "--help")
	reference, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference", "cli.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(reference), "\n## agent-deck workflow create\n")
	if !ok {
		t.Fatal("missing generated create reference")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	for _, flag := range []string{"depth", "kind"} {
		line := regexp.MustCompile("(?m)^  -" + flag + " [^\n]*\n[^\n]+").FindString(out + stderr)
		if line == "" || !strings.Contains(section, line) {
			t.Errorf("reference disagrees with the binary on %s:\n%s", flag, line)
		}
	}
}

func TestWorkflowReviewDepthChangeDocumentation(t *testing.T) {
	home, repo := t.TempDir(), creationRepo(t)
	for _, args := range [][]string{{"--help"}, {"workflow", "--help"}, {"workflow", "create", "--help"}, {"workflow", "create", "--no-driver", "--kind", "missing-kind", "--goal", "Inspect", "--repo", repo}} {
		out, stderr, _ := runAgentDeck(t, home, args...)
		msg := strings.ToLower(out + stderr)
		for _, s := range []string{"review", "regular", "deep"} {
			if !strings.Contains(msg, s) {
				t.Errorf("%v lacks %s", args, s)
			}
		}
		if strings.Contains(msg, "review|review-deep") || strings.Contains(msg, "review, review-deep,") {
			t.Errorf("%v offers two review kinds", args)
		}
	}
	out, stderr, _ := runAgentDeck(t, home, "workflow", "create", "--help")
	for _, f := range []string{"kind", "depth"} {
		help := strings.ToLower(regexp.MustCompile("(?m)^  -" + f + " [^\n]*\n[^\n]+").FindString(out + stderr))
		if !strings.Contains(help, "regular") || !strings.Contains(help, "deep") || !strings.Contains(help, "review") {
			t.Errorf("%s help: %s", f, help)
		}
	}
	for _, name := range []string{"config-reference.md", "session-workflows.md"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "skills", "agent-deck", "references", name))
		if err != nil {
			t.Fatal(err)
		}
		txt := strings.ToLower(string(b))
		found := false
		for _, paragraph := range strings.Split(txt, "\n\n") {
			if strings.Contains(paragraph, "review") && strings.Contains(paragraph, "regular") && strings.Contains(paragraph, "deep") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s has no entry describing both review depths", name)
		}
	}
}

func TestWorkflowReviewDepthResearchOnlyFlags(t *testing.T) {
	home, repo := t.TempDir(), creationRepo(t)
	for _, kind := range []string{"review", "review-deep"} {
		for _, f := range []string{"context", "period", "restrict", "format", "language", "allow-changes", "repos", "paths", "urls", "tickets", "hosts", "max-waves", "max-parallel", "max-jobs", "max-revisions", "max-steps"} {
			out, stderr, rc := runAgentDeck(t, home, "workflow", "create", "--no-driver", "--kind", kind, "--repo", repo, "--goal", "Inspect", "--"+f, "1")
			if rc == 0 || !strings.Contains(out+stderr, "--"+f) {
				t.Errorf("%s --%s: exit %d: %s%s", kind, f, rc, out, stderr)
			}
		}
	}
	if rows := depthList(t, home, "list", "--json"); len(rows) != 0 {
		t.Fatal("a rejected research-only flag created a review")
	}
}

// The text of a creation names the agents that run, however the deep review
// was asked for.
func TestWorkflowReviewDepthChangeCreatedText(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		id   string
	}{
		"regular": {[]string{"--kind", "review"}, "review"},
		"deep":    {[]string{"--kind", "review", "--depth", "deep"}, "review-deep"},
		"alias":   {[]string{"--kind", "review-deep"}, "review-deep"},
	} {
		t.Run(name, func(t *testing.T) {
			k, _ := workflow.LookupKind(tc.id)
			out := depthCLI(t, t.TempDir(), append([]string{"create", "--no-driver", "--goal", "Inspect the change", "--repo", creationRepo(t)}, tc.args...)...)
			if !strings.Contains(out, "agents: "+k.Agents()+"\n") {
				t.Errorf("creation says other agents than %s:\n%s", k.Agents(), out)
			}
		})
	}
}

// mixedWorkflowList creates a workflow of several kinds in one profile and
// returns their ids by kind.
func mixedWorkflowList(t *testing.T, home string) map[string]string {
	t.Helper()
	repo, ids := creationRepo(t), map[string]string{}
	for kind, args := range map[string][]string{
		"review": nil, "research": nil,
		"code":        {"--check", "unit=true"},
		"refactoring": {"--done-when", "it still works"},
		"feature":     {"--check", "unit=true", "--code", "codex", "--review", "claude"},
	} {
		w := depthObject(t, depthCLI(t, home, append([]string{"create", "--no-driver", "--json", "--kind", kind, "--repo", repo,
			"--goal", "Inspect the " + kind + " row"}, args...)...))
		ids[kind], _ = w["id"].(string)
	}
	return ids
}

// The text list names the kind of every row in the column before the title.
func TestWorkflowReviewDepthChangeListNamesKinds(t *testing.T) {
	home := t.TempDir()
	ids := mixedWorkflowList(t, home)
	rows := map[string]map[string]any{}
	for _, r := range depthList(t, home, "list", "--json") {
		rows[r["id"].(string)] = r
	}
	text := depthCLI(t, home, "list")
	for kind, id := range ids {
		line := regexp.MustCompile("(?m)^" + id + " .*$").FindString(text)
		cols := regexp.MustCompile(`\s{2,}`).Split(line, -1)
		if len(cols) != 5 || !strings.HasPrefix(cols[3], kind) || strings.Contains(cols[3], "regular") != (kind == "review") {
			t.Errorf("text row of %s: %q", kind, line)
			continue
		}
		if cols[1] != rows[id]["state"] || cols[2] != rows[id]["phase"] || cols[4] != rows[id]["title"] {
			t.Errorf("text row of %s: %q, want the state, phase and title of %v", kind, line, rows[id])
		}
	}
}
