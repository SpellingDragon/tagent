package recall

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// traceStub answers one parent or one named error for the parentOf tests.
type traceStub struct {
	parent event.EventID
	err    error
}

// GetParent returns the configured answer.
func (s traceStub) GetParent(event.EventID) (event.EventID, error) { return s.parent, s.err }

// TestParentOfNamesRelationError pins parent failures apart from no parent.
func TestParentOfNamesRelationError(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	facts := newRecallTestFacts()
	facts.add(t, addr, "child", event.TypeExternalInput, at, "ask", "the child event")
	facts.add(t, addr, "child-parent", event.TypeExternalInput, at.Add(time.Second), "parent", "the parent event")

	tool := &getTool{base: newBase(Reads{Facts: facts, Trace: traceStub{err: errors.New("parent read failed")}}, []string{"agent-a"})}
	item, err := tool.parentOf(ctx, "child")
	if item != nil || err == nil {
		t.Fatalf("the failing trace returned item=%v err=%v, want the failure named", item, err)
	}
	if !strings.Contains(err.Error(), "parent read failed") {
		t.Fatalf("the failing trace answered %v, want the cause it carried", err)
	}
	tool.reads.Trace = traceStub{parent: ""}
	item, err = tool.parentOf(ctx, "child")
	if item != nil || err != nil {
		t.Fatalf("the empty parent returned item=%v err=%v, want no parent and no failure", item, err)
	}
	facts.failGetOn("child-parent", durable.ErrArchiveCorrupt)
	tool.reads.Trace = traceStub{parent: "child-parent"}
	item, err = tool.parentOf(ctx, "child")
	if item != nil || !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("the corrupt parent returned item=%v err=%v, want the corruption named", item, err)
	}
}

// TestRecallReasonFoundConsistent pins the answer vocabulary: an answer that served text carries no reason, whatever else the read had to report.
func TestRecallReasonFoundConsistent(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	facts := newRecallTestFacts()
	for i, key := range []event.EventID{"served", "parented", "orphaned"} {
		facts.add(t, addr, key, event.TypeExternalInput, at.Add(time.Duration(i)*time.Second), "ask", "the served text of "+string(key)+"\n")
	}
	tool := &getTool{base: newBase(Reads{Facts: facts, Trace: traceStub{}}, []string{"agent-a"})}
	for _, call := range []struct {
		name string
		args string
	}{
		{name: "served text alone", args: `{"key":"served"}`},
		{name: "served text beside no parent", args: `{"key":"orphaned","include_parent":true}`},
	} {
		answered, err := tool.Call(ctx, []byte(call.args))
		if err != nil {
			t.Fatalf("%s refused with %v, want the segment served", call.name, err)
		}
		answer := getAnswer{}
		if err := json.Unmarshal([]byte(answered.(string)), &answer); err != nil {
			t.Fatalf("%s answered undecodable text: %v", call.name, err)
		}
		if !answer.Found {
			t.Fatalf("%s answered found=false, want the served text reported", call.name)
		}
		if answer.Reason != "" {
			t.Fatalf("%s answered found=true beside reason=%q, want the two never contradicting", call.name, answer.Reason)
		}
	}
	tool.reads.Trace = traceStub{err: errors.New("parent read failed")}
	if answered, err := tool.Call(ctx, []byte(`{"key":"parented","include_parent":true}`)); err == nil {
		t.Fatalf("the failing parent read answered %v, want the failure named", answered)
	}
}
