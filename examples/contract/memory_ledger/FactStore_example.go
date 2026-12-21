package memoryledgerexample

import (
	"context"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// ExampleOpenFactStore opens a single-layer local frame-log FactStore under
// root, writes and verifies one scoped fact through GuardFactStore, and closes
// the store to release its write lock.
func ExampleOpenFactStore(ctx context.Context, root string) error {
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type: ledger.StorageLocalFile,
		Root: root,
	})
	if err != nil {
		return err
	}
	defer func() {
		_ = store.Close()
	}()

	guarded := durable.GuardFactStore(store)
	scope := durable.Session(event.Address{AgentID: "assistant", SessionID: "session-1"})
	body := []byte(`{"text":"hello"}`)
	if _, err := guarded.AppendCommitted(ctx, scope, durable.FactRecord{
		Header: durable.FactHeader{
			ID:      "event-1",
			Scope:   scope,
			Type:    "example.fact",
			BodyLen: int64(len(body)),
		},
		Body: body,
	}); err != nil {
		return err
	}
	_, _, err = guarded.Get(ctx, scope, "event-1")
	return err
}

// ExampleOpenTier opens one durable single-layer tier and returns its handle.
func ExampleOpenTier(ctx context.Context, cfg ledger.StorageConfig) (*ledger.Tier, error) {
	tier, err := ledger.OpenTier(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return tier, nil
}
