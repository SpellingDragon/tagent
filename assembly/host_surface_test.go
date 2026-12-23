package assembly

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/delivery"
)

type surfaceModel struct{}

func (surfaceModel) GenerateContent(context.Context, *model.Request) (<-chan *model.Response, error) {
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Done:    true,
		Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "surface-ok"}}},
	}
	close(ch)
	return ch, nil
}

func (surfaceModel) Info() model.Info { return model.Info{Name: "surface-model"} }

type surfaceEmbedder struct{}

func (*surfaceEmbedder) Embed(context.Context, string) ([]float32, error) {
	return []float32{1}, nil
}

type surfaceSender struct {
	mu       sync.Mutex
	contents []string
}

func (s *surfaceSender) Send(_ context.Context, _ event.Address, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.contents = append(s.contents, content)
	return nil
}

func (s *surfaceSender) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.contents...)
}

func surfaceAssemble(t *testing.T, opts ...Option) (*Run, *Host) {
	t.Helper()
	decl := &config.Declaration{
		Entry:  "user",
		Agents: []config.AgentSpec{{ID: "user", Model: "surface-model"}},
	}
	run, err := Assemble(context.Background(), decl, map[event.AgentID]NativeAgent{
		event.AgentID("user"): {Model: surfaceModel{}},
	}, opts...)
	if err != nil {
		t.Fatalf("assemble surface run: %v", err)
	}
	return run, &Host{run: run, entry: event.AgentID(decl.Entry)}
}

// TestHostSurfacesReportEntryDurableFactsQuiesceAndClose pins the host inspection and shutdown methods.
func TestHostSurfacesReportEntryDurableFactsQuiesceAndClose(t *testing.T) {
	ctx := context.Background()
	run, host := surfaceAssemble(t)
	if got := host.EntryAgent(); got != "user" {
		t.Fatalf("EntryAgent = %q, want user", got)
	}
	addr := event.Address{AgentID: "user", SessionID: "surface-session"}
	turn, err := host.Invoke(ctx, InvokeRequest{
		InvocationID: "surface-inv-1",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "hello"}},
	})
	if err != nil || turn.Terminal != model.KindCompleted {
		t.Fatalf("Invoke = (%+v, %v), want completed turn", turn, err)
	}
	facts := run.SessionFacts(addr)
	if len(facts) == 0 {
		t.Fatalf("Run.SessionFacts = %d, want committed facts", len(facts))
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if report := host.CloseReport(); report.Outcome != agent.CloseQuiesced || !report.Drained {
		t.Fatalf("CloseReport = %+v, want quiesced drained close", report)
	}

	_, quiesceHost := surfaceAssemble(t)
	if _, err := quiesceHost.Quiesce(ctx, agent.CloseRequest{}); err == nil {
		t.Fatal("Quiesce(zero CloseRequest) = nil, want validation error")
	}
	report, err := quiesceHost.Quiesce(ctx, agent.CloseRequest{Timeout: time.Now().Add(10 * time.Second)})
	if err != nil || !report.Drained {
		t.Fatalf("Quiesce = (%+v, %v), want drained report", report, err)
	}
	if gotReport := quiesceHost.CloseReport(); gotReport.Outcome != agent.CloseQuiesced || !gotReport.Drained {
		t.Fatalf("CloseReport after Quiesce = %+v, want quiesced drained report", gotReport)
	}
	if _, err := quiesceHost.Invoke(ctx, InvokeRequest{
		Address: addr, Input: []model.Message{{Role: model.RoleUser, Content: "after quiesce"}},
	}); !errors.Is(err, ErrHostClosed) {
		t.Fatalf("Invoke after Quiesce err = %v, want ErrHostClosed", err)
	}
	if err := quiesceHost.Close(ctx); err != nil {
		t.Fatalf("Close after Quiesce = %v, want nil", err)
	}

	emb := &surfaceEmbedder{}
	embeddedRun, _ := surfaceAssemble(t, WithEmbedder(emb))
	if got := embeddedRun.embedder(); got != emb {
		t.Fatalf("embedder = %v, want the option handle", got)
	}
	if _, err := embeddedRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(10 * time.Second)}); err != nil {
		t.Fatalf("close embedded run: %v", err)
	}
}

