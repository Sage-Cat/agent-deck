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
		} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			deliveryErr = err
		}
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
		if event.Kind == "ready" || event.Kind == "ready_for_user" || event.Kind == "cancelled" {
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
