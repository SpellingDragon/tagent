package search

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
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
	searcher      **StoreSearcher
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
	if e.searcher != nil && *e.searcher != nil {
		if !(*e.searcher).mu.TryLock() {
			e.mu.Lock()
			e.lockViolation = true
			e.mu.Unlock()
		} else {
			(*e.searcher).mu.Unlock()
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

// anchorEventRecord builds one EventBody fact record filed under a session
// scope.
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

// anchorFoldTurnRecords lays four closed turns out under one session scope:
// every turn carries an input, process detail and an output closing it.
func anchorFoldTurnRecords(t *testing.T, scope durable.Scope, base time.Time) []durable.FactRecord {
	t.Helper()
	var records []durable.FactRecord
	for turn := 0; turn < 4; turn++ {
		start := base.Add(time.Duration(turn*10) * time.Minute)
		prefix := fmt.Sprintf("fold-%d", turn)
		records = append(records,
			anchorEventRecord(t, scope, event.EventID(prefix+"-in"), event.TypeExternalInput, start, "input "+prefix, strings.Repeat("输入 material ", 20)),
			anchorEventRecord(t, scope, event.EventID(prefix+"-plan"), event.TypeThinkingPlan, start.Add(time.Minute), "plan "+prefix, strings.Repeat("思考 detail ", 20)),
			anchorEventRecord(t, scope, event.EventID(prefix+"-cmd"), event.TypeActionCommand, start.Add(2*time.Minute), "call "+prefix, strings.Repeat("工具 output ", 20)),
			anchorEventRecord(t, scope, event.EventID(prefix+"-out"), event.TypeAgentOutput, start.Add(3*time.Minute), "output "+prefix, strings.Repeat("回答 answer ", 20)),
		)
	}
	return records
}

// storeFingerprint renders every committed record of the given scopes into one
// comparable text so a read-only path can be checked for zero writes.
func storeFingerprint(t *testing.T, store *ledger.MemoryFactStore, scopes []durable.Scope) string {
	t.Helper()
	ordered := append([]durable.Scope(nil), scopes...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].String() < ordered[j].String() })
	var out strings.Builder
	for _, scope := range ordered {
		records, err := store.Scan(context.Background(), durable.ScanQuery{Scope: scope})
		if err != nil {
			t.Fatalf("fingerprint scan of %s: %v", scope, err)
		}
		for _, record := range records {
			fmt.Fprintf(&out, "%s|%s|%d|%s|%d|%s\n",
				scope.String(), record.Header.ID, record.Header.Seq,
				record.Header.PayloadSHA256, record.Header.BodyLen, string(record.Body))
		}
	}
	return out.String()
}

// countingFactReader wraps a read face and counts scans, body deliveries and
// point reads while supporting a withdrawal view over the same records.
type countingFactReader struct {
	inner      durable.FactReader
	lister     ledger.ScopeLister
	mu         sync.Mutex
	scans      int
	scanScopes map[string]int
	gets       int
	readSlices int
	bodyCounts map[event.EventID]int
	withheld   map[event.EventID]bool
}

func newCountingFactReader(store *ledger.MemoryFactStore) *countingFactReader {
	return newCountingFactReaderOf(store, store)
}

func newCountingFactReaderOf(inner durable.FactReader, lister ledger.ScopeLister) *countingFactReader {
	return &countingFactReader{
		inner:      inner,
		lister:     lister,
		scanScopes: map[string]int{},
		bodyCounts: map[event.EventID]int{},
		withheld:   map[event.EventID]bool{},
	}
}

func (r *countingFactReader) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gets++
	if r.withheld[id] {
		return durable.FactRecord{}, false, nil
	}
	record, held, err := r.inner.Get(ctx, scope, id)
	if err == nil && held && len(record.Body) > 0 {
		r.bodyCounts[id]++
	}
	return record, held, err
}

func (r *countingFactReader) ReadSlice(ctx context.Context, scope durable.Scope, id event.EventID, offset, limit int64) ([]byte, int64, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.readSlices++
	if r.withheld[id] {
		return nil, 0, false, nil
	}
	body, total, held, err := r.inner.ReadSlice(ctx, scope, id, offset, limit)
	if err == nil && held && len(body) > 0 {
		r.bodyCounts[id]++
	}
	return body, total, held, err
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
	if r.lister == nil {
		return nil, errors.New("no scope lister wired")
	}
	return r.lister.ListScopes(ctx)
}

func (r *countingFactReader) withdraw(id event.EventID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.withheld[id] = true
}

