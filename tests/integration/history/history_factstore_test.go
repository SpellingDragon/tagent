// Package history holds integration tests over the static uniform kernel.
package history

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/durable/durabletest"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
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
