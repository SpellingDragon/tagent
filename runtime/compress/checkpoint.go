// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package compress

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// sliceWire encodes unanswered compression judgments across session chains.
type sliceWire struct {
	Sessions []sliceSession `json:"sessions"`
}

// sliceSession encodes unanswered compression judgments of one addressed session chain.
type sliceSession struct {
	Agent     string          `json:"agent,omitempty"`
	Session   string          `json:"session"`
	Judgments []sliceJudgment `json:"judgments"`
}

// sliceJudgment encodes one unanswered compression request inside a checkpoint slice.
type sliceJudgment struct {
	ID     event.EventID `json:"id"`
	Reason string        `json:"reason,omitempty"`
	At     int64         `json:"at,omitempty"`
}

// projectionAgentsWire decodes session-to-agent ownership from a projection checkpoint slice.
type projectionAgentsWire struct {
	Sessions []struct {
		Agent   string `json:"agent"`
		Session string `json:"session"`
	} `json:"sessions"`
}

// historyRef identifies one indexed compression fact during cold-boot coverage replay.
type historyRef struct {
	key       event.EventID
	partition int
}

// requiredFacts returns the judgment request keys that must remain reachable for restoration.
func (w sliceWire) requiredFacts() []event.EventID {
	var facts []event.EventID
	for _, session := range w.Sessions {
		for _, judgment := range session.Judgments {
			if judgment.ID != "" {
				facts = append(facts, judgment.ID)
			}
		}
	}
	return facts
}

// encodeJudgments converts request facts into their deterministic checkpoint wire representation.
func encodeJudgments(filed []event.CompressRequest) []sliceJudgment {
	out := make([]sliceJudgment, 0, len(filed))
	for _, req := range filed {
		out = append(out, sliceJudgment{
			ID:     req.ID,
			Reason: req.Reason,
			At:     req.At.UnixMilli(),
		})
	}
	return out
}

// MarshalSlice encodes all unanswered judgments across session chains in deterministic address order.
func MarshalSlice(owed map[event.Address][]event.CompressRequest) ([]byte, error) {
	sessions := make([]sliceSession, 0, len(owed))
	for addr, filed := range owed {
		if len(filed) == 0 {
			continue
		}
		sessions = append(sessions, sliceSession{
			Agent:     string(addr.AgentID),
			Session:   string(addr.SessionID),
			Judgments: encodeJudgments(filed),
		})
	}
	if len(sessions) == 0 {
		return nil, nil
	}
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].Agent != sessions[j].Agent {
			return sessions[i].Agent < sessions[j].Agent
		}
		return sessions[i].Session < sessions[j].Session
	})
	return json.Marshal(sliceWire{Sessions: sessions})
}

// MarshalSessionSlice encodes the unanswered judgments of one addressed session chain.
func MarshalSessionSlice(addr event.Address, filed []event.CompressRequest) ([]byte, error) {
	if addr.SessionID == "" || len(filed) == 0 {
		return nil, nil
	}
	return json.Marshal(sliceWire{
		Sessions: []sliceSession{{
			Agent:     string(addr.AgentID),
			Session:   string(addr.SessionID),
			Judgments: encodeJudgments(filed),
		}},
	})
}

// SessionMaterialFromPayload builds session checkpoint material with required fact references from an encoded slice payload.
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

// UnmarshalSlice decodes and validates unanswered compression judgments keyed by full session address.
func UnmarshalSlice(payload []byte, unreadableErr error) (map[event.Address][]event.CompressRequest, error) {
	var wire sliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return nil, err
	}
	judgments := make(map[event.Address][]event.CompressRequest, len(wire.Sessions))
	for _, session := range wire.Sessions {
		if session.Session == "" {
			return nil, fmt.Errorf("assembly: the compression slice states the judgments of no session chain")
		}
		if session.Agent == "" {
			return nil, fmt.Errorf("%w: the compression slice of session %s names no agent", unreadableErr, session.Session)
		}
		addr := event.Address{AgentID: event.AgentID(session.Agent), SessionID: event.SessionID(session.Session)}
		filed := make([]event.CompressRequest, 0, len(session.Judgments))
		for _, judgment := range session.Judgments {
			if judgment.ID == "" {
				return nil, fmt.Errorf("assembly: the compression slice states a judgment of session %s with no identity", session.Session)
			}
			req := event.CompressRequest{ID: judgment.ID, Reason: judgment.Reason}
			if judgment.At != 0 {
				req.At = time.UnixMilli(judgment.At)
			}
			filed = append(filed, req)
		}
		if len(filed) > 0 {
			judgments[addr] = filed
		}
	}
	return judgments, nil
}

