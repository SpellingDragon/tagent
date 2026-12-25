// Package history holds integration tests over the static uniform kernel.
package history

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/durable/durabletest"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
)

func historyRecord(scope durable.Scope, id event.EventID, body string, ts time.Time) durable.FactRecord {
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        id,
			Scope:     scope,
			Timestamp: ts,
			Type:      "test.fact",
			BodyLen:   int64(len(body)),
			Summary:   string(id) + " summary",
		},
		Body: []byte(body),
	}
}

func openHistoryTestStore(t *testing.T, cfg ledger.StorageConfig, guarded bool) (durable.FactStore, func()) {
	t.Helper()
	store, err := ledger.OpenFactStore(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open fact store %+v: %v", cfg, err)
	}
	if guarded {
		store = durable.GuardFactStore(store)
	}
	return store, func() {
		_ = store.Close()
	}
}

// TestLedgerFactStoresSatisfyDurableContract runs durabletest.VerifyFactStore across every built-in tier with and without GuardFactStore.
func TestLedgerFactStoresSatisfyDurableContract(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openHistoryTestStore(t, ledger.StorageConfig{Type: ledger.StorageMemory}, false)
		})
	})
	t.Run("journal", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openHistoryTestStore(t, ledger.StorageConfig{Type: ledger.StorageJournal, Root: t.TempDir(), WriteRights: true}, false)
		})
	})
	t.Run("localfile", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openHistoryTestStore(t, ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: t.TempDir()}, false)
		})
	})
	t.Run("guarded-memory", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openHistoryTestStore(t, ledger.StorageConfig{Type: ledger.StorageMemory}, true)
		})
	})
	t.Run("guarded-journal", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openHistoryTestStore(t, ledger.StorageConfig{Type: ledger.StorageJournal, Root: t.TempDir(), WriteRights: true}, true)
		})
	})
	t.Run("guarded-localfile", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openHistoryTestStore(t, ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: t.TempDir()}, true)
		})
	})
}

