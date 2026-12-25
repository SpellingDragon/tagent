package delivery_test

import (
	"context"
	"encoding/json"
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
	consumer := delivery.NewConsumer(store, newSendSpy(0), delivery.WithBackoff(10*time.Millisecond))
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
	if got := consumer.Obligations(); len(got) != 1 || got[0].ID != "obl-unit" || got[0].State != delivery.HeldStateOf(delivery.ReasonRetrying) {
		t.Fatalf("Obligations after Restore = %+v, want retrying obl-unit", got)
	}
	if err := consumer.Restore(ctx, addr, []byte(`{"obligations":[]}`)); err != nil {
		t.Fatalf("Restore(empty): %v", err)
	}
	if got := consumer.Obligations(); len(got) != 0 {
		t.Fatalf("Obligations after empty Restore = %+v, want none", got)
	}

	d := plugin.DeliveryPayload{Target: addr, Content: "settled body"}
	if outcome, cause := consumer.Deliver(ctx, "obl-settled", d); outcome != delivery.OutcomeSent {
		t.Fatalf("Deliver(obl-settled) = (%d, %q), want sent", outcome, cause)
	}
	records, err := store.Scan(ctx, durable.ScanQuery{Scope: durable.Session(addr), Types: []string{delivery.SettlementType}})
	if err != nil || len(records) != 1 {
		t.Fatalf("scan settlements = (%d, %v), want 1", len(records), err)
	}
	var parsed delivery.SettlementRecord
	if err := json.Unmarshal(records[0].Body, &parsed); err != nil || parsed.Obligation != "obl-settled" || parsed.State != delivery.StateSent {
		t.Fatalf("decode settlement record = (%+v, %v)", parsed, err)
	}
	if got := consumer.Obligations(); len(got) != 0 {
		t.Fatalf("Obligations after sent settlement = %+v, want empty", got)
	}
}

type spyScopedCommitter struct {
	mu    sync.Mutex
	seq   int64
	facts []plugin.PendingFact
}

func (s *spyScopedCommitter) CommitFact(_ context.Context, fact plugin.PendingFact) (plugin.CommittedFact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	s.facts = append(s.facts, fact)
	return plugin.CommittedFact{
		ID:        fact.ID,
		Seq:       s.seq,
		Timestamp: fact.Timestamp,
		Type:      fact.Type,
		BodyLen:   int64(len(fact.Body)),
		Summary:   fact.Summary,
		Meta:      fact.Meta,
		Body:      append([]byte(nil), fact.Body...),
	}, nil
}

func (s *spyScopedCommitter) terminalStates(obligation string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, fact := range s.facts {
		if fact.Meta[delivery.MetaIdentity] != obligation {
			continue
		}
		state := fact.Meta[delivery.MetaState]
		if delivery.StateSettled(state) {
			out = append(out, state)
		}
	}
	return out
}

// TestDeliveryModuleCommitsViaPublicEnvCommitter verifies delivery builds without a raw store and commits through ModuleEnv.Committer.
func TestDeliveryModuleCommitsViaPublicEnvCommitter(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-env"}
	committer := &spyScopedCommitter{}
	bundle, err := delivery.NewModule(nil, newSendSpy(0)).Build(ctx, plugin.ModuleEnv{
		AgentID:   addr.AgentID,
		Committer: committer,
	}, map[string]any{"retry_limit": 2, "backoff_ms": 5})
	if err != nil {
		t.Fatalf("Build with env.Committer and nil store failed: %v", err)
	}
	if len(bundle.Consumers) != 1 {
		t.Fatalf("Consumers = %d, want 1", len(bundle.Consumers))
	}
	dc := bundle.Consumers[0].(*delivery.Consumer)
	outcome, cause := dc.Deliver(ctx, "obl-env", plugin.DeliveryPayload{
		Target:  addr,
		Content: "via env committer",
	})
	if outcome != delivery.OutcomeSent || cause != "" {
		t.Fatalf("Deliver = (%d, %q), want sent", outcome, cause)
	}
	if states := committer.terminalStates("obl-env"); len(states) != 1 || states[0] != delivery.StateSent {
		t.Fatalf("committed terminal states = %v, want [sent]", states)
	}
	if got := dc.Obligations(); len(got) != 0 {
		t.Fatalf("Obligations(obl-env) = %+v, want empty", got)
	}
}

