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
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/compress"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

type sendSpy struct {
	mu            sync.Mutex
	failRemaining int
	sendErr       error
	count         int
	sent          []string
}

func newSendSpy(failRemaining int) *sendSpy {
	return &sendSpy{failRemaining: failRemaining, sendErr: errors.New("channel unavailable")}
}

func (s *sendSpy) Send(_ context.Context, _ event.Address, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count++
	if s.failRemaining > 0 {
		s.failRemaining--
		return s.sendErr
	}
	s.sent = append(s.sent, content)
	return nil
}

func (s *sendSpy) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

func (s *sendSpy) Contents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

type scanSpyStore struct {
	durable.FactStore
	mu    sync.Mutex
	scans []durable.ScanQuery
}

func (s *scanSpyStore) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	s.mu.Lock()
	s.scans = append(s.scans, query)
	s.mu.Unlock()
	return s.FactStore.Scan(ctx, query)
}

func (s *scanSpyStore) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	lister, ok := s.FactStore.(ledger.ScopeLister)
	if !ok {
		return nil, checkpoint.ErrScopeListerUnsupported
	}
	return lister.ListScopes(ctx)
}

func (s *scanSpyStore) reset() {
	s.mu.Lock()
	s.scans = nil
	s.mu.Unlock()
}

func (s *scanSpyStore) Scans() []durable.ScanQuery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]durable.ScanQuery(nil), s.scans...)
}

func allowDeliveryFlow(t *testing.T) *plugin.Flow {
	t.Helper()
	flow, err := plugin.NewFlow(plugin.Bundle{
		Name: "delivery-test-allow",
		DeliveryHooks: []plugin.DeliveryHook{
			func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(allow delivery): %v", err)
	}
	return flow
}

func appendEventFact(t *testing.T, ctx context.Context, store durable.FactStore, evt event.Event) durable.FactRecord {
	t.Helper()
	body, err := memory.BodyFromEvent(evt, "json")
	if err != nil {
		t.Fatalf("BodyFromEvent(%s): %v", evt.Key, err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatalf("Encode(%s): %v", evt.Key, err)
	}
	scope, err := checkpoint.ScopeOfAddress(evt.Owner)
	if err != nil {
		t.Fatalf("ScopeOfAddress(%s): %v", evt.Key, err)
	}
	rec := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        evt.Key,
			Scope:     scope,
			Timestamp: evt.Timestamp,
			Type:      evt.Type,
			BodyLen:   int64(len(encoded)),
			Summary:   evt.Meta[event.MetaKeyEventSummary],
		},
		Body: encoded,
	}
	if err := store.Append(ctx, rec); err != nil {
		t.Fatalf("append event fact %s: %v", evt.Key, err)
	}
	stored, ok, err := store.Get(ctx, scope, evt.Key)
	if err != nil || !ok {
		t.Fatalf("read back event fact %s = (%v, %v)", evt.Key, ok, err)
	}
	return stored
}

func settlementRecordsByObligation(t *testing.T, ctx context.Context, store durable.FactStore, scope durable.Scope) map[string][]delivery.SettlementRecord {
	t.Helper()
	records, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, Types: []string{delivery.SettlementType}})
	if err != nil {
		t.Fatalf("scan settlement facts: %v", err)
	}
	out := map[string][]delivery.SettlementRecord{}
	for _, rec := range records {
		parsed, err := delivery.ParseSettlementRecord(rec)
		if err != nil {
			t.Fatalf("ParseSettlementRecord(%s): %v", rec.Header.ID, err)
		}
		out[parsed.Obligation] = append(out[parsed.Obligation], parsed)
	}
	return out
}

func checkpointSlicesOf(t *testing.T, rec durable.FactRecord) map[string]json.RawMessage {
	t.Helper()
	var env struct {
		Slices map[string]json.RawMessage `json:"slices"`
	}
	if err := json.Unmarshal(rec.Body, &env); err != nil {
		t.Fatalf("decode checkpoint %s: %v", rec.Header.ID, err)
	}
	return env.Slices
}

