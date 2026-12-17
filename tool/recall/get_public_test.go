// The read-failure honesty checks of the exact read: they call the shipped tool
// entry over the single-layer FactStore, so what they pin is the answer a
// deployment gives, not the answer of a stand-in table. Corruption reaches the
// caller by name while a key the store really does not hold stays missing, and
// the segmented read serves the stored body straight through FactStore.ReadSlice.
package recall_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/tool/recall"
	"trpc.group/trpc-go/trpc-agent-go/model"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// corruptKey is the event the fixture stores with a body no reader can decode,
// beside a body that decodes, so one surface carries corruption and a readable
// event at once.
const corruptKey event.EventID = "corrupt-body"

// answerOf decodes the JSON text one call answered with, and reports the error
// the call returned instead when it refused the call.
func answerOf(t *testing.T, answered any, err error) map[string]any {
	t.Helper()
	if err != nil {
		return nil
	}
	text, ok := answered.(string)
	if !ok {
		t.Fatalf("a call answered %T, want the JSON text every answer is rendered as", answered)
	}
	decoded := map[string]any{}
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("decode the answer %q: %v", text, err)
	}
	return decoded
}

// recallFixture holds the single-layer fact store the public tests read.
type recallFixture struct {
	store  *ledger.MemoryFactStore
	reader *countingFactReader
	scope  durable.Scope
	addr   event.Address
}

// countingFactReader wraps one durable FactReader and counts the ReadSlice
// direct reads it serves, so the test observes the segmented path.
type countingFactReader struct {
	inner      durable.FactReader
	lister     ledger.ScopeLister
	mu         sync.Mutex
	sliceCalls int
	getCalls   int
}

// Get forwards one identity read and counts it.
func (c *countingFactReader) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	c.mu.Lock()
	c.getCalls++
	c.mu.Unlock()
	return c.inner.Get(ctx, scope, id)
}

// ReadSlice forwards one byte-range read and counts it.
func (c *countingFactReader) ReadSlice(ctx context.Context, scope durable.Scope, id event.EventID, offset, limit int64) ([]byte, int64, bool, error) {
	c.mu.Lock()
	c.sliceCalls++
	c.mu.Unlock()
	return c.inner.ReadSlice(ctx, scope, id, offset, limit)
}

// Scan forwards one scope scan.
func (c *countingFactReader) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	return c.inner.Scan(ctx, query)
}

// ListScopes forwards the scope listing so partition authorization resolves.
func (c *countingFactReader) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	return c.lister.ListScopes(ctx)
}

// slices reports how many ReadSlice reads the reader served.
func (c *countingFactReader) slices() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sliceCalls
}

