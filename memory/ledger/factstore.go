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
	factFrameFixedBytes  = 12
	factFrameMinBytes    = factFrameFixedBytes + 2 + 4
	factFrameMaxBytes    = 64 << 20
	factMaxHeaderBytes   = 8 << 20
	factVerifyChunkBytes = 32 << 10
)

var (
	factFrameMagic = [4]byte{'T', 'G', 'F', 'S'}
	factCRCTable   = crc32.MakeTable(crc32.Castagnoli)
)

// ErrFactFrameTooLarge reports one record whose encoded frame exceeds the
// frame bound before any byte of it is written.
var ErrFactFrameTooLarge = errors.New("memory: fact frame exceeds the frame bound")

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

type checkpointEnvelope struct {
	CutSeq        int64  `json:"cut_seq"`
	Payload       []byte `json:"payload"`
	PayloadSHA256 string `json:"payload_sha256"`
}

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

func cloneBytes(src []byte) []byte {
	if src == nil {
		return nil
	}
	out := make([]byte, len(src))
	copy(out, src)
	return out
}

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

func cloneFactHeader(header durable.FactHeader) durable.FactHeader {
	header.Meta = cloneStringMap(header.Meta)
	return header
}

func payloadSHA256(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func sortScopes(seen map[durable.Scope]struct{}) []durable.Scope {
	var scopes []durable.Scope
	type sessionScope struct {
		scope durable.Scope
		addr  event.Address
	}
	var sessions []sessionScope
	hasFramework := false
	for scope := range seen {
		if scope.IsFramework() {
			hasFramework = true
			continue
		}
		addr, ok := scope.Address()
		if !ok {
			continue
		}
		sessions = append(sessions, sessionScope{scope: scope, addr: addr})
	}
	if hasFramework {
		scopes = append(scopes, durable.Framework())
	}
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].addr.AgentID != sessions[j].addr.AgentID {
			return sessions[i].addr.AgentID < sessions[j].addr.AgentID
		}
		return sessions[i].addr.SessionID < sessions[j].addr.SessionID
	})
	for _, item := range sessions {
		scopes = append(scopes, item.scope)
	}
	return scopes
}

type factFrameRef struct {
	frameOffset int64
	frameLen    int64
	bodyLen     int64
	header      durable.FactHeader
}

type factOffsetHeaderIndex struct {
	byID   map[event.EventID]*factFrameRef
	maxSeq int64
}

func newFactOffsetHeaderIndex() *factOffsetHeaderIndex {
	return &factOffsetHeaderIndex{byID: make(map[event.EventID]*factFrameRef)}
}

func equalStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		other, ok := b[key]
		if !ok || other != value {
			return false
		}
	}
	return true
}

func sameFactIdentityHeader(a, b durable.FactHeader) bool {
	return a.BodyLen == b.BodyLen &&
		strings.EqualFold(a.PayloadSHA256, b.PayloadSHA256) &&
		a.Type == b.Type &&
		a.Summary == b.Summary &&
		a.CausationID == b.CausationID &&
		a.CorrelationID == b.CorrelationID &&
		equalStringMap(a.Meta, b.Meta)
}

func (idx *factOffsetHeaderIndex) register(ref *factFrameRef) error {
	if existing, held := idx.byID[ref.header.ID]; held {
		if existing.header.Seq != ref.header.Seq || !sameFactIdentityHeader(existing.header, ref.header) {
			return fmt.Errorf("%w: fact %q appears with conflicting headers in %s", durable.ErrArchiveCorrupt, ref.header.ID, activeLogFileName)
		}
		return nil
	}
	idx.byID[ref.header.ID] = ref
	if ref.header.Seq > idx.maxSeq {
		idx.maxSeq = ref.header.Seq
	}
	return nil
}

type logFileStamp struct {
	exists      bool
	size        int64
	modTimeNano int64
}

type scopeGate struct {
	mu   sync.RWMutex
	refs int
}

type scopeLogState struct {
	scope       durable.Scope
	key         string
	index       *factOffsetHeaderIndex
	activeStamp logFileStamp
	newer       *scopeLogState
	older       *scopeLogState
}

const defaultResidentScopeLimit = 64

