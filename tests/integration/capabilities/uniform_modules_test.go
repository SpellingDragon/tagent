// Package capabilities holds integration tests over the static uniform kernel.
package capabilities

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/compress"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

type capabilitySender struct {
	mu   sync.Mutex
	fail bool
	sent []string
}

func (s *capabilitySender) Send(ctx context.Context, addr event.Address, content string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("channel refused")
	}
	s.sent = append(s.sent, content)
	return nil
}

func (s *capabilitySender) setFail(fail bool) {
	s.mu.Lock()
	s.fail = fail
	s.mu.Unlock()
}

func (s *capabilitySender) messages() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

// TestUniformModulesRegistryComposesFlowAndValidatesParams checks the parameterized module registry and its composed flow.
func TestUniformModulesRegistryComposesFlowAndValidatesParams(t *testing.T) {
	ctx := context.Background()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageMemory})
	if err != nil {
		t.Fatalf("open memory fact store: %v", err)
	}
	defer store.Close()
	sender := &capabilitySender{}
	registry := plugin.NewRegistry()
	if err := registry.Register(compress.NewModule()); err != nil {
		t.Fatalf("register compress: %v", err)
	}
	if err := registry.Register(delivery.NewModule(store, sender)); err != nil {
		t.Fatalf("register delivery: %v", err)
	}
	flow, err := registry.BuildAll(ctx, plugin.ModuleEnv{AgentID: "user", ContextWindow: 4096}, []plugin.MountSpec{
		{Name: "compress"},
		{Name: "delivery", With: map[string]any{"retry_limit": 2, "backoff_ms": 5}},
	})
	if err != nil {
		t.Fatalf("BuildAll failed: %v", err)
	}
	if flow == nil || flow.Request == nil || len(flow.Consumers) != 1 {
		t.Fatalf("flow = %v, want non-nil Request hook and one stateful consumer", flow)
	}
	if _, verdict, err := flow.Request(ctx, plugin.RequestPayload{AgentID: "user"}); err != nil || !verdict.IsAllow() {
		t.Fatalf("flow.Request = (%+v, %v), want allow", verdict, err)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("close flow: %v", err)
	}
	if _, err := registry.BuildAll(ctx, plugin.ModuleEnv{}, []plugin.MountSpec{{Name: "compress", With: map[string]any{"bogus": 1}}}); !errors.Is(err, compress.ErrInvalidParams) {
		t.Fatalf("compress invalid params error = %v, want ErrInvalidParams", err)
	}
	if _, err := registry.BuildAll(ctx, plugin.ModuleEnv{}, []plugin.MountSpec{{Name: "delivery", With: map[string]any{"bogus": 1}}}); !errors.Is(err, delivery.ErrInvalidParams) {
		t.Fatalf("delivery invalid params error = %v, want ErrInvalidParams", err)
	}
	if _, err := registry.BuildAll(ctx, plugin.ModuleEnv{}, []plugin.MountSpec{{Name: "missing"}}); !errors.Is(err, plugin.ErrUnknownModule) {
		t.Fatalf("unknown module error = %v, want ErrUnknownModule", err)
	}
	if _, err := delivery.NewModule(store, nil).Build(ctx, plugin.ModuleEnv{}, nil); !errors.Is(err, delivery.ErrNoSender) {
		t.Fatalf("delivery without sender error = %v, want ErrNoSender", err)
	}
}