// InheritSliceAgents fills missing agent ownership on compression slice entries from session owner or projection evidence.
func InheritSliceAgents(slices []event.CheckpointSlice, owner event.Address, unreadableErr error) ([]event.CheckpointSlice, error) {
	at, carried := findSlice(slices, CheckpointSliceName)
	if !carried {
		return slices, nil
	}
	var wire sliceWire
	if err := json.Unmarshal(slices[at].Payload, &wire); err != nil {
		return nil, fmt.Errorf("%w: the compression slice states no readable account: %w", unreadableErr, err)
	}
	unnamed := false
	for _, session := range wire.Sessions {
		if session.Agent == "" {
			unnamed = true
			break
		}
	}
	if !unnamed {
		return slices, nil
	}
	agents, err := projectionAgentsOf(slices, unreadableErr)
	if err != nil {
		return nil, err
	}
	for index := range wire.Sessions {
		if wire.Sessions[index].Agent != "" {
			continue
		}
		agent, err := sliceAgentOf(wire.Sessions[index].Session, owner, agents, unreadableErr)
		if err != nil {
			return nil, err
		}
		wire.Sessions[index].Agent = string(agent)
	}
	payload, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	normalized := make([]event.CheckpointSlice, len(slices))
	copy(normalized, slices)
	normalized[at] = event.CheckpointSlice{Name: slices[at].Name, Payload: json.RawMessage(payload), RequiredFacts: slices[at].RequiredFacts}
	return normalized, nil
}

// sliceAgentOf resolves the unique owning agent of one unnamed session entry in a compression slice.
func sliceAgentOf(session string, owner event.Address, projection map[string]map[event.AgentID]bool, unreadableErr error) (event.AgentID, error) {
	if session == "" {
		return "", fmt.Errorf("%w: the compression slice states the judgments of no session chain", unreadableErr)
	}
	if owner.SessionID != "" {
		if string(owner.SessionID) != session || owner.AgentID == "" {
			return "", fmt.Errorf("%w: the compression slice of session %s disagrees with the cut of session %s", unreadableErr, session, owner.SessionID)
		}
		return owner.AgentID, nil
	}
	agents := projection[session]
	if len(agents) != 1 {
		return "", fmt.Errorf("%w: the compression slice of session %s names no unique agent in the cut (%d)", unreadableErr, session, len(agents))
	}
	for agent := range agents {
		return agent, nil
	}
	return "", fmt.Errorf("%w: the compression slice of session %s names no agent", unreadableErr, session)
}

// projectionAgentsOf extracts the session-to-agent mapping from a projection slice in the same checkpoint cut.
func projectionAgentsOf(slices []event.CheckpointSlice, unreadableErr error) (map[string]map[event.AgentID]bool, error) {
	at, carried := findSlice(slices, ProjectionSliceName)
	if !carried {
		return nil, nil
	}
	var wire projectionAgentsWire
	if err := json.Unmarshal(slices[at].Payload, &wire); err != nil {
		return nil, fmt.Errorf("%w: the projection slice states no readable projection: %w", unreadableErr, err)
	}
	agents := make(map[string]map[event.AgentID]bool, len(wire.Sessions))
	for _, session := range wire.Sessions {
		if session.Session == "" || session.Agent == "" {
			continue
		}
		if agents[session.Session] == nil {
			agents[session.Session] = map[event.AgentID]bool{}
		}
		agents[session.Session][event.AgentID(session.Agent)] = true
	}
	return agents, nil
}

// findSlice returns the index of the named slice in slices.
func findSlice(slices []event.CheckpointSlice, name string) (int, bool) {
	for at, slice := range slices {
		if slice.Name == name {
			return at, true
		}
	}
	return 0, false
}

