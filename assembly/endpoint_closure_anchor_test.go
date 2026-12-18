package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/features/telemetry"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

type anchorWireRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	} `json:"messages"`
}

type anchorSender struct {
	mu   sync.Mutex
	sent []string
}

func (s *anchorSender) Send(_ context.Context, _ event.Address, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, content)
	return nil
}

func (s *anchorSender) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

type anchorSlowModel struct {
	url string
}

func (m *anchorSlowModel) Info() model.Info { return model.Info{Name: "anchor-slow-model"} }

func (m *anchorSlowModel) GenerateContent(_ context.Context, _ *model.Request) (<-chan *model.Response, error) {
	resp, err := http.Get(m.url)
	if err != nil {
		return nil, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "released"}}},
		Done:    true,
	}
	close(ch)
	return ch, nil
}

func anchorModulesMap(t *testing.T, report DiagnosticReport) (map[string]any, bool) {
	t.Helper()
	return report.Modules, report.Modules != nil
}

func anchorVerifyASTCleanliness(t *testing.T) {
	t.Helper()
	repoRoot := filepath.Clean("..")
	fset := token.NewFileSet()

	scanDir := func(relDir string, check func(file string, node ast.Node)) {
		dir := filepath.Join(repoRoot, filepath.FromSlash(relDir))
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Errorf("read %s: %v", dir, err)
			return
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			full := filepath.Join(dir, name)
			parsed, err := parser.ParseFile(fset, full, nil, 0)
			if err != nil {
				t.Errorf("parse %s: %v", full, err)
				continue
			}
			ast.Inspect(parsed, func(node ast.Node) bool {
				check(filepath.ToSlash(filepath.Join(relDir, name)), node)
				return true
			})
		}
	}

	scanDir("runtime/agent", func(file string, node ast.Node) {
		switch typed := node.(type) {
		case *ast.TypeSpec:
			if typed.Name.Name == "Capture" {
				t.Errorf("%s declares Capture type", file)
			}
		case *ast.FuncDecl:
			if typed.Name != nil && typed.Name.Name == "SetCapture" {
				t.Errorf("%s declares SetCapture method", file)
			}
		}
	})

	scanDir("assembly", func(file string, node ast.Node) {
		switch typed := node.(type) {
		case *ast.FuncDecl:
			if typed.Name != nil && (typed.Name.Name == "openTrajectoryCapture" || typed.Name.Name == "rlMountParams") {
				t.Errorf("%s declares %s", file, typed.Name.Name)
			}
		case *ast.TypeAssertExpr:
			star, isStar := typed.Type.(*ast.StarExpr)
			if !isStar {
				return
			}
			sel, isSel := star.X.(*ast.SelectorExpr)
			if !isSel {
				return
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "delivery" && sel.Sel.Name == "Consumer" {
				t.Errorf("%s asserts concrete *delivery.Consumer", file)
			}
		}
	})

	scanDir("features/rl", func(file string, node ast.Node) {
		switch typed := node.(type) {
		case *ast.TypeSpec:
			if typed.Name.Name == "CaptureAdapter" {
				t.Errorf("%s declares CaptureAdapter", file)
			}
		case *ast.FuncDecl:
			if typed.Name != nil && typed.Name.Name == "NewCaptureAdapter" {
				t.Errorf("%s declares NewCaptureAdapter", file)
			}
		case *ast.ValueSpec:
			for _, ident := range typed.Names {
				if ident.Name == "CaptureMetaKey" {
					t.Errorf("%s declares CaptureMetaKey", file)
				}
			}
		}
	})

	scanDir("api/config", func(file string, node ast.Node) {
		if typed, ok := node.(*ast.TypeSpec); ok {
			if typed.Name.Name == "MeditationSpec" || typed.Name.Name == "TelemetrySpec" {
				t.Errorf("%s declares %s", file, typed.Name.Name)
			}
		}
	})
}

