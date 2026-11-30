// The read path of one journal view over its archive: a key the hot index does not
// state is located through the archive manifest, its segment index and its segment
// bytes, and the three failures of that read stay named.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// archivedViewFixture builds one hot root with the given sealed intervals, moves the
// oldest of them into a fresh archive root, shrinks the hot files to the intervals
// that remain, and answers the hot directory, the archive root, the intervals that
// left and the intervals the hot root keeps.
func archivedViewFixture(t *testing.T, seals, moved int) (string, string, []journalSealedSegment, []journalSealedSegment) {
	t.Helper()
	hotDir, segments := hotShrinkFixture(t, seals)
	if moved < 1 || moved >= len(segments) {
		t.Fatalf("the check moves %d of %d interval(s), want at least one on both sides of the move", moved, len(segments))
	}
	leaving, retained := segments[:moved], segments[moved:]
	archiveRoot := t.TempDir()
	window := hotWindowAfterMoveForTest(t, hotDir, leaving, retained)
	manifest, err := moveSealedSegmentsToArchive(hotDir, archiveRoot, leaving, window)
	if err != nil {
		t.Fatalf("move the sealed intervals into the archive: %v", err)
	}
	if err := shrinkHotIndexAfterArchive(hotDir, manifest); err != nil {
		t.Fatalf("shrink the hot files after the move: %v", err)
	}
	return hotDir, archiveRoot, leaving, retained
}

// archivedKeysForTest answers the keys the given intervals carry.
func archivedKeysForTest(segments []journalSealedSegment) []string {
	keys := make([]string, 0, len(segments)*3)
	for _, segment := range segments {
		keys = append(keys, hotSegmentKeysForTest(int(segment.id))...)
	}
	return keys
}

// TestIdentityReadCrossesHotAndArchive pins one read face over moved and hot intervals.
//   - An archived key reads back the bytes its commit wrote.
//   - A retained hot key reads back the same bytes in the same view.
//   - The key listing states both tiers instead of only one.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestIdentityReadCrossesHotAndArchive(t *testing.T) {
	ctx := context.Background()
	hotDir, archiveRoot, leaving, retained := archivedViewFixture(t, 3, 2)
	kv, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
	if err != nil {
		t.Fatalf("open the journal view beside the archive: %v", err)
	}
	t.Cleanup(func() { kv.Close() })
	for _, key := range archivedKeysForTest(leaving) {
		pairs, err := kv.Read(ctx, Fetch{Key: key})
		if err != nil {
			t.Fatalf("read the archived key %q: %v", key, err)
		}
		if len(pairs) != 1 || !bytes.Equal(pairs[0].Value, hotValueForTest(key)) {
			t.Fatalf("the archived read of %q = %+v, want the bytes the commit wrote", key, pairs)
		}
	}
	hotKeys := append(archivedKeysForTest(retained), "open-a", "open-b")
	for _, key := range hotKeys {
		pairs, err := kv.Read(ctx, Fetch{Key: key})
		if err != nil {
			t.Fatalf("read the hot key %q beside the archive: %v", key, err)
		}
		if len(pairs) != 1 || !bytes.Equal(pairs[0].Value, hotValueForTest(key)) {
			t.Fatalf("the hot read of %q = %+v, want the bytes the commit wrote", key, pairs)
		}
	}
	held, err := kv.Keys(ctx, "")
	if err != nil {
		t.Fatalf("read the keys of the shrunk view: %v", err)
	}
	if want := append(archivedKeysForTest(leaving), hotKeys...); !equalStringSets(held, want) {
		t.Fatalf("the key listing states %v, want the %v both tiers carry", held, want)
	}
}

// TestArchivedRootWithoutDeclarationDoesNotServeArchivedKeys pins the unsupported rollback form.
//   - an archived root opened without an archive declaration still serves retained hot keys
//   - archived keys are not served or reported as a supported zero-migration rollback
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchivedRootWithoutDeclarationDoesNotServeArchivedKeys(t *testing.T) {
	ctx := context.Background()
	hotDir, _, leaving, retained := archivedViewFixture(t, 2, 1)
	view, err := openJournalView(hotDir, true)
	if err != nil {
		t.Fatalf("open the archived root without an archive declaration: %v", err)
	}
	t.Cleanup(func() { view.Close() })
	for _, key := range archivedKeysForTest(leaving) {
		pairs, err := view.Read(ctx, Fetch{Key: key})
		if err != nil || len(pairs) != 0 {
			t.Fatalf("the undeclared archive read of %q = (%+v, %v), want no held value", key, pairs, err)
		}
	}
	for _, hotKey := range hotSegmentKeysForTest(int(retained[0].id)) {
		pairs, err := view.Read(ctx, Fetch{Key: hotKey})
		if err != nil || len(pairs) != 1 || !bytes.Equal(pairs[0].Value, hotValueForTest(hotKey)) {
			t.Fatalf("the retained hot read of %q = (%+v, %v), want its committed bytes", hotKey, pairs, err)
		}
	}
}

// TestArchiveMissingIsNamed pins a segment the manifest states and the archive does not hold.
//   - a key the manifest states beside a segment file the archive lost is ErrArchiveMissing, never held and never ErrOriginalMissing
//   - a key no statement carries stays ErrOriginalMissing, so the two states stay apart
//   - a key of an interval the hot root keeps still reads while the archive segment is gone
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveMissingIsNamed(t *testing.T) {
	ctx := context.Background()
	hotDir, archiveRoot, leaving, retained := archivedViewFixture(t, 2, 1)
	lost := journalSegmentNameOf(leaving[0].id)
	if err := os.Remove(filepath.Join(archiveRoot, journalSegmentDirName, lost)); err != nil {
		t.Fatalf("remove the archived segment %s: %v", lost, err)
	}
	kv, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
	if err != nil {
		t.Fatalf("open the journal view beside the archive: %v", err)
	}
	t.Cleanup(func() { kv.Close() })
	key := hotSegmentKeysForTest(int(leaving[0].id))[0]
	pairs, err := kv.Read(ctx, Fetch{Key: key})
	if !errors.Is(err, ErrArchiveMissing) {
		t.Fatalf("the read of the stated key %q = (%+v, %v), want ErrArchiveMissing", key, pairs, err)
	}
	if errors.Is(err, ErrOriginalMissing) || len(pairs) != 0 {
		t.Fatalf("the read of the stated key %q = (%+v, %v), want the missing segment named and no pair", key, pairs, err)
	}
	if _, _, err := kv.archive.read("zzzz-no-statement-carries-this-key"); !errors.Is(err, ErrOriginalMissing) {
		t.Fatalf("the read of an unstated key = %v, want ErrOriginalMissing", err)
	}
	hotKey := hotSegmentKeysForTest(int(retained[0].id))[0]
	pairs, err = kv.Read(ctx, Fetch{Key: hotKey})
	if err != nil || len(pairs) != 1 || !bytes.Equal(pairs[0].Value, hotValueForTest(hotKey)) {
		t.Fatalf("the read of the hot key %q = (%+v, %v), want the bytes the commit wrote", hotKey, pairs, err)
	}
}

