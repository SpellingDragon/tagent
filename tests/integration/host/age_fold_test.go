package host

import (
	"context"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// TestRebuildRefoldsIdempotent checks an empty compress consumer snapshot is stable across repeated reads.
func TestRebuildRefoldsIdempotent(t *testing.T) {
	ctx := context.Background()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageMemory})
	if err != nil {
		t.Fatalf("open memory fact store: %v", err)
	}
	defer store.Close()
	consumer := compress.NewConsumer(store)
	addr := event.Address{AgentID: "user", SessionID: "fold-session"}
	first, err := consumer.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("first Snapshot failed: %v", err)
	}
	second, err := consumer.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("second Snapshot failed: %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("Snapshot = %q then %q, want identical JSON", first, second)
	}
}
