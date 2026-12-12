package workflow

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The digests cover the complete rendered bytes with stable inputs. Both
// reviewers, diff/subject, and both final-report branches have fixtures.
func TestReviewDepthPromptCompatibility(t *testing.T) {
	for _, kind := range []string{"review", "review-deep"} {
		k, ok := LookupKind(kind)
		if !ok || len(k.Peers) != 2 {
			t.Fatalf("missing two-reviewer configuration for %s", kind)
		}
		for _, scope := range []string{"diff", "subject"} {
			d := kindPromptData{Kind: k, WorkflowID: "w", AttemptID: "a", Workspace: "ws", Project: "project", Head: "head",
				ContextDir: "context", ScratchDir: "scratch", ReportPath: "report", ResultPath: "result", RiskmapPath: "riskmap",
				RegisterPath: "register", ProbesPath: "questions", ArbitrationPath: "rulings", ProbeReportPath: "answers", What: "the subject"}
			if scope == "diff" {
				d.Base, d.What = "base", "the change"
			}
			var got strings.Builder
			for _, step := range []struct {
				name              string
				role              Role
				phase             Phase
				focus, unanswered string
			}{
				{"riskmap", RoleLead, PhaseRiskmap, "", ""}, {"peer-1", RolePeer, PhaseReview, k.Peers[0].Focus, ""},
				{"peer-2", RolePeer, PhaseReview, k.Peers[1].Focus, ""}, {"arbitrate", RoleLead, PhaseArbitrate, "", ""},
				{"probe", RoleProbe, PhaseProbe, "", ""}, {"report", RoleLead, PhaseReport, "", ""},
				{"report-unanswered", RoleLead, PhaseReport, "", "unavailable"},
			} {
				d.Focus, d.ProbesUnanswered = step.focus, step.unanswered
				b, err := renderKindPrompt(&Attempt{Role: step.role, Phase: step.phase}, d)
				if err != nil {
					t.Fatal(err)
				}
				fmt.Fprintf(&got, "%x  %s\n", sha256.Sum256(b), step.name)
			}
			path := filepath.Join("testdata", "review-depth", kind+"-"+scope+".sha256")
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got.String() != string(want) {
				t.Errorf("%s/%s rendered prompts:\n%s\nwant:\n%s", kind, scope, got.String(), want)
			}
		}
	}
}
