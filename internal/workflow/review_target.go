package workflow

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// reviewScope is what a review looks at, decided once when it is created.
// A change has a base: the agents get the diff from Base to Head. A subject
// has none: the agents get the project at Head and the text the user gave,
// which can name anything (files, logs, artifacts, a pipeline, a
// hypothesis, the whole project).
type reviewScope struct {
	Head string // the commit the agents' checkouts hold
	Base string // the merge base of a change; "" for a subject
	// Against names the base of a change: the branch the target is based
	// on, or a commit; "" for a subject.
	Against string
}

func (s reviewScope) kind() string {
	if s.Base == "" {
		return "subject"
	}
	return "change"
}

// ReviewSubject is how a review's target reads in messages: an empty
// target is the whole project.
func ReviewSubject(target string) string {
	if strings.TrimSpace(target) == "" {
		return "the whole project"
	}
	return target
}

// resolveReviewScope reads what a review looks at. A branch is a change,
// compared with the branch it is based on (branchBase). Everything else is
// a subject, reviewed as it is: an empty target (the whole project), the
// main line, a tag or commit, a branch with no base, and any text.
func resolveReviewScope(ctx context.Context, repo, target string) (reviewScope, error) {
	target = strings.TrimSpace(target)
	head, full, ok := resolveTarget(ctx, repo, target)
	if !ok { // the whole project, or text naming something else
		head, err := RevParse(ctx, repo, "HEAD")
		if err != nil {
			return reviewScope{}, fmt.Errorf("the project at %s has no commit to check out: %w", repo, err)
		}
		return reviewScope{Head: head}, nil
	}
	name, commit, found, err := branchBase(ctx, repo, full, head)
	if err != nil {
		return reviewScope{}, err
	}
	if !found {
		return reviewScope{Head: head}, nil
	}
	return changeScope(ctx, repo, target, head, name, commit)
}

// resolveTarget resolves text the user wrote to a commit and, when it names
// a ref, its full name; a branch wins over a tag of the same name. Text
// that could be read as an option, that holds spaces (a ":/message"
// search) or that is a short hex word ("cafe") naming no branch or tag is
// never a commit here: it is a subject.
func resolveTarget(ctx context.Context, repo, text string) (commit, full string, ok bool) {
	if text == "" || strings.HasPrefix(text, "-") || strings.ContainsAny(text, " \t\r\n") {
		return "", "", false
	}
	for _, prefix := range []string{"refs/heads/", "refs/tags/"} {
		if c, err := RevParse(ctx, repo, prefix+text); err == nil {
			return c, prefix + text, true
		}
	}
	if len(text) < 7 && strings.Trim(text, "0123456789abcdefABCDEF") == "" {
		return "", "", false
	}
	c, err := RevParse(ctx, repo, text)
	if err != nil {
		return "", "", false
	}
	full, _ = gitCmd(ctx, repo, "rev-parse", "--symbolic-full-name", text)
	return c, full, true
}

func changeScope(ctx context.Context, repo, targetName, head, baseName, baseCommit string) (reviewScope, error) {
	base, err := gitCmd(ctx, repo, "merge-base", baseCommit, head)
	if err != nil {
		return reviewScope{}, fmt.Errorf("%s and its base %s have no common history: %w", targetName, baseName, err)
	}
	if base == head {
		return reviewScope{}, fmt.Errorf("%s has no commits beyond its base %s: nothing to review (leave the target empty to review the whole project)", targetName, baseName)
	}
	return reviewScope{Head: head, Base: base, Against: baseName}, nil
}

// defaultBranchNames are the names of a repository's main line, next to
// what a remote's HEAD points at.
var defaultBranchNames = []string{"main", "master"}

// rebaseOnto matches the reflog entry a finished rebase leaves on the
// branch: "rebase (finish): refs/heads/x onto <commit>", also after
// "rebase -i" and "pull --rebase", and "rebase finished: ..." of git before
// 2.26. The ref is the branch's name at the time: it may have been renamed.
var rebaseOnto = regexp.MustCompile(`(?:\(finish\)|finished): refs/heads/\S+ onto ([0-9a-f]{7,64})$`)

// gitRef is one branch of the repository.
type gitRef struct {
	full  string // refs/heads/x or refs/remotes/origin/x
	short string // x, without the remote
	tip   string
}

func (r gitRef) local() bool { return strings.HasPrefix(r.full, "refs/heads/") }