type gatedSender struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedSender) Send(ctx context.Context, _ event.Address, _ string) error {
	g.once.Do(func() { close(g.started) })
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestDeliveryConcurrentDeliverAndRefuseSingleTerminal verifies concurrent execution and Refuse produce exactly one terminal fact.
func TestDeliveryConcurrentDeliverAndRefuseSingleTerminal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-race"}

	holdFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "hold-once",
		DeliveryHooks: []plugin.DeliveryHook{
			func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				return in, plugin.Hold("needs approval", "rule.hold", "ref-1"), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(hold-once): %v", err)
	}

	t.Run("refuse waits for inflight approve send and keeps single terminal", func(t *testing.T) {
		committer := &spyScopedCommitter{}
		sender := &gatedSender{started: make(chan struct{}), release: make(chan struct{})}
		dc := delivery.NewConsumer(nil, sender, delivery.WithFactCommitter(committer), delivery.WithBackoff(time.Millisecond))
		dc.SubscribeFlow(addr.AgentID, holdFlow)
		payload := plugin.DeliveryPayload{ObligationID: "obl-inflight", Target: addr, Content: "hello"}
		if outcome, cause := dc.Deliver(ctx, "obl-inflight", payload); outcome != delivery.OutcomeHeld {
			t.Fatalf("Deliver hold = (%d, %q), want held", outcome, cause)
		}
		approveErr := make(chan error, 1)
		go func() {
			approveErr <- dc.Approve(ctx, "obl-inflight")
		}()
		<-sender.started
		refuseErr := make(chan error, 1)
		go func() {
			refuseErr <- dc.Refuse(ctx, "obl-inflight")
		}()
		close(sender.release)
		if err := <-approveErr; err != nil {
			t.Fatalf("Approve: %v", err)
		}
		if err := <-refuseErr; err != nil {
			t.Fatalf("Refuse: %v", err)
		}
		states := committer.terminalStates("obl-inflight")
		if len(states) != 1 || states[0] != delivery.StateSent {
			t.Fatalf("terminal facts = %v, want single [sent]", states)
		}
		if got := dc.Obligations(); len(got) != 0 {
			t.Fatalf("Obligations = %+v, want empty", got)
		}
	})

	t.Run("stress race deliver vs refuse", func(t *testing.T) {
		for i := range 50 {
			id := "obl-stress-" + string(rune('a'+(i%26))) + "-" + time.Now().Format("150405.000000000")
			committer := &spyScopedCommitter{}
			dc := delivery.NewConsumer(nil, newSendSpy(1), delivery.WithFactCommitter(committer), delivery.WithBackoff(time.Millisecond))
			payload := plugin.DeliveryPayload{ObligationID: id, Target: addr, Content: "body"}
			if outcome, _ := dc.Deliver(ctx, id, payload); outcome != delivery.OutcomeRefused {
				t.Fatalf("initial retry-hold Deliver(%s) = %d, want retry park", id, outcome)
			}
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = dc.Deliver(ctx, id, payload)
			}()
			go func() {
				defer wg.Done()
				_ = dc.Refuse(ctx, id)
			}()
			wg.Wait()
			states := committer.terminalStates(id)
			if len(states) != 1 {
				t.Fatalf("iteration %d terminal facts = %v, want exactly 1", i, states)
			}
		}
	})
}

