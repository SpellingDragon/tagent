// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// tailEntry pairs an indexed event key with its sequence position and frozen event type.
type tailEntry struct {
	key event.EventID
	seq int64
	typ string
}

// opensRoundType reports whether typ initiates an unanswered round on a session chain.
func opensRoundType(typ string) bool {
	return typ == event.TypeExternalInput || typ == event.TypeFeedback
}

// chainHoldsAnswer reports whether facts already contain an agent output event.
func chainHoldsAnswer(facts []event.Event) bool {
	for _, evt := range facts {
		if evt.Type == event.TypeAgentOutput {
			return true
		}
	}
	return false
}

// ScanChainTail walks the hot index of addr newest-first until the most recent agent output, returning tail round inputs.
func ScanChainTail(
	ctx context.Context,
	tier *ledger.Tier,
	addr event.Address,
	readInScope func(context.Context, durable.Scope, int, event.EventID) (event.Event, error),
) ([]event.Event, bool, error) {
	if tier == nil || tier.Segments == nil {
		return nil, false, nil
	}
	partition := memory.PartitionIDFromName(string(addr.AgentID))
	scope := durable.Session(addr)
	var tail []tailEntry
	answered := false
	err := tier.Segments.EachHotIndexInScopeNewestFirstUntil(ctx, scope, func(key event.EventID, at int, seq int64, typ string, session event.SessionID) (bool, error) {
		if at != partition || session != addr.SessionID {
			return true, nil
		}
		if typ == event.TypeAgentOutput {
			tail = append(tail, tailEntry{key: key, seq: seq, typ: typ})
			answered = true
			return false, nil
		}
		if opensRoundType(typ) {
			tail = append(tail, tailEntry{key: key, seq: seq, typ: typ})
		}
		return true, nil
	})
	if err != nil {
		return nil, false, err
	}
	sort.SliceStable(tail, func(i, j int) bool { return tail[i].seq < tail[j].seq })
	facts := make([]event.Event, 0, len(tail))
	for _, entry := range tail {
		if entry.typ == event.TypeAgentOutput {
			facts = append(facts, event.Event{Key: entry.key, Type: entry.typ})
			continue
		}
		if readInScope == nil {
			continue
		}
		evt, err := readInScope(ctx, scope, partition, entry.key)
		if err != nil {
			return nil, false, fmt.Errorf("the round %s the tail names: %w", entry.key, err)
		}
		facts = append(facts, evt)
	}
	return facts, answered, nil
}

// UnansweredChainFacts merges restored input facts, resident session facts, and hot-index tail facts for addr.
func UnansweredChainFacts(
	ctx context.Context,
	tier *ledger.Tier,
	addr event.Address,
	dormant bool,
	restoredInputs []event.Event,
	sessionFacts []event.Event,
	readInScope func(context.Context, durable.Scope, int, event.EventID) (event.Event, error),
) ([]event.Event, error) {
	if dormant && len(restoredInputs) == 0 {
		return nil, nil
	}
	heldResident := make(map[event.EventID]struct{}, len(sessionFacts))
	for _, evt := range sessionFacts {
		heldResident[evt.Key] = struct{}{}
	}
	window := make([]event.Event, 0, len(sessionFacts)+len(restoredInputs))
	for _, evt := range restoredInputs {
		if _, repeated := heldResident[evt.Key]; !repeated {
			window = append(window, evt)
		}
	}
	window = append(window, sessionFacts...)

	tail, answered, err := ScanChainTail(ctx, tier, addr, readInScope)
	switch {
	case errors.Is(err, ledger.ErrReadAfterClose):
		return window, nil
	case err != nil:
		return nil, fmt.Errorf("tagent: read the tail of session %s: %w", addr.SessionID, err)
	}
	if len(tail) == 0 {
		return window, nil
	}
	if !answered && chainHoldsAnswer(window) {
		return window, nil
	}
	held := make(map[event.EventID]struct{}, len(window))
	for _, evt := range window {
		held[evt.Key] = struct{}{}
	}
	facts := make([]event.Event, 0, len(window)+len(tail))
	facts = append(facts, window...)
	for _, evt := range tail {
		if _, repeated := held[evt.Key]; !repeated {
			facts = append(facts, evt)
		}
	}
	return facts, nil
}

