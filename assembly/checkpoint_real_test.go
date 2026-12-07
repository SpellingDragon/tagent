// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package assembly

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// recoveryChainRun assembles one process over the storage it is handed under a
// window no chain of these checks reaches, so the fixture states the material and
// the cuts a recovery reads and a fold never stands between them.
func recoveryChainRun(t *testing.T, ctx context.Context, opts ...Option) *Run {
	t.Helper()
	provider := &snapshotTestModel{answer: func(*model.Request) *model.Response {
		return &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: factWindowAnswer}}}, Done: true}
	}}
	options := append([]Option{
		WithGovernance(snapshotTestGovernance{}),
		WithStorage(ledger.StorageConfig{Type: ledger.StorageMemory}),
	}, opts...)
	run, err := Assemble(ctx, &config.Declaration{
		Entry:  "agent-a",
		Agents: []config.AgentSpec{{ID: "agent-a", Model: "model-a", ContextWindow: 4096}, {ID: "agent-b", Model: "model-a", ContextWindow: 4096}},
	}, map[event.AgentID]NativeAgent{"agent-a": {Model: provider}, "agent-b": {Model: provider}}, options...)
	if err != nil {
		t.Fatalf("assemble the run over the storage: %v", err)
	}
	return run
}

// filedCheckpoints answers every checkpoint fact the storage of one run holds,
// newest commit first: the fact states the cut and the slices, and its owner
// states the chain it was filed under.
func filedCheckpoints(t *testing.T, ctx context.Context, run *Run) []event.Event {
	t.Helper()
	var keys []event.EventID
	if err := run.tier.Segments.EachIndexNewestFirst(ctx, func(key event.EventID, _ int, _ int64, typ string, _ event.SessionID) error {
		if typ == event.TypeCheckpoint {
			keys = append(keys, key)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk the index for the filed checkpoints: %v", err)
	}
	out := make([]event.Event, 0, len(keys))
	for _, key := range keys {
		stored, err := run.CommittedEvent(ctx, key)
		if err != nil {
			t.Fatalf("read the checkpoint %s back: %v", key, err)
		}
		out = append(out, stored)
	}
	return out
}

// frameworkCheckpointsOf answers the cuts filed under the run itself, which are
// the ones a boot reads as the account of every chain. A session cut names its
// chain in the owner and is answered never here.
func frameworkCheckpointsOf(checkpoints []event.Event) []event.Event {
	var out []event.Event
	for _, checkpoint := range checkpoints {
		if checkpoint.Owner.SessionID == "" {
			out = append(out, checkpoint)
		}
	}
	return out
}

// awaitSessionCut waits for the filer to file a cut of the named chain whose
// watermark covers the sequence it is given, and answers that fact.
func awaitSessionCut(t *testing.T, ctx context.Context, run *Run, addr event.Address, partition int, covered int64) event.Event {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		for _, filed := range filedCheckpoints(t, ctx, run) {
			if filed.Owner != addr {
				continue
			}
			checkpoint, stated := event.CheckpointOf(filed)
			if stated && checkpoint.Offset[partition] >= covered {
				return filed
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the filer filed no cut of %v covering seq %d of partition %d after 20s", addr, covered, partition)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// lastSeqOfPartition answers the newest sequence slot one partition landed at.
func lastSeqOfPartition(t *testing.T, ctx context.Context, run *Run, partition int) int64 {
	t.Helper()
	seq := int64(0)
	if err := run.tier.Segments.EachIndexNewestFirst(ctx, func(_ event.EventID, part int, at int64, _ string, _ event.SessionID) error {
		if part == partition && at > seq {
			seq = at
		}
		return nil
	}); err != nil {
		t.Fatalf("walk the index of partition %d: %v", partition, err)
	}
	return seq
}

// replayEntryKeysOfAddress answers the mapped sequence one agent session chain
// presents, in display order. The read is scoped by the full address, so two
// agents sharing one session id answer their own sequence.
func replayEntryKeysOfAddress(t *testing.T, run *Run, addr event.Address) []event.EventID {
	t.Helper()
	run.mu.Lock()
	held, carried := run.replays[addr]
	run.mu.Unlock()
	if !carried {
		t.Fatalf("the run presents no mapped sequence for %v", addr)
	}
	entries := held.projection.Entries()
	keys := make([]event.EventID, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.Key)
	}
	return keys
}

// assertSessionCutStatesOnly requires one session cut to state the slices of the
// chain it was filed under and none of the material the check names beside it.
func assertSessionCutStatesOnly(t *testing.T, ctx context.Context, run *Run, key event.EventID, addr event.Address, owed event.EventID, judgment event.EventID) {
	t.Helper()
	checkpoint := checkpointOfIdentity(t, ctx, run, key)
	if got := checkpoint.CheckpointSliceNames(); slices.Contains(got, checkpointSliceTasks) || slices.Contains(got, state.StateSliceMailbox) {
		t.Fatalf("the session cut states the slices %v, want the chain's own state and no account of the run", got)
	}

	projection, carried := checkpointSliceOf(t, checkpoint, checkpointSliceProjection)
	if !carried || len(projection.Sessions) != 1 {
		t.Fatalf("the projection slice states %+v, want the one chain the cut was filed under", projection.Sessions)
	}
	if projection.Sessions[0].Agent != string(addr.AgentID) || projection.Sessions[0].Session != string(addr.SessionID) {
		t.Fatalf("the projection slice states the chain %s/%s, want %v", projection.Sessions[0].Agent, projection.Sessions[0].Session, addr)
	}

	inputs, carried := checkpointSliceOfInputs(t, checkpoint)
	if !carried || len(inputs.Sessions) != 1 {
		t.Fatalf("the owed-input slice states %+v, want the one chain the cut was filed under", inputs.Sessions)
	}
	if inputs.Sessions[0].Agent != string(addr.AgentID) || !slices.Equal(inputs.Sessions[0].Inputs, []event.EventID{owed}) {
		t.Fatalf("the owed-input slice states %+v, want the agent %s beside the round %s", inputs.Sessions[0], addr.AgentID, owed)
	}

	compress, carried := checkpointSliceOfCompress(t, checkpoint)
	if !carried || len(compress.Sessions) != 1 {
		t.Fatalf("the compression slice states %+v, want the one chain the cut was filed under", compress.Sessions)
	}
	if compress.Sessions[0].Agent != string(addr.AgentID) || compress.Sessions[0].Session != string(addr.SessionID) {
		t.Fatalf("the compression slice states the chain %s/%s, want %v", compress.Sessions[0].Agent, compress.Sessions[0].Session, addr)
	}
	if len(compress.Sessions[0].Judgments) != 1 || compress.Sessions[0].Judgments[0].ID != judgment {
		t.Fatalf("the compression slice owes %+v, want the judgment %s the chain filed", compress.Sessions[0].Judgments, judgment)
	}
}

// checkpointSliceOfInputs decodes the owed-input slice of one checkpoint.
func checkpointSliceOfInputs(t *testing.T, checkpoint event.Checkpoint) (inputsSliceWire, bool) {
	t.Helper()
	for _, slice := range checkpoint.Slices {
		if slice.Name != checkpointSliceInputs {
			continue
		}
		var wire inputsSliceWire
		if err := json.Unmarshal([]byte(slice.Payload), &wire); err != nil {
			t.Fatalf("the owed-input slice states no readable payload: %v", err)
		}
		return wire, true
	}
	return inputsSliceWire{}, false
}

// checkpointSliceOfCompress decodes the compression slice of one checkpoint.
func checkpointSliceOfCompress(t *testing.T, checkpoint event.Checkpoint) (compressSliceWire, bool) {
	t.Helper()
	for _, slice := range checkpoint.Slices {
		if slice.Name != checkpointSliceCompress {
			continue
		}
		var wire compressSliceWire
		if err := json.Unmarshal([]byte(slice.Payload), &wire); err != nil {
			t.Fatalf("the compression slice states no readable payload: %v", err)
		}
		return wire, true
	}
	return compressSliceWire{}, false
}

// TestCheckpointFilerFilesOnlyOnRequest pins what the filer of one run may file on its own.
//   - a chain that only appends requests no cut: no checkpoint of either kind reaches the storage
//   - a chain that asks for a cut files exactly one fact, and that fact is the session cut of the complete address
//   - the cut is filed under the address's own agent partition and states that chain's projection alone
//   - negative: the run-level cut lands under an owner naming no session, so a cut of the run beside the one request is answered here
//   - consumer: the real filer goroutine behind requestSessionCheckpoint, CheckpointSession and the index the cut lands in
//
// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
func TestCheckpointFilerFilesOnlyOnRequest(t *testing.T) {
	ctx := context.Background()
	run := recoveryChainRun(t, ctx)
	addr := event.Address{AgentID: "agent-a", SessionID: "session-filer-on-request"}
	commitWindowTurns(t, ctx, run, addr, 2)
	if products := countFoldProducts(t, ctx, run); products != 0 {
		t.Fatalf("the fixture minted %d fold product(s), want a chain that only appends so the commit requests no cut", products)
	}
	settled := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(settled) {
		if filed := filedCheckpoints(t, ctx, run); len(filed) != 0 {
			t.Fatalf("the chain filed %d checkpoint(s) beside no request, want none: a commit is no moment a cut is owed", len(filed))
		}
		time.Sleep(5 * time.Millisecond)
	}

	run.requestSessionCheckpoint(addr)
	partition := memory.PartitionIDFromName(string(addr.AgentID))
	cut := awaitSessionCut(t, ctx, run, addr, partition, lastSeqOfPartition(t, ctx, run, partition))
	filed := filedCheckpoints(t, ctx, run)
	if len(filed) != 1 {
		t.Fatalf("the request filed %d checkpoint(s), want the one session cut of %v", len(filed), addr)
	}
	if framework := frameworkCheckpointsOf(filed); len(framework) != 0 {
		t.Fatalf("the request filed %d run-level cut(s), want none: the filer files the cut a chain asked for", len(framework))
	}
	if cut.Owner != addr {
		t.Fatalf("the cut is owned by %v, want the complete address %v that asked for it", cut.Owner, addr)
	}
	if landedPartition, _ := seqOfFact(t, run, cut.Key); landedPartition != partition {
		t.Fatalf("the cut landed in partition %d, want the agent partition %d", landedPartition, partition)
	}
	checkpoint, stated := event.CheckpointOf(cut)
	if !stated {
		t.Fatalf("the fact %s states no readable checkpoint", cut.Key)
	}
	projection, carried := checkpointSliceOf(t, checkpoint, checkpointSliceProjection)
	if !carried || len(projection.Sessions) != 1 || projection.Sessions[0].Agent != string(addr.AgentID) {
		t.Fatalf("the cut states the projection %+v, want the one chain %v", projection.Sessions, addr)
	}
	endRun(t, run)
}

// TestFoldProductFilesOnlyTheSessionCut pins the cut a fold asks for.
//   - a chain that only appends files no cut of the run while its window holds the material
//   - the product a fold lands asks for a cut of that chain, and the cut covers the product's own position
//   - the cut that answers the fold is a session cut, so no run-level cut is filed beside it
//   - negative: a run-level cut names no session in its owner, so one filed beside the product's cut is answered here
//   - consumer: the commit that files the product, the request it makes and the filer that takes the cut
//
// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
func TestFoldProductFilesOnlyTheSessionCut(t *testing.T) {
	ctx := context.Background()
	run := windowChainRun(t, ctx)
	addr := event.Address{AgentID: "agent-a", SessionID: "session-fold-cut"}
	turn := 0
	for {
		if countFoldProducts(t, ctx, run) > 0 {
			break
		}
		if turn >= 12 {
			t.Fatal("the fixture folded nothing, so the cut a product asks for proves nothing")
		}
		if framework := frameworkCheckpointsOf(filedCheckpoints(t, ctx, run)); len(framework) != 0 {
			t.Fatalf("the chain filed %d run-level cut(s) beside no fold product, want none while it only appends", len(framework))
		}
		turn++
		commitWindowTurn(t, ctx, run, addr, turn)
	}
	product := newestFoldProductKey(t, ctx, run)
	if product == "" {
		t.Fatal("the fixture folded no product, so the cut it asks for proves nothing")
	}
	partition, productSeq := seqOfFact(t, run, product)
	cut := awaitSessionCut(t, ctx, run, addr, partition, productSeq)
	if cut.Owner != addr {
		t.Fatalf("the cut the product asked for is owned by %v, want the complete address %v", cut.Owner, addr)
	}
	if framework := frameworkCheckpointsOf(filedCheckpoints(t, ctx, run)); len(framework) != 0 {
		t.Fatalf("the fold filed %d run-level cut(s), want the session cut of %v alone: a product states one chain", len(framework), addr)
	}
	checkpoint, stated := event.CheckpointOf(cut)
	if !stated || checkpoint.Offset[partition] < productSeq {
		t.Fatalf("the cut states the offset %v, want the product's position %d of partition %d covered",
			checkpoint.Offset, productSeq, partition)
	}
	endRun(t, run)
}

// TestFrameworkCheckpointDoesNotUseSessionCut pins the ownership the framework lookup reads by.
//   - a store whose only checkpoint is a session cut answers no framework cut, so the lookup refuses the cut of one chain as the account of the run
//   - that boot states no global offset, so the index walk of the run is never bounded by a cut of one chain
//   - a store holding an older framework cut beside a newer session cut answers the framework cut, whose offset is the one the boot restores
//   - the chain's own WAL answers the session cut as its newest checkpoint
//   - the run-level walk answers both cuts: the framework cut of the run beside the chain's own cut past it
//   - negative: a lookup taking a chain's newest cut as the run's account answers the session cut (the fixture states one newer than the framework's)
//   - consumer: the boot's own restoreNewestCheckpoint and the cut it hands the index walk
//
// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
func TestFrameworkCheckpointDoesNotUseSessionCut(t *testing.T) {
	ctx := context.Background()

	t.Run("a_session_cut_is_no_framework_cut", func(t *testing.T) {
		root := t.TempDir()
		storage := func() Option {
			return WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
		}
		addr := event.Address{AgentID: "agent-a", SessionID: "session-framework-lookup"}
		source := recoveryChainRun(t, ctx, storage())
		source.stopCheckpointFiler()
		commitSessionTurns(t, ctx, source, addr, "framework-lookup", 1)
		sessionCut, filed, err := source.CheckpointSession(ctx, addr)
		if err != nil || !filed || sessionCut == "" {
			t.Fatalf("file the session cut = (%q, %t, %v), want a filed fact", sessionCut, filed, err)
		}
		endRun(t, source)

		tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
		if err != nil {
			t.Fatalf("open the root the session cut was filed in: %v", err)
		}
		defer tier.Close()
		newest := ""
		if err := tier.Segments.EachIndexNewestFirstUntil(ctx, func(key event.EventID, _ int, _ int64, typ string, _ event.SessionID) (bool, error) {
			if typ == event.TypeCheckpoint {
				newest = string(key)
				return false, nil
			}
			return true, nil
		}); err != nil {
			t.Fatalf("read the newest checkpoint of the root: %v", err)
		}
		if newest != string(sessionCut) {
			t.Fatalf("the newest checkpoint of the root is %q, want the session cut %q the fixture filed", newest, sessionCut)
		}

		boot := recoveryChainRun(t, ctx)
		boot.stopCheckpointFiler()
		_, framework, stated, err := newestCuts(ctx, tier)
		if err != nil {
			t.Fatalf("read the newest cuts of the root: %v", err)
		}
		offset, held, err := boot.restoreNewestCheckpoint(ctx, tier, framework, stated, false)
		if err != nil {
			t.Fatalf("restore the framework cut of the root: %v", err)
		}
		if held || len(offset) != 0 {
			t.Fatalf("the framework lookup answered the cut %v (held %t), want no framework cut beside a store holding a session cut alone", offset, held)
		}
		if filed, cut := boot.CheckpointFiled(); filed != "" || len(cut) != 0 {
			t.Fatalf("the boot states the framework cut (%q, %v), want none: a session cut states one chain", filed, cut)
		}
		if cut := boot.checkpointCut(checkpointSliceProjection); cut != nil {
			t.Fatalf("the boot bounds the index walk at %v, want no bound: no framework cut states the account of the run", cut)
		}
		endRun(t, boot)
	})

	t.Run("an_older_framework_cut_is_restored", func(t *testing.T) {
		root := t.TempDir()
		storage := func() Option {
			return WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
		}
		addr := event.Address{AgentID: "agent-a", SessionID: "session-framework-older"}
		source := recoveryChainRun(t, ctx, storage())
		source.stopCheckpointFiler()
		commitSessionTurns(t, ctx, source, addr, "framework-older", 1)
		frameworkCut, filed, err := source.Checkpoint(ctx)
		if err != nil || !filed || frameworkCut == "" {
			t.Fatalf("file the framework cut = (%q, %t, %v), want a filed fact", frameworkCut, filed, err)
		}
		_, frameworkOffset := source.CheckpointFiled()
		commitWindowFact(t, ctx, source, addr, windowEvent(addr, "framework-older-past", "inv-framework-older", "the material past the framework cut", event.TypeExternalInput))
		sessionCut, filed, err := source.CheckpointSession(ctx, addr)
		if err != nil || !filed || sessionCut == "" || sessionCut == frameworkCut {
			t.Fatalf("file the session cut past the framework's = (%q, %t, %v) beside %q, want a fact of its own", sessionCut, filed, err, frameworkCut)
		}
		endRun(t, source)

		tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
		if err != nil {
			t.Fatalf("open the root both cuts were filed in: %v", err)
		}
		defer tier.Close()
		newest := ""
		if err := tier.Segments.EachIndexNewestFirstUntil(ctx, func(key event.EventID, _ int, _ int64, typ string, session event.SessionID) (bool, error) {
			if typ == event.TypeCheckpoint && session == addr.SessionID {
				newest = string(key)
				return false, nil
			}
			return true, nil
		}); err != nil {
			t.Fatalf("read the newest checkpoint of the chain %s: %v", addr.SessionID, err)
		}
		if newest != string(sessionCut) {
			t.Fatalf("the newest checkpoint of the chain %s is %q, want the session cut %q that supersedes the framework's", addr.SessionID, newest, sessionCut)
		}

		boot := recoveryChainRun(t, ctx)
		boot.stopCheckpointFiler()
		chains, framework, stated, err := newestCuts(ctx, tier)
		if err != nil {
			t.Fatalf("read the newest cuts of the root: %v", err)
		}
		if framework.key != frameworkCut {
			t.Fatalf("the run-level walk answers the cut %q, want the framework cut %q the fixture filed: a session cut states one chain", framework.key, frameworkCut)
		}
		own := slices.IndexFunc(chains, func(chain sessionCheckpointRef) bool { return chain.ref.key == sessionCut })
		if own < 0 {
			t.Fatalf("the chain-level walk answers %v, want the chain's own cut %q the fixture filed past the framework's", chains, sessionCut)
		}
		offset, held, err := boot.restoreNewestCheckpoint(ctx, tier, framework, stated, false)
		if err != nil || !held {
			t.Fatalf("restore the framework cut of the root = (held %t, %v), want the older framework cut read beside the newer session cut", held, err)
		}
		if !reflect.DeepEqual(map[int]int64(offset), map[int]int64(frameworkOffset)) {
			t.Fatalf("the restore answers the cut %v, want the framework cut %v the fixture filed", offset, frameworkOffset)
		}
		if filed, _ := boot.CheckpointFiled(); filed != frameworkCut {
			t.Fatalf("the boot restored %q, want the framework cut %q", filed, frameworkCut)
		}
		endRun(t, boot)
	})
}

// TestTwoSessionsRecoverAcrossSessionCheckpoint pins that one chain's cut never stands for another chain.
//   - fixture: two chains commit over one durable root, only the kept one files a session cut, and the chain beside it commits again past that cut
//   - positive: the boot restores the kept chain from its own cut, so the round the cut states comes back by identity
//   - positive: the chain beside it is replayed whole, so the material it committed past the kept cut is presented
//   - negative: a boot bounding the index walk at the kept cut drops the material the other chain committed past it
//   - negative: the store holds no run-level cut, so the bound above cannot be the framework's own (fixture guard)
//   - consumer: the real boot entry (Assemble → restoreCheckpointState → restoreSessionCheckpoints → seedAnchoredReplay)
//
// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
func TestTwoSessionsRecoverAcrossSessionCheckpoint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	root := t.TempDir()
	storage := func() Option {
		return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
	}
	kept := event.Address{AgentID: "agent-a", SessionID: "session-two-kept"}
	beside := event.Address{AgentID: "agent-b", SessionID: "session-two-beside"}
	const owed = event.EventID("two-kept-owed")

	source := recoveryChainRun(t, ctx, storage())
	source.stopCheckpointFiler()
	commitSessionTurns(t, ctx, source, kept, "two-kept", 2)
	commitWindowFact(t, ctx, source, kept, windowEvent(kept, string(owed), "inv-two-kept", "the round nobody drove", event.TypeExternalInput))
	commitSessionTurns(t, ctx, source, beside, "two-beside", 2)
	if _, filed, err := source.CheckpointSession(ctx, kept); err != nil || !filed {
		t.Fatalf("file the session cut of the kept chain = (%t, %v), want a filed fact", filed, err)
	}
	commitSessionTurns(t, ctx, source, beside, "two-beside-late", 2)
	if framework := frameworkCheckpointsOf(filedCheckpoints(t, ctx, source)); len(framework) != 0 {
		t.Fatalf("the source filed %d run-level cut(s), want none: the fixture bounds the walk at no framework cut", len(framework))
	}
	wantKept := replayEntryKeysOfAddress(t, source, kept)
	wantBeside := replayEntryKeysOfAddress(t, source, beside)
	if !slices.Contains(wantBeside, event.EventID("two-beside-late-1-3")) {
		t.Fatalf("the chain beside committed %v, want the material the fixture lands past the kept cut", wantBeside)
	}
	endRun(t, source)

	booted := recoveryChainRun(t, ctx, storage())
	booted.stopCheckpointFiler()
	if filed, cut := booted.CheckpointFiled(); filed != "" || len(cut) != 0 {
		t.Fatalf("the boot restored the framework cut (%q, %v), want none: the fixture filed no run-level cut", filed, cut)
	}
	restored := booted.restoredInputFacts(ctx, kept)
	if len(restored) != 1 || restored[0].Key != owed {
		t.Fatalf("the kept chain restored %d owed round(s), want the round %s its own cut states", len(restored), owed)
	}
	if besideRestored := booted.restoredInputFacts(ctx, beside); len(besideRestored) != 0 {
		t.Fatalf("the chain beside restored %d owed round(s), want none: it filed no cut of its own", len(besideRestored))
	}
	if got := replayEntryKeysOfAddress(t, booted, kept); !slices.Equal(got, wantKept) {
		t.Fatalf("the boot presents %v for the chain its cut states, want %v", got, wantKept)
	}
	if got := replayEntryKeysOfAddress(t, booted, beside); !slices.Equal(got, wantBeside) {
		t.Fatalf("the boot presents %v for the chain beside, want the whole chain %v: the cut of the other chain bounds no material of this one", got, wantBeside)
	}
	endRun(t, booted)
}

// TestSessionRecoveryKeepsUncheckpointedSibling covers a session entirely older than another session's cut.
//   - a chain that filed no cut states its unanswered input in its own WAL, and no checkpoint slice states it
//   - the read is the derivation the consumer uses (restoredInputFacts + SessionFacts → PendingInputs, see runUnsettled.Unanswered)
//   - the assertion is therefore that the owed drive is recoverable, not that an internal table happened to record it
func TestSessionRecoveryKeepsUncheckpointedSibling(t *testing.T) {
	for _, agentID := range []event.AgentID{"agent-a", "agent-b"} {
		func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()
			root := t.TempDir()
			storage := func() Option {
				return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
			}
			kept := event.Address{AgentID: "agent-a", SessionID: "session-newer-cut"}
			beside := event.Address{AgentID: agentID, SessionID: "session-older-without-cut"}
			const owed = event.EventID("older-session-owed")
			source := recoveryChainRun(t, ctx, storage())
			t.Cleanup(func() { endRun(t, source) })
			source.stopCheckpointFiler()
			commitSessionTurns(t, ctx, source, beside, "older-session", 2)
			commitWindowFact(t, ctx, source, beside, windowEvent(beside, string(owed), "inv-older-owed", "the older session still needs an answer", event.TypeExternalInput))
			commitSessionTurns(t, ctx, source, kept, "newer-session", 2)
			cut, filed, err := source.CheckpointSession(ctx, kept)
			if err != nil || !filed {
				t.Fatalf("file the newer session cut = (%t, %v)", filed, err)
			}
			if cuts := filedCheckpoints(t, ctx, source); len(cuts) != 1 || cuts[0].Key != cut || cuts[0].Owner != kept {
				t.Fatalf("the fixture holds cuts %v, want only the newer session cut %s", cuts, cut)
			}
			wantKept := replayEntryKeysOfAddress(t, source, kept)
			wantBeside := replayEntryKeysOfAddress(t, source, beside)
			endRun(t, source)

			booted := recoveryChainRun(t, ctx, storage())
			t.Cleanup(func() { endRun(t, booted) })
			booted.stopCheckpointFiler()
			if key, offset := booted.CheckpointFiled(); key != "" || len(offset) != 0 {
				t.Fatalf("the boot states a framework cut %s at %v, want none", key, offset)
			}
			if _, err := booted.CommittedEvent(ctx, owed); err != nil {
				t.Fatalf("read the older session's durable input: %v", err)
			}
			if !slices.Contains(booted.ActiveSessions(""), beside) {
				t.Errorf("the boot lost the uncheckpointed session %v behind another session's cut", beside)
			}
			if got := replayEntryKeysOfAddress(t, booted, beside); !slices.Equal(got, wantBeside) {
				t.Fatalf("the uncheckpointed session recovered %v, want its complete projection %v", got, wantBeside)
			}
			if got := replayEntryKeysOfAddress(t, booted, kept); !slices.Equal(got, wantKept) {
				t.Fatalf("the checkpointed session recovered %v, want %v", got, wantKept)
			}
			recovered := booted.restoredInputFacts(ctx, beside)
			recovered = append(recovered, booted.SessionFacts(beside)...)
			if inputs := agent.PendingInputs(recovered); len(inputs) != 1 || inputs[0].Key != owed {
				t.Fatalf("the older session recovered the owed rounds %v, want %s", inputs, owed)
			}
			commitSessionTurns(t, ctx, booted, beside, "older-session-after-restart", 1)
			continued := replayEntryKeysOfAddress(t, booted, beside)
			endRun(t, booted)

			reopened := recoveryChainRun(t, ctx, storage())
			t.Cleanup(func() { endRun(t, reopened) })
			reopened.stopCheckpointFiler()
			if got := replayEntryKeysOfAddress(t, reopened, beside); !slices.Equal(got, continued) {
				t.Fatalf("the next boot recovered %v, want the continued session %v", got, continued)
			}
		}(t)
	}
}

// TestSessionRecoveryDoesNotNeedFrameworkCheckpoint restores one chain without treating another chain's cut as global.
//   - a session cut constrains the (agent, session) chain it belongs to and no other
//   - a neighbour chain of the same partition that filed no cut is therefore not bounded by this one
//   - the cut is resolved per chain, so this is stronger than one global watermark standing at nil
func TestSessionRecoveryDoesNotNeedFrameworkCheckpoint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	root := t.TempDir()
	storage := func() Option { return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root}) }
	addr := event.Address{AgentID: "agent-a", SessionID: "session-own-cut"}
	source := recoveryChainRun(t, ctx, storage())
	t.Cleanup(func() { endRun(t, source) })
	source.stopCheckpointFiler()
	commitSessionTurns(t, ctx, source, addr, "own-cut", 2)
	if _, filed, err := source.CheckpointSession(ctx, addr); err != nil || !filed {
		t.Fatalf("file the session cut = (%t, %v)", filed, err)
	}
	endRun(t, source)

	booted := recoveryChainRun(t, ctx, storage())
	t.Cleanup(func() { endRun(t, booted) })
	booted.stopCheckpointFiler()
	if key, offset := booted.CheckpointFiled(); key != "" || len(offset) != 0 {
		t.Fatalf("the boot adopted the framework cut %s at %v, want none", key, offset)
	}
	chains, _, _, err := newestCuts(ctx, booted.tier)
	if err != nil {
		t.Fatal(err)
	}
	if err := booted.restoreSessionCheckpoints(ctx, booted.tier, chains); err != nil {
		t.Fatal(err)
	}
	if cut := booted.checkpointCut(checkpointSliceProjection); cut != nil {
		t.Fatalf("the boot bounds the index walk at %v, want no framework bound: a session cut states one chain", cut)
	}
	framework := booted.checkpointCut(checkpointSliceProjection)
	partition := memory.PartitionIDFromName(string(addr.AgentID))
	booted.mu.Lock()
	own := booted.sessionCuts[anchorSlot{partition: partition, session: addr.SessionID}]
	booted.mu.Unlock()
	if len(own) == 0 || own[partition] == 0 {
		t.Fatalf("the boot restored the chain's own cut %v, want the offset its checkpoint states for partition %d", own, partition)
	}
	if booted.pastReplayCut(anchorRef{partition: partition, seq: own[partition], session: addr.SessionID}, framework) {
		t.Fatalf("the chain's own cut %v leaves its entry at that position owed, want the chain to replay only its tail", own)
	}
	if !booted.pastReplayCut(anchorRef{partition: partition, seq: own[partition], session: "session-beside-own-cut"}, framework) {
		t.Fatalf("a chain beside the cut %v answers no whole WAL, want the cut of one chain to bound no other", own)
	}
}

