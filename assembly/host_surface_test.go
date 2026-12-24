package assembly

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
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
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task"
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
	overrideOffset int
	overrideRecs   []durable.FactRecord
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
	seedRec := encodedEventFactRecord(t, seedAddr, "evt-rollback-seed", event.TypeExternalInput, model.RoleUser, "index warmup body", nil)
	seedTool := &seedDeclarationTool{
		onDecl: func() {
			if capturedCommitter != nil {
				_, _ = capturedCommitter.CommitFact(ctx, plugin.PendingFact{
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
