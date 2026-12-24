// Package evolution holds integration tests over the static uniform kernel.
package evolution

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/telemetry"
)

// TestGovernanceTelemetryAndMeditationModulesBuildAndEvaluate checks the three feature modules over one registry flow.
func TestGovernanceTelemetryAndMeditationModulesBuildAndEvaluate(t *testing.T) {
	ctx := context.Background()
	registry := plugin.NewRegistry()
	if err := registry.Register(governance.NewModule()); err != nil {
		t.Fatalf("register governance: %v", err)
	}
	if err := registry.Register(meditation.NewModule()); err != nil {
		t.Fatalf("register meditation: %v", err)
	}
	if err := registry.Register(telemetry.NewModule()); err != nil {
		t.Fatalf("register telemetry: %v", err)
	}
	flow, err := registry.BuildAll(ctx, plugin.ModuleEnv{AgentID: "user"}, []plugin.MountSpec{
		{Name: "governance", With: map[string]any{
			"risk_rules": []any{map[string]any{"tool": "exec", "level": "critical", "action": "deny", "reason": "denied by test rule"}},
		}},
		{Name: "meditation"},
		{Name: "telemetry", With: map[string]any{"otel_enabled": false}},
	})
	if err != nil {
		t.Fatalf("BuildAll feature modules failed: %v", err)
	}
	defer flow.Close(ctx)
	addr := event.Address{AgentID: "user", SessionID: "evolution-session"}
	_, verdict, err := flow.Call(ctx, plugin.CallPayload{Address: addr, ToolName: "exec", Arguments: []byte(`{"cmd":"ls"}`)})
	if err != nil || verdict.Kind != plugin.VerdictDeny {
		t.Fatalf("governance verdict on exec = (%v, %v), want deny", verdict, err)
	}
	_, verdict, err = flow.Call(ctx, plugin.CallPayload{Address: addr, ToolName: "read_file", Arguments: []byte(`{}`)})
	if err != nil || verdict.Kind != plugin.VerdictAllow {
		t.Fatalf("governance verdict on read_file = (%v, %v), want allow", verdict, err)
	}
	observation := plugin.FactObservation{
		Scope: addr,
		Record: plugin.CommittedFact{
			ID:        "fact-1",
			Timestamp: time.Now(),
			Type:      event.TypeExternalInput,
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
		},
		AgentID:   "user",
		SessionID: addr.SessionID,
	}
	if err := flow.Observe(ctx, observation); err != nil {
		t.Fatalf("flow Observe failed: %v", err)
	}
	diag, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("flow Diagnostics: %v", err)
	}
	telSnap, ok := diag[telemetry.ModuleName].(telemetry.DiagnosticsSnapshot)
	if !ok || telSnap.Observed != 1 {
		t.Fatalf("telemetry diagnostics = %+v, want Observed=1", diag[telemetry.ModuleName])
	}
	if len(flow.Consumers) < 2 {
		t.Fatalf("flow consumers = %d, want governance and meditation consumers", len(flow.Consumers))
	}
}

// TestEvolutionConsumerModulesRefuseInvalidParamsAndCorruptState checks named parameter and snapshot refusals.
func TestEvolutionConsumerModulesRefuseInvalidParamsAndCorruptState(t *testing.T) {
	ctx := context.Background()
	env := plugin.ModuleEnv{AgentID: "user"}
	if _, err := governance.NewModule().Build(ctx, env, map[string]any{"bogus": true}); !errors.Is(err, governance.ErrInvalidParams) {
		t.Fatalf("governance invalid params error = %v, want ErrInvalidParams", err)
	}
	if _, err := meditation.NewModule().Build(ctx, env, map[string]any{"bogus": true}); !errors.Is(err, meditation.ErrInvalidParams) {
		t.Fatalf("meditation invalid params error = %v, want ErrInvalidParams", err)
	}
	if _, err := telemetry.NewModule().Build(ctx, plugin.ModuleEnv{}, map[string]any{"endpoint": "localhost:4317"}); !errors.Is(err, telemetry.ErrInvalidParams) {
		t.Fatalf("telemetry endpoint without otel error = %v, want ErrInvalidParams", err)
	}
	bundle, err := meditation.NewModule().Build(ctx, env, nil)
	if err != nil {
		t.Fatalf("meditation Build failed: %v", err)
	}
	consumer := bundle.Consumers[0]
	addr := event.Address{AgentID: "user", SessionID: "meditation-session"}
	if err := consumer.Apply(ctx, addr, plugin.CommittedFact{ID: "m1", Type: event.TypeExternalInput, Timestamp: time.Now()}); err != nil {
		t.Fatalf("meditation Apply failed: %v", err)
	}
	snapshot, err := consumer.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("meditation Snapshot failed: %v", err)
	}
	freshBundle, err := meditation.NewModule().Build(ctx, env, nil)
	if err != nil {
		t.Fatalf("meditation fresh Build failed: %v", err)
	}
	fresh := freshBundle.Consumers[0].(*meditation.Consumer)
	if err := fresh.Restore(ctx, addr, snapshot); err != nil {
		t.Fatalf("meditation Restore failed: %v", err)
	}
	state, err := fresh.State(addr)
	if err != nil || state.Version == 0 {
		t.Fatalf("meditation restored state = (%+v, %v), want a valid version", state, err)
	}
	if err := fresh.Restore(ctx, addr, []byte("not-json")); !errors.Is(err, meditation.ErrCorruptState) {
		t.Fatalf("meditation corrupt restore error = %v, want ErrCorruptState", err)
	}
	if _, err := fresh.State(addr); !errors.Is(err, meditation.ErrCorruptState) {
		t.Fatalf("meditation poisoned scope state error = %v, want ErrCorruptState", err)
	}
}
