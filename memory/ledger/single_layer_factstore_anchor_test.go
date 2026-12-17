package ledger

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// testFactRecord builds one fact record whose body length, sequence and payload
// digest are left for the store to fill.
func testFactRecord(scope durable.Scope, id event.EventID, typ string, ts time.Time, body []byte, summary string) durable.FactRecord {
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:            id,
			Scope:         scope,
			Timestamp:     ts,
			Type:          typ,
			Summary:       summary,
			Meta:          map[string]string{"summary": summary, "custom": "meta-" + string(id)},
			CausationID:   event.EventID("cause-" + string(id)),
			CorrelationID: "corr-" + string(id),
		},
		Body: body,
	}
}

// fileSizeOf answers one file's byte size.
func fileSizeOf(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Size()
}

// splitFactFrames splits one active log into its raw frames.
func splitFactFrames(t *testing.T, raw []byte) [][]byte {
	t.Helper()
	var frames [][]byte
	for offset := 0; offset < len(raw); {
		if len(raw)-offset < factFrameFixedBytes {
			t.Fatalf("raw log tail too short at offset %d", offset)
		}
		total := int(binary.LittleEndian.Uint32(raw[offset+4 : offset+8]))
		if total < factFrameMinBytes || offset+total > len(raw) {
			t.Fatalf("raw log frame at offset %d declares bad length %d", offset, total)
		}
		frames = append(frames, append([]byte(nil), raw[offset:offset+total]...))
		offset += total
	}
	return frames
}

// buildCleanFactRoot writes three clean facts into one session scope, closes
// the store, and returns the raw frames of active.log.
func buildCleanFactRoot(t *testing.T, ctx context.Context) (root string, scope durable.Scope, activePath string, frames [][]byte) {
	t.Helper()
	root = t.TempDir()
	store, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open clean store: %v", err)
	}
	addr := event.Address{AgentID: "agent-a", SessionID: "session-corrupt"}
	scope = durable.Session(addr)
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	records := []durable.FactRecord{
		testFactRecord(scope, "corrupt-1", "agent_output", base, []byte("body-one"), "one"),
		testFactRecord(scope, "corrupt-2", "agent_output", base.Add(time.Second), []byte("body-two"), "two"),
		testFactRecord(scope, "corrupt-3", "agent_input", base.Add(2*time.Second), []byte("body-three"), "three"),
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append clean facts: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close clean store: %v", err)
	}
	dir := filepath.Join(root, filepath.FromSlash(SessionRangeKey(addr)))
	activePath = filepath.Join(dir, activeLogFileName)
	raw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("read clean active.log: %v", err)
	}
	frames = splitFactFrames(t, raw)
	if len(frames) != 3 {
		t.Fatalf("clean active.log holds %d frames, want 3", len(frames))
	}
	return root, scope, activePath, frames
}

