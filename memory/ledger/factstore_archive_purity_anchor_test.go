package ledger

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

func writeLedgerLog(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readLedgerLog(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func concatLedgerBytes(parts ...[]byte) []byte {
	out := make([]byte, 0)
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func assertLedgerLogUnchanged(t *testing.T, path string, want []byte, label string) {
	t.Helper()
	got := readLedgerLog(t, path)
	if len(got) != len(want) {
		t.Errorf("%s: file size changed from %d to %d, want zero truncation", label, len(want), len(got))
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s: file bytes were modified", label)
	}
}

func assertActiveScanRefuses(t *testing.T, ctx context.Context, root string, scope durable.Scope, activePath string, corrupted []byte, label string) {
	t.Helper()
	writer, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("%s: open write store: %v", label, err)
	}
	if _, err := writer.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("%s: write-rights Scan error = %v, want ErrArchiveCorrupt", label, err)
	}
	assertLedgerLogUnchanged(t, activePath, corrupted, label+" write-rights")
	_ = writer.Close()
	writeLedgerLog(t, activePath, corrupted)
	reader, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("%s: open read view: %v", label, err)
	}
	if _, err := reader.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("%s: read-only Scan error = %v, want ErrArchiveCorrupt", label, err)
	}
	assertLedgerLogUnchanged(t, activePath, corrupted, label+" read-only")
	_ = reader.Close()
}

func TestFactStoreHistoryNeverTruncatesAndReadSliceVerifiesChecksum(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	verifySealedHistoryReadSlice(t, ctx, base)
	verifyColdScopeHeaderIndexResidency(t, ctx, base)

	root := t.TempDir()
	store, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open corrupt-slice store: %v", err)
	}
	addr := event.Address{AgentID: "agent-slice", SessionID: "session-slice"}
	scope := durable.Session(addr)
	id := event.EventID("slice-corrupt-1")
	body := []byte("read-slice-corrupt-body")
	if err := store.Append(ctx, testFactRecord(scope, id, "agent_output", base, body, "slice")); err != nil {
		t.Fatalf("append slice fact: %v", err)
	}
	whole, total, held, err := store.ReadSlice(ctx, scope, id, 0, int64(len(body)))
	if err != nil || !held || total != int64(len(body)) || !bytes.Equal(whole, body) {
		t.Fatalf("ReadSlice(intact) = (%q, %d, %v, %v), want %q", whole, total, held, err, body)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close slice store: %v", err)
	}
	activePath := filepath.Join(root, filepath.FromSlash(SessionRangeKey(addr)), activeLogFileName)
	corrupted := append([]byte(nil), readLedgerLog(t, activePath)...)
	headerLen := int(binary.LittleEndian.Uint32(corrupted[8:12]))
	corrupted[factFrameFixedBytes+headerLen] ^= 0xff
	writeLedgerLog(t, activePath, corrupted)
	reopened, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("reopen corrupt-slice store: %v", err)
	}
	damaged, _, held, err := reopened.ReadSlice(ctx, scope, id, 0, int64(len(body)))
	if !errors.Is(err, durable.ErrArchiveCorrupt) || held {
		t.Errorf("ReadSlice(damaged body) = (%q, held=%v, err=%v), want ErrArchiveCorrupt refusal", damaged, held, err)
	}
	assertLedgerLogUnchanged(t, activePath, corrupted, "damaged body active.log")
	if err := reopened.Close(); err != nil {
		t.Fatalf("close corrupt-slice store: %v", err)
	}
}

