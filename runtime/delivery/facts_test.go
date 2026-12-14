// 契约: docs/FACT-VOCABULARY.md#families
package delivery_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/delivery"
)

var (
	errStubMissingFact = errors.New("missing")
	errStubClosed      = errors.New("closed")
	errStubNoSender    = errors.New("no sender")
)

type stubDeliveryPorts struct {
	mu        sync.Mutex
	sent      []plugin.Delivery
	committed []event.Event
	synced    int
	sendErr   error
}

func (s *stubDeliveryPorts) HostCtx() context.Context                       { return context.Background() }
func (s *stubDeliveryPorts) HaltedOrClosed() bool                           { return false }
func (s *stubDeliveryPorts) Closed() bool                                   { return false }
func (s *stubDeliveryPorts) ClosedErr() error                               { return errStubClosed }
func (s *stubDeliveryPorts) MissingSenderErr() error                        { return errStubNoSender }
func (s *stubDeliveryPorts) MissingFactErr() error                          { return errStubMissingFact }
func (s *stubDeliveryPorts) EntryAgent() event.AgentID                      { return "agent-a" }
func (s *stubDeliveryPorts) HasSender() bool                                { return true }
func (s *stubDeliveryPorts) Ruler() plugin.DeliveryRuler                    { return nil }
func (s *stubDeliveryPorts) DeliversAt(event.Address) bool                  { return true }
func (s *stubDeliveryPorts) ActiveBindings(event.SessionID) []event.Address { return nil }
func (s *stubDeliveryPorts) SessionFacts(event.Address) []event.Event       { return nil }
func (s *stubDeliveryPorts) EnterSessionFence(event.Address)                {}
func (s *stubDeliveryPorts) LeaveSessionFence(event.Address)                {}
func (s *stubDeliveryPorts) LookupLiveFact(k event.EventID) (event.Event, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, evt := range s.committed {
		if evt.Key == k {
			return evt, true
		}
	}
	return event.Event{}, false
}
func (s *stubDeliveryPorts) LookupCommitted(_ context.Context, k event.EventID) (event.Event, error) {
	if evt, ok := s.LookupLiveFact(k); ok {
		return evt, nil
	}
	return event.Event{}, errStubMissingFact
}
func (s *stubDeliveryPorts) LookupInSession(ctx context.Context, _ event.Address, k event.EventID) (event.Event, bool, error) {
	if evt, ok := s.LookupLiveFact(k); ok {
		return evt, true, nil
	}
	return event.Event{}, false, nil
}
func (s *stubDeliveryPorts) CommitToSession(_ context.Context, _ event.Address, evt event.Event) (event.EventID, error) {
	s.mu.Lock()
	s.committed = append(s.committed, evt)
	s.mu.Unlock()
	return evt.Key, nil
}
func (s *stubDeliveryPorts) DurableLog() durable.FactLog { return nil }
func (s *stubDeliveryPorts) BackoffUnit() time.Duration  { return 10 * time.Millisecond }
func (s *stubDeliveryPorts) RegisteredPartitions() []int { return nil }
func (s *stubDeliveryPorts) HasTier() bool               { return false }
func (s *stubDeliveryPorts) EachPastCut(context.Context, string, func(ledger.StoredEvent) error) error {
	return nil
}
func (s *stubDeliveryPorts) SummaryMaxRunes() int  { return 64 }
func (s *stubDeliveryPorts) Infof(string, ...any)  {}
func (s *stubDeliveryPorts) Warnf(string, ...any)  {}
func (s *stubDeliveryPorts) Debugf(string, ...any) {}
func (s *stubDeliveryPorts) SyncMirror() {
	s.mu.Lock()
	s.synced++
	s.mu.Unlock()
}
func (s *stubDeliveryPorts) Send(_ context.Context, addr event.Address, content string) error {
	if s.sendErr != nil {
		return s.sendErr
	}
	s.mu.Lock()
	s.sent = append(s.sent, plugin.Delivery{Target: addr, Content: content})
	s.mu.Unlock()
	return nil
}

type stubApprovePorts struct {
	settled bool
}

