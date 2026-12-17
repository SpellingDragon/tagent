// Package history holds integration tests over the static uniform kernel.
package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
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

// TestSingleLayerFactStoreLifecycleAndRefusals checks the single-layer FactStore's six roles and retired layout refusal.
func TestSingleLayerFactStoreLifecycleAndRefusals(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	addr := event.Address{AgentID: "agent-a", SessionID: "history-session"}
	scope := durable.Session(addr)
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	batch := []durable.FactRecord{
		historyRecord(scope, "fact-1", "alpha", base),
		historyRecord(scope, "fact-2", "bravo", base.Add(time.Second)),
		historyRecord(scope, "fact-3", "charlie", base.Add(2*time.Second)),
	}
	if err := store.Append(ctx, batch...); err != nil {
		t.Fatalf("append batch: %v", err)
	}
	got, ok, err := store.Get(ctx, scope, "fact-2")
	if err != nil || !ok || string(got.Body) != "bravo" {
		t.Fatalf("Get fact-2 = (%q, %v, %v), want bravo", got.Body, ok, err)
	}
	slice, total, ok, err := store.ReadSlice(ctx, scope, "fact-2", 1, 2)
	if err != nil || !ok || total != 5 || string(slice) != "ra" {
		t.Fatalf("ReadSlice fact-2 = (%q, %d, %v, %v), want ra over 5", slice, total, ok, err)
	}
	if err := store.Append(ctx, batch[1]); err != nil {
		t.Fatalf("idempotent repeat error = %v, want nil", err)
	}
	conflict := historyRecord(scope, "fact-2", "different", base.Add(time.Second))
	if err := store.Append(ctx, conflict); !errors.Is(err, durable.ErrConflict) {
		t.Fatalf("conflicting repeat error = %v, want ErrConflict", err)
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
	result, err := store.RotateToHistory(ctx, scope, 3)
	if err != nil {
		t.Fatalf("RotateToHistory failed: %v", err)
	}
	if result.Archived != 2 || result.Remaining != 1 {
		t.Fatalf("rotation result = %+v, want archived 2 and remaining 1", result)
	}
	all, err := store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil || len(all) != 3 {
		t.Fatalf("scan after rotation = (%d, %v), want 3", len(all), err)
	}
	dir := filepath.Join(root, filepath.FromSlash(ledger.SessionRangeKey(addr)))
	for _, name := range []string{"active.log", "history.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("expected log file %s missing: %v", name, err)
		}
	}
	if _, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}); !errors.Is(err, durable.ErrRootWriteLocked) {
		t.Fatalf("second write open error = %v, want ErrRootWriteLocked", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	reader, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("open read view: %v", err)
	}
	got, ok, err = reader.Get(ctx, scope, "fact-2")
	if err != nil || !ok || string(got.Body) != "bravo" {
		t.Fatalf("read view Get fact-2 = (%q, %v, %v), want bravo", got.Body, ok, err)
	}
	if err := reader.Append(ctx, historyRecord(scope, "fact-4", "delta", base.Add(3*time.Second))); !errors.Is(err, durable.ErrReadWithoutWriteRights) {
		t.Fatalf("append on read view error = %v, want ErrReadWithoutWriteRights", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close read view: %v", err)
	}
	legacyRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(legacyRoot, "journal"), 0o755); err != nil {
		t.Fatalf("prepare legacy layout: %v", err)
	}
	if _, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: legacyRoot, WriteRights: true}); !errors.Is(err, durable.ErrJournalLegacyLayout) {
		t.Fatalf("legacy layout open error = %v, want ErrJournalLegacyLayout", err)
	}
}
