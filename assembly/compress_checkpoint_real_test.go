// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// legacyCompressSlices removes agent fields from a compression slice while
// preserving its outer keys.
//   - The slice must name an agent at least, or stripping it proves no older shape.
//   - Every other slice is returned unchanged.
func legacyCompressSlices(t *testing.T, slices []event.CheckpointSlice) []event.CheckpointSlice {
	t.Helper()
	at, carried := sliceNamed(slices, checkpointSliceCompress)
	if !carried {
		t.Fatal("the checkpoint states no compression slice, so stripping its agents proves nothing")
	}
	var wire compressSliceWire
	if err := json.Unmarshal(slices[at].Payload, &wire); err != nil {
		t.Fatalf("the compression slice states no readable payload: %v", err)
	}
	if len(wire.Sessions) == 0 {
		t.Fatal("the compression slice states no chain, so stripping its agents proves nothing")
	}
	named := false
	for _, session := range wire.Sessions {
		if session.Session == "" {
			t.Fatal("the compression slice states a chain naming no session")
		}
		if session.Agent != "" {
			named = true
		}
	}
	if !named {
		t.Fatal("the compression slice already names no agent, so it is no payload this process wrote")
	}
	for index := range wire.Sessions {
		wire.Sessions[index].Agent = ""
	}
	payload, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("render the legacy compression slice: %v", err)
	}
	if strings.Contains(string(payload), `"agent"`) {
		t.Fatalf("the legacy compression slice states an agent still: %s", payload)
	}
	for _, key := range []string{`{"sessions":[`, `"session":`, `"judgments":`} {
		if !strings.Contains(string(payload), key) {
			t.Fatalf("the legacy compression slice drops the key %s the cut has always carried: %s", key, payload)
		}
	}
	legacy := make([]event.CheckpointSlice, len(slices))
	copy(legacy, slices)
	legacy[at] = event.CheckpointSlice{Name: slices[at].Name, Payload: json.RawMessage(payload)}
	return legacy
}

// commitLegacyCompressCheckpoint files a checkpoint past the owner's last landing
// so the boot reads it as the newest cut.
func commitLegacyCompressCheckpoint(t *testing.T, ctx context.Context, run *Run, owner event.Address, offset event.CheckpointOffset, slices []event.CheckpointSlice) event.EventID {
	t.Helper()
	checkpoint, err := event.CheckpointFor(offset, slices)
	if err != nil {
		t.Fatalf("state the legacy checkpoint: %v", err)
	}
	payload, err := event.CheckpointPayloadOf(checkpoint)
	if err != nil {
		t.Fatalf("render the legacy checkpoint: %v", err)
	}
	meta := checkpoint.MetaEntries()
	meta[event.MetaKeyEventSummary] = "framework checkpoint"
	partition := memory.PartitionIDFromName(string(owner.AgentID))
	run.landing.Lock()
	key := event.EventID(event.CheckpointKey(partition, run.landedSeq[partition]+1))
	run.landing.Unlock()
	if _, err := run.commitFactChecked(ctx, event.Event{
		Key:       key,
		Type:      event.TypeCheckpoint,
		Timestamp: time.Now().UTC(),
		Owner:     owner,
		Meta:      meta,
		Message:   model.Message{Content: string(payload)},
	}); err != nil {
		t.Fatalf("file the legacy checkpoint %s: %v", key, err)
	}
	return key
}

// committedCheckpointFact reads one committed checkpoint back as the fact it is
// beside the checkpoint it states.
func committedCheckpointFact(t *testing.T, ctx context.Context, run *Run, id event.EventID) (event.Event, event.Checkpoint) {
	t.Helper()
	stored, err := run.CommittedEvent(ctx, id)
	if err != nil {
		t.Fatalf("read the checkpoint %s back: %v", id, err)
	}
	checkpoint, stated := event.CheckpointOf(stored)
	if !stated {
		t.Fatalf("the checkpoint %s states no readable checkpoint", id)
	}
	return stored, checkpoint
}

// compressChainsOf reads the chains one compression payload states beside the agent
// every entry names.
func compressChainsOf(t *testing.T, payload []byte) map[string]string {
	t.Helper()
	if len(payload) == 0 {
		t.Fatal("the compression slice states no account")
	}
	var wire compressSliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		t.Fatalf("the compression slice states no readable payload: %v", err)
	}
	chains := make(map[string]string, len(wire.Sessions))
	for _, session := range wire.Sessions {
		chains[session.Session] = session.Agent
	}
	return chains
}

