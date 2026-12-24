package task_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// TestAdmissionReceiptRedactsTaskIdentity verifies that AdmissionReceipt renders only the minimal "ok" confirmation.
// - Text, String, and MarshalJSON omit TaskID, CallID, and internal state words
func TestAdmissionReceiptRedactsTaskIdentity(t *testing.T) {
	receipt := task.AdmissionReceipt{
		CallID:   "call-secret-1",
		TaskID:   "task-secret-deadbeef",
		Accepted: true,
		Kind:     task.AdmissionFresh,
	}
	if receipt.Text() != task.AdmissionReceiptText || receipt.String() != "ok" {
		t.Fatalf("receipt text/string = (%q, %q), want \"ok\"", receipt.Text(), receipt.String())
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	if string(raw) != `"ok"` || strings.Contains(string(raw), string(receipt.TaskID)) || strings.Contains(string(raw), receipt.CallID) {
		t.Fatalf("MarshalJSON = %s, want redacted \"ok\"", raw)
	}
}

// TestMemoryAdmissionDedupAndForget verifies CallIdentity dedup key separation, idempotent admission, lookup, and Forget.
// - first admission returns AdmissionFresh; repeated key returns AdmissionDedup bound to the original TaskID
// - empty dedup key disables deduplication
// - Forget releases keys registered for the task so subsequent admissions are fresh
func TestMemoryAdmissionDedupAndForget(t *testing.T) {
	idA := task.CallIdentity{InstanceID: "inst-1", InvocationID: "inv-1", DecisionID: "dec-1", CallID: "call-1"}
	idB := task.CallIdentity{InstanceID: "inst-2", InvocationID: "inv-1", DecisionID: "dec-1", CallID: "call-1"}
	if idA.DedupKey() == idB.DedupKey() {
		t.Fatalf("distinct instances produced equal DedupKey %q", idA.DedupKey())
	}

	adm := task.NewMemoryAdmission()
	first := adm.AdmitKey(idA.DedupKey(), "call-1", "task-1")
	if !first.Accepted || first.Kind != task.AdmissionFresh || first.TaskID != "task-1" {
		t.Fatalf("first AdmitKey = %+v, want fresh task-1", first)
	}
	dup := adm.AdmitKey(idA.DedupKey(), "call-1", "task-2")
	if !dup.Accepted || dup.Kind != task.AdmissionDedup || dup.TaskID != "task-1" {
		t.Fatalf("dup AdmitKey = %+v, want dedup task-1", dup)
	}
	if got, ok := adm.Lookup(idA.DedupKey()); !ok || got != "task-1" {
		t.Fatalf("Lookup = (%q, %v), want (task-1, true)", got, ok)
	}
	if unkeyed := adm.AdmitKey("", "call-u", "task-u"); unkeyed.Kind != task.AdmissionFresh {
		t.Fatalf("empty-key admission = %+v, want fresh", unkeyed)
	}

	adm.Forget("task-1")
	if _, ok := adm.Lookup(idA.DedupKey()); ok {
		t.Fatalf("Lookup succeeded after Forget(task-1)")
	}
	fresh := adm.AdmitKey(idA.DedupKey(), "call-1", "task-3")
	if fresh.Kind != task.AdmissionFresh || fresh.TaskID != "task-3" {
		t.Fatalf("post-Forget AdmitKey = %+v, want fresh task-3", fresh)
	}
}

// TestCallFrameValueContract verifies CallFrame context helpers.
// - WithCallFrame and CallFrameFrom round-trip the frame without mutating the parent context
func TestCallFrameValueContract(t *testing.T) {
	base := context.Background()
	if _, ok := task.CallFrameFrom(base); ok {
		t.Fatalf("empty context carried a CallFrame")
	}
	frame := task.CallFrame{
		Identity:  task.CallIdentity{InstanceID: "inst", InvocationID: "inv", DecisionID: "dec", CallID: "call"},
		Address:   event.Address{AgentID: "main", SessionID: "s-1"},
		Execution: task.Serialization("serial"),
	}
	got, ok := task.CallFrameFrom(task.WithCallFrame(base, frame))
	if !ok || got != frame {
		t.Fatalf("CallFrameFrom = (%+v, %v), want %+v", got, ok, frame)
	}
	if task.ErrCallFrameMissing == nil {
		t.Fatalf("ErrCallFrameMissing is nil")
	}
}
