package assembly

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/compress"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

// writeThinYAML writes one host document file under a temp root.
func writeThinYAML(t *testing.T, root, body string) string {
	t.Helper()
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// TestBootDocumentNormalizesFeatureMountsAndRejectsUnknownKeys checks explicit plugin mounts and strict document decoding.
func TestBootDocumentNormalizesFeatureMountsAndRejectsUnknownKeys(t *testing.T) {
	root := t.TempDir()
	path := writeThinYAML(t, root, fmt.Sprintf(`entry: user
provider: local
model: model-entry
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:0/v1", api_key_env: TAGENT_TEST_API_KEY }
plugins:
  - compress
  - name: governance
    with:
      risk_rules:
        - { tool: skill_load, level: high, action: audit }
  - name: telemetry
    with:
      otel_enabled: true
agents:
  user:
    model: model-entry
    plugins:
      - name: compress
        with:
          context_window: 4096
      - -meditation
  worker:
    model: model-worker
    plugins:
      - name: governance
        with:
          budget: { max_high_risk: 2 }
`, root))
	rawDecl, err := config.LoadDeclaration(path)
	if err != nil {
		t.Fatalf("load declaration: %v", err)
	}
	decl, _, err := normalizeDeclaration(rawDecl, root)
	if err != nil {
		t.Fatalf("normalizeDeclaration: %v", err)
	}
	top := map[string]config.PluginMount{}
	for _, mount := range decl.Plugins {
		top[mount.Name] = mount
	}
	if len(decl.Plugins) != 3 {
		t.Errorf("top-level mounts = %d, want 3 (compress, governance, telemetry): %+v", len(decl.Plugins), decl.Plugins)
	}
	if _, ok := top["compress"]; !ok {
		t.Errorf("explicit compress mount missing: %+v", decl.Plugins)
	}
	if _, ok := top["governance"]; !ok || top["governance"].With["risk_rules"] == nil {
		t.Errorf("explicit governance mount missing: %+v", top["governance"])
	}
	if _, ok := top["telemetry"]; !ok || top["telemetry"].With["otel_enabled"] != true {
		t.Errorf("explicit telemetry mount missing: %+v", top["telemetry"])
	}
	for _, spec := range decl.Agents {
		if spec.ID == "user" {
			if len(spec.Plugins) != 2 || spec.Plugins[0].Name != "compress" || spec.Plugins[1].Name != "meditation" || !spec.Plugins[1].Disabled {
				t.Errorf("user plugins = %+v, want compress then disabled meditation", spec.Plugins)
			}
		}
		if spec.ID == "worker" {
			if len(spec.Plugins) != 1 || spec.Plugins[0].Name != "governance" || spec.Plugins[0].With["budget"] == nil {
				t.Errorf("worker plugins = %+v, want governance with budget", spec.Plugins)
			}
		}
	}

	unknownPath := writeThinYAML(t, t.TempDir(), "entry: user\nunknown_key: true\n")
	if _, err := config.LoadDeclaration(unknownPath); !errors.Is(err, config.ErrUnknownConfigKey) {
		t.Errorf("unknown key error = %v, want ErrUnknownConfigKey", err)
	}

	dupRoot := t.TempDir()
	dupPath := writeThinYAML(t, dupRoot, fmt.Sprintf(`entry: user
provider: local
model: m
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:0/v1", api_key_env: E }
plugins:
  - name: governance
  - name: governance
agents:
  user:
    model: m
`, dupRoot))
	dupDecl, err := config.LoadDeclaration(dupPath)
	if err != nil {
		t.Fatalf("load duplicate mount document: %v", err)
	}
	if _, err := config.MergePluginMounts(dupDecl.Plugins, nil, 0); !errors.Is(err, config.ErrInvalidPluginMount) {
		t.Errorf("duplicate mount error = %v, want config.ErrInvalidPluginMount", err)
	}
}

// TestBootRefusesUnknownModuleAndReleasesStorageLock checks that a failed module build refuses boot and releases opened resources.
func TestBootRefusesUnknownModuleAndReleasesStorageLock(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	root := t.TempDir()
	storageRoot := filepath.Join(root, "storage")
	base := fmt.Sprintf(`entry: user
provider: local
model: model-entry
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:0/v1", api_key_env: TAGENT_TEST_API_KEY }
`, root)
	path := writeThinYAML(t, root, base+`plugins:
  - missing-module
agents:
  user:
    model: model-entry
    memory: { type: journal, path: "`+storageRoot+`" }
`)
	if _, err := Boot(path); !errors.Is(err, plugin.ErrUnknownModule) {
		t.Fatalf("Boot with unknown module error = %v, want ErrUnknownModule", err)
	}
	writeThinYAML(t, root, base+`plugins:
  - name: compress
    with:
      bogus_param: 1
agents:
  user:
    model: model-entry
    memory: { type: journal, path: "`+storageRoot+`" }
`)
	if _, err := Boot(path); !errors.Is(err, compress.ErrInvalidParams) {
		t.Fatalf("Boot with invalid module params error = %v, want compress.ErrInvalidParams", err)
	}
	writeThinYAML(t, root, base+`agents:
  user:
    model: model-entry
    memory: { type: journal, path: "`+storageRoot+`" }
`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	host, err := Boot(path)
	if err != nil {
		t.Fatalf("valid Boot after failed boots failed: %v", err)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	again, err := Boot(path)
	if err != nil {
		t.Fatalf("second valid Boot after Close failed: %v", err)
	}
	if err := again.Close(ctx); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}

	autoDecl := &config.Declaration{
		Entry:   "main",
		Plugins: []config.PluginMount{{Name: "approval"}},
		Agents: []config.AgentSpec{
			{ID: "main", Model: "surface-model", ContextWindow: 4000},
			{ID: "helper", Model: "surface-model", Plugins: []config.PluginMount{{Name: "approval", Disabled: true}}},
		},
	}
	autoRun, err := Assemble(ctx, autoDecl, map[event.AgentID]NativeAgent{
		"main":   {Model: surfaceModel{}},
		"helper": {Model: surfaceModel{}},
	}, WithSender(&surfaceSender{}))
	if err != nil {
		t.Fatalf("Assemble auto compress + singleton consumers: %v", err)
	}
	names := map[string]int{}
	for _, c := range autoRun.checkpoint.Consumers() {
		names[c.Name()]++
	}
	if names["compress@main"] != 0 || names["compress@helper"] != 0 {
		t.Errorf("compress stateful consumer registrations = %v, want 0", names)
	}
	mainDiag, diagErr := autoRun.combinedFlows["main"].Diagnostics(ctx)
	if diagErr != nil {
		t.Fatalf("main flow Diagnostics failed: %v", diagErr)
	}
	if _, hasCompress := mainDiag["compress"]; !hasCompress {
		t.Errorf("main flow diagnostics = %v, want auto-mounted compress window", mainDiag)
	}
	if names["approval"] != 1 || names["approval@main"] != 0 || names["approval@helper"] != 0 {
		t.Errorf("approval consumer registrations = %v, want canonical singleton once", names)
	}
	if names["delivery"] != 1 || names["delivery@main"] != 0 || names["delivery@helper"] != 0 {
		t.Errorf("delivery consumer registrations = %v, want canonical singleton once", names)
	}
	if autoRun.Approvals() == nil {
		t.Errorf("autoRun.Approvals() = nil, want non-nil shared manager")
	}
	hookCalled := false
	hookFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "agent-delivery-hook",
		DeliveryHooks: []plugin.DeliveryHook{
			func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				hookCalled = true
				return in, plugin.Deny("blocked by agent hook", "agent.rule"), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow agent delivery hook: %v", err)
	}
	autoRun.combinedFlows["helper"] = hookFlow
	if outcome, _ := autoRun.deliveryConsumer.Deliver(ctx, "obl-agent-hook", plugin.DeliveryPayload{
		Target:  event.Address{AgentID: "helper", SessionID: "s1"},
		Content: "should block",
	}); outcome != delivery.OutcomeRefused || !hookCalled {
		t.Errorf("per-agent delivery hook = (outcome=%d, called=%v), want refused and called", outcome, hookCalled)
	}
	if _, err := autoRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("close autoRun: %v", err)
	}
}

type spyScopedCommitter struct {
	mu      sync.Mutex
	allowed event.AgentID
	store   durable.FactStore
	targets []event.Address
}

func (s *spyScopedCommitter) CommitFact(ctx context.Context, fact plugin.PendingFact) (plugin.CommittedFact, error) {
	if s.allowed != "" && fact.Target.IsComplete() && fact.Target.AgentID != s.allowed {
		return plugin.CommittedFact{}, fmt.Errorf("%w: agent %q", plugin.ErrScopeUnauthorized, fact.Target.AgentID)
	}
	s.mu.Lock()
	s.targets = append(s.targets, fact.Target)
	s.mu.Unlock()
	if s.store != nil {
		scope := durable.Framework()
		if fact.Target.IsComplete() {
			scope = durable.Session(fact.Target)
		}
		res, err := s.store.AppendCommitted(ctx, scope, durable.FactRecord{
			Header: durable.FactHeader{
				ID:        fact.ID,
				Scope:     scope,
				Timestamp: time.Now().UTC(),
				Type:      fact.Type,
				BodyLen:   int64(len(fact.Body)),
				Summary:   fact.Summary,
			},
			Body: fact.Body,
		})
		if err != nil {
			return plugin.CommittedFact{}, err
		}
		return plugin.CommittedFact{ID: res[0].Header.ID, Seq: res[0].Header.Seq, Type: fact.Type, Body: fact.Body}, nil
	}
	return plugin.CommittedFact{ID: fact.ID, Type: fact.Type, Body: fact.Body}, nil
}

func (s *spyScopedCommitter) snapshot() []event.Address {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]event.Address(nil), s.targets...)
}

