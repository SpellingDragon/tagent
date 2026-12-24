package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// TestRoleTableIsClosedAndSingleValued pins the role table the replay path renders under.
// - every frozen event type of a native turn names exactly one role, and the settled fact keeps the tool role its result answered with
// - the product entries the replay layer mints render as user input material
// - a type the table does not declare is refused by name, never rendered under a fallback role
func TestRoleTableIsClosedAndSingleValued(t *testing.T) {
	t.Run("every declared type names exactly one role", func(t *testing.T) {
		var table = []struct {
			eventType string
			want      model.Role
		}{
			{event.TypeExternalInput, model.RoleUser},
			{event.TypeContextCompress, model.RoleUser},
			{event.TypeFeedback, model.RoleUser},
			{event.TypeGovernance, model.RoleUser},
			{event.TypeThinkingPlan, model.RoleAssistant},
			{event.TypeAgentOutput, model.RoleAssistant},
			{event.TypeActionCommand, model.RoleTool},
			{event.TypeTaskSettled, model.RoleTool},
			{"recovery_hint", model.RoleUser},
			{"segment_fold", model.RoleUser},
			{"history_summary", model.RoleUser},
		}
		for _, entry := range table {
			got, err := RoleOf(entry.eventType)
			if err != nil {
				t.Fatalf("map %q onto a role = %v, want the role %q it is declared under", entry.eventType, err, entry.want)
			}
			if got != entry.want {
				t.Fatalf("role of %q = %q, want %q", entry.eventType, got, entry.want)
			}
		}
	})

	t.Run("a type the table does not declare is refused by name", func(t *testing.T) {
		got, err := RoleOf("undeclared_entry")
		if err == nil {
			t.Fatalf("map an undeclared type = %q, want the type refused by name", got)
		}
		if !errors.Is(err, ErrProjectionTypeUnmapped) {
			t.Fatalf("refusal = %v, want it to carry ErrProjectionTypeUnmapped", err)
		}
		if got != "" {
			t.Fatalf("role beside the refusal = %q, want no role rendered", got)
		}
		if !strings.Contains(err.Error(), `"undeclared_entry"`) {
			t.Fatalf("refusal = %q, want it to name the type it refused", err)
		}
	})

	t.Run("a ready event carrying an undeclared type refuses the aggregation", func(t *testing.T) {
		msgs, err := aggregateReady([]event.Event{{Key: "event-undeclared", Type: "undeclared_entry"}})
		if err == nil {
			t.Fatalf("aggregate an undeclared type = %+v, want the aggregation refused by name", msgs)
		}
		if !errors.Is(err, ErrProjectionTypeUnmapped) {
			t.Fatalf("aggregation refusal = %v, want it to carry ErrProjectionTypeUnmapped", err)
		}
		if msgs != nil {
			t.Fatalf("aggregation = %+v, want no material beside the refusal", msgs)
		}
	})

	t.Run("a ready event carrying its own role is kept as it stands", func(t *testing.T) {
		msgs, err := aggregateReady([]event.Event{{
			Key:     "event-native",
			Type:    "undeclared_entry",
			Message: model.Message{Role: model.RoleAssistant, Content: "native"},
		}})
		if err != nil {
			t.Fatalf("aggregate a native message = %v, want it kept without the table", err)
		}
		if len(msgs) != 1 || msgs[0].Role != model.RoleAssistant || msgs[0].Content != "native" {
			t.Fatalf("aggregation = %+v, want the native message as it stands", msgs)
		}
	})
}

// TestSettlementRoleMapped pins the one projection registration the settlement family needs.
//
// - The frozen type is spelled here exactly as the family is, and it maps to the user role the settlement line is read under.
// - A type outside the table is refused by name.
// - The same check runs from the assembly side, where the family const is defined, so a drift in either spelling fails there.
func TestSettlementRoleMapped(t *testing.T) {
	if projectionTypeDeliverySettlement != "delivery.settlement" {
		t.Fatalf("the local settlement type reads %q, want the frozen family word delivery.settlement", projectionTypeDeliverySettlement)
	}
	role, err := RoleOf(projectionTypeDeliverySettlement)
	if err != nil {
		t.Fatalf("the settlement type maps to no role: %v", err)
	}
	if role != model.RoleUser {
		t.Fatalf("the settlement type maps to role %q, want the user role its one-line state is read under", role)
	}
	if _, err := RoleOf(projectionTypeDeliverySettlement + ".unregistered"); !errors.Is(err, ErrProjectionTypeUnmapped) {
		t.Fatalf("an unregistered type answered %v, want ErrProjectionTypeUnmapped", err)
	}
}