func (r *countingFactReader) snapshot() (scans, gets, readSlices int, bodies map[event.EventID]int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bodies = make(map[event.EventID]int, len(r.bodyCounts))
	for key, count := range r.bodyCounts {
		bodies[key] = count
	}
	return r.scans, r.gets, r.readSlices, bodies
}

func (r *countingFactReader) scanCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.scans
}

func (r *countingFactReader) scanCountOf(scope durable.Scope) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.scanScopes[scope.String()]
}

func (r *countingFactReader) bodyCount(id event.EventID) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodyCounts[id]
}

// bareFactReader exposes only the read methods of a FactReader, hiding any
// ScopeLister implementation of the wrapped store.
type bareFactReader struct {
	durable.FactReader
}

// scriptedFactReader is a readable record table whose bodies the test may
// replace under one identity, modelling a changed body digest.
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

func (r *scriptedFactReader) ReadSlice(_ context.Context, scope durable.Scope, id event.EventID, offset, limit int64) ([]byte, int64, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if scope != r.scope {
		return nil, 0, false, nil
	}
	record, held := r.records[id]
	if !held {
		return nil, 0, false, nil
	}
	total := int64(len(record.Body))
	if offset >= total || limit == 0 {
		return []byte{}, total, true, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return append([]byte(nil), record.Body[offset:end]...), total, true, nil
}

// cachedKeysOf reports the event identities the searcher's vector cache holds.
func cachedKeysOf(searcher *StoreSearcher) []event.EventID {
	entries := searcher.vectors.snapshot()
	keys := make([]event.EventID, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

// carriesKey reports whether the reference set holds one event key.
func carriesKey(refs []ledger.OriginalRef, key event.EventID) bool {
	for _, ref := range refs {
		if ref.Key == key {
			return true
		}
	}
	return false
}

// keysOf names the event keys of one reference set, for a failure message.
func keysOf(refs []ledger.OriginalRef) []event.EventID {
	out := make([]event.EventID, 0, len(refs))
	for _, ref := range refs {
		out = append(out, ref.Key)
	}
	return out
}

// rankOf reports where one reference sits in a fused set, or the length of the
// set when it is absent.
func rankOf(refs []ledger.OriginalRef, ref ledger.OriginalRef) int {
	for i, candidate := range refs {
		if candidate == ref {
			return i
		}
	}
	return len(refs)
}

// TestRetrievalTuningDerived pins the retrieval rules as the mechanism's own.
//   - the constructor derives both leg bounds from DefaultLimit
//   - the fusion runs under the canonical RRFRankConstant
//   - the searcher carries no independent write of either bound
//   - a page Limit above DefaultLimit extends both legs to the requested window
//   - one hybrid Search scans each authorized scope exactly once
func TestRetrievalTuningDerived(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-tune", SessionID: "session-tune"})
	records := make([]durable.FactRecord, 0, 25)
	base := time.UnixMilli(1000)
	for i := 0; i < 25; i++ {
		key := event.EventID(fmt.Sprintf("evt-tune-%02d", i))
		text := "x item"
		records = append(records, anchorEventRecord(t, scope, key, event.TypeAgentOutput, base.Add(time.Duration(i)*time.Millisecond), "x item", text))
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append tuning records: %v", err)
	}
	reader := newCountingFactReader(store)
	emb := newTestEmbedder()
	searcher := NewStoreSearcher(reader, emb, nil)

	if searcher.keywordTopK != DefaultLimit || searcher.vectorTopK != DefaultLimit {
		t.Fatalf("leg bounds = keyword %d vector %d, want the mechanism bound %d on both",
			searcher.keywordTopK, searcher.vectorTopK, DefaultLimit)
	}
	if _, held := reflect.TypeOf(searcher).MethodByName("SetRetrievalTuning"); held {
		t.Fatal("the searcher carries an independent write of the retrieval bounds, want them derived from the mechanism constants")
	}
	rrf, fusionHeld := searcher.fusion.(RRFFusion)
	if !fusionHeld || rrf.K != RRFRankConstant {
		t.Fatalf("fusion = %#v, want the reciprocal rank fusion under the canonical constant %d", searcher.fusion, RRFRankConstant)
	}
	hybridRes, err := searcher.Search(ctx, Query{Text: "x", Partitions: []string{"agent-tune"}, Limit: 25})
	if err != nil {
		t.Fatalf("search under the derived bounds: %v", err)
	}
	if got := reader.scanCount(); got != 1 {
		t.Fatalf("hybrid Scan count = %d, want 1 single scan", got)
	}
	if len(hybridRes.Refs) != 25 {
		t.Fatalf("hybrid result count = %d, want the requested page 25: legs extend with offset+limit instead of stopping at DefaultLimit %d", len(hybridRes.Refs), DefaultLimit)
	}
	queryEmbeds := emb.count("x")
	if queryEmbeds != 1 {
		t.Fatalf("query Embed calls = %d, want 1", queryEmbeds)
	}
	if _, err := searcher.Search(ctx, Query{Text: "x", Partitions: []string{"agent-tune"}, Strategy: StrategyKeywordOnly, Limit: 5}); err != nil {
		t.Fatalf("keyword-only search under derived bounds: %v", err)
	}
	if got := emb.count("x"); got != queryEmbeds {
		t.Fatalf("keyword-only Search embedded the query, call count %d -> %d", queryEmbeds, got)
	}
	if got := reader.scanCount(); got != 2 {
		t.Fatalf("Scan count after keyword-only Search = %d, want 2", got)
	}
}

// TestReciprocalRankUsesTheDeclaredConstant pins the rank constant as an argument of the fusion rule.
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
		t.Fatalf("canonical fusion ranked %q at %d and %q at %d, want the reference both legs carry ahead",
			both.Key, rankOf(canonical.Refs, both), top.Key, rankOf(canonical.Refs, top))
	}
	if rankOf(small.Refs, both) <= rankOf(small.Refs, top) {
		t.Fatalf("rank constant 1 ranked %q at %d and %q at %d, want the keyword leg's top ahead",
			both.Key, rankOf(small.Refs, both), top.Key, rankOf(small.Refs, top))
	}
}

// TestVectorCandidateCompleteness pins whole-candidate scoring: the mechanism bound cuts the best hits after the scoring.
//   - the vector leg scores every candidate, so the old relevant record a synonym query shares no word with is recalled
//   - a query with no retrieval text keeps its named refusal
func TestVectorCandidateCompleteness(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-c", SessionID: "session-c"})
	base := time.UnixMilli(100)
	records := []durable.FactRecord{
		anchorEventRecord(t, scope, "new-no-vector", event.TypeAgentOutput, base.Add(3*time.Millisecond), "新记录", "另一条没有向量的新记录"),
		anchorEventRecord(t, scope, "new-unrelated", event.TypeAgentOutput, base.Add(2*time.Millisecond), "新记录", "不相关的新记录"),
		anchorEventRecord(t, scope, "old-relevant", event.TypeAgentOutput, base.Add(time.Millisecond), "旧记录", "部署失败回滚"),
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append completeness records: %v", err)
	}
	emb := newTestEmbedder()
	emb.setVector("上线出问题撤回了", []float32{1, 0})
	emb.setVector("部署失败回滚", []float32{1, 0})
	emb.setVector("不相关的新记录", []float32{0, 1})
	emb.setVector("另一条没有向量的新记录", []float32{0, 1})
	reader := newCountingFactReader(store)
	searcher := NewStoreSearcher(reader, emb, nil)
	query := Query{Text: "上线出问题撤回了", Partitions: []string{"agent-c"}, Limit: 10}

	result, err := searcher.Search(ctx, query)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if !carriesKey(result.Refs, "old-relevant") {
		t.Fatalf("scored candidates = %v, want the old relevant record recalled", keysOf(result.Refs))
	}
	scansBefore := reader.scanCount()
	if _, err := searcher.Search(ctx, Query{Partitions: []string{"agent-c"}}); !errors.Is(err, ErrQueryTextMissing) {
		t.Fatalf("query without text answered %v, want the named refusal %v", err, ErrQueryTextMissing)
	}
	if reader.scanCount() != scansBefore {
		t.Fatalf("query without text scanned the store, want no scan")
	}
}

// TestStoreSearcherCapacityConfigAndFailureIsolation checks cache capacity configuration and failure isolation.
func TestStoreSearcherCapacityConfigAndFailureIsolation(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-cap", SessionID: "session-cap"})
	base := time.UnixMilli(100)
	records := []durable.FactRecord{
		anchorEventRecord(t, scope, "e1", event.TypeAgentOutput, base, "topic alpha", "topic alpha"),
		anchorEventRecord(t, scope, "e2", event.TypeAgentOutput, base.Add(100*time.Millisecond), "topic beta", "topic beta"),
		anchorEventRecord(t, scope, "e3", event.TypeAgentOutput, base.Add(200*time.Millisecond), "topic gamma", "topic gamma"),
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append capacity records: %v", err)
	}
	reader := newCountingFactReader(store)
	emb := newTestEmbedder()
	searcher := NewStoreSearcher(reader, emb, nil)
	searcher.SetMaxCachedVectors(2)
	query := Query{Text: "topic", Partitions: []string{"agent-cap"}, Strategy: StrategyHybrid, Limit: 10}
	first, err := searcher.Search(ctx, query)
	if err != nil {
		t.Fatalf("first Search: %v", err)
	}
	if len(first.Refs) != 3 {
		t.Fatalf("first Search refs = %d, want 3", len(first.Refs))
	}
	if got := searcher.vectors.size(); got != 2 {
		t.Fatalf("cache size after first Search = %d, want capacity 2", got)
	}
	if _, err := searcher.Search(ctx, query); err != nil {
		t.Fatalf("second Search: %v", err)
	}
	if got := emb.count("topic alpha"); got != 2 {
		t.Fatalf("uncached candidate Embed calls = %d, want 2", got)
	}
	if got := emb.count("topic beta"); got != 1 {
		t.Fatalf("cached candidate beta Embed calls = %d, want 1", got)
	}
	if got := emb.count("topic gamma"); got != 1 {
		t.Fatalf("cached candidate gamma Embed calls = %d, want 1", got)
	}
	searcher.SetMaxCachedVectors(1)
	if got := searcher.vectors.size(); got > 1 {
		t.Fatalf("cache size after shrink to 1 = %d, want <= 1", got)
	}
	searcher.SetMaxCachedVectors(0)
	if searcher.vectors.maxEntries != defaultMaxCachedVectors {
		t.Fatalf("maxEntries after non-positive reset = %d, want %d", searcher.vectors.maxEntries, defaultMaxCachedVectors)
	}
	baseline := NewStoreSearcher(reader, newTestEmbedder(), nil)
	want, err := baseline.Search(ctx, query)
	if err != nil {
		t.Fatalf("baseline Search: %v", err)
	}
	got, err := searcher.Search(ctx, query)
	if err != nil {
		t.Fatalf("reloaded Search: %v", err)
	}
	if !reflect.DeepEqual(keysOf(got.Refs), keysOf(want.Refs)) {
		t.Fatalf("reloaded order = %v, want %v", keysOf(got.Refs), keysOf(want.Refs))
	}

	failStore := ledger.NewMemoryFactStore()
	failScope := durable.Session(event.Address{AgentID: "agent-fail", SessionID: "session-fail"})
	failRecords := []durable.FactRecord{
		anchorEventRecord(t, failScope, "e-ok", event.TypeAgentOutput, base, "needle keep", "needle keep"),
		anchorEventRecord(t, failScope, "e-fail", event.TypeAgentOutput, base.Add(time.Millisecond), "needle bad", "needle bad"),
	}
	if err := failStore.Append(ctx, failRecords...); err != nil {
		t.Fatalf("append fail records: %v", err)
	}
	failReader := newCountingFactReader(failStore)
	failEmb := newTestEmbedder()
	failEmb.setFail("needle bad", true)
	failSearcher := NewStoreSearcher(failReader, failEmb, nil)
	failQuery := Query{Text: "needle", Partitions: []string{"agent-fail"}, Strategy: StrategyHybrid, Limit: 10}
	failRes, err := failSearcher.Search(ctx, failQuery)
	if err != nil {
		t.Fatalf("Search with partial candidate embed failure: %v", err)
	}
	if !carriesKey(failRes.Refs, "e-fail") || !carriesKey(failRes.Refs, "e-ok") {
		t.Fatalf("partial embed failure refs = %v, want both keyword hit e-fail and e-ok", keysOf(failRes.Refs))
	}
	if got := failSearcher.vectors.size(); got != 1 {
		t.Fatalf("cache size after one candidate failure = %d, want 1", got)
	}
	if keys := cachedKeysOf(failSearcher); len(keys) != 1 || keys[0] != "e-ok" {
		t.Fatalf("cache after candidate failure = %v, want only e-ok", keys)
	}
	failEmb.setFail("needle bad", false)
	if _, err := failSearcher.Search(ctx, failQuery); err != nil {
		t.Fatalf("Search after embedder recovery: %v", err)
	}
	if got := failSearcher.vectors.size(); got != 2 {
		t.Fatalf("cache size after embedder recovery = %d, want 2", got)
	}
	if got := failEmb.count("needle bad"); got != 2 {
		t.Fatalf("recovered candidate Embed calls = %d, want 2", got)
	}
	if _, err := failSearcher.Search(ctx, failQuery); err != nil {
		t.Fatalf("Search after recovery warmup: %v", err)
	}
	if got := failEmb.count("needle bad"); got != 2 {
		t.Fatalf("cached recovered candidate Embed calls = %d, want 2", got)
	}
}
