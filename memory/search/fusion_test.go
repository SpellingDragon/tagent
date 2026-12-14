// 契约: docs/wiki/memory/memory-architecture.md#inmemory-retrieval
package search

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// countingVectorSource serves partitioned event references and mutable text so
// cache reuse, eviction on withdrawal and digest invalidation are measurable.
type countingVectorSource struct {
	mu    sync.Mutex
	refs  []memory.EventReference
	texts map[event.EventID]string
	parts map[event.EventID]int
}

func (s *countingVectorSource) QueryEvents(_ context.Context, opts memory.QueryOptions) ([]memory.EventReference, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	allowed := map[int]bool{}
	for _, p := range opts.PartitionIDs {
		allowed[p] = true
	}
	var out []memory.EventReference
	for _, ref := range s.refs {
		if len(allowed) > 0 && !allowed[s.parts[ref.Key]] {
			continue
		}
		if opts.Keyword != "" {
			txt := s.texts[ref.Key]
			if txt != opts.Keyword {
				continue
			}
		}
		out = append(out, ref)
	}
	if opts.Limit > 0 && opts.Limit < len(out) {
		out = out[:opts.Limit]
	}
	return out, nil
}

func (s *countingVectorSource) Reference(key event.EventID) (ledger.OriginalRef, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ref := range s.refs {
		if ref.Key == key {
			return ledger.OriginalRef{Key: key}, true
		}
	}
	return ledger.OriginalRef{}, false
}

func (s *countingVectorSource) Text(key event.EventID) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	txt, ok := s.texts[key]
	return txt, ok
}

// countingEmbedder counts how many times Embed runs per distinct text.
type countingEmbedder struct {
	mu      sync.Mutex
	vectors map[string][]float32
	calls   map[string]int
	fail    bool
}

func (e *countingEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls[text]++
	if e.fail {
		return nil, errors.New("embedder unavailable")
	}
	if vec, ok := e.vectors[text]; ok {
		return append([]float32(nil), vec...), nil
	}
	return []float32{1, 0}, nil
}

func (e *countingEmbedder) totalCandidateCalls(candidates ...string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	sum := 0
	for _, c := range candidates {
		sum += e.calls[c]
	}
	return sum
}

// TestVectorLegCachesImmutableCandidateEmbeddingsAcrossQueries checks that repeated hybrid searches reuse cached embeddings for unchanged live events.
func TestVectorLegCachesImmutableCandidateEmbeddingsAcrossQueries(t *testing.T) {
	source := &countingVectorSource{
		refs: []memory.EventReference{
			{Key: "evt-1", Summary: "alpha"},
			{Key: "evt-2", Summary: "beta"},
			{Key: "evt-3", Summary: "gamma"},
		},
		texts: map[event.EventID]string{
			"evt-1": "candidate-alpha",
			"evt-2": "candidate-beta",
			"evt-3": "candidate-gamma",
		},
		parts: map[event.EventID]int{"evt-1": memory.PartitionIDFromName("1"), "evt-2": memory.PartitionIDFromName("1"), "evt-3": memory.PartitionIDFromName("1")},
	}
	emb := &countingEmbedder{
		vectors: map[string][]float32{
			"query-one":       {1, 0},
			"query-two":       {0, 1},
			"candidate-alpha": {0.9, 0.1},
			"candidate-beta":  {0.1, 0.9},
			"candidate-gamma": {0.6, 0.6},
		},
		calls: map[string]int{},
	}
	searcher := NewStoreSearcher(source, emb)

	ctx := context.Background()
	first, err := searcher.Search(ctx, Query{Text: "query-one", Partitions: []string{"1"}, Strategy: StrategyHybrid})
	if err != nil || len(first.Refs) == 0 {
		t.Fatalf("first Search = (%+v, %v), want hits", first, err)
	}
	if got := emb.totalCandidateCalls("candidate-alpha", "candidate-beta", "candidate-gamma"); got != 3 {
		t.Fatalf("first query candidate Embed calls = %d, want 3", got)
	}

	second, err := searcher.Search(ctx, Query{Text: "query-two", Partitions: []string{"1"}, Strategy: StrategyHybrid})
	if err != nil || len(second.Refs) == 0 {
		t.Fatalf("second Search = (%+v, %v), want hits", second, err)
	}
	if got := emb.totalCandidateCalls("candidate-alpha", "candidate-beta", "candidate-gamma"); got != 3 {
		t.Fatalf("after second query candidate Embed calls = %d, want 3 (0 re-embeds for cached immutable candidates)", got)
	}
	if second.Refs[0].Key != "evt-2" {
		t.Fatalf("second query top hit = %s, want evt-2 matching query-two vector", second.Refs[0].Key)
	}
}

