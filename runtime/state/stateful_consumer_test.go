package state_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

func TestSkillLedgerIsolatedPerBindingsInstance(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	entries := map[event.AgentID]state.AgentBinding{
		addr.AgentID: {Model: &anchorStubModel{name: "m"}},
	}
	left, err := state.NewBindings(entries)
	if err != nil {
		t.Fatalf("NewBindings left: %v", err)
	}
	right, err := state.NewBindings(entries)
	if err != nil {
		t.Fatalf("NewBindings right: %v", err)
	}
	if err := left.SkillLedger().Record(addr, state.LoadedSkill{Name: "runbook", Body: "LEFT_BODY"}); err != nil {
		t.Fatalf("left Record: %v", err)
	}
	if _, ok := left.SkillLedger().Get(addr, "runbook"); !ok {
		t.Fatalf("left ledger misses its recorded skill")
	}
	if _, ok := right.SkillLedger().Get(addr, "runbook"); ok {
		t.Fatalf("right ledger observed the skill of an independent Bindings instance")
	}
	skills := left.SkillLedger().SkillsFor(addr)
	if len(skills) != 1 || skills[0].Body != "LEFT_BODY" {
		t.Fatalf("SkillsFor = %+v, want the recorded skill", skills)
	}
	ctx := state.WithSkillLedger(context.Background(), right.SkillLedger(), addr)
	if err := state.RecordLoadedSkill(ctx, state.LoadedSkill{Name: "second", Body: "RIGHT_BODY"}); err != nil {
		t.Fatalf("RecordLoadedSkill: %v", err)
	}
	if names := right.SkillLedger().Names(addr); len(names) != 1 || names[0] != "second" {
		t.Fatalf("right ledger names = %v, want [second]", names)
	}
	if err := state.RecordLoadedSkill(context.Background(), state.LoadedSkill{Name: "none"}); err == nil {
		t.Fatalf("RecordLoadedSkill without a carried ledger succeeded, want an error")
	}
}

func TestDurableCommitStatefulConsumerOverFactStore(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	commit := state.NewEmptyDurableCommit(store, nil)
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	spec := task.Spec{
		CallID: "call-1", DedupKey: "dedup-1", InvocationID: "inv-1", InstanceID: "inst-1",
		Description: "task", Source: addr, Target: addr, TriggerSource: "user", Execution: "serialized",
	}
	if err := commit.Declare(ctx, "task-1", spec); err != nil {
		t.Fatalf("Declare: %v", err)
	}
	notice := task.Notice{TaskID: "task-1", Round: 1, Kind: task.NoticeSettled, Seq: 0, Event: "fact-1"}
	envelope := task.Envelope{Notice: notice, Target: addr, Source: addr, TargetInstance: "inst-1"}
	result, err := commit.Commit(ctx, task.CommitRecord{
		MutationID: "mutation-1", TaskID: "task-1", ExpectedRevision: 0, Status: task.StatusRunning, Outbox: []task.Envelope{envelope},
	})
	if err != nil || result != task.CommitCommitted {
		t.Fatalf("Commit = (%v, %v), want committed", result, err)
	}
	mailbox := state.NewMemoryStore(state.NewAuthority(), commit)
	if err := mailbox.TrackDelivery(ctx, "task-1", task.HandoffTarget{Target: addr, TargetInstance: "inst-1"}); err != nil {
		t.Fatalf("TrackDelivery: %v", err)
	}
	mailboxConsumer := state.NewMailboxConsumer(mailbox)
	mailPayload, err := mailboxConsumer.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("mailbox Snapshot: %v", err)
	}
	if err := mailboxConsumer.Restore(ctx, addr, mailPayload); err != nil {
		t.Fatalf("mailbox Restore: %v", err)
	}
	seats := mailbox.Unconsumed()
	if len(seats) != 1 {
		t.Fatalf("Unconsumed seats = %+v, want the committed task-1 notification", seats)
	}
	seat := seats[0]
	if err := mailbox.Claim(ctx, seat.Address, seat.Instance, seat.AcceptSeq); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if err := mailbox.RecordAttempt(ctx, notice, state.SettleAttempt{Terminal: "completed"}); err != nil {
		t.Fatalf("RecordAttempt: %v", err)
	}
	if err := mailbox.Consume(ctx, seat.Address, seat.Instance, seat.AcceptSeq); err != nil {
		t.Fatalf("Consume: %v", err)
	}
	if owed := commit.OwedNotices(); len(owed) != 0 {
		t.Fatalf("OwedNotices = %+v, want none after consumption", owed)
	}

	reopened := state.NewEmptyDurableCommit(store, nil)
	if err := reopened.Seat(ctx, nil, nil); err != nil {
		t.Fatalf("Seat load: %v", err)
	}
	if reopened.Revision("task-1") != 1 || len(reopened.Facts("task-1")) != 1 {
		t.Fatalf("reopened revision/facts = (%d, %d), want (1, 1)", reopened.Revision("task-1"), len(reopened.Facts("task-1")))
	}
	if len(reopened.ReceiptsOf("task-1").Consumed) != 1 || len(reopened.ReceiptsOf("task-1").Attempts) != 1 {
		t.Fatalf("reopened receipts = %+v, want one consumed and one attempt", reopened.ReceiptsOf("task-1"))
	}

	snap, err := reopened.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap) == 0 || string(snap) == "null" {
		t.Fatalf("Snapshot = %q, want explicit JSON", string(snap))
	}
	var decoded state.DurableCommitState
	if err := json.Unmarshal(snap, &decoded); err != nil || len(decoded.Tasks) != 1 || decoded.Tasks[0].TaskID != "task-1" {
		t.Fatalf("Snapshot decodes to (%+v, %v), want task-1", decoded, err)
	}
	fresh := state.NewEmptyDurableCommit(ledger.NewMemoryFactStore(), nil)
	if err := fresh.Restore(ctx, addr, snap); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if fresh.Revision("task-1") != 1 {
		t.Fatalf("restored revision = %d, want 1", fresh.Revision("task-1"))
	}
	chain, err := fresh.Records(ctx, "task-1")
	if err != nil || len(chain) != 1 || chain[0].Spec.CallID != "call-1" {
		t.Fatalf("restored Records = (%+v, %v), want task-1 spec", chain, err)
	}
	emptySnap, err := state.NewEmptyDurableCommit(ledger.NewMemoryFactStore(), nil).Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("empty Snapshot: %v", err)
	}
	if !strings.Contains(string(emptySnap), `"tasks":[]`) {
		t.Fatalf("empty Snapshot = %q, want tasks []", string(emptySnap))
	}
	if err := fresh.Restore(ctx, addr, []byte(`{"tasks":[]}`)); err != nil {
		t.Fatalf("Restore explicit empty: %v", err)
	}
	if len(fresh.Facts("task-1")) != 0 || fresh.Revision("task-1") != 0 {
		t.Fatalf("explicit empty Restore kept task-1 state")
	}
	if err := fresh.Restore(ctx, addr, []byte(`{broken`)); err == nil {
		t.Fatalf("corrupt Restore succeeded, want an error")
	}
}

