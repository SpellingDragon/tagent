package search

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"trpc.group/trpc-go/trpc-agent-go/model"
)

// testEmbedder counts Embed calls per text and answers deterministic vectors.
type testEmbedder struct {
	mu            sync.Mutex
	index         **StoreIndex
	lockViolation bool
	calls         map[string]int
	vectors       map[string][]float32
	fail          map[string]bool
}

func newTestEmbedder() *testEmbedder {
	return &testEmbedder{
		calls:   map[string]int{},
		vectors: map[string][]float32{},
		fail:    map[string]bool{},
	}
}

func (e *testEmbedder) setVector(text string, vector []float32) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.vectors[text] = append([]float32(nil), vector...)
}

func (e *testEmbedder) setFail(text string, fail bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if fail {
		e.fail[text] = true
		return
	}
	delete(e.fail, text)
}

func (e *testEmbedder) count(text string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[text]
}

func (e *testEmbedder) sawLockViolation() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lockViolation
}

func (e *testEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	if e.index != nil && *e.index != nil {
		if !(*e.index).mu.TryLock() {
			e.mu.Lock()
			e.lockViolation = true
			e.mu.Unlock()
		} else {
			(*e.index).mu.Unlock()
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls[text]++
	if e.fail[text] {
		return nil, errors.New("candidate embed unavailable")
	}
	if vector, held := e.vectors[text]; held {
		return append([]float32(nil), vector...), nil
	}
	return []float32{1, float32(len([]rune(text))%13) * 0.01}, nil
}

func anchorEventRecord(t *testing.T, scope durable.Scope, key event.EventID, typ string, at time.Time, summary, content string) durable.FactRecord {
	t.Helper()
	addr, session := scope.Address()
	if !session {
		t.Fatalf("anchorEventRecord needs a session scope, got %s", scope)
	}
	ev := event.Event{
		Key:       key,
		Type:      typ,
		Timestamp: at,
		Meta:      map[string]string{event.MetaKeyEventSummary: summary},
		Message:   model.Message{Role: model.RoleAssistant, Content: content},
		Owner:     addr,
	}
	body, err := memory.BodyFromEvent(ev, "text/plain")
	if err != nil {
		t.Fatalf("derive event body of %s: %v", key, err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatalf("encode event body of %s: %v", key, err)
	}
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        key,
			Scope:     scope,
			Timestamp: at,
			Type:      typ,
			BodyLen:   int64(len(encoded)),
			Summary:   summary,
		},
		Body: encoded,
	}
}

func mustAppend(t *testing.T, store *ledger.MemoryFactStore, scope durable.Scope, records ...durable.FactRecord) {
	t.Helper()
	if _, err := store.AppendCommitted(context.Background(), scope, records...); err != nil {
		t.Fatalf("AppendCommitted(%s): %v", scope, err)
	}
}

// countingFactReader wraps a FactScanReader and records scan, point-read, and
// body-delivery counts while supporting record withdrawal.
type countingFactReader struct {
	inner      FactScanReader
	mu         sync.Mutex
	scans      int
	scanScopes map[string]int
	gets       int
	getScopes  map[durable.Scope]int
	bodyCounts map[event.EventID]int
	withheld   map[event.EventID]bool
}

func newCountingFactReader(store FactScanReader) *countingFactReader {
	return &countingFactReader{
		inner:      store,
		scanScopes: map[string]int{},
		getScopes:  map[durable.Scope]int{},
		bodyCounts: map[event.EventID]int{},
		withheld:   map[event.EventID]bool{},
	}
}

func (r *countingFactReader) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gets++
	r.getScopes[scope]++
	if r.withheld[id] {
		return durable.FactRecord{}, false, nil
	}
	record, held, err := r.inner.Get(ctx, scope, id)
	if err == nil && held && len(record.Body) > 0 {
		r.bodyCounts[id]++
	}
	return record, held, err
}

func (r *countingFactReader) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scans++
	r.scanScopes[query.Scope.String()]++
	records, err := r.inner.Scan(ctx, query)
	if err != nil {
		return nil, err
	}
	filtered := make([]durable.FactRecord, 0, len(records))
	for _, record := range records {
		if r.withheld[record.Header.ID] {
			continue
		}
		if len(record.Body) > 0 {
			r.bodyCounts[record.Header.ID]++
		}
		filtered = append(filtered, record)
	}
	return filtered, nil
}

func (r *countingFactReader) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	return r.inner.ListScopes(ctx)
}

func (r *countingFactReader) withdraw(id event.EventID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.withheld[id] = true
}

func (r *countingFactReader) snapshot() (scans, gets int, bodies map[event.EventID]int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bodies = make(map[event.EventID]int, len(r.bodyCounts))
	for key, count := range r.bodyCounts {
		bodies[key] = count
	}
	return r.scans, r.gets, bodies
}

func (r *countingFactReader) scanCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.scans
}

func (r *countingFactReader) getCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gets
}

func (r *countingFactReader) getCountOf(scope durable.Scope) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.getScopes[scope]
}

func (r *countingFactReader) bodyCount(id event.EventID) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodyCounts[id]
}

// scriptedFactReader holds mutable records for one scope to model digest changes.
type scriptedFactReader struct {
	mu      sync.Mutex
	scope   durable.Scope
	records map[event.EventID]durable.FactRecord
}

func newScriptedFactReader(scope durable.Scope) *scriptedFactReader {
	return &scriptedFactReader{scope: scope, records: map[event.EventID]durable.FactRecord{}}
}

func (r *scriptedFactReader) put(record durable.FactRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record.Header.Scope = r.scope
	record.Body = append([]byte(nil), record.Body...)
	r.records[record.Header.ID] = record
}

func (r *scriptedFactReader) Scan(_ context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if query.Scope != r.scope {
		return []durable.FactRecord{}, nil
	}
	typeSet := map[string]bool{}
	for _, typ := range query.Types {
		typeSet[typ] = true
	}
	records := make([]durable.FactRecord, 0, len(r.records))
	for _, record := range r.records {
		if len(typeSet) > 0 && !typeSet[record.Header.Type] {
			continue
		}
		if !query.Since.IsZero() && record.Header.Timestamp.Before(query.Since) {
			continue
		}
		if !query.Until.IsZero() && record.Header.Timestamp.After(query.Until) {
			continue
		}
		copied := durable.FactRecord{Header: record.Header, Body: append([]byte(nil), record.Body...)}
		if query.HeadersOnly {
			copied.Body = nil
		}
		records = append(records, copied)
	}
	sort.Slice(records, func(i, j int) bool {
		a, b := records[i].Header, records[j].Header
		if !a.Timestamp.Equal(b.Timestamp) {
			return a.Timestamp.Before(b.Timestamp)
		}
		return a.ID < b.ID
	})
	return records, nil
}

