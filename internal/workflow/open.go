package workflow

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// OpenController opens a profile's state and returns a controller that
// drives the agent-deck binary exe on that profile. close releases the
// database.
func OpenController(profile, exe string) (c *Controller, close func(), err error) {
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return nil, nil, err
	}
	dbPath, err := session.GetDBPathForProfile(resolved)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving state path: %w", err)
	}
	db, err := statedb.Open(dbPath)
	if err != nil {
		return nil, nil, fmt.Errorf("opening state: %w", err)
	}
	if err := db.Migrate(); err != nil {
		db.Close()
		return nil, nil, fmt.Errorf("migrating state: %w", err)
	}
	if err := db.BindProfile(statedb.ProfileNameForDir(filepath.Dir(dbPath))); err != nil {
		db.Close()
		return nil, nil, err
	}
	c = &Controller{
		Store:    NewStore(db),
		Sessions: &AgentDeckSessions{Exe: exe, Profile: resolved},
		Root:     filepath.Join(filepath.Dir(dbPath), "workflows"),
		RunnerCommand: func(spec string) string {
			return ShellQuote(exe) + " workflow exec-check --spec " + ShellQuote(spec)
		},
	}
	return c, func() { db.Close() }, nil
}

// ShellQuote quotes s for a POSIX shell when it needs it.
func ShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '-' || r == '_' || r == '.' || r == ':' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
