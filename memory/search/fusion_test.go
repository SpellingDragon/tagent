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
		t.Fatalf("hybrid empty-vector fallback = (%+v, %v), want the keyword order", fallback, err)
	}
	if _, err := fusion.Fuse(ctx, StrategyVectorOnly, keyword, nil); !errors.Is(err, ErrStrategyUnwired) {
		t.Fatalf("vector-only fusion error = %v, want ErrStrategyUnwired", err)
	}
	if _, err := fusion.Fuse(ctx, Strategy("custom"), nil, nil); !errors.Is(err, ErrStrategyUnknown) {
		t.Fatalf("unknown strategy fusion error = %v, want ErrStrategyUnknown", err)
	}
}

// TestVectorLegCachesImmutableCandidateEmbeddingsAcrossQueries reuses cached embeddings of unchanged live events across queries.
func TestVectorLegCachesImmutableCandidateEmbeddingsAcrossQueries(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-test", SessionID: "session-x"})
	base := time.UnixMilli(100)
	records := []durable.FactRecord{
		anchorEventRecord(t, scope, "evt-1", event.TypeAgentOutput, base.Add(time.Millisecond), "alpha", "candidate-alpha"),
		anchorEventRecord(t, scope, "evt-2", event.TypeAgentOutput, base.Add(2*time.Millisecond), "beta", "candidate-beta"),
		anchorEventRecord(t, scope, "evt-3", event.TypeAgentOutput, base.Add(3*time.Millisecond), "gamma", "candidate-gamma"),
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append cached vector records: %v", err)
	}
	emb := newTestEmbedder()
	emb.setVector("query-one", []float32{1, 0})
	emb.setVector("query-two", []float32{0, 1})
	emb.setVector("candidate-alpha", []float32{0.9, 0.1})
	emb.setVector("candidate-beta", []float32{0.1, 0.9})
	emb.setVector("candidate-gamma", []float32{0.6, 0.6})
	reader := newCountingFactReader(store)
	searcher := NewStoreSearcher(reader, emb, nil)

	first, err := searcher.Search(ctx, Query{Text: "query-one", Partitions: []string{"agent-test"}, Strategy: StrategyHybrid})
	if err != nil || len(first.Refs) == 0 {
		t.Fatalf("first Search = (%+v, %v), want hits", first, err)
	}
	candidateTotal := emb.count("candidate-alpha") + emb.count("candidate-beta") + emb.count("candidate-gamma")
	if candidateTotal != 3 {
		t.Fatalf("first query candidate Embed calls = %d, want 3", candidateTotal)
	}
	second, err := searcher.Search(ctx, Query{Text: "query-two", Partitions: []string{"agent-test"}, Strategy: StrategyHybrid})
	if err != nil || len(second.Refs) == 0 {
		t.Fatalf("second Search = (%+v, %v), want hits", second, err)
	}
	candidateTotal = emb.count("candidate-alpha") + emb.count("candidate-beta") + emb.count("candidate-gamma")
	if candidateTotal != 3 {
		t.Fatalf("after second query candidate Embed calls = %d, want 3 (no re-embed for cached immutable candidates)", candidateTotal)
	}
	if second.Refs[0].Key != "evt-2" {
		t.Fatalf("second query top hit = %s, want evt-2 matching query-two vector", second.Refs[0].Key)
	}
}

// TestVectorLegDegradesCleanlyWhenEmbedderFails degrades to keyword results on embedder failure without poisoning the vector cache.
func TestVectorLegDegradesCleanlyWhenEmbedderFails(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-fail-query", SessionID: "session-x"})
	if err := store.Append(ctx, anchorEventRecord(t, scope, "evt-k", event.TypeAgentOutput, time.UnixMilli(100), "needle", "needle")); err != nil {
		t.Fatalf("append degraded record: %v", err)
	}
	emb := newTestEmbedder()
	emb.setFail("needle", true)
	reader := newCountingFactReader(store)
	searcher := NewStoreSearcher(reader, emb, nil)
	page, err := searcher.Search(ctx, Query{Text: "needle", Partitions: []string{"agent-fail-query"}, Strategy: StrategyHybrid})
	if err != nil || len(page.Refs) != 1 || page.Refs[0].Key != "evt-k" {
		t.Fatalf("degraded Search = (%+v, %v), want keyword hit evt-k", page, err)
	}
	if got := searcher.vectors.size(); got != 0 {
		t.Fatalf("cache size after degraded Search = %d, want 0", got)
	}
}

