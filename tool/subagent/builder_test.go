package subagent

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"

	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// recordingCapture is the agent.Capture stand-in of the builder tests: it
// records every snapshot, attempt and seal call it receives.
type recordingCapture struct {
	mu          sync.Mutex
	snapshots   []event.DecisionID
	models      []string
	visible     [][]string
	records     []event.AttemptID
	seals       int
	snapshotErr error
	recordErr   error
	sealErr     error
}

// Snapshot records the fixed view of one decision.
func (c *recordingCapture) Snapshot(_ context.Context, decisionID event.DecisionID, modelName, _ string, visibleTools, _ []string, _ model.Request) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snapshots = append(c.snapshots, decisionID)
	c.models = append(c.models, modelName)
	c.visible = append(c.visible, append([]string(nil), visibleTools...))
	return c.snapshotErr
}

// Record records the attempt admitted beside one response.
func (c *recordingCapture) Record(_ context.Context, attemptID event.AttemptID, _ event.DecisionID, _ event.EpisodeID, _ model.Outcome) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, attemptID)
	return c.recordErr
}

// Seal records one turn seal.
func (c *recordingCapture) Seal(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seals++
	return c.sealErr
}

// snapshotCount reports how many snapshots were fixed.
func (c *recordingCapture) snapshotCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.snapshots)
}

// recordCount reports how many attempts were recorded.
func (c *recordingCapture) recordCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.records)
}

// sealCount reports how many seals ran.
func (c *recordingCapture) sealCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seals
}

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

// TestBuilderBindResolvesFacesFlowAndCapture binds model, tools, MCP sets, flow and capture material.
func TestBuilderBindResolvesFacesFlowAndCapture(t *testing.T) {
	ctx := context.Background()
	provider := newC8ScriptModel("model-reviewer", func(model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "review recorded"}
	})
	capture := &recordingCapture{}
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
		Flow:    flow,
		Capture: capture,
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
	if got := capture.snapshotCount(); got != 1 {
		t.Fatalf("capture snapshots = %d, want 1 per model call", got)
	}
	if got := capture.recordCount(); got != 1 {
		t.Fatalf("capture records = %d, want 1 per model call", got)
	}
	capture.mu.Lock()
	seenModel := capture.models[0]
	seenVisible := append([]string(nil), capture.visible[0]...)
	capture.mu.Unlock()
	if seenModel != "model-reviewer" {
		t.Fatalf("capture snapshot model = %q, want model-reviewer", seenModel)
	}
	if len(seenVisible) != 1 || seenVisible[0] != "mcp_tool" {
		t.Fatalf("capture snapshot visible tools = %v, want the request tool name mcp_tool", seenVisible)
	}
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
	builder.sealCapture(ctx)
	if got := capture.sealCount(); got != 1 {
		t.Fatalf("capture seals = %d, want 1 after the delegated turn", got)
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
	if plain.Flow == nil {
		t.Fatal("bound flow = nil, want a composed flow carrying no hooks")
	}
}

// TestCaptureFailuresNeverReachTheDelegateDecision keeps capture failures away from the delegated model decision.
func TestCaptureFailuresNeverReachTheDelegateDecision(t *testing.T) {
	ctx := context.Background()
	provider := newC8ScriptModel("model-reviewer", func(model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "answered"}
	})
	capture := &recordingCapture{
		snapshotErr: errors.New("snapshot refused"),
		recordErr:   errors.New("record refused"),
		sealErr:     errors.New("seal refused"),
	}
	builder := Builder{
		Model:   func(context.Context, string) (model.Model, error) { return provider, nil },
		Capture: capture,
	}
	bound, err := builder.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer"}})
	if err != nil {
		t.Fatalf("bind with a failing capture = %v", err)
	}
	stream, err := bound.Model.GenerateContent(ctx, &model.Request{})
	if err != nil {
		t.Fatalf("generate under a failing capture = %v, want the model stream", err)
	}
	drainStream(t, stream)
	if got := provider.requests(); len(got) != 1 {
		t.Fatalf("provider requests = %d, want the model call served once", len(got))
	}
	builder.sealCapture(ctx)
	if got := capture.sealCount(); got != 1 {
		t.Fatalf("capture seals = %d, want the seal attempted once", got)
	}
}
