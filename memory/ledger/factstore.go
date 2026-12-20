package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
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
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

const (
	// factFrameFixedBytes is the fixed prefix of one frame: magic, total length
	// and header length.
	factFrameFixedBytes = 12
	// factFrameMinBytes is the smallest frame this build accepts: fixed prefix,
	// a minimal JSON header and the trailing CRC32C word.
	factFrameMinBytes = factFrameFixedBytes + 2 + 4
	// factFrameMaxBytes bounds one frame, so a damaged length field cannot make
	// the reader allocate an unbounded span.
	factFrameMaxBytes = 64 << 20
	// factMaxHeaderBytes bounds one frame header.
	factMaxHeaderBytes = 8 << 20
)

// factFrameMagic is the four-byte marker every frame starts with.
var factFrameMagic = [4]byte{'T', 'G', 'F', 'S'}

// factCRCTable is the Castagnoli CRC32C checksum table of the frame format.
var factCRCTable = crc32.MakeTable(crc32.Castagnoli)

// ErrFactFrameTooLarge reports one record whose encoded frame exceeds the
// frame bound before any byte of it is written.
var ErrFactFrameTooLarge = errors.New("memory: fact frame exceeds the frame bound")

// factWireHeader is the JSON header stored inline in one frame. Scope is
// carried by the directory the log belongs to and restored on read.
type factWireHeader struct {
	ID            event.EventID     `json:"id"`
	Seq           int64             `json:"seq"`
	Timestamp     time.Time         `json:"timestamp"`
	Type          string            `json:"type"`
	PayloadSHA256 string            `json:"payload_sha256"`
	BodyLen       int64             `json:"body_len"`
	Summary       string            `json:"summary,omitempty"`
	Meta          map[string]string `json:"meta"`
	CausationID   event.EventID     `json:"causation_id,omitempty"`
	CorrelationID string            `json:"correlation_id,omitempty"`
}

// wireHeaderOf converts one fact header to its stored JSON form.
func wireHeaderOf(header durable.FactHeader) factWireHeader {
	return factWireHeader{
		ID:            header.ID,
		Seq:           header.Seq,
		Timestamp:     header.Timestamp,
		Type:          header.Type,
		PayloadSHA256: header.PayloadSHA256,
		BodyLen:       header.BodyLen,
		Summary:       header.Summary,
		Meta:          header.Meta,
		CausationID:   header.CausationID,
		CorrelationID: header.CorrelationID,
	}
}

// headerOfWire converts one stored JSON header back to a fact header for scope.
func headerOfWire(wire factWireHeader, scope durable.Scope) durable.FactHeader {
	return durable.FactHeader{
		ID:            wire.ID,
		Scope:         scope,
		Seq:           wire.Seq,
		Timestamp:     wire.Timestamp,
		Type:          wire.Type,
		PayloadSHA256: wire.PayloadSHA256,
		BodyLen:       wire.BodyLen,
		Summary:       wire.Summary,
		Meta:          cloneStringMap(wire.Meta),
		CausationID:   wire.CausationID,
		CorrelationID: wire.CorrelationID,
	}
}

// cloneStringMap returns an independent copy of one metadata map.
func cloneStringMap(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	out := make(map[string]string, len(src))
	for key, value := range src {
		out[key] = value
	}
	return out
}

// cloneFactHeader returns an independent copy of one fact header.
func cloneFactHeader(header durable.FactHeader) durable.FactHeader {
	header.Meta = cloneStringMap(header.Meta)
	return header
}