func TestDeliveryCompressAndApprovalReassembleAsUniformConsumersWithoutResurrection(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        root,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("OpenFactStore(write): %v", err)
	}

	sessionA := event.Address{AgentID: "agent-a", SessionID: "session-main"}
	scopeA, err := checkpoint.ScopeOfAddress(sessionA)
	if err != nil {
		t.Fatalf("ScopeOfAddress(session-main): %v", err)
	}
	fixedNow := time.UnixMilli(1700000000000).UTC()
	clock := func() time.Time { return fixedNow }

	sender1 := newSendSpy(1)
	del1 := delivery.NewConsumer(store, sender1,
		delivery.WithFlow(allowDeliveryFlow(t)),
		delivery.WithClock(clock),
		delivery.WithBackoff(10*time.Millisecond),
	)
	comp1 := compress.NewConsumer(store, compress.WithClock(clock))
	appr1 := approval.NewApprovalManager("", time.Hour,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(clock),
	)
	cp1 := checkpoint.NewConsumer(store)
	for _, consumer := range []plugin.StatefulConsumer{del1, comp1, appr1} {
		if err := cp1.Register(consumer); err != nil {
			t.Fatalf("Register(%s): %v", consumer.Name(), err)
		}
	}

	req := event.CompressRequestFor("test.producer", "subject-main", "age fold due")
	reqEvent := event.Event{
		Key:       req.ID,
		Type:      event.CompressRequestType,
		Timestamp: fixedNow,
		Meta:      map[string]string{event.MetaKeyEventSummary: req.Reason},
		Owner:     sessionA,
	}
	reqRecord := appendEventFact(t, ctx, store, reqEvent)
	if err := cp1.ApplyFact(ctx, scopeA, checkpoint.CommittedFactOf(reqRecord)); err != nil {
		t.Fatalf("ApplyFact(compress request): %v", err)
	}
	if got := comp1.Pending(sessionA); len(got) != 1 || got[0].ID != req.ID {
		t.Fatalf("compress Pending before checkpoint = %+v, want request %s", got, req.ID)
	}

	outcome, cause := delivery.ExecuteObligation(ctx, del1, "obl-retrying", plugin.DeliveryPayload{
		Target:        sessionA,
		Content:       "retry body",
		TriggerSource: "user",
	})
	if outcome != delivery.OutcomeRefused || sender1.Count() != 1 {
		t.Fatalf("first ExecuteObligation(obl-retrying) = (%d, %q, sends=%d), want refused after one failed send", outcome, cause, sender1.Count())
	}
	if st, ok := del1.StateOf("obl-retrying"); !ok || st != delivery.HeldStateOf(delivery.ReasonRetrying) {
		t.Fatalf("obl-retrying state = (%q, %v), want %s", st, ok, delivery.HeldStateOf(delivery.ReasonRetrying))
	}
	outcome, cause = delivery.ExecuteObligation(ctx, del1, "obl-sent", plugin.DeliveryPayload{
		Target:        sessionA,
		Content:       "sent body",
		TriggerSource: "user",
	})
	if outcome != delivery.OutcomeSent || sender1.Count() != 2 {
		t.Fatalf("ExecuteObligation(obl-sent) = (%d, %q, sends=%d), want sent", outcome, cause, sender1.Count())
	}

	if _, err := appr1.RequestIn(ctx, sessionA, "approval-old", "danger-tool", []byte(`{"x":1}`), "high", "rule-danger", "needs sign-off"); err != nil {
		t.Fatalf("RequestIn(approval-old): %v", err)
	}
	if got := appr1.Pending(); len(got) != 1 || got[0].ID != "approval-old" {
		t.Fatalf("approval pending before checkpoint = %+v", got)
	}

	oldCP, err := cp1.CheckpointScope(ctx, scopeA)
	if err != nil {
		t.Fatalf("CheckpointScope(old): %v", err)
	}
	oldSlices := checkpointSlicesOf(t, oldCP)
	if !strings.Contains(string(oldSlices["delivery"]), "obl-retrying") {
		t.Fatalf("old delivery slice = %s, want unsettled obligation", oldSlices["delivery"])
	}
	if !strings.Contains(string(oldSlices["compress"]), string(req.ID)) {
		t.Fatalf("old compress slice = %s, want unanswered request", oldSlices["compress"])
	}
	if !strings.Contains(string(oldSlices["approval"]), "approval-old") {
		t.Fatalf("old approval slice = %s, want pending request", oldSlices["approval"])
	}

	settledCount, err := del1.RunDueRetries(ctx, fixedNow.Add(time.Hour))
	if err != nil || settledCount != 1 {
		t.Fatalf("RunDueRetries = (%d, %v), want (1, nil)", settledCount, err)
	}
	if sender1.Count() != 3 {
		t.Fatalf("sender count after retry = %d, want 3", sender1.Count())
	}
	if got := del1.Obligations(); len(got) != 0 {
		t.Fatalf("delivery obligations after settlement = %+v, want none", got)
	}
	if st, ok := del1.StateOf("obl-retrying"); !ok || st != delivery.StateSent {
		t.Fatalf("obl-retrying state after retry = (%q, %v), want sent", st, ok)
	}

	product := event.CompressProductFor(req.ID, compress.ProducerName, "-hist-main", []event.EventID{"evt-covered"}, "folded summary")
	productEvent := compress.ProductEvent(sessionA, product, fixedNow)
	productRecord := appendEventFact(t, ctx, store, productEvent)
	if err := cp1.ApplyFact(ctx, scopeA, checkpoint.CommittedFactOf(productRecord)); err != nil {
		t.Fatalf("ApplyFact(compress product): %v", err)
	}
	if got := comp1.Pending(sessionA); len(got) != 0 {
		t.Fatalf("compress pending after product = %+v, want none", got)
	}

	if _, err := appr1.Decide("approval-old", approval.ApprovalApproved, "ops@host"); err != nil {
		t.Fatalf("Decide(approval-old): %v", err)
	}
	if got := appr1.Pending(); len(got) != 0 {
		t.Fatalf("approval pending after decision = %+v, want none", got)
	}

	delSnap, err := del1.Snapshot(ctx, sessionA)
	if err != nil {
		t.Fatalf("delivery Snapshot: %v", err)
	}
	if strings.TrimSpace(string(delSnap)) != `{"obligations":[]}` {
		t.Fatalf("delivery empty snapshot = %q, want explicit empty obligations", string(delSnap))
	}
	compSnap, err := comp1.Snapshot(ctx, sessionA)
	if err != nil {
		t.Fatalf("compress Snapshot: %v", err)
	}
	if strings.TrimSpace(string(compSnap)) != `{"pending":[]}` {
		t.Fatalf("compress empty snapshot = %q, want explicit empty pending", string(compSnap))
	}

	newCP, err := cp1.CheckpointScope(ctx, scopeA)
	if err != nil {
		t.Fatalf("CheckpointScope(new): %v", err)
	}
	newSlices := checkpointSlicesOf(t, newCP)
	if strings.TrimSpace(string(newSlices["delivery"])) != `{"obligations":[]}` {
		t.Fatalf("new delivery slice = %s, want explicit empty obligations", newSlices["delivery"])
	}
	if strings.TrimSpace(string(newSlices["compress"])) != `{"pending":[]}` {
		t.Fatalf("new compress slice = %s, want explicit empty pending", newSlices["compress"])
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close store: %v", err)
	}
	reopened, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        root,
		WriteRights: false,
	})
	if err != nil {
		t.Fatalf("OpenFactStore(read): %v", err)
	}
	defer func() { _ = reopened.Close() }()
	spyStore := &scanSpyStore{FactStore: reopened}

	sender2 := newSendSpy(0)
	del2 := delivery.NewConsumer(spyStore, sender2,
		delivery.WithFlow(allowDeliveryFlow(t)),
		delivery.WithClock(clock),
		delivery.WithBackoff(10*time.Millisecond),
	)
	comp2 := compress.NewConsumer(spyStore, compress.WithClock(clock))
	appr2 := approval.NewApprovalManager("", time.Hour,
		approval.WithApprovalStore(spyStore),
		approval.WithApprovalClock(clock),
	)
	if err := del2.Restore(ctx, sessionA, []byte(`{"obligations":[{"id":"stale-delivery","state":"held.retrying","target":{"AgentID":"agent-a","SessionID":"session-main"},"content":"stale body","attempt":1,"retry_at_ms":1700000000001}]}`)); err != nil {
		t.Fatalf("Restore(stale delivery): %v", err)
	}
	if len(del2.Obligations()) != 1 || len(del2.PendingRetries()) != 1 {
		t.Fatalf("stale delivery state was not seated")
	}
	if err := comp2.Restore(ctx, sessionA, []byte(`{"pending":[{"id":"stale-request","address":{"AgentID":"agent-a","SessionID":"session-main"}}]}`)); err != nil {
		t.Fatalf("Restore(stale compress): %v", err)
	}
	if got := comp2.Pending(sessionA); len(got) != 1 {
		t.Fatalf("stale compress state was not seated")
	}
	if err := appr2.Restore(ctx, sessionA, []byte(`{"requests":[{"id":"stale-approval","tool":"danger-tool","args_digest":"deadbeef","status":"pending","address":{"AgentID":"agent-a","SessionID":"session-main"}}]}`)); err != nil {
		t.Fatalf("Restore(stale approval): %v", err)
	}
	if len(appr2.Pending()) != 1 {
		t.Fatalf("stale approval state was not seated")
	}

	reloaded := checkpoint.NewConsumer(spyStore)
	for _, consumer := range []plugin.StatefulConsumer{del2, comp2, appr2} {
		if err := reloaded.Register(consumer); err != nil {
			t.Fatalf("reloaded Register(%s): %v", consumer.Name(), err)
		}
	}
	spyStore.reset()
	if err := reloaded.RestoreScope(ctx, scopeA); err != nil {
		t.Fatalf("RestoreScope(session-main): %v", err)
	}
	if got := del2.Obligations(); len(got) != 0 {
		t.Fatalf("restored delivery obligations = %+v, want explicit empty replacement", got)
	}
	if got := del2.PendingRetries(); len(got) != 0 {
		t.Fatalf("restored delivery retries = %+v, want explicit empty replacement", got)
	}
	if retried, err := del2.RunDueRetries(ctx, fixedNow.Add(2*time.Hour)); err != nil || retried != 0 {
		t.Fatalf("RunDueRetries after restore = (%d, %v), want (0, nil)", retried, err)
	}
	if sender2.Count() != 0 {
		t.Fatalf("restored delivery sent %d messages, want 0", sender2.Count())
	}
	for _, id := range []string{"obl-retrying", "obl-sent"} {
		outcome, cause := delivery.ExecuteObligation(ctx, del2, id, plugin.DeliveryPayload{
			Target:        sessionA,
			Content:       "must not resend",
			TriggerSource: "user",
		})
		if outcome != delivery.OutcomeSent {
			t.Fatalf("settled obligation %s execute = (%d, %q), want sent", id, outcome, cause)
		}
	}
	if sender2.Count() != 0 {
		t.Fatalf("settled sent obligations resent after restore: %d", sender2.Count())
	}

	if got := comp2.Pending(sessionA); len(got) != 0 {
		t.Fatalf("restored compress pending = %+v, want explicit empty replacement", got)
	}
	compSnap2, err := comp2.Snapshot(ctx, sessionA)
	if err != nil {
		t.Fatalf("compress Snapshot after restore: %v", err)
	}
	if strings.TrimSpace(string(compSnap2)) != `{"pending":[]}` {
		t.Fatalf("restored compress snapshot = %q, want explicit empty pending", string(compSnap2))
	}

	if got := appr2.Pending(); len(got) != 0 {
		t.Fatalf("restored approval pending = %+v, want no pending request", got)
	}
	_, verdict, err := appr2.CallHook()(ctx, plugin.CallPayload{
		Address:   sessionA,
		AgentID:   sessionA.AgentID,
		CallID:    "call-1",
		ToolName:  "danger-tool",
		Arguments: []byte(`{"x":1}`),
	})
	if err != nil || verdict.Kind != plugin.VerdictAllow {
		t.Fatalf("restored approval verdict = (%+v, %v), want allow", verdict, err)
	}

	scans := spyStore.Scans()
	if len(scans) != 1 {
		t.Fatalf("RestoreScope scans = %d, want exactly one scoped scan: %+v", len(scans), scans)
	}
	if scans[0].Scope != scopeA {
		t.Fatalf("RestoreScope scanned %s, want %s", scans[0].Scope, scopeA)
	}
	spyStore.reset()
	if _, err := del2.Snapshot(ctx, sessionA); err != nil {
		t.Fatalf("delivery Snapshot after reset: %v", err)
	}
	if _, err := comp2.Snapshot(ctx, sessionA); err != nil {
		t.Fatalf("compress Snapshot after reset: %v", err)
	}
	if got := spyStore.Scans(); len(got) != 0 {
		t.Fatalf("snapshots triggered store scans: %+v", got)
	}

	retryStore := ledger.NewMemoryFactStore()
	sessionR := event.Address{AgentID: "agent-a", SessionID: "session-retry"}
	scopeR, err := checkpoint.ScopeOfAddress(sessionR)
	if err != nil {
		t.Fatalf("ScopeOfAddress(session-retry): %v", err)
	}
	senderR1 := newSendSpy(1)
	dr1 := delivery.NewConsumer(retryStore, senderR1,
		delivery.WithFlow(allowDeliveryFlow(t)),
		delivery.WithClock(clock),
		delivery.WithBackoff(10*time.Millisecond),
	)
	if outcome, cause := delivery.ExecuteObligation(ctx, dr1, "obl-live-retry", plugin.DeliveryPayload{
		Target:        sessionR,
		Content:       "live retry body",
		TriggerSource: "user",
	}); outcome != delivery.OutcomeRefused || senderR1.Count() != 1 {
		t.Fatalf("first live retry execute = (%d, %q, sends=%d)", outcome, cause, senderR1.Count())
	}
	if outcome, cause := delivery.ExecuteObligation(ctx, dr1, "obl-live-sent", plugin.DeliveryPayload{
		Target:        sessionR,
		Content:       "live sent body",
		TriggerSource: "user",
	}); outcome != delivery.OutcomeSent || senderR1.Count() != 2 {
		t.Fatalf("live sent execute = (%d, %q, sends=%d)", outcome, cause, senderR1.Count())
	}
	cr1 := checkpoint.NewConsumer(retryStore)
	if err := cr1.Register(dr1); err != nil {
		t.Fatalf("cr1 Register: %v", err)
	}
	oldRetryCP, err := cr1.CheckpointScope(ctx, scopeR)
	if err != nil {
		t.Fatalf("CheckpointScope(retry): %v", err)
	}
	if !strings.Contains(string(oldRetryCP.Body), "obl-live-retry") {
		t.Fatalf("retry checkpoint misses unsettled retrying obligation: %s", oldRetryCP.Body)
	}
	retrySlices := checkpointSlicesOf(t, oldRetryCP)
	if strings.Contains(string(retrySlices["delivery"]), "obl-live-sent") {
		t.Fatalf("retry delivery slice carries settled sent obligation: %s", retrySlices["delivery"])
	}

	senderR2 := newSendSpy(0)
	dr2 := delivery.NewConsumer(retryStore, senderR2,
		delivery.WithFlow(allowDeliveryFlow(t)),
		delivery.WithClock(clock),
		delivery.WithBackoff(10*time.Millisecond),
	)
	cr2 := checkpoint.NewConsumer(retryStore)
	if err := cr2.Register(dr2); err != nil {
		t.Fatalf("cr2 Register: %v", err)
	}
	if err := cr2.RestoreScope(ctx, scopeR); err != nil {
		t.Fatalf("RestoreScope(retry): %v", err)
	}
	live := dr2.Obligations()
	if len(live) != 1 || live[0].ID != "obl-live-retry" || live[0].State != delivery.HeldStateOf(delivery.ReasonRetrying) {
		t.Fatalf("restored live obligations = %+v, want retrying obl-live-retry", live)
	}
	retries := dr2.PendingRetries()
	if len(retries) != 1 || retries[0].ID != "obl-live-retry" {
		t.Fatalf("restored retry queue = %+v, want obl-live-retry", retries)
	}
	if senderR2.Count() != 0 {
		t.Fatalf("restoring retrying obligation sent before backoff: %d", senderR2.Count())
	}
	if count, err := dr2.RunDueRetries(ctx, fixedNow); err != nil || count != 0 {
		t.Fatalf("RunDueRetries before due = (%d, %v), want (0, nil)", count, err)
	}
	if count, err := dr2.RunDueRetries(ctx, fixedNow.Add(time.Hour)); err != nil || count != 1 {
		t.Fatalf("RunDueRetries after backoff = (%d, %v), want (1, nil)", count, err)
	}
	if senderR2.Count() != 1 {
		t.Fatalf("retrying obligation sends after restore = %d, want 1", senderR2.Count())
	}
	if contents := senderR2.Contents(); len(contents) != 1 || contents[0] != "live retry body" {
		t.Fatalf("retrying obligation contents = %v, want [live retry body]", contents)
	}
	if st, ok := dr2.StateOf("obl-live-retry"); !ok || st != delivery.StateSent {
		t.Fatalf("obl-live-retry state after retry = (%q, %v), want sent", st, ok)
	}
	if got := dr2.PendingRetries(); len(got) != 0 {
		t.Fatalf("retry queue after settlement = %+v, want empty", got)
	}
	if count, err := dr2.RunDueRetries(ctx, fixedNow.Add(2*time.Hour)); err != nil || count != 0 {
		t.Fatalf("RunDueRetries after settlement = (%d, %v), want (0, nil)", count, err)
	}
	if senderR2.Count() != 1 {
		t.Fatalf("settled obligation retried again: %d", senderR2.Count())
	}
	if outcome, cause := delivery.ExecuteObligation(ctx, dr2, "obl-live-sent", plugin.DeliveryPayload{
		Target:        sessionR,
		Content:       "live sent body",
		TriggerSource: "user",
	}); outcome != delivery.OutcomeSent {
		t.Fatalf("settled sent obligation execute after restore = (%d, %q), want sent", outcome, cause)
	}
	if senderR2.Count() != 1 {
		t.Fatalf("settled sent obligation resent after restore: %d", senderR2.Count())
	}

	delModule := delivery.NewModule(retryStore, senderR2, delivery.WithBackoff(5*time.Millisecond))
	if delModule.Name() != "delivery" {
		t.Fatalf("delivery module name = %q, want delivery", delModule.Name())
	}
	delBundle, err := delModule.Build(ctx, plugin.ModuleEnv{AgentID: "agent-a"}, map[string]any{
		"retry_limit": 2,
		"backoff_ms":  20,
	})
	if err != nil {
		t.Fatalf("delivery module Build: %v", err)
	}
	if delBundle.Name != "delivery" || len(delBundle.Consumers) != 1 || delBundle.Consumers[0].Name() != "delivery" || len(delBundle.FactObservers) != 0 {
		t.Fatalf("delivery bundle = %+v, want named delivery consumer without fact observers", delBundle)
	}
	compModule := compress.NewModule(retryStore, compress.WithWindowResolver(func(id event.AgentID) (compress.FoldWindow, bool) {
		if id == "agent-a" {
			return compress.FoldWindow{ContextWindow: 4096, CompressThreshold: 0.5, KeepRecentTasks: 2}, true
		}
		return compress.FoldWindow{}, false
	}))
	if compModule.Name() != "compress" {
		t.Fatalf("compress module name = %q, want compress", compModule.Name())
	}
	compBundle, err := compModule.Build(ctx, plugin.ModuleEnv{AgentID: "agent-a"}, nil)
	if err != nil {
		t.Fatalf("compress module Build: %v", err)
	}
	if compBundle.Name != "compress" || len(compBundle.Consumers) != 1 || compBundle.Consumers[0].Name() != "compress" || len(compBundle.FactObservers) != 0 {
		t.Fatalf("compress bundle = %+v, want named compress consumer without fact observers", compBundle)
	}
	registry := plugin.NewRegistry()
	if err := registry.Register(delModule); err != nil {
		t.Fatalf("Register(delivery module): %v", err)
	}
	if err := registry.Register(compModule); err != nil {
		t.Fatalf("Register(compress module): %v", err)
	}
	flow, err := registry.BuildAll(ctx, plugin.ModuleEnv{AgentID: "agent-a"}, []plugin.MountSpec{{Name: "delivery"}, {Name: "compress"}})
	if err != nil {
		t.Fatalf("BuildAll(delivery, compress): %v", err)
	}
	defer func() { _ = flow.Close(ctx) }()
	if len(flow.Consumers) != 2 || flow.Consumers[0].Name() != "delivery" || flow.Consumers[1].Name() != "compress" {
		t.Fatalf("registry flow consumers = %+v, want delivery then compress", flow.Consumers)
	}
	if err := delivery.BindFlow(flow); err != nil {
		t.Fatalf("BindFlow(registry flow): %v", err)
	}
}