// TestArchiveCorruptIsNamed pins bytes that do not match their statement as a named state.
//   - a segment whose bytes differ from the digest the manifest states is ErrArchiveCorrupt
//   - an index whose bytes differ from the digest the manifest states is ErrArchiveCorrupt
//   - a manifest no generation decodes is ErrArchiveCorrupt
//   - no case is answered as a missing segment or an unstated key
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveCorruptIsNamed(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		damage func(t *testing.T, archiveRoot string, leaving []journalSealedSegment)
	}{
		{name: "segment bytes", damage: func(t *testing.T, archiveRoot string, leaving []journalSealedSegment) {
			path := filepath.Join(archiveRoot, journalSegmentDirName, journalSegmentNameOf(leaving[0].id))
			flipByteAt(t, path, fileSizeForTest(t, path)/2)
		}},
		{name: "index bytes", damage: func(t *testing.T, archiveRoot string, leaving []journalSealedSegment) {
			path := filepath.Join(archiveRoot, journalSegmentDirName, journalSegmentLabelOf(leaving[0].id)+journalSegmentIndexSuffix)
			flipByteAt(t, path, journalFrameHeaderBytes+8)
		}},
		{name: "manifest bytes", damage: func(t *testing.T, archiveRoot string, _ []journalSealedSegment) {
			for _, name := range []string{archiveManifestAName, archiveManifestBName} {
				path := filepath.Join(archiveRoot, name)
				if err := os.WriteFile(path, []byte("no manifest generation"), 0o600); err != nil {
					t.Fatalf("damage the manifest slot %s: %v", name, err)
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
			tc.damage(t, archiveRoot, leaving)
			kv, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
			if err != nil {
				t.Fatalf("open the journal view beside the archive: %v", err)
			}
			t.Cleanup(func() { kv.Close() })
			key := hotSegmentKeysForTest(int(leaving[0].id))[0]
			pairs, err := kv.Read(ctx, Fetch{Key: key})
			if !errors.Is(err, ErrArchiveCorrupt) {
				t.Fatalf("the read of the stated key %q = (%+v, %v), want ErrArchiveCorrupt", key, pairs, err)
			}
			if errors.Is(err, ErrOriginalMissing) || errors.Is(err, ErrArchiveMissing) || len(pairs) != 0 {
				t.Fatalf("the read of the stated key %q = (%+v, %v), want the corruption named alone", key, pairs, err)
			}
		})
	}
}

// TestArchiveIndexKeyDigestMismatchIsCorrupt pins the manifest's sorted key-set digest against the decoded index.
//   - changing an interior index key while restating the index digest and frame count leaves only the key-domain digest contradicted
//   - the point read answers ErrArchiveCorrupt rather than an unstated key
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveIndexKeyDigestMismatchIsCorrupt(t *testing.T) {
	ctx := context.Background()
	hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
	manifest, stated, err := readArchiveManifest(archiveRoot)
	if err != nil || !stated {
		t.Fatalf("read the archive manifest: stated=%t err=%v", stated, err)
	}
	segmentID := journalSegmentLabelOf(leaving[0].id)
	at := -1
	for i := range manifest.Segments {
		if manifest.Segments[i].SegmentID == segmentID {
			at = i
			break
		}
	}
	if at < 0 {
		t.Fatalf("the manifest states no segment %q", segmentID)
	}
	segment := manifest.Segments[at]
	indexPath := filepath.Join(archiveRoot, journalSegmentDirName, segment.OffsetMap.IndexPath)
	indexFrame, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read the archived index: %v", err)
	}
	payload, err := journalPayloadOf(indexFrame)
	if err != nil {
		t.Fatalf("decode the archived index frame: %v", err)
	}
	var index journalSegmentIndex
	if err := json.Unmarshal(payload, &index); err != nil {
		t.Fatalf("decode the archived index: %v", err)
	}
	key := hotSegmentKeysForTest(int(leaving[0].id))[1]
	changed := false
	for i := range index.Entries {
		if index.Entries[i].Key == key {
			index.Entries[i].Key = key + "-changed"
			changed = true
			break
		}
	}
	if !changed {
		t.Fatalf("the archived index states no interior key %q", key)
	}
	body, err := json.Marshal(index)
	if err != nil {
		t.Fatalf("encode the changed index: %v", err)
	}
	indexFrame = journalFrameOf(body)
	if err := os.WriteFile(indexPath, indexFrame, 0o600); err != nil {
		t.Fatalf("write the changed index: %v", err)
	}
	segment.OffsetMap.IndexSHA256 = digestOf(indexFrame)
	segment.OffsetMap.FrameCount = len(index.Entries)
	manifest.Segments[at] = segment
	if err := writeArchiveManifest(archiveRoot, *manifest); err != nil {
		t.Fatalf("restate the changed index in the manifest: %v", err)
	}
	view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
	if err != nil {
		t.Fatalf("open the journal view beside the changed index: %v", err)
	}
	t.Cleanup(func() { view.Close() })
	value, held, err := (TierFacts{kv: view}).Get(ctx, key)
	if !errors.Is(err, ErrArchiveCorrupt) || held || value != nil {
		t.Fatalf("the read with a contradicted key digest = (%q, %t, %v), want (nil, false, ErrArchiveCorrupt)", value, held, err)
	}
}

// TestArchiveKeyDomainDigestSeparatesKeys pins the key-set digest to the canonical JSON of the sorted keys.
//   - the sets {a\nb, c} and {a, b\nc} sort to the same joined text and MUST state different digests
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveKeyDomainDigestSeparatesKeys(t *testing.T) {
	entriesOf := func(keys ...string) map[string]journalSegmentIndexEntry {
		entries := make(map[string]journalSegmentIndexEntry, len(keys))
		for _, key := range keys {
			entries[key] = journalSegmentIndexEntry{Key: key}
		}
		return entries
	}
	left := archiveKeyDomainOf(1, entriesOf("a\nb", "c"))
	right := archiveKeyDomainOf(1, entriesOf("a", "b\nc"))
	if left.KeysSHA == right.KeysSHA {
		t.Fatalf("the key sets {a\\nb, c} and {a, b\\nc} share the digest %q, want one digest per key set", left.KeysSHA)
	}
	if left.KeysSHA == "" || right.KeysSHA == "" {
		t.Fatalf("the key domains state the digests %q and %q, want one per key set", left.KeysSHA, right.KeysSHA)
	}
}