// TestVectorLegEvictsWithdrawnReferencesAndRebuildsOnDigestChange evicts withdrawn references and rebuilds on digest change.
func TestVectorLegEvictsWithdrawnReferencesAndRebuildsOnDigestChange(t *testing.T) {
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
	searcher := NewStoreSearcher(scripted, emb, nil)
	query := Query{Text: "q", Scopes: []durable.Scope{scope}, Strategy: StrategyHybrid, Limit: 10}
	if _, err := searcher.Search(ctx, query); err != nil {
		t.Fatalf("initial Search: %v", err)
	}
	scripted.put(anchorEventRecord(t, scope, "evt-mut", event.TypeAgentOutput, time.UnixMilli(200), "mut", "mut-v2"))
	page, err := searcher.Search(ctx, query)
	if err != nil || len(page.Refs) == 0 || page.Refs[0].Key != "evt-mut" {
		t.Fatalf("Search after digest change = (%+v, %v), want evt-mut ranked first", page, err)
	}
	if keepCalls := emb.count("keep-v1"); keepCalls != 1 {
		t.Fatalf("unchanged candidate keep-v1 Embed calls = %d, want 1", keepCalls)
	}
	if mutV1Calls := emb.count("mut-v1"); mutV1Calls != 1 {
		t.Fatalf("stale candidate mut-v1 Embed calls = %d, want 1", mutV1Calls)
	}
	if mutV2Calls := emb.count("mut-v2"); mutV2Calls != 1 {
		t.Fatalf("updated candidate mut-v2 Embed calls = %d, want 1", mutV2Calls)
	}

	store := ledger.NewMemoryFactStore()
	withdrawScope := durable.Session(event.Address{AgentID: "agent-withdraw", SessionID: "session-x"})
	records := []durable.FactRecord{
		anchorEventRecord(t, withdrawScope, "evt-keep", event.TypeAgentOutput, time.UnixMilli(100), "keep", "keep-v1"),
		anchorEventRecord(t, withdrawScope, "evt-mut", event.TypeAgentOutput, time.UnixMilli(200), "mut", "mut-v1"),
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append withdrawal records: %v", err)
	}
	withdrawEmb := newTestEmbedder()
	withdrawEmb.setVector("q", []float32{1, 0})
	withdrawEmb.setVector("keep-v1", []float32{0.5, 0.5})
	withdrawEmb.setVector("mut-v1", []float32{0.2, 0.8})
	reader := newCountingFactReader(store)
	withdrawSearcher := NewStoreSearcher(reader, withdrawEmb, nil)
	withdrawQuery := Query{Text: "q", Partitions: []string{"agent-withdraw"}, Strategy: StrategyHybrid, Limit: 10}
	if _, err := withdrawSearcher.Search(ctx, withdrawQuery); err != nil {
		t.Fatalf("initial withdrawal Search: %v", err)
	}
	if got := reader.bodyCount("evt-mut"); got != 1 {
		t.Fatalf("initial body reads of evt-mut = %d, want 1", got)
	}
	reader.withdraw("evt-mut")
	afterWithdraw, err := withdrawSearcher.Search(ctx, withdrawQuery)
	if err != nil || len(afterWithdraw.Refs) != 1 || afterWithdraw.Refs[0].Key != "evt-keep" {
		t.Fatalf("Search after withdrawal = (%+v, %v), want only evt-keep", afterWithdraw, err)
	}
	if got := reader.bodyCount("evt-mut"); got != 1 {
		t.Fatalf("body reads of withdrawn evt-mut after prune = %d, want 1", got)
	}
	keys := cachedKeysOf(withdrawSearcher)
	if len(keys) != 1 || keys[0] != "evt-keep" {
		t.Fatalf("cache after withdrawal = %v, want only evt-keep with no orphan vector", keys)
	}
}

