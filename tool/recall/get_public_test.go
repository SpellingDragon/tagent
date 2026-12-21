// The read-failure honesty checks of the exact read: they call the shipped tool
// entry over a minimal FactReader, verifying corruption reaches the caller by
// name, missing keys stay missing, unknown options are refused, and in-memory
// slicing reassembles the stored body accurately.
package recall_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/tool/recall"
	"trpc.group/trpc-go/trpc-agent-go/model"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

const (
	corruptKey         event.EventID = "corrupt-body"
	retiredTraceName                 = "recall" + "_trace"
	retiredParentParam               = "include" + "_parent"
)

// answerOf decodes the JSON text one call answered with, or returns nil on error.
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

// publicMemoryFacts is a minimal in-memory FactReader for black-box tests.
type publicMemoryFacts struct {
	mu       sync.Mutex
	scopes   map[durable.Scope]map[event.EventID]durable.FactRecord
	getCalls map[event.EventID]int
	failGet  map[event.EventID]error
}

// newPublicMemoryFacts returns an empty public test FactReader.
func newPublicMemoryFacts() *publicMemoryFacts {
	return &publicMemoryFacts{
		scopes:   map[durable.Scope]map[event.EventID]durable.FactRecord{},
		getCalls: map[event.EventID]int{},
		failGet:  map[event.EventID]error{},
	}
}

// put stores one record under scope.
func (p *publicMemoryFacts) put(scope durable.Scope, record durable.FactRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	bucket, ok := p.scopes[scope]
	if !ok {
		bucket = map[event.EventID]durable.FactRecord{}
		p.scopes[scope] = bucket
	}
	record.Header.Scope = scope
	record.Body = append([]byte(nil), record.Body...)
	bucket[record.Header.ID] = record
}

// Get returns one stored record inside scope and records the call count.
func (p *publicMemoryFacts) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return durable.FactRecord{}, false, err
	}
	p.mu.Lock()
	p.getCalls[id]++
	fail := p.failGet[id]
	record, held := p.scopes[scope][id]
	p.mu.Unlock()
	if fail != nil {
		return durable.FactRecord{}, false, fail
	}
	if !held {
		return durable.FactRecord{}, false, nil
	}
	record.Body = append([]byte(nil), record.Body...)
	return record, true, nil
}

// Scan returns all stored records in query.Scope.
func (p *publicMemoryFacts) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	bucket := p.scopes[query.Scope]
	out := make([]durable.FactRecord, 0, len(bucket))
	for _, record := range bucket {
		record.Body = append([]byte(nil), record.Body...)
		out = append(out, record)
	}
	p.mu.Unlock()
	return out, nil
}

// ListScopes enumerates stored scopes in deterministic order.
func (p *publicMemoryFacts) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	out := make([]durable.Scope, 0, len(p.scopes))
	for scope := range p.scopes {
		out = append(out, scope)
	}
	p.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].String() < out[j].String()
	})
	return out, nil
}

// gets reports how many Get calls targeted id.
func (p *publicMemoryFacts) gets(id event.EventID) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.getCalls[id]
}

// recallFixture holds the FactReader fixture used by public recall tests.
type recallFixture struct {
	reader *publicMemoryFacts
	scope  durable.Scope
	addr   event.Address
}

