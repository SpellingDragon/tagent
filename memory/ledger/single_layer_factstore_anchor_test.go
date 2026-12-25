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
	"github.com/SpellingDragon/tagent/api/durable/durabletest"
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
	if _, err := store.AppendCommitted(ctx, scope, records...); err != nil {
		t.Fatalf("AppendCommitted clean facts: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close clean store: %v", err)
	}
	dir := filepath.Join(root, filepath.FromSlash(mustSessionRangeKey(t, addr)))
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

func openLedgerContractStore(t *testing.T, cfg StorageConfig, guarded bool) (durable.FactStore, func()) {
	t.Helper()
	store, err := OpenFactStore(context.Background(), cfg)
	if err != nil {
		t.Fatalf("OpenFactStore(%+v): %v", cfg, err)
	}
	if guarded {
		store = durable.GuardFactStore(store)
	}
	return store, func() {
		_ = store.Close()
	}
}

// TestLedgerFactStoresPassDurableContract runs durabletest.VerifyFactStore over memory, journal and localfile tiers with and without GuardFactStore.
func TestLedgerFactStoresPassDurableContract(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openLedgerContractStore(t, StorageConfig{Type: StorageMemory}, false)
		})
	})
	t.Run("journal", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openLedgerContractStore(t, StorageConfig{Type: StorageJournal, Root: t.TempDir(), WriteRights: true}, false)
		})
	})
	t.Run("localfile", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openLedgerContractStore(t, StorageConfig{Type: StorageLocalFile, Root: t.TempDir()}, false)
		})
	})
	t.Run("guarded-memory", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openLedgerContractStore(t, StorageConfig{Type: StorageMemory}, true)
		})
	})
	t.Run("guarded-journal", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openLedgerContractStore(t, StorageConfig{Type: StorageJournal, Root: t.TempDir(), WriteRights: true}, true)
		})
	})
	t.Run("guarded-localfile", func(t *testing.T) {
		durabletest.VerifyFactStore(t, func() (durable.FactStore, func()) {
			return openLedgerContractStore(t, StorageConfig{Type: StorageLocalFile, Root: t.TempDir()}, true)
		})
	})
}