// payloadSHA256 returns the lowercase hex SHA-256 digest of one body.
func payloadSHA256(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// factFileKind names the log file a frame lives in.
type factFileKind uint8

const (
	factFileActive factFileKind = iota
	factFileHistory
)

// fileName answers the file name of one frame log kind.
func (k factFileKind) fileName() string {
	if k == factFileHistory {
		return historyLogFileName
	}
	return activeLogFileName
}

// factFrameRef locates one complete frame in its scope log beside its compact
// header; no body bytes live on the reference.
type factFrameRef struct {
	fileKind    factFileKind
	frameOffset int64
	frameLen    int64
	bodyOffset  int64
	bodyLen     int64
	header      durable.FactHeader
}

// factOffsetHeaderIndex is the compact in-memory index of one opened Scope:
// the compact header and file offsets of every confirmed frame in active.log
// and history.log, with no body bytes held. Resident indexes are bounded per
// store; a dropped index (least-recently-touched Scope or Close) leaves the
// logs as the authority and a later touch rebuilds it by streaming frame
// headers past bodies.
type factOffsetHeaderIndex struct {
	byID    map[event.EventID]*factFrameRef
	active  []*factFrameRef
	history []*factFrameRef
	maxSeq  int64
}

// newFactOffsetHeaderIndex returns an empty scope index.
func newFactOffsetHeaderIndex() *factOffsetHeaderIndex {
	return &factOffsetHeaderIndex{byID: make(map[event.EventID]*factFrameRef)}
}

// register adds one frame reference to the canonical identity map, tolerating
// an identical duplicate left across active.log and history.log by an
// interrupted rotation.
func (idx *factOffsetHeaderIndex) register(ref *factFrameRef) error {
	if existing, held := idx.byID[ref.header.ID]; held {
		if !strings.EqualFold(existing.header.PayloadSHA256, ref.header.PayloadSHA256) ||
			existing.header.BodyLen != ref.header.BodyLen {
			return fmt.Errorf("%w: fact %q disagrees between the active and history logs", durable.ErrArchiveCorrupt, ref.header.ID)
		}
		return nil
	}
	idx.byID[ref.header.ID] = ref
	if ref.header.Seq > idx.maxSeq {
		idx.maxSeq = ref.header.Seq
	}
	return nil
}

// logFileStamp is the stat snapshot a read view compares to notice writer
// changes without reading any log byte.
type logFileStamp struct {
	exists      bool
	size        int64
	modTimeNano int64
}

// ActiveHeaderScanner returns compact headers from active.log without loading history.log.
type ActiveHeaderScanner interface {
	ScanActiveHeaders(ctx context.Context, scope durable.Scope) ([]durable.FactRecord, error)
}

// rotateIntent records the recovery boundary of an in-progress rotation.
type rotateIntent struct {
	BaseHistorySize int64 `json:"base_history_size"`
	KeepFromSeq     int64 `json:"keep_from_seq"`
}

// scopeLogState is one touched Scope: its compact index beside the stat
// snapshots of its two log files and its slot in the store residency order.
type scopeLogState struct {
	scope         durable.Scope
	key           string
	index         *factOffsetHeaderIndex
	activeStamp   logFileStamp
	historyStamp  logFileStamp
	historyLoaded bool
	historyCap    int64
	newer         *scopeLogState
	older         *scopeLogState
}

// defaultResidentScopeLimit bounds how many Scope header indexes one open store
// keeps resident; the least-recently-touched indexes beyond the bound are
// dropped and rebuilt from their logs when those Scopes are touched again.
const defaultResidentScopeLimit = 64

// fileFactStore is the single-layer per-Scope frame-log FactStore over one root
// directory.
type fileFactStore struct {
	mu          sync.Mutex
	root        string
	writeRights bool
	lock        *rootWriteLock
	closed      bool
	scopes      map[string]*scopeLogState
	hottest     *scopeLogState
	coldest     *scopeLogState
	residentCap int
}

var _ durable.FactStore = (*fileFactStore)(nil)
var _ durable.CommittedFactStore = (*fileFactStore)(nil)
var _ ActiveHeaderScanner = (*fileFactStore)(nil)

// newFileFactStore returns an open file store view over root with no scope
// log touched yet.
func newFileFactStore(root string, writeRights bool, lock *rootWriteLock) *fileFactStore {
	return &fileFactStore{
		root:        root,
		writeRights: writeRights,
		lock:        lock,
		scopes:      make(map[string]*scopeLogState),
		residentCap: defaultResidentScopeLimit,
	}
}

// normalizeFactRecord validates one record and fills the fields a caller may
// leave for the store: BodyLen for a non-empty body and PayloadSHA256 over the
// body bytes. Metadata maps are copied so later caller mutations cannot reach
// stored state.
func normalizeFactRecord(raw durable.FactRecord) (durable.FactRecord, error) {
	rec := durable.FactRecord{Header: raw.Header, Body: raw.Body}
	rec.Header.Meta = cloneStringMap(raw.Header.Meta)
	if rec.Header.BodyLen == 0 && len(rec.Body) > 0 {
		rec.Header.BodyLen = int64(len(rec.Body))
	}
	if err := rec.Validate(); err != nil {
		return durable.FactRecord{}, err
	}
	if rec.Header.Seq < 0 {
		return durable.FactRecord{}, fmt.Errorf("ledger: fact %q sequence %d is negative", rec.Header.ID, rec.Header.Seq)
	}
	digest := payloadSHA256(rec.Body)
	if rec.Header.PayloadSHA256 == "" {
		rec.Header.PayloadSHA256 = digest
	} else if !strings.EqualFold(rec.Header.PayloadSHA256, digest) {
		return durable.FactRecord{}, fmt.Errorf("%w: fact %q payload checksum disagrees with its body", durable.ErrArchiveCorrupt, rec.Header.ID)
	}
	return rec, nil
}

// prepareFactBatch validates every record of one Append batch and answers the
// single Scope they share.
func prepareFactBatch(records []durable.FactRecord) ([]durable.FactRecord, durable.Scope, error) {
	out := make([]durable.FactRecord, len(records))
	var scope durable.Scope
	for i, raw := range records {
		rec, err := normalizeFactRecord(raw)
		if err != nil {
			return nil, durable.Scope{}, err
		}
		if i == 0 {
			scope = rec.Header.Scope
		} else if rec.Header.Scope != scope {
			return nil, durable.Scope{}, fmt.Errorf("%w: one Append batch states more than one scope", durable.ErrInvalidScope)
		}
		out[i] = rec
	}
	return out, scope, nil
}

// committedBatchResult builds one CommittedFact per prepared input record in
// order from the selected new records after sequence assignment and the store
// header lookup.
func committedBatchResult(prepared []durable.FactRecord, selected []durable.FactRecord, existing func(event.EventID) (durable.FactHeader, bool)) ([]durable.CommittedFact, error) {
	assigned := make(map[event.EventID]durable.FactHeader, len(selected))
	freshSeen := make(map[event.EventID]bool, len(selected))
	for _, rec := range selected {
		assigned[rec.Header.ID] = rec.Header
	}
	out := make([]durable.CommittedFact, len(prepared))
	for i, rec := range prepared {
		id := rec.Header.ID
		if header, isNew := assigned[id]; isNew {
			fresh := !freshSeen[id]
			freshSeen[id] = true
			out[i] = durable.CommittedFact{Header: cloneFactHeader(header), Fresh: fresh}
			continue
		}
		header, held := existing(id)
		if !held {
			return nil, fmt.Errorf("%w: committed fact %q is missing from the store index", durable.ErrArchiveCorrupt, id)
		}
		out[i] = durable.CommittedFact{Header: cloneFactHeader(header), Fresh: false}
	}
	return out, nil
}

// selectFactBatch drops idempotent repeats and refuses an identity already
// stored with different content under lookup. Nothing is written here, so a
// conflict refuses the whole batch before any byte lands.
func selectFactBatch(prepared []durable.FactRecord, storedSHA func(event.EventID) (string, bool)) ([]durable.FactRecord, error) {
	seen := make(map[event.EventID]string, len(prepared))
	out := make([]durable.FactRecord, 0, len(prepared))
	for _, rec := range prepared {
		if prior, dup := seen[rec.Header.ID]; dup {
			if !strings.EqualFold(prior, rec.Header.PayloadSHA256) {
				return nil, fmt.Errorf("%w: fact %q appears with different content in one batch", durable.ErrConflict, rec.Header.ID)
			}
			continue
		}
		if stored, held := storedSHA(rec.Header.ID); held {
			if !strings.EqualFold(stored, rec.Header.PayloadSHA256) {
				return nil, fmt.Errorf("%w: fact %q is stored with different content", durable.ErrConflict, rec.Header.ID)
			}
			seen[rec.Header.ID] = stored
			continue
		}
		seen[rec.Header.ID] = rec.Header.PayloadSHA256
		out = append(out, rec)
	}
	return out, nil
}

// assignSequences fills missing sequence numbers with strictly increasing
// values after maxSeq and refuses an explicit sequence that does not increase
// behind the previous one.
func assignSequences(records []durable.FactRecord, maxSeq int64) (int64, error) {
	next := maxSeq + 1
	for i := range records {
		seq := records[i].Header.Seq
		if seq == 0 {
			seq = next
		} else if seq < next {
			return maxSeq, fmt.Errorf("ledger: fact %q sequence %d is not greater than the previous sequence %d",
				records[i].Header.ID, seq, next-1)
		}
		records[i].Header.Seq = seq
		next = seq + 1
	}
	return next - 1, nil
}

// factFrameSize answers the encoded byte length of one fact frame.
func factFrameSize(rec durable.FactRecord) (int64, error) {
	headerJSON, err := json.Marshal(wireHeaderOf(rec.Header))
	if err != nil {
		return 0, err
	}
	if len(headerJSON) > factMaxHeaderBytes {
		return 0, ErrFactFrameTooLarge
	}
	total := int64(factFrameFixedBytes) + int64(len(headerJSON)) + int64(len(rec.Body)) + 4
	if total > factFrameMaxBytes {
		return 0, ErrFactFrameTooLarge
	}
	return total, nil
}

// encodeFactFrame serializes one fact into its single compact frame: magic,
// total length, header length, JSON header, body bytes and a CRC32C checksum
// over the length fields, header and body.
func encodeFactFrame(rec durable.FactRecord) ([]byte, error) {
	headerJSON, err := json.Marshal(wireHeaderOf(rec.Header))
	if err != nil {
		return nil, err
	}
	if len(headerJSON) > factMaxHeaderBytes {
		return nil, ErrFactFrameTooLarge
	}
	total := factFrameFixedBytes + len(headerJSON) + len(rec.Body) + 4
	if total > factFrameMaxBytes {
		return nil, ErrFactFrameTooLarge
	}
	frame := make([]byte, total)
	copy(frame[0:4], factFrameMagic[:])
	binary.LittleEndian.PutUint32(frame[4:8], uint32(total))
	binary.LittleEndian.PutUint32(frame[8:12], uint32(len(headerJSON)))
	copy(frame[12:12+len(headerJSON)], headerJSON)
	copy(frame[12+len(headerJSON):12+len(headerJSON)+len(rec.Body)], rec.Body)
	checksum := crc32.Checksum(frame[4:total-4], factCRCTable)
	binary.LittleEndian.PutUint32(frame[total-4:], checksum)
	return frame, nil
}

// decodeFactFrame parses one complete stored frame, checking its magic, length
// fields, CRC32C checksum, header consistency and body SHA-256. When ref is
// present the decoded header must agree with the indexed header it was read for.
func decodeFactFrame(scope durable.Scope, data []byte, ref *factFrameRef) (durable.FactRecord, error) {
	offset := int64(0)
	if ref != nil {
		offset = ref.frameOffset
	}
	if len(data) < factFrameMinBytes || !bytes.Equal(data[0:4], factFrameMagic[:]) {
		return durable.FactRecord{}, fmt.Errorf("%w: frame at %d carries an invalid magic", durable.ErrArchiveCorrupt, offset)
	}
	totalLen := int64(binary.LittleEndian.Uint32(data[4:8]))
	headerLen := int64(binary.LittleEndian.Uint32(data[8:12]))
	if totalLen != int64(len(data)) || headerLen <= 0 || headerLen > factMaxHeaderBytes ||
		int64(factFrameFixedBytes)+headerLen+4 > totalLen {
		return durable.FactRecord{}, fmt.Errorf("%w: frame at %d carries an invalid length", durable.ErrArchiveCorrupt, offset)
	}
	wantCRC := binary.LittleEndian.Uint32(data[len(data)-4:])
	gotCRC := crc32.Checksum(data[4:len(data)-4], factCRCTable)
	if wantCRC != gotCRC {
		return durable.FactRecord{}, fmt.Errorf("%w: frame at %d fails its CRC32C checksum", durable.ErrArchiveCorrupt, offset)
	}
	headerBytes := data[factFrameFixedBytes : int64(factFrameFixedBytes)+headerLen]
	var wire factWireHeader
	if err := json.Unmarshal(headerBytes, &wire); err != nil {
		return durable.FactRecord{}, fmt.Errorf("%w: frame at %d carries an unreadable header: %v", durable.ErrArchiveCorrupt, offset, err)
	}
	body := data[int64(factFrameFixedBytes)+headerLen : len(data)-4]
	if wire.BodyLen != int64(len(body)) {
		return durable.FactRecord{}, fmt.Errorf("%w: frame at %d declares body length %d, holds %d", durable.ErrArchiveCorrupt, offset, wire.BodyLen, len(body))
	}
	if wire.ID == "" || wire.PayloadSHA256 == "" || wire.Seq <= 0 {
		return durable.FactRecord{}, fmt.Errorf("%w: frame at %d carries an incomplete header", durable.ErrArchiveCorrupt, offset)
	}
	if !strings.EqualFold(wire.PayloadSHA256, payloadSHA256(body)) {
		return durable.FactRecord{}, fmt.Errorf("%w: frame at %d fails its payload checksum", durable.ErrArchiveCorrupt, offset)
	}
	if ref != nil {
		if wire.ID != ref.header.ID || wire.BodyLen != ref.bodyLen ||
			!strings.EqualFold(wire.PayloadSHA256, ref.header.PayloadSHA256) || wire.Seq != ref.header.Seq {
			return durable.FactRecord{}, fmt.Errorf("%w: frame at %d disagrees with its indexed header", durable.ErrArchiveCorrupt, offset)
		}
	}
	return durable.FactRecord{Header: headerOfWire(wire, scope), Body: append([]byte(nil), body...)}, nil
}

// fileStampOf stats one log path; a missing file answers the zero stamp.
func fileStampOf(path string) (logFileStamp, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return logFileStamp{}, nil
	}
	if err != nil {
		return logFileStamp{}, err
	}
	if info.IsDir() {
		return logFileStamp{}, fmt.Errorf("ledger: %s is a directory", path)
	}
	return logFileStamp{exists: true, size: info.Size(), modTimeNano: info.ModTime().UnixNano()}, nil
}

