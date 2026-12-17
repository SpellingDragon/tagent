package task

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// RegistryConsumerName is the standard StatefulConsumer name of the task
// registry.
const RegistryConsumerName = "task.registry"

// TaskRecordFactType is the committed fact type carrying one TaskRecord link
// the registry folds through StatefulConsumer.Apply.
const TaskRecordFactType = "tagent.task.fact"

var _ plugin.StatefulConsumer = (*MemoryRegistry)(nil)

// Name reports the consumer name the task registry is keyed by.
func (r *MemoryRegistry) Name() string { return RegistryConsumerName }

// Apply folds one committed task ledger fact into the registry. Facts of other
// types contribute nothing.
func (r *MemoryRegistry) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == nil || record.Type != TaskRecordFactType {
		return nil
	}
	link, err := DecodeTaskRecord(record.Body)
	if err != nil {
		return fmt.Errorf("task: decode committed record %s: %w", record.ID, err)
	}
	if scope.IsComplete() {
		if link.Spec.Source != scope && link.Spec.Target != scope {
			if existing, held := r.tasks[link.Fact.TaskID]; !held || (existing.spec.Source != scope && existing.spec.Target != scope) {
				return nil
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err = r.foldLocked(link)
	return err
}

// Snapshot states the registry's recoverable state for one scope as explicit
// JSON. The zero scope states every task the registry still drives; a complete
// address states the open tasks whose source or target is that address. A
// scope with no open task answers an explicit empty JSON object.
func (r *MemoryRegistry) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r == nil {
		return []byte(`{}`), nil
	}
	r.mu.Lock()
	wire := RegistryCheckpoint{Tasks: make([]StatedTask, 0, len(r.tasks))}
	for taskID, entry := range r.tasks {
		if err := ctx.Err(); err != nil {
			r.mu.Unlock()
			return nil, err
		}
		if entry.settledAtCut() {
			continue
		}
		if scope.IsComplete() && entry.spec.Source != scope && entry.spec.Target != scope {
			continue
		}
		wire.Tasks = append(wire.Tasks, entry.checkpointOf(taskID))
	}
	r.mu.Unlock()
	sort.Slice(wire.Tasks, func(i, j int) bool { return wire.Tasks[i].TaskID < wire.Tasks[j].TaskID })
	return json.Marshal(wire)
}

// Restore replaces the whole registry state of one scope with the stated
// payload. The zero scope replaces every task; a complete address replaces the
// tasks whose source or target is that address. A malformed payload refuses the
// restore before any state moves.
func (r *MemoryRegistry) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == nil {
		return nil
	}
	var wire RegistryCheckpoint
	if err := json.Unmarshal(data, &wire); err != nil {
		return fmt.Errorf("task: decode the registry state: %w", err)
	}
	if err := validateRegistryCheckpoint(wire); err != nil {
		return err
	}
	r.mu.Lock()
	for taskID, entry := range r.tasks {
		if !scope.IsComplete() || entry.spec.Source == scope || entry.spec.Target == scope {
			delete(r.tasks, taskID)
			delete(r.restored, taskID)
		}
	}
	r.mu.Unlock()
	if len(wire.Tasks) == 0 {
		return nil
	}
	return r.RestoreCheckpoint(ctx, data)
}