// TestVectorLegDegradesCleanlyWhenEmbedderFails checks that embedder failure degrades to keyword results without poisoning the derived cache.
func TestVectorLegDegradesCleanlyWhenEmbedderFails(t *testing.T) {
	source := &countingVectorSource{
		refs:  []memory.EventReference{{Key: "evt-k", Summary: "needle"}},
		texts: map[event.EventID]string{"evt-k": "needle"},
		parts: map[event.EventID]int{"evt-k": memory.PartitionIDFromName("1")},
	}
	emb := &countingEmbedder{
		vectors: map[string][]float32{"needle": {1, 0}},
		calls:   map[string]int{},
		fail:    true,
	}
	searcher := NewStoreSearcher(source, emb)
	page, err := searcher.Search(context.Background(), Query{Text: "needle", Partitions: []string{"1"}, Strategy: StrategyHybrid})
	if err != nil || len(page.Refs) != 1 || page.Refs[0].Key != "evt-k" {
		t.Fatalf("degraded Search = (%+v, %v), want keyword hit evt-k", page, err)
	}
}

// TestVectorLegEvictsWithdrawnReferencesAndRebuildsOnDigestChange checks digest invalidation and withdrawal eviction in vector cache.
func TestVectorLegEvictsWithdrawnReferencesAndRebuildsOnDigestChange(t *testing.T) {
	source := &countingVectorSource{
		refs: []memory.EventReference{
			{Key: "evt-keep", Summary: "keep"},
			{Key: "evt-mut", Summary: "mut"},
		},
		texts: map[event.EventID]string{
			"evt-keep": "keep-v1",
			"evt-mut":  "mut-v1",
		},
		parts: map[event.EventID]int{"evt-keep": memory.PartitionIDFromName("1"), "evt-mut": memory.PartitionIDFromName("1")},
	}
	emb := &countingEmbedder{
		vectors: map[string][]float32{
			"q":       {1, 0},
			"keep-v1": {0.5, 0.5},
			"mut-v1":  {0.2, 0.8},
			"mut-v2":  {0.99, 0.01},
		},
		calls: map[string]int{},
	}
	searcher := NewStoreSearcher(source, emb)
	ctx := context.Background()
	if _, err := searcher.Search(ctx, Query{Text: "q", Partitions: []string{"1"}, Strategy: StrategyHybrid}); err != nil {
		t.Fatalf("initial Search: %v", err)
	}

	source.mu.Lock()
	source.texts["evt-mut"] = "mut-v2"
	source.mu.Unlock()

	page, err := searcher.Search(ctx, Query{Text: "q", Partitions: []string{"1"}, Strategy: StrategyHybrid})
	if err != nil || len(page.Refs) == 0 || page.Refs[0].Key != "evt-mut" {
		t.Fatalf("Search after digest change = (%+v, %v), want evt-mut ranked first", page, err)
	}
	if keepCalls := emb.totalCandidateCalls("keep-v1"); keepCalls != 1 {
		t.Fatalf("unchanged candidate keep-v1 Embed calls = %d, want 1", keepCalls)
	}
	if mutV2Calls := emb.totalCandidateCalls("mut-v2"); mutV2Calls != 1 {
		t.Fatalf("updated candidate mut-v2 Embed calls = %d, want 1", mutV2Calls)
	}

	source.mu.Lock()
	source.refs = source.refs[:1]
	source.mu.Unlock()

	afterWithdraw, err := searcher.Search(ctx, Query{Text: "q", Partitions: []string{"1"}, Strategy: StrategyHybrid})
	if err != nil || len(afterWithdraw.Refs) != 1 || afterWithdraw.Refs[0].Key != "evt-keep" {
		t.Fatalf("Search after withdrawal = (%+v, %v), want only evt-keep", afterWithdraw, err)
	}
}

