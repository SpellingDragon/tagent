// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
//
// The compression consumer's state slice: the judgments a chain filed that no
// product answers yet. The cut states that batch beside the projections it
// serves, so a boot executes every judgment the covered facts filed without
// reading one of those facts back, and a judgment a product answers states
// nothing: its request, its answer and the folding it caused stay on the chain,
// which is what bounds the slice by the batch still owed instead of by the
// judgments the chain ever filed.
package assembly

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

// compressStateSlice is the compression slice of one run: the account the
// consumer derives from the commits it observes, read from the consumer the run
// holds at the moment of the cut.
type compressStateSlice struct{ run *Run }

// compressSliceWire is the payload of the compression slice: the judgments of
// every chain that no product answers yet, in address order, so the same account
// renders the same bytes. A chain that owes nothing is stated nowhere, so the
// payload is the batch still owed and never the judgments the chain executed.
type compressSliceWire struct {
	Sessions []compressSliceSession `json:"sessions"`
}

// compressSliceSession is the judgments one agent session chain still owes, in
// the order they were filed: the order the consumer executes an owed batch in.
// The address is stated as the agent beside the session, because two agents may
// share one session id and owe different batches. The session stays its own field
// so the outer wire keeps the keys it has always carried; a snapshot this process
// writes states both, and the agent it leaves empty is the one a cut written
// before the field existed states (see inheritCompressSliceAgents).
type compressSliceSession struct {
	Agent     string                  `json:"agent,omitempty"`
	Session   string                  `json:"session"`
	Judgments []compressSliceJudgment `json:"judgments"`
}

// compressSliceJudgment is one owed judgment as the checkpoint states it: the
// identity the judgment is quoted by, the reason the request fact carries and the
// moment it was filed on the millisecond axis. The judgment is stated whole
// because it is still owed: a boot executes it without reading the request fact
// back. A judgment a product answers is stated nowhere, because its request and
// its answer stay on the chain and no boot owes it again. The window the judgment
// was made under is stated nowhere either: it is the declaration in effect at the
// judgment, not a fact the chain holds, so a restored judgment is skipped rather
// than executed under a declaration it never judged by.
type compressSliceJudgment struct {
	ID     event.EventID `json:"id"`
	Reason string        `json:"reason,omitempty"`
	At     int64         `json:"at,omitempty"`
}

// requiredFacts states the committed facts a restore of this payload reads back:
// the judgment fact of every judgment the account still owes, in identity order.
// A judgment is quoted by the identity its request fact is committed under, so
// the account names the chain's own fact as the dependency it reads instead of
// keeping a registry of its own. A judgment a product answers states nothing
// here: its request and its answer stand on the chain, and no restore owes it.
func (w compressSliceWire) requiredFacts() []event.EventID {
	var facts []event.EventID
	for _, session := range w.Sessions {
		for _, judgment := range session.Judgments {
			if judgment.ID == "" {
				continue
			}
			facts = append(facts, judgment.ID)
		}
	}
	return facts
}

// owedJudgments states the batch one chain still owes, in filing order, as the
// checkpoint states it. The consumer holds no other judgment, so the batch is the
// account: a judgment a product answers stands on the chain and costs the
// checkpoint nothing. The caller holds the consumer lock.
func owedJudgments(filed []pendingJudgment) []compressSliceJudgment {
	out := make([]compressSliceJudgment, 0, len(filed))
	for _, judgment := range filed {
		out = append(out, compressSliceJudgment{
			ID:     judgment.request.ID,
			Reason: judgment.request.Reason,
			At:     judgment.request.At.UnixMilli(),
		})
	}
	return out
}

// StateName reports the name the compression slice is keyed by.
func (s compressStateSlice) StateName() string { return checkpointSliceCompress }

// SnapshotState states the judgments and the answers the consumer of this run
// holds.
func (s compressStateSlice) SnapshotState(context.Context) ([]byte, error) {
	return s.run.compressSlice()
}

