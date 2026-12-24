package checkpoint_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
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
	snap, err := coordinator.CheckpointScope(context.Background(), durable.Framework())
	if err != nil || !strings.Contains(string(snap.Payload), `"alpha"`) {
		t.Fatalf("CheckpointScope after Register(alpha) = (%s, %v), want alpha slice", snap.Payload, err)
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

// TestCommitFactSkipsDuplicateAndStaleWatermarks checks idempotent watermark advancement and scope isolation.
func TestCommitFactSkipsDuplicateAndStaleWatermarks(t *testing.T) {
	ctx := context.Background()
	consumer := newMatrixConsumer("alpha")
	coordinator, err := checkpoint.NewConsumer(ledger.NewMemoryFactStore(), []plugin.StatefulConsumer{consumer})
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}
	scopeA, _ := checkpoint.ScopeOfAddress(event.Address{AgentID: "agent-a", SessionID: "session-a"})
	scopeB, _ := checkpoint.ScopeOfAddress(event.Address{AgentID: "agent-a", SessionID: "session-b"})
	rec1 := makeBizRecord(scopeA, "f-1", "1", nil)
	rec2 := makeBizRecord(scopeA, "f-2", "2", nil)
	if _, err := coordinator.CommitFact(ctx, scopeA, rec1); err != nil {
		t.Fatalf("CommitFact(f-1) = %v", err)
	}
	if _, err := coordinator.CommitFact(ctx, scopeA, rec2); err != nil {
		t.Fatalf("CommitFact(f-2) = %v", err)
	}
	if _, err := coordinator.CommitFact(ctx, scopeA, rec2); err != nil {
		t.Fatalf("duplicate CommitFact(f-2) = %v", err)
	}
	if _, err := coordinator.CommitFact(ctx, scopeA, rec1); err != nil {
		t.Fatalf("stale CommitFact(f-1) = %v", err)
	}
	snapA, err := coordinator.CheckpointScope(ctx, scopeA)
	if err != nil || snapA.CutSeq != 2 {
		t.Fatalf("CheckpointScope(scopeA) = (%+v, %v), want CutSeq=2", snapA, err)
	}
	applied := consumer.state(event.Address{AgentID: "agent-a", SessionID: "session-a"})
	if !sameIDs(applied, []event.EventID{"f-1", "f-2"}) {
		t.Fatalf("applied facts = %v, want [f-1 f-2]", applied)
	}
	snapB, err := coordinator.CheckpointScope(ctx, scopeB)
	if err != nil || snapB.CutSeq != 0 {
		t.Fatalf("scope B checkpoint = (%+v, %v), want CutSeq=0", snapB, err)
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
	fwSnap, err := reader.CheckpointScope(ctx, durable.Framework())
	if err != nil || fwSnap.CutSeq != 0 {
		t.Fatalf("CheckpointScope(framework) = (%+v, %v), want CutSeq=0", fwSnap, err)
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
	for _, dirtyScope := range coordinator.DirtyScopes() {
		if _, err := coordinator.CheckpointScope(ctx, dirtyScope); err != nil {
			t.Fatalf("CheckpointScope(%s) = %v", dirtyScope, err)
		}
	}
	if dirty := coordinator.DirtyScopes(); len(dirty) != 0 {
		t.Fatalf("DirtyScopes after flushing dirty scopes = %v, want empty", dirty)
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
			if dirty := restorer.DirtyScopes(); len(dirty) != 1 || dirty[0] != scope {
				t.Fatalf("DirtyScopes = %v, want [%s]", dirty, scope)
			}
			if snap, err := restorer.CheckpointScope(ctx, scope); err != nil || snap.CutSeq != 2 {
				t.Fatalf("CheckpointScope after replay = (%+v, %v), want CutSeq=2", snap, err)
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
		checkpoint.WithFactObservers(observerOne, observerTwo),
	)
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}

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

type applyHookConsumer struct {
	*matrixConsumer
	onApply func(plugin.CommittedFact)
}

func (c *applyHookConsumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := c.matrixConsumer.Apply(ctx, scope, record); err != nil {
		return err
	}
	if c.onApply != nil {
		c.onApply(record)
	}
	return nil
}

// TestFactObserverPanicRecoversAndWakesConcurrentCommitters checks observer panic recovery and queue wakeups.
func TestFactObserverPanicRecoversAndWakesConcurrentCommitters(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-panic", SessionID: "session-panic"}
	scope := durable.Session(addr)

	f1Entered := make(chan struct{})
	f2Applied := make(chan struct{})
	var f2AppliedOnce sync.Once

	hook := &applyHookConsumer{
		matrixConsumer: newMatrixConsumer("alpha"),
		onApply: func(fact plugin.CommittedFact) {
			if fact.ID == "f-2" {
				f2AppliedOnce.Do(func() { close(f2Applied) })
			}
		},
	}

	var mu sync.Mutex
	var obs0Seen []event.EventID
	var obs1Seen []event.EventID
	var coordinator *checkpoint.Consumer

	observer0 := func(obsCtx context.Context, obs plugin.FactObservation) error {
		mu.Lock()
		obs0Seen = append(obs0Seen, obs.Record.ID)
		mu.Unlock()
		if obs.Record.ID == "f-1" {
			close(f1Entered)
			<-f2Applied
			if _, err := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "f-2", "2", nil)); err != nil {
				return err
			}
			panic("boom on f1")
		}
		return nil
	}
	observer1 := func(_ context.Context, obs plugin.FactObservation) error {
		mu.Lock()
		obs1Seen = append(obs1Seen, obs.Record.ID)
		mu.Unlock()
		return nil
	}

	var err error
	coordinator, err = checkpoint.NewConsumer(
		ledger.NewMemoryFactStore(),
		[]plugin.StatefulConsumer{hook},
		checkpoint.WithFactObservers(observer0, observer1),
	)
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}

	f1Done := make(chan error, 1)
	f2Done := make(chan error, 1)
	go func() {
		_, commitErr := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil))
		f1Done <- commitErr
	}()
	go func() {
		<-f1Entered
		_, commitErr := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-2", "2", nil))
		f2Done <- commitErr
	}()

	select {
	case err1 := <-f1Done:
		if !errors.Is(err1, checkpoint.ErrObserverPanic) || !strings.Contains(err1.Error(), "boom on f1") {
			t.Fatalf("CommitFact(f-1) error = %v, want wrapped ErrObserverPanic mentioning boom on f1", err1)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("CommitFact(f-1) deadlocked after observer panic")
	}

	select {
	case err2 := <-f2Done:
		if err2 != nil {
			t.Fatalf("CommitFact(f-2) error = %v, want nil", err2)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("CommitFact(f-2) deadlocked waiting on panicking drainer")
	}

	if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-3", "3", nil)); err != nil {
		t.Fatalf("CommitFact(f-3) after panic recovery = %v, want nil", err)
	}

	mu.Lock()
	gotObs0 := append([]event.EventID(nil), obs0Seen...)
	gotObs1 := append([]event.EventID(nil), obs1Seen...)
	mu.Unlock()
	want := []event.EventID{"f-1", "f-2", "f-3"}
	if !sameIDs(gotObs0, want) {
		t.Fatalf("observer0 seen = %v, want %v", idStrings(gotObs0), idStrings(want))
	}
	if !sameIDs(gotObs1, want) {
		t.Fatalf("observer1 seen = %v, want %v", idStrings(gotObs1), idStrings(want))
	}

	t.Run("delegated item panic stays isolated to its caller", func(t *testing.T) {
		subScope := durable.Session(event.Address{AgentID: "agent-panic", SessionID: "session-delegated"})
		d1Entered := make(chan struct{})
		d2Applied := make(chan struct{})
		d3Applied := make(chan struct{})
		var d2Once, d3Once sync.Once
		subHook := &applyHookConsumer{
			matrixConsumer: newMatrixConsumer("alpha"),
			onApply: func(fact plugin.CommittedFact) {
				switch fact.ID {
				case "d-2":
					d2Once.Do(func() { close(d2Applied) })
				case "d-3":
					d3Once.Do(func() { close(d3Applied) })
				}
			},
		}
		var subCoord *checkpoint.Consumer
		subObs := func(obsCtx context.Context, obs plugin.FactObservation) error {
			switch obs.Record.ID {
			case "d-1":
				close(d1Entered)
				<-d2Applied
				<-d3Applied
				if _, err := subCoord.CommitFact(obsCtx, subScope, makeBizRecord(subScope, "d-2", "2", nil)); err != nil {
					return err
				}
				_, err := subCoord.CommitFact(obsCtx, subScope, makeBizRecord(subScope, "d-3", "3", nil))
				return err
			case "d-2":
				panic("boom on delegated d2")
			}
			return nil
		}
		subCoord, err = checkpoint.NewConsumer(
			ledger.NewMemoryFactStore(),
			[]plugin.StatefulConsumer{subHook},
			checkpoint.WithFactObservers(subObs),
		)
		if err != nil {
			t.Fatalf("NewConsumer(delegated) = %v", err)
		}
		d1Done := make(chan error, 1)
		d2Done := make(chan error, 1)
		d3Done := make(chan error, 1)
		go func() {
			_, e := subCoord.CommitFact(ctx, subScope, makeBizRecord(subScope, "d-1", "1", nil))
			d1Done <- e
		}()
		go func() {
			<-d1Entered
			_, e := subCoord.CommitFact(ctx, subScope, makeBizRecord(subScope, "d-2", "2", nil))
			d2Done <- e
		}()
		go func() {
			<-d2Applied
			_, e := subCoord.CommitFact(ctx, subScope, makeBizRecord(subScope, "d-3", "3", nil))
			d3Done <- e
		}()
		if err := <-d1Done; err != nil {
			t.Fatalf("CommitFact(d-1) = %v, want nil", err)
		}
		if err := <-d2Done; !errors.Is(err, checkpoint.ErrObserverPanic) || !strings.Contains(err.Error(), "boom on delegated d2") {
			t.Fatalf("CommitFact(d-2) = %v, want ErrObserverPanic", err)
		}
		if err := <-d3Done; err != nil {
			t.Fatalf("CommitFact(d-3) = %v, want nil", err)
		}
	})
}

