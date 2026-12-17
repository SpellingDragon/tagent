package search

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// TestStoreSearcherSingleDecodeAndScanResistantCacheHitAboveCapacity decodes each candidate once and keeps the cache effective above capacity.
func TestStoreSearcherSingleDecodeAndScanResistantCacheHitAboveCapacity(t *testing.T) {
	ctx := context.Background()
	const capacity = 8
	const total = 2*capacity + 3
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	authorizedScope := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-anchor"})
	secretScope := durable.Session(event.Address{AgentID: "agent-secret", SessionID: "session-anchor"})
	foldScope := durable.Session(event.Address{AgentID: "agent-fold", SessionID: "session-anchor"})

	store := ledger.NewMemoryFactStore()
	emb := newTestEmbedder()
	emb.setVector("needle", []float32{1, 0})
	mainRecords := make([]durable.FactRecord, 0, total)
	for i := 0; i < total; i++ {
		key := event.EventID(fmt.Sprintf("anchor-%02d", i))
		text := fmt.Sprintf("needle candidate %02d", i)
		at := base.Add(time.Duration(i) * time.Second)
		mainRecords = append(mainRecords, anchorEventRecord(t, authorizedScope, key, event.TypeAgentOutput, at, text, text))
		emb.setVector(text, []float32{1, float32(i+1) * 0.05})
	}
	if err := store.Append(ctx, mainRecords...); err != nil {
		t.Fatalf("append authorized anchor records: %v", err)
	}
	secretText := "needle secret vector"
	secretRecord := anchorEventRecord(t, secretScope, "anchor-secret", event.TypeAgentOutput, base.Add(time.Second), secretText, secretText)
	emb.setVector(secretText, []float32{1, 0})
	if err := store.Append(ctx, secretRecord); err != nil {
		t.Fatalf("append secret anchor record: %v", err)
	}
	foldRecords := anchorFoldTurnRecords(t, foldScope, base.Add(time.Hour))
	for start := 0; start < len(foldRecords); start += 4 {
		if err := store.Append(ctx, foldRecords[start:start+4]...); err != nil {
			t.Fatalf("append fold turn records: %v", err)
		}
	}
	allScopes := []durable.Scope{authorizedScope, secretScope, foldScope}
	before := storeFingerprint(t, store, allScopes)

	reader := newCountingFactReader(store)
	searcher := NewStoreSearcher(reader, emb, nil)
	searcher.SetMaxCachedVectors(capacity)
	query := Query{Text: "needle", Partitions: []string{"agent-a"}, Strategy: StrategyHybrid, Limit: 100}

	first, err := searcher.Search(ctx, query)
	if err != nil {
		t.Fatalf("first Search error: %v", err)
	}
	if len(first.Refs) != total {
		t.Errorf("first Search refs = %d, want %d", len(first.Refs), total)
	}
	if got := reader.scanCount(); got != 1 {
		t.Errorf("first Search Scan calls = %d, want 1 scan of the authorized scope", got)
	}
	if got := reader.scanCountOf(secretScope); got != 0 {
		t.Errorf("secret scope scans = %d, want 0", got)
	}
	if got := reader.scanCountOf(foldScope); got != 0 {
		t.Errorf("fold scope scans during retrieval = %d, want 0", got)
	}
	for i := 0; i < total; i++ {
		key := event.EventID(fmt.Sprintf("anchor-%02d", i))
		if got := reader.bodyCount(key); got != 1 {
			t.Errorf("candidate %s body reads in first Search = %d, want 1", key, got)
		}
		text := fmt.Sprintf("needle candidate %02d", i)
		if got := emb.count(text); got != 1 {
			t.Errorf("candidate %s Embed calls in first Search = %d, want 1", key, got)
		}
	}
	if got := reader.bodyCount("anchor-secret"); got != 0 {
		t.Errorf("secret candidate body reads = %d, want 0", got)
	}
	if got := emb.count(secretText); got != 0 {
		t.Errorf("secret candidate Embed calls = %d, want 0", got)
	}
	if got := emb.count("needle"); got != 1 {
		t.Errorf("query Embed calls in first Search = %d, want 1", got)
	}
	if got := searcher.vectors.size(); got != capacity {
		t.Errorf("cache entries after first Search = %d, want capacity %d", got, capacity)
	}
	firstKeys := keysOf(first.Refs)
	_, _, _, beforeSecond := reader.snapshot()

	second, err := searcher.Search(ctx, query)
	if err != nil {
		t.Fatalf("second Search error: %v", err)
	}
	if len(second.Refs) != total {
		t.Errorf("second Search refs = %d, want %d", len(second.Refs), total)
	}
	secondKeys := keysOf(second.Refs)
	if len(secondKeys) != len(firstKeys) {
		t.Errorf("second Search ref count = %d, want %d", len(secondKeys), len(firstKeys))
	} else {
		for i := range firstKeys {
			if secondKeys[i] != firstKeys[i] {
				t.Errorf("second Search order[%d] = %s, want %s", i, secondKeys[i], firstKeys[i])
				break
			}
		}
	}
	_, _, _, afterSecond := reader.snapshot()
	for i := 0; i < total; i++ {
		key := event.EventID(fmt.Sprintf("anchor-%02d", i))
		if got := afterSecond[key] - beforeSecond[key]; got != 1 {
			t.Errorf("candidate %s body reads in second Search = %d, want 1", key, got)
		}
	}
	hits := 0
	for i := 0; i < total; i++ {
		text := fmt.Sprintf("needle candidate %02d", i)
		if emb.count(text) == 1 {
			hits++
		}
	}
	if hits < capacity {
		t.Errorf("second identical Search reused %d cached candidate vectors, want at least capacity %d", hits, capacity)
	}
	if got := searcher.vectors.size(); got > capacity {
		t.Errorf("cache entries after second Search = %d, want <= capacity %d", got, capacity)
	}
	if got := emb.count("needle"); got != 2 {
		t.Errorf("query Embed calls after two Searches = %d, want 2", got)
	}
	beforeCache := cachedKeysOf(searcher)

	withdrawnKey := event.EventID("anchor-18")
	reader.withdraw(withdrawnKey)
	third, err := searcher.Search(ctx, query)
	if err != nil {
		t.Fatalf("third Search error: %v", err)
	}
	if carriesKey(third.Refs, withdrawnKey) {
		t.Errorf("withdrawn candidate %s still visible in %v", withdrawnKey, keysOf(third.Refs))
	}
	if len(third.Refs) != total-1 {
		t.Errorf("third Search refs = %d, want %d", len(third.Refs), total-1)
	}
	if got := searcher.vectors.size(); got > capacity {
		t.Errorf("cache entries after withdrawal = %d, want <= capacity %d", got, capacity)
	}
	afterCache := cachedKeysOf(searcher)
	for _, key := range afterCache {
		if key == withdrawnKey {
			t.Errorf("withdrawn candidate %s left an orphan cached vector", key)
		}
		if key == "anchor-secret" {
			t.Errorf("unauthorized candidate %s entered the vector cache", key)
		}
	}
	if len(beforeCache) != capacity {
		t.Errorf("cache before withdrawal holds %d entries, want %d", len(beforeCache), capacity)
	}

	foldRead, err := reader.Scan(ctx, durable.ScanQuery{Scope: foldScope})
	if err != nil {
		t.Fatalf("read fold scope: %v", err)
	}
	projection := replay.NewReplayProjection()
	for _, record := range foldRead {
		body, decodeErr := memory.DecodeEventBody(record.Body)
		if decodeErr != nil {
			t.Fatalf("decode fold record %s: %v", record.Header.ID, decodeErr)
		}
		projection.Append(ctx, replay.ProjectionEntry{
			Key:     body.Key,
			Type:    body.Type,
			Summary: body.Meta[event.MetaKeyEventSummary],
			Content: body.Message.Content,
			Time:    time.UnixMilli(body.Timestamp),
		})
	}
	beforeFold := string(replay.RenderProjection(projection.Entries()))
	report, err := projection.FoldByAge(ctx, replay.AgeFoldPlan{KeepRecent: 1, VolumeThreshold: 1})
	if err != nil {
		t.Fatalf("FoldByAge error: %v", err)
	}
	if !report.Triggered || len(report.Products) == 0 {
		t.Errorf("FoldByAge report = %+v, want a triggered fold with products", report)
	}
	afterFold := string(replay.RenderProjection(projection.Entries()))
	if afterFold == beforeFold || afterFold == "" {
		t.Errorf("FoldByAge left the projection unchanged: before=%q after=%q", beforeFold, afterFold)
	}
	if len(report.Requests) != len(report.Products) {
		t.Errorf("FoldByAge requests = %d, products = %d, want one request per product", len(report.Requests), len(report.Products))
	}

	recoveryStore := ledger.NewMemoryFactStore()
	recoveryScope := durable.Session(event.Address{AgentID: "agent-rec", SessionID: "session-anchor"})
	recBase := base.Add(2 * time.Hour)
	recoveryRecords := []durable.FactRecord{
		anchorEventRecord(t, recoveryScope, "rec-1", event.TypeAgentOutput, recBase, "needle recover one", "needle recover one"),
		anchorEventRecord(t, recoveryScope, "rec-2", event.TypeAgentOutput, recBase.Add(time.Second), "needle recover two", "needle recover two"),
	}
	if err := recoveryStore.Append(ctx, recoveryRecords...); err != nil {
		t.Fatalf("append recovery records: %v", err)
	}
	recoveryReader := newCountingFactReader(recoveryStore)
	recoveryEmb := newTestEmbedder()
	recoveryEmb.setVector("needle", []float32{1, 0})
	recoveryEmb.setVector("needle recover one", []float32{1, 0.1})
	recoveryEmb.setVector("needle recover two", []float32{1, 0.2})
	recoveryEmb.setFail("needle recover two", true)
	recoverySearcher := NewStoreSearcher(recoveryReader, recoveryEmb, nil)
	recoveryQuery := Query{Text: "needle", Scopes: []durable.Scope{recoveryScope}, Strategy: StrategyHybrid, Limit: 10}
	partial, err := recoverySearcher.Search(ctx, recoveryQuery)
	if err != nil {
		t.Fatalf("partial failure Search error: %v", err)
	}
	if !carriesKey(partial.Refs, "rec-1") || !carriesKey(partial.Refs, "rec-2") {
		t.Errorf("partial failure refs = %v, want both keyword hits", keysOf(partial.Refs))
	}
	if got := recoverySearcher.vectors.size(); got != 1 {
		t.Errorf("cache size after partial embed failure = %d, want 1", got)
	}
	for _, key := range cachedKeysOf(recoverySearcher) {
		if key == "rec-2" {
			t.Errorf("failed candidate rec-2 entered the vector cache")
		}
	}
	recoveryEmb.setFail("needle recover two", false)
	if _, err := recoverySearcher.Search(ctx, recoveryQuery); err != nil {
		t.Fatalf("recovery Search error: %v", err)
	}
	if got := recoverySearcher.vectors.size(); got != 2 {
		t.Errorf("cache size after embedder recovery = %d, want 2", got)
	}
	if got := recoveryEmb.count("needle recover one"); got != 1 {
		t.Errorf("cached candidate rec-1 Embed calls after recovery = %d, want 1", got)
	}
	if got := recoveryEmb.count("needle recover two"); got != 2 {
		t.Errorf("recovered candidate rec-2 Embed calls = %d, want 2", got)
	}
	if _, err := recoverySearcher.Search(ctx, recoveryQuery); err != nil {
		t.Fatalf("post-recovery Search error: %v", err)
	}
	if got := recoveryEmb.count("needle recover one"); got != 1 {
		t.Errorf("cached candidate rec-1 Embed calls after warmup = %d, want 1", got)
	}
	if got := recoveryEmb.count("needle recover two"); got != 2 {
		t.Errorf("cached candidate rec-2 Embed calls after warmup = %d, want 2", got)
	}

	if got := storeFingerprint(t, store, allScopes); got != before {
		t.Errorf("retrieval or fold changed the FactStore: before %q after %q", before, got)
	}
}

