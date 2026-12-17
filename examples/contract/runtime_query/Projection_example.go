// Package runtimequeryexample holds the canonical example of the bounded runtime inventory projection.
package runtimequeryexample

import (
	"context"

	"github.com/SpellingDragon/tagent/runtime/query"
)

// ExampleProjection reads one bounded snapshot over the runtime inventory.
func ExampleProjection(ctx context.Context, reads query.Reading, filter query.ListFilter) (query.Snapshot, error) {
	projection := query.NewProjection(query.NewInventory(reads), 8)
	snapshot, _, err := projection.Snapshot(ctx, filter)
	return snapshot, err
}