// TestSingleLayerFactStorePreservesSixRolesWithZeroHistoryRescan checks the seven FactStore roles end to end over active.log and checkpoint.json.
// - Retired double-layer engine files and fields are gone.
// - Unknown tier names and a missing root are refused by name.
// - Exclusive root write lock refuses a second writer while admitting a reader.
// - AppendCommitted auto-fills sequence, body length and payload digest and flags freshness.
// - Metadata and checkpoint payloads returned to a caller are independent copies.
// - Idempotent repeat of the same batch returns Fresh false and writes no second frame.
// - Scope scans filter, order and page over headers.
// - Sibling scopes and the framework range stay apart.
// - Single-layer directory layout holds active.log and checkpoint.json without history or rotation files.
// - Corrupt checkpoint.json returns ErrArchiveCorrupt without harming fact reads.
// - Close is idempotent, releases the root lock, and later calls answer ErrClosed.
// - A corrupt sleeping sibling scope is untouched while another scope scans or lists scopes.
// - The in-memory tier answers the same seven roles over the same contract.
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
	if _, err := reader.AppendCommitted(ctx, durable.Framework(), testFactRecord(durable.Framework(), "reader-refused", "config", time.Now(), []byte("x"), "x")); !errors.Is(err, durable.ErrReadWithoutWriteRights) {
		t.Errorf("read-only AppendCommitted error = %v, want durable.ErrReadWithoutWriteRights", err)
	}
	if err := reader.SaveCheckpoint(ctx, durable.Framework(), 1, []byte("cp")); !errors.Is(err, durable.ErrReadWithoutWriteRights) {
		t.Errorf("read-only SaveCheckpoint error = %v, want durable.ErrReadWithoutWriteRights", err)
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
	committedA, err := tier.Store.AppendCommitted(ctx, scopeA, batchA...)
	if err != nil {
		t.Fatalf("AppendCommitted(scopeA batch): %v", err)
	}
	if len(committedA) != 3 {
		t.Fatalf("AppendCommitted(scopeA batch) len = %d, want 3", len(committedA))
	}
	for i, item := range committedA {
		if !item.Fresh || item.Header.Seq != int64(i+1) {
			t.Errorf("committedA[%d] = %+v, want fresh seq %d", i, item, i+1)
		}
	}
	if empty, err := tier.Store.AppendCommitted(ctx, scopeA); err != nil || len(empty) != 0 {
		t.Errorf("AppendCommitted(empty batch) = (%v, %v), want empty nil error", empty, err)
	}

	dirA := filepath.Join(root, filepath.FromSlash(mustSessionRangeKey(t, event.Address{AgentID: "agent-a", SessionID: "session-alpha"})))
	activePathA := filepath.Join(dirA, activeLogFileName)
	checkpointPathA := filepath.Join(dirA, checkpointFileName)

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
	replayedA, err := tier.Store.AppendCommitted(ctx, scopeA, batchA...)
	if err != nil {
		t.Fatalf("idempotent AppendCommitted(batchA): %v", err)
	}
	for i, item := range replayedA {
		if item.Fresh || item.Header.Seq != int64(i+1) {
			t.Errorf("replayedA[%d] = %+v, want non-fresh seq %d", i, item, i+1)
		}
	}
	if got := fileSizeOf(t, activePathA); got != sizeBeforeRepeat {
		t.Errorf("idempotent AppendCommitted changed active.log size %d -> %d", sizeBeforeRepeat, got)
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
	if _, err := tier.Store.AppendCommitted(ctx, scopeB, recB1); err != nil {
		t.Fatalf("AppendCommitted(scopeB): %v", err)
	}
	if _, err := tier.Store.AppendCommitted(ctx, scopeC, recC1); err != nil {
		t.Fatalf("AppendCommitted(scopeC): %v", err)
	}
	if _, err := tier.Store.AppendCommitted(ctx, framework, recF1); err != nil {
		t.Fatalf("AppendCommitted(framework): %v", err)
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

	if err := tier.Store.SaveCheckpoint(ctx, scopeA, 2, []byte("cp-alpha-2")); err != nil {
		t.Fatalf("SaveCheckpoint(scopeA, 2): %v", err)
	}
	if got := fileSizeOf(t, activePathA); got != sizeBeforeRepeat {
		t.Errorf("SaveCheckpoint altered active.log size %d -> %d", sizeBeforeRepeat, got)
	}
	snap, ok, err := tier.Store.LoadCheckpoint(ctx, scopeA)
	if err != nil || !ok || snap.CutSeq != 2 || string(snap.Payload) != "cp-alpha-2" {
		t.Fatalf("LoadCheckpoint(scopeA) = (%+v, %v, %v), want cut 2 payload cp-alpha-2", snap, ok, err)
	}
	snap.Payload[0] = 'X'
	snapAgain, ok, err := tier.Store.LoadCheckpoint(ctx, scopeA)
	if err != nil || !ok || string(snapAgain.Payload) != "cp-alpha-2" {
		t.Errorf("checkpoint payload mutated by caller: (%+v, %v, %v)", snapAgain, ok, err)
	}
	for _, absent := range []string{"history.log", "rotate.intent", "active.log.switch", checkpointTempFileName} {
		if _, err := os.Stat(filepath.Join(dirA, absent)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("retired or temporary file %s exists in %s (err=%v)", absent, dirA, err)
		}
	}
	if err := tier.Store.SaveCheckpoint(ctx, scopeA, 3, []byte("cp-alpha-3")); err != nil {
		t.Fatalf("SaveCheckpoint(scopeA, 3): %v", err)
	}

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
	bigCommitted, err := tier.Store.AppendCommitted(ctx, scopeA, bigRecords...)
	if err != nil {
		t.Fatalf("AppendCommitted(big records): %v", err)
	}
	if len(bigCommitted) != 4 || bigCommitted[0].Header.Seq != 4 || bigCommitted[3].Header.Seq != 7 {
		t.Errorf("bigCommitted = %+v, want seqs 4..7", bigCommitted)
	}
	allHeaders, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeA, HeadersOnly: true})
	if err != nil || len(allHeaders) != 7 {
		t.Fatalf("Scan(scopeA headers after big append) = (%d, %v), want 7", len(allHeaders), err)
	}
	if fileSizeOf(t, activePathA) < 256<<10 {
		t.Errorf("active.log size = %d, want at least 256 KiB after bulk appends", fileSizeOf(t, activePathA))
	}
	if err := os.WriteFile(checkpointPathA, []byte("{corrupt"), 0o644); err != nil {
		t.Fatalf("write corrupt checkpoint.json: %v", err)
	}
	if _, _, err := tier.Store.LoadCheckpoint(ctx, scopeA); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("LoadCheckpoint(corrupt) error = %v, want ErrArchiveCorrupt", err)
	}
	if stillGood, ok, err := tier.Store.Get(ctx, scopeA, "fact-a-1"); err != nil || !ok || !bytes.Equal(stillGood.Body, smallA1) {
		t.Errorf("fact Get after corrupt checkpoint = (%q, %v, %v), want intact fact-a-1", stillGood.Body, ok, err)
	}
	if err := tier.Store.SaveCheckpoint(ctx, scopeA, 7, []byte("cp-alpha-7")); err != nil {
		t.Fatalf("SaveCheckpoint(scopeA, 7): %v", err)
	}

	if err := tier.Close(); err != nil {
		t.Fatalf("Close(tier): %v", err)
	}
	if err := tier.Close(); err != nil {
		t.Errorf("second Close(tier) = %v, want nil", err)
	}
	if _, err := tier.Store.AppendCommitted(ctx, scopeA, testFactRecord(scopeA, "after-close", "agent_output", base, []byte("x"), "x")); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("AppendCommitted after Close = %v, want ErrClosed", err)
	}
	if _, _, err := tier.Store.Get(ctx, scopeA, "fact-a-1"); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("Get after Close = %v, want ErrClosed", err)
	}
	if _, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeA}); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("Scan after Close = %v, want ErrClosed", err)
	}
	if _, err := tier.Store.ListScopes(ctx); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("ListScopes after Close = %v, want ErrClosed", err)
	}
	if err := tier.Store.SaveCheckpoint(ctx, scopeA, 8, []byte("x")); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("SaveCheckpoint after Close = %v, want ErrClosed", err)
	}
	if _, _, err := tier.Store.LoadCheckpoint(ctx, scopeA); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("LoadCheckpoint after Close = %v, want ErrClosed", err)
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
	reopenedCP, ok, err := reopened.LoadCheckpoint(ctx, scopeA)
	if err != nil || !ok || reopenedCP.CutSeq != 7 || string(reopenedCP.Payload) != "cp-alpha-7" {
		t.Fatalf("reopened LoadCheckpoint = (%+v, %v, %v), want cut 7 payload cp-alpha-7", reopenedCP, ok, err)
	}
	if err := reopenedTier.Close(); err != nil {
		t.Fatalf("Close(reopened tier): %v", err)
	}

	dirC := filepath.Join(root, filepath.FromSlash(mustSessionRangeKey(t, event.Address{AgentID: "agent-a", SessionID: "session-gamma"})))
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
	if err != nil || len(sleepingSafe) != 7 {
		t.Errorf("Scan(scopeA) touched or failed on sleeping corrupt sibling: (%d, %v)", len(sleepingSafe), err)
	}
	if _, _, err := guardedTier.Store.Get(ctx, scopeC, "fact-c-1"); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("Get on corrupt scopeC error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if _, err := guardedTier.Store.Scan(ctx, durable.ScanQuery{Scope: scopeC, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("Scan on corrupt scopeC error = %v, want durable.ErrArchiveCorrupt", err)
	}

	scopes, err := guardedTier.Store.ListScopes(ctx)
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
	memCommitted, err := memStore.AppendCommitted(ctx, scopeA, memA, memB)
	if err != nil || len(memCommitted) != 2 || !memCommitted[0].Fresh || memCommitted[1].Header.Seq != 2 {
		t.Fatalf("memory AppendCommitted(memA, memB) = (%+v, %v), want two fresh records", memCommitted, err)
	}
	if _, err := memStore.AppendCommitted(ctx, framework, memF); err != nil {
		t.Fatalf("memory AppendCommitted(memF): %v", err)
	}
	memReplay, err := memStore.AppendCommitted(ctx, scopeA, memA, memB)
	if err != nil || len(memReplay) != 2 || memReplay[0].Fresh || memReplay[1].Fresh {
		t.Errorf("memory idempotent AppendCommitted = (%+v, %v), want two non-fresh records", memReplay, err)
	}
	memConflict := testFactRecord(scopeA, "mem-a-1", "agent_output", base, []byte("other-bytes"), "conflict")
	if _, err := memStore.AppendCommitted(ctx, scopeA, memConflict); !errors.Is(err, durable.ErrConflict) {
		t.Errorf("memory conflict AppendCommitted = %v, want durable.ErrConflict", err)
	}
	memGot, ok, err := memStore.Get(ctx, scopeA, "mem-a-1")
	if err != nil || !ok || string(memGot.Body) != "mem-one" || memGot.Header.PayloadSHA256 != payloadSHA256([]byte("mem-one")) {
		t.Errorf("memory Get(mem-a-1) = (ok=%v, err=%v, body=%q), want mem-one with checksum", ok, err, memGot.Body)
	}
	memHeaders, err := memStore.Scan(ctx, durable.ScanQuery{Scope: scopeA, HeadersOnly: true})
	if err != nil || len(memHeaders) != 2 || memHeaders[0].Body != nil {
		t.Errorf("memory Scan(headers) = (%d, %v), want 2 header-only records", len(memHeaders), err)
	}
	memFull, err := memStore.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil || len(memFull) != 2 || !bytes.Equal(memFull[1].Body, bigBody) {
		t.Errorf("memory Scan(full) = (%d, %v), want 2 records with bodies", len(memFull), err)
	}
	if err := memStore.SaveCheckpoint(ctx, scopeA, 2, []byte("mem-cp")); err != nil {
		t.Errorf("memory SaveCheckpoint = %v, want nil", err)
	}
	memCP, ok, err := memStore.LoadCheckpoint(ctx, scopeA)
	if err != nil || !ok || memCP.CutSeq != 2 || string(memCP.Payload) != "mem-cp" {
		t.Errorf("memory LoadCheckpoint = (%+v, %v, %v), want cut 2 payload mem-cp", memCP, ok, err)
	}
	if memScopes, err := memStore.ListScopes(ctx); err != nil || len(memScopes) != 2 {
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
	if _, err := memStore.AppendCommitted(ctx, scopeA, memA); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("memory AppendCommitted after Close = %v, want ErrClosed", err)
	}
	if _, err := memStore.ListScopes(ctx); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("memory ListScopes after Close = %v, want ErrClosed", err)
	}
	if err := memStore.SaveCheckpoint(ctx, scopeA, 2, []byte("x")); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("memory SaveCheckpoint after Close = %v, want ErrClosed", err)
	}
	if _, _, err := memStore.LoadCheckpoint(ctx, scopeA); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("memory LoadCheckpoint after Close = %v, want ErrClosed", err)
	}

	memTier, err := OpenTier(ctx, StorageConfig{Type: StorageMemory})
	if err != nil {
		t.Fatalf("OpenTier(memory): %v", err)
	}
	if memTier.Store == nil {
		t.Fatalf("OpenTier(memory) returned a nil FactStore")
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
// - A torn tail answers ErrArchiveCorrupt on both read-only and write-rights views without truncation.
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
	if _, err := conflictStore.AppendCommitted(ctx, conflictScope, original); err != nil {
		t.Fatalf("AppendCommitted(original): %v", err)
	}
	conflictActivePath := filepath.Join(conflictRoot, filepath.FromSlash(mustSessionRangeKey(t, conflictAddr)), activeLogFileName)
	sizeAfterOriginal := fileSizeOf(t, conflictActivePath)
	if replayed, err := conflictStore.AppendCommitted(ctx, conflictScope, original); err != nil || len(replayed) != 1 || replayed[0].Fresh {
		t.Errorf("idempotent AppendCommitted(original) = (%+v, %v), want one non-fresh record", replayed, err)
	}
	conflicting := testFactRecord(conflictScope, "conflict-fact", "agent_output", base, []byte("v2"), "v2")
	if _, err := conflictStore.AppendCommitted(ctx, conflictScope, conflicting); !errors.Is(err, durable.ErrConflict) {
		t.Errorf("conflicting AppendCommitted = %v, want durable.ErrConflict", err)
	}
	if got := fileSizeOf(t, conflictActivePath); got != sizeAfterOriginal {
		t.Errorf("conflict append changed active.log size %d -> %d", sizeAfterOriginal, got)
	}
	freshFact := testFactRecord(conflictScope, "fresh-fact", "agent_output", base.Add(time.Second), []byte("fresh"), "fresh")
	if _, err := conflictStore.AppendCommitted(ctx, conflictScope, freshFact, conflicting); !errors.Is(err, durable.ErrConflict) {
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
	if _, err := conflictStore.AppendCommitted(ctx, conflictScope, invalidRecord); !errors.Is(err, durable.ErrEventKeyRequired) {
		t.Errorf("invalid record AppendCommitted = %v, want durable.ErrEventKeyRequired", err)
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
	if _, err := conflictStore.AppendCommitted(ctx, conflictScope, testFactRecord(conflictScope, "after-close", "agent_output", base, []byte("x"), "x")); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed AppendCommitted = %v, want ErrClosed", err)
	}
	if _, _, err := conflictStore.Get(ctx, conflictScope, "conflict-fact"); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed Get = %v, want ErrClosed", err)
	}
	if _, err := conflictStore.Scan(ctx, durable.ScanQuery{Scope: conflictScope}); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed Scan = %v, want ErrClosed", err)
	}
	if _, err := conflictStore.ListScopes(ctx); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed ListScopes = %v, want ErrClosed", err)
	}
	if err := conflictStore.SaveCheckpoint(ctx, conflictScope, 1, []byte("cp")); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed SaveCheckpoint = %v, want ErrClosed", err)
	}
	if _, _, err := conflictStore.LoadCheckpoint(ctx, conflictScope); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("closed LoadCheckpoint = %v, want ErrClosed", err)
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
	if _, err := tailReader.Scan(ctx, durable.ScanQuery{Scope: scopeTail, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("read-only torn-tail Scan error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if after, readErr := os.ReadFile(activeTail); readErr != nil || !bytes.Equal(after, torn) {
		t.Errorf("read-only open altered torn tail (len=%d want=%d err=%v)", len(after), len(torn), readErr)
	}
	_ = tailReader.Close()
	tailWriter, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: rootTail, WriteRights: true})
	if err != nil {
		t.Fatalf("open write-rights torn-tail store: %v", err)
	}
	if _, err := tailWriter.Scan(ctx, durable.ScanQuery{Scope: scopeTail, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("write-rights torn-tail Scan error = %v, want durable.ErrArchiveCorrupt", err)
	}
	if after, readErr := os.ReadFile(activeTail); readErr != nil || !bytes.Equal(after, torn) {
		t.Errorf("write-rights open altered torn tail (len=%d want=%d err=%v)", len(after), len(torn), readErr)
	}
	_ = tailWriter.Close()
}

