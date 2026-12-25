package assembly

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
	tagentexec "github.com/SpellingDragon/tagent/tool/exec"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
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

// TestWithModulesParityDeliverToAndBackgroundSession checks custom module mounting, wake isolation, and background sessions.
func TestWithModulesParityDeliverToAndBackgroundSession(t *testing.T) {
	ctx := context.Background()
	var capturedEnv, isolatedEnv plugin.ModuleEnv
	customMod := plugin.ModuleFunc{
		ModuleName: "custom-notifier",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, _ map[string]any) (plugin.Bundle, error) {
			capturedEnv = env
			return plugin.Bundle{Name: "custom-notifier", BackgroundSessions: []event.SessionID{"custom-bg"}}, nil
		},
	}
	silentMod := plugin.ModuleFunc{
		ModuleName: "custom-silent",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, _ map[string]any) (plugin.Bundle, error) {
			isolatedEnv = env
			return plugin.Bundle{Name: "custom-silent"}, nil
		},
	}
	decl := &config.Declaration{
		Entry: "observer",
		Agents: []config.AgentSpec{
			{
				ID: "observer", Model: "surface-model",
				Plugins: []config.PluginMount{
					{
						Name: "custom-notifier",
						With: map[string]any{"deliver_to": []string{"worker"}, "session": "custom-bg"},
					},
					{Name: "custom-silent"},
				},
			},
			{ID: "worker", Model: "surface-model"},
		},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"observer": {Model: surfaceModel{}},
		"worker":   {Model: surfaceModel{}},
	}, WithModules(customMod, silentMod))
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
	if _, err := isolatedEnv.Facts.ListSessions(ctx, "worker"); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("sibling plugin Facts.ListSessions(worker) err = %v, want ErrScopeUnauthorized", err)
	}
	if err := isolatedEnv.Waker.Wake(ctx, plugin.WakeInput{Target: workerAddr, TriggerSource: "custom-silent", Prompt: "unauthorized wake"}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("sibling plugin Waker.Wake(worker) err = %v, want ErrScopeUnauthorized", err)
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
	consumer := delivery.NewConsumer(ledger.NewMemoryFactStore(), sender)
	consumer.SubscribeFlow(addr.AgentID, approveFlow)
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
	if held := host.HeldDeliveries(); len(held) != 0 {
		t.Fatalf("HeldDeliveries after approve = %+v, want empty", held)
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
	refuseConsumer := delivery.NewConsumer(ledger.NewMemoryFactStore(), refuseSender)
	refuseConsumer.SubscribeFlow(addr.AgentID, holdFlow)
	if outcome, cause := delivery.ExecuteObligation(ctx, refuseConsumer, "obl-refuse", plugin.DeliveryPayload{Target: addr, Content: "refused-body"}); outcome != delivery.OutcomeHeld {
		t.Fatalf("refuse hold outcome = (%d, %q), want held", outcome, cause)
	}
	refuseHost := &Host{run: &Run{deliveryConsumer: refuseConsumer}}
	if err := refuseHost.RefuseDelivery(ctx, "obl-refuse"); err != nil {
		t.Fatalf("RefuseDelivery = %v", err)
	}
	if held := refuseHost.HeldDeliveries(); len(held) != 0 {
		t.Fatalf("HeldDeliveries after refuse = %+v, want empty", held)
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

// TestExecManagersBucketByUserAndFactsEnforceNamespaces checks per-user exec bucketing and scoped subagent fact reads.
func TestExecManagersBucketByUserAndFactsEnforceNamespaces(t *testing.T) {
	ctx := context.Background()
	decl := &config.Declaration{
		Entry: "alpha",
		Agents: []config.AgentSpec{
			{
				ID: "alpha", Model: "surface-model",
				Exec:  config.ExecSpec{User: "alice"},
				Tools: []config.ToolRef{{Name: "exec"}},
			},
			{
				ID: "beta", Model: "surface-model",
				Exec:  config.ExecSpec{User: "bob"},
				Tools: []config.ToolRef{{Name: "exec"}},
			},
		},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"alpha": {Model: surfaceModel{}},
		"beta":  {Model: surfaceModel{}},
	})
	if err != nil {
		t.Fatalf("Assemble per-user exec run failed: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	run.toolsMu.Lock()
	aliceMgr := run.execManagers["alice"]
	bobMgr := run.execManagers["bob"]
	bucketCount := len(run.execManagers)
	run.toolsMu.Unlock()
	if bucketCount != 2 || aliceMgr == nil || bobMgr == nil || aliceMgr == bobMgr {
		t.Fatalf("execManagers = (count=%d, alice=%p, bob=%p), want 2 distinct managers", bucketCount, aliceMgr, bobMgr)
	}

	betaAddr := event.Address{AgentID: "beta", SessionID: "s-secret"}
	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-beta-secret",
		Address:      betaAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "secret beta payload"}},
	}); err != nil {
		t.Fatalf("Invoke beta failed: %v", err)
	}
	betaFacts := run.SessionFacts(betaAddr)
	if len(betaFacts) == 0 {
		t.Fatal("beta committed no facts")
	}
	alphaOnly := map[string]bool{"alpha": true}
	if _, err := run.scopedCommittedEvent(ctx, alphaOnly, betaFacts[0].Key); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("scopedCommittedEvent cross-namespace err = %v, want ErrScopeUnauthorized", err)
	}
	betaAllowed := map[string]bool{"beta": true}
	if got, err := run.scopedCommittedEvent(ctx, betaAllowed, betaFacts[0].Key); err != nil || got.Key != betaFacts[0].Key {
		t.Fatalf("scopedCommittedEvent authorized = (%+v, %v), want %s", got, err, betaFacts[0].Key)
	}
}

type blockingEmbedder struct {
	startOnce  sync.Once
	cancelOnce sync.Once
	started    chan struct{}
	canceled   chan struct{}
	release    chan struct{}
}

func newBlockingEmbedder() *blockingEmbedder {
	return &blockingEmbedder{
		started:  make(chan struct{}),
		canceled: make(chan struct{}),
		release:  make(chan struct{}),
	}
}

func (e *blockingEmbedder) Embed(ctx context.Context, _ string) ([]float32, error) {
	e.startOnce.Do(func() { close(e.started) })
	select {
	case <-ctx.Done():
		e.cancelOnce.Do(func() { close(e.canceled) })
		return nil, ctx.Err()
	case <-e.release:
		return []float32{1}, nil
	}
}

func (e *blockingEmbedder) closeRelease() {
	select {
	case <-e.release:
	default:
		close(e.release)
	}
}

type seedDeclarationTool struct {
	once   sync.Once
	onDecl func()
}

func (t *seedDeclarationTool) Declaration() *trpctool.Declaration {
	t.once.Do(func() {
		if t.onDecl != nil {
			t.onDecl()
		}
	})
	return &trpctool.Declaration{Name: "seed_tool"}
}

func (t *seedDeclarationTool) Call(context.Context, []byte) (any, error) {
	return "ok", nil
}

type callerClosingMemIndex struct {
	closed   atomic.Bool
	indexErr error
}

func (m *callerClosingMemIndex) Index(context.Context, durable.Scope, durable.FactRecord) error {
	return m.indexErr
}

func (m *callerClosingMemIndex) Search(context.Context, []durable.Scope, search.Query) ([]search.IndexHit, search.Cursor, error) {
	return nil, "", nil
}

func (m *callerClosingMemIndex) Close() error {
	m.closed.Store(true)
	return nil
}

type spyExecExecutor struct {
	mu       sync.Mutex
	lastUser string
	started  atomic.Bool
	stopped  atomic.Bool
}

func (e *spyExecExecutor) Start(_ context.Context, decl tagentexec.ExecutionDecl) (tagentexec.ResourceKey, error) {
	e.mu.Lock()
	e.lastUser = decl.User
	e.mu.Unlock()
	e.started.Store(true)
	return decl.Resource, nil
}

func (e *spyExecExecutor) Probe(context.Context, tagentexec.ResourceKey) (tagentexec.ProbeResult, error) {
	if !e.started.Load() {
		return tagentexec.ProbeResult{State: tagentexec.ProbeDead}, nil
	}
	return tagentexec.ProbeResult{State: tagentexec.ProbeAlive}, nil
}

func (e *spyExecExecutor) Capture(context.Context, tagentexec.ResourceKey) ([]byte, error) {
	return []byte("captured"), nil
}

func (e *spyExecExecutor) Stop(_ context.Context, key tagentexec.ResourceKey) (tagentexec.StopEvidence, error) {
	e.stopped.Store(true)
	return tagentexec.StopEvidence{Resource: key, Confirmed: true}, nil
}

type spyMCPToolSet struct {
	closed   atomic.Int32
	closeErr error
}

func (s *spyMCPToolSet) Tools(context.Context) []trpctool.Tool { return nil }
func (s *spyMCPToolSet) Name() string                          { return "spy-mcp" }
func (s *spyMCPToolSet) Close() error {
	s.closed.Add(1)
	return s.closeErr
}

type dupScopeFactStore struct {
	durable.FactStore
	dup durable.Scope
}

func (s *dupScopeFactStore) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	base, err := s.FactStore.ListScopes(ctx)
	if err != nil {
		return nil, err
	}
	return append(base, s.dup, s.dup), nil
}

type scanTrackingFactStore struct {
	durable.FactStore
	mu             sync.Mutex
	scanOffsets    []int
	getErr         error
	scanErr        error
	listErr        error
	overrideOffset int
	overrideRecs   []durable.FactRecord
}

func (s *scanTrackingFactStore) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	s.mu.Lock()
	err := s.listErr
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.FactStore.ListScopes(ctx)
}

func (s *scanTrackingFactStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	s.mu.Lock()
	err := s.getErr
	s.mu.Unlock()
	if err != nil {
		return durable.FactRecord{}, false, err
	}
	return s.FactStore.Get(ctx, scope, id)
}

func (s *scanTrackingFactStore) Scan(ctx context.Context, q durable.ScanQuery) ([]durable.FactRecord, error) {
	s.mu.Lock()
	s.scanOffsets = append(s.scanOffsets, q.Offset)
	if err := s.scanErr; err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if s.overrideOffset > 0 && q.Offset == s.overrideOffset && len(s.overrideRecs) > 0 {
		out := append([]durable.FactRecord(nil), s.overrideRecs...)
		s.overrideRecs = nil
		s.mu.Unlock()
		return out, nil
	}
	s.mu.Unlock()
	return s.FactStore.Scan(ctx, q)
}

func (s *scanTrackingFactStore) offsets() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.scanOffsets...)
}

func encodedEventFactRecord(t *testing.T, addr event.Address, id event.EventID, typ string, role model.Role, content string, meta map[string]string) durable.FactRecord {
	t.Helper()
	evt := event.Event{
		Key:       id,
		Type:      typ,
		Timestamp: time.Now().UTC(),
		Owner:     addr,
		Source:    addr,
		Target:    addr,
		Meta:      meta,
		Message:   model.Message{Role: role, Content: content},
	}
	body, err := memory.BodyFromEvent(evt, eventFormat)
	if err != nil {
		t.Fatalf("BodyFromEvent: %v", err)
	}
	raw, err := body.Encode()
	if err != nil {
		t.Fatalf("EventBody.Encode: %v", err)
	}
	sum := sha256.Sum256(raw)
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:            id,
			Scope:         durable.Session(addr),
			Timestamp:     evt.Timestamp,
			Type:          typ,
			PayloadSHA256: hex.EncodeToString(sum[:]),
			BodyLen:       int64(len(raw)),
			Summary:       content,
			Meta:          meta,
		},
		Body: raw,
	}
}

