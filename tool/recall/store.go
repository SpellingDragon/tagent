// The single-layer FactStore read helpers of the recall surface: authorized
// scope listing, point lookup by event identity, and the durable query over
// the stored event bodies. Every helper reads the store on demand and decodes
// the EventBody schema the single-layer store carries; a frame or body the
// store cannot decode is returned by name instead of being folded into a
// missing event.
package recall

import (
	"context"
	"fmt"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
)

// eventHit is one readable event found in the single-layer fact store: the
// scope that holds it, the partition its owner belongs to, and the decoded
// event body beside the frame header.
type eventHit struct {
	scope     durable.Scope
	partition int
	header    durable.FactHeader
	body      memory.EventBody
}

// reference renders one hit as the light event reference a tool answer
// carries.
func (h eventHit) reference() memory.EventReference {
	summary := h.body.Meta[event.MetaKeyEventSummary]
	if summary == "" {
		summary = h.header.Summary
	}
	return memory.EventReference{
		Key:         h.body.Key,
		PartitionID: h.partition,
		Type:        h.body.Type,
		Summary:     summary,
		Timestamp:   h.body.Timestamp,
	}
}

// scopes answers every durable scope the attached fact reader exposes. A
// reader that cannot list its scopes cannot resolve partition authorization,
// so the call is refused by name instead of widened to a guessed scope.
func (b base) scopes(ctx context.Context) ([]durable.Scope, error) {
	lister, ok := b.reads.Facts.(ledger.ScopeLister)
	if !ok {
		return nil, search.ErrScopeUnresolvable
	}
	return lister.ListScopes(ctx)
}

// partitionOfScope reports the partition one session scope belongs to and
// whether the scope names a session at all. The partition is derived from the
// owning agent name, the same mapping the retrieval port authorizes with.
func partitionOfScope(scope durable.Scope) (int, bool) {
	addr, session := scope.Address()
	if !session {
		return 0, false
	}
	return memory.PartitionIDFromName(string(addr.AgentID)), true
}

// lookupEvent finds one event by identity across the scopes the granted
// partitions authorize. The second answer reports whether the event is held
// inside the granted scope, and the third reports whether it is held outside it
// (so the caller can answer out_of_scope without reading its text). A store
// read failure or an undecodable body is returned by name.
func (b base) lookupEvent(ctx context.Context, key event.EventID) (eventHit, bool, bool, error) {
	if b.reads.Facts == nil {
		return eventHit{}, false, false, ErrRecallUnwired
	}
	all, err := b.scopes(ctx)
	if err != nil {
		return eventHit{}, false, false, err
	}
	var outside []durable.Scope
	for _, scope := range all {
		partition, session := partitionOfScope(scope)
		if !session {
			continue
		}
		if !b.admits(partition) {
			outside = append(outside, scope)
			continue
		}
		hit, held, err := b.eventInScope(ctx, scope, key, partition)
		if err != nil {
			return eventHit{}, false, false, err
		}
		if held {
			return hit, true, false, nil
		}
	}
	for _, scope := range outside {
		_, held, err := b.reads.Facts.Get(ctx, scope, key)
		if err != nil {
			return eventHit{}, false, false, err
		}
		if held {
			return eventHit{}, false, true, nil
		}
	}
	return eventHit{}, false, false, nil
}

// eventInScope reads one event by identity inside one authorized scope and
// decodes its body under the event body schema. A body whose key or owner
// disagrees with the stored record is refused by name.
func (b base) eventInScope(ctx context.Context, scope durable.Scope, key event.EventID, partition int) (eventHit, bool, error) {
	record, held, err := b.reads.Facts.Get(ctx, scope, key)
	if err != nil || !held {
		return eventHit{}, false, err
	}
	body, err := memory.DecodeEventBody(record.Body)
	if err != nil {
		return eventHit{}, false, err
	}
	if body.Key != record.Header.ID {
		return eventHit{}, false, fmt.Errorf("%w: stored under %s, body names %s", memory.ErrBodyKeyMismatch, record.Header.ID, body.Key)
	}
	if err := scope.Matches(body.Owner); err != nil {
		return eventHit{}, false, fmt.Errorf("%w: %v", memory.ErrBodyKeyMismatch, err)
	}
	if event.CompressionMechanism(body.Type) {
		return eventHit{}, false, nil
	}
	return eventHit{scope: scope, partition: partition, header: record.Header, body: body}, true, nil
}

// queryEvents answers one declarative query over the stored event bodies of the
// authorized partitions: every authorized session scope is scanned once, each
// body is decoded under the event body schema, and the matched references are
// filtered, ordered and paged by the one query kernel of the memory side.
func (b base) queryEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if len(opts.ResolvePartitions()) == 0 {
		return []memory.EventReference{}, nil
	}
	if b.reads.Facts == nil {
		return nil, ErrRecallUnwired
	}
	all, err := b.scopes(ctx)
	if err != nil {
		return nil, err
	}
	query := memory.NewMemoryEventQuery()
	for _, scope := range all {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		partition, session := partitionOfScope(scope)
		if !session || !b.admits(partition) {
			continue
		}
		records, err := b.reads.Facts.Scan(ctx, durable.ScanQuery{Scope: scope})
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			body, err := memory.DecodeEventBody(record.Body)
			if err != nil {
				return nil, err
			}
			if body.Key != record.Header.ID {
				return nil, fmt.Errorf("%w: stored under %s, body names %s", memory.ErrBodyKeyMismatch, record.Header.ID, body.Key)
			}
			if err := scope.Matches(body.Owner); err != nil {
				return nil, fmt.Errorf("%w: %v", memory.ErrBodyKeyMismatch, err)
			}
			if event.CompressionMechanism(body.Type) {
				continue
			}
			if err := query.Store(ctx, body.Record(partition, 0)); err != nil {
				return nil, err
			}
		}
	}
	return query.QueryEvents(ctx, opts)
}