// sessionWALBodies reads the active WAL files under one root, so a check states
// what the sessions still hold beside what left for the history.
func sessionWALBodies(t *testing.T, root string) map[string][]byte {
	t.Helper()
	bodies := map[string][]byte{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || entry.Name() != "journal.log" {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		bodies[path] = body
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return bodies
}

// sessionWALsHolding counts the active WAL files under one root that state one event key.
func sessionWALsHolding(t *testing.T, root string, key event.EventID) int {
	t.Helper()
	held := 0
	for _, body := range sessionWALBodies(t, root) {
		if bytes.Contains(body, []byte(key)) {
			held++
		}
	}
	return held
}

// TestSessionWALConsumersRemainConnected drives the real commit, fold, checkpoint and reopen path.
//   - the chain folds, so its first original leg leaves the presentation while a later input stays unanswered
//   - across two checkpoints of the session, the owed input stays in the active WAL and the folded leg leaves every active WAL for the history
//   - a later process reads the folded leg back by identity and recovers the projection and the owed input of the session
func TestSessionWALConsumersRemainConnected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	root := t.TempDir()
	storage := func() Option { return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root}) }
	addr := event.Address{AgentID: "agent-a", SessionID: "session-folded-required"}
	base := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	const owed event.EventID = "unfinished-input"
	folded := event.EventID(timeStampKey(base, addr, 0, 0))
	source := windowChainRun(t, ctx, storage())
	t.Cleanup(func() { endRun(t, source) })
	source.stopCheckpointFiler()
	commitWindowTurns(t, ctx, source, addr, 12)
	if count := countFoldProducts(t, ctx, source); count == 0 {
		t.Fatal("the fixture folded nothing, so no original leg left the presentation")
	}
	commitWindowFact(t, ctx, source, addr, windowEvent(addr, string(owed), "inv-unfinished", "the work still owed", event.TypeExternalInput))
	if keys := replayEntryKeysOfAddress(t, source, addr); slices.Contains(keys, folded) {
		t.Fatalf("the folded leg %s is still a presented entry, so the fixture states no event a consumer stopped reading: %v", folded, keys)
	}
	want := replayEntryKeysOfAddress(t, source, addr)
	for round := 0; round < 2; round++ {
		if _, filed, err := source.CheckpointSession(ctx, addr); err != nil || !filed {
			t.Fatalf("file the session checkpoint %d = (%t, %v)", round, filed, err)
		}
	}
	endRun(t, source)

	booted := windowChainRun(t, ctx, storage())
	t.Cleanup(func() { endRun(t, booted) })
	booted.stopCheckpointFiler()
	if got := sessionWALsHolding(t, root, owed); got != 1 {
		t.Fatalf("the owed input %s stands in %d active WAL file(s), want the one of its session: a fact a consumer still reads left the active WAL", owed, got)
	}
	if got := sessionWALsHolding(t, root, folded); got != 0 {
		t.Fatalf("the folded leg %s still stands in %d active WAL file(s), want the history alone", folded, got)
	}
	if _, err := booted.CommittedEvent(ctx, folded); err != nil {
		t.Fatalf("the folded leg %s no longer reads back from the history: %v", folded, err)
	}
	if got := replayEntryKeysOfAddress(t, booted, addr); !slices.Equal(got, want) {
		t.Fatalf("the real consumer recovered %v, want the presentation %v", got, want)
	}
	inputs := booted.restoredInputFacts(ctx, addr)
	if len(inputs) != 1 || inputs[0].Key != owed {
		t.Fatalf("the real consumer lost the unfinished input: %v", inputs)
	}
}

