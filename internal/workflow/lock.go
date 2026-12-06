package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// TryControllerLock takes the profile's exclusive controller lock under
// root without waiting. ok is false when another process (a TUI or
// `agent-deck workflow run`) already drives the profile's workflows; only
// the holder may call Tick. release frees the lock.
func TryControllerLock(root string) (release func(), ok bool, err error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, false, fmt.Errorf("creating workflow dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(root, "controller.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("opening controller lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, false, nil
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true, nil
}

// stepMu serialises steps and user actions inside one process; the
// step.lock file does the same across processes (a TUI, `workflow run`
// and a CLI action on the same profile).
var stepMu sync.Mutex

// exclusive holds the workflow state of the profile for one step or one
// user action: rows read under it are current until it is released, so an
// action and a tick never act on the same attempt at once.
func (c *Controller) exclusive() (func(), error) {
	stepMu.Lock()
	if c.Root == "" {
		return stepMu.Unlock, nil
	}
	if err := os.MkdirAll(c.Root, 0o755); err != nil {
		stepMu.Unlock()
		return nil, fmt.Errorf("creating workflow dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(c.Root, "step.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		stepMu.Unlock()
		return nil, fmt.Errorf("opening step lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		stepMu.Unlock()
		return nil, fmt.Errorf("taking step lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		stepMu.Unlock()
	}, nil
}
