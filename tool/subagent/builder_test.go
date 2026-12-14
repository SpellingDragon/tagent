// 契约: docs/wiki/agent/agent-architecture.md#subagent-loop
package subagent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/tool/knowledge"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// TestAssembledAgentServes holds Builder.Bind resolution and isomorphic delegated turns:
// - Builder.Bind resolves the declared model, skills, tools and MCP tool sets through injected resolvers
// - an assembled subagent turn runs through NewTool and the resident runtime/agent loop with its instruction and input
// - a turn carrying a handoff admits its task beside the request without building a private envelope block
// - a turn carrying no handoff hands the request alone
// - a missing assembly, missing model, unresolved model and missing resolver are refused by name
// 契约: docs/wiki/agent/agent-architecture.md#subagent-loop
func TestAssembledAgentServes(t *testing.T) {
	ctx := context.Background()

	t.Run("one turn runs on the resolved model with the resolved references", func(t *testing.T) {
		provider := &serveModel{name: "model-reviewer", answer: "review recorded"}
		var skills, tools, mcp []string
		builder := Builder{
			Model: func(_ context.Context, name string) (trpcmodel.Model, error) {
				if name != "model-reviewer" {
					t.Fatalf("model reference = %q, want the declared model", name)
				}
				return provider, nil
			},
			Skills: func(_ context.Context, names []string) (skill.Repository, error) {
				skills = names
				return serveSkills{}, nil
			},
			Tools: func(_ context.Context, names []string) ([]trpctool.Tool, error) {
				tools = names
				return []trpctool.Tool{serveTool{name: "exec_run"}}, nil
			},
			MCP: func(_ context.Context, names []string) ([]trpctool.ToolSet, error) {
				mcp = names
				return []trpctool.ToolSet{serveToolSet{name: "mcp-lsp"}}, nil
			},
		}
		assembly := &Assembly{
			Definition: Definition{
				Name:        "reviewer",
				Description: "reviews one change",
				Model:       "model-reviewer",
				Skills:      []string{"go-service-ops"},
				Tools:       []string{"exec_run"},
				MCP:         []string{"mcp-lsp"},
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
		face, _ := state.ToolFace(bound)
		if face["exec_run"] == nil {
			t.Fatalf("bound tool face carries no exec_run: %+v", face)
		}
		if face[knowledge.SkillLoadToolName] == nil {
			t.Fatalf("bound tool face carries no %q: %+v", knowledge.SkillLoadToolName, face)
		}
		if bound.Set != nil {
			_ = bound.Set.Close()
		}
		requireNames(t, "skills", skills, []string{"go-service-ops"})
		requireNames(t, "tools", tools, []string{"exec_run"})
		requireNames(t, "mcp", mcp, []string{"mcp-lsp"})

		delegation := &stubDelegation{receipt: task.AdmissionReceipt{
			CallID:   "call-review",
			TaskID:   "task-review",
			Accepted: true,
			Kind:     task.AdmissionFresh,
		}}
		attachResidentWorker(t, delegation)
		bindings := state.NewBindings()
		holdBinding(t, bindings, event.Address{AgentID: "agent-caller", SessionID: "session-caller"})
		tool, _, err := NewTool(ToolOptions{
			Parent:     &Assembly{Definition: Definition{Description: "the caller", Model: "model-caller"}},
			Builder:    builder,
			Delegation: delegation,
			Bindings:   bindings,
		})
		if err != nil {
			t.Fatalf("construct call_subagent tool: %v", err)
		}
		out := callTool(t, tool, map[string]any{
			"name":        "reviewer",
			"description": "reviews one change",
			"model":       "model-reviewer",
			"prompt":      "Review the change and report findings.",
			"skills":      []string{"go-service-ops"},
			"tools":       []string{"exec_run"},
			"mcp":         []string{"mcp-lsp"},
			"input":       "the change under review",
		})
		if _, ok := out.(task.AdmissionReceipt); !ok {
			t.Fatalf("call result = %#v, want admission receipt", out)
		}
		waitCompletions(t, delegation, 1)
		requests := provider.recorded()
		if len(requests) != 1 {
			t.Fatalf("model requests = %d, want exactly one turn", len(requests))
		}
		if !carriesInstruction(requests[0], "Review the change and report findings.") {
			t.Fatalf("model request carries no instruction: %+v", requests[0].Messages)
		}
		if !carriesContent(requests[0], "the change under review") {
			t.Fatalf("model request carries no input: %+v", requests[0].Messages)
		}
		if got := delegation.terminals(); len(got) != 1 || got[0] != task.StatusSettled {
			t.Fatalf("delegated terminals = %v, want settled", got)
		}
	})

	t.Run("a turn carrying a handoff admits its task beside the request", func(t *testing.T) {
		provider := &serveModel{name: "model-reviewer", answer: "review recorded"}
		delegation := &stubDelegation{receipt: task.AdmissionReceipt{
			CallID:   "call-review",
			TaskID:   "task-handoff",
			Accepted: true,
			Kind:     task.AdmissionFresh,
		}}
		attachResidentWorker(t, delegation)
		bindings := state.NewBindings()
		holdBinding(t, bindings, event.Address{AgentID: "agent-caller", SessionID: "session-caller"})
		tool, _, err := NewTool(ToolOptions{
			Parent: &Assembly{Definition: Definition{Description: "the caller", Model: "model-caller"}},
			Builder: Builder{Model: func(context.Context, string) (trpcmodel.Model, error) {
				return provider, nil
			}},
			Delegation: delegation,
			Bindings:   bindings,
		})
		if err != nil {
			t.Fatalf("construct call_subagent tool: %v", err)
		}
		out := callTool(t, tool, map[string]any{
			"name":   "reviewer",
			"model":  "model-reviewer",
			"prompt": "Review the change.",
			"input":  "the change under review",
			"handoff": map[string]any{
				"intent":      "review the change",
				"constraints": []string{"every finding names a file"},
			},
		})
		if _, ok := out.(task.AdmissionReceipt); !ok {
			t.Fatalf("call result = %#v, want admission receipt", out)
		}
		waitCompletions(t, delegation, 1)
		requests := provider.recorded()
		if len(requests) != 1 {
			t.Fatalf("model requests = %d, want exactly one turn", len(requests))
		}
		if !carriesContent(requests[0], "the change under review") {
			t.Fatalf("model request carries no input: %+v", requests[0].Messages)
		}
		if content := requestContent(requests[0]); strings.Contains(content, "[handoff envelope]") {
			t.Fatalf("model request carries retired handoff block: %q", content)
		}
	})

	t.Run("a turn carrying no handoff hands the request alone", func(t *testing.T) {
		provider := &serveModel{name: "model-reviewer", answer: "review recorded"}
		delegation := &stubDelegation{receipt: task.AdmissionReceipt{
			CallID:   "call-review",
			TaskID:   "task-plain",
			Accepted: true,
			Kind:     task.AdmissionFresh,
		}}
		attachResidentWorker(t, delegation)
		bindings := state.NewBindings()
		holdBinding(t, bindings, event.Address{AgentID: "agent-caller", SessionID: "session-caller"})
		tool, _, err := NewTool(ToolOptions{
			Parent: &Assembly{Definition: Definition{Description: "the caller", Model: "model-caller"}},
			Builder: Builder{Model: func(context.Context, string) (trpcmodel.Model, error) {
				return provider, nil
			}},
			Delegation: delegation,
			Bindings:   bindings,
		})
		if err != nil {
			t.Fatalf("construct call_subagent tool: %v", err)
		}
		out := callTool(t, tool, map[string]any{
			"name":   "reviewer",
			"model":  "model-reviewer",
			"prompt": "Review the change.",
			"input":  "the change under review",
		})
		if _, ok := out.(task.AdmissionReceipt); !ok {
			t.Fatalf("call result = %#v, want admission receipt", out)
		}
		waitCompletions(t, delegation, 1)
		requests := provider.recorded()
		if len(requests) != 1 {
			t.Fatalf("model requests = %d, want exactly one turn", len(requests))
		}
		if content := requestContent(requests[0]); strings.Contains(content, "[handoff envelope]") {
			t.Fatalf("model request carries a handoff block the turn did not declare: %q", content)
		}
		if !carriesContent(requests[0], "the change under review") {
			t.Fatalf("model request carries no input: %+v", requests[0].Messages)
		}
	})

	t.Run("an assembly naming no model is refused", func(t *testing.T) {
		builder := Builder{Model: func(context.Context, string) (trpcmodel.Model, error) {
			return &serveModel{}, nil
		}}
		_, err := builder.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer"}})
		requireRefusal(t, err, ErrModelMissing)
	})

	t.Run("a model reference resolving to no model is refused", func(t *testing.T) {
		builder := Builder{Model: func(context.Context, string) (trpcmodel.Model, error) { return nil, nil }}
		_, err := builder.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer"}})
		requireRefusal(t, err, ErrModelUnresolved)
	})

	t.Run("a declared reference list with no resolver is refused", func(t *testing.T) {
		builder := Builder{Model: func(context.Context, string) (trpcmodel.Model, error) {
			return &serveModel{}, nil
		}}
		for _, assembly := range []*Assembly{
			{Definition: Definition{Name: "reviewer", Model: "model-reviewer", Skills: []string{"go-service-ops"}}},
			{Definition: Definition{Name: "reviewer", Model: "model-reviewer", Tools: []string{"exec_run"}}},
			{Definition: Definition{Name: "reviewer", Model: "model-reviewer", MCP: []string{"mcp-lsp"}}},
		} {
			_, err := builder.Bind(ctx, assembly)
			requireRefusal(t, err, ErrResolverMissing)
		}
	})

	t.Run("a bind with no assembly is refused", func(t *testing.T) {
		_, err := Builder{}.Bind(ctx, nil)
		requireRefusal(t, err, ErrAssemblyMissing)
	})
}

// serveModel is the model stand-in of the turn test: it records every request and
// streams one scripted final answer.
type serveModel struct {
	mu       sync.Mutex
	name     string
	answer   string
	requests []trpcmodel.Request
}

// GenerateContent records the request and streams the scripted final answer.
func (m *serveModel) GenerateContent(_ context.Context, req *trpcmodel.Request) (<-chan *trpcmodel.Response, error) {
	m.mu.Lock()
	m.requests = append(m.requests, *req)
	answer := m.answer
	m.mu.Unlock()
	ch := make(chan *trpcmodel.Response, 1)
	ch <- &trpcmodel.Response{
		Done:    true,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.NewAssistantMessage(answer)}},
	}
	close(ch)
	return ch, nil
}

