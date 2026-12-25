package subagent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestExplicitParamsAssembly pins inheritance, literal prompt handling, empty list clearing, and static graph cycle checks.
//   - description, model, instruction and name lists are inherited when undeclared
//   - declared fields override the parent's field of the same name
//   - an explicitly empty list clears the parent's list instead of inheriting it
//   - a path-shaped prompt is kept verbatim as literal text without reading disk
//   - missing source and missing name are refused by name
func TestExplicitParamsAssembly(t *testing.T) {
	ctx := context.Background()

	t.Run("undeclared fields inherit the parent", func(t *testing.T) {
		parent := parentAssembly()
		got, err := assembleWithBase(ctx, parent, "", Source{Explicit: &Definition{Name: "child"}})
		if err != nil {
			t.Fatalf("assemble = %v, want the parent fields", err)
		}
		if got.Name != "child" {
			t.Fatalf("name = %q, want the declared child name", got.Name)
		}
		if got.Description != "parent description" || got.Model != "parent-model" {
			t.Fatalf("description/model = %q/%q, want the parent values", got.Description, got.Model)
		}
		if got.Instruction != "parent instruction" {
			t.Fatalf("instruction = %q, want the parent instruction", got.Instruction)
		}
		requireNames(t, "skills", got.Skills, []string{"p-skill"})
		requireNames(t, "tools", got.Tools, []string{"p-tool", "c-tool"})
		requireNames(t, "mcp", got.MCP, []string{"p-mcp"})
		got.Skills[0] = "changed"
		if parent.Skills[0] != "p-skill" {
			t.Fatalf("parent skills = %v, want the inherited list to be a copy", parent.Skills)
		}
	})

	t.Run("declared fields override the parent directly", func(t *testing.T) {
		src := Source{Explicit: &Definition{
			Name:        "child",
			Description: "child description",
			Model:       "child-model",
			Prompt:      "child instruction",
			Skills:      []string{"c-skill"},
			Tools:       []string{"c-tool", "extra-tool"},
			MCP:         []string{"c-mcp"},
			MaxTokens:   4096,
		}}
		got, err := assembleWithBase(ctx, parentAssembly(), "", src)
		if err != nil {
			t.Fatalf("assemble = %v, want the declared fields", err)
		}
		if got.Description != "child description" || got.Model != "child-model" || got.Instruction != "child instruction" {
			t.Fatalf("description/model/instruction = %q/%q/%q, want the declared values", got.Description, got.Model, got.Instruction)
		}
		if got.MaxTokens != 4096 {
			t.Fatalf("max_tokens = %d, want 4096", got.MaxTokens)
		}
		requireNames(t, "skills", got.Skills, []string{"c-skill"})
		requireNames(t, "tools", got.Tools, []string{"c-tool", "extra-tool"})
		requireNames(t, "mcp", got.MCP, []string{"c-mcp"})
	})

	t.Run("empty tools clears inherited tools skills and mcp", func(t *testing.T) {
		src := Source{Explicit: &Definition{Name: "child", Tools: []string{}}}
		got, err := assembleWithBase(ctx, parentAssembly(), "", src)
		if err != nil {
			t.Fatalf("assemble = %v, want cleared lists", err)
		}
		if got.Tools == nil || len(got.Tools) != 0 {
			t.Fatalf("tools = %v, want an empty list rather than the parent's", got.Tools)
		}
		if got.Skills == nil || len(got.Skills) != 0 {
			t.Fatalf("skills = %v, want an empty list rather than the parent's", got.Skills)
		}
		if got.MCP == nil || len(got.MCP) != 0 {
			t.Fatalf("mcp = %v, want an empty list rather than the parent's", got.MCP)
		}
	})

	t.Run("empty skills with omitted tools clears only skills", func(t *testing.T) {
		src := Source{Explicit: &Definition{Name: "child", Skills: []string{}}}
		got, err := assembleWithBase(ctx, parentAssembly(), "", src)
		if err != nil {
			t.Fatalf("assemble = %v, want cleared skills and inherited tools/mcp", err)
		}
		if got.Skills == nil || len(got.Skills) != 0 {
			t.Fatalf("skills = %v, want an empty list rather than the parent's", got.Skills)
		}
		requireNames(t, "tools", got.Tools, []string{"p-tool", "c-tool"})
		requireNames(t, "mcp", got.MCP, []string{"p-mcp"})
	})

	t.Run("non-empty tools preserves inherited skills and mcp", func(t *testing.T) {
		src := Source{Explicit: &Definition{Name: "child", Tools: []string{"c-tool"}}}
		got, err := assembleWithBase(ctx, parentAssembly(), "", src)
		if err != nil {
			t.Fatalf("assemble = %v, want overridden tools with inherited skills/mcp", err)
		}
		requireNames(t, "tools", got.Tools, []string{"c-tool"})
		requireNames(t, "skills", got.Skills, []string{"p-skill"})
		requireNames(t, "mcp", got.MCP, []string{"p-mcp"})
	})

	t.Run("omitted tools with empty base tools preserves explicit mcp", func(t *testing.T) {
		base := &Assembly{Definition: Definition{Name: "parent", Model: "parent-model", Tools: []string{}}}
		src := Source{Explicit: &Definition{Name: "child", MCP: []string{"c-mcp"}}}
		got, err := assembleWithBase(ctx, base, "", src)
		if err != nil {
			t.Fatalf("assemble = %v", err)
		}
		if got.Tools != nil {
			t.Fatalf("tools = %#v, want nil when omitted beside explicit mcp", got.Tools)
		}
		requireNames(t, "mcp", got.MCP, []string{"c-mcp"})
	})

	t.Run("path-shaped prompts stay literal text without reading disk", func(t *testing.T) {
		secretPath := filepath.Join(t.TempDir(), "secret.md")
		if err := os.WriteFile(secretPath, []byte("TOP_SECRET_DISK_CONTENT"), 0o600); err != nil {
			t.Fatalf("write secret file = %v", err)
		}
		for _, prompt := range []string{"./secret.md", "../etc/passwd", "/etc/hosts", secretPath} {
			got, err := assembleWithBase(ctx, nil, "", Source{Explicit: &Definition{Name: "child", Prompt: prompt}})
			if err != nil {
				t.Fatalf("assemble literal prompt %q = %v", prompt, err)
			}
			if got.Instruction != prompt {
				t.Fatalf("instruction = %q, want literal %q without disk read", got.Instruction, prompt)
			}
		}
	})

	t.Run("no source is refused", func(t *testing.T) {
		got, err := assembleWithBase(ctx, parentAssembly(), "", Source{})
		requireRefusal(t, err, ErrSourceMissing)
		if got != nil {
			t.Fatalf("assembly = %+v, want none without a source", got)
		}
	})

	t.Run("a missing name is refused and never inherited", func(t *testing.T) {
		got, err := assembleWithBase(ctx, parentAssembly(), "", Source{Explicit: &Definition{Model: "child-model"}})
		requireRefusal(t, err, ErrNameMissing)
		if got != nil {
			t.Fatalf("assembly = %+v, want none without a name", got)
		}
	})
}