// TestArchiveManifestContradictsItsSegmentIsCorrupt pins the manifest statements a segment read checks against the file it describes.
//   - a contradicted commit rank, cut identity or cut frame offset is ErrArchiveCorrupt
//   - point reads and key listings refuse the segment by name instead of serving its keys
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveManifestContradictsItsSegmentIsCorrupt(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		damage func(segment *archiveSegment)
	}{
		{name: "first_seq", damage: func(segment *archiveSegment) {
			segment.OffsetMap.FirstSeq++
			if segment.OffsetMap.FirstSeq > segment.OffsetMap.LastSeq {
				segment.OffsetMap.LastSeq = segment.OffsetMap.FirstSeq
			}
		}},
		{name: "last_seq", damage: func(segment *archiveSegment) { segment.OffsetMap.LastSeq++ }},
		{name: "cut_partition", damage: func(segment *archiveSegment) { segment.Cut.Partition++ }},
		{name: "cut_seq", damage: func(segment *archiveSegment) { segment.Cut.Seq++ }},
		{name: "cut_frame_offset", damage: func(segment *archiveSegment) { segment.Cut.FrameOffset++ }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
			manifest, stated, err := readArchiveManifest(archiveRoot)
			if err != nil || !stated || len(manifest.Segments) != 1 {
				t.Fatalf("read the archive manifest = stated=%t segments=%+v err=%v", stated, manifest, err)
			}
			tc.damage(&manifest.Segments[0])
			if err := writeArchiveManifest(archiveRoot, *manifest); err != nil {
				t.Fatalf("restate the changed segment: %v", err)
			}
			view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
			if err != nil {
				t.Fatalf("open the view beside the changed %s: %v", tc.name, err)
			}
			t.Cleanup(func() { view.Close() })
			key := hotSegmentKeysForTest(int(leaving[0].id))[0]
			value, held, err := (TierFacts{kv: view}).Get(ctx, key)
			if !errors.Is(err, ErrArchiveCorrupt) || held || value != nil {
				t.Fatalf("the read with the changed %s = (%q, %t, %v), want ErrArchiveCorrupt", tc.name, value, held, err)
			}
			if errors.Is(err, ErrArchiveMissing) || errors.Is(err, ErrOriginalMissing) {
				t.Fatalf("the read with the changed %s = %v, want the corruption named alone", tc.name, err)
			}
			if _, err := view.Keys(ctx, ""); !errors.Is(err, ErrArchiveCorrupt) {
				t.Fatalf("the listing with the changed %s = %v, want ErrArchiveCorrupt", tc.name, err)
			}
		})
	}
}

// TestArchiveKeyDomainMismatchIsCorrupt pins every manifest key-domain field.
//   - a changed partition or conservative interval is corruption, not a narrower archive
//   - point reads and key listings refuse the contradicted segment by name
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveKeyDomainMismatchIsCorrupt(t *testing.T) {
	ctx := context.Background()
	for _, field := range []string{"partition", "first_key", "last_key"} {
		t.Run(field, func(t *testing.T) {
			hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
			manifest, stated, err := readArchiveManifest(archiveRoot)
			if err != nil || !stated || len(manifest.Segments) != 1 {
				t.Fatalf("read the archive manifest = stated=%t segments=%+v err=%v", stated, manifest, err)
			}
			switch field {
			case "partition":
				manifest.Segments[0].KeyDomain.Partition++
			case "first_key":
				manifest.Segments[0].KeyDomain.FirstKey = "!"
			case "last_key":
				manifest.Segments[0].KeyDomain.LastKey = "zzzz"
			}
			if err := writeArchiveManifest(archiveRoot, *manifest); err != nil {
				t.Fatalf("restate the changed key domain: %v", err)
			}
			view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
			if err != nil {
				t.Fatalf("open the view beside the changed key domain: %v", err)
			}
			t.Cleanup(func() { view.Close() })
			key := hotSegmentKeysForTest(int(leaving[0].id))[0]
			value, held, err := (TierFacts{kv: view}).Get(ctx, key)
			if !errors.Is(err, ErrArchiveCorrupt) || held || value != nil {
				t.Fatalf("the read of the changed %s = (%q, %t, %v), want ErrArchiveCorrupt", field, value, held, err)
			}
			if _, err := view.Keys(ctx, ""); !errors.Is(err, ErrArchiveCorrupt) {
				t.Fatalf("the listing of the changed %s = %v, want ErrArchiveCorrupt", field, err)
			}
		})
	}
}

// TestArchivedReadAnswersTheNewestStatement pins a key that several archived intervals state.
//   - the read answers the newest archived statement of the key, not the bytes a moved interval behind it wrote
//   - the hot root states the key in no interval, so the answer was located through the archive
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchivedReadAnswersTheNewestStatement(t *testing.T) {
	ctx := context.Background()
	hotDir := t.TempDir()
	kv, err := openJournalViewFace(hotDir, true)
	if err != nil {
		t.Fatalf("open the journal view: %v", err)
	}
	commit := func(key, value string) {
		t.Helper()
		if err := kv.Commit(ctx, Batch{Puts: []Pair{{Key: key, Value: []byte(value)}}}); err != nil {
			t.Fatalf("commit %q: %v", key, err)
		}
	}
	commit("rewritten", "first")
	commit("checkpoint:1:1", "cut")
	commit("rewritten", "second")
	commit("checkpoint:1:2", "cut")
	commit("other", "kept")
	commit("checkpoint:1:3", "cut")
	if err := kv.log.close(); err != nil {
		t.Fatalf("close the journal view: %v", err)
	}
	segments := readSealedSegmentsForTest(t, hotDir)
	if len(segments) != 3 {
		t.Fatalf("the fixture sealed %d interval(s), want the three its cuts closed", len(segments))
	}
	leaving, retained := segments[:2], segments[2:]
	archiveRoot := t.TempDir()
	window := hotWindowAfterMoveForTest(t, hotDir, leaving, retained)
	manifest, err := moveSealedSegmentsToArchive(hotDir, archiveRoot, leaving, window)
	if err != nil {
		t.Fatalf("move the sealed intervals into the archive: %v", err)
	}
	if err := shrinkHotIndexAfterArchive(hotDir, manifest); err != nil {
		t.Fatalf("shrink the hot files after the move: %v", err)
	}
	view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
	if err != nil {
		t.Fatalf("open the journal view beside the archive: %v", err)
	}
	t.Cleanup(func() { view.Close() })
	pairs, err := view.Read(ctx, Fetch{Key: "rewritten"})
	if err != nil {
		t.Fatalf("read the rewritten key: %v", err)
	}
	if len(pairs) != 1 || !bytes.Equal(pairs[0].Value, []byte("second")) {
		t.Fatalf("the archived read of the rewritten key = %+v, want the newest archived statement", pairs)
	}
}