// TestSiblingSessionsOfOneAgentFileDistinctCheckpoints requires two sessions of one agent to file a checkpoint each while the partition watermark stands still.
//   - each checkpoint is its own fact under its own content identity
//   - a later process reads both back, each stating the session it was filed under
func TestSiblingSessionsOfOneAgentFileDistinctCheckpoints(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	root := t.TempDir()
	storage := func() Option { return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root}) }
	a := event.Address{AgentID: "agent-a", SessionID: "session-sibling-a"}
	b := event.Address{AgentID: "agent-a", SessionID: "session-sibling-b"}
	if memory.PartitionIDFromName(string(a.AgentID)) != memory.PartitionIDFromName(string(b.AgentID)) {
		t.Fatal("the two sessions of one agent fold into different partitions, so one watermark never stands between their checkpoints")
	}
	source := recoveryChainRun(t, ctx, storage())
	t.Cleanup(func() { endRun(t, source) })
	source.stopCheckpointFiler()
	commitSessionTurns(t, ctx, source, a, "sibling-a", 2)
	commitSessionTurns(t, ctx, source, b, "sibling-b", 2)
	filed := map[event.Address]event.EventID{}
	for _, addr := range []event.Address{a, b} {
		key, cut, err := source.CheckpointSession(ctx, addr)
		if err != nil || !cut {
			t.Fatalf("file the checkpoint of %s beside its sibling = (%q, %t, %v), want its own filed fact", addr.SessionID, key, cut, err)
		}
		filed[addr] = key
	}
	if filed[a] == filed[b] {
		t.Fatalf("the two sessions filed one checkpoint identity %s, want one fact each", filed[a])
	}
	endRun(t, source)

	reopened := recoveryChainRun(t, ctx, storage())
	t.Cleanup(func() { endRun(t, reopened) })
	for addr, key := range filed {
		stored, err := reopened.CommittedEvent(ctx, key)
		if err != nil {
			t.Fatalf("read the checkpoint %s of %s back: %v", key, addr.SessionID, err)
		}
		if stored.Owner != addr {
			t.Fatalf("the checkpoint %s states the owner %v, want the session it was filed under %v", key, stored.Owner, addr)
		}
	}
}