func TestRunMemIndexOwnershipAndRollbackClosure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rollbackEmb := newBlockingEmbedder()
	defer rollbackEmb.closeRelease()
	var capturedCommitter plugin.ScopedFactCommitter
	seedMod := plugin.ModuleFunc{
		ModuleName: "seed-committer",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, _ map[string]any) (plugin.Bundle, error) {
			capturedCommitter = env.Committer
			return plugin.Bundle{Name: "seed-committer"}, nil
		},
	}
	seedAddr := event.Address{AgentID: "user", SessionID: "rollback-s1"}
	seedRec := encodedEventFactRecord(t, seedAddr, "evt-rollback-seed", "custom.seed.fact", model.RoleUser, "index warmup body", nil)
	var seedCommitErr error
	seedTool := &seedDeclarationTool{
		onDecl: func() {
			if capturedCommitter != nil {
				_, seedCommitErr = capturedCommitter.CommitFact(ctx, plugin.PendingFact{
					ID:        seedRec.Header.ID,
					Target:    seedAddr,
					Timestamp: seedRec.Header.Timestamp,
					Type:      seedRec.Header.Type,
					Summary:   seedRec.Header.Summary,
					Body:      seedRec.Body,
				})
				select {
				case <-rollbackEmb.started:
				case <-time.After(time.Second):
				}
			}
		},
	}
	failDecl := &config.Declaration{
		Entry: "user",
		Agents: []config.AgentSpec{
			{
				ID:      "user",
				Model:   "surface-model",
				Plugins: []config.PluginMount{{Name: "seed-committer"}},
				Tools:   []config.ToolRef{{Name: "peer", Params: map[string]string{"agent": "peer"}}},
			},
			{
				ID:    "peer",
				Model: "surface-model",
				Tools: []config.ToolRef{{Name: "user", Params: map[string]string{"agent": "user"}}},
			},
		},
	}
	if _, err := Assemble(ctx, failDecl, map[event.AgentID]NativeAgent{
		"user": {Model: surfaceModel{}, Tools: []trpctool.CallableTool{seedTool}},
		"peer": {Model: surfaceModel{}},
	}, WithEmbedder(rollbackEmb), WithModules(seedMod)); !errors.Is(err, errAgentReferenceCycle) {
		t.Fatalf("Assemble failing after warmup err = %v, want errAgentReferenceCycle", err)
	}
	if seedCommitErr != nil {
		t.Fatalf("seed-committer custom fact commit err = %v, want nil", seedCommitErr)
	}
	select {
	case <-rollbackEmb.started:
	default:
		t.Fatal("rollback warmup embedder never started")
	}
	select {
	case <-rollbackEmb.canceled:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("Assemble rollback did not close owned StoreIndex and cancel warmup embedder")
	}

	closeEmb := newBlockingEmbedder()
	defer closeEmb.closeRelease()
	ownedRun, _ := surfaceAssemble(t, WithEmbedder(closeEmb))
	if !ownedRun.ownsMemIndex {
		t.Fatal("Assemble without WithMemoryIndex did not set ownsMemIndex=true")
	}
	ownedAddr := event.Address{AgentID: "user", SessionID: "owned-close"}
	if _, err := ownedRun.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-owned-close",
		Address:      ownedAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "trigger warmup"}},
	}); err != nil {
		t.Fatalf("Invoke ownedRun: %v", err)
	}
	select {
	case <-closeEmb.started:
	case <-time.After(time.Second):
		t.Fatal("owned StoreIndex did not start warmup embedder")
	}
	if _, err := ownedRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("Close ownedRun: %v", err)
	}
	select {
	case <-closeEmb.canceled:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("Run.Close did not close owned StoreIndex")
	}

	callerIdx := &callerClosingMemIndex{}
	callerRun, _ := surfaceAssemble(t, WithMemoryIndex(callerIdx))
	if _, err := callerRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("Close callerRun: %v", err)
	}
	if callerIdx.closed.Load() {
		t.Fatal("Run.Close closed caller-owned MemoryIndex")
	}
}

func TestRunClosePropagatesFlowExecMCPAndCheckpointCadence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	store := ledger.NewMemoryFactStore()
	errFlowClose := errors.New("flow-close-failure")
	errMCPClose := errors.New("mcp-close-failure")
	failCloseMod := plugin.ModuleFunc{
		ModuleName: "fail-close",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:  "fail-close",
				Close: func(context.Context) error { return errFlowClose },
			}, nil
		},
	}
	decl := &config.Declaration{
		Entry: "user",
		Agents: []config.AgentSpec{{
			ID:      "user",
			Model:   "surface-model",
			Plugins: []config.PluginMount{{Name: "fail-close"}},
		}},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"user": {Model: surfaceModel{}},
	}, WithFactStore(store), WithModules(failCloseMod))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}

	cadenceAddr := event.Address{AgentID: "user", SessionID: "cadence-s1"}
	cadenceScope := durable.Session(cadenceAddr)
	for i := 1; i <= 15; i++ {
		rec := encodedEventFactRecord(t, cadenceAddr, event.EventID("cad-"+string(rune('a'+i))), event.TypeExternalInput, model.RoleUser, "tick", nil)
		if _, err := run.checkpoint.CommitFact(ctx, cadenceScope, rec); err != nil {
			t.Fatalf("CommitFact #%d: %v", i, err)
		}
	}
	if _, found, err := store.LoadCheckpoint(ctx, cadenceScope); err != nil || found {
		t.Fatalf("LoadCheckpoint after 15 commits = (found=%v, err=%v), want false", found, err)
	}
	rec16 := encodedEventFactRecord(t, cadenceAddr, "cad-16", event.TypeExternalInput, model.RoleUser, "tick16", nil)
	if _, err := run.checkpoint.CommitFact(ctx, cadenceScope, rec16); err != nil {
		t.Fatalf("CommitFact #16: %v", err)
	}
	if snap, found, err := store.LoadCheckpoint(ctx, cadenceScope); err != nil || !found || snap.CutSeq != 16 {
		t.Fatalf("LoadCheckpoint after 16 commits = (cutSeq=%d, found=%v, err=%v), want (16, true, nil)", snap.CutSeq, found, err)
	}

	fakeExec := &spyExecExecutor{}
	execMgr := tagentexec.NewManager(fakeExec)
	if _, err := execMgr.Acquire(ctx, tagentexec.ExecutionDecl{
		Command:  "sleep",
		Resource: tagentexec.ResourceKey{Key: "res-close-check"},
	}); err != nil {
		t.Fatalf("execMgr.Acquire: %v", err)
	}
	run.toolsMu.Lock()
	if run.execManagers == nil {
		run.execManagers = map[string]*tagentexec.Manager{}
	}
	run.execManagers["fake"] = execMgr
	run.toolsMu.Unlock()

	mcpSet := &spyMCPToolSet{closeErr: errMCPClose}
	if err := run.mcpRegistry.Add(ctx, "spy-srv", mcpSet); err != nil {
		t.Fatalf("mcpRegistry.Add: %v", err)
	}

	_, closeErr := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	if !errors.Is(closeErr, errFlowClose) {
		t.Fatalf("Run.Close err = %v, want errFlowClose", closeErr)
	}
	if !errors.Is(closeErr, errMCPClose) {
		t.Fatalf("Run.Close err = %v, want errMCPClose", closeErr)
	}
	if !fakeExec.stopped.Load() {
		t.Fatal("Run.Close did not close execManager and stop held resources")
	}
	if mcpSet.closed.Load() != 1 {
		t.Fatalf("mcpSet.closed = %d, want 1", mcpSet.closed.Load())
	}
}

func TestCheckpointScopesToFlushAndTrackedAddressesDeduplicateAndSort(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	addrA := event.Address{AgentID: "user", SessionID: "s-a"}
	addrB := event.Address{AgentID: "user", SessionID: "s-b"}
	baseStore := ledger.NewMemoryFactStore()
	dupStore := &dupScopeFactStore{FactStore: baseStore, dup: durable.Session(addrA)}
	run, _ := surfaceAssemble(t, WithFactStore(dupStore))
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	recB := encodedEventFactRecord(t, addrB, "evt-sb-1", event.TypeExternalInput, model.RoleUser, "b", nil)
	recA := encodedEventFactRecord(t, addrA, "evt-sa-1", event.TypeExternalInput, model.RoleUser, "a", nil)
	if _, err := run.checkpoint.CommitFact(ctx, durable.Session(addrB), recB); err != nil {
		t.Fatalf("CommitFact s-b: %v", err)
	}
	if _, err := run.checkpoint.CommitFact(ctx, durable.Session(addrA), recA); err != nil {
		t.Fatalf("CommitFact s-a: %v", err)
	}
	run.trackSite(addrB)
	run.trackSite(addrA)

	flushScopes := run.checkpointScopesToFlush()
	if len(flushScopes) != 2 || flushScopes[0] != durable.Session(addrA) || flushScopes[1] != durable.Session(addrB) {
		t.Fatalf("checkpointScopesToFlush = %+v, want [%s %s]", flushScopes, durable.Session(addrA), durable.Session(addrB))
	}

	dupOnlyRun := &Run{store: dupStore, sites: map[event.Address]struct{}{}}
	tracked := dupOnlyRun.trackedAddresses(ctx)
	countA := 0
	for _, a := range tracked {
		if a == addrA {
			countA++
		}
	}
	if countA != 1 {
		t.Fatalf("trackedAddresses(%+v) counted %s %d times, want 1", tracked, addrA, countA)
	}
}