// TestVectorLegRespectsPartitionAuthorizationOnCachedVectors respects partition authorization over cached vectors.
func TestVectorLegRespectsPartitionAuthorizationOnCachedVectors(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	p1 := durable.Session(event.Address{AgentID: "agent-p1", SessionID: "session-x"})
	p2 := durable.Session(event.Address{AgentID: "agent-p2", SessionID: "session-x"})
	if err := store.Append(ctx, anchorEventRecord(t, p1, "evt-p1", event.TypeAgentOutput, time.UnixMilli(100), "p1", "p1-text")); err != nil {
		t.Fatalf("append p1 record: %v", err)
	}
	if err := store.Append(ctx, anchorEventRecord(t, p2, "evt-p2", event.TypeAgentOutput, time.UnixMilli(200), "p2", "p2-text")); err != nil {
		t.Fatalf("append p2 record: %v", err)
	}
	emb := newTestEmbedder()
	emb.setVector("q", []float32{1, 0})
	emb.setVector("p1-text", []float32{0.4, 0.6})
	emb.setVector("p2-text", []float32{1, 0})
	reader := newCountingFactReader(store)
	searcher := NewStoreSearcher(reader, emb, nil)
	if _, err := searcher.Search(ctx, Query{Text: "q", Partitions: []string{"agent-p1", "agent-p2"}, Strategy: StrategyHybrid}); err != nil {
		t.Fatalf("broader Search: %v", err)
	}
	scoped, err := searcher.Search(ctx, Query{Text: "q", Partitions: []string{"agent-p1"}, Strategy: StrategyHybrid})
	if err != nil {
		t.Fatalf("scoped Search: %v", err)
	}
	for _, ref := range scoped.Refs {
		if ref.Key == "evt-p2" {
			t.Fatal("unauthorized partition 2 event leaked through vector cache")
		}
	}
	if got := reader.bodyCount("evt-p2"); got != 1 {
		t.Fatalf("unauthorized partition body reads = %d, want 1 from the broader Search only", got)
	}
}

// TestStoreSearcherSingleScanLockFreeEmbedBoundedCache checks single scan, lock-free embedding and bounded cache size.
func TestStoreSearcherSingleScanLockFreeEmbedBoundedCache(t *testing.T) {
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
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append load records: %v", err)
	}
	reader := newCountingFactReader(store)
	var searcher *StoreSearcher
	emb := newTestEmbedder()
	emb.searcher = &searcher
	searcher = NewStoreSearcher(reader, emb, nil)
	searcher.SetMaxCachedVectors(64)

	res, err := searcher.Search(ctx, Query{
		Text:       "topic",
		Partitions: []string{"agent-load"},
		Strategy:   StrategyHybrid,
		Limit:      10,
	})
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if len(res.Refs) != 10 {
		t.Fatalf("Search refs = %d, want page limit 10", len(res.Refs))
	}
	if emb.sawLockViolation() {
		t.Errorf("Embedder.Embed was invoked while StoreSearcher.mu was locked")
	}
	if got := reader.scanCount(); got != 1 {
		t.Errorf("Scan call count = %d, want 1 single-pass scan", got)
	}
	_, _, _, bodies := reader.snapshot()
	totalReads := 0
	for _, count := range bodies {
		totalReads += count
	}
	if totalReads != total {
		t.Errorf("total candidate body reads = %d, want %d (one per candidate)", totalReads, total)
	}
	for key, count := range bodies {
		if count != 1 {
			t.Errorf("candidate %s body read %d times in one Search, want 1", key, count)
		}
	}
	if gotLen := searcher.vectors.size(); gotLen == 0 || gotLen > 64 {
		t.Errorf("cached vector count after %d events = %d, want 1..64", total, gotLen)
	}
}

