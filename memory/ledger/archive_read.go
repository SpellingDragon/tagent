// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
//
// A journal view that declares an archive root answers a key its hot index does not
// state from the segments the archive manifest carries: the manifest's key domain
// picks the segments the key may live in, the segment index names the frame that
// carries it, and that frame is read and verified where the segment holds it. The
// answers stay apart — a key no statement carries, a stated key whose bytes are
// absent, and bytes that fail their digest — because an archive that cannot be read
// is a storage fault and never a fact that does not exist. An enumeration reads the
// same statements in the order they were committed: a listing reads the indexes, and
// a walk reads the frames of the segments it reaches and none behind its stop.
package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// archiveFileSignature identifies the segment bytes a digest verification covers.
// A changed size, modification time or manifest digest invalidates the cached
// verification before another read serves it.
type archiveFileSignature struct {
	size        int64
	modTimeNano int64
	sha256      string
}

// archiveFileSlot identifies the file one path held at an instant: the file the path
// named, the byte count it carried and the moment it was written.
//   - A file stated by a rename names another file at the path, so the file the slot names is what invalidates what a read before it held of that path.
//   - A file rewritten in place names the same file, so its byte count and write time are what invalidate that instead.
type archiveFileSlot struct {
	// file is the file the path held, nil beside a path the archive does not hold.
	file os.FileInfo
	// size is the byte count the file stated.
	size int64
	// modTimeNano is the write time the file stated.
	modTimeNano int64
}

// holds reports whether the slot still holds the file it was read from: the same file
// of the same size, written at the same moment. A slot that held no file holds none.
func (s archiveFileSlot) holds(now archiveFileSlot) bool {
	if s.file == nil || now.file == nil {
		return s.file == nil && now.file == nil
	}
	return os.SameFile(s.file, now.file) && s.size == now.size && s.modTimeNano == now.modTimeNano
}

// archiveManifestInputs are the files one read of the manifest statement judged: the two
// slots the generation is stated in and the segment directory the manifest states its
// artifacts from.
type archiveManifestInputs struct {
	// slots are the two manifest slots, in the order archiveManifestAName then archiveManifestBName.
	slots [2]archiveFileSlot
	// dir is the segment directory the named artifact files are listed from.
	dir archiveFileSlot
}

// archiveManifestSnapshot is the one generation of the archive statement a read view
// holds: the statement both slots stated when it was read, and the segments it names
// newest first.
type archiveManifestSnapshot struct {
	// inputs are the files the statement was read from, in the state they held before it
	// was read.
	//   - They state what those files held before the statement was read, so a generation renamed after that read is read again by the next read rather than served as the one behind it.
	inputs archiveManifestInputs
	// manifest is the statement the slots held, nil beside a root that states none.
	manifest *archiveManifest
	// segments are the segments manifest names, newest first, as archiveSegmentsOf states them.
	segments []archiveSegment
}

// fresh reports whether every file the statement was read from still holds what it held.
func (s *archiveManifestSnapshot) fresh(now archiveManifestInputs) bool {
	for at := range now.slots {
		if !s.inputs.slots[at].holds(now.slots[at]) {
			return false
		}
	}
	return s.inputs.dir.holds(now.dir)
}

// archiveIndexSnapshot is one segment index as this view verified it: the statement the
// manifest makes about the file, the file the path held when the index was read, and the
// entries its bytes state.
//   - The path and digest stated here are what the entries were verified against, so an entry answers only the segment and statement it was verified for.
//   - The file is the one the path held, so an index replaced at its path or rewritten in place is verified again before it answers.
type archiveIndexSnapshot struct {
	// path is the index path the manifest states.
	path string
	// sha256 is the index digest the manifest states.
	sha256 string
	// file is the file the path held when the index was read.
	file archiveFileSlot
	// entries are the entries the verified bytes state; a caller ranges them and changes none.
	entries map[string]journalSegmentIndexEntry
}

// archiveReadLocator locates the value of one key among the segments one archive
// manifest states.
//   - The manifest is read when a file it was read from holds something else, and the snapshot it answers serves every miss until then: a move states a new generation for the read after it lands, and a repeated miss decodes and sorts no manifest a read before it already decoded.
//   - A segment digest is checked when this view first reads the segment's current stat signature and manifest digest, so changed bytes or a restated authority are hashed again.
//   - A segment index is verified once per statement and file: a repeated miss reads, hashes, decodes and checks no index a read before it already checked, and an index a later generation states, or one the path does not hold, is checked again.
type archiveReadLocator struct {
	// root is the archive root the manifest and the segment directory live under.
	root string
	// verified maps each segment to the stat and manifest signature whose digest this view matched.
	verified map[string]archiveFileSignature
	// indexes maps each segment to the index this view verified for it, so the misses that follow answer from the entries already checked.
	indexes map[string]archiveIndexSnapshot
	// snapshot is the manifest generation this view last read, nil before its first read.
	snapshot *archiveManifestSnapshot
	// located is the statement map this view holds of the generation locatedFor states.
	located *archiveLocations
	// locatedFor is the manifest generation the statement map was last located against.
	locatedFor *archiveManifestSnapshot
}

