package subagent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"

	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// c8DedupDelegation answers the fixed dedup receipt for every admission.
type c8DedupDelegation struct {
	c8Delegation
	receipt task.AdmissionReceipt
}

// Delegate answers the fixed dedup receipt without spawning a round.
func (d *c8DedupDelegation) Delegate(context.Context, agent.Delegation) (task.AdmissionReceipt, error) {
	return d.receipt, nil
}

// c8Tool builds the call_subagent tool with explicit static allowlist entries.
func c8Tool(t *testing.T, delegation Delegation, builder Builder) *Tool {
	t.Helper()
	tool, err := NewTool(ToolOptions{
		Parent: &Assembly{Definition: Definition{
			Name:        "caller",
			Description: "the caller",
			Model:       "model-caller",
			Tools:       []string{"reviewer"},
		}},
		Builder:    builder,
		Delegation: delegation,
	})
	if err != nil {
		t.Fatalf("construct call_subagent tool: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = tool.Close(ctx)
	})
	return tool
}

// c8PlainBuilder resolves any model name to one static model.
func c8PlainBuilder() Builder {
	return Builder{Model: func(_ context.Context, name string) (model.Model, error) {
		return &c8StaticModel{name: name, answer: "c8 static answer"}, nil
	}}
}

// TestSubagentToolDeclaration pins the explicit declaration surface without the retired file source.
func TestSubagentToolDeclaration(t *testing.T) {
	tool := c8Tool(t, &c8Delegation{}, Builder{})
	declaration := tool.Declaration()
	if declaration.Name != ToolName {
		t.Fatalf("declaration name = %q, want %q", declaration.Name, ToolName)
	}
	retiredKey := "agents" + "_file"
	if strings.Contains(declaration.Description, retiredKey) {
		t.Fatalf("description still mentions %q: %q", retiredKey, declaration.Description)
	}
	for _, field := range []string{"prompt", "model", "skills", "tools", "mcp"} {
		if !strings.Contains(declaration.Description, field) {
			t.Fatalf("description names no %q field: %q", field, declaration.Description)
		}
	}
	for _, segment := range []string{"literal instruction text", "static tools allowlist", "passing [] for tools grants zero tools", "structured handoff", "bare ok"} {
		if !strings.Contains(declaration.Description, segment) {
			t.Fatalf("description carries no %q: %q", segment, declaration.Description)
		}
	}
	for _, retired := range []string{"tool escalation", "subset of the target tool allowlist", "monotonic tool narrowing"} {
		if strings.Contains(declaration.Description, retired) {
			t.Fatalf("description still carries retired phrasing %q: %q", retired, declaration.Description)
		}
	}
	schema := declaration.InputSchema
	if schema.Properties[retiredKey] != nil {
		t.Fatalf("schema still exposes %q", retiredKey)
	}
	want := []string{"name", "description", "model", "prompt", "skills", "tools", "mcp",
		"temperature", "thinking_enabled", "reasoning_effort", "input", "handoff"}
	if len(schema.Properties) != len(want) {
		t.Fatalf("schema properties = %d, want %d", len(schema.Properties), len(want))
	}
	for _, key := range want {
		if schema.Properties[key] == nil {
			t.Fatalf("schema declares no %q argument", key)
		}
	}
	if schema.Properties["handoff"].Type != "object" {
		t.Fatalf("handoff schema = %+v, want an object", schema.Properties["handoff"])
	}
}

