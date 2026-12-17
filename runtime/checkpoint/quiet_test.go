package checkpoint_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
)

type factStoreOnly struct {
	durable.FactStore
}

func TestRegisterRefusesNilEmptyAndDuplicateConsumers(t *testing.T) {
	coordinator := checkpoint.NewConsumer(ledger.NewMemoryFactStore())
	if err := coordinator.Register(nil); !errors.Is(err, checkpoint.ErrInvalidConsumer) {
		t.Fatalf("Register(nil) = %v, want ErrInvalidConsumer", err)
	}
	var typedNil *matrixConsumer
	if err := coordinator.Register(typedNil); !errors.Is(err, checkpoint.ErrInvalidConsumer) {
		t.Fatalf("Register(typed nil) = %v, want ErrInvalidConsumer", err)
	}
	if err := coordinator.Register(newMatrixConsumer("")); !errors.Is(err, checkpoint.ErrInvalidConsumer) {
		t.Fatalf("Register(empty name) = %v, want ErrInvalidConsumer", err)
	}
	first := newMatrixConsumer("alpha")
	if err := coordinator.Register(first); err != nil {
		t.Fatalf("Register(alpha) = %v, want nil", err)
	}
	if err := coordinator.Register(newMatrixConsumer("alpha")); !errors.Is(err, checkpoint.ErrDuplicateConsumer) {
		t.Fatalf("Register(duplicate alpha) = %v, want ErrDuplicateConsumer", err)
	}
	if got := len(coordinator.Consumers()); got != 1 {
		t.Fatalf("Consumers() length = %d, want 1", got)
	}
}

func TestScopeAndCommittedFactHelpers(t *testing.T) {
	zeroScope, err := checkpoint.ScopeOfAddress(event.Address{})
	if err != nil || zeroScope != durable.Framework() {
		t.Fatalf("ScopeOfAddress(zero) = (%s, %v), want framework", zeroScope, err)
	}
	addr := event.Address{AgentID: "agent-b", SessionID: "session-z"}
	sessionScope, err := checkpoint.ScopeOfAddress(addr)
	if err != nil || sessionScope != durable.Session(addr) {
		t.Fatalf("ScopeOfAddress(%+v) = (%s, %v), want session scope", addr, sessionScope, err)
	}
	if _, err := checkpoint.ScopeOfAddress(event.Address{AgentID: "agent-b"}); !errors.Is(err, durable.ErrScopeIncomplete) || !errors.Is(err, durable.ErrInvalidScope) {
		t.Fatalf("ScopeOfAddress(partial) = %v, want ErrScopeIncomplete/ErrInvalidScope", err)
	}
	if got, err := checkpoint.AddressOfScope(zeroScope); err != nil || got != (event.Address{}) {
		t.Fatalf("AddressOfScope(framework) = (%+v, %v), want zero address", got, err)
	}
	if got, err := checkpoint.AddressOfScope(sessionScope); err != nil || got != addr {
		t.Fatalf("AddressOfScope(session) = (%+v, %v), want %+v", got, err, addr)
	}
	var unnamed durable.Scope
	if _, err := checkpoint.AddressOfScope(unnamed); !errors.Is(err, durable.ErrInvalidScope) {
		t.Fatalf("AddressOfScope(zero scope) = %v, want ErrInvalidScope", err)
	}

	addresses := []event.Address{
		{AgentID: "agent-b", SessionID: "session-a"},
		{AgentID: "agent-a", SessionID: "session-z"},
		{AgentID: "agent-a", SessionID: "session-a"},
	}
	checkpoint.SortAddresses(addresses)
	if addresses[0].AgentID != "agent-a" || addresses[0].SessionID != "session-a" ||
		addresses[1].AgentID != "agent-a" || addresses[1].SessionID != "session-z" ||
		addresses[2].AgentID != "agent-b" {
		t.Fatalf("SortAddresses = %+v, want agent-a/session-a, agent-a/session-z, agent-b/session-a", addresses)
	}

	stamp := time.UnixMilli(123456)
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:            "f-1",
			Scope:         sessionScope,
			Seq:           7,
			Timestamp:     stamp,
			Type:          event.TypeAgentOutput,
			PayloadSHA256: "abc",
			BodyLen:       5,
			Summary:       "summary",
			Meta:          map[string]string{"k": "v"},
		},
		Body: []byte("hello"),
	}
	fact := checkpoint.CommittedFactOf(record)
	if fact.ID != "f-1" || fact.Seq != 7 || !fact.Timestamp.Equal(stamp) || fact.Type != event.TypeAgentOutput ||
		fact.PayloadSHA256 != "abc" || fact.BodyLen != 5 || fact.Summary != "summary" ||
		fact.Meta["k"] != "v" || string(fact.Body) != "hello" {
		t.Fatalf("CommittedFactOf = %+v, want lossless conversion", fact)
	}
	fact.Meta["k"] = "changed"
	fact.Body[0] = 'H'
	if record.Header.Meta["k"] != "v" || string(record.Body) != "hello" {
		t.Fatalf("CommittedFactOf aliased source meta or body")
	}
}

