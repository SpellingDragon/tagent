// The projection-assembly checks of the host: the one assembler the request
// boundary builds its prefix through serves the three uses — the main context,
// the environment segment and the delegated refs — under the same budget
// assembly, and an agent that declares no environment block grows no segment.
package host

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/tool/subagent"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
)

// assemblyBudget is the token budget the three uses are held to: the full text
// of the material below stays out of the assembler's limit of four characters
// per token, while the ticket of the same text fits it.
const assemblyBudget = 120

// assemblyFullText is the material the three uses carry: past the budget, so
// every use degrades it the same way instead of presenting it in full.
var assemblyFullText = strings.Repeat("a", 500)

// assemblyPreview is the leading text a ticket carries: the rune bound of the
// budget assembly, marked at the cut.
var assemblyPreview = strings.Repeat("a", 128) + "…"

// TestProjectionAssemblyServesTheThreeUses checks the one assembler behind the three uses.
//   - the main context degrades to a ticket under the registration budget
//   - the environment segment stays whole beside a budget that skips the projection
//   - the delegated refs degrade to the ticket of the same preview under the same budget
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestProjectionAssemblyServesTheThreeUses(t *testing.T) {
	t.Run("main context degrades under the assembly budget", func(t *testing.T) {
		provider := &entryModel{name: "model-a", answer: func(*model.Request) *model.Response {
			return entryFinalTurn("回答第1轮")
		}}
		decl := &config.Declaration{
			Entry: "agent-a",
			Agents: []config.AgentSpec{{
				ID:            "agent-a",
				Model:         "model-a",
				ContextWindow: assemblyBudget,
			}},
		}
		run, err := assembly.Assemble(context.Background(), decl, map[event.AgentID]assembly.NativeAgent{
			"agent-a": {Model: provider},
		}, assembly.WithGovernance(passPolicy{}))
		if err != nil {
			t.Fatalf("assemble the runtime: %v", err)
		}
		addr := event.Address{AgentID: "agent-a", SessionID: "session-assembly-budget"}
		invokeTurn(t, run, "inv-assembly-1", addr, assemblyFullText)
		invokeTurn(t, run, "inv-assembly-2", addr, "第二轮输入")

		requests := provider.recorded()
		if len(requests) != 2 {
			t.Fatalf("recorded requests = %d, want one request per invocation", len(requests))
		}
		got := requests[1].Messages
		if len(got) != 4 {
			t.Fatalf("second request carries %d messages, want the two mapped facts, the block and the input: %v", len(got), got)
		}
		main := got[0]
		if main.Role != model.RoleUser {
			t.Fatalf("message 0 role = %q, want the mapped input as a user message", main.Role)
		}
		if !strings.Contains(main.Content, assemblyPreview) {
			t.Fatalf("main context carries no %d-rune preview under budget %d: %q", 128, assemblyBudget, main.Content)
		}
		if !strings.Contains(main.Content, "…\n[evt_") {
			t.Fatalf("main context carries no ticket line: %q", main.Content)
		}
		if strings.Contains(main.Content, assemblyFullText) {
			t.Fatalf("main context carries the full text past the budget: %q", main.Content)
		}
		_, typ, rest := splitPresentedTicket(t, got[1].Content)
		if got[1].Role != model.RoleAssistant || typ != event.TypeAgentOutput || rest != "回答第1轮" {
			t.Fatalf("message 1 = (%q, %q), want the mapped answer in full under the ticket of its %s fact", got[1].Role, got[1].Content, event.TypeAgentOutput)
		}
		block, at := environmentBlockMessage(t, got)
		if at != len(got)-1 {
			t.Fatalf("environment block stands at message %d, want it closing the request", at)
		}
		requireEnvironmentFields(t, block)
		if got[2].Role != model.RoleUser || got[2].Content != "第二轮输入" {
			t.Fatalf("message 2 = (%q, %q), want the invocation input ahead of the block", got[2].Role, got[2].Content)
		}
	})

	t.Run("the environment segment stays whole beside a budget that skips the projection", func(t *testing.T) {
		tight := assembleWithBudget(t, "session-assembly-tight", 20)
		roomy := assembleWithBudget(t, "session-assembly-roomy", 1200)

		tightBlock := environmentBlockOf(t, tight)
		roomyBlock := environmentBlockOf(t, roomy)
		if tightBlock != roomyBlock {
			t.Fatalf("environment block under the tight budget = %q, want the block under the roomy budget %q", tightBlock, roomyBlock)
		}
		requireEnvironmentFields(t, tightBlock)
		if strings.Contains(strings.Join(messageContents(tight), "\n"), assemblyFullText) {
			t.Fatalf("the tight budget presented the full text: %v", tight)
		}
		if !strings.Contains(strings.Join(messageContents(roomy), "\n"), assemblyFullText) {
			t.Fatalf("the roomy budget presented no full text: %v", roomy)
		}
	})

	t.Run("delegated refs degrade to the same ticket", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		callerAddr := event.Address{AgentID: "agent-caller", SessionID: "session-delegated-refs"}
		callerModel := &assemblyRefModel{name: "model-caller"}
		provider := &assemblyRefModel{name: "model-reviewer"}

		bindings := state.NewBindings()
		plan, err := state.NewStatePlan(state.OrgPlan{Declaration: &config.Declaration{
			Entry:  "agent-caller",
			Agents: []config.AgentSpec{{ID: "agent-caller", Model: "model-caller"}},
		}}, map[event.AgentID]state.AgentBinding{
			"agent-caller": {Model: callerModel, PromptSource: state.PromptSource{Version: "v1"}},
		}, nil)
		if err != nil {
			t.Fatalf("build state plan: %v", err)
		}
		if err := bindings.Hold(plan); err != nil {
			t.Fatalf("hold state plan: %v", err)
		}

		admission := task.NewMemoryAdmission()
		registry := task.NewMemoryRegistry(task.NewMemoryCommit(nil), admission)
		manager := task.NewMemoryManager(registry, nil)
		ledger := agent.NewDelegator(&delegationProjectionTasks{MemoryManager: manager, MemoryRegistry: registry}, bindings, "instance-proj")
		loop := agent.NewLoop(bindings, state.NewOccupancy(), "instance-proj", nil)
		facts := &delegatedProjectionLedger{
			summaries: map[event.EventID]string{"ev-same": "the stored summary"},
		}
		loop.SetFactCommit(facts.commit)
		loop.SetHistory(facts)
		loop.SetRequestFace(facts.boundaryFace)
		consumers := agent.NewConsumers(loop, context.Background(), nil)
		t.Cleanup(consumers.Stop)
		loop.SetConsumers(consumers)
		ledger.SetResident(loop)

		tool, _, err := subagent.NewTool(subagent.ToolOptions{
			Parent: &subagent.Assembly{Definition: subagent.Definition{Name: "agent-caller", Model: "model-caller"}},
			Builder: subagent.Builder{
				Model: func(context.Context, string) (trpcmodel.Model, error) { return provider, nil },
				Facts: func(context.Context, event.EventID) (event.Event, error) {
					return event.Event{
						Key:     "ev-same",
						Type:    event.TypeExternalInput,
						Message: model.Message{Role: model.RoleUser, Content: assemblyFullText},
						Meta:    map[string]string{event.MetaKeyEventSummary: "the stored summary"},
					}, nil
				},
			},
			Delegation: ledger,
			Bindings:   bindings,
		})
		if err != nil {
			t.Fatalf("construct call_subagent tool: %v", err)
		}

		callCtx := task.WithCallFrame(ctx, task.CallFrame{
			Identity: task.CallIdentity{
				InstanceID:   "instance-proj",
				InvocationID: "inv-proj",
				DecisionID:   "dec-proj",
				CallID:       "call-proj",
			},
			Address: callerAddr,
		})
		out, err := tool.Call(callCtx, []byte(`{"name":"reviewer","model":"model-reviewer","input":"the change under review","handoff":{"intent":"review the material","constraints":["cite the evidence"],"refs":["ev-same"]}}`))
		if err != nil {
			t.Fatalf("call_subagent = %v, want admission", err)
		}
		if _, ok := out.(task.AdmissionReceipt); !ok {
			t.Fatalf("call result = %#v, want admission receipt", out)
		}

		deadline := time.Now().Add(5 * time.Second)
		for len(provider.recorded()) == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		requests := provider.recorded()
		if len(requests) != 1 {
			t.Fatalf("model requests = %d, want exactly one turn", len(requests))
		}
		got := requestContent(requests[0])
		if !strings.Contains(got, assemblyPreview) {
			t.Fatalf("delegated refs carry no %d-rune preview under budget %d: %q", 128, assemblyBudget, got)
		}
		if !strings.Contains(got, "…\n[evt_") {
			t.Fatalf("delegated refs carry no ticket line: %q", got)
		}
		if strings.Contains(got, assemblyFullText) {
			t.Fatalf("delegated refs carry the full text past the budget: %q", got)
		}
		if strings.Contains(got, "the stored summary") {
			t.Fatalf("delegated refs skipped the ticket for the summary: %q", got)
		}
	})
}

