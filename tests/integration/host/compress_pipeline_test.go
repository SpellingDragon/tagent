package host

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// TestCompressProductRestoresAfterRestart checks the compress consumer snapshots and restores explicit JSON state.
func TestCompressProductRestoresAfterRestart(t *testing.T) {
	ctx := context.Background()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageMemory})
	if err != nil {
		t.Fatalf("open memory fact store: %v", err)
	}
	defer store.Close()
	consumer := compress.NewConsumer(store)
	addr := event.Address{AgentID: "user", SessionID: "compress-session"}
	snapshot, err := consumer.Snapshot(ctx, addr)
	if err != nil || !json.Valid(snapshot) {
		t.Fatalf("Snapshot = (%q, %v), want valid JSON", snapshot, err)
	}
	fresh := compress.NewConsumer(store)
	if err := fresh.Restore(ctx, addr, snapshot); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
}
