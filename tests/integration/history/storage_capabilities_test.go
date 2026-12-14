package history

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// TestStorageCapabilities proves the commit barrier contract on every storage tier.
//
// - the memory tier keeps the business contract and declares no recovery
// - the durable tier reads back byte for byte across an independent reopen
// - damaged record content refuses the open
// - a failed barrier reports no durable success and publishes no part of the record
//
// 契约: docs/wiki/memory/memory-architecture.md#file-segment-store
func TestStorageCapabilities(t *testing.T) {
	ctx := context.Background()
	original := []byte("第一行：中文与 English 混排\nsecond line\n\n末行不换行")
	binaryBody := []byte{0x00, 0xff, 0x10, '\n', 'x'}
	eventBody := []byte("{\"key\":\"e3a1\",\"text\":\"混排 ✓\"}\n")
	eventBodyOther := []byte("{\"key\":\"e5b2\",\"text\":\"另一个事件\"}\n")
	refA := ledger.OriginalRef{Key: "0a01", Owner: event.Address{AgentID: "writer-a", SessionID: "s1"}, Format: "text/plain", RetentionPolicy: "keep"}
	refB := ledger.OriginalRef{Key: "0a02", Owner: event.Address{AgentID: "writer-b", SessionID: "s2"}, Format: "application/octet-stream", RetentionPolicy: "keep"}

	t.Run("memory tier keeps the commit contract and claims no recovery", func(t *testing.T) {
		tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageMemory})
		if err != nil {
			t.Fatalf("OpenTier(memory): %v", err)
		}
		if tier.Capabilities.Tier != ledger.StorageMemory || tier.Capabilities.Durable || !tier.Capabilities.AtomicBatch {
			t.Fatalf("Capabilities = %+v, want the memory tier declaring itself non-durable and able to commit a batch whole", tier.Capabilities)
		}
		if err := tier.Originals.Put(ctx, refA, original); err != nil {
			t.Fatalf("Put(%s): %v", refA.Key, err)
		}
		if err := tier.Originals.Put(ctx, refB, binaryBody); err != nil {
			t.Fatalf("Put(%s): %v", refB.Key, err)
		}
		recalled := tier.Originals.Get(ctx, refA.Key)
		if recalled.Outcome != ledger.RecallFound {
			t.Fatalf("Get(%s) = outcome %v, want found", refA.Key, recalled.Outcome)
		}
		assertSameBytes(t, "Get(0a01)", recalled.Body, original)
		counter, ok := tier.Originals.(interface{ BlobCount() int })
		if !ok {
			t.Fatalf("tier.Originals does not report its blob count")
		}
		if n := counter.BlobCount(); n != 2 {
			t.Fatalf("BlobCount() = %d, want 2 stored blobs for two distinct contents", n)
		}
		missing := tier.Originals.Get(ctx, "0b03")
		if missing.Outcome != ledger.RecallMissing {
			t.Fatalf("Get(0b03) = outcome %v, want named missing", missing.Outcome)
		}
		segment, err := tier.Originals.ReadSegment(ctx, refA.Key, 1, 1)
		if err != nil || !bytes.Equal(segment, []byte("第一行：中文与 English 混排\n")) {
			t.Fatalf("ReadSegment(%s, 1, 1) = %q, %v, want the whole first line", refA.Key, segment, err)
		}
		rec := ledger.SegmentRecord{PartitionID: 3, WindowTS: 300, Seq: 1, EventKey: "e3a1", EventTime: 42, Body: eventBody}
		if err := tier.Segments.StoreEvent(ctx, rec); err != nil {
			t.Fatalf("StoreEvent(e3a1): %v", err)
		}
		stored, held, err := tier.Segments.GetEvent(ctx, "e3a1")
		if err != nil || !held {
			t.Fatalf("GetEvent(e3a1) = held %v, %v, want the committed event", held, err)
		}
		assertSameBytes(t, "GetEvent(e3a1).Body", stored.Body, eventBody)
		if stored.PartitionID != 3 || stored.WindowTS != 300 || stored.Seq != 1 {
			t.Fatalf("GetEvent(e3a1) index = partition %d window %d seq %d, want 3/300/1", stored.PartitionID, stored.WindowTS, stored.Seq)
		}
		if n := tier.Segments.EventCount(); n != 1 {
			t.Fatalf("EventCount() = %d, want 1 published event", n)
		}
		if err := tier.Segments.StoreEvent(ctx, rec); err != nil {
			t.Fatalf("StoreEvent(e3a1) repeated: %v", err)
		}
		if n := tier.Segments.EventCount(); n != 1 {
			t.Fatalf("EventCount() = %d after a repeated commit, want 1 fact", n)
		}
		conflicting := rec
		conflicting.Body = eventBodyOther
		if err := tier.Segments.StoreEvent(ctx, conflicting); !errors.Is(err, ledger.ErrContentConflict) {
			t.Fatalf("StoreEvent(e3a1) with other bytes = %v, want %v", err, ledger.ErrContentConflict)
		}
		other := ledger.SegmentRecord{PartitionID: 5, WindowTS: 500, Seq: 2, EventKey: "e5b2", EventTime: 43, Body: eventBodyOther}
		if err := tier.Segments.StoreEvent(ctx, other); err != nil {
			t.Fatalf("StoreEvent(e5b2): %v", err)
		}
		if n := tier.Segments.EventCount(); n != 2 {
			t.Fatalf("EventCount() = %d, want 2 published events", n)
		}
	})

	t.Run("durable tier reads back byte for byte across an independent reopen", func(t *testing.T) {
		root := t.TempDir()
		cfg := ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}
		first, err := ledger.OpenTier(ctx, cfg)
		if err != nil {
			t.Fatalf("OpenTier(journal): %v", err)
		}
		if first.Capabilities.Tier != ledger.StorageJournal || !first.Capabilities.Durable || !first.Capabilities.AtomicBatch {
			t.Fatalf("Capabilities = %+v, want the journal tier declaring itself durable and able to commit a batch whole", first.Capabilities)
		}
		if err := first.Originals.Put(ctx, refA, original); err != nil {
			t.Fatalf("Put(%s): %v", refA.Key, err)
		}
		if err := first.Originals.Put(ctx, refB, binaryBody); err != nil {
			t.Fatalf("Put(%s): %v", refB.Key, err)
		}
		records := []ledger.SegmentRecord{
			{PartitionID: 3, WindowTS: 300, Seq: 1, EventKey: "e3a1", EventTime: 42, Body: eventBody},
			{PartitionID: 5, WindowTS: 500, Seq: 2, EventKey: "e5b2", EventTime: 43, Body: eventBodyOther},
		}
		for _, rec := range records {
			if err := first.Segments.StoreEvent(ctx, rec); err != nil {
				t.Fatalf("StoreEvent(%s): %v", rec.EventKey, err)
			}
		}
		if err := first.Close(); err != nil {
			t.Fatalf("close the tier this view wrote through: %v", err)
		}
		second, err := ledger.OpenTier(ctx, cfg)
		if err != nil {
			t.Fatalf("reopen OpenTier(journal): %v", err)
		}
		for _, want := range []struct {
			ref  ledger.OriginalRef
			body []byte
		}{{refA, original}, {refB, binaryBody}} {
			recalled := second.Originals.Get(ctx, want.ref.Key)
			if recalled.Outcome != ledger.RecallFound {
				t.Fatalf("reopened Get(%s) = outcome %v, want found", want.ref.Key, recalled.Outcome)
			}
			assertSameBytes(t, "reopened Get("+string(want.ref.Key)+")", recalled.Body, want.body)
		}
		segment, err := second.Originals.ReadSegment(ctx, refA.Key, 2, 1)
		if err != nil || !bytes.Equal(segment, []byte("second line\n")) {
			t.Fatalf("reopened ReadSegment(%s, 2, 1) = %q, %v, want the second line", refA.Key, segment, err)
		}
		scoped, ok := second.Originals.(ledger.ScopedOriginalStore)
		if !ok {
			t.Fatalf("reopened originals %T cannot evaluate reads inside a scope", second.Originals)
		}
		reader, err := ledger.NewScopedReader(scoped, refA.ReadScope())
		if err != nil {
			t.Fatalf("NewScopedReader(refA scope): %v", err)
		}
		if recalled := reader.Get(ctx, refA.Key); recalled.Outcome != ledger.RecallFound {
			t.Fatalf("reopened scoped Get(%s) = outcome %v, want found inside its own scope", refA.Key, recalled.Outcome)
		}
		stranger := ledger.ReadScope{Owner: event.Address{AgentID: "writer-c", SessionID: "s3"}, Format: refA.Format, RetentionPolicy: refA.RetentionPolicy}
		strangerReader, err := ledger.NewScopedReader(scoped, stranger)
		if err != nil {
			t.Fatalf("NewScopedReader(stranger scope): %v", err)
		}
		if recalled := strangerReader.Get(ctx, refA.Key); recalled.Outcome != ledger.RecallMissing {
			t.Fatalf("reopened scoped Get(%s) = outcome %v, want missing for a foreign scope", refA.Key, recalled.Outcome)
		}
		for _, want := range records {
			stored, held, err := second.Segments.GetEvent(ctx, want.EventKey)
			if err != nil || !held {
				t.Fatalf("reopened GetEvent(%s) = held %v, %v, want the committed event", want.EventKey, held, err)
			}
			assertSameBytes(t, "reopened GetEvent("+string(want.EventKey)+").Body", stored.Body, want.Body)
			if stored.PartitionID != want.PartitionID || stored.WindowTS != want.WindowTS || stored.Seq != want.Seq {
				t.Fatalf("reopened GetEvent(%s) index = partition %d window %d seq %d, want %d/%d/%d", want.EventKey, stored.PartitionID, stored.WindowTS, stored.Seq, want.PartitionID, want.WindowTS, want.Seq)
			}
		}
		if n := second.Segments.EventCount(); n != 2 {
			t.Fatalf("reopened EventCount() = %d, want 2 committed events", n)
		}
	})

	t.Run("the durable tier keeps identical content independent per event key", func(t *testing.T) {
		root := t.TempDir()
		cfg := ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}
		tier, err := ledger.OpenTier(ctx, cfg)
		if err != nil {
			t.Fatalf("OpenTier(journal): %v", err)
		}
		first := ledger.OriginalRef{Key: "same-content-a", Owner: refA.Owner, Format: "text", RetentionPolicy: "keep"}
		second := ledger.OriginalRef{Key: "same-content-b", Owner: refA.Owner, Format: "text", RetentionPolicy: "keep"}
		for _, ref := range []ledger.OriginalRef{first, second} {
			if err := tier.Originals.Put(ctx, ref, original); err != nil {
				t.Fatalf("Put(%s): %v", ref.Key, err)
			}
		}
		if err := tier.Close(); err != nil {
			t.Fatalf("close the tier this view wrote through: %v", err)
		}
		reopened, err := ledger.OpenTier(ctx, cfg)
		if err != nil {
			t.Fatalf("reopen the independent originals: %v", err)
		}
		counter := reopened.Originals.(interface{ BlobCount() int })
		if got := counter.BlobCount(); got != 2 {
			t.Fatalf("BlobCount() after reopen = %d, want 2 independent bodies", got)
		}
		for _, ref := range []ledger.OriginalRef{first, second} {
			if got := reopened.Originals.Get(ctx, ref.Key); got.Outcome != ledger.RecallFound || !bytes.Equal(got.Body, original) {
				t.Fatalf("Get(%s) after reopen = %+v, want the committed bytes", ref.Key, got)
			}
		}
	})

	t.Run("the durable tier reopens an empty original body", func(t *testing.T) {
		root := t.TempDir()
		cfg := ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}
		tier, err := ledger.OpenTier(ctx, cfg)
		if err != nil {
			t.Fatalf("OpenTier(journal): %v", err)
		}
		ref := ledger.OriginalRef{Key: "empty-original", Owner: refA.Owner, Format: "text", RetentionPolicy: "keep"}
		if err := tier.Originals.Put(ctx, ref, []byte{}); err != nil {
			t.Fatalf("commit the empty original: %v", err)
		}
		if err := tier.Close(); err != nil {
			t.Fatalf("close the tier this view wrote through: %v", err)
		}
		reopened, err := ledger.OpenTier(ctx, cfg)
		if err != nil {
			t.Fatalf("reopen the empty original: %v", err)
		}
		got := reopened.Originals.Get(ctx, ref.Key)
		if got.Outcome != ledger.RecallFound || got.Err != nil || len(got.Body) != 0 {
			t.Fatalf("the empty original after reopen = %+v, want found with zero bytes", got)
		}
	})

	t.Run("durable tier open refuses a damaged record", func(t *testing.T) {
		root := t.TempDir()
		cfg := ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}
		tier, err := ledger.OpenTier(ctx, cfg)
		if err != nil {
			t.Fatalf("OpenTier(journal): %v", err)
		}
		if err := tier.Originals.Put(ctx, refA, original); err != nil {
			t.Fatalf("Put(%s): %v", refA.Key, err)
		}
		rec := ledger.SegmentRecord{PartitionID: 3, WindowTS: 300, Seq: 1, EventKey: "e3a1", EventTime: 42, Body: eventBody}
		if err := tier.Segments.StoreEvent(ctx, rec); err != nil {
			t.Fatalf("StoreEvent(e3a1): %v", err)
		}
		if err := tier.Close(); err != nil {
			t.Fatalf("close the tier this view wrote through: %v", err)
		}
		corruptLastRecord(t, root)
		reopened, err := ledger.OpenTier(ctx, cfg)
		if err == nil {
			err = reopened.Segments.Load(ctx)
			if err == nil {
				_, _, err = reopened.Segments.GetEvent(ctx, rec.EventKey)
			}
			_ = reopened.Close()
		}
		if !errors.Is(err, ledger.ErrJournalCorrupt) {
			t.Fatalf("reopen over a damaged record = %v, want %v", err, ledger.ErrJournalCorrupt)
		}
	})

	t.Run("a failed barrier reports no durable success and publishes no part", func(t *testing.T) {
		root := t.TempDir()
		cfg := ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}
		engine, err := ledger.OpenAtomicStore(ctx, cfg)
		if err != nil {
			t.Fatalf("open the journal engine: %v", err)
		}
		faults := &failingCommitStore{inner: engine}
		tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, Engine: faults})
		if err != nil {
			t.Fatalf("OpenTier(journal): %v", err)
		}
		committed := ledger.SegmentRecord{PartitionID: 7, WindowTS: 700, Seq: 1, EventKey: "c0ffee", EventTime: 11, Body: eventBody}
		if err := tier.Segments.StoreEvent(ctx, committed); err != nil {
			t.Fatalf("StoreEvent(c0ffee): %v", err)
		}
		faults.fail = true
		rejected := ledger.SegmentRecord{PartitionID: 7, WindowTS: 700, Seq: 2, EventKey: "badbad", EventTime: 12, Body: eventBodyOther}
		err = tier.Segments.StoreEvent(ctx, rejected)
		if err == nil {
			t.Fatalf("StoreEvent(badbad) behind a refused barrier reported durable success")
		}
		if !errors.Is(err, ledger.ErrSegmentBarrier) {
			t.Fatalf("StoreEvent(badbad) = %v, want %v", err, ledger.ErrSegmentBarrier)
		}
		if !errors.Is(err, errInjectedCommit) {
			t.Fatalf("StoreEvent(badbad) = %v, want the commit failure kept as its cause", err)
		}
		if n := tier.Segments.EventCount(); n != 1 {
			t.Fatalf("EventCount() = %d after a failed barrier, want 1", n)
		}
		if _, held, err := tier.Segments.GetEvent(ctx, rejected.EventKey); err != nil || held {
			t.Fatalf("GetEvent(badbad) = held %v, %v, want nothing published", held, err)
		}
		faults.fail = false
		after := ledger.SegmentRecord{PartitionID: 9, WindowTS: 900, Seq: 1, EventKey: "feed01", EventTime: 13, Body: eventBody}
		if err := tier.Segments.StoreEvent(ctx, after); err != nil {
			t.Fatalf("StoreEvent(feed01): %v", err)
		}
		reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
		if err != nil {
			t.Fatalf("reopen OpenTier(journal): %v", err)
		}
		if n := reopened.Segments.EventCount(); n != 2 {
			t.Fatalf("reopened EventCount() = %d, want the 2 successful commits and none of the rejected one", n)
		}
		for _, want := range []ledger.SegmentRecord{committed, after} {
			stored, held, err := reopened.Segments.GetEvent(ctx, want.EventKey)
			if err != nil || !held {
				t.Fatalf("reopened GetEvent(%s) = held %v, %v, want the committed event", want.EventKey, held, err)
			}
			assertSameBytes(t, "reopened GetEvent("+string(want.EventKey)+").Body", stored.Body, want.Body)
		}
		if _, held, err := reopened.Segments.GetEvent(ctx, rejected.EventKey); err != nil || held {
			t.Fatalf("reopened GetEvent(badbad) = held %v, %v, want the rejected record absent", held, err)
		}
	})

	t.Run("all registered persistent backends declare durable atomic batch and pass multi-key commit", func(t *testing.T) {
		for _, st := range []ledger.StorageType{ledger.StorageLocalFile, ledger.StorageJournal} {
			root := t.TempDir()
			cfg := ledger.StorageConfig{Type: st, Root: root, WriteRights: true}
			tier, err := ledger.OpenTier(ctx, cfg)
			if err != nil {
				t.Fatalf("OpenTier(%q): %v", st, err)
			}
			if tier.Capabilities.Tier != st || !tier.Capabilities.Durable || !tier.Capabilities.AtomicBatch {
				tier.Close()
				t.Fatalf("Capabilities(%q) = %+v, want Durable=true AtomicBatch=true", st, tier.Capabilities)
			}
			initialBatch := ledger.Batch{
				Owner: durable.Framework(),
				Puts: []ledger.Pair{
					{Key: fmt.Sprintf("%s:batch-1", st), Value: []byte("v1")},
					{Key: fmt.Sprintf("%s:batch-2", st), Value: []byte("v2")},
					{Key: fmt.Sprintf("%s:batch-3", st), Value: []byte("v3")},
				},
			}
			if err := tier.Store.Commit(ctx, initialBatch); err != nil {
				tier.Close()
				t.Fatalf("Commit initial multi-key batch(%q): %v", st, err)
			}
			mixedBatch := ledger.Batch{
				Owner: durable.Framework(),
				Puts: []ledger.Pair{
					{Key: fmt.Sprintf("%s:batch-2", st), Value: []byte("v2-updated")},
					{Key: fmt.Sprintf("%s:batch-4", st), Value: []byte("v4")},
				},
				Deletes: []string{fmt.Sprintf("%s:batch-1", st)},
			}
			if err := tier.Store.Commit(ctx, mixedBatch); err != nil {
				tier.Close()
				t.Fatalf("Commit mixed multi-key batch(%q): %v", st, err)
			}
			if err := tier.Close(); err != nil {
				t.Fatalf("Close(%q): %v", st, err)
			}

			reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: st, Root: root})
			if err != nil {
				t.Fatalf("reopen OpenTier(%q): %v", st, err)
			}
			if pairs, err := reopened.Store.Read(ctx, ledger.Fetch{Key: fmt.Sprintf("%s:batch-1", st)}); err != nil || len(pairs) != 0 {
				reopened.Close()
				t.Fatalf("Read deleted key(%q) = (%+v, %v), want absent", st, pairs, err)
			}
			for _, want := range []ledger.Pair{
				{Key: fmt.Sprintf("%s:batch-2", st), Value: []byte("v2-updated")},
				{Key: fmt.Sprintf("%s:batch-3", st), Value: []byte("v3")},
				{Key: fmt.Sprintf("%s:batch-4", st), Value: []byte("v4")},
			} {
				got, err := reopened.Store.Read(ctx, ledger.Fetch{Key: want.Key})
				if err != nil || len(got) != 1 || !bytes.Equal(got[0].Value, want.Value) {
					reopened.Close()
					t.Fatalf("Read(%q, %q) = (%+v, %v), want %q", st, want.Key, got, err, want.Value)
				}
			}
			if err := reopened.Close(); err != nil {
				t.Fatalf("Close reopened(%q): %v", st, err)
			}

			engine, err := ledger.OpenAtomicStore(ctx, ledger.StorageConfig{Type: st, Root: root, WriteRights: true})
			if err != nil {
				t.Fatalf("OpenAtomicStore(%q): %v", st, err)
			}
			faults := &failingCommitStore{inner: engine, fail: true}
			guarded, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: st, Root: root, Engine: faults})
			if err != nil {
				t.Fatalf("OpenTier guarded(%q): %v", st, err)
			}
			abortedBatch := ledger.Batch{
				Owner: durable.Framework(),
				Puts: []ledger.Pair{
					{Key: fmt.Sprintf("%s:abort-a", st), Value: []byte("partial-a")},
					{Key: fmt.Sprintf("%s:abort-b", st), Value: []byte("partial-b")},
				},
			}
			if err := guarded.Store.Commit(ctx, abortedBatch); !errors.Is(err, errInjectedCommit) {
				guarded.Close()
				t.Fatalf("aborted Commit(%q) = %v, want %v", st, err, errInjectedCommit)
			}
			faults.fail = false
			if err := guarded.Close(); err != nil {
				t.Fatalf("Close guarded(%q): %v", st, err)
			}
			if closer, ok := engine.(interface{ Close() error }); ok {
				if err := closer.Close(); err != nil {
					t.Fatalf("Close engine(%q): %v", st, err)
				}
			}
			afterAbort, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: st, Root: root, WriteRights: true})
			if err != nil {
				t.Fatalf("reopen after abort(%q): %v", st, err)
			}
			for _, pair := range abortedBatch.Puts {
				if got, err := afterAbort.Store.Read(ctx, ledger.Fetch{Key: pair.Key}); err != nil || len(got) != 0 {
					afterAbort.Close()
					t.Fatalf("aborted key %q(%q) leaked = (%+v, %v)", pair.Key, st, got, err)
				}
			}
			if err := afterAbort.Close(); err != nil {
				t.Fatalf("Close afterAbort(%q): %v", st, err)
			}
		}
	})

	t.Run("all registered persistent backends persist session WAL switch and reopen cleanly", func(t *testing.T) {
		for _, st := range []ledger.StorageType{ledger.StorageLocalFile, ledger.StorageJournal} {
			root := t.TempDir()
			tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: st, Root: root, WriteRights: true})
			if err != nil {
				t.Fatalf("OpenTier(%q): %v", st, err)
			}
			addr := event.Address{AgentID: "agent-cap", SessionID: event.SessionID(fmt.Sprintf("session-%s", st))}
			const partition = 1
			commitFact := func(id event.EventID, typ string, seq int64, payload []byte) {
				body := []byte(fmt.Sprintf(`{"key":%q,"message":{"content":%q}}`, id, string(payload)))
				outcome, err := ledger.CommitFact(ctx, tier, ledger.FactCommit{
					Record: ledger.SegmentRecord{
						PartitionID: partition,
						WindowTS:    seq,
						Seq:         seq,
						EventKey:    id,
						EventTime:   seq,
						Body:        body,
					}.WithChain(typ, addr.SessionID),
					Ref: ledger.OriginalRef{
						Key:             id,
						Owner:           addr,
						Format:          "text/plain",
						RetentionPolicy: "keep",
					},
					Body: payload,
				})
				if err != nil || outcome != ledger.FactCommitted {
					tier.Close()
					t.Fatalf("CommitFact(%q, %q) = (%v, %v), want FactCommitted", st, id, outcome, err)
				}
			}
			commitFact("cap-ev-1", event.TypeExternalInput, 1, []byte("first-fact"))
			offset := event.CheckpointOffset{partition: 1}
			slices := []event.CheckpointSlice{{Name: "session", Payload: []byte(`{"ok":true}`)}}
			cp, err := event.CheckpointFor(offset, slices)
			if err != nil {
				tier.Close()
				t.Fatalf("CheckpointFor(%q): %v", st, err)
			}
			cpPayload, err := event.CheckpointPayloadOf(cp)
			if err != nil {
				tier.Close()
				t.Fatalf("CheckpointPayloadOf(%q): %v", st, err)
			}
			cpKey, err := event.CheckpointSessionKey(addr, offset, slices)
			if err != nil {
				tier.Close()
				t.Fatalf("CheckpointSessionKey(%q): %v", st, err)
			}
			commitFact(event.EventID(cpKey), event.TypeCheckpoint, 2, cpPayload)

			marks, err := ledger.StatSessionWatermarks(tier)
			if err != nil {
				tier.Close()
				t.Fatalf("StatSessionWatermarks(%q): %v", st, err)
			}
			rangeMarks, ok := marks[ledger.SessionRangeKey(addr)]
			if !ok || rangeMarks[0] <= 0 || rangeMarks[1] <= 0 {
				tier.Close()
				t.Fatalf("StatSessionWatermarks(%q) = %+v, want positive journal and history sizes after WAL switch", st, marks)
			}
			if err := tier.Close(); err != nil {
				t.Fatalf("Close(%q): %v", st, err)
			}

			reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: st, Root: root})
			if err != nil {
				t.Fatalf("reopen OpenTier(%q): %v", st, err)
			}
			for _, id := range []event.EventID{"cap-ev-1", event.EventID(cpKey)} {
				if _, held, err := reopened.Segments.GetEventInPartition(ctx, id, partition); err != nil || !held {
					reopened.Close()
					t.Fatalf("reopened GetEventInPartition(%q, %q) = (held=%t, %v), want true", st, id, held, err)
				}
			}
			if got := reopened.Originals.Get(ctx, "cap-ev-1"); got.Outcome != ledger.RecallFound || !bytes.Equal(got.Body, []byte("first-fact")) {
				reopened.Close()
				t.Fatalf("reopened Originals.Get(%q, cap-ev-1) = %+v, want first-fact", st, got)
			}
			if err := reopened.Close(); err != nil {
				t.Fatalf("Close reopened(%q): %v", st, err)
			}
		}
	})

	t.Run("removed single-key CLI backends are refused at open with ErrUnknownTier", func(t *testing.T) {
		for _, st := range []ledger.StorageType{ledger.StorageType("file"), ledger.StorageType("rustviking")} {
			if _, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: st, Root: t.TempDir()}); !errors.Is(err, ledger.ErrUnknownTier) {
				t.Fatalf("OpenTier(%q) = %v, want ErrUnknownTier", st, err)
			}
			if _, err := ledger.OpenAtomicStore(ctx, ledger.StorageConfig{Type: st, Root: t.TempDir()}); !errors.Is(err, ledger.ErrUnknownTier) {
				t.Fatalf("OpenAtomicStore(%q) = %v, want ErrUnknownTier", st, err)
			}
		}
	})
}

