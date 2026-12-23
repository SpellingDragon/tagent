package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// RegistryConsumerName is the standard StatefulConsumer name of MemoryRegistry.
const RegistryConsumerName = "task.registry"

// registrySnapshot is the derived JSON snapshot payload for one scope.
type registrySnapshot struct {
	Tasks []TaskEntry `json:"tasks,omitempty"`
}

var _ plugin.StatefulConsumer = (*MemoryRegistry)(nil)

// Name reports the consumer name MemoryRegistry is registered under.
func (r *MemoryRegistry) Name() string { return RegistryConsumerName }

// Apply folds one committed TaskRecordFactType record into the originating
// session's in-memory bucket. Facts of other types are ignored.
func (r *MemoryRegistry) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == nil || record.Type != TaskRecordFactType {
		return nil
	}
	fact, err := DecodeTaskFact(record.Body)
	if err != nil {
		recovered := false
		if errors.Is(err, ErrSpecMissing) && scope.IsComplete() {
			var candidate TaskFact
			if jsonErr := json.Unmarshal(record.Body, &candidate); jsonErr == nil &&
				candidate.Transition == TransitionAdmitted &&
				candidate.TaskID != "" &&
				(candidate.Spec.TaskID == "" || candidate.Spec.TaskID == candidate.TaskID) &&
				candidate.Spec.Source.IsZero() {
				candidate.Spec.Source = scope
				candidate.Spec.TaskID = candidate.TaskID
				candidate.Status = StatusAccepted
				candidate.StatusName = StatusAccepted.String()
				fact = candidate
				recovered = true
			}
		}
		if !recovered {
			return fmt.Errorf("task: decode committed record %s: %w", record.ID, err)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.applyFactLocked(scope, fact, record.Seq, record.Timestamp)
}

// Snapshot serializes all unsettled or unconsumed tasks owned by a complete
// session scope in deterministic order. The zero framework scope owns no tasks
// and encodes as "{}"; a partial scope returns an error wrapping ErrSpecMissing.
// Empty views encode as "{}".
func (r *MemoryRegistry) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.IsZero() {
		return []byte(`{}`), nil
	}
	if !scope.IsComplete() {
		return nil, fmt.Errorf("%w: incomplete snapshot scope %v", ErrSpecMissing, scope)
	}
	if r == nil {
		return []byte(`{}`), nil
	}
	r.mu.RLock()
	entries := make([]TaskEntry, 0)
	for _, entry := range r.tasks[scope] {
		if err := ctx.Err(); err != nil {
			r.mu.RUnlock()
			return nil, err
		}
		if entry.Status.IsTerminal() && entry.Consumed {
			continue
		}
		entries = append(entries, entry)
	}
	r.mu.RUnlock()
	if len(entries) == 0 {
		return []byte(`{}`), nil
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].TaskID < entries[j].TaskID
	})
	return json.Marshal(registrySnapshot{Tasks: entries})
}

// Restore validates data and replaces only entries owned by a complete session
// scope without touching any other session. For the zero framework scope, an
// empty snapshot is a no-op that leaves all sessions untouched, and a non-empty
// snapshot returns an error wrapping ErrIllegalTransition. A partial scope
// returns an error wrapping ErrSpecMissing.
func (r *MemoryRegistry) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !scope.IsZero() && !scope.IsComplete() {
		return fmt.Errorf("%w: incomplete restore scope %v", ErrSpecMissing, scope)
	}
	if r == nil {
		return nil
	}
	var snap registrySnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return fmt.Errorf("task: decode registry snapshot: %w", err)
	}
	if scope.IsZero() {
		if len(snap.Tasks) > 0 {
			return fmt.Errorf("%w: framework scope snapshot carries %d session task(s)", ErrIllegalTransition, len(snap.Tasks))
		}
		return nil
	}
	if err := validateSnapshot(scope, snap); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.tasks, scope)
	if len(snap.Tasks) == 0 {
		return nil
	}
	if r.tasks == nil {
		r.tasks = make(map[event.Address]map[event.TaskID]TaskEntry)
	}
	bucket := make(map[event.TaskID]TaskEntry, len(snap.Tasks))
	for _, entry := range snap.Tasks {
		if entry.Spec.TaskID == "" {
			entry.Spec.TaskID = entry.TaskID
		}
		bucket[entry.TaskID] = entry
	}
	r.tasks[scope] = bucket
	return nil
}

// validateSnapshot verifies every entry before Restore mutates in-memory state.
func validateSnapshot(scope event.Address, snap registrySnapshot) error {
	for _, entry := range snap.Tasks {
		if entry.TaskID == "" {
			return errors.New("task: snapshot entry carries no task identity")
		}
		if !entry.Spec.Source.IsComplete() {
			return fmt.Errorf("%w: snapshot task %s", ErrSpecMissing, entry.TaskID)
		}
		if entry.Spec.TaskID != "" && entry.Spec.TaskID != entry.TaskID {
			return fmt.Errorf("task: snapshot task_id %q does not match spec.TaskID %q", entry.TaskID, entry.Spec.TaskID)
		}
		if entry.Spec.Source != scope {
			return fmt.Errorf("%w: snapshot task %s belongs to %v, not %v", ErrIllegalTransition, entry.TaskID, entry.Spec.Source, scope)
		}
		if !entry.Status.isStorable() {
			return fmt.Errorf("%w: snapshot task %s has invalid status %d", ErrStatusUnknown, entry.TaskID, entry.Status)
		}
		if entry.Consumed && !entry.Status.IsTerminal() {
			return fmt.Errorf("%w: snapshot task %s is consumed before terminal status %s", ErrIllegalTransition, entry.TaskID, entry.Status)
		}
	}
	return nil
}