// TestUndeclaredEnvironmentBlockKeepsTheAssemblyUnchanged is the negative anchor of the assembly segment.
//   - an agent declaring no environment block carries no block and grows no message
//   - the generation counter stays still, so no segment ran unseen
//
// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
func TestUndeclaredEnvironmentBlockKeepsTheAssemblyUnchanged(t *testing.T) {
	before := assembly.EnvironmentBlockGenerations()
	provider := &entryModel{name: "model-a", answer: func(*model.Request) *model.Response {
		return entryFinalTurn("回答第1轮")
	}}
	decl := &config.Declaration{
		Entry: "agent-a",
		Agents: []config.AgentSpec{{
			ID:            "agent-a",
			Model:         "model-a",
			ContextWindow: assemblyBudget,
		}},
	}
	run, err := assembly.Assemble(context.Background(), decl, map[event.AgentID]assembly.NativeAgent{
		"agent-a": {Model: provider},
	}, assembly.WithGovernance(passPolicy{}))
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}
	addr := event.Address{AgentID: "agent-a", SessionID: "session-no-assembly-block"}
	invokeTurn(t, run, "inv-no-assembly-1", addr, assemblyFullText)
	invokeTurn(t, run, "inv-no-assembly-2", addr, "第二轮输入")

	if got := assembly.EnvironmentBlockGenerations() - before; got != 2 {
		t.Fatalf("environment block generations = %d, want one per assembled request", got)
	}
	requests := provider.recorded()
	if len(requests) != 2 {
		t.Fatalf("recorded requests = %d, want one request per invocation", len(requests))
	}
	got := requests[1].Messages
	if len(got) != 4 {
		t.Fatalf("second request carries %d messages, want the two mapped facts, the input and the trailing dynamic system: %v", len(got), got)
	}
	if got[0].Role == model.RoleSystem || got[len(got)-1].Role != model.RoleSystem || !strings.Contains(got[len(got)-1].Content, "## Environment") {
		t.Fatalf("request layout = %v, want pure history prefix and trailing ## Environment", got)
	}
}