// archiveManifestInputsAt answers the files one manifest read judges, in the state they
// hold now.
//   - A file the archive does not hold states none, so a root without a manifest is a state this view states and not a read it repeats.
//   - A file this build cannot stat is reported rather than read as absent, so the state of the statement stays named.
func archiveManifestInputsAt(root string) (archiveManifestInputs, error) {
	var inputs archiveManifestInputs
	for at, name := range [2]string{archiveManifestAName, archiveManifestBName} {
		held, err := archiveFileSlotAt(filepath.Join(root, name))
		if err != nil {
			return inputs, fmt.Errorf("%w: read %s: %w", ErrArchiveCorrupt, name, err)
		}
		inputs.slots[at] = held
	}
	dir, err := archiveFileSlotAt(filepath.Join(root, journalSegmentDirName))
	if err != nil {
		return inputs, fmt.Errorf("%w: read the segment directory of %s: %w", ErrArchiveCorrupt, root, err)
	}
	inputs.dir = dir
	return inputs, nil
}

// archiveFileSlotAt answers the file one path names now, and no file beside a path
// the archive does not hold.
func archiveFileSlotAt(path string) (archiveFileSlot, error) {
	file, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return archiveFileSlot{}, nil
	}
	if err != nil {
		return archiveFileSlot{}, err
	}
	return archiveFileSlot{file: file, size: file.Size(), modTimeNano: file.ModTime().UnixNano()}, nil
}

// segments answers the segments the archive states now, newest first, and whether it
// states a generation at all.
//   - The snapshot this view holds answers while every file the statement was read from still holds what it held, so a repeated miss reads no manifest a read before it already read.
//   - A generation a rename states is answered by the read that follows it: the path then names a file the snapshot did not read, whatever its timestamps state.
//   - A slot rewritten in place is answered by the read that follows it: the file is the one the snapshot read, and its byte count or write time is not.
//   - A statement a slot states but this build cannot read is reported by every read rather than kept: only a generation this view read whole is a snapshot.
//   - A generation this view adopts is the only one its segment indexes were verified against, so the indexes of the generation before it answer no read behind the new statement.
func (a *archiveReadLocator) segments() ([]archiveSegment, bool, error) {
	inputs, err := archiveManifestInputsAt(a.root)
	if err != nil {
		return nil, false, err
	}
	if held := a.snapshot; held != nil && held.fresh(inputs) {
		return held.segments, held.manifest != nil, nil
	}
	manifest, found, err := readArchiveManifest(a.root)
	if err != nil {
		return nil, false, err
	}
	if !found {
		a.adopt(&archiveManifestSnapshot{inputs: inputs})
		return nil, false, nil
	}
	segments, err := archiveSegmentsOf(manifest)
	if err != nil {
		return nil, false, err
	}
	a.adopt(&archiveManifestSnapshot{inputs: inputs, manifest: manifest, segments: segments})
	return segments, true, nil
}

// adopt states the generation this view reads from now on, and drops the indexes it
// verified against the generation before it: an index is verified against the manifest
// that states it, so the read after a new generation verifies every index it reads again.
// The statement map is kept and completed against the new generation (see locations).
func (a *archiveReadLocator) adopt(snapshot *archiveManifestSnapshot) {
	a.snapshot = snapshot
	a.indexes = nil
}

// states reports whether the conservative interval of one key domain covers key. The
// interval never excludes a key the segment carries, so a key it covers is resolved
// by the segment index.
func (d archiveKeyDomain) states(key string) bool {
	if d.FirstKey == "" || d.LastKey == "" {
		return false
	}
	return key >= d.FirstKey && key <= d.LastKey
}

// read answers the value one key's archived commit carries, and true beside a key the
// archive states.
//   - The statement map this view holds of the archive generation (see locations) names the newest segment that states the key, so the read consults that segment alone and answers the value its newest archived statement carries.
//   - A key no segment states is ErrOriginalMissing, the key neither the hot index nor the manifest carries.
//   - A segment, index or record the manifest states and the archive does not hold is ErrArchiveMissing. A key the key domain of a segment whose index could not be verified covers is answered by that failure, because a newer unverifiable segment may state the key or delete it.
//   - Bytes that do not match the manifest's segment digest, the index digest, the sorted key-set digest or the record checksum are ErrArchiveCorrupt.
//   - The newest statement's explicit tombstone answers not held without consulting an older segment.
func (a *archiveReadLocator) read(key string) ([]byte, bool, error) {
	located, err := a.locations()
	if err != nil {
		return nil, false, err
	}
	if !located.found {
		return nil, false, ErrOriginalMissing
	}
	statement, stated := located.statements[key]
	for _, broken := range located.broken {
		if !broken.segment.KeyDomain.states(key) {
			continue
		}
		if !stated || segmentNewer(broken.segment, statement.segment) {
			return nil, false, broken.err
		}
	}
	if !stated {
		return nil, false, ErrOriginalMissing
	}
	value, held, deleted, err := a.readInSegment(statement.segment, key)
	if err != nil {
		return nil, false, err
	}
	if deleted {
		return nil, false, nil
	}
	if !held {
		return nil, false, ErrOriginalMissing
	}
	return value, true, nil
}

