// Package memoryledgerexample holds the canonical example of the single-layer fact store tier.
package memoryledgerexample

import (
	"context"

	"github.com/SpellingDragon/tagent/memory/ledger"
)

// ExampleOpenTier opens one durable single-layer tier and closes its write lock.
func ExampleOpenTier(ctx context.Context, cfg ledger.StorageConfig) (*ledger.Tier, error) {
	tier, err := ledger.OpenTier(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return tier, nil
}
