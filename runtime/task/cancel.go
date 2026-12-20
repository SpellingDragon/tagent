package task

import (
	"context"
	"errors"

	"github.com/SpellingDragon/tagent/api/event"
)

// CancelReceipt is the control receipt of one cancellation request. It reports the
// request and nothing more: the task ends when the executor reports an actual stop
// through StopEvidence, so the receipt is never read as termination.
type CancelReceipt struct {
	// TaskID is the task the request targets.
	TaskID event.TaskID
	// Requested reports whether the cancellation request is recorded.
	Requested bool
}

// StopEvidence is the executor's report about actually stopping one task. The manager
// records the report and infers no stop of its own.
type StopEvidence struct {
	// TaskID is the task the report is about.
	TaskID event.TaskID
	// Stopped reports whether the execution actually stopped. A report that does not
	// confirm a stop moves no status.
	Stopped bool
	// Reason is the readable reason the executor observed.
	Reason string
}

// ErrCancelNotRequested reports a confirmed stop with no cancellation request open for
// that task, so the terminal kind is not the one to record here.
var ErrCancelNotRequested = errors.New("task: no cancellation request is open for this task")

// RequestCancel records one cancellation request and returns its control receipt. A
// repeated request returns the same receipt and records no second one; a task that
// already holds its terminal fact refuses the request. A task the newest checkpoint
// stated no entry for is read back from its chain first, so a restart refuses the
// request of a finished task by its terminal status instead of answering that the
// task is unknown.
func (r *MemoryRegistry) RequestCancel(ctx context.Context, taskID event.TaskID) (CancelReceipt, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok, err := r.hydrateLocked(ctx, taskID)
	if err != nil {
		return CancelReceipt{TaskID: taskID}, err
	}
	if !ok {
		return CancelReceipt{TaskID: taskID}, ErrTaskNotFound
	}
	if isTerminal(entry.status) {
		return CancelReceipt{TaskID: taskID}, ErrTerminalState
	}
	entry.cancelRequested = true
	return CancelReceipt{TaskID: taskID, Requested: true}, nil
}

// Cancel requests cancellation of the named task only; it does not cancel other
// invocations of the same session.
func (r *MemoryRegistry) Cancel(ctx context.Context, taskID event.TaskID) error {
	_, err := r.RequestCancel(ctx, taskID)
	return err
}

// RecordStop records the executor's stop evidence beside one task. A report that
// confirms no stop is recorded and moves no status; a confirmed stop of a task under a
// cancellation request stores the cancelled terminal fact beside its pending
// notification and closes the task's execution obligation with the reported reason.
// A task the newest checkpoint stated no entry for is read back from its chain
// first, so a restart records the report beside the record the chain holds
// instead of answering that the task is unknown.
func (m *MemoryManager) RecordStop(ctx context.Context, evidence StopEvidence) error {
	registry := m.registry
	releaseTask, err := registry.lockTaskCommit(ctx, evidence.TaskID)
	if err != nil {
		return err
	}
	defer releaseTask()
	registry.mu.Lock()
	entry, ok, err := registry.hydrateLocked(ctx, evidence.TaskID)
	if err != nil {
		registry.mu.Unlock()
		return err
	}
	if !ok {
		registry.mu.Unlock()
		return ErrTaskNotFound
	}
	entry.stops = append(entry.stops, evidence)
	if !evidence.Stopped {
		registry.mu.Unlock()
		return nil
	}
	if !entry.cancelRequested {
		registry.mu.Unlock()
		return ErrCancelNotRequested
	}
	notice := Notice{
		TaskID: evidence.TaskID,
		Round:  entry.round,
		Kind:   NoticeCancelled,
		Seq:    0,
	}
	record := CommitRecord{
		MutationID:       MutationID("stop:" + string(evidence.TaskID)),
		TaskID:           evidence.TaskID,
		ExpectedRevision: entry.revision,
		Status:           StatusCancelled,
		Outbox:           []Envelope{entry.envelope(notice)},
	}
	if result, known, err := entry.repeatOf(record); known {
		registry.mu.Unlock()
		if result != CommitCommitted {
			return err
		}
		return nil
	}
	commit := registry.commit
	registry.mu.Unlock()
	result, err := commit.Commit(ctx, record)
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if result != CommitCommitted {
		if err == nil {
			err = ErrCommitUncertain
		}
		return err
	}
	cur, applied, applyErr := registry.finishCommitLocked(evidence.TaskID, entry, record)
	if applyErr != nil {
		return applyErr
	}
	if applied || (evidence.Reason != "" && cur.exitReason == "") {
		cur.closeExecutionObligation(evidence.Reason)
	}
	return nil
}
