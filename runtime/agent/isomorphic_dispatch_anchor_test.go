package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// c7RawTool is an unwrapped raw tool that counts its executions and optionally
// records a loaded skill through the request context.
type c7RawTool struct {
	name        string
	answer      string
	calls       atomic.Int64
	skillBodies map[string]string
}

func (t *c7RawTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name}
}

func (t *c7RawTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	t.calls.Add(1)
	if t.name == "skill_load" {
		var in struct {
			Skill string `json:"skill"`
		}
		if err := json.Unmarshal(jsonArgs, &in); err != nil || in.Skill == "" {
			return nil, fmt.Errorf("skill_load: bad arguments")
		}
		body, ok := t.skillBodies[in.Skill]
		if !ok {
			return nil, fmt.Errorf("skill_load: unknown skill %s", in.Skill)
		}
		if err := state.RecordLoadedSkill(ctx, state.LoadedSkill{Name: in.Skill, Body: body, Version: "skill-v1"}); err != nil {
			return nil, err
		}
		return "loaded: " + in.Skill, nil
	}
	return t.answer, nil
}

func (t *c7RawTool) count() int64 { return t.calls.Load() }

// c7ScriptedModel answers a scripted sequence of messages and records every
// request it receives.
type c7ScriptedModel struct {
	name   string
	mu     sync.Mutex
	steps  []func(req model.Request) model.Message
	sent   []model.Request
	called chan struct{}
}

func newC7Model(name string, steps ...func(req model.Request) model.Message) *c7ScriptedModel {
	return &c7ScriptedModel{name: name, steps: steps, called: make(chan struct{}, 16)}
}

func (m *c7ScriptedModel) GenerateContent(ctx context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	m.sent = append(m.sent, *req)
	step := func(model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "default"}
	}
	if len(m.steps) > 0 {
		step = m.steps[0]
		m.steps = m.steps[1:]
	}
	m.mu.Unlock()
	select {
	case m.called <- struct{}{}:
	default:
	}
	msg := step(*req)
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Choices: []model.Choice{{Message: msg}}, Done: true}
	close(ch)
	return ch, nil
}

func (m *c7ScriptedModel) Info() model.Info { return model.Info{Name: m.name} }

func (m *c7ScriptedModel) requests() []model.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]model.Request(nil), m.sent...)
}

func (m *c7ScriptedModel) requestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

func c7Call(id, name, args string) model.ToolCall {
	return model.ToolCall{
		ID:       id,
		Type:     "function",
		Function: model.FunctionDefinitionParam{Name: name, Arguments: []byte(args)},
	}
}

// c7Chain is the in-memory session chain face and commit face used by the
// frozen isomorphism checks. It can be switched to fail commits on demand.
type c7Chain struct {
	mu      sync.Mutex
	prefix  string
	byAddr  map[event.Address][]event.Event
	history map[event.Address][]model.Message
	next    int
	fail    bool
	failErr error
	commits int
}

func newC7Chain(prefix string) *c7Chain {
	return &c7Chain{prefix: prefix, byAddr: map[event.Address][]event.Event{}, history: map[event.Address][]model.Message{}}
}

func (c *c7Chain) setFail(fail bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail = fail
	c.failErr = err
}

func (c *c7Chain) commit(evt event.Event) (event.EventID, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fail {
		if c.failErr != nil {
			return "", c.failErr
		}
		return "", errors.New("c7: injected commit failure")
	}
	c.next++
	if evt.Key == "" {
		evt.Key = event.EventID(fmt.Sprintf("%s-fact-%d", c.prefix, c.next))
	}
	evt.Meta = cloneC7Meta(evt.Meta)
	addr := evt.Owner
	c.byAddr[addr] = append(c.byAddr[addr], evt)
	c.commits++
	return evt.Key, nil
}

func (c *c7Chain) land(evt event.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if evt.Key == "" {
		c.next++
		evt.Key = event.EventID(fmt.Sprintf("%s-fact-%d", c.prefix, c.next))
	}
	c.byAddr[evt.Owner] = append(c.byAddr[evt.Owner], evt)
}

func (c *c7Chain) SessionFacts(addr event.Address) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]event.Event(nil), c.byAddr[addr]...)
}

func (c *c7Chain) factsOf(addr event.Address) []event.Event {
	return c.SessionFacts(addr)
}

func (c *c7Chain) allFacts() []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []event.Event
	for _, list := range c.byAddr {
		out = append(out, list...)
	}
	return out
}

func (c *c7Chain) hasFact(key event.EventID) bool {
	for _, evt := range c.allFacts() {
		if evt.Key == key {
			return true
		}
	}
	return false
}

func cloneC7Meta(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// c7Observer counts every PostHook invocation by committed fact identity and
// keeps the observation types seen.
type c7Observer struct {
	mu     sync.Mutex
	counts map[event.EventID]int
	types  map[event.EventID]string
	meta   map[event.EventID]map[string]string
	owner  map[event.EventID]event.Address
}

func newC7Observer() *c7Observer {
	return &c7Observer{
		counts: map[event.EventID]int{},
		types:  map[event.EventID]string{},
		meta:   map[event.EventID]map[string]string{},
		owner:  map[event.EventID]event.Address{},
	}
}

func (o *c7Observer) observe(_ context.Context, fact plugin.FactObservation) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.counts[fact.Record.ID]++
	o.types[fact.Record.ID] = fact.Record.Type
	o.meta[fact.Record.ID] = cloneC7Meta(fact.Record.Meta)
	o.owner[fact.Record.ID] = fact.Scope
	return nil
}