func (r *scriptedFactReader) Get(_ context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if scope != r.scope {
		return durable.FactRecord{}, false, nil
	}
	record, held := r.records[id]
	if !held {
		return durable.FactRecord{}, false, nil
	}
	return durable.FactRecord{Header: record.Header, Body: append([]byte(nil), record.Body...)}, true, nil
}

func (r *scriptedFactReader) ListScopes(_ context.Context) ([]durable.Scope, error) {
	return []durable.Scope{r.scope}, nil
}

type faultInjectingPointReader struct {
	inner     FactPointReader
	mu        sync.Mutex
	calls     map[durable.Scope]int
	idCalls   map[event.EventID]int
	errs      map[event.EventID]error
	overrides map[event.EventID]durable.FactRecord
}

func (f *faultInjectingPointReader) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	f.mu.Lock()
	f.calls[scope]++
	f.idCalls[id]++
	err := f.errs[id]
	override, hasOverride := f.overrides[id]
	f.mu.Unlock()
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	if hasOverride {
		return override, true, nil
	}
	return f.inner.Get(ctx, scope, id)
}

func (c *boundedVectorCache) size() int {
	return len(c.items)
}

func cachedVectorCount(index *StoreIndex) int {
	index.mu.Lock()
	defer index.mu.Unlock()
	if index.vectors == nil {
		return 0
	}
	return len(index.vectors.items)
}