type fileFactStore struct {
	// closeMu serializes idempotent Close calls until in-flight operations drain.
	closeMu sync.Mutex
	// mu protects closed, gates, scopes, hottest, coldest, lock, and LRU links.
	// File I/O runs outside mu under the per-scope gate lock.
	mu          sync.Mutex
	opWG        sync.WaitGroup
	root        string
	writeRights bool
	lock        *rootWriteLock
	closed      bool
	gates       map[string]*scopeGate
	scopes      map[string]*scopeLogState
	hottest     *scopeLogState
	coldest     *scopeLogState
	residentCap int
}

type scopeLease struct {
	store *fileFactStore
	key   string
	gate  *scopeGate
	write bool
}

func (l *scopeLease) upgradeToWrite() {
	if l.write {
		return
	}
	l.gate.mu.RUnlock()
	l.gate.mu.Lock()
	l.write = true
}

func (l *scopeLease) release() {
	if l.write {
		l.gate.mu.Unlock()
	} else {
		l.gate.mu.RUnlock()
	}
	l.store.mu.Lock()
	l.gate.refs--
	if l.gate.refs == 0 && l.store.gates != nil {
		delete(l.store.gates, l.key)
	}
	l.store.mu.Unlock()
	l.store.opWG.Done()
}

var _ durable.FactStore = (*fileFactStore)(nil)

func newFileFactStore(root string, writeRights bool, lock *rootWriteLock) *fileFactStore {
	return &fileFactStore{
		root:        root,
		writeRights: writeRights,
		lock:        lock,
		gates:       make(map[string]*scopeGate),
		scopes:      make(map[string]*scopeLogState),
		residentCap: defaultResidentScopeLimit,
	}
}

func (s *fileFactStore) checkOpen() error {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return durable.ErrClosed
	}
	return nil
}

func (s *fileFactStore) acquireScope(key string, write bool) (*scopeLease, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, durable.ErrClosed
	}
	if s.gates == nil {
		s.gates = make(map[string]*scopeGate)
	}
	gate := s.gates[key]
	if gate == nil {
		gate = &scopeGate{}
		s.gates[key] = gate
	}
	gate.refs++
	s.opWG.Add(1)
	s.mu.Unlock()
	if write {
		gate.mu.Lock()
	} else {
		gate.mu.RLock()
	}
	return &scopeLease{store: s, key: key, gate: gate, write: write}, nil
}

func normalizeFactRecord(scope durable.Scope, raw durable.FactRecord) (durable.FactRecord, error) {
	rec := durable.FactRecord{Header: raw.Header, Body: raw.Body}
	rec.Header.Meta = cloneStringMap(raw.Header.Meta)
	if rec.Header.Scope.IsZero() {
		rec.Header.Scope = scope
	} else if rec.Header.Scope != scope {
		return durable.FactRecord{}, fmt.Errorf("%w: record %q scope %s does not match target %s",
			durable.ErrScopeOwnerMismatch, rec.Header.ID, rec.Header.Scope, scope)
	}
	if rec.Header.BodyLen == 0 && len(rec.Body) > 0 {
		rec.Header.BodyLen = int64(len(rec.Body))
	}
	if err := rec.Validate(); err != nil {
		return durable.FactRecord{}, err
	}
	if rec.Header.Seq != 0 {
		return durable.FactRecord{}, fmt.Errorf("ledger: fact %q preset sequence %d is not allowed on append", rec.Header.ID, rec.Header.Seq)
	}
	digest := payloadSHA256(rec.Body)
	if rec.Header.PayloadSHA256 == "" {
		rec.Header.PayloadSHA256 = digest
	} else if !strings.EqualFold(rec.Header.PayloadSHA256, digest) {
		return durable.FactRecord{}, fmt.Errorf("%w: fact %q payload checksum disagrees with its body", durable.ErrArchiveCorrupt, rec.Header.ID)
	}
	return rec, nil
}

func prepareFactBatch(scope durable.Scope, records []durable.FactRecord) ([]durable.FactRecord, error) {
	out := make([]durable.FactRecord, len(records))
	for i, raw := range records {
		rec, err := normalizeFactRecord(scope, raw)
		if err != nil {
			return nil, err
		}
		out[i] = rec
	}
	return out, nil
}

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

