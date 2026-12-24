// Package state holds integration tests over the static uniform kernel.
package state

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	trpcopenai "trpc.group/trpc-go/trpc-agent-go/model/openai"
)

// TestStaticBindingsAndAuthorityRefusals checks the immutable binding table, occupancy slot exclusivity and tool resource boundaries.
func TestStaticBindingsAndAuthorityRefusals(t *testing.T) {
	native := trpcopenai.New("model-entry", trpcopenai.WithAPIKey("test-key"))
	input := map[event.AgentID]state.AgentBinding{
		"user": {Model: native},
	}
	bindings, err := state.NewBindings(input)
	if err != nil {
		t.Fatalf("NewBindings failed: %v", err)
	}
	input["injected"] = state.AgentBinding{Model: native}
	if ids := bindings.AgentIDs(); len(ids) != 1 || ids[0] != "user" {
		t.Fatalf("bindings AgentIDs = %+v, want one immutable user binding", ids)
	}
	if got, err := bindings.Get("user"); err != nil || got.Model == nil {
		t.Fatalf("bindings.Get(user) = (%+v, %v), want live user binding", got, err)
	}
	if _, err := bindings.Get("injected"); !errors.Is(err, state.ErrAgentUnknown) {
		t.Fatalf("mutated input agent error = %v, want ErrAgentUnknown", err)
	}
	if _, err := bindings.Get("ghost"); !errors.Is(err, state.ErrAgentUnknown) {
		t.Fatalf("unknown agent error = %v, want ErrAgentUnknown", err)
	}
	if _, err := state.NewBindings(nil); !errors.Is(err, state.ErrBindingsEmpty) {
		t.Fatalf("empty bindings error = %v, want ErrBindingsEmpty", err)
	}
	if _, err := state.NewBindings(map[event.AgentID]state.AgentBinding{"user": {}}); !errors.Is(err, state.ErrBindingIncomplete) {
		t.Fatalf("nil model binding error = %v, want ErrBindingIncomplete", err)
	}

	occupancy := state.NewOccupancy()
	addr := event.Address{AgentID: "user", SessionID: "state-session"}
	instance := event.InstanceID("inst-auth-1")
	if err := occupancy.Occupy(addr, instance, "inv-1", "dec-1"); err != nil {
		t.Fatalf("Occupy failed: %v", err)
	}
	if err := occupancy.Occupy(addr, instance, "inv-2", "dec-2"); !errors.Is(err, state.ErrSlotHeld) {
		t.Fatalf("concurrent Occupy error = %v, want ErrSlotHeld", err)
	}
	if err := occupancy.Vacate(addr, instance, "inv-2"); !errors.Is(err, state.ErrSlotNotHeld) {
		t.Fatalf("non-holder Vacate error = %v, want ErrSlotNotHeld", err)
	}
	if err := occupancy.Occupy(event.Address{AgentID: "user"}, instance, "inv-3", "dec-3"); !errors.Is(err, state.ErrIncompleteAddress) {
		t.Fatalf("incomplete address Occupy error = %v, want ErrIncompleteAddress", err)
	}
	if err := occupancy.Occupy(addr, "", "inv-3", "dec-3"); !errors.Is(err, state.ErrInstanceMissing) {
		t.Fatalf("missing instance Occupy error = %v, want ErrInstanceMissing", err)
	}
	if err := occupancy.Vacate(addr, instance, "inv-1"); err != nil {
		t.Fatalf("holder Vacate failed: %v", err)
	}

	resources := state.NewToolResources("user-tools")
	if resources.Name() != "user-tools" || len(resources.Tools(context.Background())) != 0 {
		t.Fatalf("ToolResources initial = (%q, %d tools), want (user-tools, 0)", resources.Name(), len(resources.Tools(context.Background())))
	}
	if _, err := resources.FixateSkillLoad("req-1", "user", "audit", nil); !errors.Is(err, state.ErrSkillReadMissing) {
		t.Fatalf("FixateSkillLoad with nil reader = %v, want ErrSkillReadMissing", err)
	}
	reads := 0
	readAudit := func(name string) (state.SkillLoad, error) {
		reads++
		return state.SkillLoad{Body: "body-v" + string(rune('0'+reads)), Version: "v" + string(rune('0'+reads))}, nil
	}
	firstLoad, err := resources.FixateSkillLoad("req-1", "user", "audit", readAudit)
	if err != nil || !firstLoad.Loaded || firstLoad.Version != "v1" {
		t.Fatalf("first FixateSkillLoad = (%+v, %v), want loaded v1", firstLoad, err)
	}
	cachedLoad, err := resources.FixateSkillLoad("req-1", "user", "audit", readAudit)
	if err != nil || cachedLoad.Version != "v1" || reads != 1 {
		t.Fatalf("same-request FixateSkillLoad = (%+v, %v, reads=%d), want fixed v1 with 1 read", cachedLoad, err, reads)
	}
	nextLoad, err := resources.FixateSkillLoad("req-2", "user", "audit", readAudit)
	if err != nil || nextLoad.Version != "v2" || reads != 2 {
		t.Fatalf("next-request FixateSkillLoad = (%+v, %v, reads=%d), want refreshed v2 with 2 reads", nextLoad, err, reads)
	}
	if recorded := resources.SkillLoads(); len(recorded) != 1 || recorded[0].Skill != "audit" || recorded[0].Version != "v2" {
		t.Fatalf("SkillLoads = %+v, want latest audit v2", recorded)
	}
	if err := resources.Close(); err != nil {
		t.Fatalf("first ToolResources.Close failed: %v", err)
	}
	if err := resources.Close(); !errors.Is(err, state.ErrToolSetClosed) {
		t.Fatalf("second ToolResources.Close = %v, want ErrToolSetClosed", err)
	}
}