// TestCompressCheckpointRestoresLegacyAgentFromCheckpointOwner pins owner attribution for an agentless session-cut payload.
//   - The restored account uses the cut owner's full address.
//   - The fixture files a session cut and no framework cut, so the index answers that cut for the chain's slot.
//   - The next snapshot writes the inherited agent.
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestCompressCheckpointRestoresLegacyAgentFromCheckpointOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	root := t.TempDir()
	storage := func() Option {
		return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
	}
	addr := event.Address{AgentID: "agent-a", SessionID: "session-compress-legacy-owner"}
	owed := event.CompressRequest{
		ID:     event.EventID("event-compress-legacy-owner-owed"),
		Reason: "material over the window no product answers yet",
		At:     time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
	}

	source := windowChainRun(t, ctx, storage())
	source.stopCheckpointFiler()
	if err := source.fileCompressRequest(ctx, addr, owed, FoldWindow{}); err != nil {
		t.Fatalf("file the owed judgment of the chain: %v", err)
	}
	if held := pendingIdentities(source.compress, addr); !held[owed.ID] {
		t.Fatalf("the source consumer owes %v, want the judgment %s it filed", held, owed.ID)
	}
	cut, filed, err := source.CheckpointSession(ctx, addr)
	if err != nil || !filed {
		t.Fatalf("file the session checkpoint of the chain = (%t, %v), want a filed fact", filed, err)
	}
	stored, stated := committedCheckpointFact(t, ctx, source, cut)
	if stored.Owner.AgentID != addr.AgentID || stored.Owner.SessionID != addr.SessionID {
		t.Fatalf("the session cut is owned by %v, want the chain %v it states", stored.Owner, addr)
	}
	if _, carried := sliceNamed(stated.Slices, checkpointSliceCompress); !carried {
		t.Fatalf("the session cut states the slices %v, want the batch the chain owes", stated.CheckpointSliceNames())
	}
	slices := legacyCompressSlices(t, stated.Slices)
	legacy := commitLegacyCompressCheckpoint(t, ctx, source, event.Address{AgentID: addr.AgentID, SessionID: addr.SessionID}, stated.Offset, slices)
	endRun(t, source)

	booted := windowChainRun(t, ctx, storage())
	booted.stopCheckpointFiler()
	if restored, cut := booted.CheckpointFiled(); restored != "" || len(cut) != 0 {
		t.Fatalf("the boot restored the framework checkpoint %s at %v, want none: the fixture files a session cut and no framework cut", restored, cut)
	}
	if ref, held, err := newestCheckpointRef(ctx, booted.tier); err != nil {
		t.Fatalf("read the newest framework checkpoint of the boot's storage: %v", err)
	} else if held {
		t.Fatalf("the boot's index answers the framework cut %s, want no framework cut beside the legacy session cut %s", ref.key, legacy)
	}
	chains, err := newestSessionCheckpoints(ctx, booted.tier)
	if err != nil {
		t.Fatalf("read the newest checkpoint of every chain the boot's storage holds: %v", err)
	}
	slot := anchorSlot{partition: memory.PartitionIDFromName(string(addr.AgentID)), session: addr.SessionID}
	answered := event.EventID("")
	for _, chain := range chains {
		if chain.slot == slot {
			answered = chain.ref.key
		}
	}
	if answered != legacy {
		t.Fatalf("the boot's index answers the session checkpoint %q for the chain slot %+v, want the legacy cut %s", answered, slot, legacy)
	}
	if held := pendingIdentities(booted.compress, addr); !held[owed.ID] {
		t.Fatalf("the boot owes %v, want the judgment %s of the chain %s/%s", held, owed.ID, addr.AgentID, addr.SessionID)
	}
	if held := pendingIdentities(booted.compress, event.Address{SessionID: addr.SessionID}); len(held) != 0 {
		t.Fatalf("the boot seated %v under the chain naming no agent, want the owner's agent beside the session", held)
	}
	payload, err := booted.compressSlice()
	if err != nil {
		t.Fatalf("state the account the boot holds: %v", err)
	}
	if agent := compressChainsOf(t, payload)[string(addr.SessionID)]; agent != string(addr.AgentID) {
		t.Fatalf("the next snapshot states the session %s under the agent %q, want the inherited %s", addr.SessionID, agent, addr.AgentID)
	}
	endRun(t, booted)
}