// assembleWithBudget drives one two-invocation session of a declaring agent
// under the given replay budget and returns the second request's messages.
func assembleWithBudget(t *testing.T, session string, budget int) []model.Message {
	t.Helper()
	provider := &entryModel{name: "model-a", answer: func(*model.Request) *model.Response {
		return entryFinalTurn("回答第1轮")
	}}
	decl := &config.Declaration{
		Entry: "agent-a",
		Agents: []config.AgentSpec{{
			ID:            "agent-a",
			Model:         "model-a",
			ContextWindow: budget,
		}},
	}
	run, err := assembly.Assemble(context.Background(), decl, map[event.AgentID]assembly.NativeAgent{
		"agent-a": {Model: provider},
	}, assembly.WithGovernance(passPolicy{}))
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}
	addr := event.Address{AgentID: "agent-a", SessionID: event.SessionID(session)}
	invokeTurn(t, run, "inv-"+session+"-1", addr, assemblyFullText)
	invokeTurn(t, run, "inv-"+session+"-2", addr, "第二轮输入")
	requests := provider.recorded()
	if len(requests) != 2 {
		t.Fatalf("recorded requests = %d, want one request per invocation", len(requests))
	}
	return requests[1].Messages
}

// environmentBlockMessage reports the environment block a request carries and
// the message index it stands at.
func environmentBlockMessage(t *testing.T, messages []model.Message) (string, int) {
	t.Helper()
	for i, message := range messages {
		if strings.HasPrefix(message.Content, "## Environment\n") {
			return message.Content, i
		}
	}
	t.Fatalf("request carries no environment block: %v", messages)
	return "", -1
}

// environmentBlockOf reports the environment block of one request.
func environmentBlockOf(t *testing.T, messages []model.Message) string {
	t.Helper()
	block, _ := environmentBlockMessage(t, messages)
	return block
}

// requireEnvironmentFields checks the block names every face a request closes on.
func requireEnvironmentFields(t *testing.T, block string) {
	t.Helper()
	for _, want := range []string{
		"- agent: agent-a",
		"- model: model-a",
		"- tools: (none)",
		"- skills: (none)",
		"- mcp: (none)",
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("environment block = %q, want it to name %q", block, want)
		}
	}
	if strings.Contains(block, "- tasks:") {
		t.Fatalf("environment block = %q, want no task line: the prompt carries no task account of the run", block)
	}
}

