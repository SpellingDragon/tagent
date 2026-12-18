package search

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// TestStoreSearcherVectorCacheDemotesColdProtectedOnWorkingSetShift pins the two-segment SLRU vector cache and dynamic pagination window.
func TestStoreSearcherVectorCacheDemotesColdProtectedOnWorkingSetShift(t *testing.T) {
	verifyCacheDemotesColdProtected(t)

	ctx := context.Background()
	const capacity = 8
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	store := ledger.NewMemoryFactStore()
	oldScope := durable.Session(event.Address{AgentID: "agent-slru", SessionID: "session-old"})
	newScope := durable.Session(event.Address{AgentID: "agent-slru", SessionID: "session-new"})
	emb := newTestEmbedder()
	emb.setVector("oldtopic", []float32{1, 0})
	emb.setVector("newtopic", []float32{1, 0})

	oldKeys := make([]event.EventID, 0, capacity)
	oldRecords := make([]durable.FactRecord, 0, capacity)
	for i := 0; i < capacity; i++ {
		key := event.EventID(fmt.Sprintf("old-%02d", i))
		text := fmt.Sprintf("oldtopic candidate %02d", i)
		at := base.Add(time.Duration(i) * time.Second)
		oldKeys = append(oldKeys, key)
		oldRecords = append(oldRecords, anchorEventRecord(t, oldScope, key, event.TypeAgentOutput, at, text, text))
		emb.setVector(text, []float32{1, float32(i) * 0.01})
	}
	newKeys := make([]event.EventID, 0, capacity)
	newRecords := make([]durable.FactRecord, 0, capacity)
	for i := 0; i < capacity; i++ {
		key := event.EventID(fmt.Sprintf("new-%02d", i))
		text := fmt.Sprintf("newtopic candidate %02d", i)
		at := base.Add(time.Hour + time.Duration(i)*time.Second)
		newKeys = append(newKeys, key)
		newRecords = append(newRecords, anchorEventRecord(t, newScope, key, event.TypeAgentOutput, at, text, text))
		emb.setVector(text, []float32{1, float32(i) * 0.01})
	}
	if err := store.Append(ctx, oldRecords...); err != nil {
		t.Fatalf("append old SLRU records: %v", err)
	}
	if err := store.Append(ctx, newRecords...); err != nil {
		t.Fatalf("append new SLRU records: %v", err)
	}
	searcher := NewStoreSearcher(store, emb, nil)
	searcher.SetMaxCachedVectors(capacity)
	oldQuery := Query{Text: "oldtopic", Scopes: []durable.Scope{oldScope}, Strategy: StrategyHybrid, Limit: capacity}
	newQuery := Query{Text: "newtopic", Scopes: []durable.Scope{newScope}, Strategy: StrategyHybrid, Limit: capacity}

	for round := 0; round < 2; round++ {
		res, err := searcher.Search(ctx, oldQuery)
		if err != nil {
			t.Fatalf("old working-set round %d Search: %v", round, err)
		}
		if len(res.Refs) != capacity {
			t.Fatalf("old working-set round %d refs = %d, want %d", round, len(res.Refs), capacity)
		}
		if got := searcher.vectors.size(); got > capacity {
			t.Fatalf("cache size after old round %d = %d, want <= %d", round, got, capacity)
		}
	}
	oldCached := cachedKeysOf(searcher)
	if len(oldCached) != capacity {
		t.Fatalf("cache holds %d keys after old warmup, want %d", len(oldCached), capacity)
	}
	if len(protectedKeysOf(searcher)) == 0 {
		t.Fatal("cache holds no protected entries after old working-set warmup")
	}

	embedCounts := make([]int, 0, capacity)
	for round := 0; round < 6; round++ {
		before := candidateEmbedCalls(emb, "newtopic candidate ", capacity)
		res, err := searcher.Search(ctx, newQuery)
		if err != nil {
			t.Fatalf("new working-set round %d Search: %v", round, err)
		}
		if len(res.Refs) != capacity {
			t.Fatalf("new working-set round %d refs = %d, want %d", round, len(res.Refs), capacity)
		}
		after := candidateEmbedCalls(emb, "newtopic candidate ", capacity)
		embedCounts = append(embedCounts, after-before)
		if got := searcher.vectors.size(); got > capacity {
			t.Errorf("cache size after new round %d = %d, want <= %d", round, got, capacity)
		}
		if round == 1 {
			newCached := 0
			for _, key := range cachedKeysOf(searcher) {
				if containsKey(newKeys, key) {
					newCached++
				}
			}
			if newCached == 0 {
				t.Errorf("new working-set round %d admitted %d new vectors, want the new working set to enter the cache", round, newCached)
			}
		}
		if round == 2 {
			newProtected := 0
			oldCachedNow := 0
			for _, entry := range searcher.vectors.snapshot() {
				if containsKey(newKeys, entry.key) && !entry.probation {
					newProtected++
				}
				if containsKey(oldKeys, entry.key) {
					oldCachedNow++
				}
			}
			if newProtected == 0 {
				t.Errorf("new working-set round %d promoted %d new vectors to protected, want hot candidates promoted", round, newProtected)
			}
			if oldCachedNow >= len(oldCached) {
				t.Errorf("old cache entries after new round %d = %d, want fewer than initial %d as cold protected demote", round, oldCachedNow, len(oldCached))
			}
		}
	}
	for _, key := range cachedKeysOf(searcher) {
		if containsKey(oldKeys, key) {
			t.Errorf("cold old vector %s is still cached after the new working set warmed", key)
		}
	}
	cached := cachedKeysOf(searcher)
	for _, key := range newKeys {
		if !containsKey(cached, key) {
			t.Errorf("new working-set vector %s is missing from the cache after warmup", key)
		}
	}
	newProtected := 0
	for _, entry := range searcher.vectors.snapshot() {
		if containsKey(newKeys, entry.key) && !entry.probation {
			newProtected++
		}
	}
	if newProtected == 0 {
		t.Error("new working-set vectors were never promoted to protected")
	}
	if embedCounts[0] != capacity {
		t.Errorf("first new-working-set round embedded %d candidates, want %d misses", embedCounts[0], capacity)
	}
	if embedCounts[len(embedCounts)-1] != 0 {
		t.Errorf("steady-state new-working-set round embedded %d candidates, want 0 with full cache reuse (counts=%v)", embedCounts[len(embedCounts)-1], embedCounts)
	}
	if embedCounts[0] <= embedCounts[len(embedCounts)-1] {
		t.Errorf("new working-set embed counts = %v, want hit rate to improve over rounds", embedCounts)
	}

	verifyDynamicLegPagination(t, ctx)
}

