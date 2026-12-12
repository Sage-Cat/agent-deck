package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/workflow"
	"github.com/asheshgoplani/agent-deck/internal/workflow/testdata/reviewfixture"
)

// Strip the box border before joining wrapped words across screen rows.
func depthScreen(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(stripAnsi(s), "│", " ")), " ")
}

func TestWorkflowReviewDepthChangePicker(t *testing.T) {
	cat := workflow.Catalog()
	count := 0
	for _, k := range cat {
		if k.Family == workflow.FamilyReview {
			count++
			if k.ID != "review" {
				t.Errorf("second selectable review %s", k.ID)
			}
		}
	}
	if count != 1 {
		t.Errorf("review kinds = %d", count)
	}
	for _, sz := range [][2]int{{120, 40}, {80, 24}, {50, 16}, {64, 20}} {
		for i, k := range cat {
			if k.ID == "review-deep" {
				continue
			} // The old picker entry disappears after the refactor.
			t.Run(fmt.Sprintf("%dx%d/%s", sz[0], sz[1], k.ID), func(t *testing.T) {
				p, _ := panelWith(t, nil, nil)
				p.SetSize(sz[0], sz[1])
				p.SetRepoDefault("/repo")
				for j := 0; j < i; j++ {
					p.Update(wfKey("down"))
				}
				view := p.View()
				rows := strings.Split(view, "\n")
				if len(rows) > sz[1] {
					t.Errorf("%d rows, height %d", len(rows), sz[1])
				}
				for _, r := range rows {
					if cellWidth(r) > sz[0] {
						t.Errorf("row exceeds %d columns: %s", sz[0], r)
					}
				}
				flat := depthScreen(view)
				title := k.Title
				if sz[0] < 64 {
					// The price takes half of so narrow a row and cuts a
					// long title: its first word shows the row is in view.
					title = strings.Fields(title)[0]
				}
				if !strings.Contains(flat, "› "+title) {
					t.Errorf("highlighted %s is not visible", k.Title)
				}
				if sz[0] >= 80 {
					txt := strings.ToLower(flat)
					for _, id := range []string{"review", "review-deep"} {
						d, _ := workflow.LookupKind(id)
						name := "regular"
						if id == "review-deep" {
							name = "deep"
						}
						for _, s := range append(strings.Split(d.Agents(), ", "), name, d.Price) {
							if !strings.Contains(txt, strings.ToLower(s)) {
								t.Errorf("missing %s in %s", s, flat)
							}
						}
					}
				}
				p.Update(wfKey("enter"))
				if p.dialog == nil || p.dialog.kind.ID != k.ID {
					t.Errorf("Enter did not open %s", k.ID)
				}
			})
		}
	}
}

