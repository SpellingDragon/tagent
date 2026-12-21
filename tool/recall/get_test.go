package recall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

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