func mustSessionRangeKey(t *testing.T, addr event.Address) string {
	t.Helper()
	key, err := sessionRangeKey(addr)
	if err != nil {
		t.Fatalf("sessionRangeKey(%+v): %v", addr, err)
	}
	return key
}

// TestRangePartCaseInsensitiveIsolation checks lowercase range encoding, decoding, and directory validation.
func TestRangePartCaseInsensitiveIsolation(t *testing.T) {
	if got := mustSessionRangeKey(t, event.Address{AgentID: "agent-a", SessionID: "session-01"}); got != "sessions/agent-a/session-01" {
		t.Fatalf("lowercase sessionRangeKey = %q, want sessions/agent-a/session-01", got)
	}

	upperAddr := event.Address{AgentID: "Bot", SessionID: "S1"}
	lowerAddr := event.Address{AgentID: "bot", SessionID: "s1"}
	upperKey := mustSessionRangeKey(t, upperAddr)
	lowerKey := mustSessionRangeKey(t, lowerAddr)
	if upperKey != "sessions/_42ot/_531" {
		t.Fatalf("upper sessionRangeKey = %q, want sessions/_42ot/_531", upperKey)
	}
	if lowerKey != "sessions/bot/s1" {
		t.Fatalf("lower sessionRangeKey = %q, want sessions/bot/s1", lowerKey)
	}
	if upperKey != strings.ToLower(upperKey) {
		t.Errorf("upper sessionRangeKey %q contains bare uppercase letters", upperKey)
	}
	if strings.EqualFold(upperKey, lowerKey) {
		t.Fatalf("case-folded keys collide: %q vs %q", upperKey, lowerKey)
	}

	overlongNonASCII := strings.Repeat("\u4e2d", 29)
	if _, err := sessionRangeKey(event.Address{AgentID: event.AgentID(overlongNonASCII), SessionID: "s1"}); !errors.Is(err, durable.ErrInvalidScope) {
		t.Fatalf("overlong non-ASCII agent sessionRangeKey error = %v, want durable.ErrInvalidScope", err)
	}
	if _, err := sessionRangeKey(event.Address{AgentID: "bot", SessionID: event.SessionID(overlongNonASCII)}); !errors.Is(err, durable.ErrInvalidScope) {
		t.Fatalf("overlong non-ASCII session sessionRangeKey error = %v, want durable.ErrInvalidScope", err)
	}

	for _, raw := range []string{
		"",
		"bot",
		"Bot",
		"S1",
		"AGENT-Z9",
		"a_b/c.d ../x",
		"mixed-Case_09",
		"\u4e2d\u6587-A1",
	} {
		encoded := rangePartOf(raw)
		if encoded != strings.ToLower(encoded) {
			t.Errorf("rangePartOf(%q) = %q contains bare uppercase letters", raw, encoded)
		}
		decoded, ok := unrangePartOf(encoded)
		if !ok || decoded != raw {
			t.Errorf("unrangePartOf(rangePartOf(%q)=%q) = (%q, %v), want (%q, true)", raw, encoded, decoded, ok, raw)
		}
	}

	for _, malformed := range []string{
		"",
		"Bot",
		"aB",
		"S1",
		"_4",
		"_zz",
		"_5A",
		"_61",
		"_2d",
		"_30",
		"a.b",
		"a/b",
	} {
		if decoded, ok := unrangePartOf(malformed); ok {
			t.Errorf("unrangePartOf(%q) = (%q, true), want refusal", malformed, decoded)
		}
	}

	ctx := context.Background()
	root := t.TempDir()
	store, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenFactStore: %v", err)
	}

	scopeUpper := durable.Session(upperAddr)
	scopeLower := durable.Session(lowerAddr)
	base := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)

	if _, err := store.AppendCommitted(ctx, scopeUpper, testFactRecord(scopeUpper, "same-id", "agent_output", base, []byte("upper-body"), "upper")); err != nil {
		t.Fatalf("AppendCommitted(upper): %v", err)
	}
	if _, err := store.AppendCommitted(ctx, scopeLower, testFactRecord(scopeLower, "same-id", "agent_output", base.Add(time.Second), []byte("lower-body"), "lower")); err != nil {
		t.Fatalf("AppendCommitted(lower): %v", err)
	}
	if err := store.SaveCheckpoint(ctx, scopeUpper, 1, []byte("cp-upper")); err != nil {
		t.Fatalf("SaveCheckpoint(upper): %v", err)
	}
	if err := store.SaveCheckpoint(ctx, scopeLower, 1, []byte("cp-lower")); err != nil {
		t.Fatalf("SaveCheckpoint(lower): %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("reopen OpenFactStore: %v", err)
	}
	defer func() {
		_ = reopened.Close()
	}()

	gotUpper, ok, err := reopened.Get(ctx, scopeUpper, "same-id")
	if err != nil || !ok || string(gotUpper.Body) != "upper-body" {
		t.Errorf("Get(upper) = (%q, ok=%v, err=%v), want upper-body", gotUpper.Body, ok, err)
	}
	gotLower, ok, err := reopened.Get(ctx, scopeLower, "same-id")
	if err != nil || !ok || string(gotLower.Body) != "lower-body" {
		t.Errorf("Get(lower) = (%q, ok=%v, err=%v), want lower-body", gotLower.Body, ok, err)
	}
	scanUpper, err := reopened.Scan(ctx, durable.ScanQuery{Scope: scopeUpper})
	if err != nil || len(scanUpper) != 1 || string(scanUpper[0].Body) != "upper-body" {
		t.Errorf("Scan(upper) = (%d, %v), want 1 upper-body record", len(scanUpper), err)
	}
	scanLower, err := reopened.Scan(ctx, durable.ScanQuery{Scope: scopeLower})
	if err != nil || len(scanLower) != 1 || string(scanLower[0].Body) != "lower-body" {
		t.Errorf("Scan(lower) = (%d, %v), want 1 lower-body record", len(scanLower), err)
	}
	cpUpper, ok, err := reopened.LoadCheckpoint(ctx, scopeUpper)
	if err != nil || !ok || cpUpper.CutSeq != 1 || string(cpUpper.Payload) != "cp-upper" {
		t.Errorf("LoadCheckpoint(upper) = (%+v, ok=%v, err=%v), want cp-upper", cpUpper, ok, err)
	}
	cpLower, ok, err := reopened.LoadCheckpoint(ctx, scopeLower)
	if err != nil || !ok || cpLower.CutSeq != 1 || string(cpLower.Payload) != "cp-lower" {
		t.Errorf("LoadCheckpoint(lower) = (%+v, ok=%v, err=%v), want cp-lower", cpLower, ok, err)
	}

	scopes, err := reopened.ListScopes(ctx)
	if err != nil {
		t.Fatalf("ListScopes: %v", err)
	}
	wantScopes := map[durable.Scope]bool{
		scopeUpper: true,
		scopeLower: true,
	}
	if len(scopes) != len(wantScopes) {
		t.Fatalf("ListScopes = %v, want exact two scopes %v", scopes, []durable.Scope{scopeUpper, scopeLower})
	}
	for _, scope := range scopes {
		if !wantScopes[scope] {
			t.Errorf("ListScopes returned unexpected scope %s", scope)
		}
		delete(wantScopes, scope)
	}
	if len(wantScopes) != 0 {
		t.Errorf("ListScopes missed scopes %v", wantScopes)
	}

	strayDir := filepath.Join(root, sessionRangeDirName, "RawUpper", "S1")
	if err := os.MkdirAll(strayDir, 0o755); err != nil {
		t.Fatalf("mkdir stray uppercase dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(strayDir, activeLogFileName), []byte{}, 0o644); err != nil {
		t.Fatalf("write stray active.log: %v", err)
	}
	if _, err := reopened.ListScopes(ctx); !errors.Is(err, durable.ErrJournalLegacyLayout) {
		t.Fatalf("ListScopes with unescaped uppercase dir error = %v, want durable.ErrJournalLegacyLayout", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened before startup check: %v", err)
	}
	if _, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true}); !errors.Is(err, durable.ErrJournalLegacyLayout) {
		t.Fatalf("OpenTier with unescaped uppercase dir error = %v, want durable.ErrJournalLegacyLayout", err)
	}
}