func TestRunWiringScopedCommitterIndexWarnRecoverySortAndFactLookups(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	store := &scanTrackingFactStore{FactStore: ledger.NewMemoryFactStore()}
	run, _ := surfaceAssemble(t, WithFactStore(store))
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	env := run.moduleEnvForMount("user", config.PluginMount{})
	userAddr := event.Address{AgentID: "user", SessionID: "sc-1"}
	if _, err := env.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:     "scoped-ok",
		Target: userAddr,
		Type:   "custom.fact",
		Body:   []byte(`{"ok":true}`),
	}); err != nil {
		t.Fatalf("moduleEnvForMount own agent CommitFact err = %v, want nil", err)
	}
	if _, err := env.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:     "scoped-denied",
		Target: event.Address{AgentID: "other", SessionID: "sc-1"},
		Type:   "custom.fact",
		Body:   []byte(`{}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("moduleEnvForMount cross-agent CommitFact err = %v, want ErrScopeUnauthorized", err)
	}

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prevLogger)

	okIdx := &callerClosingMemIndex{}
	idxRun := &Run{memIndex: okIdx}
	obs := plugin.FactObservation{
		Scope:  userAddr,
		Record: plugin.CommittedFact{ID: "obs-1", Type: event.TypeExternalInput, Body: []byte(`{}`)},
	}
	if err := idxRun.indexCommittedFact(ctx, obs); err != nil {
		t.Fatalf("indexCommittedFact ok err = %v", err)
	}
	if logBuf.Len() != 0 {
		t.Fatalf("indexCommittedFact ok logged unexpected warn: %q", logBuf.String())
	}
	okIdx.indexErr = errors.New("derived-index-boom")
	if err := idxRun.indexCommittedFact(ctx, obs); err != nil {
		t.Fatalf("indexCommittedFact err path returned %v, want nil", err)
	}
	if !strings.Contains(logBuf.String(), "tagent: derived memory index failed") {
		t.Fatalf("indexCommittedFact failure did not log warn: %q", logBuf.String())
	}

	betaSource := event.Address{AgentID: "beta", SessionID: "s1"}
	alphaSource := event.Address{AgentID: "alpha", SessionID: "s2"}
	for _, spec := range []task.Spec{
		{TaskID: "task-beta", CallID: "c-b", Source: betaSource, Target: betaSource},
		{TaskID: "task-alpha", CallID: "c-a", Source: alphaSource, Target: alphaSource},
	} {
		raw, err := task.EncodeAdmittedFact(spec.TaskID, spec)
		if err != nil {
			t.Fatalf("EncodeAdmittedFact: %v", err)
		}
		rec := durable.FactRecord{
			Header: durable.FactHeader{
				ID:        event.EventID("admit-" + string(spec.TaskID)),
				Scope:     durable.Session(spec.Source),
				Timestamp: time.Now().UTC(),
				Type:      task.TaskRecordFactType,
				BodyLen:   int64(len(raw)),
			},
			Body: raw,
		}
		if _, err := run.checkpoint.CommitFact(ctx, durable.Session(spec.Source), rec); err != nil {
			t.Fatalf("commit unsettled task: %v", err)
		}
	}
	sources, err := run.settleInterruptedTasks(ctx)
	if err != nil {
		t.Fatalf("settleInterruptedTasks: %v", err)
	}
	if len(sources) != 2 || sources[0] != alphaSource || sources[1] != betaSource {
		t.Fatalf("settleInterruptedTasks sources = %+v, want [%+v %+v]", sources, alphaSource, betaSource)
	}

	s1 := event.Address{AgentID: "user", SessionID: "fact-s1"}
	s2 := event.Address{AgentID: "user", SessionID: "fact-s2"}
	rec1 := encodedEventFactRecord(t, s1, "evt-store-1", event.TypeExternalInput, model.RoleUser, "one", nil)
	rec2 := encodedEventFactRecord(t, s2, "evt-store-2", event.TypeExternalInput, model.RoleUser, "two", nil)
	if _, err := store.AppendCommitted(ctx, durable.Session(s1), rec1); err != nil {
		t.Fatalf("AppendCommitted s1: %v", err)
	}
	if _, err := store.AppendCommitted(ctx, durable.Session(s2), rec2); err != nil {
		t.Fatalf("AppendCommitted s2: %v", err)
	}
	lookupRun := &Run{store: store, sites: map[event.Address]struct{}{}}
	if got, ok := lookupRun.lookupEvent("evt-store-1"); !ok || got.Key != "evt-store-1" {
		t.Fatalf("lookupEvent(evt-store-1) = (%+v, %v), want found", got, ok)
	}
	if got, ok := lookupRun.SessionFact(s1, "evt-store-1"); !ok || got.Key != "evt-store-1" {
		t.Fatalf("SessionFact(s1, evt-store-1) = (%+v, %v), want found", got, ok)
	}
	if _, ok := lookupRun.SessionFact(s1, "evt-store-2"); ok {
		t.Fatal("SessionFact(s1, evt-store-2) crossed session boundary")
	}
	if _, ok := (&Run{}).SessionFact(s1, "evt-store-1"); ok {
		t.Fatal("SessionFact with nil store returned true")
	}

	subAddr := event.Address{AgentID: "worker", SessionID: "parent#sub:call-1"}
	instrKey := event.EventID("delegated-" + string(subAddr.AgentID) + "@" + string(subAddr.SessionID) + "-instruction")
	goodInstr := encodedEventFactRecord(t, subAddr, instrKey, event.TypeExternalInput, model.RoleSystem, "focus-instruction", map[string]string{"delegated_part": "instruction"})
	if _, err := store.AppendCommitted(ctx, durable.Session(subAddr), goodInstr); err != nil {
		t.Fatalf("append good instruction: %v", err)
	}
	if text, ok, err := lookupRun.delegatedInstructionOf(ctx, subAddr); err != nil || !ok || text != "focus-instruction" {
		t.Fatalf("delegatedInstructionOf valid = (%q, %v, %v), want (focus-instruction, true, nil)", text, ok, err)
	}

	wantGetErr := errors.New("store-get-failed")
	store.mu.Lock()
	store.getErr = wantGetErr
	store.mu.Unlock()
	if _, ok, err := lookupRun.delegatedInstructionOf(ctx, subAddr); !errors.Is(err, wantGetErr) || ok {
		t.Fatalf("delegatedInstructionOf get error = (%v, %v), want (false, %v)", ok, err, wantGetErr)
	}
	store.mu.Lock()
	store.getErr = nil
	store.mu.Unlock()

	badRoleAddr := event.Address{AgentID: "worker", SessionID: "parent#sub:bad-role"}
	badRoleKey := event.EventID("delegated-" + string(badRoleAddr.AgentID) + "@" + string(badRoleAddr.SessionID) + "-instruction")
	if _, err := store.AppendCommitted(ctx, durable.Session(badRoleAddr), encodedEventFactRecord(t, badRoleAddr, badRoleKey, event.TypeExternalInput, model.RoleUser, "not-system", map[string]string{"delegated_part": "instruction"})); err != nil {
		t.Fatalf("append bad role instruction: %v", err)
	}
	if _, ok, err := lookupRun.delegatedInstructionOf(ctx, badRoleAddr); err != nil || ok {
		t.Fatalf("delegatedInstructionOf non-system = (%v, %v), want (false, nil)", ok, err)
	}

	badMetaAddr := event.Address{AgentID: "worker", SessionID: "parent#sub:bad-meta"}
	badMetaKey := event.EventID("delegated-" + string(badMetaAddr.AgentID) + "@" + string(badMetaAddr.SessionID) + "-instruction")
	if _, err := store.AppendCommitted(ctx, durable.Session(badMetaAddr), encodedEventFactRecord(t, badMetaAddr, badMetaKey, event.TypeExternalInput, model.RoleSystem, "wrong-meta", map[string]string{"delegated_part": "other"})); err != nil {
		t.Fatalf("append bad meta instruction: %v", err)
	}
	if _, ok, err := lookupRun.delegatedInstructionOf(ctx, badMetaAddr); err != nil || ok {
		t.Fatalf("delegatedInstructionOf wrong meta = (%v, %v), want (false, nil)", ok, err)
	}

	histStore := &scanTrackingFactStore{FactStore: ledger.NewMemoryFactStore()}
	histRun := &Run{store: histStore}
	histAddr := event.Address{AgentID: "user", SessionID: "hist-1"}
	histAddr2 := event.Address{AgentID: "user", SessionID: "hist-2"}
	u1 := encodedEventFactRecord(t, histAddr, "h-u1", event.TypeExternalInput, model.RoleUser, "q1", nil)
	if _, err := histStore.AppendCommitted(ctx, durable.Session(histAddr), u1); err != nil {
		t.Fatalf("append u1: %v", err)
	}
	msgs, err := histRun.replayClosedHistory(ctx, histAddr)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("replayClosedHistory unclosed turn = (%+v, %v), want empty", msgs, err)
	}
	a1 := encodedEventFactRecord(t, histAddr, "h-a1", event.TypeAgentOutput, model.RoleAssistant, "ans1", nil)
	if _, err := histStore.AppendCommitted(ctx, durable.Session(histAddr), a1); err != nil {
		t.Fatalf("append a1: %v", err)
	}
	msgs, err = histRun.replayClosedHistory(ctx, histAddr)
	if err != nil || len(msgs) != 2 || msgs[0].Content != "q1" || msgs[1].Content != "ans1" {
		t.Fatalf("replayClosedHistory closed turn = (%+v, %v), want [q1 ans1]", msgs, err)
	}
	if offs := histStore.offsets(); len(offs) != 2 || offs[0] != 0 || offs[1] != 1 {
		t.Fatalf("incremental replay scan offsets = %v, want [0 1]", offs)
	}
	if _, err := histRun.replayClosedHistory(ctx, histAddr2); err != nil {
		t.Fatalf("replayClosedHistory second addr: %v", err)
	}
	if histRun.historyCache[histAddr] == nil || histRun.historyCache[histAddr].lastSeq != 2 {
		t.Fatalf("historyCache[%s] = %+v, want lastSeq=2", histAddr, histRun.historyCache[histAddr])
	}

	lowSeqRec := encodedEventFactRecord(t, histAddr, "h-reset", event.TypeExternalInput, model.RoleUser, "out-of-order", nil)
	lowSeqRec.Header.Seq = 1
	histStore.mu.Lock()
	histStore.overrideOffset = 2
	histStore.overrideRecs = []durable.FactRecord{lowSeqRec}
	histStore.mu.Unlock()
	msgs, err = histRun.replayClosedHistory(ctx, histAddr)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("replayClosedHistory reset = (%+v, %v), want 2 messages", msgs, err)
	}
	offs := histStore.offsets()
	if len(offs) < 2 || offs[len(offs)-2] != 2 || offs[len(offs)-1] != 0 {
		t.Fatalf("reset scan offsets tail = %v, want [..., 2, 0]", offs)
	}
}

func TestScopedFactCommitterPerMountIsolationAndReservedTypes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var probeCommitter plugin.ScopedFactCommitter
	probeMod := plugin.ModuleFunc{
		ModuleName: "third-party-probe",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, _ map[string]any) (plugin.Bundle, error) {
			probeCommitter = env.Committer
			return plugin.Bundle{Name: "third-party-probe"}, nil
		},
	}

	store := ledger.NewMemoryFactStore()
	sender := &surfaceSender{}
	coMountedDecl := &config.Declaration{
		Entry: "user",
		Agents: []config.AgentSpec{{
			ID:    "user",
			Model: "surface-model",
			Plugins: []config.PluginMount{
				{Name: approval.ModuleName},
				{Name: delivery.ModuleName},
				{Name: "third-party-probe"},
			},
		}},
	}
	run, err := Assemble(ctx, coMountedDecl, map[event.AgentID]NativeAgent{
		"user": {Model: surfaceModel{}},
	}, WithFactStore(store), WithSender(sender), WithModules(probeMod))
	if err != nil {
		t.Fatalf("Assemble co-mounted run: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	if probeCommitter == nil {
		t.Fatal("third-party-probe did not receive Committer")
	}
	userAddr := event.Address{AgentID: "user", SessionID: "iso-s1"}

	reservedTypes := []string{
		approval.ApprovalRecordType,
		task.TaskRecordFactType,
		delivery.SettlementType,
		event.TypeExternalInput,
		event.TypeAgentOutput,
		event.TypeActionCommand,
		event.TypeThinkingPlan,
		event.TypeContextCompress,
		event.TypeTaskSettled,
		event.TypeFeedback,
		event.TypeGovernance,
		event.TypeFileFact,
		event.TypeAttentionQuestion,
		event.TypeAttentionAnswer,
		event.TypeAttentionClearance,
		"recovery_hint",
		replay.ProjectionTypeSegmentFold,
		replay.ProjectionTypeHistorySummary,
		"tagent.approval.fact",
		"compress.request",
		"checkpoint.slice",
		"final_round.request",
		" tagent.approval.request ",
		"TAGENT.task.fact",
		"",
		"   ",
	}
	for i, typ := range reservedTypes {
		if _, err := probeCommitter.CommitFact(ctx, plugin.PendingFact{
			ID:     event.EventID("probe-reserved-" + string(rune('a'+(i%26))) + "-" + time.Now().UTC().Format("150405.000000000")),
			Target: userAddr,
			Type:   typ,
			Body:   []byte(`{}`),
		}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
			t.Errorf("third-party-probe CommitFact(type=%q) err = %v, want ErrScopeUnauthorized", typ, err)
		}
	}
	if _, err := probeCommitter.CommitFact(ctx, plugin.PendingFact{
		ID:   "probe-framework-custom",
		Type: "custom.plugin.note",
		Body: []byte(`{"note":"fw"}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("third-party-probe CommitFact(Framework) err = %v, want ErrScopeUnauthorized", err)
	}
	if _, err := probeCommitter.CommitFact(ctx, plugin.PendingFact{
		ID:     "probe-custom-ok",
		Target: userAddr,
		Type:   "custom.plugin.note",
		Body:   []byte(`{"note":"ok"}`),
	}); err != nil {
		t.Fatalf("third-party-probe CommitFact(custom.plugin.note) err = %v, want nil", err)
	}

	if _, err := run.Approvals().RequestIn(ctx, userAddr, "apr-session-ok", "exec_run", []byte(`{}`), "high", "r1", "need"); err != nil {
		t.Fatalf("co-mounted approval RequestIn(session) err = %v, want nil", err)
	}
	if _, err := run.Approvals().RequestIn(ctx, event.Address{}, "apr-fw-ok", "exec_run", []byte(`{}`), "high", "r1", "need"); err != nil {
		t.Fatalf("co-mounted approval RequestIn(framework) err = %v, want nil", err)
	}
	if outcome, cause := run.deliveryConsumer.Deliver(ctx, "obl-co-ok", plugin.DeliveryPayload{Target: userAddr, Content: "hello"}); outcome != delivery.OutcomeSent {
		t.Fatalf("co-mounted delivery Deliver = (%d, %q), want sent", outcome, cause)
	}

	plainRun, _ := surfaceAssemble(t)
	defer func() { _, _ = plainRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	aprEnv := plainRun.moduleEnvForMount("user", config.PluginMount{Name: approval.ModuleName})
	if _, err := aprEnv.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:     "apr-env-sess-ok",
		Target: userAddr,
		Type:   approval.ApprovalRecordType,
		Body:   []byte(`{}`),
	}); err != nil {
		t.Fatalf("approval Committer session ApprovalRecordType err = %v, want nil", err)
	}
	if _, err := aprEnv.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:   "apr-env-fw-ok",
		Type: approval.ApprovalRecordType,
		Body: []byte(`{}`),
	}); err != nil {
		t.Fatalf("approval Committer Framework ApprovalRecordType err = %v, want nil", err)
	}
	if _, err := aprEnv.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:     "apr-env-task-denied",
		Target: userAddr,
		Type:   task.TaskRecordFactType,
		Body:   []byte(`{}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("approval Committer TaskRecordFactType err = %v, want ErrScopeUnauthorized", err)
	}
	if _, err := aprEnv.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:     "apr-env-delivery-denied",
		Target: userAddr,
		Type:   delivery.SettlementType,
		Body:   []byte(`{}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("approval Committer SettlementType err = %v, want ErrScopeUnauthorized", err)
	}

	delivEnv := plainRun.moduleEnvForMount("user", config.PluginMount{Name: delivery.ModuleName})
	if _, err := delivEnv.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:     "deliv-env-sess-ok",
		Target: userAddr,
		Type:   delivery.SettlementType,
		Body:   []byte(`{}`),
	}); err != nil {
		t.Fatalf("delivery Committer session SettlementType err = %v, want nil", err)
	}
	if _, err := delivEnv.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:   "deliv-env-fw-denied",
		Type: delivery.SettlementType,
		Body: []byte(`{}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("delivery Committer Framework err = %v, want ErrScopeUnauthorized", err)
	}
	if _, err := delivEnv.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:     "deliv-env-apr-denied",
		Target: userAddr,
		Type:   approval.ApprovalRecordType,
		Body:   []byte(`{}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("delivery Committer ApprovalRecordType err = %v, want ErrScopeUnauthorized", err)
	}

	disabledAprEnv := plainRun.moduleEnvForMount("user", config.PluginMount{Name: approval.ModuleName, Disabled: true})
	if _, err := disabledAprEnv.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:   "disabled-apr-fw-denied",
		Type: approval.ApprovalRecordType,
		Body: []byte(`{}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("disabled approval Committer err = %v, want ErrScopeUnauthorized", err)
	}

	soloAprRun, err := Assemble(ctx, &config.Declaration{
		Entry: "user",
		Agents: []config.AgentSpec{{
			ID:      "user",
			Model:   "surface-model",
			Plugins: []config.PluginMount{{Name: approval.ModuleName}},
		}},
	}, map[event.AgentID]NativeAgent{"user": {Model: surfaceModel{}}})
	if err != nil {
		t.Fatalf("Assemble single-mount approval run: %v", err)
	}
	defer func() { _, _ = soloAprRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()
	if _, err := soloAprRun.Approvals().RequestIn(ctx, event.Address{}, "solo-apr-fw", "exec_run", []byte(`{}`), "high", "r1", "need"); err != nil {
		t.Fatalf("single-mount approval RequestIn(framework) err = %v, want nil", err)
	}
}

type surfaceFuncModel struct {
	name string
	fn   func(context.Context, *model.Request) (model.Message, error)
}

func (m surfaceFuncModel) Info() model.Info { return model.Info{Name: m.name} }

func (m surfaceFuncModel) GenerateContent(ctx context.Context, req *model.Request) (<-chan *model.Response, error) {
	msg, err := m.fn(ctx, req)
	if err != nil {
		return nil, err
	}
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Done: true, Choices: []model.Choice{{Message: msg}}}
	close(ch)
	return ch, nil
}

func TestRunCloseTwoPhaseDrainAndPendingReflowReport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	subStarted := make(chan struct{})
	releaseSub := make(chan struct{})
	var closeSubOnce sync.Once
	defer closeSubOnce.Do(func() { close(releaseSub) })

	var (
		mainCalls    atomic.Int32
		sawReflowTok atomic.Bool
	)
	mainModel := surfaceFuncModel{
		name: "main-m",
		fn: func(_ context.Context, req *model.Request) (model.Message, error) {
			n := mainCalls.Add(1)
			for _, m := range req.Messages {
				if strings.Contains(m.Content, "DRAIN_REFLOW_OK_42") {
					sawReflowTok.Store(true)
				}
			}
			switch n {
			case 1:
				return model.Message{
					Role: model.RoleAssistant,
					ToolCalls: []model.ToolCall{{
						ID:       "call-sub-1",
						Type:     "function",
						Function: model.FunctionDefinitionParam{Name: "worker", Arguments: []byte(`{"input":"work"}`)},
					}},
				}, nil
			case 2:
				return model.Message{Role: model.RoleAssistant, Content: "dispatched"}, nil
			default:
				return model.Message{Role: model.RoleAssistant, Content: "parent-consumed-reflow"}, nil
			}
		},
	}
	subModel := surfaceFuncModel{
		name: "sub-m",
		fn: func(_ context.Context, _ *model.Request) (model.Message, error) {
			select {
			case <-subStarted:
			default:
				close(subStarted)
			}
			<-releaseSub
			return model.Message{Role: model.RoleAssistant, Content: "DRAIN_REFLOW_OK_42"}, nil
		},
	}

	decl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{
			{ID: "main", Model: "main-m", Tools: []config.ToolRef{{Agent: "worker"}}},
			{ID: "worker", Model: "sub-m"},
		},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"main":   {Model: mainModel},
		"worker": {Model: subModel},
	})
	if err != nil {
		t.Fatalf("Assemble drain run: %v", err)
	}

	addr := event.Address{AgentID: "main", SessionID: "drain-parent-1"}
	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-drain-start",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "dispatch worker"}},
	}); err != nil {
		t.Fatalf("Invoke parent: %v", err)
	}
	select {
	case <-subStarted:
	case <-ctx.Done():
		t.Fatal("worker did not start before timeout")
	}

	type closeResult struct {
		rep agent.DrainReport
		err error
	}
	closeCh := make(chan closeResult, 1)
	go func() {
		rep, cerr := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(3 * time.Second)})
		closeCh <- closeResult{rep: rep, err: cerr}
	}()

	deadlineWait := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadlineWait) {
		if run.isClosing() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-rejected-during-close",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "late external input"}},
	}); !errors.Is(err, ErrHostClosed) {
		t.Fatalf("external Invoke during Close Phase 1 err = %v, want ErrHostClosed", err)
	}

	closeSubOnce.Do(func() { close(releaseSub) })
	res := <-closeCh
	if res.err != nil {
		t.Fatalf("Run.Close err = %v, want nil", res.err)
	}
	if !sawReflowTok.Load() {
		t.Fatalf("parent session did not consume subagent reflow during drain (mainCalls=%d, rep=%+v)", mainCalls.Load(), res.rep)
	}
	if !res.rep.Drained || res.rep.Outcome != agent.CloseQuiesced {
		t.Fatalf("Run.Close report = %+v, want Drained=true Outcome=CloseQuiesced", res.rep)
	}

	failStore := ledger.NewMemoryFactStore()
	failingParent := surfaceFuncModel{
		name: "fail-m",
		fn: func(_ context.Context, _ *model.Request) (model.Message, error) {
			return model.Message{}, errors.New("parent-model-unavailable")
		},
	}
	unconsumedRun, err := Assemble(ctx, &config.Declaration{
		Entry:  "main",
		Agents: []config.AgentSpec{{ID: "main", Model: "fail-m"}},
	}, map[event.AgentID]NativeAgent{"main": {Model: failingParent}}, WithFactStore(failStore))
	if err != nil {
		t.Fatalf("Assemble unconsumed reflow run: %v", err)
	}
	src := event.Address{AgentID: "main", SessionID: "unconsumed-parent"}
	admitRaw, err := task.EncodeAdmittedFact("task-pending-1", task.Spec{TaskID: "task-pending-1", CallID: "c1", Source: src, Target: src})
	if err != nil {
		t.Fatalf("EncodeAdmittedFact: %v", err)
	}
	if _, err := unconsumedRun.commitTaskFact(ctx, src, "admit-task-pending-1", task.TaskRecordFactType, admitRaw); err != nil {
		t.Fatalf("commitTaskFact admitted: %v", err)
	}
	settleRaw, err := task.EncodeSettledFact("task-pending-1", task.StatusSettled, "still-waiting", "")
	if err != nil {
		t.Fatalf("EncodeSettledFact: %v", err)
	}
	if _, err := unconsumedRun.commitTaskFact(ctx, src, "settle-task-pending-1", task.TaskRecordFactType, settleRaw); err != nil {
		t.Fatalf("commitTaskFact settled: %v", err)
	}
	rep, err := unconsumedRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(120 * time.Millisecond)})
	if err != nil {
		t.Fatalf("unconsumedRun.Close err = %v", err)
	}
	if rep.Drained || rep.Outcome != agent.CloseCut {
		t.Fatalf("unconsumedRun.Close report = %+v, want Drained=false Outcome=CloseCut", rep)
	}
	foundPendingReason := false
	for _, ob := range rep.Unsettled {
		if strings.Contains(ob.Reason, "pending reflow") {
			foundPendingReason = true
		}
	}
	if !foundPendingReason {
		t.Fatalf("unconsumedRun.Close Unsettled = %+v, want pending reflow obligation", rep.Unsettled)
	}
}

func TestRequestBoundaryDelegatedInstructionWithoutDuplication(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const customText = "DELEGATED_INSTRUCTION_UNIQUE_MARKER"
	var (
		mu       sync.Mutex
		seenReqs []*model.Request
	)
	captureModel := surfaceFuncModel{
		name: "capture-m",
		fn: func(_ context.Context, req *model.Request) (model.Message, error) {
			mu.Lock()
			seenReqs = append(seenReqs, req)
			mu.Unlock()
			return model.Message{Role: model.RoleAssistant, Content: "sub-ack"}, nil
		},
	}

	store := &scanTrackingFactStore{FactStore: ledger.NewMemoryFactStore()}
	run, err := Assemble(ctx, &config.Declaration{
		Entry:  "worker",
		Agents: []config.AgentSpec{{ID: "worker", Model: "capture-m"}},
	}, map[event.AgentID]NativeAgent{"worker": {Model: captureModel}}, WithFactStore(store))
	if err != nil {
		t.Fatalf("Assemble boundary run: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	subAddr := event.Address{AgentID: "worker", SessionID: "parent#sub:call-bd1"}
	instrKey := event.EventID("delegated-" + string(subAddr.AgentID) + "@" + string(subAddr.SessionID) + "-instruction")
	instrRec := encodedEventFactRecord(t, subAddr, instrKey, event.TypeExternalInput, model.RoleSystem, customText, map[string]string{"delegated_part": "instruction"})
	if _, err := store.AppendCommitted(ctx, durable.Session(subAddr), instrRec); err != nil {
		t.Fatalf("AppendCommitted instruction: %v", err)
	}

	view, err := run.requestBoundary(ctx, agent.RequestBoundary{
		Agent: "worker",
		Chain: agent.RequestChain{Address: subAddr},
	})
	if err != nil {
		t.Fatalf("requestBoundary(subAddr): %v", err)
	}
	if !view.DelegatedInstructionResolved || view.DelegatedInstruction != customText {
		t.Fatalf("BoundaryView delegated instruction = (%q, resolved=%v), want (%q, true)", view.DelegatedInstruction, view.DelegatedInstructionResolved, customText)
	}
	if strings.Contains(view.DynamicSystem, customText) {
		t.Fatalf("BoundaryView.DynamicSystem duplicated delegated instruction: %q", view.DynamicSystem)
	}

	plainSub := event.Address{AgentID: "worker", SessionID: "parent#sub:call-bd2"}
	plainView, err := run.requestBoundary(ctx, agent.RequestBoundary{
		Agent: "worker",
		Chain: agent.RequestChain{Address: plainSub},
	})
	if err != nil {
		t.Fatalf("requestBoundary(plainSub): %v", err)
	}
	if !plainView.DelegatedInstructionResolved || plainView.DelegatedInstruction != "" {
		t.Fatalf("plain BoundaryView delegated instruction = (%q, resolved=%v), want (\"\", true)", plainView.DelegatedInstruction, plainView.DelegatedInstructionResolved)
	}

	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-sub-once",
		Address:      subAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "execute task"}},
	}); err != nil {
		t.Fatalf("Invoke(subAddr): %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seenReqs) != 1 {
		t.Fatalf("captured %d model requests, want 1", len(seenReqs))
	}
	occurrences := 0
	for _, msg := range seenReqs[0].Messages {
		occurrences += strings.Count(msg.Content, customText)
	}
	if occurrences != 1 {
		t.Fatalf("delegated instruction occurrences in model request = %d, want exactly 1 (messages=%+v)", occurrences, seenReqs[0].Messages)
	}
}

func TestSessionFactsSinceTrailingNonEventRecordsAndCorruptFailClosed(t *testing.T) {
	ctx := context.Background()
	store := &scanTrackingFactStore{FactStore: ledger.NewMemoryFactStore()}
	run := &Run{store: store}
	addr := event.Address{AgentID: "user", SessionID: "inc-non-event-tail"}
	scope := durable.Session(addr)

	appendNonEvent := func(id event.EventID, typ string) {
		t.Helper()
		rec := durable.FactRecord{
			Header: durable.FactHeader{ID: id, Scope: scope, Timestamp: time.Now().UTC(), Type: typ, BodyLen: 2},
			Body:   []byte(`{}`),
		}
		if _, err := store.AppendCommitted(ctx, scope, rec); err != nil {
			t.Fatalf("AppendCommitted(%s): %v", id, err)
		}
	}
	appendEvent := func(id event.EventID, text string) {
		t.Helper()
		rec := encodedEventFactRecord(t, addr, id, event.TypeExternalInput, model.RoleUser, text, nil)
		if _, err := store.AppendCommitted(ctx, scope, rec); err != nil {
			t.Fatalf("AppendCommitted(%s): %v", id, err)
		}
	}

	appendEvent("e1", "first")
	appendNonEvent("nf-1", task.TaskRecordFactType)
	appendEvent("e2", "second")
	appendNonEvent("nf-2", delivery.SettlementType)
	appendNonEvent("nf-3", approval.ApprovalRecordType)

	evts, reset, err := run.SessionFactsSince(addr, 0, "")
	if err != nil || !reset || len(evts) != 2 || evts[0].Key != "e1" || evts[1].Key != "e2" {
		t.Fatalf("initial SessionFactsSince = (len=%d, reset=%v, err=%v), want ([e1 e2], true, nil)", len(evts), reset, err)
	}

	appendNonEvent("nf-4", task.TaskRecordFactType)
	appendNonEvent("nf-5", delivery.SettlementType)
	appendNonEvent("nf-6", approval.ApprovalRecordType)

	delta, reset, err := run.SessionFactsSince(addr, 2, "e2")
	if err != nil || reset || len(delta) != 0 {
		t.Fatalf("SessionFactsSince after non-event tail = (len=%d, reset=%v, err=%v), want (0, false, nil)", len(delta), reset, err)
	}
	if offs := store.offsets(); len(offs) != 2 || offs[1] != 2 {
		t.Fatalf("scan offsets after non-event tail = %v, want [0 2]", offs)
	}

	appendEvent("e3", "third")
	appendNonEvent("nf-7", approval.ApprovalRecordType)

	delta, reset, err = run.SessionFactsSince(addr, 2, "e2")
	if err != nil || reset || len(delta) != 1 || delta[0].Key != "e3" {
		t.Fatalf("SessionFactsSince with e3 + trailing approval = (len=%d, reset=%v, err=%v), want ([e3], false, nil)", len(delta), reset, err)
	}
	if offs := store.offsets(); len(offs) != 3 || offs[2] != 2 {
		t.Fatalf("scan offsets after e3 = %v, want [0 2 2]", offs)
	}

	appendEvent("e4", "fourth")
	delta, reset, err = run.SessionFactsSince(addr, 3, "e3")
	if err != nil || reset || len(delta) != 1 || delta[0].Key != "e4" {
		t.Fatalf("SessionFactsSince with e4 = (len=%d, reset=%v, err=%v), want ([e4], false, nil)", len(delta), reset, err)
	}
	if offs := store.offsets(); len(offs) != 4 || offs[3] != 8 {
		t.Fatalf("scan offsets after e4 = %v, want [0 2 2 8]", offs)
	}

	store.mu.Lock()
	store.scanErr = durable.ErrArchiveCorrupt
	store.mu.Unlock()

	if _, _, err := run.SessionFactsSince(addr, 4, "e4"); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("incremental SessionFactsSince corrupt err = %v, want ErrArchiveCorrupt", err)
	}
	if _, _, err := run.SessionFactsSince(addr, 0, ""); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("full SessionFactsSince corrupt err = %v, want ErrArchiveCorrupt", err)
	}
	if _, _, err := run.SessionFactsSince(event.Address{AgentID: "user"}, 0, ""); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("partial-address SessionFactsSince corrupt err = %v, want ErrArchiveCorrupt", err)
	}
	store.mu.Lock()
	store.scanErr = nil
	store.listErr = durable.ErrArchiveCorrupt
	store.mu.Unlock()
	if _, _, err := run.SessionFactsSince(event.Address{AgentID: "user"}, 0, ""); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("partial-address ListScopes corrupt err = %v, want ErrArchiveCorrupt", err)
	}
}

func TestRebuildClosedHistoryFiltersOrphanThinkingPlanToolCalls(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	run := &Run{store: store}
	addr := event.Address{AgentID: "user", SessionID: "orphan-plan-filter"}
	scope := durable.Session(addr)

	appendEvt := func(evt event.Event) {
		t.Helper()
		evt.Owner, evt.Source, evt.Target = addr, addr, addr
		if evt.Timestamp.IsZero() {
			evt.Timestamp = time.Now().UTC()
		}
		body, err := memory.BodyFromEvent(evt, eventFormat)
		if err != nil {
			t.Fatalf("BodyFromEvent: %v", err)
		}
		raw, err := body.Encode()
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		rec := durable.FactRecord{
			Header: durable.FactHeader{ID: evt.Key, Scope: scope, Timestamp: evt.Timestamp, Type: evt.Type, BodyLen: int64(len(raw)), Meta: evt.Meta},
			Body:   raw,
		}
		if _, err := store.AppendCommitted(ctx, scope, rec); err != nil {
			t.Fatalf("AppendCommitted(%s): %v", evt.Key, err)
		}
	}

	mkCall := func(id string) model.ToolCall {
		return model.ToolCall{ID: id, Type: "function", Function: model.FunctionDefinitionParam{Name: "noop", Arguments: []byte(`{}`)}}
	}

	appendEvt(event.Event{Key: "u1", Type: event.TypeExternalInput, Message: model.Message{Role: model.RoleUser, Content: "q1"}})
	appendEvt(event.Event{Key: "early-res", Type: event.TypeActionCommand, CallID: "early-call", Message: model.Message{Role: model.RoleTool, ToolID: "early-call", Content: "early"}})
	appendEvt(event.Event{Key: "plan-empty-orphan", Type: event.TypeThinkingPlan, Message: model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{mkCall("orphan-1"), mkCall("early-call")}}})
	appendEvt(event.Event{Key: "plan-text-orphan", Type: event.TypeThinkingPlan, Message: model.Message{Role: model.RoleAssistant, Content: "thinking note", ToolCalls: []model.ToolCall{mkCall("orphan-2")}}})
	appendEvt(event.Event{Key: "plan-partial", Type: event.TypeThinkingPlan, Message: model.Message{Role: model.RoleAssistant, Content: "mixed", ToolCalls: []model.ToolCall{mkCall("paired-1"), mkCall("orphan-3")}}})
	appendEvt(event.Event{Key: "res-paired-1", Type: event.TypeActionCommand, CallID: "paired-1", Message: model.Message{Role: model.RoleTool, Content: "tool-out-1"}})
	appendEvt(event.Event{Key: "out1", Type: event.TypeAgentOutput, Meta: map[string]string{event.MetaKeyInputEvents: `["u1"]`}, Message: model.Message{Role: model.RoleAssistant, Content: "done1"}})

	msgs, err := run.replayClosedHistory(ctx, addr)
	if err != nil {
		t.Fatalf("replayClosedHistory: %v", err)
	}

	var gotCallIDs []string
	sawThinkingNote := false
	for _, m := range msgs {
		if m.Content == "thinking note" {
			sawThinkingNote = true
			if len(m.ToolCalls) != 0 {
				t.Errorf("orphan plan with text retained ToolCalls = %+v, want nil", m.ToolCalls)
			}
		}
		for _, tc := range m.ToolCalls {
			gotCallIDs = append(gotCallIDs, tc.ID)
		}
	}
	if !sawThinkingNote {
		t.Fatalf("orphan plan with non-empty text was dropped; messages = %+v", msgs)
	}
	if len(gotCallIDs) != 1 || gotCallIDs[0] != "paired-1" {
		t.Fatalf("retained ToolCall IDs = %v, want [paired-1]", gotCallIDs)
	}
	if len(msgs) != 6 {
		t.Fatalf("replayed closed message count = %d, want 6 (u1, early-res, thinking note, mixed, tool-out-1, done1); msgs = %+v", len(msgs), msgs)
	}
}

type scopeGuardFactStore struct {
	durable.FactStore
	mu           sync.Mutex
	getCalls     int
	scanCalls    int
	sawZeroScope bool
}

func (s *scopeGuardFactStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	s.mu.Lock()
	s.getCalls++
	if scope.IsZero() {
		s.sawZeroScope = true
	}
	s.mu.Unlock()
	return s.FactStore.Get(ctx, scope, id)
}

func (s *scopeGuardFactStore) Scan(ctx context.Context, q durable.ScanQuery) ([]durable.FactRecord, error) {
	s.mu.Lock()
	s.scanCalls++
	if q.Scope.IsZero() {
		s.sawZeroScope = true
	}
	s.mu.Unlock()
	return s.FactStore.Scan(ctx, q)
}

func calledViaBuildAll() bool {
	var pcs [24]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, "(*Registry).BuildAll") {
			return true
		}
		if !more {
			break
		}
	}
	return false
}

func TestRunEstablishCloseInternalWakeAndBuildAgentFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	estRun := &Run{}
	if err := estRun.establish(ctx, event.Address{AgentID: "user"}); !errors.Is(err, ErrHostAddressMissing) {
		t.Fatalf("establish incomplete addr err = %v, want ErrHostAddressMissing", err)
	}
	if len(estRun.sites) != 0 {
		t.Fatalf("establish incomplete addr mutated sites = %+v", estRun.sites)
	}
	estAddr := event.Address{AgentID: "user", SessionID: "est-s1"}
	if err := estRun.establish(ctx, estAddr); err != nil {
		t.Fatalf("establish complete addr: %v", err)
	}
	if _, ok := estRun.sites[estAddr]; !ok {
		t.Fatalf("establish did not record %s in r.sites", estAddr)
	}
	estRun.sites[event.Address{AgentID: "incomplete"}] = struct{}{}
	flushOnlySites := estRun.checkpointScopesToFlush()
	if len(flushOnlySites) != 1 || flushOnlySites[0] != durable.Session(estAddr) {
		t.Fatalf("checkpointScopesToFlush(sites-only) = %+v, want [%s]", flushOnlySites, durable.Session(estAddr))
	}
	tracked := estRun.trackedAddresses(ctx)
	if len(tracked) == 0 {
		t.Fatal("trackedAddresses after establish returned empty")
	}

	var (
		assembledRun         atomic.Pointer[Run]
		wakeAllowedInFlowEnd atomic.Bool
		flowCloseCalled      atomic.Bool
	)
	wakeAllowedInFlowEnd.Store(true)
	closeProbeMod := plugin.ModuleFunc{
		ModuleName: "close-internal-probe",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name: "close-internal-probe",
				Close: func(context.Context) error {
					flowCloseCalled.Store(true)
					if r := assembledRun.Load(); r != nil {
						wakeAllowedInFlowEnd.Store(r.allowsInternalWake())
					}
					return nil
				},
			}, nil
		},
	}
	closeDecl := &config.Declaration{
		Entry: "user",
		Agents: []config.AgentSpec{{
			ID:      "user",
			Model:   "surface-model",
			Plugins: []config.PluginMount{{Name: "close-internal-probe"}},
		}},
	}
	closeRun, err := Assemble(ctx, closeDecl, map[event.AgentID]NativeAgent{
		"user": {Model: surfaceModel{}},
	}, WithModules(closeProbeMod))
	if err != nil {
		t.Fatalf("Assemble close probe run: %v", err)
	}
	assembledRun.Store(closeRun)
	if !closeRun.allowsInternalWake() {
		t.Fatal("allowsInternalWake before Close = false, want true")
	}
	if _, err := closeRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("Close probe run: %v", err)
	}
	if !flowCloseCalled.Load() {
		t.Fatal("close probe bundle Close was not invoked")
	}
	if wakeAllowedInFlowEnd.Load() {
		t.Fatal("allowsInternalWake during closeFlows = true, want false (r.internalClosed must be set before closeFlows)")
	}
	closeRun.mu.Lock()
	internalClosed := closeRun.internalClosed
	closeRun.mu.Unlock()
	if !internalClosed {
		t.Fatal("r.internalClosed after Close = false, want true")
	}
	if closeRun.allowsInternalWake() {
		t.Fatal("allowsInternalWake after Close = true, want false")
	}

	var (
		probeSawBuildAll bool
		bgClosed         bool
	)
	reg := plugin.NewRegistry()
	if err := reg.Register(plugin.ModuleFunc{
		ModuleName: "m-one",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			probeSawBuildAll = calledViaBuildAll()
			return plugin.Bundle{Name: "m-one"}, nil
		},
	}); err != nil {
		t.Fatalf("Register m-one: %v", err)
	}
	if err := reg.Register(plugin.ModuleFunc{
		ModuleName: "m-two",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{Name: "m-two"}, nil
		},
	}); err != nil {
		t.Fatalf("Register m-two: %v", err)
	}
	if err := reg.Register(plugin.ModuleFunc{
		ModuleName: "m-bg",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			probeSawBuildAll = calledViaBuildAll()
			return plugin.Bundle{
				Name:               "m-bg",
				BackgroundSessions: []event.SessionID{"bg-1"},
				Close: func(context.Context) error {
					bgClosed = true
					return nil
				},
			}, nil
		},
	}); err != nil {
		t.Fatalf("Register m-bg: %v", err)
	}
	flowRun := &Run{decl: &config.Declaration{Entry: "user", Agents: []config.AgentSpec{{ID: "user"}}}}

	probeSawBuildAll = false
	if _, err := flowRun.buildAgentFlow(ctx, reg, "user", []config.PluginMount{{Name: "m-one"}}, nil, nil, nil); err != nil {
		t.Fatalf("buildAgentFlow single enabled: %v", err)
	}
	if !probeSawBuildAll {
		t.Fatal("buildAgentFlow with 1 enabled mount and nil trackTopBg did not take BuildAll path")
	}

	probeSawBuildAll = false
	if _, err := flowRun.buildAgentFlow(ctx, reg, "user", []config.PluginMount{{Name: "m-one"}, {Name: "m-two"}}, nil, nil, nil); err != nil {
		t.Fatalf("buildAgentFlow two enabled: %v", err)
	}
	if probeSawBuildAll {
		t.Fatal("buildAgentFlow with 2 enabled mounts took BuildAll path instead of per-mount loop")
	}

	if emptyFlow, err := flowRun.buildAgentFlow(ctx, reg, "user", nil, nil, nil, nil); err != nil || emptyFlow == nil {
		t.Fatalf("buildAgentFlow zero mounts = (%v, %v), want non-nil flow", emptyFlow, err)
	}

	probeSawBuildAll = false
	bgClosed = false
	trackTopBg := map[string]bool{}
	topNames := map[string]bool{"m-bg": true}
	droppedFlow, err := flowRun.buildAgentFlow(ctx, reg, "user", []config.PluginMount{{Name: "m-bg"}}, trackTopBg, topNames, map[string]bool{})
	if err != nil {
		t.Fatalf("buildAgentFlow single top-bg implicit: %v", err)
	}
	if probeSawBuildAll {
		t.Fatal("buildAgentFlow with non-nil trackTopBg unexpectedly took BuildAll fast path")
	}
	if !trackTopBg["m-bg"] {
		t.Fatal("buildAgentFlow with non-nil trackTopBg did not discover background mount m-bg")
	}
	if !bgClosed || len(droppedFlow.BackgroundSessions) != 0 {
		t.Fatalf("implicit non-entry top-bg mount = (closed=%v, bg=%v), want closed=true and empty bg", bgClosed, droppedFlow.BackgroundSessions)
	}

	keptFlow, err := flowRun.buildAgentFlow(ctx, reg, "user", []config.PluginMount{{Name: "m-bg"}}, map[string]bool{}, topNames, map[string]bool{"m-bg": true})
	if err != nil {
		t.Fatalf("buildAgentFlow single top-bg explicit: %v", err)
	}
	if len(keptFlow.BackgroundSessions) != 1 || keptFlow.BackgroundSessions[0] != "bg-1" {
		t.Fatalf("explicit top-bg mount BackgroundSessions = %v, want [bg-1]", keptFlow.BackgroundSessions)
	}
}

func TestWiringTaskFactsObserveCommitAndSettleInterrupted(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "user", SessionID: "task-wire-1"}

	var observedTypes []string
	obsFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "obs-probe",
		FactObservers: []plugin.FactObserver{
			func(_ context.Context, obs plugin.FactObservation) error {
				observedTypes = append(observedTypes, obs.Record.Type)
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(obs-probe): %v", err)
	}
	drainCh := make(chan struct{}, 2)
	drainPop := func() bool {
		select {
		case <-drainCh:
			return true
		default:
			return false
		}
	}

	obsRun := &Run{
		store:           ledger.NewMemoryFactStore(),
		combinedFlows:   map[event.AgentID]*plugin.Flow{"user": obsFlow},
		taskDrainNotify: drainCh,
	}
	if err := obsRun.observeCommittedFact(ctx, plugin.FactObservation{
		Scope:  addr,
		Record: plugin.CommittedFact{ID: "f-non-task", Type: "custom.note"},
	}); err != nil {
		t.Fatalf("observeCommittedFact non-task: %v", err)
	}
	if drainPop() {
		t.Fatal("observeCommittedFact notified taskDrainNotify for non-task fact")
	}
	if err := obsRun.observeCommittedFact(ctx, plugin.FactObservation{
		Scope:  addr,
		Record: plugin.CommittedFact{ID: "f-task", Type: task.TaskRecordFactType},
	}); err != nil {
		t.Fatalf("observeCommittedFact task: %v", err)
	}
	if !drainPop() {
		t.Fatal("observeCommittedFact did not notify taskDrainNotify for task fact")
	}
	if len(observedTypes) != 2 {
		t.Fatalf("observedTypes = %v, want 2 observations", observedTypes)
	}

	if _, err := obsRun.commitTaskFact(ctx, addr, "non-task-commit", "custom.other", []byte(`{"ok":true}`)); err != nil {
		t.Fatalf("commitTaskFact non-task: %v", err)
	}
	if drainPop() {
		t.Fatal("commitTaskFact notified taskDrainNotify for non-task fact")
	}
	if _, err := obsRun.commitTaskFact(ctx, addr, "bad-task-json", task.TaskRecordFactType, []byte(`not-json`)); err != nil {
		t.Fatalf("commitTaskFact malformed task json: %v", err)
	}
	if drainPop() {
		t.Fatal("commitTaskFact notified taskDrainNotify for undecodable task fact")
	}

	admitBody, err := task.EncodeAdmittedFact("t-admit-tool", task.Spec{
		TaskID:      "t-admit-tool",
		CallID:      "c-admit",
		Description: "  fetch_report  ",
		Source:      addr,
		Target:      addr,
	})
	if err != nil {
		t.Fatalf("EncodeAdmittedFact: %v", err)
	}
	admittedFact, err := obsRun.commitTaskFact(ctx, addr, "id-admit-tool", task.TaskRecordFactType, admitBody)
	if err != nil {
		t.Fatalf("commitTaskFact admitted: %v", err)
	}
	if !drainPop() {
		t.Fatal("commitTaskFact did not notify taskDrainNotify for valid task fact")
	}
	if admittedFact.Meta["tool"] != "fetch_report" || admittedFact.Meta[event.MetaKeyTaskID] != "t-admit-tool" || admittedFact.Meta["transition"] != string(task.TransitionAdmitted) {
		t.Fatalf("admittedFact.Meta = %+v, want tool=fetch_report task_id=t-admit-tool transition=admitted", admittedFact.Meta)
	}

	settledWithDesc, err := json.Marshal(task.TaskFact{
		Transition: task.TransitionSettled,
		TaskID:     "t-admit-tool",
		Spec:       task.Spec{Description: "must-not-copy-on-settled"},
		Status:     task.StatusSettled,
		StatusName: "settled",
	})
	if err != nil {
		t.Fatalf("marshal settled TaskFact: %v", err)
	}
	settledFact, err := obsRun.commitTaskFact(ctx, addr, "id-settled-tool", task.TaskRecordFactType, settledWithDesc)
	if err != nil {
		t.Fatalf("commitTaskFact settled: %v", err)
	}
	if !drainPop() {
		t.Fatal("commitTaskFact did not notify taskDrainNotify for settled task fact")
	}
	if settledFact.Meta["tool"] != "" {
		t.Fatalf("settledFact.Meta[tool] = %q, want empty", settledFact.Meta["tool"])
	}

	settleStore := ledger.NewMemoryFactStore()
	cp, err := checkpoint.NewConsumer(settleStore, nil)
	if err != nil {
		t.Fatalf("NewConsumer: %v", err)
	}
	reg := task.NewMemoryRegistry()
	srcUnsettled := event.Address{AgentID: "beta", SessionID: "s-unsettled"}
	srcUnconsumed := event.Address{AgentID: "alpha", SessionID: "s-unconsumed"}
	srcConsumed := event.Address{AgentID: "gamma", SessionID: "s-consumed"}

	applyFact := func(scope event.Address, id event.EventID, body []byte) {
		t.Helper()
		if err := reg.Apply(ctx, scope, plugin.CommittedFact{ID: id, Type: task.TaskRecordFactType, Body: body}); err != nil {
			t.Fatalf("reg.Apply(%s): %v", id, err)
		}
	}
	rawAdmitUnsettled, _ := task.EncodeAdmittedFact("t-unsettled", task.Spec{TaskID: "t-unsettled", CallID: "c1", Source: srcUnsettled, Target: srcUnsettled})
	applyFact(srcUnsettled, "f-a1", rawAdmitUnsettled)

	rawAdmitUnconsumed, _ := task.EncodeAdmittedFact("t-unconsumed", task.Spec{TaskID: "t-unconsumed", CallID: "c2", Source: srcUnconsumed, Target: srcUnconsumed})
	rawSettleUnconsumed, _ := task.EncodeSettledFact("t-unconsumed", task.StatusSettled, "done", "")
	applyFact(srcUnconsumed, "f-a2", rawAdmitUnconsumed)
	applyFact(srcUnconsumed, "f-s2", rawSettleUnconsumed)

	rawAdmitConsumed, _ := task.EncodeAdmittedFact("t-consumed", task.Spec{TaskID: "t-consumed", CallID: "c3", Source: srcConsumed, Target: srcConsumed})
	rawSettleConsumed, _ := task.EncodeSettledFact("t-consumed", task.StatusSettled, "done", "")
	rawConsumeConsumed, _ := task.EncodeConsumedFact("t-consumed", "ev-c3")
	applyFact(srcConsumed, "f-a3", rawAdmitConsumed)
	applyFact(srcConsumed, "f-s3", rawSettleConsumed)
	applyFact(srcConsumed, "f-c3", rawConsumeConsumed)

	settleRun := &Run{
		store:        settleStore,
		checkpoint:   cp,
		taskRegistry: reg,
		sites:        map[event.Address]struct{}{},
	}
	pending := settleRun.pendingReflowTasks()
	if len(pending) != 1 || pending[0].TaskID != "t-unconsumed" {
		t.Fatalf("pendingReflowTasks = %+v, want only t-unconsumed", pending)
	}

	sources, err := settleRun.settleInterruptedTasks(ctx)
	if err != nil {
		t.Fatalf("settleInterruptedTasks: %v", err)
	}
	if len(sources) != 2 || sources[0] != srcUnconsumed || sources[1] != srcUnsettled {
		t.Fatalf("settleInterruptedTasks sources = %+v, want [%s %s]", sources, srcUnconsumed, srcUnsettled)
	}
	if _, hasConsumed := settleRun.sites[srcConsumed]; hasConsumed {
		t.Fatalf("settleInterruptedTasks tracked already-consumed source %s", srcConsumed)
	}
	if _, hasUnconsumed := settleRun.sites[srcUnconsumed]; !hasUnconsumed {
		t.Fatalf("settleInterruptedTasks did not track unconsumed source %s", srcUnconsumed)
	}
}

func TestWiringEventCacheEvictionAndScopedLookups(t *testing.T) {
	ctx := context.Background()
	addr1 := event.Address{AgentID: "a1", SessionID: "s1"}
	addr2 := event.Address{AgentID: "a2", SessionID: "s2"}

	zeroRun := &Run{}
	zeroRun.rememberEvent(event.Event{Key: "k-init", Owner: addr1, Message: model.Message{Role: model.RoleUser, Content: "v1"}})
	zeroRun.rememberEvent(event.Event{Key: "k-init", Owner: addr1, Message: model.Message{Role: model.RoleUser, Content: "v2"}})
	if got, ok := zeroRun.lookupCachedEventAt(addr1, "k-init"); !ok || got.Message.Content != "v2" {
		t.Fatalf("lookupCachedEventAt after overwrite = (%q, %v), want (v2, true)", got.Message.Content, ok)
	}
	if _, ok := zeroRun.lookupCachedEventAt(addr2, "k-init"); ok {
		t.Fatal("lookupCachedEventAt matched wrong address")
	}
	if _, ok := (*Run)(nil).lookupCachedEventAt(addr1, "k-init"); ok {
		t.Fatal("nil Run lookupCachedEventAt = true, want false")
	}
	if _, ok := zeroRun.lookupCachedEventAt(addr1, ""); ok {
		t.Fatal("empty id lookupCachedEventAt = true, want false")
	}
	if got := zeroRun.lookupCachedEventsByID("k-init"); len(got) != 1 || got[0].Message.Content != "v2" {
		t.Fatalf("lookupCachedEventsByID = %+v, want 1 item with v2", got)
	}
	if got := (*Run)(nil).lookupCachedEventsByID("k-init"); got != nil {
		t.Fatalf("nil Run lookupCachedEventsByID = %+v, want nil", got)
	}
	zeroRun.mu.Lock()
	blankKey := scopedEventKey{addr: addr1, id: ""}
	zeroRun.events[blankKey] = event.Event{Key: "", Owner: addr1}
	zeroRun.eventsByID[""] = []scopedEventKey{blankKey}
	zeroRun.mu.Unlock()
	if got := zeroRun.lookupCachedEventsByID(""); got != nil {
		t.Fatalf("lookupCachedEventsByID empty id = %+v, want nil", got)
	}

	evictRun := &Run{}
	evictRun.rememberEvent(event.Event{Key: "shared-id", Owner: addr1, Message: model.Message{Content: "old-shared"}})
	evictRun.rememberEvent(event.Event{Key: "unique-oldest", Owner: addr1, Message: model.Message{Content: "evict-me"}})
	for i := 0; i < runEventCacheLimit-1; i++ {
		evictRun.rememberEvent(event.Event{
			Key:     event.EventID(fmt.Sprintf("fill-%d", i)),
			Owner:   addr1,
			Message: model.Message{Content: "fill"},
		})
	}
	evictRun.rememberEvent(event.Event{Key: "shared-id", Owner: addr2, Message: model.Message{Content: "new-shared"}})
	evictRun.rememberEvent(event.Event{Key: "push-unique-out", Owner: addr1, Message: model.Message{Content: "push"}})

	evictRun.mu.Lock()
	_, uniqueStillPresent := evictRun.eventsByID["unique-oldest"]
	sharedKeys := append([]scopedEventKey(nil), evictRun.eventsByID["shared-id"]...)
	evictRun.mu.Unlock()
	if uniqueStillPresent {
		t.Fatal("eventsByID retained empty slice key after unique-oldest eviction")
	}
	if len(sharedKeys) != 1 || sharedKeys[0].addr != addr2 {
		t.Fatalf("eventsByID[shared-id] = %+v, want only addr2 after addr1 eviction", sharedKeys)
	}
	if got, ok := evictRun.lookupCachedEventAt(addr2, "shared-id"); !ok || got.Message.Content != "new-shared" {
		t.Fatalf("lookupCachedEventAt(addr2, shared-id) = (%q, %v), want (new-shared, true)", got.Message.Content, ok)
	}

	guardStore := &scopeGuardFactStore{FactStore: ledger.NewMemoryFactStore()}
	cachedRun := &Run{store: guardStore}
	cachedRun.rememberEvent(event.Event{Key: "cached-hit", Owner: addr1, Message: model.Message{Content: "from-cache"}})
	if got, ok := cachedRun.SessionFact(addr1, "cached-hit"); !ok || got.Message.Content != "from-cache" {
		t.Fatalf("SessionFact cache hit = (%q, %v), want (from-cache, true)", got.Message.Content, ok)
	}
	if guardStore.getCalls != 0 {
		t.Fatalf("SessionFact cache hit queried store %d times, want 0", guardStore.getCalls)
	}

	fwRec := encodedEventFactRecord(t, event.Address{}, "evt-fw-only", event.TypeExternalInput, model.RoleUser, "fw-body", nil)
	fwRec.Header.Scope = durable.Framework()
	if _, err := guardStore.AppendCommitted(ctx, durable.Framework(), fwRec); err != nil {
		t.Fatalf("AppendCommitted framework: %v", err)
	}
	s1Rec := encodedEventFactRecord(t, addr1, "evt-s1-only", event.TypeExternalInput, model.RoleUser, "s1-body", nil)
	if _, err := guardStore.AppendCommitted(ctx, durable.Session(addr1), s1Rec); err != nil {
		t.Fatalf("AppendCommitted session: %v", err)
	}

	emptySitesRun := &Run{store: guardStore}
	if got, ok := emptySitesRun.lookupEvent("evt-fw-only"); !ok || got.Message.Content != "fw-body" {
		t.Fatalf("lookupEvent(empty sites, fw) = (%q, %v), want (fw-body, true)", got.Message.Content, ok)
	}
	nonEmptySitesRun := &Run{store: guardStore, sites: map[event.Address]struct{}{addr1: {}}}
	if got, ok := nonEmptySitesRun.lookupEvent("evt-s1-only"); !ok || got.Message.Content != "s1-body" {
		t.Fatalf("lookupEvent(non-empty sites, s1) = (%q, %v), want (s1-body, true)", got.Message.Content, ok)
	}
	if guardStore.sawZeroScope {
		t.Fatal("lookupEvent passed zero durable.Scope to store.Get")
	}
}

func TestWiringSessionFactsSinceReadEventsAndHistoryHelpers(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "user", SessionID: "since-s1"}

	if evts, reset, err := (*Run)(nil).SessionFactsSince(addr, 0, ""); evts != nil || reset || err != nil {
		t.Fatalf("nil Run SessionFactsSince(0) = (%v, %v, %v), want (nil, false, nil)", evts, reset, err)
	}
	if evts, reset, err := (*Run)(nil).SessionFactsSince(addr, 1, "e1"); evts != nil || !reset || err != nil {
		t.Fatalf("nil Run SessionFactsSince(1) = (%v, %v, %v), want (nil, true, nil)", evts, reset, err)
	}
	if evts, reset, err := (&Run{}).SessionFactsSince(addr, 0, ""); evts != nil || reset || err != nil {
		t.Fatalf("nil store SessionFactsSince(0) = (%v, %v, %v), want (nil, false, nil)", evts, reset, err)
	}
	if evts, reset, err := (&Run{}).SessionFactsSince(addr, 2, "e2"); evts != nil || !reset || err != nil {
		t.Fatalf("nil store SessionFactsSince(2) = (%v, %v, %v), want (nil, true, nil)", evts, reset, err)
	}

	store := ledger.NewMemoryFactStore()
	nonEvt := durable.FactRecord{
		Header: durable.FactHeader{ID: "meta-0", Scope: durable.Session(addr), Timestamp: time.Now().UTC(), Type: "custom.meta", BodyLen: 2},
		Body:   []byte(`{}`),
	}
	if _, err := store.AppendCommitted(ctx, durable.Session(addr), nonEvt); err != nil {
		t.Fatalf("AppendCommitted non-event: %v", err)
	}
	if _, err := store.AppendCommitted(ctx, durable.Session(addr), encodedEventFactRecord(t, addr, "e1", event.TypeExternalInput, model.RoleUser, "one", nil)); err != nil {
		t.Fatalf("AppendCommitted e1: %v", err)
	}
	if _, err := store.AppendCommitted(ctx, durable.Session(addr), encodedEventFactRecord(t, addr, "e2", event.TypeExternalInput, model.RoleUser, "two", nil)); err != nil {
		t.Fatalf("AppendCommitted e2: %v", err)
	}

	coldRun := &Run{store: store}
	delta, reset, err := coldRun.SessionFactsSince(addr, 1, "e1")
	if err != nil || reset || len(delta) != 1 || delta[0].Key != "e2" {
		t.Fatalf("cold fallback SessionFactsSince(1, e1) = (len=%d reset=%v err=%v), want ([e2], false, nil)", len(delta), reset, err)
	}
	coldRun2 := &Run{store: store}
	deltaEnd, resetEnd, err := coldRun2.SessionFactsSince(addr, 2, "e2")
	if err != nil || resetEnd || len(deltaEnd) != 0 {
		t.Fatalf("cold fallback SessionFactsSince(2, e2) = (len=%d reset=%v err=%v), want ([], false, nil)", len(deltaEnd), resetEnd, err)
	}
	coldRun3 := &Run{store: store}
	full, resetMismatch, err := coldRun3.SessionFactsSince(addr, 1, "wrong-anchor")
	if err != nil || !resetMismatch || len(full) != 2 {
		t.Fatalf("cold fallback SessionFactsSince(1, wrong) = (len=%d reset=%v err=%v), want (2, true, nil)", len(full), resetMismatch, err)
	}

	if evts, err := (*Run)(nil).readSessionEvents(addr, true); evts != nil || err != nil {
		t.Fatalf("nil Run readSessionEvents = (%v, %v), want (nil, nil)", evts, err)
	}
	if evts, err := (&Run{}).readSessionEvents(addr, true); evts != nil || err != nil {
		t.Fatalf("nil store readSessionEvents = (%v, %v), want (nil, nil)", evts, err)
	}

	emptyGuard := &scopeGuardFactStore{FactStore: ledger.NewMemoryFactStore()}
	if evts, err := (&Run{store: emptyGuard}).readSessionEvents(event.Address{}, true); err != nil || len(evts) != 0 {
		t.Fatalf("empty store readSessionEvents = (%v, %v), want empty nil err", evts, err)
	}
	if emptyGuard.scanCalls != 0 || emptyGuard.sawZeroScope {
		t.Fatalf("empty store readSessionEvents scanCalls=%d sawZeroScope=%v, want (0, false)", emptyGuard.scanCalls, emptyGuard.sawZeroScope)
	}

	partialGuard := &scopeGuardFactStore{FactStore: ledger.NewMemoryFactStore()}
	a1 := event.Address{AgentID: "agent-a", SessionID: "s1"}
	b1 := event.Address{AgentID: "agent-b", SessionID: "s2"}
	_, _ = partialGuard.AppendCommitted(ctx, durable.Session(a1), encodedEventFactRecord(t, a1, "ea1", event.TypeExternalInput, model.RoleUser, "a-msg", nil))
	_, _ = partialGuard.AppendCommitted(ctx, durable.Session(b1), encodedEventFactRecord(t, b1, "eb1", event.TypeExternalInput, model.RoleUser, "b-msg", nil))
	gotA, err := (&Run{store: partialGuard}).readSessionEvents(event.Address{AgentID: "agent-a"}, true)
	if err != nil || len(gotA) != 1 || gotA[0].Key != "ea1" || partialGuard.sawZeroScope {
		t.Fatalf("partial readSessionEvents = (%+v, %v, zero=%v), want [ea1], nil, false", gotA, err, partialGuard.sawZeroScope)
	}

	if !isDrivingHistoryEvent(event.Event{Type: event.TypeExternalInput}) {
		t.Fatal("plain TypeExternalInput should be driving")
	}
	if isDrivingHistoryEvent(event.Event{Type: event.TypeExternalInput, Meta: map[string]string{"delegated_part": "instruction"}}) {
		t.Fatal("delegated_part=instruction must not be driving")
	}
	if isDrivingHistoryEvent(event.Event{Type: event.TypeExternalInput, Meta: map[string]string{"delegated_part": "material"}}) {
		t.Fatal("delegated_part=material must not be driving")
	}
	if !isDrivingHistoryEvent(event.Event{Type: event.TypeExternalInput, Meta: map[string]string{"delegated_part": "other"}}) {
		t.Fatal("delegated_part=other should be driving")
	}
	if !isDrivingHistoryEvent(event.Event{Type: event.TypeFeedback, Meta: map[string]string{event.MetaKeyTriggerSource: "task"}}) {
		t.Fatal("task feedback should be driving")
	}
	if isDrivingHistoryEvent(event.Event{Type: event.TypeFeedback, Meta: map[string]string{event.MetaKeyTriggerSource: "user"}}) {
		t.Fatal("non-task feedback must not be driving")
	}
	if isDrivingHistoryEvent(event.Event{Type: event.TypeAgentOutput}) {
		t.Fatal("TypeAgentOutput must not be driving")
	}

	if ids, ok := parseConsumedInputIDs(nil); ids != nil || ok {
		t.Fatalf("parseConsumedInputIDs(nil) = (%v, %v), want (nil, false)", ids, ok)
	}
	if ids, ok := parseConsumedInputIDs(map[string]string{event.MetaKeyInputEvents: "not-json"}); ids != nil || ok {
		t.Fatalf("parseConsumedInputIDs(bad json) = (%v, %v), want (nil, false)", ids, ok)
	}
	if ids, ok := parseConsumedInputIDs(map[string]string{event.MetaKeyInputEvents: `[]`}); len(ids) != 0 || ok {
		t.Fatalf("parseConsumedInputIDs([]) = (%v, %v), want ([], false)", ids, ok)
	}
	if ids, ok := parseConsumedInputIDs(map[string]string{event.MetaKeyInputEvents: `["",""]`}); len(ids) != 0 || ok {
		t.Fatalf("parseConsumedInputIDs(blanks) = (%v, %v), want ([], false)", ids, ok)
	}
	ids, ok := parseConsumedInputIDs(map[string]string{event.MetaKeyInputEvents: `["","a","a","b",""]`})
	if !ok || len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("parseConsumedInputIDs(mixed) = (%v, %v), want ([a b], true)", ids, ok)
	}

	histEntry := &sessionHistoryCache{
		lastOutputIdx: -1,
		consumedKeys:  map[event.EventID]bool{},
	}
	rebuildClosedHistory(histEntry)
	if histEntry.closed != nil || histEntry.builtAtOutput != -1 {
		t.Fatalf("rebuildClosedHistory(lastOutputIdx=-1) = (closed=%v, builtAtOutput=%d), want (nil, -1)", histEntry.closed, histEntry.builtAtOutput)
	}
	histEntry.items = []cachedHistoryItem{
		{key: "out-0", eventType: event.TypeAgentOutput, msg: model.Message{Role: model.RoleAssistant, Content: "first-at-zero"}},
	}
	histEntry.lastOutputIdx = 0
	rebuildClosedHistory(histEntry)
	if len(histEntry.closed) != 1 || histEntry.closed[0].Content != "first-at-zero" {
		t.Fatalf("rebuildClosedHistory after first output at index 0 = %+v, want [first-at-zero]", histEntry.closed)
	}

	filterEntry := &sessionHistoryCache{
		lastOutputIdx: 5,
		builtAtOutput: -1,
		consumedKeys:  map[event.EventID]bool{"u-consumed": true},
		items: []cachedHistoryItem{
			{key: "u-consumed", eventType: event.TypeExternalInput, isDriving: true, msg: model.Message{Role: model.RoleUser, Content: "consumed"}},
			{key: "u-unconsumed", eventType: event.TypeExternalInput, isDriving: true, msg: model.Message{Role: model.RoleUser, Content: "unconsumed"}},
			{key: "", eventType: event.TypeExternalInput, isDriving: true, msg: model.Message{Role: model.RoleUser, Content: "keyless-driving"}},
			{key: "mat-1", eventType: event.TypeExternalInput, isDriving: false, msg: model.Message{Role: model.RoleUser, Content: "material"}},
			{key: "out-blank", eventType: event.TypeAgentOutput, isDriving: false, msg: model.Message{Role: model.RoleAssistant, Content: "   "}},
			{key: "out-real", eventType: event.TypeAgentOutput, isDriving: false, msg: model.Message{Role: model.RoleAssistant, Content: "answer"}},
		},
	}
	rebuildClosedHistory(filterEntry)
	wantContents := []string{"consumed", "keyless-driving", "material", "answer"}
	if len(filterEntry.closed) != len(wantContents) {
		t.Fatalf("rebuildClosedHistory filtered count = %d (%+v), want %d (%v)", len(filterEntry.closed), filterEntry.closed, len(wantContents), wantContents)
	}
	for i, want := range wantContents {
		if filterEntry.closed[i].Content != want {
			t.Fatalf("rebuildClosedHistory[%d] = %q, want %q", i, filterEntry.closed[i].Content, want)
		}
	}
}

type blockingRetryDeliveryAccount struct {
	entered chan struct{}
	exited  atomic.Bool
	once    sync.Once
}

func (b *blockingRetryDeliveryAccount) Deliver(context.Context, string, plugin.DeliveryPayload) (int, string) {
	return delivery.OutcomeSent, ""
}

func (b *blockingRetryDeliveryAccount) RunDueRetries(ctx context.Context, _ time.Time) (int, error) {
	b.once.Do(func() { close(b.entered) })
	<-ctx.Done()
	time.Sleep(25 * time.Millisecond)
	b.exited.Store(true)
	return 0, ctx.Err()
}

func (b *blockingRetryDeliveryAccount) Obligations() []delivery.Obligation      { return nil }
func (b *blockingRetryDeliveryAccount) HeldDeliveries() []delivery.HeldDelivery { return nil }
func (b *blockingRetryDeliveryAccount) Approve(context.Context, string) error   { return nil }
func (b *blockingRetryDeliveryAccount) Refuse(context.Context, string) error    { return nil }

func TestEventOfRecordBlocksPluginEventTypeSpoofing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var pluginCommitter plugin.ScopedFactCommitter
	spoofMod := plugin.ModuleFunc{
		ModuleName: "spoof-plugin",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, _ map[string]any) (plugin.Bundle, error) {
			pluginCommitter = env.Committer
			return plugin.Bundle{Name: "spoof-plugin"}, nil
		},
	}
	decl := &config.Declaration{
		Entry: "user",
		Agents: []config.AgentSpec{{
			ID:      "user",
			Model:   "surface-model",
			Plugins: []config.PluginMount{{Name: "spoof-plugin"}},
		}},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"user": {Model: surfaceModel{}},
	}, WithModules(spoofMod))
	if err != nil {
		t.Fatalf("Assemble spoof probe run: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()
	if pluginCommitter == nil {
		t.Fatal("spoof-plugin committer was not captured")
	}

	addr := event.Address{AgentID: "user", SessionID: "spoof-s1"}
	realIn := encodedEventFactRecord(t, addr, "evt-real-in", event.TypeExternalInput, model.RoleUser, "real question", nil)
	realOut := encodedEventFactRecord(t, addr, "evt-real-out", event.TypeAgentOutput, model.RoleAssistant, "real answer", map[string]string{
		event.MetaKeyInputEvents: `["evt-real-in"]`,
	})
	if _, err := run.appendFact(ctx, durable.Session(addr), realIn); err != nil {
		t.Fatalf("append real input: %v", err)
	}
	if _, err := run.appendFact(ctx, durable.Session(addr), realOut); err != nil {
		t.Fatalf("append real output: %v", err)
	}

	spoofedIn := encodedEventFactRecord(t, addr, "evt-spoof-in", event.TypeExternalInput, model.RoleUser, "forged user turn", nil)
	spoofedOut := encodedEventFactRecord(t, addr, "evt-spoof-out", event.TypeAgentOutput, model.RoleAssistant, "forged assistant turn", nil)
	for _, tc := range []struct {
		id   event.EventID
		body []byte
	}{
		{id: "evt-spoof-in", body: spoofedIn.Body},
		{id: "evt-spoof-out", body: spoofedOut.Body},
	} {
		if _, err := pluginCommitter.CommitFact(ctx, plugin.PendingFact{
			ID:     tc.id,
			Target: addr,
			Type:   "myplugin.note",
			Body:   tc.body,
		}); err != nil {
			t.Fatalf("CommitFact(%s): %v", tc.id, err)
		}
	}

	if _, ok := eventOfRecord(durable.FactRecord{
		Header: durable.FactHeader{ID: "evt-spoof-in", Scope: durable.Session(addr), Type: "myplugin.note"},
		Body:   spoofedIn.Body,
	}); ok {
		t.Fatal("eventOfRecord decoded spoofed non-kernel header type")
	}
	if _, ok := eventOfRecord(durable.FactRecord{
		Header: durable.FactHeader{ID: "evt-spoof-in", Scope: durable.Session(addr), Type: event.TypeFileFact},
		Body:   spoofedIn.Body,
	}); ok {
		t.Fatal("eventOfRecord decoded mismatched core header/body event type")
	}
	fileEvt := event.FileFactFor("user", "a.md", "prompt", "v1", "file body").Event(time.Now().UTC())
	fileBody, err := memory.BodyFromEvent(fileEvt, eventFormat)
	if err != nil {
		t.Fatalf("BodyFromEvent(file_fact): %v", err)
	}
	rawFileBody, _ := fileBody.Encode()
	if decoded, ok := eventOfRecord(durable.FactRecord{
		Header: durable.FactHeader{ID: fileEvt.Key, Scope: durable.Framework(), Type: event.TypeFileFact},
		Body:   rawFileBody,
	}); !ok || decoded.Type != event.TypeFileFact {
		t.Fatalf("eventOfRecord(matching file_fact) = (%+v, %v), want decoded file_fact", decoded, ok)
	}

	evts, _, err := run.SessionFactsSince(addr, 0, "")
	if err != nil {
		t.Fatalf("SessionFactsSince: %v", err)
	}
	if len(evts) != 2 || evts[0].Key != "evt-real-in" || evts[1].Key != "evt-real-out" {
		t.Fatalf("SessionFactsSince = %+v, want only real events", evts)
	}
	history, err := run.replayClosedHistory(ctx, addr)
	if err != nil {
		t.Fatalf("replayClosedHistory: %v", err)
	}
	if len(history) != 2 || history[0].Content != "real question" || history[1].Content != "real answer" {
		t.Fatalf("replayClosedHistory = %+v, want only real conversation turns", history)
	}
}

func TestRunCloseCutAwaitsCanceledDeliveryRetryBeforeFlowTeardown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	runCtx, runCancel := context.WithCancel(context.Background())
	retryAcct := &blockingRetryDeliveryAccount{entered: make(chan struct{})}
	var retryExitedBeforeFlowClose atomic.Bool
	flow, err := plugin.NewFlow(plugin.Bundle{
		Name: "teardown-order-probe",
		Close: func(context.Context) error {
			retryExitedBeforeFlowClose.Store(retryAcct.exited.Load())
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	r := &Run{
		ctx:              runCtx,
		cancel:           runCancel,
		retryStop:        make(chan struct{}),
		deliveryConsumer: retryAcct,
		flows:            []*plugin.Flow{flow},
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		_, _ = r.deliveryConsumer.RunDueRetries(r.ctx, time.Now())
	}()
	select {
	case <-retryAcct.entered:
	case <-ctx.Done():
		t.Fatal("delivery retry goroutine did not enter RunDueRetries")
	}

	report, closeErr := r.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(15 * time.Millisecond)})
	if closeErr != nil {
		t.Fatalf("Run.Close err = %v, want nil", closeErr)
	}
	if report.Drained || report.Outcome != agent.CloseCut {
		t.Fatalf("Run.Close report = %+v, want Drained=false Outcome=CloseCut", report)
	}
	if !retryExitedBeforeFlowClose.Load() {
		t.Fatal("closeFlows ran before canceled delivery retry loop exited")
	}
}