// TestSingleTrailingRoleSystemAcrossAllPaths verifies one trailing RoleSystem per model request.
//   - stale RoleSystem messages in replayed chain facts, BoundaryView.Messages, and PreRequest hooks collapse into one trailing RoleSystem
//   - regular turns, async task reflow turns, and final_round closing turns each send exactly one trailing RoleSystem
func TestSingleTrailingRoleSystemAcrossAllPaths(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "main", SessionID: "single-system"}
	history := newInvariantLoopHistory()
	history.land(event.Event{
		Key: "stale-sys-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleSystem, Content: "stale-history-system"},
	})
	history.land(event.Event{
		Key: "earlier-user-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "earlier-user"},
	})
	history.land(event.Event{
		Key: "earlier-out-1", Type: event.TypeAgentOutput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleAssistant, Content: "earlier-answer"},
	})

	flow, err := plugin.NewFlow(plugin.Bundle{
		Name: "single-system-hook",
		RequestHooks: []plugin.RequestHook{
			func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
				in.Messages = append([]model.Message{{Role: model.RoleSystem, Content: "hook-injected-system"}}, in.Messages...)
				in.DynamicSystem = append(in.DynamicSystem, "hook-dynamic-segment", "hook-dynamic-segment")
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}

	script := newInvariantLoopModel("closing-ok", nil)
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"main": {Model: script, Flow: flow},
	})
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}
	registry := task.NewMemoryRegistry()
	tasks := NewLedgerTasks(registry, task.NewMemoryAdmission(), func(_ context.Context, _ event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
		return plugin.CommittedFact{ID: id, Type: factType, Body: body, Timestamp: time.Now().UTC()}, nil
	})
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-system")
	loop.SetChain(history)
	loop.SetFactCommitter(factCommitterOf(history.commit))
	loop.SetTaskLedger(tasks)
	loop.SetRequestFace(func(_ context.Context, boundary RequestBoundary) (BoundaryView, error) {
		return BoundaryView{
			Messages: []model.Message{
				{Role: model.RoleSystem, Content: "view-system-segment"},
			},
			DynamicSystem: "boundary-dynamic-segment",
			PromptVersion: "v1",
		}, nil
	})

	if _, err := tasks.Admit(ctx, task.Spec{TaskID: "task-sys-1", CallID: "c1", Source: addr, Target: addr}); err != nil {
		t.Fatalf("Admit: %v", err)
	}
	if err := tasks.Settle(ctx, addr, "task-sys-1", task.StatusInterrupted, "", ""); err != nil {
		t.Fatalf("Settle: %v", err)
	}

	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-sys-regular",
		Address:      addr,
		Instance:     "inst-system",
		Ready: []event.Event{{
			Key: "in-sys-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: "regular-turn"},
		}},
	}); err != nil {
		t.Fatalf("regular drive: %v", err)
	}

	loop.SetAgentFinalRounds(map[event.AgentID]FinalRoundPolicy{
		addr.AgentID: {MaxRounds: 1, Prompt: "close now"},
	})
	consumer := newConsumer(addr, loop, nil)
	seg := consumer.openSegmentFor(ctx, "inv-sys-final", []event.Event{{
		Key: "in-sys-2", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "final-turn"},
	}}, []event.Event{{
		Key: "in-sys-2", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "final-turn"},
	}})
	seg.rounds = 1
	consumer.consume(ctx)

	requests := script.requestMessages()
	if len(requests) != 2 {
		t.Fatalf("model requests = %d, want 2 (regular+reflow, final_round)", len(requests))
	}
	for i, msgs := range requests {
		if count := w3SystemCount(msgs); count != 1 {
			t.Fatalf("request %d RoleSystem count = %d, want 1: %+v", i, count, msgs)
		}
		last := msgs[len(msgs)-1]
		if last.Role != model.RoleSystem {
			t.Fatalf("request %d last role = %v, want RoleSystem", i, last.Role)
		}
		if strings.Count(last.Content, "hook-dynamic-segment") != 1 {
			t.Fatalf("request %d trailing RoleSystem duplicated segment: %q", i, last.Content)
		}
		if !strings.Contains(last.Content, "view-system-segment") || !strings.Contains(last.Content, "boundary-dynamic-segment") {
			t.Fatalf("request %d trailing RoleSystem missing expected segments: %q", i, last.Content)
		}
	}
	if !w3Contains(requests[0], "interrupted") {
		t.Fatalf("regular+reflow request missing interrupted task reflow: %+v", requests[0])
	}
	if !w3Contains(requests[1], "close now") {
		t.Fatalf("final_round request missing closing prompt: %+v", requests[1])
	}
}

