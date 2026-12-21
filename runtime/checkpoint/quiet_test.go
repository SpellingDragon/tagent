package checkpoint_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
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

type faultInjectStore struct {
	durable.FactStore
	mu         sync.Mutex
	saveErr    error
	saveCalls  int
	loadErr    error
	loadSnap   durable.CheckpointSnapshot
	loadOK     bool
	overrideCP bool
	scanErr    error
	getCalls   int
	lastGetID  event.EventID
	onGet      func()
}

func (s *faultInjectStore) SaveCheckpoint(ctx context.Context, scope durable.Scope, cutSeq int64, payload []byte) error {
	s.mu.Lock()
	s.saveCalls++
	err := s.saveErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.FactStore.SaveCheckpoint(ctx, scope, cutSeq, payload)
}

func (s *faultInjectStore) LoadCheckpoint(ctx context.Context, scope durable.Scope) (durable.CheckpointSnapshot, bool, error) {
	s.mu.Lock()
	override := s.overrideCP
	snap := s.loadSnap
	ok := s.loadOK
	err := s.loadErr
	s.mu.Unlock()
	if override {
		return snap, ok, err
	}
	return s.FactStore.LoadCheckpoint(ctx, scope)
}

func (s *faultInjectStore) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	s.mu.Lock()
	err := s.scanErr
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.FactStore.Scan(ctx, query)
}

func (s *faultInjectStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	s.mu.Lock()
	s.getCalls++
	s.lastGetID = id
	cb := s.onGet
	s.mu.Unlock()
	if cb != nil {
		cb()
	}
	return s.FactStore.Get(ctx, scope, id)
}

func makeBizRecord(scope durable.Scope, id event.EventID, body string, meta map[string]string) durable.FactRecord {
	raw := []byte(body)
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        id,
			Scope:     scope,
			Timestamp: time.UnixMilli(1700000000000),
			Type:      event.TypeAgentOutput,
			BodyLen:   int64(len(raw)),
			Summary:   string(id),
			Meta:      meta,
		},
		Body: raw,
	}
}

// TestRegisterRefusesNilEmptyAndDuplicateConsumers checks store and consumer validation on construction and incremental registration.
func TestRegisterRefusesNilEmptyAndDuplicateConsumers(t *testing.T) {
	if _, err := checkpoint.NewConsumer(nil, nil); !errors.Is(err, checkpoint.ErrNoStore) {
		t.Fatalf("NewConsumer(nil) = %v, want ErrNoStore", err)
	}
	store := ledger.NewMemoryFactStore()
	if _, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{nil}); !errors.Is(err, checkpoint.ErrInvalidConsumer) {
		t.Fatalf("NewConsumer([nil]) = %v, want ErrInvalidConsumer", err)
	}
	var typedNil *matrixConsumer
	if _, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{typedNil}); !errors.Is(err, checkpoint.ErrInvalidConsumer) {
		t.Fatalf("NewConsumer([typed nil]) = %v, want ErrInvalidConsumer", err)
	}
	if _, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{newMatrixConsumer("")}); !errors.Is(err, checkpoint.ErrInvalidConsumer) {
		t.Fatalf("NewConsumer([empty name]) = %v, want ErrInvalidConsumer", err)
	}
	if _, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{newMatrixConsumer("alpha"), newMatrixConsumer("alpha")}); !errors.Is(err, checkpoint.ErrDuplicateConsumer) {
		t.Fatalf("NewConsumer([dup alpha]) = %v, want ErrDuplicateConsumer", err)
	}

	coordinator, err := checkpoint.NewConsumer(store, nil)
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}
	if err := coordinator.Register(nil); !errors.Is(err, checkpoint.ErrInvalidConsumer) {
		t.Fatalf("Register(nil) = %v, want ErrInvalidConsumer", err)
	}
	if err := coordinator.Register(typedNil); !errors.Is(err, checkpoint.ErrInvalidConsumer) {
		t.Fatalf("Register(typed nil) = %v, want ErrInvalidConsumer", err)
	}
	if err := coordinator.Register(newMatrixConsumer("")); !errors.Is(err, checkpoint.ErrInvalidConsumer) {
		t.Fatalf("Register(empty name) = %v, want ErrInvalidConsumer", err)
	}
	if err := coordinator.Register(newMatrixConsumer("alpha")); err != nil {
		t.Fatalf("Register(alpha) = %v, want nil", err)
	}
	if err := coordinator.Register(newMatrixConsumer("alpha")); !errors.Is(err, checkpoint.ErrDuplicateConsumer) {
		t.Fatalf("Register(duplicate alpha) = %v, want ErrDuplicateConsumer", err)
	}
	if got := len(coordinator.Consumers()); got != 1 {
		t.Fatalf("Consumers() length = %d, want 1", got)
	}
}