// TestCompressCheckpointRestoresLegacyAgentFromProjection pins projection attribution for an agentless framework-cut payload.
//   - The restored account uses the projection slice's unique session-to-agent mapping.
//   - The cut owner and smallest agent do not attribute the judgment.
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestCompressCheckpointRestoresLegacyAgentFromProjection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	root := t.TempDir()
	storage := func() Option {
		return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
	}
	other := event.Address{AgentID: "agent-a", SessionID: "session-compress-legacy-projection-other"}
	addr := event.Address{AgentID: "agent-b", SessionID: "session-compress-legacy-projection"}
	owed := event.CompressRequest{
		ID:     event.EventID("event-compress-legacy-projection-owed"),
		Reason: "material over the window no product answers yet",
		At:     time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC),
	}

	source := windowChainRun(t, ctx, storage())
	source.stopCheckpointFiler()
	commitWindowTurns(t, ctx, source, other, 4)
	commitWindowTurns(t, ctx, source, addr, 4)
	if err := source.fileCompressRequest(ctx, addr, owed, FoldWindow{}); err != nil {
		t.Fatalf("file the owed judgment of the chain: %v", err)
	}
	if held := pendingIdentities(source.compress, addr); !held[owed.ID] {
		t.Fatalf("the source consumer owes %v, want the judgment %s it filed", held, owed.ID)
	}
	cut, filed, err := source.Checkpoint(ctx)
	if err != nil || !filed {
		t.Fatalf("file the framework checkpoint = (%t, %v), want a filed fact", filed, err)
	}
	stored, stated := committedCheckpointFact(t, ctx, source, cut)
	if stored.Owner.SessionID != "" || stored.Owner.AgentID != other.AgentID {
		t.Fatalf("the framework cut is owned by %v, want the smallest agent %s beside no session", stored.Owner, other.AgentID)
	}
	projection, carried := checkpointSliceOf(t, stated, checkpointSliceProjection)
	if !carried {
		t.Fatal("the framework cut states no projection slice, so the mapping a legacy payload is attributed from is absent")
	}
	mapped := false
	for _, session := range projection.Sessions {
		if session.Session == string(addr.SessionID) && session.Agent == string(addr.AgentID) {
			mapped = true
		}
	}
	if !mapped {
		t.Fatalf("the projection slice of the cut states no entry of %v, so the mapping proves nothing", addr)
	}
	slices := legacyCompressSlices(t, stated.Slices)
	legacy := commitLegacyCompressCheckpoint(t, ctx, source, event.Address{AgentID: stored.Owner.AgentID}, stated.Offset, slices)
	endRun(t, source)

	booted := windowChainRun(t, ctx, storage())
	if restored, _ := booted.CheckpointFiled(); restored != legacy {
		t.Fatalf("the boot restored the checkpoint %s, want the legacy cut %s", restored, legacy)
	}
	if held := pendingIdentities(booted.compress, addr); !held[owed.ID] {
		t.Fatalf("the boot owes %v, want the judgment %s of the chain %s/%s", held, owed.ID, addr.AgentID, addr.SessionID)
	}
	if held := pendingIdentities(booted.compress, event.Address{AgentID: other.AgentID, SessionID: addr.SessionID}); len(held) != 0 {
		t.Fatalf("the boot seated %v under the agent %s the cut's owner answers, want the agent %s the projection names", held, other.AgentID, addr.AgentID)
	}
	if held := pendingIdentities(booted.compress, event.Address{SessionID: addr.SessionID}); len(held) != 0 {
		t.Fatalf("the boot seated %v under the chain naming no agent, want the projection's agent beside the session", held)
	}
	payload, err := booted.compressSlice()
	if err != nil {
		t.Fatalf("state the account the boot holds: %v", err)
	}
	if agent := compressChainsOf(t, payload)[string(addr.SessionID)]; agent != string(addr.AgentID) {
		t.Fatalf("the next snapshot states the session %s under the agent %q, want the inherited %s", addr.SessionID, agent, addr.AgentID)
	}
	endRun(t, booted)
}

