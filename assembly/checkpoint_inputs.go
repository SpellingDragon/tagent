// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
//
// The owed-input state slice: the input rounds the chains of this run hold with
// no answer, as the framework checkpoint carries them. The projection slice
// states the material a restart presents, not the rounds nobody drove, so a cut
// that covered an unanswered input would otherwise lose the drive it owes. The
// slice states each owed round beside the address it belongs to and the instance
// that accepted it, and a boot reads it as the rounds committed before the cut so
// an answer that landed past the cut still settles the round it answers. The
// rounds are also the material's required facts: a restore reads each one back by
// identity, and a chain that states no entry for one refuses the restore by name
// instead of losing the drive.
//
// The same file states what one chain's retention keeps (see SessionRetention):
// the read dependencies every holder states beside its material are the events
// the chain still needs, so the active log of a chain is bounded by what its
// consumers read back and never by how recently a fact landed.
package assembly

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// restoredInput is one owed input round a checkpoint stated: the chain it
// belongs to, the instance that accepted it and the identity of the fact the
// drive answers.
type restoredInput struct {
	address  event.Address
	instance event.InstanceID
	key      event.EventID
}

// inputsStateSlice is the owed input rounds of the run as the framework sees it.
type inputsStateSlice struct {
	run *Run
}

// inputsSliceWire is the payload of the owed-input slice: one entry per session
// chain, in address order.
type inputsSliceWire struct {
	Sessions []inputsSliceSession `json:"sessions"`
}

// inputsSliceSession is the owed rounds of one chain: the address they belong
// to, the instance that accepted them and the identity of each round.
type inputsSliceSession struct {
	Agent    string          `json:"agent"`
	Session  string          `json:"session"`
	Instance string          `json:"instance,omitempty"`
	Inputs   []event.EventID `json:"inputs,omitempty"`
}

// StateName reports the name the owed-input slice is keyed by.
func (s inputsStateSlice) StateName() string { return checkpointSliceInputs }

// SnapshotState states the input rounds the resident chains hold with no answer.
func (s inputsStateSlice) SnapshotState(ctx context.Context) ([]byte, error) {
	return s.run.pendingInputsSlice(ctx)
}

// SnapshotSessionState states the rounds one agent session chain holds with no
// answer beside the identities its restore reads back. A chain that owes no drive
// answers nil, so the checkpoint of a settled chain carries no input slice.
func (s inputsStateSlice) SnapshotSessionState(ctx context.Context, addr event.Address) (state.SessionMaterial, error) {
	payload, err := s.run.pendingInputsSliceOf(ctx, addr)
	if err != nil || payload == nil {
		return state.SessionMaterial{}, err
	}
	var wire inputsSliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return state.SessionMaterial{}, err
	}
	return state.SessionMaterial{Payload: payload, RequiredFacts: wire.requiredFacts()}, nil
}

// RestoreState puts the owed rounds back as rounds committed before the cut, so
// the boot judges them beside the material that landed past it.
func (s inputsStateSlice) RestoreState(ctx context.Context, payload []byte) error {
	return s.run.restoreInputsSlice(ctx, payload)
}

// pendingInputsSlice states the input rounds every resident chain holds with no
// answer, in address order.
func (r *Run) pendingInputsSlice(ctx context.Context) ([]byte, error) {
	return r.pendingInputsSliceWhere(ctx, nil)
}

// pendingInputsSliceOf states the rounds one agent session chain holds with no
// answer, or nothing beside a chain that owes no drive. The chain is named by its
// full address, so the cut of one agent states no round of another agent that
// shares the session id.
func (r *Run) pendingInputsSliceOf(ctx context.Context, addr event.Address) ([]byte, error) {
	if addr.SessionID == "" {
		return nil, nil
	}
	payload, err := r.pendingInputsSliceWhere(ctx, func(held event.Address) bool { return held == addr })
	if err != nil {
		return nil, err
	}
	var wire inputsSliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return nil, err
	}
	if len(wire.Sessions) == 0 {
		return nil, nil
	}
	return payload, nil
}