// segmentNewer reports whether one manifest segment was filed after another, by the
// identity the archive numbers segments by.
func segmentNewer(left, right archiveSegment) bool {
	leftID, leftNamed := journalSegmentIDOf(left.SegmentID + journalSegmentNameSuffix)
	rightID, rightNamed := journalSegmentIDOf(right.SegmentID + journalSegmentNameSuffix)
	return leftNamed && rightNamed && leftID > rightID
}

// archiveSegmentsOf answers valid manifest segments newest first.
//   - Segment commit ranges SHALL be disjoint and ordered by segment id.
//   - A segment without a commit rank is ordered by id alone.
func archiveSegmentsOf(manifest *archiveManifest) ([]archiveSegment, error) {
	ids := make([]int64, 0, len(manifest.Segments))
	byID := make(map[int64]archiveSegment, len(manifest.Segments))
	for _, segment := range manifest.Segments {
		id, held := journalSegmentIDOf(segment.SegmentID + journalSegmentNameSuffix)
		if !held || journalSegmentLabelOf(id) != segment.SegmentID {
			return nil, archiveCorruptOf("the manifest states the segment %q", segment.SegmentID)
		}
		if _, stated := byID[id]; stated {
			return nil, archiveCorruptOf("two entries state the segment %s", segment.SegmentID)
		}
		span := segment.OffsetMap
		if span.FirstSeq >= 1 && span.LastSeq < span.FirstSeq {
			return nil, archiveCorruptOf("the manifest states the commits %d to %d of %s", span.FirstSeq, span.LastSeq, segment.SegmentID)
		}
		ids = append(ids, id)
		byID[id] = segment
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	segments := make([]archiveSegment, 0, len(ids))
	for _, id := range ids {
		segments = append(segments, byID[id])
	}
	for at := 1; at < len(segments); at++ {
		newer, older := segments[at-1].OffsetMap, segments[at].OffsetMap
		if newer.FirstSeq < 1 || older.LastSeq < 1 {
			continue
		}
		if newer.FirstSeq <= older.LastSeq {
			return nil, archiveCorruptOf("the manifest states %s from the commit %d beside %s, which states the commits to %d",
				segments[at-1].SegmentID, newer.FirstSeq, segments[at].SegmentID, older.LastSeq)
		}
	}
	return segments, nil
}

// archivedStatement is one key's newest archived statement: the segment that states it
// and the index entry that segment filed for it.
type archivedStatement struct {
	segment archiveSegment
	entry   journalSegmentIndexEntry
}

// brokenStatement is one segment whose index a location pass could not verify, beside
// the failure that named it.
type brokenStatement struct {
	segment archiveSegment
	err     error
}

// archiveLocations is the statement map one view holds of the archive generation it
// reads: for every key the segments it covered state, the newest statement they hold.
type archiveLocations struct {
	// found reports whether the generation states a manifest at all.
	found bool
	// statements maps each key to its newest archived statement.
	statements map[string]archivedStatement
	// covered names, by segment identity, the segments the map already states, each beside the whole statement a generation gave it.
	covered map[string]archiveSegment
	// broken names, newest first, the segments whose index the last pass could not verify.
	broken []brokenStatement
}

// stillStated reports whether the generation still states every segment the map covers.
func (l *archiveLocations) stillStated(segments []archiveSegment) bool {
	if len(l.covered) == 0 {
		return true
	}
	stated := make(map[string]struct{}, len(segments))
	for _, segment := range segments {
		stated[segment.SegmentID] = struct{}{}
	}
	for identity := range l.covered {
		if _, held := stated[identity]; !held {
			return false
		}
	}
	return true
}

// locations answers the statement map this view holds of the archive generation it
// reads, stating every segment the generation names.
//   - The map is built from the verified index of each segment and from no record inside it.
//   - The map of the generation a read last located against answers while that generation stands and names no broken segment, so a read adds nothing to it.
//   - A generation that states a segment exactly as the map already covers it adds nothing for it, so a move costs the segments it added. A segment a generation restates in any field is stated again, so a read verifies against the statement the manifest gives now and never against one it gave before.
//   - A generation that stops stating a segment the map covers rebuilds the map whole.
//   - A segment whose index a pass could not verify is named broken and is tried again by the next pass.
//   - Segments are stated oldest first and a later statement replaces an earlier one, so a key several segments rewrote answers its newest statement.
func (a *archiveReadLocator) locations() (*archiveLocations, error) {
	segments, found, err := a.segments()
	if err != nil {
		return nil, err
	}
	if located := a.located; located != nil && a.locatedFor == a.snapshot && len(located.broken) == 0 {
		return located, nil
	}
	located := a.located
	if located == nil || located.found != found || !located.stillStated(segments) {
		located = &archiveLocations{found: found, statements: map[string]archivedStatement{}, covered: map[string]archiveSegment{}}
	}
	located.broken = nil
	for at := len(segments) - 1; at >= 0; at-- {
		segment := segments[at]
		if covered, held := located.covered[segment.SegmentID]; held && covered == segment {
			continue
		}
		entries, err := a.segmentIndexEntries(segment)
		if err != nil {
			located.broken = append([]brokenStatement{{segment: segment, err: err}}, located.broken...)
			continue
		}
		for key, entry := range entries {
			located.statements[key] = archivedStatement{segment: segment, entry: entry}
		}
		located.covered[segment.SegmentID] = segment
	}
	a.located, a.locatedFor = located, a.snapshot
	return located, nil
}

// statements answers, for every key under prefix that the archive states, the newest
// statement it holds.
//   - The answer is the statement map's view of the prefix (see locations); no index is read for it.
//   - A segment whose index could not be verified refuses the listing by name, whatever the prefix.
func (a *archiveReadLocator) statements(prefix string) (map[string]archivedStatement, error) {
	located, err := a.locations()
	if err != nil {
		return nil, err
	}
	if len(located.broken) > 0 {
		return nil, located.broken[0].err
	}
	statements := make(map[string]archivedStatement, len(located.statements))
	for key, statement := range located.statements {
		if strings.HasPrefix(key, prefix) {
			statements[key] = statement
		}
	}
	return statements, nil
}

// keyStates answers the newest archived state of each key under prefix: true beside a
// held key and false beside a tombstone.
func (a *archiveReadLocator) keyStates(prefix string) (map[string]bool, error) {
	statements, err := a.statements(prefix)
	if err != nil {
		return nil, err
	}
	states := make(map[string]bool, len(statements))
	for key, statement := range statements {
		states[key] = !statement.entry.Deleted
	}
	return states, nil
}

// archiveFrame is one frame an archived segment's index attributes keys to: the byte of
// the segment's interval it starts at, the payload length and checksum its entries
// state, and the keys it locates. The frame is what an enumeration reads, because an
// index orders keys by name and the order inside one interval is the order its commits
// landed in.
type archiveFrame struct {
	// offset is the byte of the segment's log interval the frame starts at.
	offset int64
	// length is the byte length of the frame's payload, as its entries state it.
	length int
	// sum is the checksum of that payload, as its entries state it.
	sum uint32
	// keys are the keys the index attributes to this frame, in key order.
	keys []string
}

// archiveFramesOf answers the frames one archived segment's index attributes keys to,
// newest first, each with the keys it locates. Two entries that state one byte but
// different frame lengths or checksums name two frames at that byte, so the statement is
// refused instead of walked.
func archiveFramesOf(entries map[string]journalSegmentIndexEntry) ([]archiveFrame, error) {
	byOffset := make(map[int64]*archiveFrame, len(entries))
	for key, entry := range entries {
		frame, held := byOffset[entry.Offset]
		if !held {
			frame = &archiveFrame{offset: entry.Offset, length: entry.Length, sum: entry.Sum}
			byOffset[entry.Offset] = frame
		} else if frame.length != entry.Length || frame.sum != entry.Sum {
			return nil, archiveCorruptOf("the index states the frame at the byte %d as %d payload byte(s) of checksum %d beside %d of %d",
				entry.Offset, frame.length, frame.sum, entry.Length, entry.Sum)
		}
		frame.keys = append(frame.keys, key)
	}
	frames := make([]archiveFrame, 0, len(byOffset))
	for _, frame := range byOffset {
		sort.Strings(frame.keys)
		frames = append(frames, *frame)
	}
	sort.Slice(frames, func(i, j int) bool { return frames[i].offset > frames[j].offset })
	return frames, nil
}

// eachNewestFirst walks archived statements newest first and stops on false.
//   - A key is visited once, at its newest archived statement; tombstones are skipped.
//   - Values are read only when readValues stands.
//   - Segments behind the stop are not read.
func (a *archiveReadLocator) eachNewestFirst(ctx context.Context, readValues bool, visit func(key string, value []byte) (bool, error)) error {
	segments, found, err := a.segments()
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	seen := map[string]struct{}{}
	for _, segment := range segments {
		if err := ctx.Err(); err != nil {
			return err
		}
		stopped, err := a.eachSegmentNewestFirst(ctx, segment, readValues, seen, visit)
		if err != nil {
			return err
		}
		if stopped {
			return nil
		}
	}
	return nil
}

// eachSegmentNewestFirst walks one segment newest first and reports an early stop.
//   - The segment header and digest are verified before any frame answers.
//   - An index entry its frame does not carry is corruption.
func (a *archiveReadLocator) eachSegmentNewestFirst(ctx context.Context, segment archiveSegment, readValues bool, seen map[string]struct{}, visit func(key string, value []byte) (bool, error)) (bool, error) {
	file, _, headerBytes, err := a.openVerifiedSegment(segment)
	if err != nil {
		return false, err
	}
	defer file.Close()
	path := filepath.Join(a.root, journalSegmentDirName, segment.SegmentID+journalSegmentNameSuffix)
	entries, err := a.segmentIndexEntries(segment)
	if err != nil {
		return false, err
	}
	frames, err := archiveFramesOf(entries)
	if err != nil {
		return false, err
	}
	for _, frame := range frames {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		body := make([]byte, journalFrameHeaderBytes+frame.length)
		if _, err := file.ReadAt(body, headerBytes+frame.offset); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return false, fmt.Errorf("%w: the frame at the byte %d of %s", ErrArchiveMissing, frame.offset, path)
			}
			return false, archiveFaultOf(err, path)
		}
		payload, err := journalPayloadOf(body)
		if err != nil {
			return false, archiveCorruptOf("%s: %v", path, err)
		}
		if crc32.Checksum(payload, journalCRCTable) != frame.sum {
			return false, archiveCorruptOf("the index of %s states the checksum %d of the frame at the byte %d beside the %d its bytes carry",
				path, frame.sum, frame.offset, crc32.Checksum(payload, journalCRCTable))
		}
		at := headerBytes + frame.offset + journalFrameHeaderBytes
		spans, err := journalSpansAt(payload, at)
		if err != nil {
			return false, archiveCorruptOf("%s: %v", path, err)
		}
		if !journalRecordVersionReadable(spans.version) {
			return false, archiveCorruptOf("%s states the record version %d", path, spans.version)
		}
		more, err := a.walkFrameStatements(frame, entries, spans, payload, at, path, readValues, seen, visit)
		if err != nil || more {
			return more, err
		}
	}
	return false, nil
}

