package agentexample

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// landedCalls is a minimal Reconciler that tracks admitted task terminals and
// clears each booking once its terminal status lands.
type landedCalls struct {
	booked map[event.TaskID]task.Status
}

func newLandedCalls() *landedCalls {
	return &landedCalls{booked: map[event.TaskID]task.Status{}}
}

// Reconcile lands the terminal of one admitted task when it reaches any
// terminal status and reports the status afterwards.
func (c *landedCalls) Reconcile(_ context.Context, taskID event.TaskID) (task.Status, error) {
	status, ok := c.booked[taskID]
	if !ok {
		return task.StatusUnknown, task.ErrTaskNotFound
	}
	if status.IsTerminal() {
		delete(c.booked, taskID)
		return status, nil
	}
	return status, nil
}

// Pending reports how many admitted tasks remain booked.
func (c *landedCalls) Pending() int { return len(c.booked) }

var _ agent.Reconciler = newLandedCalls()

// ExampleReconciler books one admitted task, lands its terminal status and
// verifies that no booking remains pending afterwards.
func ExampleReconciler() {
	ctx := context.Background()
	reconciler := newLandedCalls()
	reconciler.booked["task-1"] = task.StatusSettled

	status, err := reconciler.Reconcile(ctx, "task-1")
	if err != nil {
		return
	}
	if !status.IsTerminal() || reconciler.Pending() != 0 {
		return
	}
}
