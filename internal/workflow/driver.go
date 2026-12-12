package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Each workflow has its own driver: one process that runs its steps, holds
// its driver lock (<Root>/<id>/driver.lock) until the workflow is finished,
// and records its pid and version there. `agent-deck workflow run <id>` is
// that process; creating a workflow starts it in the background, and a TUI
// starts it again when it is gone (a reboot, a crash). A build that does
// not know a workflow's kind or spec version never drives it, so an older
// agent-deck cannot hold up a workflow a newer one created.

// BuildVersion is this agent-deck's version, written to the driver lock so
// status can say which build drives a workflow. main sets it.
var BuildVersion = "dev"

// maxSpecVersion is the newest task spec version this build can drive.
const maxSpecVersion = 1

// driverLockWait is how long a starting driver retries its lock: a probe
// (DriverOf) holds it shared for a moment, which must not turn a driver away.
const driverLockWait = 2 * time.Second

var (
	// ErrDriverBusy means another process already drives the workflow.
	ErrDriverBusy = errors.New("another process drives this workflow")
	// ErrLegacyController means an agent-deck from before per-workflow
	// drivers runs every workflow of the profile and must be quit first.
	ErrLegacyController = errors.New("an older agent-deck (a TUI or `workflow run` started before this version) drives every workflow of this profile; quit it so each workflow gets its own driver")
)

// Driver says who runs a workflow's steps.
type Driver struct {
	// Checked is true when the driver was looked up (DriverOf); a zero
	// Driver says nothing.
	Checked bool
	// Running is true while a driver holds the workflow's lock.
	Running bool
	// Started is true right after this process started a driver.
	Started bool
	PID     int
	Version string
	// Blocked says why no driver of this build can run: the kind or spec
	// is too new, or an older agent-deck drives the whole profile.
	Blocked string
	// Done is true when the workflow is finished and needs no driver.
	Done bool
}

// String is the driver as status shows it.
func (d Driver) String() string {
	switch {
	case d.Running && d.PID > 0:
		return fmt.Sprintf("running (pid %d, %s)", d.PID, d.Version)
	case d.Running:
		return "running"
	case d.Started:
		return "starting"
	case d.Blocked != "":
		return "not running: " + d.Blocked
	case d.Done:
		return "not needed: the workflow is finished"
	}
	return "not running"
}

// CanDrive reports whether this build can run the task's steps, and why not.
func CanDrive(t *Task) (bool, string) {
	switch {
	case t.SpecVersion > maxSpecVersion:
		return false, fmt.Sprintf("its spec version %d is newer than this agent-deck (%s) reads; use a newer agent-deck", t.SpecVersion, BuildVersion)
	case !knownKind(t.Kind):
		return false, fmt.Sprintf("this agent-deck (%s) does not know the %q workflow; use a newer agent-deck", BuildVersion, t.Kind)
	}
	return true, ""
}

func knownKind(kind string) bool {
	switch kind {
	case "", KindCode, "feature", "bugfix", "refactor", "docs":
		return true
	}
	return IsCatalogKind(kind)
}

// finished reports whether a workflow has nothing left to drive: cancelled,
// failed or with its result ready. A retry of a failed workflow starts a
// new driver.
func finished(w *Workflow) bool {
	return w.State == StateCancelled || w.State == StateFailed || w.State == StateReady
}

// driverDone reports whether a workflow needs no driver: it is finished
// and, when its result is ready or it was cancelled, no step of it still
// holds a lease. A research job's device lease can outlast the workflow
// while its agent ends its turn or its session stops, and only a pass of
// the driver frees it (for a cancelled one, after stopping the session
// again).
func (c *Controller) driverDone(w *Workflow) bool {
	return finished(w) && !c.leaseOutlives(w)
}

