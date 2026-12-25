package prompts_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/resources/prompts"
)

// TestEmbeddedTemplatesLookupAndNames verifies exact, stem, builtin prefix, traversal refusal, and slice isolation.
func TestEmbeddedTemplatesLookupAndNames(t *testing.T) {
	names := prompts.Names()
	if len(names) < 11 {
		t.Fatalf("Names() count = %d, want at least 11 embedded markdown templates", len(names))
	}
	if !slices.IsSorted(names) {
		t.Fatalf("Names() is not sorted: %v", names)
	}
	for _, want := range []string{"meditation.md", "final_round.md", "action_agent.md", "action_tool_desc.md"} {
		if !slices.Contains(names, want) {
			t.Fatalf("Names() = %v, missing %q", names, want)
		}
	}

	names[0] = "mutated.md"
	again := prompts.Names()
	if again[0] == "mutated.md" {
		t.Fatalf("Names() returned a shared backing slice")
	}

	base, ok := prompts.Lookup("meditation.md")
	if !ok || strings.TrimSpace(base) == "" {
		t.Fatalf("Lookup(meditation.md) = (%d bytes, %v), want non-empty template", len(base), ok)
	}
	for _, ref := range []string{"meditation", "builtin:meditation", "builtin:meditation.md", " builtin:meditation "} {
		got, found := prompts.Lookup(ref)
		if !found || got != base {
			t.Fatalf("Lookup(%q) = (%d bytes, %v), want exact match with meditation.md", ref, len(got), found)
		}
		if gotMust := prompts.MustLookup(ref); gotMust != base {
			t.Fatalf("MustLookup(%q) mismatch", ref)
		}
	}

	if name, isBuiltin := prompts.ParseBuiltin("builtin:final_round"); !isBuiltin || name != "final_round" {
		t.Fatalf("ParseBuiltin(builtin:final_round) = (%q, %v), want (final_round, true)", name, isBuiltin)
	}
	if _, isBuiltin := prompts.ParseBuiltin("AGENTS.md"); isBuiltin {
		t.Fatalf("ParseBuiltin(AGENTS.md) reported builtin unexpectedly")
	}

	for _, bad := range []string{"", "builtin:", "../prompts/meditation.md", "sub/meditation.md", `a\b.md`, "missing.md", "builtin:no_such_template"} {
		if _, found := prompts.Lookup(bad); found {
			t.Fatalf("Lookup(%q) unexpectedly succeeded", bad)
		}
	}

	knowledgePrompt := prompts.MustLookup("builtin:knowledge_agent")
	for _, want := range []string{"file.base_dir", "mcp_discover"} {
		if !strings.Contains(knowledgePrompt, want) {
			t.Errorf("builtin:knowledge_agent missing %q", want)
		}
	}
	for _, forbidden := range []string{"web-search-prime", "duckduckgo_search", "does NOT accept absolute paths"} {
		if strings.Contains(knowledgePrompt, forbidden) {
			t.Errorf("builtin:knowledge_agent still contains stale instruction %q", forbidden)
		}
	}

	actionDesc := prompts.MustLookup("builtin:action_tool_desc")
	if !strings.Contains(actionDesc, "file.base_dir") {
		t.Errorf("builtin:action_tool_desc missing file.base_dir")
	}
	if strings.Contains(actionDesc, "sandboxed file tools") {
		t.Errorf("builtin:action_tool_desc still contains stale phrase sandboxed file tools")
	}

	defer func() {
		recovered := recover()
		if recovered == nil {
			t.Fatalf("MustLookup(builtin:no_such_template) returned without panic")
		}
		if !strings.Contains(recovered.(string), "no_such_template") {
			t.Fatalf("MustLookup panic = %v, want template name included", recovered)
		}
	}()
	_ = prompts.MustLookup("builtin:no_such_template")
}