// TestSingleLedgerTaskConsumerAndSiteRegistry checks single-ledger task folding, discardable snapshot replay and site occupancy gates.
func TestSingleLedgerTaskConsumerAndSiteRegistry(t *testing.T) {
	ctx := context.Background()
	native := trpcopenai.New("model-entry", trpcopenai.WithAPIKey("test-key"))
	var _ model.Model = native
	store, err := openMemoryStore(ctx)
	if err != nil {
		t.Fatalf("open fact store: %v", err)
	}
	defer store.Close()

	reg := task.NewMemoryRegistry()
	if reg.Name() != task.RegistryConsumerName {
		t.Fatalf("task consumer name = %q, want %q", reg.Name(), task.RegistryConsumerName)
	}
	addr := event.Address{AgentID: "user", SessionID: "task-ledger-session"}
	scope := durable.Session(addr)

	emptySnap, err := reg.Snapshot(ctx, addr)
	if err != nil || string(emptySnap) != "{}" {
		t.Fatalf("empty Snapshot = (%q, %v), want {}", emptySnap, err)
	}
	cp, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{reg})
	if err != nil {
		t.Fatalf("new checkpoint consumer: %v", err)
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	commitTask := func(id event.EventID, body []byte) {
		t.Helper()
		rec := durable.FactRecord{
			Header: durable.FactHeader{
				ID:        id,
				Scope:     scope,
				Timestamp: now,
				Type:      task.TaskRecordFactType,
				BodyLen:   int64(len(body)),
			},
			Body: body,
		}
		if _, err := cp.CommitFact(ctx, scope, rec); err != nil {
			t.Fatalf("CommitFact(%s): %v", id, err)
		}
	}

	openAdmit, err := task.EncodeAdmittedFact("task-open", task.Spec{TaskID: "task-open", Source: addr})
	if err != nil {
		t.Fatalf("EncodeAdmittedFact(task-open): %v", err)
	}
	reflowAdmit, err := task.EncodeAdmittedFact("task-reflow", task.Spec{TaskID: "task-reflow", Source: addr})
	if err != nil {
		t.Fatalf("EncodeAdmittedFact(task-reflow): %v", err)
	}
	reflowSettled, err := task.EncodeSettledFact("task-reflow", task.StatusInterrupted, "interrupted on restart", "evt-reflow")
	if err != nil {
		t.Fatalf("EncodeSettledFact(task-reflow): %v", err)
	}
	doneAdmit, err := task.EncodeAdmittedFact("task-done", task.Spec{TaskID: "task-done", Source: addr})
	if err != nil {
		t.Fatalf("EncodeAdmittedFact(task-done): %v", err)
	}
	doneSettled, err := task.EncodeSettledFact("task-done", task.StatusSettled, "completed", "evt-done")
	if err != nil {
		t.Fatalf("EncodeSettledFact(task-done): %v", err)
	}
	doneConsumed, err := task.EncodeConsumedFact("task-done", "evt-consumed")
	if err != nil {
		t.Fatalf("EncodeConsumedFact(task-done): %v", err)
	}

	commitTask("f-1", openAdmit)
	commitTask("f-2", reflowAdmit)
	commitTask("f-3", reflowSettled)
	commitTask("f-4", doneAdmit)
	commitTask("f-5", doneSettled)
	commitTask("f-6", doneConsumed)

	unsettled := reg.UnsettledTasks(addr)
	if len(unsettled) != 1 || unsettled[0].TaskID != "task-open" {
		t.Fatalf("UnsettledTasks = %+v, want [task-open]", unsettled)
	}
	pending := reg.PendingReflow(addr)
	if len(pending) != 1 || pending[0].TaskID != "task-reflow" || pending[0].Status != task.StatusInterrupted {
		t.Fatalf("PendingReflow = %+v, want [task-reflow interrupted]", pending)
	}

	snapshot, err := reg.Snapshot(ctx, addr)
	if err != nil || !json.Valid(snapshot) {
		t.Fatalf("task Snapshot = (%q, %v), want valid JSON", snapshot, err)
	}
	if _, err := cp.CheckpointScope(ctx, scope); err != nil {
		t.Fatalf("CheckpointScope: %v", err)
	}
	loaded, found, err := store.LoadCheckpoint(ctx, scope)
	if err != nil || !found || loaded.CutSeq != 6 {
		t.Fatalf("LoadCheckpoint = (%+v, %v, %v), want cut_seq 6", loaded, found, err)
	}

	restoredReg := task.NewMemoryRegistry()
	restoredCP, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{restoredReg})
	if err != nil {
		t.Fatalf("new restored checkpoint consumer: %v", err)
	}
	if err := restoredCP.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll failed: %v", err)
	}
	if got := restoredReg.UnsettledTasks(addr); len(got) != 1 || got[0].TaskID != "task-open" {
		t.Fatalf("restored UnsettledTasks = %+v, want [task-open]", got)
	}
	if got := restoredReg.PendingReflow(addr); len(got) != 1 || got[0].TaskID != "task-reflow" {
		t.Fatalf("restored PendingReflow = %+v, want [task-reflow]", got)
	}
	if _, exists := restoredReg.Get("task-done"); exists {
		t.Fatalf("consumed terminal task-done should not remain in derived snapshot")
	}

	if err := store.SaveCheckpoint(ctx, scope, 6, []byte("{corrupt")); err != nil {
		t.Fatalf("SaveCheckpoint corrupt payload: %v", err)
	}
	replayedReg := task.NewMemoryRegistry()
	replayedCP, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{replayedReg})
	if err != nil {
		t.Fatalf("new replayed checkpoint consumer: %v", err)
	}
	if err := replayedCP.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll fallback replay failed: %v", err)
	}
	if got := replayedReg.UnsettledTasks(addr); len(got) != 1 || got[0].TaskID != "task-open" {
		t.Fatalf("replayed UnsettledTasks = %+v, want [task-open]", got)
	}
	if got := replayedReg.PendingReflow(addr); len(got) != 1 || got[0].TaskID != "task-reflow" {
		t.Fatalf("replayed PendingReflow = %+v, want [task-reflow]", got)
	}

	occupancy := state.NewOccupancy()
	instance := event.InstanceID("instance-1")
	if err := occupancy.Occupy(addr, instance, "inv-1", "dec-1"); err != nil {
		t.Fatalf("Occupy failed: %v", err)
	}
	if err := occupancy.Occupy(addr, instance, "inv-2", "dec-2"); !errors.Is(err, state.ErrSlotHeld) {
		t.Fatalf("second Occupy error = %v, want ErrSlotHeld", err)
	}
	if err := occupancy.Occupy(event.Address{AgentID: "user"}, instance, "inv-3", "dec-3"); !errors.Is(err, state.ErrIncompleteAddress) {
		t.Fatalf("incomplete address Occupy error = %v, want ErrIncompleteAddress", err)
	}
	if err := occupancy.Vacate(addr, instance, "inv-2"); !errors.Is(err, state.ErrSlotNotHeld) {
		t.Fatalf("non-holder Vacate error = %v, want ErrSlotNotHeld", err)
	}
	if err := occupancy.Vacate(addr, instance, "inv-1"); err != nil {
		t.Fatalf("Vacate failed: %v", err)
	}
	if err := occupancy.Occupy(addr, instance, "inv-2", "dec-2"); err != nil {
		t.Fatalf("Occupy after vacate failed: %v", err)
	}
	if err := occupancy.Vacate(addr, instance, "inv-2"); err != nil {
		t.Fatalf("second Vacate failed: %v", err)
	}
}
