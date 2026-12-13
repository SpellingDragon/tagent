// 契约: docs/OPERATION.md#storage-root-prerequisite
package assembly

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// anchorCommitTierFact commits one event through ledger.CommitFact on tier.
func anchorCommitTierFact(t *testing.T, ctx context.Context, tier *ledger.Tier, addr event.Address, id event.EventID, typ string, seq int64, content string) {
	t.Helper()
	payload := content
	key := id
	part := memory.PartitionIDFromName(string(addr.AgentID))
	if typ == event.TypeCheckpoint {
		cp, err := event.CheckpointFor(event.CheckpointOffset{part: seq - 1}, []event.CheckpointSlice{{Name: "session", Payload: []byte(`{"ready":true}`)}})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := event.CheckpointPayloadOf(cp)
		if err != nil {
			t.Fatal(err)
		}
		payload = string(raw)
		key = event.EventID(event.CheckpointKey(part, seq-1))
	}
	body, err := memory.BodyFromEvent(event.Event{
		Key:       id,
		Type:      typ,
		Timestamp: time.UnixMilli(seq),
		Owner:     addr,
		Message:   model.Message{Role: model.RoleUser, Content: payload},
	}, "text/plain", "keep")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatal(err)
	}
	out, err := ledger.CommitFact(ctx, tier, ledger.FactCommit{
		Record: ledger.SegmentRecord{
			PartitionID: part,
			WindowTS:    seq,
			Seq:         seq,
			EventKey:    key,
			EventTime:   seq,
			Body:        encoded,
		}.WithChain(typ, addr.SessionID),
		Ref:  body.Ref(),
		Body: []byte(body.Message.Content),
	})
	if err != nil || out != ledger.FactCommitted {
		t.Fatalf("CommitFact %s = (%v, %v)", id, out, err)
	}
}

// TestScopedCommitAndUnansweredTailTouchZeroSiblings checks that active session commits and tail walks isolate sibling WAL and history damage.
func TestScopedCommitAndUnansweredTailTouchZeroSiblings(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	agentID := event.AgentID("agent-scoped")
	sibling := event.Address{AgentID: agentID, SessionID: "session-dormant-sibling"}
	active := event.Address{AgentID: agentID, SessionID: "session-active"}

	decl := &config.Declaration{
		Entry:  string(agentID),
		Agents: []config.AgentSpec{{ID: string(agentID), Model: "model-scoped"}},
	}
	natives := func() map[event.AgentID]NativeAgent {
		return map[event.AgentID]NativeAgent{
			agentID: {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("ok")}},
		}
	}

	first, err := Assemble(ctx, decl, natives(), WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}), WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("first Assemble: %v", err)
	}
	if _, err := first.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-sib-1",
		Address:       sibling,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "hello sibling"}},
	}); err != nil {
		t.Fatalf("invoke sibling: %v", err)
	}
	first.mu.Lock()
	tier := first.tier
	first.mu.Unlock()
	_ = ledger.CommitFact
	anchorCommitTierFact(t, ctx, tier, sibling, "sib-cut-1", event.TypeCheckpoint, 100, "")
	anchorCommitTierFact(t, ctx, tier, sibling, "sib-cut-2", event.TypeCheckpoint, 101, "")
	anchorCommitTierFact(t, ctx, tier, sibling, "sib-cut-3", event.TypeCheckpoint, 102, "")
	if _, err := first.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("close first run: %v", err)
	}

	siblingJournal := filepath.Join(root, "sessions", string(agentID), string(sibling.SessionID), "journal.log")
	rawJournal, err := os.ReadFile(siblingJournal)
	if err != nil || len(rawJournal) < 24 {
		t.Fatalf("read sibling journal (%d bytes): %v", len(rawJournal), err)
	}
	corruptedJournal := append([]byte(nil), rawJournal...)
	corruptedJournal[len(corruptedJournal)/2] ^= 0xff
	if err := os.WriteFile(siblingJournal, corruptedJournal, 0o644); err != nil {
		t.Fatalf("corrupt dormant sibling journal in place: %v", err)
	}

	second, err := Assemble(ctx, decl, natives(), WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}), WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("cold boot opened untouched dormant sibling journal and failed: %v", err)
	}
	defer func() { _, _ = second.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	if _, err := second.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-active-1",
		Address:       active,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "hello active"}},
	}); err != nil {
		t.Fatalf("active session Invoke touched dormant sibling range: %v", err)
	}
	if _, _, err := second.chainTailFacts(ctx, active); err != nil {
		t.Fatalf("scoped chainTailFacts touched dormant sibling range: %v", err)
	}
	afterJournal, err := os.ReadFile(siblingJournal)
	if err != nil {
		t.Fatalf("read sibling journal after active work: %v", err)
	}
	if !bytes.Equal(afterJournal, corruptedJournal) {
		t.Fatalf("dormant sibling journal bytes changed during active session work")
	}
}