func selectFactBatch(prepared []durable.FactRecord, existing func(event.EventID) (durable.FactHeader, bool)) ([]durable.FactRecord, error) {
	seen := make(map[event.EventID]durable.FactHeader, len(prepared))
	out := make([]durable.FactRecord, 0, len(prepared))
	for _, rec := range prepared {
		if prior, dup := seen[rec.Header.ID]; dup {
			if !sameFactIdentityHeader(prior, rec.Header) {
				return nil, fmt.Errorf("%w: fact %q appears with different content in one batch", durable.ErrConflict, rec.Header.ID)
			}
			continue
		}
		if stored, held := existing(rec.Header.ID); held {
			if !sameFactIdentityHeader(stored, rec.Header) {
				return nil, fmt.Errorf("%w: fact %q is stored with different content", durable.ErrConflict, rec.Header.ID)
			}
			seen[rec.Header.ID] = stored
			continue
		}
		seen[rec.Header.ID] = rec.Header
		out = append(out, rec)
	}
	return out, nil
}

func assignSequences(records []durable.FactRecord, maxSeq int64) int64 {
	next := maxSeq + 1
	for i := range records {
		records[i].Header.Seq = next
		next++
	}
	return next - 1
}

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
	return durable.FactRecord{Header: headerOfWire(wire, scope), Body: cloneBytes(body)}, nil
}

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

func scopeHasState(dir string) bool {
	if stamp, err := fileStampOf(filepath.Join(dir, activeLogFileName)); err == nil && stamp.exists {
		return true
	}
	stamp, err := fileStampOf(filepath.Join(dir, checkpointFileName))
	return err == nil && stamp.exists
}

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

func (s *fileFactStore) scanLogHeaders(scope durable.Scope, path string) ([]*factFrameRef, logFileStamp, error) {
	stamp, err := fileStampOf(path)
	if err != nil {
		return nil, logFileStamp{}, err
	}
	if !stamp.exists {
		return nil, stamp, nil
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, logFileStamp{}, nil
		}
		return nil, stamp, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, stamp, err
	}
	size := info.Size()
	var refs []*factFrameRef
	verifyBuf := make([]byte, factVerifyChunkBytes)
	offset := int64(0)
	for offset < size {
		if size-offset < factFrameFixedBytes {
			return nil, stamp, fmt.Errorf("%w: %s ends with an incomplete frame prefix at offset %d", durable.ErrArchiveCorrupt, path, offset)
		}
		var fixed [factFrameFixedBytes]byte
		if _, err := file.ReadAt(fixed[:], offset); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, stamp, fmt.Errorf("%w: %s frame prefix at offset %d is truncated", durable.ErrArchiveCorrupt, path, offset)
			}
			return nil, stamp, err
		}
		if !bytes.Equal(fixed[0:4], factFrameMagic[:]) {
			return nil, stamp, fmt.Errorf("%w: %s has an invalid frame magic at offset %d", durable.ErrArchiveCorrupt, path, offset)
		}
		totalLen := int64(binary.LittleEndian.Uint32(fixed[4:8]))
		headerLen := int64(binary.LittleEndian.Uint32(fixed[8:12]))
		if totalLen < factFrameMinBytes || totalLen > factFrameMaxBytes || headerLen <= 0 ||
			headerLen > factMaxHeaderBytes || int64(factFrameFixedBytes)+headerLen+4 > totalLen {
			return nil, stamp, fmt.Errorf("%w: %s has an invalid frame length at offset %d (total=%d header=%d)",
				durable.ErrArchiveCorrupt, path, offset, totalLen, headerLen)
		}
		headerEnd := offset + factFrameFixedBytes + headerLen
		if headerEnd > size {
			return nil, stamp, fmt.Errorf("%w: %s ends with an incomplete frame header at offset %d", durable.ErrArchiveCorrupt, path, offset)
		}
		headerBytes := make([]byte, headerLen)
		if _, err := file.ReadAt(headerBytes, offset+factFrameFixedBytes); err != nil {
			return nil, stamp, fmt.Errorf("%w: %s frame header at offset %d is truncated", durable.ErrArchiveCorrupt, path, offset)
		}
		var wire factWireHeader
		if err := json.Unmarshal(headerBytes, &wire); err != nil {
			return nil, stamp, fmt.Errorf("%w: %s has an unreadable frame header at offset %d: %v",
				durable.ErrArchiveCorrupt, path, offset, err)
		}
		bodyLen := totalLen - factFrameFixedBytes - headerLen - 4
		if wire.ID == "" || wire.PayloadSHA256 == "" || wire.Seq <= 0 || wire.BodyLen != bodyLen {
			return nil, stamp, fmt.Errorf("%w: %s frame at offset %d carries an inconsistent header (declared body=%d implied=%d)",
				durable.ErrArchiveCorrupt, path, offset, wire.BodyLen, bodyLen)
		}
		frameEnd := offset + totalLen
		if frameEnd > size {
			return nil, stamp, fmt.Errorf("%w: %s ends with an incomplete frame body at offset %d", durable.ErrArchiveCorrupt, path, offset)
		}
		if err := verifyFrameTail(file, path, offset, fixed, headerBytes, wire, verifyBuf); err != nil {
			return nil, stamp, err
		}
		refs = append(refs, &factFrameRef{
			frameOffset: offset,
			frameLen:    totalLen,
			bodyLen:     bodyLen,
			header:      headerOfWire(wire, scope),
		})
		offset = frameEnd
	}
	return refs, logFileStamp{exists: true, size: info.Size(), modTimeNano: info.ModTime().UnixNano()}, nil
}