// TestScopeAndCommittedFactHelpers verifies address/scope conversion, ordering, and non-aliasing CommittedFactOf copies.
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

// TestApplyFactSkipsDuplicateAndStaleWatermarks checks idempotent watermark advancement and scope isolation.
func TestApplyFactSkipsDuplicateAndStaleWatermarks(t *testing.T) {
	ctx := context.Background()
	consumer := newMatrixConsumer("alpha")
	coordinator, err := checkpoint.NewConsumer(ledger.NewMemoryFactStore(), []plugin.StatefulConsumer{consumer})
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}
	scopeA, _ := checkpoint.ScopeOfAddress(event.Address{AgentID: "agent-a", SessionID: "session-a"})
	scopeB, _ := checkpoint.ScopeOfAddress(event.Address{AgentID: "agent-a", SessionID: "session-b"})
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

// TestRestoreAllUsesStoreListScopes confirms RestoreAll uses FactStore.ListScopes without extra assertions.
func TestRestoreAllUsesStoreListScopes(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-a"})
	writer, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{newMatrixConsumer("alpha")})
	if err != nil {
		t.Fatalf("NewConsumer(writer) = %v", err)
	}
	if _, err := writer.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "one", nil)); err != nil {
		t.Fatalf("CommitFact = %v", err)
	}
	if _, err := writer.CheckpointScope(ctx, scope); err != nil {
		t.Fatalf("CheckpointScope = %v", err)
	}

	consumer := newMatrixConsumer("alpha")
	wrapped, err := checkpoint.NewConsumer(factStoreOnly{FactStore: store}, []plugin.StatefulConsumer{consumer})
	if err != nil {
		t.Fatalf("NewConsumer(wrapped) = %v", err)
	}
	if err := wrapped.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll on FactStore wrapper = %v, want nil", err)
	}
	if got := consumer.state(event.Address{AgentID: "agent-a", SessionID: "session-a"}); !sameIDs(got, []event.EventID{"f-1"}) {
		t.Fatalf("restored state = %v, want [f-1]", idStrings(got))
	}

	var bare *checkpoint.Consumer
	if _, err := bare.CheckpointScope(ctx, durable.Framework()); !errors.Is(err, checkpoint.ErrNoStore) {
		t.Fatalf("CheckpointScope(nil coordinator) = %v, want ErrNoStore", err)
	}
	if err := bare.RestoreScope(ctx, durable.Framework()); !errors.Is(err, checkpoint.ErrNoStore) {
		t.Fatalf("RestoreScope(nil coordinator) = %v, want ErrNoStore", err)
	}
	if err := bare.RestoreAll(ctx); !errors.Is(err, checkpoint.ErrNoStore) {
		t.Fatalf("RestoreAll(nil coordinator) = %v, want ErrNoStore", err)
	}
}

