package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

func (c *Controller) reportErrorPath(id string) string {
	return filepath.Join(c.Root, id, "report-delivery-error.txt")
}

func (c *Controller) reportDeliveredPath(id string) string {
	return filepath.Join(c.Root, id, "report-delivered.txt")
}

// finishKey names the end a report is delivered for: the newest event that
// finished the workflow, so a workflow that finishes again is delivered
// again.
func (c *Controller) finishKey(w *Workflow) string {
	key := "state " + string(w.State)
	events, err := c.Store.View().Events(w.ID)
	if err != nil {
		return key
	}
	for i := len(events) - 1; i >= 0; i-- {
		if finishEvent(events[i].Kind) {
			return fmt.Sprintf("%s, event %d", key, events[i].ID)
		}
	}
	return key
}

func finishEvent(kind string) bool {
	return kind == "ready" || kind == "ready_for_user" || kind == "cancelled"
}

// reportDelivered reports whether the report of w's current end was
// delivered: a driver that stopped between the end and the delivery
// leaves it undelivered, and the next driver delivers it.
func (c *Controller) reportDelivered(w *Workflow) bool {
	data, err := os.ReadFile(c.reportDeliveredPath(w.ID))
	return err == nil && string(data) == c.finishKey(w)
}

// ReportDeliveryError describes a failed delivery until a retry succeeds.
func (c *Controller) ReportDeliveryError(id string) string {
	data, _ := os.ReadFile(c.reportErrorPath(id))
	return string(data)
}

func (c *Controller) deliverReport(ctx context.Context, w *Workflow) (deliveryErr error) {
	command := c.ReportCommand
	if command == nil && c.readReportCommand != nil {
		command = c.readReportCommand()
	}
	if len(command) == 0 {
		return nil
	}
	defer func() {
		path := c.reportErrorPath(w.ID)
		if deliveryErr != nil {
			if err := atomicfile.WriteFileDurable(path, []byte(deliveryErr.Error()), 0o600); err != nil {
				deliveryErr = errors.Join(deliveryErr, err)
			}
			return
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			deliveryErr = err
			return
		}
		// Recorded after the command: a stop before this delivers again,
		// never not at all.
		deliveryErr = atomicfile.WriteFileDurable(c.reportDeliveredPath(w.ID), []byte(c.finishKey(w)), 0o600)
	}()
	program := command[0]
	if !filepath.IsAbs(program) {
		return fmt.Errorf("workflow report command must be an absolute path")
	}
	report, err := c.BuildReport(w.ID)
	if err != nil {
		return err
	}
	finishedAt := w.UpdatedAt
	for i := len(report.Events) - 1; i >= 0; i-- {
		event := report.Events[i]
		if finishEvent(event.Kind) {
			finishedAt = event.TS
			break
		}
	}
	payload, err := json.Marshal(struct {
		Report
		FinishedAt time.Time `json:"finished_at"`
	}{Report: report, FinishedAt: finishedAt.UTC()})
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// The program and its arguments come from the trusted user config.
	cmd := exec.CommandContext(runCtx, program, command[1:]...) // #nosec G204 -- argv comes from trusted user config.
	cmd.Dir = c.Root
	cmd.Env = childenv.ForLaunch("")
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("delivering report for %s: %w", w.ID, err)
	}
	return nil
}
