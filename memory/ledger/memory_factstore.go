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

type memoryFact struct {
	header durable.FactHeader
	body   []byte
}

type memoryScopeState struct {
	scope  durable.Scope
	byID   map[event.EventID]*memoryFact
	maxSeq int64
}

type memoryCheckpoint struct {
	scope durable.Scope
	snap  durable.CheckpointSnapshot
}

// MemoryFactStore is the in-process FactStore: it answers the seven FactStore
// roles over in-memory state and retains nothing across process exit.
type MemoryFactStore struct {
	mu          sync.Mutex
	closed      bool
	scopes      map[string]*memoryScopeState
	checkpoints map[string]memoryCheckpoint
}

// NewMemoryFactStore returns an empty in-memory FactStore.
func NewMemoryFactStore() *MemoryFactStore {
	return &MemoryFactStore{
		scopes:      make(map[string]*memoryScopeState),
		checkpoints: make(map[string]memoryCheckpoint),
	}
}

var _ durable.FactStore = (*MemoryFactStore)(nil)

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

// AppendCommitted commits records atomically into scope and returns the
// assigned header and freshness flag of every input record in order.
func (m *MemoryFactStore) AppendCommitted(ctx context.Context, scope durable.Scope, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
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
	for _, rec := range selected {
		if _, err := factFrameSize(rec); err != nil {
			return nil, err
		}
	}
	if state == nil {
		state, err = m.scopeLocked(scope, true)
		if err != nil {
			return nil, err
		}
	}
	for _, rec := range selected {
		fact := &memoryFact{
			header: cloneFactHeader(rec.Header),
			body:   cloneBytes(rec.Body),
		}
		state.byID[fact.header.ID] = fact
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
		Body:   cloneBytes(fact.body),
	}, true, nil
}

func samePayloadCheck(header durable.FactHeader, body []byte) bool {
	return int64(len(body)) == header.BodyLen && strings.EqualFold(header.PayloadSHA256, payloadSHA256(body))
}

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
			record.Body = cloneBytes(fact.body)
		}
		out = append(out, record)
	}
	return out, nil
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
	seen := make(map[durable.Scope]struct{}, len(m.scopes)+len(m.checkpoints))
	for _, state := range m.scopes {
		if state.scope.Validate() == nil {
			seen[state.scope] = struct{}{}
		}
	}
	for _, cp := range m.checkpoints {
		if cp.scope.Validate() == nil {
			seen[cp.scope] = struct{}{}
		}
	}
	return sortScopes(seen), nil
}

// SaveCheckpoint replaces the derived checkpoint snapshot for scope in memory.
func (m *MemoryFactStore) SaveCheckpoint(ctx context.Context, scope durable.Scope, cutSeq int64, payload []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if cutSeq < 0 {
		return fmt.Errorf("ledger: checkpoint cutSeq %d is negative", cutSeq)
	}
	key, err := scopeRangeKey(scope)
	if err != nil {
		return err
	}
	if m.checkpoints == nil {
		m.checkpoints = make(map[string]memoryCheckpoint)
	}
	m.checkpoints[key] = memoryCheckpoint{
		scope: scope,
		snap: durable.CheckpointSnapshot{
			CutSeq:  cutSeq,
			Payload: cloneBytes(payload),
		},
	}
	return nil
}

// LoadCheckpoint returns a copy of the derived checkpoint snapshot for scope,
// reporting false when none has been saved.
func (m *MemoryFactStore) LoadCheckpoint(ctx context.Context, scope durable.Scope) (durable.CheckpointSnapshot, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return durable.CheckpointSnapshot{}, false, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return durable.CheckpointSnapshot{}, false, err
	}
	if err := scope.Validate(); err != nil {
		return durable.CheckpointSnapshot{}, false, err
	}
	key, err := scopeRangeKey(scope)
	if err != nil {
		return durable.CheckpointSnapshot{}, false, err
	}
	cp, held := m.checkpoints[key]
	if !held {
		return durable.CheckpointSnapshot{}, false, nil
	}
	return durable.CheckpointSnapshot{
		CutSeq:  cp.snap.CutSeq,
		Payload: cloneBytes(cp.snap.Payload),
	}, true, nil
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
	m.checkpoints = nil
	return nil
}