// TestStoreSearcherRejectsEmptyScopeAndUnauthorizedCandidates rejects empty scopes and unauthorized candidates without caching them.
func TestStoreSearcherRejectsEmptyScopeAndUnauthorizedCandidates(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	authorizedScope := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-neg"})
	secretScope := durable.Session(event.Address{AgentID: "agent-secret", SessionID: "session-neg"})
	store := ledger.NewMemoryFactStore()
	if err := store.Append(ctx, anchorEventRecord(t, authorizedScope, "neg-auth", event.TypeAgentOutput, base, "needle auth", "needle auth")); err != nil {
		t.Fatalf("append authorized record: %v", err)
	}
	if err := store.Append(ctx, anchorEventRecord(t, secretScope, "neg-secret", event.TypeAgentOutput, base.Add(time.Second), "needle secret", "needle secret")); err != nil {
		t.Fatalf("append secret record: %v", err)
	}
	emb := newTestEmbedder()
	emb.setVector("needle", []float32{1, 0})
	emb.setVector("needle auth", []float32{1, 0})
	emb.setVector("needle secret", []float32{1, 0})
	reader := newCountingFactReader(store)
	searcher := NewStoreSearcher(reader, emb, nil)
	searcher.SetMaxCachedVectors(4)

	empty, err := searcher.Search(ctx, Query{Text: "needle", Strategy: StrategyHybrid, Limit: 10})
	if err != nil {
		t.Fatalf("empty authorization Search error: %v", err)
	}
	if len(empty.Refs) != 0 {
		t.Errorf("empty authorization refs = %v, want none", keysOf(empty.Refs))
	}
	scans, gets, slices, bodies := reader.snapshot()
	if scans != 0 || gets != 0 || slices != 0 || len(bodies) != 0 {
		t.Errorf("empty authorization read the store: scans=%d gets=%d slices=%d bodies=%d, want zero", scans, gets, slices, len(bodies))
	}
	if got := emb.count("needle"); got != 0 {
		t.Errorf("empty authorization embedded the query %d times, want 0", got)
	}
	if got := searcher.vectors.size(); got != 0 {
		t.Errorf("empty authorization left %d cache entries, want 0", got)
	}

	_, err = searcher.Search(ctx, Query{Text: "needle", Scopes: []durable.Scope{{}}, Strategy: StrategyHybrid})
	if err == nil || !errors.Is(err, durable.ErrScopeMissing) || !errors.Is(err, durable.ErrInvalidScope) {
		t.Errorf("zero scope Search error = %v, want durable.ErrScopeMissing wrapping ErrInvalidScope", err)
	}
	_, err = searcher.Search(ctx, Query{
		Text:     "needle",
		Scopes:   []durable.Scope{durable.Session(event.Address{AgentID: "agent-a"})},
		Strategy: StrategyHybrid,
	})
	if err == nil || !errors.Is(err, durable.ErrScopeIncomplete) {
		t.Errorf("incomplete scope Search error = %v, want durable.ErrScopeIncomplete", err)
	}
	if scans, _, _, _ := reader.snapshot(); scans != 0 {
		t.Errorf("invalid scope searches scanned the store %d times, want 0", scans)
	}

	scoped, err := searcher.Search(ctx, Query{Text: "needle", Partitions: []string{"agent-a"}, Strategy: StrategyHybrid, Limit: 10})
	if err != nil {
		t.Fatalf("scoped Search error: %v", err)
	}
	if !carriesKey(scoped.Refs, "neg-auth") || carriesKey(scoped.Refs, "neg-secret") {
		t.Errorf("scoped refs = %v, want neg-auth only", keysOf(scoped.Refs))
	}
	if got := reader.scanCountOf(secretScope); got != 0 {
		t.Errorf("unauthorized scope scans = %d, want 0", got)
	}
	if got := reader.bodyCount("neg-secret"); got != 0 {
		t.Errorf("unauthorized candidate body reads = %d, want 0", got)
	}
	if got := emb.count("needle secret"); got != 0 {
		t.Errorf("unauthorized candidate Embed calls = %d, want 0", got)
	}
	for _, key := range cachedKeysOf(searcher) {
		if key == "neg-secret" {
			t.Errorf("unauthorized candidate neg-secret entered the vector cache")
		}
	}

	scansBefore, getsBefore, slicesBefore, bodiesBefore := reader.snapshot()
	bare := NewStoreSearcher(&bareFactReader{FactReader: reader}, emb, nil)
	if _, err := bare.Search(ctx, Query{Text: "needle", Partitions: []string{"agent-a"}, Strategy: StrategyHybrid}); !errors.Is(err, ErrScopeUnresolvable) {
		t.Errorf("partition authorization without scope lister error = %v, want ErrScopeUnresolvable", err)
	}
	scansAfter, getsAfter, slicesAfter, bodiesAfter := reader.snapshot()
	if scansAfter != scansBefore || getsAfter != getsBefore || slicesAfter != slicesBefore || len(bodiesAfter) != len(bodiesBefore) {
		t.Errorf("unresolvable partition authorization still touched the store")
	}

	failStore := ledger.NewMemoryFactStore()
	failScope := durable.Session(event.Address{AgentID: "agent-fail-neg", SessionID: "session-neg"})
	if err := failStore.Append(ctx, anchorEventRecord(t, failScope, "neg-fail", event.TypeAgentOutput, base, "needle fail", "needle fail")); err != nil {
		t.Fatalf("append failing record: %v", err)
	}
	failEmb := newTestEmbedder()
	failEmb.setVector("needle", []float32{1, 0})
	failEmb.setVector("needle fail", []float32{1, 0})
	failEmb.setFail("needle fail", true)
	failReader := newCountingFactReader(failStore)
	failSearcher := NewStoreSearcher(failReader, failEmb, nil)
	failQuery := Query{Text: "needle", Scopes: []durable.Scope{failScope}, Strategy: StrategyHybrid, Limit: 10}
	failed, err := failSearcher.Search(ctx, failQuery)
	if err != nil {
		t.Fatalf("candidate embed failure Search error: %v", err)
	}
	if !carriesKey(failed.Refs, "neg-fail") {
		t.Errorf("candidate embed failure refs = %v, want keyword hit neg-fail", keysOf(failed.Refs))
	}
	if got := failSearcher.vectors.size(); got != 0 {
		t.Errorf("cache size after candidate embed failure = %d, want 0", got)
	}
	failEmb.setFail("needle fail", false)
	if _, err := failSearcher.Search(ctx, failQuery); err != nil {
		t.Fatalf("recovered Search error: %v", err)
	}
	if got := failSearcher.vectors.size(); got != 1 {
		t.Errorf("cache size after embedder recovery = %d, want 1", got)
	}
}