// statLogSize stats one log file without opening it.
func statLogSize(path string) (int64, bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if info.IsDir() {
		return 0, false, nil
	}
	return info.Size(), true, nil
}

// scopeHasLog reports whether one scope directory holds an active or history log.
func scopeHasLog(dir string) bool {
	_, active, activeErr := statLogSize(filepath.Join(dir, activeLogFileName))
	if activeErr == nil && active {
		return true
	}
	_, history, historyErr := statLogSize(filepath.Join(dir, historyLogFileName))
	return historyErr == nil && history
}

// syncDir opens one directory and syncs it, so a newly created entry or rename
// inside it is durable.
func syncDir(dir string) error {
	dirFile, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := dirFile.Sync(); err != nil {
		_ = dirFile.Close()
		return err
	}
	return dirFile.Close()
}

// mkdirAllSynced creates path and every missing ancestor one level at a time,
// syncing each parent directory behind the new child entry.
func mkdirAllSynced(path string) error {
	clean := filepath.Clean(path)
	if info, err := os.Stat(clean); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("ledger: %s exists and is not a directory", clean)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var missing []string
	current := clean
	for {
		if info, err := os.Stat(current); err == nil {
			if !info.IsDir() {
				return fmt.Errorf("ledger: %s exists and is not a directory", current)
			}
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, current)
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := syncDir(filepath.Dir(missing[i])); err != nil {
			return err
		}
	}
	return nil
}

// ensureDirectoryHierarchy creates every missing directory between root and dir
// and syncs each parent directory on the created chain.
func ensureDirectoryHierarchy(root, dir string) error {
	if info, err := os.Stat(dir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("ledger: %s is not a directory", dir)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		if err := mkdirAllSynced(root); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("ledger: %s lies outside the storage root %s", dir, root)
	}
	var created []string
	current := root
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		next := filepath.Join(current, part)
		if err := os.Mkdir(next, 0o755); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return err
			}
			if info, serr := os.Stat(next); serr != nil || !info.IsDir() {
				return fmt.Errorf("ledger: %s exists and is not a directory", next)
			}
		} else {
			created = append(created, next)
		}
		current = next
	}
	for i := len(created) - 1; i >= 0; i-- {
		if err := syncDir(filepath.Dir(created[i])); err != nil {
			return err
		}
	}
	return nil
}

// appendFileBytesSynced appends one whole byte batch to path behind a file sync
// barrier, syncing the parent directory when the file is newly created. A
// failed write rolls the file back to its previous length.
func appendFileBytesSynced(dir, path string, data []byte) (int64, error) {
	info, statErr := os.Stat(path)
	created := errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && !created {
		return 0, statErr
	}
	prevSize := int64(0)
	if !created {
		if info.IsDir() {
			return 0, fmt.Errorf("ledger: %s is a directory", path)
		}
		prevSize = info.Size()
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return 0, err
	}
	rollback := func(cause error) (int64, error) {
		_ = file.Truncate(prevSize)
		_ = file.Sync()
		_ = file.Close()
		if created {
			_ = os.Remove(path)
		}
		_ = syncDir(dir)
		return 0, cause
	}
	if _, err := file.Seek(prevSize, io.SeekStart); err != nil {
		return rollback(err)
	}
	written := 0
	for written < len(data) {
		n, err := file.Write(data[written:])
		written += n
		if err != nil {
			return rollback(err)
		}
		if n == 0 {
			return rollback(io.ErrShortWrite)
		}
	}
	if err := file.Sync(); err != nil {
		return rollback(err)
	}
	if err := file.Close(); err != nil {
		return 0, err
	}
	if created {
		if err := syncDir(dir); err != nil {
			_ = os.Remove(path)
			_ = syncDir(dir)
			return 0, err
		}
	}
	return prevSize + int64(len(data)), nil
}

// writeFileBytesSynced writes data into path with O_TRUNC, closing behind a
// file sync barrier.
func writeFileBytesSynced(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	written := 0
	for written < len(data) {
		n, err := file.Write(data[written:])
		written += n
		if err != nil {
			_ = file.Close()
			return err
		}
		if n == 0 {
			_ = file.Close()
			return io.ErrShortWrite
		}
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// readFileRange reads exactly length bytes at offset from path. A missing or
// truncated frame answers durable.ErrArchiveCorrupt.
func readFileRange(path string, offset, length int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s is missing", durable.ErrArchiveCorrupt, path)
		}
		return nil, fmt.Errorf("ledger: open %s: %w", path, err)
	}
	defer file.Close()
	if length < 0 || offset < 0 {
		return nil, fmt.Errorf("%w: %s frame at %d carries an invalid range", durable.ErrArchiveCorrupt, path, offset)
	}
	buf := make([]byte, length)
	n, err := file.ReadAt(buf, offset)
	if int64(n) == length {
		return buf, nil
	}
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, fmt.Errorf("%w: %s frame at %d is truncated", durable.ErrArchiveCorrupt, path, offset)
	}
	return nil, fmt.Errorf("ledger: read %s: %w", path, err)
}

// fileRangeAllZero reports whether every byte of the file range is zero.
func fileRangeAllZero(file *os.File, start, end int64) (bool, error) {
	buf := make([]byte, 32<<10)
	for offset := start; offset < end; {
		n := end - offset
		if n > int64(len(buf)) {
			n = int64(len(buf))
		}
		read, err := file.ReadAt(buf[:n], offset)
		for _, b := range buf[:read] {
			if b != 0 {
				return false, nil
			}
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if int64(read) != n {
			return false, io.ErrUnexpectedEOF
		}
		offset += n
	}
	return true, nil
}

const factVerifyChunkBytes = 32 << 10

// verifyFrameTail streams a complete frame's body and trailing CRC32C word
// using scratch, verifying both CRC32C and payload SHA-256 without keeping
// body bytes in memory.
func verifyFrameTail(file *os.File, path string, offset int64, fixed [factFrameFixedBytes]byte, headerBytes []byte, wire factWireHeader, scratch []byte) error {
	if len(scratch) == 0 {
		scratch = make([]byte, factVerifyChunkBytes)
	}
	crcHash := crc32.New(factCRCTable)
	_, _ = crcHash.Write(fixed[4:factFrameFixedBytes])
	_, _ = crcHash.Write(headerBytes)
	shaHash := sha256.New()
	bodyPos := offset + factFrameFixedBytes + int64(len(headerBytes))
	remaining := wire.BodyLen
	for remaining > 0 {
		chunkLen := int64(len(scratch))
		if remaining < chunkLen {
			chunkLen = remaining
		}
		chunk := scratch[:chunkLen]
		n, err := file.ReadAt(chunk, bodyPos)
		if int64(n) != chunkLen {
			if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return fmt.Errorf("%w: %s frame body at offset %d is truncated", durable.ErrArchiveCorrupt, path, offset)
			}
			return fmt.Errorf("ledger: read %s frame body at offset %d: %w", path, offset, err)
		}
		_, _ = crcHash.Write(chunk)
		_, _ = shaHash.Write(chunk)
		bodyPos += chunkLen
		remaining -= chunkLen
	}
	var trailer [4]byte
	n, err := file.ReadAt(trailer[:], bodyPos)
	if n != len(trailer) {
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("%w: %s frame checksum at offset %d is truncated", durable.ErrArchiveCorrupt, path, offset)
		}
		return fmt.Errorf("ledger: read %s frame checksum at offset %d: %w", path, offset, err)
	}
	wantCRC := binary.LittleEndian.Uint32(trailer[:])
	if gotCRC := crcHash.Sum32(); wantCRC != gotCRC {
		return fmt.Errorf("%w: %s frame at offset %d fails its CRC32C checksum", durable.ErrArchiveCorrupt, path, offset)
	}
	if !strings.EqualFold(wire.PayloadSHA256, hex.EncodeToString(shaHash.Sum(nil))) {
		return fmt.Errorf("%w: %s frame at offset %d fails its payload checksum", durable.ErrArchiveCorrupt, path, offset)
	}
	return nil
}

