// The barrier one commit reports its success behind: the record it appended is
// durable when the commit returns, so a fact a settled task committed is still
// there for the next process instead of being lost to the next power cut.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// journalFactKey names one fact a commit carries in these checks.
const journalFactKey = "tagent/task/v1/fact:settled"

// TestJournalCommitCarriesItsOwnBarrier pins the barrier one commit completes.
//   - a commit leaves nothing unsynced, so its success names a durable record rather than bytes the next process may lose
//   - the fact a commit returned success for reads back after the log is reopened, with no separate barrier in between
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestJournalCommitCarriesItsOwnBarrier(t *testing.T) {
	ctx := context.Background()

	t.Run("commit_leaves_nothing_unsynced", func(t *testing.T) {
		kv, err := openJournalKV(t.TempDir())
		if err != nil {
			t.Fatalf("open the journal view: %v", err)
		}
		t.Cleanup(func() { kv.log.close() })
		if err := kv.Commit(ctx, Batch{Puts: []Pair{{Key: journalFactKey, Value: []byte("the settled fact")}}}); err != nil {
			t.Fatalf("commit the fact: %v", err)
		}
		kv.log.mu.Lock()
		unsynced := kv.log.unsynced
		kv.log.mu.Unlock()
		if unsynced != 0 {
			t.Fatalf("the commit returned success with %d byte(s) unsynced, want the barrier it reported success behind", unsynced)
		}
	})

	t.Run("fact_reads_back_after_reopen", func(t *testing.T) {
		dir := t.TempDir()
		kv, err := openJournalKV(dir)
		if err != nil {
			t.Fatalf("open the journal view: %v", err)
		}
		if err := kv.Commit(ctx, Batch{Puts: []Pair{{Key: journalFactKey, Value: []byte("the settled fact")}}}); err != nil {
			t.Fatalf("commit the fact: %v", err)
		}
		if err := kv.log.close(); err != nil {
			t.Fatalf("close the journal view: %v", err)
		}
		reopened, err := openJournalKV(dir)
		if err != nil {
			t.Fatalf("reopen the journal view: %v", err)
		}
		t.Cleanup(func() { reopened.log.close() })
		value, held := readOne(t, reopened, journalFactKey)
		if !held || !bytes.Equal(value, []byte("the settled fact")) {
			t.Fatalf("the reopened view read (%q, %v), want the fact the commit returned success for", value, held)
		}
	})
}

// TestJournalStatesItsCommitOrderNewestFirst pins the order the log states.
//   - the walk names every committed record from the newest commit to the oldest
//   - a visit that answers false ends the walk, so a lookup reads the commits filed after it
//   - a key a later commit deleted is not held and is skipped
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestJournalStatesItsCommitOrderNewestFirst(t *testing.T) {
	ctx := context.Background()
	kv, err := openJournalKV(t.TempDir())
	if err != nil {
		t.Fatalf("open the journal view: %v", err)
	}
	t.Cleanup(func() { kv.log.close() })
	for _, batch := range []Batch{
		{Puts: []Pair{{Key: "1:idx:older", Value: []byte("old")}}},
		{Puts: []Pair{{Key: "1:evt:1:1", Value: []byte("body")}, {Key: "1:idx:newer", Value: []byte("new")}}},
		{Puts: []Pair{{Key: "1:idx:deleted", Value: []byte("gone")}}},
		{Deletes: []string{"1:idx:deleted"}},
	} {
		if err := kv.Commit(ctx, batch); err != nil {
			t.Fatalf("commit %v: %v", batch, err)
		}
	}
	var walked []string
	if err := kv.EachCommittedNewestFirst(ctx, func(key string, _ []byte) (bool, error) {
		walked = append(walked, key)
		return true, nil
	}); err != nil {
		t.Fatalf("walk the commit order: %v", err)
	}
	want := []string{"1:idx:newer", "1:evt:1:1", "1:idx:older"}
	if len(walked) != len(want) {
		t.Fatalf("the walk names %v, want %v: the newest commit first and no key the log deleted", walked, want)
	}
	for at := range want {
		if walked[at] != want[at] {
			t.Fatalf("the walk names %v, want %v: the newest commit first and no key the log deleted", walked, want)
		}
	}
	stops := 0
	if err := kv.EachCommittedNewestFirst(ctx, func(string, []byte) (bool, error) {
		stops++
		return false, nil
	}); err != nil {
		t.Fatalf("walk the commit order: %v", err)
	}
	if stops != 1 {
		t.Fatalf("the walk visited %d records after a visit answered false, want the one it stopped at", stops)
	}
}