func (p *stubApprovePorts) HasSender() bool                                          { return true }
func (p *stubApprovePorts) Send(context.Context, event.Address, string) error        { return nil }
func (p *stubApprovePorts) ScheduleRedrive(context.Context, string, plugin.Delivery) {}
func (p *stubApprovePorts) Settle(context.Context, string, plugin.Delivery) error {
	p.settled = true
	return nil
}
func (p *stubApprovePorts) RestoreHeld(context.Context, string, plugin.Delivery, time.Time, string) error {
	return nil
}
func (p *stubApprovePorts) Infof(string, ...any) {}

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

	h := delivery.NewHost(&stubDeliveryPorts{})
	defer h.StopRetries()
	h.ParkHeld("delivery-7", d, heldAt)
	h.NoteDeliveryState(addr.SessionID, "delivery-7", state)
	h.ScheduleRetry("delivery-7", d, 2)

	raw, err := h.MarshalSlice(event.Address{})
	if err != nil || len(raw) == 0 {
		t.Fatalf("MarshalSlice = (%d bytes, %v)", len(raw), err)
	}
	mat, err := delivery.SessionMaterialFromPayload(raw)
	if err != nil || len(mat.RequiredFacts) != 1 {
		t.Fatalf("SessionMaterialFromPayload = (%+v, %v)", mat, err)
	}

	recovered := delivery.NewHost(&stubDeliveryPorts{})
	defer recovered.StopRetries()
	if err := recovered.RestoreSlice(raw); err != nil {
		t.Fatalf("RestoreSlice: %v", err)
	}
	held := recovered.HeldDeliveries()
	if len(held) != 1 || held[0].ID != "delivery-7" {
		t.Fatalf("HeldDeliveries = %+v", held)
	}
}

// TestApproveRefuseAndBackoff verifies approval/refusal callbacks, host approval/refusal, and backoff bounds.
func TestApproveRefuseAndBackoff(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "chat-a"}
	d := plugin.Delivery{Content: "approved text", Lineage: "user", Target: addr}
	ports := &stubApprovePorts{}
	err := delivery.ApproveHeld(ctx, "delivery-1", d, time.Now(), errors.New("no sender"), ports)
	if err != nil || !ports.settled {
		t.Fatalf("ApproveHeld = (settled=%v, err=%v)", ports.settled, err)
	}

	stub := &stubDeliveryPorts{}
	h := delivery.NewHost(stub)
	defer h.StopRetries()
	id1, err := h.HoldObligation(ctx, "", d, delivery.HeldStateOf(delivery.ReasonApproval))
	if err != nil || id1 == "" {
		t.Fatalf("HoldObligation = (%q, %v)", id1, err)
	}
	if err := h.Approve(ctx, id1, stub); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if st, ok := h.StateOf(addr.SessionID, id1); !ok || st != delivery.StateSent {
		t.Fatalf("StateOf(%q) = (%q, %v)", id1, st, ok)
	}
	id2, err := h.HoldObligation(ctx, "", d, delivery.HeldStateOf(delivery.ReasonApproval))
	if err != nil || id2 == "" {
		t.Fatalf("HoldObligation 2 = (%q, %v)", id2, err)
	}
	if err := h.Refuse(ctx, id2); err != nil {
		t.Fatalf("Refuse: %v", err)
	}
	if st, ok := h.StateOf(addr.SessionID, id2); !ok || st != delivery.StateRefused {
		t.Fatalf("StateOf(%q) = (%q, %v)", id2, st, ok)
	}

	if w0, w1, w2 := delivery.BackoffWait(10*time.Millisecond, 0), delivery.BackoffWait(10*time.Millisecond, 1), delivery.BackoffWait(10*time.Millisecond, 2); w0 != 10*time.Millisecond || w1 != 40*time.Millisecond || w2 != 160*time.Millisecond {
		t.Fatalf("BackoffWait sequence = (%v, %v, %v)", w0, w1, w2)
	}
	longCause := strings.Repeat("故", delivery.FailureNoticeMaxBytes)
	if clipped := delivery.FailureNoticeText(longCause); !strings.HasSuffix(clipped, delivery.FailureNoticeTruncated) {
		t.Fatalf("FailureNoticeText did not truncate with suffix: len=%d", len(clipped))
	}
}
