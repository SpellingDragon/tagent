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
	"github.com/SpellingDragon/tagent/runtime/task"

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

// c8Tool builds the call_subagent tool over one delegation and one builder.
func c8Tool(t *testing.T, delegation Delegation, builder Builder) *Tool {
	t.Helper()
	tool, err := NewTool(ToolOptions{
		Parent:     &Assembly{Definition: Definition{Name: "caller", Description: "the caller", Model: "model-caller"}},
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

// TestSubagentToolDeclaration pins the declaration surface the model reads.
func TestSubagentToolDeclaration(t *testing.T) {
	tool := c8Tool(t, &c8Delegation{}, Builder{})
	declaration := tool.Declaration()
	if declaration.Name != ToolName {
		t.Fatalf("declaration name = %q, want %q", declaration.Name, ToolName)
	}
	for _, source := range []string{"agents_file", "prompt", "model", "skills", "tools", "mcp"} {
		if !strings.Contains(declaration.Description, source) {
			t.Fatalf("description names no %q source: %q", source, declaration.Description)
		}
	}
	for _, segment := range []string{"exactly one assembly source", "structured handoff", "intent", "acceptance constraints", "bare ok"} {
		if !strings.Contains(declaration.Description, segment) {
			t.Fatalf("description carries no %q: %q", segment, declaration.Description)
		}
	}
	schema := declaration.InputSchema
	want := []string{"agents_file", "name", "description", "model", "prompt", "skills", "tools", "mcp",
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

// TestSubagentToolRefusals pins named denial results and admits no task for refused calls.
func TestSubagentToolRefusals(t *testing.T) {
	ctx := c8FrameContext("call-refuse")
	delegation := &c8Delegation{}
	tool := c8Tool(t, delegation, c8PlainBuilder())
	checkDenial := func(name string, args []byte, want error) {
		t.Helper()
		out, err := tool.Call(ctx, args)
		if err != nil {
			t.Fatalf("%s returned a protocol error: %v", name, err)
		}
		text, ok := out.(string)
		if !ok || !strings.HasPrefix(text, deniedMarker) || !strings.Contains(text, want.Error()) || !strings.Contains(text, "no task was admitted") {
			t.Fatalf("%s answered %q, want a named denial carrying %q", name, out, want)
		}
	}
	checkDenial("both sources", []byte(`{"agents_file":"reviewer.md","name":"reviewer"}`), ErrSourceConflict)
	checkDenial("missing name", []byte(`{"prompt":"review the change"}`), ErrNameMissing)
	checkDenial("unreadable agents file", []byte(`{"agents_file":"no-such-agents-file.md"}`), ErrFileUnreadable)
	checkDenial("unknown argument", []byte(`{"name":"reviewer","max_tokens":256}`), ErrArguments)
	checkDenial("handoff naming no intent", []byte(`{"name":"reviewer","prompt":"p","handoff":{"constraints":["c"]}}`), agent.ErrHandoffIntentMissing)
	checkDenial("handoff naming no constraint", []byte(`{"name":"reviewer","prompt":"p","handoff":{"intent":"i"}}`), agent.ErrHandoffConstraintsMissing)
	checkDenial("handoff naming an unknown key", []byte(`{"name":"reviewer","prompt":"p","handoff":{"intent":"i","budget":"2"}}`), ErrHandoffArguments)
	if got := delegation.admissionCount(); got != 0 {
		t.Fatalf("delegations = %d, want no task from any refused call", got)
	}
	if _, err := tool.Call(context.Background(), []byte(`{"name":"reviewer"}`)); err == nil || !strings.Contains(err.Error(), task.ErrCallFrameMissing.Error()) {
		t.Fatalf("call without a frame = %v, want %v", err, task.ErrCallFrameMissing)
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

// TestTargetToolDeclarationAndCall pins the target declaration, description file, refusals and admitted turn.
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
	descriptionFile := filepath.Join(t.TempDir(), "target.md")
	if err := os.WriteFile(descriptionFile, []byte("target description from file"), 0o644); err != nil {
		t.Fatalf("write the description file: %v", err)
	}
	delegation := &c8Delegation{}
	target, err := NewTarget(TargetOptions{
		Name:            "c8_target",
		Description:     "fallback description",
		DescriptionFile: descriptionFile,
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

// The two tool entries satisfy the native callable tool port.
var _ trpctool.CallableTool = (*Tool)(nil)
var _ trpctool.CallableTool = (*Target)(nil)