func anchorPrepareGenericDiagnosticsAndCrossLayerHoldFixture(t *testing.T) (string, *approval.ApprovalManager, *anchorSender) {
	t.Helper()
	root := t.TempDir()
	storeDir := filepath.Join(root, "store")
	rlDir := filepath.Join(root, "rl")
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("secret-note"), 0o644); err != nil {
		t.Fatalf("write note.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "reflect.md"), []byte("reflect on user turns"), 0o644); err != nil {
		t.Fatalf("write reflect.md: %v", err)
	}

	var toolCallOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req anchorWireRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		hasToolMsg := false
		isUserTurn := false
		for _, msg := range req.Messages {
			if msg.Role == "tool" {
				hasToolMsg = true
			}
			if text, ok := msg.Content.(string); ok && msg.Role == "user" && text == "check cross-layer hold" {
				isUserTurn = true
			}
		}
		emitTool := false
		if isUserTurn && !hasToolMsg {
			toolCallOnce.Do(func() { emitTool = true })
		}
		if emitTool {
			args, _ := json.Marshal(`{"path":"note.txt"}`)
			fmt.Fprintf(w, `{"id":"c9-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call-1","type":"function","function":{"name":"read_file","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(args))
			return
		}
		fmt.Fprint(w, `{"id":"c9-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"c9-ok"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)

	cfgPath := filepath.Join(root, "tagent.yaml")
	doc := fmt.Sprintf(`entry: main
provider: local
model: model-main
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
plugins:
  - name: governance
    with:
      risk_rules:
        - tool: read_file
          level: high
          action: hold
          reason: requires operator signoff
  - name: telemetry
  - name: meditation
    with:
      interval: 10ms
      min_gap: 1ms
      prompt_file: reflect.md
  - name: rl
    with:
      output_dir: %q
agents:
  main:
    memory:
      type: journal
      path: %q
    file:
      base_dir: %q
    tools:
      - { kind: tool, id: read_file }
    plugins:
      - name: approval
`, root, srv.URL+"/v1", rlDir, storeDir, root)
	if err := os.WriteFile(cfgPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}
	approvals := approval.NewApprovalManager("", time.Hour)
	return cfgPath, approvals, &anchorSender{}
}

func anchorVerifyGenericDiagnosticsAndCrossLayerHold(t *testing.T, ctx context.Context, host *Host, approvals *approval.ApprovalManager) {
	t.Helper()
	reportType := reflect.TypeOf(DiagnosticReport{})
	for _, removed := range []string{"Reflection", "Training", "Telemetry"} {
		if _, exists := reportType.FieldByName(removed); exists {
			t.Errorf("DiagnosticReport still exposes feature-specific field %s", removed)
		}
	}
	modulesField, hasModules := reportType.FieldByName("Modules")
	if !hasModules || modulesField.Type != reflect.TypeOf(map[string]any{}) {
		t.Errorf("DiagnosticReport missing generic Modules map[string]any field")
	}

	addr := event.Address{AgentID: "main", SessionID: "session-c9"}
	turn, err := host.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-c9-hold",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "check cross-layer hold"}},
	})
	if err != nil {
		t.Fatalf("Invoke cross-layer hold failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Errorf("turn terminal = %v, want completed", turn.Terminal)
	}
	if pending := approvals.Pending(); len(pending) != 1 {
		t.Errorf("cross-layer top-governance + agent-approval Pending() = %d, want 1 ticket", len(pending))
	}

	report, err := host.Run().Diagnostics(ctx, query.ListFilter{
		Scope: query.AuthorizationScope{Agents: []event.AgentID{"main"}, Sessions: []event.Address{addr}},
	}, DiagnosticSwitches{})
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	modules, ok := anchorModulesMap(t, report)
	if !ok || modules == nil {
		t.Errorf("DiagnosticReport.Modules unavailable or nil")
	} else {
		for _, name := range []string{"telemetry", "rl", "meditation", "governance"} {
			if _, exists := modules[name]; !exists {
				t.Errorf("DiagnosticReport.Modules missing mounted module %q (got keys: %v)", name, modules)
			}
		}
		if tel, ok := modules["telemetry"].(telemetry.DiagnosticsSnapshot); !ok || !tel.Observer {
			t.Errorf("telemetry diagnostics = %#v, want telemetry.DiagnosticsSnapshot with Observer=true", modules["telemetry"])
		}
		if rlDiag, ok := modules["rl"].(rl.DiagnosticsSnapshot); !ok || rlDiag.Decisions == 0 {
			t.Errorf("rl diagnostics = %#v, want rl.DiagnosticsSnapshot with Decisions>0", modules["rl"])
		}
		if medDiag, ok := modules["meditation"].(meditation.DiagnosticsSnapshot); !ok || !medDiag.Wired {
			t.Errorf("meditation diagnostics = %#v, want meditation.DiagnosticsSnapshot with Wired=true", modules["meditation"])
		}
		if govDiag, ok := modules["governance"].(governance.DiagnosticsSnapshot); !ok || govDiag.RuleCount == 0 {
			t.Errorf("governance diagnostics = %#v, want governance.DiagnosticsSnapshot with RuleCount>0", modules["governance"])
		}
	}

	memDecl := &config.Declaration{
		Entry:  "main",
		Agents: []config.AgentSpec{{ID: "main", Model: "surface-model"}},
	}
	memRun, err := Assemble(ctx, memDecl, map[event.AgentID]NativeAgent{
		event.AgentID("main"): {Model: surfaceModel{}},
	})
	if err != nil {
		t.Fatalf("Assemble cache-bound run failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = memRun.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	})

	const cacheProbeCount = 4150
	cacheAddr := event.Address{AgentID: "main", SessionID: "session-cache-bound"}
	firstKey := event.EventID("cache-evict-0")
	for i := 0; i < cacheProbeCount; i++ {
		evt := event.Event{
			Key:       event.EventID(fmt.Sprintf("cache-evict-%d", i)),
			Type:      event.TypeExternalInput,
			Timestamp: time.Now().UTC(),
			Message:   model.Message{Role: model.RoleUser, Content: fmt.Sprintf("probe-%d", i)},
			Owner:     cacheAddr,
			Source:    cacheAddr,
			Target:    cacheAddr,
		}
		if _, err := memRun.commitEvent(ctx, evt, durable.Session(cacheAddr)); err != nil {
			t.Fatalf("commitEvent probe %d failed: %v", i, err)
		}
	}
	memRun.mu.Lock()
	cachedLen := len(memRun.events)
	_, stillInCache := memRun.events[firstKey]
	memRun.mu.Unlock()
	if cachedLen > 4096 {
		t.Errorf("Run.events cached len = %d after %d commits, want bounded <= 4096", cachedLen, cacheProbeCount)
	}
	if stillInCache {
		t.Errorf("oldest event %s still resident in Run.events cache, want FIFO eviction", firstKey)
	}
	evicted, err := memRun.CommittedEvent(ctx, firstKey)
	if err != nil || evicted.Key != firstKey {
		t.Errorf("CommittedEvent(%s) after cache eviction = (%+v, %v), want store fallback read", firstKey, evicted, err)
	}
}

func anchorVerifyGracefulDrainAndRestart(t *testing.T, ctx context.Context) {
	t.Helper()
	arrived := make(chan struct{})
	var arrivedOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrivedOnce.Do(func() { close(arrived) })
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"drain-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"drained-reply"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	storeDir := filepath.Join(root, "journal-store")
	cfgPath := filepath.Join(root, "tagent.yaml")
	doc := fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
agents:
  main:
    memory:
      type: journal
      path: %q
`, srv.URL+"/v1", storeDir)
	if err := os.WriteFile(cfgPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write drain config: %v", err)
	}

	sender := &anchorSender{}
	host, err := Boot(cfgPath, WithSender(sender))
	if err != nil {
		t.Fatalf("Boot drain host failed: %v", err)
	}
	addr := event.Address{AgentID: "main", SessionID: "session-drain-c9"}
	type invokeRes struct {
		turn agent.Turn
		err  error
	}
	invCh := make(chan invokeRes, 1)
	go func() {
		turn, err := host.Invoke(ctx, InvokeRequest{
			InvocationID: "inv-drain-c9",
			Address:      addr,
			Input:        []model.Message{{Role: model.RoleUser, Content: "complete before close"}},
		})
		invCh <- invokeRes{turn: turn, err: err}
	}()

	select {
	case <-arrived:
	case <-time.After(3 * time.Second):
		t.Fatalf("in-flight invoke did not reach provider")
	}

	report, err := host.Quiesce(ctx, agent.CloseRequest{Timeout: time.Now().Add(2 * time.Second)})
	if err != nil {
		t.Errorf("Quiesce failed: %v", err)
	}
	if !report.Drained || report.Outcome != agent.CloseQuiesced {
		t.Errorf("Quiesce report = %+v, want Drained=true Outcome=CloseQuiesced", report)
	}
	invOut := <-invCh
	if invOut.err != nil || invOut.turn.Terminal != model.KindCompleted {
		t.Errorf("in-flight invoke = (%+v, %v), want completed turn", invOut.turn, invOut.err)
	}
	if delivered := sender.snapshot(); len(delivered) != 1 || delivered[0] != "drained-reply" {
		t.Errorf("delivered = %v, want [drained-reply]", delivered)
	}

	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: storeDir})
	if err != nil {
		t.Fatalf("reopen store read-only after Quiesce: %v", err)
	}
	hasCheckpoint := func(scope durable.Scope) bool {
		records, scanErr := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scope})
		if scanErr != nil {
			return false
		}
		for _, rec := range records {
			if rec.Header.Type == event.TypeCheckpoint {
				return true
			}
		}
		return false
	}
	if !hasCheckpoint(durable.Framework()) {
		t.Errorf("shutdown checkpoint missing for durable.Framework()")
	}
	if !hasCheckpoint(durable.Session(addr)) {
		t.Errorf("shutdown checkpoint missing for touched session %s", durable.Session(addr))
	}
	_ = tier.Close()

	restarted, err := Boot(cfgPath, WithSender(&anchorSender{}))
	if err != nil {
		t.Fatalf("restart Boot over %s failed (root write lock leaked?): %v", storeDir, err)
	}
	restoredFacts := restarted.Run().SessionFacts(addr)
	if len(restoredFacts) == 0 {
		t.Errorf("restarted host restored 0 facts for %+v", addr)
	}
	if err := restarted.Close(ctx); err != nil {
		t.Errorf("restarted host Close failed: %v", err)
	}
}

func anchorVerifyStuckCloseCut(t *testing.T, ctx context.Context) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enteredOnce.Do(func() { close(entered) })
		<-release
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	decl := &config.Declaration{
		Entry:  "main",
		Agents: []config.AgentSpec{{ID: "main", Model: "anchor-slow-model"}},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		event.AgentID("main"): {Model: &anchorSlowModel{url: slowServer.URL}},
	})
	if err != nil {
		releaseOnce.Do(func() { close(release) })
		slowServer.Close()
		t.Fatalf("Assemble slow run: %v", err)
	}

	invokeDone := make(chan struct{})
	type closeRes struct {
		report agent.DrainReport
		err    error
	}
	closeCh := make(chan closeRes, 1)
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		select {
		case <-invokeDone:
		case <-time.After(2 * time.Second):
		}
		select {
		case <-closeCh:
		case <-time.After(2 * time.Second):
		}
		slowServer.Close()
	})

	go func() {
		defer close(invokeDone)
		_, _ = run.Invoke(ctx, InvokeRequest{
			InvocationID: "inv-stuck-c9",
			Address:      event.Address{AgentID: "main", SessionID: "session-stuck"},
			Input:        []model.Message{{Role: model.RoleUser, Content: "stuck stream"}},
		})
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatalf("stuck stream did not enter upstream handler")
	}

	go func() {
		rep, err := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(50 * time.Millisecond)})
		closeCh <- closeRes{report: rep, err: err}
	}()

	select {
	case res := <-closeCh:
		if res.err != nil {
			t.Errorf("Run.Close on stuck stream returned err = %v, want nil", res.err)
		}
		if res.report.Drained || res.report.Outcome != agent.CloseCut {
			t.Errorf("Run.Close on stuck stream report = %+v, want Drained=false Outcome=CloseCut", res.report)
		}
	case <-time.After(450 * time.Millisecond):
		t.Errorf("Run.Close hung past its drain deadline")
	}
}

// TestZeroCompatAssemblyGenericDiagnosticsAndTrueGracefulClose checks C9 host closure invariants.
func TestZeroCompatAssemblyGenericDiagnosticsAndTrueGracefulClose(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	anchorVerifyASTCleanliness(t)
	cfgPath, approvals, sender := anchorPrepareGenericDiagnosticsAndCrossLayerHoldFixture(t)
	host, err := Boot(cfgPath, WithApprovals(approvals), WithSender(sender))
	if err != nil {
		t.Fatalf("Boot standard plugins host failed: %v", err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	anchorVerifyGenericDiagnosticsAndCrossLayerHold(t, ctx, host, approvals)
	anchorVerifyGracefulDrainAndRestart(t, ctx)
	anchorVerifyStuckCloseCut(t, ctx)
}

// TestHostBootRefusesRemovedFeatureSectionsBeforeWorkspaceCreation checks strict refusal of removed sections.
func TestHostBootRefusesRemovedFeatureSectionsBeforeWorkspaceCreation(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cases := []struct {
		name  string
		build func(storePath string) string
	}{
		{
			name: "top-level-storage",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:1/v1", api_key_env: TAGENT_TEST_API_KEY }
storage:
  type: journal
  root: %q
agents:
  main: {}
`, storePath)
			},
		},
		{
			name: "top-level-governance",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:1/v1", api_key_env: TAGENT_TEST_API_KEY }
governance:
  risk_rules:
    - { tool: read_file, level: high }
agents:
  main:
    memory:
      type: journal
      path: %q
`, storePath)
			},
		},
		{
			name: "top-level-telemetry",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:1/v1", api_key_env: TAGENT_TEST_API_KEY }
telemetry:
  otel_enabled: true
agents:
  main:
    memory:
      type: journal
      path: %q
`, storePath)
			},
		},
		{
			name: "top-level-meditation",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:1/v1", api_key_env: TAGENT_TEST_API_KEY }
meditation:
  enabled: true
  interval: 10m
agents:
  main:
    memory:
      type: journal
      path: %q
`, storePath)
			},
		},
		{
			name: "agent-meditation",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:1/v1", api_key_env: TAGENT_TEST_API_KEY }
agents:
  main:
    memory:
      type: journal
      path: %q
    meditation:
      enabled: true
      interval: 10m
`, storePath)
			},
		},
		{
			name: "agent-governance",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:1/v1", api_key_env: TAGENT_TEST_API_KEY }
agents:
  main:
    memory:
      type: journal
      path: %q
    governance:
      risk_rules:
        - { tool: read_file, level: high }
`, storePath)
			},
		},
		{
			name: "agent-telemetry",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:1/v1", api_key_env: TAGENT_TEST_API_KEY }
agents:
  main:
    memory:
      type: journal
      path: %q
    telemetry:
      otel_enabled: true
`, storePath)
			},
		},
	}

	for _, tc := range cases {
		root := t.TempDir()
		storePath := filepath.Join(root, "uncreated-store")
		cfgPath := filepath.Join(root, "tagent.yaml")
		if err := os.WriteFile(cfgPath, []byte(tc.build(storePath)), 0o644); err != nil {
			t.Fatalf("%s: write config: %v", tc.name, err)
		}
		booted, err := Boot(cfgPath)
		if err == nil {
			_ = booted.Close(ctx)
			t.Errorf("%s: Boot accepted retired section without error", tc.name)
			continue
		}
		if !errors.Is(err, config.ErrUnknownConfigKey) {
			t.Errorf("%s: Boot error = %v, want ErrUnknownConfigKey", tc.name, err)
		}
		if _, statErr := os.Stat(storePath); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s: Boot created workspace directory %s despite refusal (stat err=%v)", tc.name, storePath, statErr)
		}
	}

	var decl config.Declaration
	err := config.DecodeStrict("meditation.yaml", []byte("entry: main\nagents:\n  - id: main\n    model: m1\n    meditation:\n      enabled: true\n"), &decl)
	if !errors.Is(err, config.ErrUnknownConfigKey) {
		t.Errorf("config.DecodeStrict on agent meditation = %v, want ErrUnknownConfigKey", err)
	}
}
