package state

import (
	"context"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

func openMemoryStore(ctx context.Context) (durable.FactStore, error) {
	return ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageMemory})
}