// TestDeletedKeyDoesNotResurrectFromArchive pins explicit deletion across hot and archived intervals.
//   - a hot tombstone blocks an older archived value, and a later put replaces the tombstone
//   - a newer archived tombstone blocks an older archived value
//   - both deleted reads answer the public Get contract as not held without an error
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestDeletedKeyDoesNotResurrectFromArchive(t *testing.T) {
	ctx := context.Background()
	t.Run("hot tombstone", func(t *testing.T) {
		hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
		key := hotSegmentKeysForTest(int(leaving[0].id))[0]
		view, err := openJournalViewWithArchive(hotDir, true, archiveRoot)
		if err != nil {
			t.Fatalf("open the journal view beside the archive: %v", err)
		}
		t.Cleanup(func() { view.Close() })
		if err := view.Commit(ctx, Batch{Deletes: []string{key}}); err != nil {
			t.Fatalf("delete the archived key from the hot log: %v", err)
		}
		facts := TierFacts{kv: view}
		value, held, err := facts.Get(ctx, key)
		if err != nil || held || value != nil {
			t.Fatalf("the hot-deleted read = (%q, %t, %v), want (nil, false, nil)", value, held, err)
		}
		if err := view.Commit(ctx, Batch{Puts: []Pair{{Key: key, Value: []byte("replacement")}}}); err != nil {
			t.Fatalf("put a replacement over the hot tombstone: %v", err)
		}
		value, held, err = facts.Get(ctx, key)
		if err != nil || !held || !bytes.Equal(value, []byte("replacement")) {
			t.Fatalf("the replacement read = (%q, %t, %v), want (replacement, true, nil)", value, held, err)
		}
	})
	t.Run("archive tombstone", func(t *testing.T) {
		hotDir := t.TempDir()
		kv, err := openJournalViewFace(hotDir, true)
		if err != nil {
			t.Fatalf("open the journal view: %v", err)
		}
		if err := kv.Commit(ctx, Batch{Puts: []Pair{{Key: "deleted", Value: []byte("old")}}}); err != nil {
			t.Fatalf("commit the old value: %v", err)
		}
		if err := kv.Commit(ctx, Batch{Puts: []Pair{{Key: "checkpoint:1:1", Value: []byte("cut-one")}}}); err != nil {
			t.Fatalf("commit the first cut: %v", err)
		}
		if err := kv.Commit(ctx, Batch{Deletes: []string{"deleted"}}); err != nil {
			t.Fatalf("commit the delete: %v", err)
		}
		if err := kv.Commit(ctx, Batch{Puts: []Pair{{Key: "checkpoint:1:2", Value: []byte("cut-two")}}}); err != nil {
			t.Fatalf("commit the second cut: %v", err)
		}
		if err := kv.Commit(ctx, Batch{Puts: []Pair{{Key: "retained", Value: []byte("value")}}}); err != nil {
			t.Fatalf("commit the retained value: %v", err)
		}
		if err := kv.Commit(ctx, Batch{Puts: []Pair{{Key: "checkpoint:1:3", Value: []byte("cut-three")}}}); err != nil {
			t.Fatalf("commit the third cut: %v", err)
		}
		if err := kv.log.close(); err != nil {
			t.Fatalf("close the journal view: %v", err)
		}
		segments := readSealedSegmentsForTest(t, hotDir)
		if len(segments) != 3 {
			t.Fatalf("the fixture sealed %d segment(s), want three", len(segments))
		}
		leaving, retained := segments[:2], segments[2:]
		archiveRoot := t.TempDir()
		window := hotWindowAfterMoveForTest(t, hotDir, leaving, retained)
		manifest, err := moveSealedSegmentsToArchive(hotDir, archiveRoot, leaving, window)
		if err != nil {
			t.Fatalf("move the old and deleting segments into the archive: %v", err)
		}
		if err := shrinkHotIndexAfterArchive(hotDir, manifest); err != nil {
			t.Fatalf("shrink the hot files after the move: %v", err)
		}
		view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
		if err != nil {
			t.Fatalf("open the archive read view: %v", err)
		}
		t.Cleanup(func() { view.Close() })
		facts := TierFacts{kv: view}
		value, held, err := facts.Get(ctx, "deleted")
		if err != nil || held || value != nil {
			t.Fatalf("the archive-deleted read = (%q, %t, %v), want (nil, false, nil)", value, held, err)
		}
	})
}

// TestPrefixReadCrossesHotAndArchive pins archived and hot keys answering together in key order.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestPrefixReadCrossesHotAndArchive(t *testing.T) {
	hotDir, archiveRoot, leaving, retained := archivedViewFixture(t, 3, 2)
	view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
	if err != nil {
		t.Fatalf("open the journal view beside the archive: %v", err)
	}
	t.Cleanup(func() { view.Close() })
	pairs, err := view.Read(context.Background(), Fetch{Prefix: "seg-"})
	if err != nil {
		t.Fatalf("read the event-key prefix across hot and archive: %v", err)
	}
	segments := append(append([]journalSealedSegment{}, leaving...), retained...)
	want := make([]Pair, 0, 6)
	for _, segment := range segments {
		for _, key := range hotSegmentKeysForTest(int(segment.id)) {
			if len(key) >= 4 && key[:4] == "seg-" {
				want = append(want, Pair{Key: key, Value: hotValueForTest(key)})
			}
		}
	}
	if len(pairs) != len(want) {
		t.Fatalf("the cross-archive prefix read = %+v, want %+v", pairs, want)
	}
	for at := range want {
		if pairs[at].Key != want[at].Key || !bytes.Equal(pairs[at].Value, want[at].Value) {
			t.Fatalf("the cross-archive prefix pair %d = %+v, want %+v", at, pairs[at], want[at])
		}
	}
}

// TestArchivedWalkUsesLastWriteOrderWithinOneFrame pins repeated writes in one commit.
//   - the second cut's commit moves the first interval into the archive, so the walk below reads one tier of each
//   - the archived repeat answers the frame's last write, and the order inside that frame stays the commit's own
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchivedWalkUsesLastWriteOrderWithinOneFrame(t *testing.T) {
	hotDir, archiveRoot := t.TempDir(), t.TempDir()
	kv, err := openJournalViewWithArchive(hotDir, true, archiveRoot)
	if err != nil {
		t.Fatalf("open the archive-backed journal view: %v", err)
	}
	t.Cleanup(func() { kv.Close() })
	commit := func(batch Batch) {
		t.Helper()
		if err := kv.Commit(context.Background(), batch); err != nil {
			t.Fatalf("commit the test interval: %v", err)
		}
	}
	commit(Batch{Puts: []Pair{
		{Key: "a", Value: []byte("a-first")},
		{Key: "b", Value: []byte("b-first")},
		{Key: "c", Value: []byte("c")},
		{Key: "b", Value: []byte("b-last")},
	}})
	commit(Batch{Puts: []Pair{{Key: "checkpoint:1:1", Value: []byte("cut-one")}}})
	commit(Batch{Puts: []Pair{{Key: "hot", Value: []byte("hot")}}})
	commit(Batch{Puts: []Pair{{Key: "checkpoint:1:2", Value: []byte("cut-two")}}})
	manifest, found, err := readArchiveManifest(archiveRoot)
	if err != nil || !found {
		t.Fatalf("the second cut states found=%v err=%v, want the generation it moved", found, err)
	}
	if len(manifest.Segments) != 1 {
		t.Fatalf("the second cut states %d segment(s), want the one interval it moved", len(manifest.Segments))
	}
	var order []string
	values := map[string]string{}
	if err := kv.EachCommittedNewestFirst(context.Background(), func(key string, value []byte) (bool, error) {
		if key == "a" || key == "b" || key == "c" {
			order = append(order, key)
			values[key] = string(value)
		}
		return true, nil
	}); err != nil {
		t.Fatalf("walk the archived repeated writes: %v", err)
	}
	if got := strings.Join(order, ","); got != "b,c,a" {
		t.Fatalf("the archived repeated-write order = %s, want b,c,a", got)
	}
	if values["b"] != "b-last" {
		t.Fatalf("the archived repeated write answered %q, want b-last", values["b"])
	}
}