// TestSingleLayerFactStoreLifecycleAndRefusals checks the seven-role single-log FactStore, checkpoints and refusal sentinels.
//   - AppendCommitted assigns monotonic sequences and flags idempotent replays without duplicating frames.
//   - Checkpoints replace checkpoint.json atomically beside active.log without creating history or rotation files.
//   - Exclusive write locks, read-only views and retired layouts return their named sentinel errors.
//   - A trailing partial frame returns ErrArchiveCorrupt on both read-only and write-rights views without truncation.
func TestSingleLayerFactStoreLifecycleAndRefusals(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open tier: %v", err)
	}
	store := tier.Store
	addr := event.Address{AgentID: "agent-a", SessionID: "history-session"}
	scope := durable.Session(addr)
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	batch := []durable.FactRecord{
		historyRecord(scope, "fact-1", "alpha", base),
		historyRecord(scope, "fact-2", "bravo", base.Add(time.Second)),
		historyRecord(scope, "fact-3", "charlie", base.Add(2*time.Second)),
	}
	committed, err := store.AppendCommitted(ctx, scope, batch...)
	if err != nil {
		t.Fatalf("AppendCommitted batch: %v", err)
	}
	if len(committed) != 3 {
		t.Fatalf("AppendCommitted len = %d, want 3", len(committed))
	}
	for i, item := range committed {
		if !item.Fresh || item.Header.Seq != int64(i+1) {
			t.Fatalf("committed[%d] = %+v, want fresh seq %d", i, item, i+1)
		}
	}
	got, ok, err := store.Get(ctx, scope, "fact-2")
	if err != nil || !ok || string(got.Body) != "bravo" {
		t.Fatalf("Get fact-2 = (%q, %v, %v), want bravo", got.Body, ok, err)
	}
	replayed, err := store.AppendCommitted(ctx, scope, batch[1])
	if err != nil {
		t.Fatalf("idempotent AppendCommitted error = %v, want nil", err)
	}
	if len(replayed) != 1 || replayed[0].Fresh || replayed[0].Header.Seq != 2 {
		t.Fatalf("idempotent AppendCommitted = %+v, want non-fresh seq 2", replayed)
	}
	conflict := historyRecord(scope, "fact-2", "different", base.Add(time.Second))
	if _, err := store.AppendCommitted(ctx, scope, conflict); !errors.Is(err, durable.ErrConflict) {
		t.Fatalf("conflicting AppendCommitted error = %v, want ErrConflict", err)
	}
	headers, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, Types: []string{"test.fact"}, HeadersOnly: true})
	if err != nil || len(headers) != 3 {
		t.Fatalf("header scan = (%d, %v), want 3", len(headers), err)
	}
	for _, record := range headers {
		if record.Body != nil {
			t.Fatalf("headers-only scan returned body bytes for %s", record.Header.ID)
		}
	}
	if err := store.SaveCheckpoint(ctx, scope, 2, []byte("cp-v1")); err != nil {
		t.Fatalf("SaveCheckpoint v1 failed: %v", err)
	}
	cp, ok, err := store.LoadCheckpoint(ctx, scope)
	if err != nil || !ok || cp.CutSeq != 2 || string(cp.Payload) != "cp-v1" {
		t.Fatalf("LoadCheckpoint v1 = (%+v, %v, %v), want cut 2 payload cp-v1", cp, ok, err)
	}
	if err := store.SaveCheckpoint(ctx, scope, 3, []byte("cp-v2")); err != nil {
		t.Fatalf("SaveCheckpoint v2 failed: %v", err)
	}
	dir := filepath.Join(root, "sessions", "agent-a", "history-session")
	for _, present := range []string{"active.log", "checkpoint.json"} {
		if _, err := os.Stat(filepath.Join(dir, present)); err != nil {
			t.Fatalf("expected file %s missing: %v", present, err)
		}
	}
	for _, absent := range []string{"history.log", "rotate.intent", "active.log.switch", "checkpoint.json.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, absent)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("retired or temporary file %s present under %s (err=%v)", absent, dir, err)
		}
	}
	scopes, err := store.ListScopes(ctx)
	if err != nil || len(scopes) != 1 || scopes[0] != scope {
		t.Fatalf("ListScopes = (%v, %v), want [%s]", scopes, err, scope)
	}
	if _, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}); !errors.Is(err, durable.ErrRootWriteLocked) {
		t.Fatalf("second write open error = %v, want ErrRootWriteLocked", err)
	}
	if err := tier.Close(); err != nil {
		t.Fatalf("close tier: %v", err)
	}
	reader, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("open read view: %v", err)
	}
	got, ok, err = reader.Get(ctx, scope, "fact-2")
	if err != nil || !ok || string(got.Body) != "bravo" {
		t.Fatalf("read view Get fact-2 = (%q, %v, %v), want bravo", got.Body, ok, err)
	}
	cp, ok, err = reader.LoadCheckpoint(ctx, scope)
	if err != nil || !ok || cp.CutSeq != 3 || string(cp.Payload) != "cp-v2" {
		t.Fatalf("read view LoadCheckpoint = (%+v, %v, %v), want cut 3 payload cp-v2", cp, ok, err)
	}
	if _, err := reader.AppendCommitted(ctx, scope, historyRecord(scope, "fact-4", "delta", base.Add(3*time.Second))); !errors.Is(err, durable.ErrReadWithoutWriteRights) {
		t.Fatalf("AppendCommitted on read view error = %v, want ErrReadWithoutWriteRights", err)
	}
	if err := reader.SaveCheckpoint(ctx, scope, 3, []byte("blocked")); !errors.Is(err, durable.ErrReadWithoutWriteRights) {
		t.Fatalf("SaveCheckpoint on read view error = %v, want ErrReadWithoutWriteRights", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close read view: %v", err)
	}
	activePath := filepath.Join(dir, "active.log")
	cleanBytes, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("read active.log: %v", err)
	}
	tornBytes := append(append([]byte(nil), cleanBytes...), []byte("TGFS\x10\x00")...)
	if err := os.WriteFile(activePath, tornBytes, 0o644); err != nil {
		t.Fatalf("write torn active.log: %v", err)
	}
	for _, tc := range []struct {
		name        string
		writeRights bool
	}{
		{name: "read-only", writeRights: false},
		{name: "write-rights", writeRights: true},
	} {
		reopened, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: tc.writeRights})
		if err != nil {
			t.Fatalf("%s reopen torn active.log: %v", tc.name, err)
		}
		if _, err := reopened.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
			t.Fatalf("%s torn active.log Scan error = %v, want ErrArchiveCorrupt", tc.name, err)
		}
		_ = reopened.Close()
		after, readErr := os.ReadFile(activePath)
		if readErr != nil || !bytes.Equal(after, tornBytes) {
			t.Fatalf("%s torn active.log was altered or truncated (len=%d want=%d err=%v)", tc.name, len(after), len(tornBytes), readErr)
		}
	}
	for _, legacyName := range []string{"journal", "kv", "segments", "shard_0.json"} {
		legacyRoot := t.TempDir()
		entryPath := filepath.Join(legacyRoot, legacyName)
		if filepath.Ext(legacyName) == ".json" {
			if err := os.WriteFile(entryPath, []byte("legacy"), 0o644); err != nil {
				t.Fatalf("prepare legacy file %s: %v", legacyName, err)
			}
		} else {
			if err := os.MkdirAll(entryPath, 0o755); err != nil {
				t.Fatalf("prepare legacy dir %s: %v", legacyName, err)
			}
		}
		if _, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: legacyRoot, WriteRights: true}); !errors.Is(err, durable.ErrJournalLegacyLayout) {
			t.Fatalf("legacy layout %s open error = %v, want ErrJournalLegacyLayout", legacyName, err)
		}
	}
}