// scanLogHeaders streams one scope log and answers one reference per complete
// frame after verifying each frame's trailing CRC32C and payload SHA-256
// without retaining body bytes. history.log is archival: any incomplete or
// damaged frame answers durable.ErrArchiveCorrupt without modifying the file.
// On active.log only a trailing half-frame that stops inside one frame of the
// log tail is truncated behind a file and directory sync on a write-rights
// store and ignored on a read-only view; any other damage answers
// durable.ErrArchiveCorrupt without touching the file.
func (s *fileFactStore) scanLogHeaders(scope durable.Scope, path string, kind factFileKind, maxSize int64) ([]*factFrameRef, logFileStamp, error) {
	stamp, err := fileStampOf(path)
	if err != nil {
		return nil, logFileStamp{}, err
	}
	if !stamp.exists {
		return nil, stamp, nil
	}
	archived := kind == factFileHistory
	flags := os.O_RDONLY
	if s.writeRights && !archived {
		flags = os.O_RDWR
	}
	file, err := os.OpenFile(path, flags, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, logFileStamp{}, nil
		}
		return nil, stamp, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, stamp, err
	}
	size := info.Size()
	if maxSize >= 0 && maxSize < size {
		size = maxSize
	}
	truncated := false
	truncateTail := func(offset int64) error {
		if archived {
			return fmt.Errorf("%w: archived %s ends with an incomplete frame at offset %d", durable.ErrArchiveCorrupt, path, offset)
		}
		if !s.writeRights {
			return nil
		}
		if err := file.Truncate(offset); err != nil {
			return err
		}
		if err := file.Sync(); err != nil {
			return err
		}
		truncated = true
		return nil
	}
	readRemaining := func(offset int64) ([]byte, error) {
		buf := make([]byte, size-offset)
		n, err := file.ReadAt(buf, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return buf[:n], nil
	}
	var refs []*factFrameRef
	verifyBuf := make([]byte, factVerifyChunkBytes)
	offset := int64(0)
	for offset < size {
		if size-offset < factFrameFixedBytes {
			if err := truncateTail(offset); err != nil {
				_ = file.Close()
				return nil, stamp, err
			}
			break
		}
		var fixed [factFrameFixedBytes]byte
		if _, err := file.ReadAt(fixed[:], offset); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				if truncErr := truncateTail(offset); truncErr != nil {
					_ = file.Close()
					return nil, stamp, truncErr
				}
				break
			}
			_ = file.Close()
			return nil, stamp, err
		}
		if !bytes.Equal(fixed[0:4], factFrameMagic[:]) {
			allZero, zeroErr := fileRangeAllZero(file, offset, size)
			if zeroErr != nil {
				_ = file.Close()
				return nil, stamp, zeroErr
			}
			if allZero {
				if err := truncateTail(offset); err != nil {
					_ = file.Close()
					return nil, stamp, err
				}
				break
			}
			_ = file.Close()
			return nil, stamp, fmt.Errorf("%w: %s has an invalid frame magic at offset %d", durable.ErrArchiveCorrupt, path, offset)
		}
		totalLen := int64(binary.LittleEndian.Uint32(fixed[4:8]))
		headerLen := int64(binary.LittleEndian.Uint32(fixed[8:12]))
		if totalLen < factFrameMinBytes || totalLen > factFrameMaxBytes || headerLen <= 0 ||
			headerLen > factMaxHeaderBytes || int64(factFrameFixedBytes)+headerLen+4 > totalLen {
			_ = file.Close()
			return nil, stamp, fmt.Errorf("%w: %s has an invalid frame length at offset %d (total=%d header=%d)",
				durable.ErrArchiveCorrupt, path, offset, totalLen, headerLen)
		}
		headerEnd := offset + factFrameFixedBytes + headerLen
		if headerEnd > size {
			if archived {
				_ = file.Close()
				return nil, stamp, fmt.Errorf("%w: archived %s ends with an incomplete frame header at offset %d", durable.ErrArchiveCorrupt, path, offset)
			}
			remaining, readErr := readRemaining(offset)
			if readErr != nil {
				_ = file.Close()
				return nil, stamp, readErr
			}
			if !tornHeaderPrefix(remaining, headerLen) || spanHoldsCompleteFrame(scope, remaining, factFrameFixedBytes) {
				_ = file.Close()
				return nil, stamp, fmt.Errorf("%w: %s frame at offset %d declares a header past the log end", durable.ErrArchiveCorrupt, path, offset)
			}
			if err := truncateTail(offset); err != nil {
				_ = file.Close()
				return nil, stamp, err
			}
			break
		}
		headerBytes := make([]byte, headerLen)
		if _, err := file.ReadAt(headerBytes, offset+factFrameFixedBytes); err != nil {
			_ = file.Close()
			return nil, stamp, fmt.Errorf("%w: %s frame header at offset %d is truncated", durable.ErrArchiveCorrupt, path, offset)
		}
		var wire factWireHeader
		if err := json.Unmarshal(headerBytes, &wire); err != nil {
			_ = file.Close()
			return nil, stamp, fmt.Errorf("%w: %s has an unreadable frame header at offset %d: %v",
				durable.ErrArchiveCorrupt, path, offset, err)
		}
		bodyLen := totalLen - factFrameFixedBytes - headerLen - 4
		if wire.ID == "" || wire.PayloadSHA256 == "" || wire.Seq <= 0 || wire.BodyLen != bodyLen {
			_ = file.Close()
			return nil, stamp, fmt.Errorf("%w: %s frame at offset %d carries an inconsistent header (declared body=%d implied=%d)",
				durable.ErrArchiveCorrupt, path, offset, wire.BodyLen, bodyLen)
		}
		frameEnd := offset + totalLen
		if frameEnd > size {
			if archived {
				_ = file.Close()
				return nil, stamp, fmt.Errorf("%w: archived %s ends with an incomplete frame body at offset %d", durable.ErrArchiveCorrupt, path, offset)
			}
			remaining, readErr := readRemaining(offset)
			if readErr != nil {
				_ = file.Close()
				return nil, stamp, readErr
			}
			if spanHoldsCompleteFrame(scope, remaining, factFrameFixedBytes+headerLen) {
				_ = file.Close()
				return nil, stamp, fmt.Errorf("%w: %s frame at offset %d declares a body past the log end over later committed frames", durable.ErrArchiveCorrupt, path, offset)
			}
			if err := truncateTail(offset); err != nil {
				_ = file.Close()
				return nil, stamp, err
			}
			break
		}
		if err := verifyFrameTail(file, path, offset, fixed, headerBytes, wire, verifyBuf); err != nil {
			_ = file.Close()
			return nil, stamp, err
		}
		header := headerOfWire(wire, scope)
		refs = append(refs, &factFrameRef{
			fileKind:    kind,
			frameOffset: offset,
			frameLen:    totalLen,
			bodyOffset:  offset + factFrameFixedBytes + headerLen,
			bodyLen:     bodyLen,
			header:      header,
		})
		offset = frameEnd
	}
	if truncated {
		if err := syncDir(filepath.Dir(path)); err != nil {
			_ = file.Close()
			return nil, stamp, err
		}
	}
	if err := file.Close(); err != nil {
		return nil, stamp, err
	}
	after, err := fileStampOf(path)
	if err != nil {
		return nil, stamp, err
	}
	return refs, after, nil
}