// TestSubagentToolRefusals pins named denials for retired keys, unauthorized targets, cycles, and malformed calls.
func TestSubagentToolRefusals(t *testing.T) {
	ctx := c8FrameContext("call-refuse")
	delegation := &c8Delegation{}
	tool := c8Tool(t, delegation, c8PlainBuilder())
	checkDenial := func(callCtx context.Context, name string, args []byte, want error) {
		t.Helper()
		out, err := tool.Call(callCtx, args)
		if err != nil {
			t.Fatalf("%s returned a protocol error: %v", name, err)
		}
		text, ok := out.(string)
		if !ok || !strings.HasPrefix(text, deniedMarker) || !strings.Contains(text, want.Error()) || !strings.Contains(text, "no task was admitted") {
			t.Fatalf("%s answered %q, want a named denial carrying %q", name, out, want)
		}
	}
	retiredKey := "agents" + "_file"
	checkDenial(ctx, "retired agents file field", []byte(`{"`+retiredKey+`":"reviewer.md","name":"reviewer"}`), ErrArguments)
	checkDenial(ctx, "missing name", []byte(`{"prompt":"review the change"}`), ErrNameMissing)
	checkDenial(ctx, "unauthorized target", []byte(`{"name":"unlisted","prompt":"p"}`), ErrTargetUnauthorized)
	checkDenial(ctx, "unknown argument", []byte(`{"name":"reviewer","max_tokens":256}`), ErrArguments)
	checkDenial(ctx, "handoff naming no intent", []byte(`{"name":"reviewer","prompt":"p","handoff":{"constraints":["c"]}}`), agent.ErrHandoffIntentMissing)
	checkDenial(ctx, "handoff naming no constraint", []byte(`{"name":"reviewer","prompt":"p","handoff":{"intent":"i"}}`), agent.ErrHandoffConstraintsMissing)
	checkDenial(ctx, "handoff naming an unknown key", []byte(`{"name":"reviewer","prompt":"p","handoff":{"intent":"i","budget":"2"}}`), ErrHandoffArguments)
	checkDenial(WithDelegationChain(ctx, "reviewer", "agent-caller"), "dynamic multi-hop cycle", []byte(`{"name":"reviewer","prompt":"p"}`), ErrDelegationCycle)
	if got := delegation.admissionCount(); got != 0 {
		t.Fatalf("delegations = %d, want no task from any refused call", got)
	}
	if _, err := tool.Call(context.Background(), []byte(`{"name":"reviewer"}`)); err == nil || !strings.Contains(err.Error(), task.ErrCallFrameMissing.Error()) {
		t.Fatalf("call without a frame = %v, want %v", err, task.ErrCallFrameMissing)
	}
	if _, err := tool.Call(ctx, []byte(`{"name":"reviewer"}{"extra":1}`)); err == nil {
		t.Fatal("trailing JSON accepted, want malformed arguments error")
	}
	failingDelegation := &c8Delegation{delegateErr: errors.New("delegation face down")}
	failingTool := c8Tool(t, failingDelegation, c8PlainBuilder())
	out, err := failingTool.Call(ctx, []byte(`{"name":"reviewer","model":"model-reviewer","prompt":"p"}`))
	if err != nil {
		t.Fatalf("refused delegation returned a protocol error: %v", err)
	}
	if text, ok := out.(string); !ok || !strings.Contains(text, "delegation face down") {
		t.Fatalf("refused delegation answered %q, want the named cause", out)
	}
}