func TestMailboxConsumerExplicitEmptyAndRestoreOverFactStore(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	commit := state.NewEmptyDurableCommit(store, nil)
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	spec := task.Spec{
		CallID: "call-2", DedupKey: "dedup-2", InvocationID: "inv-2", InstanceID: "inst-2",
		Description: "task", Source: addr, Target: addr, TriggerSource: "user",
	}
	if err := commit.Declare(ctx, "task-2", spec); err != nil {
		t.Fatalf("Declare: %v", err)
	}
	notice := task.Notice{TaskID: "task-2", Round: 1, Kind: task.NoticeSettled, Seq: 0, Event: "fact-2"}
	if _, err := commit.Commit(ctx, task.CommitRecord{
		MutationID: "m-2", TaskID: "task-2", ExpectedRevision: 0, Status: task.StatusRunning,
		Outbox: []task.Envelope{{Notice: notice, Target: addr, Source: addr, TargetInstance: "inst-2"}},
	}); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	mailbox := state.NewMemoryStore(state.NewAuthority(), commit)
	if err := mailbox.TrackDelivery(ctx, "task-2", task.HandoffTarget{Target: addr, TargetInstance: "inst-2"}); err != nil {
		t.Fatalf("TrackDelivery: %v", err)
	}
	consumer := state.NewMailboxConsumer(mailbox)
	if consumer.Name() != state.StateSliceMailbox {
		t.Fatalf("consumer Name = %q, want %q", consumer.Name(), state.StateSliceMailbox)
	}
	var _ plugin.StatefulConsumer = consumer
	payload, err := consumer.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !strings.Contains(string(payload), `"owed":[`) {
		t.Fatalf("Snapshot = %q, want an explicit owed list", string(payload))
	}
	if err := consumer.Restore(ctx, addr, payload); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	seats := mailbox.Unconsumed()
	if len(seats) != 1 || seats[0].Notice != notice || seats[0].Address != addr {
		t.Fatalf("restored seats = %+v, want one seat at %+v for %+v", seats, addr, notice)
	}
	emptyMailbox := state.NewMemoryStore(state.NewAuthority())
	emptyConsumer := state.NewMailboxConsumer(emptyMailbox)
	emptyPayload, err := emptyConsumer.Snapshot(ctx, event.Address{})
	if err != nil {
		t.Fatalf("empty Snapshot: %v", err)
	}
	if string(emptyPayload) != `{"owed":[]}` {
		t.Fatalf("empty Snapshot = %q, want {\"owed\":[]}", string(emptyPayload))
	}
	if err := emptyConsumer.Restore(ctx, addr, []byte(`{"owed":[]}`)); err != nil {
		t.Fatalf("empty Restore: %v", err)
	}
	if err := emptyConsumer.Restore(ctx, addr, []byte(`{bad`)); err == nil {
		t.Fatalf("corrupt mailbox payload restore succeeded, want an error")
	}
	_ = durable.Framework()
}