// pendingInputsSliceWhere states the rounds the chains the keep admits hold with
// no answer, or the rounds of every chain beside no keep.
func (r *Run) pendingInputsSliceWhere(ctx context.Context, keep func(event.Address) bool) ([]byte, error) {
	addresses := r.ActiveSessions("")
	sortAddresses(addresses)
	wire := inputsSliceWire{Sessions: make([]inputsSliceSession, 0, len(addresses))}
	for _, addr := range addresses {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if keep != nil && !keep(addr) {
			continue
		}
		pending := agent.PendingInputs(r.SessionFacts(addr))
		if len(pending) == 0 {
			continue
		}
		session := inputsSliceSession{Agent: string(addr.AgentID), Session: string(addr.SessionID)}
		if r.store != nil {
			session.Instance = string(r.store.InstanceOf(addr))
		}
		for _, evt := range pending {
			if evt.Key == "" {
				continue
			}
			session.Inputs = append(session.Inputs, evt.Key)
		}
		wire.Sessions = append(wire.Sessions, session)
	}
	return json.Marshal(wire)
}

// requiredFacts states the committed facts this slice's restore reads back: one
// identity per owed round, in address order. The snapshot states the list beside
// the payload and the restore derives it from the same payload through this one
// reading, so the cut declares the chain reads a restart will make.
func (w inputsSliceWire) requiredFacts() []event.EventID {
	facts := make([]event.EventID, 0, len(w.Sessions))
	for _, session := range w.Sessions {
		for _, key := range session.Inputs {
			if key == "" {
				continue
			}
			facts = append(facts, key)
		}
	}
	return facts
}

// restoreInputsSlice puts the owed rounds of one checkpoint back as the rounds
// committed before the cut they state.
//
//   - The checkpoints a boot reads state one set of rounds each, so the restore adds the rounds it states to the ones already standing; the criterion reads each round by its identity and a round two checkpoints state is one round.
//   - A round the chain states no entry for refuses the restore by name: the round is the drive a restart owes, and seating the payload beside a fact no chain answers would leave a drive that can never be judged — the input was silently lost, which is what the cut exists to prevent.
func (r *Run) restoreInputsSlice(ctx context.Context, payload []byte) error {
	var wire inputsSliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return err
	}
	restored := make([]restoredInput, 0, len(wire.Sessions))
	for _, session := range wire.Sessions {
		addr := event.Address{AgentID: event.AgentID(session.Agent), SessionID: event.SessionID(session.Session)}
		if !addr.IsComplete() {
			return fmt.Errorf("assembly: the owed-input slice names the incomplete address %v", addr)
		}
		for _, key := range session.Inputs {
			if key == "" {
				return fmt.Errorf("assembly: the owed-input slice of %v names a round with no identity", addr)
			}
			restored = append(restored, restoredInput{
				address:  addr,
				instance: event.InstanceID(session.Instance),
				key:      key,
			})
		}
	}
	for _, key := range wire.requiredFacts() {
		if _, err := r.CommittedEvent(ctx, key); err != nil {
			return fmt.Errorf("%w: the owed round %s: %w", ErrCheckpointRequiredFactUnstated, key, err)
		}
	}
	r.mu.Lock()
	seen := make(map[restoredInput]bool, len(r.restoredInputs)+len(restored))
	for _, input := range r.restoredInputs {
		seen[input] = true
	}
	for _, input := range restored {
		if seen[input] {
			continue
		}
		seen[input] = true
		r.restoredInputs = append(r.restoredInputs, input)
	}
	r.mu.Unlock()
	return nil
}

// restoredInputFacts reports the owed rounds a checkpoint restored, as the facts
// the rest criterion judges: each stands before every fact that landed past the
// cut, so an answer committed after the cut still closes the round it answers.
//
// The checkpoint states the identity of each round and the boot reads that fact
// back from the chain, so the round reaches the criterion as the driving fact it
// is — its frozen type and the metadata that decides whether it opens a range —
// instead of as a placeholder no criterion recognises. The cost is the rounds
// still owed, never the history: a round the cut covered and nothing answered is
// one read by identity.
func (r *Run) restoredInputFacts(ctx context.Context, addr event.Address) []event.Event {
	r.mu.Lock()
	keys := make([]event.EventID, 0, len(r.restoredInputs))
	for _, input := range r.restoredInputs {
		if input.address != addr || input.key == "" {
			continue
		}
		keys = append(keys, input.key)
	}
	r.mu.Unlock()
	facts := make([]event.Event, 0, len(keys))
	for _, key := range keys {
		evt, err := r.CommittedEvent(ctx, key)
		if err != nil {
			assemblyWarn("tagent: the owed round %s the checkpoint stated could not be read back: %v", key, err)
			continue
		}
		facts = append(facts, evt)
	}
	return facts
}