// TestArchiveReadSnapshotServesMissesUntilTheGenerationMoves pins what one read view pays for the manifest.
//   - a second miss answers from the snapshot the first miss read, so one generation is decoded and sorted once
//   - a cut that moves another interval into the archive is answered by the miss after it, on the view that read on both sides of the move
//   - a named segment the generation does not state, and bytes rewritten in place under a stated path, are read again and refused
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveReadSnapshotServesMissesUntilTheGenerationMoves(t *testing.T) {
	hotDir, archiveRoot := t.TempDir(), t.TempDir()
	view, err := openJournalViewWithArchive(hotDir, true, archiveRoot)
	if err != nil {
		t.Fatalf("open the archive-backed journal view: %v", err)
	}
	t.Cleanup(func() { view.Close() })
	commit := func(batch Batch) {
		t.Helper()
		if err := view.Commit(context.Background(), batch); err != nil {
			t.Fatalf("commit the test interval: %v", err)
		}
	}
	snapshotOf := func() *archiveManifestSnapshot {
		t.Helper()
		view.mu.Lock()
		defer view.mu.Unlock()
		return view.archive.snapshot
	}
	commit(Batch{Puts: []Pair{
		{Key: "archived-a", Value: []byte("a")},
		{Key: "archived-b", Value: []byte("b")},
	}})
	commit(Batch{Puts: []Pair{{Key: "checkpoint:1:1", Value: []byte("cut-one")}}})
	commit(Batch{Puts: []Pair{{Key: "archived-later", Value: []byte("later")}}})
	commit(Batch{Puts: []Pair{{Key: "checkpoint:1:2", Value: []byte("cut-two")}}})
	manifest, found, err := readArchiveManifest(archiveRoot)
	if err != nil || !found || len(manifest.Segments) != 1 {
		t.Fatalf("the second cut states found=%v segments=%+v err=%v, want the one interval it moved", found, manifest, err)
	}
	if value, held := readOne(t, view, "archived-a"); !held || !bytes.Equal(value, []byte("a")) {
		t.Fatalf("the archived read of the moved interval = (%q, %t), want its committed bytes", value, held)
	}
	first := snapshotOf()
	if first == nil || first.manifest == nil {
		t.Fatalf("the miss of an archived key holds the snapshot %+v, want the generation it read", first)
	}
	if value, held := readOne(t, view, "archived-b"); !held || !bytes.Equal(value, []byte("b")) {
		t.Fatalf("the second archived read = (%q, %t), want its committed bytes", value, held)
	}
	if second := snapshotOf(); second != first {
		t.Fatalf("the second miss read the snapshot %+v beside the %+v its predecessor read, want the same generation read once: a repeated miss decodes and sorts no manifest a read before it already decoded", second, first)
	}

	commit(Batch{Puts: []Pair{{Key: "archived-last", Value: []byte("last")}}})
	commit(Batch{Puts: []Pair{{Key: "checkpoint:1:3", Value: []byte("cut-three")}}})
	if value, held := readOne(t, view, "archived-later"); !held || !bytes.Equal(value, []byte("later")) {
		t.Fatalf("the read of the key the later generation moved = (%q, %t), want its committed bytes: the live view answered the generation behind the move", value, held)
	}
	moved := snapshotOf()
	if moved == first {
		t.Fatalf("the read after the move served the snapshot read before it, want the generation the maintenance stated")
	}
	if moved.manifest == nil || moved.manifest.Generation <= first.manifest.Generation {
		t.Fatalf("the snapshot after the move states %+v beside the %+v before it, want a later generation", moved.manifest, first.manifest)
	}
	if len(moved.segments) <= len(first.segments) {
		t.Fatalf("the snapshot after the move states %d segment(s) beside the %d before it, want the interval the maintenance archived", len(moved.segments), len(first.segments))
	}

	stranger := filepath.Join(archiveRoot, journalSegmentDirName, journalSegmentNameOf(9999))
	if err := os.WriteFile(stranger, []byte("no statement carries this segment"), 0o600); err != nil {
		t.Fatalf("state a segment file the generation does not: %v", err)
	}
	pairs, err := view.Read(context.Background(), Fetch{Key: "archived-a"})
	if !errors.Is(err, ErrArchiveCorrupt) || len(pairs) != 0 {
		t.Fatalf("the read beside a named segment the generation does not state = (%+v, %v), want ErrArchiveCorrupt: the snapshot served the generation the directory contradicts", pairs, err)
	}
	if err := os.Remove(stranger); err != nil {
		t.Fatalf("remove the segment file the generation does not state: %v", err)
	}
	if value, held := readOne(t, view, "archived-a"); !held || !bytes.Equal(value, []byte("a")) {
		t.Fatalf("the read beside the generation the directory states again = (%q, %t), want its committed bytes", value, held)
	}

	for _, name := range []string{archiveManifestAName, archiveManifestBName} {
		if err := os.WriteFile(filepath.Join(archiveRoot, name), []byte("no manifest generation"), 0o600); err != nil {
			t.Fatalf("rewrite the manifest slot %s in place: %v", name, err)
		}
	}
	pairs, err = view.Read(context.Background(), Fetch{Key: "archived-a"})
	if !errors.Is(err, ErrArchiveCorrupt) || len(pairs) != 0 {
		t.Fatalf("the read after the slots were rewritten in place = (%+v, %v), want ErrArchiveCorrupt: the snapshot served the generation the path no longer states", pairs, err)
	}
}

