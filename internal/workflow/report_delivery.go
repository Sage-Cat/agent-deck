package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

func (c *Controller) deliverReport(ctx context.Context, w *Workflow) error {
	if len(c.ReportCommand) == 0 {
		return nil
	}
	program := c.ReportCommand[0]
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
	cmd := exec.CommandContext(runCtx, program, c.ReportCommand[1:]...) // #nosec G204 -- argv comes from trusted user config.
	cmd.Dir = c.Root
	cmd.Env = childenv.ForLaunch("")
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("delivering report for %s: %w", w.ID, err)
	}
	return nil
}