// TestApprovalBookHoldsApprovesDeniesAndReloads checks the approval book over one fact store.
func TestApprovalBookHoldsApprovesDeniesAndReloads(t *testing.T) {
	ctx := context.Background()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageMemory})
	if err != nil {
		t.Fatalf("open memory fact store: %v", err)
	}
	defer store.Close()
	addr := event.Address{AgentID: "user", SessionID: "approval-session"}
	cp, err := checkpoint.NewConsumer(store, nil)
	if err != nil {
		t.Fatalf("new checkpoint consumer: %v", err)
	}
	aprBundle, err := approval.NewModule(store).Build(ctx, plugin.ModuleEnv{AgentID: addr.AgentID}, map[string]any{
		"ttl":            "1m",
		"required_tools": []any{"exec"},
	})
	if err != nil {
		t.Fatalf("approval.NewModule Build: %v", err)
	}
	book := aprBundle.Consumers[0].(*approval.ApprovalManager)
	book.BindFactCommitter(func(ctx context.Context, record durable.FactRecord) (durable.CommittedFact, error) {
		return cp.CommitFact(ctx, record.Header.Scope, record)
	})
	if err := cp.Register(book); err != nil {
		t.Fatalf("register approval consumer: %v", err)
	}
	callHook := aprBundle.CallHooks[0]
	call := func(args string) (plugin.Verdict, error) {
		_, verdict, err := callHook(ctx, plugin.CallPayload{Address: addr, CallID: "call-1", ToolName: "exec", Arguments: []byte(args)})
		return verdict, err
	}
	holdArgs := `{"cmd":"ls"}`
	verdict, err := call(holdArgs)
	if err != nil || verdict.Kind != plugin.VerdictHold {
		t.Fatalf("first exec call = (%v, %v), want hold", verdict, err)
	}
	holdReq, err := book.RequestIn(ctx, addr, "hold-ls", "exec", []byte(holdArgs), "high", "approval.required", "call requires approval")
	if err != nil {
		t.Fatalf("RequestIn hold-ls: %v", err)
	}
	pending := book.Pending()
	if len(pending) != 1 || pending[0].ID != holdReq.ID {
		t.Fatalf("pending requests = %+v, want the held request %s", pending, holdReq.ID)
	}
	if _, err := book.Decide(pending[0].ID, approval.ApprovalApproved, "operator"); err != nil {
		t.Fatalf("approve held request: %v", err)
	}
	if ruled := book.LookupIn(addr, "exec", approval.ArgsDigest([]byte(holdArgs))); ruled == nil || ruled.Status != approval.ApprovalApproved {
		t.Fatalf("approved exec lookup = %+v, want approved", ruled)
	}
	denyArgs := `{"cmd":"rm"}`
	verdict, err = call(denyArgs)
	if err != nil || verdict.Kind != plugin.VerdictHold {
		t.Fatalf("second exec call = (%v, %v), want hold", verdict, err)
	}
	denyReq, err := book.RequestIn(ctx, addr, "hold-rm", "exec", []byte(denyArgs), "high", "approval.required", "call requires approval")
	if err != nil {
		t.Fatalf("RequestIn hold-rm: %v", err)
	}
	if _, err := book.Decide(denyReq.ID, approval.ApprovalDenied, "operator"); err != nil {
		t.Fatalf("deny held request: %v", err)
	}
	if ruled := book.LookupIn(addr, "exec", approval.ArgsDigest([]byte(denyArgs))); ruled == nil || ruled.Status != approval.ApprovalDenied {
		t.Fatalf("denied exec lookup = %+v, want denied", ruled)
	}
	reloaded := approval.NewApprovalManager(time.Minute)
	reloadedCP, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{reloaded})
	if err != nil {
		t.Fatalf("new reloaded checkpoint consumer: %v", err)
	}
	if err := reloadedCP.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll failed: %v", err)
	}
	if ruled := reloaded.LookupIn(addr, "exec", approval.ArgsDigest([]byte(holdArgs))); ruled == nil || ruled.Status != approval.ApprovalApproved {
		t.Fatalf("reloaded approval lookup = %+v, want approved", ruled)
	}
	if ruled := reloaded.LookupIn(addr, "exec", approval.ArgsDigest([]byte(denyArgs))); ruled == nil || ruled.Status != approval.ApprovalDenied {
		t.Fatalf("reloaded denied lookup = %+v, want denied", ruled)
	}
}

// TestDeliveryConsumerRetriesAndSettles checks failed sends stand retrying then settle once.
func TestDeliveryConsumerRetriesAndSettles(t *testing.T) {
	ctx := context.Background()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageMemory})
	if err != nil {
		t.Fatalf("open memory fact store: %v", err)
	}
	defer store.Close()
	sender := &capabilitySender{fail: true}
	consumer := delivery.NewConsumer(store, sender, delivery.WithRetryLimit(2), delivery.WithBackoff(time.Millisecond))
	payload := plugin.DeliveryPayload{
		ObligationID: "ob-1",
		Target:       event.Address{AgentID: "user", SessionID: "delivery-session"},
		Content:      "hello",
	}
	if outcome, _ := consumer.Deliver(ctx, "ob-1", payload); outcome == delivery.OutcomeSent {
		t.Fatalf("Deliver outcome = sent while the sender refused")
	}
	if obs := consumer.Obligations(); len(obs) != 1 || obs[0].ID != "ob-1" || obs[0].State != delivery.HeldStateOf(delivery.ReasonRetrying) {
		t.Fatalf("Obligations after refusal = %+v, want held retrying", obs)
	}
	sender.setFail(false)
	executed, err := consumer.RunDueRetries(ctx, time.Now().Add(time.Hour))
	if err != nil || executed != 1 {
		t.Fatalf("RunDueRetries = (%d, %v), want one retried obligation", executed, err)
	}
	if obs := consumer.Obligations(); len(obs) != 0 {
		t.Fatalf("Obligations after retry = %+v, want empty", obs)
	}
	if got := sender.messages(); len(got) != 1 || got[0] != "hello" {
		t.Fatalf("sender messages = %+v, want one hello", got)
	}
	snapshot, err := consumer.Snapshot(ctx, event.Address{})
	if err != nil || !json.Valid(snapshot) {
		t.Fatalf("Snapshot = (%q, %v), want valid JSON", snapshot, err)
	}
}