type historyEmbedder struct {
	mu      sync.Mutex
	calls   map[string]int
	gate    <-chan struct{}
	entered chan string
}

func newHistoryEmbedder(gate <-chan struct{}) *historyEmbedder {
	return &historyEmbedder{
		calls:   map[string]int{},
		gate:    gate,
		entered: make(chan string, 16),
	}
}

func (e *historyEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	if e.gate != nil {
		select {
		case e.entered <- text:
		default:
		}
		select {
		case <-e.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	e.mu.Lock()
	e.calls[text]++
	e.mu.Unlock()
	return []float32{1, float32(len(text)%17) * 0.05}, nil
}

func (e *historyEmbedder) count(text string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[text]
}

func historyEventFactRecord(t *testing.T, scope durable.Scope, id event.EventID, ts time.Time, content string) durable.FactRecord {
	t.Helper()
	addr, ok := scope.Address()
	if !ok {
		t.Fatalf("historyEventFactRecord requires session scope, got %s", scope)
	}
	ev := event.Event{
		Key:       id,
		Type:      event.TypeAgentOutput,
		Timestamp: ts,
		Meta:      map[string]string{event.MetaKeyEventSummary: content},
		Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: content},
		Owner:     addr,
	}
	body, err := memory.BodyFromEvent(ev, "text/plain")
	if err != nil {
		t.Fatalf("BodyFromEvent(%s): %v", id, err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatalf("Encode(%s): %v", id, err)
	}
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        id,
			Scope:     scope,
			Timestamp: ts,
			Type:      event.TypeAgentOutput,
			BodyLen:   int64(len(encoded)),
			Summary:   content,
		},
		Body: encoded,
	}
}

func waitEmbedCount(t *testing.T, emb *historyEmbedder, text string, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for emb.count(text) < want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := emb.count(text); got != want {
		t.Fatalf("Embed(%q) count = %d, want %d", text, got, want)
	}
}