// TestEmptyScopeExplicitEmptyStateRoundTrip verifies empty checkpoints live outside the fact chain and round-trip cleanly.
func TestEmptyScopeExplicitEmptyStateRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	writer, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{newMatrixConsumer("x-consumer")})
	if err != nil {
		t.Fatalf("NewConsumer(writer) = %v", err)
	}
	snap, err := writer.CheckpointScope(ctx, durable.Framework())
	if err != nil {
		t.Fatalf("CheckpointScope(framework) = %v", err)
	}
	if snap.CutSeq != 0 || !strings.Contains(string(snap.Payload), `"x-consumer":[]`) {
		t.Fatalf("framework checkpoint = cut=%d payload=%s, want cut=0 and explicit empty slice", snap.CutSeq, snap.Payload)
	}
	if frames, err := store.Scan(ctx, durable.ScanQuery{Scope: durable.Framework()}); err != nil || len(frames) != 0 {
		t.Fatalf("framework fact frames = (%d, %v), want 0 frames with no checkpoint contamination", len(frames), err)
	}

	restored := newMatrixConsumer("x-consumer")
	reader, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{restored})
	if err != nil {
		t.Fatalf("NewConsumer(reader) = %v", err)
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

// TestBestEffortAutoCheckpointFailurePreservesCommittedFact confirms derived snapshot errors never fail committed facts.
func TestBestEffortAutoCheckpointFailurePreservesCommittedFact(t *testing.T) {
	ctx := context.Background()
	base := ledger.NewMemoryFactStore()
	injected := errors.New("disk full during save checkpoint")
	store := &faultInjectStore{FactStore: base, saveErr: injected}
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	scope := durable.Session(addr)
	scopeOther := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-b"})
	consumer := newMatrixConsumer("alpha")
	coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{consumer}, checkpoint.WithEveryN(2))
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}

	if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil)); err != nil {
		t.Fatalf("CommitFact(f-1) = %v", err)
	}
	store.mu.Lock()
	callsAfterOne := store.saveCalls
	store.mu.Unlock()
	if callsAfterOne != 0 {
		t.Fatalf("SaveCheckpoint called %d times after 1 fact with WithEveryN(2), want 0", callsAfterOne)
	}

	c2, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-2", "2", nil))
	if err != nil {
		t.Fatalf("CommitFact(f-2) = %v, want nil despite SaveCheckpoint failure", err)
	}
	if !c2.Fresh || c2.Header.Seq != 2 {
		t.Fatalf("CommitFact(f-2) = (%+v), want Fresh=true Seq=2", c2)
	}
	if got := consumer.state(addr); !sameIDs(got, []event.EventID{"f-1", "f-2"}) {
		t.Fatalf("consumer state = %v, want [f-1 f-2]", idStrings(got))
	}
	if mark, ok := coordinator.Watermark("alpha", scope); !ok || mark.Seq != 2 || mark.EventID != "f-2" {
		t.Fatalf("watermark = (%+v, %v), want Seq=2 EventID=f-2", mark, ok)
	}
	if !errors.Is(coordinator.LastCheckpointError(scope), injected) {
		t.Fatalf("LastCheckpointError = %v, want %v", coordinator.LastCheckpointError(scope), injected)
	}
	if dirty := coordinator.DirtyScopes(); len(dirty) != 1 || dirty[0] != scope {
		t.Fatalf("DirtyScopes = %v, want [%s]", dirty, scope)
	}
	if _, err := coordinator.CheckpointScope(ctx, scope); !errors.Is(err, injected) {
		t.Fatalf("explicit CheckpointScope = %v, want %v", err, injected)
	}

	store.mu.Lock()
	store.saveErr = nil
	store.mu.Unlock()
	if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-3", "3", nil)); err != nil {
		t.Fatalf("CommitFact(f-3) = %v", err)
	}
	if err := coordinator.LastCheckpointError(scope); err != nil {
		t.Fatalf("LastCheckpointError after retry = %v, want nil", err)
	}
	if dirty := coordinator.DirtyScopes(); len(dirty) != 0 {
		t.Fatalf("DirtyScopes after retry = %v, want empty", dirty)
	}
	if cpFrames := checkpointRecordsOf(t, base, scope); len(cpFrames) != 0 {
		t.Fatalf("fact chain carries %d checkpoint frames, want 0", len(cpFrames))
	}
	if allFrames, scanErr := base.Scan(ctx, durable.ScanQuery{Scope: scope}); scanErr != nil || len(allFrames) != 3 {
		t.Fatalf("fact chain frames = (%d, %v), want exactly 3 business frames", len(allFrames), scanErr)
	}
	snap, found, err := base.LoadCheckpoint(ctx, scope)
	if err != nil || !found || snap.CutSeq != 3 {
		t.Fatalf("LoadCheckpoint = (cut=%d found=%v err=%v), want cut=3 found=true", snap.CutSeq, found, err)
	}

	if _, err := coordinator.CommitFact(ctx, scopeOther, makeBizRecord(scopeOther, "o-1", "1", nil)); err != nil {
		t.Fatalf("CommitFact(o-1) = %v", err)
	}
	if err := coordinator.CheckpointDirty(ctx); err != nil {
		t.Fatalf("CheckpointDirty = %v", err)
	}
	if dirty := coordinator.DirtyScopes(); len(dirty) != 0 {
		t.Fatalf("DirtyScopes after CheckpointDirty = %v, want empty", dirty)
	}
}

