package task

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// TestTaskFactCodecRoundTripAndValidation verifies encoding, decoding, and validation of the three task fact transitions.
// - EncodeAdmittedFact fills an empty spec.TaskID and rejects missing source or mismatched IDs
// - EncodeSettledFact accepts every terminal status including StatusInterrupted with "interrupted" in JSON
// - EncodeSettledFact refuses non-terminal statuses with ErrIllegalTransition
// - DecodeTaskFact rejects corrupt JSON, missing identity, unknown transitions, and mismatched status names
func TestTaskFactCodecRoundTripAndValidation(t *testing.T) {
	source := event.Address{AgentID: "main", SessionID: "s-1"}
	target := event.Address{AgentID: "worker", SessionID: "s-w1"}

	admittedBytes, err := EncodeAdmittedFact("task-crash-1", Spec{
		CallID: "call-1",
		Source: source,
		Target: target,
	})
	if err != nil {
		t.Fatalf("EncodeAdmittedFact: %v", err)
	}
	admitted, err := DecodeTaskFact(admittedBytes)
	if err != nil {
		t.Fatalf("DecodeTaskFact(admitted): %v", err)
	}
	if admitted.Transition != TransitionAdmitted || admitted.TaskID != "task-crash-1" || admitted.Spec.TaskID != "task-crash-1" || admitted.Status != StatusAccepted {
		t.Fatalf("decoded admitted = %+v, want admitted task-crash-1 accepted", admitted)
	}
	if _, err := EncodeAdmittedFact("", Spec{Source: source}); err == nil {
		t.Fatalf("EncodeAdmittedFact accepted empty taskID")
	}
	if _, err := EncodeAdmittedFact("task-a", Spec{TaskID: "task-b", Source: source}); err == nil {
		t.Fatalf("EncodeAdmittedFact accepted mismatched spec.TaskID")
	}
	if _, err := EncodeAdmittedFact("task-a", Spec{}); !errors.Is(err, ErrSpecMissing) {
		t.Fatalf("EncodeAdmittedFact without source = %v, want ErrSpecMissing", err)
	}

	terminals := []Status{StatusSettled, StatusFailed, StatusCancelled, StatusInterrupted}
	for _, st := range terminals {
		raw, encErr := EncodeSettledFact("task-crash-1", st, "summary", "evt-res")
		if encErr != nil {
			t.Fatalf("EncodeSettledFact(%s): %v", st, encErr)
		}
		if st == StatusInterrupted && !strings.Contains(string(raw), "interrupted") {
			t.Fatalf("encoded interrupted fact %s does not contain \"interrupted\"", raw)
		}
		got, decErr := DecodeTaskFact(raw)
		if decErr != nil {
			t.Fatalf("DecodeTaskFact(%s): %v", st, decErr)
		}
		if got.Transition != TransitionSettled || got.Status != st || got.StatusName != st.String() || got.ResultText != "summary" || got.ResultEvent != "evt-res" {
			t.Fatalf("decoded settled(%s) = %+v", st, got)
		}
	}
	for _, st := range []Status{StatusUnknown, StatusAccepted, StatusRunning, statusProgressRetired, StatusAwaitingApproval} {
		if _, err := EncodeSettledFact("task-x", st, "", ""); !errors.Is(err, ErrIllegalTransition) {
			t.Fatalf("EncodeSettledFact(%d) = %v, want ErrIllegalTransition", st, err)
		}
	}

	nameOnly, err := DecodeTaskFact([]byte(`{"transition":"settled","task_id":"task-name","status_name":"interrupted"}`))
	if err != nil || nameOnly.Status != StatusInterrupted {
		t.Fatalf("DecodeTaskFact(status_name only) = (%+v, %v), want StatusInterrupted", nameOnly, err)
	}

	consumedBytes, err := EncodeConsumedFact("task-crash-1", "evt-reflow")
	if err != nil {
		t.Fatalf("EncodeConsumedFact: %v", err)
	}
	consumed, err := DecodeTaskFact(consumedBytes)
	if err != nil || consumed.Transition != TransitionConsumed || consumed.ConsumedEvent != "evt-reflow" {
		t.Fatalf("DecodeTaskFact(consumed) = (%+v, %v)", consumed, err)
	}
	if _, err := EncodeConsumedFact("", "evt-reflow"); err == nil {
		t.Fatalf("EncodeConsumedFact accepted empty taskID")
	}

	invalidPayloads := []string{
		`{bad`,
		`{"transition":"admitted"}`,
		`{"transition":"bogus","task_id":"task-1"}`,
		`{"transition":"settled","task_id":"task-1","status":1,"status_name":"accepted"}`,
		`{"transition":"settled","task_id":"task-1","status":4,"status_name":"interrupted"}`,
		`{"transition":"settled","task_id":"task-1","status_name":"nonexistent"}`,
	}
	for _, payload := range invalidPayloads {
		if _, err := DecodeTaskFact([]byte(payload)); err == nil {
			t.Fatalf("DecodeTaskFact(%s) succeeded, want error", payload)
		}
	}
}