// tornHeaderPrefix reports whether the bytes of one candidate active.log tail
// hold a frame header that stopped mid-JSON, which is what an interrupted write
// leaves. A complete JSON header inside fewer bytes than the declared header
// length, or a header that is already invalid JSON, answers false.
func tornHeaderPrefix(remaining []byte, headerLen int64) bool {
	if int64(len(remaining)) < factFrameFixedBytes {
		return false
	}
	headerPart := remaining[factFrameFixedBytes:]
	if int64(len(headerPart)) >= headerLen {
		return false
	}
	var wire factWireHeader
	err := json.NewDecoder(bytes.NewReader(headerPart)).Decode(&wire)
	if err == nil {
		return false
	}
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// spanHoldsCompleteFrame reports whether bytes after one candidate tail frame
// offset hold another complete frame that passes its own checks, so the
// candidate is a damaged middle frame rather than a file-tail half-frame.
func spanHoldsCompleteFrame(scope durable.Scope, span []byte, minStart int64) bool {
	if minStart > int64(len(span)) {
		return false
	}
	search := int(minStart)
	for search <= len(span)-factFrameMinBytes {
		at := bytes.Index(span[search:], factFrameMagic[:])
		if at < 0 {
			return false
		}
		start := search + at
		search = start + 1
		candidate := span[start:]
		if len(candidate) < factFrameMinBytes {
			continue
		}
		totalLen := int64(binary.LittleEndian.Uint32(candidate[4:8]))
		if totalLen < factFrameMinBytes || totalLen > factFrameMaxBytes || totalLen > int64(len(candidate)) {
			continue
		}
		if _, err := decodeFactFrame(scope, candidate[:totalLen], nil); err == nil {
			return true
		}
	}
	return false
}

// scopeDir answers the directory one scope owns under the storage root.
func (s *fileFactStore) scopeDir(scope durable.Scope) (string, string, error) {
	key, err := scopeRangeKey(scope)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(s.root, filepath.FromSlash(key)), key, nil
}

// writeRotateIntent persists the rotation recovery manifest atomically behind fsync.
func writeRotateIntent(dir string, intent rotateIntent) error {
	data, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	tempPath := filepath.Join(dir, rotateIntentTempFileName)
	intentPath := filepath.Join(dir, rotateIntentFileName)
	if err := writeFileBytesSynced(tempPath, data); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	if err := os.Rename(tempPath, intentPath); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	return syncDir(dir)
}

// reconcileRotateIntent heals an interrupted rotation when rotate.intent exists.
func (s *fileFactStore) reconcileRotateIntent(scope durable.Scope, dir string, activeRefs []*factFrameRef) ([]*factFrameRef, logFileStamp, bool, int64, error) {
	intentPath := filepath.Join(dir, rotateIntentFileName)
	raw, err := os.ReadFile(intentPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, logFileStamp{}, false, -1, nil
		}
		return nil, logFileStamp{}, false, -1, err
	}
	var intent rotateIntent
	if err := json.Unmarshal(raw, &intent); err != nil || intent.BaseHistorySize < 0 || intent.KeepFromSeq <= 0 {
		return nil, logFileStamp{}, false, -1, fmt.Errorf("%w: unreadable rotate.intent in %s", durable.ErrArchiveCorrupt, dir)
	}
	activeHasOld := false
	for _, ref := range activeRefs {
		if ref.header.Seq < intent.KeepFromSeq {
			activeHasOld = true
			break
		}
	}
	historyPath := filepath.Join(dir, historyLogFileName)
	tempPath := filepath.Join(dir, activeLogSwitchFileName)
	if activeHasOld {
		histSize, exists, statErr := statLogSize(historyPath)
		if statErr != nil {
			return nil, logFileStamp{}, false, -1, statErr
		}
		if exists && histSize < intent.BaseHistorySize {
			return nil, logFileStamp{}, false, -1, fmt.Errorf("%w: history.log shorter than rotate.intent base size %d in %s", durable.ErrArchiveCorrupt, intent.BaseHistorySize, dir)
		}
		if !s.writeRights {
			return nil, logFileStamp{}, false, intent.BaseHistorySize, nil
		}
		if exists && histSize > intent.BaseHistorySize {
			file, openErr := os.OpenFile(historyPath, os.O_RDWR, 0)
			if openErr != nil {
				return nil, logFileStamp{}, false, -1, openErr
			}
			if truncErr := file.Truncate(intent.BaseHistorySize); truncErr != nil {
				_ = file.Close()
				return nil, logFileStamp{}, false, -1, truncErr
			}
			if syncErr := file.Sync(); syncErr != nil {
				_ = file.Close()
				return nil, logFileStamp{}, false, -1, syncErr
			}
			if closeErr := file.Close(); closeErr != nil {
				return nil, logFileStamp{}, false, -1, closeErr
			}
		}
		if rmErr := os.Remove(tempPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, logFileStamp{}, false, -1, rmErr
		}
		if rmErr := os.Remove(intentPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, logFileStamp{}, false, -1, rmErr
		}
		if syncErr := syncDir(dir); syncErr != nil {
			return nil, logFileStamp{}, false, -1, syncErr
		}
		return nil, logFileStamp{}, false, -1, nil
	}
	histRefs, histStamp, scanErr := s.scanLogHeaders(scope, historyPath, factFileHistory, -1)
	if scanErr != nil {
		return nil, logFileStamp{}, false, -1, scanErr
	}
	if s.writeRights {
		if rmErr := os.Remove(tempPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, logFileStamp{}, false, -1, rmErr
		}
		if rmErr := os.Remove(intentPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, logFileStamp{}, false, -1, rmErr
		}
		if syncErr := syncDir(dir); syncErr != nil {
			return nil, logFileStamp{}, false, -1, syncErr
		}
	}
	return histRefs, histStamp, true, -1, nil
}

// buildScopeIndex indexes active.log eagerly, reconciles any rotate.intent, and
// stats history.log so history bytes stay unread until needed.
func (s *fileFactStore) buildScopeIndex(scope durable.Scope, dir string) (*factOffsetHeaderIndex, logFileStamp, logFileStamp, bool, int64, error) {
	idx := newFactOffsetHeaderIndex()
	activeRefs, activeStamp, err := s.scanLogHeaders(scope, filepath.Join(dir, activeLogFileName), factFileActive, -1)
	if err != nil {
		return nil, logFileStamp{}, logFileStamp{}, false, -1, err
	}
	histRefs, histStamp, histScanned, histCap, err := s.reconcileRotateIntent(scope, dir, activeRefs)
	if err != nil {
		return nil, logFileStamp{}, logFileStamp{}, false, -1, err
	}
	if !histScanned {
		histStamp, err = fileStampOf(filepath.Join(dir, historyLogFileName))
		if err != nil {
			return nil, logFileStamp{}, logFileStamp{}, false, -1, err
		}
	}
	for _, ref := range histRefs {
		if err := idx.register(ref); err != nil {
			return nil, logFileStamp{}, logFileStamp{}, false, -1, err
		}
		idx.history = append(idx.history, ref)
	}
	for _, ref := range activeRefs {
		if err := idx.register(ref); err != nil {
			return nil, logFileStamp{}, logFileStamp{}, false, -1, err
		}
		idx.active = append(idx.active, ref)
	}
	historyLoaded := histScanned || !histStamp.exists
	return idx, activeStamp, histStamp, historyLoaded, histCap, nil
}

// ensureHistoryLoadedLocked lazily scans and verifies history.log once per loaded scope state.
func (s *fileFactStore) ensureHistoryLoadedLocked(state *scopeLogState) (bool, error) {
	if state.historyLoaded {
		return false, nil
	}
	dir, _, err := s.scopeDir(state.scope)
	if err != nil {
		return false, err
	}
	historyRefs, historyStamp, err := s.scanLogHeaders(state.scope, filepath.Join(dir, historyLogFileName), factFileHistory, state.historyCap)
	if err != nil {
		return false, err
	}
	for _, ref := range historyRefs {
		if err := state.index.register(ref); err != nil {
			return false, err
		}
		state.index.history = append(state.index.history, ref)
	}
	state.historyStamp = historyStamp
	state.historyLoaded = true
	return true, nil
}

// touchScopeLocked marks one resident Scope state as the most recently used in
// the store residency order. The store lock is held.
func (s *fileFactStore) touchScopeLocked(state *scopeLogState) {
	if s.hottest == state {
		return
	}
	s.unlinkScopeLocked(state)
	state.newer = nil
	state.older = s.hottest
	if s.hottest != nil {
		s.hottest.newer = state
	}
	s.hottest = state
	if s.coldest == nil {
		s.coldest = state
	}
}

// unlinkScopeLocked removes one Scope state from the store residency order.
// The store lock is held.
func (s *fileFactStore) unlinkScopeLocked(state *scopeLogState) {
	if state.newer != nil {
		state.newer.older = state.older
	} else if s.hottest == state {
		s.hottest = state.older
	}
	if state.older != nil {
		state.older.newer = state.newer
	} else if s.coldest == state {
		s.coldest = state.newer
	}
	state.newer = nil
	state.older = nil
}

// evictColdScopesLocked drops the least-recently-touched resident Scope states
// until the resident count fits the store cap. The store lock is held.
func (s *fileFactStore) evictColdScopesLocked() {
	for s.residentCap > 0 && len(s.scopes) > s.residentCap && s.coldest != nil {
		cold := s.coldest
		s.unlinkScopeLocked(cold)
		delete(s.scopes, cold.key)
	}
}

// dropScopeLocked forgets one cached Scope state and its residency slot. The
// store lock is held.
func (s *fileFactStore) dropScopeLocked(key string) {
	if state, held := s.scopes[key]; held {
		s.unlinkScopeLocked(state)
		delete(s.scopes, key)
	}
}

// loadScopeLocked answers the cached state of one scope, touching its
// residency slot, building its index on first touch (or after eviction) and
// rebuilding a read-only view's index when the disk stamps of its log files
// changed. The store lock is held.
func (s *fileFactStore) loadScopeLocked(scope durable.Scope) (*scopeLogState, bool, error) {
	key, err := scopeRangeKey(scope)
	if err != nil {
		return nil, false, err
	}
	dir := filepath.Join(s.root, filepath.FromSlash(key))
	if state, held := s.scopes[key]; held {
		if s.writeRights {
			s.touchScopeLocked(state)
			return state, false, nil
		}
		activeStamp, err := fileStampOf(filepath.Join(dir, activeLogFileName))
		if err != nil {
			return nil, false, err
		}
		historyStamp, err := fileStampOf(filepath.Join(dir, historyLogFileName))
		if err != nil {
			return nil, false, err
		}
		if activeStamp == state.activeStamp && historyStamp == state.historyStamp {
			s.touchScopeLocked(state)
			return state, false, nil
		}
		s.dropScopeLocked(key)
	}
	idx, activeStamp, historyStamp, historyLoaded, historyCap, err := s.buildScopeIndex(scope, dir)
	if err != nil {
		return nil, false, err
	}
	state := &scopeLogState{
		scope:         scope,
		key:           key,
		index:         idx,
		activeStamp:   activeStamp,
		historyStamp:  historyStamp,
		historyLoaded: historyLoaded,
		historyCap:    historyCap,
	}
	s.scopes[key] = state
	s.touchScopeLocked(state)
	s.evictColdScopesLocked()
	return state, true, nil
}