func cachedKeysOf(index *StoreIndex) []event.EventID {
	index.mu.Lock()
	defer index.mu.Unlock()
	if index.vectors == nil {
		return nil
	}
	keys := make([]event.EventID, 0, len(index.vectors.items))
	for key := range index.vectors.items {
		keys = append(keys, key.id)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

func carriesHitKey(hits []IndexHit, key event.EventID) bool {
	for _, hit := range hits {
		if hit.EventID == key {
			return true
		}
	}
	return false
}

func hitKeysOf(hits []IndexHit) []event.EventID {
	out := make([]event.EventID, 0, len(hits))
	for _, hit := range hits {
		out = append(out, hit.EventID)
	}
	return out
}

func rankOf(refs []ledger.OriginalRef, ref ledger.OriginalRef) int {
	for i, candidate := range refs {
		if candidate == ref {
			return i
		}
	}
	return len(refs)
}

func newConfiguredStoreIndex(store FactScanReader, embedder memory.Embedder, fusion Fusion, window, cacheCap int) *StoreIndex {
	idx := NewStoreIndex(store, embedder, fusion)
	if window > 0 {
		idx.candidateWindow = window
	}
	if cacheCap >= 0 {
		idx.vectorCacheCap = cacheCap
		idx.vectors = newBoundedVectorCache(cacheCap)
	}
	return idx
}

// TestHydrateAuthorizedHitsDropsUnauthorizedCorruptAndMissing verifies hit hydration guards and fail-closed errors.
func TestHydrateAuthorizedHitsDropsUnauthorizedCorruptAndMissing(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	allowed := durable.Session(event.Address{AgentID: "agent-a", SessionID: "s1"})
	denied := durable.Session(event.Address{AgentID: "agent-b", SessionID: "s2"})
	base := time.UnixMilli(1000)

	validRec := anchorEventRecord(t, allowed, "evt-ok", event.TypeAgentOutput, base, "ok", "authorized body")
	corruptRec := anchorEventRecord(t, allowed, "evt-corrupt", event.TypeAgentOutput, base.Add(time.Millisecond), "bad", "corrupt body")
	mismatchRec := anchorEventRecord(t, allowed, "evt-mismatch", event.TypeAgentOutput, base.Add(2*time.Millisecond), "mismatch", "mismatch body")
	secretRec := anchorEventRecord(t, denied, "evt-secret", event.TypeAgentOutput, base.Add(3*time.Millisecond), "secret", "secret body")
	mustAppend(t, store, allowed, validRec, corruptRec, mismatchRec)
	mustAppend(t, store, denied, secretRec)

	wrongHeader := validRec
	wrongHeader.Header.Scope = denied
	reader := &faultInjectingPointReader{
		inner:   store,
		calls:   map[durable.Scope]int{},
		idCalls: map[event.EventID]int{},
		errs: map[event.EventID]error{
			"evt-corrupt": durable.ErrArchiveCorrupt,
		},
		overrides: map[event.EventID]durable.FactRecord{
			"evt-mismatch": wrongHeader,
		},
	}

	if _, _, err := HydrateAuthorizedHits(ctx, reader, []durable.Scope{allowed}, []IndexHit{
		{Scope: allowed, EventID: "evt-corrupt", Score: 0.90},
	}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("corrupt hit error = %v, want fail-closed durable.ErrArchiveCorrupt", err)
	}

	hits := []IndexHit{
		{Scope: denied, EventID: "evt-secret", Score: 0.99},
		{Scope: durable.Scope{}, EventID: "evt-zero-scope", Score: 0.95},
		{Scope: allowed, EventID: "", Score: 0.90},
		{Scope: allowed, EventID: "evt-ok", Score: 0.80},
		{Scope: allowed, EventID: "evt-ok", Score: 0.70},
		{Scope: allowed, EventID: "evt-missing", Score: 0.50},
		{Scope: allowed, EventID: "evt-mismatch", Score: 0.40},
	}

	hydrated, dropped, err := HydrateAuthorizedHits(ctx, reader, []durable.Scope{allowed}, hits)
	if err != nil {
		t.Fatalf("HydrateAuthorizedHits: %v", err)
	}
	if dropped != 5 {
		t.Fatalf("dropped = %d, want 5", dropped)
	}
	if len(hydrated) != 1 {
		t.Fatalf("hydrated len = %d, want 1", len(hydrated))
	}
	if hydrated[0].Scope != allowed || hydrated[0].Record.Header.ID != "evt-ok" || hydrated[0].Score != 0.80 {
		t.Fatalf("hydrated[0] = %+v, want allowed evt-ok with first score 0.80", hydrated[0])
	}
	if reader.calls[denied] != 0 {
		t.Fatalf("unauthorized scope Get calls = %d, want 0", reader.calls[denied])
	}
	if reader.idCalls["evt-ok"] != 1 {
		t.Fatalf("duplicate evt-ok Get calls = %d, want 1", reader.idCalls["evt-ok"])
	}

	zeroHydrated, zeroDropped, err := HydrateAuthorizedHits(ctx, reader, nil, []IndexHit{
		{Scope: allowed, EventID: "evt-ok", Score: 1.0},
	})
	if err != nil {
		t.Fatalf("empty authorized HydrateAuthorizedHits: %v", err)
	}
	if len(zeroHydrated) != 0 || zeroDropped != 1 {
		t.Fatalf("empty authorized = (%d, %d), want (0, 1)", len(zeroHydrated), zeroDropped)
	}
	if reader.idCalls["evt-ok"] != 1 {
		t.Fatalf("empty authorized triggered Get call, total = %d", reader.idCalls["evt-ok"])
	}

	if _, _, err := HydrateAuthorizedHits(ctx, nil, []durable.Scope{allowed}, hits); !errors.Is(err, ErrStoreUnwired) {
		t.Fatalf("nil reader error = %v, want ErrStoreUnwired", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := HydrateAuthorizedHits(canceled, reader, []durable.Scope{allowed}, hits); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx error = %v, want context.Canceled", err)
	}

	closedReader := &faultInjectingPointReader{
		inner:   store,
		calls:   map[durable.Scope]int{},
		idCalls: map[event.EventID]int{},
		errs:    map[event.EventID]error{"evt-ok": durable.ErrClosed},
	}
	if _, _, err := HydrateAuthorizedHits(ctx, closedReader, []durable.Scope{allowed}, []IndexHit{
		{Scope: allowed, EventID: "evt-ok", Score: 1.0},
	}); !errors.Is(err, durable.ErrClosed) {
		t.Fatalf("ErrClosed reader error = %v, want durable.ErrClosed", err)
	}
}

// TestStoreIndexIncrementalIndexAndAuthorizedNarrowing verifies Index warmup, bounded windows, default-deny authorization, and narrowing.
func TestStoreIndexIncrementalIndexAndAuthorizedNarrowing(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	allowed := durable.Session(event.Address{AgentID: "agent-a", SessionID: "s1"})
	denied := durable.Session(event.Address{AgentID: "agent-b", SessionID: "s2"})
	base := time.UnixMilli(1000)

	var records []durable.FactRecord
	for i := 0; i < 6; i++ {
		key := event.EventID(fmt.Sprintf("win-%02d", i))
		text := fmt.Sprintf("window topic %02d", i)
		records = append(records, anchorEventRecord(t, allowed, key, event.TypeAgentOutput, base.Add(time.Duration(i)*time.Millisecond), text, text))
	}
	secret := anchorEventRecord(t, denied, "secret-00", event.TypeAgentOutput, base.Add(10*time.Millisecond), "window topic secret", "window topic secret")
	mustAppend(t, store, allowed, records...)
	mustAppend(t, store, denied, secret)

	reader := newCountingFactReader(store)
	emb := newTestEmbedder()
	idx := newConfiguredStoreIndex(reader, emb, nil, 3, 8)
	defer func() { _ = idx.Close() }()

	if err := idx.Index(ctx, allowed, records[5]); err != nil {
		t.Fatalf("Index valid record: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for emb.count("window topic 05") < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if got := emb.count("window topic 05"); got != 1 {
		t.Fatalf("Index Embed calls for win-05 = %d, want 1", got)
	}
	nonEvent := durable.FactRecord{
		Header: durable.FactHeader{ID: "raw-1", Scope: allowed, Timestamp: base},
		Body:   []byte("not-json"),
	}
	if err := idx.Index(ctx, allowed, nonEvent); err != nil {
		t.Fatalf("Index non-event body returned error: %v", err)
	}
	if err := idx.Index(ctx, durable.Scope{}, records[0]); !errors.Is(err, durable.ErrScopeMissing) {
		t.Fatalf("Index invalid scope error = %v, want ErrScopeMissing", err)
	}
	if err := idx.Index(ctx, denied, records[0]); !errors.Is(err, durable.ErrScopeOwnerMismatch) {
		t.Fatalf("Index mismatched scope error = %v, want ErrScopeOwnerMismatch", err)
	}

	emptyHits, emptyCursor, err := idx.Search(ctx, nil, Query{Text: "window", Limit: 10})
	if err != nil || len(emptyHits) != 0 || emptyCursor != "" {
		t.Fatalf("empty authorized Search = (%v, %q, %v), want empty", emptyHits, emptyCursor, err)
	}
	if got := reader.scanCount(); got != 0 {
		t.Fatalf("empty authorized Search scanned %d times, want 0", got)
	}

	narrowHits, _, err := idx.Search(ctx, []durable.Scope{allowed}, Query{
		Text:   "window",
		Scopes: []durable.Scope{denied},
		Limit:  10,
	})
	if err != nil || len(narrowHits) != 0 {
		t.Fatalf("disjoint narrowing Search = (%v, %v), want empty", narrowHits, err)
	}
	if _, _, err := idx.Search(ctx, []durable.Scope{{}}, Query{Text: "window"}); !errors.Is(err, durable.ErrScopeMissing) {
		t.Fatalf("invalid authorized scope error = %v, want ErrScopeMissing", err)
	}

	hits, _, err := idx.Search(ctx, []durable.Scope{allowed}, Query{Text: "window", Strategy: StrategyHybrid, Limit: 10})
	if err != nil {
		t.Fatalf("bounded window Search: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("bounded window hits = %v, want 3 newest records", hitKeysOf(hits))
	}
	for _, want := range []event.EventID{"win-03", "win-04", "win-05"} {
		if !carriesHitKey(hits, want) {
			t.Fatalf("bounded window hits = %v, missing %s", hitKeysOf(hits), want)
		}
	}
	if carriesHitKey(hits, "win-00") || carriesHitKey(hits, "secret-00") {
		t.Fatalf("bounded window leaked old or unauthorized hit: %v", hitKeysOf(hits))
	}
	if got := emb.count("window topic 05"); got != 1 {
		t.Fatalf("pre-warmed win-05 Embed calls after Search = %d, want 1", got)
	}
}

// TestStoreIndexBoundedCandidateWindowAndDerivedBounds pins derived leg bounds, canonical RRF constant, and single-scan execution.
func TestStoreIndexBoundedCandidateWindowAndDerivedBounds(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-tune", SessionID: "session-tune"})
	records := make([]durable.FactRecord, 0, 25)
	base := time.UnixMilli(1000)
	for i := 0; i < 25; i++ {
		key := event.EventID(fmt.Sprintf("evt-tune-%02d", i))
		records = append(records, anchorEventRecord(t, scope, key, event.TypeAgentOutput, base.Add(time.Duration(i)*time.Millisecond), "x item", "x item"))
	}
	mustAppend(t, store, scope, records...)
	reader := newCountingFactReader(store)
	emb := newTestEmbedder()
	idx := NewStoreIndex(reader, emb, nil)

	if idx.keywordTopK != DefaultLimit || idx.vectorTopK != DefaultLimit {
		t.Fatalf("leg bounds = keyword %d vector %d, want %d on both", idx.keywordTopK, idx.vectorTopK, DefaultLimit)
	}
	if _, held := reflect.TypeOf(idx).MethodByName("SetRetrievalTuning"); held {
		t.Fatal("StoreIndex exposes SetRetrievalTuning, want derived mechanism bounds")
	}
	rrf, fusionHeld := idx.fusion.(RRFFusion)
	if !fusionHeld || rrf.K != RRFRankConstant {
		t.Fatalf("fusion = %#v, want RRFFusion with K=%d", idx.fusion, RRFRankConstant)
	}
	hybridHits, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "x", Limit: 25})
	if err != nil {
		t.Fatalf("hybrid Search: %v", err)
	}
	if got := reader.scanCount(); got != 1 {
		t.Fatalf("hybrid Scan count = %d, want 1", got)
	}
	if len(hybridHits) != 25 {
		t.Fatalf("hybrid hits = %d, want 25", len(hybridHits))
	}
	queryEmbeds := emb.count("x")
	if queryEmbeds != 1 {
		t.Fatalf("query Embed calls = %d, want 1", queryEmbeds)
	}
	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "x", Strategy: StrategyKeywordOnly, Limit: 5}); err != nil {
		t.Fatalf("keyword-only Search: %v", err)
	}
	if got := emb.count("x"); got != queryEmbeds {
		t.Fatalf("keyword-only Search embedded query: %d -> %d", queryEmbeds, got)
	}
	if got := reader.scanCount(); got != 2 {
		t.Fatalf("Scan count after keyword-only Search = %d, want 2", got)
	}
}

// TestReciprocalRankUsesTheDeclaredConstant pins the rank constant behavior.
func TestReciprocalRankUsesTheDeclaredConstant(t *testing.T) {
	vector := make([]ledger.OriginalRef, 0, 10)
	for i := 0; i < 10; i++ {
		vector = append(vector, ledger.OriginalRef{Key: event.EventID(fmt.Sprintf("v%d", i))})
	}
	both := ledger.OriginalRef{Key: "both"}
	vector[9] = both
	keyword := []ledger.OriginalRef{{Key: "top"}}
	for i := 0; i < 8; i++ {
		keyword = append(keyword, ledger.OriginalRef{Key: event.EventID(fmt.Sprintf("k%d", i))})
	}
	keyword = append(keyword, both)

	canonical := reciprocalRank(vector, keyword, RRFRankConstant)
	small := reciprocalRank(vector, keyword, 1)
	top := ledger.OriginalRef{Key: "top"}
	if rankOf(canonical.Refs, both) >= rankOf(canonical.Refs, top) {
		t.Fatalf("canonical fusion ranked %q at %d and %q at %d, want both ahead",
			both.Key, rankOf(canonical.Refs, both), top.Key, rankOf(canonical.Refs, top))
	}
	if rankOf(small.Refs, both) <= rankOf(small.Refs, top) {
		t.Fatalf("rank constant 1 ranked %q at %d and %q at %d, want top ahead",
			both.Key, rankOf(small.Refs, both), top.Key, rankOf(small.Refs, top))
	}
}

// TestVectorCandidateCompleteness verifies synonym recall and empty-text refusal.
func TestVectorCandidateCompleteness(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-c", SessionID: "session-c"})
	base := time.UnixMilli(100)
	records := []durable.FactRecord{
		anchorEventRecord(t, scope, "new-no-vector", event.TypeAgentOutput, base.Add(3*time.Millisecond), "new", "another unrelated entry"),
		anchorEventRecord(t, scope, "new-unrelated", event.TypeAgentOutput, base.Add(2*time.Millisecond), "new", "unrelated entry"),
		anchorEventRecord(t, scope, "old-relevant", event.TypeAgentOutput, base.Add(time.Millisecond), "old", "deployment rollback"),
	}
	mustAppend(t, store, scope, records...)
	emb := newTestEmbedder()
	emb.setVector("rollout reverted", []float32{1, 0})
	emb.setVector("deployment rollback", []float32{1, 0})
	emb.setVector("unrelated entry", []float32{0, 1})
	emb.setVector("another unrelated entry", []float32{0, 1})
	reader := newCountingFactReader(store)
	idx := NewStoreIndex(reader, emb, nil)

	hits, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "rollout reverted", Limit: 10})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if !carriesHitKey(hits, "old-relevant") {
		t.Fatalf("hits = %v, want old-relevant recalled", hitKeysOf(hits))
	}
	scansBefore := reader.scanCount()
	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{}); !errors.Is(err, ErrQueryTextMissing) {
		t.Fatalf("empty text error = %v, want ErrQueryTextMissing", err)
	}
	if reader.scanCount() != scansBefore {
		t.Fatal("empty text query scanned the store")
	}
}