// TestCrossScopeReentrantObserversDoNotDeadlock checks AB-BA and nested A-B-A cross-scope commits.
func TestCrossScopeReentrantObserversDoNotDeadlock(t *testing.T) {
	ctx := context.Background()
	addrA := event.Address{AgentID: "agent-cross", SessionID: "scope-a"}
	addrB := event.Address{AgentID: "agent-cross", SessionID: "scope-b"}
	scopeA := durable.Session(addrA)
	scopeB := durable.Session(addrB)

	enteredA := make(chan struct{})
	enteredB := make(chan struct{})
	var mu sync.Mutex
	seenByScope := map[event.Address][]event.EventID{}
	seqByScope := map[event.Address][]int64{}
	var coordinator *checkpoint.Consumer

	observer := func(obsCtx context.Context, obs plugin.FactObservation) error {
		mu.Lock()
		seenByScope[obs.Scope] = append(seenByScope[obs.Scope], obs.Record.ID)
		seqByScope[obs.Scope] = append(seqByScope[obs.Scope], obs.Record.Seq)
		mu.Unlock()
		switch obs.Record.ID {
		case "a-1":
			close(enteredA)
			<-enteredB
			if _, err := coordinator.CommitFact(obsCtx, scopeB, makeBizRecord(scopeB, "b-from-a", "2", nil)); err != nil {
				return fmt.Errorf("cross commit b-from-a: %w", err)
			}
		case "b-1":
			close(enteredB)
			<-enteredA
			if _, err := coordinator.CommitFact(obsCtx, scopeA, makeBizRecord(scopeA, "a-from-b", "2", nil)); err != nil {
				return fmt.Errorf("cross commit a-from-b: %w", err)
			}
		case "b-from-a":
			if _, err := coordinator.CommitFact(obsCtx, scopeA, makeBizRecord(scopeA, "a-bounce", "3", nil)); err != nil {
				return fmt.Errorf("cross bounce a-bounce: %w", err)
			}
		}
		return nil
	}

	var err error
	coordinator, err = checkpoint.NewConsumer(
		ledger.NewMemoryFactStore(),
		[]plugin.StatefulConsumer{newMatrixConsumer("alpha")},
		checkpoint.WithFactObservers(observer),
	)
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}

	doneA := make(chan error, 1)
	doneB := make(chan error, 1)
	go func() {
		_, commitErr := coordinator.CommitFact(ctx, scopeA, makeBizRecord(scopeA, "a-1", "1", nil))
		doneA <- commitErr
	}()
	go func() {
		_, commitErr := coordinator.CommitFact(ctx, scopeB, makeBizRecord(scopeB, "b-1", "1", nil))
		doneB <- commitErr
	}()

	select {
	case errA := <-doneA:
		if errA != nil {
			t.Fatalf("CommitFact(a-1) = %v, want nil", errA)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("AB-BA cross-scope CommitFact(a-1) deadlocked")
	}
	select {
	case errB := <-doneB:
		if errB != nil {
			t.Fatalf("CommitFact(b-1) = %v, want nil", errB)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("AB-BA cross-scope CommitFact(b-1) deadlocked")
	}

	mu.Lock()
	gotA := append([]event.EventID(nil), seenByScope[addrA]...)
	gotB := append([]event.EventID(nil), seenByScope[addrB]...)
	gotSeqA := append([]int64(nil), seqByScope[addrA]...)
	gotSeqB := append([]int64(nil), seqByScope[addrB]...)
	mu.Unlock()
	if len(gotA) != 3 || gotA[0] != "a-1" {
		t.Fatalf("scopeA observed = %v, want 3 items starting with a-1", idStrings(gotA))
	}
	if !sameIDs(gotB, []event.EventID{"b-1", "b-from-a"}) {
		t.Fatalf("scopeB observed = %v, want [b-1 b-from-a]", idStrings(gotB))
	}
	if rawA, _ := json.Marshal(gotSeqA); string(rawA) != "[1,2,3]" {
		t.Fatalf("scopeA seq order = %s, want [1,2,3]", rawA)
	}
	if rawB, _ := json.Marshal(gotSeqB); string(rawB) != "[1,2]" {
		t.Fatalf("scopeB seq order = %s, want [1,2]", rawB)
	}

	loopErr := errors.New("nested a-b-a failure")
	var loopCoord *checkpoint.Consumer
	var loopMu sync.Mutex
	var loopOrder []event.EventID
	loopObserver := func(obsCtx context.Context, obs plugin.FactObservation) error {
		loopMu.Lock()
		loopOrder = append(loopOrder, obs.Record.ID)
		loopMu.Unlock()
		switch obs.Record.ID {
		case "loop-a-1":
			_, commitErr := loopCoord.CommitFact(obsCtx, scopeB, makeBizRecord(scopeB, "loop-b-1", "1", nil))
			return commitErr
		case "loop-b-1":
			_, commitErr := loopCoord.CommitFact(obsCtx, scopeA, makeBizRecord(scopeA, "loop-a-2", "2", nil))
			return commitErr
		case "loop-a-2":
			return loopErr
		}
		return nil
	}
	loopCoord, err = checkpoint.NewConsumer(
		ledger.NewMemoryFactStore(),
		[]plugin.StatefulConsumer{newMatrixConsumer("alpha")},
		checkpoint.WithFactObservers(loopObserver),
	)
	if err != nil {
		t.Fatalf("NewConsumer(loop) = %v", err)
	}
	if _, err := loopCoord.CommitFact(ctx, scopeA, makeBizRecord(scopeA, "loop-a-1", "1", nil)); !errors.Is(err, loopErr) {
		t.Fatalf("nested A-B-A CommitFact(loop-a-1) = %v, want wrapped %v", err, loopErr)
	}
	loopMu.Lock()
	gotLoop := append([]event.EventID(nil), loopOrder...)
	loopMu.Unlock()
	if !sameIDs(gotLoop, []event.EventID{"loop-a-1", "loop-b-1", "loop-a-2"}) {
		t.Fatalf("nested A-B-A order = %v, want [loop-a-1 loop-b-1 loop-a-2]", idStrings(gotLoop))
	}
}

// TestReentrantObservationFenceAndErrorAttributionIsolation isolates re-entrant barriers and errors per commit.
func TestReentrantObservationFenceAndErrorAttributionIsolation(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-iso", SessionID: "session-iso"}
	scope := durable.Session(addr)

	f1Entered := make(chan struct{})
	f2Applied := make(chan struct{})
	var f2AppliedOnce sync.Once
	f3Err := errors.New("reentrant f-3 observer failure")

	hook := &applyHookConsumer{
		matrixConsumer: newMatrixConsumer("alpha"),
		onApply: func(fact plugin.CommittedFact) {
			if fact.ID == "f-2" {
				f2AppliedOnce.Do(func() { close(f2Applied) })
			}
		},
	}

	var mu sync.Mutex
	var observedOrder []event.EventID
	f3Drained := false
	f4Drained := false
	var coordinator *checkpoint.Consumer

	observer := func(obsCtx context.Context, obs plugin.FactObservation) error {
		mu.Lock()
		observedOrder = append(observedOrder, obs.Record.ID)
		mu.Unlock()
		switch obs.Record.ID {
		case "f-1":
			close(f1Entered)
			<-f2Applied
			_, err := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "f-2", "2", nil))
			return err
		case "f-2":
			_, commitErr := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "f-3", "3", nil))
			return commitErr
		case "f-3":
			if _, commitErr := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "f-4", "4", nil)); commitErr != nil {
				return commitErr
			}
			mu.Lock()
			f3Drained = true
			mu.Unlock()
			return f3Err
		case "f-4":
			mu.Lock()
			f4Drained = true
			mu.Unlock()
			return nil
		}
		return nil
	}

	var err error
	coordinator, err = checkpoint.NewConsumer(
		ledger.NewMemoryFactStore(),
		[]plugin.StatefulConsumer{hook},
		checkpoint.WithFactObservers(observer),
	)
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}

	f1Done := make(chan error, 1)
	f2Done := make(chan error, 1)
	f2SawChildren := make(chan bool, 1)
	go func() {
		_, commitErr := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil))
		f1Done <- commitErr
	}()
	go func() {
		<-f1Entered
		_, commitErr := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-2", "2", nil))
		mu.Lock()
		bothDone := f3Drained && f4Drained
		mu.Unlock()
		f2SawChildren <- bothDone
		f2Done <- commitErr
	}()

	select {
	case err1 := <-f1Done:
		if err1 != nil {
			t.Fatalf("CommitFact(f-1) error = %v, want nil (must not inherit f-2 re-entrant error)", err1)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("CommitFact(f-1) deadlocked")
	}

	select {
	case err2 := <-f2Done:
		if !errors.Is(err2, f3Err) {
			t.Fatalf("CommitFact(f-2) error = %v, want wrapped %v", err2, f3Err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("CommitFact(f-2) deadlocked")
	}

	if bothDone := <-f2SawChildren; !bothDone {
		t.Fatalf("CommitFact(f-2) returned before re-entrant children f-3 and f-4 finished draining")
	}

	mu.Lock()
	gotOrder := append([]event.EventID(nil), observedOrder...)
	mu.Unlock()
	wantOrder := []event.EventID{"f-1", "f-2", "f-3", "f-4"}
	if !sameIDs(gotOrder, wantOrder) {
		t.Fatalf("observed order = %v, want %v", idStrings(gotOrder), idStrings(wantOrder))
	}
}

// TestPartialConsumerApplyFailureRollsBackAndPreventsSplitSnapshot checks rollback and taint on Apply errors.
func TestPartialConsumerApplyFailureRollsBackAndPreventsSplitSnapshot(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-split", SessionID: "session-split"}
	scope := durable.Session(addr)

	t.Run("rollback restores first consumer and keeps checkpoint consistent", func(t *testing.T) {
		store := ledger.NewMemoryFactStore()
		alpha := newMatrixConsumer("alpha")
		beta := newMatrixConsumer("beta")
		coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{alpha, beta})
		if err != nil {
			t.Fatalf("NewConsumer = %v", err)
		}
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil)); err != nil {
			t.Fatalf("CommitFact(f-1) = %v", err)
		}

		applyBoom := errors.New("beta apply failed on f-2")
		beta.setApplyErr(addr, applyBoom)
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-2", "2", nil)); !errors.Is(err, applyBoom) {
			t.Fatalf("CommitFact(f-2) = %v, want wrapped %v", err, applyBoom)
		}

		if got := alpha.state(addr); !sameIDs(got, []event.EventID{"f-1"}) {
			t.Fatalf("alpha state after rollback = %v, want [f-1]", idStrings(got))
		}
		if got := beta.state(addr); !sameIDs(got, []event.EventID{"f-1"}) {
			t.Fatalf("beta state after failure = %v, want [f-1]", idStrings(got))
		}

		snap, err := coordinator.CheckpointScope(ctx, scope)
		if err != nil {
			t.Fatalf("CheckpointScope after rollback = %v, want nil", err)
		}
		if snap.CutSeq != 1 {
			t.Fatalf("snapshot CutSeq = %d, want 1", snap.CutSeq)
		}
		var env struct {
			CutSeq int64                      `json:"cut_seq"`
			Slices map[string][]event.EventID `json:"slices"`
		}
		if err := json.Unmarshal(snap.Payload, &env); err != nil {
			t.Fatalf("unmarshal snapshot: %v", err)
		}
		if !sameIDs(env.Slices["alpha"], []event.EventID{"f-1"}) || !sameIDs(env.Slices["beta"], []event.EventID{"f-1"}) {
			t.Fatalf("snapshot slices = %+v, want both [f-1] without split state", env.Slices)
		}

		beta.setApplyErr(addr, nil)
		if err := coordinator.RestoreScope(ctx, scope); err != nil {
			t.Fatalf("RestoreScope after clearing beta error = %v", err)
		}
		wantAll := []event.EventID{"f-1", "f-2"}
		if got := alpha.state(addr); !sameIDs(got, wantAll) {
			t.Fatalf("alpha restored state = %v, want %v", idStrings(got), idStrings(wantAll))
		}
		if got := beta.state(addr); !sameIDs(got, wantAll) {
			t.Fatalf("beta restored state = %v, want %v", idStrings(got), idStrings(wantAll))
		}
		if snapAfter, err := coordinator.CheckpointScope(ctx, scope); err != nil || snapAfter.CutSeq != 2 {
			t.Fatalf("CheckpointScope after RestoreScope = (%+v, %v), want CutSeq=2", snapAfter, err)
		}
	})

	t.Run("first fact partial failure resets mutated consumer to empty state", func(t *testing.T) {
		store := ledger.NewMemoryFactStore()
		alpha := newMatrixConsumer("alpha")
		beta := newMatrixConsumer("beta")
		coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{alpha, beta})
		if err != nil {
			t.Fatalf("NewConsumer = %v", err)
		}
		applyBoom := errors.New("beta apply failed on first fact")
		beta.setApplyErr(addr, applyBoom)
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil)); !errors.Is(err, applyBoom) {
			t.Fatalf("CommitFact(f-1) = %v, want wrapped %v", err, applyBoom)
		}
		if got := alpha.state(addr); len(got) != 0 {
			t.Fatalf("alpha state after rollback to empty = %v, want empty", idStrings(got))
		}
		snap, err := coordinator.CheckpointScope(ctx, scope)
		if err != nil {
			t.Fatalf("CheckpointScope after empty rollback = %v", err)
		}
		if snap.CutSeq != 0 || !strings.Contains(string(snap.Payload), `"alpha":[]`) || !strings.Contains(string(snap.Payload), `"beta":[]`) {
			t.Fatalf("empty rollback snapshot = (cut=%d payload=%s), want cut=0 and both []", snap.CutSeq, snap.Payload)
		}
	})

	t.Run("failed rollback taints scope until explicit RestoreScope succeeds", func(t *testing.T) {
		store := ledger.NewMemoryFactStore()
		alpha := newMatrixConsumer("alpha")
		beta := newMatrixConsumer("beta")
		coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{alpha, beta})
		if err != nil {
			t.Fatalf("NewConsumer = %v", err)
		}
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil)); err != nil {
			t.Fatalf("CommitFact(f-1) = %v", err)
		}
		baseline, err := coordinator.CheckpointScope(ctx, scope)
		if err != nil {
			t.Fatalf("baseline CheckpointScope = %v", err)
		}

		applyBoom := errors.New("beta apply boom")
		restoreBoom := errors.New("alpha restore boom")
		alpha.setRestoreErr(addr, restoreBoom)
		beta.setApplyErr(addr, applyBoom)

		_, err = coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-2", "2", nil))
		if !errors.Is(err, applyBoom) || !errors.Is(err, restoreBoom) {
			t.Fatalf("CommitFact(f-2) with failed rollback = %v, want both %v and %v", err, applyBoom, restoreBoom)
		}

		if _, err := coordinator.CheckpointScope(ctx, scope); !errors.Is(err, checkpoint.ErrScopeTainted) || !errors.Is(err, restoreBoom) {
			t.Fatalf("CheckpointScope on tainted scope = %v, want ErrScopeTainted wrapping %v", err, restoreBoom)
		}
		stored, found, loadErr := store.LoadCheckpoint(ctx, scope)
		if loadErr != nil || !found || stored.CutSeq != baseline.CutSeq || string(stored.Payload) != string(baseline.Payload) {
			t.Fatalf("stored baseline checkpoint altered while tainted: (%+v, found=%v, err=%v)", stored, found, loadErr)
		}

		alpha.setRestoreErr(addr, nil)
		beta.setApplyErr(addr, nil)
		if err := coordinator.RestoreScope(ctx, scope); err != nil {
			t.Fatalf("RestoreScope to clear taint = %v", err)
		}
		snap, err := coordinator.CheckpointScope(ctx, scope)
		if err != nil {
			t.Fatalf("CheckpointScope after RestoreScope cleared taint = %v", err)
		}
		if snap.CutSeq != 2 {
			t.Fatalf("post-recovery snapshot CutSeq = %d, want 2", snap.CutSeq)
		}
	})

	t.Run("first consumer CommitFact error keeps scope clean without rollback", func(t *testing.T) {
		store := ledger.NewMemoryFactStore()
		alpha := newMatrixConsumer("alpha")
		beta := newMatrixConsumer("beta")
		coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{alpha, beta})
		if err != nil {
			t.Fatalf("NewConsumer = %v", err)
		}
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil)); err != nil {
			t.Fatalf("CommitFact(f-1) = %v", err)
		}
		if _, err := coordinator.CheckpointScope(ctx, scope); err != nil {
			t.Fatalf("CheckpointScope = %v", err)
		}
		applyBoom := errors.New("alpha apply failed")
		alpha.setApplyErr(addr, applyBoom)
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-2", "2", nil)); !errors.Is(err, applyBoom) {
			t.Fatalf("CommitFact(f-2) = %v, want %v", err, applyBoom)
		}
		if dirty := coordinator.DirtyScopes(); len(dirty) != 0 {
			t.Fatalf("DirtyScopes after failed CommitFact = %v, want empty", dirty)
		}
		if alpha.restoredFor(addr) {
			t.Fatalf("unexpected rollback restore when first consumer failed before mutating state")
		}
	})
}