// TestVectorLegRespectsPartitionAuthorizationOnCachedVectors checks partition authorization filtering over cached embeddings.
func TestVectorLegRespectsPartitionAuthorizationOnCachedVectors(t *testing.T) {
	source := &countingVectorSource{
		refs: []memory.EventReference{
			{Key: "evt-p1", Summary: "p1"},
			{Key: "evt-p2", Summary: "p2"},
		},
		texts: map[event.EventID]string{"evt-p1": "p1-text", "evt-p2": "p2-text"},
		parts: map[event.EventID]int{"evt-p1": memory.PartitionIDFromName("1"), "evt-p2": memory.PartitionIDFromName("2")},
	}
	emb := &countingEmbedder{
		vectors: map[string][]float32{"q": {1, 0}, "p1-text": {0.4, 0.6}, "p2-text": {1, 0}},
		calls:   map[string]int{},
	}
	searcher := NewStoreSearcher(source, emb)
	ctx := context.Background()
	_, _ = searcher.Search(ctx, Query{Text: "q", Partitions: []string{"1", "2"}, Strategy: StrategyHybrid})
	scoped, err := searcher.Search(ctx, Query{Text: "q", Partitions: []string{"1"}, Strategy: StrategyHybrid})
	if err != nil {
		t.Fatalf("scoped Search: %v", err)
	}
	for _, r := range scoped.Refs {
		if r.Key == "evt-p2" {
			t.Fatal("unauthorized partition 2 event leaked through vector cache")
		}
	}
}

// TestStoreSearcherSinglePassFusesSummaryAndContentWithoutLockViolation checks single-pass summary/text matching, strategy refusal and concurrent search safety.
func TestStoreSearcherSinglePassFusesSummaryAndContentWithoutLockViolation(t *testing.T) {
	ctx := context.Background()
	src := newCountingQuerySource()
	src.add("evt-summary-hit", "p1", 100, "body without needle")
	src.refs[0].Summary = "Alpha Topic Summary"
	src.add("evt-content-hit", "p1", 200, "contains ALPHA topic in content")
	src.refs[1].Summary = "plain summary"
	src.add("evt-vector-only", "p1", 50, "semantic match")
	src.refs[2].Summary = "no keyword"

	var searcher *StoreSearcher
	emb := &deterministicEmbedder{searcher: &searcher, calls: map[string]int{}}
	searcher = NewStoreSearcher(src, emb)

	if _, err := searcher.Search(ctx, Query{Text: "alpha", Partitions: []string{"p1"}, Strategy: StrategyVectorOnly}); !errors.Is(err, ErrStrategyUnwired) {
		t.Fatalf("Search(vector_only) = %v, want ErrStrategyUnwired", err)
	}
	if _, err := searcher.Search(ctx, Query{Text: "alpha", Partitions: []string{"p1"}, Strategy: Strategy("custom")}); !errors.Is(err, ErrStrategyUnknown) {
		t.Fatalf("Search(unknown) = %v, want ErrStrategyUnknown", err)
	}
	if src.queryCalls != 0 {
		t.Fatalf("rejected strategies triggered %d QueryEvents calls, want 0", src.queryCalls)
	}

	res, err := searcher.Search(ctx, Query{Text: "alpha", Partitions: []string{"p1"}, Strategy: StrategyHybrid, Limit: 10})
	if err != nil {
		t.Fatalf("single-pass hybrid Search: %v", err)
	}
	if src.queryCalls != 1 {
		t.Fatalf("QueryEvents calls = %d, want 1", src.queryCalls)
	}
	if emb.lockViolation {
		t.Fatal("Embedder.Embed invoked while holding StoreSearcher.mu")
	}
	if !carriesKey(res.Refs, "evt-summary-hit") || !carriesKey(res.Refs, "evt-content-hit") {
		t.Fatalf("hybrid refs = %v, want both summary-matched and content-matched keys", keysOf(res.Refs))
	}

	searcher.setMaxCachedVectors(4)
	for i := 0; i < 8; i++ {
		src.add(event.EventID(fmt.Sprintf("conc-%02d", i)), "p1", int64(300+i), fmt.Sprintf("alpha concurrent %d", i))
	}

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for step := 0; step < 5; step++ {
				if id%2 == 0 && step == 2 {
					src.withdraw(event.EventID(fmt.Sprintf("conc-%02d", id)))
				}
				if _, searchErr := searcher.Search(ctx, Query{
					Text:       "alpha",
					Partitions: []string{"p1"},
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

	if got := cachedVectorCount(t, searcher); got > 4 {
		t.Fatalf("cachedVectorCount after concurrent bounded searches = %d, want <= 4", got)
	}
}