// verifyCacheDemotesColdProtected exercises one cache directly: after
// probation hits fill protected capacity, promoting one more probation entry
// demotes the coldest protected entry back to probation.
func verifyCacheDemotesColdProtected(t *testing.T) {
	t.Helper()
	cache := newScanResistantVectorCache(4)
	cache.beginSearch()
	keys := []event.EventID{"slru-a", "slru-b", "slru-c", "slru-d"}
	for _, key := range keys {
		if !cache.put(key, durable.Scope{}, [32]byte{}, []float32{1, 0}, false) {
			t.Fatalf("seed put of %s was refused with free capacity", key)
		}
	}
	for _, key := range keys[:3] {
		if _, ok := cache.get(key, [32]byte{}); !ok {
			t.Fatalf("seeded probe %s missed the cache", key)
		}
	}
	if _, ok := cache.get(keys[3], [32]byte{}); !ok {
		t.Fatalf("seeded probe %s missed the cache", keys[3])
	}
	states := map[event.EventID]bool{}
	for _, entry := range cache.snapshot() {
		states[entry.key] = entry.probation
	}
	if !states[keys[0]] {
		t.Errorf("cold protected %s stayed protected after a probation hit filled protected capacity, want demotion to probation", keys[0])
	}
	if states[keys[3]] {
		t.Errorf("hot probation %s stayed in probation after its hit, want promotion to protected", keys[3])
	}
	if got := cache.size(); got > 4 {
		t.Errorf("cache size after promotion and demotion = %d, want <= 4", got)
	}
}