// TestFrameworkWritesStayOutOfSessionWALs requires a framework fact to land in the framework range alone.
//   - the configuration chain commits through the fact log of the run's tier
//   - no session WAL holds a framework fact, and the framework write leaves every session WAL as it was
//   - a later process loads the chain from its own range
func TestFrameworkWritesStayOutOfSessionWALs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	root := t.TempDir()
	storage := func() Option { return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root}) }
	run := recoveryChainRun(t, ctx, storage())
	t.Cleanup(func() { endRun(t, run) })
	run.stopCheckpointFiler()
	commitSessionTurns(t, ctx, run, event.Address{AgentID: "agent-a", SessionID: "session-beside-config"}, "beside-config", 1)
	chain := &configChain{}
	chain.attach(ledger.TierFactLog(run.tier))
	before := sessionWALBodies(t, root)
	if len(before) == 0 {
		t.Fatal("the root holds no session WAL beside the framework write")
	}
	if fact, err := chain.append(ctx, configFact{Kind: configDeclarationKind}); err != nil || fact.Seq == 0 {
		t.Fatalf("commit the framework fact = (%+v, %v), want a numbered fact of the chain", fact, err)
	}
	after := sessionWALBodies(t, root)
	for path, body := range after {
		if bytes.Contains(body, []byte(configChainPrefix)) {
			t.Fatalf("%s holds a framework fact beside session events, want the framework range alone", path)
		}
	}
	for path, body := range before {
		other, held := after[path]
		if !held || sha256.Sum256(body) != sha256.Sum256(other) {
			t.Fatalf("the framework write changed the session WAL %s (held=%t)", path, held)
		}
	}
	endRun(t, run)

	reopened := recoveryChainRun(t, ctx, storage())
	t.Cleanup(func() { endRun(t, reopened) })
	reader := &configChain{}
	reader.attach(ledger.TierFactLog(reopened.tier))
	if err := reader.load(ctx); err != nil {
		t.Fatalf("load the configuration chain of the later process: %v", err)
	}
	if len(reader.facts) < 2 || reader.facts[len(reader.facts)-1].Kind != configDeclarationKind {
		t.Fatalf("the later process loads %d fact(s), want the framework fact of the chain beside the one the boot files", len(reader.facts))
	}
}