// ReadHistoryCoverage replays every committed compression fact from tier in commit order when a cut carries no compression slice.
func ReadHistoryCoverage(
	ctx context.Context,
	tier *ledger.Tier,
	reduce func(context.Context, event.Event) error,
) (int, error) {
	if tier == nil {
		return 0, nil
	}
	var refs []historyRef
	if err := tier.Segments.EachIndexNewestFirst(ctx, func(key event.EventID, partition int, _ int64, typ string, _ event.SessionID) error {
		if typ == event.TypeCheckpoint || !event.CompressionMechanism(typ) {
			return nil
		}
		refs = append(refs, historyRef{key: key, partition: partition})
		return nil
	}); err != nil {
		return 0, fmt.Errorf("tagent: walk the compression facts of the chain: %w", err)
	}
	for at := len(refs) - 1; at >= 0; at-- {
		ref := refs[at]
		stored, held, err := tier.Segments.GetEventInPartition(ctx, ref.key, ref.partition)
		if err != nil {
			return 0, err
		}
		if !held {
			return 0, fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, ref.key)
		}
		body, err := memory.DecodeEventBody(stored.Body)
		if err != nil {
			return 0, fmt.Errorf("tagent: replay the compression fact %s: %w", stored.Key, err)
		}
		if reduce != nil {
			evt := body.Event()
			evt.Key = stored.Key
			if err := reduce(ctx, evt); err != nil {
				return 0, err
			}
		}
	}
	return len(refs), nil
}

// MarshalSlice encodes all unanswered judgments held by this host into a compression slice payload.
func (h *consumerHost) MarshalSlice() ([]byte, error) {
	if h == nil {
		return nil, nil
	}
	h.mu.Lock()
	owed := make(map[event.Address][]event.CompressRequest, len(h.judgments))
	for addr, filed := range h.judgments {
		if len(filed) == 0 {
			continue
		}
		reqs := make([]event.CompressRequest, 0, len(filed))
		for _, item := range filed {
			reqs = append(reqs, item.request)
		}
		owed[addr] = reqs
	}
	h.mu.Unlock()
	return MarshalSlice(owed)
}

// MarshalSessionSlice encodes unanswered judgments held by this host for addr alone.
func (h *consumerHost) MarshalSessionSlice(addr event.Address) ([]byte, error) {
	if h == nil || addr.SessionID == "" {
		return nil, nil
	}
	h.mu.Lock()
	held := h.judgments[addr]
	var reqs []event.CompressRequest
	if len(held) > 0 {
		reqs = make([]event.CompressRequest, 0, len(held))
		for _, item := range held {
			reqs = append(reqs, item.request)
		}
	}
	h.mu.Unlock()
	return MarshalSessionSlice(addr, reqs)
}

// RestoreSlice decodes payload and seats its unanswered judgments onto this host.
func (h *consumerHost) RestoreSlice(payload []byte, unreadableErr error) error {
	if h == nil {
		return nil
	}
	decoded, err := UnmarshalSlice(payload, unreadableErr)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.judgments == nil {
		h.judgments = map[event.Address][]pendingItem{}
	}
	for addr, reqs := range decoded {
		if len(reqs) == 0 {
			continue
		}
		filed := make([]pendingItem, 0, len(reqs))
		for _, req := range reqs {
			filed = append(filed, pendingItem{request: req})
		}
		h.judgments[addr] = filed
	}
	h.rev++
	return nil
}

// Reduce folds one committed compression request or product fact into this host.
func (h *consumerHost) Reduce(_ context.Context, evt event.Event) error {
	if h == nil {
		return nil
	}
	if addr, request, judgment := JudgmentOf(evt); judgment {
		h.RecordRestored(addr, request)
		return nil
	}
	if product, stated := ProductOf(evt); stated {
		h.NoteProduct(product)
	}
	return nil
}

// RestoreCoverage replays committed compression facts from tier into this host.
func (h *consumerHost) RestoreCoverage(ctx context.Context, tier *ledger.Tier) (int, int, error) {
	read, err := ReadHistoryCoverage(ctx, tier, h.Reduce)
	if err != nil {
		return 0, 0, err
	}
	h.mu.Lock()
	owed := 0
	for _, filed := range h.judgments {
		owed += len(filed)
	}
	h.mu.Unlock()
	return read, owed, nil
}
