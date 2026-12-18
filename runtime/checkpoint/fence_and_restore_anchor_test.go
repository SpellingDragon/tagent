package checkpoint_test

import (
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

const (
	anchorOrdinalType  = "checkpoint.anchor.ordinal"
	anchorBusinessType = "checkpoint.anchor.business"
)

// anchorOrdinalConsumer folds integer ordinal facts per session scope for
// checkpoint cut verification.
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

// anchorCountingStore wraps one FactStore, recording scans, identity reads and
// full-scan body reads.
type anchorCountingStore struct {
	durable.FactStore
	mu             sync.Mutex
	scans          []durable.ScanQuery
	gets           []event.EventID
	fullScanBodies int
}

// Scan records the query and counts body-bearing records from a non-header scan.
func (s *anchorCountingStore) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	records, err := s.FactStore.Scan(ctx, query)
	s.mu.Lock()
	s.scans = append(s.scans, query)
	if !query.HeadersOnly {
		for _, record := range records {
			if record.Body != nil {
				s.fullScanBodies++
			}
		}
	}
	s.mu.Unlock()
	return records, err
}

// Get records one identity read.
func (s *anchorCountingStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	record, found, err := s.FactStore.Get(ctx, scope, id)
	s.mu.Lock()
	s.gets = append(s.gets, id)
	s.mu.Unlock()
	return record, found, err
}

// reset clears recorded observations.
func (s *anchorCountingStore) reset() {
	s.mu.Lock()
	s.scans = nil
	s.gets = nil
	s.fullScanBodies = 0
	s.mu.Unlock()
}

// snapshot answers copies of the recorded observations.
func (s *anchorCountingStore) snapshot() ([]durable.ScanQuery, []event.EventID, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]durable.ScanQuery(nil), s.scans...),
		append([]event.EventID(nil), s.gets...),
		s.fullScanBodies
}

// anchorStubConsumer answers a scripted snapshot payload.
type anchorStubConsumer struct {
	name     string
	mu       sync.Mutex
	snapshot []byte
	err      error
}

// newAnchorStubConsumer constructs a scripted snapshot consumer.
func newAnchorStubConsumer(name string, snapshot []byte) *anchorStubConsumer {
	return &anchorStubConsumer{name: name, snapshot: append([]byte(nil), snapshot...)}
}

// Name reports the consumer registration name.
func (c *anchorStubConsumer) Name() string { return c.name }

// Apply ignores business facts.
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
	return append([]byte(nil), c.snapshot...), nil
}

// Restore ignores restored payloads.
func (c *anchorStubConsumer) Restore(context.Context, event.Address, []byte) error {
	return nil
}

// setSnapshot configures the next snapshot answer.
func (c *anchorStubConsumer) setSnapshot(snapshot []byte, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snapshot = append([]byte(nil), snapshot...)
	c.err = err
}