// TestStoreIndexBoundedLRURealEvictionAndAsyncIndex checks monotonic Seq and strict Scope contracts, non-blocking async Index, and real bounded LRU eviction.
func TestStoreIndexBoundedLRURealEvictionAndAsyncIndex(t *testing.T) {
	ctx := context.Background()
	store, cleanup := openHistoryTestStore(t, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        t.TempDir(),
		WriteRights: true,
	}, true)
	defer cleanup()

	scopeA := durable.Session(event.Address{AgentID: "lru-a", SessionID: "s-evict"})
	scopeB := durable.Session(event.Address{AgentID: "lru-b", SessionID: "s-quiet"})
	base := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)

	preset := historyEventFactRecord(t, scopeA, "preset-seq-fact", base, "preset seq check")
	preset.Header.Seq = 99
	if _, err := store.AppendCommitted(ctx, scopeA, preset); err == nil {
		t.Fatalf("AppendCommitted with preset non-zero Seq succeeded, want error")
	}

	gate := make(chan struct{})
	asyncEmb := newHistoryEmbedder(gate)
	asyncIdx := search.NewStoreIndex(store, asyncEmb, nil)
	defer func() { _ = asyncIdx.Close() }()

	if err := asyncIdx.Index(ctx, durable.Scope{}, historyEventFactRecord(t, scopeA, "bad-scope", base, "bad")); !errors.Is(err, durable.ErrScopeMissing) {
		t.Fatalf("Index zero scope error = %v, want ErrScopeMissing", err)
	}
	if err := asyncIdx.Index(ctx, scopeB, historyEventFactRecord(t, scopeA, "mismatch-scope", base, "mismatch")); !errors.Is(err, durable.ErrScopeOwnerMismatch) {
		t.Fatalf("Index mismatched scope error = %v, want ErrScopeOwnerMismatch", err)
	}

	const windowSize = search.DefaultCandidateWindow
	const numBurstScopes = search.DefaultMaxCachedVectors / search.DefaultCandidateWindow
	burstScopes := make([]durable.Scope, numBurstScopes)
	burstScopes[0] = scopeA
	for s := 1; s < numBurstScopes; s++ {
		burstScopes[s] = durable.Session(event.Address{AgentID: "lru-a", SessionID: event.SessionID(fmt.Sprintf("s-evict-%02d", s))})
	}

	recs := make([]durable.FactRecord, windowSize)
	for i := 0; i < windowSize; i++ {
		recs[i] = historyEventFactRecord(t, scopeA, event.EventID(fmt.Sprintf("ev-%03d", i+1)), base.Add(time.Duration(i)*time.Second), fmt.Sprintf("cache item %03d", i+1))
	}
	committed, err := store.AppendCommitted(ctx, scopeA, recs...)
	if err != nil {
		t.Fatalf("AppendCommitted scopeA: %v", err)
	}
	for i, item := range committed {
		if !item.Fresh || item.Header.Seq != int64(i+1) {
			t.Fatalf("committed[%d] = %+v, want fresh monotonic seq %d", i, item, i+1)
		}
	}
	for s := 1; s < numBurstScopes; s++ {
		batch := make([]durable.FactRecord, windowSize)
		for i := 0; i < windowSize; i++ {
			batch[i] = historyEventFactRecord(
				t,
				burstScopes[s],
				event.EventID(fmt.Sprintf("ev-%02d-%03d", s, i+1)),
				base.Add(time.Duration(i)*time.Second),
				fmt.Sprintf("burst-%02d item %03d", s, i+1),
			)
		}
		if _, err := store.AppendCommitted(ctx, burstScopes[s], batch...); err != nil {
			t.Fatalf("AppendCommitted burstScopes[%d]: %v", s, err)
		}
	}

	quietRecs := []durable.FactRecord{
		historyEventFactRecord(t, scopeB, "q-1", base, "quiet topic one"),
		historyEventFactRecord(t, scopeB, "q-2", base.Add(time.Second), "quiet topic two"),
	}
	if _, err := store.AppendCommitted(ctx, scopeB, quietRecs...); err != nil {
		t.Fatalf("AppendCommitted scopeB: %v", err)
	}

	start := time.Now()
	if err := asyncIdx.Index(ctx, scopeA, recs[0]); err != nil {
		t.Fatalf("async Index ev-001: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("async Index blocked caller for %v while embedder was gated", elapsed)
	}
	select {
	case <-asyncEmb.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background index worker did not pick up ev-001")
	}
	close(gate)
	waitEmbedCount(t, asyncEmb, "cache item 001", 1)

	const indexBatchSize = 128
	for batchStart := 1; batchStart < windowSize; batchStart += indexBatchSize {
		batchEnd := batchStart + indexBatchSize
		if batchEnd > windowSize {
			batchEnd = windowSize
		}
		for i := batchStart; i < batchEnd; i++ {
			if err := asyncIdx.Index(ctx, scopeA, recs[i]); err != nil {
				t.Fatalf("async Index recs[%d]: %v", i, err)
			}
		}
		waitEmbedCount(t, asyncEmb, fmt.Sprintf("cache item %03d", batchEnd), 1)
	}
	for s := 1; s < numBurstScopes; s++ {
		if _, _, err := asyncIdx.Search(ctx, []durable.Scope{burstScopes[s]}, search.Query{
			Text:     "burst",
			Strategy: search.StrategyHybrid,
			Limit:    10,
		}); err != nil {
			t.Fatalf("warm burstScopes[%d] on asyncIdx: %v", s, err)
		}
	}
	for _, qRec := range quietRecs {
		if err := asyncIdx.Index(ctx, scopeB, qRec); err != nil {
			t.Fatalf("async Index quiet %s: %v", qRec.Header.ID, err)
		}
	}
	waitEmbedCount(t, asyncEmb, "quiet topic two", 1)

	if _, _, err := asyncIdx.Search(ctx, []durable.Scope{scopeA}, search.Query{
		Text:     "cache item",
		Strategy: search.StrategyHybrid,
		Limit:    10,
	}); err != nil {
		t.Fatalf("Search after eviction: %v", err)
	}
	if got := asyncEmb.count("cache item 001"); got != 2 {
		t.Fatalf("evicted oldest entry Embed count = %d, want 2 (proving real eviction above DefaultMaxCachedVectors=%d)", got, search.DefaultMaxCachedVectors)
	}
	if got := asyncEmb.count(fmt.Sprintf("cache item %03d", windowSize)); got != 1 {
		t.Fatalf("newest retained entry Embed count = %d, want 1", got)
	}

	fairEmb := newHistoryEmbedder(nil)
	fairIdx := search.NewStoreIndex(store, fairEmb, nil)
	defer func() { _ = fairIdx.Close() }()

	if _, _, err := fairIdx.Search(ctx, []durable.Scope{scopeB}, search.Query{Text: "quiet", Strategy: search.StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("warm scopeB: %v", err)
	}
	for s, burstScope := range burstScopes {
		queryText := "burst"
		if s == 0 {
			queryText = "cache"
		}
		if _, _, err := fairIdx.Search(ctx, []durable.Scope{burstScope}, search.Query{Text: queryText, Strategy: search.StrategyHybrid, Limit: 10}); err != nil {
			t.Fatalf("burst burstScopes[%d]: %v", s, err)
		}
	}
	if _, _, err := fairIdx.Search(ctx, []durable.Scope{scopeB}, search.Query{Text: "quiet", Strategy: search.StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("recheck scopeB: %v", err)
	}
	for _, text := range []string{"quiet topic one", "quiet topic two"} {
		if got := fairEmb.count(text); got != 1 {
			t.Fatalf("quiet scope vector %q Embed count = %d, want 1 (protected by scope-fair LRU)", text, got)
		}
	}
	if _, _, err := fairIdx.Search(ctx, []durable.Scope{scopeA}, search.Query{Text: "cache", Strategy: search.StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("recheck scopeA: %v", err)
	}
	recomputed := 0
	for i := 1; i <= windowSize; i++ {
		if fairEmb.count(fmt.Sprintf("cache item %03d", i)) >= 2 {
			recomputed++
		}
	}
	if recomputed == 0 {
		t.Fatalf("burst scopeA showed zero recomputed embeddings after exceeding DefaultMaxCachedVectors=%d, want real eviction", search.DefaultMaxCachedVectors)
	}
}
