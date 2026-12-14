// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// inputsWire encodes pending round input keys across active session chains.
type inputsWire struct {
	Sessions []inputsSession `json:"sessions"`
}

// inputsSession encodes pending input event keys and instance identity of one session chain.
type inputsSession struct {
	Agent    string          `json:"agent"`
	Session  string          `json:"session"`
	Instance string          `json:"instance,omitempty"`
	Inputs   []event.EventID `json:"inputs,omitempty"`
}

// requiredFacts collects every pending input event key that must remain readable on restore.
func (w inputsWire) requiredFacts() []event.EventID {
	facts := make([]event.EventID, 0, len(w.Sessions))
	for _, session := range w.Sessions {
		for _, key := range session.Inputs {
			if key != "" {
				facts = append(facts, key)
			}
		}
	}
	return facts
}

// SortAddresses orders addresses lexicographically by AgentID then SessionID.
func SortAddresses(addresses []event.Address) {
	sort.Slice(addresses, func(i, j int) bool {
		if addresses[i].AgentID != addresses[j].AgentID {
			return addresses[i].AgentID < addresses[j].AgentID
		}
		return addresses[i].SessionID < addresses[j].SessionID
	})
}

// MarshalInputsPayload serializes pending round inputs across non-skipped session addresses.
func MarshalInputsPayload(
	ctx context.Context,
	addresses []event.Address,
	skip func(event.Address) bool,
	instanceOf func(event.Address) event.InstanceID,
	factsOf func(event.Address) []event.Event,
) ([]byte, error) {
	ordered := append([]event.Address(nil), addresses...)
	SortAddresses(ordered)
	wire := inputsWire{Sessions: make([]inputsSession, 0, len(ordered))}
	for _, addr := range ordered {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if skip != nil && skip(addr) {
			continue
		}
		if factsOf == nil {
			continue
		}
		pending := agent.PendingInputs(factsOf(addr))
		if len(pending) == 0 {
			continue
		}
		session := inputsSession{Agent: string(addr.AgentID), Session: string(addr.SessionID)}
		if instanceOf != nil {
			session.Instance = string(instanceOf(addr))
		}
		for _, evt := range pending {
			if evt.Key != "" {
				session.Inputs = append(session.Inputs, evt.Key)
			}
		}
		wire.Sessions = append(wire.Sessions, session)
	}
	return json.Marshal(wire)
}

// FilterInputsSessionPayload returns nil when payload encodes zero pending input sessions.
func FilterInputsSessionPayload(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	var wire inputsWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return nil, err
	}
	if len(wire.Sessions) == 0 {
		return nil, nil
	}
	return payload, nil
}

// InputsSessionMaterial wraps a non-empty pending inputs slice payload with its required input fact keys.
func InputsSessionMaterial(payload []byte) (state.SessionMaterial, error) {
	if payload == nil {
		return state.SessionMaterial{}, nil
	}
	var wire inputsWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return state.SessionMaterial{}, err
	}
	return state.SessionMaterial{Payload: payload, RequiredFacts: wire.requiredFacts()}, nil
}

// UnmarshalInputsPayload decodes and verifies pending round inputs against durable storage.
func UnmarshalInputsPayload(
	ctx context.Context,
	payload []byte,
	verifyFact func(context.Context, event.EventID) error,
	yield func(addr event.Address, instance event.InstanceID, key event.EventID),
) error {
	var wire inputsWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return err
	}
	type entry struct {
		addr     event.Address
		instance event.InstanceID
		key      event.EventID
	}
	restored := make([]entry, 0, len(wire.Sessions))
	for _, session := range wire.Sessions {
		addr := event.Address{AgentID: event.AgentID(session.Agent), SessionID: event.SessionID(session.Session)}
		if !addr.IsComplete() {
			return fmt.Errorf("assembly: the owed-input slice names the incomplete address %v", addr)
		}
		for _, key := range session.Inputs {
			if key == "" {
				return fmt.Errorf("assembly: the owed-input slice of %v names a round with no identity", addr)
			}
			restored = append(restored, entry{addr: addr, instance: event.InstanceID(session.Instance), key: key})
		}
	}
	if verifyFact != nil {
		for _, key := range wire.requiredFacts() {
			if err := verifyFact(ctx, key); err != nil {
				return fmt.Errorf("%w: the owed round %s: %w", ErrRequiredFactUnstated, key, err)
			}
		}
	}
	if yield != nil {
		for _, item := range restored {
			yield(item.addr, item.instance, item.key)
		}
	}
	return nil
}

// SessionRetention describes the hot-log fact retention set bounded by a session's newest checkpoint cut.
type SessionRetention struct {
	stated bool
	kept   map[event.EventID]bool
}

// Retains reports whether key must remain in the hot session log.
func (s SessionRetention) Retains(key event.EventID) bool {
	if key == "" {
		return false
	}
	if !s.stated {
		return true
	}
	return s.kept[key]
}

// ComputeSessionRetention builds the retention set of addr from its newest session checkpoint cut and required facts.
func ComputeSessionRetention(
	ctx context.Context,
	tier *ledger.Tier,
	addr event.Address,
	required []event.EventID,
) (SessionRetention, error) {
	if !addr.IsComplete() || tier == nil || tier.Segments == nil {
		return SessionRetention{}, nil
	}
	partition := memory.PartitionIDFromName(string(addr.AgentID))
	kept := make(map[event.EventID]bool, len(required)+1)
	stated := false
	err := tier.Segments.EachIndexNewestFirstUntil(ctx, func(key event.EventID, at int, _ int64, typ string, session event.SessionID) (bool, error) {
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

// AddRestoredInputs decodes an inputs slice payload, verifies referenced events, and merges unique records.
func (c *Consumer) AddRestoredInputs(ctx context.Context, payload []byte, verify func(context.Context, event.EventID) error) error {
	var batch []inputRecord
	err := UnmarshalInputsPayload(ctx, payload, verify, func(addr event.Address, instance event.InstanceID, key event.EventID) {
		batch = append(batch, inputRecord{address: addr, instance: instance, key: key})
	})
	if err != nil || c == nil {
		return err
	}
	c.stateMu.Lock()
	seen := make(map[inputRecord]bool, len(c.restoredInputs)+len(batch))
	for _, in := range c.restoredInputs {
		seen[in] = true
	}
	for _, in := range batch {
		if !seen[in] {
			seen[in] = true
			c.restoredInputs = append(c.restoredInputs, in)
		}
	}
	c.stateMu.Unlock()
	return nil
}

// RestoredInputKeys returns recorded input event keys restored for addr.
func (c *Consumer) RestoredInputKeys(addr event.Address) []event.EventID {
	if c == nil {
		return nil
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	var keys []event.EventID
	for _, in := range c.restoredInputs {
		if in.address == addr && in.key != "" {
			keys = append(keys, in.key)
		}
	}
	return keys
}