type seqOverrideStore struct {
	durable.FactStore
	mu   sync.Mutex
	byID map[event.EventID]int64
}

func (s *seqOverrideStore) AppendCommitted(ctx context.Context, scope durable.Scope, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	res, err := s.FactStore.AppendCommitted(ctx, scope, records...)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	for i := range res {
		if seq, ok := s.byID[res[i].Header.ID]; ok {
			res[i].Header.Seq = seq
		}
	}
	s.mu.Unlock()
	return res, nil
}

type mutableNameConsumer struct {
	*matrixConsumer
	nameMu   sync.Mutex
	name     string
	override bool
}

func (c *mutableNameConsumer) Name() string {
	c.nameMu.Lock()
	defer c.nameMu.Unlock()
	if c.override {
		return c.name
	}
	return c.matrixConsumer.Name()
}

func (c *mutableNameConsumer) setName(name string) {
	c.nameMu.Lock()
	c.name = name
	c.override = true
	c.nameMu.Unlock()
}

func TestFactObserverErrorAndOrderUseCommittedSeq(t *testing.T) {
	ctx := context.Background()

	t.Run("error and panic messages include committed seq and sentinel text", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-seq", SessionID: "session-diag"}
		scope := durable.Session(addr)
		obsErr := errors.New("observer failed")

		coordinator, err := checkpoint.NewConsumer(
			ledger.NewMemoryFactStore(),
			[]plugin.StatefulConsumer{newMatrixConsumer("alpha")},
			checkpoint.WithFactObservers(func(_ context.Context, obs plugin.FactObservation) error {
				switch obs.Record.ID {
				case "f-1":
					return obsErr
				case "f-2":
					panic("boom-2")
				}
				return nil
			}),
		)
		if err != nil {
			t.Fatalf("NewConsumer = %v", err)
		}

		_, err = coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil))
		if !errors.Is(err, obsErr) || !strings.Contains(err.Error(), "seq 1:") {
			t.Fatalf("CommitFact(f-1) error = %v, want wrapped %v with seq 1", err, obsErr)
		}

		_, err = coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-2", "2", nil))
		if !errors.Is(err, checkpoint.ErrObserverPanic) ||
			!strings.Contains(err.Error(), "checkpoint: fact observer panicked") ||
			!strings.Contains(err.Error(), "seq 2:") ||
			!strings.Contains(err.Error(), "boom-2") {
			t.Fatalf("CommitFact(f-2) error = %v, want ErrObserverPanic text with seq 2 and boom-2", err)
		}
	})

	t.Run("out-of-order queued commits drain in ascending seq order", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-seq", SessionID: "session-order"}
		scope := durable.Session(addr)
		store := &seqOverrideStore{
			FactStore: ledger.NewMemoryFactStore(),
			byID: map[event.EventID]int64{
				"s-1": 1,
				"s-5": 5,
				"s-3": 3,
			},
		}

		var mu sync.Mutex
		var observedSeqs []int64
		var coordinator *checkpoint.Consumer
		observer := func(obsCtx context.Context, obs plugin.FactObservation) error {
			mu.Lock()
			observedSeqs = append(observedSeqs, obs.Record.Seq)
			mu.Unlock()
			if obs.Record.ID == "s-1" {
				if _, err := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "s-5", "5", nil)); err != nil {
					return err
				}
				if _, err := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "s-3", "3", nil)); err != nil {
					return err
				}
			}
			return nil
		}

		var err error
		coordinator, err = checkpoint.NewConsumer(store, nil, checkpoint.WithFactObservers(observer))
		if err != nil {
			t.Fatalf("NewConsumer = %v", err)
		}
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "s-1", "1", nil)); err != nil {
			t.Fatalf("CommitFact(s-1) = %v", err)
		}

		mu.Lock()
		raw, _ := json.Marshal(observedSeqs)
		mu.Unlock()
		if string(raw) != "[1,3,5]" {
			t.Fatalf("observed seqs = %s, want [1,3,5]", raw)
		}
	})
}

