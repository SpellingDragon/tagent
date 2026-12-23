package compress_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// TestFoldWindowDefaultsAndVolumeThreshold checks FoldWindow normalization and threshold volume math.
func TestFoldWindowDefaultsAndVolumeThreshold(t *testing.T) {
	if compress.DefaultCompressThreshold != 0.75 || compress.DefaultKeepRecentTasks != 2 {
		t.Fatalf("defaults = (%v, %d), want (0.75, 2)", compress.DefaultCompressThreshold, compress.DefaultKeepRecentTasks)
	}
	for _, badThreshold := range []float64{0, -0.5, 1.5, math.NaN(), math.Inf(1)} {
		got := (compress.FoldWindow{ContextWindow: 100, CompressThreshold: badThreshold, KeepRecentTasks: 0}).Normalized()
		if got.CompressThreshold != compress.DefaultCompressThreshold || got.KeepRecentTasks != compress.DefaultKeepRecentTasks {
			t.Fatalf("Normalized(threshold=%v) = %+v, want defaults", badThreshold, got)
		}
	}
	window := compress.FoldWindow{ContextWindow: 100}
	wantBytes := int(float64(100*replay.BudgetCharsPerToken) * compress.DefaultCompressThreshold)
	if got := window.VolumeThresholdBytes(); got != wantBytes {
		t.Fatalf("VolumeThresholdBytes() = %d, want %d", got, wantBytes)
	}
	if got := (compress.FoldWindow{}).VolumeThresholdBytes(); got != 0 {
		t.Fatalf("zero FoldWindow VolumeThresholdBytes() = %d, want 0", got)
	}
}

// TestCompressWindowConsumerSnapshotAndRestore verifies the zero-storage consumer contract and corrupt payload rejection.
func TestCompressWindowConsumerSnapshotAndRestore(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-main"}
	mod := compress.NewModule(compress.WithWindow(compress.FoldWindow{
		ContextWindow:     4096,
		CompressThreshold: 0.75,
		KeepRecentTasks:   2,
	}))
	bundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: addr.AgentID}, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(bundle.Consumers) != 1 {
		t.Fatalf("Consumers = %d, want 1", len(bundle.Consumers))
	}
	consumer := bundle.Consumers[0]
	if consumer.Name() != compress.ModuleName {
		t.Fatalf("consumer.Name() = %q, want %q", consumer.Name(), compress.ModuleName)
	}
	if err := consumer.Apply(ctx, addr, plugin.CommittedFact{ID: "evt-1", Type: event.TypeExternalInput}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	snap, err := consumer.Snapshot(ctx, addr)
	if err != nil || strings.TrimSpace(string(snap)) != "{}" {
		t.Fatalf("Snapshot = (%q, %v), want explicit empty JSON object", snap, err)
	}
	for _, valid := range [][]byte{nil, []byte(""), []byte("  "), []byte("{}"), []byte(`{"ignored":1}`)} {
		if err := consumer.Restore(ctx, addr, valid); err != nil {
			t.Fatalf("Restore(%q) unexpected error: %v", valid, err)
		}
	}
	for _, corrupt := range [][]byte{[]byte("null"), []byte("{bad"), []byte("[]"), []byte("123"), []byte(`"str"`)} {
		if err := consumer.Restore(ctx, addr, corrupt); !errors.Is(err, compress.ErrCorruptSnapshot) {
			t.Fatalf("Restore(%q) error = %v, want ErrCorruptSnapshot", corrupt, err)
		}
	}
}

// TestCompressRequestHookAccountsDynamicSystemAndToolCalls verifies DynamicSystem and ToolCalls count toward volume threshold.
func TestCompressRequestHookAccountsDynamicSystemAndToolCalls(t *testing.T) {
	ctx := context.Background()
	bundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID:       "agent-a",
		ContextWindow: 80,
	}, map[string]any{"compress_threshold": 0.5, "keep_recent_tasks": 1})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	payload := plugin.RequestPayload{
		Address: event.Address{AgentID: "agent-a", SessionID: "s-dyn"},
		AgentID: "agent-a",
		Messages: []trpcmodel.Message{
			{Role: trpcmodel.RoleUser, Content: "first old question " + strings.Repeat("a", 80) + " OLD_SUFFIX"},
			{
				Role: trpcmodel.RoleAssistant,
				ToolCalls: []trpcmodel.ToolCall{{
					ID: "call-1",
					Function: trpcmodel.FunctionDefinitionParam{
						Name:      "search",
						Arguments: []byte(`{"query":"history"}`),
					},
				}},
			},
			{Role: trpcmodel.RoleTool, ToolID: "call-1", ToolName: "search", Content: "tool output"},
			{Role: trpcmodel.RoleAssistant, Content: "first final reply"},
			{Role: trpcmodel.RoleUser, Content: "latest completed question"},
			{Role: trpcmodel.RoleAssistant, Content: "latest completed reply"},
		},
		DynamicSystem: []string{strings.Repeat("s", 160)},
	}
	out, verdict, err := bundle.RequestHooks[0](ctx, payload)
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("hook = (%+v, %v), want allow", verdict, err)
	}
	if len(out.Messages) != 3 {
		t.Fatalf("folded messages = %d, want 3 (1 folded turn + 2 msgs of recent turn): %+v", len(out.Messages), out.Messages)
	}
	if !strings.HasPrefix(out.Messages[0].Content, "[folded]") || strings.Contains(out.Messages[0].Content, "OLD_SUFFIX") {
		t.Fatalf("folded turn = %q, want compact [folded] summary without OLD_SUFFIX", out.Messages[0].Content)
	}
	if out.Messages[1].Content != "latest completed question" || out.Messages[2].Content != "latest completed reply" {
		t.Fatalf("recent turn altered: %+v", out.Messages[1:])
	}
}