// TestSingleLayerFactStorePreservesSixRolesWithZeroHistoryRescan checks all six FactStore roles end to end with zero history rescan.
// - Retired double-layer engine files and fields are gone.
// - Unknown tier names and a missing root are refused by name.
// - Exclusive root write lock refuses a second writer while admitting a reader.
// - Point reads auto-fill sequence, body length and payload digest.
// - Metadata returned to a caller is an independent copy.
// - Idempotent repeat of the same batch writes no second frame.
// - Scope scans filter, order and page over headers.
// - Sibling scopes and the framework range stay apart.
// - Single-layer directory layout creates no retired journal directory.
// - Rotation moves older frames into history.log and syncs the scope directory.
// - Close is idempotent, releases the root lock, and later calls answer ErrClosed.
// - Hidden history.log: appends use the in-memory header index without rescanning.
// - A corrupt sleeping sibling scope is untouched while another scope scans.
// - Scope listing and watermarks stat files without opening sleeping scope logs.
// - The in-memory tier answers the same six roles over the same vocabulary.
func TestSingleLayerFactStorePreservesSixRolesWithZeroHistoryRescan(t *testing.T) {
	ctx := context.Background()

	for _, gone := range []string{
		"atomic_store.go",
		"journal_kv.go",
		"kv_original_store.go",
		"kv_resident.go",
		"original_store.go",
		"segment_query_index.go",
		"segment_store.go",
		"session_navigation.go",
		"journal.go",
		"session_journal.go",
		"archive_read.go",
	} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("retired double-layer engine file %s still exists", gone)
		}
	}
	configText, err := os.ReadFile("config.go")
	if err != nil {
		t.Fatalf("read config.go: %v", err)
	}
	if !strings.Contains(string(configText), "func OpenFactStore(") {
		t.Errorf("memory/ledger/config.go does not declare OpenFactStore")
	}
	if !strings.Contains(string(configText), "func OpenTier(") {
		t.Errorf("memory/ledger/config.go does not declare OpenTier")
	}
	if !strings.Contains(string(configText), "func (t *Tier) Close()") {
		t.Errorf("memory/ledger/config.go does not declare Tier.Close")
	}
	if _, held := reflect.TypeOf(StorageConfig{}).FieldByName("RetentionWindows"); held {
		t.Errorf("StorageConfig still declares retired field RetentionWindows")
	}
	if _, held := reflect.TypeOf(StorageConfig{}).FieldByName("Engine"); held {
		t.Errorf("StorageConfig still declares retired field Engine")
	}
	if _, held := reflect.TypeOf(OriginalRef{}).FieldByName("RetentionPolicy"); held {
		t.Errorf("OriginalRef still declares retired field RetentionPolicy")
	}
	if _, held := reflect.TypeOf(OriginalRef{}).FieldByName("Integrity"); held {
		t.Errorf("OriginalRef still declares retired field Integrity")
	}

	for _, bad := range []StorageType{StorageType("file"), StorageType("rustviking"), StorageType("")} {
		if _, err := OpenFactStore(ctx, StorageConfig{Type: bad, Root: t.TempDir()}); !errors.Is(err, ErrUnknownTier) {
			t.Errorf("OpenFactStore(%q) error = %v, want ErrUnknownTier", bad, err)
		}
	}
	if _, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal}); !errors.Is(err, ErrRootRequired) {
		t.Errorf("OpenFactStore(journal without root) error = %v, want ErrRootRequired", err)
	}

	root := t.TempDir()
	tier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier(journal): %v", err)
	}
	if tier.Store == nil {
		t.Fatalf("OpenTier returned a nil FactStore")
	}
	if !tier.Capabilities.Durable || !tier.Capabilities.AtomicBatch || tier.Capabilities.Tier != StorageJournal {
		t.Errorf("journal tier capabilities = %+v, want durable atomic journal tier", tier.Capabilities)
	}

	if second, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true}); err == nil {
		_ = second.Close()
		t.Errorf("second write-rights open succeeded, want ErrRootWriteLocked")
	} else if !errors.Is(err, durable.ErrRootWriteLocked) {
		t.Errorf("second write-rights open error = %v, want durable.ErrRootWriteLocked", err)
	}
	reader, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("read-only OpenFactStore beside writer: %v", err)
	}
	if err := reader.Append(ctx, testFactRecord(durable.Framework(), "reader-refused", "config", time.Now(), []byte("x"), "x")); !errors.Is(err, durable.ErrReadWithoutWriteRights) {
		t.Errorf("read-only Append error = %v, want durable.ErrReadWithoutWriteRights", err)
	}
	if _, err := reader.RotateToHistory(ctx, durable.Framework(), 1); !errors.Is(err, durable.ErrReadWithoutWriteRights) {
		t.Errorf("read-only RotateToHistory error = %v, want durable.ErrReadWithoutWriteRights", err)
	}

	scopeA := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-alpha"})
	scopeB := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-beta"})
	scopeC := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-gamma"})
	framework := durable.Framework()
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	bigBody := bytes.Repeat([]byte("0123456789abcdef"), 8192)
	smallA1 := []byte("alpha-one")
	mediumA3 := []byte("alpha-three-body")

	recA1 := testFactRecord(scopeA, "fact-a-1", "agent_output", base, smallA1, "first")
	recA2 := testFactRecord(scopeA, "fact-a-2", "external_input", base.Add(time.Second), bigBody, "second-big")
	recA3 := testFactRecord(scopeA, "fact-a-3", "agent_output", base.Add(2*time.Second), mediumA3, "third")
	batchA := []durable.FactRecord{recA1, recA2, recA3}
	if err := tier.Store.Append(ctx, batchA...); err != nil {
		t.Fatalf("Append(scopeA batch): %v", err)
	}
	if err := tier.Store.Append(ctx); err != nil {
		t.Errorf("Append(empty batch) = %v, want nil", err)
	}

	dirA := filepath.Join(root, filepath.FromSlash(SessionRangeKey(event.Address{AgentID: "agent-a", SessionID: "session-alpha"})))
	activePathA := filepath.Join(dirA, activeLogFileName)

	gotA1, ok, err := tier.Store.Get(ctx, scopeA, "fact-a-1")
	if err != nil || !ok {
		t.Fatalf("Get(fact-a-1) = (ok=%v, err=%v), want held", ok, err)
	}
	if !bytes.Equal(gotA1.Body, smallA1) {
		t.Errorf("Get(fact-a-1) body = %q, want %q", gotA1.Body, smallA1)
	}
	if gotA1.Header.Scope != scopeA {
		t.Errorf("Get(fact-a-1) scope = %s, want %s", gotA1.Header.Scope, scopeA)
	}
	if gotA1.Header.BodyLen != int64(len(smallA1)) {
		t.Errorf("Get(fact-a-1) BodyLen = %d, want %d", gotA1.Header.BodyLen, len(smallA1))
	}
	if gotA1.Header.PayloadSHA256 != payloadSHA256(smallA1) {
		t.Errorf("Get(fact-a-1) PayloadSHA256 = %q, want %q", gotA1.Header.PayloadSHA256, payloadSHA256(smallA1))
	}
	if !gotA1.Header.Timestamp.Equal(base) {
		t.Errorf("Get(fact-a-1) timestamp = %v, want %v", gotA1.Header.Timestamp, base)
	}
	if gotA1.Header.Summary != "first" || gotA1.Header.Meta["custom"] != "meta-fact-a-1" ||
		gotA1.Header.CausationID != "cause-fact-a-1" || gotA1.Header.CorrelationID != "corr-fact-a-1" {
		t.Errorf("Get(fact-a-1) header fields = %+v, want the committed summary, meta and lineage", gotA1.Header)
	}
	if _, ok, err := tier.Store.Get(ctx, scopeA, "missing-fact"); err != nil || ok {
		t.Errorf("Get(missing-fact) = (ok=%v, err=%v), want absent nil error", ok, err)
	}
	if _, ok, err := tier.Store.Get(ctx, durable.Scope{}, "fact-a-1"); !errors.Is(err, durable.ErrScopeMissing) || ok {
		t.Errorf("Get(zero scope) = (ok=%v, err=%v), want ErrScopeMissing", ok, err)
	}
	if _, ok, err := tier.Store.Get(ctx, scopeA, ""); !errors.Is(err, durable.ErrEventKeyRequired) || ok {
		t.Errorf("Get(empty id) = (ok=%v, err=%v), want ErrEventKeyRequired", ok, err)
	}

	gotA1.Header.Meta["custom"] = "caller-mutation"
	againA1, ok, err := tier.Store.Get(ctx, scopeA, "fact-a-1")
	if err != nil || !ok || againA1.Header.Meta["custom"] != "meta-fact-a-1" {
		t.Errorf("stored metadata was mutated by caller: (%q, ok=%v, err=%v)", againA1.Header.Meta["custom"], ok, err)
	}

	sizeBeforeRepeat := fileSizeOf(t, activePathA)
	if err := tier.Store.Append(ctx, batchA...); err != nil {
		t.Fatalf("idempotent Append(batchA): %v", err)
	}
	if got := fileSizeOf(t, activePathA); got != sizeBeforeRepeat {
		t.Errorf("idempotent Append changed active.log size %d -> %d", sizeBeforeRepeat, got)
	}
	headersA, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeA, HeadersOnly: true})
	if err != nil || len(headersA) != 3 {
		t.Fatalf("Scan(scopeA headers) = (%d records, %v), want 3", len(headersA), err)
	}
	for i, rec := range headersA {
		if rec.Body != nil {
			t.Errorf("HeadersOnly scan record %d carries a body", i)
		}
		if rec.Header.PayloadSHA256 == "" || rec.Header.BodyLen <= 0 {
			t.Errorf("HeadersOnly scan record %d header = %+v, want checksum and body length", i, rec.Header)
		}
		if i > 0 && rec.Header.Seq <= headersA[i-1].Header.Seq {
			t.Errorf("auto sequence order = %d after %d, want strictly increasing", rec.Header.Seq, headersA[i-1].Header.Seq)
		}
	}

	// Byte-range direct read over the oversized body.
	const sliceOffset = 1000
	const sliceLimit = 4096
	slice, totalLen, sliceOK, err := tier.Store.ReadSlice(ctx, scopeA, "fact-a-2", sliceOffset, sliceLimit)
	if err != nil || !sliceOK || totalLen != int64(len(bigBody)) {
		t.Fatalf("ReadSlice(fact-a-2) = (ok=%v, total=%d, err=%v), want ok total %d", sliceOK, totalLen, err, len(bigBody))
	}
	if !bytes.Equal(slice, bigBody[sliceOffset:sliceOffset+sliceLimit]) {
		t.Errorf("ReadSlice(fact-a-2) returned a mismatched byte range")
	}
	tailLen := 10
	tail, totalLen, sliceOK, err := tier.Store.ReadSlice(ctx, scopeA, "fact-a-2", int64(len(bigBody)-tailLen), 100)
	if err != nil || !sliceOK || totalLen != int64(len(bigBody)) || !bytes.Equal(tail, bigBody[len(bigBody)-tailLen:]) {
		t.Errorf("ReadSlice(tail) = (len=%d, total=%d, ok=%v, err=%v), want the last %d bytes", len(tail), totalLen, sliceOK, err, tailLen)
	}
	pastEnd, totalLen, sliceOK, err := tier.Store.ReadSlice(ctx, scopeA, "fact-a-2", int64(len(bigBody))+50, 10)
	if err != nil || !sliceOK || totalLen != int64(len(bigBody)) || len(pastEnd) != 0 {
		t.Errorf("ReadSlice(past end) = (len=%d, total=%d, ok=%v, err=%v), want empty slice with total", len(pastEnd), totalLen, sliceOK, err)
	}
	if _, _, _, err := tier.Store.ReadSlice(ctx, scopeA, "fact-a-2", -1, 10); err == nil {
		t.Errorf("ReadSlice(negative offset) = nil error, want refusal")
	}
	if _, _, ok, err := tier.Store.ReadSlice(ctx, scopeA, "missing-fact", 0, 10); err != nil || ok {
		t.Errorf("ReadSlice(missing-fact) = (ok=%v, err=%v), want absent", ok, err)
	}
	gotA2, ok, err := tier.Store.Get(ctx, scopeA, "fact-a-2")
	if err != nil || !ok || !bytes.Equal(gotA2.Body, bigBody) {
		t.Errorf("Get(fact-a-2) big body mismatch: ok=%v err=%v len=%d", ok, err, len(gotA2.Body))
	}

	typeFiltered, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeA, Types: []string{"agent_output"}, HeadersOnly: true})
	if err != nil || len(typeFiltered) != 2 || typeFiltered[0].Header.ID != "fact-a-1" || typeFiltered[1].Header.ID != "fact-a-3" {
		t.Errorf("Scan(type filter) = %+v, want fact-a-1 and fact-a-3", typeFiltered)
	}
	windowed, err := tier.Store.Scan(ctx, durable.ScanQuery{
		Scope:       scopeA,
		Since:       base.Add(time.Second),
		Until:       base.Add(2 * time.Second),
		HeadersOnly: true,
	})
	if err != nil || len(windowed) != 2 || windowed[0].Header.ID != "fact-a-2" || windowed[1].Header.ID != "fact-a-3" {
		t.Errorf("Scan(time window inclusive) = %+v, want fact-a-2 and fact-a-3", windowed)
	}
	paged, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeA, Offset: 1, Limit: 1, HeadersOnly: true})
	if err != nil || len(paged) != 1 || paged[0].Header.ID != "fact-a-2" {
		t.Errorf("Scan(offset 1 limit 1) = %+v, want fact-a-2", paged)
	}
	fullScanA, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil || len(fullScanA) != 3 {
		t.Fatalf("Scan(scopeA full) = (%d, %v), want 3 records", len(fullScanA), err)
	}
	for _, rec := range fullScanA {
		switch rec.Header.ID {
		case "fact-a-1":
			if !bytes.Equal(rec.Body, smallA1) {
				t.Errorf("full scan fact-a-1 body mismatch")
			}
		case "fact-a-2":
			if !bytes.Equal(rec.Body, bigBody) {
				t.Errorf("full scan fact-a-2 body mismatch")
			}
		case "fact-a-3":
			if !bytes.Equal(rec.Body, mediumA3) {
				t.Errorf("full scan fact-a-3 body mismatch")
			}
		default:
			t.Errorf("full scan returned unexpected id %q", rec.Header.ID)
		}
	}

	recB1 := testFactRecord(scopeB, "fact-b-1", "agent_output", base.Add(500*time.Millisecond), []byte("beta"), "beta")
	recC1 := testFactRecord(scopeC, "fact-c-1", "agent_output", base.Add(700*time.Millisecond), []byte("gamma"), "gamma")
	recF1 := testFactRecord(framework, "fact-framework-1", "config", base, []byte("framework"), "framework")
	if err := tier.Store.Append(ctx, recB1); err != nil {
		t.Fatalf("Append(scopeB): %v", err)
	}
	if err := tier.Store.Append(ctx, recC1); err != nil {
		t.Fatalf("Append(scopeC): %v", err)
	}
	if err := tier.Store.Append(ctx, recF1); err != nil {
		t.Fatalf("Append(framework): %v", err)
	}
	scanB, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeB, HeadersOnly: true})
	if err != nil || len(scanB) != 1 || scanB[0].Header.ID != "fact-b-1" {
		t.Errorf("Scan(scopeB) = %+v, want only fact-b-1", scanB)
	}
	scanFramework, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: framework, HeadersOnly: true})
	if err != nil || len(scanFramework) != 1 || scanFramework[0].Header.ID != "fact-framework-1" {
		t.Errorf("Scan(framework) = %+v, want only fact-framework-1", scanFramework)
	}

	for _, retired := range []string{"journal", "kv", "segments"} {
		if _, err := os.Stat(filepath.Join(root, retired)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("retired layout directory %s exists under storage root (err=%v)", retired, err)
		}
	}
	for _, rel := range []string{
		filepath.Join("framework", activeLogFileName),
		filepath.Join("sessions", "agent-a", "session-alpha", activeLogFileName),
		filepath.Join("sessions", "agent-a", "session-beta", activeLogFileName),
	} {
		if info, err := os.Stat(filepath.Join(root, rel)); err != nil || info.IsDir() {
			t.Errorf("single-layer log %s missing under storage root (err=%v)", rel, err)
		}
	}

	rotated, err := tier.Store.RotateToHistory(ctx, scopeA, 2)
	if err != nil {
		t.Fatalf("RotateToHistory(scopeA, 2): %v", err)
	}
	if rotated.Scope != scopeA || rotated.Archived != 1 || rotated.Remaining != 2 {
		t.Errorf("RotateToHistory result = %+v, want scopeA archived 1 remaining 2", rotated)
	}
	historyPathA := filepath.Join(dirA, historyLogFileName)
	if rotated.ActiveBytes != fileSizeOf(t, activePathA) {
		t.Errorf("RotateToHistory ActiveBytes = %d, active.log size = %d", rotated.ActiveBytes, fileSizeOf(t, activePathA))
	}
	if rotated.HistoryBytes != fileSizeOf(t, historyPathA) || rotated.HistoryBytes <= 0 {
		t.Errorf("RotateToHistory HistoryBytes = %d, history.log size = %d", rotated.HistoryBytes, fileSizeOf(t, historyPathA))
	}
	if _, err := os.Stat(filepath.Join(dirA, activeLogSwitchFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rotation left active.log.switch behind (err=%v)", err)
	}
	for id, want := range map[event.EventID][]byte{
		"fact-a-1": smallA1,
		"fact-a-2": bigBody,
		"fact-a-3": mediumA3,
	} {
		rec, held, err := tier.Store.Get(ctx, scopeA, id)
		if err != nil || !held || !bytes.Equal(rec.Body, want) {
			t.Errorf("after rotation Get(%s) = (held=%v, err=%v, len=%d), want %d bytes", id, held, err, len(rec.Body), len(want))
		}
	}
	rotatedAgain, err := tier.Store.RotateToHistory(ctx, scopeA, 2)
	if err != nil || rotatedAgain.Archived != 0 || rotatedAgain.Remaining != 2 ||
		rotatedAgain.ActiveBytes != rotated.ActiveBytes || rotatedAgain.HistoryBytes != rotated.HistoryBytes {
		t.Errorf("repeated RotateToHistory = (%+v, %v), want no-op with unchanged bytes", rotatedAgain, err)
	}

	// Append more frames and rotate a large history beside one active frame.
	var bigRecords []durable.FactRecord
	for i := 0; i < 4; i++ {
		body := bytes.Repeat([]byte{byte('a' + i)}, 64*1024)
		bigRecords = append(bigRecords, testFactRecord(
			scopeA,
			event.EventID(fmt.Sprintf("fact-a-big-%d", i)),
			"bulk",
			base.Add(time.Duration(3+i)*time.Second),
			body,
			fmt.Sprintf("bulk-%d", i),
		))
	}
	if err := tier.Store.Append(ctx, bigRecords...); err != nil {
		t.Fatalf("Append(big records): %v", err)
	}
	allHeaders, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeA, HeadersOnly: true})
	if err != nil || len(allHeaders) != 7 {
		t.Fatalf("Scan(scopeA headers after big append) = (%d, %v), want 7", len(allHeaders), err)
	}
	keepFrom := allHeaders[len(allHeaders)-1].Header.Seq
	bigRotated, err := tier.Store.RotateToHistory(ctx, scopeA, keepFrom)
	if err != nil {
		t.Fatalf("RotateToHistory(big history): %v", err)
	}
	if bigRotated.Remaining != 1 || bigRotated.Archived != 5 {
		t.Errorf("big RotateToHistory = %+v, want archived 5 remaining 1", bigRotated)
	}
	if bigRotated.HistoryBytes != fileSizeOf(t, historyPathA) || bigRotated.HistoryBytes < 256<<10 {
		t.Errorf("big history.log size = %d (result %d), want the large history file", fileSizeOf(t, historyPathA), bigRotated.HistoryBytes)
	}

	if err := tier.Close(); err != nil {
		t.Fatalf("Close(tier): %v", err)
	}
	if err := tier.Close(); err != nil {
		t.Errorf("second Close(tier) = %v, want nil", err)
	}
	if err := tier.Store.Append(ctx, testFactRecord(scopeA, "after-close", "agent_output", base, []byte("x"), "x")); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("Append after Close = %v, want ErrClosed", err)
	}
	if _, _, err := tier.Store.Get(ctx, scopeA, "fact-a-1"); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("Get after Close = %v, want ErrClosed", err)
	}
	if _, _, _, err := tier.Store.ReadSlice(ctx, scopeA, "fact-a-2", 0, 10); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("ReadSlice after Close = %v, want ErrClosed", err)
	}
	if _, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeA}); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("Scan after Close = %v, want ErrClosed", err)
	}
	if _, err := tier.Store.RotateToHistory(ctx, scopeA, 1); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("RotateToHistory after Close = %v, want ErrClosed", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("Close(reader): %v", err)
	}

	reopenedTier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("reopen OpenTier(journal): %v", err)
	}
	reopened := reopenedTier.Store
	afterReopen, err := reopened.Scan(ctx, durable.ScanQuery{Scope: scopeA, HeadersOnly: true})
	if err != nil || len(afterReopen) != 7 {
		t.Fatalf("reopened Scan(scopeA headers) = (%d, %v), want 7", len(afterReopen), err)
	}
	if got := fileSizeOf(t, historyPathA); got < 256<<10 {
		t.Fatalf("history.log size = %d after reopen, want the large history log", got)
	}

	hiddenHistoryPath := historyPathA + ".hidden"
	if err := os.Rename(historyPathA, hiddenHistoryPath); err != nil {
		t.Fatalf("hide history.log: %v", err)
	}
	recNew := testFactRecord(scopeA, "fact-a-new", "agent_output", base.Add(10*time.Second), []byte("post-rotate-new"), "new")
	if err := reopened.Append(ctx, recNew); err != nil {
		t.Fatalf("Append(fact-a-new) with history.log hidden = %v, want success through the header index", err)
	}
	gotNew, ok, err := reopened.Get(ctx, scopeA, "fact-a-new")
	if err != nil || !ok || string(gotNew.Body) != "post-rotate-new" {
		t.Errorf("Get(fact-a-new) = (ok=%v, err=%v, body=%q), want new fact readable from active.log", ok, err, gotNew.Body)
	}
	if err := os.Rename(hiddenHistoryPath, historyPathA); err != nil {
		t.Fatalf("restore history.log: %v", err)
	}
	archivedA1, ok, err := reopened.Get(ctx, scopeA, "fact-a-1")
	if err != nil || !ok || string(archivedA1.Body) != string(smallA1) {
		t.Errorf("Get(fact-a-1) from restored history.log = (ok=%v, err=%v), want archived bytes", ok, err)
	}
	allAfterAppend, err := reopened.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil || len(allAfterAppend) != 8 {
		t.Errorf("Scan(scopeA full after append) = (%d, %v), want 8 records", len(allAfterAppend), err)
	}

	if err := reopenedTier.Close(); err != nil {
		t.Fatalf("Close(reopened tier): %v", err)
	}
	dirC := filepath.Join(root, filepath.FromSlash(SessionRangeKey(event.Address{AgentID: "agent-a", SessionID: "session-gamma"})))
	activePathC := filepath.Join(dirC, activeLogFileName)
	corruptC, err := os.ReadFile(activePathC)
	if err != nil || len(corruptC) < 4 {
		t.Fatalf("read scopeC active.log: %v", err)
	}
	copy(corruptC[0:4], []byte("XXXX"))
	if err := os.WriteFile(activePathC, corruptC, 0o644); err != nil {
		t.Fatalf("corrupt scopeC active.log: %v", err)
	}
	guardedTier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier with a corrupt sleeping scope: %v", err)
	}
	sleepingSafe, err := guardedTier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeA, HeadersOnly: true})
	if err != nil || len(sleepingSafe) != 8 {
		t.Errorf("Scan(scopeA) touched or failed on sleeping corrupt sibling: (%d, %v)", len(sleepingSafe), err)
	}
	if _, _, err := guardedTier.Store.Get(ctx, scopeC, "fact-c-1"); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("Get on corrupt scopeC error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if _, err := guardedTier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeC, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("Scan on corrupt scopeC error = %v, want durable.ErrArchiveCorrupt", err)
	}

	scopes, err := guardedTier.ListScopes(ctx)
	if err != nil || len(scopes) != 4 {
		t.Errorf("ListScopes = (%v, %v), want framework plus three session scopes", scopes, err)
	} else {
		wantScopes := map[string]bool{
			framework.String(): true,
			scopeA.String():    true,
			scopeB.String():    true,
			scopeC.String():    true,
		}
		for _, scope := range scopes {
			if !wantScopes[scope.String()] {
				t.Errorf("ListScopes returned unexpected scope %s", scope)
			}
			delete(wantScopes, scope.String())
		}
		if len(wantScopes) != 0 {
			t.Errorf("ListScopes missed scopes %v", wantScopes)
		}
	}
	marks, err := StatSessionWatermarks(guardedTier)
	if err != nil {
		t.Fatalf("StatSessionWatermarks: %v", err)
	}
	alphaKey := "sessions/agent-a/session-alpha"
	betaKey := "sessions/agent-a/session-beta"
	gammaKey := "sessions/agent-a/session-gamma"
	alphaMark, held := marks[alphaKey]
	if !held || alphaMark[0] != fileSizeOf(t, activePathA) || alphaMark[1] != fileSizeOf(t, historyPathA) {
		t.Errorf("watermark alpha = (%v, held=%v), want [%d %d]", alphaMark, held, fileSizeOf(t, activePathA), fileSizeOf(t, historyPathA))
	}
	activePathB := filepath.Join(root, filepath.FromSlash(SessionRangeKey(event.Address{AgentID: "agent-a", SessionID: "session-beta"})), activeLogFileName)
	betaMark, held := marks[betaKey]
	if !held || betaMark[0] != fileSizeOf(t, activePathB) || betaMark[1] != 0 {
		t.Errorf("watermark beta = (%v, held=%v), want [%d 0]", betaMark, held, fileSizeOf(t, activePathB))
	}
	gammaMark, held := marks[gammaKey]
	if !held || gammaMark[0] != int64(len(corruptC)) || gammaMark[1] != 0 {
		t.Errorf("watermark gamma = (%v, held=%v), want [%d 0]", gammaMark, held, len(corruptC))
	}
	if err := guardedTier.Close(); err != nil {
		t.Fatalf("Close(guarded tier): %v", err)
	}

	memStore, err := OpenFactStore(ctx, StorageConfig{Type: StorageMemory})
	if err != nil {
		t.Fatalf("OpenFactStore(memory): %v", err)
	}
	if _, isMemory := memStore.(*MemoryFactStore); !isMemory {
		t.Errorf("OpenFactStore(memory) returned %T, want *MemoryFactStore", memStore)
	}
	memA := testFactRecord(scopeA, "mem-a-1", "agent_output", base, []byte("mem-one"), "mem-one")
	memB := testFactRecord(scopeA, "mem-a-2", "external_input", base.Add(time.Second), bigBody, "mem-two")
	memF := testFactRecord(framework, "mem-f-1", "config", base, []byte("mem-framework"), "mem-f")
	if err := memStore.Append(ctx, memA, memB); err != nil {
		t.Fatalf("memory Append(memA, memB): %v", err)
	}
	if err := memStore.Append(ctx, memF); err != nil {
		t.Fatalf("memory Append(memF): %v", err)
	}
	if err := memStore.Append(ctx, memA, memB); err != nil {
		t.Errorf("memory idempotent Append = %v, want nil", err)
	}
	memConflict := testFactRecord(scopeA, "mem-a-1", "agent_output", base, []byte("other-bytes"), "conflict")
	if err := memStore.Append(ctx, memConflict); !errors.Is(err, durable.ErrConflict) {
		t.Errorf("memory conflict Append = %v, want durable.ErrConflict", err)
	}
	memGot, ok, err := memStore.Get(ctx, scopeA, "mem-a-1")
	if err != nil || !ok || string(memGot.Body) != "mem-one" || memGot.Header.PayloadSHA256 != payloadSHA256([]byte("mem-one")) {
		t.Errorf("memory Get(mem-a-1) = (ok=%v, err=%v, body=%q), want mem-one with checksum", ok, err, memGot.Body)
	}
	memSlice, memTotal, memOK, err := memStore.ReadSlice(ctx, scopeA, "mem-a-2", sliceOffset, sliceLimit)
	if err != nil || !memOK || memTotal != int64(len(bigBody)) || !bytes.Equal(memSlice, bigBody[sliceOffset:sliceOffset+sliceLimit]) {
		t.Errorf("memory ReadSlice = (len=%d, total=%d, ok=%v, err=%v), want the byte range", len(memSlice), memTotal, memOK, err)
	}
	memHeaders, err := memStore.Scan(ctx, durable.ScanQuery{Scope: scopeA, HeadersOnly: true})
	if err != nil || len(memHeaders) != 2 || memHeaders[0].Body != nil {
		t.Errorf("memory Scan(headers) = (%d, %v), want 2 header-only records", len(memHeaders), err)
	}
	memFull, err := memStore.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil || len(memFull) != 2 || !bytes.Equal(memFull[1].Body, bigBody) {
		t.Errorf("memory Scan(full) = (%d, %v), want 2 records with bodies", len(memFull), err)
	}
	memRotated, err := memStore.RotateToHistory(ctx, scopeA, 2)
	if err != nil || memRotated.Archived != 1 || memRotated.Remaining != 1 || memRotated.HistoryBytes <= 0 || memRotated.ActiveBytes <= 0 {
		t.Errorf("memory RotateToHistory = (%+v, %v), want 1 archived and 1 remaining", memRotated, err)
	}
	memLister, ok := memStore.(ScopeLister)
	if !ok {
		t.Errorf("MemoryFactStore does not implement ScopeLister")
	} else if memScopes, err := memLister.ListScopes(ctx); err != nil || len(memScopes) != 2 {
		t.Errorf("memory ListScopes = (%v, %v), want scopeA and framework", memScopes, err)
	}
	if err := memStore.Close(); err != nil {
		t.Fatalf("memory Close: %v", err)
	}
	if err := memStore.Close(); err != nil {
		t.Errorf("memory second Close = %v, want nil", err)
	}
	if _, _, err := memStore.Get(ctx, scopeA, "mem-a-1"); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("memory Get after Close = %v, want ErrClosed", err)
	}
	if err := memStore.Append(ctx, memA); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("memory Append after Close = %v, want ErrClosed", err)
	}

	memTier, err := OpenTier(ctx, StorageConfig{Type: StorageMemory})
	if err != nil {
		t.Fatalf("OpenTier(memory): %v", err)
	}
	if memTier.Capabilities.Durable || !memTier.Capabilities.AtomicBatch {
		t.Errorf("memory tier capabilities = %+v, want non-durable atomic tier", memTier.Capabilities)
	}
	if err := memTier.Close(); err != nil {
		t.Errorf("Close(memory tier) = %v, want nil", err)
	}
}