// TestJournalReadThroughAClosedViewStatesTheClosedView pins the answer a view gives after Close ended it.
//   - a read of a value the resident set does not hold is refused as ErrReadAfterClose and never as a body the log cannot answer
//   - the key enumeration and the namespace enumeration of that view answer the same named refusal, never an empty store
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestJournalReadThroughAClosedViewStatesTheClosedView(t *testing.T) {
	ctx := context.Background()
	kv, err := openJournalKV(t.TempDir())
	if err != nil {
		t.Fatalf("open the journal view: %v", err)
	}
	key := "0:idx:closed"
	if err := kv.Commit(ctx, Batch{Puts: []Pair{{Key: key, Value: []byte("body")}}}); err != nil {
		t.Fatalf("commit %s: %v", key, err)
	}
	kv.resident.remove(key)
	if err := kv.Close(); err != nil {
		t.Fatalf("close the view: %v", err)
	}
	_, err = kv.Read(ctx, Fetch{Key: key})
	if !errors.Is(err, ErrReadAfterClose) {
		t.Fatalf("the read of %s beside a closed view = %v, want %v", key, err, ErrReadAfterClose)
	}
	if errors.Is(err, ErrSegmentBodyMissing) {
		t.Fatalf("the read of %s beside a closed view answered %v, want the closed view and not a missing body", key, ErrSegmentBodyMissing)
	}
	if _, err := kv.Keys(ctx, "0:"); !errors.Is(err, ErrReadAfterClose) {
		t.Fatalf("the key enumeration beside a closed view = %v, want %v", err, ErrReadAfterClose)
	}
	if _, err := kv.Namespaces(ctx); !errors.Is(err, ErrReadAfterClose) {
		t.Fatalf("the namespace enumeration beside a closed view = %v, want %v", err, ErrReadAfterClose)
	}
}

// TestJournalCommitThroughAReadFaceIsRefusedByName pins the refusal a commit carrying keys meets through a view that declared no write rights.
//   - the commit answers ErrCommitWithoutWriteRights and never ErrCommitUncertain, the view holds no key afterwards, and the fresh root holds no log file
//   - a deletes-only batch meets the same refusal, so the read face appends nothing in either form
//   - beside a live writer, a second write-rights open answers ErrRootWriteLocked and the read view's commit stays refused: the lock admits one writer
//   - the read view answers the fact the writer committed, and the writer commits again after the refusal
//   - a writing open of the fresh root lands and reads back the fact the refused commits never wrote
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestJournalCommitThroughAReadFaceIsRefusedByName(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	view, err := openJournalView(dir, false)
	if err != nil {
		t.Fatalf("open the reading view of a fresh root: %v", err)
	}
	err = view.Commit(ctx, Batch{Puts: []Pair{{Key: journalFactKey, Value: []byte("the settled fact")}}})
	if !errors.Is(err, ErrCommitWithoutWriteRights) {
		t.Fatalf("commit through the reading view = %v, want %v", err, ErrCommitWithoutWriteRights)
	}
	if errors.Is(err, ErrCommitUncertain) {
		t.Fatalf("commit through the reading view answered %v, want the refusal decided before any append", err)
	}
	if err := view.Commit(ctx, Batch{Deletes: []string{journalFactKey}}); !errors.Is(err, ErrCommitWithoutWriteRights) {
		t.Fatalf("deletes-only commit through the reading view = %v, want %v", err, ErrCommitWithoutWriteRights)
	}
	if _, held := readOne(t, view, journalFactKey); held {
		t.Fatalf("the reading view holds %s after its refused commits, want no key", journalFactKey)
	}
	if _, err := os.Stat(filepath.Join(dir, journalFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat of the log beside the refused commits = %v, want no file the read face never creates", err)
	}
	if err := view.Close(); err != nil {
		t.Fatalf("close the reading view: %v", err)
	}
	writer, err := openJournalKV(dir)
	if err != nil {
		t.Fatalf("open the writing view of the fresh root: %v", err)
	}
	if err := writer.Commit(ctx, Batch{Puts: []Pair{{Key: journalFactKey, Value: []byte("the settled fact")}}}); err != nil {
		t.Fatalf("commit through the writing view: %v", err)
	}
	value, held := readOne(t, writer, journalFactKey)
	if !held || !bytes.Equal(value, []byte("the settled fact")) {
		t.Fatalf("the writing view read (%q, %v), want the fact it committed", value, held)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close the writing view: %v", err)
	}

	root := t.TempDir()
	live, err := OpenAtomicStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open the writer holding the root: %v", err)
	}
	defer live.(interface{ Close() error }).Close()
	if err := live.Commit(ctx, Batch{Owner: durable.Framework(), Puts: []Pair{{Key: journalFactKey, Value: []byte("the settled fact")}}}); err != nil {
		t.Fatalf("commit through the writer holding the root: %v", err)
	}
	if _, err := OpenAtomicStore(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true}); !errors.Is(err, ErrRootWriteLocked) {
		t.Fatalf("second write-rights open beside the live writer = %v, want %v", err, ErrRootWriteLocked)
	}
	reader, err := OpenAtomicStore(ctx, StorageConfig{Type: StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("open the read view beside the live writer: %v", err)
	}
	defer reader.(interface{ Close() error }).Close()
	if err := reader.Commit(ctx, Batch{Owner: durable.Framework(), Puts: []Pair{{Key: journalFactKey, Value: []byte("a second writer's fact")}}}); !errors.Is(err, ErrCommitWithoutWriteRights) {
		t.Fatalf("commit through the read view beside the live writer = %v, want %v: the lock admits one writer and the read view never bypasses it", err, ErrCommitWithoutWriteRights)
	}
	value, held = readOne(t, reader, journalFactKey)
	if !held || !bytes.Equal(value, []byte("the settled fact")) {
		t.Fatalf("the read view read (%q, %v) beside its writer, want the fact the writer committed", value, held)
	}
	if err := live.Commit(ctx, Batch{Owner: durable.Framework(), Puts: []Pair{{Key: journalFactKey, Value: []byte("the writer's second fact")}}}); err != nil {
		t.Fatalf("the writer's commit after the read view's refusal = %v, want the refusal to leave the writer's path whole", err)
	}
}

