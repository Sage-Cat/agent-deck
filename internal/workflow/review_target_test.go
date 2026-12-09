package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// commitFileT commits a file named after msg and returns the new commit.
func commitFileT(t *testing.T, repo, msg string) string {
	t.Helper()
	writeT(t, filepath.Join(repo, strings.ReplaceAll(msg, " ", "_")+".txt"), msg+"\n")
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", msg)
	return gitT(t, repo, "rev-parse", "HEAD")
}

func scopeT(t *testing.T, repo, target string) reviewScope {
	t.Helper()
	s, err := resolveReviewScope(context.Background(), repo, target)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wantChange(t *testing.T, s reviewScope, against, base string) {
	t.Helper()
	if s.Against != against || s.Base != base {
		t.Fatalf("scope %+v, want a change against %s from %.12s", s, against, base)
	}
}

func TestReviewScope_BranchIsComparedWithTheMainLine(t *testing.T) {
	repo := newRepo(t)
	fork := gitT(t, repo, "rev-parse", "main")
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	head := commitFileT(t, repo, "t1")
	gitT(t, repo, "checkout", "-q", "main")
	commitFileT(t, repo, "m1") // the main line moves on
	s := scopeT(t, repo, "topic")
	wantChange(t, s, "main", fork)
	if s.Head != head {
		t.Fatalf("head %s, want the branch tip %s", s.Head, head)
	}
}

func TestReviewScope_StackedBranchIsComparedWithItsParent(t *testing.T) {
	repo := newRepo(t)
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	t1 := commitFileT(t, repo, "t1")
	gitT(t, repo, "checkout", "-q", "-b", "topic2")
	commitFileT(t, repo, "t2")
	wantChange(t, scopeT(t, repo, "topic2"), "topic", t1)
}

func TestReviewScope_RebaseOntoAnotherBranchMovesTheBase(t *testing.T) {
	repo := newRepo(t)
	gitT(t, repo, "checkout", "-q", "-b", "topic2")
	commitFileT(t, repo, "t2")
	gitT(t, repo, "checkout", "-q", "main")
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	t1 := commitFileT(t, repo, "t1")
	gitT(t, repo, "checkout", "-q", "topic2")
	gitT(t, repo, "rebase", "-q", "topic")
	wantChange(t, scopeT(t, repo, "topic2"), "topic", t1)
}

// A fixup rebase onto the branch's own history keeps its base, and a backup
// of the branch made before it is never taken for the base.
func TestReviewScope_FixupRebaseAndBackupsKeepTheBase(t *testing.T) {
	repo := newRepo(t)
	fork := gitT(t, repo, "rev-parse", "main")
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	commitFileT(t, repo, "t1")
	commitFileT(t, repo, "t2")
	gitT(t, repo, "branch", "backup/topic")
	writeT(t, filepath.Join(repo, "t2.txt"), "t2 fixed\n")
	gitT(t, repo, "commit", "-q", "-am", "fixup! t2")
	gitT(t, repo, "-c", "sequence.editor=true", "rebase", "-q", "-i", "--autosquash", "HEAD~2")
	wantChange(t, scopeT(t, repo, "topic"), "main", fork)
}

// Rebasing onto its own remote branch (a pull) does not make the remote
// branch the base.
func TestReviewScope_PullOfItsOwnRemoteIsNotTheBase(t *testing.T) {
	repo := newRepo(t)
	fork := gitT(t, repo, "rev-parse", "main")
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	commitFileT(t, repo, "t1")
	gitT(t, repo, "checkout", "-q", "-b", "other")
	remote := commitFileT(t, repo, "r1") // someone else's push to topic
	gitT(t, repo, "remote", "add", "origin", repo)
	gitT(t, repo, "update-ref", "refs/remotes/origin/topic", remote)
	gitT(t, repo, "checkout", "-q", "topic")
	gitT(t, repo, "branch", "-q", "-D", "other")
	commitFileT(t, repo, "t2")
	gitT(t, repo, "rebase", "-q", "origin/topic")
	wantChange(t, scopeT(t, repo, "topic"), "main", fork)
}

// Main merged into the branch, or the branch reset onto a newer main: the
// main line shares more with the branch than where it was created, and its
// commits stay out of the change.
func TestReviewScope_MainLineNearerThanTheRecordedBase(t *testing.T) {
	repo := newRepo(t)
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	commitFileT(t, repo, "t1")
	gitT(t, repo, "checkout", "-q", "main")
	commitFileT(t, repo, "m1")
	m2 := commitFileT(t, repo, "m2")
	gitT(t, repo, "checkout", "-q", "topic")
	gitT(t, repo, "merge", "-q", "--no-edit", "main")
	commitFileT(t, repo, "t2")
	wantChange(t, scopeT(t, repo, "topic"), "main", m2)

	// Someone rebased the branch onto a newer main; it was reset to that.
	gitT(t, repo, "checkout", "-q", "-b", "other", "main")
	m3 := commitFileT(t, repo, "m3")
	gitT(t, repo, "checkout", "-q", "main")
	gitT(t, repo, "merge", "-q", "--ff-only", "other")
	gitT(t, repo, "checkout", "-q", "-b", "rebased", "main")
	commitFileT(t, repo, "t3")
	gitT(t, repo, "checkout", "-q", "topic")
	gitT(t, repo, "reset", "-q", "--hard", "rebased")
	gitT(t, repo, "branch", "-q", "-D", "other", "rebased")
	wantChange(t, scopeT(t, repo, "topic"), "main", m3)
}

// rebase --onto below the old base moves the base down to the new one.
func TestReviewScope_RebaseOntoBelowTheBaseMovesIt(t *testing.T) {
	repo := newRepo(t)
	gitT(t, repo, "checkout", "-q", "-b", "a")
	a := commitFileT(t, repo, "A")
	gitT(t, repo, "checkout", "-q", "-b", "b")
	commitFileT(t, repo, "B")
	gitT(t, repo, "checkout", "-q", "-b", "c")
	commitFileT(t, repo, "C")
	gitT(t, repo, "rebase", "-q", "--onto", "a", "b", "c")
	wantChange(t, scopeT(t, repo, "c"), "a", a)
}

// A renamed branch keeps what its reflog says under the old name.
func TestReviewScope_RenamedBranchKeepsItsBase(t *testing.T) {
	repo := newRepo(t)
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	t1 := commitFileT(t, repo, "t1")
	gitT(t, repo, "checkout", "-q", "-b", "topic2", "main")
	commitFileT(t, repo, "t2")
	gitT(t, repo, "rebase", "-q", "topic")
	gitT(t, repo, "branch", "-m", "topic2", "topic3")
	wantChange(t, scopeT(t, repo, "topic3"), "topic", t1)
}

// git before 2.26 wrote "rebase finished: ..." for a finished rebase.
func TestReviewScope_ReadsTheOldRebaseEntry(t *testing.T) {
	repo := newRepo(t)
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	t1 := commitFileT(t, repo, "t1")
	gitT(t, repo, "checkout", "-q", "-b", "topic2", "main")
	t2 := commitFileT(t, repo, "t2")
	gitT(t, repo, "checkout", "-q", "-b", "tmp", "topic")
	gitT(t, repo, "cherry-pick", t2)
	moved := gitT(t, repo, "rev-parse", "HEAD")
	gitT(t, repo, "checkout", "-q", "main")
	gitT(t, repo, "branch", "-q", "-D", "tmp")
	gitT(t, repo, "update-ref", "-m", "rebase finished: refs/heads/topic2 onto "+t1, "refs/heads/topic2", moved)
	wantChange(t, scopeT(t, repo, "topic2"), "topic", t1)
}

// A branch and a tag of the same name: the branch is reviewed.
func TestReviewScope_BranchWinsOverATagOfTheSameName(t *testing.T) {
	repo := newRepo(t)
	fork := gitT(t, repo, "rev-parse", "main")
	gitT(t, repo, "tag", "topic", "main")
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	head := commitFileT(t, repo, "t1")
	s := scopeT(t, repo, "topic")
	wantChange(t, s, "main", fork)
	if s.Head != head {
		t.Fatalf("head %.12s, want the branch tip %.12s, not the tag", s.Head, head)
	}
}

// The main line itself, a tag, an empty target and any text are reviewed as
// they are: no base, no diff.
func TestReviewScope_EverythingElseIsReviewedAsItIs(t *testing.T) {
	repo := newRepo(t)
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	head := commitFileT(t, repo, "t1")
	main := gitT(t, repo, "rev-parse", "main")
	gitT(t, repo, "tag", "v1", "main")
	gitT(t, repo, "tag", "2025", "main")
	for _, tt := range []struct{ target, head string }{
		{"main", main},
		{"v1", main},
		{"2025", main}, // a short tag of digits is still the tag
		{main, main},
		{main[:12], main},
		{main[:6], head}, // a short hex word is text, not an abbreviated commit
		{"", head},
		{"the CI pipeline of yesterday and its logs in /var/log/ci", head},
		{"build.log", head},
		{"--all", head}, // never handed to git as an option
	} {
		s := scopeT(t, repo, tt.target)
		if s.Base != "" || s.Head != tt.head || s.Against != "" {
			t.Errorf("target %q: scope %+v, want the subject at %.12s", tt.target, s, tt.head)
		}
	}
}

func TestReviewScope_RefusesABranchWithNothingOfItsOwn(t *testing.T) {
	repo := newRepo(t)
	gitT(t, repo, "checkout", "-q", "-b", "topic")
	ctx := context.Background()
	if _, err := resolveReviewScope(ctx, repo, "topic"); err == nil || !strings.Contains(err.Error(), "nothing to review") {
		t.Fatalf("a branch without commits of its own: err %v, want nothing to review", err)
	}
}

// A review of a subject hands the agents the text and the project, and no
// diff; the report and the prompts say so.
func TestReview_SubjectIsReviewedWithoutADiff(t *testing.T) {
	h, _ := newReviewHarness(t)
	w, err := h.c.Create(context.Background(), CreateOptions{Repo: h.repo, Kind: KindReview,
		TargetRef: "the timer logs in /var/log/timer", Goal: "find why the timer fires twice"})
	if err != nil {
		t.Fatal(err)
	}
	if w.BaseCommit != "" || w.TargetRef != "the timer logs in /var/log/timer" {
		t.Fatalf("workflow target %q base %q, want the subject and no base", w.TargetRef, w.BaseCommit)
	}
	if got := h.run(w.ID, 20); got.State != StateReady {
		t.Fatalf("state %s (%s), want ready", got.State, got.Reason)
	}
	ctxDir := h.c.reviewContextDir(w)
	task, err := os.ReadFile(filepath.Join(ctxDir, "task.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Subject: the timer logs in /var/log/timer", h.repo} {
		if !strings.Contains(string(task), want) {
			t.Errorf("task.md lacks %q:\n%s", want, task)
		}
	}
	if _, err := os.Stat(filepath.Join(ctxDir, "diff.patch")); !os.IsNotExist(err) {
		t.Errorf("a subject got a diff: %v", err)
	}
	var prompt []byte
	for _, l := range launchesWithPrefix(h.f, "") {
		if strings.Contains(l.Title, "-review-") {
			if prompt, err = os.ReadFile(l.MessageFile); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	p := string(prompt)
	if strings.Contains(p, "diff.patch") || !strings.Contains(p, "The project directory") || !strings.Contains(p, h.repo) ||
		!strings.Contains(p, "Judge the subject") {
		t.Errorf("peer prompt does not describe a subject review:\n%s", p)
	}
	r, err := h.c.BuildReport(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if md := r.Markdown(); !strings.Contains(md, "subject: the timer logs") || !strings.Contains(md, "no diff") {
		t.Errorf("report header:\n%s", md)
	}
}

// A code workflow's target is still the branch its result goes to.
func TestCodeKind_TargetMustBeABranch(t *testing.T) {
	h := newHarness(t)
	_, err := h.c.Create(context.Background(), CreateOptions{Kind: KindCode, Repo: h.repo, TargetRef: "the timer logs",
		Goal: "fix it", Profile: Profile{Name: "test", Checks: []Check{goodCheck}}})
	if err == nil || !strings.Contains(err.Error(), "does not resolve") {
		t.Fatalf("err %v, want the target refused", err)
	}
}