// SessionRetention is the effective event set of one agent session chain: the
// committed facts a restart of the chain still reads back, the checkpoint that
// states the material those facts belong to, and every fact the chain committed
// at or past that checkpoint. The set is what the active log of the chain keeps;
// an event outside it is one the chain already folded into the state the
// checkpoint states, so the chain reads it back from its history and never
// replays it from the log it keeps.
//
// Nothing here guesses. The read dependencies are the ones the holders state
// beside their material (never a payload read, never a judgment about how old a
// fact is, never an inference from an unfinished task), the checkpoint is the
// newest one the chain filed, and the facts at or past it are the increment that
// checkpoint does not cover yet. A chain the storage holds no checkpoint of keeps
// its whole log, because no state has been stated past which a fact could be
// spared; a chain whose material names no dependency keeps the checkpoint and its
// increment alone, rather than the whole history behind it.
type SessionRetention struct {
	// stated reports whether the chain holds a checkpoint to measure the set from.
	stated bool
	// kept holds the set itself: the material's read dependencies, the checkpoint
	// that states them and the facts the chain committed at or past it.
	kept map[event.EventID]bool
}

// Retains reports whether one committed fact of the chain stands in the
// effective event set. The answer is for the facts of the chain the set belongs
// to: a chain the storage holds no checkpoint of retains every fact of its log.
func (s SessionRetention) Retains(key event.EventID) bool {
	if key == "" {
		return false
	}
	if !s.stated {
		return true
	}
	return s.kept[key]
}

// SessionRetention reports the effective event set of one agent session chain,
// which is what the retention of that chain keeps in its active log. The set is
// read from the chain's own material beside the index the storage files: the
// walk states the facts the chain committed at or past its newest checkpoint —
// the increment the cut does not cover yet — and the material adds the facts its
// consumers still read back, so the set is exact on both sides and needs no
// guess about which event is old.
//
//   - The walk reads index entries newest first and stops at the chain's own cut, so it costs the increment of this chain beside the entries other chains committed since that cut, and no body of the history behind it.
//   - The index states the partition beside the session, so the two agents of one session id each answer the set of their own chain and never the other's.
//   - A storage that holds no cut of the chain answers a set that keeps everything: with no state stated past any fact, nothing can be spared, and an entry that landed without its index being readable keeps the log whole rather than moving material a reader may still need.
func (r *Run) SessionRetention(ctx context.Context, addr event.Address) (SessionRetention, error) {
	if r == nil || !addr.IsComplete() {
		return SessionRetention{}, nil
	}
	required, err := r.states.SessionRequiredFacts(ctx, addr)
	if err != nil {
		return SessionRetention{}, fmt.Errorf("tagent: read the required facts of session %s: %w", addr.SessionID, err)
	}
	r.mu.Lock()
	tier := r.tier
	r.mu.Unlock()
	if tier == nil || tier.Segments == nil {
		return SessionRetention{}, nil
	}
	partition := memory.PartitionIDFromName(string(addr.AgentID))
	kept := make(map[event.EventID]bool, len(required)+1)
	stated := false
	err = tier.Segments.EachIndexNewestFirstUntil(ctx, func(key event.EventID, at int, _ int64, typ string, session event.SessionID) (bool, error) {
		if at != partition || session != addr.SessionID {
			return true, nil
		}
		kept[key] = true
		if typ != event.TypeCheckpoint {
			return true, nil
		}
		stated = true
		return false, nil
	})
	if err != nil {
		return SessionRetention{}, fmt.Errorf("tagent: walk the index of session %s: %w", addr.SessionID, err)
	}
	if !stated {
		return SessionRetention{}, nil
	}
	for _, key := range required {
		if key != "" {
			kept[key] = true
		}
	}
	return SessionRetention{stated: true, kept: kept}, nil
}

// sortAddresses orders the addresses of the active set so a checkpoint states
// the same slices for the same state.
func sortAddresses(addresses []event.Address) {
	sort.Slice(addresses, func(i, j int) bool {
		if addresses[i].AgentID != addresses[j].AgentID {
			return addresses[i].AgentID < addresses[j].AgentID
		}
		return addresses[i].SessionID < addresses[j].SessionID
	})
}