func (o *c7Observer) countOf(id event.EventID) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.counts[id]
}

func (o *c7Observer) total() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	total := 0
	for _, count := range o.counts {
		total += count
	}
	return total
}

func (o *c7Observer) snapshot() *c7Observer {
	o.mu.Lock()
	defer o.mu.Unlock()
	dup := newC7Observer()
	for k, v := range o.counts {
		dup.counts[k] = v
	}
	for k, v := range o.types {
		dup.types[k] = v
	}
	for k, v := range o.meta {
		dup.meta[k] = cloneC7Meta(v)
	}
	for k, v := range o.owner {
		dup.owner[k] = v
	}
	return dup
}

func c7writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func c7lastSystemMessage(msgs []model.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == model.RoleSystem {
			return msgs[i].Content
		}
	}
	return ""
}

func c7containsMessage(msgs []model.Message, marker string) bool {
	for _, msg := range msgs {
		if strings.Contains(msg.Content, marker) {
			return true
		}
	}
	return false
}

func c7hasToolContent(msgs []model.Message, callID, marker string) bool {
	for _, msg := range msgs {
		if msg.Role == model.RoleTool && msg.ToolID == callID && strings.Contains(msg.Content, marker) {
			return true
		}
	}
	return false
}

// TestLoopDispatchEnforcesKernelGovernanceSinglePostHookAndTailSystem governs raw tool calls with one PostHook per fact and a tail system message.
func TestLoopDispatchEnforcesKernelGovernanceSinglePostHookAndTailSystem(t *testing.T) {
	ctx := context.Background()
	rootA := t.TempDir()
	mainPrompt := filepath.Join(rootA, "prompts", "main.md")
	workerPrompt := filepath.Join(rootA, "prompts", "worker.md")
	c7writeFile(t, mainPrompt, "PROMPT_MAIN_V1")
	c7writeFile(t, workerPrompt, "PROMPT_WORKER_V1")

	const (
		promptMainV2  = "PROMPT_MAIN_FRESH_V2"
		promptWorkV2  = "PROMPT_WORKER_FRESH_V2"
		mainSkillBody = "MAIN_SKILL_BODY_MARKER"
		workSkillBody = "WORKER_SKILL_BODY_MARKER"
		forbidBody    = "FORBIDDEN_SKILL_BODY_MARKER"
	)

	observer := newC7Observer()
	callHook := plugin.CallHook(func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		switch in.ToolName {
		case "blocked_regular", "set_blocked":
			return in, plugin.Deny("blocked regular tool", "governance.critical"), nil
		case "mcp_tool":
			if strings.Contains(string(in.Arguments), "blocked") {
				return in, plugin.Hold("mcp call needs approval", "governance.critical", "approval-mcp-1"), nil
			}
		case "skill_load":
			if strings.Contains(string(in.Arguments), "forbidden") {
				return in, plugin.Deny("forbidden skill load", "governance.critical"), nil
			}
		}
		return in, plugin.Allow(), nil
	})
	flowA, err := plugin.NewFlow(plugin.Bundle{
		Name:      "c7-governance",
		CallHooks: []plugin.CallHook{callHook},
		RequestHooks: []plugin.RequestHook{func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			in.DynamicSystem = append(in.DynamicSystem, "PRE_REQUEST_SYSTEM_MARKER")
			return in, plugin.Allow(), nil
		}},
		FactObservers: []plugin.FactObserver{observer.observe},
	})
	if err != nil {
		t.Fatalf("build flow A: %v", err)
	}

	skillBodies := map[string]string{
		"main-skill":      mainSkillBody,
		"worker-skill":    workSkillBody,
		"forbidden-skill": forbidBody,
	}
	setBlocked := &c7RawTool{name: "set_blocked", answer: "should-not-run"}
	mainResources := state.NewToolResources("main-resources")
	mainResources.Register(state.ToolKindFunction, "test", setBlocked)
	mainTools := []trpctool.Tool{
		&c7RawTool{name: "blocked_regular", answer: "should-not-run"},
		&c7RawTool{name: "mcp_tool", answer: "mcp-ok"},
		&c7RawTool{name: "skill_load", skillBodies: skillBodies},
		&c7RawTool{name: "regular_echo", answer: "echo-ok"},
	}
	workerTools := []trpctool.Tool{
		&c7RawTool{name: "blocked_regular", answer: "should-not-run"},
		&c7RawTool{name: "mcp_tool", answer: "mcp-ok"},
		&c7RawTool{name: "skill_load", skillBodies: skillBodies},
	}

	mainAddr := event.Address{AgentID: "main-agent", SessionID: "main-session"}
	workerAddr := event.Address{AgentID: "worker-agent", SessionID: "worker-session"}

	mainModel := newC7Model("main-model",
		func(_ model.Request) model.Message {
			c7writeFile(t, mainPrompt, promptMainV2)
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				c7Call("call-main-skill", "skill_load", `{"skill":"main-skill"}`),
				c7Call("call-main-regular", "regular_echo", `{}`),
				c7Call("call-main-blocked", "blocked_regular", `{}`),
				c7Call("call-main-mcp", "mcp_tool", `{"mode":"blocked"}`),
				c7Call("call-main-forbidden", "skill_load", `{"skill":"forbidden-skill"}`),
				c7Call("call-main-set", "set_blocked", `{}`),
			}}
		},
		func(_ model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "main-final"}
		},
	)
	workerModel := newC7Model("worker-model",
		func(_ model.Request) model.Message {
			c7writeFile(t, workerPrompt, promptWorkV2)
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				c7Call("call-worker-skill", "skill_load", `{"skill":"worker-skill"}`),
				c7Call("call-worker-blocked", "blocked_regular", `{}`),
				c7Call("call-worker-mcp", "mcp_tool", `{"mode":"blocked"}`),
				c7Call("call-worker-forbidden", "skill_load", `{"skill":"forbidden-skill"}`),
			}}
		},
		func(_ model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "worker-final"}
		},
	)

	bindingsA, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		mainAddr.AgentID: {
			Model: mainModel,
			Tools: mainTools,
			Flow:  flowA,
			PromptSource: state.PromptSource{
				Root:    rootA,
				Files:   []config.FileRef{{Path: "prompts/main.md", Kind: config.FileKindPrompt}},
				Version: "v1",
			},
		},
		workerAddr.AgentID: {
			Model: workerModel,
			Tools: workerTools,
			Flow:  flowA,
			PromptSource: state.PromptSource{
				Root:    rootA,
				Files:   []config.FileRef{{Path: "prompts/worker.md", Kind: config.FileKindPrompt}},
				Version: "v1",
			},
		},
	})
	if err != nil {
		t.Fatalf("build bindings A: %v", err)
	}
	chainA := newC7Chain("a")
	loopA := NewLoop(bindingsA, state.NewOccupancy(), "instance-a")
	loopA.SetChain(chainA)
	loopA.SetFactCommitter(factCommitterOf(chainA.commit))
	loopA.SetApprovalBook(approval.NewApprovalManager(time.Hour))
	t.Cleanup(func() { stopLoopAndJoin(loopA) })

	mainReady := []event.Event{{
		Key:       event.EventID("input-main-1"),
		Type:      event.TypeExternalInput,
		Timestamp: time.Now(),
		Owner:     mainAddr,
		Source:    mainAddr,
		Target:    mainAddr,
		Message:   model.Message{Role: model.RoleUser, Content: "run main"},
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	}}
	turn, err := loopA.drive(ctx, Invocation{
		InvocationID: "inv-main-1",
		Address:      mainAddr,
		Instance:     "instance-a",
		Ready:        mainReady,
	})
	if err != nil {
		t.Fatalf("main drive failed: %v", err)
	}
	if turn.DecisionCount != 2 || turn.Terminal != model.KindCompleted {
		t.Fatalf("main turn = (%v, %d decisions), want two decisions and completed", turn.Terminal, turn.DecisionCount)
	}
	mainReqs := mainModel.requests()
	if len(mainReqs) != 2 {
		t.Fatalf("main model requests = %d, want 2", len(mainReqs))
	}
	mainTail := c7lastSystemMessage(mainReqs[1].Messages)
	if !strings.Contains(mainTail, promptMainV2) {
		t.Fatalf("main round 2 trailing RoleSystem = %q, want fresh prompt %q", mainTail, promptMainV2)
	}
	if !strings.Contains(mainTail, mainSkillBody) {
		t.Fatalf("main round 2 trailing RoleSystem = %q, want loaded skill body %q", mainTail, mainSkillBody)
	}
	if !strings.Contains(mainTail, "PRE_REQUEST_SYSTEM_MARKER") {
		t.Fatalf("main round 2 trailing RoleSystem = %q, want the PreRequest dynamic segment", mainTail)
	}
	if last := mainReqs[1].Messages[len(mainReqs[1].Messages)-1]; last.Role != model.RoleSystem {
		t.Fatalf("main round 2 last message role = %v, want RoleSystem", last.Role)
	}
	if strings.Contains(mainTail, forbidBody) || strings.Contains(mainTail, workSkillBody) {
		t.Fatalf("main round 2 trailing RoleSystem leaked another skill body: %q", mainTail)
	}
	if !c7hasToolContent(mainReqs[1].Messages, "call-main-regular", "echo-ok") {
		t.Fatalf("main round 2 transcript misses the raw tool result of regular_echo: %+v", mainReqs[1].Messages)
	}

	mainToolByName := map[string]*c7RawTool{}
	for _, tool := range mainTools {
		raw := tool.(*c7RawTool)
		mainToolByName[raw.name] = raw
	}
	if mainToolByName["blocked_regular"].count() != 0 {
		t.Fatalf("blocked_regular ran %d times on main turn, want 0", mainToolByName["blocked_regular"].count())
	}
	if mainToolByName["skill_load"].count() != 1 {
		t.Fatalf("skill_load ran %d times on main turn, want 1 allowed execution", mainToolByName["skill_load"].count())
	}
	if mainToolByName["regular_echo"].count() != 1 {
		t.Fatalf("regular_echo ran %d times on main turn, want 1", mainToolByName["regular_echo"].count())
	}
	if setBlocked.count() != 0 {
		t.Fatalf("set_blocked from AgentBinding.Set ran %d times, want 0", setBlocked.count())
	}

	workerToolsByName := map[string]*c7RawTool{}
	for _, tool := range workerTools {
		raw := tool.(*c7RawTool)
		workerToolsByName[raw.name] = raw
	}
	workerBinding, err := bindingsA.Get(workerAddr.AgentID)
	if err != nil {
		t.Fatalf("get worker binding: %v", err)
	}
	delegated, err := loopA.SubmitDelegated(ctx, DelegatedInput{
		Site:        workerAddr,
		Binding:     workerBinding,
		Request:     "run worker",
		Instruction: "worker instruction",
	})
	if err != nil {
		t.Fatalf("delegate failed: %v", err)
	}
	if delegated.Status != task.StatusSettled || delegated.Body != "worker-final" {
		t.Fatalf("delegated answer = (%v, %q), want settled worker-final", delegated.Status, delegated.Body)
	}
	workerReqs := workerModel.requests()
	if len(workerReqs) != 2 {
		t.Fatalf("worker model requests = %d, want 2", len(workerReqs))
	}
	workerTail := c7lastSystemMessage(workerReqs[1].Messages)
	if !strings.Contains(workerTail, promptWorkV2) {
		t.Fatalf("worker round 2 trailing RoleSystem = %q, want fresh prompt %q", workerTail, promptWorkV2)
	}
	if !strings.Contains(workerTail, workSkillBody) {
		t.Fatalf("worker round 2 trailing RoleSystem = %q, want loaded skill body %q", workerTail, workSkillBody)
	}
	if !strings.Contains(workerTail, "PRE_REQUEST_SYSTEM_MARKER") {
		t.Fatalf("worker round 2 trailing RoleSystem = %q, want the PreRequest dynamic segment", workerTail)
	}
	if last := workerReqs[1].Messages[len(workerReqs[1].Messages)-1]; last.Role != model.RoleSystem {
		t.Fatalf("worker round 2 last message role = %v, want RoleSystem", last.Role)
	}
	if strings.Contains(workerTail, mainSkillBody) || strings.Contains(workerTail, forbidBody) {
		t.Fatalf("worker round 2 trailing RoleSystem leaked another skill body: %q", workerTail)
	}
	if workerToolsByName["blocked_regular"].count() != 0 {
		t.Fatalf("blocked_regular ran %d times on worker turn, want 0", workerToolsByName["blocked_regular"].count())
	}
	if workerToolsByName["skill_load"].count() != 1 {
		t.Fatalf("skill_load ran %d times on worker turn, want 1 allowed execution", workerToolsByName["skill_load"].count())
	}

	if _, ok := bindingsA.SkillLedger().Get(mainAddr, "main-skill"); !ok {
		t.Fatalf("bindings A skill ledger misses main-skill for %+v", mainAddr)
	}
	if _, ok := bindingsA.SkillLedger().Get(workerAddr, "worker-skill"); !ok {
		t.Fatalf("bindings A skill ledger misses worker-skill for %+v", workerAddr)
	}
	if _, ok := bindingsA.SkillLedger().Get(mainAddr, "forbidden-skill"); ok {
		t.Fatalf("forbidden skill load was recorded despite the deny verdict")
	}

	mainGovernance := 0
	workerGovernance := 0
	for _, evt := range chainA.allFacts() {
		if evt.Type != event.TypeGovernance {
			continue
		}
		if evt.Owner == mainAddr {
			mainGovernance++
		}
		if evt.Owner == workerAddr {
			workerGovernance++
		}
	}
	if mainGovernance < 4 || workerGovernance < 3 {
		t.Fatalf("governance facts = (main %d, worker %d), want at least three blocked facts per turn and four for main", mainGovernance, workerGovernance)
	}
	foundHold := false
	for _, evt := range chainA.allFacts() {
		if evt.Type != event.TypeGovernance {
			continue
		}
		fp := string(evt.Key)
		if fp == "" {
			t.Fatalf("governance fact has no identity: %+v", evt)
		}
		if evt.Meta["governance.verdict"] == string(plugin.VerdictHold) {
			foundHold = true
		}
	}
	if !foundHold {
		t.Fatalf("governance facts hold no VerdictHold record for the parked MCP call")
	}

	rootB := t.TempDir()
	mainPromptB := filepath.Join(rootB, "prompts", "main.md")
	c7writeFile(t, mainPromptB, "PROMPT_INSTANCE_B_ONLY")
	modelB := newC7Model("main-model-b", func(_ model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "b-final"}
	})
	flowB, err := plugin.NewFlow(plugin.Bundle{
		Name:          "c7-observer-b",
		FactObservers: []plugin.FactObserver{observer.observe},
	})
	if err != nil {
		t.Fatalf("build flow B: %v", err)
	}
	bindingsB, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		mainAddr.AgentID: {
			Model: modelB,
			Flow:  flowB,
			PromptSource: state.PromptSource{
				Root:  rootB,
				Files: []config.FileRef{{Path: "prompts/main.md", Kind: config.FileKindPrompt}},
			},
		},
		workerAddr.AgentID: {
			Model: modelB,
			Flow:  flowB,
			PromptSource: state.PromptSource{
				Root:  rootB,
				Files: []config.FileRef{{Path: "prompts/main.md", Kind: config.FileKindPrompt}},
			},
		},
	})
	if err != nil {
		t.Fatalf("build bindings B: %v", err)
	}
	if len(bindingsB.SkillLedger().SkillsFor(mainAddr)) != 0 || len(bindingsB.SkillLedger().SkillsFor(workerAddr)) != 0 {
		t.Fatalf("bindings B skill ledger inherited skills from bindings A")
	}
	chainB := newC7Chain("b")
	loopB := NewLoop(bindingsB, state.NewOccupancy(), "instance-b")
	loopB.SetChain(chainB)
	loopB.SetFactCommitter(factCommitterOf(chainB.commit))
	t.Cleanup(func() { stopLoopAndJoin(loopB) })
	if _, err := loopB.drive(ctx, Invocation{
		InvocationID: "inv-b-1",
		Address:      mainAddr,
		Instance:     "instance-b",
		Ready: []event.Event{{
			Key:     event.EventID("input-b-1"),
			Type:    event.TypeExternalInput,
			Owner:   mainAddr,
			Source:  mainAddr,
			Target:  mainAddr,
			Message: model.Message{Role: model.RoleUser, Content: "run b"},
		}},
	}); err != nil {
		t.Fatalf("drive bindings B: %v", err)
	}
	reqsB := modelB.requests()
	if len(reqsB) != 1 {
		t.Fatalf("bindings B model requests = %d, want 1", len(reqsB))
	}
	if !c7containsMessage(reqsB[0].Messages, "PROMPT_INSTANCE_B_ONLY") {
		t.Fatalf("bindings B request misses its own live prompt: %+v", reqsB[0].Messages)
	}
	for _, leaked := range []string{mainSkillBody, workSkillBody, forbidBody, promptMainV2} {
		if c7containsMessage(reqsB[0].Messages, leaked) {
			t.Fatalf("bindings B request leaked marker %q from bindings A", leaked)
		}
	}

	obs := observer.snapshot()
	for _, evt := range append(chainA.allFacts(), chainB.allFacts()...) {
		if got := obs.countOf(evt.Key); got != 1 {
			t.Fatalf("fact %s (%s) observed %d times, want exactly 1", evt.Key, evt.Type, got)
		}
	}
	subInputs := 0
	toolResults := 0
	outputs := 0
	for id, count := range obs.counts {
		if count != 1 {
			t.Fatalf("observation of %s repeated %d times", id, count)
		}
		switch obs.types[id] {
		case event.TypeExternalInput:
			if obs.meta[id][delegatedPartMeta] != "" && obs.owner[id] == workerAddr {
				subInputs++
			}
		case event.TypeActionCommand:
			toolResults++
		case event.TypeAgentOutput:
			outputs++
		}
	}
	if subInputs == 0 {
		t.Fatalf("observer recorded no sub-agent input fact exactly once")
	}
	if toolResults < 3 {
		t.Fatalf("observer recorded %d tool result facts, want at least 3", toolResults)
	}
	if outputs < 2 {
		t.Fatalf("observer recorded %d output facts, want at least 2", outputs)
	}
}