func TestObservationDrainAbortWakesCurrentAndQueuedCommitters(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-abort", SessionID: "session-abort"}
	scope := durable.Session(addr)

	f1Entered := make(chan struct{})
	f2Applied := make(chan struct{})
	f3Applied := make(chan struct{})
	var f2Once, f3Once sync.Once

	hook := &applyHookConsumer{
		matrixConsumer: newMatrixConsumer("alpha"),
		onApply: func(fact plugin.CommittedFact) {
			switch fact.ID {
			case "f-2":
				f2Once.Do(func() { close(f2Applied) })
			case "f-3":
				f3Once.Do(func() { close(f3Applied) })
			}
		},
	}

	var mu sync.Mutex
	var sawF4 bool
	var coordinator *checkpoint.Consumer
	observer := func(obsCtx context.Context, obs plugin.FactObservation) error {
		switch obs.Record.ID {
		case "f-1":
			close(f1Entered)
			<-f2Applied
			<-f3Applied
			if _, err := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "f-2", "2", nil)); err != nil {
				return err
			}
			_, err := coordinator.CommitFact(obsCtx, scope, makeBizRecord(scope, "f-3", "3", nil))
			return err
		case "f-2":
			runtime.Goexit()
		case "f-4":
			mu.Lock()
			sawF4 = true
			mu.Unlock()
		}
		return nil
	}

	var err error
	coordinator, err = checkpoint.NewConsumer(
		ledger.NewMemoryFactStore(),
		[]plugin.StatefulConsumer{hook},
		checkpoint.WithFactObservers(observer),
	)
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}

	f1Exited := make(chan struct{})
	f2Done := make(chan error, 1)
	f3Done := make(chan error, 1)

	go func() {
		defer close(f1Exited)
		_, _ = coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil))
	}()
	go func() {
		<-f1Entered
		waitCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_, commitErr := coordinator.CommitFact(waitCtx, scope, makeBizRecord(scope, "f-2", "2", nil))
		f2Done <- commitErr
	}()
	go func() {
		<-f2Applied
		waitCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_, commitErr := coordinator.CommitFact(waitCtx, scope, makeBizRecord(scope, "f-3", "3", nil))
		f3Done <- commitErr
	}()

	select {
	case <-f1Exited:
	case <-time.After(3 * time.Second):
		t.Fatalf("drainer goroutine did not exit after Goexit")
	}

	err2 := <-f2Done
	if !errors.Is(err2, checkpoint.ErrObserverPanic) ||
		!strings.Contains(err2.Error(), "checkpoint: fact observer panicked") ||
		!strings.Contains(err2.Error(), "observation drain aborted") {
		t.Fatalf("CommitFact(f-2) error = %v, want ErrObserverPanic drain abort", err2)
	}

	err3 := <-f3Done
	if !errors.Is(err3, checkpoint.ErrObserverPanic) ||
		!strings.Contains(err3.Error(), "observation drain aborted") {
		t.Fatalf("CommitFact(f-3) error = %v, want ErrObserverPanic drain abort", err3)
	}

	if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-4", "4", nil)); err != nil {
		t.Fatalf("CommitFact(f-4) after drain abort = %v, want nil", err)
	}
	mu.Lock()
	gotF4 := sawF4
	mu.Unlock()
	if !gotF4 {
		t.Fatalf("observer did not observe f-4 after drain abort recovery")
	}
}

