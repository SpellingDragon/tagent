package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
	"github.com/SpellingDragon/tagent/tool/spec"
)

type headerAwareChain struct {
	*c6StoreChain
	mu      sync.Mutex
	headers map[event.EventID]durable.FactHeader
}

func newHeaderAwareChain(cp *checkpoint.Consumer, store durable.FactStore) *headerAwareChain {
	return &headerAwareChain{
		c6StoreChain: newC6StoreChain(cp, store),
		headers:      map[event.EventID]durable.FactHeader{},
	}
}

func (c *headerAwareChain) commit(ctx context.Context, evt event.Event, scope durable.Scope) (durable.CommittedFact, error) {
	committed, err := c.c6StoreChain.commit(ctx, evt, scope)
	if err != nil {
		return durable.CommittedFact{}, err
	}
	c.mu.Lock()
	c.headers[committed.Header.ID] = committed.Header
	c.mu.Unlock()
	return committed, nil
}

func (c *headerAwareChain) SessionFactHeader(_ event.Address, id event.EventID) (durable.FactHeader, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	hdr, ok := c.headers[id]
	return hdr, ok
}

type streamedDeltaModel struct {
	name   string
	frames []*model.Response
}

func (m *streamedDeltaModel) Info() model.Info { return model.Info{Name: m.name} }

func (m *streamedDeltaModel) GenerateContent(_ context.Context, _ *model.Request) (<-chan *model.Response, error) {
	ch := make(chan *model.Response, len(m.frames))
	for _, frame := range m.frames {
		ch <- frame
	}
	close(ch)
	return ch, nil
}

func intPtr(v int) *int { return &v }
func strPtr(v string) *string {
	return &v
}

