// 契约: docs/FACT-VOCABULARY.md#families
package delivery_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/delivery"
)

// TestSettlementEncodingAndSliceRoundTrip verifies settlement event construction, parsing, and slice round-tripping.
func TestSettlementEncodingAndSliceRoundTrip(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "chat-a"}
	d := plugin.Delivery{Content: "hello outbound", Lineage: "user", Target: addr}
	heldAt := time.UnixMilli(1700000000000).UTC()
	state := delivery.HeldStateOf(delivery.ReasonApproval)

	evt, err := delivery.BuildSettlementEvent(addr, "delivery-7", state, d, heldAt, nil, heldAt)
	if err != nil {
		t.Fatalf("BuildSettlementEvent: %v", err)
	}
	id, gotState, gotDelivery, gotHeldAt, ok := delivery.ParseSettlement(evt)
	if !ok || id != "delivery-7" || gotState != state || gotDelivery.Content != d.Content || !gotHeldAt.Equal(heldAt) {
		t.Fatalf("ParseSettlement = (%q, %q, %+v, %v, %v)", id, gotState, gotDelivery, gotHeldAt, ok)
	}
	if delivery.HeldSeqOf(id) != 7 {
		t.Fatalf("HeldSeqOf(%q) = %d, want 7", id, delivery.HeldSeqOf(id))
	}

	retryEvt := delivery.BuildRetryAttemptEvent(addr, "delivery-7", 2, d, heldAt)
	rid, attempt, ok := delivery.RetryAttemptOf(retryEvt)
	if !ok || rid != "delivery-7" || attempt != 2 {
		t.Fatalf("RetryAttemptOf = (%q, %d, %v), want (delivery-7, 2, true)", rid, attempt, ok)
	}

	raw, err := delivery.MarshalSlicePayload(
		7,
		event.Address{},
		[]event.SessionID{"chat-a"},
		func(_ event.SessionID, yield func(string, string, plugin.Delivery, time.Time)) {
			yield("delivery-7", state, d, heldAt)
		},
		func(yield func(string, plugin.Delivery, int)) {
			yield("delivery-7", d, 2)
		},
	)
	if err != nil || len(raw) == 0 {
		t.Fatalf("MarshalSlicePayload = (%d bytes, %v)", len(raw), err)
	}
	mat, err := delivery.SessionMaterialFromPayload(raw)
	if err != nil || len(mat.RequiredFacts) != 1 {
		t.Fatalf("SessionMaterialFromPayload = (%+v, %v)", mat, err)
	}
	var seq uint64
	var owedCount, retryCount int
	err = delivery.UnmarshalSlicePayload(
		raw,
		func(s uint64) { seq = s },
		func(_, _ string, _ plugin.Delivery, _ time.Time) { owedCount++ },
		func(_ string, _ plugin.Delivery, _ int) { retryCount++ },
	)
	if err != nil || seq != 7 || owedCount != 1 || retryCount != 1 {
		t.Fatalf("UnmarshalSlicePayload = (seq=%d, owed=%d, retry=%d, err=%v)", seq, owedCount, retryCount, err)
	}
}

// TestApproveRefuseAndBackoff verifies approval/refusal callbacks and exponential backoff bounds.
func TestApproveRefuseAndBackoff(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "chat-a"}
	d := plugin.Delivery{Content: "approved text", Lineage: "user", Target: addr}
	var settled bool
	err := delivery.ApproveHeld(
		ctx,
		"delivery-1",
		d,
		time.Now(),
		true,
		errors.New("no sender"),
		func(context.Context, event.Address, string) error { return nil },
		nil,
		func(context.Context, string, plugin.Delivery) error { settled = true; return nil },
		func(context.Context, string, plugin.Delivery, time.Time, string) error { return nil },
		nil,
	)
	if err != nil || !settled {
		t.Fatalf("ApproveHeld = (settled=%v, err=%v)", settled, err)
	}

	if w0, w1, w2 := delivery.BackoffWait(10*time.Millisecond, 0), delivery.BackoffWait(10*time.Millisecond, 1), delivery.BackoffWait(10*time.Millisecond, 2); w0 != 10*time.Millisecond || w1 != 40*time.Millisecond || w2 != 160*time.Millisecond {
		t.Fatalf("BackoffWait sequence = (%v, %v, %v)", w0, w1, w2)
	}
	longCause := strings.Repeat("故", delivery.FailureNoticeMaxBytes)
	if clipped := delivery.FailureNoticeText(longCause); !strings.HasSuffix(clipped, delivery.FailureNoticeTruncated) {
		t.Fatalf("FailureNoticeText did not truncate with suffix: len=%d", len(clipped))
	}
}