// leaseOutlives reports whether a workflow whose result is ready, or a
// research workflow that was cancelled (a pass frees the lease of a step
// whose session has stopped), still holds a lease; when that cannot be
// read, it does.
func (c *Controller) leaseOutlives(w *Workflow) bool {
	switch w.State {
	case StateReady:
	case StateCancelled:
		tasks, err := c.Store.View().Tasks(w.ID)
		if err != nil {
			return true
		}
		if len(tasks) == 0 || !IsResearchKind(tasks[0].Kind) {
			return false
		}
	default:
		return false
	}
	leases, err := c.Store.View().Leases()
	if err != nil {
		return true
	}
	for _, l := range leases {
		if l.WorkflowID == w.ID {
			return true
		}
	}
	return false
}

func (c *Controller) driverLockPath(id string) string {
	return filepath.Join(c.Root, id, "driver.lock")
}

// lockDriver takes the workflow's driver lock and records this process in
// it. ok is false when another process holds it.
func (c *Controller) lockDriver(id string) (release func(), ok bool, err error) {
	path := c.driverLockPath(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, fmt.Errorf("creating workflow dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("opening driver lock: %w", err)
	}
	deadline := time.Now().Add(driverLockWait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("taking driver lock: %w", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(fmt.Sprintf("%d %s\n", os.Getpid(), BuildVersion)), 0)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true, nil
}

// lockProfileShared holds the profile's old controller lock shared, as every
// driver does: an agent-deck from before per-workflow drivers takes it
// exclusively to drive every workflow, so while it runs no driver starts,
// and once a driver runs it finds the lock taken and drives nothing.
func (c *Controller) lockProfileShared() (release func(), ok bool, err error) {
	if err := os.MkdirAll(c.Root, 0o755); err != nil {
		return nil, false, fmt.Errorf("creating workflow dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(c.Root, "controller.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("opening profile controller lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("taking profile controller lock: %w", err)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true, nil
}

// legacyHolds reports whether an older agent-deck drives the whole profile.
func (c *Controller) legacyHolds() bool {
	release, ok, err := c.lockProfileShared()
	if err != nil {
		return false
	}
	if ok {
		release()
	}
	return !ok
}

// DriverOf says who drives workflow w, without disturbing a driver.
func (c *Controller) DriverOf(w *Workflow, t *Task) Driver {
	d := c.driverOf(w, t)
	d.Checked = true
	return d
}

func (c *Controller) driverOf(w *Workflow, t *Task) Driver {
	f, err := os.OpenFile(c.driverLockPath(w.ID), os.O_RDONLY, 0)
	if err == nil {
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
			d := Driver{Running: true}
			if b, err := os.ReadFile(c.driverLockPath(w.ID)); err == nil {
				pid, version, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
				d.PID, _ = strconv.Atoi(pid)
				d.Version = version
			}
			return d
		}
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}
	if c.driverDone(w) {
		return Driver{Done: true}
	}
	if ok, why := CanDrive(t); !ok {
		return Driver{Blocked: why}
	}
	if c.legacyHolds() {
		return Driver{Blocked: ErrLegacyController.Error()}
	}
	return Driver{}
}

// RunWorkflow drives workflow id until it is finished or ctx ends: it holds
// the workflow's driver lock (ErrDriverBusy when another process does) and
// passes every interval. once makes a single pass. It returns only after
// its last pass has finished. A workflow whose result is ready, or that
// was cancelled, while a step still holds a lease gets its report at once
// and passes on until the lease is free; a driver started only for such a
// lease delivers the report only when it was not delivered or its last
// delivery failed.
func (c *Controller) RunWorkflow(ctx context.Context, id string, interval time.Duration, once bool) error {
	w0, t, _, err := c.load(id)
	if err != nil {
		return err
	}
	deliver := once || !finished(w0) || !c.leaseOutlives(w0) || c.ReportDeliveryError(id) != "" || !c.reportDelivered(w0)
	// delivered is the finish this driver delivered or tried to: a new one
	// (a ready workflow cancelled while a lease kept the driver) is
	// delivered too, a failed delivery is not tried again on every pass.
	delivered := ""
	if !deliver {
		delivered = c.finishKey(w0)
	}
	if ok, why := CanDrive(t); !ok {
		return fmt.Errorf("workflow %s: %s", id, why)
	}
	releaseProfile, ok, err := c.lockProfileShared()
	if err != nil {
		return err
	}
	if !ok {
		return ErrLegacyController
	}
	defer releaseProfile()
	release, ok, err := c.lockDriver(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("workflow %s: %w", id, ErrDriverBusy)
	}
	defer release()
	var deliveryErr error
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		progressed, err := c.tickWorkflow(ctx, id)
		if err != nil && !errors.Is(err, context.Canceled) {
			wfLog.Warn("workflow_tick_failed", slog.String("workflow", id), slog.String("error", err.Error()))
		}
		if once || !progressed {
			w, err := c.Store.View().Workflow(id)
			if err != nil {
				return err
			}
			if finished(w) {
				if key := c.finishKey(w); key != delivered {
					delivered, deliveryErr = key, c.deliverReport(ctx, w)
				}
				if once || !c.leaseOutlives(w) {
					// A cancel can release the last lease between the two
					// reads above: its finish is delivered before the
					// driver goes.
					if w, err := c.Store.View().Workflow(id); err == nil && finished(w) && c.finishKey(w) != delivered {
						deliveryErr = c.deliverReport(ctx, w)
					}
					return deliveryErr
				}
			}
		}
		if once {
			return nil
		}
		timer.Reset(interval)
	}
}

// DriverStarter starts workflow id's driver in the background.
type DriverStarter func(id string) error

// ProcessStarter starts drivers as detached `<Exe> -p <Profile> workflow
// run <id>` processes, logging to <Root>/<id>/driver.log. They outlive the
// process that starts them. It starts nothing in a test binary, where Exe
// is the test itself.
func (c *Controller) ProcessStarter() DriverStarter {
	exe, profile := c.Exe, c.Profile
	return func(id string) error {
		// sh reports success even when exe is gone, so look first: a missing
		// binary must surface as an error, not as a driver that never comes.
		if info, err := os.Stat(exe); err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("cannot run the agent-deck binary %q to drive workflow %s", exe, id)
		}
		if testing.Testing() || profile == "" {
			return errors.New("this process cannot start workflow drivers")
		}
		dir := filepath.Join(c.Root, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("creating workflow dir: %w", err)
		}
		// sh starts the driver in the background and exits at once, so the
		// driver is nobody's child to reap and keeps running on its own.
		// #nosec G204 -- exe is this agent-deck binary and args are its own subcommand.
		cmd := exec.Command("/bin/sh", "-c", `log=$1; shift; "$@" </dev/null >>"$log" 2>&1 &`,
			"sh", filepath.Join(dir, "driver.log"), exe, "-p", profile, "workflow", "run", id)
		cmd.Env = ChildEnv()
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("starting the driver of workflow %s: %w: %s", id, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
}

// WorkflowAndTask reads a workflow and its task.
func (c *Controller) WorkflowAndTask(id string) (*Workflow, *Task, error) {
	w, t, _, err := c.load(id)
	return w, t, err
}

// EnsureDriver starts workflow id's driver when it needs one and has none,
// and returns who drives it.
func (c *Controller) EnsureDriver(id string, start DriverStarter) (Driver, error) {
	w, t, _, err := c.load(id)
	if err != nil {
		return Driver{}, err
	}
	d := c.DriverOf(w, t)
	if d.Running || d.Blocked != "" || c.driverDone(w) {
		return d, nil
	}
	if err := start(id); err != nil {
		return d, err
	}
	return Driver{Checked: true, Started: true}, nil
}

// EnsureDrivers is EnsureDriver for every workflow of the profile.
func (c *Controller) EnsureDrivers(start DriverStarter) (map[string]Driver, error) {
	wfs, err := c.Store.View().Workflows()
	if err != nil {
		return nil, err
	}
	out := map[string]Driver{}
	var errs []error
	for _, w := range wfs {
		if c.driverDone(w) {
			continue
		}
		d, err := c.EnsureDriver(w.ID, start)
		if err != nil {
			errs = append(errs, err)
		}
		out[w.ID] = d
	}
	return out, errors.Join(errs...)
}
