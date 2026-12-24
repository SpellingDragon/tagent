package recall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// TestRecallReasonFoundConsistent pins answer consistency across full, sliced, and past-EOF reads.
func TestRecallReasonFoundConsistent(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	facts := newRecallTestFacts()
	raw := facts.add(t, addr, "served", event.TypeExternalInput, at, "ask", "the served text of served\n")
	tool := &getTool{base: newBase(Reads{Facts: facts}, []string{"agent-a"})}
	for _, call := range []struct {
		name      string
		args      string
		wantEOF   bool
		wantTrunc bool
		wantBody  string
	}{
		{name: "full read", args: `{"key":"served"}`, wantEOF: true, wantTrunc: false, wantBody: string(raw)},
		{name: "prefix slice", args: `{"key":"served","offset":0,"max_bytes":10}`, wantEOF: false, wantTrunc: true, wantBody: string(raw[:10])},
		{name: "past end offset", args: fmt.Sprintf(`{"key":"served","offset":%d,"max_bytes":10}`, len(raw)+5), wantEOF: true, wantTrunc: false, wantBody: ""},
	} {
		answered, err := tool.Call(ctx, []byte(call.args))
		if err != nil {
			t.Fatalf("%s refused with %v, want the segment served", call.name, err)
		}
		answer := getAnswer{}
		if err := json.Unmarshal([]byte(answered.(string)), &answer); err != nil {
			t.Fatalf("%s answered undecodable text: %v", call.name, err)
		}
		if !answer.Found || answer.Reason != "" {
			t.Fatalf("%s answered found=%t reason=%q, want found=true and empty reason", call.name, answer.Found, answer.Reason)
		}
		if answer.TotalLen != int64(len(raw)) || answer.EOF != call.wantEOF || answer.Truncated != call.wantTrunc || answer.Body != call.wantBody {
			t.Fatalf("%s answered %+v, want total=%d eof=%t truncated=%t body=%q", call.name, answer, len(raw), call.wantEOF, call.wantTrunc, call.wantBody)
		}
	}
}

// TestRecallGetRejectsUnknownAndTrailingArgsAndPropagatesCorrupt verifies strict decoding and error transparency.
func TestRecallGetRejectsUnknownAndTrailingArgsAndPropagatesCorrupt(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	facts := newRecallTestFacts()
	facts.add(t, addr, "parented", event.TypeExternalInput, at, "ask", "the served text")
	tool := &getTool{base: newBase(Reads{Facts: facts}, []string{"agent-a"})}
	unknown := fmt.Sprintf(`{"key":"parented",%q:true}`, retiredParentField)
	if answered, err := tool.Call(ctx, []byte(unknown)); err == nil {
		t.Fatalf("recall_get accepted unknown field %q and answered %v", retiredParentField, answered)
	}
	if answered, err := tool.Call(ctx, []byte(`{"key":"parented"}{"extra":1}`)); err == nil {
		t.Fatalf("recall_get accepted trailing JSON and answered %v", answered)
	}
	facts.failGetOn("parented", durable.ErrArchiveCorrupt)
	if _, err := tool.Call(ctx, []byte(`{"key":"parented"}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("recall_get under archive failure returned %v, want %v", err, durable.ErrArchiveCorrupt)
	}
}

// TestRecallGetSliceBodyUTF8Safe verifies multi-byte UTF-8 bodies are sliced on rune boundaries and reassemble identically.
func TestRecallGetSliceBodyUTF8Safe(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-utf8"}
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	facts := newRecallTestFacts()
	raw := facts.add(t, addr, "zh-1", event.TypeExternalInput, at, "中文摘要", "中文内容测试🚀继续验证")
	tool := &getTool{base: newBase(Reads{Facts: facts}, []string{"agent-a"})}

	for _, maxBytes := range []int64{1, 5, 11} {
		var rebuilt strings.Builder
		var offset int64
		for step := 0; step < len(raw)+2; step++ {
			answered, err := tool.Call(ctx, []byte(fmt.Sprintf(`{"key":"zh-1","offset":%d,"max_bytes":%d}`, offset, maxBytes)))
			if err != nil {
				t.Fatalf("max_bytes=%d offset=%d: %v", maxBytes, offset, err)
			}
			var answer getAnswer
			if err := json.Unmarshal([]byte(answered.(string)), &answer); err != nil {
				t.Fatalf("decode answer: %v", err)
			}
			if !utf8.ValidString(answer.Body) || strings.ContainsRune(answer.Body, utf8.RuneError) {
				t.Fatalf("max_bytes=%d offset=%d returned invalid UTF-8 body %q", maxBytes, offset, answer.Body)
			}
			rebuilt.WriteString(answer.Body)
			if answer.EOF {
				break
			}
			if answer.Next <= offset {
				t.Fatalf("max_bytes=%d offset=%d made no progress: next=%d", maxBytes, offset, answer.Next)
			}
			offset = answer.Next
		}
		if rebuilt.String() != string(raw) {
			t.Fatalf("max_bytes=%d rebuilt mismatch: got %q, want %q", maxBytes, rebuilt.String(), string(raw))
		}
	}
}
