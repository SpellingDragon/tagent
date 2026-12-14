// The contract every storage engine meets behind the one atomic store seam: the
// same body runs over every tier that opens it, so a caller and these checks
// never name a file layout, and a failure injected at the seam fails the same way
// over each.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
package ledger

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// engineUnderTest names one engine the contract runs over: how to open it over a
// root, and how to open a second view of the same root, which is the reopen a
// process restart performs.
type engineUnderTest struct {
	name string
	cfg  StorageConfig
}

// contractEngines are the tiers the contract runs over: the durable engine under
// its own name, and the retired name that now opens the same engine, so a
// deployment that still selects it keeps the guarantees below.
func contractEngines() []engineUnderTest {
	return []engineUnderTest{
		{name: "journal", cfg: StorageConfig{Type: StorageJournal, WriteRights: true}},
		{name: "retired_name", cfg: StorageConfig{Type: StorageLocalFile, WriteRights: true}},
	}
}

// openAt opens the engine over root as the view that declares the root's write
// rights, which is the view a process commits through.
func (e engineUnderTest) openAt(t *testing.T, root string) AtomicStore {
	t.Helper()
	cfg := e.cfg
	cfg.Root = root
	store, err := OpenAtomicStore(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open the %s engine over %s: %v", e.name, root, err)
	}
	return store
}

// openReaderAt opens a second view of root beside the writer that owns it, which is
// the view a reader holds while the writer keeps committing.
func (e engineUnderTest) openReaderAt(t *testing.T, root string) AtomicStore {
	t.Helper()
	cfg := e.cfg
	cfg.Root = root
	cfg.WriteRights = false
	store, err := OpenAtomicStore(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open a reading view of the %s engine over %s: %v", e.name, root, err)
	}
	return store
}

// faultStore is a port decorator: it wraps an engine and fails the commits and
// reads the check names, so the injection works over any engine and never names
// a file layout.
type faultStore struct {
	inner AtomicStore
	mu    sync.Mutex
	// commitFault answers the failure of one commit, or nil to let it through.
	commitFault func(batch Batch) error
	// readFault answers the failure of one read, or nil to let it through.
	readFault func(fetch Fetch) error
	// commits counts the commits that reached the wrapped engine.
	commits int
}

// Read passes the read through the injected fault to the wrapped engine.
func (s *faultStore) Read(ctx context.Context, fetch Fetch) ([]Pair, error) {
	s.mu.Lock()
	fault := s.readFault
	s.mu.Unlock()
	if fault != nil {
		if err := fault(fetch); err != nil {
			return nil, err
		}
	}
	return s.inner.Read(ctx, fetch)
}

// Keys enumerates the wrapped engine's keys.
func (s *faultStore) Keys(ctx context.Context, prefix string) ([]string, error) {
	return s.inner.Keys(ctx, prefix)
}

// Namespaces enumerates the wrapped engine's namespaces.
func (s *faultStore) Namespaces(ctx context.Context) ([]string, error) {
	return s.inner.Namespaces(ctx)
}