// TestStoreIndexCapacityConfigAndFailureIsolation checks fixed-cap caching, zero-cap disabling, and embed failure isolation.
func TestStoreIndexCapacityConfigAndFailureIsolation(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-cap", SessionID: "session-cap"})
	base := time.UnixMilli(100)
	records := []durable.FactRecord{
		anchorEventRecord(t, scope, "e1", event.TypeAgentOutput, base, "topic alpha", "topic alpha"),
		anchorEventRecord(t, scope, "e2", event.TypeAgentOutput, base.Add(100*time.Millisecond), "topic beta", "topic beta"),
		anchorEventRecord(t, scope, "e3", event.TypeAgentOutput, base.Add(200*time.Millisecond), "topic gamma", "topic gamma"),
	}
	mustAppend(t, store, scope, records...)
	reader := newCountingFactReader(store)
	emb := newTestEmbedder()
	idx := newConfiguredStoreIndex(reader, emb, nil, 0, 2)
	query := Query{Text: "topic", Strategy: StrategyHybrid, Limit: 10}
	first, _, err := idx.Search(ctx, []durable.Scope{scope}, query)
	if err != nil {
		t.Fatalf("first Search: %v", err)
	}
	if len(first) != 3 {
		t.Fatalf("first Search hits = %d, want 3", len(first))
	}
	if got := cachedVectorCount(idx); got != 2 {
		t.Fatalf("cache size = %d, want 2", got)
	}
	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, query); err != nil {
		t.Fatalf("second Search: %v", err)
	}
	if got := emb.count("topic alpha"); got != 2 {
		t.Fatalf("cached alpha Embed calls = %d, want 2", got)
	}
	if got := emb.count("topic beta"); got != 2 {
		t.Fatalf("evicted beta Embed calls = %d, want 2", got)
	}

	disabledEmb := newTestEmbedder()
	disabled := newConfiguredStoreIndex(reader, disabledEmb, nil, 0, 0)
	if _, _, err := disabled.Search(ctx, []durable.Scope{scope}, query); err != nil {
		t.Fatalf("zero-cap Search: %v", err)
	}
	if got := cachedVectorCount(disabled); got != 0 {
		t.Fatalf("zero-cap cache size = %d, want 0", got)
	}
	baseline := NewStoreIndex(reader, newTestEmbedder(), nil)
	want, _, err := baseline.Search(ctx, []durable.Scope{scope}, query)
	if err != nil {
		t.Fatalf("baseline Search: %v", err)
	}
	got, _, err := idx.Search(ctx, []durable.Scope{scope}, query)
	if err != nil {
		t.Fatalf("reloaded Search: %v", err)
	}
	if !reflect.DeepEqual(hitKeysOf(got), hitKeysOf(want)) {
		t.Fatalf("order = %v, want %v", hitKeysOf(got), hitKeysOf(want))
	}

	failStore := ledger.NewMemoryFactStore()
	failScope := durable.Session(event.Address{AgentID: "agent-fail", SessionID: "session-fail"})
	mustAppend(t, failStore, failScope,
		anchorEventRecord(t, failScope, "e-ok", event.TypeAgentOutput, base, "needle keep", "needle keep"),
		anchorEventRecord(t, failScope, "e-fail", event.TypeAgentOutput, base.Add(time.Millisecond), "needle bad", "needle bad"),
	)
	failReader := newCountingFactReader(failStore)
	failEmb := newTestEmbedder()
	failEmb.setFail("needle bad", true)
	failIdx := NewStoreIndex(failReader, failEmb, nil)
	failQuery := Query{Text: "needle", Strategy: StrategyHybrid, Limit: 10}
	failHits, _, err := failIdx.Search(ctx, []durable.Scope{failScope}, failQuery)
	if err != nil {
		t.Fatalf("partial embed failure Search: %v", err)
	}
	if !carriesHitKey(failHits, "e-fail") || !carriesHitKey(failHits, "e-ok") {
		t.Fatalf("partial failure hits = %v, want e-fail and e-ok", hitKeysOf(failHits))
	}
	if keys := cachedKeysOf(failIdx); len(keys) != 1 || keys[0] != "e-ok" {
		t.Fatalf("cache keys = %v, want [e-ok]", keys)
	}
	failEmb.setFail("needle bad", false)
	if _, _, err := failIdx.Search(ctx, []durable.Scope{failScope}, failQuery); err != nil {
		t.Fatalf("Search after recovery: %v", err)
	}
	if got := cachedVectorCount(failIdx); got != 2 {
		t.Fatalf("cache size after recovery = %d, want 2", got)
	}
	if got := failEmb.count("needle bad"); got != 2 {
		t.Fatalf("recovered Embed calls = %d, want 2", got)
	}
	if _, _, err := failIdx.Search(ctx, []durable.Scope{failScope}, failQuery); err != nil {
		t.Fatalf("Search after warmup: %v", err)
	}
	if got := failEmb.count("needle bad"); got != 2 {
		t.Fatalf("cached recovered Embed calls = %d, want 2", got)
	}
}

