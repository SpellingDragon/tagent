package search

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// TestStoreIndexBoundedLRUCacheEvictsOldestEntry pins fixed-capacity LRU eviction ordering and digest invalidation.
func TestStoreIndexBoundedLRUCacheEvictsOldestEntry(t *testing.T) {
	scope := durable.Session(event.Address{AgentID: "agent-lru", SessionID: "s1"})
	cache := newBoundedVectorCache(3)
	d1 := [32]byte{1}
	d2 := [32]byte{2}
	d3 := [32]byte{3}
	d4 := [32]byte{4}
	k1 := vectorCacheKey{scope: scope, id: "k1"}
	k2 := vectorCacheKey{scope: scope, id: "k2"}
	k3 := vectorCacheKey{scope: scope, id: "k3"}
	k4 := vectorCacheKey{scope: scope, id: "k4"}

	cache.put(k1, d1, []float32{1, 0})
	cache.put(k2, d2, []float32{0, 1})
	cache.put(k3, d3, []float32{1, 1})
	if _, ok := cache.get(k1, d1); !ok {
		t.Fatal("expected k1 cache hit")
	}
	cache.put(k4, d4, []float32{0.5, 0.5})
	if cache.size() != 3 {
		t.Fatalf("cache size = %d, want 3", cache.size())
	}
	if _, ok := cache.get(k2, d2); ok {
		t.Fatal("expected k2 evicted as oldest entry")
	}
	if _, ok := cache.get(k1, d1); !ok {
		t.Fatal("expected recently accessed k1 retained")
	}
	if _, ok := cache.get(k3, [32]byte{9}); ok {
		t.Fatal("expected digest mismatch miss for k3")
	}
	if cache.size() != 2 {
		t.Fatalf("cache size after digest eviction = %d, want 2", cache.size())
	}
}

// TestStoreIndexPaginationCursorBindingAndOverflowClamp checks deep pagination, cursor binding, and overflow clamping.
func TestStoreIndexPaginationCursorBindingAndOverflowClamp(t *testing.T) {
	ctx := context.Background()
	const total = 26
	base := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-page", SessionID: "session-page"})
	other := durable.Session(event.Address{AgentID: "agent-other", SessionID: "session-other"})
	emb := newTestEmbedder()
	emb.setVector("pagetopic", []float32{1, 0})
	records := make([]durable.FactRecord, 0, total)
	expected := make([]event.EventID, 0, total)
	for i := 0; i < total; i++ {
		key := event.EventID(fmt.Sprintf("page-%02d", i))
		text := fmt.Sprintf("pagetopic entry %02d", i)
		records = append(records, anchorEventRecord(t, scope, key, event.TypeAgentOutput, base.Add(time.Duration(i)*time.Second), text, text))
		emb.setVector(text, []float32{1, float32(total-1-i) * 0.01})
		expected = append(expected, key)
	}
	mustAppend(t, store, scope, records...)
	idx := NewStoreIndex(store, emb, nil)

	pageOneQuery := Query{Text: "pagetopic", Strategy: StrategyHybrid, Limit: 20}
	pageOne, cursorOne, err := idx.Search(ctx, []durable.Scope{scope}, pageOneQuery)
	if err != nil {
		t.Fatalf("first page Search: %v", err)
	}
	if len(pageOne) != 20 || cursorOne == "" {
		t.Fatalf("first page = (%d hits, cursor=%q), want (20, non-empty)", len(pageOne), cursorOne)
	}

	for name, tc := range map[string]struct {
		scopes []durable.Scope
		query  Query
	}{
		"text":     {scopes: []durable.Scope{scope}, query: Query{Text: "other", Strategy: StrategyHybrid, Cursor: cursorOne, Limit: 10}},
		"strategy": {scopes: []durable.Scope{scope}, query: Query{Text: "pagetopic", Strategy: StrategyKeywordOnly, Cursor: cursorOne, Limit: 10}},
		"scopes":   {scopes: []durable.Scope{scope, other}, query: Query{Text: "pagetopic", Strategy: StrategyHybrid, Cursor: cursorOne, Limit: 10}},
		"malform":  {scopes: []durable.Scope{scope}, query: Query{Text: "pagetopic", Strategy: StrategyHybrid, Cursor: "!!!", Limit: 10}},
	} {
		if _, _, err := idx.Search(ctx, tc.scopes, tc.query); !errors.Is(err, ErrCursorUnbound) {
			t.Errorf("tampered cursor %s error = %v, want ErrCursorUnbound", name, err)
		}
	}

	pageTwoQuery := Query{Text: "pagetopic", Strategy: StrategyHybrid, Cursor: cursorOne, Limit: 10}
	pageTwo, cursorTwo, err := idx.Search(ctx, []durable.Scope{scope}, pageTwoQuery)
	if err != nil {
		t.Fatalf("second page Search: %v", err)
	}
	if len(pageTwo) != total-20 || cursorTwo != "" {
		t.Fatalf("second page = (%d hits, cursor=%q), want (%d, empty)", len(pageTwo), cursorTwo, total-20)
	}
	seen := map[event.EventID]bool{}
	for _, key := range append(hitKeysOf(pageOne), hitKeysOf(pageTwo)...) {
		if seen[key] {
			t.Errorf("duplicate key %s across pages", key)
		}
		seen[key] = true
	}
	for _, key := range expected {
		if !seen[key] {
			t.Errorf("missing key %s across pages", key)
		}
	}

	huge, hugeCursor, err := searchNoPanic(idx, ctx, []durable.Scope{scope}, Query{Text: "pagetopic", Strategy: StrategyHybrid, Limit: math.MaxInt})
	if err != nil || len(huge) != total || hugeCursor != "" {
		t.Fatalf("huge Limit Search = (%d, %q, %v), want (%d, empty, nil)", len(huge), hugeCursor, err, total)
	}

	extremeSig := idx.signature(Query{Text: "pagetopic", Strategy: StrategyHybrid, Limit: 5}, []durable.Scope{scope})
	extremeCursor := encodeCursor(cursorToken{Offset: math.MaxInt, Sig: extremeSig})
	extreme, _, err := searchNoPanic(idx, ctx, []durable.Scope{scope}, Query{
		Text:     "pagetopic",
		Strategy: StrategyHybrid,
		Cursor:   extremeCursor,
		Limit:    5,
	})
	if err != nil || len(extreme) != 0 {
		t.Fatalf("max-offset cursor Search = (%d, %v), want (0, nil)", len(extreme), err)
	}

	projection := replay.NewReplayProjection()
	for i := 0; i < 3; i++ {
		projection.Append(ctx, replay.ProjectionEntry{
			Key:     event.EventID(fmt.Sprintf("replay-huge-%d", i)),
			Type:    event.TypeAgentOutput,
			Summary: "summary",
			Content: strings.Repeat("r", 200),
			Time:    base,
		})
	}
	for _, budget := range []int{math.MaxInt, math.MaxInt/4 + 1, math.MaxInt / 4, math.MaxInt / 2} {
		assembled, err := assembleNoPanic(projection, ctx, budget)
		if err != nil || len(assembled) != 3 {
			t.Errorf("AssembleBudget(%d) = (%d, %v), want (3, nil)", budget, len(assembled), err)
		}
	}
	if prefixed, err := assemblePrefixNoPanic(projection, ctx, math.MaxInt, 2); err != nil || len(prefixed) != 2 {
		t.Errorf("AssembleBudgetPrefix(math.MaxInt, 2) = (%d, %v), want (2, nil)", len(prefixed), err)
	}
}

