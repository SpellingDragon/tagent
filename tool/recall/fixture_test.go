package recall

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/search"
	"trpc.group/trpc-go/trpc-agent-go/model"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

const (
	retiredTraceTool   = "recall" + "_trace"
	retiredParentField = "include" + "_parent"
)

// findTool returns the one callable tool of the given declared name.
func findTool(t *testing.T, tools []trpctool.CallableTool, name string) trpctool.CallableTool {
	t.Helper()
	for _, tool := range tools {
		if declaration := tool.Declaration(); declaration != nil && declaration.Name == name {
			return tool
		}
	}
	t.Fatalf("the recall surface carries no tool named %q", name)
	return nil
}

// recallTestFacts is an in-memory FactReader with call counters, scope-header
// override, and injectable failures for recall unit tests.
type recallTestFacts struct {
	mu              sync.Mutex
	scopes          map[durable.Scope]map[event.EventID]durable.FactRecord
	seq             map[durable.Scope]int64
	failGet         map[event.EventID]error
	failScan        error
	failListScopes  error
	overrideScope   map[event.EventID]durable.Scope
	getCalls        map[event.EventID]int
	getByScope      map[durable.Scope]int
	scanCalls       int
	listScopesCalls int
}

// newRecallTestFacts returns an empty in-memory FactReader test double.
func newRecallTestFacts() *recallTestFacts {
	return &recallTestFacts{
		scopes:        map[durable.Scope]map[event.EventID]durable.FactRecord{},
		seq:           map[durable.Scope]int64{},
		failGet:       map[event.EventID]error{},
		overrideScope: map[event.EventID]durable.Scope{},
		getCalls:      map[event.EventID]int{},
		getByScope:    map[durable.Scope]int{},
	}
}

// add commits one encoded EventBody under its session scope and returns its raw body bytes.
func (f *recallTestFacts) add(t *testing.T, addr event.Address, key event.EventID, typ string, at time.Time, summary, content string) []byte {
	t.Helper()
	evt := event.Event{
		Key:       key,
		Type:      typ,
		Timestamp: at,
		Meta:      map[string]string{event.MetaKeyEventSummary: summary},
		Message:   model.Message{Role: model.RoleUser, Content: content},
		Owner:     addr,
		Source:    addr,
		Target:    addr,
	}
	body, err := memory.BodyFromEvent(evt, "text")
	if err != nil {
		t.Fatalf("derive the event body of %s: %v", key, err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatalf("encode the event body of %s: %v", key, err)
	}
	scope := durable.Session(addr)
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        key,
			Scope:     scope,
			Timestamp: at,
			Type:      typ,
			Summary:   summary,
			BodyLen:   int64(len(encoded)),
		},
		Body: encoded,
	}
	f.addRaw(scope, record)
	return encoded
}

// addRaw stores one raw FactRecord under scope with a monotonic sequence number.
func (f *recallTestFacts) addRaw(scope durable.Scope, record durable.FactRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bucket, ok := f.scopes[scope]
	if !ok {
		bucket = map[event.EventID]durable.FactRecord{}
		f.scopes[scope] = bucket
	}
	f.seq[scope]++
	record.Header.Scope = scope
	record.Header.Seq = f.seq[scope]
	bucket[record.Header.ID] = cloneFactRecord(record)
}

// Get returns one record inside scope behind injected failures and call counters.
func (f *recallTestFacts) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return durable.FactRecord{}, false, err
	}
	f.mu.Lock()
	f.getCalls[id]++
	f.getByScope[scope]++
	fail := f.failGet[id]
	override, hasOverride := f.overrideScope[id]
	bucket := f.scopes[scope]
	record, held := bucket[id]
	f.mu.Unlock()
	if fail != nil {
		return durable.FactRecord{}, false, fail
	}
	if !held {
		return durable.FactRecord{}, false, nil
	}
	out := cloneFactRecord(record)
	if hasOverride {
		out.Header.Scope = override
	}
	return out, true, nil
}