// TestSharedSessionAgentsRestoreTheirOwnCheckpoints pins the slot a session cut is restored by.
//   - fixture: two agents share one session id and sit in different partitions
//   - each files its own newest cut over projection, owed rounds and compression judgments
//   - positive: every cut states the chain it was filed under alone, so neither states the other agent's projection, rounds or judgments
//   - positive: the boot restores both chains from their own cuts, so each projection, owed round and compression batch comes back whole
//   - negative: a restore deduping the cuts by session id alone answers one chain's state for both, which the per-agent reads of the three slices reject
//   - consumer: the real boot entry (Assemble → restoreSessionCheckpoints → restoreProjectionSlice/restoreInputsSlice/restoreCompressSlice)
//
// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
func TestSharedSessionAgentsRestoreTheirOwnCheckpoints(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	root := t.TempDir()
	storage := func() Option {
		return WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
	}
	session := event.SessionID("session-shared-recovery")
	first := event.Address{AgentID: "agent-a", SessionID: session}
	second := event.Address{AgentID: "agent-b", SessionID: session}
	if memory.PartitionIDFromName(string(first.AgentID)) == memory.PartitionIDFromName(string(second.AgentID)) {
		t.Fatalf("both agents fold into one partition, so the two cuts prove no per-partition slot")
	}
	owedFirst := event.EventID("shared-first-owed")
	owedSecond := event.EventID("shared-second-owed")
	judgedFirst := event.EventID("shared-first-judgment")
	judgedSecond := event.EventID("shared-second-judgment")

	source := recoveryChainRun(t, ctx, storage())
	source.stopCheckpointFiler()
	commitSessionTurns(t, ctx, source, first, "shared-first", 2)
	commitWindowFact(t, ctx, source, first, windowEvent(first, string(owedFirst), "inv-shared-first", "the round the first agent owes", event.TypeExternalInput))
	commitSessionTurns(t, ctx, source, second, "shared-second", 2)
	commitWindowFact(t, ctx, source, second, windowEvent(second, string(owedSecond), "inv-shared-second", "the round the second agent owes", event.TypeExternalInput))
	source.compress.Record(first, event.CompressRequest{ID: judgedFirst, Reason: "the batch of the first agent"}, chainWindowOf(ctx, source, first))
	source.compress.Record(second, event.CompressRequest{ID: judgedSecond, Reason: "the batch of the second agent"}, chainWindowOf(ctx, source, second))

	cutFirst, filed, err := source.CheckpointSession(ctx, first)
	if err != nil || !filed || cutFirst == "" {
		t.Fatalf("file the cut of the first agent = (%q, %t, %v), want a filed fact", cutFirst, filed, err)
	}
	cutSecond, filed, err := source.CheckpointSession(ctx, second)
	if err != nil || !filed || cutSecond == "" || cutSecond == cutFirst {
		t.Fatalf("file the cut of the second agent = (%q, %t, %v) beside %q, want a fact of its own", cutSecond, filed, err, cutFirst)
	}
	assertSessionCutStatesOnly(t, ctx, source, cutFirst, first, owedFirst, judgedFirst)
	assertSessionCutStatesOnly(t, ctx, source, cutSecond, second, owedSecond, judgedSecond)
	for _, other := range []struct {
		cut    event.EventID
		absent []event.EventID
	}{
		{cutFirst, []event.EventID{owedSecond, judgedSecond}},
		{cutSecond, []event.EventID{owedFirst, judgedFirst}},
	} {
		payload := checkpointPayloadOf(t, checkpointOfIdentity(t, ctx, source, other.cut))
		for _, key := range other.absent {
			if strings.Contains(payload, string(key)) {
				t.Fatalf("the cut %s states %s, want the state of the chain it was filed under alone", other.cut, key)
			}
		}
	}
	wantFirst := replayEntryKeysOfAddress(t, source, first)
	wantSecond := replayEntryKeysOfAddress(t, source, second)
	endRun(t, source)

	booted := recoveryChainRun(t, ctx, storage())
	booted.stopCheckpointFiler()
	for _, chain := range []struct {
		addr  event.Address
		owed  event.EventID
		want  []event.EventID
		judge event.EventID
	}{
		{first, owedFirst, wantFirst, judgedFirst},
		{second, owedSecond, wantSecond, judgedSecond},
	} {
		restored := booted.restoredInputFacts(ctx, chain.addr)
		if len(restored) != 1 || restored[0].Key != chain.owed {
			t.Fatalf("the boot restored %d owed round(s) for %v, want the round %s its own cut states", len(restored), chain.addr, chain.owed)
		}
		if got := identitiesOf(booted.compress.pending(chain.addr)); !slices.Equal(got, []event.EventID{chain.judge}) {
			t.Fatalf("the boot owes %v for %v, want the judgment %s its own cut states", got, chain.addr, chain.judge)
		}
		if got := replayEntryKeysOfAddress(t, booted, chain.addr); !slices.Equal(got, chain.want) {
			t.Fatalf("the boot presents %v for %v, want the chain %v its own cut states", got, chain.addr, chain.want)
		}
	}
	if got := replayEntryKeysOfAddress(t, booted, first); slices.Contains(got, event.EventID("shared-second-1-3")) {
		t.Fatalf("the first agent presents %v, want no material of the agent sharing its session id", got)
	}
	if got := replayEntryKeysOfAddress(t, booted, second); slices.Contains(got, event.EventID("shared-first-1-3")) {
		t.Fatalf("the second agent presents %v, want no material of the agent sharing its session id", got)
	}
	endRun(t, booted)
}