// verifyDynamicLegPagination checks Limit > DefaultLimit and deep cursor pages
// keep every legal hit with deterministic ordering across reruns.
func verifyDynamicLegPagination(t *testing.T, ctx context.Context) {
	t.Helper()
	const total = 26
	base := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-page", SessionID: "session-page"})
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
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append pagination records: %v", err)
	}
	searcher := NewStoreSearcher(store, emb, nil)

	wideQuery := Query{Text: "pagetopic", Scopes: []durable.Scope{scope}, Strategy: StrategyHybrid, Limit: 25}
	wideFirst, err := searcher.Search(ctx, wideQuery)
	if err != nil {
		t.Fatalf("Limit 25 Search: %v", err)
	}
	if len(wideFirst.Refs) != 25 {
		t.Errorf("Limit 25 Search refs = %d, want 25 (dynamic leg bound must not stop at DefaultLimit 20)", len(wideFirst.Refs))
	}
	if wideFirst.NextCursor == "" {
		t.Error("Limit 25 Search handed out no NextCursor with one reference still behind the page")
	}
	wideSecond, err := searcher.Search(ctx, wideQuery)
	if err != nil {
		t.Fatalf("repeated Limit 25 Search: %v", err)
	}
	if got, want := keysOf(wideSecond.Refs), keysOf(wideFirst.Refs); !sameKeys(got, want) {
		t.Errorf("repeated Limit 25 Search order = %v, want deterministic %v", got, want)
	}

	pageOneQuery := Query{Text: "pagetopic", Scopes: []durable.Scope{scope}, Strategy: StrategyHybrid, Limit: 20}
	pageOne, err := searcher.Search(ctx, pageOneQuery)
	if err != nil {
		t.Fatalf("first page Search: %v", err)
	}
	if len(pageOne.Refs) != 20 {
		t.Fatalf("first page refs = %d, want 20", len(pageOne.Refs))
	}
	if pageOne.NextCursor == "" {
		t.Fatal("first page handed out no NextCursor for the remaining references")
	}
	pageTwoQuery := Query{Text: "pagetopic", Scopes: []durable.Scope{scope}, Strategy: StrategyHybrid, Cursor: pageOne.NextCursor, Limit: 10}
	pageTwo, err := searcher.Search(ctx, pageTwoQuery)
	if err != nil {
		t.Fatalf("deep cursor page Search: %v", err)
	}
	if len(pageTwo.Refs) != total-20 {
		t.Errorf("deep cursor page refs = %d, want %d after offset 20", len(pageTwo.Refs), total-20)
	}
	if pageTwo.NextCursor != "" {
		t.Errorf("deep cursor page handed out NextCursor %q on the last page, want empty", pageTwo.NextCursor)
	}
	seen := map[event.EventID]bool{}
	ordered := make([]event.EventID, 0, total)
	for _, ref := range append(keysOf(pageOne.Refs), keysOf(pageTwo.Refs)...) {
		if seen[ref] {
			t.Errorf("paginated traversal returned duplicate key %s", ref)
		}
		seen[ref] = true
		ordered = append(ordered, ref)
	}
	if len(ordered) != total {
		t.Errorf("paginated traversal covered %d keys, want %d", len(ordered), total)
	}
	for _, key := range expected {
		if !seen[key] {
			t.Errorf("paginated traversal missed key %s", key)
		}
	}

	pageOneAgain, err := searcher.Search(ctx, pageOneQuery)
	if err != nil {
		t.Fatalf("repeated first page Search: %v", err)
	}
	pageTwoAgain, err := searcher.Search(ctx, pageTwoQuery)
	if err != nil {
		t.Fatalf("repeated deep cursor page Search: %v", err)
	}
	if got, want := keysOf(pageOneAgain.Refs), keysOf(pageOne.Refs); !sameKeys(got, want) {
		t.Errorf("repeated first page order = %v, want deterministic %v", got, want)
	}
	if got, want := keysOf(pageTwoAgain.Refs), keysOf(pageTwo.Refs); !sameKeys(got, want) {
		t.Errorf("repeated deep cursor page order = %v, want deterministic %v", got, want)
	}
}

