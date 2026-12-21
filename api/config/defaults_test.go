package config

import (
	"context"
	"testing"
)

// TestContextWindowLeavesTopLevelDefaultsEmpty pins that context_window leaves top-level defaults empty.
//
// - context_window alone does not synthesize plugin mounts or retired top-level fold fields
// - an omitted file kind still defaults to prompt
func TestContextWindowLeavesTopLevelDefaultsEmpty(t *testing.T) {
	body := "entry: main\nagents:\n  - id: main\n    context_window: 4096\n  - id: bare\n"
	decl, err := decodeConfigFile(context.Background(), writeConfigSource(t, "org.yaml", body))
	if err != nil {
		t.Fatalf("decodeConfigFile over context_window = %v, want success", err)
	}
	if decl.Agents[0].ContextWindow != 4096 {
		t.Fatalf("context_window = %d, want 4096", decl.Agents[0].ContextWindow)
	}
	if decl.Agents[0].Plugins != nil {
		t.Fatalf("plugins = %+v, want nil (defaults pass must not synthesize plugin mounts)", decl.Agents[0].Plugins)
	}
	if decl.Agents[1].ContextWindow != 0 {
		t.Fatalf("bare context_window = %d, want 0", decl.Agents[1].ContextWindow)
	}

	withFile := &Declaration{
		Entry: "main",
		Agents: []AgentSpec{
			{ID: "main", Files: []FileRef{{Path: "PROMPT.md"}}},
		},
	}
	applyDefaults(withFile)
	if got := withFile.Agents[0].Files[0].Kind; got != FileKindPrompt {
		t.Fatalf("defaulted file kind = %q, want %q", got, FileKindPrompt)
	}
}