// TestJournalStatesItsKeyOrderWithoutReadingValues pins the key-order face beside the value one.
//   - the key walk names the keys the value walk names, newest first, once per key, and skips a key its newest commit deleted
//   - the key walk reads no value, and the value walk reads one per key it names, so the measure tells the two faces apart
//   - a visit that answers false ends the key walk where it stands
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestJournalStatesItsKeyOrderWithoutReadingValues(t *testing.T) {
	ctx := context.Background()
	kv, err := openJournalKV(t.TempDir())
	if err != nil {
		t.Fatalf("open the journal view: %v", err)
	}
	t.Cleanup(func() { kv.log.close() })
	for _, batch := range []Batch{
		{Puts: []Pair{{Key: "1:idx:older", Value: []byte("old")}}},
		{Puts: []Pair{{Key: "1:evt:1:1", Value: []byte("body")}, {Key: "1:idx:newer", Value: []byte("new")}}},
		{Puts: []Pair{{Key: "1:idx:deleted", Value: []byte("gone")}}},
		{Deletes: []string{"1:idx:deleted"}},
	} {
		if err := kv.Commit(ctx, batch); err != nil {
			t.Fatalf("commit %v: %v", batch, err)
		}
	}
	want := []string{"1:idx:newer", "1:evt:1:1", "1:idx:older"}
	var walked []string
	before := kv.ValueReads()
	if err := kv.eachCommittedNewestFirst(ctx, func(key string) (bool, error) {
		walked = append(walked, key)
		return true, nil
	}); err != nil {
		t.Fatalf("walk the commit order by key: %v", err)
	}
	if strings.Join(walked, ",") != strings.Join(want, ",") {
		t.Fatalf("the key walk names %v, want %v: the newest commit first and no key the log deleted", walked, want)
	}
	if reads := kv.ValueReads() - before; reads != 0 {
		t.Fatalf("the key walk read %d value(s) of the %d key(s) it named, want none: the order file states the keys and the spans are read by the caller", reads, len(want))
	}
	before = kv.ValueReads()
	named := 0
	if err := kv.EachCommittedNewestFirst(ctx, func(string, []byte) (bool, error) {
		named++
		return true, nil
	}); err != nil {
		t.Fatalf("walk the commit order beside its values: %v", err)
	}
	if reads := kv.ValueReads() - before; reads != int64(named) || named != len(want) {
		t.Fatalf("the value walk read %d value(s) of the %d key(s) it named, want one each: the two faces are told apart by the values they read", reads, named)
	}
	stops := 0
	if err := kv.eachCommittedNewestFirst(ctx, func(string) (bool, error) {
		stops++
		return false, nil
	}); err != nil {
		t.Fatalf("walk the commit order by key: %v", err)
	}
	if stops != 1 {
		t.Fatalf("the key walk visited %d key(s) after a visit answered false, want the one it stopped at", stops)
	}
}