func TestCheckpointScopeFailureMarksCleanScopeDirty(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-dirty", SessionID: "session-dirty"}
	scope := durable.Session(addr)

	setupClean := func(t *testing.T, consumer plugin.StatefulConsumer) (*checkpoint.Consumer, *faultInjectStore) {
		t.Helper()
		store := &faultInjectStore{FactStore: ledger.NewMemoryFactStore()}
		coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{consumer})
		if err != nil {
			t.Fatalf("NewConsumer = %v", err)
		}
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil)); err != nil {
			t.Fatalf("CommitFact(f-1) = %v", err)
		}
		if _, err := coordinator.CheckpointScope(ctx, scope); err != nil {
			t.Fatalf("baseline CheckpointScope = %v", err)
		}
		if dirty := coordinator.DirtyScopes(); len(dirty) != 0 {
			t.Fatalf("baseline DirtyScopes = %v, want empty", dirty)
		}
		return coordinator, store
	}

	assertDirtyThenClean := func(t *testing.T, coordinator *checkpoint.Consumer, clearFault func()) {
		t.Helper()
		dirty := coordinator.DirtyScopes()
		if len(dirty) != 1 || dirty[0] != scope {
			t.Fatalf("DirtyScopes after failed CheckpointScope = %v, want [%s]", dirty, scope)
		}
		clearFault()
		if _, err := coordinator.CheckpointScope(ctx, scope); err != nil {
			t.Fatalf("retry CheckpointScope = %v, want nil", err)
		}
		if dirty := coordinator.DirtyScopes(); len(dirty) != 0 {
			t.Fatalf("DirtyScopes after retry = %v, want empty", dirty)
		}
	}

	t.Run("snapshot error", func(t *testing.T) {
		alpha := newMatrixConsumer("alpha")
		coordinator, _ := setupClean(t, alpha)
		snapBoom := errors.New("snapshot backend failed")
		alpha.setSnapshotFn(func(event.Address) ([]byte, error) { return nil, snapBoom })
		if _, err := coordinator.CheckpointScope(ctx, scope); !errors.Is(err, snapBoom) {
			t.Fatalf("CheckpointScope = %v, want wrapped %v", err, snapBoom)
		}
		assertDirtyThenClean(t, coordinator, func() { alpha.setSnapshotFn(nil) })
	})

	t.Run("empty slice payload", func(t *testing.T) {
		alpha := newMatrixConsumer("alpha")
		coordinator, _ := setupClean(t, alpha)
		alpha.setSnapshotFn(func(event.Address) ([]byte, error) { return []byte("null"), nil })
		if _, err := coordinator.CheckpointScope(ctx, scope); !errors.Is(err, checkpoint.ErrEmptySlicePayload) {
			t.Fatalf("CheckpointScope = %v, want ErrEmptySlicePayload", err)
		}
		assertDirtyThenClean(t, coordinator, func() { alpha.setSnapshotFn(nil) })
	})

	t.Run("corrupt slice json", func(t *testing.T) {
		alpha := newMatrixConsumer("alpha")
		coordinator, _ := setupClean(t, alpha)
		alpha.setSnapshotFn(func(event.Address) ([]byte, error) { return []byte("{broken"), nil })
		if _, err := coordinator.CheckpointScope(ctx, scope); !errors.Is(err, checkpoint.ErrCorruptSlice) {
			t.Fatalf("CheckpointScope = %v, want ErrCorruptSlice", err)
		}
		assertDirtyThenClean(t, coordinator, func() { alpha.setSnapshotFn(nil) })
	})

	t.Run("envelope encode error", func(t *testing.T) {
		alpha := &mutableNameConsumer{matrixConsumer: newMatrixConsumer("alpha")}
		coordinator, _ := setupClean(t, alpha)
		alpha.setName("")
		if _, err := coordinator.CheckpointScope(ctx, scope); !errors.Is(err, checkpoint.ErrCorruptSlice) {
			t.Fatalf("CheckpointScope = %v, want ErrCorruptSlice from encodeCheckpoint", err)
		}
		assertDirtyThenClean(t, coordinator, func() { alpha.setName("alpha") })
	})

	t.Run("save checkpoint error", func(t *testing.T) {
		alpha := newMatrixConsumer("alpha")
		coordinator, store := setupClean(t, alpha)
		saveBoom := errors.New("save checkpoint failed")
		store.mu.Lock()
		store.saveErr = saveBoom
		store.mu.Unlock()
		if _, err := coordinator.CheckpointScope(ctx, scope); !errors.Is(err, saveBoom) {
			t.Fatalf("CheckpointScope = %v, want wrapped %v", err, saveBoom)
		}
		assertDirtyThenClean(t, coordinator, func() {
			store.mu.Lock()
			store.saveErr = nil
			store.mu.Unlock()
		})
	})
}