// newRecallFixture builds one readable event beside an undecodable body under
// the session scope of agent-a.
func newRecallFixture(t *testing.T) *recallFixture {
	t.Helper()
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-corrupt"}
	scope := durable.Session(addr)
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	readable := event.Event{
		Key:       "readable-body",
		Type:      event.TypeExternalInput,
		Timestamp: at,
		Meta:      map[string]string{event.MetaKeyEventSummary: "ask"},
		Message:   model.Message{Content: "the readable material"},
		Owner:     addr,
	}
	body, err := memory.BodyFromEvent(readable, "test")
	if err != nil {
		t.Fatalf("encode the readable event: %v", err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatalf("marshal the readable event: %v", err)
	}
	records := []durable.FactRecord{
		{
			Header: durable.FactHeader{
				ID: readable.Key, Scope: scope, Timestamp: at, Type: readable.Type,
				Summary: "ask", BodyLen: int64(len(encoded)),
			},
			Body: encoded,
		},
		{
			Header: durable.FactHeader{
				ID: corruptKey, Scope: scope, Timestamp: at.Add(time.Second), Type: event.TypeExternalInput,
				Summary: "corrupt", BodyLen: int64(len("not-an-event")),
			},
			Body: []byte("not-an-event"),
		},
	}
	if err := store.Append(ctx, records...); err != nil {
		t.Fatalf("append the fixture records: %v", err)
	}
	return &recallFixture{
		store:  store,
		reader: &countingFactReader{inner: store, lister: store},
		scope:  scope,
		addr:   addr,
	}
}

// surface builds the recall tools the fixture reads through.
func (f *recallFixture) surface() map[string]trpctool.CallableTool {
	return toolsOf(recall.New(recall.Reads{Facts: f.reader}, []string{"agent-a"}))
}

// toolsOf keys one recall tool set by its declared name.
func toolsOf(tools []trpctool.CallableTool) map[string]trpctool.CallableTool {
	surface := make(map[string]trpctool.CallableTool, len(tools))
	for _, tool := range tools {
		surface[tool.Declaration().Name] = tool
	}
	return surface
}

// TestRecallCorruptionNotMissing pins the symptom the read face has to answer for: an event the chain holds with a body it cannot decode is corruption.
//   - a read of it never comes back as a key the memory does not hold
func TestRecallCorruptionNotMissing(t *testing.T) {
	get := newRecallFixture(t).surface()[recall.GetToolName]
	answered, err := get.Call(context.Background(), []byte(`{"key":"`+string(corruptKey)+`"}`))
	if err != nil {
		if !errors.Is(err, memory.ErrEventBody) {
			t.Fatalf("the corrupt read refused with %v, want the cause %v", err, memory.ErrEventBody)
		}
		return
	}
	answer := answerOf(t, answered, err)
	if reason, _ := answer["reason"].(string); reason == "missing" {
		t.Fatalf("the corrupt read answered %v, want the corruption named instead of a missing key", answer)
	}
	t.Fatalf("the corrupt read answered %v, want the corruption named", answer)
}

// TestRecallGetPublicCorruption pins corruption apart from absence through the shipped tool entry.
//   - a body that cannot be decoded refuses the call with its cause
//   - a key the chain holds no event for still answers missing
func TestRecallGetPublicCorruption(t *testing.T) {
	tools := newRecallFixture(t).surface()
	get := tools[recall.GetToolName]
	answered, err := get.Call(context.Background(), []byte(`{"key":"`+string(corruptKey)+`"}`))
	if err == nil {
		t.Fatalf("the corrupt read answered %v with no error, want the corruption named", answered)
	}
	if !errors.Is(err, memory.ErrEventBody) {
		t.Fatalf("the corrupt read refused with %v, want the cause %v", err, memory.ErrEventBody)
	}
	if strings.Contains(err.Error(), "missing") {
		t.Fatalf("the corrupt read refused with %v, want no missing key in a corruption refusal", err)
	}
	absent, err := get.Call(context.Background(), []byte(`{"key":"absent-body"}`))
	answer := answerOf(t, absent, err)
	if reason, _ := answer["reason"].(string); reason != "missing" {
		t.Fatalf("the absent key answered %v, want the missing reason", answer)
	}
	if found, _ := answer["found"].(bool); found {
		t.Fatalf("the absent key answered %v, want no served text", answer)
	}
}

// TestRecallReadSliceServesStoredBodySegment serves a stored body segment through FactStore.ReadSlice.
func TestRecallReadSliceServesStoredBodySegment(t *testing.T) {
	ctx := context.Background()
	fixture := newRecallFixture(t)
	get := fixture.surface()[recall.GetToolName]
	record, held, err := fixture.store.Get(ctx, fixture.scope, "readable-body")
	if err != nil || !held {
		t.Fatalf("read the stored record: held=%v err=%v", held, err)
	}
	var walked strings.Builder
	position := int64(0)
	for step := 0; ; step++ {
		if step > 128 {
			t.Fatalf("the segmented read never reached EOF after %d steps", step)
		}
		answered, err := get.Call(ctx, []byte(fmt.Sprintf(`{"key":"readable-body","offset":%d,"max_bytes":9}`, position)))
		if err != nil {
			t.Fatalf("recall_get at offset %d: %v", position, err)
		}
		text, ok := answered.(string)
		if !ok {
			t.Fatalf("recall_get answered %T, want JSON text", answered)
		}
		var answer struct {
			Found  bool   `json:"found"`
			Reason string `json:"reason"`
			Body   string `json:"body"`
			Next   int64  `json:"next"`
			EOF    bool   `json:"eof"`
		}
		if err := json.Unmarshal([]byte(text), &answer); err != nil {
			t.Fatalf("decode recall_get answer: %v", err)
		}
		if !answer.Found {
			t.Fatalf("recall_get at offset %d answered found=false reason=%q", position, answer.Reason)
		}
		walked.WriteString(answer.Body)
		if answer.EOF {
			break
		}
		if answer.Next <= position {
			t.Fatalf("recall_get at offset %d answered next=%d, want progress", position, answer.Next)
		}
		position = answer.Next
	}
	if walked.String() != string(record.Body) {
		t.Fatalf("segmented read reassembled %d bytes, want the stored body of %d bytes", walked.Len(), len(record.Body))
	}
	if fixture.reader.slices() == 0 {
		t.Fatal("the segmented read served no segment through FactStore.ReadSlice")
	}
}