type slowCancelEmbedder struct {
	mu        sync.Mutex
	gate      <-chan struct{}
	calls     map[string]int
	completed int
	canceled  int
	started   chan string
}

func newSlowCancelEmbedder(gate <-chan struct{}) *slowCancelEmbedder {
	return &slowCancelEmbedder{
		gate:    gate,
		calls:   map[string]int{},
		started: make(chan string, 16),
	}
}

func (e *slowCancelEmbedder) setGate(gate <-chan struct{}) {
	e.mu.Lock()
	e.gate = gate
	e.mu.Unlock()
}

func (e *slowCancelEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	e.mu.Lock()
	e.calls[text]++
	gate := e.gate
	e.mu.Unlock()
	select {
	case e.started <- text:
	default:
	}
	if gate != nil {
		select {
		case <-ctx.Done():
			e.mu.Lock()
			e.canceled++
			e.mu.Unlock()
			return nil, ctx.Err()
		case <-gate:
		}
	}
	e.mu.Lock()
	e.completed++
	e.mu.Unlock()
	return []float32{1, float32(len([]rune(text))%11) * 0.05}, nil
}

func (e *slowCancelEmbedder) count(text string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[text]
}

func (e *slowCancelEmbedder) completedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.completed
}

func (e *slowCancelEmbedder) canceledCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.canceled
}

// TestStoreIndexAsyncIndexNonBlockingQueueBoundAndClose checks non-blocking enqueue, deduplication, queue cap, and idempotent Close.
func TestStoreIndexAsyncIndexNonBlockingQueueBoundAndClose(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-async", SessionID: "s1"})
	base := time.UnixMilli(2000)

	warmRec := anchorEventRecord(t, scope, "async-1", event.TypeAgentOutput, base, "async warm", "async warm body")
	mustAppend(t, store, scope, warmRec)

	warmGate := make(chan struct{})
	emb := newSlowCancelEmbedder(warmGate)
	idx := newConfiguredStoreIndex(store, emb, nil, 0, 8)

	if err := idx.Index(ctx, scope, warmRec); err != nil {
		t.Fatalf("Index slow embedder: %v", err)
	}
	if err := idx.Index(ctx, scope, warmRec); err != nil {
		t.Fatalf("duplicate Index slow embedder: %v", err)
	}
	if got := emb.completedCount(); got != 0 {
		t.Fatalf("Index waited for embedder completion: completed = %d, want 0", got)
	}
	select {
	case <-emb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("async warmup worker did not start embedding")
	}
	close(warmGate)

	deadline := time.Now().Add(5 * time.Second)
	for cachedVectorCount(idx) < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := cachedVectorCount(idx); got != 1 {
		t.Fatalf("cached count after async warmup = %d, want 1", got)
	}
	if got := emb.count("async warm body"); got != 1 {
		t.Fatalf("duplicate Index triggered %d Embed calls, want 1", got)
	}
	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "async query", Strategy: StrategyHybrid, Limit: 5}); err != nil {
		t.Fatalf("Search after warmup: %v", err)
	}
	if got := emb.count("async warm body"); got != 1 {
		t.Fatalf("Search recomputed warmed vector: calls = %d, want 1", got)
	}