type nonContiguousScanStore struct {
	durable.FactStore
	records []durable.FactRecord
}

func (s *nonContiguousScanStore) Scan(_ context.Context, _ durable.ScanQuery) ([]durable.FactRecord, error) {
	return append([]durable.FactRecord(nil), s.records...), nil
}

func TestCommitFactDeferUnlockAndContiguousSeqFence(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-fence", SessionID: "session-fence"}
	scope := durable.Session(addr)

	t.Run("panic inside consumer Apply releases scope fence", func(t *testing.T) {
		store := ledger.NewMemoryFactStore()
		shouldPanic := true
		panicky := &applyHookConsumer{
			matrixConsumer: newMatrixConsumer("panicky"),
			onApply: func(plugin.CommittedFact) {
				if shouldPanic {
					panic("consumer apply exploded")
				}
			},
		}
		coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{panicky})
		if err != nil {
			t.Fatalf("NewConsumer = %v", err)
		}
		func() {
			defer func() {
				if r := recover(); r == nil {
					t.Fatal("expected panic from consumer Apply")
				}
			}()
			_, _ = coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "f-1", "1", nil))
		}()
		shouldPanic = false
		done := make(chan error, 1)
		go func() {
			done <- coordinator.RestoreScope(ctx, scope)
		}()
		select {
		case restoreErr := <-done:
			if restoreErr != nil {
				t.Fatalf("RestoreScope after panic = %v, want nil", restoreErr)
			}
		case <-time.After(time.Second):
			t.Fatal("RestoreScope deadlocked after panic inside CommitFact")
		}
	})

	t.Run("CommitFact and RestoreScope refuse non-contiguous sequence gaps", func(t *testing.T) {
		base := ledger.NewMemoryFactStore()
		store := &seqOverrideStore{
			FactStore: base,
			byID: map[event.EventID]int64{
				"g-1": 1,
				"g-3": 3,
			},
		}
		alpha := newMatrixConsumer("alpha")
		coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{alpha})
		if err != nil {
			t.Fatalf("NewConsumer = %v", err)
		}
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "g-1", "1", nil)); err != nil {
			t.Fatalf("CommitFact(g-1) = %v", err)
		}
		if _, err := coordinator.CommitFact(ctx, scope, makeBizRecord(scope, "g-3", "3", nil)); !errors.Is(err, durable.ErrArchiveCorrupt) {
			t.Fatalf("CommitFact(seq gap 1->3) = %v, want durable.ErrArchiveCorrupt", err)
		}

		gapScanStore := &nonContiguousScanStore{
			FactStore: ledger.NewMemoryFactStore(),
			records: []durable.FactRecord{
				{Header: durable.FactHeader{ID: "r-1", Scope: scope, Seq: 1, Type: event.TypeAgentOutput}},
				{Header: durable.FactHeader{ID: "r-3", Scope: scope, Seq: 3, Type: event.TypeAgentOutput}},
			},
		}
		restorer, err := checkpoint.NewConsumer(gapScanStore, []plugin.StatefulConsumer{newMatrixConsumer("alpha")})
		if err != nil {
			t.Fatalf("NewConsumer(restorer) = %v", err)
		}
		if err := restorer.RestoreScope(ctx, scope); !errors.Is(err, durable.ErrArchiveCorrupt) {
			t.Fatalf("RestoreScope(seq gap 1,3) = %v, want durable.ErrArchiveCorrupt", err)
		}
	})
}