// display is the name a person uses: x or origin/x.
func (r gitRef) display() string {
	if r.local() {
		return strings.TrimPrefix(r.full, "refs/heads/")
	}
	return strings.TrimPrefix(r.full, "refs/remotes/")
}

// branchRefs reads the branches of repo and the names of its main line.
type branchRefs struct {
	all      []gitRef
	defaults map[string]bool // short names of the main line
}

func readBranchRefs(ctx context.Context, repo string) (branchRefs, error) {
	remotesOut, err := gitCmd(ctx, repo, "remote")
	if err != nil {
		return branchRefs{}, err
	}
	remotes := strings.Fields(remotesOut)
	// Longest first, so remote "a/b" wins over "a" for refs/remotes/a/b/x.
	sort.Slice(remotes, func(i, j int) bool { return len(remotes[i]) > len(remotes[j]) })
	// NUL-separated: gitCmd trims the output, which would cut a trailing
	// empty field off the last line.
	out, err := gitCmd(ctx, repo, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", "refs/heads", "refs/remotes")
	if err != nil {
		return branchRefs{}, err
	}
	refs := branchRefs{defaults: map[string]bool{}}
	for _, n := range defaultBranchNames {
		refs.defaults[n] = true
	}
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(line, "\x00")
		if len(parts) != 3 {
			continue
		}
		r := gitRef{full: parts[0], short: shortBranch(parts[0], remotes), tip: parts[1]}
		if parts[2] != "" { // a remote's HEAD: it names the main line
			refs.defaults[shortBranch(parts[2], remotes)] = true
			continue
		}
		refs.all = append(refs.all, r)
	}
	return refs, nil
}

// shortBranch is a branch's name without refs/heads/ or the remote.
func shortBranch(full string, remotes []string) string {
	if s, ok := strings.CutPrefix(full, "refs/heads/"); ok {
		return s
	}
	s := strings.TrimPrefix(full, "refs/remotes/")
	for _, r := range remotes {
		if rest, ok := strings.CutPrefix(s, r+"/"); ok {
			return rest
		}
	}
	if _, rest, ok := strings.Cut(s, "/"); ok { // a remote no longer configured
		return rest
	}
	return s
}

// branchBase finds the branch a branch under review is based on: the main
// line (main or master) or the branch it was rebased onto. full is the
// target's full ref name. It returns the name to show and a commit whose
// merge base with head is the base. found is false when the target is not
// a branch, is the main line itself, or nothing fits: then the target is
// reviewed as it is.
//
// A local branch's reflog says where it was created and onto what it was
// rebased (reflogBase). When the main line shares more with the branch
// than that, because main was merged into it or the branch was reset onto
// a newer main, the main line is the base. Without a usable reflog the
// base is the nearest main line.
func branchBase(ctx context.Context, repo, full, head string) (name, commit string, found bool, err error) {
	if !strings.HasPrefix(full, "refs/heads/") && !strings.HasPrefix(full, "refs/remotes/") {
		return "", "", false, nil // a tag, a commit, HEAD: reviewed as it is
	}
	refs, err := readBranchRefs(ctx, repo)
	if err != nil {
		return "", "", false, err
	}
	var self gitRef
	for _, r := range refs.all {
		if r.full == full {
			self = r
		}
	}
	if self.full == "" || refs.defaults[self.short] {
		return "", "", false, nil
	}
	mainName, mainBase, onMain := nearestMainLine(ctx, repo, refs, self, head)
	recorded := ""
	if self.local() {
		if recorded, err = reflogBase(ctx, repo, refs, self, head); err != nil {
			return "", "", false, err
		}
	}
	switch {
	case recorded == "" && !onMain:
		return "", "", false, nil
	case recorded == "", onMain && recorded != mainBase && isAncestor(ctx, repo, recorded, mainBase):
		return mainName, mainBase, true, nil
	}
	name, _, err = baseName(ctx, repo, refs, self, recorded, head)
	if err != nil {
		return "", "", false, err
	}
	if name == "" {
		name = recorded // the base is on no branch any more
	}
	return name, recorded, true, nil
}

func isAncestor(ctx context.Context, repo, a, b string) bool {
	ok, err := IsAncestor(ctx, repo, a, b)
	return err == nil && ok
}

