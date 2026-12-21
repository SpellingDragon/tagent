package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

func mustNewCheckpointConsumer(t *testing.T, store durable.FactStore, consumers ...plugin.StatefulConsumer) *checkpoint.Consumer {
	t.Helper()
	cp, err := checkpoint.NewConsumer(store, consumers)
	if err != nil {
		t.Fatalf("checkpoint.NewConsumer: %v", err)
	}
	return cp
}

func approvalCommitFunc(cp *checkpoint.Consumer) func(context.Context, durable.FactRecord) (durable.CommittedFact, error) {
	return func(ctx context.Context, record durable.FactRecord) (durable.CommittedFact, error) {
		return cp.CommitFact(ctx, record.Header.Scope, record)
	}
}

type c6Tool struct {
	name  string
	calls atomic.Int64
}

func (t *c6Tool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name, Description: "c6 tool " + t.name}
}

func (t *c6Tool) Call(context.Context, []byte) (any, error) {
	t.calls.Add(1)
	return "executed:" + t.name, nil
}

type c6Model struct {
	name          string
	servedVersion string
	cfg           model.GenerationConfig
	cancelOn      func(req *model.Request) bool
	decide        func(req *model.Request) model.Message
}

func (m *c6Model) Info() model.Info { return model.Info{Name: m.name} }

func (m *c6Model) EffectiveGenerationConfig(*model.Request) model.GenerationConfig {
	return m.cfg
}

func (m *c6Model) GenerateContent(_ context.Context, req *model.Request) (<-chan *model.Response, error) {
	if m.cancelOn != nil && m.cancelOn(req) {
		return make(chan *model.Response), nil
	}
	msg := m.decide(req)
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Model: m.servedVersion,
		Choices: []model.Choice{
			{Message: msg},
		},
		Usage: &model.Usage{
			PromptTokens:     11,
			CompletionTokens: 7,
			TotalTokens:      18,
		},
		Done: true,
	}
	close(ch)
	return ch, nil
}

type c6StoreChain struct {
	mu      sync.Mutex
	cp      *checkpoint.Consumer
	store   durable.FactStore
	seq     int64
	byScope map[event.Address][]event.Event
	history map[event.Address][]model.Message
}

func newC6StoreChain(cp *checkpoint.Consumer, store durable.FactStore) *c6StoreChain {
	return &c6StoreChain{
		cp:      cp,
		store:   store,
		byScope: map[event.Address][]event.Event{},
		history: map[event.Address][]model.Message{},
	}
}

func (c *c6StoreChain) commit(ctx context.Context, evt event.Event, scope durable.Scope) (durable.CommittedFact, error) {
	if evt.Key == "" {
		c.mu.Lock()
		c.seq++
		evt.Key = event.EventID(fmt.Sprintf("c6-evt-%d", c.seq))
		c.mu.Unlock()
	}
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now().UTC()
	}
	target := scope
	if target.IsZero() {
		target = durable.Session(evt.Owner)
	}
	body := eventBodyOf(evt)
	rec := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        evt.Key,
			Scope:     target,
			Timestamp: evt.Timestamp.UTC(),
			Type:      evt.Type,
			BodyLen:   int64(len(body)),
			Summary:   evt.Meta[event.MetaKeyEventSummary],
			Meta:      cloneStringMap(evt.Meta),
		},
		Body: body,
	}
	committed, err := c.cp.CommitFact(ctx, target, rec)
	if err != nil {
		return durable.CommittedFact{}, err
	}
	if committed.Fresh {
		c.mu.Lock()
		c.byScope[evt.Owner] = append(c.byScope[evt.Owner], evt)
		c.mu.Unlock()
	}
	return committed, nil
}

func (c *c6StoreChain) SessionFacts(addr event.Address) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]event.Event(nil), c.byScope[addr]...)
}

func (c *c6StoreChain) SessionHistory(addr event.Address) []model.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]model.Message(nil), c.history[addr]...)
}

func (c *c6StoreChain) CommitHistory(addr event.Address, msgs []model.Message) {
	c.mu.Lock()
	c.history[addr] = append([]model.Message(nil), msgs...)
	c.mu.Unlock()
}

func cloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func c6HasToolResult(msgs []model.Message, callID string) bool {
	for _, msg := range msgs {
		if msg.Role == model.RoleTool && msg.ToolID == callID {
			return true
		}
	}
	return false
}

func c6LastUser(msgs []model.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == model.RoleUser {
			return msgs[i].Content
		}
	}
	return ""
}