func TestApplyFactSkipsCheckpointsAndDuplicateWatermarks(t *testing.T) {
	ctx := context.Background()
	consumer := newMatrixConsumer("alpha")
	coordinator := checkpoint.NewConsumer(ledger.NewMemoryFactStore())
	if err := coordinator.Register(consumer); err != nil {
		t.Fatalf("Register(alpha) = %v", err)
	}
	scopeA, _ := checkpoint.ScopeOfAddress(event.Address{AgentID: "agent-a", SessionID: "session-a"})
	scopeB, _ := checkpoint.ScopeOfAddress(event.Address{AgentID: "agent-a", SessionID: "session-b"})
	if err := coordinator.ApplyFact(ctx, scopeA, plugin.CommittedFact{ID: "cp-1", Seq: 1, Type: event.TypeCheckpoint}); err != nil {
		t.Fatalf("ApplyFact(checkpoint) = %v, want nil", err)
	}
	if len(consumer.state(event.Address{AgentID: "agent-a", SessionID: "session-a"})) != 0 {
		t.Fatalf("checkpoint fact reached business consumer Apply")
	}
	if _, ok := coordinator.Watermark("alpha", scopeA); ok {
		t.Fatalf("checkpoint fact recorded a business watermark")
	}
	fact5 := plugin.CommittedFact{ID: "f-5", Seq: 5, Type: event.TypeAgentOutput}
	if err := coordinator.ApplyFact(ctx, scopeA, fact5); err != nil {
		t.Fatalf("ApplyFact(f-5) = %v", err)
	}
	if err := coordinator.ApplyFact(ctx, scopeA, fact5); err != nil {
		t.Fatalf("duplicate ApplyFact(f-5) = %v", err)
	}
	if err := coordinator.ApplyFact(ctx, scopeA, plugin.CommittedFact{ID: "f-4", Seq: 4, Type: event.TypeAgentOutput}); err != nil {
		t.Fatalf("stale ApplyFact(f-4) = %v", err)
	}
	mark, ok := coordinator.Watermark("alpha", scopeA)
	if !ok || mark.Seq != 5 || mark.EventID != "f-5" {
		t.Fatalf("Watermark(alpha, scopeA) = (%+v, %v), want Seq=5 EventID=f-5", mark, ok)
	}
	applied := consumer.state(event.Address{AgentID: "agent-a", SessionID: "session-a"})
	if len(applied) != 1 || applied[0] != "f-5" {
		t.Fatalf("applied facts = %v, want one f-5", applied)
	}
	if _, ok := coordinator.Watermark("alpha", scopeB); ok {
		t.Fatalf("scope B watermark populated by scope A facts")
	}
}

func TestRestoreAllRequiresScopeListerAndStore(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	wrapped := checkpoint.NewConsumer(factStoreOnly{FactStore: store})
	if err := wrapped.RestoreAll(ctx); !errors.Is(err, checkpoint.ErrScopeListerUnsupported) {
		t.Fatalf("RestoreAll on fact-store wrapper = %v, want ErrScopeListerUnsupported", err)
	}
	bare := checkpoint.NewConsumer(nil)
	if _, err := bare.CheckpointScope(ctx, durable.Framework()); !errors.Is(err, checkpoint.ErrNoStore) {
		t.Fatalf("CheckpointScope(nil store) = %v, want ErrNoStore", err)
	}
	if err := bare.RestoreScope(ctx, durable.Framework()); !errors.Is(err, checkpoint.ErrNoStore) {
		t.Fatalf("RestoreScope(nil store) = %v, want ErrNoStore", err)
	}
	if err := bare.RestoreAll(ctx); !errors.Is(err, checkpoint.ErrNoStore) {
		t.Fatalf("RestoreAll(nil store) = %v, want ErrNoStore", err)
	}
}

func TestEmptyScopeExplicitEmptyStateRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	writer := checkpoint.NewConsumer(store)
	if err := writer.Register(newMatrixConsumer("x-consumer")); err != nil {
		t.Fatalf("Register(x-consumer) = %v", err)
	}
	record, err := writer.WriteCheckpoint(ctx, durable.Framework())
	if err != nil {
		t.Fatalf("WriteCheckpoint(framework) = %v", err)
	}
	if record.Header.Type != event.TypeCheckpoint || !strings.Contains(string(record.Body), `"x-consumer":[]`) {
		t.Fatalf("framework checkpoint = type=%q body=%s, want explicit empty x-consumer slice", record.Header.Type, record.Body)
	}
	restored := newMatrixConsumer("x-consumer")
	reader := checkpoint.NewConsumer(store)
	if err := reader.Register(restored); err != nil {
		t.Fatalf("Register(restored x-consumer) = %v", err)
	}
	if err := reader.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll = %v", err)
	}
	if got := restored.state(event.Address{}); len(got) != 0 {
		t.Fatalf("restored framework state = %v, want explicit empty", got)
	}
	mark, ok := reader.Watermark("x-consumer", durable.Framework())
	if !ok || mark.Seq != 0 || mark.EventID != "" {
		t.Fatalf("Watermark(x-consumer, framework) = (%+v, %v), want zero mark recorded", mark, ok)
	}
}

func TestFenceAndFilerLifecycle(t *testing.T) {
	ctx := context.Background()
	fence := checkpoint.NewFence()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	fence.EnterSession(addr)
	fence.LeaveSession(addr)
	if err := fence.AwaitSession(ctx, addr); err != nil {
		t.Fatalf("AwaitSession = %v", err)
	}
	fence.Enter()
	fence.Leave()
	if err := fence.Await(ctx); err != nil {
		t.Fatalf("Await = %v", err)
	}
	fence.Enter()
	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if err := fence.Await(timeoutCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Await with in-flight unit = %v, want DeadlineExceeded", err)
	}
	fence.Leave()

	coordinator := checkpoint.NewConsumer(ledger.NewMemoryFactStore())
	done := make(chan event.Address, 1)
	coordinator.StartFiler(ctx, func(_ context.Context, got event.Address) error {
		done <- got
		return nil
	}, nil)
	coordinator.RequestSessionCheckpoint(event.Address{AgentID: "agent-a"})
	coordinator.RequestSessionCheckpoint(addr)
	select {
	case got := <-done:
		if got != addr {
			t.Fatalf("filer filed %+v, want %+v", got, addr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("filer timed out")
	}
	coordinator.StopFiler()
}
