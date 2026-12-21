package task

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

// Get returns a value copy of the entry for taskID across all sessions.
func (r *MemoryRegistry) Get(taskID event.TaskID) (TaskEntry, bool) {
	if r == nil || taskID == "" {
		return TaskEntry{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, entry, ok := r.locateLocked(event.Address{}, taskID)
	return entry, ok
}

// Status returns the current status of taskID, or StatusUnknown and
// ErrTaskNotFound when no record exists.
func (r *MemoryRegistry) Status(ctx context.Context, taskID event.TaskID) (Status, error) {
	if err := ctx.Err(); err != nil {
		return StatusUnknown, err
	}
	entry, ok := r.Get(taskID)
	if !ok {
		return StatusUnknown, ErrTaskNotFound
	}
	return entry.Status, nil
}

// SessionTasks returns value copies of all tasks owned by source, ordered by TaskID.
func (r *MemoryRegistry) SessionTasks(source event.Address) []TaskEntry {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	bucket := r.tasks[source]
	out := make([]TaskEntry, 0, len(bucket))
	for _, entry := range bucket {
		out = append(out, entry)
	}
	r.mu.RUnlock()
	sortByTaskID(out)
	return out
}

// AllTasks returns value copies of all tasks across all sessions, ordered by TaskID.
func (r *MemoryRegistry) AllTasks() []TaskEntry {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make([]TaskEntry, 0)
	for _, bucket := range r.tasks {
		for _, entry := range bucket {
			out = append(out, entry)
		}
	}
	r.mu.RUnlock()
	sortByTaskID(out)
	return out
}

// UnsettledTasks returns admitted tasks whose Status is not terminal. When a
// non-zero source address is provided, only that session's tasks are returned;
// otherwise all sessions are scanned.
func (r *MemoryRegistry) UnsettledTasks(source ...event.Address) []TaskEntry {
	if r == nil {
		return nil
	}
	var filter event.Address
	hasFilter := len(source) > 0 && source[0] != (event.Address{})
	if hasFilter {
		filter = source[0]
	}
	r.mu.RLock()
	out := make([]TaskEntry, 0)
	if hasFilter {
		for _, entry := range r.tasks[filter] {
			if !entry.Status.IsTerminal() {
				out = append(out, entry)
			}
		}
	} else {
		for _, bucket := range r.tasks {
			for _, entry := range bucket {
				if !entry.Status.IsTerminal() {
					out = append(out, entry)
				}
			}
		}
	}
	r.mu.RUnlock()
	sortByTaskID(out)
	return out
}

// PendingReflow returns terminal tasks owned by source that have not yet been
// consumed, ordered by LastSeq then TaskID.
func (r *MemoryRegistry) PendingReflow(source event.Address) []TaskEntry {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make([]TaskEntry, 0)
	for _, entry := range r.tasks[source] {
		if entry.Status.IsTerminal() && !entry.Consumed {
			out = append(out, entry)
		}
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeq != out[j].LastSeq {
			return out[i].LastSeq < out[j].LastSeq
		}
		return out[i].TaskID < out[j].TaskID
	})
	return out
}

// CheckConcurrencyLimit returns ErrConcurrencyLimit when a positive limit is
// configured and source already holds at least that many non-terminal tasks.
func (r *MemoryRegistry) CheckConcurrencyLimit(source event.Address) error {
	if r == nil || r.limit <= 0 {
		return nil
	}
	r.mu.RLock()
	active := 0
	for _, entry := range r.tasks[source] {
		if !entry.Status.IsTerminal() {
			active++
		}
	}
	r.mu.RUnlock()
	if active >= r.limit {
		return ErrConcurrencyLimit
	}
	return nil
}

// SweepExpired removes consumed terminal entries whose anchor timestamp is at
// least terminalTTL older than now, returning the count removed.
func (r *MemoryRegistry) SweepExpired(now time.Time) int {
	if r == nil || r.terminalTTL <= 0 {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := 0
	for scope, bucket := range r.tasks {
		for taskID, entry := range bucket {
			if !entry.Status.IsTerminal() || !entry.Consumed {
				continue
			}
			anchor := entry.ConsumedAt
			if anchor.IsZero() {
				anchor = entry.SettledAt
			}
			if anchor.IsZero() || now.Sub(anchor) < r.terminalTTL {
				continue
			}
			delete(bucket, taskID)
			removed++
		}
		if len(bucket) == 0 {
			delete(r.tasks, scope)
		}
	}
	return removed
}

// applyFactLocked folds one validated TaskFact into the session map under r.mu.
func (r *MemoryRegistry) applyFactLocked(scope event.Address, fact TaskFact, seq int64, stamp time.Time) error {
	switch fact.Transition {
	case TransitionAdmitted:
		if scope.IsComplete() && fact.Spec.Source.IsComplete() && fact.Spec.Source != scope {
			return nil
		}
		owner := fact.Spec.Source
		bucket := r.tasks[owner]
		if bucket == nil {
			bucket = make(map[event.TaskID]TaskEntry)
			r.tasks[owner] = bucket
		}
		if _, exists := bucket[fact.TaskID]; exists {
			return nil
		}
		bucket[fact.TaskID] = TaskEntry{
			TaskID:     fact.TaskID,
			Spec:       fact.Spec,
			Status:     StatusAccepted,
			AdmittedAt: stamp,
			LastSeq:    seq,
		}
		return nil
	case TransitionSettled:
		owner, entry, ok := r.locateLocked(scope, fact.TaskID)
		if !ok {
			return nil
		}
		if entry.Status.IsTerminal() {
			return nil
		}
		entry.Status = fact.Status
		entry.ResultText = fact.ResultText
		entry.ResultEvent = fact.ResultEvent
		entry.SettledAt = stamp
		if seq > entry.LastSeq {
			entry.LastSeq = seq
		}
		r.tasks[owner][fact.TaskID] = entry
		return nil
	case TransitionConsumed:
		owner, entry, ok := r.locateLocked(scope, fact.TaskID)
		if !ok {
			return nil
		}
		if entry.Consumed {
			return nil
		}
		if !entry.Status.IsTerminal() {
			return fmt.Errorf("%w: cannot consume non-terminal task %s (%s)", ErrIllegalTransition, fact.TaskID, entry.Status)
		}
		entry.Consumed = true
		entry.ConsumedEvent = fact.ConsumedEvent
		entry.ConsumedAt = stamp
		if seq > entry.LastSeq {
			entry.LastSeq = seq
		}
		r.tasks[owner][fact.TaskID] = entry
		return nil
	default:
		return fmt.Errorf("%w: unknown task transition %q", ErrIllegalTransition, fact.Transition)
	}
}

// locateLocked finds taskID within scope when scope is complete, or across all
// sessions in deterministic address order when scope is zero.
func (r *MemoryRegistry) locateLocked(scope event.Address, taskID event.TaskID) (event.Address, TaskEntry, bool) {
	if scope.IsComplete() {
		entry, ok := r.tasks[scope][taskID]
		return scope, entry, ok
	}
	var bestScope event.Address
	var bestEntry TaskEntry
	found := false
	for owner, bucket := range r.tasks {
		entry, ok := bucket[taskID]
		if !ok {
			continue
		}
		if !found || addressLess(owner, bestScope) {
			bestScope = owner
			bestEntry = entry
			found = true
		}
	}
	return bestScope, bestEntry, found
}

// sortByTaskID orders entries deterministically by TaskID then owning Source.
func sortByTaskID(entries []TaskEntry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].TaskID != entries[j].TaskID {
			return entries[i].TaskID < entries[j].TaskID
		}
		return addressLess(entries[i].Spec.Source, entries[j].Spec.Source)
	})
}

// addressLess defines a total ordering over event.Address values.
func addressLess(a, b event.Address) bool {
	if a.AgentID != b.AgentID {
		return a.AgentID < b.AgentID
	}
	return a.SessionID < b.SessionID
}