// frameFileCache holds one open log file per file kind for the duration of one
// scan so many matched frames pay one open.
type frameFileCache struct {
	scope durable.Scope
	dir   string
	files map[factFileKind]*os.File
}

// newFrameFileCache returns an empty cache over one scope directory.
func newFrameFileCache(scope durable.Scope, dir string) *frameFileCache {
	return &frameFileCache{
		scope: scope,
		dir:   dir,
		files: make(map[factFileKind]*os.File),
	}
}

// openFile returns a cached read handle for ref's log file beside its path.
func (c *frameFileCache) openFile(ref *factFrameRef) (*os.File, string, error) {
	path := filepath.Join(c.dir, ref.fileKind.fileName())
	if file, held := c.files[ref.fileKind]; held {
		return file, path, nil
	}
	opened, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, path, fmt.Errorf("%w: %s is missing", durable.ErrArchiveCorrupt, path)
		}
		return nil, path, fmt.Errorf("ledger: open %s: %w", path, err)
	}
	c.files[ref.fileKind] = opened
	return opened, path, nil
}

// read loads and decodes one indexed frame through the cached handle.
func (c *frameFileCache) read(ref *factFrameRef) (durable.FactRecord, error) {
	file, _, err := c.openFile(ref)
	if err != nil {
		return durable.FactRecord{}, err
	}
	buf := make([]byte, ref.frameLen)
	n, err := file.ReadAt(buf, ref.frameOffset)
	if int64(n) != ref.frameLen {
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return durable.FactRecord{}, fmt.Errorf("%w: frame at %d is truncated", durable.ErrArchiveCorrupt, ref.frameOffset)
		}
		return durable.FactRecord{}, fmt.Errorf("ledger: read frame at %d: %w", ref.frameOffset, err)
	}
	return decodeFactFrame(c.scope, buf, ref)
}

// verify checks one indexed frame's prefix, header consistency, trailing CRC32C,
// and body SHA-256 without keeping body bytes in memory.
func (c *frameFileCache) verify(ref *factFrameRef, scratch []byte) error {
	file, path, err := c.openFile(ref)
	if err != nil {
		return err
	}
	var fixed [factFrameFixedBytes]byte
	if n, err := file.ReadAt(fixed[:], ref.frameOffset); n != len(fixed) {
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("%w: frame at %d is truncated", durable.ErrArchiveCorrupt, ref.frameOffset)
		}
		return fmt.Errorf("ledger: read frame prefix at %d: %w", ref.frameOffset, err)
	}
	if !bytes.Equal(fixed[0:4], factFrameMagic[:]) {
		return fmt.Errorf("%w: frame at %d carries an invalid magic", durable.ErrArchiveCorrupt, ref.frameOffset)
	}
	totalLen := int64(binary.LittleEndian.Uint32(fixed[4:8]))
	headerLen := int64(binary.LittleEndian.Uint32(fixed[8:12]))
	if totalLen != ref.frameLen || headerLen <= 0 || headerLen > factMaxHeaderBytes ||
		int64(factFrameFixedBytes)+headerLen+4 > totalLen {
		return fmt.Errorf("%w: frame at %d carries an invalid length", durable.ErrArchiveCorrupt, ref.frameOffset)
	}
	headerBytes := make([]byte, headerLen)
	if n, err := file.ReadAt(headerBytes, ref.frameOffset+factFrameFixedBytes); int64(n) != headerLen {
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("%w: frame header at %d is truncated", durable.ErrArchiveCorrupt, ref.frameOffset)
		}
		return fmt.Errorf("ledger: read frame header at %d: %w", ref.frameOffset, err)
	}
	var wire factWireHeader
	if err := json.Unmarshal(headerBytes, &wire); err != nil {
		return fmt.Errorf("%w: frame at %d carries an unreadable header: %v", durable.ErrArchiveCorrupt, ref.frameOffset, err)
	}
	bodyLen := totalLen - factFrameFixedBytes - headerLen - 4
	if wire.ID != ref.header.ID || wire.BodyLen != bodyLen || wire.BodyLen != ref.bodyLen ||
		!strings.EqualFold(wire.PayloadSHA256, ref.header.PayloadSHA256) || wire.Seq != ref.header.Seq {
		return fmt.Errorf("%w: frame at %d disagrees with its indexed header", durable.ErrArchiveCorrupt, ref.frameOffset)
	}
	return verifyFrameTail(file, path, ref.frameOffset, fixed, headerBytes, wire, scratch)
}

// close releases every handle the cache opened.
func (c *frameFileCache) close() {
	for kind, file := range c.files {
		_ = file.Close()
		delete(c.files, kind)
	}
}

// AppendCommitted commits records atomically through store and returns the
// assigned header and freshness flag of every input record in order. Stores
// implementing durable.CommittedFactStore execute it in one write path; other
// stores fall back to Get, Append, and Get.
func AppendCommitted(ctx context.Context, store durable.FactStore, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	if store == nil {
		return nil, durable.ErrClosed
	}
	if committed, ok := store.(durable.CommittedFactStore); ok {
		return committed.AppendCommitted(ctx, records...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(records) == 0 {
		if err := store.Append(ctx); err != nil {
			return nil, err
		}
		return []durable.CommittedFact{}, nil
	}
	prepared, _, err := prepareFactBatch(records)
	if err != nil {
		return nil, err
	}
	existed := make(map[event.EventID]bool, len(prepared))
	for _, rec := range prepared {
		if _, checked := existed[rec.Header.ID]; checked {
			continue
		}
		_, found, err := store.Get(ctx, rec.Header.Scope, rec.Header.ID)
		if err != nil {
			return nil, err
		}
		existed[rec.Header.ID] = found
	}
	if err := store.Append(ctx, records...); err != nil {
		return nil, err
	}
	freshSeen := make(map[event.EventID]bool, len(prepared))
	out := make([]durable.CommittedFact, len(prepared))
	for i, rec := range prepared {
		stored, found, err := store.Get(ctx, rec.Header.Scope, rec.Header.ID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("%w: committed fact %q is missing after append", durable.ErrArchiveCorrupt, rec.Header.ID)
		}
		fresh := !existed[rec.Header.ID] && !freshSeen[rec.Header.ID]
		freshSeen[rec.Header.ID] = true
		out[i] = durable.CommittedFact{Header: cloneFactHeader(stored.Header), Fresh: fresh}
	}
	return out, nil
}

// Append commits the records atomically as one durable batch under the scope's
// active frame log: all records are validated and deduplicated against the
// in-memory header index before any byte is written, missing sequence numbers
// and payload digests are filled, and the index updates only after the write
// and sync barrier complete.
func (s *fileFactStore) Append(ctx context.Context, records ...durable.FactRecord) error {
	_, err := s.AppendCommitted(ctx, records...)
	return err
}

// AppendCommitted commits records atomically under the scope's active frame log
// and returns the assigned header and freshness flag of every input record in order.
func (s *fileFactStore) AppendCommitted(ctx context.Context, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.writeRights {
		return nil, durable.ErrReadWithoutWriteRights
	}
	if len(records) == 0 {
		return []durable.CommittedFact{}, nil
	}
	prepared, scope, err := prepareFactBatch(records)
	if err != nil {
		return nil, err
	}
	state, _, err := s.loadScopeLocked(scope)
	if err != nil {
		return nil, err
	}
	if _, err := s.ensureHistoryLoadedLocked(state); err != nil {
		return nil, err
	}
	idx := state.index
	existingHeader := func(id event.EventID) (durable.FactHeader, bool) {
		ref, held := idx.byID[id]
		if !held {
			return durable.FactHeader{}, false
		}
		return ref.header, true
	}
	selected, err := selectFactBatch(prepared, func(id event.EventID) (string, bool) {
		header, held := existingHeader(id)
		if !held {
			return "", false
		}
		return header.PayloadSHA256, true
	})
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return committedBatchResult(prepared, nil, existingHeader)
	}
	maxSeq, err := assignSequences(selected, idx.maxSeq)
	if err != nil {
		return nil, err
	}
	frames := make([][]byte, len(selected))
	totalBytes := 0
	for i, rec := range selected {
		frame, err := encodeFactFrame(rec)
		if err != nil {
			return nil, err
		}
		frames[i] = frame
		totalBytes += len(frame)
	}
	dir, key, err := s.scopeDir(scope)
	if err != nil {
		return nil, err
	}
	if err := ensureDirectoryHierarchy(s.root, dir); err != nil {
		return nil, err
	}
	buf := make([]byte, 0, totalBytes)
	for _, frame := range frames {
		buf = append(buf, frame...)
	}
	activePath := filepath.Join(dir, activeLogFileName)
	baseOffset := int64(0)
	if state.activeStamp.exists {
		baseOffset = state.activeStamp.size
	}
	newSize, err := appendFileBytesSynced(dir, activePath, buf)
	if err != nil {
		s.dropScopeLocked(key)
		return nil, err
	}
	offset := baseOffset
	for i, rec := range selected {
		header := rec.Header
		ref := &factFrameRef{
			fileKind:    factFileActive,
			frameOffset: offset,
			frameLen:    int64(len(frames[i])),
			bodyLen:     header.BodyLen,
			header:      cloneFactHeader(header),
		}
		ref.bodyOffset = ref.frameOffset + ref.frameLen - 4 - ref.bodyLen
		idx.active = append(idx.active, ref)
		idx.byID[header.ID] = ref
		offset += ref.frameLen
	}
	idx.maxSeq = maxSeq
	if stamp, err := fileStampOf(activePath); err == nil {
		state.activeStamp = stamp
	} else {
		state.activeStamp = logFileStamp{exists: true, size: newSize}
	}
	return committedBatchResult(prepared, selected, existingHeader)
}

// Get reads one fact by identity within scope, verifying its frame CRC32C and
// body SHA-256 before answering it.
func (s *fileFactStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return durable.FactRecord{}, false, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return durable.FactRecord{}, false, err
	}
	if err := scope.Validate(); err != nil {
		return durable.FactRecord{}, false, err
	}
	if id == "" {
		return durable.FactRecord{}, false, durable.ErrEventKeyRequired
	}
	state, _, err := s.loadScopeLocked(scope)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	ref, held := state.index.byID[id]
	if !held && !state.historyLoaded {
		if _, err := s.ensureHistoryLoadedLocked(state); err != nil {
			return durable.FactRecord{}, false, err
		}
		ref, held = state.index.byID[id]
	}
	if !held {
		return durable.FactRecord{}, false, nil
	}
	dir, _, err := s.scopeDir(scope)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	path := filepath.Join(dir, ref.fileKind.fileName())
	data, err := readFileRange(path, ref.frameOffset, ref.frameLen)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	rec, err := decodeFactFrame(scope, data, ref)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	return rec, true, nil
}

