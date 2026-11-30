// 契约: docs/wiki/agent/agent-architecture.md#request-budget
package config

import (
	"context"
	"testing"
)

// TestFoldDefaultsFollowTheContextWindow pins that a declaration naming only its context window takes the fold defaults.
//
//   - an agent naming no fold setting reads the declaration share and the declared recent count
//   - an agent naming no window takes neither: no fold is due under a window it never declared
//
// 契约: docs/wiki/agent/agent-architecture.md#request-budget
func TestFoldDefaultsFollowTheContextWindow(t *testing.T) {
	body := "entry: main\nagents:\n  - id: main\n    context_window: 4096\n  - id: bare\n"
	decl, err := decodeConfigFile(context.Background(), writeConfigSource(t, "org.yaml", body))
	if err != nil {
		t.Fatalf("decodeConfigFile over an undeclared threshold = %v, want the defaults read", err)
	}
	folded := decl.Agents[0]
	if folded.CompressThreshold != DefaultCompressThreshold || folded.KeepRecentTasks != DefaultKeepRecentTasks {
		t.Fatalf("fold settings = threshold %v, recent %d, want the declaration defaults %v and %d",
			folded.CompressThreshold, folded.KeepRecentTasks, DefaultCompressThreshold, DefaultKeepRecentTasks)
	}
	bare := decl.Agents[1]
	if bare.CompressThreshold != 0 || bare.KeepRecentTasks != 0 {
		t.Fatalf("fold settings beside no window = threshold %v, recent %d, want both left at zero",
			bare.CompressThreshold, bare.KeepRecentTasks)
	}
}