// TestCloseBarrierFailureStaysVisible pins the failure the close of a view reports when its index barrier does not complete.
//   - a view whose index bytes stand staged answers the barrier's own failure at Close, so a stop the process cannot confirm is named
//   - that failure is the barrier's and not a refusal decided before a write: neither the closed view nor one holding no write rights answers
//   - the store's close reports a barrier that failed over the slot table the same way, so both index files' barriers reach the caller
//   - a close over nothing staged takes no barrier and answers nil, and it states that it owed none, so the nil is a reading and not a swallow
//   - the facts the commits landed read back from the root after the failed close, so the failure is the barrier over the derived files
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestCloseBarrierFailureStaysVisible(t *testing.T) {
	ctx := context.Background()

	t.Run("a_failed_index_barrier_is_reported_by_the_views_close", func(t *testing.T) {
		dir := t.TempDir()
		kv, err := openJournalKV(dir)
		if err != nil {
			t.Fatalf("open the journal view: %v", err)
		}
		batch := Batch{Puts: []Pair{{Key: journalFactKey, Value: []byte("the settled fact")}}}
		if err := kv.Commit(ctx, batch); err != nil {
			t.Fatalf("commit the fact: %v", err)
		}
		if staged := journalBarrierStateOf(kv).indexStaged; staged <= 0 {
			t.Fatalf("the view closes with %d index byte(s) staged, want the bytes a barrier has yet to confirm", staged)
		}
		writer := journalFailingBarrier(t)
		kv.mu.Lock()
		previous := kv.log.addr.order
		kv.log.addr.order = writer
		kv.mu.Unlock()
		err = kv.Close()
		kv.mu.Lock()
		kv.log.addr.order = previous
		kv.mu.Unlock()
		if !errors.Is(err, ErrJournalBarrier) {
			t.Fatalf("close beside an index barrier that did not complete = %v, want %v", err, ErrJournalBarrier)
		}
		if errors.Is(err, ErrCommitAfterClose) || errors.Is(err, ErrCommitWithoutWriteRights) {
			t.Fatalf("close beside a failed index barrier answered %v, want the barrier's own failure and not a refusal decided before a write", err)
		}
		reopened, err := openJournalKV(dir)
		if err != nil {
			t.Fatalf("reopen the root the failed close released: %v", err)
		}
		t.Cleanup(func() { reopened.log.close() })
		value, held := readOne(t, reopened, journalFactKey)
		if !held || !bytes.Equal(value, []byte("the settled fact")) {
			t.Fatalf("the reopened view read (%q, %v), want the fact the commit returned success for: the barrier that failed is the derived files' and never the log's", value, held)
		}
	})

	t.Run("a_failed_slot_barrier_is_reported_by_the_stores_close", func(t *testing.T) {
		kv, err := openJournalKV(t.TempDir())
		if err != nil {
			t.Fatalf("open the journal view: %v", err)
		}
		store, err := newFileSegmentStore(kv)
		if err != nil {
			t.Fatalf("open the store over the view: %v", err)
		}
		batch := Batch{Puts: []Pair{{Key: journalFactKey, Value: []byte("the settled fact")}}}
		if err := kv.Commit(ctx, batch); err != nil {
			t.Fatalf("commit the fact: %v", err)
		}
		if staged := journalBarrierStateOf(kv).indexStaged; staged <= 0 {
			t.Fatalf("the store closes with %d index byte(s) staged, want the bytes a barrier has yet to confirm", staged)
		}
		writer := journalFailingBarrier(t)
		kv.mu.Lock()
		previous := kv.log.addr.slots
		kv.log.addr.slots = writer
		kv.mu.Unlock()
		err = store.Close()
		kv.mu.Lock()
		kv.log.addr.slots = previous
		kv.mu.Unlock()
		if !errors.Is(err, ErrJournalBarrier) {
			t.Fatalf("close the store beside a slot barrier that did not complete = %v, want %v", err, ErrJournalBarrier)
		}
		if errors.Is(err, ErrCommitAfterClose) || errors.Is(err, ErrCommitWithoutWriteRights) {
			t.Fatalf("close the store beside a failed slot barrier answered %v, want the barrier's own failure and not a refusal decided before a write", err)
		}
	})

	t.Run("a_close_over_nothing_staged_takes_no_barrier", func(t *testing.T) {
		kv, err := openJournalKV(t.TempDir())
		if err != nil {
			t.Fatalf("open the journal view: %v", err)
		}
		owed := journalBarrierStateOf(kv)
		if owed.indexStaged != 0 || owed.indexStagedLog != 0 || owed.logUnsynced != 0 {
			t.Fatalf("the view closes owing %d index byte(s), %d staged log byte(s) and %d unsynced log byte(s), want a view that owes no barrier",
				owed.indexStaged, owed.indexStagedLog, owed.logUnsynced)
		}
		if err := kv.Close(); err != nil {
			t.Fatalf("close a view that owes no barrier = %v, want a clean close", err)
		}
	})
}

