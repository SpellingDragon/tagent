package compress_test

import (
	"context"
	"errors"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// TestCompressSingleChannelConsumerAndWindowResolver pins single-channel compress consumer and refusal of dual-track with window keys.
func TestCompressSingleChannelConsumerAndWindowResolver(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	mod := compress.NewModule(store)
	bundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: event.AgentID("bot")}, nil)
	if err != nil {
		t.Fatalf("compress Build with empty params failed: %v", err)
	}
	if len(bundle.FactObservers) != 0 {
		t.Fatalf("compress FactObservers = %d, want 0", len(bundle.FactObservers))
	}
	if len(bundle.Consumers) != 1 {
		t.Fatalf("compress Consumers = %d, want 1", len(bundle.Consumers))
	}
	for _, key := range []string{"context_window", "compress_threshold", "keep_recent_tasks"} {
		if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, map[string]any{key: 4096}); !errors.Is(err, compress.ErrInvalidParams) {
			t.Fatalf("compress Build(%s) error = %v, want ErrInvalidParams", key, err)
		}
	}
}