func TestDeliveryModuleRoutedCommitterRoutingAndRefusal(t *testing.T) {
	ctx := context.Background()
	store := durable.GuardFactStore(ledger.NewMemoryFactStore())
	committerA := &spyScopedCommitter{}
	committerB := &spyScopedCommitter{}
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	addrRogue := event.Address{AgentID: "agent-rogue", SessionID: "session-rogue"}

	if _, err := delivery.NewModule(nil, newSendSpy(0)).Build(ctx, plugin.ModuleEnv{AgentID: addrA.AgentID}, nil); !errors.Is(err, delivery.ErrNoStore) {
		t.Fatalf("Build without store or committer = %v, want ErrNoStore", err)
	}
	if _, err := delivery.NewModule(nil, newSendSpy(0)).Build(ctx, plugin.ModuleEnv{Committer: committerA}, nil); !errors.Is(err, delivery.ErrNoStore) {
		t.Fatalf("Build without store or bound agent = %v, want ErrNoStore", err)
	}

	mod := delivery.NewModule(store, newSendSpy(0), delivery.WithBackoff(time.Millisecond))
	bA, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: addrA.AgentID, Committer: committerA}, nil)
	if err != nil {
		t.Fatalf("Build agent-a: %v", err)
	}
	bB, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: addrB.AgentID, Committer: committerB}, nil)
	if err != nil {
		t.Fatalf("Build agent-b: %v", err)
	}
	if len(bA.Consumers) != 1 || len(bB.Consumers) != 1 || bA.Consumers[0] != bB.Consumers[0] {
		t.Fatalf("shared delivery consumer did not converge")
	}
	dc := bA.Consumers[0].(*delivery.Consumer)

	if outcome, cause := dc.Deliver(ctx, "obl-a", plugin.DeliveryPayload{Target: addrA, Content: "hello-a"}); outcome != delivery.OutcomeSent || cause != "" {
		t.Fatalf("Deliver agent-a = (%d, %q), want sent", outcome, cause)
	}
	if outcome, cause := dc.Deliver(ctx, "obl-b", plugin.DeliveryPayload{Target: addrB, Content: "hello-b"}); outcome != delivery.OutcomeSent || cause != "" {
		t.Fatalf("Deliver agent-b = (%d, %q), want sent", outcome, cause)
	}
	if states := committerA.terminalStates("obl-a"); len(states) != 1 || states[0] != delivery.StateSent {
		t.Fatalf("committerA states = %v, want [sent]", states)
	}
	if states := committerB.terminalStates("obl-b"); len(states) != 1 || states[0] != delivery.StateSent {
		t.Fatalf("committerB states = %v, want [sent]", states)
	}
	if len(committerA.facts) != 1 || len(committerB.facts) != 1 {
		t.Fatalf("routed commit counts = (%d, %d), want (1, 1)", len(committerA.facts), len(committerB.facts))
	}

	rogueHeld := []byte(`{"obligations":[{"id":"obl-rogue-refuse","state":"held.approval","target":{"AgentID":"agent-rogue","SessionID":"session-rogue"},"content":"blocked"}]}`)
	if err := dc.Restore(ctx, addrRogue, rogueHeld); err != nil {
		t.Fatalf("Restore rogue held obligation: %v", err)
	}
	if err := dc.Refuse(ctx, "obl-rogue-refuse"); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("Refuse unauthorized scope = %v, want ErrScopeUnauthorized", err)
	}

	if _, cause := dc.Deliver(ctx, "obl-rogue-deliver", plugin.DeliveryPayload{Target: addrRogue, Content: "rogue"}); !strings.Contains(cause, plugin.ErrScopeUnauthorized.Error()) {
		t.Fatalf("Deliver unauthorized scope cause = %q, want ErrScopeUnauthorized", cause)
	}
	if len(committerA.facts) != 1 || len(committerB.facts) != 1 {
		t.Fatalf("unauthorized scope mutated bound committers: (%d, %d)", len(committerA.facts), len(committerB.facts))
	}
	scopes, err := store.ListScopes(ctx)
	if err != nil {
		t.Fatalf("ListScopes: %v", err)
	}
	if len(scopes) != 0 {
		t.Fatalf("raw store received %d scopes %v, want 0", len(scopes), scopes)
	}
}