func TestDeliveryFailsClosedOnPipelineErrorWithoutHostCallbackBag(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	sessionA := event.Address{AgentID: "agent-a", SessionID: "session-closed"}
	scopeA, err := checkpoint.ScopeOfAddress(sessionA)
	if err != nil {
		t.Fatalf("ScopeOfAddress(session-closed): %v", err)
	}
	spy := newSendSpy(0)

	errFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "delivery-test-error",
		DeliveryHooks: []plugin.DeliveryHook{
			func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				return in, plugin.Deny("ignored", "ignored"), errors.New("pipeline exploded")
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(error): %v", err)
	}
	errConsumer := delivery.NewConsumer(store, spy, delivery.WithFlow(errFlow))
	outcome, cause := delivery.ExecuteObligation(ctx, errConsumer, "obl-error", plugin.DeliveryPayload{
		Target:  sessionA,
		Content: "blocked by pipeline error",
	})
	if outcome == delivery.OutcomeSent || spy.Count() != 0 {
		t.Fatalf("pipeline error outcome=%d cause=%q sends=%d, want fail-closed", outcome, cause, spy.Count())
	}
	if !strings.Contains(cause, "pipeline exploded") {
		t.Fatalf("pipeline error cause = %q, want pipeline failure", cause)
	}
	records := settlementRecordsByObligation(t, ctx, store, scopeA)
	if got := records["obl-error"]; len(got) != 1 || got[0].State != delivery.StateDenied || !strings.Contains(got[0].Reason, "pipeline exploded") {
		t.Fatalf("pipeline error settlement = %+v, want one denied fact naming the failure", got)
	}

	denyFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "delivery-test-deny",
		DeliveryHooks: []plugin.DeliveryHook{
			func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				return in, plugin.Deny("policy rejected", "policy-rule"), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(deny): %v", err)
	}
	denyConsumer := delivery.NewConsumer(store, spy, delivery.WithFlow(denyFlow))
	outcome, cause = delivery.ExecuteObligation(ctx, denyConsumer, "obl-deny", plugin.DeliveryPayload{
		Target:  sessionA,
		Content: "blocked by deny",
	})
	if outcome == delivery.OutcomeSent || spy.Count() != 0 {
		t.Fatalf("deny outcome=%d cause=%q sends=%d, want fail-closed", outcome, cause, spy.Count())
	}
	records = settlementRecordsByObligation(t, ctx, store, scopeA)
	if got := records["obl-deny"]; len(got) != 1 || got[0].State != delivery.StateDenied || got[0].Rule != "policy-rule" || !strings.Contains(got[0].Reason, "policy rejected") {
		t.Fatalf("deny settlement = %+v, want one denied fact with rule", got)
	}

	holdFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "delivery-test-hold",
		DeliveryHooks: []plugin.DeliveryHook{
			func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				return in, plugin.Hold("waiting for approval", "hold-rule", "approval-ref-1"), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(hold): %v", err)
	}
	holdConsumer := delivery.NewConsumer(store, spy, delivery.WithFlow(holdFlow))
	outcome, cause = delivery.ExecuteObligation(ctx, holdConsumer, "obl-hold", plugin.DeliveryPayload{
		Target:  sessionA,
		Content: "blocked by hold",
	})
	if outcome != delivery.OutcomeHeld || spy.Count() != 0 {
		t.Fatalf("hold outcome=%d cause=%q sends=%d, want held without send", outcome, cause, spy.Count())
	}
	records = settlementRecordsByObligation(t, ctx, store, scopeA)
	heldState := delivery.HeldStateOf(delivery.ReasonApproval)
	if got := records["obl-hold"]; len(got) != 1 || got[0].State != heldState || got[0].Rule != "hold-rule" || got[0].Ref != "approval-ref-1" {
		t.Fatalf("hold settlement = %+v, want one held fact with rule and ref", got)
	}
	if st, ok := holdConsumer.StateOf("obl-hold"); !ok || st != heldState {
		t.Fatalf("hold state = (%q, %v), want %s", st, ok, heldState)
	}
	if held := holdConsumer.HeldDeliveries(); len(held) != 1 || held[0].ID != "obl-hold" {
		t.Fatalf("held deliveries = %+v, want obl-hold", held)
	}

	delModule := delivery.NewModule(store, spy)
	if _, err := delModule.Build(ctx, plugin.ModuleEnv{}, map[string]any{"retry_limit": "many"}); !errors.Is(err, delivery.ErrInvalidParams) || !strings.Contains(err.Error(), "retry_limit") {
		t.Fatalf("delivery retry_limit invalid params = %v, want ErrInvalidParams naming retry_limit", err)
	}
	if _, err := delModule.Build(ctx, plugin.ModuleEnv{}, map[string]any{"backoff_ms": -5}); !errors.Is(err, delivery.ErrInvalidParams) || !strings.Contains(err.Error(), "backoff_ms") {
		t.Fatalf("delivery backoff_ms invalid params = %v, want ErrInvalidParams naming backoff_ms", err)
	}
	if _, err := delModule.Build(ctx, plugin.ModuleEnv{}, map[string]any{"surprise": 1}); !errors.Is(err, delivery.ErrInvalidParams) || !strings.Contains(err.Error(), "surprise") {
		t.Fatalf("delivery unknown param = %v, want ErrInvalidParams naming surprise", err)
	}
	compModule := compress.NewModule(store)
	if _, err := compModule.Build(ctx, plugin.ModuleEnv{}, map[string]any{"compress_threshold": "half"}); !errors.Is(err, compress.ErrInvalidParams) || !strings.Contains(err.Error(), "compress_threshold") {
		t.Fatalf("compress threshold invalid params = %v, want ErrInvalidParams naming compress_threshold", err)
	}
	if _, err := compModule.Build(ctx, plugin.ModuleEnv{}, map[string]any{"context_window": 0}); !errors.Is(err, compress.ErrInvalidParams) || !strings.Contains(err.Error(), "context_window") {
		t.Fatalf("compress context_window invalid params = %v, want ErrInvalidParams naming context_window", err)
	}
	if _, err := compModule.Build(ctx, plugin.ModuleEnv{}, map[string]any{"mystery": true}); !errors.Is(err, compress.ErrInvalidParams) || !strings.Contains(err.Error(), "mystery") {
		t.Fatalf("compress unknown param = %v, want ErrInvalidParams naming mystery", err)
	}
	if spy.Count() != 0 {
		t.Fatalf("invalid module params reached sender: %d", spy.Count())
	}

	fixedConsumer := delivery.NewConsumer(store, spy, delivery.WithFlow(allowDeliveryFlow(t)))
	outcome, cause = delivery.ExecuteObligation(ctx, fixedConsumer, "obl-valid", plugin.DeliveryPayload{
		Target:        sessionA,
		Content:       "valid body",
		TriggerSource: "user",
	})
	if outcome != delivery.OutcomeSent || cause != "" || spy.Count() != 1 {
		t.Fatalf("repaired pipeline execute = (%d, %q, sends=%d), want sent", outcome, cause, spy.Count())
	}
	if contents := spy.Contents(); len(contents) != 1 || contents[0] != "valid body" {
		t.Fatalf("repaired pipeline contents = %v, want [valid body]", contents)
	}
	records = settlementRecordsByObligation(t, ctx, store, scopeA)
	if got := records["obl-valid"]; len(got) != 1 || got[0].State != delivery.StateSent {
		t.Fatalf("valid settlement = %+v, want one sent fact", got)
	}
	if st, ok := fixedConsumer.StateOf("obl-valid"); !ok || st != delivery.StateSent {
		t.Fatalf("valid state = (%q, %v), want sent", st, ok)
	}
	if outcome, _ = delivery.ExecuteObligation(ctx, fixedConsumer, "obl-valid", plugin.DeliveryPayload{
		Target:  sessionA,
		Content: "valid body",
	}); outcome != delivery.OutcomeSent || spy.Count() != 1 {
		t.Fatalf("repeated valid execute = (%d, sends=%d), want idempotent sent", outcome, spy.Count())
	}
}
