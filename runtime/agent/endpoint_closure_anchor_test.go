package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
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

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// w3ExpectedObservedWindow pins the upper bound of Loop.observed the anchor
// checks after injecting more facts than the window holds.
const w3ExpectedObservedWindow = 4096

type w3Tool struct {
	name   string
	answer string
	calls  atomic.Int64
}

func (t *w3Tool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name}
}

func (t *w3Tool) Call(context.Context, []byte) (any, error) {
	t.calls.Add(1)
	return t.answer, nil
}

func (t *w3Tool) count() int64 { return t.calls.Load() }

func w3Call(id, tool, args string) model.ToolCall {
	return model.ToolCall{
		ID:       id,
		Type:     "function",
		Function: model.FunctionDefinitionParam{Name: tool, Arguments: []byte(args)},
	}
}

type w3Model struct {
	name     string
	mu       sync.Mutex
	steps    []func(model.Request) model.Message
	requests []model.Request
}

func newW3Model(name string, steps ...func(model.Request) model.Message) *w3Model {
	return &w3Model{name: name, steps: steps}
}

func (m *w3Model) GenerateContent(_ context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	copied := *req
	copied.Messages = append([]model.Message(nil), req.Messages...)
	copied.ToolOrder = append([]string(nil), req.ToolOrder...)
	m.requests = append(m.requests, copied)
	step := func(model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "w3-default-done"}
	}
	if len(m.steps) > 0 {
		step = m.steps[0]
		m.steps = m.steps[1:]
	}
	m.mu.Unlock()
	msg := step(copied)
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Choices: []model.Choice{{Message: msg}}, Done: true}
	close(ch)
	return ch, nil
}

func (m *w3Model) Info() model.Info { return model.Info{Name: m.name} }

func (m *w3Model) requestSnapshots() []model.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]model.Request, len(m.requests))
	for i, req := range m.requests {
		copied := req
		copied.Messages = append([]model.Message(nil), req.Messages...)
		copied.ToolOrder = append([]string(nil), req.ToolOrder...)
		out[i] = copied
	}
	return out
}

type w3BlockingModel struct {
	name    string
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (m *w3BlockingModel) GenerateContent(context.Context, *model.Request) (<-chan *model.Response, error) {
	m.once.Do(func() { close(m.entered) })
	<-m.release
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "late-answer"}}}, Done: true}
	close(ch)
	return ch, nil
}

func (m *w3BlockingModel) Info() model.Info { return model.Info{Name: m.name} }

type w3Chain struct {
	mu      sync.Mutex
	prefix  string
	byAddr  map[event.Address][]event.Event
	history map[event.Address][]model.Message
	next    int
}

func newW3Chain(prefix string) *w3Chain {
	return &w3Chain{
		prefix:  prefix,
		byAddr:  map[event.Address][]event.Event{},
		history: map[event.Address][]model.Message{},
	}
}

func (c *w3Chain) commit(evt event.Event) (event.EventID, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	if evt.Key == "" {
		evt.Key = event.EventID(fmt.Sprintf("%s-fact-%d", c.prefix, c.next))
	}
	evt.Meta = w3CloneMeta(evt.Meta)
	c.byAddr[evt.Owner] = append(c.byAddr[evt.Owner], evt)
	return evt.Key, nil
}

func (c *w3Chain) SessionHistory(addr event.Address) []model.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]model.Message(nil), c.history[addr]...)
}

func (c *w3Chain) CommitHistory(addr event.Address, msgs []model.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.history[addr] = append(c.history[addr], msgs...)
}

func (c *w3Chain) SessionFacts(addr event.Address) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]event.Event(nil), c.byAddr[addr]...)
}

func (c *w3Chain) allFacts() []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []event.Event
	for _, list := range c.byAddr {
		out = append(out, list...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func w3CloneMeta(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

type w3Tasks struct {
	mu      sync.Mutex
	next    int
	entries map[event.TaskID]task.TaskEntry
}

func (t *w3Tasks) Admit(_ context.Context, spec task.Spec) (task.AdmissionReceipt, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.next++
	id := event.TaskID(fmt.Sprintf("w3-task-%d", t.next))
	spec.TaskID = id
	if t.entries == nil {
		t.entries = map[event.TaskID]task.TaskEntry{}
	}
	t.entries[id] = task.TaskEntry{TaskID: id, Spec: spec, Status: task.StatusAccepted}
	return task.AdmissionReceipt{
		CallID:   spec.CallID,
		TaskID:   id,
		Accepted: true,
		Kind:     task.AdmissionFresh,
	}, nil
}

func (t *w3Tasks) Settle(_ context.Context, _ event.Address, taskID event.TaskID, status task.Status, resultText string, resultEvent event.EventID) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, ok := t.entries[taskID]
	if !ok {
		return task.ErrTaskNotFound
	}
	entry.Status = status
	entry.ResultText = resultText
	entry.ResultEvent = resultEvent
	t.entries[taskID] = entry
	return nil
}

func (t *w3Tasks) PendingReflow(source event.Address) []task.TaskEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []task.TaskEntry
	for _, entry := range t.entries {
		if entry.Spec.Source == source && entry.Status.IsTerminal() && !entry.Consumed {
			out = append(out, entry)
		}
	}
	return out
}

func (t *w3Tasks) Consume(_ context.Context, _ event.Address, taskID event.TaskID, consumedEvent event.EventID) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, ok := t.entries[taskID]
	if !ok {
		return task.ErrTaskNotFound
	}
	entry.Consumed = true
	entry.ConsumedEvent = consumedEvent
	t.entries[taskID] = entry
	return nil
}