// TestCompressCheckpointRejectsAmbiguousLegacyAgent pins refusal when an agentless payload has no unique persistent attribution.
//   - Missing, mismatched and multi-agent projection mappings refuse boot.
//   - A session cut owned by another session refuses boot.
//   - The error names the checkpoint and returns no run.
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestCompressCheckpointRejectsAmbiguousLegacyAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	session := event.SessionID("session-compress-legacy-ambiguous")
	other := event.SessionID("session-compress-legacy-ambiguous-other")
	judgment := compressSliceJudgment{
		ID:     event.EventID("event-compress-legacy-ambiguous-owed"),
		Reason: "material over the window no product answers yet",
		At:     time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC).UnixMilli(),
	}
	legacyCompress := func() event.CheckpointSlice {
		payload, err := json.Marshal(compressSliceWire{Sessions: []compressSliceSession{{
			Session:   string(session),
			Judgments: []compressSliceJudgment{judgment},
		}}})
		if err != nil {
			t.Fatalf("render the legacy compression slice: %v", err)
		}
		return event.CheckpointSlice{Name: checkpointSliceCompress, Payload: json.RawMessage(payload)}
	}
	projectionOf := func(sessions ...projectionSliceSession) event.CheckpointSlice {
		payload, err := json.Marshal(projectionSliceWire{Sessions: sessions})
		if err != nil {
			t.Fatalf("render the projection slice: %v", err)
		}
		return event.CheckpointSlice{Name: checkpointSliceProjection, Payload: json.RawMessage(payload)}
	}

	for name, fixture := range map[string]struct {
		owner  event.Address
		slices []event.CheckpointSlice
	}{
		"framework_cut_without_a_projection_slice": {
			owner:  event.Address{AgentID: "agent-a"},
			slices: []event.CheckpointSlice{legacyCompress()},
		},
		"projection_slice_states_another_session": {
			owner: event.Address{AgentID: "agent-a"},
			slices: []event.CheckpointSlice{
				legacyCompress(),
				projectionOf(projectionSliceSession{Agent: "agent-b", Session: string(other)}),
			},
		},
		"projection_slice_names_the_session_under_no_agent": {
			owner: event.Address{AgentID: "agent-a"},
			slices: []event.CheckpointSlice{
				legacyCompress(),
				projectionOf(projectionSliceSession{Session: string(session)}),
			},
		},
		"projection_slice_states_the_session_under_two_agents": {
			owner: event.Address{AgentID: "agent-a"},
			slices: []event.CheckpointSlice{
				legacyCompress(),
				projectionOf(
					projectionSliceSession{Agent: "agent-a", Session: string(session)},
					projectionSliceSession{Agent: "agent-b", Session: string(session)},
				),
			},
		},
		"projection_slice_states_the_session_under_three_agents": {
			owner: event.Address{AgentID: "agent-a"},
			slices: []event.CheckpointSlice{
				legacyCompress(),
				projectionOf(
					projectionSliceSession{Agent: "agent-a", Session: string(session)},
					projectionSliceSession{Agent: "agent-b", Session: string(session)},
					projectionSliceSession{Agent: "agent-c", Session: string(session)},
				),
			},
		},
		"session_cut_states_another_session": {
			owner:  event.Address{AgentID: "agent-a", SessionID: other},
			slices: []event.CheckpointSlice{legacyCompress()},
		},
		"old_framework_cut_leaves_an_unexecuted_judgment_on_a_shared_session": {
			owner: event.Address{AgentID: "agent-a"},
			slices: []event.CheckpointSlice{
				legacyCompress(),
				projectionOf(
					projectionSliceSession{Agent: "agent-a", Session: string(session)},
					projectionSliceSession{Agent: "agent-b", Session: string(session)},
				),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			storage := func() Option {
				return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
			}
			source := windowChainRun(t, ctx, storage())
			source.stopCheckpointFiler()
			partition := memory.PartitionIDFromName(string(fixture.owner.AgentID))
			bad := commitLegacyCompressCheckpoint(t, ctx, source, fixture.owner, event.CheckpointOffset{partition: 1}, fixture.slices)
			endRun(t, source)

			booted, err := bootWindowChain(ctx, storage())
			if err == nil {
				if booted != nil {
					booted.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
				}
				t.Fatalf("the boot started beside the legacy cut %s, want it refused by name", bad)
			}
			if !errors.Is(err, ErrCheckpointUnreadable) {
				t.Fatalf("the boot over the legacy cut %s answered %v, want %v", bad, err, ErrCheckpointUnreadable)
			}
			if !strings.Contains(err.Error(), string(bad)) {
				t.Fatalf("the refusal %q names no checkpoint fact, want the %s it refused", err, bad)
			}
		})
	}
}