// SetSessionWALSwitchFault arms one step of the session WAL switch of one engine,
// so a test states the outcome of a stop there. The steps are "history", "write",
// "sync", "rename" and "dirsync"; an empty step clears the arming. It answers false
// beside a store that is no session root.
func SetSessionWALSwitchFault(store AtomicStore, step string) bool {
	kv, held := store.(*journalKV)
	if !held || kv == nil || kv.switchSeam == nil {
		return false
	}
	kv.switchSeam.fault = step
	return true
}

// HistoryWholeBytes answers the byte one history log's last whole frame ends at,
// so a test pins that an append landed behind a cut tail and not behind a torn one.
func HistoryWholeBytes(body []byte) int64 {
	return readHistoryFrames(body, "history.log").complete
}

// SessionHistoryFramesStatingKey answers how many frames of the history logs under
// one storage root state a key, so a test pins that a retried switch confirmed one
// record once. The walk reads the same frame format the engine writes, and a tail
// its writer did not finish is not a frame.
func SessionHistoryFramesStatingKey(root, key string) int {
	frames := 0
	_ = filepath.WalkDir(filepath.Join(root, sessionRangeDirName), func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Name() != sessionHistoryFileName {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		for _, frame := range readHistoryFrames(body, path).whole {
			spans, err := journalSpansAt(frame.payload, frame.begin+journalFrameHeaderBytes)
			if err != nil {
				return nil
			}
			for _, put := range spans.puts {
				if put.key == key {
					frames++
					break
				}
			}
			for _, deleted := range spans.deletes {
				if deleted == key {
					frames++
					break
				}
			}
		}
		return nil
	})
	return frames
}

// fileSizeForTest answers the byte count one file of a journal directory holds.
func fileSizeForTest(t *testing.T, path string) int64 {
	t.Helper()
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatalf("read the size of %s: %v", path, err)
	}
	return stat.Size()
}

// rangeHandlesOwner names the one session these checks commit to.
func rangeHandlesOwner() event.Address {
	return event.Address{AgentID: "agent-range", SessionID: "session-range"}
}

