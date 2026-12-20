package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

type seqCountingEmbedder struct {
	calls atomic.Int64
}

func (e *seqCountingEmbedder) Embed(_ context.Context, _ string) ([]float32, error) {
	e.calls.Add(1)
	return []float32{1, 0.5, 0.25}, nil
}

func integrityFactRecord(scope durable.Scope, id event.EventID, typ string, at time.Time, body []byte, summary string) durable.FactRecord {
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        id,
			Scope:     scope,
			Timestamp: at,
			Type:      typ,
			BodyLen:   int64(len(body)),
			Summary:   summary,
		},
		Body: body,
	}
}

func bodySHA256Hex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func flipFirstBodyByte(t *testing.T, logPath string) ([]byte, []byte) {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read %s: %v", logPath, err)
	}
	if len(raw) < 16 {
		t.Fatalf("log %s too short: %d bytes", logPath, len(raw))
	}
	headerLen := int(binary.LittleEndian.Uint32(raw[8:12]))
	bodyOffset := 12 + headerLen
	if bodyOffset >= len(raw)-4 {
		t.Fatalf("log %s has no body byte at offset %d (len=%d)", logPath, bodyOffset, len(raw))
	}
	corrupted := append([]byte(nil), raw...)
	corrupted[bodyOffset] ^= 0xff
	if err := os.WriteFile(logPath, corrupted, 0o644); err != nil {
		t.Fatalf("write corrupted %s: %v", logPath, err)
	}
	return raw, corrupted
}

func assertFileBytesExact(t *testing.T, path string, want []byte, label string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: read %s: %v", label, path, err)
	}
	if len(got) != len(want) || !bytes.Equal(got, want) {
		t.Errorf("%s: disk log changed (len=%d want=%d)", label, len(got), len(want))
	}
}

