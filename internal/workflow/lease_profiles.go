package workflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// stateFile is the name of a profile's state database in its directory.
const stateFile = "state.db"

// leaseLockFile serialises taking leases across profiles; it lies next to
// the profiles' directories.
const leaseLockFile = ".workflow-leases.lock"

// takeLeases takes every resource for a step, all or none. It returns why
// the step must wait when another step holds one, in this profile or
// another: every profile has its own database, and two of them may have
// workflows that use one device. All profiles take their leases under one
// lock, so no two steps find the same resource free.
func (c *Controller) takeLeases(w *Workflow, a *Attempt, note string, resources []string) (wait string, err error) {
	if c.ProfilesDir != "" && len(resources) > 0 {
		unlock, err := c.lockLeases()
		if err != nil {
			return "", err
		}
		defer unlock()
		if wait, err := c.heldElsewhere(resources); err != nil || wait != "" {
			return wait, err
		}
	}
	err = c.Store.Update(func(tx *Tx) error {
		for _, r := range resources {
			if err := tx.AcquireLease(r, w.ID, a.ID, note); err != nil {
				return err
			}
		}
		return nil
	})
	var held *LeaseHeldError
	if errors.As(err, &held) {
		return "waiting for " + held.Error(), nil
	}
	return "", err
}

// lockLeases holds the lock under which every profile takes its leases.
func (c *Controller) lockLeases() (func(), error) {
	f, err := os.OpenFile(filepath.Join(c.ProfilesDir, leaseLockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the lock of the profiles' leases: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("taking the lock of the profiles' leases: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// heldElsewhere says which of resources a workflow of another profile
// holds, "" when none. A profile whose leases cannot be read may hold one,
// so it makes the step wait too.
func (c *Controller) heldElsewhere(resources []string) (string, error) {
	entries, err := os.ReadDir(c.ProfilesDir)
	if err != nil {
		return "", fmt.Errorf("reading the profiles: %w", err)
	}
	own := filepath.Base(filepath.Dir(c.Root))
	for _, e := range entries {
		path := filepath.Join(c.ProfilesDir, e.Name(), stateFile)
		if e.Name() == own {
			continue
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		leases, err := leasesIn(path)
		if err != nil {
			return fmt.Sprintf("waiting: profile %q may hold %s, its leases cannot be read: %v", e.Name(), resources[0], err), nil
		}
		for _, l := range leases {
			for _, r := range resources {
				if l.Resource == r {
					return fmt.Sprintf("waiting for %s, held by attempt %s of workflow %s in profile %q; if that one is gone: agent-deck -p %s workflow release-lease %s",
						r, l.AttemptID, l.WorkflowID, e.Name(), ShellQuote(e.Name()), ShellQuote(r)), nil
				}
			}
		}
	}
	return "", nil
}

// leasesIn reads the leases in the state database at path, none when it
// has no workflow tables.
func leasesIn(path string) ([]Lease, error) {
	db, err := statedb.OpenReadOnlyLive(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var tables int
	if err := db.DB().QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='wf_leases'`).Scan(&tables); err != nil || tables == 0 {
		return nil, err
	}
	return NewStore(db).View().Leases()
}