func (t *w3Tasks) UnsettledTasks(source ...event.Address) []task.TaskEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []task.TaskEntry
	hasFilter := len(source) > 0 && source[0] != (event.Address{})
	for _, entry := range t.entries {
		if hasFilter && entry.Spec.Source != source[0] {
			continue
		}
		if !entry.Status.IsTerminal() {
			out = append(out, entry)
		}
	}
	return out
}

type w3Hooks struct {
	mu             sync.Mutex
	requestByAgent map[event.AgentID]int
	allowedByAgent map[event.AgentID]int
	deniedByAgent  map[event.AgentID]int
}

func newW3Hooks() *w3Hooks {
	return &w3Hooks{
		requestByAgent: map[event.AgentID]int{},
		allowedByAgent: map[event.AgentID]int{},
		deniedByAgent:  map[event.AgentID]int{},
	}
}

func (h *w3Hooks) request(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
	h.mu.Lock()
	h.requestByAgent[in.Address.AgentID]++
	h.mu.Unlock()
	in.DynamicSystem = append(in.DynamicSystem, "PRE_REQUEST_MARKER:"+string(in.Address.AgentID))
	return in, plugin.Allow(), nil
}

func (h *w3Hooks) call(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
	if in.ToolName == "blocked_tool" {
		h.mu.Lock()
		h.deniedByAgent[in.Address.AgentID]++
		h.mu.Unlock()
		return in, plugin.Deny("blocked by w3 policy", "w3.policy"), nil
	}
	h.mu.Lock()
	h.allowedByAgent[in.Address.AgentID]++
	h.mu.Unlock()
	return in, plugin.Allow(), nil
}

func (h *w3Hooks) counts(agent event.AgentID) (request, allowed, denied int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.requestByAgent[agent], h.allowedByAgent[agent], h.deniedByAgent[agent]
}

type w3Observed struct {
	fact plugin.FactObservation
}

type w3Observer struct {
	mu     sync.Mutex
	counts map[event.EventID]int
	byID   map[event.EventID]w3Observed
}

func newW3Observer() *w3Observer {
	return &w3Observer{
		counts: map[event.EventID]int{},
		byID:   map[event.EventID]w3Observed{},
	}
}

func (o *w3Observer) observe(_ context.Context, fact plugin.FactObservation) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.counts[fact.Record.ID]++
	copied := fact
	copied.Record.Body = append([]byte(nil), fact.Record.Body...)
	copied.Record.Meta = w3CloneMeta(fact.Record.Meta)
	o.byID[fact.Record.ID] = w3Observed{fact: copied}
	return nil
}

func (o *w3Observer) countOf(id event.EventID) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.counts[id]
}

func (o *w3Observer) get(id event.EventID) (w3Observed, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	got, ok := o.byID[id]
	return got, ok
}

// w3CanonicalBody mirrors the committed event body schema of memory.EventBody
// byte for byte, so the anchor decodes bodies without importing memory from
// runtime/agent.
type w3CanonicalBody struct {
	Key          event.EventID      `json:"key"`
	Type         string             `json:"type"`
	Timestamp    int64              `json:"timestamp"`
	Owner        event.Address      `json:"owner"`
	Format       string             `json:"format"`
	Meta         map[string]string  `json:"meta,omitempty"`
	Message      model.Message      `json:"message"`
	Source       event.Address      `json:"source"`
	Target       event.Address      `json:"target"`
	InvocationID event.InvocationID `json:"invocation_id,omitempty"`
	TaskID       event.TaskID       `json:"task_id,omitempty"`
	InstanceID   event.InstanceID   `json:"instance_id,omitempty"`
	EpisodeID    event.EpisodeID    `json:"episode_id,omitempty"`
	DecisionID   event.DecisionID   `json:"decision_id,omitempty"`
	AttemptID    event.AttemptID    `json:"attempt_id,omitempty"`
	CallID       string             `json:"call_id,omitempty"`
	ApprovalID   string             `json:"approval_id,omitempty"`
}

func w3DecodeCanonicalBody(body []byte) (w3CanonicalBody, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return w3CanonicalBody{}, fmt.Errorf("unmarshal body fields: %w", err)
	}
	for _, required := range []string{"key", "type", "timestamp", "owner", "format", "message", "source", "target"} {
		if _, carried := fields[required]; !carried {
			return w3CanonicalBody{}, fmt.Errorf("body carries no top-level %q field", required)
		}
	}
	var decoded w3CanonicalBody
	if err := json.Unmarshal(body, &decoded); err != nil {
		return w3CanonicalBody{}, fmt.Errorf("unmarshal body: %w", err)
	}
	if decoded.Key == "" {
		return w3CanonicalBody{}, fmt.Errorf("body carries no event key")
	}
	return decoded, nil
}

func w3WriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func w3LastSystem(msgs []model.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == model.RoleSystem {
			return msgs[i].Content
		}
	}
	return ""
}

func w3SystemCount(msgs []model.Message) int {
	count := 0
	for _, msg := range msgs {
		if msg.Role == model.RoleSystem {
			count++
		}
	}
	return count
}

func w3Contains(msgs []model.Message, marker string) bool {
	for _, msg := range msgs {
		if strings.Contains(msg.Content, marker) {
			return true
		}
	}
	return false
}

func w3HasTool(order []string, name string) bool {
	for _, candidate := range order {
		if candidate == name {
			return true
		}
	}
	return false
}

func w3ContainsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func w3MustFlow(t *testing.T, name string) *plugin.Flow {
	t.Helper()
	flow, err := plugin.NewFlow(plugin.Bundle{Name: name})
	if err != nil {
		t.Fatalf("build flow %s: %v", name, err)
	}
	return flow
}

