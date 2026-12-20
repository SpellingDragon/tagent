package ledger

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// memoryFact is one stored fact of the in-memory tier beside its encoded frame
// byte length, so rotation reports active and history byte sizes over the same
// frame vocabulary as the file store.
type memoryFact struct {
	header durable.FactHeader
	body   []byte
	size   int64
}

// memoryScopeState is one scope held by MemoryFactStore.
type memoryScopeState struct {
	scope   durable.Scope
	byID    map[event.EventID]*memoryFact
	active  []*memoryFact
	history []*memoryFact
	maxSeq  int64
}

// MemoryFactStore is the in-process FactStore: it answers the six FactStore
// roles over in-memory state and retains nothing across process exit.
type MemoryFactStore struct {
	mu     sync.Mutex
	closed bool
	scopes map[string]*memoryScopeState
}

// NewMemoryFactStore returns an empty in-memory FactStore.
func NewMemoryFactStore() *MemoryFactStore {
	return &MemoryFactStore{scopes: make(map[string]*memoryScopeState)}
}

var _ durable.FactStore = (*MemoryFactStore)(nil)
var _ durable.CommittedFactStore = (*MemoryFactStore)(nil)

// scopeLocked answers one scope state, creating it on demand when create is
// true. The caller holds the store lock.
func (m *MemoryFactStore) scopeLocked(scope durable.Scope, create bool) (*memoryScopeState, error) {
	key, err := scopeRangeKey(scope)
	if err != nil {
		return nil, err
	}
	if m.scopes == nil && create {
		m.scopes = make(map[string]*memoryScopeState)
	}
	if state, held := m.scopes[key]; held {
		return state, nil
	}
	if !create {
		return nil, nil
	}
	state := &memoryScopeState{scope: scope, byID: make(map[event.EventID]*memoryFact)}
	m.scopes[key] = state
	return state, nil
}

// Append commits the records atomically into the in-memory active set,
// validating, deduplicating, filling missing sequence numbers and payload
// digests, and refusing a conflict before any record lands.
func (m *MemoryFactStore) Append(ctx context.Context, records ...durable.FactRecord) error {
	_, err := m.AppendCommitted(ctx, records...)
	return err
}

// AppendCommitted commits records atomically into the in-memory active set and
// returns the assigned header and freshness flag of every input record in order.
func (m *MemoryFactStore) AppendCommitted(ctx context.Context, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return []durable.CommittedFact{}, nil
	}
	prepared, scope, err := prepareFactBatch(records)
	if err != nil {
		return nil, err
	}
	state, err := m.scopeLocked(scope, false)
	if err != nil {
		return nil, err
	}
	lookup := func(id event.EventID) (string, bool) {
		if state == nil {
			return "", false
		}
		fact, held := state.byID[id]
		if !held {
			return "", false
		}
		return fact.header.PayloadSHA256, true
	}
	existingHeader := func(id event.EventID) (durable.FactHeader, bool) {
		if state == nil {
			return durable.FactHeader{}, false
		}
		fact, held := state.byID[id]
		if !held {
			return durable.FactHeader{}, false
		}
		return fact.header, true
	}
	if state != nil {
		for _, rec := range prepared {
			if fact, held := state.byID[rec.Header.ID]; held && !samePayloadCheck(fact.header, fact.body) {
				return nil, fmt.Errorf("%w: fact %q fails its payload checksum", durable.ErrArchiveCorrupt, rec.Header.ID)
			}
		}
	}
	selected, err := selectFactBatch(prepared, lookup)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return committedBatchResult(prepared, nil, existingHeader)
	}
	currentMax := int64(0)
	if state != nil {
		currentMax = state.maxSeq
	}
	maxSeq, err := assignSequences(selected, currentMax)
	if err != nil {
		return nil, err
	}
	sizes := make([]int64, len(selected))
	for i, rec := range selected {
		size, err := factFrameSize(rec)
		if err != nil {
			return nil, err
		}
		sizes[i] = size
	}
	if state == nil {
		state, err = m.scopeLocked(scope, true)
		if err != nil {
			return nil, err
		}
	}
	for i, rec := range selected {
		fact := &memoryFact{
			header: cloneFactHeader(rec.Header),
			body:   append([]byte(nil), rec.Body...),
			size:   sizes[i],
		}
		state.byID[fact.header.ID] = fact
		state.active = append(state.active, fact)
	}
	state.maxSeq = maxSeq
	return committedBatchResult(prepared, selected, existingHeader)
}

// Get reads one fact by identity within scope, verifying its payload SHA-256
// against the recorded header before answering it.
func (m *MemoryFactStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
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
	state, err := m.scopeLocked(scope, false)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	if state == nil {
		return durable.FactRecord{}, false, nil
	}
	fact, held := state.byID[id]
	if !held {
		return durable.FactRecord{}, false, nil
	}
	if !samePayloadCheck(fact.header, fact.body) {
		return durable.FactRecord{}, false, fmt.Errorf("%w: fact %q fails its payload checksum", durable.ErrArchiveCorrupt, id)
	}
	return durable.FactRecord{
		Header: cloneFactHeader(fact.header),
		Body:   append([]byte(nil), fact.body...),
	}, true, nil
}