// TestWithModulesParityDeliverToAndBackgroundSession verifies custom modules mount declaratively with deliver_to and background session parity.
func TestWithModulesParityDeliverToAndBackgroundSession(t *testing.T) {
	ctx := context.Background()
	var capturedEnv plugin.ModuleEnv
	customMod := plugin.ModuleFunc{
		ModuleName: "custom-notifier",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, _ map[string]any) (plugin.Bundle, error) {
			capturedEnv = env
			return plugin.Bundle{Name: "custom-notifier"}, nil
		},
	}
	decl := &config.Declaration{
		Entry: "observer",
		Agents: []config.AgentSpec{
			{
				ID: "observer", Model: "surface-model",
				Plugins: []config.PluginMount{{
					Name: "custom-notifier",
					With: map[string]any{"deliver_to": []string{"worker"}, "session": "custom-bg"},
				}},
			},
			{ID: "worker", Model: "surface-model"},
		},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"observer": {Model: surfaceModel{}},
		"worker":   {Model: surfaceModel{}},
	}, WithModules(customMod))
	if err != nil {
		t.Fatalf("Assemble with custom module failed: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	workerAddr := event.Address{AgentID: "worker", SessionID: "biz-1"}
	if _, err := run.Invoke(ctx, InvokeRequest{Address: workerAddr, Input: []model.Message{{Role: model.RoleUser, Content: "seed worker"}}}); err != nil {
		t.Fatalf("Invoke worker failed: %v", err)
	}
	bgAddr := event.Address{AgentID: "observer", SessionID: "custom-bg"}
	if _, err := run.Invoke(ctx, InvokeRequest{Address: bgAddr, Input: []model.Message{{Role: model.RoleUser, Content: "bg tick"}}}); err != nil {
		t.Fatalf("Invoke background session failed: %v", err)
	}
	for _, active := range run.ActiveSessions("observer") {
		if active == bgAddr {
			t.Fatalf("ActiveSessions(observer) exposed background session %+v", bgAddr)
		}
	}
	listed, err := capturedEnv.Facts.ListSessions(ctx, "worker")
	if err != nil || len(listed) != 1 || listed[0] != workerAddr {
		t.Fatalf("Facts.ListSessions(worker) = (%+v, %v), want [%+v]", listed, err, workerAddr)
	}
	if _, err := capturedEnv.Facts.Scan(ctx, workerAddr, plugin.FactFilter{}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("Facts.Scan(worker) err = %v, want ErrScopeUnauthorized", err)
	}
	if err := capturedEnv.Waker.Wake(ctx, plugin.WakeInput{Target: workerAddr, TriggerSource: "custom-notifier", Prompt: "notify worker"}); err != nil {
		t.Fatalf("Waker.Wake(worker) failed: %v", err)
	}
	if got := len(run.SessionFacts(workerAddr)); got < 4 {
		t.Fatalf("worker facts after cross-agent wake = %d, want >= 4", got)
	}
}

// TestWithEmbedderRejectsConflictingAgentMemoryEngines verifies multi-agent engine conflicts fail even with WithEmbedder.
func TestWithEmbedderRejectsConflictingAgentMemoryEngines(t *testing.T) {
	decl := &config.Declaration{
		Entry: "a",
		Agents: []config.AgentSpec{
			{ID: "a", Model: "surface-model", Memory: config.MemorySpec{Engine: config.EngineSpec{Backend: "lexical"}}},
			{ID: "b", Model: "surface-model", Memory: config.MemorySpec{Engine: config.EngineSpec{Backend: "hybrid"}}},
		},
	}
	_, err := Assemble(context.Background(), decl, map[event.AgentID]NativeAgent{
		"a": {Model: surfaceModel{}},
		"b": {Model: surfaceModel{}},
	}, WithEmbedder(&surfaceEmbedder{}))
	if err == nil {
		t.Fatal("Assemble with conflicting memory.engine and WithEmbedder succeeded, want conflict error")
	}
}

// TestHostDeliveryApprovalSurfacesDriveConsumer pins approve and refuse over held obligations.
func TestHostDeliveryApprovalSurfacesDriveConsumer(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "user", SessionID: "surface-delivery"}
	var calls atomic.Int32
	approveFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "surface-approve",
		DeliveryHooks: []plugin.DeliveryHook{
			func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				if calls.Add(1) == 1 {
					return in, plugin.Hold("awaiting approval", "surface-rule", "approval-ref"), nil
				}
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(approve): %v", err)
	}
	sender := &surfaceSender{}
	consumer := delivery.NewConsumer(ledger.NewMemoryFactStore(), sender, delivery.WithFlow(approveFlow))
	if outcome, cause := delivery.ExecuteObligation(ctx, consumer, "obl-approve", plugin.DeliveryPayload{Target: addr, Content: "approved-body"}); outcome != delivery.OutcomeHeld {
		t.Fatalf("hold outcome = (%d, %q), want held", outcome, cause)
	}
	host := &Host{run: &Run{deliveryConsumer: consumer}}
	if held := host.HeldDeliveries(); len(held) != 1 || held[0].ID != "obl-approve" {
		t.Fatalf("HeldDeliveries = %+v, want obl-approve", held)
	}
	if err := host.ApproveDelivery(ctx, "obl-approve"); err != nil {
		t.Fatalf("ApproveDelivery = %v", err)
	}
	if got := sender.snapshot(); len(got) != 1 || got[0] != "approved-body" {
		t.Fatalf("sent contents = %v, want approved-body", got)
	}
	if state, ok := consumer.StateOf("obl-approve"); !ok || state != delivery.StateSent {
		t.Fatalf("state = (%q, %v), want sent", state, ok)
	}

	holdFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "surface-refuse",
		DeliveryHooks: []plugin.DeliveryHook{
			func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				return in, plugin.Hold("awaiting approval", "surface-rule", "approval-ref"), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(refuse): %v", err)
	}
	refuseSender := &surfaceSender{}
	refuseConsumer := delivery.NewConsumer(ledger.NewMemoryFactStore(), refuseSender, delivery.WithFlow(holdFlow))
	if outcome, cause := delivery.ExecuteObligation(ctx, refuseConsumer, "obl-refuse", plugin.DeliveryPayload{Target: addr, Content: "refused-body"}); outcome != delivery.OutcomeHeld {
		t.Fatalf("refuse hold outcome = (%d, %q), want held", outcome, cause)
	}
	refuseHost := &Host{run: &Run{deliveryConsumer: refuseConsumer}}
	if err := refuseHost.RefuseDelivery(ctx, "obl-refuse"); err != nil {
		t.Fatalf("RefuseDelivery = %v", err)
	}
	if state, ok := refuseConsumer.StateOf("obl-refuse"); !ok || state != delivery.StateRefused {
		t.Fatalf("refused state = (%q, %v), want refused", state, ok)
	}
	if got := refuseSender.snapshot(); len(got) != 0 {
		t.Fatalf("refused obligation sent %v, want none", got)
	}
	if err := host.ApproveDelivery(ctx, "missing"); !errors.Is(err, ErrDeliveryNotFound) {
		t.Fatalf("ApproveDelivery(missing) = %v, want ErrDeliveryNotFound", err)
	}
	if err := host.RefuseDelivery(ctx, "missing"); !errors.Is(err, ErrDeliveryNotFound) {
		t.Fatalf("RefuseDelivery(missing) = %v, want ErrDeliveryNotFound", err)
	}
	var nilHost *Host
	if err := nilHost.ApproveDelivery(ctx, "obl"); !errors.Is(err, ErrDeliveryNotFound) {
		t.Fatalf("nil host ApproveDelivery = %v, want ErrDeliveryNotFound", err)
	}
}