// TestFactStoreHeadersCRCReadSliceCopyAndSLRUAdmissionAboveCapacity verifies SLRU admission above capacity, ReadSlice copy isolation, and AppendCommitted headers.
func TestFactStoreHeadersCRCReadSliceCopyAndSLRUAdmissionAboveCapacity(t *testing.T) {
	ctx := context.Background()
	searchDir := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        searchDir,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("open search tier: %v", err)
	}
	defer func() { _ = tier.Close() }()

	var _ func(context.Context, ...durable.FactRecord) error = tier.Store.Append

	seedScope := durable.Session(event.Address{AgentID: "seed", SessionID: "warmup"})
	workScope := durable.Session(event.Address{AgentID: "work", SessionID: "active"})
	base := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)

	for i := 0; i < 64; i++ {
		rec := anchorEventRecord(t, seedScope, event.EventID(fmt.Sprintf("seed-%03d", i)), event.TypeAgentOutput, base.Add(time.Duration(i)*time.Second), "seed", fmt.Sprintf("seed warmup document number %d", i))
		if err := tier.Store.Append(ctx, rec); err != nil {
			t.Fatalf("append seed %d: %v", i, err)
		}
	}
	for i := 0; i < 80; i++ {
		rec := anchorEventRecord(t, workScope, event.EventID(fmt.Sprintf("work-%03d", i)), event.TypeAgentOutput, base.Add(time.Duration(100+i)*time.Second), "work", fmt.Sprintf("working set semantic candidate %d topic alpha", i))
		if err := tier.Store.Append(ctx, rec); err != nil {
			t.Fatalf("append work %d: %v", i, err)
		}
	}

	embedder := &seqCountingEmbedder{}
	searcher := NewStoreSearcher(tier.Store, embedder, NewRRFFusion())
	searcher.SetMaxCachedVectors(64)

	if _, err := searcher.Search(ctx, Query{Text: "seed warmup", Strategy: StrategyHybrid, Scopes: []durable.Scope{seedScope}, Limit: 20}); err != nil {
		t.Fatalf("warmup search: %v", err)
	}
	workQuery := Query{Text: "working set semantic topic alpha", Strategy: StrategyHybrid, Scopes: []durable.Scope{workScope}, Limit: 20}
	if _, err := searcher.Search(ctx, workQuery); err != nil {
		t.Fatalf("round 1 search: %v", err)
	}
	if got := searcher.vectors.sketch.estimate("work-000"); got != 1 {
		t.Errorf("sketch estimate(work-000) after round 1 = %d, want 1", got)
	}
	if _, err := searcher.Search(ctx, workQuery); err != nil {
		t.Fatalf("round 2 search: %v", err)
	}
	if got := searcher.vectors.sketch.estimate("work-000"); got < 2 {
		t.Errorf("sketch estimate(work-000) after round 2 = %d, want >= 2", got)
	}
	beforeRound3 := embedder.calls.Load()
	if _, err := searcher.Search(ctx, workQuery); err != nil {
		t.Fatalf("round 3 search: %v", err)
	}
	round3Calls := embedder.calls.Load() - beforeRound3
	if round3Calls > 32 {
		t.Errorf("round 3 embedder calls = %d for 80 candidates with maxEntries=64, want <= 32", round3Calls)
	}

	ledgerDir := t.TempDir()
	fileStore, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: ledgerDir, WriteRights: true})
	if err != nil {
		t.Fatalf("open file store: %v", err)
	}
	defer func() { _ = fileStore.Close() }()
	memStore := ledger.NewMemoryFactStore()
	defer func() { _ = memStore.Close() }()

	for _, entry := range []struct {
		name  string
		store durable.FactStore
	}{
		{name: "file", store: fileStore},
		{name: "memory", store: memStore},
	} {
		scope := durable.Session(event.Address{AgentID: "commit", SessionID: event.SessionID(entry.name)})
		bigBody := bytes.Repeat([]byte("ABCDEFGH"), 8192)
		smallBody := []byte("small-second-record")
		r1 := integrityFactRecord(scope, "rec-1", event.TypeAgentOutput, base, bigBody, "first")
		r2 := integrityFactRecord(scope, "rec-2", event.TypeAgentOutput, base.Add(time.Second), smallBody, "second")

		committed, err := ledger.AppendCommitted(ctx, entry.store, r1, r1, r2)
		if err != nil {
			t.Errorf("%s AppendCommitted(batch): %v", entry.name, err)
			continue
		}
		if len(committed) != 3 {
			t.Errorf("%s AppendCommitted returned %d items, want 3", entry.name, len(committed))
			continue
		}
		if !committed[0].Fresh || committed[0].Header.Seq <= 0 || committed[0].Header.PayloadSHA256 != bodySHA256Hex(bigBody) {
			t.Errorf("%s committed[0] = %+v, want fresh with seq and sha256", entry.name, committed[0])
		}
		if committed[1].Fresh || committed[1].Header.Seq != committed[0].Header.Seq || committed[1].Header.PayloadSHA256 != committed[0].Header.PayloadSHA256 {
			t.Errorf("%s committed[1] = %+v, want idempotent repeat matching committed[0]=%+v", entry.name, committed[1], committed[0])
		}
		if !committed[2].Fresh || committed[2].Header.Seq <= committed[0].Header.Seq || committed[2].Header.PayloadSHA256 != bodySHA256Hex(smallBody) {
			t.Errorf("%s committed[2] = %+v, want fresh increasing seq and sha256", entry.name, committed[2])
		}

		retry, err := ledger.AppendCommitted(ctx, entry.store, r1)
		if err != nil || len(retry) != 1 || retry[0].Fresh || retry[0].Header.Seq != committed[0].Header.Seq || retry[0].Header.PayloadSHA256 != committed[0].Header.PayloadSHA256 {
			t.Errorf("%s AppendCommitted(retry) = (%+v, %v), want fresh=false seq=%d", entry.name, retry, err, committed[0].Header.Seq)
		}

		conflict := integrityFactRecord(scope, "rec-1", event.TypeAgentOutput, base, []byte("mutated"), "conflict")
		freshAfterConflict := integrityFactRecord(scope, "rec-3", event.TypeAgentOutput, base.Add(2*time.Second), []byte("third"), "third")
		if _, err := ledger.AppendCommitted(ctx, entry.store, freshAfterConflict, conflict); !errors.Is(err, durable.ErrConflict) {
			t.Errorf("%s AppendCommitted(conflict) err = %v, want ErrConflict", entry.name, err)
		}

		headers, err := entry.store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
		if err != nil || len(headers) != 2 {
			t.Errorf("%s Scan(HeadersOnly) = (%d, %v), want 2", entry.name, len(headers), err)
		}
		for _, hdr := range headers {
			if hdr.Body != nil {
				t.Errorf("%s Scan(HeadersOnly) record %s carried non-nil body", entry.name, hdr.Header.ID)
			}
		}

		slice, total, ok, err := entry.store.ReadSlice(ctx, scope, "rec-1", 100, 16)
		if err != nil || !ok || total != int64(len(bigBody)) || !bytes.Equal(slice, bigBody[100:116]) {
			t.Errorf("%s ReadSlice = (len=%d total=%d ok=%v err=%v), want 16 matching bytes", entry.name, len(slice), total, ok, err)
		} else {
			if cap(slice) >= len(bigBody) {
				t.Errorf("%s ReadSlice returned slice with cap=%d pinning frame body len=%d", entry.name, cap(slice), len(bigBody))
			}
			slice[0] ^= 0xff
			again, _, okAgain, errAgain := entry.store.ReadSlice(ctx, scope, "rec-1", 100, 16)
			if errAgain != nil || !okAgain || !bytes.Equal(again, bigBody[100:116]) {
				t.Errorf("%s ReadSlice after caller mutation returned corrupted bytes (ok=%v err=%v)", entry.name, okAgain, errAgain)
			}
		}

		if _, err := entry.store.RotateToHistory(ctx, scope, committed[2].Header.Seq); err != nil {
			t.Errorf("%s RotateToHistory: %v", entry.name, err)
		}
		archivedSlice, archivedTotal, archivedOK, err := entry.store.ReadSlice(ctx, scope, "rec-1", 200, 16)
		if err != nil || !archivedOK || archivedTotal != int64(len(bigBody)) || !bytes.Equal(archivedSlice, bigBody[200:216]) || cap(archivedSlice) >= len(bigBody) {
			t.Errorf("%s archived ReadSlice = (len=%d cap=%d total=%d ok=%v err=%v)", entry.name, len(archivedSlice), cap(archivedSlice), archivedTotal, archivedOK, err)
		}
	}
}

