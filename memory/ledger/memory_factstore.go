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

type memoryScopeLease struct {
	store *MemoryFactStore
	key   string
	gate  *scopeGate
	write bool
}

func (l *memoryScopeLease) release() {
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

// MemoryFactStore is the in-process FactStore: it answers the seven FactStore
// roles over in-memory state and retains nothing across process exit.
type MemoryFactStore struct {
	// closeMu serializes idempotent Close calls until in-flight operations drain.
	closeMu sync.Mutex
	// mu protects closed, gates, scopes, and checkpoints maps. Each scope's
	// byID and maxSeq are guarded by that scope's gate lock.
	mu          sync.RWMutex
	opWG        sync.WaitGroup
	closed      bool
	gates       map[string]*scopeGate
	scopes      map[string]*memoryScopeState
	checkpoints map[string]memoryCheckpoint
}

// NewMemoryFactStore returns an empty in-memory FactStore.
func NewMemoryFactStore() *MemoryFactStore {
	return &MemoryFactStore{
		gates:       make(map[string]*scopeGate),
		scopes:      make(map[string]*memoryScopeState),
		checkpoints: make(map[string]memoryCheckpoint),
	}
}

var _ durable.FactStore = (*MemoryFactStore)(nil)

func (m *MemoryFactStore) checkOpen() error {
	m.mu.RLock()
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return durable.ErrClosed
	}
	return nil
}

func (m *MemoryFactStore) acquireScope(key string, write bool) (*memoryScopeLease, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, durable.ErrClosed
	}
	if m.gates == nil {
		m.gates = make(map[string]*scopeGate)
	}
	gate := m.gates[key]
	if gate == nil {
		gate = &scopeGate{}
		m.gates[key] = gate
	}
	gate.refs++
	m.opWG.Add(1)
	m.mu.Unlock()
	if write {
		gate.mu.Lock()
	} else {
		gate.mu.RLock()
	}
	return &memoryScopeLease{store: m, key: key, gate: gate, write: write}, nil
}

func (m *MemoryFactStore) getScopeState(key string) *memoryScopeState {
	m.mu.RLock()
	state := m.scopes[key]
	m.mu.RUnlock()
	return state
}

func (m *MemoryFactStore) ensureScopeState(scope durable.Scope, key string) *memoryScopeState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.scopes == nil {
		m.scopes = make(map[string]*memoryScopeState)
	}
	if state, held := m.scopes[key]; held {
		return state
	}
	state := &memoryScopeState{scope: scope, byID: make(map[event.EventID]*memoryFact)}
	m.scopes[key] = state
	return state
}

// AppendCommitted commits records atomically into scope and returns the
// assigned header and freshness flag of every input record in order.
func (m *MemoryFactStore) AppendCommitted(ctx context.Context, scope durable.Scope, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	if err := m.checkOpen(); err != nil {
		return nil, err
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
	key, err := scopeRangeKey(scope)
	if err != nil {
		return nil, err
	}
	lease, err := m.acquireScope(key, true)
	if err != nil {
		return nil, err
	}
	defer lease.release()
	state := m.getScopeState(key)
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
	selected, err := selectFactBatch(prepared, existingHeader)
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
	maxSeq := assignSequences(selected, currentMax)
	for _, rec := range selected {
		if _, err := factFrameSize(rec); err != nil {
			return nil, err
		}
	}
	if state == nil {
		state = m.ensureScopeState(scope, key)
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
	if err := m.checkOpen(); err != nil {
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
	key, err := scopeRangeKey(scope)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	lease, err := m.acquireScope(key, false)
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	defer lease.release()
	state := m.getScopeState(key)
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
// by ascending Seq (tie-breaking on ID), and pages them with Offset and Limit.
func (m *MemoryFactStore) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	if err := m.checkOpen(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, err
	}
	key, err := scopeRangeKey(query.Scope)
	if err != nil {
		return nil, err
	}
	lease, err := m.acquireScope(key, false)
	if err != nil {
		return nil, err
	}
	defer lease.release()
	state := m.getScopeState(key)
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
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return nil, durable.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		m.mu.RUnlock()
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
	m.mu.RUnlock()
	return sortScopes(seen), nil
}

// SaveCheckpoint replaces the derived checkpoint snapshot for scope in memory.
func (m *MemoryFactStore) SaveCheckpoint(ctx context.Context, scope durable.Scope, cutSeq int64, payload []byte) error {
	if err := m.checkOpen(); err != nil {
		return err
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
	lease, err := m.acquireScope(key, true)
	if err != nil {
		return err
	}
	defer lease.release()
	copied := cloneBytes(payload)
	m.mu.Lock()
	if m.checkpoints == nil {
		m.checkpoints = make(map[string]memoryCheckpoint)
	}
	m.checkpoints[key] = memoryCheckpoint{
		scope: scope,
		snap: durable.CheckpointSnapshot{
			CutSeq:  cutSeq,
			Payload: copied,
		},
	}
	m.mu.Unlock()
	return nil
}

// LoadCheckpoint returns a copy of the derived checkpoint snapshot for scope,
// reporting false when none has been saved.
func (m *MemoryFactStore) LoadCheckpoint(ctx context.Context, scope durable.Scope) (durable.CheckpointSnapshot, bool, error) {
	if err := m.checkOpen(); err != nil {
		return durable.CheckpointSnapshot{}, false, err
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
	lease, err := m.acquireScope(key, false)
	if err != nil {
		return durable.CheckpointSnapshot{}, false, err
	}
	defer lease.release()
	m.mu.RLock()
	cp, held := m.checkpoints[key]
	if !held {
		m.mu.RUnlock()
		return durable.CheckpointSnapshot{}, false, nil
	}
	out := durable.CheckpointSnapshot{
		CutSeq:  cp.snap.CutSeq,
		Payload: cloneBytes(cp.snap.Payload),
	}
	m.mu.RUnlock()
	return out, true, nil
}

// Close ends the in-memory store and drops its state. Close is idempotent;
// every later operation answers durable.ErrClosed.
func (m *MemoryFactStore) Close() error {
	if m == nil {
		return nil
	}
	m.closeMu.Lock()
	defer m.closeMu.Unlock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.mu.Unlock()
	m.opWG.Wait()
	m.mu.Lock()
	m.scopes = nil
	m.checkpoints = nil
	m.gates = nil
	m.mu.Unlock()
	return nil
}
