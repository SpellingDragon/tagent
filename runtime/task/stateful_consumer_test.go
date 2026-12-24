package task_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// TestMemoryRegistryStatefulConsumerLifecycleAndEmptySnapshot verifies Snapshot/Restore contracts and fail-closed validation.
// - empty scopes serialize as "{}" rather than null or empty bytes
// - Apply ignores unrelated fact types and fails closed on corrupt TaskRecordFactType payloads
// - snapshots preserve unsettled and pending-reflow tasks while omitting consumed terminal entries
// - Restore rejects malformed, cross-scope, missing-source, and invalid-status payloads without mutating state
func TestMemoryRegistryStatefulConsumerLifecycleAndEmptySnapshot(t *testing.T) {
	ctx := context.Background()
	reg := task.NewMemoryRegistry()
	if reg.Name() != task.RegistryConsumerName {
		t.Fatalf("Name() = %q, want %q", reg.Name(), task.RegistryConsumerName)
	}

	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	empty, err := reg.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("empty Snapshot: %v", err)
	}
	if string(empty) != "{}" {
		t.Fatalf("empty Snapshot = %q, want \"{}\"", empty)
	}

	if err := reg.Apply(ctx, addr, plugin.CommittedFact{ID: "other", Type: "feedback", Body: []byte(`{}`)}); err != nil {
		t.Fatalf("Apply unrelated fact: %v", err)
	}
	if err := reg.Apply(ctx, addr, plugin.CommittedFact{ID: "bad", Type: task.TaskRecordFactType, Body: []byte(`{bad`)}); err == nil {
		t.Fatalf("Apply malformed task fact succeeded, want error")
	}

	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	applyTask := func(id event.TaskID, seq int64, body []byte) {
		t.Helper()
		if err := reg.Apply(ctx, addr, plugin.CommittedFact{
			ID: event.EventID(fmt.Sprintf("f-%d", seq)), Seq: seq, Timestamp: base.Add(time.Duration(seq) * time.Second),
			Type: task.TaskRecordFactType, Body: body,
		}); err != nil {
			t.Fatalf("Apply(%s, seq=%d): %v", id, seq, err)
		}
	}

	openBody, _ := task.EncodeAdmittedFact("task-open", task.Spec{TaskID: "task-open", Source: addr})
	reflowBody, _ := task.EncodeAdmittedFact("task-reflow", task.Spec{TaskID: "task-reflow", Source: addr})
	reflowSettled, _ := task.EncodeSettledFact("task-reflow", task.StatusInterrupted, "interrupted", "evt-r")
	doneBody, _ := task.EncodeAdmittedFact("task-done", task.Spec{TaskID: "task-done", Source: addr})
	doneSettled, _ := task.EncodeSettledFact("task-done", task.StatusSettled, "ok", "evt-d")
	doneConsumed, _ := task.EncodeConsumedFact("task-done", "evt-c")

	applyTask("task-open", 1, openBody)
	applyTask("task-reflow", 2, reflowBody)
	applyTask("task-reflow", 3, reflowSettled)
	applyTask("task-done", 4, doneBody)
	applyTask("task-done", 5, doneSettled)
	applyTask("task-done", 6, doneConsumed)

	snap, err := reg.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(snap, &decoded); err != nil {
		t.Fatalf("Snapshot is not valid JSON: %v", err)
	}

	restored := task.NewMemoryRegistry()
	if err := restored.Restore(ctx, addr, snap); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	unsettled := restored.UnsettledTasks(addr)
	if len(unsettled) != 1 || unsettled[0].TaskID != "task-open" {
		t.Fatalf("restored UnsettledTasks = %+v, want [task-open]", unsettled)
	}
	pending := restored.PendingReflow(addr)
	if len(pending) != 1 || pending[0].TaskID != "task-reflow" || pending[0].Status != task.StatusInterrupted {
		t.Fatalf("restored PendingReflow = %+v, want [task-reflow interrupted]", pending)
	}
	if _, ok := restored.Get("task-done"); ok {
		t.Fatalf("consumed terminal task-done should be omitted from derived snapshot")
	}

	other := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	crossScopeSnap, _ := json.Marshal(map[string]any{
		"tasks": []task.TaskEntry{{
			TaskID: "task-x",
			Spec:   task.Spec{TaskID: "task-x", Source: other},
			Status: task.StatusAccepted,
		}},
	})
	missingSourceSnap, _ := json.Marshal(map[string]any{
		"tasks": []task.TaskEntry{{
			TaskID: "task-x",
			Spec:   task.Spec{TaskID: "task-x"},
			Status: task.StatusAccepted,
		}},
	})
	badConsumedSnap, _ := json.Marshal(map[string]any{
		"tasks": []task.TaskEntry{{
			TaskID:   "task-x",
			Spec:     task.Spec{TaskID: "task-x", Source: addr},
			Status:   task.StatusAccepted,
			Consumed: true,
		}},
	})
	for _, bad := range [][]byte{[]byte(`{bad`), crossScopeSnap, missingSourceSnap, badConsumedSnap} {
		if err := restored.Restore(ctx, addr, bad); err == nil {
			t.Fatalf("Restore accepted invalid payload %s", bad)
		}
	}
	if len(restored.UnsettledTasks(addr)) != 1 || len(restored.PendingReflow(addr)) != 1 {
		t.Fatalf("rejected Restore mutated existing session state")
	}
}

