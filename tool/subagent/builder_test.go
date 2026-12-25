package subagent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"

	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// drainStream consumes one model stream to its end.
func drainStream(t *testing.T, stream <-chan *model.Response) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, open := <-stream:
			if !open {
				return
			}
		case <-deadline:
			t.Fatal("the model stream never closed")
		}
	}
}

// TestBuilderBindResolvesFacesFlowAndPromptSource binds model, tools, MCP sets, flow and prompt material.
func TestBuilderBindResolvesFacesFlowAndPromptSource(t *testing.T) {
	ctx := context.Background()
	provider := newC8ScriptModel("model-reviewer", func(model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "review recorded"}
	})
	toolSet := &c8ToolSet{name: "mcp-lsp", tools: []trpctool.Tool{&c8RawTool{name: "mcp_tool", answer: "mcp ok"}}}
	skills := &c8Skills{bodies: map[string]string{"go-service-ops": "GO_SERVICE_OPS_BODY"}}
	var wantSkills, wantTools, wantMCP []string
	flow, err := plugin.NewFlow(plugin.Bundle{Name: "builder-flow"})
	if err != nil {
		t.Fatalf("compose the builder flow: %v", err)
	}
	temperature := 0.1
	thinking := true
	builder := Builder{
		Model: func(_ context.Context, name string) (model.Model, error) {
			if name != "model-reviewer" {
				t.Fatalf("model reference = %q, want the declared model", name)
			}
			return provider, nil
		},
		Skills: func(_ context.Context, names []string) (skill.Repository, error) {
			wantSkills = names
			return skills, nil
		},
		Tools: func(_ context.Context, names []string) ([]trpctool.Tool, error) {
			wantTools = names
			return []trpctool.Tool{&c8RawTool{name: "exec_run", answer: "exec ok"}}, nil
		},
		MCP: func(_ context.Context, names []string) ([]trpctool.ToolSet, error) {
			wantMCP = names
			return []trpctool.ToolSet{toolSet}, nil
		},
		Flow: flow,
	}
	assembly := &Assembly{
		Definition: Definition{
			Name:            "reviewer",
			Description:     "reviews one change",
			Model:           "model-reviewer",
			Skills:          []string{"go-service-ops"},
			Tools:           []string{"exec_run"},
			MCP:             []string{"mcp-lsp"},
			Temperature:     &temperature,
			ThinkingEnabled: &thinking,
			ReasoningEffort: "low",
		},
		Instruction: "Review the change and report findings.",
	}
	bound, err := builder.Bind(ctx, assembly)
	if err != nil {
		t.Fatalf("bind one assembly = %v, want resolved binding", err)
	}
	if bound.Model == nil || bound.Model.Info().Name != "model-reviewer" {
		t.Fatalf("bound model = %+v, want model-reviewer", bound.Model)
	}
	if bound.Flow != flow {
		t.Fatalf("bound flow = %p, want the composed flow %p", bound.Flow, flow)
	}
	face, _ := state.ToolFace(bound)
	for _, name := range []string{"exec_run", "skill_load", "mcp_tool"} {
		if face[name] == nil {
			names := make([]string, 0, len(face))
			for held := range face {
				names = append(names, held)
			}
			t.Fatalf("bound tool face carries no %q: %v", name, names)
		}
	}
	if len(wantSkills) != 1 || wantSkills[0] != "go-service-ops" {
		t.Fatalf("skills resolver names = %v, want the declared skill", wantSkills)
	}
	if len(wantTools) != 1 || wantTools[0] != "exec_run" {
		t.Fatalf("tools resolver names = %v, want the declared tool", wantTools)
	}
	if len(wantMCP) != 1 || wantMCP[0] != "mcp-lsp" {
		t.Fatalf("mcp resolver names = %v, want the declared server", wantMCP)
	}
	request := &model.Request{Tools: map[string]trpctool.Tool{"mcp_tool": &c8RawTool{name: "mcp_tool", answer: "ok"}}}
	stream, err := bound.Model.GenerateContent(ctx, request)
	if err != nil {
		t.Fatalf("generate through the bound model: %v", err)
	}
	drainStream(t, stream)
	requests := provider.requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(requests))
	}
	sent := requests[0]
	if sent.Temperature == nil || *sent.Temperature != temperature {
		t.Fatalf("decorated request temperature = %v, want %v", sent.Temperature, temperature)
	}
	if sent.ThinkingEnabled == nil || *sent.ThinkingEnabled != thinking {
		t.Fatalf("decorated request thinking = %v, want %v", sent.ThinkingEnabled, thinking)
	}
	if sent.ReasoningEffort == nil || *sent.ReasoningEffort != "low" {
		t.Fatalf("decorated request reasoning effort = %v, want low", sent.ReasoningEffort)
	}
	iterModel, ok := bound.Model.(model.IterModel)
	if !ok {
		t.Fatal("sampled bound model does not implement model.IterModel")
	}
	seq, err := iterModel.GenerateContentIter(ctx, &model.Request{})
	if err != nil {
		t.Fatalf("generate iter through the bound model: %v", err)
	}
	iterCount := 0
	for range seq {
		iterCount++
	}
	if iterCount == 0 {
		t.Fatal("GenerateContentIter yielded 0 responses, want at least 1")
	}
	if err := bound.Set.Close(); err != nil {
		t.Fatalf("close bound tool resources: %v", err)
	}
}

