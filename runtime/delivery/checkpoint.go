// 契约: docs/FACT-VOCABULARY.md#families
package delivery

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// sliceWire encodes the delivery checkpoint slice payload.
type sliceWire struct {
	HeldSeq  uint64       `json:"held_seq"`
	Attempts []sliceRetry `json:"attempts,omitempty"`
	Owed     []sliceOwed  `json:"owed,omitempty"`
}

// sliceOwed encodes one unsettled or declared delivery obligation inside a checkpoint slice.
type sliceOwed struct {
	Identity string    `json:"identity"`
	Content  string    `json:"content,omitempty"`
	Lineage  string    `json:"lineage,omitempty"`
	Agent    string    `json:"agent,omitempty"`
	Session  string    `json:"session,omitempty"`
	HeldAt   time.Time `json:"held_at"`
	State    string    `json:"state,omitempty"`
}

// sliceRetry encodes one queued retry attempt inside a checkpoint slice.
type sliceRetry struct {
	Identity string `json:"identity"`
	Content  string `json:"content,omitempty"`
	Lineage  string `json:"lineage,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Session  string `json:"session,omitempty"`
	Attempt  int    `json:"attempt,omitempty"`
}

// requiredFacts collects settlement fact keys that must remain reachable for unsettled slice entries.
func (w sliceWire) requiredFacts() []event.EventID {
	facts := make([]event.EventID, 0, len(w.Owed))
	for _, owed := range w.Owed {
		if owed.Identity == "" || !StateUnsettled(owed.State) {
			continue
		}
		facts = append(facts, SettlementKey(owed.Identity, owed.State))
	}
	return facts
}

// OwnedBy reports whether target belongs to the session (and optional agent) filter addr.
func OwnedBy(target, addr event.Address) bool {
	if target.SessionID != addr.SessionID {
		return false
	}
	return target.AgentID == "" || target.AgentID == addr.AgentID
}

// MarshalSlicePayload serializes held/declared obligations and pending retry attempts optionally filtered by addr.
func MarshalSlicePayload(
	heldSeq uint64,
	addr event.Address,
	sessions []event.SessionID,
	collectSession func(event.SessionID, func(id, state string, d plugin.Delivery, heldAt time.Time)),
	collectRetries func(func(id string, d plugin.Delivery, attempt int)),
) ([]byte, error) {
	wire := sliceWire{
		HeldSeq:  heldSeq,
		Attempts: []sliceRetry{},
		Owed:     make([]sliceOwed, 0),
	}
	orderedSessions := append([]event.SessionID(nil), sessions...)
	sort.Slice(orderedSessions, func(i, j int) bool { return orderedSessions[i] < orderedSessions[j] })
	if collectSession != nil {
		for _, session := range orderedSessions {
			type item struct {
				id     string
				state  string
				d      plugin.Delivery
				heldAt time.Time
			}
			byID := map[string]item{}
			collectSession(session, func(id, state string, d plugin.Delivery, heldAt time.Time) {
				if id == "" {
					return
				}
				if _, exists := byID[id]; !exists {
					byID[id] = item{id: id, state: state, d: d, heldAt: heldAt}
				}
			})
			ids := make([]string, 0, len(byID))
			for id := range byID {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				entry := byID[id]
				if addr.SessionID != "" && !OwnedBy(entry.d.Target, addr) {
					continue
				}
				wire.Owed = append(wire.Owed, sliceOwed{
					Identity: entry.id,
					Content:  entry.d.Content,
					Lineage:  entry.d.Lineage,
					Agent:    string(entry.d.Target.AgentID),
					Session:  string(entry.d.Target.SessionID),
					HeldAt:   entry.heldAt,
					State:    entry.state,
				})
			}
		}
	}
	if collectRetries != nil {
		type rItem struct {
			id      string
			d       plugin.Delivery
			attempt int
		}
		byID := map[string]rItem{}
		collectRetries(func(id string, d plugin.Delivery, attempt int) {
			if id != "" {
				byID[id] = rItem{id: id, d: d, attempt: attempt}
			}
		})
		ids := make([]string, 0, len(byID))
		for id := range byID {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			entry := byID[id]
			if addr.SessionID != "" && !OwnedBy(entry.d.Target, addr) {
				continue
			}
			wire.Attempts = append(wire.Attempts, sliceRetry{
				Identity: entry.id,
				Content:  entry.d.Content,
				Lineage:  entry.d.Lineage,
				Agent:    string(entry.d.Target.AgentID),
				Session:  string(entry.d.Target.SessionID),
				Attempt:  entry.attempt,
			})
		}
	}
	return json.Marshal(wire)
}

// FilterSessionPayload returns nil when payload encodes zero owed entries for a session checkpoint.
func FilterSessionPayload(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	var wire sliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return nil, err
	}
	if len(wire.Owed) == 0 {
		return nil, nil
	}
	return payload, nil
}

// SessionMaterialFromPayload wraps a non-empty session delivery slice payload with its required settlement fact keys.
func SessionMaterialFromPayload(payload []byte) (state.SessionMaterial, error) {
	if payload == nil {
		return state.SessionMaterial{}, nil
	}
	var wire sliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return state.SessionMaterial{}, err
	}
	return state.SessionMaterial{Payload: payload, RequiredFacts: wire.requiredFacts()}, nil
}

// UnmarshalSlicePayload decodes a delivery slice payload and applies sequence, owed obligations, and retry attempts.
func UnmarshalSlicePayload(
	payload []byte,
	applySeq func(uint64),
	applyOwed func(id, state string, d plugin.Delivery, heldAt time.Time),
	applyRetry func(id string, d plugin.Delivery, attempt int),
) error {
	var wire sliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return err
	}
	if applySeq != nil && wire.HeldSeq > 0 {
		applySeq(wire.HeldSeq)
	}
	if applyOwed != nil {
		for _, owed := range wire.Owed {
			if owed.Identity == "" {
				continue
			}
			applyOwed(owed.Identity, owed.State, plugin.Delivery{
				Content: owed.Content,
				Lineage: owed.Lineage,
				Target: event.Address{
					AgentID:   event.AgentID(owed.Agent),
					SessionID: event.SessionID(owed.Session),
				},
			}, owed.HeldAt)
		}
	}
	if applyRetry != nil {
		for _, retry := range wire.Attempts {
			if retry.Identity == "" {
				continue
			}
			applyRetry(retry.Identity, plugin.Delivery{
				Content: retry.Content,
				Lineage: retry.Lineage,
				Target: event.Address{
					AgentID:   event.AgentID(retry.Agent),
					SessionID: event.SessionID(retry.Session),
				},
			}, retry.Attempt)
		}
	}
	return nil
}