func w3ValidateChain(t *testing.T, label string, chain *w3Chain, observer *w3Observer) {
	t.Helper()
	facts := chain.allFacts()
	if len(facts) == 0 {
		t.Fatalf("%s: chain carries no fact", label)
	}
	decodeFailures := 0
	firstDecodeFailure := ""
	for _, evt := range facts {
		count := observer.countOf(evt.Key)
		if count != 1 {
			t.Errorf("%s: fact %s (%s) observed %d times, want exactly 1", label, evt.Key, evt.Type, count)
			continue
		}
		observed, ok := observer.get(evt.Key)
		if !ok {
			t.Errorf("%s: fact %s missing from observer records", label, evt.Key)
			continue
		}
		record := observed.fact.Record
		if record.ID != evt.Key || record.Type != evt.Type {
			t.Errorf("%s: record identity = (%s, %s), want (%s, %s)", label, record.ID, record.Type, evt.Key, evt.Type)
		}
		if record.BodyLen != int64(len(record.Body)) {
			t.Errorf("%s: fact %s BodyLen = %d, want %d", label, evt.Key, record.BodyLen, len(record.Body))
		}
		decoded, err := w3DecodeCanonicalBody(record.Body)
		if err != nil {
			decodeFailures++
			if firstDecodeFailure == "" {
				firstDecodeFailure = fmt.Sprintf("fact %s (%s): %v", evt.Key, evt.Type, err)
			}
			continue
		}
		if decoded.Key != evt.Key || decoded.Type != evt.Type {
			t.Errorf("%s: decoded body identity = (%s, %s), want (%s, %s)", label, decoded.Key, decoded.Type, evt.Key, evt.Type)
		}
		if decoded.Timestamp != evt.Timestamp.UnixMilli() {
			t.Errorf("%s: fact %s timestamp = %d, want %d", label, evt.Key, decoded.Timestamp, evt.Timestamp.UnixMilli())
		}
		if decoded.Owner != evt.Owner || decoded.Source != evt.Source || decoded.Target != evt.Target {
			t.Errorf("%s: fact %s addresses = (%+v, %+v, %+v), want (%+v, %+v, %+v)", label, evt.Key, decoded.Owner, decoded.Source, decoded.Target, evt.Owner, evt.Source, evt.Target)
		}
		if decoded.Format != "tagent.event.v1" {
			t.Errorf("%s: fact %s format = %q, want %q", label, evt.Key, decoded.Format, "tagent.event.v1")
		}
		if !reflect.DeepEqual(decoded.Message, evt.Message) {
			t.Errorf("%s: fact %s decoded message = %+v, want %+v", label, evt.Key, decoded.Message, evt.Message)
		}
		if len(evt.Meta) > 0 && !reflect.DeepEqual(decoded.Meta, evt.Meta) {
			t.Errorf("%s: fact %s decoded meta = %v, want %v", label, evt.Key, decoded.Meta, evt.Meta)
		}
		if len(evt.Meta) == 0 && len(decoded.Meta) != 0 {
			t.Errorf("%s: fact %s decoded meta = %v, want empty", label, evt.Key, decoded.Meta)
		}
		if decoded.InvocationID != evt.InvocationID || decoded.TaskID != evt.TaskID || decoded.InstanceID != evt.InstanceID ||
			decoded.EpisodeID != evt.EpisodeID || decoded.DecisionID != evt.DecisionID || decoded.AttemptID != evt.AttemptID ||
			decoded.CallID != evt.CallID || decoded.ApprovalID != evt.ApprovalID {
			t.Errorf("%s: fact %s lineage did not round-trip", label, evt.Key)
		}
		if observed.fact.Scope != evt.Owner {
			t.Errorf("%s: fact %s scope = %+v, want owner %+v", label, evt.Key, observed.fact.Scope, evt.Owner)
		}
		if observed.fact.AgentID != evt.Owner.AgentID {
			t.Errorf("%s: fact %s observation agent = %q, want %q", label, evt.Key, observed.fact.AgentID, evt.Owner.AgentID)
		}
		if observed.fact.SessionID != evt.Owner.SessionID {
			t.Errorf("%s: fact %s observation session = %q, want %q", label, evt.Key, observed.fact.SessionID, evt.Owner.SessionID)
		}
	}
	if decodeFailures > 0 {
		t.Errorf("%s: %d of %d observed bodies are not canonical event bodies (first: %s)", label, decodeFailures, len(facts), firstDecodeFailure)
	}
}

func w3TypeCounts(facts []event.Event) map[string]int {
	counts := map[string]int{}
	for _, evt := range facts {
		counts[evt.Type]++
	}
	return counts
}

