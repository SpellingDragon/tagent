package delivery_test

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
	"github.com/SpellingDragon/tagent/runtime/delivery"
)

func TestDeliveryStateHelpersAndSnapshotRoundTrip(t *testing.T) {
	ctx := context.Background()
	if got := delivery.HeldStateOf(""); got != "held.approval" {
		t.Fatalf("HeldStateOf(\"\") = %q, want held.approval", got)
	}
	if reason, ok := delivery.HeldReasonOf("held.retrying"); !ok || reason != "retrying" {
		t.Fatalf("HeldReasonOf(held.retrying) = (%q, %v)", reason, ok)
	}
	if !delivery.StateUnsettled(delivery.StateOwed) || !delivery.StateUnsettled("held.retrying") {
		t.Fatalf("StateUnsettled rejected unsettled states")
	}
	if !delivery.StateSettled(delivery.StateSent) || !delivery.StateSettled(delivery.StateDenied) || delivery.StateSettled(delivery.StateOwed) {
		t.Fatalf("StateSettled classification disagrees")
	}
	if w0, w1, w2 := delivery.BackoffWait(10*time.Millisecond, 0), delivery.BackoffWait(10*time.Millisecond, 1), delivery.BackoffWait(10*time.Millisecond, 2); w0 != 10*time.Millisecond || w1 != 40*time.Millisecond || w2 != 160*time.Millisecond {
		t.Fatalf("BackoffWait sequence = (%v, %v, %v)", w0, w1, w2)
	}

	store := durable.GuardFactStore(ledger.NewMemoryFactStore())
	addr := event.Address{AgentID: "agent-a", SessionID: "session-unit"}
	fixed := time.UnixMilli(1700000000000).UTC()
	consumer := delivery.NewConsumer(store, newSendSpy(0), delivery.WithClock(func() time.Time { return fixed }), delivery.WithBackoff(10*time.Millisecond))
	empty, err := consumer.Snapshot(ctx, addr)
	if err != nil || strings.TrimSpace(string(empty)) != `{"obligations":[]}` {
		t.Fatalf("empty Snapshot = (%q, %v), want explicit empty obligations", empty, err)
	}
	if err := consumer.Restore(ctx, addr, nil); !errors.Is(err, delivery.ErrCorruptSnapshot) {
		t.Fatalf("Restore(nil) = %v, want ErrCorruptSnapshot", err)
	}
	payload := []byte(`{"obligations":[{"id":"obl-unit","state":"held.retrying","target":{"AgentID":"agent-a","SessionID":"session-unit"},"content":"body","attempt":1,"retry_at_ms":1700000000010}]}`)
	if err := consumer.Restore(ctx, addr, payload); err != nil {
		t.Fatalf("Restore(payload): %v", err)
	}
	if err := consumer.Restore(ctx, addr, []byte(`{}`)); err != nil {
		t.Fatalf("Restore({}): %v", err)
	}
	if got := consumer.Obligations(); len(got) != 0 {
		t.Fatalf("Obligations after {} Restore = %+v, want none", got)
	}
	if err := consumer.Restore(ctx, addr, payload); err != nil {
		t.Fatalf("Restore(payload again): %v", err)
	}
	if got := consumer.Obligations(); len(got) != 1 || got[0].ID != "obl-unit" {
		t.Fatalf("Obligations after Restore = %+v, want obl-unit", got)
	}
	if got := consumer.PendingRetries(); len(got) != 1 || got[0].ID != "obl-unit" {
		t.Fatalf("PendingRetries after Restore = %+v, want obl-unit", got)
	}
	if err := consumer.Restore(ctx, addr, []byte(`{"obligations":[]}`)); err != nil {
		t.Fatalf("Restore(empty): %v", err)
	}
	if got := consumer.Obligations(); len(got) != 0 {
		t.Fatalf("Obligations after empty Restore = %+v, want none", got)
	}
	if got := consumer.PendingRetries(); len(got) != 0 {
		t.Fatalf("PendingRetries after empty Restore = %+v, want none", got)
	}

	d := plugin.DeliveryPayload{Target: addr, Content: "settled body"}
	if err := consumer.Settle(ctx, "obl-settled", d); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	records, err := store.Scan(ctx, durable.ScanQuery{Scope: durable.Session(addr), Types: []string{delivery.SettlementType}})
	if err != nil || len(records) != 1 {
		t.Fatalf("scan settlements = (%d, %v), want 1", len(records), err)
	}
	parsed, err := delivery.ParseSettlementRecord(records[0])
	if err != nil || parsed.Obligation != "obl-settled" || parsed.State != delivery.StateSent {
		t.Fatalf("ParseSettlementRecord = (%+v, %v)", parsed, err)
	}
	if st, ok := consumer.StateOf("obl-settled"); !ok || st != delivery.StateSent {
		t.Fatalf("StateOf(obl-settled) = (%q, %v), want sent", st, ok)
	}
}