func verifySealedHistoryReadSlice(t *testing.T, ctx context.Context, base time.Time) {
	t.Helper()
	root := t.TempDir()
	store, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	addr := event.Address{AgentID: "agent-seal", SessionID: "session-seal"}
	scope := durable.Session(addr)
	body1 := []byte("archived-planck-one")
	body2 := []byte("archived-planck-two")
	body3 := []byte("active-planck-three")
	records := []durable.FactRecord{
		testFactRecord(scope, "seal-1", "agent_output", base, body1, "one"),
		testFactRecord(scope, "seal-2", "agent_output", base.Add(time.Second), body2, "two"),
		testFactRecord(scope, "seal-3", "agent_input", base.Add(2*time.Second), body3, "three"),
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append seal facts: %v", err)
	}
	rotated, err := store.RotateToHistory(ctx, scope, 3)
	if err != nil {
		t.Fatalf("RotateToHistory: %v", err)
	}
	if rotated.Archived != 2 || rotated.Remaining != 1 {
		t.Fatalf("RotateToHistory = %+v, want archived 2 remaining 1", rotated)
	}
	dir := filepath.Join(root, filepath.FromSlash(SessionRangeKey(addr)))
	historyPath := filepath.Join(dir, historyLogFileName)
	sealedHistory := readLedgerLog(t, historyPath)
	if len(sealedHistory) == 0 {
		t.Fatalf("history.log is empty after rotation")
	}
	slice, total, held, err := store.ReadSlice(ctx, scope, "seal-1", 0, 8)
	if err != nil || !held || total != int64(len(body1)) || !bytes.Equal(slice, body1[:8]) {
		t.Errorf("ReadSlice(sealed seal-1) = (%q, %d, %v, %v), want %q", slice, total, held, err, body1[:8])
	}
	tail, total, held, err := store.ReadSlice(ctx, scope, "seal-2", int64(len(body2)-4), 64)
	if err != nil || !held || total != int64(len(body2)) || !bytes.Equal(tail, body2[len(body2)-4:]) {
		t.Errorf("ReadSlice(sealed seal-2 tail) = (%q, %d, %v, %v), want %q", tail, total, held, err, body2[len(body2)-4:])
	}
	whole, total, held, err := store.ReadSlice(ctx, scope, "seal-3", 0, int64(len(body3)))
	if err != nil || !held || total != int64(len(body3)) || !bytes.Equal(whole, body3) {
		t.Errorf("ReadSlice(active seal-3) = (%q, %d, %v, %v), want %q", whole, total, held, err, body3)
	}
	scanned, err := store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil || len(scanned) != 3 {
		t.Fatalf("Scan(seal scope) = (%d, %v), want 3", len(scanned), err)
	}
	wantBodies := map[event.EventID][]byte{"seal-1": body1, "seal-2": body2, "seal-3": body3}
	for _, record := range scanned {
		if !bytes.Equal(record.Body, wantBodies[record.Header.ID]) {
			t.Errorf("Scan body of %s = %q, want %q", record.Header.ID, record.Body, wantBodies[record.Header.ID])
		}
	}
	assertLedgerLogUnchanged(t, historyPath, sealedHistory, "sealed history after reads")
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	reader, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("reopen read view: %v", err)
	}
	reopenedSlice, total, held, err := reader.ReadSlice(ctx, scope, "seal-1", 3, 4)
	if err != nil || !held || total != int64(len(body1)) || !bytes.Equal(reopenedSlice, body1[3:7]) {
		t.Errorf("reopened ReadSlice(seal-1) = (%q, %d, %v, %v), want %q", reopenedSlice, total, held, err, body1[3:7])
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close read view: %v", err)
	}
}