// Commit passes the batch through the injected fault to the wrapped engine.
func (s *faultStore) Commit(ctx context.Context, batch Batch) error {
	s.mu.Lock()
	fault := s.commitFault
	s.mu.Unlock()
	if fault != nil {
		if err := fault(batch); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.commits++
	s.mu.Unlock()
	return s.inner.Commit(ctx, batch)
}

// setCommitFault replaces the commit fault and returns the previous one, so a
// check can arm a failure for one phase and disarm it afterwards.
func (s *faultStore) setCommitFault(fault func(batch Batch) error) func(batch Batch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.commitFault
	s.commitFault = fault
	return previous
}

// readOne reads the one value held under key and reports whether it is held.
func readOne(t *testing.T, store AtomicStore, key string) ([]byte, bool) {
	t.Helper()
	pairs, err := store.Read(context.Background(), Fetch{Key: key})
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	if len(pairs) == 0 {
		return nil, false
	}
	return pairs[0].Value, true
}

// TestAtomicStoreContract pins the guarantee every engine meets behind the atomic store seam, over each engine in turn.
//   - a committed batch reads back exactly, under its key, its prefix and its namespace
//   - a deleted key answers nothing, and a reopened view answers neither the deleted key nor anything the failed commit carried
//   - a commit the seam refused publishes no part of its batch, and no later commit carries it into a read
//   - an empty commit completes the barrier alone
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestAtomicStoreContract(t *testing.T) {
	ctx := context.Background()
	for _, engine := range contractEngines() {
		t.Run(engine.name, func(t *testing.T) {
			t.Run("commit_reads_back", func(t *testing.T) {
				root := t.TempDir()
				store := engine.openAt(t, root)
				batch := Batch{Owner: durable.Framework(), Puts: []Pair{
					{Key: "0:evt:1:1", Value: []byte("first")},
					{Key: "0:idx:alpha", Value: []byte("1:1")},
					{Key: "ref:alpha", Value: []byte("reference")},
				}}
				if err := store.Commit(ctx, batch); err != nil {
					t.Fatalf("commit the batch: %v", err)
				}
				value, held := readOne(t, store, "0:evt:1:1")
				if !held || !bytes.Equal(value, []byte("first")) {
					t.Fatalf("read of the committed key = (%q, %v), want the committed bytes", value, held)
				}
				pairs, err := store.Read(ctx, Fetch{Prefix: "0:"})
				if err != nil {
					t.Fatalf("read the namespace prefix: %v", err)
				}
				if len(pairs) != 2 || pairs[0].Key != "0:evt:1:1" || pairs[1].Key != "0:idx:alpha" {
					t.Fatalf("prefix read = %+v, want the two committed entries in key order", pairs)
				}
				keys, err := store.Keys(ctx, "ref:")
				if err != nil {
					t.Fatalf("enumerate the prefix keys: %v", err)
				}
				if len(keys) != 1 || keys[0] != "ref:alpha" {
					t.Fatalf("prefix keys = %v, want the one committed key", keys)
				}
				namespaces, err := store.Namespaces(ctx)
				if err != nil {
					t.Fatalf("enumerate the namespaces: %v", err)
				}
				if len(namespaces) != 2 || namespaces[0] != "0" || namespaces[1] != "ref" {
					t.Fatalf("namespaces = %v, want the two key namespaces in name order", namespaces)
				}
			})

			t.Run("delete_and_reopen", func(t *testing.T) {
				root := t.TempDir()
				store := engine.openAt(t, root)
				if err := store.Commit(ctx, Batch{Owner: durable.Framework(), Puts: []Pair{
					{Key: "0:evt:1:1", Value: []byte("first")},
					{Key: "0:evt:1:2", Value: []byte("second")},
				}}); err != nil {
					t.Fatalf("commit the batch: %v", err)
				}
				if err := store.Commit(ctx, Batch{Owner: durable.Framework(), Deletes: []string{"0:evt:1:2"}}); err != nil {
					t.Fatalf("commit the delete: %v", err)
				}
				if _, held := readOne(t, store, "0:evt:1:2"); held {
					t.Fatal("the deleted key still reads in the committing view")
				}
				reopened := engine.openReaderAt(t, root)
				value, held := readOne(t, reopened, "0:evt:1:1")
				if !held || !bytes.Equal(value, []byte("first")) {
					t.Fatalf("the reopened view read (%q, %v), want the committed bytes", value, held)
				}
				if _, held := readOne(t, reopened, "0:evt:1:2"); held {
					t.Fatal("the reopened view reads the deleted key")
				}
			})

			t.Run("refused_commit_publishes_nothing", func(t *testing.T) {
				root := t.TempDir()
				faults := &faultStore{inner: engine.openAt(t, root)}
				if err := faults.Commit(ctx, Batch{Owner: durable.Framework(), Puts: []Pair{{Key: "0:evt:1:1", Value: []byte("landed")}}}); err != nil {
					t.Fatalf("commit the landed value: %v", err)
				}
				faults.setCommitFault(func(batch Batch) error {
					return fmt.Errorf("%w: injected before the %s engine saw the batch", ErrCommitUncertain, engine.name)
				})
				refused := faults.Commit(ctx, Batch{Owner: durable.Framework(), Puts: []Pair{
					{Key: "0:evt:1:1", Value: []byte("unlanded")},
					{Key: "0:evt:1:2", Value: []byte("unlanded-second")},
				}})
				if !errors.Is(refused, ErrCommitUncertain) {
					t.Fatalf("the refused commit returned %v, want the named uncertain outcome", refused)
				}
				value, held := readOne(t, faults, "0:evt:1:1")
				if !held || !bytes.Equal(value, []byte("landed")) {
					t.Fatalf("the refused commit served (%q, %v), want the landed value", value, held)
				}
				if _, held := readOne(t, faults, "0:evt:1:2"); held {
					t.Fatal("the refused commit published a key of its batch")
				}
				faults.setCommitFault(nil)
				if err := faults.Commit(ctx, Batch{Owner: durable.Framework(), Puts: []Pair{{Key: "0:evt:1:3", Value: []byte("later")}}}); err != nil {
					t.Fatalf("commit after the refusal: %v", err)
				}
				reopened := engine.openReaderAt(t, root)
				if _, held := readOne(t, reopened, "0:evt:1:2"); held {
					t.Fatal("a later commit carried the refused bytes into a read")
				}
				if value, held := readOne(t, reopened, "0:evt:1:3"); !held || !bytes.Equal(value, []byte("later")) {
					t.Fatalf("the reopened view read (%q, %v), want the value committed after the refusal", value, held)
				}
			})

			t.Run("empty_value_put_survives_reopen", func(t *testing.T) {
				root := t.TempDir()
				store := engine.openAt(t, root)
				if err := store.Commit(ctx, Batch{Owner: durable.Framework(), Puts: []Pair{
					{Key: "0:evt:1:1", Value: nil},
					{Key: "0:evt:1:2", Value: []byte{}},
					{Key: "0:evt:1:3", Value: []byte("held")},
				}}); err != nil {
					t.Fatalf("commit the empty-value puts: %v", err)
				}
				reopened := engine.openReaderAt(t, root)
				for _, key := range []string{"0:evt:1:1", "0:evt:1:2"} {
					value, held := readOne(t, reopened, key)
					if !held {
						t.Fatalf("the reopened view answers no value for the empty-value put %q: a put is not a delete", key)
					}
					if len(value) != 0 {
						t.Fatalf("the reopened view read %q for the empty-value put %q, want no bytes", value, key)
					}
				}
				if err := store.Commit(ctx, Batch{Owner: durable.Framework(), Deletes: []string{"0:evt:1:1"}}); err != nil {
					t.Fatalf("commit the delete of the empty-value key: %v", err)
				}
				if _, held := readOne(t, engine.openReaderAt(t, root), "0:evt:1:1"); held {
					t.Fatal("the deleted empty-value key still reads after the delete")
				}
			})

			t.Run("barrier_commits_nothing", func(t *testing.T) {
				root := t.TempDir()
				store := engine.openAt(t, root)
				if err := store.Commit(ctx, Batch{}); err != nil {
					t.Fatalf("complete the barrier: %v", err)
				}
				if pairs, err := store.Read(ctx, Fetch{}); err != nil || len(pairs) != 0 {
					t.Fatalf("the barrier left (%d pairs, %v), want an empty store", len(pairs), err)
				}
			})
		})
	}
}

// capabilityEngine names one engine the capability check opens: the tier config it
// opens over a root.
type capabilityEngine struct {
	name string
	cfg  func(root string) StorageConfig
}

// capabilityEngines are the engines the capability check runs over: every tier the
// build opens.
func capabilityEngines() []capabilityEngine {
	return []capabilityEngine{
		{name: "journal", cfg: func(root string) StorageConfig {
			return StorageConfig{Type: StorageJournal, Root: root, WriteRights: true}
		}},
		{name: "retired_name", cfg: func(root string) StorageConfig {
			return StorageConfig{Type: StorageLocalFile, Root: root, WriteRights: true}
		}},
		{name: "memory", cfg: func(_ string) StorageConfig {
			return StorageConfig{Type: StorageMemory}
		}},
	}
}

// TestEveryEngineCommitsABatchWholeOrNamesTheCapabilityItLacks holds every opened tier to its AtomicBatch declaration.
//   - a tier declaring AtomicBatch lands every key of a three-key batch, and a durable one reads them back after a reopen
//   - a tier declaring no AtomicBatch answers ErrBatchNotAtomic and lands no key of the batch, in this view and in a reopened one
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestEveryEngineCommitsABatchWholeOrNamesTheCapabilityItLacks(t *testing.T) {
	ctx := context.Background()
	pairs := []Pair{
		{Key: "0:evt:1:1", Value: []byte("first")},
		{Key: "0:idx:alpha", Value: []byte("1:1")},
		{Key: "ref:alpha", Value: []byte("reference")},
	}
	for _, engine := range capabilityEngines() {
		t.Run(engine.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := engine.cfg(root)
			tier, err := OpenTier(ctx, cfg)
			if err != nil {
				t.Fatalf("open the %s tier: %v", engine.name, err)
			}
			committed := tier.Store.Commit(ctx, Batch{Owner: durable.Framework(), Puts: pairs})
			if tier.Capabilities.AtomicBatch != (committed == nil) {
				t.Fatalf("the %s tier declares AtomicBatch=%v and answered %v for a three-key batch, want the declaration to name what the engine did", engine.name, tier.Capabilities.AtomicBatch, committed)
			}
			if committed != nil {
				if !errors.Is(committed, ErrBatchNotAtomic) {
					t.Fatalf("the refused three-key batch answered %v, want the capability the tier lacks named", committed)
				}
				assertNoKeyHeld(t, tier.Store, pairs)
				if tier.Capabilities.Durable {
					assertNoKeyHeld(t, reopenTier(t, cfg).Store, pairs)
				}
				return
			}
			assertKeysHeld(t, tier.Store, pairs)
			if tier.Capabilities.Durable {
				assertKeysHeld(t, reopenTier(t, cfg).Store, pairs)
			}
		})
	}
}