func c6BuildFlow(t *testing.T, holdFirst bool, reqOut *[]plugin.RequestPayload, factOut *[]plugin.FactObservation, modelOut *[]plugin.ModelObservation, mu *sync.Mutex) *plugin.Flow {
	t.Helper()
	allowHook := plugin.CallHook(func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		return in, plugin.Allow(), nil
	})
	holdHook := plugin.CallHook(func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		if in.ToolName == "danger_op" {
			meta := cloneStringMap(in.Meta)
			meta["governance.level"] = "critical"
			in.Meta = meta
			verdict := plugin.Hold("danger_op requires approval", "rule.danger.hold", "")
			verdict.Meta = map[string]string{"governance.level": "critical"}
			return in, verdict, nil
		}
		return in, plugin.Allow(), nil
	})
	callHooks := []plugin.CallHook{allowHook, holdHook}
	if holdFirst {
		callHooks = []plugin.CallHook{holdHook, allowHook}
	}
	flow, err := plugin.NewFlow(plugin.Bundle{
		Name: "c6-test",
		RequestHooks: []plugin.RequestHook{
			func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
				mu.Lock()
				*reqOut = append(*reqOut, in)
				mu.Unlock()
				return in, plugin.Allow(), nil
			},
		},
		CallHooks: callHooks,
		FactObservers: []plugin.FactObserver{
			func(_ context.Context, obs plugin.FactObservation) error {
				mu.Lock()
				*factOut = append(*factOut, obs)
				mu.Unlock()
				return nil
			},
		},
		ModelObservers: []plugin.ModelObserver{
			func(obsCtx context.Context, obs plugin.ModelObservation) error {
				if err := obsCtx.Err(); err != nil {
					return err
				}
				mu.Lock()
				*modelOut = append(*modelOut, obs)
				mu.Unlock()
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	return flow
}

// TestLoopApprovalBookHoldReentrySessionFuseAndModelObservation checks holds, reentry, fuse isolation, model observation, and silent output.
func TestLoopApprovalBookHoldReentrySessionFuseAndModelObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	root := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        root,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("OpenTier: %v", err)
	}
	defer func() { _ = tier.Close() }()

	cp := mustNewCheckpointConsumer(t, tier.Store)
	now := time.Now().UTC()
	mgr := approval.NewApprovalManager("", time.Hour, approval.WithApprovalClock(func() time.Time { return now }))
	if err := cp.Register(mgr); err != nil {
		t.Fatalf("Register approval manager: %v", err)
	}
	mgr.BindFactCommitter(approvalCommitFunc(cp))

	probeAddrA := event.Address{AgentID: "main", SessionID: "probe-a"}
	probeAddrB := event.Address{AgentID: "main", SessionID: "probe-b"}
	probeArgs := []byte(`{"op":"check"}`)
	probeReq, err := mgr.ResolveHold(ctx, probeAddrA, "probe_tool", probeArgs, "high", "rule.probe", "probe hold", "")
	if err != nil {
		t.Fatalf("ResolveHold(probe): %v", err)
	}
	if probeReq == nil || probeReq.Status != approval.ApprovalPending {
		t.Fatalf("ResolveHold(probe) = %+v, want pending", probeReq)
	}
	if got := mgr.LookupIn(probeAddrA, "probe_tool", approval.ArgsDigest(probeArgs)); got == nil || got.ID != probeReq.ID {
		t.Fatalf("LookupIn(probe-a) = %+v, want %s", got, probeReq.ID)
	}
	if got := mgr.LookupIn(probeAddrB, "probe_tool", approval.ArgsDigest(probeArgs)); got != nil {
		t.Fatalf("LookupIn(probe-b) leaked %+v", got)
	}

	var mu sync.Mutex
	var reqPayloads []plugin.RequestPayload
	var factObs []plugin.FactObservation
	var modelObs []plugin.ModelObservation
	flowAH := c6BuildFlow(t, false, &reqPayloads, &factObs, &modelObs, &mu)
	flowHA := c6BuildFlow(t, true, &reqPayloads, &factObs, &modelObs, &mu)

	dangerTool := &c6Tool{name: "danger_op"}
	safeTool := &c6Tool{name: "safe_op"}
	temp := 0.25
	maxTokens := 256
	scriptedModel := &c6Model{
		name:          "model-c6",
		servedVersion: "model-c6-202612",
		cfg:           model.GenerationConfig{Temperature: &temp, MaxTokens: &maxTokens},
		decide: func(req *model.Request) model.Message {
			last := c6LastUser(req.Messages)
			switch {
			case strings.Contains(last, "burst"):
				if c6HasToolResult(req.Messages, "b1") {
					return model.Message{Role: model.RoleAssistant, Content: "burst-done"}
				}
				return model.Message{
					Role: model.RoleAssistant,
					ToolCalls: []model.ToolCall{
						{ID: "b1", Function: model.FunctionDefinitionParam{Name: "safe_op", Arguments: []byte(`{"item":"same"}`)}},
						{ID: "b2", Function: model.FunctionDefinitionParam{Name: "safe_op", Arguments: []byte(`{"item":"same"}`)}},
						{ID: "b3", Function: model.FunctionDefinitionParam{Name: "safe_op", Arguments: []byte(`{"item":"same"}`)}},
					},
				}
			case strings.Contains(last, "hold-ah"):
				if c6HasToolResult(req.Messages, "call-ah") {
					return model.Message{Role: model.RoleAssistant, Content: "ah-done"}
				}
				return model.Message{
					Role: model.RoleAssistant,
					ToolCalls: []model.ToolCall{
						{ID: "call-ah", Function: model.FunctionDefinitionParam{Name: "danger_op", Arguments: []byte(`{"target":"prod"}`)}},
					},
				}
			case strings.Contains(last, "hold-ha"):
				if c6HasToolResult(req.Messages, "call-ha") {
					return model.Message{Role: model.RoleAssistant, Content: "ha-done"}
				}
				return model.Message{
					Role: model.RoleAssistant,
					ToolCalls: []model.ToolCall{
						{ID: "call-ha", Function: model.FunctionDefinitionParam{Name: "danger_op", Arguments: []byte(`{"target":"staging"}`)}},
					},
				}
			case strings.Contains(last, "reentry-ah"):
				if c6HasToolResult(req.Messages, "call-ah-2") {
					return model.Message{Role: model.RoleAssistant, Content: "reentry-done"}
				}
				return model.Message{
					Role: model.RoleAssistant,
					ToolCalls: []model.ToolCall{
						{ID: "call-ah-2", Function: model.FunctionDefinitionParam{Name: "danger_op", Arguments: []byte(`{"target":"prod"}`)}},
					},
				}
			case strings.Contains(last, "hold-deny"):
				if c6HasToolResult(req.Messages, "call-deny") {
					return model.Message{Role: model.RoleAssistant, Content: "hold-deny-done"}
				}
				return model.Message{
					Role: model.RoleAssistant,
					ToolCalls: []model.ToolCall{
						{ID: "call-deny", Function: model.FunctionDefinitionParam{Name: "danger_op", Arguments: []byte(`{"target":"deny-target"}`)}},
					},
				}
			case strings.Contains(last, "reentry-deny"):
				if c6HasToolResult(req.Messages, "call-deny-2") {
					return model.Message{Role: model.RoleAssistant, Content: "reentry-deny-done"}
				}
				return model.Message{
					Role: model.RoleAssistant,
					ToolCalls: []model.ToolCall{
						{ID: "call-deny-2", Function: model.FunctionDefinitionParam{Name: "danger_op", Arguments: []byte(`{"target":"deny-target"}`)}},
					},
				}
			case strings.Contains(last, "unwired"):
				if c6HasToolResult(req.Messages, "call-unwired") {
					return model.Message{Role: model.RoleAssistant, Content: "unwired-done"}
				}
				return model.Message{
					Role: model.RoleAssistant,
					ToolCalls: []model.ToolCall{
						{ID: "call-unwired", Function: model.FunctionDefinitionParam{Name: "danger_op", Arguments: []byte(`{"target":"x"}`)}},
					},
				}
			default:
				return model.Message{Role: model.RoleAssistant, Content: "plain-reply"}
			}
		},
	}

	chain := newC6StoreChain(cp, tier.Store)
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"main": {
			Model: scriptedModel,
			Flow:  flowAH,
			Tools: []trpctool.Tool{dangerTool, safeTool},
		},
		"ha": {
			Model: scriptedModel,
			Flow:  flowHA,
			Tools: []trpctool.Tool{dangerTool, safeTool},
		},
	})
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-c6", nil)
	loop.SetHistory(chain)
	loop.SetFactCommitter(chain.commit)
	loop.SetApprovalBook(mgr)
	loop.SetFuseLimits(FuseLimits{CallCap: 2})

	addrA := event.Address{AgentID: "main", SessionID: "session-a"}
	addrB := event.Address{AgentID: "main", SessionID: "session-b"}
	addrHA := event.Address{AgentID: "ha", SessionID: "session-ha"}

	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-ah-1",
		Address:      addrA,
		Instance:     "inst-c6",
		Ready: []event.Event{{
			Key: "in-ah-1", Type: event.TypeExternalInput, Timestamp: now,
			Owner: addrA, Source: addrA, Target: addrA,
			Message: model.Message{Role: model.RoleUser, Content: "hold-ah"},
		}},
	}); err != nil {
		t.Fatalf("drive hold-ah: %v", err)
	}
	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-ha-1",
		Address:      addrHA,
		Instance:     "inst-c6",
		Ready: []event.Event{{
			Key: "in-ha-1", Type: event.TypeExternalInput, Timestamp: now,
			Owner: addrHA, Source: addrHA, Target: addrHA,
			Message: model.Message{Role: model.RoleUser, Content: "hold-ha"},
		}},
	}); err != nil {
		t.Fatalf("drive hold-ha: %v", err)
	}
	if dangerTool.calls.Load() != 0 {
		t.Fatalf("danger_op ran %d times before approval, want 0", dangerTool.calls.Load())
	}

	reqA := mgr.LookupIn(addrA, "danger_op", approval.ArgsDigest([]byte(`{"target":"prod"}`)))
	reqHA := mgr.LookupIn(addrHA, "danger_op", approval.ArgsDigest([]byte(`{"target":"staging"}`)))
	if reqA == nil || reqA.Status != approval.ApprovalPending || reqA.Address != addrA {
		t.Fatalf("session-a hold request = %+v, want pending in %s", reqA, addrA)
	}
	if reqHA == nil || reqHA.Status != approval.ApprovalPending || reqHA.Address != addrHA {
		t.Fatalf("session-ha hold request = %+v, want pending in %s", reqHA, addrHA)
	}
	if reqA.RiskLevel != "critical" {
		t.Fatalf("session-a hold RiskLevel = %q, want critical", reqA.RiskLevel)
	}

	govCountA := 0
	for _, fact := range chain.SessionFacts(addrA) {
		if fact.Type == event.TypeGovernance {
			govCountA++
			if fact.Meta["governance.verdict"] != string(plugin.VerdictHold) || fact.Meta["governance.level"] != "critical" || fact.Meta["level"] != "critical" || fact.Meta["subtype"] != "approval" {
				t.Fatalf("session-a governance meta = %+v, want hold/critical/approval", fact.Meta)
			}
		}
	}
	if govCountA != 1 {
		t.Fatalf("session-a governance facts = %d, want 1", govCountA)
	}

	mu.Lock()
	govObsCount := 0
	for _, obs := range factObs {
		if obs.Scope == addrA && obs.Record.Type == event.TypeGovernance {
			govObsCount++
			if obs.Record.Seq <= 0 || obs.Record.PayloadSHA256 == "" {
				t.Fatalf("governance FactObservation header = (seq=%d sha=%q), want real non-zero values", obs.Record.Seq, obs.Record.PayloadSHA256)
			}
		}
	}
	mu.Unlock()
	if govObsCount != 1 {
		t.Fatalf("session-a governance FactObservation count = %d, want 1", govObsCount)
	}

	dupEvt := event.Event{
		Key: "gov-inv-ah-dup", Type: event.TypeGovernance, Timestamp: now,
		Owner: addrA, Source: addrA, Target: addrA,
		Message: model.Message{Role: model.RoleTool, Content: "dup"},
	}
	if _, err := loop.commitFactInRange(ctx, addrA.AgentID, dupEvt, durable.Session(addrA)); err != nil {
		t.Fatalf("first dup commit: %v", err)
	}
	if _, err := loop.commitFactInRange(ctx, addrA.AgentID, dupEvt, durable.Session(addrA)); err != nil {
		t.Fatalf("second dup commit: %v", err)
	}
	mu.Lock()
	dupObsCount := 0
	for _, obs := range factObs {
		if obs.Record.ID == dupEvt.Key {
			dupObsCount++
		}
	}
	mu.Unlock()
	if dupObsCount != 1 {
		t.Fatalf("idempotent duplicate commit observed %d times, want 1", dupObsCount)
	}

	if _, err := mgr.Decide(reqA.ID, approval.ApprovalApproved, "approver-a"); err != nil {
		t.Fatalf("Decide approve reqA: %v", err)
	}
	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-ah-2",
		Address:      addrA,
		Instance:     "inst-c6",
		Ready: []event.Event{{
			Key: "in-ah-2", Type: event.TypeExternalInput, Timestamp: now,
			Owner: addrA, Source: addrA, Target: addrA,
			Message: model.Message{Role: model.RoleUser, Content: "reentry-ah"},
		}},
	}); err != nil {
		t.Fatalf("drive reentry-ah: %v", err)
	}
	if dangerTool.calls.Load() != 1 {
		t.Fatalf("danger_op ran %d times after approval reentry, want 1", dangerTool.calls.Load())
	}

	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-deny-1",
		Address:      addrA,
		Instance:     "inst-c6",
		Ready: []event.Event{{
			Key: "in-deny-1", Type: event.TypeExternalInput, Timestamp: now,
			Owner: addrA, Source: addrA, Target: addrA,
			Message: model.Message{Role: model.RoleUser, Content: "hold-deny"},
		}},
	}); err != nil {
		t.Fatalf("drive hold-deny: %v", err)
	}
	if dangerTool.calls.Load() != 1 {
		t.Fatalf("danger_op ran %d times during hold-deny, want 1", dangerTool.calls.Load())
	}
	reqDeny := mgr.LookupIn(addrA, "danger_op", approval.ArgsDigest([]byte(`{"target":"deny-target"}`)))
	if reqDeny == nil || reqDeny.Status != approval.ApprovalPending || reqDeny.Address != addrA {
		t.Fatalf("session-a deny hold request = %+v, want pending in %s", reqDeny, addrA)
	}
	if _, err := mgr.Decide(reqDeny.ID, approval.ApprovalDenied, "approver-deny"); err != nil {
		t.Fatalf("Decide deny reqDeny: %v", err)
	}
	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-deny-2",
		Address:      addrA,
		Instance:     "inst-c6",
		Ready: []event.Event{{
			Key: "in-deny-2", Type: event.TypeExternalInput, Timestamp: now,
			Owner: addrA, Source: addrA, Target: addrA,
			Message: model.Message{Role: model.RoleUser, Content: "reentry-deny"},
		}},
	}); err != nil {
		t.Fatalf("drive reentry-deny: %v", err)
	}
	if dangerTool.calls.Load() != 1 {
		t.Fatalf("danger_op ran %d times after denied hold reentry, want 1", dangerTool.calls.Load())
	}
	sawReentryDenyFact := false
	for _, fact := range chain.SessionFacts(addrA) {
		if fact.Type == event.TypeGovernance &&
			fact.Meta["governance.verdict"] == string(plugin.VerdictDeny) &&
			fact.Meta["governance.rule"] == "rule.danger.hold" {
			sawReentryDenyFact = true
		}
	}
	if !sawReentryDenyFact {
		t.Fatalf("denied hold reentry did not commit VerdictDeny governance fact for rule.danger.hold")
	}
	sawDeniedToolReceipt := false
	for _, msg := range chain.SessionHistory(addrA) {
		if msg.Role == model.RoleTool && msg.ToolID == "call-deny-2" {
			if msg.Content == "" || strings.Contains(msg.Content, "executed:danger_op") {
				t.Fatalf("denied hold reentry tool receipt = %q, want refusal content", msg.Content)
			}
			sawDeniedToolReceipt = true
		}
	}
	if !sawDeniedToolReceipt {
		t.Fatalf("denied hold reentry missing tool refusal receipt for call-deny-2")
	}

	unwiredLoop := NewLoop(bindings, state.NewOccupancy(), "inst-unwired", nil)
	unwiredChain := newC6StoreChain(mustNewCheckpointConsumer(t, tier.Store), tier.Store)
	unwiredLoop.SetHistory(unwiredChain)
	unwiredLoop.SetFactCommitter(unwiredChain.commit)
	addrUnwired := event.Address{AgentID: "main", SessionID: "session-unwired"}
	if _, err := unwiredLoop.drive(ctx, Invocation{
		InvocationID: "inv-unwired",
		Address:      addrUnwired,
		Instance:     "inst-unwired",
		Ready: []event.Event{{
			Key: "in-unwired", Type: event.TypeExternalInput, Timestamp: now,
			Owner: addrUnwired, Source: addrUnwired, Target: addrUnwired,
			Message: model.Message{Role: model.RoleUser, Content: "unwired"},
		}},
	}); err != nil {
		t.Fatalf("drive unwired: %v", err)
	}
	if dangerTool.calls.Load() != 1 {
		t.Fatalf("unwired hold executed danger_op (count=%d, want 1)", dangerTool.calls.Load())
	}
	sawUnwiredDeny := false
	for _, fact := range unwiredChain.SessionFacts(addrUnwired) {
		if fact.Type == event.TypeGovernance && fact.Meta["governance.verdict"] == string(plugin.VerdictDeny) {
			sawUnwiredDeny = true
		}
	}
	if !sawUnwiredDeny {
		t.Fatalf("unwired hold did not commit VerdictDeny governance fact")
	}

	doneA := make(chan error, 1)
	doneB := make(chan error, 1)
	go func() {
		_, dErr := loop.drive(ctx, Invocation{
			InvocationID: "inv-burst-a",
			Address:      addrA,
			Instance:     "inst-c6",
			Ready: []event.Event{{
				Key: "in-burst-a", Type: event.TypeExternalInput, Timestamp: now,
				Owner: addrA, Source: addrA, Target: addrA,
				Message: model.Message{Role: model.RoleUser, Content: "burst"},
			}},
		})
		doneA <- dErr
	}()
	go func() {
		_, dErr := loop.drive(ctx, Invocation{
			InvocationID: "inv-burst-b",
			Address:      addrB,
			Instance:     "inst-c6",
			Ready: []event.Event{{
				Key: "in-burst-b", Type: event.TypeExternalInput, Timestamp: now,
				Owner: addrB, Source: addrB, Target: addrB,
				Message: model.Message{Role: model.RoleUser, Content: "burst"},
			}},
		})
		doneB <- dErr
	}()

	var batchA, batchB *approval.ApprovalRequest
	deadline := time.Now().Add(5 * time.Second)
	for (batchA == nil || batchB == nil) && time.Now().Before(deadline) {
		for _, req := range mgr.Pending() {
			if req.Address == addrA && req.ToolName != "danger_op" && req.ToolName != "probe_tool" {
				batchA = req
			}
			if req.Address == addrB && req.ToolName != "danger_op" && req.ToolName != "probe_tool" {
				batchB = req
			}
		}
		if batchA == nil || batchB == nil {
			time.Sleep(15 * time.Millisecond)
		}
	}
	if batchA == nil || batchB == nil || batchA.ID == batchB.ID {
		t.Fatalf("expected distinct session batch requests, got batchA=%+v batchB=%+v", batchA, batchB)
	}
	if _, err := mgr.Decide(batchA.ID, approval.ApprovalApproved, "approver-batch"); err != nil {
		t.Fatalf("approve batchA: %v", err)
	}
	if errA := <-doneA; errA != nil {
		t.Fatalf("burst A failed: %v", errA)
	}
	if safeTool.calls.Load() != 3 {
		t.Fatalf("safe_op calls after approving A only = %d, want 3", safeTool.calls.Load())
	}
	select {
	case errB := <-doneB:
		t.Fatalf("burst B released without its own ruling: %v", errB)
	case <-time.After(350 * time.Millisecond):
	}
	if _, err := mgr.Decide(batchB.ID, approval.ApprovalDenied, "approver-batch"); err != nil {
		t.Fatalf("deny batchB: %v", err)
	}
	if errB := <-doneB; errB != nil {
		t.Fatalf("burst B failed after deny: %v", errB)
	}
	if safeTool.calls.Load() != 3 {
		t.Fatalf("safe_op calls after denying B = %d, want 3", safeTool.calls.Load())
	}

	mu.Lock()
	if len(reqPayloads) == 0 {
		mu.Unlock()
		t.Fatalf("expected captured RequestPayload entries")
	}
	sampleReq := reqPayloads[0]
	sampleObsLen := len(modelObs)
	var sampleObs plugin.ModelObservation
	if sampleObsLen > 0 {
		sampleObs = modelObs[0]
	}
	mu.Unlock()
	if sampleReq.DecisionID == "" || sampleReq.Model != "model-c6" || len(sampleReq.ToolDeclarations) != 2 {
		t.Fatalf("RequestPayload snapshot incomplete: decision=%q model=%q decls=%d", sampleReq.DecisionID, sampleReq.Model, len(sampleReq.ToolDeclarations))
	}
	if sampleReq.Sampling.Temperature == nil || *sampleReq.Sampling.Temperature != temp || sampleReq.Sampling.MaxTokens == nil || *sampleReq.Sampling.MaxTokens != maxTokens {
		t.Fatalf("RequestPayload sampling = %+v, want temp=%v maxTokens=%d", sampleReq.Sampling, temp, maxTokens)
	}
	if sampleObsLen == 0 || sampleObs.DecisionID == "" || sampleObs.AttemptID == "" || sampleObs.Model != "model-c6" || sampleObs.ModelVersion != "model-c6-202612" || sampleObs.Terminal != "completed" || sampleObs.Responses < 1 || sampleObs.Usage.TotalTokens != 18 || len(sampleObs.Response.Choices) == 0 {
		t.Fatalf("ModelObservation incomplete (len=%d): %+v", sampleObsLen, sampleObs)
	}

	addrSilent := event.Address{AgentID: "main", SessionID: "session-silent"}
	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-silent",
		Address:      addrSilent,
		Instance:     "inst-c6",
		Ready: []event.Event{{
			Key: "in-silent", Type: event.TypeExternalInput, Timestamp: now,
			Owner: addrSilent, Source: addrSilent, Target: addrSilent,
			Message: model.Message{Role: model.RoleUser, Content: "internal"},
			Meta:    map[string]string{event.MetaKeyDeliverySilent: "1"},
		}},
	}); err != nil {
		t.Fatalf("drive silent: %v", err)
	}
	for _, fact := range chain.SessionFacts(addrSilent) {
		if fact.Type == event.TypeAgentOutput && fact.Meta[outputMetaDeliveryOwed] == "1" {
			t.Fatalf("silent session output declared delivery_owed=1: %+v", fact.Meta)
		}
	}

	addrNormal := event.Address{AgentID: "main", SessionID: "session-normal"}
	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-normal",
		Address:      addrNormal,
		Instance:     "inst-c6",
		Ready: []event.Event{{
			Key: "in-normal", Type: event.TypeExternalInput, Timestamp: now,
			Owner: addrNormal, Source: addrNormal, Target: addrNormal,
			Message: model.Message{Role: model.RoleUser, Content: "normal"},
		}},
	}); err != nil {
		t.Fatalf("drive normal: %v", err)
	}
	sawNormalOwed := false
	for _, fact := range chain.SessionFacts(addrNormal) {
		if fact.Type == event.TypeAgentOutput && fact.Meta[outputMetaDeliveryOwed] == "1" {
			sawNormalOwed = true
		}
	}
	if !sawNormalOwed {
		t.Fatalf("normal session output missing delivery_owed=1")
	}

	rawSnap, err := mgr.Snapshot(ctx, probeAddrA)
	if err != nil {
		t.Fatalf("Snapshot(probe-a): %v", err)
	}
	var decoded struct {
		Requests []approval.ApprovalRequest `json:"requests"`
	}
	if err := json.Unmarshal(rawSnap, &decoded); err != nil || len(decoded.Requests) == 0 {
		t.Fatalf("Snapshot(probe-a) = %s, err=%v", rawSnap, err)
	}

	cancelTurnCtx, cancelTurn := context.WithCancel(ctx)
	defer cancelTurn()
	scriptedModel.cancelOn = func(req *model.Request) bool {
		if strings.Contains(c6LastUser(req.Messages), "cancel-model") {
			cancelTurn()
			return true
		}
		return false
	}
	addrCancel := event.Address{AgentID: "main", SessionID: "session-cancel"}
	_, _ = loop.drive(cancelTurnCtx, Invocation{
		InvocationID: "inv-cancel",
		Address:      addrCancel,
		Instance:     "inst-c6",
		Ready: []event.Event{{
			Key: "in-cancel", Type: event.TypeExternalInput, Timestamp: now,
			Owner: addrCancel, Source: addrCancel, Target: addrCancel,
			Message: model.Message{Role: model.RoleUser, Content: "cancel-model"},
		}},
	})
	if losses := loop.RecordingLosses(); len(losses) != 0 {
		t.Fatalf("RecordingLosses after cancelled model request = %+v, want none", losses)
	}
	mu.Lock()
	sawCancelledObs := false
	for _, obs := range modelObs {
		if obs.Address == addrCancel && obs.Terminal == model.KindCancelled.String() && obs.Error != "" {
			sawCancelledObs = true
		}
	}
	mu.Unlock()
	if !sawCancelledObs {
		t.Fatalf("ModelObserver did not receive cancelled observation for %s", addrCancel)
	}

	approvalRecords, err := tier.Store.Scan(ctx, durable.ScanQuery{
		Scope: durable.Session(addrA),
		Types: []string{approval.ApprovalRecordType},
	})
	if err != nil {
		t.Fatalf("Scan approval records for session-a: %v", err)
	}
	if len(approvalRecords) < 4 {
		t.Fatalf("session-a approval records = %d, want >= 4", len(approvalRecords))
	}
	wm, ok := cp.Watermark(approval.ApprovalConsumerName, durable.Session(addrA))
	if !ok || wm.Seq <= 0 {
		t.Fatalf("Watermark(approval, session-a) = (%+v, %t), want ok with Seq > 0", wm, ok)
	}
	if _, err := cp.CheckpointScope(ctx, durable.Session(addrA)); err != nil {
		t.Fatalf("CheckpointScope(session-a): %v", err)
	}

	restoredCP := mustNewCheckpointConsumer(t, tier.Store)
	restoredMgr := approval.NewApprovalManager("", time.Hour, approval.WithApprovalClock(func() time.Time { return now }))
	if err := restoredCP.Register(restoredMgr); err != nil {
		t.Fatalf("Register restored approval manager: %v", err)
	}
	if err := restoredCP.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll: %v", err)
	}
	restoredA := restoredMgr.LookupIn(addrA, "danger_op", approval.ArgsDigest([]byte(`{"target":"prod"}`)))
	if restoredA == nil || restoredA.ID != reqA.ID || restoredA.Status != approval.ApprovalConsumed {
		t.Fatalf("restored reqA = %+v, want id=%s status=consumed", restoredA, reqA.ID)
	}
	restoredDeny := restoredMgr.LookupIn(addrA, "danger_op", approval.ArgsDigest([]byte(`{"target":"deny-target"}`)))
	if restoredDeny == nil || restoredDeny.ID != reqDeny.ID || restoredDeny.Status != approval.ApprovalDenied {
		t.Fatalf("restored reqDeny = %+v, want id=%s status=denied", restoredDeny, reqDeny.ID)
	}
	restoredBatchA := restoredMgr.LookupIn(addrA, batchA.ToolName, batchA.ArgsDigest)
	if restoredBatchA == nil || restoredBatchA.ID != batchA.ID || restoredBatchA.Status != approval.ApprovalConsumed {
		t.Fatalf("restored batchA = %+v, want id=%s status=consumed", restoredBatchA, batchA.ID)
	}
	restoredBatchB := restoredMgr.LookupIn(addrB, batchB.ToolName, batchB.ArgsDigest)
	if restoredBatchB == nil || restoredBatchB.ID != batchB.ID || restoredBatchB.Status != approval.ApprovalDenied {
		t.Fatalf("restored batchB = %+v, want id=%s status=denied", restoredBatchB, batchB.ID)
	}
	for _, pending := range restoredMgr.Pending() {
		if pending.ID == reqA.ID || pending.ID == reqDeny.ID || pending.ID == batchA.ID || pending.ID == batchB.ID {
			t.Fatalf("decided request resurrected as pending after RestoreAll: %+v", pending)
		}
	}
}

