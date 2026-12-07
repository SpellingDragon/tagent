// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
//
// The navigation of one session's history log. A key the active WAL states no entry
// for is located in the frames the history log carries: the walk enters at the newest
// frame and stops at the first frame that states the key, so one read costs the
// frames in front of the statement it answers and never a table of every key the log
// holds. The frames of one generation are decoded once and serve every read of that
// generation, and the generation is the history file itself: a write, a rewrite in
// place or a rename states the next one, so the read after it reads the file again.
package ledger

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
)

// historyFrame is one whole, checksummed frame of a history log as a read decoded it:
// the bytes of the log it spans and the record those bytes carry.
type historyFrame struct {
	// begin and end are the log bytes the whole frame spans, its header included.
	begin, end int64
	// payload is the record the frame carries, its header cut off. The value spans a
	// record states are offsets of the log, so begin places them inside the payload.
	payload []byte
}

// historyFrameWalk is what one walk over the bytes of a history log states: the whole
// frames it read, the byte the last of them ends at, and the frame this build cannot
// read.
type historyFrameWalk struct {
	// whole are the frames the bytes state, oldest first.
	whole []historyFrame
	// complete is the byte the last whole frame ends at: the bytes past it are a tail
	// no writer of this build states whole.
	complete int64
	// damage is the frame this build cannot read as a record of its own, nil beside a
	// log whose last frame is merely unfinished.
	damage error
}

// readHistoryFrames walks the frames one history log states from its front.
//   - A tail shorter than the frame it declares, and a tail that declares no frame at all, are the append a writer did not finish: the frames before it stand and the tail answers nothing.
//   - A frame whose declared payload the bytes hold whole beside a checksum they do not match, and one that declares more bytes than the frame bound, are ErrArchiveCorrupt: no writer of this build states such a frame, so the bytes are damaged rather than unfinished.
//   - A frame whose record this build cannot read stops the walk at it, so no frame behind the damaged one is served beside it.
func readHistoryFrames(body []byte, path string) historyFrameWalk {
	walk := historyFrameWalk{whole: make([]historyFrame, 0, 16)}
	offset := int64(0)
	for offset < int64(len(body)) {
		if int64(len(body))-offset < journalFrameHeaderBytes {
			return walk
		}
		length := int64(binary.BigEndian.Uint32(body[offset : offset+4]))
		sum := binary.BigEndian.Uint32(body[offset+4 : offset+8])
		if length == 0 && sum == 0 {
			return walk
		}
		if length > journalMaxFrameBytes {
			walk.damage = archiveCorruptOf("the history log %s states a frame of %d byte(s) at the byte %d beside the %d-byte bound",
				path, length, offset, journalMaxFrameBytes)
			return walk
		}
		if int64(len(body))-offset-journalFrameHeaderBytes < length {
			return walk
		}
		end := offset + journalFrameHeaderBytes + length
		payload := body[offset+journalFrameHeaderBytes : end]
		if carried := crc32.Checksum(payload, journalCRCTable); carried != sum {
			walk.damage = archiveCorruptOf("the history log %s states the checksum %d of the frame at the byte %d beside the %d its bytes carry",
				path, sum, offset, carried)
			return walk
		}
		walk.whole = append(walk.whole, historyFrame{begin: offset, end: end, payload: payload})
		walk.complete = end
		offset = end
	}
	return walk
}

// historySnapshot is one generation of a session's history log as a read decoded it:
// the file the path held before those bytes were read, beside the frames its bytes
// state, oldest first.
type historySnapshot struct {
	// slot is the file the path held when the frames were read.
	//   - It states what the path held before the bytes were read, so a file renamed,
	//     replaced or rewritten after that read is read again by the next read rather
	//     than served as the generation behind it.
	slot archiveFileSlot
	// frames are the whole frames the file stated, oldest first.
	frames []historyFrame
}

// fresh reports whether the file the frames were read from still holds what it held.
func (s *historySnapshot) fresh(now archiveFileSlot) bool {
	return s.slot.holds(now)
}