// TestArchiveReadSnapshotServesIndexesUntilTheFileChanges pins what one read view pays for segment indexes.
//   - a second miss answers from the index the first miss verified, so bytes rewritten with the identity they had serve the entries already checked
//   - an index rewritten under a stated path answers the read after it by name: ErrArchiveCorrupt, never an unstated key and never a missing segment
//   - a generation that moves another interval into the archive drops the index of the generation before it and verifies the one it states
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveReadSnapshotServesIndexesUntilTheFileChanges(t *testing.T) {
	ctx := context.Background()
	indexesOf := func(view *journalKV) map[string]archiveIndexSnapshot {
		t.Helper()
		view.mu.Lock()
		defer view.mu.Unlock()
		held := make(map[string]archiveIndexSnapshot, len(view.archive.indexes))
		for segmentID, snapshot := range view.archive.indexes {
			held[segmentID] = snapshot
		}
		return held
	}
	t.Run("repeated miss", func(t *testing.T) {
		hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
		view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
		if err != nil {
			t.Fatalf("open the journal view beside the archive: %v", err)
		}
		t.Cleanup(func() { view.Close() })
		segmentID := journalSegmentLabelOf(leaving[0].id)
		keys := hotSegmentKeysForTest(int(leaving[0].id))
		if value, held := readOne(t, view, keys[0]); !held || !bytes.Equal(value, hotValueForTest(keys[0])) {
			t.Fatalf("the archived read of %q = (%q, %t), want its committed bytes", keys[0], value, held)
		}
		verified, stated := indexesOf(view)[segmentID]
		if !stated || len(verified.entries) != len(keys) {
			t.Fatalf("the miss verified the index snapshot %+v of %s with %d entr(ies), want the generation to hold the %d entries the interval states",
				verified, segmentID, len(verified.entries), len(keys))
		}
		indexPath := archivedIndexPathForTest(t, archiveRoot, segmentID)
		stat, err := os.Stat(indexPath)
		if err != nil {
			t.Fatalf("stat the archived index: %v", err)
		}
		flipByteAt(t, indexPath, journalFrameHeaderBytes+8)
		if err := os.Chtimes(indexPath, stat.ModTime(), stat.ModTime()); err != nil {
			t.Fatalf("restate the write time of the archived index: %v", err)
		}
		if value, held := readOne(t, view, keys[1]); !held || !bytes.Equal(value, hotValueForTest(keys[1])) {
			t.Fatalf("the second archived read = (%q, %t), want its committed bytes: the read after the first one verified and decoded the index over bytes it already checked", value, held)
		}
	})
	t.Run("changed bytes", func(t *testing.T) {
		hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
		view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
		if err != nil {
			t.Fatalf("open the journal view beside the archive: %v", err)
		}
		t.Cleanup(func() { view.Close() })
		segmentID := journalSegmentLabelOf(leaving[0].id)
		keys := hotSegmentKeysForTest(int(leaving[0].id))
		if value, held := readOne(t, view, keys[0]); !held || !bytes.Equal(value, hotValueForTest(keys[0])) {
			t.Fatalf("the archived read of %q = (%q, %t), want its committed bytes", keys[0], value, held)
		}
		indexPath := archivedIndexPathForTest(t, archiveRoot, segmentID)
		if err := os.WriteFile(indexPath, []byte("no index this build places"), 0o600); err != nil {
			t.Fatalf("rewrite the archived index under its stated path: %v", err)
		}
		pairs, err := view.Read(ctx, Fetch{Key: keys[1]})
		if !errors.Is(err, ErrArchiveCorrupt) || len(pairs) != 0 {
			t.Fatalf("the read after the index was rewritten = (%+v, %v), want ErrArchiveCorrupt: the snapshot served entries it verified over bytes the path no longer holds", pairs, err)
		}
		if errors.Is(err, ErrArchiveMissing) || errors.Is(err, ErrOriginalMissing) {
			t.Fatalf("the read after the index was rewritten = %v, want the corruption named alone", err)
		}
	})
	t.Run("new generation", func(t *testing.T) {
		hotDir, archiveRoot := t.TempDir(), t.TempDir()
		view, err := openJournalViewWithArchive(hotDir, true, archiveRoot)
		if err != nil {
			t.Fatalf("open the archive-backed journal view: %v", err)
		}
		t.Cleanup(func() { view.Close() })
		commit := func(batch Batch) {
			t.Helper()
			if err := view.Commit(ctx, batch); err != nil {
				t.Fatalf("commit the test interval: %v", err)
			}
		}
		commit(Batch{Puts: []Pair{
			{Key: "archived-a", Value: []byte("a")},
			{Key: "archived-b", Value: []byte("b")},
		}})
		commit(Batch{Puts: []Pair{{Key: "checkpoint:1:1", Value: []byte("cut-one")}}})
		commit(Batch{Puts: []Pair{{Key: "archived-later", Value: []byte("later")}}})
		commit(Batch{Puts: []Pair{{Key: "checkpoint:1:2", Value: []byte("cut-two")}}})
		manifest, found, err := readArchiveManifest(archiveRoot)
		if err != nil || !found || len(manifest.Segments) != 1 {
			t.Fatalf("the second cut states found=%v segments=%+v err=%v, want the one interval it moved", found, manifest, err)
		}
		first := manifest.Segments[0].SegmentID
		if value, held := readOne(t, view, "archived-a"); !held || !bytes.Equal(value, []byte("a")) {
			t.Fatalf("the read of the archived key = (%q, %t), want its committed bytes", value, held)
		}
		if held := indexesOf(view); len(held) != 1 {
			t.Fatalf("the miss states the index snapshots %+v, want the one index the generation states", held)
		}
		commit(Batch{Puts: []Pair{{Key: "archived-last", Value: []byte("last")}}})
		commit(Batch{Puts: []Pair{{Key: "checkpoint:1:3", Value: []byte("cut-three")}}})
		if value, held := readOne(t, view, "archived-later"); !held || !bytes.Equal(value, []byte("later")) {
			t.Fatalf("the read of the key the later generation moved = (%q, %t), want its committed bytes", value, held)
		}
		moved, found, err := readArchiveManifest(archiveRoot)
		if err != nil || !found || len(moved.Segments) != 2 {
			t.Fatalf("the third cut states found=%v segments=%+v err=%v, want the two intervals the move left", found, moved, err)
		}
		next := ""
		for _, segment := range moved.Segments {
			if segment.SegmentID != first {
				next = segment.SegmentID
			}
		}
		if next == "" {
			t.Fatalf("the later generation states the segments %+v beside the %q before it, want the interval it moved", moved.Segments, first)
		}
		held := indexesOf(view)
		if _, stated := held[first]; stated {
			t.Fatalf("the read after the move kept the index snapshot of %s, want the indexes of the generation before it dropped: an index is verified against the manifest that states it", first)
		}
		if _, stated := held[next]; !stated {
			t.Fatalf("the read after the move states the index snapshots %+v, want the index of %s it verified", held, next)
		}
	})
}

// archivedIndexPathForTest answers the file the manifest states as the index of one
// archived segment.
func archivedIndexPathForTest(t *testing.T, archiveRoot, segmentID string) string {
	t.Helper()
	manifest, stated, err := readArchiveManifest(archiveRoot)
	if err != nil || !stated {
		t.Fatalf("read the archive manifest = stated=%t err=%v", stated, err)
	}
	for _, segment := range manifest.Segments {
		if segment.SegmentID != segmentID {
			continue
		}
		path, err := archiveIndexPathOf(archiveRoot, segment)
		if err != nil {
			t.Fatalf("locate the index of %s: %v", segmentID, err)
		}
		return path
	}
	t.Fatalf("the manifest states no segment %q", segmentID)
	return ""
}

