package memory

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// TestOneKeyFilesUnderOneScope pins one committed key filing one fact in one scope with idempotent replay.
func TestOneKeyFilesUnderOneScope(t *testing.T) {
	ctx := context.Background()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageMemory})
	if err != nil {
		t.Fatalf("open the in-memory FactStore: %v", err)
	}
	defer store.Close()
	scope := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-partition"})
	body := []byte(`{"probe":"one"}`)
	committed := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        "ea01",
			Scope:     scope,
			Timestamp: time.UnixMilli(10),
			Type:      "agent_output",
			BodyLen:   int64(len(body)),
		},
		Body: body,
	}
	committedBatch, err := store.AppendCommitted(ctx, scope, committed)
	if err != nil {
		t.Fatalf("commit the first record: %v", err)
	}
	if len(committedBatch) != 1 || !committedBatch[0].Fresh || committedBatch[0].Header.Seq != 1 {
		t.Fatalf("first AppendCommitted = %+v, want one fresh record at seq 1", committedBatch)
	}
	replayedBatch, err := store.AppendCommitted(ctx, scope, committed)
	if err != nil {
		t.Fatalf("repeat the committed record: %v", err)
	}
	if len(replayedBatch) != 1 || replayedBatch[0].Fresh || replayedBatch[0].Header.Seq != 1 {
		t.Fatalf("repeated AppendCommitted = %+v, want one idempotent record at seq 1", replayedBatch)
	}
	conflict := committed
	conflict.Body = []byte(`{"probe":"two"}`)
	conflict.Header.BodyLen = int64(len(conflict.Body))
	if _, err := store.AppendCommitted(ctx, scope, conflict); !errors.Is(err, durable.ErrConflict) {
		t.Fatalf("committing the same key with other bytes = %v, want durable.ErrConflict", err)
	}
	stored, held, err := store.Get(ctx, scope, "ea01")
	if err != nil || !held {
		t.Fatalf("read the committed key = (held %v, %v), want it published", held, err)
	}
	if string(stored.Body) != `{"probe":"one"}` {
		t.Fatalf("stored bytes = %q, want the first commit", stored.Body)
	}
	otherScope := durable.Session(event.Address{AgentID: "agent-b", SessionID: "session-other"})
	other := committed
	other.Header.Scope = otherScope
	otherBatch, err := store.AppendCommitted(ctx, otherScope, other)
	if err != nil {
		t.Fatalf("same key in another scope: %v", err)
	}
	if len(otherBatch) != 1 || !otherBatch[0].Fresh || otherBatch[0].Header.Seq != 1 {
		t.Fatalf("other scope AppendCommitted = %+v, want one fresh record at seq 1", otherBatch)
	}
	if _, held, err := store.Get(ctx, otherScope, "ea01"); err != nil || !held {
		t.Fatalf("read of the sibling scope key = (held %v, %v), want it held", held, err)
	}
}

// TestPartitionsOfLeadsWithTheAgentPartition pins the partition set one agent may read across.
// - the agent's own namespace leads the set
// - declared reads follow in declaration order
// - repeated reads, the own namespace repeated and blank reads are dropped
func TestPartitionsOfLeadsWithTheAgentPartition(t *testing.T) {
	for _, tc := range []struct {
		name  string
		id    string
		extra []string
		want  []string
	}{
		{name: "own partition only", id: "main", want: []string{"main"}},
		{name: "declared reads follow in order", id: "main", extra: []string{"audit", "ops"}, want: []string{"main", "audit", "ops"}},
		{name: "the own partition is not repeated", id: "main", extra: []string{"main", "audit"}, want: []string{"main", "audit"}},
		{name: "repeated reads collapse", id: "main", extra: []string{"audit", "audit"}, want: []string{"main", "audit"}},
		{name: "blank reads are dropped", id: "main", extra: []string{" ", "audit"}, want: []string{"main", "audit"}},
		{name: "trimmed names keep declaration order", id: "main", extra: []string{" ops ", "audit", "ops", ""}, want: []string{"main", "ops", "audit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PartitionsOf(tc.id, tc.extra); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("PartitionsOf(%q, %v) = %v, want %v", tc.id, tc.extra, got, tc.want)
			}
		})
	}
}

// TestMemoryEventQueryPartitionScopeAndOrdering checks scope, dedup, and ordering.
func TestMemoryEventQueryPartitionScopeAndOrdering(t *testing.T) {
	ctx := context.Background()
	query := NewMemoryEventQuery()
	first := EventRecord{
		Key:         "evt-01",
		PartitionID: 1,
		Type:        event.TypeExternalInput,
		Summary:     "alpha summary",
		Content:     "first body",
		Timestamp:   1000,
		WindowTS:    1,
	}
	newer := EventRecord{
		Key:         "evt-01",
		PartitionID: 1,
		Type:        event.TypeExternalInput,
		Summary:     "alpha updated",
		Content:     "updated keyword body",
		Timestamp:   1000,
		WindowTS:    2,
	}
	second := EventRecord{
		Key:         "evt-02",
		PartitionID: 2,
		Type:        event.TypeAgentOutput,
		Summary:     "beta summary",
		Content:     "second body",
		Timestamp:   1000,
		WindowTS:    1,
	}
	for _, rec := range []EventRecord{first, newer, second} {
		if err := query.Store(ctx, rec); err != nil {
			t.Fatalf("Store(%s): %v", rec.Key, err)
		}
	}
	if err := query.Store(ctx, EventRecord{}); !errors.Is(err, durable.ErrEventKeyRequired) {
		t.Fatalf("Store empty key = %v, want ErrEventKeyRequired", err)
	}

	if got := (QueryOptions{}).ResolvePartitions(); len(got) != 0 {
		t.Fatalf("empty QueryOptions.ResolvePartitions() = %v, want empty", got)
	}
	if got := (QueryOptions{PartitionID: 1}).ResolvePartitions(); !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("single ResolvePartitions = %v, want [1]", got)
	}
	if got := (QueryOptions{PartitionIDs: []int{2, 1, 2}}).ResolvePartitions(); !reflect.DeepEqual(got, []int{2, 1}) {
		t.Fatalf("deduplicated ResolvePartitions = %v, want [2 1]", got)
	}

	unscoped, err := query.QueryEvents(ctx, QueryOptions{})
	if err != nil || len(unscoped) != 0 {
		t.Fatalf("unscoped QueryEvents = (%+v, %v), want empty result", unscoped, err)
	}

	scoped, err := query.QueryEvents(ctx, QueryOptions{
		PartitionIDs: []int{1, 2},
		OrderBy:      QueryOrderByDesc,
	})
	if err != nil {
		t.Fatalf("scoped QueryEvents: %v", err)
	}
	wantDesc := []EventReference{second.Reference(), newer.Reference()}
	if !reflect.DeepEqual(scoped, wantDesc) {
		t.Fatalf("scoped QueryEvents = %+v, want %+v", scoped, wantDesc)
	}

	matched, err := query.QueryEvents(ctx, QueryOptions{
		PartitionID: 1,
		Keyword:     "KEYWORD",
	})
	if err != nil {
		t.Fatalf("keyword QueryEvents: %v", err)
	}
	if !reflect.DeepEqual(matched, []EventReference{newer.Reference()}) {
		t.Fatalf("keyword QueryEvents = %+v, want [%+v]", matched, newer.Reference())
	}
}
