package search

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// TestRRFFusionKeywordFallbackAndRefusals pins keyword fallback and named refusals of the fusion port.
func TestRRFFusionKeywordFallbackAndRefusals(t *testing.T) {
	ctx := context.Background()
	fusion := NewRRFFusion()
	keyword := []ledger.OriginalRef{{Key: "k1"}, {Key: "k2"}}
	direct, err := fusion.Fuse(ctx, StrategyKeywordOnly, nil, keyword)
	if err != nil || len(direct.Refs) != 2 {
		t.Fatalf("keyword-only fusion = (%+v, %v), want two refs", direct, err)
	}
	fallback, err := fusion.Fuse(ctx, StrategyHybrid, nil, keyword)
	if err != nil || len(fallback.Refs) != 2 || fallback.Refs[0] != keyword[0] {
		t.Fatalf("hybrid empty-vector fallback = (%+v, %v), want keyword order", fallback, err)
	}
	if _, err := fusion.Fuse(ctx, Strategy("vector_only"), keyword, nil); !errors.Is(err, ErrStrategyUnknown) {
		t.Fatalf("vector-only fusion error = %v, want ErrStrategyUnknown", err)
	}
	if _, err := fusion.Fuse(ctx, Strategy("custom"), nil, nil); !errors.Is(err, ErrStrategyUnknown) {
		t.Fatalf("unknown strategy fusion error = %v, want ErrStrategyUnknown", err)
	}
}

// TestVectorLegCachesImmutableCandidateEmbeddingsAcrossQueries reuses cached embeddings across queries.
func TestVectorLegCachesImmutableCandidateEmbeddingsAcrossQueries(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-test", SessionID: "session-x"})
	base := time.UnixMilli(100)
	mustAppend(t, store, scope,
		anchorEventRecord(t, scope, "evt-1", event.TypeAgentOutput, base.Add(time.Millisecond), "alpha", "candidate-alpha"),
		anchorEventRecord(t, scope, "evt-2", event.TypeAgentOutput, base.Add(2*time.Millisecond), "beta", "candidate-beta"),
		anchorEventRecord(t, scope, "evt-3", event.TypeAgentOutput, base.Add(3*time.Millisecond), "gamma", "candidate-gamma"),
	)
	emb := newTestEmbedder()
	emb.setVector("query-one", []float32{1, 0})
	emb.setVector("query-two", []float32{0, 1})
	emb.setVector("candidate-alpha", []float32{0.9, 0.1})
	emb.setVector("candidate-beta", []float32{0.1, 0.9})
	emb.setVector("candidate-gamma", []float32{0.6, 0.6})
	reader := newCountingFactReader(store)
	idx := NewStoreIndex(reader, emb, nil)

	first, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "query-one", Strategy: StrategyHybrid})
	if err != nil || len(first) == 0 {
		t.Fatalf("first Search = (%+v, %v), want hits", first, err)
	}
	candidateTotal := emb.count("candidate-alpha") + emb.count("candidate-beta") + emb.count("candidate-gamma")
	if candidateTotal != 3 {
		t.Fatalf("first query candidate Embed calls = %d, want 3", candidateTotal)
	}
	second, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "query-two", Strategy: StrategyHybrid})
	if err != nil || len(second) == 0 {
		t.Fatalf("second Search = (%+v, %v), want hits", second, err)
	}
	candidateTotal = emb.count("candidate-alpha") + emb.count("candidate-beta") + emb.count("candidate-gamma")
	if candidateTotal != 3 {
		t.Fatalf("second query candidate Embed calls = %d, want 3", candidateTotal)
	}
	if second[0].EventID != "evt-2" {
		t.Fatalf("second query top hit = %s, want evt-2", second[0].EventID)
	}
}