func verifyColdScopeHeaderIndexResidency(t *testing.T, ctx context.Context, base time.Time) {
	t.Helper()
	root := t.TempDir()
	store, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	fs, ok := store.(*fileFactStore)
	if !ok {
		t.Fatalf("OpenFactStore(journal) returned %T, want *fileFactStore", store)
	}
	const residentCap = 64
	const scopeCount = 96
	addrOf := func(i int) event.Address {
		return event.Address{AgentID: "agent-cold", SessionID: event.SessionID(fmt.Sprintf("session-cold-%02d", i))}
	}
	coldBody := []byte("cold-scope-000-payload-bytes")
	bodyOf := func(i int) []byte {
		if i == 0 {
			return coldBody
		}
		return []byte(fmt.Sprintf("cold-scope-%03d-body-payload", i))
	}
	for i := 0; i < scopeCount; i++ {
		scope := durable.Session(addrOf(i))
		record := testFactRecord(scope, event.EventID(fmt.Sprintf("cold-%03d", i)), "agent_output", base.Add(time.Duration(i)*time.Second), bodyOf(i), "cold")
		if err := store.Append(ctx, record); err != nil {
			t.Fatalf("append scope %d: %v", i, err)
		}
	}
	if len(fs.scopes) > residentCap {
		t.Errorf("resident scope count = %d after touching %d scopes, want <= %d", len(fs.scopes), scopeCount, residentCap)
	}
	coldScope := durable.Session(addrOf(0))
	coldKey := SessionRangeKey(addrOf(0))
	if _, resident := fs.scopes[coldKey]; resident {
		t.Errorf("oldest cold scope %s is still resident after touching %d scopes", coldKey, scopeCount)
	}
	slice, total, held, err := store.ReadSlice(ctx, coldScope, "cold-000", 5, 11)
	if err != nil || !held || total != int64(len(coldBody)) || !bytes.Equal(slice, coldBody[5:16]) {
		t.Errorf("ReadSlice(evicted cold scope) = (%q, %d, %v, %v), want %q", slice, total, held, err, coldBody[5:16])
	}
	if len(fs.scopes) > residentCap {
		t.Errorf("resident scope count = %d after ReadSlice rebuild, want <= %d", len(fs.scopes), residentCap)
	}
	evictedScope := durable.Session(addrOf(1))
	wantBody := []byte("cold-scope-001-body-payload")
	scanned, err := store.Scan(ctx, durable.ScanQuery{Scope: evictedScope})
	if err != nil || len(scanned) != 1 || scanned[0].Header.ID != "cold-001" || !bytes.Equal(scanned[0].Body, wantBody) {
		t.Errorf("Scan(evicted cold scope) = (%d records, %v), want cold-001 body %q", len(scanned), err, wantBody)
	}
	appendScope := durable.Session(addrOf(2))
	extra := testFactRecord(appendScope, "cold-extra-002", "agent_output", base.Add(time.Hour), []byte("cold-extra-body"), "extra")
	if err := store.Append(ctx, extra); err != nil {
		t.Fatalf("append on evicted scope: %v", err)
	}
	afterAppend, err := store.Scan(ctx, durable.ScanQuery{Scope: appendScope})
	if err != nil || len(afterAppend) != 2 {
		t.Errorf("Scan(evicted scope after Append) = (%d, %v), want 2 records", len(afterAppend), err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for step := 0; step < 16; step++ {
				i := (g + step*7) % 32
				scope := durable.Session(addrOf(i))
				body := bodyOf(i)
				got, totalLen, found, err := store.ReadSlice(ctx, scope, event.EventID(fmt.Sprintf("cold-%03d", i)), 0, int64(len(body)))
				if err != nil || !found || totalLen != int64(len(body)) || !bytes.Equal(got, body) {
					errs <- fmt.Errorf("scope %d ReadSlice = (%q, %d, %v, %v)", i, got, totalLen, found, err)
					return
				}
				records, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
				wantRecords := 1
				if i == 2 {
					wantRecords = 2
				}
				firstID := event.EventID(fmt.Sprintf("cold-%03d", i))
				if err != nil || len(records) != wantRecords || records[0].Header.ID != firstID {
					errs <- fmt.Errorf("scope %d Scan = (%d, %v)", i, len(records), err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent cold scope read: %v", err)
	}
	if len(fs.scopes) > residentCap {
		t.Errorf("resident scope count = %d after concurrent reads, want <= %d", len(fs.scopes), residentCap)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

func TestFactStoreRefusesTruncatedHistoryAndCorruptSliceBody(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)
	verifyArchivedHistoryTailRefusals(t, ctx, base)
	verifyInflatedActiveFrameRefusals(t, ctx)
	verifyCorruptSliceRefusals(t, ctx, base)
}

func buildSealedLedgerHistory(t *testing.T, ctx context.Context, base time.Time) (root string, scope durable.Scope, historyPath string, historyBytes, activeBytes []byte) {
	t.Helper()
	root = t.TempDir()
	store, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open rotated store: %v", err)
	}
	addr := event.Address{AgentID: "agent-arch", SessionID: "session-rotated"}
	scope = durable.Session(addr)
	records := []durable.FactRecord{
		testFactRecord(scope, "arch-1", "agent_output", base, []byte("archived-one"), "one"),
		testFactRecord(scope, "arch-2", "agent_output", base.Add(time.Second), []byte("archived-two"), "two"),
		testFactRecord(scope, "arch-3", "agent_output", base.Add(2*time.Second), []byte("active-three"), "three"),
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append rotated facts: %v", err)
	}
	if _, err := store.RotateToHistory(ctx, scope, 3); err != nil {
		t.Fatalf("RotateToHistory: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close rotated store: %v", err)
	}
	dir := filepath.Join(root, filepath.FromSlash(SessionRangeKey(addr)))
	historyPath = filepath.Join(dir, historyLogFileName)
	historyBytes = readLedgerLog(t, historyPath)
	activeBytes = readLedgerLog(t, filepath.Join(dir, activeLogFileName))
	if len(historyBytes) == 0 || len(activeBytes) == 0 {
		t.Fatalf("rotated logs are empty (history=%d active=%d)", len(historyBytes), len(activeBytes))
	}
	return root, scope, historyPath, historyBytes, activeBytes
}

func verifyArchivedHistoryTailRefusals(t *testing.T, ctx context.Context, base time.Time) {
	t.Helper()
	cases := []struct {
		name    string
		corrupt func(history, active []byte) []byte
	}{
		{"short tail partial frame", func(history, active []byte) []byte {
			return concatLedgerBytes(history, active[:len(active)/2])
		}},
		{"all zero tail block", func(history, active []byte) []byte {
			return concatLedgerBytes(history, make([]byte, 48))
		}},
		{"truncated tail frame body", func(history, active []byte) []byte {
			return append([]byte(nil), history[:len(history)-5]...)
		}},
	}
	for _, tc := range cases {
		root, scope, historyPath, historyBytes, activeBytes := buildSealedLedgerHistory(t, ctx, base)
		corrupted := tc.corrupt(historyBytes, activeBytes)
		writeLedgerLog(t, historyPath, corrupted)
		writer, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
		if err != nil {
			t.Fatalf("%s: open write store: %v", tc.name, err)
		}
		if _, err := writer.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
			t.Errorf("%s: write-rights Scan on corrupted history error = %v, want ErrArchiveCorrupt", tc.name, err)
		}
		assertLedgerLogUnchanged(t, historyPath, corrupted, tc.name+" write-rights scan of archived history")
		_ = writer.Close()
		writeLedgerLog(t, historyPath, corrupted)
		reader, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root})
		if err != nil {
			t.Fatalf("%s: open read view: %v", tc.name, err)
		}
		if _, err := reader.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
			t.Errorf("%s: read-only Scan on corrupted history error = %v, want ErrArchiveCorrupt", tc.name, err)
		}
		assertLedgerLogUnchanged(t, historyPath, corrupted, tc.name+" read-only scan of archived history")
		_ = reader.Close()
	}
}

