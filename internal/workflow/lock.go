package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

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