// TestStoreSearcherAndReplayBudgetClampOverflowCleanly pins overflow clamping at the pagination window and replay character budget.
func TestStoreSearcherAndReplayBudgetClampOverflowCleanly(t *testing.T) {
	ctx := context.Background()
	const total = 26
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	store := ledger.NewMemoryFactStore()
	scope := durable.Session(event.Address{AgentID: "agent-overflow", SessionID: "session-overflow"})
	emb := newTestEmbedder()
	emb.setVector("overflow", []float32{1, 0})
	records := make([]durable.FactRecord, 0, total)
	for i := 0; i < total; i++ {
		key := event.EventID(fmt.Sprintf("ovf-%02d", i))
		text := fmt.Sprintf("overflow entry %02d", i)
		records = append(records, anchorEventRecord(t, scope, key, event.TypeAgentOutput, base.Add(time.Duration(i)*time.Second), text, text))
		emb.setVector(text, []float32{1, float32(total-1-i) * 0.01})
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append overflow records: %v", err)
	}
	searcher := NewStoreSearcher(store, emb, nil)

	hugeQuery := Query{Text: "overflow", Scopes: []durable.Scope{scope}, Strategy: StrategyHybrid, Limit: math.MaxInt}
	huge, err := searchNoPanic(searcher, ctx, hugeQuery)
	if err != nil {
		t.Errorf("Search with math.MaxInt Limit = %v, want clean clamp", err)
	} else {
		if len(huge.Refs) != total {
			t.Errorf("Search with math.MaxInt Limit refs = %d, want %d", len(huge.Refs), total)
		}
		if huge.NextCursor != "" {
			t.Errorf("Search with math.MaxInt Limit NextCursor = %q, want empty", huge.NextCursor)
		}
	}

	firstPageQuery := Query{Text: "overflow", Scopes: []durable.Scope{scope}, Strategy: StrategyHybrid, Limit: 10}
	firstPage, err := searchNoPanic(searcher, ctx, firstPageQuery)
	if err != nil {
		t.Errorf("first page Search = %v, want clean result", err)
	} else if firstPage.NextCursor == "" {
		t.Errorf("first page Search returned no cursor at Limit 10 over %d candidates, want a deep cursor", total)
	} else {
		deepQuery := Query{Text: "overflow", Scopes: []durable.Scope{scope}, Strategy: StrategyHybrid, Cursor: firstPage.NextCursor, Limit: math.MaxInt}
		deep, deepErr := searchNoPanic(searcher, ctx, deepQuery)
		if deepErr != nil {
			t.Errorf("deep cursor Search with math.MaxInt Limit = %v, want clamped page", deepErr)
		} else {
			if len(deep.Refs) != total-10 {
				t.Errorf("deep cursor Search refs = %d, want %d", len(deep.Refs), total-10)
			}
			if deep.NextCursor != "" {
				t.Errorf("deep cursor Search NextCursor = %q, want empty", deep.NextCursor)
			}
		}
	}

	keywordHugeQuery := Query{Text: "overflow", Scopes: []durable.Scope{scope}, Strategy: StrategyKeywordOnly, Limit: math.MaxInt}
	keywordHuge, err := searchNoPanic(searcher, ctx, keywordHugeQuery)
	if err != nil {
		t.Errorf("keyword-only Search with math.MaxInt Limit = %v, want clean clamp", err)
	} else if len(keywordHuge.Refs) != total {
		t.Errorf("keyword-only Search with math.MaxInt Limit refs = %d, want %d", len(keywordHuge.Refs), total)
	}

	extremeSignature := searcher.signature(Query{Text: "overflow", Scopes: []durable.Scope{scope}, Strategy: StrategyHybrid, Limit: 5})
	extremeCursor := encodeCursor(cursorToken{Offset: math.MaxInt, Sig: extremeSignature})
	extreme, err := searchNoPanic(searcher, ctx, Query{
		Text:     "overflow",
		Scopes:   []durable.Scope{scope},
		Strategy: StrategyHybrid,
		Cursor:   extremeCursor,
		Limit:    5,
	})
	if err != nil {
		t.Errorf("Search with max-offset cursor = %v, want empty page", err)
	} else if len(extreme.Refs) != 0 {
		t.Errorf("Search with max-offset cursor refs = %d, want 0", len(extreme.Refs))
	}

	projection := replay.NewReplayProjection()
	for i := 0; i < 3; i++ {
		content := strings.Repeat("r", 200)
		projection.Append(ctx, replay.ProjectionEntry{
			Key:     event.EventID(fmt.Sprintf("replay-huge-%d", i)),
			Type:    event.TypeAgentOutput,
			Summary: "summary",
			Content: content,
			Time:    base,
		})
	}
	for _, budget := range []int{math.MaxInt, math.MaxInt/4 + 1, math.MaxInt / 4, math.MaxInt / 2} {
		assembled, err := assembleNoPanic(projection, ctx, budget)
		if err != nil {
			t.Errorf("AssembleBudget(%d) = %v, want clean clamped assembly", budget, err)
			continue
		}
		if len(assembled) != 3 {
			t.Errorf("AssembleBudget(%d) entries = %d, want 3 complete entries (no silent empty return)", budget, len(assembled))
			continue
		}
		totalBytes := 0
		for _, entry := range assembled {
			totalBytes += len(entry.Content)
		}
		if totalBytes != 600 {
			t.Errorf("AssembleBudget(%d) content bytes = %d, want 600 whole bytes", budget, totalBytes)
		}
	}
	prefixed, err := assemblePrefixNoPanic(projection, ctx, math.MaxInt, 2)
	if err != nil {
		t.Errorf("AssembleBudgetPrefix(math.MaxInt, 2) = %v, want clean clamp", err)
	} else if len(prefixed) != 2 {
		t.Errorf("AssembleBudgetPrefix(math.MaxInt, 2) entries = %d, want 2", len(prefixed))
	}
}