// TestRestoreFallsBackOnCorruptOrOutOfRangeSnapshots checks discard-and-replay from Seq 1 and fail-closed Scan errors.
func TestRestoreFallsBackOnCorruptOrOutOfRangeSnapshots(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	scope := durable.Session(addr)

	cases := []struct {
		name      string
		configure func(*faultInjectStore)
	}{
		{
			name: "missing snapshot",
			configure: func(s *faultInjectStore) {
				s.overrideCP = true
				s.loadOK = false
			},
		},
		{
			name: "load error",
			configure: func(s *faultInjectStore) {
				s.overrideCP = true
				s.loadErr = errors.New("checkpoint io failure")
			},
		},
		{
			name: "corrupt json envelope",
			configure: func(s *faultInjectStore) {
				s.overrideCP = true
				s.loadOK = true
				s.loadSnap = durable.CheckpointSnapshot{CutSeq: 1, Payload: []byte("{broken")}
			},
		},
		{
			name: "unsupported version",
			configure: func(s *faultInjectStore) {
				s.overrideCP = true
				s.loadOK = true
				s.loadSnap = durable.CheckpointSnapshot{
					CutSeq:  1,
					Payload: []byte(`{"version":99,"cut_seq":1,"cut_event_id":"f-1","slices":{"alpha":["f-1"]}}`),
				}
			},
		},
		{
			name: "cutseq exceeds max fact seq",
			configure: func(s *faultInjectStore) {
				s.overrideCP = true
				s.loadOK = true
				s.loadSnap = durable.CheckpointSnapshot{
					CutSeq:  999999,
					Payload: []byte(`{"version":1,"cut_seq":999999,"cut_event_id":"f-999999","slices":{"alpha":["f-1"]}}`),
				}
			},
		},
		{
			name: "mismatched outer cutseq",
			configure: func(s *faultInjectStore) {
				s.overrideCP = true
				s.loadOK = true
				s.loadSnap = durable.CheckpointSnapshot{
					CutSeq:  2,
					Payload: []byte(`{"version":1,"cut_seq":1,"cut_event_id":"f-1","slices":{"alpha":["f-1"]}}`),
				}
			},
		},
		{
			name: "mismatched cut event id",
			configure: func(s *faultInjectStore) {
				s.overrideCP = true
				s.loadOK = true
				s.loadSnap = durable.CheckpointSnapshot{
					CutSeq:  1,
					Payload: []byte(`{"version":1,"cut_seq":1,"cut_event_id":"wrong-id","slices":{"alpha":["f-1"]}}`),
				}
			},
		},
		{
			name: "missing consumer slice",
			configure: func(s *faultInjectStore) {
				s.overrideCP = true
				s.loadOK = true
				s.loadSnap = durable.CheckpointSnapshot{
					CutSeq:  1,
					Payload: []byte(`{"version":1,"cut_seq":1,"cut_event_id":"f-1","slices":{}}`),
				}
			},
		},
		{
			name: "consumer rejects bad slice payload",
			configure: func(s *faultInjectStore) {
				s.overrideCP = true
				s.loadOK = true
				s.loadSnap = durable.CheckpointSnapshot{
					CutSeq:  1,
					Payload: []byte(`{"version":1,"cut_seq":1,"cut_event_id":"f-1","slices":{"alpha":{"wrong":"shape"}}}`),
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := ledger.NewMemoryFactStore()
			writer, err := checkpoint.NewConsumer(base, nil)
			if err != nil {
				t.Fatalf("NewConsumer(writer) = %v", err)
			}
			for i := 1; i <= 2; i++ {
				id := event.EventID(fmt.Sprintf("f-%d", i))
				if _, err := writer.CommitFact(ctx, scope, makeBizRecord(scope, id, fmt.Sprintf("%d", i), nil)); err != nil {
					t.Fatalf("CommitFact(%s) = %v", id, err)
				}
			}

			store := &faultInjectStore{FactStore: base}
			tc.configure(store)
			consumer := newMatrixConsumer("alpha")
			consumer.seed(addr, "stale-old")
			restorer, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{consumer})
			if err != nil {
				t.Fatalf("NewConsumer(restorer) = %v", err)
			}
			if err := restorer.RestoreScope(ctx, scope); err != nil {
				t.Fatalf("RestoreScope = %v, want nil with full replay", err)
			}
			payload, ok := consumer.restoredPayload(addr)
			if !ok || payload != "{}" {
				t.Fatalf("reset payload = (%q, %v), want {}", payload, ok)
			}
			if got := consumer.state(addr); !sameIDs(got, []event.EventID{"f-1", "f-2"}) {
				t.Fatalf("replayed state = %v, want [f-1 f-2]", idStrings(got))
			}
			if mark, ok := restorer.Watermark("alpha", scope); !ok || mark.Seq != 2 || mark.EventID != "f-2" {
				t.Fatalf("watermark = (%+v, %v), want Seq=2 EventID=f-2", mark, ok)
			}
			if dirty := restorer.DirtyScopes(); len(dirty) != 1 || dirty[0] != scope {
				t.Fatalf("DirtyScopes = %v, want [%s]", dirty, scope)
			}
		})
	}

	corruptBase := ledger.NewMemoryFactStore()
	corruptStore := &faultInjectStore{FactStore: corruptBase, scanErr: durable.ErrArchiveCorrupt}
	corruptCoord, err := checkpoint.NewConsumer(corruptStore, []plugin.StatefulConsumer{newMatrixConsumer("alpha")})
	if err != nil {
		t.Fatalf("NewConsumer(corrupt) = %v", err)
	}
	if err := corruptCoord.RestoreScope(ctx, scope); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("RestoreScope with corrupt chain = %v, want ErrArchiveCorrupt", err)
	}
}