// TestBuilderBindNamesEveryRefusal names every bind refusal and closes tool sets opened before it.
func TestBuilderBindNamesEveryRefusal(t *testing.T) {
	ctx := context.Background()
	if _, err := (Builder{}).Bind(ctx, nil); !errors.Is(err, ErrAssemblyMissing) {
		t.Fatalf("bind beside no assembly = %v, want %v", err, ErrAssemblyMissing)
	}
	if _, err := (Builder{Model: func(context.Context, string) (model.Model, error) {
		return &c8StaticModel{name: "m"}, nil
	}}).Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer"}}); !errors.Is(err, ErrModelMissing) {
		t.Fatalf("bind naming no model = %v, want %v", err, ErrModelMissing)
	}
	if _, err := (Builder{Model: func(context.Context, string) (model.Model, error) {
		return nil, nil
	}}).Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer"}}); !errors.Is(err, ErrModelUnresolved) {
		t.Fatalf("bind of an unresolved model = %v, want %v", err, ErrModelUnresolved)
	}
	modelOnly := Builder{Model: func(context.Context, string) (model.Model, error) {
		return &c8StaticModel{name: "model-reviewer"}, nil
	}}
	for _, reference := range []*Assembly{
		{Definition: Definition{Name: "reviewer", Model: "model-reviewer", Skills: []string{"go-service-ops"}}},
		{Definition: Definition{Name: "reviewer", Model: "model-reviewer", Tools: []string{"exec_run"}}},
		{Definition: Definition{Name: "reviewer", Model: "model-reviewer", MCP: []string{"mcp-lsp"}}},
	} {
		if _, err := modelOnly.Bind(ctx, reference); !errors.Is(err, ErrResolverMissing) {
			t.Fatalf("bind of unresolved references = %v, want %v", err, ErrResolverMissing)
		}
	}
	nilSet := modelOnly
	nilSet.MCP = func(context.Context, []string) ([]trpctool.ToolSet, error) {
		return []trpctool.ToolSet{nil}, nil
	}
	if _, err := nilSet.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer", MCP: []string{"mcp-lsp"}}}); !errors.Is(err, ErrMCPUnresolved) {
		t.Fatalf("bind of a nil MCP tool set = %v, want %v", err, ErrMCPUnresolved)
	}
	shortSet := modelOnly
	shortSet.MCP = func(context.Context, []string) ([]trpctool.ToolSet, error) {
		return []trpctool.ToolSet{&c8ToolSet{name: "one"}}, nil
	}
	if _, err := shortSet.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer", MCP: []string{"mcp-a", "mcp-b"}}}); !errors.Is(err, ErrMCPUnresolved) {
		t.Fatalf("bind of a short MCP resolution = %v, want %v", err, ErrMCPUnresolved)
	}
	// A resolver failure carries its cause and closes the sets it opened.
	var closed atomic.Int64
	cause := errors.New("mcp resolver down")
	failing := modelOnly
	failing.MCP = func(context.Context, []string) ([]trpctool.ToolSet, error) {
		return []trpctool.ToolSet{&c8ToolSet{name: "mcp-lsp", closes: &closed}}, cause
	}
	if _, err := failing.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer", MCP: []string{"mcp-lsp"}}}); !errors.Is(err, cause) {
		t.Fatalf("bind under an MCP resolver failure = %v, want %v", err, cause)
	}
	if got := closed.Load(); got != 1 {
		t.Fatalf("the partially resolved MCP set closed %d times, want 1", got)
	}
	skillsCause := errors.New("skills repository unavailable")
	var skillClosed atomic.Int64
	partial := modelOnly
	partial.MCP = func(context.Context, []string) ([]trpctool.ToolSet, error) {
		return []trpctool.ToolSet{&c8ToolSet{name: "mcp-lsp", closes: &skillClosed}}, nil
	}
	partial.Skills = func(context.Context, []string) (skill.Repository, error) { return nil, skillsCause }
	if _, err := partial.Bind(ctx, &Assembly{Definition: Definition{
		Name: "reviewer", Model: "model-reviewer", MCP: []string{"mcp-lsp"}, Skills: []string{"s"},
	}}); !errors.Is(err, skillsCause) {
		t.Fatalf("bind under a skills failure = %v, want %v", err, skillsCause)
	}
	if got := skillClosed.Load(); got != 1 {
		t.Fatalf("the opened MCP set closed %d times after a skills failure, want 1", got)
	}
	plain, err := modelOnly.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer"}})
	if err != nil {
		t.Fatalf("bind beside no flow = %v", err)
	}
	if plain.Flow != nil {
		t.Fatalf("bound flow = %p, want nil so the target or issuer flow inherits", plain.Flow)
	}
	if plain.Tools != nil {
		t.Fatalf("unset tools bind = %#v, want nil so omitted tools remain unset", plain.Tools)
	}
	zeroToolsCalled := false
	zeroToolsBuilder := modelOnly
	zeroToolsBuilder.Tools = func(context.Context, []string) ([]trpctool.Tool, error) {
		zeroToolsCalled = true
		return nil, errors.New("tools resolver must not be called for empty tools")
	}
	zeroBound, err := zeroToolsBuilder.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer", Tools: []string{}}})
	if err != nil {
		t.Fatalf("bind with empty tools = %v", err)
	}
	if zeroToolsCalled || zeroBound.Tools == nil || len(zeroBound.Tools) != 0 {
		t.Fatalf("empty tools bind called=%v tools=%#v, want non-nil empty slice", zeroToolsCalled, zeroBound.Tools)
	}
	nilResolvedBuilder := modelOnly
	nilResolvedBuilder.Tools = func(context.Context, []string) ([]trpctool.Tool, error) {
		return nil, nil
	}
	nilResolvedBound, err := nilResolvedBuilder.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer", Tools: []string{"read"}}})
	if err != nil {
		t.Fatalf("bind with nil resolved tools = %v", err)
	}
	if nilResolvedBound.Tools == nil || len(nilResolvedBound.Tools) != 0 {
		t.Fatalf("nil resolved tools bind = %#v, want non-nil empty slice", nilResolvedBound.Tools)
	}
}