// ReadSlice reads up to limit body bytes starting at offset after verifying the
// owning frame's CRC32C and payload SHA-256, naming the total body length and
// whether the fact exists. Zero-limit and past-end reads verify the owning
// frame before returning an empty slice. Returned slices own their backing array.
func (s *fileFactStore) ReadSlice(ctx context.Context, scope durable.Scope, id event.EventID, offset, limit int64) ([]byte, int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, 0, false, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, false, err
	}
	if err := scope.Validate(); err != nil {
		return nil, 0, false, err
	}
	if id == "" {
		return nil, 0, false, durable.ErrEventKeyRequired
	}
	if offset < 0 || limit < 0 {
		return nil, 0, false, fmt.Errorf("ledger: negative slice range offset=%d limit=%d", offset, limit)
	}
	state, _, err := s.loadScopeLocked(scope)
	if err != nil {
		return nil, 0, false, err
	}
	ref, held := state.index.byID[id]
	if !held && !state.historyLoaded {
		if _, err := s.ensureHistoryLoadedLocked(state); err != nil {
			return nil, 0, false, err
		}
		ref, held = state.index.byID[id]
	}
	if !held {
		return nil, 0, false, nil
	}
	totalLen := ref.bodyLen
	dir, _, err := s.scopeDir(scope)
	if err != nil {
		return nil, totalLen, false, err
	}
	if offset >= totalLen || limit == 0 {
		cache := newFrameFileCache(scope, dir)
		defer cache.close()
		verifyBuf := make([]byte, factVerifyChunkBytes)
		if err := cache.verify(ref, verifyBuf); err != nil {
			return nil, totalLen, false, err
		}
		return []byte{}, totalLen, true, nil
	}
	path := filepath.Join(dir, ref.fileKind.fileName())
	data, err := readFileRange(path, ref.frameOffset, ref.frameLen)
	if err != nil {
		return nil, totalLen, false, err
	}
	record, err := decodeFactFrame(scope, data, ref)
	if err != nil {
		return nil, totalLen, false, err
	}
	end := offset + limit
	if end > totalLen || end < offset {
		end = totalLen
	}
	return append([]byte(nil), record.Body[offset:end]...), totalLen, true, nil
}

// Scan filters the compact frame headers of query.Scope, orders matched
// records by (Timestamp, ID), pages them with Offset and Limit, verifies the
// trailing CRC32C and payload SHA-256 of matched frames when HeadersOnly is
// true without keeping bodies, and reads bodies when HeadersOnly is false.
func (s *fileFactStore) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, err
	}
	state, freshActive, err := s.loadScopeLocked(query.Scope)
	if err != nil {
		return nil, err
	}
	freshHistory, err := s.ensureHistoryLoadedLocked(state)
	if err != nil {
		return nil, err
	}
	typeSet := make(map[string]struct{}, len(query.Types))
	for _, typ := range query.Types {
		typeSet[typ] = struct{}{}
	}
	matched := make([]*factFrameRef, 0, len(state.index.byID))
	for _, ref := range state.index.byID {
		if !factHeaderMatchesQuery(ref.header, typeSet, query) {
			continue
		}
		matched = append(matched, ref)
	}
	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i].header, matched[j].header
		if !a.Timestamp.Equal(b.Timestamp) {
			return a.Timestamp.Before(b.Timestamp)
		}
		return a.ID < b.ID
	})
	if query.Offset > 0 {
		if query.Offset >= len(matched) {
			return []durable.FactRecord{}, nil
		}
		matched = matched[query.Offset:]
	}
	if query.Limit > 0 && query.Limit < len(matched) {
		matched = matched[:query.Limit]
	}
	dir, _, err := s.scopeDir(query.Scope)
	if err != nil {
		return nil, err
	}
	cache := newFrameFileCache(query.Scope, dir)
	defer cache.close()
	out := make([]durable.FactRecord, 0, len(matched))
	if query.HeadersOnly {
		verifyBuf := make([]byte, factVerifyChunkBytes)
		for _, ref := range matched {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			alreadyVerified := (ref.fileKind == factFileActive && freshActive) || (ref.fileKind == factFileHistory && freshHistory)
			if !alreadyVerified {
				if err := cache.verify(ref, verifyBuf); err != nil {
					return nil, err
				}
			}
			out = append(out, durable.FactRecord{Header: cloneFactHeader(ref.header)})
		}
		return out, nil
	}
	for _, ref := range matched {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rec, err := cache.read(ref)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// ScanActiveHeaders returns verified headers from active.log without reading history.log.
func (s *fileFactStore) ScanActiveHeaders(ctx context.Context, scope durable.Scope) ([]durable.FactRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	state, freshActive, err := s.loadScopeLocked(scope)
	if err != nil {
		return nil, err
	}
	matched := append([]*factFrameRef(nil), state.index.active...)
	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i].header, matched[j].header
		if !a.Timestamp.Equal(b.Timestamp) {
			return a.Timestamp.Before(b.Timestamp)
		}
		return a.ID < b.ID
	})
	dir, _, err := s.scopeDir(scope)
	if err != nil {
		return nil, err
	}
	var cache *frameFileCache
	var verifyBuf []byte
	if !freshActive {
		cache = newFrameFileCache(scope, dir)
		defer cache.close()
		verifyBuf = make([]byte, factVerifyChunkBytes)
	}
	out := make([]durable.FactRecord, 0, len(matched))
	for _, ref := range matched {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !freshActive {
			if err := cache.verify(ref, verifyBuf); err != nil {
				return nil, err
			}
		}
		out = append(out, durable.FactRecord{Header: cloneFactHeader(ref.header)})
	}
	return out, nil
}

