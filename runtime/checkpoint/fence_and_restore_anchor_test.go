package checkpoint_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sort"
	"strconv"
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

const anchorOrdinalType = "checkpoint.anchor.ordinal"

// anchorOrdinalConsumer folds integer ordinal facts per session scope for checkpoint cut verification.
type anchorOrdinalConsumer struct {
	name    string
	yield   bool
	mu      sync.Mutex
	byScope map[event.Address][]int
}

// newAnchorOrdinalConsumer constructs an ordinal-folding consumer.
func newAnchorOrdinalConsumer(name string, yield bool) *anchorOrdinalConsumer {
	return &anchorOrdinalConsumer{
		name:    name,
		yield:   yield,
		byScope: map[event.Address][]int{},
	}
}

// Name reports the consumer registration name.
func (c *anchorOrdinalConsumer) Name() string { return c.name }

// Apply appends one ordinal business fact to the consumer scope list.
func (c *anchorOrdinalConsumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if record.Type != anchorOrdinalType {
		return nil
	}
	ordinal, err := strconv.Atoi(strings.TrimSpace(string(record.Body)))
	if err != nil {
		return err
	}
	if c.yield {
		runtime.Gosched()
	}
	c.mu.Lock()
	c.byScope[scope] = append(c.byScope[scope], ordinal)
	c.mu.Unlock()
	if c.yield {
		runtime.Gosched()
	}
	return nil
}

// Snapshot encodes the folded ordinal list of scope as JSON.
func (c *anchorOrdinalConsumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	items := append([]int(nil), c.byScope[scope]...)
	c.mu.Unlock()
	if items == nil {
		items = []int{}
	}
	return json.Marshal(struct {
		Items []int `json:"items"`
	}{Items: items})
}