type stubStatefulConsumer struct {
	name string
}

func (c *stubStatefulConsumer) Name() string { return c.name }

func (c *stubStatefulConsumer) Apply(context.Context, event.Address, plugin.CommittedFact) error {
	return nil
}

func (c *stubStatefulConsumer) Snapshot(context.Context, event.Address) ([]byte, error) {
	return []byte("{}"), nil
}

func (c *stubStatefulConsumer) Restore(context.Context, event.Address, []byte) error {
	return nil
}

func TestSharedDeliveryAndApprovalModuleCommitterRouting(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()

	cAlpha := &spyScopedCommitter{allowed: "alpha", store: store}
	router := &routedDeliveryCommitter{byAgent: map[event.AgentID]plugin.ScopedFactCommitter{}}
	router.bind("", cAlpha)
	router.bind("alpha", nil)
	if _, err := router.CommitFact(ctx, plugin.PendingFact{
		ID:     "unbound-alpha",
		Target: event.Address{AgentID: "alpha", SessionID: "s1"},
		Type:   "delivery.settlement",
		Body:   []byte(`{}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("unbound routed CommitFact err = %v, want ErrScopeUnauthorized", err)
	}
	router.bind("alpha", cAlpha)
	if _, err := router.CommitFact(ctx, plugin.PendingFact{
		ID:     "bound-alpha",
		Target: event.Address{AgentID: "alpha", SessionID: "s1"},
		Type:   "delivery.settlement",
		Body:   []byte(`{}`),
	}); err != nil {
		t.Fatalf("bound routed CommitFact err = %v, want nil", err)
	}
	if got := cAlpha.snapshot(); len(got) != 1 || got[0].AgentID != "alpha" {
		t.Fatalf("cAlpha targets = %+v, want 1 alpha commit", got)
	}

	cModA := &spyScopedCommitter{allowed: "alpha", store: store}
	cModB := &spyScopedCommitter{allowed: "beta", store: store}
	sender := &surfaceSender{}
	mod := sharedDeliveryModule(store, sender)
	b1, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "alpha", Committer: cModA}, nil)
	if err != nil {
		t.Fatalf("sharedDeliveryModule first build: %v", err)
	}
	b2, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "beta", Committer: cModB}, nil)
	if err != nil {
		t.Fatalf("sharedDeliveryModule second build: %v", err)
	}
	if len(b1.Consumers) != 1 || len(b2.Consumers) != 1 || b1.Consumers[0] != b2.Consumers[0] {
		t.Fatalf("shared delivery consumers did not converge")
	}
	account := b1.Consumers[0].(deliveryAccount)
	addrA := event.Address{AgentID: "alpha", SessionID: "s1"}
	addrB := event.Address{AgentID: "beta", SessionID: "s2"}
	if outcome, cause := account.Deliver(ctx, "obl-a", plugin.DeliveryPayload{Target: addrA, Content: "hello-a"}); outcome != delivery.OutcomeSent {
		t.Fatalf("Deliver alpha = (%d, %q), want sent", outcome, cause)
	}
	if outcome, cause := account.Deliver(ctx, "obl-b", plugin.DeliveryPayload{Target: addrB, Content: "hello-b"}); outcome != delivery.OutcomeSent {
		t.Fatalf("Deliver beta = (%d, %q), want sent", outcome, cause)
	}
	gotA := cModA.snapshot()
	gotB := cModB.snapshot()
	if len(gotA) == 0 || gotA[0] != addrA {
		t.Fatalf("alpha committer commits = %+v, want %+v", gotA, addrA)
	}
	if len(gotB) == 0 || gotB[0] != addrB {
		t.Fatalf("beta committer commits = %+v, want %+v", gotB, addrB)
	}

	var modCommitCount int
	modCommitFn := func(commitCtx context.Context, rec durable.FactRecord) (durable.CommittedFact, error) {
		modCommitCount++
		res, err := store.AppendCommitted(commitCtx, rec.Header.Scope, rec)
		if err != nil {
			return durable.CommittedFact{}, err
		}
		return res[0], nil
	}
	aprBundle, err := approvalModule(store, nil, modCommitFn).Build(ctx, plugin.ModuleEnv{AgentID: "alpha"}, nil)
	if err != nil {
		t.Fatalf("approvalModule Build: %v", err)
	}
	aprMgr := aprBundle.Consumers[0].(*approval.ApprovalManager)
	if _, err := aprMgr.RequestIn(ctx, addrA, "apr-mod-1", "exec_run", []byte(`{}`), "high", "r1", "need"); err != nil {
		t.Fatalf("approvalModule RequestIn: %v", err)
	}
	if modCommitCount == 0 {
		t.Fatal("approvalModule did not wire committer into newly built ApprovalManager")
	}

	var sharedCommitCount int
	sharedCommitFn := func(commitCtx context.Context, rec durable.FactRecord) (durable.CommittedFact, error) {
		sharedCommitCount++
		res, err := store.AppendCommitted(commitCtx, rec.Header.Scope, rec)
		if err != nil {
			return durable.CommittedFact{}, err
		}
		return res[0], nil
	}
	provided := approval.NewApprovalManager(time.Minute, approval.WithApprovalStore(store))
	gotMgr, err := sharedApprovalManager(store, provided, nil, nil, sharedCommitFn)
	if err != nil || gotMgr != provided {
		t.Fatalf("sharedApprovalManager(provided) = (%p, %v), want (%p, nil)", gotMgr, err, provided)
	}
	if _, err := provided.RequestIn(ctx, addrA, "apr-shared-1", "exec_run", []byte(`{}`), "high", "r2", "need"); err != nil {
		t.Fatalf("provided ApprovalManager RequestIn: %v", err)
	}
	if sharedCommitCount == 0 {
		t.Fatal("sharedApprovalManager did not bind committer onto provided ApprovalManager")
	}
}

func TestAssemblePluginMountingBackgroundScopingRollbackAndConsumers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	errClose := errors.New("close-bundle-boom")
	errBuild := errors.New("build-bundle-boom")
	singleDecl := &config.Declaration{
		Entry:   "solo",
		Plugins: []config.PluginMount{{Name: "rb-ok"}, {Name: "rb-fail"}},
		Agents:  []config.AgentSpec{{ID: "solo", Model: "surface-model"}},
	}
	rbOk := plugin.ModuleFunc{
		ModuleName: "rb-ok",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:  "rb-ok",
				Close: func(context.Context) error { return errClose },
			}, nil
		},
	}
	rbFail := plugin.ModuleFunc{
		ModuleName: "rb-fail",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{}, errBuild
		},
	}
	_, err := Assemble(ctx, singleDecl, map[event.AgentID]NativeAgent{
		"solo": {Model: surfaceModel{}},
	}, WithModules(rbOk, rbFail))
	if !errors.Is(err, errBuild) || !errors.Is(err, errClose) || !strings.Contains(err.Error(), "plugin: close bundle") {
		t.Fatalf("single-agent top-level BuildAll rollback err = %v, want wrapped errBuild + plugin: close bundle errClose", err)
	}

	slowClosed := false
	slowOk := plugin.ModuleFunc{
		ModuleName: "slow-ok",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:  "slow-ok",
				Close: func(context.Context) error { slowClosed = true; return nil },
			}, nil
		},
	}
	slowDecl := &config.Declaration{
		Entry:   "main",
		Plugins: []config.PluginMount{{Name: "slow-ok"}, {Name: "rb-fail"}},
		Agents: []config.AgentSpec{
			{ID: "main", Model: "surface-model"},
			{ID: "worker", Model: "surface-model"},
		},
	}
	if _, err := Assemble(ctx, slowDecl, map[event.AgentID]NativeAgent{
		"main":   {Model: surfaceModel{}},
		"worker": {Model: surfaceModel{}},
	}, WithModules(slowOk, rbFail)); !errors.Is(err, errBuild) || !slowClosed {
		t.Fatalf("multi-agent slow rollback = (err=%v, closed=%v), want errBuild and closed=true", err, slowClosed)
	}

	sharedConsumer := &stubStatefulConsumer{name: "shared-c"}
	topBgMod := plugin.ModuleFunc{
		ModuleName: "top-bg",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:               "top-bg",
				BackgroundSessions: []event.SessionID{"bg-top"},
				Diagnostics:        func(context.Context) (any, error) { return "bg-active", nil },
			}, nil
		},
	}
	commonMod := plugin.ModuleFunc{
		ModuleName: "common-mod",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:        "common-mod",
				Diagnostics: func(context.Context) (any, error) { return "common-active", nil },
			}, nil
		},
	}
	sharedCMod := plugin.ModuleFunc{
		ModuleName: "shared-c-mod",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:      "shared-c-mod",
				Consumers: []plugin.StatefulConsumer{sharedConsumer},
			}, nil
		},
	}
	localCMod := plugin.ModuleFunc{
		ModuleName: "local-c-mod",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:      "local-c-mod",
				Consumers: []plugin.StatefulConsumer{&stubStatefulConsumer{name: "local-c"}},
			}, nil
		},
	}
	optMod := plugin.ModuleFunc{
		ModuleName: "opt-mod",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{Name: "opt-mod"}, nil
		},
	}
	multiDecl := &config.Declaration{
		Entry: "main",
		Plugins: []config.PluginMount{
			{Name: "top-bg"},
			{Name: "common-mod"},
			{Name: "shared-c-mod"},
			{Name: "local-c-mod"},
			{Name: "opt-mod"},
		},
		Agents: []config.AgentSpec{
			{ID: "main", Model: "surface-model"},
			{ID: "worker", Model: "surface-model", Plugins: []config.PluginMount{{Name: "opt-mod", Disabled: true}}},
			{ID: "explicit", Model: "surface-model", Plugins: []config.PluginMount{{Name: "top-bg"}}},
		},
	}
	multiRun, err := Assemble(ctx, multiDecl, map[event.AgentID]NativeAgent{
		"main":     {Model: surfaceModel{}},
		"worker":   {Model: surfaceModel{}},
		"explicit": {Model: surfaceModel{}},
	}, WithModules(topBgMod, commonMod, sharedCMod, localCMod, optMod))
	if err != nil {
		t.Fatalf("Assemble multi-agent background/consumer run: %v", err)
	}
	defer func() { _, _ = multiRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	if !multiRun.reflectionSessions[event.Address{AgentID: "main", SessionID: "bg-top"}] {
		t.Fatal("entry agent missing top-level background session")
	}
	if multiRun.reflectionSessions[event.Address{AgentID: "worker", SessionID: "bg-top"}] {
		t.Fatal("non-entry agent inherited top-level background session without explicit mount")
	}
	if !multiRun.reflectionSessions[event.Address{AgentID: "explicit", SessionID: "bg-top"}] {
		t.Fatal("explicit non-entry agent lost its explicitly mounted background session")
	}
	mainDiag, err := multiRun.combinedFlows["main"].Diagnostics(ctx)
	if err != nil || mainDiag["top-bg"] != "bg-active" || mainDiag["common-mod"] != "common-active" {
		t.Fatalf("main diagnostics = (%+v, %v), want top-bg and common-mod", mainDiag, err)
	}
	workerDiag, err := multiRun.combinedFlows["worker"].Diagnostics(ctx)
	if err != nil || workerDiag["top-bg"] != nil || workerDiag["common-mod"] != "common-active" {
		t.Fatalf("worker diagnostics = (%+v, %v), want common-mod without top-bg", workerDiag, err)
	}
	explicitDiag, err := multiRun.combinedFlows["explicit"].Diagnostics(ctx)
	if err != nil || explicitDiag["top-bg"] != "bg-active" || explicitDiag["common-mod"] != "common-active" {
		t.Fatalf("explicit diagnostics = (%+v, %v), want top-bg and common-mod", explicitDiag, err)
	}

	consumerCounts := map[string]int{}
	for _, c := range multiRun.checkpoint.Consumers() {
		consumerCounts[c.Name()]++
	}
	if consumerCounts["shared-c"] != 1 || consumerCounts["shared-c@main"] != 0 || consumerCounts["shared-c@worker"] != 0 {
		t.Fatalf("shared consumer registrations = %+v, want canonical shared-c once", consumerCounts)
	}
	if consumerCounts["local-c@main"] != 1 || consumerCounts["local-c@worker"] != 1 || consumerCounts["local-c@explicit"] != 1 {
		t.Fatalf("per-agent consumer registrations = %+v, want local-c@<agent> for each agent", consumerCounts)
	}

	var soloEnv plugin.ModuleEnv
	soloMod := plugin.ModuleFunc{
		ModuleName: "solo-deliver",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, _ map[string]any) (plugin.Bundle, error) {
			soloEnv = env
			return plugin.Bundle{Name: "solo-deliver"}, nil
		},
	}
	soloDeliverDecl := &config.Declaration{
		Entry: "observer",
		Agents: []config.AgentSpec{
			{
				ID:    "observer",
				Model: "surface-model",
				Plugins: []config.PluginMount{{
					Name: "solo-deliver",
					With: map[string]any{"deliver_to": []any{" worker ", "", 7}},
				}},
			},
			{ID: "worker", Model: "surface-model"},
		},
	}
	soloRun, err := Assemble(ctx, soloDeliverDecl, map[event.AgentID]NativeAgent{
		"observer": {Model: surfaceModel{}},
		"worker":   {Model: surfaceModel{}},
	}, WithModules(soloMod))
	if err != nil {
		t.Fatalf("Assemble solo deliver_to run: %v", err)
	}
	defer func() { _, _ = soloRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()
	if err := soloEnv.Waker.Wake(ctx, plugin.WakeInput{
		Target:        event.Address{AgentID: "worker", SessionID: "w-1"},
		TriggerSource: "solo-deliver",
		Prompt:        "wake-solo",
	}); err != nil {
		t.Fatalf("solo deliver_to Waker.Wake err = %v, want nil", err)
	}
	parsedList := stringListParam([]any{" alpha ", "", "  ", 42, "beta"})
	if len(parsedList) != 2 || parsedList[0] != "alpha" || parsedList[1] != "beta" {
		t.Fatalf("stringListParam([]any) = %+v, want [alpha beta]", parsedList)
	}
}