// historyLocation is one key's newest statement in a session's history log: the
// statement itself beside the position of the frame that carries it.
type historyLocation struct {
	// path is the history file the frame was read from.
	path string
	// begin and end are the log bytes that frame spans.
	begin, end int64
	// value is the bytes the newest statement wrote, nil beside a withdrawal.
	value []byte
	// deleted reports that the newest statement withdraws the key, so no frame behind
	// it answers the read.
	deleted bool
}

// historyNavigation locates the statements one session's history log carries.
//   - The frames are read when the file the last read answered from holds something else, and the snapshot answers every read of the same generation: a key several reads ask about costs no second walk of frames already decoded.
//   - The keys the current generation answered are held beside the keys it states nothing of, so a repeated read costs one probe and no walk. Both sets follow the keys this process asked for and never the keys the log holds: a history of any size costs the process no resident key table.
//   - Every read names its failure instead of answering the key as one no statement carries: a stated file this view does not hold is ErrArchiveMissing, and bytes no frame of this build states are ErrArchiveCorrupt.
type historyNavigation struct {
	// path is the history file every frame is read from.
	path string
	// snapshot is the generation this navigation last read, nil before its first read.
	snapshot *historySnapshot
	// statements maps each key the current generation states to the statement it
	// answers.
	statements map[string]historyLocation
	// misses names the keys the current generation states no statement of.
	misses map[string]struct{}
}

// generation answers the frames the history file states now, reading the file when the
// generation this navigation holds answers nothing for it. The caller holds the
// view's lock.
//   - A path that holds no file is ErrArchiveMissing: this range states a history log,
//     so the absence of its bytes is a file the read does not hold and never a record
//     the range never wrote.
func (n *historyNavigation) generation() (*historySnapshot, error) {
	now, err := archiveFileSlotAt(n.path)
	if err != nil {
		return nil, archiveFaultOf(err, n.path)
	}
	if held := n.snapshot; held != nil && held.fresh(now) {
		return held, nil
	}
	if now.file == nil {
		return nil, fmt.Errorf("%w: %s", ErrArchiveMissing, n.path)
	}
	body, err := os.ReadFile(n.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrArchiveMissing, n.path)
	}
	if err != nil {
		return nil, archiveFaultOf(err, n.path)
	}
	walk := readHistoryFrames(body, n.path)
	if walk.damage != nil {
		return nil, walk.damage
	}
	n.snapshot = &historySnapshot{slot: now, frames: walk.whole}
	n.statements = nil
	n.misses = nil
	return n.snapshot, nil
}

// locate answers the newest statement one key's history records carry, and whether the
// generation states one at all. The caller holds the view's lock.
//   - A key the generation states nothing of answers as not stated: the range states a
//     history log, so a key no frame carries is a key no record moved out of its WAL.
func (n *historyNavigation) locate(key string) (historyLocation, bool, error) {
	snapshot, err := n.generation()
	if err != nil {
		return historyLocation{}, false, err
	}
	if statement, held := n.statements[key]; held {
		return statement, true, nil
	}
	if _, missed := n.misses[key]; missed {
		return historyLocation{}, false, nil
	}
	for at := len(snapshot.frames) - 1; at >= 0; at-- {
		statement, stated, err := n.statementIn(snapshot.frames[at], key)
		if err != nil {
			return historyLocation{}, false, err
		}
		if !stated {
			continue
		}
		if n.statements == nil {
			n.statements = make(map[string]historyLocation)
		}
		n.statements[key] = statement
		return statement, true, nil
	}
	if n.misses == nil {
		n.misses = make(map[string]struct{})
	}
	n.misses[key] = struct{}{}
	return historyLocation{}, false, nil
}

