package main

import (
	"errors"
	"fmt"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

const deadOnlyFlagUsage = "Only mark a session whose process is already gone as stopped; never kills, fails if it is alive"

// runSessionStopDeadOnly implements `session stop --dead-only`: a session
// with no live tmux session (e.g. after a reboot) is recorded as stopped
// instead of error. It never kills, drains the queue or records telemetry.
func runSessionStopDeadOnly(profile, identifier string, out *CLIOutput) {
	ensureTmuxInPathOrExit()
	storage, instances, _, err := loadSessionData(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}
	defer storage.Close()

	inst, errMsg, errCode := ResolveSession(identifier, instances)
	if inst == nil {
		out.Error(errMsg, errCode)
		if errCode == ErrCodeNotFound {
			exitCLI(2)
		}
		exitCLI(1)
		return // unreachable, satisfies staticcheck SA5011
	}
	if inst.IsArchived() {
		out.Error(fmt.Sprintf("session '%s' is archived; --dead-only does not change it", inst.Title), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	prior, err := session.MarkDeadStopped(storage, inst)
	if err != nil {
		var refusal *session.DeadStopError
		if errors.As(err, &refusal) {
			extra := map[string]interface{}{}
			switch refusal.Kind {
			case session.DeadStopRunning:
				extra["running"] = true
			case session.DeadStopIndeterminate:
				extra["indeterminate"] = true
			case session.DeadStopChanged:
				extra["changed"] = true
			}
			out.ErrorWithData(err.Error(), ErrCodeInvalidOperation, extra)
		} else {
			out.Error(err.Error(), ErrCodeInvalidOperation)
		}
		exitCLI(1)
	}
	out.Success(fmt.Sprintf("Marked session stopped: %s", inst.Title), map[string]interface{}{
		"success":         true,
		"id":              inst.ID,
		"title":           inst.Title,
		"status":          string(session.StatusStopped),
		"previous_status": prior,
	})
}
