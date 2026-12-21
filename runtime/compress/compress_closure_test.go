package compress_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// TestCompressModuleBuildFromEnvAndParams checks env.ContextWindow and plugins[].with parsing and strict rejection.
func TestCompressModuleBuildFromEnvAndParams(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	mod := compress.NewModule(store)

	emptyBundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: event.AgentID("bot")}, nil)
	if err != nil {
		t.Fatalf("compress Build with empty env and params failed: %v", err)
	}
	if len(emptyBundle.FactObservers) != 0 {
		t.Fatalf("compress FactObservers = %d, want 0", len(emptyBundle.FactObservers))
	}
	if len(emptyBundle.Consumers) != 1 {
		t.Fatalf("compress Consumers = %d, want 1", len(emptyBundle.Consumers))
	}
	if got := emptyBundle.Consumers[0].(*compress.Consumer).Window(); got != (compress.FoldWindow{}) {
		t.Fatalf("empty Build Window() = %+v, want zero FoldWindow", got)
	}

	defaultBundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", ContextWindow: 8192}, nil)
	if err != nil {
		t.Fatalf("compress Build with ContextWindow only failed: %v", err)
	}
	wantDefault := compress.FoldWindow{
		ContextWindow:     8192,
		CompressThreshold: compress.DefaultCompressThreshold,
		KeepRecentTasks:   compress.DefaultKeepRecentTasks,
	}
	if got := defaultBundle.Consumers[0].(*compress.Consumer).Window(); got != wantDefault {
		t.Fatalf("default Build Window() = %+v, want %+v", got, wantDefault)
	}

	explicitBundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", ContextWindow: 8192}, map[string]any{
		"compress_threshold": 0.75,
		"keep_recent_tasks":  2,
	})
	if err != nil {
		t.Fatalf("compress Build with explicit params failed: %v", err)
	}
	if got := explicitBundle.Consumers[0].(*compress.Consumer).Window(); got != wantDefault {
		t.Fatalf("explicit Build Window() = %+v, want %+v", got, wantDefault)
	}

	validCases := []struct {
		name   string
		opts   []compress.Option
		env    plugin.ModuleEnv
		params map[string]any
		want   compress.FoldWindow
	}{
		{
			name:   "int threshold boundary and float64 integral keep",
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 4096},
			params: map[string]any{"compress_threshold": int(1), "keep_recent_tasks": float64(4)},
			want:   compress.FoldWindow{ContextWindow: 4096, CompressThreshold: 1, KeepRecentTasks: 4},
		},
		{
			name:   "int64 threshold and int64 keep",
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 4096},
			params: map[string]any{"compress_threshold": int64(1), "keep_recent_tasks": int64(3)},
			want:   compress.FoldWindow{ContextWindow: 4096, CompressThreshold: 1, KeepRecentTasks: 3},
		},
		{
			name:   "float32 threshold and json.Number keep",
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 4096},
			params: map[string]any{"compress_threshold": float32(0.5), "keep_recent_tasks": json.Number("5")},
			want:   compress.FoldWindow{ContextWindow: 4096, CompressThreshold: 0.5, KeepRecentTasks: 5},
		},
		{
			name:   "json.Number threshold",
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 2048},
			params: map[string]any{"compress_threshold": json.Number("0.625")},
			want:   compress.FoldWindow{ContextWindow: 2048, CompressThreshold: 0.625, KeepRecentTasks: compress.DefaultKeepRecentTasks},
		},
		{
			name:   "params without ContextWindow keep zero context window",
			env:    plugin.ModuleEnv{AgentID: "bot"},
			params: map[string]any{"compress_threshold": 0.6},
			want:   compress.FoldWindow{ContextWindow: 0, CompressThreshold: 0.6, KeepRecentTasks: compress.DefaultKeepRecentTasks},
		},
		{
			name:   "WithWindow kept when env and params unset",
			opts:   []compress.Option{compress.WithWindow(compress.FoldWindow{ContextWindow: 1024, CompressThreshold: 0.5, KeepRecentTasks: 3})},
			env:    plugin.ModuleEnv{AgentID: "bot"},
			params: nil,
			want:   compress.FoldWindow{ContextWindow: 1024, CompressThreshold: 0.5, KeepRecentTasks: 3},
		},
		{
			name:   "env ContextWindow overrides WithWindow context window",
			opts:   []compress.Option{compress.WithWindow(compress.FoldWindow{ContextWindow: 1024, CompressThreshold: 0.5, KeepRecentTasks: 3})},
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 8192},
			params: nil,
			want:   compress.FoldWindow{ContextWindow: 8192, CompressThreshold: 0.5, KeepRecentTasks: 3},
		},
		{
			name:   "params override WithWindow fields",
			opts:   []compress.Option{compress.WithWindow(compress.FoldWindow{ContextWindow: 1024, CompressThreshold: 0.5, KeepRecentTasks: 3})},
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 8192},
			params: map[string]any{"compress_threshold": 0.9, "keep_recent_tasks": 6},
			want:   compress.FoldWindow{ContextWindow: 8192, CompressThreshold: 0.9, KeepRecentTasks: 6},
		},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			m := compress.NewModule(store, tc.opts...)
			b, buildErr := m.Build(ctx, tc.env, tc.params)
			if buildErr != nil {
				t.Fatalf("Build failed: %v", buildErr)
			}
			got := b.Consumers[0].(*compress.Consumer).Window()
			if got != tc.want {
				t.Fatalf("Window() = %+v, want %+v", got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name    string
		env     plugin.ModuleEnv
		params  map[string]any
		wantSub string
	}{
		{name: "negative context window", env: plugin.ModuleEnv{ContextWindow: -1}, wantSub: "context_window"},
		{name: "unknown context_window param", params: map[string]any{"context_window": 4096}, wantSub: `unknown parameter "context_window"`},
		{name: "unknown key sorted first", params: map[string]any{"zeta": 1, "alpha": 2, "compress_threshold": "bad"}, wantSub: `unknown parameter "alpha"`},
		{name: "threshold zero", params: map[string]any{"compress_threshold": 0}, wantSub: "compress_threshold"},
		{name: "threshold negative", params: map[string]any{"compress_threshold": -0.1}, wantSub: "compress_threshold"},
		{name: "threshold above one", params: map[string]any{"compress_threshold": 1.01}, wantSub: "compress_threshold"},
		{name: "threshold int above one", params: map[string]any{"compress_threshold": 2}, wantSub: "compress_threshold"},
		{name: "threshold NaN", params: map[string]any{"compress_threshold": math.NaN()}, wantSub: "compress_threshold"},
		{name: "threshold Inf", params: map[string]any{"compress_threshold": math.Inf(1)}, wantSub: "compress_threshold"},
		{name: "threshold string", params: map[string]any{"compress_threshold": "half"}, wantSub: "compress_threshold"},
		{name: "threshold bool", params: map[string]any{"compress_threshold": true}, wantSub: "compress_threshold"},
		{name: "threshold nil", params: map[string]any{"compress_threshold": nil}, wantSub: "compress_threshold"},
		{name: "threshold json zero", params: map[string]any{"compress_threshold": json.Number("0")}, wantSub: "compress_threshold"},
		{name: "threshold json above one", params: map[string]any{"compress_threshold": json.Number("1.5")}, wantSub: "compress_threshold"},
		{name: "threshold json NaN", params: map[string]any{"compress_threshold": json.Number("NaN")}, wantSub: "compress_threshold"},
		{name: "threshold json invalid", params: map[string]any{"compress_threshold": json.Number("bad")}, wantSub: "compress_threshold"},
		{name: "keep zero", params: map[string]any{"keep_recent_tasks": 0}, wantSub: "keep_recent_tasks"},
		{name: "keep negative", params: map[string]any{"keep_recent_tasks": -2}, wantSub: "keep_recent_tasks"},
		{name: "keep fractional float", params: map[string]any{"keep_recent_tasks": 1.5}, wantSub: "keep_recent_tasks"},
		{name: "keep NaN", params: map[string]any{"keep_recent_tasks": math.NaN()}, wantSub: "keep_recent_tasks"},
		{name: "keep Inf", params: map[string]any{"keep_recent_tasks": math.Inf(1)}, wantSub: "keep_recent_tasks"},
		{name: "keep string", params: map[string]any{"keep_recent_tasks": "2"}, wantSub: "keep_recent_tasks"},
		{name: "keep bool", params: map[string]any{"keep_recent_tasks": true}, wantSub: "keep_recent_tasks"},
		{name: "keep nil", params: map[string]any{"keep_recent_tasks": nil}, wantSub: "keep_recent_tasks"},
		{name: "keep json fractional", params: map[string]any{"keep_recent_tasks": json.Number("1.5")}, wantSub: "keep_recent_tasks"},
		{name: "keep json zero", params: map[string]any{"keep_recent_tasks": json.Number("0")}, wantSub: "keep_recent_tasks"},
		{name: "keep json invalid", params: map[string]any{"keep_recent_tasks": json.Number("bad")}, wantSub: "keep_recent_tasks"},
		{name: "keep float64 overflows int64", params: map[string]any{"keep_recent_tasks": float64(math.MaxInt64)}, wantSub: "keep_recent_tasks"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, buildErr := mod.Build(ctx, tc.env, tc.params)
			if !errors.Is(buildErr, compress.ErrInvalidParams) {
				t.Fatalf("Build error = %v, want ErrInvalidParams", buildErr)
			}
			if !strings.Contains(buildErr.Error(), tc.wantSub) {
				t.Fatalf("Build error = %q, want substring %q", buildErr.Error(), tc.wantSub)
			}
		})
	}

	if _, err := compress.NewModule(nil).Build(ctx, plugin.ModuleEnv{}, nil); !errors.Is(err, compress.ErrNoStore) {
		t.Fatalf("Build with nil store error = %v, want ErrNoStore", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := mod.Build(canceled, plugin.ModuleEnv{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Build with canceled ctx error = %v, want context.Canceled", err)
	}
}