// TestMemoryRegistryCrossSessionRestoreIsolation verifies that tasks belong strictly to Session(Source).
// - Restore and empty Restore on session A never erase in-flight or pending-reflow tasks of session B even when A targets B
// - Apply under scope A ignores admitted facts whose Source is B
// - zero-scope Snapshot returns "{}" without aggregating any session bucket
// - zero-scope empty Restore leaves all sessions untouched, while non-empty zero-scope Restore fails with ErrIllegalTransition
// - partial scopes on Snapshot and Restore fail with ErrSpecMissing without mutating state
func TestMemoryRegistryCrossSessionRestoreIsolation(t *testing.T) {
	ctx := context.Background()
	reg := task.NewMemoryRegistry()
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)

	seed := func(scope, target event.Address, taskID event.TaskID, seq int64, settle bool) {
		t.Helper()
		admitBody, err := task.EncodeAdmittedFact(taskID, task.Spec{TaskID: taskID, Source: scope, Target: target})
		if err != nil {
			t.Fatalf("EncodeAdmittedFact: %v", err)
		}
		if err := reg.Apply(ctx, scope, plugin.CommittedFact{
			ID: event.EventID("admit-" + taskID), Seq: seq, Timestamp: now, Type: task.TaskRecordFactType, Body: admitBody,
		}); err != nil {
			t.Fatalf("Apply admit: %v", err)
		}
		if settle {
			settleBody, err := task.EncodeSettledFact(taskID, task.StatusSettled, "ok", event.EventID("res-"+taskID))
			if err != nil {
				t.Fatalf("EncodeSettledFact: %v", err)
			}
			if err := reg.Apply(ctx, scope, plugin.CommittedFact{
				ID: event.EventID("settle-" + taskID), Seq: seq + 1, Timestamp: now, Type: task.TaskRecordFactType, Body: settleBody,
			}); err != nil {
				t.Fatalf("Apply settle: %v", err)
			}
		}
	}

	seed(addrA, addrB, "task-a-open", 1, false)
	seed(addrA, addrB, "task-a-reflow", 2, true)
	seed(addrB, addrA, "task-b-open", 4, false)
	seed(addrB, addrA, "task-b-reflow", 5, true)

	foreignBody, _ := task.EncodeAdmittedFact("task-foreign", task.Spec{TaskID: "task-foreign", Source: addrB, Target: addrA})
	if err := reg.Apply(ctx, addrA, plugin.CommittedFact{
		ID: "foreign", Seq: 7, Timestamp: now, Type: task.TaskRecordFactType, Body: foreignBody,
	}); err != nil {
		t.Fatalf("Apply foreign fact: %v", err)
	}
	if _, ok := reg.Get("task-foreign"); ok {
		t.Fatalf("Apply under scope A admitted a task owned by scope B")
	}

	zeroSnap, err := reg.Snapshot(ctx, event.Address{})
	if err != nil {
		t.Fatalf("Snapshot(zero): %v", err)
	}
	if string(zeroSnap) != "{}" {
		t.Fatalf("Snapshot(zero) = %q, want \"{}\"", zeroSnap)
	}

	partialScopes := []event.Address{
		{AgentID: "agent-a"},
		{SessionID: "session-a"},
	}
	for _, partial := range partialScopes {
		if _, err := reg.Snapshot(ctx, partial); !errors.Is(err, task.ErrSpecMissing) {
			t.Fatalf("Snapshot(%+v) error = %v, want ErrSpecMissing", partial, err)
		}
	}

	snapA, err := reg.Snapshot(ctx, addrA)
	if err != nil {
		t.Fatalf("Snapshot(addrA): %v", err)
	}
	snapB, err := reg.Snapshot(ctx, addrB)
	if err != nil {
		t.Fatalf("Snapshot(addrB): %v", err)
	}
	if err := reg.Restore(ctx, addrA, snapA); err != nil {
		t.Fatalf("Restore(addrA, snapA): %v", err)
	}
	if len(reg.UnsettledTasks(addrB)) != 1 || len(reg.PendingReflow(addrB)) != 1 {
		t.Fatalf("Restore(addrA) disturbed session B tasks: unsettled=%+v pending=%+v", reg.UnsettledTasks(addrB), reg.PendingReflow(addrB))
	}

	if err := reg.Restore(ctx, addrA, []byte(`{}`)); err != nil {
		t.Fatalf("Restore(addrA, empty): %v", err)
	}
	if countTasksForSource(reg.AllTasks(), addrA) != 0 {
		t.Fatalf("empty Restore(addrA) kept session A tasks")
	}
	if len(reg.UnsettledTasks(addrB)) != 1 || len(reg.PendingReflow(addrB)) != 1 {
		t.Fatalf("empty Restore(addrA) erased session B tasks")
	}

	if err := reg.Restore(ctx, event.Address{}, []byte(`{}`)); err != nil {
		t.Fatalf("Restore(zero, empty): %v", err)
	}
	if countTasksForSource(reg.AllTasks(), addrA) != 0 {
		t.Fatalf("zero-scope empty Restore unexpectedly populated session A: %+v", reg.AllTasks())
	}
	if len(reg.UnsettledTasks(addrB)) != 1 || len(reg.PendingReflow(addrB)) != 1 {
		t.Fatalf("zero-scope empty Restore disturbed session B tasks: unsettled=%+v pending=%+v", reg.UnsettledTasks(addrB), reg.PendingReflow(addrB))
	}

	for _, nonEmpty := range [][]byte{snapA, snapB} {
		if err := reg.Restore(ctx, event.Address{}, nonEmpty); !errors.Is(err, task.ErrIllegalTransition) {
			t.Fatalf("Restore(zero, nonEmpty) error = %v, want ErrIllegalTransition", err)
		}
	}
	for _, partial := range partialScopes {
		for _, payload := range [][]byte{[]byte(`{}`), snapA} {
			if err := reg.Restore(ctx, partial, payload); !errors.Is(err, task.ErrSpecMissing) {
				t.Fatalf("Restore(%+v) error = %v, want ErrSpecMissing", partial, err)
			}
		}
	}
	if countTasksForSource(reg.AllTasks(), addrA) != 0 {
		t.Fatalf("rejected Restore polluted session A: %+v", reg.AllTasks())
	}
	if len(reg.UnsettledTasks(addrB)) != 1 || len(reg.PendingReflow(addrB)) != 1 {
		t.Fatalf("rejected Restore disturbed session B tasks: unsettled=%+v pending=%+v", reg.UnsettledTasks(addrB), reg.PendingReflow(addrB))
	}
}