// reflogBase replays the branch's reflog, oldest entry first, and returns
// the commit its base is at, or "" when the reflog does not say. The base
// is where the branch was created, then where each rebase put it. A rebase
// within the branch's own commits (fixup, autosquash) and a pull of its own
// remote branch leave it where it was; a rebase onto any other commit,
// also one below the base (rebase --onto), moves it.
func reflogBase(ctx context.Context, repo string, refs branchRefs, self gitRef, head string) (string, error) {
	out, err := gitCmd(ctx, repo, "reflog", "show", "--format=%H%x09%gs", self.full)
	if err != nil {
		return "", nil // no reflog: the main line decides
	}
	lines := strings.Split(out, "\n")
	base := ""
	for i := len(lines) - 1; i >= 0; i-- {
		value, subject, ok := strings.Cut(lines[i], "\t")
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(subject, "branch: Created from "):
			base = value
			if sameBranch(refs, self, strings.TrimPrefix(subject, "branch: Created from ")) {
				base = "" // made from its own remote branch: its base is not known here
			}
		case strings.HasPrefix(subject, "clone: "):
			base = ""
		default:
			m := rebaseOnto.FindStringSubmatch(subject)
			if m == nil {
				continue
			}
			onto := m[1]
			if i+1 < len(lines) {
				prev, _, _ := strings.Cut(lines[i+1], "\t")
				if isAncestor(ctx, repo, onto, prev) && (base == "" || isAncestor(ctx, repo, base, onto)) {
					continue // rebased within its own commits: the base did not move
				}
			}
			name, ownRemote, err := baseName(ctx, repo, refs, self, onto, value)
			if err != nil {
				return "", err
			}
			if name == "" && ownRemote {
				continue // a pull of its own remote branch
			}
			base = onto
		}
	}
	if base == "" || !isAncestor(ctx, repo, base, head) {
		return "", nil
	}
	return base, nil
}

// sameBranch reports whether name is self or another copy of it, such as
// its remote branch.
func sameBranch(refs branchRefs, self gitRef, name string) bool {
	for _, r := range refs.all {
		if r.short == self.short && (r.display() == name || r.full == name) {
			return true
		}
	}
	return name == self.short
}

// baseName names base, as the base of the branch at tip, by a branch that
// holds base but not the branch's own commits after it: the main line
// first, local before remote. ownRemote reports that only a copy of the
// branch itself holds it.
func baseName(ctx context.Context, repo string, refs branchRefs, self gitRef, base, tip string) (string, bool, error) {
	args := []string{"for-each-ref", "--format=%(refname)", "--contains", base}
	if base != tip {
		path, err := gitCmd(ctx, repo, "rev-list", "--ancestry-path", "--reverse", base+".."+tip)
		if err != nil {
			return "", false, err
		}
		if first, _, _ := strings.Cut(path, "\n"); first != "" {
			args = append(args, "--no-contains", first)
		}
	}
	out, err := gitCmd(ctx, repo, append(args, "refs/heads", "refs/remotes")...)
	if err != nil {
		return "", false, err
	}
	holds := map[string]bool{}
	for _, f := range strings.Fields(out) {
		holds[f] = true
	}
	var cands []gitRef
	ownRemote := false
	for _, r := range refs.all {
		switch {
		case !holds[r.full] || r.full == self.full:
		case r.short == self.short:
			ownRemote = true
		default:
			cands = append(cands, r)
		}
	}
	if len(cands) == 0 {
		return "", ownRemote, nil
	}
	sortBaseCandidates(refs, cands)
	return cands[0].display(), false, nil
}

// sortBaseCandidates puts the main line first, then local branches, then
// the rest by name.
func sortBaseCandidates(refs branchRefs, cands []gitRef) {
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if da, db := refs.defaults[a.short], refs.defaults[b.short]; da != db {
			return da
		}
		if a.local() != b.local() {
			return a.local()
		}
		return a.display() < b.display()
	})
}

// nearestMainLine is the main-line branch, local or remote, whose merge
// base with head is nearest to head, and that merge base.
func nearestMainLine(ctx context.Context, repo string, refs branchRefs, self gitRef, head string) (name, base string, found bool) {
	var lines []gitRef
	for _, r := range refs.all {
		if refs.defaults[r.short] && r.short != self.short {
			lines = append(lines, r)
		}
	}
	sortBaseCandidates(refs, lines)
	bestDist := -1
	for _, r := range lines {
		mb, err := gitCmd(ctx, repo, "merge-base", r.tip, head)
		if err != nil {
			continue
		}
		n, err := gitCmd(ctx, repo, "rev-list", "--count", mb+".."+head)
		if err != nil {
			continue
		}
		dist, err := strconv.Atoi(n)
		if err != nil {
			continue
		}
		if bestDist < 0 || dist < bestDist {
			name, base, bestDist = r.display(), mb, dist
		}
	}
	return name, base, bestDist >= 0
}