// TestSessionRangeGivesItsDescriptorsBack pins the descriptor budget of a session range.
//   - the descriptors of a session's log stand for the operation that names it and are given back when that operation ends
//   - a resident process therefore holds none of them between the sessions it served
//   - the framework range and the root's own log keep theirs for their life, because each states one log
//   - a read of a range whose descriptors were given back answers the committed value, and the descriptors are given back again once that read ends
//   - a range whose file another process changed states the file again instead of answering its keys as ones no record carries
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestSessionRangeGivesItsDescriptorsBack(t *testing.T) {
	ctx := context.Background()
	owner := durable.Session(rangeHandlesOwner())

	t.Run("descriptors_stand_for_one_operation", func(t *testing.T) {
		kv := rangeHandlesRoot(t, ctx)
		key := "tagent/task/v1/fact:held"
		if err := kv.Commit(ctx, Batch{Owner: owner, Puts: []Pair{{Key: key, Value: []byte("held")}}}); err != nil {
			t.Fatalf("commit the session fact: %v", err)
		}
		view := rangeHandlesView(t, kv)
		rangeHandlesRequireReleased(t, view, "commit")
		if kv.log.released {
			t.Fatalf("the root's own log holds released=true, want the descriptors it opened for its life")
		}
		framework := journalTestFrameworkRange(t, ctx, kv)
		if framework.log.released || framework.log.file == nil {
			t.Fatalf("the framework range holds released=%t, want its descriptors for its life", framework.log.released)
		}
		pairs, err := kv.Read(ctx, Fetch{Key: key})
		if err != nil || len(pairs) != 1 || string(pairs[0].Value) != "held" {
			t.Fatalf("the released range answered (%v, err=%v), want the committed fact", pairs, err)
		}
		rangeHandlesRequireReleased(t, view, "read")
	})

	t.Run("a_changed_file_is_stated_again", func(t *testing.T) {
		kv := rangeHandlesRoot(t, ctx)
		key := "tagent/task/v1/fact:stated"
		if err := kv.Commit(ctx, Batch{Owner: owner, Puts: []Pair{{Key: key, Value: []byte("stated")}}}); err != nil {
			t.Fatalf("commit the session fact: %v", err)
		}
		view := rangeHandlesView(t, kv)
		rangeHandlesRequireReleased(t, view, "commit")
		const appended = "tagent/task/v1/fact:appended"
		journalTestAppendFrame(t, view.log.path, Batch{Puts: []Pair{{Key: appended, Value: []byte("appended")}}})
		pairs, err := kv.Read(ctx, Fetch{Key: appended})
		if err != nil || len(pairs) != 1 || string(pairs[0].Value) != "appended" {
			t.Fatalf("the range whose file grew answered (%v, err=%v), want the fact the file now states", pairs, err)
		}
		rangeHandlesRequireReleased(t, view, "restate")
		pairs, err = kv.Read(ctx, Fetch{Key: key})
		if err != nil || len(pairs) != 1 || string(pairs[0].Value) != "stated" {
			t.Fatalf("the stated range answered (%v, err=%v), want the fact it committed before the release", pairs, err)
		}
	})
}

// rangeHandlesRoot opens one writing view of a fresh root these checks commit through.
func rangeHandlesRoot(t *testing.T, ctx context.Context) *journalKV {
	t.Helper()
	store, err := OpenAtomicStore(ctx, StorageConfig{Type: StorageJournal, Root: t.TempDir(), WriteRights: true})
	if err != nil {
		t.Fatalf("open the writing view: %v", err)
	}
	kv, held := store.(*journalKV)
	if !held {
		t.Fatalf("the journal engine opened as %T, want the key-value view", store)
	}
	t.Cleanup(func() { _ = kv.Close() })
	return kv
}

// rangeHandlesView answers the view of the session range these checks commit to.
func rangeHandlesView(t *testing.T, kv *journalKV) *journalKV {
	t.Helper()
	kv.mu.Lock()
	view := kv.ranges[sessionRangeKey(rangeHandlesOwner())]
	kv.mu.Unlock()
	if view == nil {
		t.Fatalf("the root holds no view of %s, want the range its commit opened", sessionRangeKey(rangeHandlesOwner()))
	}
	return view
}

// rangeHandlesRequireReleased requires every descriptor of one session range to be back
// after the operation the caller names: the file, the order file, the slot table and the
// order-line index the release closes.
func rangeHandlesRequireReleased(t *testing.T, view *journalKV, operation string) {
	t.Helper()
	view.mu.Lock()
	released, file := view.log.released, view.log.file
	order, slots, lines := view.log.addr.order, view.log.addr.slots, view.log.addr.lines
	view.mu.Unlock()
	if !released || file != nil || order != nil || slots != nil || lines != nil {
		t.Fatalf("the range states released=%t file=%v order=%v slots=%v lines=%v after the %s, want every descriptor given back",
			released, file, order, slots, lines, operation)
	}
}

// journalTestAppendFrame appends one whole record to the log at path, which is what a
// process beside a released view commits: the record moves the size the view stated, so
// the operation after it states the log again instead of reading through positions past
// the end of the file it read.
func journalTestAppendFrame(t *testing.T, path string, batch Batch) {
	t.Helper()
	payload, err := json.Marshal(journalRecordOf(batch, 1))
	if err != nil {
		t.Fatalf("state the frame of the appended record: %v", err)
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open the log %s: %v", path, err)
	}
	if _, err := file.Write(journalFrameOf(payload)); err != nil {
		file.Close()
		t.Fatalf("append the record to %s: %v", path, err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		t.Fatalf("complete the barrier of %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close the log %s: %v", path, err)
	}
}
