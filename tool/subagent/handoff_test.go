package subagent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/task"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// TestDeclaredHandoffEnvelope pins the structured handoff envelope, assembly grants and admission refusals.
func TestDeclaredHandoffEnvelope(t *testing.T) {
	ctx := context.Background()
	assembly := &Assembly{Definition: Definition{
		Name:   "reviewer",
		Model:  "model-reviewer",
		Skills: []string{"go-service-ops"},
		Tools:  []string{"exec_run"},
		MCP:    []string{"mcp-lsp"},
	}}
	args := callArgs{Handoff: &handoffArgs{
		Intent:           "review the change",
		Constraints:      []string{"every finding names a file"},
		PendingDecisions: []string{"whether the change ships"},
		Refs:             []string{"ev-context-1"},
	}}
	envelope := args.envelope(assembly)
	if envelope == nil {
		t.Fatal("envelope = nil, want the declared handoff")
	}
	if envelope.Intent != "review the change" || len(envelope.Constraints) != 1 || len(envelope.PendingDecisions) != 1 {
		t.Fatalf("envelope = %+v, want the declared intent, constraints and pending decisions", envelope)
	}
	wantGrants := []string{"tool:exec_run", "skill:go-service-ops", "mcp:mcp-lsp"}
	if len(envelope.Grants) != len(wantGrants) {
		t.Fatalf("grants = %v, want %v", envelope.Grants, wantGrants)
	}
	for i, grant := range wantGrants {
		if envelope.Grants[i] != grant {
			t.Fatalf("grants = %v, want %v", envelope.Grants, wantGrants)
		}
	}
	if len(envelope.Refs) != 1 || envelope.Refs[0] != "ev-context-1" {
		t.Fatalf("refs = %v, want the declared fact identity", envelope.Refs)
	}
	if got := (callArgs{}).envelope(assembly); got != nil {
		t.Fatalf("a call declaring no handoff built %+v, want nil", got)
	}
	if _, err := (delegationFaces{}).admit(ctx, Builder{}, task.CallFrame{}, assembly, "", nil, &agent.HandoffEnvelope{Constraints: []string{"c"}}); !errors.Is(err, agent.ErrHandoffIntentMissing) {
		t.Fatalf("admit without intent = %v, want %v", err, agent.ErrHandoffIntentMissing)
	}
	if _, err := (delegationFaces{}).admit(ctx, Builder{}, task.CallFrame{}, assembly, "", nil, &agent.HandoffEnvelope{Intent: "i"}); !errors.Is(err, agent.ErrHandoffConstraintsMissing) {
		t.Fatalf("admit without constraint = %v, want %v", err, agent.ErrHandoffConstraintsMissing)
	}
	if _, _, err := parseCallArgs([]byte(`{"handoff":{"intent":"review","budget":"2"}}`)); !errors.Is(err, ErrHandoffArguments) {
		t.Fatalf("parse handoff with an undeclared key = %v, want %v", err, ErrHandoffArguments)
	}
	schema := handoffSchema()
	if schema.Type != "object" {
		t.Fatalf("handoff schema type = %q, want object", schema.Type)
	}
	for _, key := range []string{"intent", "constraints", "pending_decisions", "refs"} {
		if schema.Properties[key] == nil {
			t.Fatalf("handoff schema carries no %q field", key)
		}
	}
	if !strings.Contains(envelope.ExternalContext(), "[handoff envelope]") {
		t.Fatalf("external context = %q, want the handoff heading", envelope.ExternalContext())
	}
	var _ *trpctool.Schema = handoffSchema()
}

// TestMaterialsOfResolvesRefsOnceInOrder resolves each material ref once in call order and drops unreadable refs.
func TestMaterialsOfResolvesRefsOnceInOrder(t *testing.T) {
	ctx := context.Background()
	seen := map[event.EventID]int{}
	read := func(_ context.Context, id event.EventID) (event.Event, error) {
		seen[id]++
		switch id {
		case "ev-1":
			return event.Event{Key: "ev-1", Message: model.Message{Role: model.RoleUser, Content: "first material"}}, nil
		case "ev-2":
			return event.Event{Key: "ev-2", Message: model.Message{Role: model.RoleUser, Content: "second material"}}, nil
		default:
			return event.Event{}, errors.New("absent reference")
		}
	}
	materials := materialsOf(ctx, read, []event.EventID{"ev-2", "ev-1", "ev-2", "missing"})
	if len(materials) != 2 {
		t.Fatalf("materials = %d, want the two resolvable references once each", len(materials))
	}
	if materials[0].Key != "ev-2" || materials[1].Key != "ev-1" {
		t.Fatalf("materials order = %v, want call order", []event.EventID{materials[0].Key, materials[1].Key})
	}
	if seen["ev-2"] != 1 || seen["ev-1"] != 1 {
		t.Fatalf("resolution counts = %v, want one read per unique reference", seen)
	}
	if got := materialsOf(ctx, nil, []event.EventID{"ev-1"}); len(got) != 0 {
		t.Fatalf("materials beside no reader = %v, want none", got)
	}
}
