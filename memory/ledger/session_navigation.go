// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
//
// The navigation of one session's history log. A key the active WAL states no entry
// for is located in the frames the history log carries: the walk enters at the newest
// frame and stops at the first frame that states the key, so one read costs the
// frames in front of the statement it answers and never a table of every key the log
// holds. Frame headers and key spans are streamed without retaining whole-file frame
// payloads in memory, and point reads fetch only the target value span via ReadAt.
package ledger

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"strings"
)

// historyFrame is one whole, checksummed frame of a history log: its byte bounds
// and either raw payload (for in-memory frame slices) or pre-parsed record spans
// (for streamed file frames that release their payload buffer immediately).
type historyFrame struct {
	begin, end  int64
	payload     []byte
	spans       journalSpans
	spansParsed bool
}

// historyFrameWalk is what one walk over the bytes of a history log states: the whole
// frames it read, the byte the last of them ends at, the file size walked, and any
// mid-log frame corruption encountered.
type historyFrameWalk struct {
	whole    []historyFrame
	complete int64
	fileSize int64
	damage   error
}

// readHistoryFrames walks the frames an in-memory history buffer states from its front.
func readHistoryFrames(body []byte, path string) historyFrameWalk {
	walk := historyFrameWalk{whole: make([]historyFrame, 0, 16), fileSize: int64(len(body))}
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

// cloneJournalSpans detaches all key strings from the temporary frame buffer so
// the frame payload slice is never pinned in memory by the navigation index.
func cloneJournalSpans(spans journalSpans) journalSpans {
	puts := make([]journalPutSpan, len(spans.puts))
	for i, put := range spans.puts {
		puts[i] = journalPutSpan{key: strings.Clone(put.key), value: put.value}
	}
	deletes := make([]string, len(spans.deletes))
	for i, del := range spans.deletes {
		deletes[i] = strings.Clone(del)
	}
	return journalSpans{
		version:       spans.version,
		committedAtNS: spans.committedAtNS,
		puts:          puts,
		deletes:       deletes,
	}
}

// streamHistoryFrames scans history.log frame by frame without holding the file
// body in memory. Every valid frame's CRC and record spans are verified while its
// payload buffer is discarded immediately after extracting key and offset metadata.
func streamHistoryFrames(path string) (historyFrameWalk, error) {
	file, err := os.Open(path)
	if err != nil {
		return historyFrameWalk{}, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return historyFrameWalk{}, err
	}
	size := info.Size()
	walk := historyFrameWalk{whole: make([]historyFrame, 0, 16), fileSize: size}
	var header [journalFrameHeaderBytes]byte
	offset := int64(0)
	for offset < size {
		if size-offset < journalFrameHeaderBytes {
			return walk, nil
		}
		if _, err := file.ReadAt(header[:], offset); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return walk, nil
			}
			return walk, err
		}
		length := int64(binary.BigEndian.Uint32(header[0:4]))
		sum := binary.BigEndian.Uint32(header[4:8])
		if length == 0 && sum == 0 {
			return walk, nil
		}
		if length > journalMaxFrameBytes {
			walk.damage = archiveCorruptOf("the history log %s states a frame of %d byte(s) at the byte %d beside the %d-byte bound",
				path, length, offset, journalMaxFrameBytes)
			return walk, nil
		}
		if size-offset-journalFrameHeaderBytes < length {
			return walk, nil
		}
		payload := make([]byte, length)
		if _, err := file.ReadAt(payload, offset+journalFrameHeaderBytes); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return walk, nil
			}
			return walk, err
		}
		if carried := crc32.Checksum(payload, journalCRCTable); carried != sum {
			walk.damage = archiveCorruptOf("the history log %s states the checksum %d of the frame at the byte %d beside the %d its bytes carry",
				path, sum, offset, carried)
			return walk, nil
		}
		end := offset + journalFrameHeaderBytes + length
		rawSpans, err := journalSpansAt(payload, offset+journalFrameHeaderBytes)
		if err != nil {
			walk.damage = archiveCorruptOf("the history log %s states the record at the byte %d: %v", path, offset, err)
			return walk, nil
		}
		if !journalRecordVersionReadable(rawSpans.version) {
			walk.damage = archiveCorruptOf("the history log %s states the record version %d at the byte %d", path, rawSpans.version, offset)
			return walk, nil
		}
		walk.whole = append(walk.whole, historyFrame{
			begin:       offset,
			end:         end,
			spans:       cloneJournalSpans(rawSpans),
			spansParsed: true,
		})
		walk.complete = end
		offset = end
	}
	return walk, nil
}

// historySnapshot is one generation of a session's history log: the file slot
// and the lightweight frame metadata (offsets and key spans, zero payload bytes).
type historySnapshot struct {
	slot   archiveFileSlot
	frames []historyFrame
}