// TestSessionCommitFailureIsAtomic refuses to expose a partial event family after an uncertain barrier.
func TestSessionCommitFailureIsAtomic(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	tier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	engine := tier.Segments.kv
	t.Cleanup(func() { _ = engine.(interface{ Close() error }).Close() })
	tier.Segments.kv = &faultStore{inner: engine, commitFault: func(batch Batch) error {
		if len(batch.Puts) == 0 {
			return engine.Commit(ctx, batch)
		}
		if err := engine.Commit(ctx, Batch{Owner: batch.Owner, Puts: batch.Puts[:3]}); err != nil {
			return err
		}
		return ErrCommitUncertain
	}}
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	body := []byte("original")
	outcome, err := CommitFact(ctx, tier, FactCommit{
		Record: SegmentRecord{PartitionID: 1, WindowTS: 1, Seq: 1, EventKey: "atomic-event", EventTime: 1, Body: []byte("event")}.WithChain(event.TypeExternalInput, addr.SessionID),
		Ref:    OriginalRef{Key: "atomic-event", Owner: addr, Format: "text/plain", RetentionPolicy: "keep", Integrity: Integrity{Digest: digestOf(body), Length: int64(len(body))}},
		Body:   body,
	})
	if outcome != FactUncertain || !errors.Is(err, ErrCommitUncertain) {
		t.Fatalf("the partial barrier answered = (%v, %v), want the named uncertain outcome", outcome, err)
	}
	if err := engine.(interface{ Close() error }).Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	stored, held, err := reopened.Segments.GetEvent(ctx, "atomic-event")
	if err != nil {
		t.Fatal(err)
	}
	if held {
		t.Fatalf("a fresh view exposed the partial event family %+v without its original and store seat", stored)
	}
}