func TestApprovalOneTimeConsumeTTLBatchIDGovernanceEventBudgetAndStreamDeltaFold(t *testing.T) {
	ctx := context.Background()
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
	now := time.Now().UTC().Truncate(time.Second)
	mgr := approval.NewApprovalManager(time.Hour)
	if err := cp.Register(mgr); err != nil {
		t.Fatalf("Register approval manager: %v", err)
	}
	mgr.BindFactCommitter(approvalCommitFunc(cp))

	addr := event.Address{AgentID: "main", SessionID: "c12-one-time"}
	args := []byte(`{"target":"prod"}`)
	firstHold, err := mgr.ResolveHold(ctx, addr, "danger_op", args, "high", "rule.danger", "review", "")
	if err != nil || firstHold == nil || firstHold.Status != approval.ApprovalPending {
		t.Fatalf("first ResolveHold = (%+v, %v), want pending", firstHold, err)
	}
	if _, err := mgr.Decide(firstHold.ID, approval.ApprovalApproved, "alice"); err != nil {
		t.Fatalf("Decide approve firstHold: %v", err)
	}
	consumedPass, err := mgr.ResolveHold(ctx, addr, "danger_op", args, "high", "rule.danger", "review", "")
	if err != nil || consumedPass == nil || consumedPass.Status != approval.ApprovalApproved || consumedPass.ID != firstHold.ID {
		t.Fatalf("approved ResolveHold = (%+v, %v), want approved %s", consumedPass, err, firstHold.ID)
	}
	secondHold, err := mgr.ResolveHold(ctx, addr, "danger_op", args, "high", "rule.danger", "review", "")
	if err != nil || secondHold == nil || secondHold.Status != approval.ApprovalPending || secondHold.ID == firstHold.ID {
		t.Fatalf("second ResolveHold after consumption = (%+v, %v), want fresh pending different from %s", secondHold, err, firstHold.ID)
	}
	snap, err := mgr.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	restarted := approval.NewApprovalManager(time.Hour)
	if err := restarted.Restore(ctx, addr, snap); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	afterRestore, err := restarted.ResolveHold(ctx, addr, "danger_op", args, "high", "rule.danger", "review", "")
	if err != nil || afterRestore == nil || afterRestore.Status != approval.ApprovalPending || afterRestore.ID == firstHold.ID {
		t.Fatalf("ResolveHold after restore = (%+v, %v), want pending distinct from consumed %s", afterRestore, err, firstHold.ID)
	}

	shortMgr := approval.NewApprovalManager(20 * time.Millisecond)
	denyArgs := []byte(`{"target":"deny-ttl"}`)
	deniedTicket, err := shortMgr.ResolveHold(ctx, addr, "danger_op", denyArgs, "high", "rule.deny", "deny review", "")
	if err != nil || deniedTicket == nil || deniedTicket.Status != approval.ApprovalPending {
		t.Fatalf("deny ticket ResolveHold = (%+v, %v), want pending", deniedTicket, err)
	}
	if _, err := shortMgr.Decide(deniedTicket.ID, approval.ApprovalDenied, "bob"); err != nil {
		t.Fatalf("Decide deny: %v", err)
	}
	time.Sleep(35 * time.Millisecond)
	renewedAfterDeny, err := shortMgr.ResolveHold(ctx, addr, "danger_op", denyArgs, "high", "rule.deny", "deny review", "")
	if err != nil || renewedAfterDeny == nil || renewedAfterDeny.Status != approval.ApprovalPending || renewedAfterDeny.ID == deniedTicket.ID {
		t.Fatalf("ResolveHold after denied TTL expiry = (%+v, %v), want fresh pending different from %s", renewedAfterDeny, err, deniedTicket.ID)
	}

	safeTool := &c6Tool{name: "safe_op"}
	makeBurstCalls := func(suffix string) []model.ToolCall {
		return []model.ToolCall{
			{ID: "b1-" + suffix, Function: model.FunctionDefinitionParam{Name: "safe_op", Arguments: []byte(`{"item":"same"}`)}},
			{ID: "b2-" + suffix, Function: model.FunctionDefinitionParam{Name: "safe_op", Arguments: []byte(`{"item":"same"}`)}},
			{ID: "b3-" + suffix, Function: model.FunctionDefinitionParam{Name: "safe_op", Arguments: []byte(`{"item":"same"}`)}},
		}
	}
	burstModel := &c6Model{
		name:          "model-c12",
		servedVersion: "model-c12-v1",
		decide: func(req *model.Request) model.Message {
			last := c6LastUser(req.Messages)
			suffix := "r1"
			switch {
			case strings.Contains(last, "burst-2"):
				suffix = "r2"
			case strings.Contains(last, "burst-loose"):
				suffix = "loose"
			}
			if c6HasToolResult(req.Messages, "b1-"+suffix) {
				return model.Message{Role: model.RoleAssistant, Content: "burst-done"}
			}
			return model.Message{Role: model.RoleAssistant, ToolCalls: makeBurstCalls(suffix)}
		},
	}
	chain := newHeaderAwareChain(cp, tier.Store)
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"main":  {Model: burstModel, Tools: []trpctool.Tool{safeTool}},
		"loose": {Model: burstModel, Tools: []trpctool.Tool{safeTool}},
	})
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-c12")
	loop.SetChain(chain)
	loop.SetFactCommitter(chain.commit)
	loop.SetApprovalBook(mgr)
	loop.SetFuseLimits(FuseLimits{CallCap: 2})
	loop.SetAgentFuseLimits("loose", FuseLimits{CallCap: 4})

	burstAddr := event.Address{AgentID: "main", SessionID: "c12-burst"}
	done1 := make(chan error, 1)
	go func() {
		_, dErr := loop.drive(ctx, Invocation{
			InvocationID: "inv-c12-b1",
			Address:      burstAddr,
			Instance:     "inst-c12",
			Ready: []event.Event{{
				Key: "in-c12-b1", Type: event.TypeExternalInput, Timestamp: now,
				Owner: burstAddr, Source: burstAddr, Target: burstAddr,
				Message: model.Message{Role: model.RoleUser, Content: "burst-1"},
			}},
		})
		done1 <- dErr
	}()
	batch1 := waitPendingBatch(t, mgr, burstAddr, "")
	if _, err := mgr.Decide(batch1.ID, approval.ApprovalApproved, "approver"); err != nil {
		t.Fatalf("approve batch1: %v", err)
	}
	if err := <-done1; err != nil {
		t.Fatalf("burst1 drive = %v", err)
	}
	if got := safeTool.calls.Load(); got != 3 {
		t.Fatalf("safe_op calls after batch1 = %d, want 3", got)
	}
	if consumedBatch := mgr.LookupByID(batch1.ID); consumedBatch == nil || consumedBatch.Status != approval.ApprovalConsumed {
		t.Fatalf("batch1 after approval execution = %+v, want consumed", consumedBatch)
	}

	done2 := make(chan error, 1)
	go func() {
		_, dErr := loop.drive(ctx, Invocation{
			InvocationID: "inv-c12-b2",
			Address:      burstAddr,
			Instance:     "inst-c12",
			Ready: []event.Event{{
				Key: "in-c12-b2", Type: event.TypeExternalInput, Timestamp: now,
				Owner: burstAddr, Source: burstAddr, Target: burstAddr,
				Message: model.Message{Role: model.RoleUser, Content: "burst-2"},
			}},
		})
		done2 <- dErr
	}()
	batch2 := waitPendingBatch(t, mgr, burstAddr, batch1.ID)
	if batch2.ID == batch1.ID {
		t.Fatalf("second burst reused batch1 ID %s", batch1.ID)
	}
	select {
	case err2 := <-done2:
		t.Fatalf("second burst bypassed approval using previous batch ruling: %v", err2)
	case <-time.After(350 * time.Millisecond):
	}
	if _, err := mgr.Decide(batch2.ID, approval.ApprovalDenied, "approver"); err != nil {
		t.Fatalf("deny batch2: %v", err)
	}
	if err := <-done2; err != nil {
		t.Fatalf("burst2 drive after deny = %v", err)
	}
	if got := safeTool.calls.Load(); got != 3 {
		t.Fatalf("safe_op calls after denied batch2 = %d, want 3", got)
	}

	looseAddr := event.Address{AgentID: "loose", SessionID: "c12-loose"}
	if _, err := loop.drive(ctx, Invocation{
		InvocationID: "inv-c12-loose",
		Address:      looseAddr,
		Instance:     "inst-c12",
		Ready: []event.Event{{
			Key: "in-c12-loose", Type: event.TypeExternalInput, Timestamp: now,
			Owner: looseAddr, Source: looseAddr, Target: looseAddr,
			Message: model.Message{Role: model.RoleUser, Content: "burst-loose"},
		}},
	}); err != nil {
		t.Fatalf("loose drive = %v", err)
	}
	if got := safeTool.calls.Load(); got != 6 {
		t.Fatalf("safe_op calls after loose drive = %d, want 6", got)
	}

	// 4. PreRequest VerdictHold integrates with ApprovalBook (one-time release, hold before approve).
	var reqHoldOnce atomic.Bool
	reqHoldFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "c12-req-hold",
		RequestHooks: []plugin.RequestHook{
			func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
				if reqHoldOnce.Load() {
					return in, plugin.Hold("request needs approval", "rule.req.hold", ""), nil
				}
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow req hold: %v", err)
	}
	reqHoldOnce.Store(true)
	reqBindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"req-agent": {
			Model: &c6Model{
				name:          "model-req",
				servedVersion: "model-req-v1",
				decide:        func(*model.Request) model.Message { return model.Message{Role: model.RoleAssistant, Content: "ok"} },
			},
			Flow: reqHoldFlow,
		},
	})
	if err != nil {
		t.Fatalf("NewBindings req-agent: %v", err)
	}
	reqLoop := NewLoop(reqBindings, state.NewOccupancy(), "inst-req")
	reqLoop.SetChain(chain)
	reqLoop.SetFactCommitter(chain.commit)
	reqLoop.SetApprovalBook(mgr)
	reqAddr := event.Address{AgentID: "req-agent", SessionID: "c12-req-sess"}
	_, reqErr := reqLoop.drive(ctx, Invocation{
		InvocationID: "inv-c12-req-1",
		Address:      reqAddr,
		Instance:     "inst-req",
		Ready: []event.Event{{
			Key: "in-c12-req-1", Type: event.TypeExternalInput, Timestamp: now,
			Owner: reqAddr, Source: reqAddr, Target: reqAddr,
			Message: model.Message{Role: model.RoleUser, Content: "hello"},
		}},
	})
	if !errors.Is(reqErr, ErrRequestRefused) || !strings.Contains(reqErr.Error(), "approval-") {
		t.Fatalf("first PreRequest hold error = %v, want ErrRequestRefused naming pending approval id", reqErr)
	}
	var reqTicket *approval.ApprovalRequest
	for _, pending := range mgr.Pending() {
		if pending.Address == reqAddr && pending.ToolName == "model.request" {
			reqTicket = pending
			break
		}
	}
	if reqTicket == nil {
		t.Fatalf("expected pending model.request ticket for %s", reqAddr)
	}
	if _, err := mgr.Decide(reqTicket.ID, approval.ApprovalApproved, "alice"); err != nil {
		t.Fatalf("Decide approve reqTicket: %v", err)
	}
	if _, err := reqLoop.drive(ctx, Invocation{
		InvocationID: "inv-c12-req-2",
		Address:      reqAddr,
		Instance:     "inst-req",
		Ready: []event.Event{{
			Key: "in-c12-req-2", Type: event.TypeExternalInput, Timestamp: now,
			Owner: reqAddr, Source: reqAddr, Target: reqAddr,
			Message: model.Message{Role: model.RoleUser, Content: "hello"},
		}},
	}); err != nil {
		t.Fatalf("approved PreRequest reentry = %v, want nil", err)
	}
	_, reqErr3 := reqLoop.drive(ctx, Invocation{
		InvocationID: "inv-c12-req-3",
		Address:      reqAddr,
		Instance:     "inst-req",
		Ready: []event.Event{{
			Key: "in-c12-req-3", Type: event.TypeExternalInput, Timestamp: now,
			Owner: reqAddr, Source: reqAddr, Target: reqAddr,
			Message: model.Message{Role: model.RoleUser, Content: "hello"},
		}},
	})
	if !errors.Is(reqErr3, ErrRequestRefused) || !strings.Contains(reqErr3.Error(), "approval-") || strings.Contains(reqErr3.Error(), reqTicket.ID) {
		t.Fatalf("third PreRequest after consumption = %v, want fresh ErrRequestRefused distinct from %s", reqErr3, reqTicket.ID)
	}

	govBundle, err := governance.NewModule().Build(ctx, plugin.ModuleEnv{AgentID: "gov-agent"}, map[string]any{
		"risk_rules": []any{
			map[string]any{"tool": "gov_hold_op", "level": "high", "action": "hold", "rule": "rule.gov.hold", "reason": "hold high"},
			map[string]any{"tool": "gov_high_op", "level": "high", "rule": "rule.gov.high", "reason": "high op"},
		},
		"budget": map[string]any{"window": "1h", "bucket_count": 4, "max_high_risk": 1},
	})
	if err != nil {
		t.Fatalf("governance Build: %v", err)
	}
	govConsumer := govBundle.Consumers[0].(*governance.Consumer)
	if err := cp.Register(govConsumer); err != nil {
		t.Fatalf("cp Register govConsumer: %v", err)
	}
	var blockDownstream atomic.Bool
	blockDownstream.Store(true)
	govFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "c12-gov-chain",
		CallHooks: []plugin.CallHook{
			govBundle.CallHooks[0],
			func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
				if blockDownstream.Load() && in.ToolName == "gov_high_op" {
					return in, plugin.Deny("downstream refused", "rule.downstream"), nil
				}
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow gov: %v", err)
	}
	govHoldTool := &c6Tool{name: "gov_hold_op"}
	govHighTool := &c6Tool{name: "gov_high_op"}
	govModel := &c6Model{
		name:          "model-gov",
		servedVersion: "model-gov-v1",
		decide: func(req *model.Request) model.Message {
			last := c6LastUser(req.Messages)
			switch {
			case strings.Contains(last, "blocked-high"):
				if c6HasToolResult(req.Messages, "gc-block") {
					return model.Message{Role: model.RoleAssistant, Content: "blocked-done"}
				}
				return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{{ID: "gc-block", Function: model.FunctionDefinitionParam{Name: "gov_high_op", Arguments: []byte(`{"n":1}`)}}}}
			case strings.Contains(last, "gov-hold-1"):
				if c6HasToolResult(req.Messages, "gc-hold-1") {
					return model.Message{Role: model.RoleAssistant, Content: "hold-done"}
				}
				return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{{ID: "gc-hold-1", Function: model.FunctionDefinitionParam{Name: "gov_hold_op", Arguments: []byte(`{"n":2}`)}}}}
			case strings.Contains(last, "gov-hold-2"):
				if c6HasToolResult(req.Messages, "gc-hold-2") {
					return model.Message{Role: model.RoleAssistant, Content: "hold-done-2"}
				}
				return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{{ID: "gc-hold-2", Function: model.FunctionDefinitionParam{Name: "gov_hold_op", Arguments: []byte(`{"n":2}`)}}}}
			default:
				if c6HasToolResult(req.Messages, "gc-after") {
					return model.Message{Role: model.RoleAssistant, Content: "after-done"}
				}
				return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{{ID: "gc-after", Function: model.FunctionDefinitionParam{Name: "gov_hold_op", Arguments: []byte(`{"n":3}`)}}}}
			}
		},
	}
	govChain := newC6StoreChain(cp, tier.Store)
	govBindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"gov-agent": {Model: govModel, Flow: govFlow, Tools: []trpctool.Tool{govHoldTool, govHighTool}},
	})
	if err != nil {
		t.Fatalf("NewBindings gov-agent: %v", err)
	}
	govLoop := NewLoop(govBindings, state.NewOccupancy(), "inst-gov")
	govLoop.SetChain(govChain)
	govLoop.SetFactCommitter(govChain.commit)
	govLoop.SetApprovalBook(mgr)
	govAddr := event.Address{AgentID: "gov-agent", SessionID: "c12-gov-sess"}

	if _, err := govLoop.drive(ctx, Invocation{
		InvocationID: "inv-gov-1",
		Address:      govAddr,
		Instance:     "inst-gov",
		Ready: []event.Event{{
			Key: "in-gov-1", Type: event.TypeExternalInput, Timestamp: now,
			Owner: govAddr, Source: govAddr, Target: govAddr,
			Message: model.Message{Role: model.RoleUser, Content: "blocked-high"},
		}},
	}); err != nil {
		t.Fatalf("gov blocked-high drive = %v", err)
	}
	readHighBudgetFromSnapshot := func() int64 {
		t.Helper()
		rawSnap, snapErr := govConsumer.Snapshot(ctx, govAddr)
		if snapErr != nil {
			t.Fatalf("govConsumer.Snapshot: %v", snapErr)
		}
		var wire struct {
			Budget struct {
				Buckets map[string][]int64 `json:"buckets"`
			} `json:"budget"`
		}
		if err := json.Unmarshal(rawSnap, &wire); err != nil {
			t.Fatalf("decode govConsumer snapshot: %v", err)
		}
		var sum int64
		for _, v := range wire.Budget.Buckets["high"] {
			sum += v
		}
		return sum
	}
	if usage := readHighBudgetFromSnapshot(); usage != 0 {
		t.Fatalf("budget usage after downstream deny = %d, want 0", usage)
	}
	blockDownstream.Store(false)
	if _, err := govLoop.drive(ctx, Invocation{
		InvocationID: "inv-gov-2",
		Address:      govAddr,
		Instance:     "inst-gov",
		Ready: []event.Event{{
			Key: "in-gov-2", Type: event.TypeExternalInput, Timestamp: now,
			Owner: govAddr, Source: govAddr, Target: govAddr,
			Message: model.Message{Role: model.RoleUser, Content: "gov-hold-1"},
		}},
	}); err != nil {
		t.Fatalf("gov-hold first drive = %v", err)
	}
	if usage := readHighBudgetFromSnapshot(); usage != 0 {
		t.Fatalf("budget usage while held = %d, want 0", usage)
	}
	govTicket := mgr.LookupIn(govAddr, "gov_hold_op", approval.ArgsDigest([]byte(`{"n":2}`)))
	if govTicket == nil || govTicket.Status != approval.ApprovalPending {
		t.Fatalf("govTicket = %+v, want pending", govTicket)
	}
	if _, err := mgr.Decide(govTicket.ID, approval.ApprovalApproved, "alice"); err != nil {
		t.Fatalf("Decide approve govTicket: %v", err)
	}
	if _, err := govLoop.drive(ctx, Invocation{
		InvocationID: "inv-gov-3",
		Address:      govAddr,
		Instance:     "inst-gov",
		Ready: []event.Event{{
			Key: "in-gov-3", Type: event.TypeExternalInput, Timestamp: now,
			Owner: govAddr, Source: govAddr, Target: govAddr,
			Message: model.Message{Role: model.RoleUser, Content: "gov-hold-2"},
		}},
	}); err != nil {
		t.Fatalf("gov-hold approved reentry = %v", err)
	}
	if govHoldTool.calls.Load() != 1 {
		t.Fatalf("gov_hold_op calls = %d, want 1", govHoldTool.calls.Load())
	}
	if usage := readHighBudgetFromSnapshot(); usage != 1 {
		t.Fatalf("budget usage after approved hold execution = %d, want 1", usage)
	}
	for _, msg := range govLoop.replayClosedHistory(govAddr) {
		if strings.HasPrefix(msg.Content, "governance audit:") {
			t.Fatalf("replayClosedHistory leaked sideband governance.audit record: %+v", msg)
		}
	}
	if _, err := govLoop.drive(ctx, Invocation{
		InvocationID: "inv-gov-4",
		Address:      govAddr,
		Instance:     "inst-gov",
		Ready: []event.Event{{
			Key: "in-gov-4", Type: event.TypeExternalInput, Timestamp: now,
			Owner: govAddr, Source: govAddr, Target: govAddr,
			Message: model.Message{Role: model.RoleUser, Content: "gov-hold-after-exhaust"},
		}},
	}); err != nil {
		t.Fatalf("gov-hold after exhaustion drive = %v", err)
	}
	if exhausted := mgr.LookupIn(govAddr, "gov_hold_op", approval.ArgsDigest([]byte(`{"n":3}`))); exhausted != nil {
		t.Fatalf("exhausted budget still minted approval ticket: %+v", exhausted)
	}

	deltaFrames := []*model.Response{
		{
			Model:     "delta-m1",
			IsPartial: true,
			Choices: []model.Choice{{
				Index: 0,
				Delta: model.Message{
					Role:             model.RoleAssistant,
					ReasoningContent: "plan-",
					Content:          "hel",
				},
			}},
		},
		{
			Model:     "delta-m1",
			IsPartial: true,
			Choices: []model.Choice{{
				Index: 0,
				Delta: model.Message{
					ReasoningContent: "step",
					Content:          "lo",
					ToolCalls: []model.ToolCall{{
						Index:    intPtr(0),
						ID:       "call-delta-1",
						Type:     "function",
						Function: model.FunctionDefinitionParam{Name: "safe_op", Arguments: []byte(`{"k":`)},
					}},
				},
			}},
		},
		{
			Model:     "delta-m1",
			IsPartial: true,
			Choices: []model.Choice{{
				Index: 0,
				Delta: model.Message{
					ToolCalls: []model.ToolCall{{
						Index:    intPtr(0),
						Function: model.FunctionDefinitionParam{Arguments: []byte(`"v"}`)},
					}},
				},
			}},
		},
		{
			Model:   "delta-m1",
			Done:    true,
			Choices: []model.Choice{{Index: 0, FinishReason: strPtr("tool_calls")}},
			Usage:   &model.Usage{PromptTokens: 3, CompletionTokens: 4, TotalTokens: 7},
		},
	}
	deltaCh := make(chan *model.Response, len(deltaFrames))
	for _, f := range deltaFrames {
		deltaCh <- f
	}
	close(deltaCh)
	obsStream, stopObs := observeModelStream(ctx, deltaCh)
	outcome := model.ReduceChannel(ctx, obsStream, nil)
	_, _, observedResp := stopObs()
	if outcome.Kind != model.KindCompleted || outcome.Body == nil || len(outcome.Body.Choices) == 0 {
		t.Fatalf("delta outcome = (kind=%v body=%+v), want completed with aggregated body", outcome.Kind, outcome.Body)
	}
	gotMsg := outcome.Body.Choices[0].Message
	if gotMsg.Content != "hello" || gotMsg.ReasoningContent != "plan-step" {
		t.Fatalf("aggregated message = (content=%q reasoning=%q), want (hello, plan-step)", gotMsg.Content, gotMsg.ReasoningContent)
	}
	if len(gotMsg.ToolCalls) != 1 || gotMsg.ToolCalls[0].ID != "call-delta-1" || gotMsg.ToolCalls[0].Function.Name != "safe_op" || string(gotMsg.ToolCalls[0].Function.Arguments) != `{"k":"v"}` {
		t.Fatalf("aggregated tool calls = %+v, want call-delta-1 safe_op {\"k\":\"v\"}", gotMsg.ToolCalls)
	}
	if len(observedResp.Choices) == 0 || observedResp.Choices[0].Message.Content != "hello" || observedResp.Choices[0].Message.ReasoningContent != "plan-step" {
		t.Fatalf("observeModelStream response = %+v, want aggregated content and reasoning", observedResp)
	}

	cumFrames := []*model.Response{
		{IsPartial: true, Choices: []model.Choice{{Index: 0, Delta: model.Message{Role: model.RoleAssistant, Content: "ab"}}}},
		{Done: true, Choices: []model.Choice{{Index: 0, Message: model.Message{Role: model.RoleAssistant, Content: "ab"}}}},
	}
	cumCh := make(chan *model.Response, len(cumFrames))
	for _, f := range cumFrames {
		cumCh <- f
	}
	close(cumCh)
	cumOut := model.ReduceChannel(ctx, cumCh, nil)
	if cumOut.Body == nil || cumOut.Body.Choices[0].Message.Content != "ab" {
		t.Fatalf("cumulative terminal body = %+v, want non-doubled content ab", cumOut.Body)
	}

	// 7. observeFact reads real assigned header Seq and PayloadSHA256 from SessionFactHeader.
	var extObsMu sync.Mutex
	var extObs []plugin.FactObservation
	extFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "c12-ext-obs",
		FactObservers: []plugin.FactObserver{
			func(_ context.Context, obs plugin.FactObservation) error {
				extObsMu.Lock()
				extObs = append(extObs, obs)
				extObsMu.Unlock()
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow ext obs: %v", err)
	}
	extBindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"ext-agent": {
			Model: &streamedDeltaModel{
				name: "model-ext",
				frames: []*model.Response{
					{Done: true, Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "seen"}}}},
				},
			},
			Flow: extFlow,
		},
	})
	if err != nil {
		t.Fatalf("NewBindings ext-agent: %v", err)
	}
	extLoop := NewLoop(extBindings, state.NewOccupancy(), "inst-ext")
	extLoop.SetChain(chain)
	extLoop.SetFactCommitter(chain.commit)
	extAddr := event.Address{AgentID: "ext-agent", SessionID: "c12-ext-sess"}
	extEvt := event.Event{
		Key: "ext-in-c12-1", Type: event.TypeExternalInput, Timestamp: now,
		Owner: extAddr, Source: extAddr, Target: extAddr,
		Message: model.Message{Role: model.RoleUser, Content: "external input"},
	}
	if _, err := chain.commit(ctx, extEvt, durable.Session(extAddr)); err != nil {
		t.Fatalf("commit extEvt: %v", err)
	}
	if _, err := extLoop.drive(ctx, Invocation{
		InvocationID: "inv-ext-1",
		Address:      extAddr,
		Instance:     "inst-ext",
		Ready:        []event.Event{extEvt},
	}); err != nil {
		t.Fatalf("extLoop drive: %v", err)
	}
	extObsMu.Lock()
	var matchedExt *plugin.FactObservation
	for i := range extObs {
		if extObs[i].Record.ID == extEvt.Key {
			obsCopy := extObs[i]
			matchedExt = &obsCopy
			break
		}
	}
	extObsMu.Unlock()
	if matchedExt == nil || matchedExt.Record.Seq <= 0 || matchedExt.Record.PayloadSHA256 == "" {
		t.Fatalf("external input FactObservation = %+v, want real non-zero Seq and PayloadSHA256", matchedExt)
	}
}