// TestStoreSearcherSinglePassFusesSummaryAndContentWithoutLockViolation fuses summary and content in one pass without a lock violation.
func TestStoreSearcherSinglePassFusesSummaryAndContentWithoutLockViolation(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-x"})
	base := time.UnixMilli(50)
	records := []durable.FactRecord{
		anchorEventRecord(t, scope, "evt-summary-hit", event.TypeAgentOutput, base.Add(50*time.Millisecond), "Alpha Topic Summary", "body without needle"),
		anchorEventRecord(t, scope, "evt-content-hit", event.TypeAgentOutput, base.Add(150*time.Millisecond), "plain summary", "contains ALPHA topic in content"),
		anchorEventRecord(t, scope, "evt-vector-only", event.TypeAgentOutput, base, "no keyword", "semantic match"),
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append single-pass records: %v", err)
	}
	reader := newCountingFactReader(store)
	var searcher *StoreSearcher
	emb := newTestEmbedder()
	emb.searcher = &searcher
	searcher = NewStoreSearcher(reader, emb, nil)

	if _, err := searcher.Search(ctx, Query{Text: "alpha", Partitions: []string{"agent-a"}, Strategy: StrategyVectorOnly}); !errors.Is(err, ErrStrategyUnwired) {
		t.Fatalf("Search(vector_only) = %v, want ErrStrategyUnwired", err)
	}
	if _, err := searcher.Search(ctx, Query{Text: "alpha", Partitions: []string{"agent-a"}, Strategy: Strategy("custom")}); !errors.Is(err, ErrStrategyUnknown) {
		t.Fatalf("Search(unknown) = %v, want ErrStrategyUnknown", err)
	}
	if got := reader.scanCount(); got != 0 {
		t.Fatalf("rejected strategies triggered %d scans, want 0", got)
	}
	res, err := searcher.Search(ctx, Query{Text: "alpha", Partitions: []string{"agent-a"}, Strategy: StrategyHybrid, Limit: 10})
	if err != nil {
		t.Fatalf("single-pass hybrid Search: %v", err)
	}
	if got := reader.scanCount(); got != 1 {
		t.Fatalf("Scan calls = %d, want 1", got)
	}
	if emb.sawLockViolation() {
		t.Fatal("Embedder.Embed invoked while holding StoreSearcher.mu")
	}
	if !carriesKey(res.Refs, "evt-summary-hit") || !carriesKey(res.Refs, "evt-content-hit") {
		t.Fatalf("hybrid refs = %v, want both summary-matched and content-matched keys", keysOf(res.Refs))
	}

	emb.mu.Lock()
	emb.searcher = nil
	emb.mu.Unlock()
	searcher.SetMaxCachedVectors(4)
	concurrent := make([]durable.FactRecord, 0, 8)
	for i := 0; i < 8; i++ {
		key := event.EventID(fmt.Sprintf("conc-%02d", i))
		concurrent = append(concurrent, anchorEventRecord(t, scope, key, event.TypeAgentOutput, base.Add(time.Duration(250+i)*time.Millisecond), "alpha concurrent", fmt.Sprintf("alpha concurrent %d", i)))
	}
	if err := store.Append(ctx, concurrent...); err != nil {
		t.Fatalf("append concurrent records: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for step := 0; step < 5; step++ {
				if id%2 == 0 && step == 2 {
					reader.withdraw(event.EventID(fmt.Sprintf("conc-%02d", id)))
				}
				if _, searchErr := searcher.Search(ctx, Query{
					Text:       "alpha",
					Partitions: []string{"agent-a"},
					Since:      time.UnixMilli(100),
					Until:      time.UnixMilli(400),
					Strategy:   StrategyHybrid,
					Limit:      5,
				}); searchErr != nil {
					t.Errorf("concurrent Search(%d,%d): %v", id, step, searchErr)
				}
			}
		}(g)
	}
	wg.Wait()
	if got := searcher.vectors.size(); got > 4 {
		t.Fatalf("vector cache size after concurrent bounded searches = %d, want <= 4", got)
	}
}
