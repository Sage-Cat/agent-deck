// Package reviewfixture loads portable checkpoints captured from the version
// that wrote reviews without a depth. Its SQL bypasses current creation code.
package reviewfixture

import (
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//go:embed review*.json
var fixtures embed.FS

// Load installs the old rows and step reports up to the requested phase.
// Locations, revisions of the temporary Git repo, and the workflow id vary
// per test. The stored spec digest must describe those substituted bytes.
func Load(t *testing.T, db *sql.DB, kind, phase, id, root, repo, base, head string) {
	t.Helper()
	raw, err := fixtures.ReadFile(kind + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var checkpoints []struct {
		Phase string
		SQL   []string
		Files map[string]string
	}
	if err := json.Unmarshal(raw, &checkpoints); err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return strings.ReplaceAll(s, "'", "''") }
	replace := strings.NewReplacer("@ID@", quote(id), "@ROOT@", quote(root), "@REPO@", quote(repo), "@BASE@", quote(base), "@HEAD@", quote(head))
	for _, cp := range checkpoints {
		for _, q := range cp.SQL {
			if _, err := db.Exec(replace.Replace(q)); err != nil {
				t.Fatalf("%s/%s: %v", kind, cp.Phase, err)
			}
		}
		for rel, body := range cp.Files {
			path := filepath.Join(root, id, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.ReplaceAll(body, "@ID@", id)), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if cp.Phase == phase {
			var spec string
			if err := db.QueryRow("SELECT spec_json FROM wf_tasks WHERE workflow_id=?", id).Scan(&spec); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("UPDATE wf_tasks SET spec_digest=? WHERE workflow_id=?", fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(spec))), id); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("no checkpoint %q for %s", phase, kind)
}