// TestSingleLayerFactStoreRefusesConflictLegacyAndMidZeroFrameWithoutTruncating refuses conflict, retired layouts and damaged frames without truncating.
// - Conflict and atomic batch refusal write nothing and change nothing.
// - Closed semantics cover every role.
// - Retired root layouts are refused by name and left untouched.
// - A mid-log zero header answers ErrArchiveCorrupt without truncating bytes.
// - A damaged frame length in the middle answers ErrArchiveCorrupt without truncation.
// - A frame length below the minimum frame size is refused too.
// - A damaged CRC32C byte in one body answers ErrArchiveCorrupt on read.
// - A damaged JSON header in the middle answers ErrArchiveCorrupt without truncation.
// - A torn tail is ignored by a read-only view and truncated by a write-rights view.
func TestSingleLayerFactStoreRefusesConflictLegacyAndMidZeroFrameWithoutTruncating(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)

	conflictRoot := t.TempDir()
	conflictAddr := event.Address{AgentID: "agent-c", SessionID: "session-conflict"}
	conflictScope := durable.Session(conflictAddr)
	conflictStore, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: conflictRoot, WriteRights: true})
	if err != nil {
		t.Fatalf("open conflict store: %v", err)
	}
	original := testFactRecord(conflictScope, "conflict-fact", "agent_output", base, []byte("v1"), "v1")
	if err := conflictStore.Append(ctx, original); err != nil {
		t.Fatalf("Append(original): %v", err)
	}
	conflictActivePath := filepath.Join(conflictRoot, filepath.FromSlash(SessionRangeKey(conflictAddr)), activeLogFileName)
	sizeAfterOriginal := fileSizeOf(t, conflictActivePath)
	if err := conflictStore.Append(ctx, original); err != nil {
		t.Errorf("idempotent Append(original) = %v, want nil", err)
	}
	conflicting := testFactRecord(conflictScope, "conflict-fact", "agent_output", base, []byte("v2"), "v2")
	if err := conflictStore.Append(ctx, conflicting); !errors.Is(err, durable.ErrConflict) {
		t.Errorf("conflicting Append = %v, want durable.ErrConflict", err)
	}
	if got := fileSizeOf(t, conflictActivePath); got != sizeAfterOriginal {
		t.Errorf("conflict append changed active.log size %d -> %d", sizeAfterOriginal, got)
	}
	freshFact := testFactRecord(conflictScope, "fresh-fact", "agent_output", base.Add(time.Second), []byte("fresh"), "fresh")
	if err := conflictStore.Append(ctx, freshFact, conflicting); !errors.Is(err, durable.ErrConflict) {
		t.Errorf("batch with conflict = %v, want durable.ErrConflict", err)
	}
	if got := fileSizeOf(t, conflictActivePath); got != sizeAfterOriginal {
		t.Errorf("batch conflict changed active.log size %d -> %d", sizeAfterOriginal, got)
	}
	if _, held, err := conflictStore.Get(ctx, conflictScope, "fresh-fact"); err != nil || held {
		t.Errorf("batch conflict left fresh-fact held=%v err=%v, want absent", held, err)
	}
	invalidRecord := durable.FactRecord{
		Header: durable.FactHeader{Scope: conflictScope, Timestamp: base, Type: "agent_output"},
		Body:   []byte("missing-id"),
	}
	if err := conflictStore.Append(ctx, invalidRecord); !errors.Is(err, durable.ErrEventKeyRequired) {
		t.Errorf("invalid record Append = %v, want durable.ErrEventKeyRequired", err)
	}
	if got := fileSizeOf(t, conflictActivePath); got != sizeAfterOriginal {
		t.Errorf("invalid record append changed active.log size %d -> %d", sizeAfterOriginal, got)
	}
	gotOriginal, held, err := conflictStore.Get(ctx, conflictScope, "conflict-fact")
	if err != nil || !held || string(gotOriginal.Body) != "v1" {
		t.Errorf("Get(conflict-fact) = (held=%v, err=%v, body=%q), want original v1", held, err, gotOriginal.Body)
	}

	if err := conflictStore.Close(); err != nil {
		t.Fatalf("Close(conflict store): %v", err)
	}
	if err := conflictStore.Close(); err != nil {
		t.Errorf("second Close(conflict store) = %v, want nil", err)
	}
	if err := conflictStore.Append(ctx, testFactRecord(conflictScope, "after-close", "agent_output", base, []byte("x"), "x")); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed Append = %v, want ErrClosed", err)
	}
	if _, _, err := conflictStore.Get(ctx, conflictScope, "conflict-fact"); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed Get = %v, want ErrClosed", err)
	}
	if _, _, _, err := conflictStore.ReadSlice(ctx, conflictScope, "conflict-fact", 0, 1); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed ReadSlice = %v, want ErrClosed", err)
	}
	if _, err := conflictStore.Scan(ctx, durable.ScanQuery{Scope: conflictScope}); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed Scan = %v, want ErrClosed", err)
	}
	if _, err := conflictStore.RotateToHistory(ctx, conflictScope, 1); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed RotateToHistory = %v, want ErrClosed", err)
	}

	for _, legacyName := range []string{"journal", "kv", "segments", "shard_0.json"} {
		legacyRoot := t.TempDir()
		var marker string
		entryPath := filepath.Join(legacyRoot, legacyName)
		if strings.HasSuffix(legacyName, ".json") {
			marker = entryPath
			if err := os.WriteFile(entryPath, []byte("legacy-bytes"), 0o644); err != nil {
				t.Fatalf("write legacy %s: %v", legacyName, err)
			}
		} else {
			if err := os.MkdirAll(entryPath, 0o755); err != nil {
				t.Fatalf("mkdir legacy %s: %v", legacyName, err)
			}
			marker = filepath.Join(entryPath, "legacy.bin")
			if err := os.WriteFile(marker, []byte("legacy-bytes"), 0o644); err != nil {
				t.Fatalf("write legacy marker: %v", err)
			}
		}
		_, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: legacyRoot, WriteRights: true})
		if err == nil {
			t.Errorf("legacy root %s opened without refusal", legacyName)
		} else if !errors.Is(err, durable.ErrJournalLegacyLayout) {
			t.Errorf("legacy root %s error = %v, want durable.ErrJournalLegacyLayout", legacyName, err)
		}
		got, readErr := os.ReadFile(marker)
		if readErr != nil || string(got) != "legacy-bytes" {
			t.Errorf("legacy %s marker changed: (%q, %v)", legacyName, got, readErr)
		}
		if _, statErr := os.Stat(entryPath); statErr != nil {
			t.Errorf("legacy %s entry vanished after refusal: %v", legacyName, statErr)
		}
		if _, statErr := os.Stat(filepath.Join(legacyRoot, rootWriteLockFileName)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("legacy root %s refusal created a write lock file (err=%v)", legacyName, statErr)
		}
	}
	legacyTierRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(legacyTierRoot, "kv"), 0o755); err != nil {
		t.Fatalf("mkdir legacy tier root: %v", err)
	}
	if _, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: legacyTierRoot, WriteRights: true}); !errors.Is(err, durable.ErrJournalLegacyLayout) {
		t.Errorf("OpenTier on legacy kv/ root error = %v, want durable.ErrJournalLegacyLayout", err)
	}

	rootZero, scopeZero, activeZero, framesZero := buildCleanFactRoot(t, ctx)
	corruptedZero := make([]byte, 0, len(framesZero[0])+8+len(framesZero[1])+len(framesZero[2]))
	corruptedZero = append(corruptedZero, framesZero[0]...)
	corruptedZero = append(corruptedZero, make([]byte, 8)...)
	corruptedZero = append(corruptedZero, framesZero[1]...)
	corruptedZero = append(corruptedZero, framesZero[2]...)
	if err := os.WriteFile(activeZero, corruptedZero, 0o644); err != nil {
		t.Fatalf("write mid-zero active.log: %v", err)
	}
	zeroStore, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: rootZero, WriteRights: true})
	if err != nil {
		t.Fatalf("open mid-zero root: %v", err)
	}
	if _, err := zeroStore.Scan(ctx, durable.ScanQuery{Scope: scopeZero, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("mid-zero Scan error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if got := fileSizeOf(t, activeZero); got != int64(len(corruptedZero)) {
		t.Errorf("mid-zero file size changed from %d to %d, want no truncation", len(corruptedZero), got)
	}
	if after, readErr := os.ReadFile(activeZero); readErr != nil || !bytes.Equal(after, corruptedZero) {
		t.Errorf("mid-zero file bytes were modified (err=%v)", readErr)
	}
	_ = zeroStore.Close()

	rootLen, scopeLen, activeLen, framesLen := buildCleanFactRoot(t, ctx)
	badLengthFrame := append([]byte(nil), framesLen[1]...)
	originalTotal := binary.LittleEndian.Uint32(badLengthFrame[4:8])
	binary.LittleEndian.PutUint32(badLengthFrame[4:8], originalTotal+4096)
	corruptedLen := make([]byte, 0, len(framesLen[0])+len(badLengthFrame)+len(framesLen[2]))
	corruptedLen = append(corruptedLen, framesLen[0]...)
	corruptedLen = append(corruptedLen, badLengthFrame...)
	corruptedLen = append(corruptedLen, framesLen[2]...)
	if err := os.WriteFile(activeLen, corruptedLen, 0o644); err != nil {
		t.Fatalf("write bad-length active.log: %v", err)
	}
	lenStore, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: rootLen, WriteRights: true})
	if err != nil {
		t.Fatalf("open bad-length root: %v", err)
	}
	if _, err := lenStore.Scan(ctx, durable.ScanQuery{Scope: scopeLen, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("bad-length Scan error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if got := fileSizeOf(t, activeLen); got != int64(len(corruptedLen)) {
		t.Errorf("bad-length file size changed from %d to %d, want no truncation", len(corruptedLen), got)
	}
	if after, readErr := os.ReadFile(activeLen); readErr != nil || !bytes.Equal(after, corruptedLen) {
		t.Errorf("bad-length file bytes were modified (err=%v)", readErr)
	}
	_ = lenStore.Close()

	rootShort, scopeShort, activeShort, framesShort := buildCleanFactRoot(t, ctx)
	shortFrame := append([]byte(nil), framesShort[1]...)
	binary.LittleEndian.PutUint32(shortFrame[4:8], 3)
	corruptedShort := make([]byte, 0)
	corruptedShort = append(corruptedShort, framesShort[0]...)
	corruptedShort = append(corruptedShort, shortFrame...)
	corruptedShort = append(corruptedShort, framesShort[2]...)
	if err := os.WriteFile(activeShort, corruptedShort, 0o644); err != nil {
		t.Fatalf("write short-length active.log: %v", err)
	}
	shortStore, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: rootShort, WriteRights: true})
	if err != nil {
		t.Fatalf("open short-length root: %v", err)
	}
	if _, err := shortStore.Scan(ctx, durable.ScanQuery{Scope: scopeShort, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("short-length Scan error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if got := fileSizeOf(t, activeShort); got != int64(len(corruptedShort)) {
		t.Errorf("short-length file size changed from %d to %d, want no truncation", len(corruptedShort), got)
	}
	_ = shortStore.Close()

	rootCRC, scopeCRC, activeCRC, framesCRC := buildCleanFactRoot(t, ctx)
	badCRCFrame := append([]byte(nil), framesCRC[1]...)
	badCRCFrame[len(badCRCFrame)-5] ^= 0xff
	corruptedCRC := make([]byte, 0)
	corruptedCRC = append(corruptedCRC, framesCRC[0]...)
	corruptedCRC = append(corruptedCRC, badCRCFrame...)
	corruptedCRC = append(corruptedCRC, framesCRC[2]...)
	if err := os.WriteFile(activeCRC, corruptedCRC, 0o644); err != nil {
		t.Fatalf("write bad-CRC active.log: %v", err)
	}
	crcStore, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: rootCRC, WriteRights: true})
	if err != nil {
		t.Fatalf("open bad-CRC root: %v", err)
	}
	if _, _, err := crcStore.Get(ctx, scopeCRC, "corrupt-2"); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("bad-CRC Get error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if _, err := crcStore.Scan(ctx, durable.ScanQuery{Scope: scopeCRC}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("bad-CRC full Scan error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if got := fileSizeOf(t, activeCRC); got != int64(len(corruptedCRC)) {
		t.Errorf("bad-CRC file size changed from %d to %d, want no truncation", len(corruptedCRC), got)
	}
	if after, readErr := os.ReadFile(activeCRC); readErr != nil || !bytes.Equal(after, corruptedCRC) {
		t.Errorf("bad-CRC file bytes were modified (err=%v)", readErr)
	}
	_ = crcStore.Close()

	rootJSON, scopeJSON, activeJSON, framesJSON := buildCleanFactRoot(t, ctx)
	badJSONFrame := append([]byte(nil), framesJSON[1]...)
	badJSONFrame[factFrameFixedBytes] = '}'
	corruptedJSON := make([]byte, 0)
	corruptedJSON = append(corruptedJSON, framesJSON[0]...)
	corruptedJSON = append(corruptedJSON, badJSONFrame...)
	corruptedJSON = append(corruptedJSON, framesJSON[2]...)
	if err := os.WriteFile(activeJSON, corruptedJSON, 0o644); err != nil {
		t.Fatalf("write bad-JSON active.log: %v", err)
	}
	jsonStore, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: rootJSON, WriteRights: true})
	if err != nil {
		t.Fatalf("open bad-JSON root: %v", err)
	}
	if _, err := jsonStore.Scan(ctx, durable.ScanQuery{Scope: scopeJSON, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("bad-JSON Scan error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if got := fileSizeOf(t, activeJSON); got != int64(len(corruptedJSON)) {
		t.Errorf("bad-JSON file size changed from %d to %d, want no truncation", len(corruptedJSON), got)
	}
	_ = jsonStore.Close()

	rootTail, scopeTail, activeTail, framesTail := buildCleanFactRoot(t, ctx)
	cleanTail, err := os.ReadFile(activeTail)
	if err != nil {
		t.Fatalf("read clean tail log: %v", err)
	}
	torn := append(append([]byte(nil), cleanTail...), framesTail[2][:len(framesTail[2])/2]...)
	if err := os.WriteFile(activeTail, torn, 0o644); err != nil {
		t.Fatalf("write torn-tail active.log: %v", err)
	}
	tailReader, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: rootTail})
	if err != nil {
		t.Fatalf("open read-only torn-tail store: %v", err)
	}
	readHeaderScan, err := tailReader.Scan(ctx, durable.ScanQuery{Scope: scopeTail, HeadersOnly: true})
	if err != nil || len(readHeaderScan) != 3 {
		t.Errorf("read-only torn-tail Scan = (%d, %v), want 3 complete frames", len(readHeaderScan), err)
	}
	if got := fileSizeOf(t, activeTail); got != int64(len(torn)) {
		t.Errorf("read-only open truncated torn tail from %d to %d", len(torn), got)
	}
	_ = tailReader.Close()
	tailWriter, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: rootTail, WriteRights: true})
	if err != nil {
		t.Fatalf("open write-rights torn-tail store: %v", err)
	}
	writeHeaderScan, err := tailWriter.Scan(ctx, durable.ScanQuery{Scope: scopeTail, HeadersOnly: true})
	if err != nil || len(writeHeaderScan) != 3 {
		t.Errorf("write-rights torn-tail Scan = (%d, %v), want 3 complete frames", len(writeHeaderScan), err)
	}
	if got := fileSizeOf(t, activeTail); got != int64(len(cleanTail)) {
		t.Errorf("write-rights open truncated torn tail to %d, want clean size %d", got, len(cleanTail))
	}
	_ = tailWriter.Close()
}
