package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

// gitCmd runs git in dir and returns trimmed stdout. The error carries
// stderr, so a failed step says what git refused.
func gitCmd(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// gitEnv is the environment without the variables that point git at
// another repository, index or object store than cmd.Dir: inherited from a
// hook or an editor they would make a merge or a status read the wrong
// checkout. The user's identity variables stay.
func gitEnv() []string {
	return childenv.ForSelfReexec("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_PREFIX",
		"GIT_GRAFT_FILE", "GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS")
}

// RevParse resolves a revision to a full commit id.
func RevParse(ctx context.Context, dir, rev string) (string, error) {
	return gitCmd(ctx, dir, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
}

// TreeOf returns the tree id of a commit.
func TreeOf(ctx context.Context, dir, commit string) (string, error) {
	return gitCmd(ctx, dir, "rev-parse", "--verify", "--quiet", commit+"^{tree}")
}

// RepoIdentity names a repository independent of the checkout it is read
// from: the absolute common git dir and the oldest root commit.
func RepoIdentity(ctx context.Context, dir string) (string, error) {
	common, err := gitCmd(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	roots, err := gitCmd(ctx, dir, "rev-list", "--max-parents=0", "HEAD")
	if err != nil {
		return "", err
	}
	list := strings.Fields(roots)
	sort.Strings(list)
	root := ""
	if len(list) > 0 {
		root = list[0]
	}
	return common + "#" + root, nil
}

// TopLevel returns the root of the checkout that contains dir.
func TopLevel(ctx context.Context, dir string) (string, error) {
	return gitCmd(ctx, dir, "rev-parse", "--show-toplevel")
}

// worktreeHead returns the HEAD commit of an existing worktree, or "" when
// path is not a git checkout.
func worktreeHead(ctx context.Context, path string) string {
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		return ""
	}
	head, err := gitCmd(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	return head
}

// EnsureBranchWorktree makes path a worktree of repo on branch, creating the
// branch at start when it does not exist. An existing worktree on the same
// branch is kept as it is: a retried step must not move a writer's work.
func EnsureBranchWorktree(ctx context.Context, repo, path, branch, start string) error {
	if worktreeHead(ctx, path) != "" {
		cur, err := gitCmd(ctx, path, "symbolic-ref", "--short", "HEAD")
		if err != nil || cur != branch {
			return fmt.Errorf("worktree %s exists but is not on branch %s", path, branch)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating worktree parent for %s: %w", path, err)
	}
	if _, err := gitCmd(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		_, err = gitCmd(ctx, repo, "worktree", "add", path, branch)
		return err
	}
	_, err := gitCmd(ctx, repo, "worktree", "add", "-b", branch, path, start)
	return err
}

// EnsureDetachedWorktree makes path a detached worktree of repo at commit.
// An existing one at another commit is an error, never silently moved.
func EnsureDetachedWorktree(ctx context.Context, repo, path, commit string) error {
	if head := worktreeHead(ctx, path); head != "" {
		if head != commit {
			return fmt.Errorf("worktree %s is at %s, want %s", path, head, commit)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating worktree parent for %s: %w", path, err)
	}
	_, err := gitCmd(ctx, repo, "worktree", "add", "--detach", path, commit)
	return err
}

// Dirt lists the tracked changes and untracked, not ignored files of a
// checkout, one porcelain line each. Empty means clean.
func Dirt(ctx context.Context, dir string) ([]string, error) {
	out, err := gitCmd(ctx, dir, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}

// TrackedDirt is Dirt without untracked files: changes to versioned inputs.
func TrackedDirt(ctx context.Context, dir string) ([]string, error) {
	out, err := gitCmd(ctx, dir, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}

// Submodule is a pinned submodule commit.
type Submodule struct {
	Path   string `json:"path"`
	Commit string `json:"commit"`
}

// Submodules returns the submodule commits recorded in commit's tree.
func Submodules(ctx context.Context, dir, commit string) ([]Submodule, error) {
	out, err := gitCmd(ctx, dir, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	var subs []Submodule
	for _, entry := range strings.Split(out, "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		f := strings.Fields(meta)
		if len(f) == 3 && f[1] == "commit" {
			subs = append(subs, Submodule{Path: path, Commit: f[2]})
		}
	}
	sort.Slice(subs, func(i, j int) bool { return subs[i].Path < subs[j].Path })
	return subs, nil
}

// DiffPatch returns the patch from base to candidate.
func DiffPatch(ctx context.Context, dir, base, candidate string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "diff", "--binary", base, candidate)
	cmd.Dir, cmd.Env = dir, gitEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git diff %s %s: %w: %s", base, candidate, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// IsAncestor reports whether a is an ancestor of (or equal to) b.
func IsAncestor(ctx context.Context, dir, a, b string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", a, b)
	cmd.Dir, cmd.Env = dir, gitEnv()
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %w", a, b, err)
}

// ErrMergeConflict means the candidate does not merge cleanly.
var ErrMergeConflict = errors.New("merge conflict")

// MergeInto merges commit into the branch checked out at dir with a merge
// commit and returns the resulting HEAD; a commit dir already contains is a
// no-op. The commit is made with the user's own git identity. A conflict
// aborts the merge, leaves dir as it was and returns ErrMergeConflict with
// the conflicting paths.
func MergeInto(ctx context.Context, dir, commit, message string) (string, error) {
	head, err := gitCmd(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if ok, err := IsAncestor(ctx, dir, commit, head); err != nil {
		return "", err
	} else if ok {
		return head, nil // already contains it
	}
	if _, err := gitCmd(ctx, dir, "merge", "--no-ff", "--no-edit", "-m", message, commit); err != nil {
		conflicts, _ := gitCmd(ctx, dir, "diff", "--name-only", "--diff-filter=U")
		_, _ = gitCmd(ctx, dir, "merge", "--abort")
		if conflicts != "" {
			return "", fmt.Errorf("%w: %s", ErrMergeConflict, strings.ReplaceAll(conflicts, "\n", ", "))
		}
		return "", err
	}
	return gitCmd(ctx, dir, "rev-parse", "HEAD")
}