// TestArchiveVerificationFollowsStatSignature pins digest revalidation after a segment stat change.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveVerificationFollowsStatSignature(t *testing.T) {
	hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
	view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
	if err != nil {
		t.Fatalf("open the journal view beside the archive: %v", err)
	}
	t.Cleanup(func() { view.Close() })
	key := hotSegmentKeysForTest(int(leaving[0].id))[0]
	if value, held := readOne(t, view, key); !held || !bytes.Equal(value, hotValueForTest(key)) {
		t.Fatalf("the warm archive read = (%q, %t), want the committed bytes", value, held)
	}
	segmentID := journalSegmentLabelOf(leaving[0].id)
	view.mu.Lock()
	before := view.archive.verified[segmentID]
	view.mu.Unlock()
	path := filepath.Join(archiveRoot, journalSegmentDirName, journalSegmentNameOf(leaving[0].id))
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat the archived segment: %v", err)
	}
	changedAt := stat.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, changedAt, changedAt); err != nil {
		t.Fatalf("change only the archived segment timestamp: %v", err)
	}
	if value, held := readOne(t, view, key); !held || !bytes.Equal(value, hotValueForTest(key)) {
		t.Fatalf("the read after the timestamp change = (%q, %t), want the committed bytes", value, held)
	}
	view.mu.Lock()
	after := view.archive.verified[segmentID]
	view.mu.Unlock()
	if after == before || after.modTimeNano != changedAt.UnixNano() {
		t.Fatalf("the verified signature = %+v, want the new timestamp %d beside %+v", after, changedAt.UnixNano(), before)
	}
	flipByteAt(t, path, stat.Size()/2)
	changedAt = changedAt.Add(2 * time.Second)
	if err := os.Chtimes(path, changedAt, changedAt); err != nil {
		t.Fatalf("change the damaged segment timestamp: %v", err)
	}
	pairs, err := view.Read(context.Background(), Fetch{Key: key})
	if !errors.Is(err, ErrArchiveCorrupt) || len(pairs) != 0 {
		t.Fatalf("the read after the byte change = (%+v, %v), want ErrArchiveCorrupt", pairs, err)
	}
}

// TestArchiveVerificationFollowsManifestDigest pins a restated digest beside unchanged bytes.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveVerificationFollowsManifestDigest(t *testing.T) {
	hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
	view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
	if err != nil {
		t.Fatalf("open the journal view beside the archive: %v", err)
	}
	t.Cleanup(func() { view.Close() })
	key := hotSegmentKeysForTest(int(leaving[0].id))[0]
	if value, held := readOne(t, view, key); !held || !bytes.Equal(value, hotValueForTest(key)) {
		t.Fatalf("the warm archive read = (%q, %t), want the committed bytes", value, held)
	}
	manifest, stated, err := readArchiveManifest(archiveRoot)
	if err != nil || !stated {
		t.Fatalf("read the archive manifest = stated=%t err=%v", stated, err)
	}
	manifest.Segments[0].SHA256 = "sha256:" + strings.Repeat("0", 64)
	if err := writeArchiveManifest(archiveRoot, *manifest); err != nil {
		t.Fatalf("restate the archive digest: %v", err)
	}
	pairs, err := view.Read(context.Background(), Fetch{Key: key})
	if !errors.Is(err, ErrArchiveCorrupt) || len(pairs) != 0 {
		t.Fatalf("the read after the digest restatement = (%+v, %v), want ErrArchiveCorrupt", pairs, err)
	}
}

// flipByteAt inverts one byte of the file at path, which leaves the bytes readable and
// every digest over them different from the one a statement recorded.
func flipByteAt(t *testing.T, path string, at int64) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open %s to flip a byte: %v", path, err)
	}
	defer file.Close()
	one := make([]byte, 1)
	if _, err := file.ReadAt(one, at); err != nil {
		t.Fatalf("read the byte %d of %s: %v", at, path, err)
	}
	one[0] ^= 0xff
	if _, err := file.WriteAt(one, at); err != nil {
		t.Fatalf("write the byte %d of %s: %v", at, path, err)
	}
}