drainStarted:
	for {
		select {
		case <-emb.started:
		default:
			break drainStarted
		}
	}

	floodGate := make(chan struct{})
	emb.setGate(floodGate)
	beforeFloodCompleted := emb.completedCount()

	floodRecs := make([]durable.FactRecord, 0, defaultIndexQueueCap*2)
	for i := 0; i < defaultIndexQueueCap*2; i++ {
		key := event.EventID(fmt.Sprintf("flood-%04d", i))
		text := fmt.Sprintf("flood payload %04d", i)
		floodRecs = append(floodRecs, anchorEventRecord(t, scope, key, event.TypeAgentOutput, base.Add(time.Duration(i+1)*time.Millisecond), text, text))
	}
	for i, rec := range floodRecs {
		if err := idx.Index(ctx, scope, rec); err != nil {
			t.Fatalf("Index flood %d: %v", i, err)
		}
	}
	if got := emb.completedCount(); got != beforeFloodCompleted {
		t.Fatalf("flood enqueue waited for embedder completion: completed %d -> %d", beforeFloodCompleted, got)
	}
	idx.mu.Lock()
	qLen := idx.queueLen
	idx.mu.Unlock()
	if qLen > defaultIndexQueueCap {
		t.Fatalf("queueLen = %d, want <= %d", qLen, defaultIndexQueueCap)
	}

	select {
	case <-emb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("flood warmup worker did not start embedding")
	}
	if err := idx.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := idx.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if got := emb.canceledCount(); got == 0 {
		t.Fatalf("Close did not cancel in-flight embed call")
	}

	afterClose := anchorEventRecord(t, scope, "after-close", event.TypeAgentOutput, base.Add(time.Second), "after", "after close body")
	if err := idx.Index(ctx, scope, afterClose); err != nil {
		t.Fatalf("Index after Close: %v", err)
	}
	idx.mu.Lock()
	running := idx.workerRunning
	idx.mu.Unlock()
	if running {
		t.Fatal("worker restarted after Close")
	}
}

// TestStoreIndexMultiSessionAntiThrashVectorCache ensures a bursty scope cannot evict quieter scopes' warm vectors.
func TestStoreIndexMultiSessionAntiThrashVectorCache(t *testing.T) {
	ctx := context.Background()
	const cacheCap = 10
	store := ledger.NewMemoryFactStore()
	scopeA := durable.Session(event.Address{AgentID: "agent-a", SessionID: "burst"})
	scopeB := durable.Session(event.Address{AgentID: "agent-b", SessionID: "quiet-b"})
	scopeC := durable.Session(event.Address{AgentID: "agent-c", SessionID: "quiet-c"})
	base := time.UnixMilli(3000)

	quietB := []durable.FactRecord{
		anchorEventRecord(t, scopeB, "b-1", event.TypeAgentOutput, base, "b one", "quiet-b-1"),
		anchorEventRecord(t, scopeB, "b-2", event.TypeAgentOutput, base.Add(time.Millisecond), "b two", "quiet-b-2"),
	}
	quietC := []durable.FactRecord{
		anchorEventRecord(t, scopeC, "c-1", event.TypeAgentOutput, base, "c one", "quiet-c-1"),
		anchorEventRecord(t, scopeC, "c-2", event.TypeAgentOutput, base.Add(time.Millisecond), "c two", "quiet-c-2"),
	}
	mustAppend(t, store, scopeB, quietB...)
	mustAppend(t, store, scopeC, quietC...)

	emb := newTestEmbedder()
	idx := newConfiguredStoreIndex(store, emb, nil, 0, cacheCap)
	defer func() { _ = idx.Close() }()

	if _, _, err := idx.Search(ctx, []durable.Scope{scopeB}, Query{Text: "quiet", Strategy: StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("warm scopeB: %v", err)
	}
	if _, _, err := idx.Search(ctx, []durable.Scope{scopeC}, Query{Text: "quiet", Strategy: StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("warm scopeC: %v", err)
	}

	flood := make([]durable.FactRecord, 0, cacheCap*5)
	for i := 0; i < cacheCap*5; i++ {
		key := event.EventID(fmt.Sprintf("a-%03d", i))
		text := fmt.Sprintf("burst-a-%03d", i)
		flood = append(flood, anchorEventRecord(t, scopeA, key, event.TypeAgentOutput, base.Add(time.Duration(i+10)*time.Millisecond), "burst", text))
	}
	mustAppend(t, store, scopeA, flood...)
	if _, _, err := idx.Search(ctx, []durable.Scope{scopeA}, Query{Text: "burst", Strategy: StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("flood scopeA: %v", err)
	}
	if got := cachedVectorCount(idx); got > cacheCap {
		t.Fatalf("cache size after flood = %d, want <= %d", got, cacheCap)
	}

	if _, _, err := idx.Search(ctx, []durable.Scope{scopeB}, Query{Text: "quiet", Strategy: StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("re-query scopeB: %v", err)
	}
	if _, _, err := idx.Search(ctx, []durable.Scope{scopeC}, Query{Text: "quiet", Strategy: StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("re-query scopeC: %v", err)
	}
	for _, text := range []string{"quiet-b-1", "quiet-b-2", "quiet-c-1", "quiet-c-2"} {
		if got := emb.count(text); got != 1 {
			t.Fatalf("quiet vector %q Embed calls = %d, want 1 (evicted by bursty scope)", text, got)
		}
	}

	cache := newBoundedVectorCache(4)
	s1 := durable.Session(event.Address{AgentID: "tie-1", SessionID: "s"})
	s2 := durable.Session(event.Address{AgentID: "tie-2", SessionID: "s"})
	d := [32]byte{7}
	k1a := vectorCacheKey{scope: s1, id: "1a"}
	k1b := vectorCacheKey{scope: s1, id: "1b"}
	k2a := vectorCacheKey{scope: s2, id: "2a"}
	k2b := vectorCacheKey{scope: s2, id: "2b"}
	k3 := vectorCacheKey{scope: scopeC, id: "3"}
	cache.put(k1a, d, []float32{1})
	cache.put(k1b, d, []float32{1})
	cache.put(k2a, d, []float32{1})
	cache.put(k2b, d, []float32{1})
	cache.put(k3, d, []float32{1})
	if _, ok := cache.get(k1a, d); ok {
		t.Fatal("expected globally oldest tied-bucket entry k1a evicted")
	}
	if _, ok := cache.get(k2a, d); !ok {
		t.Fatal("expected newer tied-bucket entry k2a retained")
	}
	cache.remove(k3)
	if _, exists := cache.buckets[scopeC]; exists {
		t.Fatal("expected empty scope bucket removed")
	}
}

type faultInjectingScanReader struct {
	inner   FactScanReader
	mu      sync.Mutex
	scanErr error
	getErrs map[event.EventID]error
}

func (f *faultInjectingScanReader) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	f.mu.Lock()
	err := f.getErrs[id]
	f.mu.Unlock()
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	return f.inner.Get(ctx, scope, id)
}

func (f *faultInjectingScanReader) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	f.mu.Lock()
	err := f.scanErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.inner.Scan(ctx, query)
}

func (f *faultInjectingScanReader) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	return f.inner.ListScopes(ctx)
}

func TestStoreIndexSearchFailClosedOnArchiveCorrupt(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-corrupt", SessionID: "s1"})
	base := time.UnixMilli(4000)

	mustAppend(t, store, scope,
		anchorEventRecord(t, scope, "evt-ok", event.TypeAgentOutput, base, "ok", "topic alpha"),
		anchorEventRecord(t, scope, "evt-corrupt", event.TypeAgentOutput, base.Add(time.Millisecond), "bad", "topic beta"),
	)

	reader := &faultInjectingScanReader{
		inner:   store,
		getErrs: map[event.EventID]error{},
	}
	emb := newTestEmbedder()
	idx := NewStoreIndex(reader, emb, nil)
	defer func() { _ = idx.Close() }()

	query := Query{Text: "topic", Strategy: StrategyHybrid, Limit: 10}
	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, query); err != nil {
		t.Fatalf("warmup Search: %v", err)
	}
	if got := cachedVectorCount(idx); got != 2 {
		t.Fatalf("warmup cache size = %d, want 2", got)
	}

	reader.mu.Lock()
	reader.getErrs["evt-corrupt"] = durable.ErrArchiveCorrupt
	reader.mu.Unlock()

	if hits, _, err := idx.Search(ctx, []durable.Scope{scope}, query); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("Search on Get ErrArchiveCorrupt = (%v, %v), want durable.ErrArchiveCorrupt", hitKeysOf(hits), err)
	}
	for _, key := range cachedKeysOf(idx) {
		if key == "evt-corrupt" {
			t.Fatal("corrupt record vector remained cached after fail-closed Get error")
		}
	}

	reader.mu.Lock()
	reader.getErrs["evt-corrupt"] = fmt.Errorf("frame crc mismatch: %w", durable.ErrArchiveCorrupt)
	reader.mu.Unlock()
	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, query); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("Search on wrapped Get ErrArchiveCorrupt = %v, want durable.ErrArchiveCorrupt", err)
	}

	reader.mu.Lock()
	delete(reader.getErrs, "evt-corrupt")
	reader.scanErr = durable.ErrArchiveCorrupt
	reader.mu.Unlock()
	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, query); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("Search on Scan ErrArchiveCorrupt = %v, want durable.ErrArchiveCorrupt", err)
	}
}