// fresh reports whether the file the frames were read from still holds what it held.
func (s *historySnapshot) fresh(now archiveFileSlot) bool {
	return s.slot.holds(now)
}

// historyLocation is one key's newest statement in a session's history log.
type historyLocation struct {
	path       string
	begin, end int64
	put        journalPutSpan
	value      []byte
	deleted    bool
}

// historyNavigation locates the statements one session's history log carries by
// frame and value byte spans, reading individual values on demand via ReadAt.
type historyNavigation struct {
	path        string
	writeRights bool
	notice      *string
	snapshot    *historySnapshot
	statements  map[string]historyLocation
	misses      map[string]struct{}
}

// generation answers the frame spans the history file states now. Mid-file frame
// corruption (walk.damage != nil) never truncates the file and returns ErrArchiveCorrupt;
// an unfinished trailing frame (walk.damage == nil && walk.complete < walk.fileSize)
// is truncated only when writeRights holds.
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
	walk, err := streamHistoryFrames(n.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrArchiveMissing, n.path)
		}
		return nil, err
	}
	if walk.damage != nil {
		return nil, walk.damage
	}
	if walk.complete < walk.fileSize {
		msg := fmt.Sprintf("the history log %s ends in a frame its writer did not finish at the byte %d: %d byte(s) past the last complete frame are cut",
			n.path, walk.complete, walk.fileSize-walk.complete)
		if n.writeRights {
			if err := os.Truncate(n.path, walk.complete); err != nil {
				return nil, fmt.Errorf("tagent: cut the torn tail of the history log %s: %w", n.path, err)
			}
			if n.notice != nil {
				*n.notice = msg
			}
			if refreshed, slotErr := archiveFileSlotAt(n.path); slotErr == nil {
				now = refreshed
			}
		}
	}
	n.snapshot = &historySnapshot{slot: now, frames: walk.whole}
	n.statements = nil
	n.misses = nil
	return n.snapshot, nil
}

// locate answers the newest statement metadata one key's history records carry.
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

// statementIn answers the span metadata one frame carries for a key without
// keeping the value bytes resident in the navigation cache.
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
		if !put.value.valueNull {
			from := put.value.valueOffset
			to := from + int64(put.value.valueLength)
			if from < frame.begin+journalFrameHeaderBytes || to > frame.end {
				return historyLocation{}, false, archiveCorruptOf("the history log %s states the value of %q outside its frame at the byte %d", n.path, put.key, frame.begin)
			}
		}
		stated, location.deleted, location.put = true, false, put
	}
	for _, deleted := range spans.deletes {
		if deleted == key {
			stated, location.deleted, location.put = true, true, journalPutSpan{}
		}
	}
	if !stated {
		return historyLocation{}, false, nil
	}
	if !location.deleted {
		val, err := readLocationValue(n.path, frame.begin, frame.end, location.put)
		if err != nil {
			return historyLocation{}, false, err
		}
		location.value = val
	}
	return location, true, nil
}

// readLocationValue fetches and decodes only the target value span from disk via ReadAt.
func readLocationValue(path string, begin, end int64, put journalPutSpan) ([]byte, error) {
	if put.value.valueNull {
		return nil, nil
	}
	from := put.value.valueOffset
	to := from + int64(put.value.valueLength)
	if from < begin+journalFrameHeaderBytes || to > end || put.value.valueLength < 0 {
		return nil, archiveCorruptOf("the history log %s states the value of %q outside its frame at the byte %d", path, put.key, begin)
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrArchiveMissing, path)
		}
		return nil, err
	}
	defer file.Close()

	raw := make([]byte, put.value.valueLength)
	if _, err := file.ReadAt(raw, from); err != nil {
		return nil, archiveCorruptOf("the history log %s could not read %q at the byte %d: %v", path, put.key, begin, err)
	}
	var decoded []byte
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, archiveCorruptOf("the history log %s states %q at the byte %d: %v", path, put.key, begin, err)
	}
	return decoded, nil
}

// eachNewestFirst walks the held keys the current generation states, newest frame
// first, reading each visited value span on demand via ReadAt.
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
			value, err := readLocationValue(n.path, frame.begin, frame.end, put)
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

// historySpansOf returns pre-parsed spans for streamed frames or parses in-memory frames.
func historySpansOf(frame historyFrame, path string) (journalSpans, error) {
	if frame.spansParsed {
		return frame.spans, nil
	}
	spans, err := journalSpansAt(frame.payload, frame.begin+journalFrameHeaderBytes)
	if err != nil {
		return journalSpans{}, archiveCorruptOf("the history log %s states the record at the byte %d: %v", path, frame.begin, err)
	}
	if !journalRecordVersionReadable(spans.version) {
		return journalSpans{}, archiveCorruptOf("the history log %s states the record version %d at the byte %d", path, spans.version, frame.begin)
	}
	return spans, nil
}