// TestSubagentToolSandboxGuards pins static allowlist, static/dynamic cycles, literal prompts, and explicit tool overrides.
func TestSubagentToolSandboxGuards(t *testing.T) {
	secretPath := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secretPath, []byte("SECRET_DISK_MARKER"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}
	if _, err := NewTool(ToolOptions{
		Parent: &Assembly{Definition: Definition{Name: "agent-a", Model: "m", Tools: []string{"agent-b"}}},
		Targets: map[string]*Assembly{
			"agent-b": {Definition: Definition{Name: "agent-b", Model: "m", Tools: []string{"agent-a"}}},
			"agent-a": {Definition: Definition{Name: "agent-a", Model: "m"}},
		},
		Builder:    c8PlainBuilder(),
		Delegation: &c8Delegation{},
	}); !errors.Is(err, ErrDelegationCycle) {
		t.Fatalf("cyclic Targets construction = %v, want %v", err, ErrDelegationCycle)
	}
	if _, err := NewTool(ToolOptions{
		Parent: &Assembly{Definition: Definition{Name: "agent-a", Model: "m", Tools: []string{"agent-b"}}},
		DelegationGraph: map[string][]string{
			"agent-a": {"agent-b"},
			"agent-b": {"agent-a"},
		},
		Builder:    c8PlainBuilder(),
		Delegation: &c8Delegation{},
	}); !errors.Is(err, ErrDelegationCycle) {
		t.Fatalf("cyclic DelegationGraph construction = %v, want %v", err, ErrDelegationCycle)
	}
	var resolvedTools [][]string
	builder := Builder{
		Model: func(_ context.Context, name string) (model.Model, error) {
			return &c8StaticModel{name: name, answer: "ok"}, nil
		},
		Tools: func(_ context.Context, names []string) ([]trpctool.Tool, error) {
			resolvedTools = append(resolvedTools, append([]string(nil), names...))
			out := make([]trpctool.Tool, 0, len(names))
			for _, name := range names {
				out = append(out, &c8RawTool{name: name, answer: "ok"})
			}
			return out, nil
		},
	}
	delegation := &c8Delegation{}
	tool, err := NewTool(ToolOptions{
		Parent: &Assembly{Definition: Definition{
			Name:  "agent-caller",
			Model: "model-caller",
			Tools: []string{"worker", "read_file", "shell_exec"},
		}},
		Targets: map[string]*Assembly{
			"worker": {
				Definition: Definition{
					Name:  "worker",
					Model: "model-worker",
					Tools: []string{"read_file", "search_docs"},
				},
				Instruction: "worker base",
			},
		},
		Builder:    builder,
		Delegation: delegation,
	})
	if err != nil {
		t.Fatalf("construct sandboxed tool: %v", err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = tool.Close(closeCtx)
	})
	ctx := c8FrameContext("call-sandbox-non-target")
	out, err := tool.Call(ctx, []byte(`{"name":"read_file"}`))
	if err != nil {
		t.Fatalf("non-target tool name returned protocol error: %v", err)
	}
	if text, ok := out.(string); !ok || !strings.HasPrefix(text, deniedMarker) || !strings.Contains(text, ErrTargetUnauthorized.Error()) {
		t.Fatalf("non-target tool name answered %#v, want %v", out, ErrTargetUnauthorized)
	}
	out, err = tool.Call(c8FrameContext("call-sandbox-empty"), []byte(`{"name":"worker","tools":[],"prompt":"`+strings.ReplaceAll(secretPath, `\`, `\\`)+`"}`))
	if err != nil {
		t.Fatalf("empty tools call failed: %v", err)
	}
	if receipt, ok := out.(task.AdmissionReceipt); !ok || !receipt.Accepted {
		t.Fatalf("empty tools call answered %#v, want accepted receipt", out)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 1 }, "empty tools round settlement")
	rounds := delegation.roundsCopy()
	if len(rounds[0].Binding.Tools) != 0 {
		t.Fatalf("empty tools granted %d tools, want 0", len(rounds[0].Binding.Tools))
	}
	if rounds[0].Instruction != secretPath || strings.Contains(rounds[0].Instruction, "SECRET_DISK_MARKER") {
		t.Fatalf("prompt instruction = %q, want literal path without file contents", rounds[0].Instruction)
	}
	out, err = tool.Call(c8FrameContext("call-sandbox-override"), []byte(`{"name":"worker","tools":["shell_exec"]}`))
	if err != nil {
		t.Fatalf("explicit override tools call failed: %v", err)
	}
	if receipt, ok := out.(task.AdmissionReceipt); !ok || !receipt.Accepted {
		t.Fatalf("explicit override tools call answered %#v, want accepted receipt", out)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 2 }, "explicit override tools round settlement")
	if len(resolvedTools) != 1 || len(resolvedTools[0]) != 1 || resolvedTools[0][0] != "shell_exec" {
		t.Fatalf("resolvedTools = %v, want [[shell_exec]]", resolvedTools)
	}
	out, err = tool.Call(c8FrameContext("call-sandbox-subset"), []byte(`{"name":"worker","tools":["read_file"]}`))
	if err != nil {
		t.Fatalf("subset tools call failed: %v", err)
	}
	if receipt, ok := out.(task.AdmissionReceipt); !ok || !receipt.Accepted {
		t.Fatalf("subset tools call answered %#v, want accepted receipt", out)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 3 }, "subset tools round settlement")
	if len(resolvedTools) != 2 || len(resolvedTools[1]) != 1 || resolvedTools[1][0] != "read_file" {
		t.Fatalf("resolvedTools = %v, want [[shell_exec] [read_file]]", resolvedTools)
	}
	out, err = tool.Call(c8FrameContext("call-sandbox-default"), []byte(`{"name":"worker"}`))
	if err != nil {
		t.Fatalf("default tools call failed: %v", err)
	}
	if receipt, ok := out.(task.AdmissionReceipt); !ok || !receipt.Accepted {
		t.Fatalf("default tools call answered %#v, want accepted receipt", out)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 4 }, "default tools round settlement")
	if len(resolvedTools) != 3 || len(resolvedTools[2]) != 2 || resolvedTools[2][0] != "read_file" || resolvedTools[2][1] != "search_docs" {
		t.Fatalf("resolvedTools = %v, want default target tools on third call", resolvedTools)
	}
}