// TestColdBootSkipsDormantSessionWALsAndRestoresLazily checks that cold boot leaves dormant session WALs closed until first access.
func TestColdBootSkipsDormantSessionWALsAndRestoresLazily(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	agentID := event.AgentID("agent-lazy-boot")
	dormantClean := event.Address{AgentID: agentID, SessionID: "session-dormant-clean"}
	dormantCorrupt := event.Address{AgentID: agentID, SessionID: "session-dormant-corrupt"}
	active := event.Address{AgentID: agentID, SessionID: "session-active-boot"}

	decl := &config.Declaration{
		Entry:  string(agentID),
		Agents: []config.AgentSpec{{ID: string(agentID), Model: "model-lazy"}},
	}
	var seenInputs [][]model.Message
	makeNatives := func() map[event.AgentID]NativeAgent {
		return map[event.AgentID]NativeAgent{
			agentID: {Model: &snapshotTestModel{answer: func(req *model.Request) *model.Response {
				seenInputs = append(seenInputs, append([]model.Message(nil), req.Messages...))
				return &model.Response{
					Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "ack"}}},
					Done:    true,
				}
			}}},
		}
	}

	first, err := Assemble(ctx, decl, makeNatives(), WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}), WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("initial Assemble: %v", err)
	}
	for _, item := range []struct {
		id   event.InvocationID
		addr event.Address
		msg  string
	}{
		{"inv-dc", dormantClean, "remember dormant clean marker"},
		{"inv-dx", dormantCorrupt, "remember dormant corrupt marker"},
		{"inv-ac", active, "active session turn one"},
	} {
		if _, err := first.Invoke(ctx, InvokeRequest{
			InvocationID:  item.id,
			Address:       item.addr,
			TriggerSource: "user",
			Input:         []model.Message{{Role: model.RoleUser, Content: item.msg}},
		}); err != nil {
			t.Fatalf("seed %s: %v", item.id, err)
		}
	}
	if _, err := first.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("clean close first run: %v", err)
	}

	corruptJournal := filepath.Join(root, "sessions", string(agentID), string(dormantCorrupt.SessionID), "journal.log")
	raw, err := os.ReadFile(corruptJournal)
	if err != nil || len(raw) < 24 {
		t.Fatalf("read corrupt target journal: %v", err)
	}
	damaged := append([]byte(nil), raw...)
	damaged[len(damaged)/2] ^= 0xff
	if err := os.WriteFile(corruptJournal, damaged, 0o644); err != nil {
		t.Fatalf("flip byte in dormant session WAL: %v", err)
	}

	restarted, err := Assemble(ctx, decl, makeNatives(), WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}), WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("cold boot opened dormant session WALs eagerly and failed on untouched corrupt sibling: %v", err)
	}
	defer func() { _, _ = restarted.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	restarted.mu.Lock()
	_, loadedAtBoot := restarted.replays[dormantClean]
	restarted.mu.Unlock()
	if loadedAtBoot {
		t.Fatalf("dormant session %v was eagerly restored into Run.replays during cold boot, want lazy restoration on first access", dormantClean)
	}

	seenInputs = nil
	if _, err := restarted.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-dc-wake",
		Address:       dormantClean,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "wake dormant clean"}},
	}); err != nil {
		t.Fatalf("lazy wake of dormantClean failed: %v", err)
	}
	foundPrior := false
	for _, msgs := range seenInputs {
		for _, m := range msgs {
			if bytes.Contains([]byte(m.Content), []byte("remember dormant clean marker")) {
				foundPrior = true
			}
		}
	}
	if !foundPrior {
		t.Fatalf("lazy wake of dormantClean missed prior session history in model request")
	}
}

// TestColdBootRecoversDirtySessionPastFrameworkCut checks that cold boot detects watermark growth past a framework cut and recovers the dirty session.
func TestColdBootRecoversDirtySessionPastFrameworkCut(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	agentID := event.AgentID("agent-dirty-boot")
	dirtyAddr := event.Address{AgentID: agentID, SessionID: "session-dirty-after-cut"}
	decl := &config.Declaration{
		Entry:  string(agentID),
		Agents: []config.AgentSpec{{ID: string(agentID), Model: "model-dirty"}},
	}
	natives := func() map[event.AgentID]NativeAgent {
		return map[event.AgentID]NativeAgent{
			agentID: {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("settled")}},
		}
	}

	first, err := Assemble(ctx, decl, natives(), WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}), WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("first Assemble: %v", err)
	}
	if _, err := first.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-dirty-1",
		Address:       dirtyAddr,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "before clean close"}},
	}); err != nil {
		t.Fatalf("invoke before close: %v", err)
	}
	if _, err := first.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("close first run: %v", err)
	}

	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("reopen tier to simulate post-cut append before crash: %v", err)
	}
	anchorCommitTierFact(t, ctx, tier, dirtyAddr, "post-cut-fact", event.TypeExternalInput, 999, "written past framework cut")
	if err := tier.Close(); err != nil {
		t.Fatalf("close tier after post-cut append: %v", err)
	}

	restarted, err := Assemble(ctx, decl, natives(), WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}), WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("Assemble after dirty append: %v", err)
	}
	defer func() { _, _ = restarted.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	ev, err := restarted.CommittedEvent(ctx, "post-cut-fact")
	if err != nil || ev.Message.Content != "written past framework cut" {
		t.Fatalf("CommittedEvent on post-cut fact = (%+v, %v), want recovered dirty fact", ev, err)
	}
}
