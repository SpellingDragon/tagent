// The bounded read the rest criterion owes one session chain: the rounds the
// chain holds past its newest answer, read from the chain's own range instead of
// from the window the cut bounded.
//
// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package assembly

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// unansweredChainFacts reports the facts the rest criterion judges one session
// chain through: the rounds the checkpoint stated and the chain this process
// holds, extended by the tail the chain committed past its newest answer.
//   - A restart replays only the material past the newest cut, and the payload of that cut presents an entry per fact that carries text — never one of a turn that ended failed — so the resident window states a chain that ended on a failed answer with no answer at all.
//   - The criterion reads the window alone at the price of naming every round of that chain owed, which is a run at rest reported as cut. The tail is therefore read from the chain itself, bounded by its newest answer (see chainTailFacts).
//   - A tail that names no answer of the chain stands under the answer the resident window holds, if it holds one at all: appending those rounds after the window would present a round its answer already closed as one standing past it.
//   - A run beside no storage tier reads the resident window alone: the rounds the checkpoint stated and the facts this process committed are the whole account it holds.
//   - A tier whose view the close already ended answers the resident window alone, because the material behind it is released and the window is the account the run still holds (see the close order of Close).
//   - A tail the store could not read answers the error rather than the window: a criterion that could not read one of its two accounts states no judgment, and a criterion that answered the window there would name a chain at rest over a read that never landed.
func (r *Run) unansweredChainFacts(ctx context.Context, addr event.Address) ([]event.Event, error) {
	window := r.residentChainFacts(ctx, addr)
	tail, answered, err := r.chainTailFacts(ctx, addr)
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
		if _, repeated := held[evt.Key]; repeated {
			continue
		}
		facts = append(facts, evt)
	}
	return facts, nil
}

// residentChainFacts reports the facts one session chain holds as this process
// seated them: the rounds the checkpoint stated that no answer closed, in front
// of the facts the run keeps for the address. The rounds the checkpoint states
// come first because they stand in the material the cut covers, and a round the
// chain already holds is named once.
func (r *Run) residentChainFacts(ctx context.Context, addr event.Address) []event.Event {
	chain := r.SessionFacts(addr)
	held := make(map[event.EventID]struct{}, len(chain))
	for _, evt := range chain {
		held[evt.Key] = struct{}{}
	}
	facts := make([]event.Event, 0, len(chain)+4)
	for _, evt := range r.restoredInputFacts(ctx, addr) {
		if _, repeated := held[evt.Key]; !repeated {
			facts = append(facts, evt)
		}
	}
	return append(facts, chain...)
}

// chainTailEntry is one hot index entry of the chain the tail walk names: the
// identity the criterion judges it by, the position it committed at, and the
// frozen type that decides whether the walk reads its body.
type chainTailEntry struct {
	key event.EventID
	seq int64
	typ string
}

// chainTailFacts reports the facts one session chain committed at or past its
// newest answer, in commit order, read from the hot index of the chain's own
// range: the walk stops at the first agent_output of that chain, so the read
// costs the tail the cut left behind and never the history behind it.
//   - The answer reaches the criterion as its identity and type alone, because the position the criterion reads off it is where it stands and not what it says.
//   - Every other fact returned is one that can open a round, and its body is read back to judge the metadata that decides whether it does: an input the chain accepted and never drove, and the notice a settled task delivered, differ from the instruction and the material of one delegated batch by metadata alone.
//   - The second answer reports whether that tail names an answer of the chain. It answers false beside a chain whose hot material names none, which is a chain the resident window reads whole.
func (r *Run) chainTailFacts(ctx context.Context, addr event.Address) ([]event.Event, bool, error) {
	r.mu.Lock()
	tier := r.tier
	r.mu.Unlock()
	if tier == nil || tier.Segments == nil {
		return nil, false, nil
	}
	partition := memory.PartitionIDFromName(string(addr.AgentID))
	var tail []chainTailEntry
	answered := false
	err := tier.Segments.EachHotIndexNewestFirstUntil(ctx, func(key event.EventID, at int, seq int64, typ string, session event.SessionID) (bool, error) {
		if at != partition || session != addr.SessionID {
			return true, nil
		}
		if typ == event.TypeAgentOutput {
			tail = append(tail, chainTailEntry{key: key, seq: seq, typ: typ})
			answered = true
			return false, nil
		}
		if opensRoundType(typ) {
			tail = append(tail, chainTailEntry{key: key, seq: seq, typ: typ})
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
		evt, err := r.CommittedEvent(ctx, entry.key)
		if err != nil {
			return nil, false, fmt.Errorf("the round %s the tail names: %w", entry.key, err)
		}
		facts = append(facts, evt)
	}
	return facts, answered, nil
}

// opensRoundType reports whether one frozen event type can open a round of a
// session chain, which is the set the consumer judges a round by. The type is
// read off the index entry, so no body is read for a fact that can open no
// round: a plan, a call, a settlement or a checkpoint never drives a round and
// never answers one.
func opensRoundType(typ string) bool {
	return typ == event.TypeExternalInput || typ == event.TypeFeedback
}

// chainHoldsAnswer reports whether one read of a chain holds an answer of it.
func chainHoldsAnswer(facts []event.Event) bool {
	for _, evt := range facts {
		if evt.Type == event.TypeAgentOutput {
			return true
		}
	}
	return false
}