// assertSameBytes fails the test when the bytes a read returned differ from the
// bytes the commit carried.
func assertSameBytes(t *testing.T, what string, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Fatalf("%s = %q, want the committed bytes %q", what, got, want)
	}
}

// corruptLastRecord flips one byte inside the payload of the last frame the
// durable tier holds, so the frame is fully present and fails its checksum
// instead of looking like the torn tail a stopped writer leaves.
//
// The frame is the event family's: StoreEvent commits through the framework
// range, so the root files that family in framework/framework.log rather than in
// a root-level kv directory.
func corruptLastRecord(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "framework", "framework.log")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the record file %s: %v", path, err)
	}
	if len(content) == 0 {
		t.Fatalf("the record file %s holds no frame to damage", path)
	}
	content[len(content)-1] ^= 0x01
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("damage the record file %s: %v", path, err)
	}
}

// errInjectedCommit is the failure the decorator below hands the committing
// store, so a check can fail exactly the commit it names without naming a file.
var errInjectedCommit = errors.New("history: injected commit failure")

// failingCommitStore is a port decorator over the one atomic store seam: while
// fail is set every commit is refused before the wrapped store sees it, so the
// failure runs over the tier the same way whatever engine is behind it.
type failingCommitStore struct {
	inner ledger.AtomicStore
	fail  bool
}

// Read passes the read through to the wrapped store.
func (s *failingCommitStore) Read(ctx context.Context, fetch ledger.Fetch) ([]ledger.Pair, error) {
	return s.inner.Read(ctx, fetch)
}

// Keys enumerates the wrapped store's keys.
func (s *failingCommitStore) Keys(ctx context.Context, prefix string) ([]string, error) {
	return s.inner.Keys(ctx, prefix)
}

// Namespaces enumerates the wrapped store's namespaces.
func (s *failingCommitStore) Namespaces(ctx context.Context) ([]string, error) {
	return s.inner.Namespaces(ctx)
}

// Commit refuses the batch while the failure is armed, and commits it otherwise.
func (s *failingCommitStore) Commit(ctx context.Context, batch ledger.Batch) error {
	if s.fail {
		return errInjectedCommit
	}
	return s.inner.Commit(ctx, batch)
}