func (s *fileFactStore) scopeDir(scope durable.Scope) (string, string, error) {
	key, err := scopeRangeKey(scope)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(s.root, filepath.FromSlash(key)), key, nil
}

func (s *fileFactStore) buildScopeIndex(scope durable.Scope, dir string) (*factOffsetHeaderIndex, logFileStamp, error) {
	idx := newFactOffsetHeaderIndex()
	refs, activeStamp, err := s.scanLogHeaders(scope, filepath.Join(dir, activeLogFileName))
	if err != nil {
		return nil, logFileStamp{}, err
	}
	for _, ref := range refs {
		if err := idx.register(ref); err != nil {
			return nil, logFileStamp{}, err
		}
	}
	return idx, activeStamp, nil
}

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

func (s *fileFactStore) evictColdScopesLocked() {
	for s.residentCap > 0 && len(s.scopes) > s.residentCap && s.coldest != nil {
		cold := s.coldest
		s.unlinkScopeLocked(cold)
		delete(s.scopes, cold.key)
	}
}

func (s *fileFactStore) dropScopeLocked(key string) {
	if state, held := s.scopes[key]; held {
		s.unlinkScopeLocked(state)
		delete(s.scopes, key)
	}
}

func (s *fileFactStore) loadScopeState(scope durable.Scope, key, dir string, lease *scopeLease) (*scopeLogState, error) {
	activePath := filepath.Join(dir, activeLogFileName)
	for {
		s.mu.Lock()
		state, held := s.scopes[key]
		if held {
			s.touchScopeLocked(state)
		}
		s.mu.Unlock()

		if held {
			activeStamp, err := fileStampOf(activePath)
			if err != nil {
				return nil, err
			}
			if !activeStamp.exists && len(state.index.byID) > 0 {
				return nil, fmt.Errorf("%w: %s is missing", durable.ErrArchiveCorrupt, activePath)
			}
			if activeStamp == state.activeStamp {
				return state, nil
			}
			if !lease.write {
				lease.upgradeToWrite()
				continue
			}
			s.mu.Lock()
			s.dropScopeLocked(key)
			s.mu.Unlock()
		} else if !lease.write {
			lease.upgradeToWrite()
			continue
		}

		idx, activeStamp, err := s.buildScopeIndex(scope, dir)
		if err != nil {
			return nil, err
		}
		fresh := &scopeLogState{
			scope:       scope,
			key:         key,
			index:       idx,
			activeStamp: activeStamp,
		}
		s.mu.Lock()
		s.scopes[key] = fresh
		s.touchScopeLocked(fresh)
		s.evictColdScopesLocked()
		s.mu.Unlock()
		return fresh, nil
	}
}

type frameFileCache struct {
	scope durable.Scope
	path  string
	file  *os.File
}

func newFrameFileCache(scope durable.Scope, dir string) *frameFileCache {
	return &frameFileCache{
		scope: scope,
		path:  filepath.Join(dir, activeLogFileName),
	}
}

func (c *frameFileCache) openFile() (*os.File, error) {
	if c.file != nil {
		return c.file, nil
	}
	opened, err := os.Open(c.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s is missing", durable.ErrArchiveCorrupt, c.path)
		}
		return nil, fmt.Errorf("ledger: open %s: %w", c.path, err)
	}
	c.file = opened
	return opened, nil
}