// statementIn answers the statement one frame carries for a key: the value of its last
// write inside that frame, or the withdrawal the frame filed for it.
//   - A frame whose record this build cannot read, and one whose record places a value
//     outside the frame, are ErrArchiveCorrupt.
func (n *historyNavigation) statementIn(frame historyFrame, key string) (historyLocation, bool, error) {
	spans, err := historySpansOf(frame, n.path)
	if err != nil {
		return historyLocation{}, false, err
	}
	location := historyLocation{path: n.path, begin: frame.begin, end: frame.end}
	stated := false
	for _, put := range spans.puts {
		if put.key != key {
			continue
		}
		stated, location.deleted = true, false
		value, err := historyValueOf(frame, put, n.path)
		if err != nil {
			return historyLocation{}, false, err
		}
		location.value = value
	}
	for _, deleted := range spans.deletes {
		if deleted == key {
			stated, location.deleted, location.value = true, true, nil
		}
	}
	if !stated {
		return historyLocation{}, false, nil
	}
	return location, true, nil
}

// eachNewestFirst walks the held keys the current generation states, newest frame first
// and, inside one frame, the last write of a key before the writes it replaced, and it
// stops where visit answers false.
//   - A key is named once, at its newest statement of the generation, and a key whose newest statement withdraws it is named by no walk.
//   - A key the given snapshot already names is skipped, so one key is answered once across the active WAL and the history behind it.
func (n *historyNavigation) eachNewestFirst(stated func(key string) bool, visit func(key string, value []byte) (bool, error)) error {
	generation, err := n.generation()
	if err != nil {
		return err
	}
	seen := map[string]struct{}{}
	for at := len(generation.frames) - 1; at >= 0; at-- {
		frame := generation.frames[at]
		spans, err := historySpansOf(frame, n.path)
		if err != nil {
			return err
		}
		withdrawn := make(map[string]struct{}, len(spans.deletes))
		for _, deleted := range spans.deletes {
			withdrawn[deleted] = struct{}{}
		}
		for inner := len(spans.puts) - 1; inner >= 0; inner-- {
			put := spans.puts[inner]
			if _, repeated := seen[put.key]; repeated {
				continue
			}
			seen[put.key] = struct{}{}
			if stated(put.key) {
				continue
			}
			if _, deleted := withdrawn[put.key]; deleted {
				continue
			}
			value, err := historyValueOf(frame, put, n.path)
			if err != nil {
				return err
			}
			more, err := visit(put.key, value)
			if err != nil || !more {
				return err
			}
		}
		for key := range withdrawn {
			seen[key] = struct{}{}
		}
	}
	return nil
}

// historySpansOf answers the index material one frame's record states, and names the
// frame as corruption when this build cannot read that record.
func historySpansOf(frame historyFrame, path string) (journalSpans, error) {
	spans, err := journalSpansAt(frame.payload, frame.begin+journalFrameHeaderBytes)
	if err != nil {
		return journalSpans{}, archiveCorruptOf("the history log %s states the record at the byte %d: %v", path, frame.begin, err)
	}
	if !journalRecordVersionReadable(spans.version) {
		return journalSpans{}, archiveCorruptOf("the history log %s states the record version %d at the byte %d", path, spans.version, frame.begin)
	}
	return spans, nil
}

// historyValueOf answers the value one write of a frame carries, at the byte span the
// record places it in.
func historyValueOf(frame historyFrame, put journalPutSpan, path string) ([]byte, error) {
	if put.value.valueNull {
		return nil, nil
	}
	from := put.value.valueOffset - frame.begin - journalFrameHeaderBytes
	to := from + int64(put.value.valueLength)
	if from < 0 || to > int64(len(frame.payload)) {
		return nil, archiveCorruptOf("the history log %s states the value of %q outside its frame at the byte %d", path, put.key, frame.begin)
	}
	var decoded []byte
	if err := json.Unmarshal(frame.payload[from:to], &decoded); err != nil {
		return nil, archiveCorruptOf("the history log %s states %q at the byte %d: %v", path, put.key, frame.begin, err)
	}
	return decoded, nil
}