// samePayloadCheck reports whether one body matches the stored payload digest.
func samePayloadCheck(header durable.FactHeader, body []byte) bool {
	return int64(len(body)) == header.BodyLen && strings.EqualFold(header.PayloadSHA256, payloadSHA256(body))
}

// ReadSlice reads up to limit bytes of one stored body starting at offset and
// names the total body length and whether the fact exists.
func (m *MemoryFactStore) ReadSlice(ctx context.Context, scope durable.Scope, id event.EventID, offset, limit int64) ([]byte, int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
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
	state, err := m.scopeLocked(scope, false)
	if err != nil {
		return nil, 0, false, err
	}
	if state == nil {
		return nil, 0, false, nil
	}
	fact, held := state.byID[id]
	if !held {
		return nil, 0, false, nil
	}
	totalLen := fact.header.BodyLen
	if !samePayloadCheck(fact.header, fact.body) {
		return nil, totalLen, false, fmt.Errorf("%w: fact %q fails its payload checksum", durable.ErrArchiveCorrupt, id)
	}
	if offset >= totalLen || limit == 0 {
		return []byte{}, totalLen, true, nil
	}
	end := offset + limit
	if end > totalLen || end < offset {
		end = totalLen
	}
	return append([]byte(nil), fact.body[offset:end]...), totalLen, true, nil
}

// factHeaderMatchesQuery reports whether one header passes the query type and
// time filters.
func factHeaderMatchesQuery(header durable.FactHeader, typeSet map[string]struct{}, query durable.ScanQuery) bool {
	if len(typeSet) > 0 {
		if _, ok := typeSet[header.Type]; !ok {
			return false
		}
	}
	if !query.Since.IsZero() && header.Timestamp.Before(query.Since) {
		return false
	}
	if !query.Until.IsZero() && header.Timestamp.After(query.Until) {
		return false
	}
	return true
}

// Scan filters the in-memory facts of query.Scope on headers alone, orders them
// by (Timestamp, ID) and pages them with Offset and Limit.
func (m *MemoryFactStore) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, err
	}
	state, err := m.scopeLocked(query.Scope, false)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return []durable.FactRecord{}, nil
	}
	typeSet := make(map[string]struct{}, len(query.Types))
	for _, typ := range query.Types {
		typeSet[typ] = struct{}{}
	}
	matched := make([]*memoryFact, 0, len(state.byID))
	for _, fact := range state.byID {
		if !factHeaderMatchesQuery(fact.header, typeSet, query) {
			continue
		}
		matched = append(matched, fact)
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
	out := make([]durable.FactRecord, 0, len(matched))
	for _, fact := range matched {
		if !samePayloadCheck(fact.header, fact.body) {
			return nil, fmt.Errorf("%w: fact %q fails its payload checksum", durable.ErrArchiveCorrupt, fact.header.ID)
		}
		record := durable.FactRecord{Header: cloneFactHeader(fact.header)}
		if !query.HeadersOnly {
			record.Body = append([]byte(nil), fact.body...)
		}
		out = append(out, record)
	}
	return out, nil
}

// RotateToHistory moves the in-memory active facts with Seq below keepFromSeq
// into the history set and answers the counts and byte sizes after the move.
func (m *MemoryFactStore) RotateToHistory(ctx context.Context, scope durable.Scope, keepFromSeq int64) (durable.RotateResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return durable.RotateResult{}, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return durable.RotateResult{}, err
	}
	if err := scope.Validate(); err != nil {
		return durable.RotateResult{}, err
	}
	state, err := m.scopeLocked(scope, false)
	if err != nil {
		return durable.RotateResult{}, err
	}
	if state == nil {
		return durable.RotateResult{Scope: scope}, nil
	}
	kept := make([]*memoryFact, 0, len(state.active))
	archived := 0
	for _, fact := range state.active {
		if fact.header.Seq < keepFromSeq {
			state.history = append(state.history, fact)
			archived++
		} else {
			kept = append(kept, fact)
		}
	}
	state.active = kept
	var activeBytes, historyBytes int64
	for _, fact := range state.active {
		activeBytes += fact.size
	}
	for _, fact := range state.history {
		historyBytes += fact.size
	}
	return durable.RotateResult{
		Scope:        scope,
		Archived:     archived,
		Remaining:    len(state.active),
		ActiveBytes:  activeBytes,
		HistoryBytes: historyBytes,
	}, nil
}

// Close ends the in-memory store and drops its state. Close is idempotent;
// every later operation answers durable.ErrClosed.
func (m *MemoryFactStore) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	m.scopes = nil
	return nil
}

// ListScopes answers every scope held in memory, framework first beside the
// session scopes ordered by (agent, session).
func (m *MemoryFactStore) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var scopes []durable.Scope
	type sessionScope struct {
		scope durable.Scope
		addr  event.Address
	}
	var sessions []sessionScope
	for _, state := range m.scopes {
		if state.scope.IsFramework() {
			scopes = append(scopes, durable.Framework())
			continue
		}
		addr, ok := state.scope.Address()
		if !ok {
			continue
		}
		sessions = append(sessions, sessionScope{scope: state.scope, addr: addr})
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
	return scopes, nil
}