// walkFrameStatements walks the keys one frame states in the order the commit wrote
// them, and answers whether visit asked the walk to stop. A key is walked at its newest
// statement of the frame — the value of its last write, or the tombstone of a frame it
// deletes, which names nothing and hides every older interval.
//   - Every key the index attributes to this frame must be one the frame states, or the
//     statement and the bytes contradict each other and neither is served.
func (a *archiveReadLocator) walkFrameStatements(frame archiveFrame, entries map[string]journalSegmentIndexEntry, spans journalSpans, payload []byte, at int64, path string, readValues bool, seen map[string]struct{}, visit func(key string, value []byte) (bool, error)) (bool, error) {
	order := make([]string, 0, len(spans.puts))
	puts := make(map[string]journalValue, len(spans.puts))
	for at := len(spans.puts) - 1; at >= 0; at-- {
		put := spans.puts[at]
		if _, held := puts[put.key]; held {
			continue
		}
		order = append(order, put.key)
		puts[put.key] = put.value
	}
	deletes := make([]string, 0, len(spans.deletes))
	tombstones := make(map[string]struct{}, len(spans.deletes))
	for _, key := range spans.deletes {
		if _, held := tombstones[key]; !held {
			deletes = append(deletes, key)
		}
		tombstones[key] = struct{}{}
	}
	carried := make(map[string]bool, len(order)+len(deletes))
	for _, key := range order {
		entry, attributed := entries[key]
		if _, tombstoned := tombstones[key]; tombstoned || !attributed || entry.Offset != frame.offset || entry.Deleted {
			continue
		}
		carried[key] = false
		if _, walked := seen[key]; walked {
			continue
		}
		seen[key] = struct{}{}
		var value []byte
		if readValues {
			located, err := archiveValueOf(payload, at, puts[key], path, key)
			if err != nil {
				return false, err
			}
			value = located
		}
		more, err := visit(key, value)
		if err != nil {
			return false, err
		}
		if !more {
			return true, nil
		}
	}
	for _, key := range deletes {
		entry, attributed := entries[key]
		if !attributed || entry.Offset != frame.offset || !entry.Deleted {
			continue
		}
		carried[key] = true
		seen[key] = struct{}{}
	}
	for _, key := range frame.keys {
		tombstoned, held := carried[key]
		if !held || tombstoned != entries[key].Deleted {
			return false, archiveCorruptOf("%s states the key %q at a frame that does not carry it", path, key)
		}
	}
	return false, nil
}