// TestArchiveReadServesStagedCopiesBeforeTheMoveNamesThem pins the window between the statement a move writes and the names it takes.
//   - the point read, the key listing and the walk answer from the staged copies, verified against the statement as the named files are
//   - the reads after the move takes those names answer the same bytes
//   - a staged copy whose bytes contradict the statement is ErrArchiveCorrupt, never served
//   - a staged copy withdrawn beside the absent final name is ErrArchiveMissing, never served as the bytes it holds
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestArchiveReadServesStagedCopiesBeforeTheMoveNamesThem(t *testing.T) {
	ctx := context.Background()
	takeStage := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Rename(path, path+journalSegmentTempSuffix); err != nil {
			t.Fatalf("take the staged name beside %s: %v", path, err)
		}
	}
	takeName := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Rename(path+journalSegmentTempSuffix, path); err != nil {
			t.Fatalf("take the final name %s: %v", path, err)
		}
	}
	statedFilesOf := func(t *testing.T, archiveRoot string) (segmentPath, indexPath string) {
		t.Helper()
		manifest, stated, err := readArchiveManifest(archiveRoot)
		if err != nil || !stated || len(manifest.Segments) != 1 {
			t.Fatalf("read the stated generation: stated=%t segments=%+v err=%v", stated, manifest, err)
		}
		indexPath, err = archiveIndexPathOf(archiveRoot, manifest.Segments[0])
		if err != nil {
			t.Fatalf("locate the index the generation states: %v", err)
		}
		return archiveSegmentPathOf(archiveRoot, manifest.Segments[0].SegmentID), indexPath
	}
	t.Run("stated before the names are taken", func(t *testing.T) {
		hotDir, archiveRoot, leaving, retained := archivedViewFixture(t, 2, 1)
		segmentPath, indexPath := statedFilesOf(t, archiveRoot)
		takeStage(t, segmentPath)
		takeStage(t, indexPath)
		for _, path := range []string{segmentPath, indexPath} {
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the final name %s stands beside the staged copy: %v", path, err)
			}
		}
		view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
		if err != nil {
			t.Fatalf("open the journal view inside the move: %v", err)
		}
		t.Cleanup(func() { view.Close() })
		keys := hotSegmentKeysForTest(int(leaving[0].id))
		for _, key := range keys {
			if value, held := readOne(t, view, key); !held || !bytes.Equal(value, hotValueForTest(key)) {
				t.Fatalf("the read of the staged key %q = (%q, %t), want the bytes its commit wrote", key, value, held)
			}
		}
		listed, err := view.Keys(ctx, "")
		if err != nil {
			t.Fatalf("list the keys inside the move: %v", err)
		}
		want := append(archivedKeysForTest(leaving), archivedKeysForTest(retained)...)
		if want = append(want, "open-a", "open-b"); !equalStringSets(listed, want) {
			t.Fatalf("the key listing inside the move = %v, want the %v both tiers state", listed, want)
		}
		walked := map[string]string{}
		if err := view.EachCommittedNewestFirst(ctx, func(key string, value []byte) (bool, error) {
			walked[key] = string(value)
			return true, nil
		}); err != nil {
			t.Fatalf("walk the staged interval: %v", err)
		}
		for _, key := range keys {
			if walked[key] != string(hotValueForTest(key)) {
				t.Fatalf("the walk inside the move answered %q = %q, want the bytes its commit wrote", key, walked[key])
			}
		}
		takeName(t, segmentPath)
		takeName(t, indexPath)
		for _, key := range keys {
			if value, held := readOne(t, view, key); !held || !bytes.Equal(value, hotValueForTest(key)) {
				t.Fatalf("the read of %q after the move named its files = (%q, %t), want the same bytes", key, value, held)
			}
		}
		if listed, err := view.Keys(ctx, ""); err != nil || len(listed) != len(want) {
			t.Fatalf("the key listing after the move = (%v, %v), want the %d keys it listed inside it", listed, err, len(want))
		}
	})
	t.Run("staged segment contradicts its statement", func(t *testing.T) {
		hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
		segmentPath, _ := statedFilesOf(t, archiveRoot)
		takeStage(t, segmentPath)
		staged := segmentPath + journalSegmentTempSuffix
		flipByteAt(t, staged, fileSizeForTest(t, staged)/2)
		view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
		if err != nil {
			t.Fatalf("open the journal view beside the changed staged copy: %v", err)
		}
		t.Cleanup(func() { view.Close() })
		key := hotSegmentKeysForTest(int(leaving[0].id))[0]
		pairs, err := view.Read(ctx, Fetch{Key: key})
		if !errors.Is(err, ErrArchiveCorrupt) || len(pairs) != 0 {
			t.Fatalf("the read beside a staged copy of other bytes = (%+v, %v), want ErrArchiveCorrupt", pairs, err)
		}
		if errors.Is(err, ErrArchiveMissing) || errors.Is(err, ErrOriginalMissing) {
			t.Fatalf("the read beside a staged copy of other bytes = %v, want the corruption named alone", err)
		}
	})
	t.Run("staged segment withdrawn", func(t *testing.T) {
		hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
		segmentPath, _ := statedFilesOf(t, archiveRoot)
		takeStage(t, segmentPath)
		if err := os.Remove(segmentPath + journalSegmentTempSuffix); err != nil {
			t.Fatalf("withdraw the staged segment: %v", err)
		}
		view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
		if err != nil {
			t.Fatalf("open the journal view beside the withdrawn staged segment: %v", err)
		}
		t.Cleanup(func() { view.Close() })
		key := hotSegmentKeysForTest(int(leaving[0].id))[0]
		pairs, err := view.Read(ctx, Fetch{Key: key})
		if !errors.Is(err, ErrArchiveMissing) || len(pairs) != 0 {
			t.Fatalf("the read beside the withdrawn staged segment = (%+v, %v), want ErrArchiveMissing", pairs, err)
		}
		if errors.Is(err, ErrArchiveCorrupt) || errors.Is(err, ErrOriginalMissing) {
			t.Fatalf("the read beside the withdrawn staged segment = %v, want the missing name alone", err)
		}
	})
	t.Run("staged index withdrawn", func(t *testing.T) {
		hotDir, archiveRoot, leaving, _ := archivedViewFixture(t, 2, 1)
		_, indexPath := statedFilesOf(t, archiveRoot)
		takeStage(t, indexPath)
		if err := os.Remove(indexPath + journalSegmentTempSuffix); err != nil {
			t.Fatalf("withdraw the staged index: %v", err)
		}
		view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
		if err != nil {
			t.Fatalf("open the journal view beside the withdrawn staged index: %v", err)
		}
		t.Cleanup(func() { view.Close() })
		key := hotSegmentKeysForTest(int(leaving[0].id))[0]
		pairs, err := view.Read(ctx, Fetch{Key: key})
		if !errors.Is(err, ErrArchiveMissing) || len(pairs) != 0 {
			t.Fatalf("the read beside the withdrawn staged index = (%+v, %v), want ErrArchiveMissing", pairs, err)
		}
		if errors.Is(err, ErrArchiveCorrupt) || errors.Is(err, ErrOriginalMissing) {
			t.Fatalf("the read beside the withdrawn staged index = %v, want the missing name alone", err)
		}
	})
}

// TestKeyListingReadsArchiveIndexesNotValues pins what a key listing pays for.
//   - The listing states archived keys while their record bytes fail checksums.
//   - A point read still names that corruption, proving the listing read no value.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestKeyListingReadsArchiveIndexesNotValues(t *testing.T) {
	ctx := context.Background()
	hotDir, archiveRoot, leaving, retained := archivedViewFixture(t, 2, 1)
	segmentID := journalSegmentLabelOf(leaving[0].id)
	segmentPath := filepath.Join(archiveRoot, journalSegmentDirName, journalSegmentNameOf(leaving[0].id))
	flipByteAt(t, segmentPath, fileSizeForTest(t, segmentPath)-1)
	manifest, stated, err := readArchiveManifest(archiveRoot)
	if err != nil || !stated {
		t.Fatalf("read the archive manifest = stated=%t err=%v", stated, err)
	}
	restated := false
	for at := range manifest.Segments {
		if manifest.Segments[at].SegmentID != segmentID {
			continue
		}
		digest, _, err := digestOfFile(segmentPath)
		if err != nil {
			t.Fatalf("digest the damaged segment: %v", err)
		}
		manifest.Segments[at].SHA256 = digest
		restated = true
	}
	if !restated {
		t.Fatalf("the manifest states no segment %q", segmentID)
	}
	if err := writeArchiveManifest(archiveRoot, *manifest); err != nil {
		t.Fatalf("restate the damaged segment in the manifest: %v", err)
	}
	view, err := openJournalViewWithArchive(hotDir, false, archiveRoot)
	if err != nil {
		t.Fatalf("open the journal view beside the archive: %v", err)
	}
	t.Cleanup(func() { view.Close() })
	keys, err := view.Keys(ctx, "")
	if err != nil {
		t.Fatalf("list the keys of the damaged interval: %v", err)
	}
	want := append(archivedKeysForTest(leaving), archivedKeysForTest(retained)...)
	if want = append(want, "open-a", "open-b"); !equalStringSets(keys, want) {
		t.Fatalf("the key listing = %v, want the %v both the indexes state", keys, want)
	}
	if _, err := view.Read(ctx, Fetch{Key: "checkpoint:1:1"}); !errors.Is(err, ErrArchiveCorrupt) {
		t.Fatalf("the point read of the damaged record = %v, want ErrArchiveCorrupt", err)
	}
}