// Info reports the model descriptor.
func (m *serveModel) Info() trpcmodel.Info { return trpcmodel.Info{Name: m.name} }

// recorded reports the requests the model was driven with.
func (m *serveModel) recorded() []trpcmodel.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]trpcmodel.Request(nil), m.requests...)
}

// serveTool is the tool stand-in of the turn test.
type serveTool struct {
	name string
}

// Declaration returns the declaration naming the stand-in tool.
func (s serveTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: s.name}
}

// serveToolSet is the tool set stand-in of the turn test.
type serveToolSet struct {
	name string
}

// Tools reports the tools the stand-in set carries.
func (s serveToolSet) Tools(context.Context) []trpctool.Tool { return nil }

// Close releases the stand-in set.
func (s serveToolSet) Close() error { return nil }

// Name reports the stand-in set name.
func (s serveToolSet) Name() string { return s.name }

// serveSkills is the skill repository stand-in of the turn test.
type serveSkills struct{}

// Summaries reports the skills the stand-in repository holds.
func (serveSkills) Summaries() []skill.Summary { return nil }

// Get reports the named skill; the stand-in repository holds none.
func (serveSkills) Get(name string) (*skill.Skill, error) {
	return nil, errors.New("the stand-in repository holds no skill " + name)
}

// Path reports the directory of the named skill; the stand-in repository holds none.
func (serveSkills) Path(name string) (string, error) {
	return "", errors.New("the stand-in repository holds no skill " + name)
}

// requestContent reports the content of the last message one request carries.
func requestContent(req trpcmodel.Request) string {
	if len(req.Messages) == 0 {
		return ""
	}
	return req.Messages[len(req.Messages)-1].Content
}

// carriesInstruction reports whether one request carries the instruction as a system message.
func carriesInstruction(req trpcmodel.Request, instruction string) bool {
	for _, message := range req.Messages {
		if message.Role == trpcmodel.RoleSystem && strings.Contains(message.Content, instruction) {
			return true
		}
	}
	return false
}

// carriesContent reports whether one request carries the given content in any message.
func carriesContent(req trpcmodel.Request, content string) bool {
	for _, message := range req.Messages {
		if strings.Contains(message.Content, content) {
			return true
		}
	}
	return false
}