func TestStoreIndexDefaultCacheNoThrashAcrossTwoFullSessions(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scopeA := durable.Session(event.Address{AgentID: "agent-s1", SessionID: "full-a"})
	scopeB := durable.Session(event.Address{AgentID: "agent-s2", SessionID: "full-b"})
	base := time.UnixMilli(5000)

	textsA := make([]string, 0, DefaultCandidateWindow)
	textsB := make([]string, 0, DefaultCandidateWindow)
	recsA := make([]durable.FactRecord, 0, DefaultCandidateWindow)
	recsB := make([]durable.FactRecord, 0, DefaultCandidateWindow)
	for i := 0; i < DefaultCandidateWindow; i++ {
		textA := fmt.Sprintf("session-a candidate %03d", i)
		textB := fmt.Sprintf("session-b candidate %03d", i)
		textsA = append(textsA, textA)
		textsB = append(textsB, textB)
		recsA = append(recsA, anchorEventRecord(t, scopeA, event.EventID(fmt.Sprintf("a-%03d", i)), event.TypeAgentOutput, base.Add(time.Duration(i)*time.Millisecond), "session-a", textA))
		recsB = append(recsB, anchorEventRecord(t, scopeB, event.EventID(fmt.Sprintf("b-%03d", i)), event.TypeAgentOutput, base.Add(time.Duration(i)*time.Millisecond), "session-b", textB))
	}
	mustAppend(t, store, scopeA, recsA...)
	mustAppend(t, store, scopeB, recsB...)

	emb := newTestEmbedder()
	idx := NewStoreIndex(store, emb, nil)
	defer func() { _ = idx.Close() }()

	queryA := Query{Text: "session-a", Strategy: StrategyHybrid, Limit: 10}
	queryB := Query{Text: "session-b", Strategy: StrategyHybrid, Limit: 10}

	if hits, _, err := idx.Search(ctx, []durable.Scope{scopeA}, queryA); err != nil || len(hits) == 0 {
		t.Fatalf("first Search scopeA = (%d hits, %v), want non-empty", len(hits), err)
	}
	if hits, _, err := idx.Search(ctx, []durable.Scope{scopeB}, queryB); err != nil || len(hits) == 0 {
		t.Fatalf("first Search scopeB = (%d hits, %v), want non-empty", len(hits), err)
	}
	if got := cachedVectorCount(idx); got != 2*DefaultCandidateWindow {
		t.Fatalf("cached vector count after warming two full sessions = %d, want %d", got, 2*DefaultCandidateWindow)
	}

	for pass := 0; pass < 2; pass++ {
		if _, _, err := idx.Search(ctx, []durable.Scope{scopeA}, queryA); err != nil {
			t.Fatalf("pass %d Search scopeA: %v", pass, err)
		}
		if _, _, err := idx.Search(ctx, []durable.Scope{scopeB}, queryB); err != nil {
			t.Fatalf("pass %d Search scopeB: %v", pass, err)
		}
	}

	for _, text := range textsA {
		if got := emb.count(text); got != 1 {
			t.Fatalf("scopeA candidate %q Embed calls = %d, want 1", text, got)
		}
	}
	for _, text := range textsB {
		if got := emb.count(text); got != 1 {
			t.Fatalf("scopeB candidate %q Embed calls = %d, want 1", text, got)
		}
	}
}