// SnapshotSessionState states the judgments one agent session chain filed beside
// the identities a product answers among them. A chain that filed no judgment
// answers nil: the account of a chain is the batch it owes a fold for, and a chain
// that owes none states nothing.
//
// The batch is stated whole, so a boot executes an owed judgment without reading
// its material back, and the slice declares the judgment fact of every owed
// judgment as its required fact: that fact is the request the chain holds and the
// identity the account is rebuilt from, so the chain keeps it in its active log
// instead of leaving it to a history the healthy recovery never reads. A judgment
// a product answers stands on the chain instead of in this account, and declares
// nothing.
func (s compressStateSlice) SnapshotSessionState(_ context.Context, addr event.Address) (state.SessionMaterial, error) {
	payload, err := s.run.compressSliceOf(addr)
	if err != nil || payload == nil {
		return state.SessionMaterial{}, err
	}
	var wire compressSliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return state.SessionMaterial{}, err
	}
	return state.SessionMaterial{Payload: payload, RequiredFacts: wire.requiredFacts()}, nil
}

// RestoreState puts the stated judgments and answers back into the consumer of
// this run.
func (s compressStateSlice) RestoreState(_ context.Context, payload []byte) error {
	return s.run.restoreCompressSlice(payload)
}

// compressSlice states the batch the compression consumer of this run still
// owes: the judgments of every session chain no product answers yet, in filing
// order. The read is the consumer's own derived state — it flushes nothing and
// commits nothing, because the facts that account derives from are already on the
// chain. A judgment a product answers is stated nowhere, because its request and
// its answer stay on the chain: the checkpoint costs the batch the consumer still
// owes beside nothing per judgment it already executed.
func (r *Run) compressSlice() ([]byte, error) {
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	consumer.mu.Lock()
	defer consumer.mu.Unlock()
	sessions := make([]compressSliceSession, 0, len(consumer.judgments))
	for addr, filed := range consumer.judgments {
		sessions = append(sessions, compressSliceSession{
			Agent:     string(addr.AgentID),
			Session:   string(addr.SessionID),
			Judgments: owedJudgments(filed),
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
	return json.Marshal(compressSliceWire{Sessions: sessions})
}

// restoreCompressSlice puts the owed judgments the checkpoint states back into
// the consumer of this run. The facts the boot replays afterwards land on this
// account and never beside it: a request recorded twice is one judgment, and a
// product the replay reads notes the judgment it answers, so a judgment the
// checkpoint leaves owed is the execution the chain still owes.
//
// The restore merges: a checkpoint states the batch of the chains it covers, and a
// boot reads the framework's checkpoint beside the checkpoint of every chain, so each
// restore states the chain it carries and leaves the chains beside it standing.
//   - A judgment a product answered before the cut is restored by no checkpoint: the chain states its request and its answer, and no boot owes it again, so the restore seats the batch still owed and never the answers the chain already holds.
//   - A chain the slice states beside no judgment is seated nowhere, so the account holds only the chains that owe a fold and the snapshot of it states them alone.
//   - A session entry naming no agent is refused here rather than seated under a guessed one: the agent is inherited from the persistent evidence of the cut before this restore runs (see inheritCompressSliceAgents), so an entry still naming none is a payload no cut answered for.
func (r *Run) restoreCompressSlice(payload []byte) error {
	var wire compressSliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return err
	}
	judgments := make(map[event.Address][]pendingJudgment, len(wire.Sessions))
	for _, session := range wire.Sessions {
		if session.Session == "" {
			return fmt.Errorf("assembly: the compression slice states the judgments of no session chain")
		}
		if session.Agent == "" {
			return fmt.Errorf("%w: the compression slice of session %s names no agent", ErrCheckpointUnreadable, session.Session)
		}
		addr := event.Address{AgentID: event.AgentID(session.Agent), SessionID: event.SessionID(session.Session)}
		filed := make([]pendingJudgment, 0, len(session.Judgments))
		for _, judgment := range session.Judgments {
			if judgment.ID == "" {
				return fmt.Errorf("assembly: the compression slice states a judgment of session %s with no identity", session.Session)
			}
			request := event.CompressRequest{ID: judgment.ID, Reason: judgment.Reason}
			if judgment.At != 0 {
				request.At = time.UnixMilli(judgment.At)
			}
			filed = append(filed, pendingJudgment{request: request})
		}
		judgments[addr] = filed
	}
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	consumer.mu.Lock()
	defer consumer.mu.Unlock()
	if consumer.judgments == nil {
		consumer.judgments = map[event.Address][]pendingJudgment{}
	}
	for addr, filed := range judgments {
		if len(filed) == 0 {
			continue
		}
		consumer.judgments[addr] = filed
	}
	return nil
}

// compressSliceOf states the batch one agent session chain still owes: the
// judgments it filed that no product answers yet, in filing order. A judgment a
// product answers states nothing, because the request it was filed as and the
// answer it drew stay on the chain. A chain that owes no judgment states nothing,
// so the session checkpoint of a chain the fold already executed carries no
// compression account at all.
func (r *Run) compressSliceOf(addr event.Address) ([]byte, error) {
	if addr.SessionID == "" {
		return nil, nil
	}
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	consumer.mu.Lock()
	defer consumer.mu.Unlock()
	filed, held := consumer.judgments[addr]
	if !held {
		return nil, nil
	}
	return json.Marshal(compressSliceWire{
		Sessions: []compressSliceSession{{
			Agent:     string(addr.AgentID),
			Session:   string(addr.SessionID),
			Judgments: owedJudgments(filed),
		}},
	})
}

// inheritCompressSliceAgents fills missing agents before state restore. Session
// cuts use their owner; framework cuts use the projection slice's unique
// session→agent mapping, and the evidence must name the entry's session.
//
// Zero, multiple or mismatched candidates refuse boot by name rather than seat a
// judgment under another agent's chain.
func inheritCompressSliceAgents(slices []event.CheckpointSlice, owner event.Address) ([]event.CheckpointSlice, error) {
	at, carried := sliceNamed(slices, checkpointSliceCompress)
	if !carried {
		return slices, nil
	}
	var wire compressSliceWire
	if err := json.Unmarshal(slices[at].Payload, &wire); err != nil {
		return nil, fmt.Errorf("%w: the compression slice states no readable account: %w", ErrCheckpointUnreadable, err)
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
	agents, err := projectionAgentsOf(slices)
	if err != nil {
		return nil, err
	}
	for index := range wire.Sessions {
		if wire.Sessions[index].Agent != "" {
			continue
		}
		agent, err := compressSliceAgentOf(wire.Sessions[index].Session, owner, agents)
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

// compressSliceAgentOf answers the agent one unnamed compression entry belongs to:
// the cut's own owner on a session cut, and the unique agent the projection slice
// of the same cut maps that session to on a framework cut.
func compressSliceAgentOf(session string, owner event.Address, projection map[string]map[event.AgentID]bool) (event.AgentID, error) {
	if session == "" {
		return "", fmt.Errorf("%w: the compression slice states the judgments of no session chain", ErrCheckpointUnreadable)
	}
	if owner.SessionID != "" {
		if string(owner.SessionID) != session || owner.AgentID == "" {
			return "", fmt.Errorf("%w: the compression slice of session %s disagrees with the cut of session %s", ErrCheckpointUnreadable, session, owner.SessionID)
		}
		return owner.AgentID, nil
	}
	agents := projection[session]
	if len(agents) != 1 {
		return "", fmt.Errorf("%w: the compression slice of session %s names no unique agent in the cut (%d)", ErrCheckpointUnreadable, session, len(agents))
	}
	for agent := range agents {
		return agent, nil
	}
	return "", fmt.Errorf("%w: the compression slice of session %s names no agent", ErrCheckpointUnreadable, session)
}

// projectionAgentsOf reads the session→agent mapping the projection slice of one
// cut states, so an unnamed compression entry of a framework cut is attributed
// from the addresses that cut itself presents.
func projectionAgentsOf(slices []event.CheckpointSlice) (map[string]map[event.AgentID]bool, error) {
	at, carried := sliceNamed(slices, checkpointSliceProjection)
	if !carried {
		return nil, nil
	}
	var wire projectionSliceWire
	if err := json.Unmarshal(slices[at].Payload, &wire); err != nil {
		return nil, fmt.Errorf("%w: the projection slice states no readable projection: %w", ErrCheckpointUnreadable, err)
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

// sliceNamed reports the position of one named slice in a cut, and whether the cut
// states it at all.
func sliceNamed(slices []event.CheckpointSlice, name string) (int, bool) {
	for at, slice := range slices {
		if slice.Name == name {
			return at, true
		}
	}
	return 0, false
}

// RestoreCoverage reads the compression facts the restored cut does not state, so
// the account of a boot whose checkpoint carries no compression slice is the
// account the chain states instead of an empty one.
//
//   - The cut names this consumer's own slice, so no other consumer's coverage bounds this read and no payload of another consumer is read here.
//   - A cut that states the slice leaves the read unowed: the slice was taken at the quiet point the projection's survivors were, so every judgment and answer at or below the boundary the rebuild replays from is one the account already carries, and the rebuild folds the facts past it.
//   - The facts are folded in the commit order the tier records, so a judgment is read before the answer that follows it and an answered judgment is struck by its own product rather than staying owed.
//   - The read folds into the account and files no fact: the rebuild reads the material the projection presents on its own path, and a fact this read reached states the account once because the fold is idempotent by the identity the fact carries.
func (s compressStateSlice) RestoreCoverage(ctx context.Context, tier *ledger.Tier) error {
	if tier == nil {
		return nil
	}
	if cut := s.run.checkpointCut(s.StateName()); cut != nil {
		return nil
	}
	r := s.run
	read, owed, err := r.readCompressionHistory(ctx, tier)
	if err != nil {
		return err
	}
	assemblyInfo("tagent: boot restored the compression account from the chain it states facts=%d owed=%d", read, owed)
	return nil
}

// readCompressionHistory folds every compression fact of the tier into the account
// in commit order and answers the facts it read beside the judgments still owed,
// for a boot whose restored cut states no compression slice.
func (r *Run) readCompressionHistory(ctx context.Context, tier *ledger.Tier) (int, int, error) {
	var refs []anchorRef
	if err := tier.Segments.EachIndexNewestFirst(ctx, func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) error {
		if typ == event.TypeCheckpoint || !event.CompressionMechanism(typ) {
			return nil
		}
		refs = append(refs, anchorRef{key: key, partition: partition, seq: seq, typ: typ, session: session})
		return nil
	}); err != nil {
		return 0, 0, fmt.Errorf("tagent: walk the compression facts of the chain: %w", err)
	}
	for at := len(refs) - 1; at >= 0; at-- {
		if err := r.foldCompressionFact(ctx, tier, refs[at]); err != nil {
			return 0, 0, err
		}
	}
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	if consumer == nil {
		return len(refs), 0, nil
	}
	consumer.mu.Lock()
	owed := 0
	for _, filed := range consumer.judgments {
		owed += len(filed)
	}
	consumer.mu.Unlock()
	return len(refs), owed, nil
}

// foldCompressionFact reads one compression fact by the identity the index named
// and folds it into the account alone: the projection rebuild reads the material it
// presents through the seam, and a fact the account states here reaches no state of
// another consumer.
func (r *Run) foldCompressionFact(ctx context.Context, tier *ledger.Tier, ref anchorRef) error {
	stored, held, err := tier.Segments.GetEventInPartition(ctx, ref.key, ref.partition)
	if err != nil {
		return err
	}
	if !held {
		return fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, ref.key)
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return fmt.Errorf("tagent: replay the compression fact %s: %w", stored.Key, err)
	}
	evt := body.Event()
	evt.Key = stored.Key
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	if consumer == nil {
		return nil
	}
	return consumer.Reduce(ctx, evt)
}