func TestWorkflowReviewDepthChangeForm(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"default", "", "review"}, {"regular", " REGULAR ", "review"}, {"deep", "deep", "review-deep"}, {"mixed", " dEeP ", "review-deep"}, {"invalid", "extra", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, src := panelWithDialog(t)
			d := p.dialog
			index := d.indexOf(wfFieldDepth)
			if index < 0 {
				t.Fatal("Review form has no Depth field")
			}
			d.setFocus((index + len(d.order) - 1) % len(d.order))
			d.Update(tea.KeyMsg{Type: tea.KeyTab})
			if d.field() != wfFieldDepth {
				t.Fatal("Tab skips Depth")
			}
			d.setFocus((index + 1) % len(d.order))
			d.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			if d.field() != wfFieldDepth {
				t.Fatal("Shift+Tab skips Depth")
			}
			placeholder := strings.ToLower(d.input(wfFieldDepth).Placeholder)
			for _, s := range []string{"deep", "regular"} {
				if !strings.Contains(placeholder, s) {
					t.Errorf("placeholder %q lacks %q", placeholder, s)
				}
			}
			if !strings.Contains(placeholder, "default") && !strings.Contains(placeholder, "empty") {
				t.Errorf("placeholder gives no default: %q", placeholder)
			}
			repo := t.TempDir()
			wfGit(t, repo, "init", "-q", "-b", "main")
			wfGit(t, repo, "commit", "-q", "--allow-empty", "-m", "initial")
			wfTypeInto(d, wfFieldProject, repo)
			wfTypeInto(d, wfFieldGoal, "Inspect the change")
			d.setFocus(index)
			p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(tc.input)})
			view := depthScreen(d.View())
			if tc.want == "" {
				for _, id := range []string{"review", "review-deep"} {
					k, _ := workflow.LookupKind(id)
					if strings.Contains(view, k.Price) || strings.Contains(view, k.Agents()) {
						t.Errorf("invalid depth displays %s configuration", id)
					}
				}
				_, cmd := p.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
				if cmd != nil || p.dialog == nil || len(src.created) != 0 {
					t.Fatal("invalid depth submitted")
				}
				msg := strings.ToLower(p.dialog.err)
				for _, w := range []string{"regular", "deep"} {
					if !strings.Contains(msg, w) {
						t.Errorf("form error lacks %s: %s", w, msg)
					}
				}
				return
			}
			k, _ := workflow.LookupKind(tc.want)
			for _, s := range append(strings.Split(k.Agents(), ", "), k.Price) {
				if !strings.Contains(view, s) {
					t.Errorf("form lacks %s: %s", s, view)
				}
			}
			_, cmd := p.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
			if cmd == nil {
				t.Fatal("submit returned no command")
			}
			cmd()
			if len(src.created) != 1 {
				t.Fatalf("form created %d workflows", len(src.created))
			}
			dir := t.TempDir()
			c := workflow.NewController(openTempWorkflowDB(t, dir), dir, "test", "agent-deck")
			c.Sessions = idleSessions{}
			w, err := c.Create(context.Background(), src.created[0])
			if err != nil {
				t.Fatal(err)
			}
			v, err := c.Load(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(v.Attempts) != 3 || v.Attempts[0].Assignment != k.Lead.Assignment || v.Attempts[1].Assignment != k.Peers[0].Assignment || v.Attempts[2].Assignment != k.Peers[1].Assignment {
				t.Errorf("submitted configuration disagrees with form: %+v", v.Attempts)
			}
			row := strings.ToLower(stripAnsi(workflowHeaderLine(v, false, 100)))
			if !strings.Contains(row, "inspect the change") || strings.Contains(row, "deep") != (tc.want == "review-deep") {
				t.Errorf("wrong depth in %q", row)
			}
		})
	}
}

func TestWorkflowReviewDepthStoredRows(t *testing.T) {
	for _, id := range []string{"review", "review-deep"} {
		for _, state := range []string{"active", "paused", "blocked", "waiting_input", "ready_for_user", "cancelled"} {
			t.Run(id+"/"+state, func(t *testing.T) {
				dir := t.TempDir()
				db := openTempWorkflowDB(t, dir)
				c := workflow.NewController(db, dir, "test", "agent-deck")
				c.Sessions = idleSessions{}
				phase := "running"
				if state == "ready_for_user" {
					phase = "done"
				}
				reviewfixture.Load(t, db.DB(), id, phase, "wfexample", c.Root, t.TempDir(), "base", "head")
				st := state
				if st == "paused" {
					st = "active"
				}
				if _, err := db.DB().Exec("UPDATE wf_workflows SET state=?,paused=? WHERE id=?", st, state == "paused", "wfexample"); err != nil {
					t.Fatal(err)
				}
				v, err := c.Load("wfexample")
				if err != nil {
					t.Fatal(err)
				}
				head := stripAnsi(workflowHeaderLine(v, false, 120))
				k, ok := workflow.LookupKind(id)
				if !ok || !strings.Contains(head, k.Title) || !strings.Contains(head, v.Workflow.Title) || strings.Contains(strings.ToLower(head), "deep") != (id == "review-deep") {
					t.Errorf("wrong stored row: %s", head)
				}
				block := depthScreen(strings.Join(workflowBlockLines(v, workflowDetail{}, 180), "\n"))
				for _, a := range v.Running {
					if !strings.Contains(block, workflow.ModelName(a.Assignment.Model)) {
						t.Errorf("stored block lacks %s: %s", a.Assignment.Model, block)
					}
				}
				if v.Task.SpecVersion != 1 || strings.Contains(v.Task.SpecJSON, `"depth"`) || !slices.Contains([]string{"review", "review-deep"}, v.Task.Kind) {
					t.Errorf("old spec changed: %+v", v.Task)
				}
			})
		}
	}
}