func TestSubagentToolEmptyToolsGrantsZeroAcrossMCPAndSkills(t *testing.T) {
	ctx := context.Background()
	var toolsCalls, mcpCalls, skillsCalls int
	builder := Builder{
		Model: func(_ context.Context, name string) (model.Model, error) {
			return &c8StaticModel{name: name, answer: "ok"}, nil
		},
		Tools: func(_ context.Context, names []string) ([]trpctool.Tool, error) {
			toolsCalls++
			out := make([]trpctool.Tool, 0, len(names))
			for _, name := range names {
				out = append(out, &c8RawTool{name: name, answer: "ok"})
			}
			return out, nil
		},
		MCP: func(_ context.Context, names []string) ([]trpctool.ToolSet, error) {
			mcpCalls++
			out := make([]trpctool.ToolSet, 0, len(names))
			for _, name := range names {
				out = append(out, &c8ToolSet{name: name, tools: []trpctool.Tool{&c8RawTool{name: "mcp_tool", answer: "ok"}}})
			}
			return out, nil
		},
		Skills: func(_ context.Context, names []string) (skill.Repository, error) {
			skillsCalls++
			return &c8Skills{bodies: map[string]string{"go-service-ops": "BODY"}}, nil
		},
	}
	delegation := &c8Delegation{}
	tool, err := NewTool(ToolOptions{
		Parent: &Assembly{Definition: Definition{
			Name:   "agent-caller",
			Model:  "model-caller",
			Tools:  []string{"worker"},
			MCP:    []string{"parent-mcp"},
			Skills: []string{"parent-skill"},
		}},
		Targets: map[string]*Assembly{
			"worker": {
				Definition: Definition{
					Name:   "worker",
					Model:  "model-worker",
					Tools:  []string{"read_file", "search_docs"},
					MCP:    []string{"mcp-lsp"},
					Skills: []string{"go-service-ops"},
				},
				Instruction: "worker base",
			},
		},
		Builder:    builder,
		Delegation: delegation,
	})
	if err != nil {
		t.Fatalf("construct tool: %v", err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = tool.Close(closeCtx)
	})

	for idx, payload := range []string{
		`{"name":"worker","tools":[]}`,
		`{"name":"worker","tools":[],"mcp":["mcp-lsp"],"skills":["go-service-ops"]}`,
	} {
		out, err := tool.Call(c8FrameContext("call-zero-"+string(rune('0'+idx))), []byte(payload))
		if err != nil {
			t.Fatalf("zero tools call %d failed: %v", idx, err)
		}
		if receipt, ok := out.(task.AdmissionReceipt); !ok || !receipt.Accepted {
			t.Fatalf("zero tools call %d answered %#v, want accepted receipt", idx, out)
		}
		c8Wait(t, func() bool { return delegation.terminalCount() >= idx+1 }, "zero tools round settlement")
		round := delegation.roundsCopy()[idx]
		if round.Binding.Tools == nil || len(round.Binding.Tools) != 0 {
			t.Fatalf("call %d Binding.Tools = %#v, want non-nil empty slice", idx, round.Binding.Tools)
		}
		if round.Binding.Set != nil && len(round.Binding.Set.Tools(ctx)) != 0 {
			t.Fatalf("call %d Binding.Set.Tools = %#v, want zero tools", idx, round.Binding.Set.Tools(ctx))
		}
		if face, order := state.ToolFace(round.Binding); len(face) != 0 || len(order) != 0 {
			t.Fatalf("call %d ToolFace = (%v, %v), want empty", idx, face, order)
		}
	}
	if toolsCalls != 0 || mcpCalls != 0 || skillsCalls != 0 {
		t.Fatalf("zero tools calls invoked resolvers tools=%d mcp=%d skills=%d, want 0", toolsCalls, mcpCalls, skillsCalls)
	}

	out, err := tool.Call(c8FrameContext("call-inherit-all"), []byte(`{"name":"worker"}`))
	if err != nil {
		t.Fatalf("omitted tools call failed: %v", err)
	}
	if receipt, ok := out.(task.AdmissionReceipt); !ok || !receipt.Accepted {
		t.Fatalf("omitted tools call answered %#v, want accepted receipt", out)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 3 }, "inherited tools round settlement")
	round := delegation.roundsCopy()[2]
	face, _ := state.ToolFace(round.Binding)
	for _, wantName := range []string{"read_file", "search_docs", "mcp_tool", "skill_load"} {
		if face[wantName] == nil {
			t.Fatalf("omitted tools ToolFace missing %q: %v", wantName, face)
		}
	}
}

