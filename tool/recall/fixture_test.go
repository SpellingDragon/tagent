package recall

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"trpc.group/trpc-go/trpc-agent-go/model"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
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

// recallTestFacts is the single-layer fact reader the recall tests drive: one
// MemoryFactStore behind call counters and injectable failures, so the tests
// observe the exact Get / Scan / ReadSlice reads the tools pay.
type recallTestFacts struct {
	mu             sync.Mutex
	store          *ledger.MemoryFactStore
	failGet        map[event.EventID]error
	failReadSlice  map[event.EventID]error
	failScan       error
	getCalls       map[event.EventID]int
	readSliceCalls map[event.EventID]int
	scanCalls      int
}

// newRecallTestFacts returns an empty single-layer fact reader.
func newRecallTestFacts() *recallTestFacts {
	return &recallTestFacts{
		store:          ledger.NewMemoryFactStore(),
		failGet:        map[event.EventID]error{},
		failReadSlice:  map[event.EventID]error{},
		getCalls:       map[event.EventID]int{},
		readSliceCalls: map[event.EventID]int{},
	}
}

// add commits one event body under its complete session scope and answers the
// stored body bytes.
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
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        key,
			Scope:     durable.Session(addr),
			Timestamp: at,
			Type:      typ,
			Summary:   summary,
			BodyLen:   int64(len(encoded)),
		},
		Body: encoded,
	}
	if err := f.store.Append(context.Background(), record); err != nil {
		t.Fatalf("append the event %s: %v", key, err)
	}
	return encoded
}

// Get forwards one identity read from the in-memory store behind the injected
// failures and call counters.
func (f *recallTestFacts) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	f.mu.Lock()
	f.getCalls[id]++
	fail := f.failGet[id]
	f.mu.Unlock()
	if fail != nil {
		return durable.FactRecord{}, false, fail
	}
	return f.store.Get(ctx, scope, id)
}

// ReadSlice forwards one byte-range read from the in-memory store behind the
// injected failures and call counters.
func (f *recallTestFacts) ReadSlice(ctx context.Context, scope durable.Scope, id event.EventID, offset, limit int64) ([]byte, int64, bool, error) {
	f.mu.Lock()
	f.readSliceCalls[id]++
	fail := f.failReadSlice[id]
	f.mu.Unlock()
	if fail != nil {
		return nil, 0, false, fail
	}
	return f.store.ReadSlice(ctx, scope, id, offset, limit)
}

// Scan forwards one scope scan from the in-memory store behind the injected
// failure and scan counter.
func (f *recallTestFacts) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	f.mu.Lock()
	f.scanCalls++
	fail := f.failScan
	f.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	return f.store.Scan(ctx, query)
}

// ListScopes reports the scopes the in-memory store holds.
func (f *recallTestFacts) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	return f.store.ListScopes(ctx)
}

// gets reports how many Get reads the facts face paid for one key.
func (f *recallTestFacts) gets(key event.EventID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getCalls[key]
}

// scans reports how many Scan reads the facts face paid.
func (f *recallTestFacts) scans() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scanCalls
}

// slices reports how many ReadSlice reads the facts face paid for one key.
func (f *recallTestFacts) slices(key event.EventID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.readSliceCalls[key]
}

// failGetOn makes the identity read of one key answer the given failure.
func (f *recallTestFacts) failGetOn(key event.EventID, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failGet[key] = err
}