// TestVectorLegDegradesCleanlyWhenEmbedderFails falls back to keyword hits without poisoning the cache.
func TestVectorLegDegradesCleanlyWhenEmbedderFails(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-fail-query", SessionID: "session-x"})
	mustAppend(t, store, scope, anchorEventRecord(t, scope, "evt-k", event.TypeAgentOutput, time.UnixMilli(100), "needle", "needle"))
	emb := newTestEmbedder()
	emb.setFail("needle", true)
	reader := newCountingFactReader(store)
	idx := NewStoreIndex(reader, emb, nil)
	hits, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "needle", Strategy: StrategyHybrid})
	if err != nil || len(hits) != 1 || hits[0].EventID != "evt-k" {
		t.Fatalf("degraded Search = (%+v, %v), want evt-k", hits, err)
	}
	if got := cachedVectorCount(idx); got != 0 {
		t.Fatalf("cache size after degraded Search = %d, want 0", got)
	}
}

// TestVectorLegRebuildsOnDigestChangeAndDropsWithdrawnHits verifies digest invalidation and withdrawal exclusion.
func TestVectorLegRebuildsOnDigestChangeAndDropsWithdrawnHits(t *testing.T) {
	ctx := context.Background()
	scope := durable.Session(event.Address{AgentID: "agent-mut", SessionID: "session-x"})
	scripted := newScriptedFactReader(scope)
	scripted.put(anchorEventRecord(t, scope, "evt-keep", event.TypeAgentOutput, time.UnixMilli(100), "keep", "keep-v1"))
	scripted.put(anchorEventRecord(t, scope, "evt-mut", event.TypeAgentOutput, time.UnixMilli(200), "mut", "mut-v1"))
	emb := newTestEmbedder()
	emb.setVector("q", []float32{1, 0})
	emb.setVector("keep-v1", []float32{0.5, 0.5})
	emb.setVector("mut-v1", []float32{0.2, 0.8})
	emb.setVector("mut-v2", []float32{0.99, 0.01})
	idx := NewStoreIndex(scripted, emb, nil)
	query := Query{Text: "q", Strategy: StrategyHybrid, Limit: 10}
	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, query); err != nil {
		t.Fatalf("initial Search: %v", err)
	}
	scripted.put(anchorEventRecord(t, scope, "evt-mut", event.TypeAgentOutput, time.UnixMilli(200), "mut", "mut-v2"))
	hits, _, err := idx.Search(ctx, []durable.Scope{scope}, query)
	if err != nil || len(hits) == 0 || hits[0].EventID != "evt-mut" {
		t.Fatalf("Search after digest change = (%+v, %v), want evt-mut first", hits, err)
	}
	if got := emb.count("keep-v1"); got != 1 {
		t.Fatalf("keep-v1 Embed calls = %d, want 1", got)
	}
	if got := emb.count("mut-v1"); got != 1 {
		t.Fatalf("mut-v1 Embed calls = %d, want 1", got)
	}
	if got := emb.count("mut-v2"); got != 1 {
		t.Fatalf("mut-v2 Embed calls = %d, want 1", got)
	}

	store := ledger.NewMemoryFactStore()
	withdrawScope := durable.Session(event.Address{AgentID: "agent-withdraw", SessionID: "session-x"})
	mustAppend(t, store, withdrawScope,
		anchorEventRecord(t, withdrawScope, "evt-keep", event.TypeAgentOutput, time.UnixMilli(100), "keep", "keep-v1"),
		anchorEventRecord(t, withdrawScope, "evt-mut", event.TypeAgentOutput, time.UnixMilli(200), "mut", "mut-v1"),
	)
	withdrawEmb := newTestEmbedder()
	withdrawEmb.setVector("q", []float32{1, 0})
	withdrawEmb.setVector("keep-v1", []float32{0.5, 0.5})
	withdrawEmb.setVector("mut-v1", []float32{0.2, 0.8})
	reader := newCountingFactReader(store)
	withdrawIdx := NewStoreIndex(reader, withdrawEmb, nil)
	if _, _, err := withdrawIdx.Search(ctx, []durable.Scope{withdrawScope}, query); err != nil {
		t.Fatalf("initial withdrawal Search: %v", err)
	}
	if got := reader.bodyCount("evt-mut"); got != 1 {
		t.Fatalf("initial evt-mut body reads = %d, want 1", got)
	}
	reader.withdraw("evt-mut")
	afterWithdraw, _, err := withdrawIdx.Search(ctx, []durable.Scope{withdrawScope}, query)
	if err != nil || len(afterWithdraw) != 1 || afterWithdraw[0].EventID != "evt-keep" {
		t.Fatalf("Search after withdrawal = (%+v, %v), want only evt-keep", afterWithdraw, err)
	}
	if got := reader.bodyCount("evt-mut"); got != 1 {
		t.Fatalf("evt-mut body reads after withdrawal = %d, want 1", got)
	}
}

