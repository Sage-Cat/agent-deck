package workflow

import (
	"fmt"
	"os"
	"path/filepath"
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