// TestSingleLedgerLifecycleAndInvalidTransitions verifies the three-stage fold, idempotency, queries, concurrency limits, and expiry sweeping.
// - admitted tasks appear in UnsettledTasks and transition cleanly to every terminal status
// - terminal tasks appear in PendingReflow ordered by LastSeq and disappear once consumed
// - duplicate admitted, terminal, and consumed facts are idempotent and never regress state
// - consuming a non-terminal task returns ErrIllegalTransition and orphan settled facts are ignored
// - concurrency limit counts only non-terminal tasks and SweepExpired drops only expired consumed terminals
func TestSingleLedgerLifecycleAndInvalidTransitions(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "main", SessionID: "s-life"}
	otherAddr := event.Address{AgentID: "other", SessionID: "s-other"}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	reg := NewMemoryRegistry(WithConcurrencyLimit(2), WithTerminalTTL(time.Hour))

	if _, ok := reg.Get("missing"); ok {
		t.Fatalf("Get(missing) succeeded, want false")
	}
	if StatusInterrupted.String() != "interrupted" || !StatusInterrupted.IsTerminal() {
		t.Fatalf("StatusInterrupted metadata = (%q, %v), want (\"interrupted\", true)", StatusInterrupted.String(), StatusInterrupted.IsTerminal())
	}
	if statusProgressRetired.isStorable() || StatusUnknown.isStorable() {
		t.Fatalf("retired or unknown status reported storable")
	}

	mustApply := func(scope event.Address, id event.EventID, seq int64, stamp time.Time, body []byte) {
		t.Helper()
		err := reg.Apply(ctx, scope, plugin.CommittedFact{
			ID:        id,
			Seq:       seq,
			Timestamp: stamp,
			Type:      TaskRecordFactType,
			Body:      body,
		})
		if err != nil {
			t.Fatalf("Apply(%s): %v", id, err)
		}
	}

	admit := func(scope event.Address, taskID event.TaskID, seq int64, stamp time.Time) {
		t.Helper()
		raw, err := EncodeAdmittedFact(taskID, Spec{TaskID: taskID, Source: scope})
		if err != nil {
			t.Fatalf("EncodeAdmittedFact(%s): %v", taskID, err)
		}
		mustApply(scope, event.EventID("admit-"+taskID), seq, stamp, raw)
	}
	settle := func(scope event.Address, taskID event.TaskID, st Status, seq int64, stamp time.Time) {
		t.Helper()
		raw, err := EncodeSettledFact(taskID, st, "done-"+st.String(), event.EventID("res-"+taskID))
		if err != nil {
			t.Fatalf("EncodeSettledFact(%s): %v", taskID, err)
		}
		mustApply(scope, event.EventID("settle-"+string(taskID)+"-"+st.String()), seq, stamp, raw)
	}
	consume := func(scope event.Address, taskID event.TaskID, seq int64, stamp time.Time) {
		t.Helper()
		raw, err := EncodeConsumedFact(taskID, event.EventID("reflow-"+taskID))
		if err != nil {
			t.Fatalf("EncodeConsumedFact(%s): %v", taskID, err)
		}
		mustApply(scope, event.EventID("consume-"+taskID), seq, stamp, raw)
	}

	settle(addr, "orphan", StatusFailed, 1, base)
	if _, ok := reg.Get("orphan"); ok {
		t.Fatalf("orphan settled fact created an entry")
	}

	admit(addr, "t1", 2, base)
	admit(addr, "t2", 3, base.Add(time.Second))
	admit(otherAddr, "t-other", 4, base.Add(2*time.Second))

	if err := reg.CheckConcurrencyLimit(addr); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("CheckConcurrencyLimit(addr) = %v, want ErrConcurrencyLimit", err)
	}
	if err := reg.CheckConcurrencyLimit(otherAddr); err != nil {
		t.Fatalf("CheckConcurrencyLimit(otherAddr) = %v, want nil", err)
	}
	if got := len(reg.UnsettledTasks()); got != 3 {
		t.Fatalf("UnsettledTasks() = %d, want 3", got)
	}
	if got := len(reg.UnsettledTasks(addr)); got != 2 {
		t.Fatalf("UnsettledTasks(addr) = %d, want 2", got)
	}
	if got := len(reg.UnsettledTasks(event.Address{})); got != 3 {
		t.Fatalf("UnsettledTasks(zero) = %d, want 3", got)
	}

	badConsume, err := EncodeConsumedFact("t1", "evt-bad")
	if err != nil {
		t.Fatalf("EncodeConsumedFact: %v", err)
	}
	err = reg.Apply(ctx, addr, plugin.CommittedFact{
		ID: "bad-consume", Seq: 5, Timestamp: base.Add(3 * time.Second),
		Type: TaskRecordFactType, Body: badConsume,
	})
	if !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("consuming non-terminal task = %v, want ErrIllegalTransition", err)
	}

	settle(addr, "t2", StatusInterrupted, 6, base.Add(4*time.Second))
	settle(addr, "t1", StatusSettled, 7, base.Add(5*time.Second))
	settle(addr, "t1", StatusFailed, 8, base.Add(6*time.Second))
	admit(addr, "t1", 9, base.Add(7*time.Second))

	if err := reg.CheckConcurrencyLimit(addr); err != nil {
		t.Fatalf("CheckConcurrencyLimit after settling = %v, want nil", err)
	}
	entry, ok := reg.Get("t1")
	if !ok || entry.Status != StatusSettled {
		t.Fatalf("Get(t1) = (%+v, %v), want StatusSettled", entry, ok)
	}
	pending := reg.PendingReflow(addr)
	if len(pending) != 2 || pending[0].TaskID != "t2" || pending[1].TaskID != "t1" {
		t.Fatalf("PendingReflow(addr) = %+v, want [t2, t1] ordered by LastSeq", pending)
	}

	consume(addr, "t2", 10, base.Add(10*time.Second))
	consume(addr, "t2", 11, base.Add(11*time.Second))
	pending = reg.PendingReflow(addr)
	if len(pending) != 1 || pending[0].TaskID != "t1" {
		t.Fatalf("PendingReflow after consuming t2 = %+v, want [t1]", pending)
	}

	if removed := reg.SweepExpired(base.Add(30 * time.Minute)); removed != 0 {
		t.Fatalf("SweepExpired(30m) = %d, want 0", removed)
	}
	if removed := reg.SweepExpired(base.Add(2 * time.Hour)); removed != 1 {
		t.Fatalf("SweepExpired(2h) = %d, want 1 (consumed t2 only)", removed)
	}
	if _, ok := reg.Get("t2"); ok {
		t.Fatalf("expired consumed task t2 still present")
	}
	if _, ok := reg.Get("t1"); !ok {
		t.Fatalf("unconsumed terminal task t1 was swept")
	}
	if _, ok := reg.Get("t-other"); !ok {
		t.Fatalf("active task t-other was swept")
	}
	if got := len(reg.PendingReflow(addr)); got != 1 {
		t.Fatalf("PendingReflow(addr) = %d, want 1", got)
	}
	if got := len(reg.AllTasks()); got != 2 {
		t.Fatalf("AllTasks() = %d, want 2", got)
	}
}

