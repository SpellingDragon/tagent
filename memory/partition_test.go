package memory

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// TestPartitionIdentityIsOneStableMapping pins one name-to-partition mapping whose cache is never the source of truth.
// - a derived partition always lands inside the ten-bit range
// - dropping a name's cache entry never changes the value that name derives
// - a batch of names re-derives to exactly the values the cached path served
func TestPartitionIdentityIsOneStableMapping(t *testing.T) {
	const name = "partition:invariant:one"
	first := PartitionIDFromName(name)
	if first < 0 || first >= 1<<PartitionBits {
		t.Fatalf("partition of %q = %d, want a value inside the ten-bit range", name, first)
	}
	partitionNames.Delete(name)
	if rederived := PartitionIDFromName(name); rederived != first {
		t.Fatalf("partition of %q after dropping its cache entry = %d, want the %d derived first", name, rederived, first)
	}

	names := make([]string, 0, 32)
	for i := 0; i < 32; i++ {
		names = append(names, fmt.Sprintf("partition:invariant:%02d", i))
	}
	derived := make(map[string]int, len(names))
	for _, one := range names {
		derived[one] = PartitionIDFromName(one)
		if derived[one] < 0 || derived[one] >= 1<<PartitionBits {
			t.Fatalf("partition of %q = %d, want a value inside the ten-bit range", one, derived[one])
		}
	}
	for _, one := range names {
		partitionNames.Delete(one)
	}
	for _, one := range names {
		if again := PartitionIDFromName(one); again != derived[one] {
			t.Fatalf("partition of %q re-derived = %d, want the %d the cached path served", one, again, derived[one])
		}
	}
}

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
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PartitionsOf(tc.id, tc.extra); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("PartitionsOf(%q, %v) = %v, want %v", tc.id, tc.extra, got, tc.want)
			}
		})
	}
}
