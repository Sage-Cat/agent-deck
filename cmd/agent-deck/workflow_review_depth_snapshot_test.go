package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/workflow/testdata/reviewfixture"
)

// depthSnapshots reads outputs captured from the version before a review had
// depths.
func depthSnapshots(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "review-depth", name))
	if err != nil {
		t.Fatal(err)
	}
	return depthObject(t, string(b))
}

// workflowOutputs is everything the command line says about one workflow.
func workflowOutputs(t *testing.T, home, id string, replace *strings.Replacer) map[string]any {
	t.Helper()
	out := map[string]any{"status": depthObject(t, depthCLI(t, home, "status", id, "--json")), "report": depthObject(t, depthCLI(t, home, "report", id, "--json"))}
	for _, r := range depthList(t, home, "list", "--json") {
		if r["id"] == id {
			out["list"] = r
		}
	}
	dir := t.TempDir()
	depthCLI(t, home, "report", id, "--out", dir)
	md, err := os.ReadFile(filepath.Join(dir, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	out["status text"], out["report text"] = depthCLI(t, home, "status", id), string(md)
	portableDepthJSON(t, out, replace)
	// The ids of events count over the whole store.
	if events, ok := out["report"].(map[string]any)["events"].([]any); ok {
		for i, e := range events {
			e.(map[string]any)["id"] = float64(i + 1)
		}
	}
	for _, k := range []string{"status text", "report text"} {
		out[k] = depthTextTimes.ReplaceAllString(out[k].(string), "<timestamp>")
	}
	return out
}

var (
	depthTextTimes = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z| ?[+-]\d{2}:?\d{2}| UTC)?`)
	// What a text may say about the depth beside what it said before.
	depthWords = regexp.MustCompile(`(?i) *[,;·]? *(?:\(depth:? +(?:regular|deep)\)|\bdepth\b:? +(?:regular|deep)\b)`)
)

// withoutDepth takes what a text says about the depth out of it: the words,
// or a line of its own.
func withoutDepth(t *testing.T, name, text, depth string) string {
	t.Helper()
	for _, m := range depthWords.FindAllString(text, -1) {
		if !strings.Contains(strings.ToLower(m), depth) {
			t.Errorf("%s says %q of a %s review", name, m, depth)
		}
	}
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		rest := depthWords.ReplaceAllString(line, "")
		if rest == line || strings.Trim(rest, "-* ") != "" {
			lines = append(lines, rest)
		}
	}
	return strings.Join(lines, "\n")
}

// sameOutputs compares outputs with the snapshot in both directions. Only
// the fields in added may be new, and only with these values; the texts of a
// review may say its depth.
func sameOutputs(t *testing.T, want, got map[string]any, added map[string]map[string]any, depth string) {
	t.Helper()
	for name, old := range want {
		now := got[name]
		if text, ok := now.(string); ok {
			if depth != "" {
				now = withoutDepth(t, name, text, depth)
			}
		} else if obj, ok := now.(map[string]any); ok {
			for field, value := range added[name] {
				if v, given := obj[field]; given {
					if v != value {
						t.Errorf("%s.%s = %v, want %v", name, field, v, value)
					}
					delete(obj, field)
				}
			}
		}
		if !reflect.DeepEqual(old, now) {
			depthSubset(t, name+" lost", old, now)
			depthSubset(t, name+" gained", now, old)
			if _, text := now.(string); !text && !t.Failed() {
				t.Errorf("%s differs: %v, want %v", name, now, old)
			}
		}
	}
	if len(want) != len(got) {
		t.Errorf("%d outputs, want %d", len(got), len(want))
	}
}

// Every output of a stored review is what it was, in every state; only its
// depth may be new, and a list row may say its kind. A snapshot serves every
// state of its phase: what the state decides is filled in.
func TestWorkflowReviewDepthStoredSnapshots(t *testing.T) {
	snapshots := depthSnapshots(t, "stored.json")
	for kind, depth := range map[string]string{"review": "regular", "review-deep": "deep"} {
		for _, state := range []string{"active", "waiting_input", "blocked", "ready_for_user", "cancelled", "paused"} {
			t.Run(kind+"/"+state, func(t *testing.T) {
				home, repo := t.TempDir(), creationRepo(t)
				db, root := depthCLIStore(t, home)
				head := strings.TrimSpace(creationGit(t, repo, "rev-parse", "HEAD"))
				phase, st, shown, driver := "running", state, state, "not running"
				switch state {
				case "ready_for_user":
					phase, driver = "done", "not needed: the workflow is finished"
				case "cancelled":
					driver = "not needed: the workflow is finished"
				case "paused":
					st, shown = "active", "active, paused"
				}
				const id = "wfexample"
				reviewfixture.Load(t, db, kind, phase, id, root, repo, head, head)
				if _, err := db.Exec("UPDATE wf_workflows SET state=?, paused=? WHERE id=?", st, state == "paused", id); err != nil {
					t.Fatal(err)
				}
				got := workflowOutputs(t, home, id, strings.NewReplacer(root, "<root>", repo, "<repo>", head, "<head>", head[:12], "<head>"))
				b, err := json.Marshal(snapshots[kind].(map[string]any)[phase])
				if err != nil {
					t.Fatal(err)
				}
				want := depthObject(t, strings.NewReplacer(`\u003cstate\u003e`, st, `\u003cshown state\u003e`, shown, `\u003cdriver\u003e`, driver).Replace(string(b)))
				status := want["status"].(map[string]any)
				status["paused"], want["list"].(map[string]any)["paused"] = state == "paused", state == "paused"
				if driver != "not running" {
					status["driver"].(map[string]any)["finished"] = true
				}
				d := map[string]any{"depth": depth}
				sameOutputs(t, want, got, map[string]map[string]any{"status": d, "report": d, "list": {"kind": kind, "depth": depth}}, depth)
			})
		}
	}
}

// What the command line says about the other kinds is what it said before:
// the menu, and a created workflow of each kind next to a review.
func TestWorkflowReviewDepthOtherKindsSnapshots(t *testing.T) {
	want := depthSnapshots(t, "other-kinds.json")
	home, repo := t.TempDir(), creationRepo(t)
	t.Run("menu", func(t *testing.T) {
		var others []any
		for _, k := range depthList(t, home, "kinds", "--json") {
			if k["family"] != "review" {
				others = append(others, k)
			}
		}
		_, text, _ := strings.Cut(depthCLI(t, home, "kinds"), "\ncode ")
		menu := want["menu"].(map[string]any)
		if !reflect.DeepEqual(others, menu["json"]) {
			depthSubset(t, "kinds lost", menu["json"], others)
			depthSubset(t, "kinds gained", others, menu["json"])
		}
		if text != menu["text"] {
			t.Errorf("menu of the other kinds:\n%s\nwant:\n%s", text, menu["text"])
		}
	})
	config := filepath.Join(home, ".config", "agent-deck", "config.toml")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(fmt.Sprintf("[profiles.fixture.claude]\nconfig_dir = %q\n\n[workflow.accounts.scientific-writing]\nopus = \"fixture\"\nsonnet = \"fixture\"\n",
		filepath.Join(home, "claude-fixture"))), 0o600); err != nil {
		t.Fatal(err)
	}
	depthCLI(t, home, "create", "--no-driver", "--kind", "review", "--repo", repo, "--goal", "Inspect the review row")
	_, root := depthCLIStore(t, home)
	head := strings.TrimSpace(creationGit(t, repo, "rev-parse", "HEAD"))
	roles := []string{"--check", "unit=true", "--code", "codex", "--review", "claude"}
	for kind, args := range map[string][]string{
		"research": nil, "code": {"--check", "unit=true"}, "refactoring": {"--done-when", "it still works"},
		"scientific-writing": {"--target", "paper.md"}, "feature": roles, "bugfix": roles, "refactor": roles, "docs": roles,
	} {
		t.Run(kind, func(t *testing.T) {
			created := depthObject(t, depthCLI(t, home, append([]string{"create", "--no-driver", "--json", "--kind", kind, "--repo", repo,
				"--goal", "Inspect the " + kind + " row"}, args...)...))
			id, _ := created["id"].(string)
			if id == "" {
				t.Fatal("create returned no id")
			}
			replace := strings.NewReplacer(root, "<root>", repo, "<repo>", home, "<home>", id, "<id>", head, "<head>", head[:12], "<head>")
			got := workflowOutputs(t, home, id, replace)
			got["create"] = portableDepthJSON(t, created, replace)
			old, ok := want[kind].(map[string]any)
			if !ok {
				t.Fatal("no snapshot")
			}
			sameOutputs(t, old, got, nil, "")
		})
	}
}

// A depth that is only data reaches the command line: the program is built
// with one more entry in the list of depths, which added-depth.go.txt gives,
// and with nothing else changed.
func TestWorkflowReviewDepthChangeAddedDepth(t *testing.T) {
	bin := channelsCLIBinary(t)
	added, err := filepath.Abs(filepath.Join("testdata", "review-depth", "added-depth.go.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(added); err == nil {
		into, err := filepath.Abs(filepath.Join("..", "..", "internal", "workflow", "zz_added_depth.go"))
		if err != nil {
			t.Fatal(err)
		}
		overlay, err := json.Marshal(map[string]map[string]string{"Replace": {into: added}})
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		list := filepath.Join(dir, "overlay.json")
		if err := os.WriteFile(list, overlay, 0o600); err != nil {
			t.Fatal(err)
		}
		bin = filepath.Join(dir, "agent-deck")
		if out, err := exec.Command("go", "build", "-overlay", list, "-o", bin, ".").CombinedOutput(); err != nil {
			t.Fatalf("building with one more depth: %v\n%s", err, out)
		}
	}
	repo := creationRepo(t)
	run := func(t *testing.T, home string, args ...string) (string, int) {
		t.Helper()
		out, errOut, rc, err := execAgentDeckEnv(bin, home, "", nil, append([]string{"workflow"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return out + errOut, rc
	}
	create := func(t *testing.T, home string, args ...string) (string, int) {
		t.Helper()
		return run(t, home, append([]string{"create", "--no-driver", "--json", "--repo", repo, "--goal", "Inspect the change"}, args...)...)
	}
	t.Run("created", func(t *testing.T) {
		home := t.TempDir()
		out, rc := create(t, home, "--kind", "review", "--depth", "extra")
		if rc != 0 {
			t.Fatalf("a depth added as data is refused: %s", out)
		}
		created := depthObject(t, out)
		if created["kind"] != "review" || created["depth"] != "extra" {
			t.Errorf("created as kind %v depth %v", created["kind"], created["depth"])
		}
		out, rc = run(t, home, "status", created["id"].(string), "--json")
		if status := depthObject(t, out); rc != 0 || status["kind"] != "review" || status["depth"] != "extra" {
			t.Errorf("its stored row reads as kind %v depth %v", status["kind"], status["depth"])
		}
		if out, _ = run(t, home, "kinds"); !strings.Contains(out, "extra") {
			t.Errorf("the menu lacks it: %s", out)
		}
	})
	t.Run("stored-id-refused", func(t *testing.T) {
		home := t.TempDir()
		for _, kind := range []string{"review-extra", "review-regular"} {
			if out, rc := create(t, home, "--kind", kind); rc == 0 || !strings.Contains(out, "unknown workflow kind") {
				t.Errorf("--kind %s: exit %d: %s", kind, rc, out)
			}
		}
		if out, rc := run(t, home, "list", "--json"); rc != 0 || strings.TrimSpace(out) != "[]" {
			t.Errorf("a refused name left %s", out)
		}
	})
	t.Run("old-name-kept", func(t *testing.T) {
		out, rc := create(t, t.TempDir(), "--kind", "review-deep")
		if rc != 0 {
			t.Fatal(out)
		}
		if created := depthObject(t, out); created["kind"] != "review" || created["depth"] != "deep" {
			t.Errorf("created as kind %v depth %v", created["kind"], created["depth"])
		}
	})
	t.Run("named-in-the-refusal", func(t *testing.T) {
		out, rc := create(t, t.TempDir(), "--kind", "review", "--depth", "nonsense")
		for _, name := range []string{"nonsense", "regular", "deep", "extra"} {
			if rc == 0 || !strings.Contains(out, name) {
				t.Errorf("exit %d, lacks %s: %s", rc, name, out)
			}
		}
	})
}