func TestStoreIndexSkipsCustomNonEventBodyPluginFacts(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-plugin", SessionID: "s1"})
	base := time.UnixMilli(6000)

	valid := anchorEventRecord(t, scope, "evt-valid", event.TypeAgentOutput, base, "dialogue", "needle dialogue event")
	customFacts := []durable.FactRecord{
		{
			Header: durable.FactHeader{ID: "plugin-obj", Scope: scope, Timestamp: base.Add(time.Millisecond), Type: "custom.plugin.metric"},
			Body:   []byte(`{"metric":"latency","value":42,"note":"needle"}`),
		},
		{
			Header: durable.FactHeader{ID: "plugin-key-only", Scope: scope, Timestamp: base.Add(2 * time.Millisecond), Type: "custom.plugin.kv"},
			Body:   []byte(`{"key":"plugin-key-only","value":"needle"}`),
		},
		{
			Header: durable.FactHeader{ID: "plugin-scalar", Scope: scope, Timestamp: base.Add(3 * time.Millisecond), Type: "custom.plugin.raw"},
			Body:   []byte(`"needle-non-object-payload"`),
		},
		{
			Header: durable.FactHeader{ID: "plugin-null", Scope: scope, Timestamp: base.Add(4 * time.Millisecond), Type: "custom.plugin.empty"},
			Body:   []byte(`null`),
		},
		{
			Header: durable.FactHeader{ID: "plugin-bytes", Scope: scope, Timestamp: base.Add(5 * time.Millisecond), Type: "custom.plugin.bytes"},
			Body:   []byte("not-json-needle-payload"),
		},
		{
			Header: durable.FactHeader{ID: "checkpoint-1", Scope: scope, Timestamp: base.Add(6 * time.Millisecond), Type: "checkpoint.slice"},
			Body:   []byte(`{"slice_id":"s1","seq":1}`),
		},
	}

	all := append([]durable.FactRecord{valid}, customFacts...)
	mustAppend(t, store, scope, all...)

	emb := newTestEmbedder()
	idx := NewStoreIndex(store, emb, nil)
	defer func() { _ = idx.Close() }()

	for _, rec := range customFacts {
		if err := idx.Index(ctx, scope, rec); err != nil {
			t.Fatalf("Index custom plugin fact %s: %v", rec.Header.ID, err)
		}
	}

	hits, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "needle", Strategy: StrategyHybrid, Limit: 10})
	if err != nil {
		t.Fatalf("Search with custom non-EventBody plugin facts: %v", err)
	}
	if len(hits) != 1 || hits[0].EventID != "evt-valid" {
		t.Fatalf("Search hits = %v, want only [evt-valid]", hitKeysOf(hits))
	}
}

func TestStoreIndexSearchFailClosedOnCorruptCoreEventBodyAndKeyMismatch(t *testing.T) {
	ctx := context.Background()
	scope := durable.Session(event.Address{AgentID: "agent-strict", SessionID: "s1"})
	otherAddr := event.Address{AgentID: "agent-other", SessionID: "s2"}
	base := time.UnixMilli(7000)

	t.Run("corrupt core event body fails closed and evicts vector", func(t *testing.T) {
		reader := newScriptedFactReader(scope)
		valid := anchorEventRecord(t, scope, "evt-ok", event.TypeAgentOutput, base, "ok", "needle alpha")
		target := anchorEventRecord(t, scope, "evt-bad-json", event.TypeAgentOutput, base.Add(time.Millisecond), "bad", "needle beta")
		reader.put(valid)
		reader.put(target)

		emb := newTestEmbedder()
		idx := NewStoreIndex(reader, emb, nil)
		defer func() { _ = idx.Close() }()

		q := Query{Text: "needle", Strategy: StrategyHybrid, Limit: 10}
		if _, _, err := idx.Search(ctx, []durable.Scope{scope}, q); err != nil {
			t.Fatalf("warmup Search: %v", err)
		}
		reader.put(durable.FactRecord{
			Header: durable.FactHeader{ID: "evt-bad-json", Scope: scope, Timestamp: base.Add(time.Millisecond), Type: event.TypeAgentOutput, BodyLen: 9},
			Body:   []byte("{not-json"),
		})
		if hits, _, err := idx.Search(ctx, []durable.Scope{scope}, q); !errors.Is(err, memory.ErrEventBody) {
			t.Fatalf("Search on corrupt core event body = (%v, %v), want memory.ErrEventBody", hitKeysOf(hits), err)
		}
		for _, key := range cachedKeysOf(idx) {
			if key == "evt-bad-json" {
				t.Fatal("corrupt core event vector remained cached after fail-closed decode error")
			}
		}
	})

	t.Run("mismatched body key fails closed and evicts vector", func(t *testing.T) {
		reader := newScriptedFactReader(scope)
		target := anchorEventRecord(t, scope, "evt-key-target", event.TypeAgentOutput, base, "ok", "needle gamma")
		reader.put(target)

		emb := newTestEmbedder()
		idx := NewStoreIndex(reader, emb, nil)
		defer func() { _ = idx.Close() }()

		q := Query{Text: "needle", Strategy: StrategyHybrid, Limit: 10}
		if _, _, err := idx.Search(ctx, []durable.Scope{scope}, q); err != nil {
			t.Fatalf("warmup Search: %v", err)
		}
		forged := anchorEventRecord(t, scope, "evt-other-key", event.TypeAgentOutput, base, "forged", "needle gamma")
		reader.put(durable.FactRecord{
			Header: durable.FactHeader{ID: "evt-key-target", Scope: scope, Timestamp: base, Type: event.TypeAgentOutput, BodyLen: int64(len(forged.Body))},
			Body:   forged.Body,
		})
		if hits, _, err := idx.Search(ctx, []durable.Scope{scope}, q); !errors.Is(err, memory.ErrBodyKeyMismatch) {
			t.Fatalf("Search on mismatched body key = (%v, %v), want memory.ErrBodyKeyMismatch", hitKeysOf(hits), err)
		}
		for _, key := range cachedKeysOf(idx) {
			if key == "evt-key-target" {
				t.Fatal("key-mismatched core event vector remained cached after fail-closed error")
			}
		}
	})

	t.Run("mismatched body owner fails closed", func(t *testing.T) {
		reader := newScriptedFactReader(scope)
		forgedOwner := anchorEventRecord(t, durable.Session(otherAddr), "evt-owner-target", event.TypeAgentOutput, base, "forged", "needle delta")
		reader.put(durable.FactRecord{
			Header: durable.FactHeader{ID: "evt-owner-target", Scope: scope, Timestamp: base, Type: event.TypeAgentOutput, BodyLen: int64(len(forgedOwner.Body))},
			Body:   forgedOwner.Body,
		})
		idx := NewStoreIndex(reader, nil, nil)
		defer func() { _ = idx.Close() }()

		if hits, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "needle", Strategy: StrategyHybrid, Limit: 10}); !errors.Is(err, memory.ErrBodyKeyMismatch) {
			t.Fatalf("Search on mismatched body owner = (%v, %v), want memory.ErrBodyKeyMismatch", hitKeysOf(hits), err)
		}
	})
}
