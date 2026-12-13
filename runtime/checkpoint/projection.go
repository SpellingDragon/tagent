// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// wireSurvivorEntry encodes one survivor entry inside the projection checkpoint slice.
type wireSurvivorEntry struct {
	Key     event.EventID
	Type    string
	Summary string
	Content string `json:",omitempty"`
	Time    int64
}

// projectionWire encodes session projection survivors and optional cold-boot range watermarks.
type projectionWire struct {
	Sessions        []projectionSession `json:"sessions"`
	RangeWatermarks map[string][2]int64 `json:"range_watermarks,omitempty"`
}

// projectionSession encodes one addressed session chain's survivor list and token window.
type projectionSession struct {
	Agent     string              `json:"agent"`
	Session   string              `json:"session"`
	MaxTokens int                 `json:"max_tokens"`
	Entries   []wireSurvivorEntry `json:"entries"`
}

// requiredFacts returns survivor event keys that rely on chain storage rather than carried fold text.
func (w projectionWire) requiredFacts() []event.EventID {
	var facts []event.EventID
	for _, session := range w.Sessions {
		for _, entry := range session.Entries {
			if entry.Key == "" || entry.Content != "" {
				continue
			}
			facts = append(facts, entry.Key)
		}
	}
	return facts
}

// MarshalProjectionPayload serializes projection survivors across addresses and attaches range watermarks when requested.
func MarshalProjectionPayload(
	tier *ledger.Tier,
	includeWatermarks bool,
	addresses []event.Address,
	sessionOf func(event.Address) (int, []replay.ProjectionEntry, bool),
) ([]byte, error) {
	ordered := append([]event.Address(nil), addresses...)
	SortAddresses(ordered)
	wire := projectionWire{Sessions: make([]projectionSession, 0, len(ordered))}
	for _, addr := range ordered {
		if sessionOf == nil {
			continue
		}
		maxTokens, entries, ok := sessionOf(addr)
		if !ok {
			continue
		}
		encoded := make([]wireSurvivorEntry, 0, len(entries))
		for _, entry := range entries {
			encoded = append(encoded, wireSurvivorEntry{
				Key:     entry.Key,
				Type:    entry.Type,
				Summary: entry.Summary,
				Content: entry.Content,
				Time:    entry.Time.UnixMilli(),
			})
		}
		wire.Sessions = append(wire.Sessions, projectionSession{
			Agent:     string(addr.AgentID),
			Session:   string(addr.SessionID),
			MaxTokens: maxTokens,
			Entries:   encoded,
		})
	}
	if includeWatermarks && tier != nil {
		marks, err := ledger.StatSessionWatermarks(tier)
		if err != nil {
			return nil, err
		}
		if marks != nil {
			wire.RangeWatermarks = marks
		}
	}
	return json.Marshal(wire)
}

// FilterProjectionSessionPayload returns nil when payload carries zero projection sessions.
func FilterProjectionSessionPayload(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	var wire projectionWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return nil, err
	}
	if len(wire.Sessions) == 0 {
		return nil, nil
	}
	return payload, nil
}

// ProjectionSessionMaterial wraps a non-empty projection slice payload with its required chain survivor keys.
func ProjectionSessionMaterial(payload []byte) (state.SessionMaterial, error) {
	if payload == nil {
		return state.SessionMaterial{}, nil
	}
	var wire projectionWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return state.SessionMaterial{}, err
	}
	return state.SessionMaterial{Payload: payload, RequiredFacts: wire.requiredFacts()}, nil
}

// UnmarshalProjectionPayload decodes and validates a projection slice payload, yielding each complete session entry.
func UnmarshalProjectionPayload(
	payload []byte,
	yield func(addr event.Address, maxTokens int, entries []replay.ProjectionEntry),
) error {
	var wire projectionWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return err
	}
	for _, session := range wire.Sessions {
		addr := event.Address{AgentID: event.AgentID(session.Agent), SessionID: event.SessionID(session.Session)}
		if !addr.IsComplete() {
			return fmt.Errorf("assembly: the projection slice names the incomplete address %v", addr)
		}
		entries := make([]replay.ProjectionEntry, 0, len(session.Entries))
		for _, item := range session.Entries {
			entries = append(entries, replay.ProjectionEntry{
				Key:     item.Key,
				Type:    item.Type,
				Summary: item.Summary,
				Content: item.Content,
				Time:    time.UnixMilli(item.Time),
			})
		}
		if yield != nil {
			yield(addr, session.MaxTokens, entries)
		}
	}
	return nil
}

// SurvivorPositions resolves stored sequence positions and the highest sequence across survivor keys.
func SurvivorPositions(
	ctx context.Context,
	keys []event.EventID,
	fetch func(context.Context, event.EventID) (ledger.StoredEvent, bool, error),
) (map[event.EventID]int64, int64, error) {
	positions := make(map[event.EventID]int64, len(keys))
	newest := int64(0)
	for _, key := range keys {
		if fetch == nil {
			continue
		}
		stored, held, err := fetch(ctx, key)
		if err != nil {
			return nil, 0, err
		}
		if !held {
			continue
		}
		positions[key] = stored.Seq
		if stored.Seq > newest {
			newest = stored.Seq
		}
	}
	return positions, newest, nil
}

// HydrateSurvivorEntries appends restored survivor entries to projection from decoded chain facts or carried fold text.
func HydrateSurvivorEntries(
	ctx context.Context,
	projection *replay.ReplayProjection,
	survivors []replay.ProjectionEntry,
	folded map[event.EventID]event.Event,
	mapEntry func(event.Event) (replay.ProjectionEntry, bool),
) error {
	if projection == nil {
		return nil
	}
	for _, survivor := range survivors {
		if evt, held := folded[survivor.Key]; held && mapEntry != nil {
			if entry, ok := mapEntry(evt); ok {
				projection.Append(ctx, entry)
				continue
			}
		}
		if survivor.Content == "" {
			return fmt.Errorf("%w: %s", ErrSurvivorUnstated, survivor.Key)
		}
		projection.Append(ctx, survivor)
	}
	return nil
}