// TestFactStoreRefusesCorruptBodyOnHeadersScanAndZeroLimitReadSlice verifies CRC32C refusal on headers-only scans, retries, and zero-limit ReadSlice.
func TestFactStoreRefusesCorruptBodyOnHeadersScanAndZeroLimitReadSlice(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	addr := event.Address{AgentID: "corrupt", SessionID: "body"}
	scope := durable.Session(addr)
	body := []byte("integrity-check-payload-bytes-0123456789")
	rec := integrityFactRecord(scope, "fact-1", event.TypeAgentOutput, base, body, "integrity")

	reopenRoot := t.TempDir()
	writer, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: reopenRoot, WriteRights: true})
	if err != nil {
		t.Fatalf("open reopen root: %v", err)
	}
	if err := writer.Append(ctx, rec); err != nil {
		t.Fatalf("append reopen fact: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close reopen root: %v", err)
	}
	reopenActive := filepath.Join(reopenRoot, filepath.FromSlash(ledger.SessionRangeKey(addr)), "active.log")
	_, reopenCorrupted := flipFirstBodyByte(t, reopenActive)

	reopened, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: reopenRoot, WriteRights: true})
	if err != nil {
		t.Fatalf("reopen corrupted store: %v", err)
	}
	if _, err := reopened.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("reopened Scan(HeadersOnly) err = %v, want ErrArchiveCorrupt", err)
	}
	if err := reopened.Append(ctx, rec); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("reopened idempotent Append err = %v, want ErrArchiveCorrupt", err)
	}
	if _, _, _, err := reopened.ReadSlice(ctx, scope, "fact-1", 0, 0); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("reopened ReadSlice(limit=0) err = %v, want ErrArchiveCorrupt", err)
	}
	assertFileBytesExact(t, reopenActive, reopenCorrupted, "reopened active.log")
	_ = reopened.Close()

	liveRoot := t.TempDir()
	liveStore, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: liveRoot, WriteRights: true})
	if err != nil {
		t.Fatalf("open live root: %v", err)
	}
	defer func() { _ = liveStore.Close() }()
	if err := liveStore.Append(ctx, rec); err != nil {
		t.Fatalf("append live fact: %v", err)
	}
	liveActive := filepath.Join(liveRoot, filepath.FromSlash(ledger.SessionRangeKey(addr)), "active.log")
	_, liveCorrupted := flipFirstBodyByte(t, liveActive)

	if _, err := liveStore.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("live Scan(HeadersOnly) err = %v, want ErrArchiveCorrupt", err)
	}
	if _, _, _, err := liveStore.ReadSlice(ctx, scope, "fact-1", 0, 0); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("live ReadSlice(limit=0) err = %v, want ErrArchiveCorrupt", err)
	}
	if _, _, _, err := liveStore.ReadSlice(ctx, scope, "fact-1", int64(len(body))+10, 10); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("live ReadSlice(offset>=len) err = %v, want ErrArchiveCorrupt", err)
	}
	assertFileBytesExact(t, liveActive, liveCorrupted, "live active.log")

	histRoot := t.TempDir()
	histStore, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: histRoot, WriteRights: true})
	if err != nil {
		t.Fatalf("open history root: %v", err)
	}
	if err := histStore.Append(ctx, rec); err != nil {
		t.Fatalf("append history fact: %v", err)
	}
	if _, err := histStore.RotateToHistory(ctx, scope, 2); err != nil {
		t.Fatalf("rotate history fact: %v", err)
	}
	if err := histStore.Close(); err != nil {
		t.Fatalf("close history root: %v", err)
	}
	histPath := filepath.Join(histRoot, filepath.FromSlash(ledger.SessionRangeKey(addr)), "history.log")
	_, histCorrupted := flipFirstBodyByte(t, histPath)

	histReopened, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: histRoot})
	if err != nil {
		t.Fatalf("reopen history root: %v", err)
	}
	defer func() { _ = histReopened.Close() }()
	if _, err := histReopened.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("history Scan(HeadersOnly) err = %v, want ErrArchiveCorrupt", err)
	}
	if _, _, _, err := histReopened.ReadSlice(ctx, scope, "fact-1", 0, 0); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("history ReadSlice(limit=0) err = %v, want ErrArchiveCorrupt", err)
	}
	assertFileBytesExact(t, histPath, histCorrupted, "corrupted history.log")
}
