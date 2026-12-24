// The FactReader helpers of the recall surface: exact scope enumeration,
// point lookup by event identity, record decoding, and recent event paging over
// authorized durable scopes.
package recall

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
)

// eventHit is one readable event found in the durable fact reader beside its
// raw stored body bytes.
type eventHit struct {
	scope   durable.Scope
	header  durable.FactHeader
	body    memory.EventBody
	rawBody []byte
}

// reference renders one hit as the light event reference a tool answer carries.
func (h eventHit) reference() memory.EventReference {
	return referenceOf(h.header, h.body)
}

// referenceOf derives the light event reference from one decoded EventBody and
// its stored FactHeader.
func referenceOf(header durable.FactHeader, body memory.EventBody) memory.EventReference {
	summary := body.Meta[event.MetaKeyEventSummary]
	if summary == "" {
		summary = header.Summary
	}
	return memory.EventReference{
		Key:       body.Key,
		Type:      body.Type,
		Summary:   summary,
		Timestamp: body.Timestamp,
	}
}

// allScopesSorted enumerates every scope exposed by FactReader.ListScopes,
// removes duplicates, and sorts them deterministically by scope text.
func (b base) allScopesSorted(ctx context.Context) ([]durable.Scope, error) {
	all, err := b.reads.Facts.ListScopes(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[durable.Scope]struct{}, len(all))
	out := make([]durable.Scope, 0, len(all))
	for _, scope := range all {
		if scope.Validate() != nil {
			continue
		}
		if _, dup := seen[scope]; dup {
			continue
		}
		seen[scope] = struct{}{}
		out = append(out, scope)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].String() < out[j].String()
	})
	return out, nil
}

// authorizedScopes returns the deterministic subset of durable session scopes
// whose AgentID matches the exact granted allowlist. An empty allowlist
// returns zero scopes without touching the store.
func (b base) authorizedScopes(ctx context.Context) ([]durable.Scope, error) {
	if b.reads.Facts == nil {
		return nil, ErrRecallUnwired
	}
	if len(b.granted) == 0 {
		return []durable.Scope{}, nil
	}
	all, err := b.allScopesSorted(ctx)
	if err != nil {
		return nil, err
	}
	authorized := make([]durable.Scope, 0, len(all))
	for _, scope := range all {
		if b.admitsScope(scope) {
			authorized = append(authorized, scope)
		}
	}
	return authorized, nil
}

// isNonMemoryFactType reports whether typ names an internal mechanism fact
// excluded from conversational memory recall.
func isNonMemoryFactType(typ string) bool {
	switch typ {
	case "compress.request",
		"compress.product",
		"checkpoint.slice",
		"tagent.task.fact",
		"delivery.settlement",
		"tagent.approval.fact",
		"tagent.approval.request",
		"file_fact",
		"final_round.request":
		return true
	default:
		return false
	}
}

// isEventBodyFactType reports whether typ names a core event type expected to
// carry an EventBody payload.
func isEventBodyFactType(typ string) bool {
	switch typ {
	case event.TypeExternalInput,
		event.TypeAgentOutput,
		event.TypeActionCommand,
		event.TypeThinkingPlan,
		event.TypeContextCompress,
		event.TypeTaskSettled,
		event.TypeFeedback,
		event.TypeGovernance,
		event.TypeAttentionQuestion,
		event.TypeAttentionAnswer,
		event.TypeAttentionClearance:
		return true
	default:
		return false
	}
}

// decodeAuthorizedRecord decodes one stored body and verifies its key and owner
// match the scope it was read from. Internal non-memory facts and custom plugin
// facts whose body does not follow EventBody report visible=false so callers
// skip them without crashing, while corrupt core event bodies and mismatched
// decoded keys or owners still fail closed.
func decodeAuthorizedRecord(scope durable.Scope, record durable.FactRecord) (memory.EventBody, bool, error) {
	if isNonMemoryFactType(record.Header.Type) {
		return memory.EventBody{}, false, nil
	}
	body, err := memory.DecodeEventBody(record.Body)
	if err != nil {
		if errors.Is(err, memory.ErrEventBody) && !isEventBodyFactType(record.Header.Type) {
			return memory.EventBody{}, false, nil
		}
		return memory.EventBody{}, false, err
	}
	if body.Key != record.Header.ID {
		return memory.EventBody{}, false, fmt.Errorf("%w: stored under %s, body names %s", memory.ErrBodyKeyMismatch, record.Header.ID, body.Key)
	}
	if err := scope.Matches(body.Owner); err != nil {
		return memory.EventBody{}, false, fmt.Errorf("%w: %v", memory.ErrBodyKeyMismatch, err)
	}
	if isNonMemoryFactType(body.Type) {
		return memory.EventBody{}, false, nil
	}
	return body, true, nil
}

// lookupEvent finds one event by identity across exact authorized session
// scopes without reading unauthorized scopes. The second result reports whether
// the event is held inside an authorized scope, and the third reports an empty
// granted allowlist denied without touching the store.
func (b base) lookupEvent(ctx context.Context, key event.EventID) (eventHit, bool, bool, error) {
	if b.reads.Facts == nil {
		return eventHit{}, false, false, ErrRecallUnwired
	}
	if len(b.granted) == 0 {
		return eventHit{}, false, true, nil
	}
	scopes, err := b.authorizedScopes(ctx)
	if err != nil {
		return eventHit{}, false, false, err
	}
	for _, scope := range scopes {
		hit, held, err := b.eventInScope(ctx, scope, key)
		if err != nil {
			return eventHit{}, false, false, err
		}
		if held {
			return hit, true, false, nil
		}
	}
	return eventHit{}, false, false, nil
}

// eventInScope reads one event by identity inside one authorized scope and
// decodes its body under the event body schema.
func (b base) eventInScope(ctx context.Context, scope durable.Scope, key event.EventID) (eventHit, bool, error) {
	record, held, err := b.reads.Facts.Get(ctx, scope, key)
	if err != nil || !held {
		return eventHit{}, false, err
	}
	body, visible, err := decodeAuthorizedRecord(scope, record)
	if err != nil || !visible {
		return eventHit{}, false, err
	}
	return eventHit{scope: scope, header: record.Header, body: body, rawBody: record.Body}, true, nil
}

// recentEvents scans each authorized scope, filters decoded references by opts,
// deduplicates by event key in deterministic scope order, and orders and pages
// the matches without using partition hash buckets.
func (b base) recentEvents(ctx context.Context, authorized []durable.Scope, opts memory.QueryOptions) ([]memory.EventReference, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if len(authorized) == 0 {
		return []memory.EventReference{}, nil
	}
	if b.reads.Facts == nil {
		return nil, ErrRecallUnwired
	}
	seen := make(map[event.EventID]struct{})
	matched := make([]memory.EventReference, 0)
	for _, scope := range authorized {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		records, err := b.reads.Facts.Scan(ctx, durable.ScanQuery{Scope: scope})
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			body, visible, err := decodeAuthorizedRecord(scope, record)
			if err != nil {
				return nil, err
			}
			if !visible {
				continue
			}
			ref := referenceOf(record.Header, body)
			if _, dup := seen[ref.Key]; dup {
				continue
			}
			if !opts.MatchesReference(ref) {
				continue
			}
			seen[ref.Key] = struct{}{}
			matched = append(matched, ref)
		}
	}
	return opts.OrderAndPage(matched), nil
}