func countTasksForSource(entries []task.TaskEntry, source event.Address) int {
	n := 0
	for _, entry := range entries {
		if entry.Spec.Source == source {
			n++
		}
	}
	return n
}

// TestMemoryRegistryConcurrentAccessAndSnapshotRace verifies race-free concurrent Apply, Snapshot, Restore, and read queries.
// - concurrent workers mutate distinct sessions while readers poll UnsettledTasks, PendingReflow, AllTasks, and Snapshots
// - zero-data-race and deadlock-free completion under -race
func TestMemoryRegistryConcurrentAccessAndSnapshotRace(t *testing.T) {
	ctx := context.Background()
	reg := task.NewMemoryRegistry(task.WithConcurrencyLimit(16), task.WithTerminalTTL(time.Minute))
	now := time.Now().UTC()

	var wg sync.WaitGroup
	for worker := range 4 {
		scope := event.Address{AgentID: event.AgentID(fmt.Sprintf("agent-%d", worker)), SessionID: "s-race"}
		wg.Add(1)
		go func(w int, addr event.Address) {
			defer wg.Done()
			for step := range 20 {
				taskID := event.TaskID(fmt.Sprintf("task-%d-%d", w, step))
				admit, _ := task.EncodeAdmittedFact(taskID, task.Spec{TaskID: taskID, Source: addr})
				settle, _ := task.EncodeSettledFact(taskID, task.StatusSettled, "ok", "evt")
				consume, _ := task.EncodeConsumedFact(taskID, "reflow")
				_ = reg.Apply(ctx, addr, plugin.CommittedFact{ID: event.EventID(fmt.Sprintf("a-%d-%d", w, step)), Seq: int64(step*3 + 1), Timestamp: now, Type: task.TaskRecordFactType, Body: admit})
				_ = reg.PendingReflow(addr)
				_ = reg.UnsettledTasks(addr)
				_ = reg.CheckConcurrencyLimit(addr)
				snap, err := reg.Snapshot(ctx, addr)
				if err == nil && step%5 == 0 {
					_ = reg.Restore(ctx, addr, snap)
				}
				_ = reg.Apply(ctx, addr, plugin.CommittedFact{ID: event.EventID(fmt.Sprintf("s-%d-%d", w, step)), Seq: int64(step*3 + 2), Timestamp: now, Type: task.TaskRecordFactType, Body: settle})
				_ = reg.Apply(ctx, addr, plugin.CommittedFact{ID: event.EventID(fmt.Sprintf("c-%d-%d", w, step)), Seq: int64(step*3 + 3), Timestamp: now, Type: task.TaskRecordFactType, Body: consume})
				_, _ = reg.Get(taskID)
				_ = reg.AllTasks()
				_ = reg.SweepExpired(now.Add(2 * time.Minute))
			}
		}(worker, scope)
	}
	wg.Wait()
}