// protectedKeysOf reports the event identities the searcher's vector cache
// holds in the protected segment.
func protectedKeysOf(searcher *StoreSearcher) []event.EventID {
	entries := searcher.vectors.snapshot()
	keys := make([]event.EventID, 0, len(entries))
	for _, entry := range entries {
		if !entry.probation {
			keys = append(keys, entry.key)
		}
	}
	return keys
}

// candidateEmbedCalls counts embedder calls for candidate texts sharing prefix.
func candidateEmbedCalls(emb *testEmbedder, prefix string, count int) int {
	total := 0
	for i := 0; i < count; i++ {
		total += emb.count(fmt.Sprintf("%s%02d", prefix, i))
	}
	return total
}

// containsKey reports whether keys holds key.
func containsKey(keys []event.EventID, key event.EventID) bool {
	for _, candidate := range keys {
		if candidate == key {
			return true
		}
	}
	return false
}

// sameKeys reports whether two event key slices are identical in order.
func sameKeys(a, b []event.EventID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// searchNoPanic runs Search and converts a recovered panic into an error so
// overflow checks report a failure line instead of aborting the test binary.
func searchNoPanic(searcher *StoreSearcher, ctx context.Context, q Query) (res Result, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("Search panicked: %v", recovered)
		}
	}()
	return searcher.Search(ctx, q)
}

// assembleNoPanic runs AssembleBudget and converts a recovered panic into an
// error so the overflow check records a failure line.
func assembleNoPanic(projection *replay.ReplayProjection, ctx context.Context, budget int) (entries []replay.ProjectionEntry, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("AssembleBudget panicked: %v", recovered)
		}
	}()
	return projection.AssembleBudget(ctx, budget)
}

// assemblePrefixNoPanic runs AssembleBudgetPrefix and converts a recovered
// panic into an error so the overflow check records a failure line.
func assemblePrefixNoPanic(projection *replay.ReplayProjection, ctx context.Context, budget, prefix int) (entries []replay.ProjectionEntry, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("AssembleBudgetPrefix panicked: %v", recovered)
		}
	}()
	return projection.AssembleBudgetPrefix(ctx, budget, prefix)
}