// archiveValueOf answers the value one written key carries inside a frame payload, on
// the terms the point read answers it: the JSON token the write locates, or the bytes
// of a write that committed JSON null.
func archiveValueOf(payload []byte, at int64, found journalValue, path, key string) ([]byte, error) {
	if found.valueNull {
		return nil, nil
	}
	from := found.valueOffset - at
	to := from + int64(found.valueLength)
	if from < 0 || to > int64(len(payload)) {
		return nil, archiveCorruptOf("%s states the value of %q outside its frame", path, key)
	}
	var value []byte
	if err := json.Unmarshal(payload[from:to], &value); err != nil {
		return nil, archiveCorruptOf("%s states the value of %q: %v", path, key, err)
	}
	return value, nil
}

// openVerifiedSegment opens one manifest segment and checks its stat signature,
// header and whole-file digest before its index or records answer a read.
//   - The segment a move states is read from the file whose final name stands, or from the staged copy beside that name while the move that states it has not taken the name yet.
//   - The verified signature states the file the read answered, so the read after the move takes the name serves it again: the name is taken by a rename of that same file.
func (a *archiveReadLocator) openVerifiedSegment(segment archiveSegment) (file *os.File, header journalSegmentHeader, headerBytes int64, err error) {
	path := filepath.Join(a.root, journalSegmentDirName, segment.SegmentID+journalSegmentNameSuffix)
	file, read, err := openStatedArchiveFile(path)
	if err != nil {
		return nil, journalSegmentHeader{}, 0, err
	}
	defer func() {
		if err != nil {
			file.Close()
		}
	}()
	stat, err := file.Stat()
	if err != nil {
		return nil, journalSegmentHeader{}, 0, archiveFaultOf(err, read)
	}
	if stat.Size() != segment.Bytes {
		return nil, journalSegmentHeader{}, 0, archiveCorruptOf("%s holds %d byte(s) beside the %d the manifest states",
			read, stat.Size(), segment.Bytes)
	}
	header, headerBytes, err = journalSegmentHeaderOf(file, read)
	if err != nil {
		return nil, journalSegmentHeader{}, 0, archiveCorruptOf("%s", err)
	}
	if header.SegmentID != segment.SegmentID || header.Bytes != segment.Bytes-headerBytes {
		return nil, journalSegmentHeader{}, 0, archiveCorruptOf("%s states the segment %q of %d byte(s) beside the manifest's %q of %d",
			read, header.SegmentID, header.Bytes, segment.SegmentID, segment.Bytes)
	}
	signature := archiveFileSignature{size: stat.Size(), modTimeNano: stat.ModTime().UnixNano(), sha256: segment.SHA256}
	if a.verified[segment.SegmentID] != signature {
		digest, size, err := digestOfOpenArchiveFile(file)
		if err != nil {
			return nil, journalSegmentHeader{}, 0, archiveFaultOf(err, read)
		}
		if size != segment.Bytes || digest != segment.SHA256 {
			return nil, journalSegmentHeader{}, 0, archiveCorruptOf("%s holds %d byte(s) %s beside the %d %s the manifest states",
				read, size, digest, segment.Bytes, segment.SHA256)
		}
		a.verified[segment.SegmentID] = signature
	}
	return file, header, headerBytes, nil
}

