package workflow

import (
	"context"
	"errors"
)

// errWritingNotReady stands in until the writing engine lands.
var errWritingNotReady = errors.New("the writing workflow is not implemented yet")

func (c *Controller) createWriting(ctx context.Context, o CreateOptions, k Kind) (*Workflow, error) {
	return nil, errWritingNotReady
}

func (c *Controller) stepWriting(ctx context.Context, w *Workflow, t *Task, atts []*Attempt) (bool, error) {
	return false, errWritingNotReady
}
