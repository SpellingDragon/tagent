// Package history holds integration tests over the static uniform kernel.
package history

import (
	"bytes"
	"context"
	"errors"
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
	dir := filepath.Join(root, filepath.FromSlash(ledger.SessionRangeKey(addr)))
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
	scopes, err := tier.ListScopes(ctx)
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
	asyncIdx := search.NewStoreIndex(store, asyncEmb, nil, search.WithVectorCacheCap(3))
	defer func() { _ = asyncIdx.Close() }()

	if err := asyncIdx.Index(ctx, durable.Scope{}, historyEventFactRecord(t, scopeA, "bad-scope", base, "bad")); !errors.Is(err, durable.ErrScopeMissing) {
		t.Fatalf("Index zero scope error = %v, want ErrScopeMissing", err)
	}
	if err := asyncIdx.Index(ctx, scopeB, historyEventFactRecord(t, scopeA, "mismatch-scope", base, "mismatch")); !errors.Is(err, durable.ErrScopeOwnerMismatch) {
		t.Fatalf("Index mismatched scope error = %v, want ErrScopeOwnerMismatch", err)
	}

	recs := []durable.FactRecord{
		historyEventFactRecord(t, scopeA, "ev-1", base, "cache item alpha"),
		historyEventFactRecord(t, scopeA, "ev-2", base.Add(time.Second), "cache item beta"),
		historyEventFactRecord(t, scopeA, "ev-3", base.Add(2*time.Second), "cache item gamma"),
		historyEventFactRecord(t, scopeA, "ev-4", base.Add(3*time.Second), "cache item delta"),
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

	start := time.Now()
	if err := asyncIdx.Index(ctx, scopeA, recs[0]); err != nil {
		t.Fatalf("async Index ev-1: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("async Index blocked caller for %v while embedder was gated", elapsed)
	}
	select {
	case <-asyncEmb.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background index worker did not pick up ev-1")
	}
	close(gate)
	waitEmbedCount(t, asyncEmb, "cache item alpha", 1)

	for _, idx := range []int{1, 2} {
		if err := asyncIdx.Index(ctx, scopeA, recs[idx]); err != nil {
			t.Fatalf("async Index recs[%d]: %v", idx, err)
		}
	}
	waitEmbedCount(t, asyncEmb, "cache item beta", 1)
	waitEmbedCount(t, asyncEmb, "cache item gamma", 1)

	if err := asyncIdx.Index(ctx, scopeA, recs[3]); err != nil {
		t.Fatalf("async Index ev-4: %v", err)
	}
	waitEmbedCount(t, asyncEmb, "cache item delta", 1)

	if _, _, err := asyncIdx.Search(ctx, []durable.Scope{scopeA}, search.Query{
		Text:     "cache item",
		Strategy: search.StrategyHybrid,
		Limit:    10,
	}); err != nil {
		t.Fatalf("Search after eviction: %v", err)
	}
	if got := asyncEmb.count("cache item alpha"); got != 2 {
		t.Fatalf("evicted oldest entry Embed count = %d, want 2 (proving real eviction above cap=3)", got)
	}
	if got := asyncEmb.count("cache item delta"); got != 1 {
		t.Fatalf("newest retained entry Embed count = %d, want 1", got)
	}

	quietRecs := []durable.FactRecord{
		historyEventFactRecord(t, scopeB, "q-1", base, "quiet topic one"),
		historyEventFactRecord(t, scopeB, "q-2", base.Add(time.Second), "quiet topic two"),
	}
	if _, err := store.AppendCommitted(ctx, scopeB, quietRecs...); err != nil {
		t.Fatalf("AppendCommitted scopeB: %v", err)
	}
	fairEmb := newHistoryEmbedder(nil)
	fairIdx := search.NewStoreIndex(store, fairEmb, nil, search.WithVectorCacheCap(5))
	defer func() { _ = fairIdx.Close() }()

	if _, _, err := fairIdx.Search(ctx, []durable.Scope{scopeB}, search.Query{Text: "quiet", Strategy: search.StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("warm scopeB: %v", err)
	}
	if _, _, err := fairIdx.Search(ctx, []durable.Scope{scopeA}, search.Query{Text: "cache", Strategy: search.StrategyHybrid, Limit: 10}); err != nil {
		t.Fatalf("burst scopeA: %v", err)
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
	for _, text := range []string{"cache item alpha", "cache item beta", "cache item gamma", "cache item delta"} {
		if fairEmb.count(text) >= 2 {
			recomputed++
		}
	}
	if recomputed == 0 {
		t.Fatal("burst scopeA showed zero recomputed embeddings after exceeding cap=5, want real eviction")
	}
}