func waitPendingBatch(t *testing.T, mgr *approval.ApprovalManager, addr event.Address, excludeID string) *approval.ApprovalRequest {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, req := range mgr.Pending() {
			if req.Address == addr && req.ToolName == batchApprovalTool && req.ID != excludeID {
				return req
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pending batch for %s (exclude=%q, pending=%+v)", addr, excludeID, mgr.Pending())
	return nil
}

func TestConsumedOrExpiredApprovalRefusesReplayAndDyldCrashIsNotMisreportedAsPlanNotFound(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	mgr := approval.NewApprovalManager(20*time.Millisecond,
		approval.WithApprovalStore(store),
	)
	addr := event.Address{AgentID: "neg-agent", SessionID: "neg-sess"}
	args := []byte(`{"op":"rm"}`)

	req, err := mgr.ResolveHold(ctx, addr, "exec", args, "high", "rule.exec", "dangerous", "")
	if err != nil || req == nil {
		t.Fatalf("ResolveHold = (%+v, %v)", req, err)
	}
	if _, err := mgr.Decide(req.ID, approval.ApprovalApproved, "alice"); err != nil {
		t.Fatalf("Decide approve: %v", err)
	}
	if got, err := mgr.ResolveHold(ctx, addr, "exec", args, "high", "rule.exec", "dangerous", ""); err != nil || got == nil || got.Status != approval.ApprovalApproved {
		t.Fatalf("first consume ResolveHold = (%+v, %v), want approved", got, err)
	}
	if replay, err := mgr.ResolveHold(ctx, addr, "exec", args, "high", "rule.exec", "dangerous", req.ID); err != nil || replay == nil || replay.Status == approval.ApprovalApproved || replay.ID == req.ID {
		t.Fatalf("replay of consumed approval = (%+v, %v), want fresh non-approved ticket", replay, err)
	}
	if _, err := mgr.Decide(req.ID, approval.ApprovalApproved, "alice"); !errors.Is(err, approval.ErrApprovalAlreadyDecided) {
		t.Fatalf("re-deciding consumed approval = %v, want ErrApprovalAlreadyDecided", err)
	}

	expArgs := []byte(`{"op":"deploy"}`)
	expReq, err := mgr.ResolveHold(ctx, addr, "exec", expArgs, "high", "rule.exec", "deploy", "")
	if err != nil || expReq == nil {
		t.Fatalf("ResolveHold expReq = (%+v, %v)", expReq, err)
	}
	if _, err := mgr.Decide(expReq.ID, approval.ApprovalApproved, "alice"); err != nil {
		t.Fatalf("Decide approve expReq: %v", err)
	}
	time.Sleep(35 * time.Millisecond)
	if expiredReplay, err := mgr.ResolveHold(ctx, addr, "exec", expArgs, "high", "rule.exec", "deploy", expReq.ID); err != nil || expiredReplay == nil || expiredReplay.Status == approval.ApprovalApproved || expiredReplay.ID == expReq.ID {
		t.Fatalf("replay of expired approval = (%+v, %v), want fresh non-approved ticket", expiredReplay, err)
	}

	binDir := t.TempDir()
	dyldScript := filepath.Join(binDir, "openspec")
	if err := os.WriteFile(dyldScript, []byte("#!/bin/sh\necho \"dyld[68085]: Library not loaded: /opt/homebrew/opt/llhttp/lib/libllhttp.9.4.dylib (no such file)\" >&2\nexit 134\n"), 0o755); err != nil {
		t.Fatalf("write dyld script: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dyldRes, err := spec.NewOpenSpecBackend(spec.WithWorkDir(binDir)).Run(ctx, spec.Request{Op: spec.OpList})
	if err != nil {
		t.Fatalf("dyld backend Run err = %v, want Result with empty hint", err)
	}
	if dyldRes.OK || dyldRes.Hint != "" {
		t.Fatalf("dyld crash result = %+v, want OK=false and empty hint", dyldRes)
	}

	missingScript := filepath.Join(binDir, "openspec")
	if err := os.WriteFile(missingScript, []byte("#!/bin/sh\necho \"Error: Change 'ghost-plan' not found\" >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write missing script: %v", err)
	}
	missingRes, err := spec.NewOpenSpecBackend(spec.WithWorkDir(binDir)).Run(ctx, spec.Request{Op: spec.OpStatus, Name: "ghost-plan"})
	if err != nil {
		t.Fatalf("missing backend Run err = %v, want Result", err)
	}
	if missingRes.OK || !strings.Contains(missingRes.Hint, "the plan was not found") {
		t.Fatalf("missing plan result = %+v, want plan-not-found hint", missingRes)
	}
}