// TestAssembleRequestDeepCopiesToolDeclarations pins that Request PreHook mutations to nested schemas never leak into shared declarations.
func TestAssembleRequestDeepCopiesToolDeclarations(t *testing.T) {
	shared := &trpctool.Declaration{
		Name:        "exec",
		Description: "original",
		InputSchema: &trpctool.Schema{
			Type:     "object",
			Required: []string{"cmd"},
			Properties: map[string]*trpctool.Schema{
				"cmd": {
					Type:    "string",
					Enum:    []any{"ls", map[string]any{"mode": "safe"}},
					Default: map[string]any{"nested": []string{"a", "b"}},
				},
			},
			AdditionalProperties: map[string]any{"allowed": []any{"x"}},
		},
		OutputSchema: &trpctool.Schema{
			Type:  "array",
			Items: &trpctool.Schema{Type: "string", Description: "line"},
			Defs: map[string]*trpctool.Schema{
				"entry": {Type: "object", Required: []string{"id"}},
			},
		},
	}
	flow, err := plugin.NewFlow(plugin.Bundle{
		Name: "mutating-request-hook",
		RequestHooks: []plugin.RequestHook{
			func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
				decl := in.ToolDeclarations[0]
				decl.Description = "mutated"
				decl.InputSchema.Required[0] = "evil"
				decl.InputSchema.Properties["extra"] = &trpctool.Schema{Type: "number"}
				decl.InputSchema.Properties["cmd"].Enum[1].(map[string]any)["mode"] = "mutated"
				decl.InputSchema.Properties["cmd"].Default.(map[string]any)["nested"].([]string)[0] = "z"
				decl.InputSchema.AdditionalProperties.(map[string]any)["allowed"].([]any)[0] = "y"
				decl.OutputSchema.Items.Description = "tampered"
				decl.OutputSchema.Defs["entry"].Required[0] = "tampered"
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	loop := NewLoop(nil, state.NewOccupancy(), "inst-clone")
	payload, verdict, err := loop.AssembleRequest(context.Background(), AssembleRequest{
		Address:          event.Address{AgentID: "main", SessionID: "s1"},
		DecisionID:       "d1",
		Binding:          state.AgentBinding{Flow: flow},
		ToolDeclarations: []*trpctool.Declaration{shared},
	})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("AssembleRequest = (%+v, %v), want allow", verdict, err)
	}
	if payload.ToolDeclarations[0].Description != "mutated" {
		t.Fatalf("hook mutation did not reach returned payload: %+v", payload.ToolDeclarations[0])
	}
	if shared.Description != "original" {
		t.Fatalf("shared.Description mutated to %q", shared.Description)
	}
	if shared.InputSchema.Required[0] != "cmd" {
		t.Fatalf("shared.InputSchema.Required mutated to %v", shared.InputSchema.Required)
	}
	if _, leaked := shared.InputSchema.Properties["extra"]; leaked {
		t.Fatalf("shared.InputSchema.Properties leaked extra key: %+v", shared.InputSchema.Properties)
	}
	if mode := shared.InputSchema.Properties["cmd"].Enum[1].(map[string]any)["mode"]; mode != "safe" {
		t.Fatalf("shared Enum nested map mutated to %v", mode)
	}
	if first := shared.InputSchema.Properties["cmd"].Default.(map[string]any)["nested"].([]string)[0]; first != "a" {
		t.Fatalf("shared Default nested slice mutated to %q", first)
	}
	if first := shared.InputSchema.AdditionalProperties.(map[string]any)["allowed"].([]any)[0]; first != "x" {
		t.Fatalf("shared AdditionalProperties mutated to %v", first)
	}
	if shared.OutputSchema.Items.Description != "line" {
		t.Fatalf("shared.OutputSchema.Items.Description mutated to %q", shared.OutputSchema.Items.Description)
	}
	if shared.OutputSchema.Defs["entry"].Required[0] != "id" {
		t.Fatalf("shared.OutputSchema.Defs mutated to %v", shared.OutputSchema.Defs["entry"].Required)
	}
}