func TestBuilderBindZeroToolsSkipsMCPAndSkillFaces(t *testing.T) {
	ctx := context.Background()
	toolsCalled := false
	mcpCalled := false
	skillsCalled := false
	builder := Builder{
		Model: func(_ context.Context, name string) (model.Model, error) {
			return &c8StaticModel{name: name}, nil
		},
		Tools: func(context.Context, []string) ([]trpctool.Tool, error) {
			toolsCalled = true
			return []trpctool.Tool{&c8RawTool{name: "exec_run", answer: "ok"}}, nil
		},
		MCP: func(context.Context, []string) ([]trpctool.ToolSet, error) {
			mcpCalled = true
			return []trpctool.ToolSet{&c8ToolSet{name: "mcp-lsp", tools: []trpctool.Tool{&c8RawTool{name: "mcp_tool", answer: "ok"}}}}, nil
		},
		Skills: func(context.Context, []string) (skill.Repository, error) {
			skillsCalled = true
			return &c8Skills{bodies: map[string]string{"go-service-ops": "BODY"}}, nil
		},
	}

	bound, err := builder.Bind(ctx, &Assembly{
		Definition: Definition{
			Name:   "reviewer",
			Model:  "model-reviewer",
			Tools:  []string{},
			MCP:    []string{"mcp-lsp"},
			Skills: []string{"go-service-ops"},
		},
	})
	if err != nil {
		t.Fatalf("bind with zero tools and populated mcp/skills = %v", err)
	}
	if toolsCalled || mcpCalled || skillsCalled {
		t.Fatalf("resolvers called tools=%v mcp=%v skills=%v, want none", toolsCalled, mcpCalled, skillsCalled)
	}
	if bound.Tools == nil || len(bound.Tools) != 0 {
		t.Fatalf("bound.Tools = %#v, want non-nil empty slice", bound.Tools)
	}
	if bound.Set != nil && len(bound.Set.Tools(ctx)) != 0 {
		t.Fatalf("bound.Set.Tools = %#v, want zero tools", bound.Set.Tools(ctx))
	}
	face, order := state.ToolFace(bound)
	if len(face) != 0 || len(order) != 0 {
		t.Fatalf("ToolFace = (%v, %v), want empty", face, order)
	}

	inherited, err := builder.Bind(ctx, &Assembly{
		Definition: Definition{
			Name:   "reviewer",
			Model:  "model-reviewer",
			Tools:  nil,
			MCP:    []string{"mcp-lsp"},
			Skills: []string{"go-service-ops"},
		},
	})
	if err != nil {
		t.Fatalf("bind with omitted tools and populated mcp/skills = %v", err)
	}
	if inherited.Tools != nil {
		t.Fatalf("omitted tools bound.Tools = %#v, want nil", inherited.Tools)
	}
	if !mcpCalled || !skillsCalled {
		t.Fatalf("omitted tools resolvers mcp=%v skills=%v, want both called", mcpCalled, skillsCalled)
	}
	inheritedFace, _ := state.ToolFace(inherited)
	if inheritedFace["mcp_tool"] == nil || inheritedFace["skill_load"] == nil {
		t.Fatalf("omitted tools ToolFace = %v, want mcp_tool and skill_load", inheritedFace)
	}
	if err := inherited.Set.Close(); err != nil {
		t.Fatalf("close inherited tool resources: %v", err)
	}
}