// Restore replaces the folded ordinal list of scope from JSON data.
func (c *anchorOrdinalConsumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("{}")) {
		c.mu.Lock()
		c.byScope[scope] = nil
		c.mu.Unlock()
		return nil
	}
	var payload struct {
		Items []int `json:"items"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}
	c.mu.Lock()
	c.byScope[scope] = append([]int(nil), payload.Items...)
	c.mu.Unlock()
	return nil
}

// items returns a copy of the folded ordinals for scope.
func (c *anchorOrdinalConsumer) items(scope event.Address) []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.byScope[scope]...)
}

// anchorOrdinalRecord builds one durable ordinal business record in scope.
func anchorOrdinalRecord(scope durable.Scope, ordinal int) durable.FactRecord {
	body := []byte(strconv.Itoa(ordinal))
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        event.EventID(fmt.Sprintf("anchor-ord-%d", ordinal)),
			Scope:     scope,
			Timestamp: time.UnixMilli(1700000000000 + int64(ordinal)),
			Type:      anchorOrdinalType,
			BodyLen:   int64(len(body)),
			Summary:   fmt.Sprintf("anchor ordinal %d", ordinal),
		},
		Body: body,
	}
}

// anchorStubConsumer answers a scripted snapshot payload.
type anchorStubConsumer struct {
	name     string
	mu       sync.Mutex
	snapshot []byte
	err      error
}

// newAnchorStubConsumer constructs a stub consumer with a fixed initial snapshot.
func newAnchorStubConsumer(name string, snapshot []byte) *anchorStubConsumer {
	return &anchorStubConsumer{name: name, snapshot: append([]byte(nil), snapshot...)}
}

// Name reports the stub consumer registration name.
func (c *anchorStubConsumer) Name() string { return c.name }

// Apply accepts every business fact without changing state.
func (c *anchorStubConsumer) Apply(context.Context, event.Address, plugin.CommittedFact) error {
	return nil
}

// Snapshot answers the configured payload or failure.
func (c *anchorStubConsumer) Snapshot(context.Context, event.Address) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	if c.snapshot == nil {
		return nil, nil
	}
	return append([]byte(nil), c.snapshot...), nil
}

// Restore accepts every snapshot payload without retaining state.
func (c *anchorStubConsumer) Restore(context.Context, event.Address, []byte) error {
	return nil
}

// setSnapshot replaces the stub snapshot response.
func (c *anchorStubConsumer) setSnapshot(snapshot []byte, err error) {
	c.mu.Lock()
	c.snapshot = append([]byte(nil), snapshot...)
	c.err = err
	c.mu.Unlock()
}

// anchorSameInts reports whether two integer slices carry identical elements in order.
func anchorSameInts(got, want []int) bool {
	if len(got) == 0 && len(want) == 0 {
		return true
	}
	return reflect.DeepEqual(got, want)
}

// verifyUnconfirmedScopeCheckpointCut confirms a scope without confirmed watermarks persists cut zero and replays cleanly.
func verifyUnconfirmedScopeCheckpointCut(t *testing.T, ctx context.Context) {
	t.Helper()
	root := t.TempDir()
	store := openCheckpointTestStore(t, root, true)

	sessionA := event.Address{AgentID: "anchor", SessionID: "unconfirmed-a"}
	sessionB := event.Address{AgentID: "anchor", SessionID: "unconfirmed-b"}
	scopeA, err := checkpoint.ScopeOfAddress(sessionA)
	if err != nil {
		t.Fatalf("ScopeOfAddress(unconfirmed-a) = %v", err)
	}
	scopeB, err := checkpoint.ScopeOfAddress(sessionB)
	if err != nil {
		t.Fatalf("ScopeOfAddress(unconfirmed-b) = %v", err)
	}
	alpha := newAnchorOrdinalConsumer("alpha", false)
	coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{alpha})
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}

	seedA := anchorOrdinalRecord(scopeA, 1)
	resA, err := store.AppendCommitted(ctx, scopeA, seedA)
	if err != nil || len(resA) != 1 {
		t.Fatalf("append session A fact = (%+v, %v)", resA, err)
	}
	storedA, ok, err := store.Get(ctx, scopeA, seedA.Header.ID)
	if err != nil || !ok {
		t.Fatalf("read session A fact = (found=%v, err=%v)", ok, err)
	}
	if err := coordinator.ApplyFact(ctx, scopeA, checkpoint.CommittedFactOf(storedA)); err != nil {
		t.Fatalf("apply session A fact: %v", err)
	}
	if _, ok := coordinator.Watermark("alpha", scopeA); !ok {
		t.Fatalf("session A watermark was not confirmed before session B checkpoint")
	}

	factB := anchorOrdinalRecord(scopeB, 7)
	resB, err := store.AppendCommitted(ctx, scopeB, factB)
	if err != nil || len(resB) != 1 {
		t.Fatalf("append session B fact = (%+v, %v)", resB, err)
	}
	storedB, ok, err := store.Get(ctx, scopeB, factB.Header.ID)
	if err != nil || !ok {
		t.Fatalf("read session B fact = (found=%v, err=%v)", ok, err)
	}
	if storedB.Header.Seq != 1 {
		t.Fatalf("session B fact seq = %d, want 1", storedB.Header.Seq)
	}
	if _, ok := coordinator.Watermark("alpha", scopeB); ok {
		t.Fatalf("session B watermark was confirmed before ApplyFact")
	}
	snap, err := coordinator.CheckpointScope(ctx, scopeB)
	if err != nil {
		t.Fatalf("CheckpointScope(unconfirmed-b) = %v", err)
	}
	var envelope struct {
		CutSeq     int64                      `json:"cut_seq"`
		CutEventID event.EventID              `json:"cut_event_id"`
		Slices     map[string]json.RawMessage `json:"slices"`
	}
	if err := json.Unmarshal(snap.Payload, &envelope); err != nil {
		t.Fatalf("decode session B checkpoint payload: %v", err)
	}
	if snap.CutSeq != 0 || envelope.CutSeq != 0 || envelope.CutEventID != "" {
		t.Fatalf("session B checkpoint cut = (snap=%d env=%d %q), want zero", snap.CutSeq, envelope.CutSeq, envelope.CutEventID)
	}
	if _, ok := envelope.Slices["alpha"]; !ok {
		t.Fatalf("session B checkpoint misses alpha slice: %s", snap.Payload)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close session B write store: %v", err)
	}

	reopened := openCheckpointTestStore(t, root, false)
	defer func() { _ = reopened.Close() }()
	replayed := newAnchorOrdinalConsumer("alpha", false)
	loader, err := checkpoint.NewConsumer(reopened, []plugin.StatefulConsumer{replayed})
	if err != nil {
		t.Fatalf("NewConsumer(loader) = %v", err)
	}
	if err := loader.RestoreScope(ctx, scopeB); err != nil {
		t.Fatalf("RestoreScope(unconfirmed-b) = %v", err)
	}
	if got := replayed.items(sessionB); !anchorSameInts(got, []int{7}) {
		t.Fatalf("session B restored items = %v, want [7]", got)
	}
	mark, ok := loader.Watermark("alpha", scopeB)
	if !ok || mark.Seq != storedB.Header.Seq || mark.EventID != storedB.Header.ID {
		t.Fatalf("session B watermark = (%+v, %v), want Seq=%d EventID=%q", mark, ok, storedB.Header.Seq, storedB.Header.ID)
	}
}

// TestCheckpointAtomicCutUnderConcurrentApplyAndHeaderFirstRestore verifies atomic checkpoint cuts under concurrency and clean cold restore.
func TestCheckpointAtomicCutUnderConcurrentApplyAndHeaderFirstRestore(t *testing.T) {
	ctx := context.Background()

	concurrentStore := ledger.NewMemoryFactStore()
	defer func() { _ = concurrentStore.Close() }()
	addr := event.Address{AgentID: "anchor", SessionID: "concurrent"}
	scope, err := checkpoint.ScopeOfAddress(addr)
	if err != nil {
		t.Fatalf("ScopeOfAddress(concurrent) = %v", err)
	}
	alpha := newAnchorOrdinalConsumer("alpha", true)
	beta := newAnchorOrdinalConsumer("beta", false)
	coordinator, err := checkpoint.NewConsumer(concurrentStore, []plugin.StatefulConsumer{alpha, beta})
	if err != nil {
		t.Fatalf("NewConsumer = %v", err)
	}

	const totalWrites = 60
	const totalCheckpoints = 30
	var checkpointMu sync.Mutex
	var snapshots []durable.CheckpointSnapshot
	var wg sync.WaitGroup
	startGate := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-startGate
		for ordinal := 1; ordinal <= totalWrites; ordinal++ {
			rec := anchorOrdinalRecord(scope, ordinal)
			if _, err := concurrentStore.AppendCommitted(ctx, scope, rec); err != nil {
				t.Errorf("concurrent AppendCommitted(%d) failed: %v", ordinal, err)
				return
			}
			runtime.Gosched()
			stored, ok, err := concurrentStore.Get(ctx, scope, rec.Header.ID)
			if err != nil || !ok {
				t.Errorf("concurrent Get(%d) = (%v, %v)", ordinal, ok, err)
				return
			}
			if err := coordinator.ApplyFact(ctx, scope, checkpoint.CommittedFactOf(stored)); err != nil {
				t.Errorf("concurrent ApplyFact(%d) failed: %v", ordinal, err)
				return
			}
			runtime.Gosched()
		}
	}()
	go func() {
		defer wg.Done()
		<-startGate
		for snapIdx := 0; snapIdx < totalCheckpoints; snapIdx++ {
			snap, err := coordinator.CheckpointScope(ctx, scope)
			if err != nil {
				t.Errorf("concurrent CheckpointScope(%d) failed: %v", snapIdx, err)
				return
			}
			checkpointMu.Lock()
			snapshots = append(snapshots, snap)
			checkpointMu.Unlock()
			runtime.Gosched()
		}
	}()
	close(startGate)
	wg.Wait()

	allRecords, err := concurrentStore.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil {
		t.Fatalf("Scan(concurrent) = %v", err)
	}
	if len(allRecords) != totalWrites {
		t.Fatalf("concurrent fact chain len = %d, want %d with zero checkpoint frames", len(allRecords), totalWrites)
	}
	sort.Slice(allRecords, func(i, j int) bool {
		return allRecords[i].Header.Seq < allRecords[j].Header.Seq
	})
	copyRecords := make([]durable.FactRecord, len(allRecords))
	for i, rec := range allRecords {
		if rec.Header.Seq != int64(i+1) {
			t.Fatalf("concurrent fact[%d] seq = %d, want %d", i, rec.Header.Seq, i+1)
		}
		rec.Header.Seq = 0
		copyRecords[i] = rec
	}
	for _, snap := range snapshots {
		verifyStore := ledger.NewMemoryFactStore()
		committed, err := verifyStore.AppendCommitted(ctx, scope, copyRecords...)
		if err != nil {
			t.Fatalf("copy records for cut %d: %v", snap.CutSeq, err)
		}
		if len(committed) != len(allRecords) {
			t.Fatalf("copy records for cut %d returned %d committed facts, want %d", snap.CutSeq, len(committed), len(allRecords))
		}
		for i, c := range committed {
			if c.Header.Seq != allRecords[i].Header.Seq {
				t.Fatalf("copy records for cut %d fact[%d] seq = %d, want %d", snap.CutSeq, i, c.Header.Seq, allRecords[i].Header.Seq)
			}
		}
		if err := verifyStore.SaveCheckpoint(ctx, scope, snap.CutSeq, snap.Payload); err != nil {
			t.Fatalf("save snapshot for cut %d: %v", snap.CutSeq, err)
		}
		verifyAlpha := newAnchorOrdinalConsumer("alpha", false)
		verifyBeta := newAnchorOrdinalConsumer("beta", false)
		verifier, err := checkpoint.NewConsumer(verifyStore, []plugin.StatefulConsumer{verifyAlpha, verifyBeta})
		if err != nil {
			t.Fatalf("NewConsumer(verifier): %v", err)
		}
		if err := verifier.RestoreScope(ctx, scope); err != nil {
			t.Fatalf("restore snapshot cut %d: %v", snap.CutSeq, err)
		}
		want := make([]int, totalWrites)
		for i := 0; i < totalWrites; i++ {
			want[i] = i + 1
		}
		if got := verifyAlpha.items(addr); !anchorSameInts(got, want) {
			t.Fatalf("cut %d alpha items = %v, want 1..%d", snap.CutSeq, got, totalWrites)
		}
		if got := verifyBeta.items(addr); !anchorSameInts(got, want) {
			t.Fatalf("cut %d beta items = %v, want 1..%d", snap.CutSeq, got, totalWrites)
		}
		_ = verifyStore.Close()
	}

	root := t.TempDir()
	store := openCheckpointTestStore(t, root, true)
	sleepAddr := event.Address{AgentID: "anchor", SessionID: "sleeping"}
	sleepScope, err := checkpoint.ScopeOfAddress(sleepAddr)
	if err != nil {
		t.Fatalf("ScopeOfAddress(sleeping) = %v", err)
	}
	liveAlpha := newAnchorOrdinalConsumer("alpha", false)
	liveBeta := newAnchorOrdinalConsumer("beta", false)
	live, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{liveAlpha, liveBeta})
	if err != nil {
		t.Fatalf("NewConsumer(live) = %v", err)
	}
	for ordinal := 1; ordinal <= 10; ordinal++ {
		if _, err := live.CommitFact(ctx, sleepScope, anchorOrdinalRecord(sleepScope, ordinal)); err != nil {
			t.Fatalf("CommitFact(%d) = %v", ordinal, err)
		}
		if ordinal == 5 {
			if _, err := live.CheckpointScope(ctx, sleepScope); err != nil {
				t.Fatalf("first CheckpointScope(sleeping) = %v", err)
			}
		}
	}
	latestCP, err := live.CheckpointScope(ctx, sleepScope)
	if err != nil {
		t.Fatalf("second CheckpointScope(sleeping) = %v", err)
	}
	if latestCP.CutSeq != 10 {
		t.Fatalf("latest checkpoint cut = %d, want 10", latestCP.CutSeq)
	}
	if cpFrames := checkpointRecordsOf(t, store, sleepScope); len(cpFrames) != 0 {
		t.Fatalf("sleeping chain has %d checkpoint frames, want 0", len(cpFrames))
	}
	if allSleep, scanErr := store.Scan(ctx, durable.ScanQuery{Scope: sleepScope}); scanErr != nil || len(allSleep) != 10 {
		t.Fatalf("sleeping chain frames = (%d, %v), want exactly 10 business frames", len(allSleep), scanErr)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close sleeping store = %v", err)
	}

	reopened := openCheckpointTestStore(t, root, false)
	defer func() { _ = reopened.Close() }()
	warmAlpha := newAnchorOrdinalConsumer("alpha", false)
	warmBeta := newAnchorOrdinalConsumer("beta", false)
	warm, err := checkpoint.NewConsumer(reopened, []plugin.StatefulConsumer{warmAlpha, warmBeta})
	if err != nil {
		t.Fatalf("NewConsumer(warm) = %v", err)
	}
	if err := warm.RestoreScope(ctx, sleepScope); err != nil {
		t.Fatalf("warm RestoreScope(sleeping) = %v", err)
	}
	wantTen := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if got := warmAlpha.items(sleepAddr); !anchorSameInts(got, wantTen) {
		t.Fatalf("warm alpha items = %v, want %v", got, wantTen)
	}
	if got := warmBeta.items(sleepAddr); !anchorSameInts(got, wantTen) {
		t.Fatalf("warm beta items = %v, want %v", got, wantTen)
	}
	verifyUnconfirmedScopeCheckpointCut(t, ctx)
}

// TestCheckpointRestoreRefusesCorruptEnvelopeWithoutFullBodyRead verifies bad snapshots replay from Seq 1 and refused writes preserve valid snapshots.
func TestCheckpointRestoreRefusesCorruptEnvelopeWithoutFullBodyRead(t *testing.T) {
	ctx := context.Background()

	base := ledger.NewMemoryFactStore()
	defer func() { _ = base.Close() }()
	writer := &testFactWriter{t: t, ctx: ctx, store: base}
	type corruptCase struct {
		session string
		cutSeq  int64
		payload []byte
	}
	cases := []corruptCase{
		{
			session: "anchor-envelope",
			cutSeq:  1,
			payload: []byte("{not-json"),
		},
		{
			session: "anchor-slice",
			cutSeq:  1,
			payload: []byte(`{"version":1,"cut_seq":1,"cut_event_id":"anchor-slice-b-1","slices":{"anchor-consumer":{"broken"}}}`),
		},
		{
			session: "anchor-empty-slice",
			cutSeq:  1,
			payload: []byte(`{"version":1,"cut_seq":1,"cut_event_id":"anchor-empty-slice-b-1","slices":{"anchor-consumer":null}}`),
		},
		{
			session: "anchor-future-cut",
			cutSeq:  999,
			payload: []byte(`{"version":1,"cut_seq":999,"cut_event_id":"anchor-future-cut-b-999","slices":{"anchor-consumer":["anchor-future-cut-b-1"]}}`),
		},
	}
	for _, item := range cases {
		addr := event.Address{AgentID: "anchor", SessionID: event.SessionID(item.session)}
		scope, err := checkpoint.ScopeOfAddress(addr)
		if err != nil {
			t.Fatalf("%s: ScopeOfAddress = %v", item.session, err)
		}
		first := writer.append(scope, event.EventID(item.session+"-b-1"), anchorOrdinalType, "1")
		second := writer.append(scope, event.EventID(item.session+"-b-2"), anchorOrdinalType, "2")
		if err := base.SaveCheckpoint(ctx, scope, item.cutSeq, item.payload); err != nil {
			t.Fatalf("%s: SaveCheckpoint = %v", item.session, err)
		}
		consumer := newMatrixConsumer("anchor-consumer")
		consumer.seed(addr, "stale")
		coordinator, err := checkpoint.NewConsumer(base, []plugin.StatefulConsumer{consumer})
		if err != nil {
			t.Fatalf("%s: NewConsumer = %v", item.session, err)
		}
		if err := coordinator.RestoreScope(ctx, scope); err != nil {
			t.Fatalf("%s: RestoreScope = %v, want nil via full replay", item.session, err)
		}
		if resetPayload, ok := consumer.restoredPayload(addr); !ok || resetPayload != "{}" {
			t.Fatalf("%s: reset payload = (%q, %v), want {}", item.session, resetPayload, ok)
		}
		want := []event.EventID{first.Header.ID, second.Header.ID}
		if got := consumer.state(addr); !sameIDs(got, want) {
			t.Fatalf("%s: restored state = %v, want %v", item.session, idStrings(got), idStrings(want))
		}
	}

	writeStore := ledger.NewMemoryFactStore()
	defer func() { _ = writeStore.Close() }()
	writeScope, err := checkpoint.ScopeOfAddress(event.Address{AgentID: "anchor", SessionID: "snapshot-atomic"})
	if err != nil {
		t.Fatalf("ScopeOfAddress(snapshot-atomic) = %v", err)
	}
	firstConsumer := newAnchorStubConsumer("first", []byte(`{"ok":true}`))
	secondConsumer := newAnchorStubConsumer("second", []byte(`{"ok":true}`))
	snapshotCoordinator, err := checkpoint.NewConsumer(writeStore, []plugin.StatefulConsumer{firstConsumer, secondConsumer})
	if err != nil {
		t.Fatalf("NewConsumer(snapshot-atomic) = %v", err)
	}
	validCheckpoint, err := snapshotCoordinator.CheckpointScope(ctx, writeScope)
	if err != nil {
		t.Fatalf("baseline CheckpointScope = %v", err)
	}
	snapshotErr := errors.New("anchor snapshot failure")
	refusals := []struct {
		name        string
		first       []byte
		firstErr    error
		second      []byte
		secondErr   error
		target      error
		wantMention string
	}{
		{
			name:        "second consumer snapshot error",
			first:       []byte(`{"ok":true}`),
			secondErr:   snapshotErr,
			target:      snapshotErr,
			wantMention: "second",
		},
		{
			name:        "second consumer nil payload",
			first:       []byte(`{"ok":true}`),
			second:      nil,
			target:      checkpoint.ErrEmptySlicePayload,
			wantMention: "second",
		},
		{
			name:   "second consumer empty payload",
			first:  []byte(`{"ok":true}`),
			second: []byte{},
			target: checkpoint.ErrEmptySlicePayload,
		},
		{
			name:   "second consumer invalid json",
			first:  []byte(`{"ok":true}`),
			second: []byte("{broken"),
			target: checkpoint.ErrCorruptSlice,
		},
		{
			name:   "first consumer invalid json",
			first:  []byte("{broken"),
			second: []byte(`{"ok":true}`),
			target: checkpoint.ErrCorruptSlice,
		},
	}
	for _, item := range refusals {
		firstConsumer.setSnapshot(item.first, item.firstErr)
		secondConsumer.setSnapshot(item.second, item.secondErr)
		snap, err := snapshotCoordinator.CheckpointScope(ctx, writeScope)
		if !errors.Is(err, item.target) {
			t.Fatalf("%s: CheckpointScope = %v, want %v", item.name, err, item.target)
		}
		if item.wantMention != "" && !strings.Contains(err.Error(), item.wantMention) {
			t.Fatalf("%s: CheckpointScope error = %v, want mention %q", item.name, err, item.wantMention)
		}
		if len(snap.Payload) != 0 {
			t.Fatalf("%s: refused CheckpointScope answered payload %s", item.name, snap.Payload)
		}
		stored, found, loadErr := writeStore.LoadCheckpoint(ctx, writeScope)
		if loadErr != nil || !found || stored.CutSeq != validCheckpoint.CutSeq || string(stored.Payload) != string(validCheckpoint.Payload) {
			t.Fatalf("%s: stored checkpoint changed after refusal: (%+v, found=%v, err=%v)", item.name, stored, found, loadErr)
		}
	}
}