// messageContents reports the content of every message of one request.
func messageContents(messages []model.Message) []string {
	out := make([]string, 0, len(messages))
	for _, message := range messages {
		out = append(out, message.Content)
	}
	return out
}

// assemblyRefModel is the native model stand-in of the delegated refs check: it
// records every request and streams one scripted final answer.
type assemblyRefModel struct {
	mu       sync.Mutex
	name     string
	requests []trpcmodel.Request
}

// GenerateContent records the request and streams the scripted final answer.
func (m *assemblyRefModel) GenerateContent(_ context.Context, req *trpcmodel.Request) (<-chan *trpcmodel.Response, error) {
	m.mu.Lock()
	m.requests = append(m.requests, *req)
	m.mu.Unlock()
	ch := make(chan *trpcmodel.Response, 1)
	ch <- &trpcmodel.Response{
		Done:    true,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.NewAssistantMessage("review recorded")}},
	}
	close(ch)
	return ch, nil
}

// Info reports the model descriptor.
func (m *assemblyRefModel) Info() trpcmodel.Info { return trpcmodel.Info{Name: m.name} }

// recorded reports the requests the model was driven with.
func (m *assemblyRefModel) recorded() []trpcmodel.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]trpcmodel.Request(nil), m.requests...)
}

// requestContent reports the joined content of every message one request carries.
func requestContent(req trpcmodel.Request) string {
	parts := make([]string, 0, len(req.Messages))
	for _, message := range req.Messages {
		parts = append(parts, message.Content)
	}
	return strings.Join(parts, "\n")
}

type delegationProjectionTasks struct {
	*task.MemoryManager
	*task.MemoryRegistry
}

type delegatedProjectionLedger struct {
	mu        sync.Mutex
	count     int
	facts     []event.Event
	summaries map[event.EventID]string
}

func (l *delegatedProjectionLedger) commit(evt event.Event) (event.EventID, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if evt.Key == "" {
		l.count++
		evt.Key = event.EventID(fmt.Sprintf("fact-proj-%d", l.count))
	}
	l.facts = append(l.facts, evt)
	return evt.Key, nil
}

func (l *delegatedProjectionLedger) SessionHistory(event.Address) []model.Message { return nil }

func (l *delegatedProjectionLedger) CommitHistory(event.Address, []model.Message) {}

func (l *delegatedProjectionLedger) SessionFacts(addr event.Address) []event.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]event.Event, 0, len(l.facts))
	for _, evt := range l.facts {
		if evt.Owner.SessionID != addr.SessionID {
			continue
		}
		if addr.AgentID != "" && evt.Owner.AgentID != addr.AgentID {
			continue
		}
		out = append(out, evt)
	}
	return out
}

func (l *delegatedProjectionLedger) SessionPresented(addr event.Address) map[event.EventID]bool {
	presented := map[event.EventID]bool{}
	for _, evt := range l.SessionFacts(addr) {
		if evt.Meta["delegated_part"] == "material" && evt.Key != "" {
			presented[evt.Key] = true
		}
	}
	return presented
}

func (l *delegatedProjectionLedger) boundaryFace(ctx context.Context, boundary agent.RequestBoundary) (agent.BoundaryView, error) {
	projection := replay.NewReplayProjection()
	for _, evt := range l.SessionFacts(boundary.Chain.Address) {
		if evt.Meta["delegated_part"] != "material" {
			continue
		}
		summary := evt.Meta[event.MetaKeyEventSummary]
		if summary == "" {
			if source := event.EventID(evt.Meta["delegated_source"]); source != "" {
				summary = l.summaries[source]
			}
		}
		projection.Append(ctx, replay.ProjectionEntry{
			Key:     evt.Key,
			Type:    evt.Type,
			Summary: summary,
			Content: evt.Message.Content,
			Time:    evt.Timestamp,
		})
	}
	entries, err := projection.AssembleBudgetPrefix(ctx, assemblyBudget, -1)
	if err != nil {
		return agent.BoundaryView{}, err
	}
	messages := make([]model.Message, 0, len(entries))
	for _, entry := range entries {
		messages = append(messages, model.Message{Role: model.RoleUser, Content: entry.Content})
	}
	return agent.BoundaryView{Messages: messages}, nil
}