// digestOfOpenArchiveFile answers the canonical digest and byte count of the bytes one
// open archive file holds, hashed through the file itself rather than the name it was
// opened under: a move that takes a staged name renames the file this handle already
// names, so the bytes hashed here are the bytes the read opened.
func digestOfOpenArchiveFile(file *os.File) (string, int64, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	sum := sha256.New()
	written, err := io.Copy(sum, file)
	if err != nil {
		return "", 0, err
	}
	return "sha256:" + hex.EncodeToString(sum.Sum(nil)), written, nil
}

// openStatedArchiveFile opens the file one manifest-stated name answers now and reports
// the name it was read under: the final name, or the staged name beside it while the move
// that states the file has not taken that name.
//   - The staged name answers only beside an absent final name, so a copy no statement needs never displaces the file the statement names.
//   - A staged copy is answered on the terms the final name is: the caller verifies its byte count, header and digest against the statement before any byte of it answers.
//   - Both names absent is ErrArchiveMissing, the statement naming a file the archive does not hold.
func openStatedArchiveFile(path string) (*os.File, string, error) {
	file, err := os.Open(path)
	if err == nil {
		return file, path, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, path, archiveFaultOf(err, path)
	}
	staged := path + journalSegmentTempSuffix
	file, stagedErr := os.Open(staged)
	if stagedErr != nil {
		if errors.Is(stagedErr, os.ErrNotExist) {
			return nil, path, fmt.Errorf("%w: %s", ErrArchiveMissing, path)
		}
		return nil, path, archiveFaultOf(stagedErr, staged)
	}
	return file, staged, nil
}