type asyncReceiptTool struct {
	name    string
	receipt task.AdmissionReceipt
	calls   atomic.Int64
	onCall  func(ctx context.Context, receipt task.AdmissionReceipt)
}

func (t *asyncReceiptTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name, Description: t.name}
}

func (t *asyncReceiptTool) Call(ctx context.Context, _ []byte) (any, error) {
	t.calls.Add(1)
	if t.onCall != nil {
		t.onCall(ctx, t.receipt)
	}
	return t.receipt, nil
}

// TestGovernanceBudgetSymmetrySyncAndAsyncAdmission verifies symmetric governance accounting across sync and async calls.
//   - mixed synchronous and asynchronous calls count together against FuseLimits.CallCap
//   - synchronous tool results and AdmissionFresh asynchronous receipts each commit one TypeActionCommand fact carrying governance.level and tool
//   - AdmissionDedup does not emit a duplicate TypeActionCommand charge
//   - async AdmissionFresh receipts leave evt.TaskID empty and content redacted as "ok"
func TestGovernanceBudgetSymmetrySyncAndAsyncAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "main", SessionID: "budget-sym"}
	syncTool := &c6Tool{name: "sync_op"}
	asyncFresh := &asyncReceiptTool{
		name:    "async_fresh",
		receipt: task.AdmissionReceipt{CallID: "c-async-fresh", TaskID: "task-fresh-1", Accepted: true, Kind: task.AdmissionFresh},
	}
	asyncDedup := &asyncReceiptTool{
		name:    "async_dedup",
		receipt: task.AdmissionReceipt{CallID: "c-async-dedup", TaskID: "task-fresh-1", Accepted: true, Kind: task.AdmissionDedup},
	}

	flow, err := plugin.NewFlow(plugin.Bundle{
		Name: "sym-gov",
		CallHooks: []plugin.CallHook{
			func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
				meta := map[string]string{}
				for k, v := range in.Meta {
					meta[k] = v
				}
				meta["governance.level"] = "high"
				in.Meta = meta
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	mixedCalls := []model.ToolCall{
		{ID: "c-sync", Function: model.FunctionDefinitionParam{Name: "sync_op", Arguments: []byte(`{}`)}},
		{ID: "c-async-fresh", Function: model.FunctionDefinitionParam{Name: "async_fresh", Arguments: []byte(`{}`)}},
		{ID: "c-async-dedup", Function: model.FunctionDefinitionParam{Name: "async_dedup", Arguments: []byte(`{}`)}},
	}
	m := &c6Model{
		name:          "sym-model",
		servedVersion: "sym-v1",
		decide: func(req *model.Request) model.Message {
			if c6HasToolResult(req.Messages, "c-sync") {
				return model.Message{Role: model.RoleAssistant, Content: "done"}
			}
			return model.Message{Role: model.RoleAssistant, ToolCalls: mixedCalls}
		},
	}
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"main": {Model: m, Tools: []trpctool.Tool{syncTool, asyncFresh, asyncDedup}, Flow: flow},
	})
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}

	fusedLoop := NewLoop(bindings, state.NewOccupancy(), "inst-fuse-sym", nil)
	fusedLoop.SetFuseLimits(FuseLimits{CallCap: 2})
	if _, err := fusedLoop.drive(ctx, Invocation{
		InvocationID: "inv-fuse-sym",
		Address:      addr,
		Instance:     "inst-fuse-sym",
		Ready: []event.Event{{
			Key: "in-fuse-sym", Type: event.TypeExternalInput, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: "run mixed"},
		}},
	}); err != nil {
		t.Fatalf("fusedLoop.drive: %v", err)
	}
	if syncTool.calls.Load() != 0 || asyncFresh.calls.Load() != 0 || asyncDedup.calls.Load() != 0 {
		t.Fatalf("CallCap=2 allowed mixed calls to bypass fuse: sync=%d fresh=%d dedup=%d",
			syncTool.calls.Load(), asyncFresh.calls.Load(), asyncDedup.calls.Load())
	}

	loop := NewLoop(bindings, state.NewOccupancy(), "inst-budget-sym", nil)
	asyncFresh.onCall = func(callCtx context.Context, receipt task.AdmissionReceipt) {
		if frame, ok := task.CallFrameFrom(callCtx); ok {
			_ = loop.Backflow(frame.Identity.InvocationID, task.Notice{
				TaskID: receipt.TaskID,
				Round:  1,
				Kind:   task.NoticeSettled,
				Event:  "evt-async-done",
			})
		}
	}
	var mu sync.Mutex
	var committed []event.Event
	loop.SetFactCommit(func(evt event.Event) (event.EventID, error) {
		mu.Lock()
		committed = append(committed, evt)
		mu.Unlock()
		return evt.Key, nil
	})
	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-budget-sym",
		Address:      addr,
		Instance:     "inst-budget-sym",
		Ready: []event.Event{{
			Key: "in-budget-sym", Type: event.TypeExternalInput, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: "run mixed"},
		}},
	}); err != nil {
		t.Fatalf("loop.drive: %v", err)
	}

	mu.Lock()
	var actionFacts []event.Event
	for _, evt := range committed {
		if evt.Type == event.TypeActionCommand {
			actionFacts = append(actionFacts, evt)
		}
	}
	mu.Unlock()
	if len(actionFacts) != 2 {
		t.Fatalf("TypeActionCommand facts = %d, want 2 (sync_op + async_fresh only): %+v", len(actionFacts), actionFacts)
	}
	seenTools := map[string]event.Event{}
	for _, fact := range actionFacts {
		if fact.Meta["governance.level"] != "high" {
			t.Fatalf("action fact %s missing governance.level=high: %+v", fact.Meta["tool"], fact.Meta)
		}
		seenTools[fact.Meta["tool"]] = fact
	}
	if _, ok := seenTools["sync_op"]; !ok {
		t.Fatalf("missing TypeActionCommand fact for sync_op")
	}
	asyncFact, ok := seenTools["async_fresh"]
	if !ok {
		t.Fatalf("missing TypeActionCommand fact for async_fresh admission")
	}
	if asyncFact.TaskID != "" || asyncFact.Message.Content != task.AdmissionReceiptText {
		t.Fatalf("async_fresh action fact = (task=%q, content=%q), want (empty, %q)",
			asyncFact.TaskID, asyncFact.Message.Content, task.AdmissionReceiptText)
	}

	asyncFresh.onCall = nil
	failLoop := NewLoop(bindings, state.NewOccupancy(), "inst-budget-fail", nil)
	commitErr := errors.New("budget fact write failed")
	failLoop.SetFactCommit(func(evt event.Event) (event.EventID, error) {
		if evt.Type == event.TypeActionCommand && evt.Meta["tool"] == "async_fresh" {
			return "", commitErr
		}
		return evt.Key, nil
	})
	if _, err := failLoop.drive(ctx, Invocation{
		InvocationID: "inv-budget-fail",
		Address:      addr,
		Instance:     "inst-budget-fail",
		Ready: []event.Event{{
			Key: "in-budget-fail", Type: event.TypeExternalInput, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: "run fail"},
		}},
	}); !errors.Is(err, commitErr) {
		t.Fatalf("failLoop.drive error = %v, want %v", err, commitErr)
	}
}