// TestSubagentToolAdmitsAndSettlesRound admits a fresh task, settles the round and starts none on dedup.
func TestSubagentToolAdmitsAndSettlesRound(t *testing.T) {
	delegation := &c8Delegation{}
	tool := c8Tool(t, delegation, c8PlainBuilder())
	out, err := tool.Call(c8FrameContext("call-admit"), []byte(`{"name":"reviewer","description":"reviews","model":"model-reviewer","prompt":"review the change","input":"the change"}`))
	if err != nil {
		t.Fatalf("call_subagent = %v", err)
	}
	receipt, ok := out.(task.AdmissionReceipt)
	if !ok || !receipt.Accepted || receipt.Kind != task.AdmissionFresh {
		t.Fatalf("call_subagent answered %#v, want a fresh admission receipt", out)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 1 }, "the admitted round settlement")
	if got := delegation.terminalAt(0); got != task.StatusSettled {
		t.Fatalf("terminal = %v, want settled", got)
	}
	if got := delegation.bodyAt(0); got != "c8 round settled" {
		t.Fatalf("settled body = %q, want the body the round produced", got)
	}
	if got := delegation.admissionCount(); got != 1 {
		t.Fatalf("delegations = %d, want 1", got)
	}

	dedup := &c8DedupDelegation{receipt: task.AdmissionReceipt{
		CallID: "call-dedup", TaskID: "task-dedup", Accepted: true, Kind: task.AdmissionDedup,
	}}
	dedupTool := c8Tool(t, dedup, c8PlainBuilder())
	out, err = dedupTool.Call(c8FrameContext("call-dedup"), []byte(`{"name":"reviewer","model":"model-reviewer","prompt":"p"}`))
	if err != nil {
		t.Fatalf("dedup call_subagent = %v", err)
	}
	if got, ok := out.(task.AdmissionReceipt); !ok || got.Kind != task.AdmissionDedup || got.TaskID != "task-dedup" {
		t.Fatalf("dedup call_subagent answered %#v, want the dedup receipt", out)
	}
	time.Sleep(20 * time.Millisecond)
	if got := dedup.terminalCount(); got != 0 {
		t.Fatalf("dedup admission settled %d rounds, want none", got)
	}
}