func (c *frameFileCache) read(ref *factFrameRef) (durable.FactRecord, error) {
	file, err := c.openFile()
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

func (c *frameFileCache) close() {
	if c.file != nil {
		_ = c.file.Close()
		c.file = nil
	}
}

// AppendCommitted commits records atomically into scope's active.log and
// returns the assigned header and freshness flag of every input record in order.
func (s *fileFactStore) AppendCommitted(ctx context.Context, scope durable.Scope, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.writeRights {
		return nil, durable.ErrReadWithoutWriteRights
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return []durable.CommittedFact{}, nil
	}
	prepared, err := prepareFactBatch(scope, records)
	if err != nil {
		return nil, err
	}
	dir, key, err := s.scopeDir(scope)
	if err != nil {
		return nil, err
	}
	lease, err := s.acquireScope(key, true)
	if err != nil {
		return nil, err
	}
	defer lease.release()
	state, err := s.loadScopeState(scope, key, dir, lease)
	if err != nil {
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
	selected, err := selectFactBatch(prepared, existingHeader)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return committedBatchResult(prepared, nil, existingHeader)
	}
	maxSeq := assignSequences(selected, idx.maxSeq)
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
	if err := ensureDirectoryHierarchy(s.root, dir); err != nil {
		return nil, err
	}
	buf := make([]byte, 0, totalBytes)
	for _, frame := range frames {
		buf = append(buf, frame...)
	}
	activePath := filepath.Join(dir, activeLogFileName)
	newSize, err := appendFileBytesSynced(dir, activePath, buf)
	if err != nil {
		s.mu.Lock()
		s.dropScopeLocked(key)
		s.mu.Unlock()
		return nil, err
	}
	offset := newSize - int64(totalBytes)
	for i, rec := range selected {
		header := rec.Header
		ref := &factFrameRef{
			frameOffset: offset,
			frameLen:    int64(len(frames[i])),
			bodyLen:     header.BodyLen,
			header:      cloneFactHeader(header),
		}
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
	if err := s.checkOpen(); err != nil {
		return durable.FactRecord{}, false, err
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
	dir, key, err := s.scopeDir(scope)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	lease, err := s.acquireScope(key, false)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	defer lease.release()
	state, err := s.loadScopeState(scope, key, dir, lease)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	ref, held := state.index.byID[id]
	if !held {
		return durable.FactRecord{}, false, nil
	}
	path := filepath.Join(dir, activeLogFileName)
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

// Scan filters the compact frame headers of query.Scope, orders matched
// records by ascending Seq (tie-breaking on ID), pages them with Offset and
// Limit, returns cloned verified headers when HeadersOnly is true without
// re-reading frame bodies, and reads and verifies bodies when HeadersOnly is
// false.
func (s *fileFactStore) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, err
	}
	dir, key, err := s.scopeDir(query.Scope)
	if err != nil {
		return nil, err
	}
	lease, err := s.acquireScope(key, false)
	if err != nil {
		return nil, err
	}
	defer lease.release()
	state, err := s.loadScopeState(query.Scope, key, dir, lease)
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
		if a.Seq != b.Seq {
			return a.Seq < b.Seq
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
	out := make([]durable.FactRecord, 0, len(matched))
	if query.HeadersOnly {
		for _, ref := range matched {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			out = append(out, durable.FactRecord{Header: cloneFactHeader(ref.header)})
		}
		return out, nil
	}
	cache := newFrameFileCache(query.Scope, dir)
	defer cache.close()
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

// ListScopes answers every scope whose directory holds active.log or
// checkpoint.json, enumerating the storage root with ReadDir and Stat alone.
func (s *fileFactStore) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, durable.ErrClosed
	}
	s.opWG.Add(1)
	s.mu.Unlock()
	defer s.opWG.Done()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	seen := make(map[durable.Scope]struct{})
	if scopeHasState(filepath.Join(s.root, frameworkRangeDirName)) {
		seen[durable.Framework()] = struct{}{}
	}
	agentsDir := filepath.Join(s.root, sessionRangeDirName)
	agents, err := os.ReadDir(agentsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return sortScopes(seen), nil
		}
		return nil, err
	}
	for _, agentEntry := range agents {
		if !agentEntry.IsDir() {
			continue
		}
		agentID, ok := unrangePartOf(agentEntry.Name())
		if !ok || agentID == "" {
			return nil, fmt.Errorf("%w: %s holds an unescaped or invalid session directory %q",
				durable.ErrJournalLegacyLayout, filepath.Join(agentsDir, agentEntry.Name()), agentEntry.Name())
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
				return nil, fmt.Errorf("%w: %s holds an unescaped or invalid session directory %q",
					durable.ErrJournalLegacyLayout, filepath.Join(agentDir, sessionEntryInfo.Name()), sessionEntryInfo.Name())
			}
			dir := filepath.Join(agentDir, sessionEntryInfo.Name())
			if !scopeHasState(dir) {
				continue
			}
			scope := durable.Session(event.Address{
				AgentID:   event.AgentID(agentID),
				SessionID: event.SessionID(sessionID),
			})
			if scope.Validate() == nil {
				seen[scope] = struct{}{}
			}
		}
	}
	return sortScopes(seen), nil
}