// anchorSameInts reports whether two ordinal slices carry the same elements.
func anchorSameInts(got, want []int) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// verifyUnconfirmedScopeCheckpointCut proves a checkpoint for a scope with no
// confirmed consumer watermark keeps cut zero and restores every business fact.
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
	coordinator := checkpoint.NewConsumer(store)
	if err := coordinator.Register(alpha); err != nil {
		t.Fatalf("Register(alpha) = %v", err)
	}

	seedA := anchorOrdinalRecord(scopeA, 1)
	if err := store.Append(ctx, seedA); err != nil {
		t.Fatalf("append session A fact: %v", err)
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
	if err := store.Append(ctx, factB); err != nil {
		t.Fatalf("append session B fact: %v", err)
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
	cpRecord, err := coordinator.CheckpointScope(ctx, scopeB)
	if err != nil {
		t.Fatalf("CheckpointScope(unconfirmed-b) = %v", err)
	}
	var envelope struct {
		CutSeq     int64                      `json:"cut_seq"`
		CutEventID event.EventID              `json:"cut_event_id"`
		Slices     map[string]json.RawMessage `json:"slices"`
	}
	if err := json.Unmarshal(cpRecord.Body, &envelope); err != nil {
		t.Fatalf("decode session B checkpoint body: %v", err)
	}
	if envelope.CutSeq != 0 || envelope.CutEventID != "" {
		t.Fatalf("session B checkpoint cut = (%d, %q), want (0, %q)", envelope.CutSeq, envelope.CutEventID, "")
	}
	if _, ok := envelope.Slices["alpha"]; !ok {
		t.Fatalf("session B checkpoint misses alpha slice: %s", cpRecord.Body)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close session B write store: %v", err)
	}

	reopened := openCheckpointTestStore(t, root, false)
	defer func() { _ = reopened.Close() }()
	replayed := newAnchorOrdinalConsumer("alpha", false)
	loader := checkpoint.NewConsumer(reopened)
	if err := loader.Register(replayed); err != nil {
		t.Fatalf("loader Register(alpha) = %v", err)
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

// TestCheckpointAtomicCutUnderConcurrentApplyAndHeaderFirstRestore verifies atomic checkpoint cuts under concurrency and header-first cold restore.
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
	coordinator := checkpoint.NewConsumer(concurrentStore)
	for _, consumer := range []plugin.StatefulConsumer{alpha, beta} {
		if err := coordinator.Register(consumer); err != nil {
			t.Fatalf("Register(%s) = %v", consumer.Name(), err)
		}
	}

	const totalWrites = 60
	const totalCheckpoints = 30
	var checkpointMu sync.Mutex
	var checkpointSeqs []int64
	var wg sync.WaitGroup
	startGate := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-startGate
		for ordinal := 1; ordinal <= totalWrites; ordinal++ {
			rec := anchorOrdinalRecord(scope, ordinal)
			if err := concurrentStore.Append(ctx, rec); err != nil {
				t.Errorf("concurrent Append(%d) failed: %v", ordinal, err)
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
		for snap := 0; snap < totalCheckpoints; snap++ {
			cpRec, err := coordinator.CheckpointScope(ctx, scope)
			if err != nil {
				t.Errorf("concurrent CheckpointScope(%d) failed: %v", snap, err)
				return
			}
			if cpRec.Header.Seq > 0 {
				checkpointMu.Lock()
				checkpointSeqs = append(checkpointSeqs, cpRec.Header.Seq)
				checkpointMu.Unlock()
			}
			runtime.Gosched()
		}
	}()
	close(startGate)
	wg.Wait()

	allRecords, err := concurrentStore.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil {
		t.Fatalf("Scan(concurrent) = %v", err)
	}
	sort.Slice(allRecords, func(i, j int) bool {
		if allRecords[i].Header.Seq != allRecords[j].Header.Seq {
			return allRecords[i].Header.Seq < allRecords[j].Header.Seq
		}
		return allRecords[i].Header.ID < allRecords[j].Header.ID
	})
	verifyPrefix := func(maxSeq int64) error {
		prefixStore := ledger.NewMemoryFactStore()
		defer func() { _ = prefixStore.Close() }()
		var prefix []durable.FactRecord
		wantCount := 0
		var lastBusiness durable.FactHeader
		for _, rec := range allRecords {
			if rec.Header.Seq > maxSeq {
				break
			}
			prefix = append(prefix, rec)
			if rec.Header.Type == anchorOrdinalType {
				wantCount++
				lastBusiness = rec.Header
			}
		}
		if len(prefix) > 0 {
			if err := prefixStore.Append(ctx, prefix...); err != nil {
				return fmt.Errorf("append prefix up to seq %d: %w", maxSeq, err)
			}
		}
		verifyAlpha := newAnchorOrdinalConsumer("alpha", false)
		verifyBeta := newAnchorOrdinalConsumer("beta", false)
		verifier := checkpoint.NewConsumer(prefixStore)
		for _, consumer := range []plugin.StatefulConsumer{verifyAlpha, verifyBeta} {
			if err := verifier.Register(consumer); err != nil {
				return err
			}
		}
		if err := verifier.RestoreScope(ctx, scope); err != nil {
			return fmt.Errorf("restore prefix up to seq %d: %w", maxSeq, err)
		}
		gotAlpha := verifyAlpha.items(addr)
		gotBeta := verifyBeta.items(addr)
		want := make([]int, wantCount)
		for i := 0; i < wantCount; i++ {
			want[i] = i + 1
		}
		if !anchorSameInts(gotAlpha, gotBeta) {
			return fmt.Errorf("at seq %d consumer skew: alpha=%v beta=%v", maxSeq, gotAlpha, gotBeta)
		}
		if !anchorSameInts(gotAlpha, want) {
			return fmt.Errorf("at seq %d restored items=%v, want 1..%d", maxSeq, gotAlpha, wantCount)
		}
		wantMark := checkpoint.WaterMark{Seq: lastBusiness.Seq, EventID: lastBusiness.ID}
		for _, name := range []string{"alpha", "beta"} {
			mark, ok := verifier.Watermark(name, scope)
			if !ok || mark != wantMark {
				return fmt.Errorf("at seq %d watermark(%q) = (%+v, %v), want %+v", maxSeq, name, mark, ok, wantMark)
			}
		}
		return nil
	}
	cutsToCheck := append([]int64(nil), checkpointSeqs...)
	if len(allRecords) > 0 {
		cutsToCheck = append(cutsToCheck, allRecords[len(allRecords)-1].Header.Seq)
	}
	if len(cutsToCheck) == 0 {
		t.Fatalf("concurrent run recorded no checkpoint cuts")
	}
	for _, seq := range cutsToCheck {
		if err := verifyPrefix(seq); err != nil {
			t.Fatalf("atomic cut verification failed: %v", err)
		}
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
	live := checkpoint.NewConsumer(store)
	for _, consumer := range []plugin.StatefulConsumer{liveAlpha, liveBeta} {
		if err := live.Register(consumer); err != nil {
			t.Fatalf("live Register(%s) = %v", consumer.Name(), err)
		}
	}
	appendAndApply := func(ordinal int) durable.FactRecord {
		t.Helper()
		rec := anchorOrdinalRecord(sleepScope, ordinal)
		if err := store.Append(ctx, rec); err != nil {
			t.Fatalf("append ordinal %d: %v", ordinal, err)
		}
		stored, ok, err := store.Get(ctx, sleepScope, rec.Header.ID)
		if err != nil || !ok {
			t.Fatalf("read ordinal %d = (%v, %v)", ordinal, ok, err)
		}
		if err := live.ApplyFact(ctx, sleepScope, checkpoint.CommittedFactOf(stored)); err != nil {
			t.Fatalf("apply ordinal %d: %v", ordinal, err)
		}
		return stored
	}
	for ordinal := 1; ordinal <= 5; ordinal++ {
		appendAndApply(ordinal)
	}
	if _, err := live.CheckpointScope(ctx, sleepScope); err != nil {
		t.Fatalf("first CheckpointScope(sleeping) = %v", err)
	}
	for ordinal := 6; ordinal <= 10; ordinal++ {
		appendAndApply(ordinal)
	}
	latestCP, err := live.CheckpointScope(ctx, sleepScope)
	if err != nil {
		t.Fatalf("second CheckpointScope(sleeping) = %v", err)
	}
	allSleep, err := store.Scan(ctx, durable.ScanQuery{Scope: sleepScope})
	if err != nil {
		t.Fatalf("Scan(sleeping) = %v", err)
	}
	historicalBusiness := map[event.EventID]bool{}
	checkpointCount := 0
	for _, rec := range allSleep {
		if rec.Header.Type == event.TypeCheckpoint {
			checkpointCount++
			continue
		}
		historicalBusiness[rec.Header.ID] = true
	}
	if checkpointCount != 2 {
		t.Fatalf("sleeping checkpoint count = %d, want 2", checkpointCount)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close storing store = %v", err)
	}

	checkOrdinalState := func(label string, alpha, beta *anchorOrdinalConsumer, count int) {
		t.Helper()
		want := make([]int, count)
		for i := 0; i < count; i++ {
			want[i] = i + 1
		}
		if got := alpha.items(sleepAddr); !anchorSameInts(got, want) {
			t.Fatalf("%s alpha state = %v, want %v", label, got, want)
		}
		if got := beta.items(sleepAddr); !anchorSameInts(got, want) {
			t.Fatalf("%s beta state = %v, want %v", label, got, want)
		}
	}

	coldBase := openCheckpointTestStore(t, root, false)
	coldStore := &anchorCountingStore{FactStore: coldBase}
	coldAlpha := newAnchorOrdinalConsumer("alpha", false)
	coldBeta := newAnchorOrdinalConsumer("beta", false)
	cold := checkpoint.NewConsumer(coldStore)
	for _, consumer := range []plugin.StatefulConsumer{coldAlpha, coldBeta} {
		if err := cold.Register(consumer); err != nil {
			t.Fatalf("cold Register(%s) = %v", consumer.Name(), err)
		}
	}
	coldStore.reset()
	if err := cold.RestoreScope(ctx, sleepScope); err != nil {
		t.Fatalf("cold RestoreScope(sleeping) = %v", err)
	}
	checkOrdinalState("cold", coldAlpha, coldBeta, 10)
	coldScans, coldGets, coldFullBodies := coldStore.snapshot()
	if len(coldScans) != 1 || !coldScans[0].HeadersOnly || coldScans[0].Scope != sleepScope {
		t.Fatalf("cold RestoreScope scans = %+v, want one HeadersOnly scan of %s", coldScans, sleepScope)
	}
	if coldFullBodies != 0 {
		t.Fatalf("cold RestoreScope read %d business bodies through a full scan, want 0", coldFullBodies)
	}
	if len(coldGets) != 1 || coldGets[0] != latestCP.Header.ID {
		t.Fatalf("cold RestoreScope identity reads = %v, want only newest checkpoint %q", coldGets, latestCP.Header.ID)
	}
	for _, id := range coldGets {
		if historicalBusiness[id] {
			t.Fatalf("cold RestoreScope read historical business frame %q", id)
		}
	}
	for _, name := range []string{"alpha", "beta"} {
		mark, ok := cold.Watermark(name, sleepScope)
		if !ok || mark.Seq != 11 || mark.EventID != "anchor-ord-10" {
			t.Fatalf("cold watermark(%q) = (%+v, %v), want Seq=11 EventID=anchor-ord-10", name, mark, ok)
		}
	}
	if err := coldBase.Close(); err != nil {
		t.Fatalf("close cold read store = %v", err)
	}

	tailStore := openCheckpointTestStore(t, root, true)
	for ordinal := 11; ordinal <= 12; ordinal++ {
		if err := tailStore.Append(ctx, anchorOrdinalRecord(sleepScope, ordinal)); err != nil {
			t.Fatalf("append tail ordinal %d: %v", ordinal, err)
		}
	}
	if err := tailStore.Close(); err != nil {
		t.Fatalf("close tail write store = %v", err)
	}
	warmBase := openCheckpointTestStore(t, root, false)
	defer func() { _ = warmBase.Close() }()
	warmStore := &anchorCountingStore{FactStore: warmBase}
	warmAlpha := newAnchorOrdinalConsumer("alpha", false)
	warmBeta := newAnchorOrdinalConsumer("beta", false)
	warm := checkpoint.NewConsumer(warmStore)
	for _, consumer := range []plugin.StatefulConsumer{warmAlpha, warmBeta} {
		if err := warm.Register(consumer); err != nil {
			t.Fatalf("warm Register(%s) = %v", consumer.Name(), err)
		}
	}
	if err := warm.RestoreScope(ctx, sleepScope); err != nil {
		t.Fatalf("warm RestoreScope(sleeping) = %v", err)
	}
	checkOrdinalState("warm", warmAlpha, warmBeta, 12)
	warmScans, warmGets, warmFullBodies := warmStore.snapshot()
	if len(warmScans) != 1 || !warmScans[0].HeadersOnly || warmScans[0].Scope != sleepScope {
		t.Fatalf("warm RestoreScope scans = %+v, want one HeadersOnly scan of %s", warmScans, sleepScope)
	}
	if warmFullBodies != 0 {
		t.Fatalf("warm RestoreScope read %d business bodies through a full scan, want 0", warmFullBodies)
	}
	wantGets := []event.EventID{latestCP.Header.ID, "anchor-ord-11", "anchor-ord-12"}
	if !reflect.DeepEqual(warmGets, wantGets) {
		t.Fatalf("warm RestoreScope identity reads = %v, want %v", warmGets, wantGets)
	}
	for _, id := range warmGets {
		if historicalBusiness[id] {
			t.Fatalf("warm RestoreScope read historical business frame %q", id)
		}
	}
	verifyUnconfirmedScopeCheckpointCut(t, ctx)
}

// TestCheckpointRestoreRefusesCorruptEnvelopeWithoutFullBodyRead verifies corrupt checkpoints fail before business body reads and snapshot refusals stay atomic.
func TestCheckpointRestoreRefusesCorruptEnvelopeWithoutFullBodyRead(t *testing.T) {
	ctx := context.Background()

	base := ledger.NewMemoryFactStore()
	defer func() { _ = base.Close() }()
	writer := &testFactWriter{t: t, ctx: ctx, store: base}
	type corruptCase struct {
		session string
		body    []byte
		target  error
		mention string
	}
	cases := []corruptCase{
		{
			session: "anchor-envelope",
			body:    []byte("{not-json"),
			target:  checkpoint.ErrCorruptCheckpoint,
		},
		{
			session: "anchor-slice",
			body:    []byte(`{"version":1,"cut_seq":1,"cut_event_id":"anchor-slice-b-1","slices":{"anchor-consumer":{"broken"}}}`),
			target:  checkpoint.ErrCorruptSlice,
			mention: "anchor-consumer",
		},
		{
			session: "anchor-empty",
			body:    []byte(`{"version":1,"cut_seq":1,"cut_event_id":"anchor-empty-b-1","slices":{"anchor-consumer":null}}`),
			target:  checkpoint.ErrEmptySlicePayload,
			mention: "anchor-consumer",
		},
	}
	type corruptScope struct {
		addr        event.Address
		scope       durable.Scope
		businessIDs []event.EventID
		cpID        event.EventID
		corruptCase corruptCase
	}
	prepared := make([]corruptScope, 0, len(cases))
	for _, item := range cases {
		addr := event.Address{AgentID: "anchor", SessionID: event.SessionID(item.session)}
		scope, err := checkpoint.ScopeOfAddress(addr)
		if err != nil {
			t.Fatalf("ScopeOfAddress(%s) = %v", item.session, err)
		}
		var businessIDs []event.EventID
		for index := 1; index <= 2; index++ {
			id := event.EventID(fmt.Sprintf("%s-b-%d", item.session, index))
			record := writer.append(scope, id, anchorBusinessType, fmt.Sprintf(`{"n":%d}`, index))
			businessIDs = append(businessIDs, record.Header.ID)
		}
		cpID := event.EventID("anchor-corrupt-cp-" + item.session)
		writer.appendRaw(scope, cpID, event.TypeCheckpoint, item.body)
		prepared = append(prepared, corruptScope{
			addr:        addr,
			scope:       scope,
			businessIDs: businessIDs,
			cpID:        cpID,
			corruptCase: item,
		})
	}

	counted := &anchorCountingStore{FactStore: base}
	loaderConsumer := newAnchorOrdinalConsumer("anchor-consumer", false)
	loader := checkpoint.NewConsumer(counted)
	if err := loader.Register(loaderConsumer); err != nil {
		t.Fatalf("loader.Register(anchor-consumer) = %v", err)
	}
	for _, item := range prepared {
		counted.reset()
		err := loader.RestoreScope(ctx, item.scope)
		if !errors.Is(err, item.corruptCase.target) {
			t.Fatalf("RestoreScope(%s) = %v, want %v", item.corruptCase.session, err, item.corruptCase.target)
		}
		if item.corruptCase.mention != "" && !strings.Contains(err.Error(), item.corruptCase.mention) {
			t.Fatalf("RestoreScope(%s) error = %v, want mention %q", item.corruptCase.session, err, item.corruptCase.mention)
		}
		scans, gets, fullBodies := counted.snapshot()
		if fullBodies != 0 {
			t.Fatalf("RestoreScope(%s) read %d business bodies through a full scan, want 0", item.corruptCase.session, fullBodies)
		}
		if len(scans) != 1 || !scans[0].HeadersOnly || scans[0].Scope != item.scope {
			t.Fatalf("RestoreScope(%s) scans = %+v, want one HeadersOnly scan of %s", item.corruptCase.session, scans, item.scope)
		}
		if len(gets) != 1 || gets[0] != item.cpID {
			t.Fatalf("RestoreScope(%s) identity reads = %v, want only corrupt checkpoint %q", item.corruptCase.session, gets, item.cpID)
		}
		for _, id := range gets {
			for _, businessID := range item.businessIDs {
				if id == businessID {
					t.Fatalf("RestoreScope(%s) read business frame %q on corrupt checkpoint path", item.corruptCase.session, id)
				}
			}
		}
		if got := loaderConsumer.items(item.addr); len(got) != 0 {
			t.Fatalf("RestoreScope(%s) polluted consumer state: %v", item.corruptCase.session, got)
		}
		if mark, ok := loader.Watermark("anchor-consumer", item.scope); ok {
			t.Fatalf("RestoreScope(%s) recorded watermark %+v on corrupt checkpoint path", item.corruptCase.session, mark)
		}
	}

	writeStore := ledger.NewMemoryFactStore()
	defer func() { _ = writeStore.Close() }()
	writeAddr := event.Address{AgentID: "anchor", SessionID: "snapshot-refusal"}
	writeScope, err := checkpoint.ScopeOfAddress(writeAddr)
	if err != nil {
		t.Fatalf("ScopeOfAddress(snapshot-refusal) = %v", err)
	}
	firstConsumer := newAnchorStubConsumer("first-consumer", []byte(`{"ok":true}`))
	secondConsumer := newAnchorStubConsumer("second-consumer", []byte(`{"ok":true}`))
	snapshotCoordinator := checkpoint.NewConsumer(writeStore)
	for _, consumer := range []plugin.StatefulConsumer{firstConsumer, secondConsumer} {
		if err := snapshotCoordinator.Register(consumer); err != nil {
			t.Fatalf("Register(%s) = %v", consumer.Name(), err)
		}
	}
	validCheckpoint, err := snapshotCoordinator.CheckpointScope(ctx, writeScope)
	if err != nil {
		t.Fatalf("baseline CheckpointScope = %v", err)
	}
	countCheckpoints := func(label string) []durable.FactRecord {
		t.Helper()
		records, scanErr := writeStore.Scan(ctx, durable.ScanQuery{Scope: writeScope, Types: []string{event.TypeCheckpoint}})
		if scanErr != nil {
			t.Fatalf("%s: scan checkpoints: %v", label, scanErr)
		}
		return records
	}
	baseline := countCheckpoints("baseline")
	if len(baseline) != 1 || baseline[0].Header.ID != validCheckpoint.Header.ID {
		t.Fatalf("baseline checkpoint records = %+v, want only %q", baseline, validCheckpoint.Header.ID)
	}
	snapshotErr := errors.New("anchor snapshot failure")
	type refusalCase struct {
		name        string
		first       []byte
		firstErr    error
		second      []byte
		secondErr   error
		target      error
		wantMention string
	}
	refusals := []refusalCase{
		{
			name:        "snapshot error",
			first:       []byte(`{"ok":true}`),
			second:      nil,
			secondErr:   snapshotErr,
			target:      snapshotErr,
			wantMention: "second-consumer",
		},
		{
			name:   "nil snapshot",
			first:  []byte(`{"ok":true}`),
			second: nil,
			target: checkpoint.ErrEmptySlicePayload,
		},
		{
			name:   "empty snapshot",
			first:  []byte(`{"ok":true}`),
			second: []byte{},
			target: checkpoint.ErrEmptySlicePayload,
		},
		{
			name:   "null snapshot",
			first:  []byte(`{"ok":true}`),
			second: []byte("null"),
			target: checkpoint.ErrEmptySlicePayload,
		},
		{
			name:   "invalid json snapshot",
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
		record, err := snapshotCoordinator.CheckpointScope(ctx, writeScope)
		if !errors.Is(err, item.target) {
			t.Fatalf("%s: CheckpointScope = %v, want %v", item.name, err, item.target)
		}
		if item.wantMention != "" && !strings.Contains(err.Error(), item.wantMention) {
			t.Fatalf("%s: CheckpointScope error = %v, want mention %q", item.name, err, item.wantMention)
		}
		if record.Header.ID != "" {
			t.Fatalf("%s: refused CheckpointScope answered record %q", item.name, record.Header.ID)
		}
		records := countCheckpoints(item.name)
		if len(records) != 1 || records[0].Header.ID != validCheckpoint.Header.ID || string(records[0].Body) != string(validCheckpoint.Body) {
			t.Fatalf("%s: checkpoint records changed after refusal: %+v", item.name, records)
		}
	}
}