// Scan returns matching records in query.Scope behind the injected failure and scan counter.
func (f *recallTestFacts) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.scanCalls++
	fail := f.failScan
	bucket := f.scopes[query.Scope]
	out := make([]durable.FactRecord, 0, len(bucket))
	for _, record := range bucket {
		if len(query.Types) > 0 && !containsType(query.Types, record.Header.Type) {
			continue
		}
		if !query.Since.IsZero() && record.Header.Timestamp.Before(query.Since) {
			continue
		}
		if !query.Until.IsZero() && record.Header.Timestamp.After(query.Until) {
			continue
		}
		out = append(out, cloneFactRecord(record))
	}
	f.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Header.Seq < out[j].Header.Seq
	})
	if query.Offset > 0 {
		if query.Offset >= len(out) {
			return []durable.FactRecord{}, nil
		}
		out = out[query.Offset:]
	}
	if query.Limit > 0 && query.Limit < len(out) {
		out = out[:query.Limit]
	}
	return out, nil
}

// ListScopes enumerates stored scopes behind the injected failure and counter.
func (f *recallTestFacts) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.listScopesCalls++
	fail := f.failListScopes
	out := make([]durable.Scope, 0, len(f.scopes))
	for scope := range f.scopes {
		out = append(out, scope)
	}
	f.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].String() < out[j].String()
	})
	return out, nil
}

// gets reports how many Get calls targeted key.
func (f *recallTestFacts) gets(key event.EventID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getCalls[key]
}

// getsInScope reports how many Get calls targeted scope.
func (f *recallTestFacts) getsInScope(scope durable.Scope) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getByScope[scope]
}

// scans reports how many Scan calls were served.
func (f *recallTestFacts) scans() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scanCalls
}

// listScopesCount reports how many ListScopes calls were served.
func (f *recallTestFacts) listScopesCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listScopesCalls
}

// failGetOn configures the error answered by Get for key.
func (f *recallTestFacts) failGetOn(key event.EventID, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failGet[key] = err
}

// stubMemoryIndex returns caller-supplied hits and records Search invocations.
type stubMemoryIndex struct {
	mu     sync.Mutex
	hits   []search.IndexHit
	cursor search.Cursor
	err    error
	calls  int
	scopes [][]durable.Scope
}

// Index satisfies search.MemoryIndex without storing derived state.
func (s *stubMemoryIndex) Index(context.Context, durable.Scope, durable.FactRecord) error {
	return nil
}

// Search records authorizedScopes and returns the configured hits and cursor.
func (s *stubMemoryIndex) Search(_ context.Context, authorizedScopes []durable.Scope, _ search.Query) ([]search.IndexHit, search.Cursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.scopes = append(s.scopes, append([]durable.Scope(nil), authorizedScopes...))
	if s.err != nil {
		return nil, "", s.err
	}
	return append([]search.IndexHit(nil), s.hits...), s.cursor, nil
}

// searchCalls reports how many times Search was invoked.
func (s *stubMemoryIndex) searchCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// findCollidingAgentID deterministically finds a distinct agent name whose
// partition hash matches base.
func findCollidingAgentID(t *testing.T, base string) string {
	t.Helper()
	want := memory.PartitionIDFromName(base)
	for i := 0; i < 100000; i++ {
		candidate := fmt.Sprintf("peer-%d", i)
		if candidate != base && memory.PartitionIDFromName(candidate) == want {
			return candidate
		}
	}
	t.Fatalf("no partition hash collision found for %q", base)
	return ""
}

// cloneFactRecord copies body bytes so callers cannot mutate stored records.
func cloneFactRecord(record durable.FactRecord) durable.FactRecord {
	out := record
	if record.Body != nil {
		out.Body = append([]byte(nil), record.Body...)
	}
	return out
}

// containsType reports whether typ appears in types.
func containsType(types []string, typ string) bool {
	for _, candidate := range types {
		if candidate == typ {
			return true
		}
	}
	return false
}
