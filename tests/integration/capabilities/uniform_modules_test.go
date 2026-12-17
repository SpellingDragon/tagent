// Package capabilities holds integration tests over the static uniform kernel.
package capabilities

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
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
	if err := registry.Register(compress.NewModule(store)); err != nil {
		t.Fatalf("register compress: %v", err)
	}
	if err := registry.Register(delivery.NewModule(store, sender)); err != nil {
		t.Fatalf("register delivery: %v", err)
	}
	flow, err := registry.BuildAll(ctx, plugin.ModuleEnv{AgentID: "user"}, []plugin.MountSpec{
		{Name: "compress", With: map[string]any{"context_window": 4096, "compress_threshold": 0.5, "keep_recent_tasks": 1}},
		{Name: "delivery", With: map[string]any{"retry_limit": 2, "backoff_ms": 5}},
	})
	if err != nil {
		t.Fatalf("BuildAll failed: %v", err)
	}
	if flow == nil || len(flow.Consumers) != 2 {
		t.Fatalf("flow consumers = %v, want two stateful consumers", flow)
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
	book := approval.NewApprovalManager("", time.Minute, approval.WithRequiredTools("exec"), approval.WithApprovalStore(store))
	call := func(args string) (plugin.Verdict, error) {
		_, verdict, err := book.PreCall(ctx, plugin.CallPayload{Address: addr, CallID: "call-1", ToolName: "exec", Arguments: []byte(args)})
		return verdict, err
	}
	holdArgs := `{"cmd":"ls"}`
	verdict, err := call(holdArgs)
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.Ref == "" {
		t.Fatalf("first exec call = (%v, %v), want a hold with a reference", verdict, err)
	}
	pending := book.Pending()
	if len(pending) != 1 || pending[0].ID != verdict.Ref {
		t.Fatalf("pending requests = %+v, want the held request %s", pending, verdict.Ref)
	}
	if _, err := book.Decide(pending[0].ID, approval.ApprovalApproved, "operator"); err != nil {
		t.Fatalf("approve held request: %v", err)
	}
	verdict, err = call(holdArgs)
	if err != nil || verdict.Kind != plugin.VerdictAllow {
		t.Fatalf("approved exec call = (%v, %v), want allow", verdict, err)
	}
	denyArgs := `{"cmd":"rm"}`
	verdict, err = call(denyArgs)
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.Ref == "" {
		t.Fatalf("second exec call = (%v, %v), want a hold", verdict, err)
	}
	if _, err := book.Decide(verdict.Ref, approval.ApprovalDenied, "operator"); err != nil {
		t.Fatalf("deny held request: %v", err)
	}
	verdict, err = call(denyArgs)
	if err != nil || verdict.Kind != plugin.VerdictDeny {
		t.Fatalf("denied exec call = (%v, %v), want deny", verdict, err)
	}
	reloaded := approval.NewApprovalManager("", time.Minute, approval.WithRequiredTools("exec"))
	if err := reloaded.BindStore(ctx, store); err != nil {
		t.Fatalf("BindStore failed: %v", err)
	}
	if ruled := reloaded.Lookup("exec", approval.ArgsDigest([]byte(holdArgs))); ruled == nil || ruled.Status != approval.ApprovalApproved {
		t.Fatalf("reloaded approval lookup = %+v, want approved", ruled)
	}
	if ruled := reloaded.Lookup("exec", approval.ArgsDigest([]byte(denyArgs))); ruled == nil || ruled.Status != approval.ApprovalDenied {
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
	state, ok := consumer.StateOf("ob-1")
	if !ok || state != delivery.HeldStateOf(delivery.ReasonRetrying) {
		t.Fatalf("StateOf after refusal = (%q, %v), want held retrying", state, ok)
	}
	sender.setFail(false)
	executed, err := consumer.RunDueRetries(ctx, time.Now().Add(time.Hour))
	if err != nil || executed != 1 {
		t.Fatalf("RunDueRetries = (%d, %v), want one retried obligation", executed, err)
	}
	if state, _ := consumer.StateOf("ob-1"); state != delivery.StateSent {
		t.Fatalf("StateOf after retry = %q, want sent", state)
	}
	if got := sender.messages(); len(got) != 1 || got[0] != "hello" {
		t.Fatalf("sender messages = %+v, want one hello", got)
	}
	snapshot, err := consumer.Snapshot(ctx, event.Address{})
	if err != nil || !json.Valid(snapshot) {
		t.Fatalf("Snapshot = (%q, %v), want valid JSON", snapshot, err)
	}
}
