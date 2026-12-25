package telemetry

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

func TestTelemetryLogObserverNestedMessageAndModelObserver(t *testing.T) {
	ctx := context.Background()
	logger := &recordingLogger{}
	obs := NewLogObserver(logger)

	nestedBody, err := json.Marshal(map[string]any{
		"key":  "evt-nested-1",
		"type": event.TypeExternalInput,
		"message": map[string]any{
			"role":       "user",
			"content":    "hello",
			"tool_calls": []map[string]any{{"id": "c1"}},
		},
	})
	if err != nil {
		t.Fatalf("marshal nested body: %v", err)
	}
	if err := obs.Observe(ctx, plugin.FactObservation{
		Scope:     event.Address{AgentID: "bot", SessionID: "chat-1"},
		AgentID:   "bot",
		SessionID: "chat-1",
		Record: plugin.CommittedFact{
			ID:   "evt-nested-1",
			Type: event.TypeExternalInput,
			Body: nestedBody,
		},
	}); err != nil {
		t.Fatalf("Observe nested body: %v", err)
	}
	infos := logger.at("info")
	if len(infos) != 1 || !strings.Contains(infos[0], "role=user content=5B calls=1") {
		t.Fatalf("nested log lines = %v, want role=user content=5B calls=1", infos)
	}

	partsBody, err := json.Marshal(map[string]any{
		"message": map[string]any{
			"role": "assistant",
			"content_parts": []map[string]any{
				{"type": "text", "text": "abcd"},
				{"type": "text", "text": "ef"},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal parts body: %v", err)
	}
	if err := obs.Observe(ctx, plugin.FactObservation{
		Record: plugin.CommittedFact{
			ID:   "evt-parts-1",
			Type: event.TypeAgentOutput,
			Body: partsBody,
		},
	}); err != nil {
		t.Fatalf("Observe parts body: %v", err)
	}
	infos = logger.at("info")
	if len(infos) != 2 || !strings.Contains(infos[1], "role=assistant content=6B calls=0") {
		t.Fatalf("parts log lines = %v, want role=assistant content=6B calls=0", infos)
	}

	tracer := &invariantTracer{}
	meter := &invariantMeter{}
	modLogger := &recordingLogger{}
	withTestOTelProviders(t, tracer, meter)
	withTestDefaultLogger(t, modLogger)
	mod := NewModule()
	bundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, map[string]any{"otel_enabled": true})
	if err != nil {
		t.Fatalf("telemetry Build failed: %v", err)
	}
	if len(bundle.ModelObservers) != 2 {
		t.Fatalf("telemetry ModelObservers = %d, want 2", len(bundle.ModelObservers))
	}
	flow, err := plugin.NewFlow(bundle)
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	if err := flow.ModelObserve(ctx, plugin.ModelObservation{
		AgentID:    "bot",
		DecisionID: "dec-tel-1",
		Model:      "model-trio",
		Terminal:   "completed",
		Usage:      trpcmodel.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		Latency:    12 * time.Millisecond,
	}); err != nil {
		t.Fatalf("ModelObserve failed: %v", err)
	}
	if tracer.count() != 1 || len(meter.additions()) != 2 {
		t.Fatalf("OTel model observation missing span or metrics: spans=%d adds=%d", tracer.count(), len(meter.additions()))
	}
	foundModelLog := false
	for _, line := range modLogger.taken() {
		if strings.Contains(line, "dec-tel-1") && strings.Contains(line, "total_tokens=15") {
			foundModelLog = true
			break
		}
	}
	if !foundModelLog {
		t.Fatalf("model observation log missing in %v", modLogger.taken())
	}
	diags, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	snap, ok := diags[ModuleName].(DiagnosticsSnapshot)
	if !ok || !snap.Observer || !snap.OTELEnabled || snap.ModelObserved != 1 || snap.Errors != 0 {
		t.Fatalf("DiagnosticsSnapshot = %+v, want Observer=true OTELEnabled=true ModelObserved=1 Errors=0", diags[ModuleName])
	}
}
