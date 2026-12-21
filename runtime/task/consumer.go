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
		return fmt.Errorf("task: decode committed record %s: %w", record.ID, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.applyFactLocked(scope, fact, record.Seq, record.Timestamp)
}

// Snapshot serializes all unsettled or unconsumed tasks owned by scope (or all
// scopes when scope is zero) in deterministic order. Empty views encode as "{}".
func (r *MemoryRegistry) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r == nil {
		return []byte(`{}`), nil
	}
	r.mu.RLock()
	entries := make([]TaskEntry, 0)
	if scope.IsComplete() {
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
	} else {
		for _, bucket := range r.tasks {
			for _, entry := range bucket {
				if err := ctx.Err(); err != nil {
					r.mu.RUnlock()
					return nil, err
				}
				if entry.Status.IsTerminal() && entry.Consumed {
					continue
				}
				entries = append(entries, entry)
			}
		}
	}
	r.mu.RUnlock()
	if len(entries) == 0 {
		return []byte(`{}`), nil
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Spec.Source != entries[j].Spec.Source {
			return addressLess(entries[i].Spec.Source, entries[j].Spec.Source)
		}
		return entries[i].TaskID < entries[j].TaskID
	})
	return json.Marshal(registrySnapshot{Tasks: entries})
}

// Restore validates data and replaces only entries owned by scope. A complete
// scope never touches or erases tasks owned by any other session; a zero scope
// replaces all sessions.
func (r *MemoryRegistry) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == nil {
		return nil
	}
	var snap registrySnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return fmt.Errorf("task: decode registry snapshot: %w", err)
	}
	if err := validateSnapshot(scope, snap); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if scope.IsComplete() {
		delete(r.tasks, scope)
	} else {
		clear(r.tasks)
	}
	for _, entry := range snap.Tasks {
		owner := entry.Spec.Source
		bucket := r.tasks[owner]
		if bucket == nil {
			bucket = make(map[event.TaskID]TaskEntry)
			r.tasks[owner] = bucket
		}
		if entry.Spec.TaskID == "" {
			entry.Spec.TaskID = entry.TaskID
		}
		bucket[entry.TaskID] = entry
	}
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
		if scope.IsComplete() && entry.Spec.Source != scope {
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
