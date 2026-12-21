package durableexample

import (
	"context"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// ExampleFactStore wraps a seven-method single-layer fact store with
// GuardFactStore and exercises atomic batch commit, checkpoint persistence,
// scope scan and integrity-verified point read.
func ExampleFactStore(ctx context.Context, store durable.FactStore, scope durable.Scope, id event.EventID) (durable.FactRecord, error) {
	guarded := durable.GuardFactStore(store)
	body := []byte(`{"text":"hello"}`)
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:      id,
			Scope:   scope,
			Type:    "example.fact",
			BodyLen: int64(len(body)),
		},
		Body: body,
	}
	committed, err := guarded.AppendCommitted(ctx, scope, record)
	if err != nil {
		return durable.FactRecord{}, err
	}
	if len(committed) > 0 {
		if err := guarded.SaveCheckpoint(ctx, scope, committed[len(committed)-1].Header.Seq, []byte(`{}`)); err != nil {
			return durable.FactRecord{}, err
		}
		if _, _, err := guarded.LoadCheckpoint(ctx, scope); err != nil {
			return durable.FactRecord{}, err
		}
	}
	if _, err := guarded.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); err != nil {
		return durable.FactRecord{}, err
	}
	stored, _, err := guarded.Get(ctx, scope, id)
	return stored, err
}