// TestVectorLegRespectsAuthorizedScopesOnCachedVectors keeps cached vectors isolated by authorizedScopes.
func TestVectorLegRespectsAuthorizedScopesOnCachedVectors(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	p1 := durable.Session(event.Address{AgentID: "agent-p1", SessionID: "session-x"})
	p2 := durable.Session(event.Address{AgentID: "agent-p2", SessionID: "session-x"})
	mustAppend(t, store, p1, anchorEventRecord(t, p1, "evt-p1", event.TypeAgentOutput, time.UnixMilli(100), "p1", "p1-text"))
	mustAppend(t, store, p2, anchorEventRecord(t, p2, "evt-p2", event.TypeAgentOutput, time.UnixMilli(200), "p2", "p2-text"))
	emb := newTestEmbedder()
	emb.setVector("q", []float32{1, 0})
	emb.setVector("p1-text", []float32{0.4, 0.6})
	emb.setVector("p2-text", []float32{1, 0})
	reader := newCountingFactReader(store)
	idx := NewStoreIndex(reader, emb, nil)
	if _, _, err := idx.Search(ctx, []durable.Scope{p1, p2}, Query{Text: "q", Strategy: StrategyHybrid}); err != nil {
		t.Fatalf("broader Search: %v", err)
	}
	scoped, _, err := idx.Search(ctx, []durable.Scope{p1}, Query{Text: "q", Strategy: StrategyHybrid})
	if err != nil {
		t.Fatalf("scoped Search: %v", err)
	}
	for _, hit := range scoped {
		if hit.EventID == "evt-p2" || hit.Scope == p2 {
			t.Fatal("unauthorized scope p2 leaked through vector cache")
		}
	}
	if got := reader.bodyCount("evt-p2"); got != 1 {
		t.Fatalf("unauthorized scope body reads = %d, want 1", got)
	}
}

// TestStoreIndexSingleScanLockFreeEmbedBoundedCache checks single scan, lock-free embedding, and cache cap.
func TestStoreIndexSingleScanLockFreeEmbedBoundedCache(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-load", SessionID: "session-load"})
	const total = 300
	records := make([]durable.FactRecord, 0, total)
	base := time.UnixMilli(1000)
	for i := 0; i < total; i++ {
		key := event.EventID(fmt.Sprintf("evt-load-%05d", i))
		text := fmt.Sprintf("topic item %05d", i)
		records = append(records, anchorEventRecord(t, scope, key, event.TypeAgentOutput, base.Add(time.Duration(i)*time.Millisecond), "topic", text))
	}
	mustAppend(t, store, scope, records...)
	reader := newCountingFactReader(store)
	var idx *StoreIndex
	emb := newTestEmbedder()
	emb.index = &idx
	idx = NewStoreIndex(reader, emb, nil, WithCandidateWindow(DefaultCandidateWindow), WithVectorCacheCap(64))

	hits, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{
		Text:     "topic",
		Strategy: StrategyHybrid,
		Limit:    10,
	})
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if len(hits) != 10 {
		t.Fatalf("Search hits = %d, want 10", len(hits))
	}
	if emb.sawLockViolation() {
		t.Errorf("Embedder.Embed was invoked while StoreIndex.mu was locked")
	}
	if got := reader.scanCount(); got != 1 {
		t.Errorf("Scan call count = %d, want 1", got)
	}
	if gotLen := cachedVectorCount(idx); gotLen != 64 {
		t.Errorf("cached vector count = %d, want 64", gotLen)
	}
}

