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

// TestFactStoreActiveLogNeverTruncatesAndGetVerifiesChecksum keeps active.log intact and verifies frame checksums on read.
func TestFactStoreActiveLogNeverTruncatesAndGetVerifiesChecksum(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	verifySingleActiveLogAndCheckpoint(t, ctx, base)
	verifyColdScopeHeaderIndexResidency(t, ctx, base)

	root := t.TempDir()
	store, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open corrupt-body store: %v", err)
	}
	addr := event.Address{AgentID: "agent-body", SessionID: "session-body"}
	scope := durable.Session(addr)
	id := event.EventID("body-corrupt-1")
	body := []byte("get-corrupt-body-payload")
	if _, err := store.AppendCommitted(ctx, scope, testFactRecord(scope, id, "agent_output", base, body, "body")); err != nil {
		t.Fatalf("AppendCommitted body fact: %v", err)
	}
	got, held, err := store.Get(ctx, scope, id)
	if err != nil || !held || !bytes.Equal(got.Body, body) {
		t.Fatalf("Get(intact) = (%q, %v, %v), want %q", got.Body, held, err, body)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close body store: %v", err)
	}
	activePath := filepath.Join(root, filepath.FromSlash(SessionRangeKey(addr)), activeLogFileName)
	corrupted := append([]byte(nil), readLedgerLog(t, activePath)...)
	headerLen := int(binary.LittleEndian.Uint32(corrupted[8:12]))
	corrupted[factFrameFixedBytes+headerLen] ^= 0xff
	writeLedgerLog(t, activePath, corrupted)
	reopened, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("reopen corrupt-body store: %v", err)
	}
	damaged, held, err := reopened.Get(ctx, scope, id)
	if !errors.Is(err, durable.ErrArchiveCorrupt) || held {
		t.Errorf("Get(damaged body) = (%q, held=%v, err=%v), want ErrArchiveCorrupt refusal", damaged.Body, held, err)
	}
	assertLedgerLogUnchanged(t, activePath, corrupted, "damaged body active.log")
	if err := reopened.Close(); err != nil {
		t.Fatalf("close corrupt-body store: %v", err)
	}
}