// TestSearchPackagePurityNoRetiredStructures asserts production files carry no CMS, SLRU, or retired ledger symbols and expose MemoryIndex.
func TestSearchPackagePurityNoRetiredStructures(t *testing.T) {
	forbidden := []string{
		"frequencySketch",
		"newFrequencySketch",
		"sketchSeeds",
		"scanResistantVectorCache",
		"probationOrder",
		"protectedOrder",
		"RotateToHistory",
		"ReadSlice",
		"ScopeLister",
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	prodFiles := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		prodFiles++
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		text := string(raw)
		for _, token := range forbidden {
			if strings.Contains(text, token) {
				t.Errorf("production file %s contains forbidden token %q", name, token)
			}
		}
	}
	if prodFiles == 0 {
		t.Fatal("no production Go files found in memory/search")
	}

	portText, err := os.ReadFile(filepath.Clean("port.go"))
	if err != nil {
		t.Fatalf("ReadFile(port.go): %v", err)
	}
	for _, token := range []string{"type MemoryIndex interface", "func HydrateAuthorizedHits(", "type IndexHit struct", "type HydratedHit struct"} {
		if !strings.Contains(string(portText), token) {
			t.Errorf("port.go missing required contract token %q", token)
		}
	}
	storeText, err := os.ReadFile(filepath.Clean("store_searcher.go"))
	if err != nil {
		t.Fatalf("ReadFile(store_searcher.go): %v", err)
	}
	if !strings.Contains(string(storeText), "func NewStoreIndex(") {
		t.Error("store_searcher.go missing required symbol func NewStoreIndex(")
	}
}

func searchNoPanic(idx *StoreIndex, ctx context.Context, scopes []durable.Scope, q Query) (hits []IndexHit, next Cursor, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("Search panicked: %v", recovered)
		}
	}()
	return idx.Search(ctx, scopes, q)
}

func assembleNoPanic(projection *replay.ReplayProjection, ctx context.Context, budget int) (entries []replay.ProjectionEntry, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("AssembleBudget panicked: %v", recovered)
		}
	}()
	return projection.AssembleBudget(ctx, budget)
}

func assemblePrefixNoPanic(projection *replay.ReplayProjection, ctx context.Context, budget, prefix int) (entries []replay.ProjectionEntry, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("AssembleBudgetPrefix panicked: %v", recovered)
		}
	}()
	return projection.AssembleBudgetPrefix(ctx, budget, prefix)
}