func verifyInflatedActiveFrameRefusals(t *testing.T, ctx context.Context) {
	t.Helper()
	root, scope, activePath, frames := buildCleanFactRoot(t, ctx)
	remaining := int64(len(frames[1]) + len(frames[2]))
	inflatedHeaderLen := uint32(remaining + 128)
	inflatedTotalLen := uint32(int64(factFrameFixedBytes) + int64(inflatedHeaderLen) + 4 + 64)
	mutated := append([]byte(nil), frames[1]...)
	binary.LittleEndian.PutUint32(mutated[4:8], inflatedTotalLen)
	binary.LittleEndian.PutUint32(mutated[8:12], inflatedHeaderLen)
	corrupted := concatLedgerBytes(frames[0], mutated, frames[2])
	writeLedgerLog(t, activePath, corrupted)
	assertActiveScanRefuses(t, ctx, root, scope, activePath, corrupted, "inflated header length")

	root, scope, activePath, frames = buildCleanFactRoot(t, ctx)
	mutated = append([]byte(nil), frames[1]...)
	binary.LittleEndian.PutUint32(mutated[4:8], binary.LittleEndian.Uint32(mutated[4:8])+4096)
	corrupted = concatLedgerBytes(frames[0], mutated, frames[2])
	writeLedgerLog(t, activePath, corrupted)
	assertActiveScanRefuses(t, ctx, root, scope, activePath, corrupted, "inflated total length")

	root, scope, activePath, frames = buildCleanFactRoot(t, ctx)
	headerLen := binary.LittleEndian.Uint32(frames[1][8:12])
	var wire factWireHeader
	if err := json.Unmarshal(frames[1][factFrameFixedBytes:factFrameFixedBytes+headerLen], &wire); err != nil {
		t.Fatalf("decode middle frame header: %v", err)
	}
	wire.BodyLen = 2048
	headerJSON, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("encode inflated header: %v", err)
	}
	totalLen := uint32(factFrameFixedBytes + len(headerJSON) + int(wire.BodyLen) + 4)
	fixed := make([]byte, factFrameFixedBytes)
	copy(fixed[0:4], factFrameMagic[:])
	binary.LittleEndian.PutUint32(fixed[4:8], totalLen)
	binary.LittleEndian.PutUint32(fixed[8:12], uint32(len(headerJSON)))
	corrupted = concatLedgerBytes(frames[0], fixed, headerJSON, frames[2])
	writeLedgerLog(t, activePath, corrupted)
	assertActiveScanRefuses(t, ctx, root, scope, activePath, corrupted, "self consistent oversized body")

	root, scope, activePath, frames = buildCleanFactRoot(t, ctx)
	clean := readLedgerLog(t, activePath)
	torn := concatLedgerBytes(clean, frames[2][:len(frames[2])/2])
	writeLedgerLog(t, activePath, torn)
	reader, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("open read view: %v", err)
	}
	readHeaders, err := reader.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil || len(readHeaders) != 3 {
		t.Errorf("read-only torn tail Scan = (%d, %v), want 3 headers", len(readHeaders), err)
	}
	assertLedgerLogUnchanged(t, activePath, torn, "read-only torn tail")
	_ = reader.Close()
	writer, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open write store: %v", err)
	}
	writeHeaders, err := writer.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil || len(writeHeaders) != 3 {
		t.Errorf("write-rights torn tail Scan = (%d, %v), want 3 headers", len(writeHeaders), err)
	}
	after := readLedgerLog(t, activePath)
	if !bytes.Equal(after, clean) {
		t.Errorf("write-rights torn tail truncated to %d bytes, want clean size %d", len(after), len(clean))
	}
	_ = writer.Close()
}