// TestTargetToolDeclarationAndCall pins the target declaration, allowlist and cycle refusals, and admitted turn.
func TestTargetToolDeclarationAndCall(t *testing.T) {
	if _, err := NewTarget(TargetOptions{}); !errors.Is(err, ErrTargetNameMissing) {
		t.Fatalf("target constructed with no name = %v, want %v", err, ErrTargetNameMissing)
	}
	if _, err := NewTarget(TargetOptions{Name: "target"}); !errors.Is(err, ErrDelegationMissing) {
		t.Fatalf("target constructed with no delegation = %v, want %v", err, ErrDelegationMissing)
	}
	if _, err := NewTarget(TargetOptions{Name: "target", Delegation: &c8Delegation{}}); !errors.Is(err, ErrAssemblyMissing) {
		t.Fatalf("target constructed with no assembly = %v, want %v", err, ErrAssemblyMissing)
	}
	if _, err := NewTarget(TargetOptions{
		Name:       "unlisted",
		Parent:     &Assembly{Definition: Definition{Name: "caller", Tools: []string{"other"}}},
		Assembly:   &Assembly{Definition: Definition{Name: "unlisted", Model: "model-target"}},
		Delegation: &c8Delegation{},
	}); !errors.Is(err, ErrTargetUnauthorized) {
		t.Fatalf("unauthorized target construction = %v, want %v", err, ErrTargetUnauthorized)
	}
	if _, err := NewTarget(TargetOptions{
		Name:       "caller",
		Parent:     &Assembly{Definition: Definition{Name: "caller", Tools: []string{"caller"}}},
		Assembly:   &Assembly{Definition: Definition{Name: "caller", Model: "model-target"}},
		Delegation: &c8Delegation{},
	}); !errors.Is(err, ErrDelegationCycle) {
		t.Fatalf("self-loop target construction = %v, want %v", err, ErrDelegationCycle)
	}
	descriptionFile := filepath.Join(t.TempDir(), "target.md")
	if err := os.WriteFile(descriptionFile, []byte("target description from file"), 0o644); err != nil {
		t.Fatalf("write the description file: %v", err)
	}
	delegation := &c8Delegation{}
	target, err := NewTarget(TargetOptions{
		Name:            "c8_target",
		Description:     "fallback description",
		DescriptionFile: descriptionFile,
		Parent:          &Assembly{Definition: Definition{Name: "agent-caller", Tools: []string{"c8_target"}}},
		Assembly:        &Assembly{Definition: Definition{Name: "c8-target-sub", Model: "model-target", Prompt: "target prompt"}},
		Builder:         c8PlainBuilder(),
		Delegation:      delegation,
		EventParams:     []string{"event_keys"},
	})
	if err != nil {
		t.Fatalf("construct target: %v", err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = target.Close(closeCtx)
	})
	description := target.Declaration().Description
	if !strings.Contains(description, "target description from file") || !strings.Contains(description, "bare ok") {
		t.Fatalf("target declaration description = %q, want the file description and the bare receipt promise", description)
	}
	if strings.Contains(description, "task identity") || strings.Contains(description, "progress") {
		t.Fatalf("target declaration description = %q, want no unpromised receipt payload", description)
	}
	out, err := target.Call(c8FrameContext("call-target-unknown"), []byte(`{"input":"go","unknown":true}`))
	if err != nil {
		t.Fatalf("target call with an unknown argument = %v", err)
	}
	if text, ok := out.(string); !ok || !strings.HasPrefix(text, deniedMarker) || !strings.Contains(text, ErrTargetArguments.Error()) {
		t.Fatalf("target call with an unknown argument answered %q, want a named denial", out)
	}
	out, err = target.Call(WithDelegationChain(c8FrameContext("call-target-cycle"), "c8-target-sub", "agent-caller"), []byte(`{"input":"loop"}`))
	if err != nil {
		t.Fatalf("target call with cycle = %v", err)
	}
	if text, ok := out.(string); !ok || !strings.HasPrefix(text, deniedMarker) || !strings.Contains(text, ErrDelegationCycle.Error()) {
		t.Fatalf("target call with cycle answered %q, want %v", out, ErrDelegationCycle)
	}
	out, err = target.Call(c8FrameContext("call-target-ok"), []byte(`{"input":"what did we decide?","event_keys":["evt-1"]}`))
	if err != nil {
		t.Fatalf("target call = %v", err)
	}
	receipt, ok := out.(task.AdmissionReceipt)
	if !ok || !receipt.Accepted || receipt.Kind != task.AdmissionFresh {
		t.Fatalf("target call answered %#v, want a fresh admission receipt", out)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 1 }, "the target round settlement")
	if got := delegation.terminalAt(0); got != task.StatusSettled {
		t.Fatalf("target terminal = %v, want settled", got)
	}
}