// readInSegment answers the value key's newest write carries inside one archived
// segment, whether the segment states no entry for the key, and whether its newest
// entry is a tombstone.
//   - The file, its header, its byte count and its digest are checked against the manifest before a record inside it answers.
//   - A key the segment's verified index does not state answers without opening the segment, so a read that tries older segments one by one pays a file open only for the segment that holds the key.
//   - The record is verified by its frame checksum and by the checksum its index entry states, and a tombstone answers only from a frame that deletes its key.
func (a *archiveReadLocator) readInSegment(segment archiveSegment, key string) ([]byte, bool, bool, error) {
	entries, err := a.segmentIndexEntries(segment)
	if err != nil {
		return nil, false, false, err
	}
	entry, stated := entries[key]
	if !stated {
		return nil, false, false, nil
	}
	file, _, headerBytes, err := a.openVerifiedSegment(segment)
	if err != nil {
		return nil, false, false, err
	}
	defer file.Close()
	path := filepath.Join(a.root, journalSegmentDirName, segment.SegmentID+journalSegmentNameSuffix)
	frame := make([]byte, journalFrameHeaderBytes+entry.Length)
	if _, err := file.ReadAt(frame, headerBytes+entry.Offset); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, false, false, fmt.Errorf("%w: the record of %s at the byte %d of %s",
				ErrArchiveMissing, key, entry.Offset, path)
		}
		return nil, false, false, archiveFaultOf(err, path)
	}
	payload, err := journalPayloadOf(frame)
	if err != nil {
		return nil, false, false, archiveCorruptOf("%s", err)
	}
	if crc32.Checksum(payload, journalCRCTable) != entry.Sum {
		return nil, false, false, archiveCorruptOf("the index of %s states the checksum %d of the record of %q beside the %d its bytes carry",
			path, entry.Sum, key, crc32.Checksum(payload, journalCRCTable))
	}
	at := headerBytes + entry.Offset + journalFrameHeaderBytes
	spans, err := journalSpansAt(payload, at)
	if err != nil {
		return nil, false, false, archiveCorruptOf("%s: %v", path, err)
	}
	if !journalRecordVersionReadable(spans.version) {
		return nil, false, false, archiveCorruptOf("%s states the record version %d", path, spans.version)
	}
	if entry.Deleted {
		for _, deleteKey := range spans.deletes {
			if deleteKey == key {
				return nil, false, true, nil
			}
		}
		return nil, false, false, archiveCorruptOf("%s states %q deleted at a frame that does not delete it", path, key)
	}
	located := false
	var found journalValue
	for _, put := range spans.puts {
		if put.key == key {
			found, located = put.value, true
		}
	}
	if !located {
		return nil, false, false, archiveCorruptOf("%s states the key %q at a frame that does not carry it", path, key)
	}
	value, err := archiveValueOf(payload, at, found, path, key)
	if err != nil {
		return nil, false, false, err
	}
	return value, true, false, nil
}

