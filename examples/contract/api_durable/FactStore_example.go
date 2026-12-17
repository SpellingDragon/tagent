// Package durableexample holds the canonical example of the single-layer fact store
// every durable surface is written through and replayed from.
package durableexample

import (
	"context"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// ExampleFactStore drives one single-layer fact store through append and point read.
func ExampleFactStore(ctx context.Context, store durable.FactStore, scope durable.Scope, id event.EventID) (durable.FactRecord, error) {
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:      id,
			Scope:   scope,
			Type:    "example.fact",
			BodyLen: 2,
		},
		Body: []byte("{}"),
	}
	if err := store.Append(ctx, record); err != nil {
		return durable.FactRecord{}, err
	}
	stored, _, err := store.Get(ctx, scope, id)
	return stored, err
}
