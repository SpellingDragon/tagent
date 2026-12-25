package telemetry

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/plugin"
)

func TestModuleGlobalOTelProvidersWireFactAndModelObservers(t *testing.T) {
	ctx := context.Background()
	tracer := &invariantTracer{}
	meter := &invariantMeter{}
	withTestOTelProviders(t, tracer, meter)
	withTestDefaultLogger(t, &recordingLogger{})

	bundle, err := NewModule().Build(ctx, plugin.ModuleEnv{}, map[string]any{"otel_enabled": true})
	if err != nil {
		t.Fatalf("build telemetry module: %v", err)
	}
	if len(bundle.FactObservers) != 2 {
		t.Fatalf("fact observers = %d, want 2 (log + otel)", len(bundle.FactObservers))
	}
	if len(bundle.ModelObservers) != 2 {
		t.Fatalf("model observers = %d, want 2 (log + otel)", len(bundle.ModelObservers))
	}
	for _, observe := range bundle.FactObservers {
		if err := observe(ctx, invariantObservation("event-1", "turn.completed")); err != nil {
			t.Fatalf("observe fact: %v", err)
		}
	}
	for _, observe := range bundle.ModelObservers {
		if err := observe(ctx, plugin.ModelObservation{
			AgentID:    "bot",
			DecisionID: "dec-opt-1",
			Model:      "model-opt",
			Terminal:   "completed",
			Usage:      trpcmodel.Usage{PromptTokens: 4, CompletionTokens: 6, TotalTokens: 10},
			Latency:    5 * time.Millisecond,
		}); err != nil {
			t.Fatalf("observe model: %v", err)
		}
	}
	if tracer.count() != 2 {
		t.Fatalf("tracer spans = %d, want 2 (fact + model)", tracer.count())
	}
	if len(meter.additions()) != 3 {
		t.Fatalf("meter additions = %d, want 3 (fact + model calls + model tokens)", len(meter.additions()))
	}

	badMeter := &invariantMeter{counterErr: errors.New("provider failed")}
	withTestOTelProviders(t, &invariantTracer{}, badMeter)
	if _, err := NewModule().Build(ctx, plugin.ModuleEnv{}, map[string]any{"otel_enabled": true}); err == nil || !strings.Contains(err.Error(), counterName) {
		t.Fatalf("Build with failing global meter = %v, want named counter error", err)
	}
}
