package workflow

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Container is how a check runs in a container: a fresh container of a
// pinned image for every run, removed after it, with the checkout and the
// attempt's artifacts mounted at their own paths (so placeholders and case
// files resolve the same inside and out), the user's ids, and no network
// unless the plan asks for it.
type Container struct {
	// Runtime is the program that starts the container; it takes docker's
	// run, rm and container inspect commands.
	Runtime string `json:"runtime"`
	// Image is the pinned image: name@sha256:<digest> or sha256:<id>.
	Image   string `json:"image"`
	Network bool   `json:"network,omitempty"`
	// ReadOnly are more host paths mounted read only at their own paths:
	// the repository's git directory, the plan's inputs.
	ReadOnly []string `json:"read_only,omitempty"`
}

var (
	pinnedImageRE   = regexp.MustCompile(`^([^\s@]+@)?sha256:[0-9a-f]{64}$`)
	containerNameRE = regexp.MustCompile(`[^A-Za-z0-9_.-]`)
)

// PinnedImage reports whether an image reference names exactly one image:
// a digest, never a tag that can move.
func PinnedImage(ref string) bool { return pinnedImageRE.MatchString(ref) }

// containerName names a run's container after the attempt, the check and
// the run, so it can be found and removed.
func containerName(spec CheckRunSpec, c Check, kind string, run int) string {
	return containerNameRE.ReplaceAllString(fmt.Sprintf("wfcheck-%s-%s-%s-%d", spec.AttemptID, c.Name, kind, run), "_")
}

// argv is the runtime command that runs cmd in a fresh container.
func (ct *Container) argv(name string, spec CheckRunSpec, cmd []string) []string {
	out := []string{ct.Runtime, "run", "--rm", "--init", "--name=" + name,
		fmt.Sprintf("--user=%d:%d", os.Getuid(), os.Getgid()), "--env=HOME=/tmp"}
	if !ct.Network {
		out = append(out, "--network=none")
	}
	out = append(out, "--volume="+spec.Worktree+":"+spec.Worktree, "--volume="+spec.Artifacts+":"+spec.Artifacts)
	for _, p := range ct.ReadOnly {
		out = append(out, "--volume="+p+":"+p+":ro")
	}
	out = append(out, "--workdir="+spec.Worktree, ct.Image)
	return append(out, cmd...)
}

// runtimeExit reports whether an exit code is the runtime's own: the
// container could not be created (125), its command could not be run (126)
// or was not found (127). None of them is a verdict on the product.
func runtimeExit(code int) bool { return code == 125 || code == 126 || code == 127 }

// stoppedExit reports whether a container run ended because its init got
// SIGTERM (143) or SIGKILL (137): a stopped or killed container, an OOM
// kill, a closed session. The suite ended before its verdict, so its
// partial output proves nothing, unless the check's fail_exit_codes names
// the code as a product failure. A crash (134, 139) stays a product failure.
func stoppedExit(c Check, code int) bool {
	return (code == 137 || code == 143) && !slices.Contains(c.FailExitCodes, code)
}

// containerRemoveWait bounds each runtime command of a removal.
var containerRemoveWait = 30 * time.Second

// remove removes a run's container after an abnormal end and reports
// whether it may still exist: only the runtime's own answer that there is
// no such container proves it gone, so an unreachable runtime or a query
// that times out counts as a survivor (its processes may still write to
// the checkout). What the runtime says goes to the run's stderr log.
func (ct *Container) remove(name string, log *os.File) bool {
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), containerRemoveWait)
		defer cancel()
		// #nosec G204 -- the runtime and the name come from the workflow's own spec.
		cmd := exec.CommandContext(ctx, ct.Runtime, args...)
		cmd.Env = gitEnv()
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		_, _ = log.Write(out.Bytes())
		return out.String(), err
	}
	_, _ = run("rm", "--force", name)
	out, err := run("container", "inspect", name)
	if err == nil {
		return true
	}
	lower := strings.ToLower(out)
	return !strings.Contains(lower, "no such container") && !strings.Contains(lower, "no such object")
}