// TestLoopRefusesUnwrappedBypassAndBackflowCommitFailure refuses unwrapped bypass and backflow commit failure without a fake chain.
func TestLoopRefusesUnwrappedBypassAndBackflowCommitFailure(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	c7writeFile(t, filepath.Join(root, "prompts", "main.md"), "PROMPT_NEG")
	hookErr := errors.New("c7 hook exploded")
	observer := newC7Observer()
	failingHook := plugin.CallHook(func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		switch in.ToolName {
		case "hook_error_tool":
			return in, plugin.Allow(), hookErr
		case "deny_tool":
			return in, plugin.Deny("denied by policy", "governance.deny"), nil
		case "hold_tool":
			return in, plugin.Hold("held for review", "governance.hold", "approval-neg"), nil
		}
		return in, plugin.Allow(), nil
	})
	flow, err := plugin.NewFlow(plugin.Bundle{
		Name:          "c7-fail-closed",
		CallHooks:     []plugin.CallHook{failingHook},
		FactObservers: []plugin.FactObserver{observer.observe},
	})
	if err != nil {
		t.Fatalf("build failing flow: %v", err)
	}
	toolsFor := func() ([]trpctool.Tool, *c7RawTool, *c7RawTool, *c7RawTool) {
		errorTool := &c7RawTool{name: "hook_error_tool", answer: "no"}
		denyTool := &c7RawTool{name: "deny_tool", answer: "no"}
		holdTool := &c7RawTool{name: "hold_tool", answer: "no"}
		return []trpctool.Tool{errorTool, denyTool, holdTool}, errorTool, denyTool, holdTool
	}
	mainTools, mainErrTool, mainDenyTool, mainHoldTool := toolsFor()
	workerTools, workerErrTool, workerDenyTool, workerHoldTool := toolsFor()
	mainAddr := event.Address{AgentID: "neg-main", SessionID: "neg-main-session"}
	workerAddr := event.Address{AgentID: "neg-worker", SessionID: "neg-worker-session"}
	blockedCalls := func(prefix string) []model.ToolCall {
		return []model.ToolCall{
			c7Call(prefix+"-err", "hook_error_tool", `{}`),
			c7Call(prefix+"-deny", "deny_tool", `{}`),
			c7Call(prefix+"-hold", "hold_tool", `{}`),
		}
	}
	mainModel := newC7Model("neg-main-model",
		func(_ model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: blockedCalls("main")}
		},
		func(req model.Request) model.Message {
			for _, callID := range []string{"main-err", "main-deny", "main-hold"} {
				if !c7hasToolContent(req.Messages, callID, "") {
					return model.Message{Role: model.RoleAssistant, Content: "missing refusal " + callID}
				}
			}
			return model.Message{Role: model.RoleAssistant, Content: "main-blocked-final"}
		},
	)
	workerModel := newC7Model("neg-worker-model",
		func(_ model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: blockedCalls("worker")}
		},
		func(req model.Request) model.Message {
			for _, callID := range []string{"worker-err", "worker-deny", "worker-hold"} {
				if !c7hasToolContent(req.Messages, callID, "") {
					return model.Message{Role: model.RoleAssistant, Content: "missing refusal " + callID}
				}
			}
			return model.Message{Role: model.RoleAssistant, Content: "worker-blocked-final"}
		},
	)
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		mainAddr.AgentID: {
			Model: mainModel, Tools: mainTools, Flow: flow,
			PromptSource: state.PromptSource{Root: root, Files: []config.FileRef{{Path: "prompts/main.md", Kind: config.FileKindPrompt}}},
		},
		workerAddr.AgentID: {
			Model: workerModel, Tools: workerTools, Flow: flow,
			PromptSource: state.PromptSource{Root: root, Files: []config.FileRef{{Path: "prompts/main.md", Kind: config.FileKindPrompt}}},
		},
	})
	if err != nil {
		t.Fatalf("build negative bindings: %v", err)
	}
	chain := newC7Chain("neg")
	loop := NewLoop(bindings, state.NewOccupancy(), "neg-instance")
	loop.SetChain(chain)
	loop.SetFactCommitter(factCommitterOf(chain.commit))
	t.Cleanup(func() { stopLoopAndJoin(loop) })

	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-neg-main",
		Address:      mainAddr,
		Instance:     "neg-instance",
		Ready: []event.Event{{
			Key: "input-neg-main", Type: event.TypeExternalInput, Owner: mainAddr, Source: mainAddr, Target: mainAddr,
			Message: model.Message{Role: model.RoleUser, Content: "run negative main"},
		}},
	}); err != nil {
		t.Fatalf("negative main drive failed: %v", err)
	}
	if mainErrTool.count() != 0 || mainDenyTool.count() != 0 || mainHoldTool.count() != 0 {
		t.Fatalf("blocked main tools executed: error=%d deny=%d hold=%d, want all 0",
			mainErrTool.count(), mainDenyTool.count(), mainHoldTool.count())
	}
	mainReqs := mainModel.requests()
	if len(mainReqs) != 2 {
		t.Fatalf("negative main requests = %d, want 2", len(mainReqs))
	}
	if got := c7lastSystemMessage(mainReqs[1].Messages); !strings.Contains(got, "PROMPT_NEG") {
		t.Fatalf("negative main trailing RoleSystem = %q, want the prompt marker", got)
	}

	negWorkerBinding, err := bindings.Get(workerAddr.AgentID)
	if err != nil {
		t.Fatalf("get negative worker binding: %v", err)
	}
	delegated, err := loop.SubmitDelegated(ctx, DelegatedInput{
		Site:        workerAddr,
		Binding:     negWorkerBinding,
		Request:     "run negative worker",
		Instruction: "hold all",
	})
	if err != nil {
		t.Fatalf("negative delegate failed: %v", err)
	}
	if delegated.Status != task.StatusSettled || delegated.Body != "worker-blocked-final" {
		t.Fatalf("negative delegated answer = (%v, %q)", delegated.Status, delegated.Body)
	}
	if workerErrTool.count() != 0 || workerDenyTool.count() != 0 || workerHoldTool.count() != 0 {
		t.Fatalf("blocked worker tools executed: error=%d deny=%d hold=%d, want all 0",
			workerErrTool.count(), workerDenyTool.count(), workerHoldTool.count())
	}

	sawHookError := false
	governanceByOwner := map[event.Address]int{}
	for _, evt := range chain.allFacts() {
		if evt.Type != event.TypeGovernance {
			continue
		}
		governanceByOwner[evt.Owner]++
		if strings.Contains(evt.Meta["governance.error"], hookErr.Error()) {
			sawHookError = true
		}
	}
	if governanceByOwner[mainAddr] < 3 || governanceByOwner[workerAddr] < 3 {
		t.Fatalf("governance facts by owner = %+v, want at least three for main and worker", governanceByOwner)
	}
	if !sawHookError {
		t.Fatalf("governance facts miss the named hook error %q", hookErr.Error())
	}

	backflowAddr := event.Address{AgentID: "neg-backflow", SessionID: "neg-backflow-session"}
	backflowChain := newC7Chain("bf")
	backflowModel := newC7Model("neg-backflow-model", func(_ model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "resumed-output"}
	})
	backflowBindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		backflowAddr.AgentID: {
			Model:        backflowModel,
			Flow:         flow,
			PromptSource: state.PromptSource{Root: root, Files: []config.FileRef{{Path: "prompts/main.md", Kind: config.FileKindPrompt}}},
		},
	})
	if err != nil {
		t.Fatalf("build backflow bindings: %v", err)
	}
	backflowLoop := NewLoop(backflowBindings, state.NewOccupancy(), "neg-backflow-inst")
	backflowLoop.SetChain(backflowChain)
	backflowLoop.SetFactCommitter(factCommitterOf(backflowChain.commit))
	t.Cleanup(func() { stopLoopAndJoin(backflowLoop) })

	registry := task.NewMemoryRegistry()
	taskLedger := NewLedgerTasks(registry, task.NewMemoryAdmission(), func(_ context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
		return plugin.CommittedFact{ID: id, Type: factType, Body: body, Timestamp: time.Now().UTC()}, nil
	})
	backflowLoop.SetTaskLedger(taskLedger)
	const backflowTaskID = event.TaskID("task-backflow")
	if _, err := taskLedger.Admit(ctx, task.Spec{TaskID: backflowTaskID, CallID: "call-backflow", Source: backflowAddr, Target: backflowAddr}); err != nil {
		t.Fatalf("admit backflow task: %v", err)
	}
	if err := taskLedger.Settle(ctx, backflowAddr, backflowTaskID, task.StatusSettled, "settled-backflow-body", "result-backflow-fact"); err != nil {
		t.Fatalf("settle backflow task: %v", err)
	}

	consumers := NewConsumers(backflowLoop, ctx, nil)
	backflowLoop.SetConsumers(consumers)
	t.Cleanup(func() { stopConsumersAndJoin(consumers) })
	reflowKey := event.EventID("task-reflow-" + string(backflowTaskID))
	injected := errors.New("c7 injected backflow commit failure")
	backflowChain.setFail(true, injected)
	consumer := consumers.Ensure(backflowAddr)
	if consumer == nil {
		t.Fatalf("mount backflow consumer failed")
	}
	waitRest := time.Now().Add(2 * time.Second)
	for !consumer.Resting() && time.Now().Before(waitRest) {
		time.Sleep(2 * time.Millisecond)
	}
	if backflowChain.hasFact(reflowKey) {
		t.Fatalf("failed reflow stage fabricated fact %s", reflowKey)
	}
	if len(taskLedger.PendingReflow(backflowAddr)) != 1 {
		t.Fatalf("failed reflow stage consumed task %s prematurely", backflowTaskID)
	}
	if backflowModel.requestCount() != 0 {
		t.Fatalf("failed reflow stage woke %d model decision(s), want 0", backflowModel.requestCount())
	}
	if observer.countOf(reflowKey) != 0 {
		t.Fatalf("failed reflow stage observed %s %d times, want 0", reflowKey, observer.countOf(reflowKey))
	}

	backflowChain.setFail(false, nil)
	backflowChain.land(event.Event{
		Key:       "input-backflow-unanswered",
		Type:      event.TypeExternalInput,
		Timestamp: time.Now(),
		Owner:     backflowAddr,
		Source:    backflowAddr,
		Target:    backflowAddr,
		Message:   model.Message{Role: model.RoleUser, Content: "UNANSWERED_INPUT_MARKER"},
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	})
	consumer.Wake()
	deadline := time.Now().Add(5 * time.Second)
	for backflowModel.requestCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	waitRest = time.Now().Add(2 * time.Second)
	for !consumer.Resting() && time.Now().Before(waitRest) {
		time.Sleep(2 * time.Millisecond)
	}
	if !backflowChain.hasFact(reflowKey) {
		t.Fatalf("reflow after recovery missed fact %s", reflowKey)
	}
	reflowFacts := 0
	for _, evt := range backflowChain.allFacts() {
		if evt.Key == reflowKey {
			reflowFacts++
		}
	}
	if reflowFacts != 1 {
		t.Fatalf("reflow fact %s landed %d times, want 1", reflowKey, reflowFacts)
	}
	if backflowModel.requestCount() != 1 {
		t.Fatalf("resumed consumption model requests = %d, want 1", backflowModel.requestCount())
	}
	backflowReqs := backflowModel.requests()
	if !c7containsMessage(backflowReqs[0].Messages, "UNANSWERED_INPUT_MARKER") {
		t.Fatalf("resumed request misses the real unanswered input fact: %+v", backflowReqs[0].Messages)
	}
	if !c7containsMessage(backflowReqs[0].Messages, "settled-backflow-body") {
		t.Fatalf("resumed request misses the staged reflow body: %+v", backflowReqs[0].Messages)
	}
	if left := taskLedger.PendingReflow(backflowAddr); len(left) != 0 {
		t.Fatalf("PendingReflow after completed turn = %+v, want empty", left)
	}
	outputCount := 0
	for _, evt := range backflowChain.allFacts() {
		if evt.Type == event.TypeAgentOutput {
			outputCount++
		}
	}
	if outputCount != 1 {
		t.Fatalf("resumed consumption output facts = %d, want 1", outputCount)
	}
	if got := observer.countOf(reflowKey); got != 1 {
		t.Fatalf("recovered reflow fact %s observed %d times, want 1", reflowKey, got)
	}
	if got := observer.countOf("input-backflow-unanswered"); got != 1 {
		t.Fatalf("unanswered input fact observed %d times, want 1", got)
	}
	obs := observer.snapshot()
	for id, count := range obs.counts {
		if count != 1 {
			t.Fatalf("post-recovery observation of %s repeated %d times", id, count)
		}
	}

	preDeniedFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "c7-pre-request-deny",
		RequestHooks: []plugin.RequestHook{func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			return in, plugin.Deny("request refused", "request.governance"), nil
		}},
	})
	if err != nil {
		t.Fatalf("build pre-request deny flow: %v", err)
	}
	preAddr := event.Address{AgentID: "neg-pre", SessionID: "neg-pre-session"}
	preModel := newC7Model("neg-pre-model", func(_ model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "should-not-run"}
	})
	preBindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		preAddr.AgentID: {Model: preModel, Flow: preDeniedFlow},
	})
	if err != nil {
		t.Fatalf("build pre-request bindings: %v", err)
	}
	preChain := newC7Chain("pre")
	preLoop := NewLoop(preBindings, state.NewOccupancy(), "neg-pre-inst")
	preLoop.SetChain(preChain)
	preLoop.SetFactCommitter(factCommitterOf(preChain.commit))
	t.Cleanup(func() { stopLoopAndJoin(preLoop) })
	_, preErr := preLoop.drive(ctx, Invocation{
		InvocationID: "inv-pre-denied",
		Address:      preAddr,
		Instance:     "neg-pre-inst",
		Ready: []event.Event{{
			Key: "input-pre-denied", Type: event.TypeExternalInput, Owner: preAddr, Source: preAddr, Target: preAddr,
			Message: model.Message{Role: model.RoleUser, Content: "deny this request"},
		}},
	})
	if !errors.Is(preErr, ErrRequestRefused) {
		t.Fatalf("PreRequest denial drive error = %v, want ErrRequestRefused", preErr)
	}
	if preModel.requestCount() != 0 {
		t.Fatalf("PreRequest denial reached %d model calls, want 0", preModel.requestCount())
	}
	if len(preChain.allFacts()) != 0 {
		t.Fatalf("PreRequest denial committed %d facts, want 0", len(preChain.allFacts()))
	}

	observerErr := errors.New("c7 observer failed")
	obsErrFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "c7-observer-error",
		FactObservers: []plugin.FactObserver{func(context.Context, plugin.FactObservation) error {
			return observerErr
		}},
	})
	if err != nil {
		t.Fatalf("build observer error flow: %v", err)
	}
	obsAddr := event.Address{AgentID: "neg-obs", SessionID: "neg-obs-session"}
	obsModel := newC7Model("neg-obs-model", func(_ model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "observed-answer"}
	})
	obsBindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		obsAddr.AgentID: {Model: obsModel, Flow: obsErrFlow},
	})
	if err != nil {
		t.Fatalf("build observer bindings: %v", err)
	}
	obsChain := newC7Chain("obs")
	obsLoop := NewLoop(obsBindings, state.NewOccupancy(), "neg-obs-inst")
	obsLoop.SetChain(obsChain)
	obsLoop.SetFactCommitter(factCommitterOf(obsChain.commit))
	t.Cleanup(func() { stopLoopAndJoin(obsLoop) })
	if _, err := obsLoop.drive(ctx, Invocation{
		InvocationID: "inv-obs-error",
		Address:      obsAddr,
		Instance:     "neg-obs-inst",
		Ready: []event.Event{{
			Key: "input-obs-error", Type: event.TypeExternalInput, Owner: obsAddr, Source: obsAddr, Target: obsAddr,
			Message: model.Message{Role: model.RoleUser, Content: "observe this"},
		}},
	}); err != nil {
		t.Fatalf("observer error drive = %v, want the committed turn", err)
	}
	losses := obsLoop.recordingLosses()
	if len(losses) == 0 || losses[0].Kind != "fact-observer" || !errors.Is(losses[0].Err, observerErr) {
		t.Fatalf("RecordingLosses = %+v, want the fact-observer loss wrapping %v", losses, observerErr)
	}
	outputFacts := 0
	for _, evt := range obsChain.allFacts() {
		if evt.Type == event.TypeAgentOutput {
			outputFacts++
		}
	}
	if outputFacts != 1 {
		t.Fatalf("observer error chain output facts = %d, want the committed fact kept once", outputFacts)
	}
}