// FinalRoundSegmentOf scans facts newest-first past the latest agent_output to measure the in-flight range rounds and start time.
func FinalRoundSegmentOf(
	factOrder []event.EventID,
	facts map[event.EventID]event.Event,
	addr event.Address,
	agentOf func(event.Event) event.AgentID,
	sessionOf func(event.Event) event.SessionID,
) (agent.FinalRoundSegment, bool) {
	if !addr.IsComplete() {
		return agent.FinalRoundSegment{}, false
	}
	segment := make([]event.Event, 0, len(factOrder))
	for at := len(factOrder) - 1; at >= 0; at-- {
		evt, held := facts[factOrder[at]]
		if !held || sessionOf(evt) != addr.SessionID || agentOf(evt) != addr.AgentID {
			continue
		}
		if evt.Type == event.TypeAgentOutput {
			break
		}
		segment = append(segment, evt)
	}
	if len(segment) == 0 {
		return agent.FinalRoundSegment{}, false
	}
	rangeID := event.InvocationID("")
	for _, evt := range segment {
		if evt.InvocationID != "" {
			rangeID = evt.InvocationID
			break
		}
	}
	started := segment[len(segment)-1].Timestamp
	if rangeID == "" || started.IsZero() {
		return agent.FinalRoundSegment{}, false
	}
	rounds := 0
	for _, evt := range segment {
		if evt.Type == event.TypeThinkingPlan && evt.InvocationID == rangeID {
			rounds++
		}
	}
	return agent.FinalRoundSegment{Range: rangeID, Rounds: rounds, Started: started}, true
}

// FinalRoundRequestEvent encodes a final-round budget judgment into its durable committed event shape.
func FinalRoundRequestEvent(addr event.Address, request event.FinalRoundRequest, at time.Time) event.Event {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return event.Event{
		Key:       request.ID,
		Type:      request.FactType(),
		Timestamp: at,
		Meta: map[string]string{
			event.MetaKeyEventSummary: "final round request " + request.Reason,
			"final_round_range":       string(request.Range),
			"final_round_reason":      request.Reason,
			"final_round_rounds":      strconv.Itoa(request.Rounds),
			"final_round_elapsed":     request.Elapsed.String(),
		},
		Owner:        addr,
		InvocationID: request.Range,
	}
}

// EventRecordOf converts a non-compression committed event owned by agent into its indexed EventRecord shape.
func EventRecordOf(evt event.Event, agent event.AgentID) (memory.EventRecord, bool) {
	if evt.Key == "" || agent == "" || event.CompressionMechanism(evt.Type) {
		return memory.EventRecord{}, false
	}
	ts := evt.Timestamp.UnixMilli()
	return memory.EventRecord{
		Key:         evt.Key,
		PartitionID: memory.PartitionIDFromName(string(agent)),
		Type:        evt.Type,
		Summary:     evt.Meta[event.MetaKeyEventSummary],
		Content:     evt.Message.Content,
		Timestamp:   ts,
		WindowTS:    ts,
	}, true
}

// EachCommittedEvent visits every stored event across tier segments in commit order.
func EachCommittedEvent(ctx context.Context, tier *ledger.Tier, visit func(ledger.StoredEvent) error) error {
	if tier == nil || tier.Segments == nil {
		return nil
	}
	type idxRef struct {
		key       event.EventID
		partition int
	}
	var refs []idxRef
	if err := tier.Segments.EachIndexNewestFirst(ctx, func(key event.EventID, partition int, _ int64, _ string, _ event.SessionID) error {
		refs = append(refs, idxRef{key: key, partition: partition})
		return nil
	}); err != nil {
		return err
	}
	for i := len(refs) - 1; i >= 0; i-- {
		stored, held, err := tier.Segments.GetEventInPartition(ctx, refs[i].key, refs[i].partition)
		if err != nil {
			return err
		}
		if !held {
			return fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, refs[i].key)
		}
		if visit != nil {
			if err := visit(stored); err != nil {
				return err
			}
		}
	}
	return nil
}