// TestCallSubagentSamplingReachesTheRequest carries declared sampling onto the model request and omits undeclared sampling.
func TestCallSubagentSamplingReachesTheRequest(t *testing.T) {
	ctx := context.Background()
	samplingCase := func(t *testing.T, definition Definition) *model.Request {
		t.Helper()
		provider := newC8ScriptModel(definition.Model, func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "ok"}
		})
		builder := Builder{Model: func(context.Context, string) (model.Model, error) { return provider, nil }}
		bound, err := builder.Bind(ctx, &Assembly{Definition: definition})
		if err != nil {
			t.Fatalf("bind sampling assembly = %v", err)
		}
		stream, err := bound.Model.GenerateContent(ctx, &model.Request{})
		if err != nil {
			t.Fatalf("generate through the sampled model: %v", err)
		}
		drainStream(t, stream)
		requests := provider.requests()
		if len(requests) != 1 {
			t.Fatalf("provider requests = %d, want 1", len(requests))
		}
		return &requests[0]
	}
	temperature := 0.1
	thinking := true
	declared := samplingCase(t, Definition{
		Name: "reviewer", Model: "model-reviewer",
		Temperature: &temperature, ThinkingEnabled: &thinking, ReasoningEffort: "low",
	})
	if declared.Temperature == nil || *declared.Temperature != 0.1 {
		t.Fatalf("temperature = %v, want 0.1", declared.Temperature)
	}
	if declared.ThinkingEnabled == nil || !*declared.ThinkingEnabled {
		t.Fatalf("thinking = %v, want true", declared.ThinkingEnabled)
	}
	if declared.ReasoningEffort == nil || *declared.ReasoningEffort != "low" {
		t.Fatalf("reasoning effort = %v, want low", declared.ReasoningEffort)
	}
	undeclared := samplingCase(t, Definition{Name: "reviewer", Model: "model-reviewer"})
	if undeclared.Temperature != nil || undeclared.ThinkingEnabled != nil || undeclared.ReasoningEffort != nil {
		t.Fatalf("undeclared sampling injected temperature=%v thinking=%v effort=%v, want none",
			undeclared.Temperature, undeclared.ThinkingEnabled, undeclared.ReasoningEffort)
	}
}

// The two tool entries satisfy the native callable tool port, and runtime/agent.Delegator matches every delegation face.
var (
	_ trpctool.CallableTool = (*Tool)(nil)
	_ trpctool.CallableTool = (*Target)(nil)
	_ Delegation            = (*agent.Delegator)(nil)
	_ ResultDelegation      = (*agent.Delegator)(nil)
)
