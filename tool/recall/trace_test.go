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

// traceChainParents answers the parent links of one fixed chain and names every
// key it was asked for.
type traceChainParents struct {
	parent map[event.EventID]event.EventID
	reads  []event.EventID
}

// GetParent answers the configured parent of one key and names it.
func (c *traceChainParents) GetParent(key event.EventID) (event.EventID, error) {
	c.reads = append(c.reads, key)
	return c.parent[key], nil
}

// traceErrorParents answers one fixed parent-read failure.
type traceErrorParents struct{ err error }

// GetParent returns the configured failure.
func (t traceErrorParents) GetParent(event.EventID) (event.EventID, error) {
	return "", t.err
}

// traceFacts builds the single-layer facts holding the chain items under one
// authorized partition.
func traceFacts(t *testing.T, keys []event.EventID) *recallTestFacts {
	t.Helper()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	facts := newRecallTestFacts()
	for i, key := range keys {
		facts.add(t, addr, key, event.TypeExternalInput, at.Add(time.Duration(i)*time.Second), "ask", "the text of "+string(key))
	}
	return facts
}

// TestTraceKeepsEventChainFailuresNamed pins failures from an unreadable starting or parent event reaching the caller by name.
func TestTraceKeepsEventChainFailuresNamed(t *testing.T) {
	for _, failure := range []error{durable.ErrArchiveCorrupt, errors.New("chain read failed")} {
		t.Run(failure.Error(), func(t *testing.T) {
			t.Run("starting event", func(t *testing.T) {
				facts := traceFacts(t, []event.EventID{"chain-2"})
				facts.failGetOn("absent-start", failure)
				tool := &traceTool{base: newBase(Reads{Facts: facts, Trace: &traceChainParents{}}, []string{"agent-a"})}
				answered, err := tool.Call(context.Background(), []byte(`{"key":"absent-start"}`))
				if !errors.Is(err, failure) || answered != nil {
					t.Fatalf("the archive-failed start answered (%v, %v), want the named failure", answered, err)
				}
			})
			t.Run("parent event", func(t *testing.T) {
				facts := traceFacts(t, []event.EventID{"chain-2"})
				facts.failGetOn("absent-parent", failure)
				tool := &traceTool{base: newBase(Reads{
					Facts: facts,
					Trace: &traceChainParents{parent: map[event.EventID]event.EventID{"chain-2": "absent-parent"}},
				}, []string{"agent-a"})}
				answered, err := tool.Call(context.Background(), []byte(`{"key":"chain-2"}`))
				if !errors.Is(err, failure) || answered != nil {
					t.Fatalf("the archive-failed parent answered (%v, %v), want the named failure", answered, err)
				}
			})
		})
	}
}

// TestTraceKeepsArchiveFailuresNamed pins archive faults staying named and ordinary chain stops keeping their reasons.
func TestTraceKeepsArchiveFailuresNamed(t *testing.T) {
	facts := traceFacts(t, []event.EventID{"chain-2"})
	tool := &traceTool{base: newBase(Reads{Facts: facts, Trace: traceErrorParents{err: durable.ErrArchiveCorrupt}}, []string{"agent-a"})}
	answered, err := tool.Call(context.Background(), []byte(`{"key":"chain-2"}`))
	if !errors.Is(err, durable.ErrArchiveCorrupt) || answered != nil {
		t.Fatalf("the archive-failed trace answered (%v, %v), want the named failure", answered, err)
	}
	relation := errors.New("relation read failed")
	tool = &traceTool{base: newBase(Reads{Facts: facts, Trace: traceErrorParents{err: relation}}, []string{"agent-a"})}
	answered, err = tool.Call(context.Background(), []byte(`{"key":"chain-2"}`))
	if err != nil {
		t.Fatalf("the ordinary relation failure returned an error: %v", err)
	}
	var answer traceAnswer
	if err := json.Unmarshal([]byte(answered.(string)), &answer); err != nil {
		t.Fatalf("decode the relation-failure answer: %v", err)
	}
	if answer.Reason != reasonRelationError {
		t.Fatalf("the ordinary relation failure answered %+v, want reason %q", answer, reasonRelationError)
	}
	missing := &traceTool{base: newBase(Reads{
		Facts: facts,
		Trace: &traceChainParents{parent: map[event.EventID]event.EventID{"chain-2": "absent-parent"}},
	}, []string{"agent-a"})}
	answered, err = missing.Call(context.Background(), []byte(`{"key":"chain-2"}`))
	if err != nil {
		t.Fatalf("the missing ancestor returned an error: %v", err)
	}
	if err := json.Unmarshal([]byte(answered.(string)), &answer); err != nil {
		t.Fatalf("decode the missing-ancestor answer: %v", err)
	}
	if answer.Reason != reasonMissingAncestor {
		t.Fatalf("the missing ancestor answered %+v, want reason %q", answer, reasonMissingAncestor)
	}
}

// TestTraceOfDepthDPaysDLocalLookupsNotDHistoryWalks pins what one causal walk pays.
//   - a chain of twelve facts answers twelve facts and twelve parent lookups, one identity lookup per fact the answer carries
//   - the walk reads the chain by identity alone and never enumerates the history around it
//   - the keys either face was asked for are the chain's alone
func TestTraceOfDepthDPaysDLocalLookupsNotDHistoryWalks(t *testing.T) {
	const depth = 12
	chain := make([]event.EventID, 0, depth)
	parents := map[event.EventID]event.EventID{}
	for at := 1; at <= depth; at++ {
		key := event.EventID(fmt.Sprintf("chain-%d", at))
		chain = append(chain, key)
		if at > 1 {
			parents[key] = chain[at-2]
		}
	}
	facts := traceFacts(t, chain)
	trace := &traceChainParents{parent: parents}
	tool := &traceTool{base: newBase(Reads{Facts: facts, Trace: trace}, []string{"agent-a"})}
	encoded, err := tool.Call(context.Background(), []byte(fmt.Sprintf(`{"key":%q,"max_steps":50}`, chain[depth-1])))
	if err != nil {
		t.Fatalf("walk the chain of %d facts: %v", depth, err)
	}
	var answer traceAnswer
	if err := json.Unmarshal([]byte(encoded.(string)), &answer); err != nil {
		t.Fatalf("decode the walk answer: %v", err)
	}
	if !answer.Complete || answer.Count != depth || len(answer.Items) != depth {
		t.Fatalf("the walk answered count=%d items=%d complete=%v, want the %d facts of the chain up to its root",
			answer.Count, len(answer.Items), answer.Complete, depth)
	}
	if len(trace.reads) != depth {
		t.Fatalf("the walk of depth %d paid %d parent lookups, want one per fact it answers", depth, len(trace.reads))
	}
	if facts.scans() != 0 {
		t.Fatalf("the walk enumerated the history with %d Scan reads, want 0: it reads its chain by identity", facts.scans())
	}
	for _, key := range chain {
		if got := facts.gets(key); got != 1 {
			t.Fatalf("the walk paid %d identity lookups of %s, want one for the fact it answers", got, key)
		}
	}
	named := map[event.EventID]bool{}
	for _, key := range append(append([]event.EventID{}, trace.reads...), chain...) {
		named[key] = true
	}
	for key := range named {
		found := false
		for _, onChain := range chain {
			if onChain == key {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("the walk read %s, which stands outside the chain: the walk costs the chain it follows and never the history around it", key)
		}
	}
}
