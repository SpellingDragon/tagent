package telemetry

import (
	"context"
	"testing"

	"github.com/SpellingDragon/tagent/api/plugin"
)

// TestModuleOptionsAttachTracerAndMeterHandles pins the SDK handles wired through module options.
func TestModuleOptionsAttachTracerAndMeterHandles(t *testing.T) {
	tracer := &invariantTracer{}
	meter := &invariantMeter{}
	module := NewModule(WithTracer(tracer), WithMeter(meter))
	bundle, err := module.Build(context.Background(), plugin.ModuleEnv{}, map[string]any{"otel_enabled": true})
	if err != nil {
		t.Fatalf("build telemetry module: %v", err)
	}
	if len(bundle.FactObservers) == 0 {
		t.Fatalf("observers = %d, want the OTel observer", len(bundle.FactObservers))
	}
	for _, observe := range bundle.FactObservers {
		if err := observe(context.Background(), invariantObservation("event-1", "turn.completed")); err != nil {
			t.Fatalf("observe fact: %v", err)
		}
	}
	if tracer.count() == 0 {
		t.Fatal("tracer spans = 0, want the injected tracer used")
	}
	if len(meter.additions()) == 0 {
		t.Fatal("meter additions = 0, want the injected meter used")
	}
}