// TestFactObserversDrainOutsideFenceInMonotonicSeqOrder verifies synchronous lock-free draining, re-entrancy, errors, and concurrent ordering.
func TestFactObserversDrainOutsideFenceInMonotonicSeqOrder(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-obs"}
	scope := durable.Session(addr)
	base := ledger.NewMemoryFactStore()
	store := &faultInjectStore{FactStore: base}
	consumer := newMatrixConsumer("alpha")

	var mu sync.Mutex
	var firstOrder []int64
	var secondOrder []int64
	var observedMeta map[string]string
	var coordinator *checkpoint.Consumer
	obsErr := errors.New("observer one failure")
	reentered := false

	observerOne := func(obsCtx context.Context, obs plugin.FactObservation) error {
		if _, _, err := store.Get(obsCtx, scope, obs.Record.ID); err != nil {
			return fmt.Errorf("re-entrant Get failed: %w", err)
		}
		mu.Lock()
		firstOrder = append(firstOrder, obs.Record.Seq)
		if obs.Record.Seq == 1 {
			observedMeta = map[string]string{}
			for k, v := range obs.Record.Meta {
				observedMeta[k] = v
			}
		}
		shouldReenter := !reentered && obs.Record.Seq == 1
		if shouldReenter {
			reentered = true
		}
		mu.Unlock()
		if shouldReenter {
			if _, err := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "r-2", "2", nil)); err != nil {
				return fmt.Errorf("re-entrant CommitFact(r-2) failed: %w", err)
			}
			if _, err := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "r-3", "3", nil)); err != nil {
				return fmt.Errorf("re-entrant CommitFact(r-3) failed: %w", err)
			}
			return obsErr
		}
		return nil
	}
	observerTwo := func(_ context.Context, obs plugin.FactObservation) error {
		mu.Lock()
		secondOrder = append(secondOrder, obs.Record.Seq)
		mu.Unlock()
		return nil
	}

	var err error
	coordinator, err = checkpoint.NewConsumer(
		store,
		[]plugin.StatefulConsumer{consumer},
		checkpoint.WithFactObservers(observerOne),
	)
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}
	coordinator.AddFactObservers(observerTwo)

	rec1 := makeBizRecord(scope, "r-1", "1", map[string]string{"origin": "stored"})
	c1, err := coordinator.CommitFact(ctx, scope, rec1, checkpoint.CommitMeta{Meta: map[string]string{"trace": "t-1"}})
	if !errors.Is(err, obsErr) {
		t.Fatalf("CommitFact(r-1) error = %v, want wrapped observer error", err)
	}
	if !c1.Fresh || c1.Header.Seq != 1 {
		t.Fatalf("CommitFact(r-1) = %+v, want Fresh=true Seq=1", c1)
	}
	stored1, found, err := base.Get(ctx, scope, "r-1")
	if err != nil || !found || stored1.Header.Meta["trace"] != "" || stored1.Header.Meta["origin"] != "stored" {
		t.Fatalf("stored r-1 meta = %v (found=%v err=%v), want trace absent and origin=stored", stored1.Header.Meta, found, err)
	}
	if observedMeta["origin"] != "stored" || observedMeta["trace"] != "t-1" {
		t.Fatalf("observed meta = %v, want origin=stored and trace=t-1", observedMeta)
	}
	mu.Lock()
	gotFirst := append([]int64(nil), firstOrder...)
	gotSecond := append([]int64(nil), secondOrder...)
	mu.Unlock()
	if raw1, _ := json.Marshal(gotFirst); string(raw1) != "[1,2,3]" {
		t.Fatalf("observerOne seq order = %s, want [1,2,3]", raw1)
	}
	if raw2, _ := json.Marshal(gotSecond); string(raw2) != "[1,2,3]" {
		t.Fatalf("observerTwo seq order = %s, want [1,2,3]", raw2)
	}

	dup, err := coordinator.CommitFact(ctx, scope, rec1)
	if err != nil || dup.Fresh {
		t.Fatalf("idempotent CommitFact(r-1) = (%+v, %v), want Fresh=false nil", dup, err)
	}
	mu.Lock()
	countAfterDup := len(secondOrder)
	mu.Unlock()
	if countAfterDup != 3 {
		t.Fatalf("observerTwo count after duplicate commit = %d, want 3", countAfterDup)
	}

	concBase := ledger.NewMemoryFactStore()
	var concMu sync.Mutex
	var concSeqs []int64
	seenSeq := map[int64]bool{}
	concCoord, err := checkpoint.NewConsumer(
		concBase,
		[]plugin.StatefulConsumer{newMatrixConsumer("conc")},
		checkpoint.WithFactObservers(func(_ context.Context, obs plugin.FactObservation) error {
			time.Sleep(time.Millisecond)
			concMu.Lock()
			concSeqs = append(concSeqs, obs.Record.Seq)
			seenSeq[obs.Record.Seq] = true
			concMu.Unlock()
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("NewConsumer(concurrent) = %v", err)
	}
	const workers = 20
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			<-start
			id := event.EventID(fmt.Sprintf("cw-%d", i))
			committed, commitErr := concCoord.CommitFact(ctx, scope, makeBizRecord(scope, id, fmt.Sprintf("%d", i), nil))
			if commitErr != nil {
				t.Errorf("concurrent CommitFact(%s) = %v", id, commitErr)
				return
			}
			concMu.Lock()
			observed := seenSeq[committed.Header.Seq]
			concMu.Unlock()
			if !observed {
				t.Errorf("CommitFact(%s) returned before seq %d was observed", id, committed.Header.Seq)
			}
		}()
	}
	close(start)
	wg.Wait()

	concMu.Lock()
	defer concMu.Unlock()
	if len(concSeqs) != workers {
		t.Fatalf("concurrent observed count = %d, want %d", len(concSeqs), workers)
	}
	for i, seq := range concSeqs {
		if seq != int64(i+1) {
			t.Fatalf("concurrent observed seqs = %v, want strictly monotonic 1..%d", concSeqs, workers)
		}
	}
}