// TestValidateDelegationGraph detects self-loops and multi-hop cycles deterministically.
func TestValidateDelegationGraph(t *testing.T) {
	if err := ValidateDelegationGraph(map[string][]string{
		"a": {"b", "c"},
		"b": {"d"},
		"c": {"d"},
	}); err != nil {
		t.Fatalf("acyclic graph rejected: %v", err)
	}
	requireRefusal(t, ValidateDelegationGraph(map[string][]string{
		"a": {"a"},
	}), ErrDelegationCycle)
	requireRefusal(t, ValidateDelegationGraph(map[string][]string{
		"a": {"b"},
		"b": {"c"},
		"c": {"a"},
	}), ErrDelegationCycle)
}

// parentAssembly returns the parent every inheritance case resolves against.
func parentAssembly() *Assembly {
	return &Assembly{
		Definition: Definition{
			Name:        "parent",
			Description: "parent description",
			Model:       "parent-model",
			Skills:      []string{"p-skill"},
			Tools:       []string{"p-tool", "c-tool"},
			MCP:         []string{"p-mcp"},
		},
		Instruction: "parent instruction",
	}
}

// requireRefusal fails unless err unwraps to want.
func requireRefusal(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("refusal = %v, want %v", err, want)
	}
}

// requireNames fails unless got holds exactly the names want lists in order.
func requireNames(t *testing.T, field string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", field, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s = %v, want %v", field, got, want)
		}
	}
}