func TestFactStoreConflictOnSummaryCausationAndCorrelationMismatch(t *testing.T) {
	ctx := context.Background()
	scope := durable.Session(event.Address{AgentID: "agent-hdr", SessionID: "s1"})
	base := time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)

	makeHeaderRec := func(id event.EventID, summary string, causation event.EventID, correlation string) durable.FactRecord {
		rec := testFactRecord(scope, id, "agent_output", base, []byte(`{"same":"body"}`), summary)
		rec.Header.Meta = map[string]string{"k": "v"}
		rec.Header.CausationID = causation
		rec.Header.CorrelationID = correlation
		return rec
	}

	stores := []struct {
		name string
		open func(t *testing.T) durable.FactStore
	}{
		{
			name: "journal",
			open: func(t *testing.T) durable.FactStore {
				t.Helper()
				s, err := OpenFactStore(ctx, StorageConfig{Type: StorageJournal, Root: t.TempDir(), WriteRights: true})
				if err != nil {
					t.Fatalf("OpenFactStore(journal): %v", err)
				}
				return s
			},
		},
		{
			name: "memory",
			open: func(t *testing.T) durable.FactStore {
				t.Helper()
				return NewMemoryFactStore()
			},
		},
	}

	for _, tc := range stores {
		t.Run(tc.name, func(t *testing.T) {
			store := tc.open(t)
			defer func() { _ = store.Close() }()

			orig := makeHeaderRec("hdr-id-1", "sum-a", "cause-a", "corr-a")
			if committed, err := store.AppendCommitted(ctx, scope, orig); err != nil || len(committed) != 1 || !committed[0].Fresh {
				t.Fatalf("initial AppendCommitted = (%+v, %v), want fresh", committed, err)
			}
			if replay, err := store.AppendCommitted(ctx, scope, orig); err != nil || len(replay) != 1 || replay[0].Fresh {
				t.Fatalf("idempotent AppendCommitted = (%+v, %v), want non-fresh", replay, err)
			}

			for _, variant := range []struct {
				label string
				rec   durable.FactRecord
			}{
				{label: "summary", rec: makeHeaderRec("hdr-id-1", "sum-b", "cause-a", "corr-a")},
				{label: "causation", rec: makeHeaderRec("hdr-id-1", "sum-a", "cause-b", "corr-a")},
				{label: "correlation", rec: makeHeaderRec("hdr-id-1", "sum-a", "cause-a", "corr-b")},
			} {
				if _, err := store.AppendCommitted(ctx, scope, variant.rec); !errors.Is(err, durable.ErrConflict) {
					t.Errorf("stored conflict on %s = %v, want durable.ErrConflict", variant.label, err)
				}
			}

			first := makeHeaderRec("hdr-batch-1", "sum-1", "cause-1", "corr-1")
			for _, variant := range []struct {
				label string
				rec   durable.FactRecord
			}{
				{label: "summary", rec: makeHeaderRec("hdr-batch-1", "sum-2", "cause-1", "corr-1")},
				{label: "causation", rec: makeHeaderRec("hdr-batch-1", "sum-1", "cause-2", "corr-1")},
				{label: "correlation", rec: makeHeaderRec("hdr-batch-1", "sum-1", "cause-1", "corr-2")},
			} {
				if _, err := store.AppendCommitted(ctx, scope, first, variant.rec); !errors.Is(err, durable.ErrConflict) {
					t.Errorf("in-batch conflict on %s = %v, want durable.ErrConflict", variant.label, err)
				}
			}
		})
	}
}