// RotateToHistory moves the frames of scope with Seq below keepFromSeq from
// active.log into history.log behind a full sync barrier, rewrites active.log
// with the retained frames through a temp file and atomic rename, syncs the
// scope directory, and updates the compact index offsets incrementally.
func (s *fileFactStore) RotateToHistory(ctx context.Context, scope durable.Scope, keepFromSeq int64) (durable.RotateResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return durable.RotateResult{}, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return durable.RotateResult{}, err
	}
	if !s.writeRights {
		return durable.RotateResult{}, durable.ErrReadWithoutWriteRights
	}
	if err := scope.Validate(); err != nil {
		return durable.RotateResult{}, err
	}
	state, _, err := s.loadScopeLocked(scope)
	if err != nil {
		return durable.RotateResult{}, err
	}
	if _, err := s.ensureHistoryLoadedLocked(state); err != nil {
		return durable.RotateResult{}, err
	}
	idx := state.index
	dir, key, err := s.scopeDir(scope)
	if err != nil {
		return durable.RotateResult{}, err
	}
	fail := func(cause error) (durable.RotateResult, error) {
		s.dropScopeLocked(key)
		return durable.RotateResult{}, cause
	}
	var toArchive, kept []*factFrameRef
	for _, ref := range idx.active {
		if ref.header.Seq < keepFromSeq {
			toArchive = append(toArchive, ref)
		} else {
			kept = append(kept, ref)
		}
	}
	if len(toArchive) == 0 {
		return durable.RotateResult{
			Scope:        scope,
			Archived:     0,
			Remaining:    len(idx.active),
			ActiveBytes:  state.activeStamp.size,
			HistoryBytes: state.historyStamp.size,
		}, nil
	}
	activePath := filepath.Join(dir, activeLogFileName)
	historyPath := filepath.Join(dir, historyLogFileName)
	historyByID := make(map[event.EventID]*factFrameRef, len(idx.history))
	for _, ref := range idx.history {
		historyByID[ref.header.ID] = ref
	}
	var framesToAppend [][]byte
	var appendedRefs []*factFrameRef
	for _, ref := range toArchive {
		raw, err := readFileRange(activePath, ref.frameOffset, ref.frameLen)
		if err != nil {
			return fail(err)
		}
		if _, err := decodeFactFrame(scope, raw, ref); err != nil {
			return fail(err)
		}
		if existing, held := historyByID[ref.header.ID]; held {
			if !strings.EqualFold(existing.header.PayloadSHA256, ref.header.PayloadSHA256) {
				return fail(fmt.Errorf("%w: fact %q differs between active.log and history.log", durable.ErrArchiveCorrupt, ref.header.ID))
			}
			continue
		}
		framesToAppend = append(framesToAppend, raw)
		appendedRefs = append(appendedRefs, ref)
	}
	keptRaw := make([][]byte, 0, len(kept))
	for _, ref := range kept {
		raw, err := readFileRange(activePath, ref.frameOffset, ref.frameLen)
		if err != nil {
			return fail(err)
		}
		if _, err := decodeFactFrame(scope, raw, ref); err != nil {
			return fail(err)
		}
		keptRaw = append(keptRaw, raw)
	}
	baseHistorySize := int64(0)
	if state.historyStamp.exists {
		baseHistorySize = state.historyStamp.size
	}
	intentPath := filepath.Join(dir, rotateIntentFileName)
	if err := writeRotateIntent(dir, rotateIntent{
		BaseHistorySize: baseHistorySize,
		KeepFromSeq:     keepFromSeq,
	}); err != nil {
		return fail(err)
	}
	newHistorySize := baseHistorySize
	if len(framesToAppend) > 0 {
		histBuf := make([]byte, 0)
		for _, raw := range framesToAppend {
			histBuf = append(histBuf, raw...)
		}
		written, err := appendFileBytesSynced(dir, historyPath, histBuf)
		if err != nil {
			if curSize, exists, statErr := statLogSize(historyPath); statErr == nil && (!exists || curSize == baseHistorySize) {
				_ = os.Remove(intentPath)
				_ = syncDir(dir)
			}
			return fail(err)
		}
		newHistorySize = written
	}
	tempPath := filepath.Join(dir, activeLogSwitchFileName)
	var keptBuf []byte
	for _, raw := range keptRaw {
		keptBuf = append(keptBuf, raw...)
	}
	if err := writeFileBytesSynced(tempPath, keptBuf); err != nil {
		_ = os.Remove(tempPath)
		return fail(err)
	}
	if err := os.Rename(tempPath, activePath); err != nil {
		_ = os.Remove(tempPath)
		return fail(fmt.Errorf("ledger: replace %s: %w", activePath, err))
	}
	if err := syncDir(dir); err != nil {
		return fail(err)
	}
	if err := os.Remove(intentPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	if err := syncDir(dir); err != nil {
		return fail(err)
	}
	appendedSet := make(map[*factFrameRef]bool, len(appendedRefs))
	for _, ref := range appendedRefs {
		appendedSet[ref] = true
	}
	for _, ref := range toArchive {
		if appendedSet[ref] {
			continue
		}
		if hist, held := historyByID[ref.header.ID]; held {
			idx.byID[ref.header.ID] = hist
		}
	}
	historyOffset := baseHistorySize
	for _, ref := range appendedRefs {
		ref.fileKind = factFileHistory
		ref.frameOffset = historyOffset
		ref.bodyOffset = historyOffset + ref.frameLen - 4 - ref.bodyLen
		historyOffset += ref.frameLen
		idx.history = append(idx.history, ref)
		idx.byID[ref.header.ID] = ref
	}
	activeOffset := int64(0)
	for _, ref := range kept {
		ref.fileKind = factFileActive
		ref.frameOffset = activeOffset
		ref.bodyOffset = activeOffset + ref.frameLen - 4 - ref.bodyLen
		activeOffset += ref.frameLen
	}
	idx.active = kept
	for _, ref := range kept {
		if existing, held := idx.byID[ref.header.ID]; !held || existing == ref {
			idx.byID[ref.header.ID] = ref
		}
	}
	if stamp, err := fileStampOf(activePath); err == nil {
		state.activeStamp = stamp
	} else {
		state.activeStamp = logFileStamp{exists: true, size: activeOffset}
	}
	if stamp, err := fileStampOf(historyPath); err == nil {
		state.historyStamp = stamp
	} else {
		state.historyStamp = logFileStamp{exists: true, size: newHistorySize}
	}
	return durable.RotateResult{
		Scope:        scope,
		Archived:     len(toArchive),
		Remaining:    len(kept),
		ActiveBytes:  activeOffset,
		HistoryBytes: newHistorySize,
	}, nil
}

// Close releases the root write lock and drops every scope index. Close is
// idempotent; every later operation answers durable.ErrClosed.
func (s *fileFactStore) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.scopes = nil
	s.hottest = nil
	s.coldest = nil
	err := s.lock.release()
	s.lock = nil
	return err
}

// ListScopes answers every scope whose directory holds a log, enumerating the
// storage root with ReadDir and Stat alone without opening any scope log.
func (s *fileFactStore) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var scopes []durable.Scope
	if scopeHasLog(filepath.Join(s.root, frameworkRangeDirName)) {
		scopes = append(scopes, durable.Framework())
	}
	agentsDir := filepath.Join(s.root, sessionRangeDirName)
	agents, err := os.ReadDir(agentsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return scopes, nil
		}
		return nil, err
	}
	type sessionEntry struct {
		scope   durable.Scope
		agentID string
		session string
	}
	var sessions []sessionEntry
	for _, agentEntry := range agents {
		if !agentEntry.IsDir() {
			continue
		}
		agentID, ok := unrangePartOf(agentEntry.Name())
		if !ok || agentID == "" {
			continue
		}
		agentDir := filepath.Join(agentsDir, agentEntry.Name())
		held, err := os.ReadDir(agentDir)
		if err != nil {
			return nil, err
		}
		for _, sessionEntryInfo := range held {
			if !sessionEntryInfo.IsDir() {
				continue
			}
			sessionID, ok := unrangePartOf(sessionEntryInfo.Name())
			if !ok || sessionID == "" {
				continue
			}
			dir := filepath.Join(agentDir, sessionEntryInfo.Name())
			if !scopeHasLog(dir) {
				continue
			}
			sessions = append(sessions, sessionEntry{
				scope: durable.Session(event.Address{
					AgentID:   event.AgentID(agentID),
					SessionID: event.SessionID(sessionID),
				}),
				agentID: agentID,
				session: sessionID,
			})
		}
	}
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].agentID != sessions[j].agentID {
			return sessions[i].agentID < sessions[j].agentID
		}
		return sessions[i].session < sessions[j].session
	})
	for _, entry := range sessions {
		scopes = append(scopes, entry.scope)
	}
	return scopes, nil
}

// statSessionWatermarks stats active.log and history.log of every session
// scope directory without opening any log.
func (s *fileFactStore) statSessionWatermarks() (map[string][2]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, durable.ErrClosed
	}
	marks := make(map[string][2]int64)
	agentsDir := filepath.Join(s.root, sessionRangeDirName)
	agents, err := os.ReadDir(agentsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return marks, nil
		}
		return nil, err
	}
	for _, agentEntry := range agents {
		if !agentEntry.IsDir() {
			continue
		}
		agentDir := filepath.Join(agentsDir, agentEntry.Name())
		sessions, err := os.ReadDir(agentDir)
		if err != nil {
			return nil, err
		}
		for _, sessionEntry := range sessions {
			if !sessionEntry.IsDir() {
				continue
			}
			dir := filepath.Join(agentDir, sessionEntry.Name())
			activeSize, activeExists, err := statLogSize(filepath.Join(dir, activeLogFileName))
			if err != nil {
				return nil, err
			}
			historySize, historyExists, err := statLogSize(filepath.Join(dir, historyLogFileName))
			if err != nil {
				return nil, err
			}
			if !activeExists && !historyExists {
				continue
			}
			key := sessionRangeDirName + "/" + agentEntry.Name() + "/" + sessionEntry.Name()
			marks[key] = [2]int64{activeSize, historySize}
		}
	}
	return marks, nil
}