// assertNoKeyHeld fails when a store answers a key of a batch it refused.
func assertNoKeyHeld(t *testing.T, store AtomicStore, pairs []Pair) {
	t.Helper()
	for _, pair := range pairs {
		if value, held := readOne(t, store, pair.Key); held {
			t.Fatalf("the refused batch published %q = %q, want no key of it", pair.Key, value)
		}
	}
}

// assertKeysHeld fails when a store answers anything but the bytes a commit carried.
func assertKeysHeld(t *testing.T, store AtomicStore, pairs []Pair) {
	t.Helper()
	for _, pair := range pairs {
		value, held := readOne(t, store, pair.Key)
		if !held || !bytes.Equal(value, pair.Value) {
			t.Fatalf("the committed batch read %q = (%q, %v), want the bytes it carried", pair.Key, value, held)
		}
	}
}

// reopenTier opens a second view of the same root beside the tier already open,
// which is the view a reader holds while the writer keeps committing.
func reopenTier(t *testing.T, cfg StorageConfig) *Tier {
	t.Helper()
	cfg.WriteRights = false
	tier, err := OpenTier(context.Background(), cfg)
	if err != nil {
		t.Fatalf("reopen the tier: %v", err)
	}
	return tier
}

func TestJournalCreateAndIndexRenameSyncParentDirectoryAndPropagateError(t *testing.T) {
	ctx := context.Background()
	errInjectedDirSync := errors.New("injected parent dir sync failure")

	t.Run("create_journal_log_syncs_parent_dir_and_skips_existing_or_readonly", func(t *testing.T) {
		dir := t.TempDir()
		var syncedDirs []string
		syncDirHook = func(got string) error {
			syncedDirs = append(syncedDirs, got)
			return nil
		}
		t.Cleanup(func() { syncDirHook = nil })

		log, err := openJournalLog(dir)
		if err != nil {
			t.Fatalf("openJournalLog(new): %v", err)
		}
		if len(syncedDirs) == 0 {
			t.Fatalf("expected parent dir sync calls on new journal creation, got 0")
		}
		for _, got := range syncedDirs {
			if got != dir {
				t.Fatalf("syncParentDir called with %q, want %q", got, dir)
			}
		}
		if err := log.close(); err != nil {
			t.Fatalf("close created journal log: %v", err)
		}

		syncedDirs = nil
		readonly, err := openJournalLogFace(dir, false)
		if err != nil {
			t.Fatalf("openJournalLogFace(readonly): %v", err)
		}
		if err := readonly.close(); err != nil {
			t.Fatalf("close readonly journal log: %v", err)
		}
		existing, err := openJournalLog(dir)
		if err != nil {
			t.Fatalf("openJournalLog(existing): %v", err)
		}
		if err := existing.close(); err != nil {
			t.Fatalf("close existing journal log: %v", err)
		}
		if len(syncedDirs) != 0 {
			t.Fatalf("expected 0 parent dir syncs on readonly or existing open, got %v", syncedDirs)
		}
	})

	t.Run("create_journal_log_propagates_dir_sync_error_and_recovers", func(t *testing.T) {
		dir := t.TempDir()
		syncDirHook = func(string) error { return errInjectedDirSync }
		t.Cleanup(func() { syncDirHook = nil })

		if _, err := openJournalLog(dir); !errors.Is(err, errInjectedDirSync) || !errors.Is(err, ErrJournalBarrier) {
			t.Fatalf("openJournalLog with dir sync fault = %v, want ErrJournalBarrier wrapping errInjectedDirSync", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, journalFileName)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("journal.log after failed create dir sync stat = %v, want os.ErrNotExist", statErr)
		}

		syncDirHook = nil
		recovered, err := openJournalLog(dir)
		if err != nil {
			t.Fatalf("openJournalLog after clearing dir sync fault: %v", err)
		}
		if err := recovered.close(); err != nil {
			t.Fatalf("close recovered journal log: %v", err)
		}
	})

	t.Run("tier_commit_propagates_create_dir_sync_error", func(t *testing.T) {
		root := t.TempDir()
		tier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
		if err != nil {
			t.Fatalf("OpenTier: %v", err)
		}
		defer tier.Close()

		syncDirHook = func(string) error { return errInjectedDirSync }
		t.Cleanup(func() { syncDirHook = nil })

		err = tier.Store.Commit(ctx, Batch{
			Owner: durable.Framework(),
			Puts:  []Pair{{Key: "fw:create", Value: []byte("v")}},
		})
		if !errors.Is(err, errInjectedDirSync) || !errors.Is(err, ErrJournalBarrier) {
			t.Fatalf("initial Commit with dir sync fault = %v, want ErrJournalBarrier wrapping errInjectedDirSync", err)
		}
	})

	t.Run("append_session_history_syncs_parent_dir_only_on_create_and_propagates_error", func(t *testing.T) {
		dir := t.TempDir()
		historyPath := filepath.Join(dir, sessionHistoryFileName)

		syncDirHook = func(string) error { return errInjectedDirSync }
		t.Cleanup(func() { syncDirHook = nil })

		if err := appendSessionHistoryFile(historyPath, []byte("frame-1")); !errors.Is(err, errInjectedDirSync) || !errors.Is(err, ErrJournalBarrier) {
			t.Fatalf("appendSessionHistoryFile(create) with fault = %v, want ErrJournalBarrier wrapping errInjectedDirSync", err)
		}

		var synced []string
		syncDirHook = func(got string) error {
			synced = append(synced, got)
			return nil
		}
		if err := appendSessionHistoryFile(historyPath, []byte("frame-1")); err != nil {
			t.Fatalf("appendSessionHistoryFile(create): %v", err)
		}
		if len(synced) != 1 || synced[0] != dir {
			t.Fatalf("appendSessionHistoryFile(create) dir syncs = %v, want [%q]", synced, dir)
		}

		synced = nil
		if err := appendSessionHistoryFile(historyPath, []byte("frame-2")); err != nil {
			t.Fatalf("appendSessionHistoryFile(existing): %v", err)
		}
		if len(synced) != 0 {
			t.Fatalf("appendSessionHistoryFile(existing) dir syncs = %v, want none", synced)
		}
	})

	t.Run("index_grow_and_replace_lines_renames_sync_parent_dir_and_propagate_errors", func(t *testing.T) {
		for _, failOnRenameSync := range []int{1, 2} {
			root := t.TempDir()
			tier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
			if err != nil {
				t.Fatalf("OpenTier: %v", err)
			}
			baseKey := "0:base"
			baseVal := []byte("base-value")
			if err := tier.Store.Commit(ctx, Batch{
				Owner: durable.Framework(),
				Puts:  []Pair{{Key: baseKey, Value: baseVal}},
			}); err != nil {
				t.Fatalf("commit base key: %v", err)
			}

			var syncCalls int
			syncDirHook = func(string) error {
				syncCalls++
				if syncCalls == failOnRenameSync {
					return errInjectedDirSync
				}
				return nil
			}
			longKey := "0:" + string(bytes.Repeat([]byte("k"), journalSlotStride))
			longVal := []byte("wide-value")
			err = tier.Store.Commit(ctx, Batch{
				Owner: durable.Framework(),
				Puts:  []Pair{{Key: longKey, Value: longVal}},
			})
			syncDirHook = nil
			if !errors.Is(err, ErrCommitUncertain) || !errors.Is(err, ErrJournalBarrier) || !errors.Is(err, errInjectedDirSync) {
				t.Fatalf("grow failOn=%d Commit = %v, want ErrCommitUncertain + ErrJournalBarrier + errInjectedDirSync", failOnRenameSync, err)
			}
			if syncCalls < failOnRenameSync {
				t.Fatalf("grow failOn=%d syncCalls = %d, want at least %d", failOnRenameSync, syncCalls, failOnRenameSync)
			}

			if err := tier.Store.Commit(ctx, Batch{
				Owner: durable.Framework(),
				Puts:  []Pair{{Key: "0:after", Value: []byte("after-value")}},
			}); err != nil {
				t.Fatalf("grow failOn=%d recovery Commit = %v", failOnRenameSync, err)
			}
			if err := tier.Close(); err != nil {
				t.Fatalf("grow failOn=%d Close = %v", failOnRenameSync, err)
			}

			reopened, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root})
			if err != nil {
				t.Fatalf("grow failOn=%d reopen = %v", failOnRenameSync, err)
			}
			for _, want := range []Pair{
				{Key: baseKey, Value: baseVal},
				{Key: longKey, Value: longVal},
				{Key: "0:after", Value: []byte("after-value")},
			} {
				got, held := readOne(t, reopened.Store, want.Key)
				if !held || !bytes.Equal(got, want.Value) {
					t.Fatalf("grow failOn=%d Read(%q) = (%q, %v), want %q", failOnRenameSync, want.Key, got, held, want.Value)
				}
			}
			if err := reopened.Close(); err != nil {
				t.Fatalf("grow failOn=%d close reopened = %v", failOnRenameSync, err)
			}
		}
	})
}