// newRecallFixture builds one readable event beside an undecodable body under
// the session scope of agent-a.
func newRecallFixture(t *testing.T) *recallFixture {
	t.Helper()
	store := newPublicMemoryFacts()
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
	store.put(scope, durable.FactRecord{
		Header: durable.FactHeader{
			ID: readable.Key, Scope: scope, Timestamp: at, Type: readable.Type,
			Summary: "ask", BodyLen: int64(len(encoded)),
		},
		Body: encoded,
	})
	store.put(scope, durable.FactRecord{
		Header: durable.FactHeader{
			ID: corruptKey, Scope: scope, Timestamp: at.Add(time.Second), Type: event.TypeExternalInput,
			Summary: "corrupt", BodyLen: int64(len("not-an-event")),
		},
		Body: []byte("not-an-event"),
	})
	return &recallFixture{
		reader: store,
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

// TestRecallCorruptionNotMissing pins the symptom that an undecodable body is reported as corruption rather than missing.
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
//   - a key the store holds no event for still answers missing
//   - an archive corruption error from FactReader.Get propagates unchanged
func TestRecallGetPublicCorruption(t *testing.T) {
	fixture := newRecallFixture(t)
	get := fixture.surface()[recall.GetToolName]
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
	fixture.reader.mu.Lock()
	fixture.reader.failGet["readable-body"] = durable.ErrArchiveCorrupt
	fixture.reader.mu.Unlock()
	if _, err := get.Call(context.Background(), []byte(`{"key":"readable-body"}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("archive failure answered %v, want %v", err, durable.ErrArchiveCorrupt)
	}
}

// TestRecallGetSlicesStoredBodyInMemory verifies in-memory slicing over FactReader.Get returns exact segments, total length, and truncation flags.
func TestRecallGetSlicesStoredBodyInMemory(t *testing.T) {
	ctx := context.Background()
	fixture := newRecallFixture(t)
	get := fixture.surface()[recall.GetToolName]
	record, held, err := fixture.reader.Get(ctx, fixture.scope, "readable-body")
	if err != nil || !held {
		t.Fatalf("read the stored record: held=%v err=%v", held, err)
	}
	beforeCalls := fixture.reader.gets("readable-body")
	var walked strings.Builder
	position := int64(0)
	steps := 0
	for {
		if steps > 128 {
			t.Fatalf("the segmented read never reached EOF after %d steps", steps)
		}
		steps++
		answered, err := get.Call(ctx, []byte(fmt.Sprintf(`{"key":"readable-body","offset":%d,"max_bytes":9}`, position)))
		if err != nil {
			t.Fatalf("recall_get at offset %d: %v", position, err)
		}
		text, ok := answered.(string)
		if !ok {
			t.Fatalf("recall_get answered %T, want JSON text", answered)
		}
		var answer struct {
			Found     bool   `json:"found"`
			Reason    string `json:"reason"`
			Body      string `json:"body"`
			Next      int64  `json:"next"`
			TotalLen  int64  `json:"total_len"`
			Truncated bool   `json:"truncated"`
			EOF       bool   `json:"eof"`
		}
		if err := json.Unmarshal([]byte(text), &answer); err != nil {
			t.Fatalf("decode recall_get answer: %v", err)
		}
		if !answer.Found {
			t.Fatalf("recall_get at offset %d answered found=false reason=%q", position, answer.Reason)
		}
		if answer.TotalLen != int64(len(record.Body)) {
			t.Fatalf("recall_get total_len=%d, want %d", answer.TotalLen, len(record.Body))
		}
		if answer.Truncated == answer.EOF {
			t.Fatalf("recall_get at offset %d reported truncated=%t alongside eof=%t", position, answer.Truncated, answer.EOF)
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
	if delta := fixture.reader.gets("readable-body") - beforeCalls; delta != steps {
		t.Fatalf("recall_get issued %d Get calls across %d segments, want 1 Get per call", delta, steps)
	}
}

// TestRecallGetRejectsRetiredOptionAndSurfaceOmitsRetiredTool verifies the trimmed surface and strict JSON decoding.
func TestRecallGetRejectsRetiredOptionAndSurfaceOmitsRetiredTool(t *testing.T) {
	fixture := newRecallFixture(t)
	tools := recall.New(recall.Reads{Facts: fixture.reader}, []string{"agent-a"})
	if len(tools) > 3 {
		t.Fatalf("recall surface mounted %d tools, want at most 3", len(tools))
	}
	surface := toolsOf(tools)
	if _, exists := surface[retiredTraceName]; exists {
		t.Fatalf("recall surface still mounts %q", retiredTraceName)
	}
	get := surface[recall.GetToolName]
	if _, exists := get.Declaration().InputSchema.Properties[retiredParentParam]; exists {
		t.Fatalf("recall_get schema still declares %q", retiredParentParam)
	}
	payload := fmt.Sprintf(`{"key":"readable-body",%q:true}`, retiredParentParam)
	if answered, err := get.Call(context.Background(), []byte(payload)); err == nil {
		t.Fatalf("recall_get accepted retired option %q and answered %v, want error", retiredParentParam, answered)
	}
	if answered, err := get.Call(context.Background(), []byte(`{"key":"readable-body","offset":-1}`)); err == nil {
		t.Fatalf("recall_get accepted negative offset and answered %v, want error", answered)
	}
}
