// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package assembly

import (
	"context"
	"fmt"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	pkgcheckpoint "github.com/SpellingDragon/tagent/runtime/checkpoint"
)

func (r *Run) unansweredChainFacts(ctx context.Context, addr event.Address) ([]event.Event, error) {
	r.mu.Lock()
	tier := r.tier
	r.mu.Unlock()
	return pkgcheckpoint.UnansweredChainFacts(ctx, tier, addr, r.isDormantSession(addr), r.restoredInputFacts(ctx, addr), r.SessionFacts(addr), r.committedEventInScope)
}

func (r *Run) chainTailFacts(ctx context.Context, addr event.Address) ([]event.Event, bool, error) {
	r.mu.Lock()
	tier := r.tier
	r.mu.Unlock()
	return pkgcheckpoint.ScanChainTail(ctx, tier, addr, r.committedEventInScope)
}

func (r *Run) committedEventInScope(ctx context.Context, scope durable.Scope, partition int, id event.EventID) (event.Event, error) {
	if id == "" {
		return event.Event{}, fmt.Errorf("%w: the identity is empty", ErrCommittedFactMissing)
	}
	r.mu.Lock()
	evt, held := r.facts[id]
	tier := r.tier
	r.mu.Unlock()
	if held {
		return evt, nil
	}
	if tier != nil && tier.Segments != nil && !scope.IsZero() {
		stored, found, err := tier.Segments.GetEventInScope(ctx, scope, id, partition)
		if err != nil {
			return event.Event{}, err
		}
		if found {
			body, err := memory.DecodeEventBody(stored.Body)
			if err != nil {
				return event.Event{}, err
			}
			restored := body.Event()
			restored.Key = id
			return restored, nil
		}
	}
	return r.CommittedEvent(ctx, id)
}