// TestLoopDelegatedSubagentObservesAllFactsAndDrainsBounded checks main and delegated sub-agent governance, observation and bounded drain.
func TestLoopDelegatedSubagentObservesAllFactsAndDrainsBounded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	root := t.TempDir()
	w3WriteFile(t, filepath.Join(root, "prompts", "main.md"), "MAIN_PROMPT_MARKER_V1")
	w3WriteFile(t, filepath.Join(root, "prompts", "worker.md"), "WORKER_PROMPT_MARKER_V1")
	w3WriteFile(t, filepath.Join(root, "prompts", "dyn.md"), "DYNAMIC_PROMPT_MARKER_V1")
	w3WriteFile(t, filepath.Join(root, "prompts", "slow.md"), "SLOW_PROMPT_MARKER_V1")
	w3WriteFile(t, filepath.Join(root, "prompts", "restart.md"), "RESTART_PROMPT_MARKER_V1")

	hooks := newW3Hooks()
	observer := newW3Observer()
	flow, err := plugin.NewFlow(plugin.Bundle{
		Name:          "w3-governance",
		RequestHooks:  []plugin.RequestHook{hooks.request},
		CallHooks:     []plugin.CallHook{hooks.call},
		FactObservers: []plugin.FactObserver{observer.observe},
	})
	if err != nil {
		t.Fatalf("build w3 flow: %v", err)
	}

	mainAddr := event.Address{AgentID: "w3-main", SessionID: "w3-main-session"}
	workerSite := event.Address{AgentID: "w3-worker", SessionID: "w3-main-session#sub:call-worker"}
	dynSite := event.Address{AgentID: "w3-dynamic", SessionID: "w3-main-session#sub:call-dyn"}
	slowSite := event.Address{AgentID: "w3-slow", SessionID: "w3-main-session#sub:call-slow"}
	restartSite := event.Address{AgentID: "w3-restart", SessionID: "w3-main-session#sub:call-restart"}

	mainBlocked := &w3Tool{name: "blocked_tool", answer: "should-not-run"}
	mainEcho := &w3Tool{name: "echo_tool", answer: "main-echo"}
	mainOnly := &w3Tool{name: "main_only_tool", answer: "main-only"}
	mainTools := []trpctool.Tool{mainBlocked, mainEcho, mainOnly}

	workerBlocked := &w3Tool{name: "blocked_tool", answer: "should-not-run"}
	workerEcho := &w3Tool{name: "echo_tool", answer: "worker-echo"}
	workerSet := state.NewToolResources("w3-worker-set")
	setTool := &w3Tool{name: "declared_from_set", answer: "set-tool-ok"}
	workerSet.Register(state.ToolKindFunction, "w3-test", setTool)
	workerTools := []trpctool.Tool{workerBlocked, workerEcho}

	dynBlocked := &w3Tool{name: "blocked_tool", answer: "should-not-run"}
	dynEcho := &w3Tool{name: "echo_tool", answer: "dynamic-echo"}
	dynTools := []trpctool.Tool{dynBlocked, dynEcho}

	restartBlocked := &w3Tool{name: "blocked_tool", answer: "should-not-run"}
	restartEcho := &w3Tool{name: "echo_tool", answer: "restart-echo"}
	restartTools := []trpctool.Tool{restartBlocked, restartEcho}

	mainModel := newW3Model("w3-main-model",
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				w3Call("w3-call-main-blocked", "blocked_tool", `{}`),
				w3Call("w3-call-main-echo", "echo_tool", `{}`),
			}}
		},
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "main-done"}
		},
	)
	workerModel := newW3Model("w3-worker-model",
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				w3Call("w3-call-worker-blocked", "blocked_tool", `{}`),
				w3Call("w3-call-worker-echo", "echo_tool", `{}`),
				w3Call("w3-call-worker-set", "declared_from_set", `{}`),
			}}
		},
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "worker-done"}
		},
	)
	dynamicModel := newW3Model("w3-dynamic-model",
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				w3Call("w3-call-dyn-blocked", "blocked_tool", `{}`),
				w3Call("w3-call-dyn-echo", "echo_tool", `{}`),
			}}
		},
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "dynamic-done"}
		},
	)
	restartModel := newW3Model("w3-restart-model",
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				w3Call("w3-call-restart-blocked", "blocked_tool", `{}`),
				w3Call("w3-call-restart-echo", "echo_tool", `{}`),
			}}
		},
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "restart-done"}
		},
	)
	slowEntered := make(chan struct{})
	var slowEnteredOnce sync.Once
	slowModel := newW3Model("w3-slow-model", func(model.Request) model.Message {
		slowEnteredOnce.Do(func() { close(slowEntered) })
		time.Sleep(120 * time.Millisecond)
		return model.Message{Role: model.RoleAssistant, Content: "slow-done"}
	})

	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"w3-main": {
			Model: mainModel,
			Tools: mainTools,
			Flow:  flow,
			PromptSource: state.PromptSource{
				Files:   []config.FileRef{{Path: "prompts/main.md", Kind: config.FileKindPrompt}},
				Version: "main-v1",
			},
			FileSource: state.NewFileSource(root, nil),
		},
		"w3-worker": {
			Model: workerModel,
			Tools: workerTools,
			Flow:  flow,
			PromptSource: state.PromptSource{
				Files:   []config.FileRef{{Path: "prompts/worker.md", Kind: config.FileKindPrompt}},
				Version: "worker-v1",
			},
			FileSource: state.NewFileSource(root, nil),
			Set:        workerSet,
		},
		"w3-slow": {
			Model: slowModel,
			Flow:  flow,
			PromptSource: state.PromptSource{
				Files:   []config.FileRef{{Path: "prompts/slow.md", Kind: config.FileKindPrompt}},
				Version: "slow-v1",
			},
			FileSource: state.NewFileSource(root, nil),
		},
		"w3-restart": {
			Model: restartModel,
			Tools: restartTools,
			Flow:  flow,
			PromptSource: state.PromptSource{
				Files:   []config.FileRef{{Path: "prompts/restart.md", Kind: config.FileKindPrompt}},
				Version: "restart-v1",
			},
			FileSource: state.NewFileSource(root, nil),
		},
	})
	if err != nil {
		t.Fatalf("build bindings: %v", err)
	}
	chain := newW3Chain("w3")
	loop := NewLoop(bindings, state.NewOccupancy(), "w3-instance", nil)
	loop.SetHistory(chain)
	loop.SetFactCommit(chain.commit)
	t.Cleanup(loop.StopResidents)
	delegator := NewDelegator(&w3Tasks{}, bindings, "w3-instance")
	delegator.SetResident(loop)

	mainTurn, err := loop.drive(ctx, Invocation{
		InvocationID: "w3-inv-main",
		Address:      mainAddr,
		Instance:     "w3-instance",
		Ready: []event.Event{{
			Key:       event.EventID("w3-input-main-1"),
			Type:      event.TypeExternalInput,
			Timestamp: time.Now(),
			Owner:     mainAddr,
			Source:    mainAddr,
			Target:    mainAddr,
			Message:   model.Message{Role: model.RoleUser, Content: "run main"},
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
		}},
	})
	if err != nil {
		t.Fatalf("main drive failed: %v", err)
	}
	if mainTurn.Terminal != model.KindCompleted || mainTurn.DecisionCount != 2 {
		t.Errorf("main turn = (%v, %d decisions), want completed with 2 decisions", mainTurn.Terminal, mainTurn.DecisionCount)
	}
	mainReqs := mainModel.requestSnapshots()
	if len(mainReqs) != 2 {
		t.Errorf("main model requests = %d, want 2", len(mainReqs))
	}
	for at, req := range mainReqs {
		wantTail := "MAIN_PROMPT_MARKER_V1\n\nPRE_REQUEST_MARKER:w3-main"
		if got := w3LastSystem(req.Messages); got != wantTail {
			t.Errorf("main request %d tail system = %q, want %q", at, got, wantTail)
		}
		if got := w3SystemCount(req.Messages); got != 1 {
			t.Errorf("main request %d carries %d system messages, want exactly the trailing one", at, got)
		}
		if w3Contains(req.Messages[:len(req.Messages)-1], "MAIN_PROMPT_MARKER_V1") || w3Contains(req.Messages[:len(req.Messages)-1], "PRE_REQUEST_MARKER:w3-main") {
			t.Errorf("main request %d carries synthetic system material in the prefix", at)
		}
	}
	if mainBlocked.count() != 0 || mainEcho.count() != 1 || mainOnly.count() != 0 {
		t.Errorf("main tool counts = (blocked %d, echo %d, main_only %d), want (0, 1, 0)", mainBlocked.count(), mainEcho.count(), mainOnly.count())
	}
	if reqCount, allowed, denied := hooks.counts("w3-main"); reqCount < 1 || allowed < 1 || denied < 1 {
		t.Errorf("main hook counts = (request %d, allowed %d, denied %d), want all >= 1", reqCount, allowed, denied)
	}

	workerReceipt, err := delegator.Delegate(ctx, Delegation{
		InvocationID:  "w3-inv-main",
		DecisionID:    "w3-dec-main",
		CallID:        "call-worker",
		Sites:         DelegationSites{Target: workerSite, Issuer: mainAddr},
		TriggerSource: event.LineageDelegation,
	})
	if err != nil || !workerReceipt.Accepted || workerReceipt.Kind != task.AdmissionFresh {
		t.Fatalf("worker delegation admission = (%+v, %v), want a fresh accepted receipt", workerReceipt, err)
	}
	workerAnswer, err := delegator.Submit(ctx, DelegatedInput{
		Site:    workerSite,
		Binding: state.AgentBinding{Model: workerModel},
		Request: "run worker",
	})
	if err != nil || workerAnswer.Status != task.StatusSettled || workerAnswer.Body != "worker-done" {
		t.Fatalf("worker delegated answer = (%q, %q, %v), want settled worker-done", workerAnswer.Status, workerAnswer.Body, err)
	}
	workerReqs := workerModel.requestSnapshots()
	if len(workerReqs) != 2 {
		t.Errorf("worker model requests = %d, want 2", len(workerReqs))
	}
	for at, req := range workerReqs {
		wantTail := "WORKER_PROMPT_MARKER_V1\n\nPRE_REQUEST_MARKER:w3-worker"
		if got := w3LastSystem(req.Messages); got != wantTail {
			t.Errorf("worker request %d tail system = %q, want %q", at, got, wantTail)
		}
		if got := w3SystemCount(req.Messages); got != 1 {
			t.Errorf("worker request %d carries %d system messages, want exactly the trailing one", at, got)
		}
		for _, name := range []string{"blocked_tool", "echo_tool", "declared_from_set"} {
			if !w3HasTool(req.ToolOrder, name) {
				t.Errorf("worker request %d tool order %v misses %q", at, req.ToolOrder, name)
			}
		}
		if w3HasTool(req.ToolOrder, "main_only_tool") {
			t.Errorf("worker request %d leaked main-only tool: %v", at, req.ToolOrder)
		}
	}
	if workerBlocked.count() != 0 || workerEcho.count() != 1 || setTool.count() != 1 {
		t.Errorf("worker tool counts = (blocked %d, echo %d, set %d), want (0, 1, 1)", workerBlocked.count(), workerEcho.count(), setTool.count())
	}
	if reqCount, allowed, denied := hooks.counts("w3-worker"); reqCount < 1 || allowed < 1 || denied < 1 {
		t.Errorf("worker hook counts = (request %d, allowed %d, denied %d), want all >= 1", reqCount, allowed, denied)
	}

	dynReceipt, err := delegator.Delegate(ctx, Delegation{
		InvocationID:  "w3-inv-main",
		DecisionID:    "w3-dec-main",
		CallID:        "call-dyn",
		Sites:         DelegationSites{Target: dynSite, Issuer: mainAddr},
		TriggerSource: event.LineageDelegation,
	})
	if err != nil || !dynReceipt.Accepted || dynReceipt.Kind != task.AdmissionFresh {
		t.Fatalf("dynamic delegation admission = (%+v, %v), want a fresh accepted receipt", dynReceipt, err)
	}
	dynamicAnswer, err := delegator.Submit(ctx, DelegatedInput{
		Site: dynSite,
		Binding: state.AgentBinding{
			Model: dynamicModel,
			Tools: dynTools,
			PromptSource: state.PromptSource{
				Files: []config.FileRef{{Path: "prompts/dyn.md", Kind: config.FileKindPrompt}},
			},
		},
		Request: "run dynamic",
	})
	if err != nil || dynamicAnswer.Status != task.StatusSettled || dynamicAnswer.Body != "dynamic-done" {
		t.Fatalf("dynamic delegated answer = (%q, %q, %v), want settled dynamic-done", dynamicAnswer.Status, dynamicAnswer.Body, err)
	}
	dynReqs := dynamicModel.requestSnapshots()
	if len(dynReqs) != 2 {
		t.Errorf("dynamic model requests = %d, want 2", len(dynReqs))
	}
	for at, req := range dynReqs {
		wantTail := "DYNAMIC_PROMPT_MARKER_V1\n\nPRE_REQUEST_MARKER:w3-dynamic"
		if got := w3LastSystem(req.Messages); got != wantTail {
			t.Errorf("dynamic request %d tail system = %q, want %q", at, got, wantTail)
		}
		if got := w3SystemCount(req.Messages); got != 1 {
			t.Errorf("dynamic request %d carries %d system messages, want exactly the trailing one", at, got)
		}
		if !w3HasTool(req.ToolOrder, "blocked_tool") || !w3HasTool(req.ToolOrder, "echo_tool") {
			t.Errorf("dynamic request %d tool order %v misses its own tools", at, req.ToolOrder)
		}
		for _, leaked := range []string{"main_only_tool", "declared_from_set"} {
			if w3HasTool(req.ToolOrder, leaked) {
				t.Errorf("dynamic request %d leaked tool %q: %v", at, leaked, req.ToolOrder)
			}
		}
		if w3Contains(req.Messages[:len(req.Messages)-1], "DYNAMIC_PROMPT_MARKER_V1") || w3Contains(req.Messages[:len(req.Messages)-1], "PRE_REQUEST_MARKER:w3-dynamic") {
			t.Errorf("dynamic request %d carries synthetic system material in the prefix", at)
		}
	}
	if dynBlocked.count() != 0 || dynEcho.count() != 1 {
		t.Errorf("dynamic tool counts = (blocked %d, echo %d), want (0, 1)", dynBlocked.count(), dynEcho.count())
	}
	if reqCount, allowed, denied := hooks.counts("w3-dynamic"); reqCount < 1 || allowed < 1 || denied < 1 {
		t.Errorf("dynamic hook counts = (request %d, allowed %d, denied %d), want all >= 1", reqCount, allowed, denied)
	}

	compressReqKey := event.EventID("w3-compress-request")
	if err := loop.commitFact(ctx, mainAddr.AgentID, event.Event{
		Key:       compressReqKey,
		Type:      event.CompressRequestType,
		Timestamp: time.Now(),
		Owner:     mainAddr,
		Source:    mainAddr,
		Target:    mainAddr,
		Meta: map[string]string{
			event.MetaKeyEventSummary: "compress request summary",
			"compress_producer":       "runtime.compress",
			"compress_subject":        "subject-1",
		},
		Message: model.Message{Role: model.RoleSystem, Content: "compress request"},
	}); err != nil {
		t.Fatalf("commit compress request: %v", err)
	}
	product := event.CompressProductFor(compressReqKey, "runtime.compress", "fold-1", []event.EventID{"w3-covered-a"}, "folded product text")
	if err := loop.commitFact(ctx, mainAddr.AgentID, event.Event{
		Key:       product.ID,
		Type:      event.CompressProductType,
		Timestamp: time.Now(),
		Owner:     mainAddr,
		Source:    mainAddr,
		Target:    mainAddr,
		Meta: map[string]string{
			event.MetaKeyEventSummary: "compress product summary",
			"compress_request":        string(product.Answers.Request),
			"compress_producer":       product.Answers.Producer,
			"compress_key":            string(product.Key),
			"compress_covered":        "w3-covered-a",
			"compress_text":           product.Text,
		},
		Message: model.Message{Role: model.RoleSystem, Content: "compress product"},
	}); err != nil {
		t.Fatalf("commit compress product: %v", err)
	}

	// Slow round finishes inside the drain budget and the drain reports nothing unsettled.
	type w3DelegateResult struct {
		answer DelegatedAnswer
		err    error
	}
	slowCh := make(chan w3DelegateResult, 1)
	go func() {
		answer, submitErr := delegator.Submit(ctx, DelegatedInput{
			Site:    slowSite,
			Binding: state.AgentBinding{Model: slowModel},
			Request: "run slow",
		})
		slowCh <- w3DelegateResult{answer: answer, err: submitErr}
	}()
	select {
	case <-slowEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("slow round never reached its model")
	}
	drainStart := time.Now()
	unsettled := loop.StopResidentsWithin(time.Now().Add(2 * time.Second))
	drainElapsed := time.Since(drainStart)
	if len(unsettled) != 0 {
		t.Errorf("StopResidentsWithin returned unsettled %v for a slow round inside its budget", unsettled)
	}
	select {
	case got := <-slowCh:
		if got.err != nil || got.answer.Status != task.StatusSettled || got.answer.Body != "slow-done" {
			t.Errorf("slow delegated answer = (%q, %q, %v), want settled slow-done", got.answer.Status, got.answer.Body, got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("slow delegated round did not answer after the bounded drain")
	}
	if drainElapsed < 100*time.Millisecond {
		t.Errorf("StopResidentsWithin returned after %s, before the slow round could finish naturally", drainElapsed)
	}
	slowReqs := slowModel.requestSnapshots()
	if len(slowReqs) != 1 {
		t.Errorf("slow model requests = %d, want 1", len(slowReqs))
	} else {
		wantTail := "SLOW_PROMPT_MARKER_V1\n\nPRE_REQUEST_MARKER:w3-slow"
		if got := w3LastSystem(slowReqs[0].Messages); got != wantTail {
			t.Errorf("slow request tail system = %q, want %q", got, wantTail)
		}
	}
	loop.mu.Lock()
	_, slowHeld := loop.instances[slowSite]
	loop.mu.Unlock()
	if slowHeld {
		t.Errorf("slow resident instance remained registered after the bounded drain")
	}

	injected := w3ExpectedObservedWindow + 128
	for i := 0; i < injected; i++ {
		key := event.EventID(fmt.Sprintf("w3-window-%d", i))
		if commitErr := loop.commitFact(ctx, mainAddr.AgentID, event.Event{
			Key:       key,
			Type:      event.TypeExternalInput,
			Timestamp: time.Now(),
			Owner:     mainAddr,
			Source:    mainAddr,
			Target:    mainAddr,
			Message:   model.Message{Role: model.RoleUser, Content: "window fact"},
		}); commitErr != nil {
			t.Fatalf("commit window fact %d: %v", i, commitErr)
		}
	}
	loop.mu.Lock()
	observedLen := len(loop.observed)
	_, oldestStill := loop.observed[event.EventID("w3-window-0")]
	_, newestStill := loop.observed[event.EventID(fmt.Sprintf("w3-window-%d", injected-1))]
	loop.mu.Unlock()
	if observedLen > w3ExpectedObservedWindow {
		t.Errorf("Loop.observed kept %d entries after %d facts, want at most %d", observedLen, injected, w3ExpectedObservedWindow)
	}
	if oldestStill {
		t.Errorf("Loop.observed kept the oldest injected fact outside its window")
	}
	if !newestStill {
		t.Errorf("Loop.observed dropped the newest injected fact")
	}

	w3ValidateChain(t, "main-loop", chain, observer)
	allFacts := chain.allFacts()
	typeCounts := w3TypeCounts(allFacts)
	for _, required := range []string{
		event.TypeExternalInput, event.TypeThinkingPlan, event.TypeActionCommand,
		event.TypeGovernance, event.TypeAgentOutput, event.CompressRequestType, event.CompressProductType,
	} {
		if typeCounts[required] == 0 {
			t.Errorf("chain carries no %q fact: %v", required, typeCounts)
		}
	}
	ownerCounts := map[event.Address]int{}
	for _, evt := range allFacts {
		ownerCounts[evt.Owner]++
	}
	for label, addr := range map[string]event.Address{"declared": workerSite, "dynamic": dynSite, "slow": slowSite} {
		if ownerCounts[addr] == 0 {
			t.Errorf("%s site %+v committed no fact", label, addr)
		}
	}
	if losses := loop.RecordingLosses(); len(losses) != 0 {
		t.Errorf("main loop recorded losses: %+v", losses)
	}

	chain2 := newW3Chain("w3r")
	loop2 := NewLoop(bindings, state.NewOccupancy(), "w3-instance-2", nil)
	loop2.SetHistory(chain2)
	loop2.SetFactCommit(chain2.commit)
	t.Cleanup(loop2.StopResidents)
	delegator2 := NewDelegator(&w3Tasks{}, bindings, "w3-instance-2")
	delegator2.SetResident(loop2)
	restartAnswer, err := delegator2.Submit(ctx, DelegatedInput{
		Site:    restartSite,
		Binding: state.AgentBinding{Model: restartModel},
		Request: "run restart",
	})
	if err != nil || restartAnswer.Status != task.StatusSettled || restartAnswer.Body != "restart-done" {
		t.Fatalf("restart delegated answer = (%q, %q, %v), want settled restart-done", restartAnswer.Status, restartAnswer.Body, err)
	}
	restartReqs := restartModel.requestSnapshots()
	if len(restartReqs) != 2 {
		t.Errorf("restart model requests = %d, want 2", len(restartReqs))
	}
	for at, req := range restartReqs {
		wantTail := "RESTART_PROMPT_MARKER_V1\n\nPRE_REQUEST_MARKER:w3-restart"
		if got := w3LastSystem(req.Messages); got != wantTail {
			t.Errorf("restart request %d tail system = %q, want %q", at, got, wantTail)
		}
		if got := w3SystemCount(req.Messages); got != 1 {
			t.Errorf("restart request %d carries %d system messages, want exactly the trailing one", at, got)
		}
		if !w3HasTool(req.ToolOrder, "blocked_tool") || !w3HasTool(req.ToolOrder, "echo_tool") {
			t.Errorf("restart request %d tool order %v misses the declared tools", at, req.ToolOrder)
		}
		if w3HasTool(req.ToolOrder, "main_only_tool") || w3HasTool(req.ToolOrder, "declared_from_set") {
			t.Errorf("restart request %d leaked an unrelated tool: %v", at, req.ToolOrder)
		}
	}
	if restartBlocked.count() != 0 || restartEcho.count() != 1 {
		t.Errorf("restart tool counts = (blocked %d, echo %d), want (0, 1)", restartBlocked.count(), restartEcho.count())
	}
	if reqCount, allowed, denied := hooks.counts("w3-restart"); reqCount < 1 || allowed < 1 || denied < 1 {
		t.Errorf("restart hook counts = (request %d, allowed %d, denied %d), want all >= 1", reqCount, allowed, denied)
	}
	w3ValidateChain(t, "restart-loop", chain2, observer)
	if losses := loop2.RecordingLosses(); len(losses) != 0 {
		t.Errorf("restart loop recorded losses: %+v", losses)
	}
	unsettled2 := loop2.StopResidentsWithin(time.Now().Add(time.Second))
	if len(unsettled2) != 0 {
		t.Errorf("restart StopResidentsWithin returned unsettled %v for a resting set", unsettled2)
	}
}

// TestLoopBoundedDrainReturnsUnsettledWhenStreamIgnoresCancel checks bounded drain of a blocked stream and the decision flow fallback.
func TestLoopBoundedDrainReturnsUnsettledWhenStreamIgnoresCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	denyFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "w3-neg-deny",
		CallHooks: []plugin.CallHook{func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, plugin.Deny("w3 fail closed", "w3.fail_closed"), nil
		}},
	})
	if err != nil {
		t.Fatalf("build deny flow: %v", err)
	}
	dummyModel := newW3Model("w3-neg-dummy")
	fallbackBindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"w3-neg-fallback": {Model: dummyModel, Flow: denyFlow},
	})
	if err != nil {
		t.Fatalf("build fallback bindings: %v", err)
	}
	fallbackLoop := NewLoop(fallbackBindings, state.NewOccupancy(), "w3-neg-fallback-instance", nil)
	fallbackAddr := event.Address{AgentID: "w3-neg-fallback", SessionID: "w3-neg-session"}
	handle, err := fallbackLoop.decisionHandle(ctx, Invocation{
		InvocationID: "w3-neg-inv",
		Address:      fallbackAddr,
		Instance:     "w3-neg-fallback-instance",
	}, &state.AgentBinding{Model: dummyModel})
	if err != nil {
		t.Fatalf("decisionHandle fallback: %v", err)
	}
	if handle.Flow == nil {
		t.Errorf("decisionHandle returned a bound binding with no Flow, want the static binding flow")
	} else {
		_, verdict, callErr := handle.Flow.Call(ctx, plugin.CallPayload{
			Address:  fallbackAddr,
			AgentID:  fallbackAddr.AgentID,
			ToolName: "any_tool",
		})
		if callErr != nil || verdict.IsAllow() {
			t.Errorf("fallback flow verdict = (%+v, %v), want fail-closed deny without error", verdict, callErr)
		}
	}
	fallbackLoop.observeOnce(ctx, "w3-neg-unknown", event.Event{
		Key:   event.EventID("w3-neg-empty-flow-fact"),
		Type:  event.TypeExternalInput,
		Owner: event.Address{AgentID: "w3-neg-unknown", SessionID: "w3-neg-session"},
	})
	if losses := fallbackLoop.RecordingLosses(); len(losses) != 0 {
		t.Errorf("empty-flow observation recorded losses: %+v", losses)
	}

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseFn)
	blocking := &w3BlockingModel{name: "w3-neg-blocking", entered: make(chan struct{}), release: release}
	blockingFlow := w3MustFlow(t, "w3-neg-flow")
	blockingBindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"w3-neg-blocked": {Model: blocking, Flow: blockingFlow},
	})
	if err != nil {
		t.Fatalf("build blocking bindings: %v", err)
	}
	chain := newW3Chain("w3n")
	loop := NewLoop(blockingBindings, state.NewOccupancy(), "w3-neg-instance", nil)
	loop.SetHistory(chain)
	loop.SetFactCommit(chain.commit)
	t.Cleanup(func() {
		releaseFn()
		loop.StopResidents()
	})
	delegator := NewDelegator(&w3Tasks{}, blockingBindings, "w3-neg-instance")
	delegator.SetResident(loop)
	site := event.Address{AgentID: "w3-neg-blocked", SessionID: "w3-neg-session#sub:call-block"}
	type w3Outcome struct {
		answer DelegatedAnswer
		err    error
	}
	submitDone := make(chan w3Outcome, 1)
	go func() {
		answer, submitErr := delegator.Submit(ctx, DelegatedInput{
			Site:    site,
			Binding: state.AgentBinding{Model: blocking},
			Request: "hold the stream",
		})
		submitDone <- w3Outcome{answer: answer, err: submitErr}
	}()
	select {
	case <-blocking.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("blocking model was never entered")
	}
	started := time.Now()
	unsettled := loop.StopResidentsWithin(time.Now().Add(60 * time.Millisecond))
	elapsed := time.Since(started)
	if elapsed > 500*time.Millisecond {
		t.Errorf("StopResidentsWithin took %s, want a return near the 60ms deadline", elapsed)
	}
	wantName := "consumer:" + string(site.AgentID) + "/" + string(site.SessionID)
	if len(unsettled) == 0 {
		t.Errorf("StopResidentsWithin returned no unsettled entry for a stream that ignores cancellation")
	} else if !w3ContainsString(unsettled, wantName) {
		t.Errorf("StopResidentsWithin unsettled = %v, want %q", unsettled, wantName)
	}
	releaseFn()
	select {
	case <-submitDone:
	case <-time.After(3 * time.Second):
		t.Fatal("delegated wait did not finish after releasing the blocking stream")
	}
	stopped := make(chan struct{})
	go func() {
		loop.StopResidents()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("residents did not stop after releasing the blocking stream")
	}
}
