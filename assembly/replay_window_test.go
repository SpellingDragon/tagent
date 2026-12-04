// The binding refresh of the held session windows: the run-level binding-window
// observer (stable plugin name replay-window) beside the declaration a
// publication put in service.
package assembly

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
)

// TestBindingChangeRefreshesHeldSessionWindows pins the window one attached session folds under once a binding change lands.
//
// - a booted host declaring context_window 4000 registers the attached session under that window
// - the reload of context_window 100 files one binding configuration change on the agent's chain
// - the window that same registration carries afterwards is the one the new declaration names, with no re-registration and no restart
//
// 契约: docs/wiki/platform/org-hot-reload.md#fingerprint
func TestBindingChangeRefreshesHeldSessionWindows(t *testing.T) {
	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	configPath := filepath.Join(root, "tagent.yaml")
	host := bootGenerationHost(t, configPath, generationDocument(root, provider.URL+"/v1", "    context_window: 4000\n"))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "user", SessionID: "session-window-refresh"}
	if turn := driveHostTurn(t, ctx, host, addr, "inv-window-refresh", windowTurnBody(0)); turn.Terminal != model.KindCompleted {
		t.Fatalf("the boot turn ended at %v (failure=%q), want it served", turn.Terminal, turn.Failure)
	}
	booted := heldReplayWindow(t, host.Run(), addr)
	if booted.ContextWindow != 4000 {
		t.Fatalf("the attached session registered the window %+v, want the 4000 its declaration names", booted)
	}

	rewriteGenerationDocument(t, configPath, generationDocument(root, provider.URL+"/v1", "    context_window: 100\n"))
	report, err := host.Reload(ctx)
	if err != nil {
		t.Fatalf("reload the moved context_window: %v", err)
	}
	binding, held := reloadChangeOfDimension(report.ConfigChanges, "user", event.ConfigChangeDimensionBinding)
	if !held || binding.Fact == "" {
		t.Fatalf("the reload of context_window filed %v, want one binding configuration change on the chain", report.ConfigChanges)
	}
	want := foldWindowOf(config.AgentSpec{ID: "user", ContextWindow: 100})
	if got := heldReplayWindow(t, host.Run(), addr); got != want {
		t.Fatalf("the held window of the attached session = %+v, want the %+v the binding change %s published", got, want, binding.Fact)
	}
}
