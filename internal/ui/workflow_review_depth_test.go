package ui

import (
	"context"
	"fmt"
	"regexp"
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

// reviewRows is what the picker shows of the review kinds: the rows from
// the first of them to the first row of another kind.
func reviewRows(t *testing.T, view string, cat []workflow.Kind) string {
	t.Helper()
	var rows []string
	for _, row := range strings.Split(view, "\n") {
		row = strings.TrimPrefix(depthScreen(row), "› ")
		for _, k := range cat {
			if k.Family != workflow.FamilyReview && len(rows) > 0 && strings.HasPrefix(row, k.Title+" ") {
				return strings.Join(rows, " ")
			}
		}
		if len(rows) > 0 || strings.HasPrefix(row, "Review ") {
			rows = append(rows, row)
		}
	}
	t.Errorf("no review followed by another kind in %s", view)
	return ""
}

// depthSections is what a text says under the name of each depth: from a
// mention of one to the next mention of any.
func depthSections(text string) map[string]string {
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
					sections := depthSections(reviewRows(t, view, cat))
					regular, _ := workflow.LookupKind("review")
					deep, _ := workflow.LookupKind("review-deep")
					for name, kinds := range map[string][2]workflow.Kind{"regular": {regular, deep}, "deep": {deep, regular}} {
						own, other := kinds[0], kinds[1]
						for _, s := range []string{own.Agents(), own.Price} {
							if !strings.Contains(sections[name], s) {
								t.Errorf("the text under %s lacks %q: %q", name, s, sections[name])
							}
						}
						for _, s := range []string{other.Agents(), other.Price} {
							if strings.Contains(sections[name], s) {
								t.Errorf("the text under %s gives the other depth's %q: %q", name, s, sections[name])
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

// assertFormShows checks that the form gives the price and the agents of one
// configuration, once and together, and nothing that only the other has. A
// value that is no depth (want "") has neither.
func assertFormShows(t *testing.T, d *workflowDialog, typed, want string) {
	t.Helper()
	view := depthScreen(d.View())
	own, _ := workflow.LookupKind(want)
	if block := own.Price + " " + own.Agents(); want != "" && strings.Count(view, block) != 1 {
		t.Errorf("with %q typed the form does not show %q once: %s", typed, block, view)
	}
	for _, id := range []string{"review", "review-deep"} {
		k, _ := workflow.LookupKind(id)
		for _, s := range append(strings.Split(k.Agents(), ", "), k.Price) {
			if !strings.Contains(own.Price+" "+own.Agents(), s) && strings.Contains(view, s) {
				t.Errorf("with %q typed the form shows %q of %s: %s", typed, s, id, view)
			}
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
			if !regexp.MustCompile(`(default|empty)[^,;()]*\bregular\b|\bregular\b\s*\(?(the )?(default|empty)`).MatchString(placeholder) ||
				regexp.MustCompile(`(default|empty)[^,;()]*\bdeep\b|\bdeep\b\s*\(?(the )?(default|empty)`).MatchString(placeholder) {
				t.Errorf("placeholder does not say that an empty depth is regular: %q", placeholder)
			}
			repo := t.TempDir()
			wfGit(t, repo, "init", "-q", "-b", "main")
			wfGit(t, repo, "commit", "-q", "--allow-empty", "-m", "initial")
			wfTypeInto(d, wfFieldProject, repo)
			wfTypeInto(d, wfFieldGoal, "Inspect the change")
			d.setFocus(index)
			// The same form follows every change of the field.
			for _, typed := range [][2]string{{"", "review"}, {"deep", "review-deep"}, {"regular", "review"}, {"extra", ""}, {"deep", "review-deep"}, {tc.input, tc.want}} {
				p.Update(tea.KeyMsg{Type: tea.KeyCtrlU})
				p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(typed[0])})
				if got := d.input(wfFieldDepth).Value(); got != typed[0] {
					t.Fatalf("typed %q, the field holds %q", typed[0], got)
				}
				assertFormShows(t, d, typed[0], typed[1])
			}
			if tc.want == "" {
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
				assertFormShows(t, p.dialog, tc.input, "")
				return
			}
			k, _ := workflow.LookupKind(tc.want)
			_, cmd := p.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
			if cmd == nil {
				t.Fatal("submit returned no command")
			}
			assertFormShows(t, d, tc.input, tc.want)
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
				reviewfixture.Load(t, db.DB(), id, reviewfixture.States[state], "wfexample", c.Root, t.TempDir(), "base", "head")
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
				shown := map[string]string{"active": "running · review", "paused": "paused · review", "blocked": "blocked · report",
					"waiting_input": "waiting for you · arbitrate", "ready_for_user": "ready for you", "cancelled": "cancelled"}[state]
				if !strings.HasSuffix(strings.TrimSpace(head), " "+shown) {
					t.Errorf("stored row does not end with %q: %s", shown, head)
				}
				if state != "ready_for_user" && !strings.Contains(block, v.Workflow.Reason) {
					t.Errorf("stored block lacks the reason %q: %s", v.Workflow.Reason, block)
				}
				for _, a := range v.Attempts {
					step := fmt.Sprintf("%s (%s) · %s", workflow.ModelName(a.Assignment.Model), a.Assignment.Effort, a.SessionTitle)
					if !a.ExecState.Terminal() && !strings.Contains(block, step) {
						t.Errorf("stored block lacks the step %q: %s", step, block)
					}
				}
				if v.Task.SpecVersion != 1 || strings.Contains(v.Task.SpecJSON, `"depth"`) || !slices.Contains([]string{"review", "review-deep"}, v.Task.Kind) {
					t.Errorf("old spec changed: %+v", v.Task)
				}
			})
		}
	}
}