// segmentIndexEntries answers the index one manifest segment states, verified against
// its index digest, entry count, segment header, commit ranks, cut and complete key
// domain.
//   - An index path outside the archive segment directory, a frame this build does not place and an index statement the manifest contradicts are ErrArchiveCorrupt.
//   - The cut the manifest states is located in the index alone: a cut no checkpoint key names, or one named at a frame beside the manifest's offset, is corruption.
//   - An index this view verified for the same statement over the same file answers from that verification, so a repeated miss reads, hashes, decodes and checks no index a read before it already checked.
//   - The index and the segment header are read from the file each stated name answers now: the name itself, or the staged copy beside it while the move that states the file has not taken that name yet.
//   - An index read from a staged copy answers that read alone, because the file a later read questions is the one its stated name holds then.
//   - The entries a caller receives are the ones this view holds, so a caller ranges them and changes none.
func (a *archiveReadLocator) segmentIndexEntries(segment archiveSegment) (map[string]journalSegmentIndexEntry, error) {
	name := segment.OffsetMap.IndexPath
	if name == "" || filepath.Base(name) != name {
		return nil, archiveCorruptOf("the manifest states the index %q of %s", name, segment.SegmentID)
	}
	path := filepath.Join(a.root, journalSegmentDirName, name)
	held, err := archiveFileSlotAt(path)
	if err != nil {
		return nil, archiveFaultOf(err, path)
	}
	if entries, stated := a.heldIndexEntries(segment, path, held); stated {
		return entries, nil
	}
	indexFile, indexRead, err := openStatedArchiveFile(path)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(indexFile)
	indexFile.Close()
	if err != nil {
		return nil, archiveFaultOf(err, indexRead)
	}
	if digestOf(body) != segment.OffsetMap.IndexSHA256 {
		return nil, archiveCorruptOf("%s does not match the digest the manifest states", indexRead)
	}
	segmentPath := archiveSegmentPathOf(a.root, segment.SegmentID)
	segmentFile, segmentRead, err := openStatedArchiveFile(segmentPath)
	if err != nil {
		return nil, err
	}
	header, headerBytes, err := journalSegmentHeaderOf(segmentFile, segmentRead)
	segmentFile.Close()
	if err != nil {
		return nil, archiveCorruptOf("%s", err)
	}
	if header.SegmentID != segment.SegmentID || header.Bytes != segment.Bytes-headerBytes {
		return nil, archiveCorruptOf("%s states the segment %q of %d byte(s) beside the manifest's %q of %d",
			segmentRead, header.SegmentID, header.Bytes, segment.SegmentID, segment.Bytes)
	}
	if header.FirstSeq != segment.OffsetMap.FirstSeq || header.LastSeq != segment.OffsetMap.LastSeq {
		return nil, archiveCorruptOf("%s states the commits %d to %d beside the manifest's %d to %d",
			segmentRead, header.FirstSeq, header.LastSeq, segment.OffsetMap.FirstSeq, segment.OffsetMap.LastSeq)
	}
	if header.CutPartition != segment.Cut.Partition || header.CutSeq != segment.Cut.Seq {
		return nil, archiveCorruptOf("%s states the cut at the partition %d seq %d beside the manifest's %d seq %d",
			segmentRead, header.CutPartition, header.CutSeq, segment.Cut.Partition, segment.Cut.Seq)
	}
	if segment.KeyDomain.Partition != header.CutPartition {
		return nil, archiveCorruptOf("the manifest states the key domain of %s at the partition %d beside the header's %d",
			segment.SegmentID, segment.KeyDomain.Partition, header.CutPartition)
	}
	entries, stated := parseSegmentIndex(body, segment.SegmentID, header.Bytes)
	if !stated {
		return nil, archiveCorruptOf("%s states no index this build places", path)
	}
	if len(entries) != segment.OffsetMap.FrameCount {
		return nil, archiveCorruptOf("%s states %d entries beside the %d the manifest states",
			path, len(entries), segment.OffsetMap.FrameCount)
	}
	domain := archiveKeyDomainOf(header.CutPartition, entries)
	if domain.FirstKey != segment.KeyDomain.FirstKey || domain.LastKey != segment.KeyDomain.LastKey || domain.KeysSHA != segment.KeyDomain.KeysSHA {
		return nil, archiveCorruptOf("%s states the key domain %+v beside the manifest's %+v", path, domain, segment.KeyDomain)
	}
	cutStated := false
	for key, entry := range entries {
		partition, seq, checkpoint, valid := checkpointCutOfKey(key)
		if !checkpoint || !valid || partition != segment.Cut.Partition || seq != segment.Cut.Seq {
			continue
		}
		cutStated = true
		if entry.Offset != segment.Cut.FrameOffset {
			return nil, archiveCorruptOf("%s states the cut at the partition %d seq %d in the frame at the byte %d beside the manifest's %d",
				path, segment.Cut.Partition, segment.Cut.Seq, entry.Offset, segment.Cut.FrameOffset)
		}
	}
	if !cutStated {
		return nil, archiveCorruptOf("%s states the cut at the partition %d seq %d in no checkpoint key",
			path, segment.Cut.Partition, segment.Cut.Seq)
	}
	if indexRead == path {
		a.holdIndexEntries(segment, path, held, entries)
	}
	return entries, nil
}

// heldIndexEntries answers the entries this view verified for one segment's index, when
// the manifest states the same statement and the path holds the file the index was read
// from.
//   - The path and digest the manifest states are what the entries were verified against, so an entry answers only the statement it was verified for.
//   - The file the path held is what states the bytes did not change: the same file of the same byte count written at the same moment answers the entries it stated, and an index replaced at its path or rewritten in place does not.
func (a *archiveReadLocator) heldIndexEntries(segment archiveSegment, path string, now archiveFileSlot) (map[string]journalSegmentIndexEntry, bool) {
	stated, held := a.indexes[segment.SegmentID]
	if !held || stated.path != path || stated.sha256 != segment.OffsetMap.IndexSHA256 {
		return nil, false
	}
	if !stated.file.holds(now) {
		return nil, false
	}
	return stated.entries, true
}

// holdIndexEntries states the entries one verified index answered, beside the file the
// path held when they were read.
//   - A path this view holds no file for is not stated: the entries answer this read alone, and the read after it reads the file again.
func (a *archiveReadLocator) holdIndexEntries(segment archiveSegment, path string, held archiveFileSlot, entries map[string]journalSegmentIndexEntry) {
	if held.file == nil {
		return
	}
	if a.indexes == nil {
		a.indexes = make(map[string]archiveIndexSnapshot)
	}
	a.indexes[segment.SegmentID] = archiveIndexSnapshot{
		path:    path,
		sha256:  segment.OffsetMap.IndexSHA256,
		file:    held,
		entries: entries,
	}
}

// archiveFaultOf answers the error one archive file raised: a file the statement names
// and the archive does not hold is ErrArchiveMissing, and any other failure to read it
// is ErrArchiveCorrupt.
func archiveFaultOf(err error, path string) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrArchiveMissing, path)
	}
	return fmt.Errorf("%w: read %s: %w", ErrArchiveCorrupt, path, err)
}

// archiveCorruptOf answers the named corruption one statement of the archive carries,
// formatted with the given message.
func archiveCorruptOf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrArchiveCorrupt}, args...)...)
}