// TestMemoryRegistryAllTasksDeterministicOrder verifies cross-session enumeration order and empty nil return.
// - nil or empty registry returns nil
// - AllTasks includes unsettled, unconsumed terminal, and consumed terminal entries across all sessions
// - entries are ordered deterministically by (Source.AgentID, Source.SessionID, LastSeq, TaskID)
func TestMemoryRegistryAllTasksDeterministicOrder(t *testing.T) {
	ctx := context.Background()
	var nilReg *MemoryRegistry
	if got := nilReg.AllTasks(); got != nil {
		t.Fatalf("nil AllTasks() = %#v, want nil", got)
	}

	reg := NewMemoryRegistry()
	if got := reg.AllTasks(); got != nil {
		t.Fatalf("empty AllTasks() = %#v, want nil", got)
	}

	addrB2 := event.Address{AgentID: "agent-b", SessionID: "s-2"}
	addrA2 := event.Address{AgentID: "agent-a", SessionID: "s-2"}
	addrA1 := event.Address{AgentID: "agent-a", SessionID: "s-1"}
	base := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)

	apply := func(scope event.Address, id event.EventID, seq int64, body []byte) {
		t.Helper()
		if err := reg.Apply(ctx, scope, plugin.CommittedFact{
			ID:        id,
			Seq:       seq,
			Timestamp: base.Add(time.Duration(seq) * time.Second),
			Type:      TaskRecordFactType,
			Body:      body,
		}); err != nil {
			t.Fatalf("Apply(%s): %v", id, err)
		}
	}
	admit := func(scope event.Address, taskID event.TaskID, seq int64) {
		t.Helper()
		raw, err := EncodeAdmittedFact(taskID, Spec{TaskID: taskID, Source: scope})
		if err != nil {
			t.Fatalf("EncodeAdmittedFact(%s): %v", taskID, err)
		}
		apply(scope, event.EventID("adm-"+taskID), seq, raw)
	}
	settle := func(scope event.Address, taskID event.TaskID, st Status, seq int64) {
		t.Helper()
		raw, err := EncodeSettledFact(taskID, st, "res-"+string(taskID), event.EventID("ev-"+taskID))
		if err != nil {
			t.Fatalf("EncodeSettledFact(%s): %v", taskID, err)
		}
		apply(scope, event.EventID("set-"+taskID), seq, raw)
	}
	consume := func(scope event.Address, taskID event.TaskID, seq int64) {
		t.Helper()
		raw, err := EncodeConsumedFact(taskID, event.EventID("con-"+taskID))
		if err != nil {
			t.Fatalf("EncodeConsumedFact(%s): %v", taskID, err)
		}
		apply(scope, event.EventID("con-"+taskID), seq, raw)
	}

	admit(addrB2, "b-open", 10)
	admit(addrA2, "a2-settled-unconsumed", 1)
	settle(addrA2, "a2-settled-unconsumed", StatusSettled, 5)
	admit(addrA1, "a1-consumed", 2)
	settle(addrA1, "a1-consumed", StatusSettled, 4)
	consume(addrA1, "a1-consumed", 9)
	admit(addrA1, "a1-tie-b", 5)
	admit(addrA1, "a1-tie-a", 5)
	admit(addrA1, "a1-unconsumed", 1)
	settle(addrA1, "a1-unconsumed", StatusSettled, 3)

	got := reg.AllTasks()
	wantIDs := []event.TaskID{
		"a1-unconsumed",
		"a1-tie-a",
		"a1-tie-b",
		"a1-consumed",
		"a2-settled-unconsumed",
		"b-open",
	}
	if len(got) != len(wantIDs) {
		t.Fatalf("AllTasks() count = %d, want %d: %+v", len(got), len(wantIDs), got)
	}
	for i, want := range wantIDs {
		if got[i].TaskID != want {
			t.Fatalf("AllTasks()[%d] = (%s, src=%v, seq=%d), want %s", i, got[i].TaskID, got[i].Spec.Source, got[i].LastSeq, want)
		}
	}
	if got[0].Status != StatusSettled || got[0].Consumed {
		t.Fatalf("AllTasks()[0] = %+v, want settled unconsumed", got[0])
	}
	if got[3].Status != StatusSettled || !got[3].Consumed {
		t.Fatalf("AllTasks()[3] = %+v, want settled consumed", got[3])
	}
	if got[5].Status.IsTerminal() {
		t.Fatalf("AllTasks()[5] = %+v, want non-terminal", got[5])
	}

	got[0].ResultText = "mutated"
	fresh, ok := reg.Get("a1-unconsumed")
	if !ok || fresh.ResultText != "res-a1-unconsumed" {
		t.Fatalf("registry state mutated through AllTasks snapshot: %+v", fresh)
	}
}