func verifyCorruptSliceRefusals(t *testing.T, ctx context.Context, base time.Time) {
	t.Helper()
	root, scope, activePath, frames := buildCleanFactRoot(t, ctx)
	badCRC := append([]byte(nil), frames[1]...)
	badCRC[len(badCRC)-5] ^= 0xff
	corrupted := concatLedgerBytes(frames[0], badCRC, frames[2])
	writeLedgerLog(t, activePath, corrupted)
	store, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	headers, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil || len(headers) != 3 {
		t.Fatalf("headers-only Scan = (%d, %v), want 3 header records", len(headers), err)
	}
	body, _, held, err := store.ReadSlice(ctx, scope, "corrupt-2", 0, 4)
	if !errors.Is(err, durable.ErrArchiveCorrupt) || held {
		t.Errorf("ReadSlice(damaged CRC frame) = (%q, ok=%v, err=%v), want ErrArchiveCorrupt refusal", body, held, err)
	}
	good, total, held, err := store.ReadSlice(ctx, scope, "corrupt-1", 0, 4)
	if err != nil || !held || total != 8 || string(good) != "body" {
		t.Errorf("ReadSlice(intact frame) = (%q, %d, %v, %v), want body over 8", good, total, held, err)
	}
	_ = store.Close()

	root, scope, activePath, frames = buildCleanFactRoot(t, ctx)
	badRecord := testFactRecord(scope, "corrupt-2", "agent_output", base.Add(time.Second), []byte("body-two"), "two")
	badRecord.Header.Seq = 2
	badRecord.Header.BodyLen = int64(len(badRecord.Body))
	badRecord.Header.PayloadSHA256 = strings.Repeat("0", 64)
	badFrame, err := encodeFactFrame(badRecord)
	if err != nil {
		t.Fatalf("encode damaged payload frame: %v", err)
	}
	corrupted = concatLedgerBytes(frames[0], badFrame, frames[2])
	writeLedgerLog(t, activePath, corrupted)
	store, err = OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	headers, err = store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil || len(headers) != 3 {
		t.Fatalf("headers-only Scan = (%d, %v), want 3 header records", len(headers), err)
	}
	body, _, held, err = store.ReadSlice(ctx, scope, "corrupt-2", 0, 3)
	if !errors.Is(err, durable.ErrArchiveCorrupt) || held {
		t.Errorf("ReadSlice(damaged payload checksum frame) = (%q, ok=%v, err=%v), want ErrArchiveCorrupt refusal", body, held, err)
	}
	_ = store.Close()
}