func verifySingleActiveLogAndCheckpoint(t *testing.T, ctx context.Context, base time.Time) {
	t.Helper()
	root := t.TempDir()
	store, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	addr := event.Address{AgentID: "agent-seal", SessionID: "session-seal"}
	scope := durable.Session(addr)
	body1 := []byte("single-log-one")
	body2 := []byte("single-log-two")
	body3 := []byte("single-log-three")
	records := []durable.FactRecord{
		testFactRecord(scope, "seal-1", "agent_output", base, body1, "one"),
		testFactRecord(scope, "seal-2", "agent_output", base.Add(time.Second), body2, "two"),
		testFactRecord(scope, "seal-3", "agent_input", base.Add(2*time.Second), body3, "three"),
	}
	committed, err := store.AppendCommitted(ctx, scope, records...)
	if err != nil {
		t.Fatalf("AppendCommitted seal facts: %v", err)
	}
	if len(committed) != 3 || !committed[0].Fresh || committed[2].Header.Seq != 3 {
		t.Fatalf("AppendCommitted seal facts = %+v, want three fresh records ending at seq 3", committed)
	}
	dir := filepath.Join(root, filepath.FromSlash(SessionRangeKey(addr)))
	activePath := filepath.Join(dir, activeLogFileName)
	activeBefore := readLedgerLog(t, activePath)
	if len(activeBefore) == 0 {
		t.Fatalf("active.log is empty after commit")
	}
	if err := store.SaveCheckpoint(ctx, scope, 2, []byte("cp-v1")); err != nil {
		t.Fatalf("SaveCheckpoint v1: %v", err)
	}
	if err := store.SaveCheckpoint(ctx, scope, 3, []byte("cp-v2")); err != nil {
		t.Fatalf("SaveCheckpoint v2: %v", err)
	}
	for _, absent := range []string{"history.log", "rotate.intent", "active.log.switch", checkpointTempFileName} {
		if _, err := os.Stat(filepath.Join(dir, absent)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("retired or temp file %s exists under %s (err=%v)", absent, dir, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, checkpointFileName)); err != nil {
		t.Errorf("checkpoint.json missing: %v", err)
	}
	assertLedgerLogUnchanged(t, activePath, activeBefore, "active.log unchanged across checkpoint saves")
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
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	reader, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("reopen read view: %v", err)
	}
	reopenedRec, held, err := reader.Get(ctx, scope, "seal-1")
	if err != nil || !held || !bytes.Equal(reopenedRec.Body, body1) {
		t.Errorf("reopened Get(seal-1) = (%q, %v, %v), want %q", reopenedRec.Body, held, err, body1)
	}
	cp, ok, err := reader.LoadCheckpoint(ctx, scope)
	if err != nil || !ok || cp.CutSeq != 3 || string(cp.Payload) != "cp-v2" {
		t.Errorf("reopened LoadCheckpoint = (%+v, %v, %v), want cut 3 payload cp-v2", cp, ok, err)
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
	const residentCap = defaultResidentScopeLimit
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
		if _, err := store.AppendCommitted(ctx, scope, record); err != nil {
			t.Fatalf("AppendCommitted scope %d: %v", i, err)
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
	gotCold, held, err := store.Get(ctx, coldScope, "cold-000")
	if err != nil || !held || !bytes.Equal(gotCold.Body, coldBody) {
		t.Errorf("Get(evicted cold scope) = (%q, %v, %v), want %q", gotCold.Body, held, err, coldBody)
	}
	if len(fs.scopes) > residentCap {
		t.Errorf("resident scope count = %d after Get rebuild, want <= %d", len(fs.scopes), residentCap)
	}
	evictedScope := durable.Session(addrOf(1))
	wantBody := []byte("cold-scope-001-body-payload")
	scanned, err := store.Scan(ctx, durable.ScanQuery{Scope: evictedScope})
	if err != nil || len(scanned) != 1 || scanned[0].Header.ID != "cold-001" || !bytes.Equal(scanned[0].Body, wantBody) {
		t.Errorf("Scan(evicted cold scope) = (%d records, %v), want cold-001 body %q", len(scanned), err, wantBody)
	}
	appendScope := durable.Session(addrOf(2))
	extra := testFactRecord(appendScope, "cold-extra-002", "agent_output", base.Add(time.Hour), []byte("cold-extra-body"), "extra")
	if _, err := store.AppendCommitted(ctx, appendScope, extra); err != nil {
		t.Fatalf("AppendCommitted on evicted scope: %v", err)
	}
	afterAppend, err := store.Scan(ctx, durable.ScanQuery{Scope: appendScope})
	if err != nil || len(afterAppend) != 2 {
		t.Errorf("Scan(evicted scope after AppendCommitted) = (%d, %v), want 2 records", len(afterAppend), err)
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
				got, found, err := store.Get(ctx, scope, event.EventID(fmt.Sprintf("cold-%03d", i)))
				if err != nil || !found || !bytes.Equal(got.Body, body) {
					errs <- fmt.Errorf("scope %d Get = (%q, %v, %v)", i, got.Body, found, err)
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

// TestFactStoreRefusesTruncatedActiveLogAndCorruptFrames refuses torn tails, inflated lengths and corrupt frames without truncation.
func TestFactStoreRefusesTruncatedActiveLogAndCorruptFrames(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)
	verifyActiveTailRefusals(t, ctx)
	verifyInflatedActiveFrameRefusals(t, ctx)
	verifyCorruptFrameRefusals(t, ctx, base)
}

func verifyActiveTailRefusals(t *testing.T, ctx context.Context) {
	t.Helper()
	cases := []struct {
		name    string
		corrupt func(clean []byte, frames [][]byte) []byte
	}{
		{"short tail partial frame", func(clean []byte, frames [][]byte) []byte {
			return concatLedgerBytes(clean, frames[2][:len(frames[2])/2])
		}},
		{"all zero tail block", func(clean []byte, _ [][]byte) []byte {
			return concatLedgerBytes(clean, make([]byte, 48))
		}},
		{"truncated tail frame body", func(clean []byte, _ [][]byte) []byte {
			return append([]byte(nil), clean[:len(clean)-5]...)
		}},
	}
	for _, tc := range cases {
		root, scope, activePath, frames := buildCleanFactRoot(t, ctx)
		clean := readLedgerLog(t, activePath)
		corrupted := tc.corrupt(clean, frames)
		writeLedgerLog(t, activePath, corrupted)
		assertActiveScanRefuses(t, ctx, root, scope, activePath, corrupted, tc.name)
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
	assertActiveScanRefuses(t, ctx, root, scope, activePath, torn, "torn tail partial frame")
}

func verifyCorruptFrameRefusals(t *testing.T, ctx context.Context, base time.Time) {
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
	if _, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("headers-only Scan(damaged CRC frame) = %v, want ErrArchiveCorrupt", err)
	}
	got, held, err := store.Get(ctx, scope, "corrupt-2")
	if !errors.Is(err, durable.ErrArchiveCorrupt) || held {
		t.Errorf("Get(damaged CRC frame) = (%q, ok=%v, err=%v), want ErrArchiveCorrupt refusal", got.Body, held, err)
	}
	assertLedgerLogUnchanged(t, activePath, corrupted, "damaged CRC active.log")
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
	if _, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("headers-only Scan(damaged payload checksum frame) = %v, want ErrArchiveCorrupt", err)
	}
	got, held, err = store.Get(ctx, scope, "corrupt-2")
	if !errors.Is(err, durable.ErrArchiveCorrupt) || held {
		t.Errorf("Get(damaged payload checksum frame) = (%q, ok=%v, err=%v), want ErrArchiveCorrupt refusal", got.Body, held, err)
	}
	assertLedgerLogUnchanged(t, activePath, corrupted, "damaged payload checksum active.log")
	_ = store.Close()
}