// SaveCheckpoint atomically replaces checkpoint.json inside scope's directory
// without touching active.log.
func (s *fileFactStore) SaveCheckpoint(ctx context.Context, scope durable.Scope, cutSeq int64, payload []byte) error {
	if err := s.checkOpen(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.writeRights {
		return durable.ErrReadWithoutWriteRights
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if cutSeq < 0 {
		return fmt.Errorf("ledger: checkpoint cutSeq %d is negative", cutSeq)
	}
	copied := cloneBytes(payload)
	data, err := json.Marshal(checkpointEnvelope{
		CutSeq:        cutSeq,
		Payload:       copied,
		PayloadSHA256: payloadSHA256(copied),
	})
	if err != nil {
		return err
	}
	dir, key, err := s.scopeDir(scope)
	if err != nil {
		return err
	}
	lease, err := s.acquireScope(key, true)
	if err != nil {
		return err
	}
	defer lease.release()
	if err := ensureDirectoryHierarchy(s.root, dir); err != nil {
		return err
	}
	tempPath := filepath.Join(dir, checkpointTempFileName)
	checkpointPath := filepath.Join(dir, checkpointFileName)
	if err := writeFileBytesSynced(tempPath, data); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	if err := os.Rename(tempPath, checkpointPath); err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("ledger: replace %s: %w", checkpointPath, err)
	}
	return syncDir(dir)
}

// LoadCheckpoint reads checkpoint.json from scope's directory, reporting false
// when absent and wrapping durable.ErrArchiveCorrupt when damaged.
func (s *fileFactStore) LoadCheckpoint(ctx context.Context, scope durable.Scope) (durable.CheckpointSnapshot, bool, error) {
	if err := s.checkOpen(); err != nil {
		return durable.CheckpointSnapshot{}, false, err
	}
	if err := ctx.Err(); err != nil {
		return durable.CheckpointSnapshot{}, false, err
	}
	if err := scope.Validate(); err != nil {
		return durable.CheckpointSnapshot{}, false, err
	}
	dir, key, err := s.scopeDir(scope)
	if err != nil {
		return durable.CheckpointSnapshot{}, false, err
	}
	lease, err := s.acquireScope(key, false)
	if err != nil {
		return durable.CheckpointSnapshot{}, false, err
	}
	defer lease.release()
	checkpointPath := filepath.Join(dir, checkpointFileName)
	raw, err := os.ReadFile(checkpointPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return durable.CheckpointSnapshot{}, false, nil
		}
		return durable.CheckpointSnapshot{}, false, err
	}
	var env checkpointEnvelope
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return durable.CheckpointSnapshot{}, false, fmt.Errorf("%w: unreadable %s: %v", durable.ErrArchiveCorrupt, checkpointPath, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return durable.CheckpointSnapshot{}, false, fmt.Errorf("%w: trailing bytes in %s", durable.ErrArchiveCorrupt, checkpointPath)
	}
	if env.CutSeq < 0 {
		return durable.CheckpointSnapshot{}, false, fmt.Errorf("%w: negative cut_seq %d in %s", durable.ErrArchiveCorrupt, env.CutSeq, checkpointPath)
	}
	if env.PayloadSHA256 == "" || !strings.EqualFold(env.PayloadSHA256, payloadSHA256(env.Payload)) {
		return durable.CheckpointSnapshot{}, false, fmt.Errorf("%w: checkpoint payload checksum mismatch in %s", durable.ErrArchiveCorrupt, checkpointPath)
	}
	return durable.CheckpointSnapshot{
		CutSeq:  env.CutSeq,
		Payload: cloneBytes(env.Payload),
	}, true, nil
}

// Close releases the root write lock and drops every scope index. Close is
// idempotent; every later operation answers durable.ErrClosed.
func (s *fileFactStore) Close() error {
	if s == nil {
		return nil
	}
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.opWG.Wait()
	s.mu.Lock()
	s.scopes = nil
	s.gates = nil
	s.hottest = nil
	s.coldest = nil
	lock := s.lock
	s.lock = nil
	s.mu.Unlock()
	return lock.release()
}
