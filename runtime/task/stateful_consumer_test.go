package task_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/task"
)

func TestMemoryRegistryStatefulConsumerExplicitEmptyAndRestore(t *testing.T) {
	ctx := context.Background()
	registry := task.NewMemoryRegistry(task.NewMemoryCommit(nil), task.NewMemoryAdmission())
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	empty, err := registry.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("empty Snapshot: %v", err)
	}
	if len(empty) == 0 || string(empty) == "null" {
		t.Fatalf("empty Snapshot = %q, want explicit non-null JSON", string(empty))
	}
	var decode map[string]any
	if err := json.Unmarshal(empty, &decode); err != nil {
		t.Fatalf("empty Snapshot is not JSON: %v", err)
	}

	spec := task.Spec{
		CallID: "call-1", DedupKey: "dedup-1", InvocationID: "inv-1", InstanceID: "inst-1",
		Description: "task", Source: addr, Target: addr, TriggerSource: "user",
	}
	receipt, err := registry.Register(ctx, spec)
	if err != nil || !receipt.Accepted {
		t.Fatalf("Register = (%+v, %v), want accepted", receipt, err)
	}
	snap, err := registry.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	var checkpoint task.RegistryCheckpoint
	if err := json.Unmarshal(snap, &checkpoint); err != nil || len(checkpoint.Tasks) != 1 || checkpoint.Tasks[0].TaskID != receipt.TaskID {
		t.Fatalf("Snapshot = %s (err %v), want task %s", snap, err, receipt.TaskID)
	}
	other, err := registry.Snapshot(ctx, event.Address{AgentID: "agent-b", SessionID: "session-b"})
	if err != nil {
		t.Fatalf("other Snapshot: %v", err)
	}
	if string(other) != "{}" {
		t.Fatalf("other scope Snapshot = %q, want empty object", string(other))
	}

	fresh := task.NewMemoryRegistry(task.NewMemoryCommit(nil), task.NewMemoryAdmission())
	if err := fresh.Restore(ctx, addr, snap); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, status, err := fresh.Lookup(ctx, receipt.TaskID); err != nil || status != task.StatusAccepted {
		t.Fatalf("restored Lookup = (%v, %v), want accepted", status, err)
	}
	if err := fresh.Restore(ctx, addr, []byte(`{}`)); err != nil {
		t.Fatalf("Restore explicit empty: %v", err)
	}
	if _, _, err := fresh.Lookup(ctx, receipt.TaskID); err == nil {
		t.Fatalf("explicit empty Restore kept old task state")
	}
	if err := fresh.Restore(ctx, addr, []byte(`{bad`)); err == nil {
		t.Fatalf("corrupt Restore succeeded, want an error")
	}

	link, err := task.EncodeTaskRecord(task.TaskRecord{
		Spec: spec,
		Fact: task.CommitRecord{MutationID: "mutation-1", TaskID: "task-applied", ExpectedRevision: 0, Status: task.StatusAccepted},
	})
	if err != nil {
		t.Fatalf("EncodeTaskRecord: %v", err)
	}
	applied := task.NewMemoryRegistry(task.NewMemoryCommit(nil), task.NewMemoryAdmission())
	if err := applied.Apply(ctx, addr, plugin.CommittedFact{
		ID: "task/record/task-applied/1", Type: task.TaskRecordFactType, Body: link,
	}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, status, err := applied.Lookup(ctx, "task-applied"); err != nil || status != task.StatusAccepted {
		t.Fatalf("applied Lookup = (%v, %v), want accepted", status, err)
	}
	if err := applied.Apply(ctx, addr, plugin.CommittedFact{ID: "other", Type: "feedback", Body: []byte("{}")}); err != nil {
		t.Fatalf("Apply other: %v", err)
	}
	if err := applied.Apply(ctx, addr, plugin.CommittedFact{ID: "bad", Type: task.TaskRecordFactType, Body: []byte("{bad")}); err == nil {
		t.Fatalf("Apply malformed task record succeeded, want an error")
	}
}