// TestStoreIndexSinglePassFusesSummaryAndContentWithoutLockViolation verifies summary/content fusion, strategy refusals, and concurrency.
func TestStoreIndexSinglePassFusesSummaryAndContentWithoutLockViolation(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-x"})
	base := time.UnixMilli(50)
	mustAppend(t, store, scope,
		anchorEventRecord(t, scope, "evt-summary-hit", event.TypeAgentOutput, base.Add(50*time.Millisecond), "Alpha Topic Summary", "body without needle"),
		anchorEventRecord(t, scope, "evt-content-hit", event.TypeAgentOutput, base.Add(150*time.Millisecond), "plain summary", "contains ALPHA topic in content"),
		anchorEventRecord(t, scope, "evt-vector-only", event.TypeAgentOutput, base, "no keyword", "semantic match"),
	)
	reader := newCountingFactReader(store)
	var idx *StoreIndex
	emb := newTestEmbedder()
	emb.index = &idx
	idx = NewStoreIndex(reader, emb, nil, WithVectorCacheCap(4))

	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "alpha", Strategy: Strategy("vector_only")}); !errors.Is(err, ErrStrategyUnknown) {
		t.Fatalf("Search(vector_only) = %v, want ErrStrategyUnknown", err)
	}
	if _, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "alpha", Strategy: Strategy("custom")}); !errors.Is(err, ErrStrategyUnknown) {
		t.Fatalf("Search(unknown) = %v, want ErrStrategyUnknown", err)
	}
	if got := reader.scanCount(); got != 0 {
		t.Fatalf("rejected strategies triggered %d scans, want 0", got)
	}
	hits, _, err := idx.Search(ctx, []durable.Scope{scope}, Query{Text: "alpha", Strategy: StrategyHybrid, Limit: 10})
	if err != nil {
		t.Fatalf("hybrid Search: %v", err)
	}
	if got := reader.scanCount(); got != 1 {
		t.Fatalf("Scan calls = %d, want 1", got)
	}
	if emb.sawLockViolation() {
		t.Fatal("Embedder.Embed invoked while holding StoreIndex.mu")
	}
	if !carriesHitKey(hits, "evt-summary-hit") || !carriesHitKey(hits, "evt-content-hit") {
		t.Fatalf("hybrid hits = %v, want evt-summary-hit and evt-content-hit", hitKeysOf(hits))
	}

	emb.mu.Lock()
	emb.index = nil
	emb.mu.Unlock()
	concurrent := make([]durable.FactRecord, 0, 8)
	for i := 0; i < 8; i++ {
		key := event.EventID(fmt.Sprintf("conc-%02d", i))
		concurrent = append(concurrent, anchorEventRecord(t, scope, key, event.TypeAgentOutput, base.Add(time.Duration(250+i)*time.Millisecond), "alpha concurrent", fmt.Sprintf("alpha concurrent %d", i)))
	}
	mustAppend(t, store, scope, concurrent...)

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for step := 0; step < 5; step++ {
				if id%2 == 0 && step == 2 {
					reader.withdraw(event.EventID(fmt.Sprintf("conc-%02d", id)))
				}
				if _, _, searchErr := idx.Search(ctx, []durable.Scope{scope}, Query{
					Text:     "alpha",
					Since:    time.UnixMilli(100),
					Until:    time.UnixMilli(400),
					Strategy: StrategyHybrid,
					Limit:    5,
				}); searchErr != nil {
					t.Errorf("concurrent Search(%d,%d): %v", id, step, searchErr)
				}
			}
		}(g)
	}
	wg.Wait()
	if got := cachedVectorCount(idx); got > 4 {
		t.Fatalf("vector cache size = %d, want <= 4", got)
	}
}
