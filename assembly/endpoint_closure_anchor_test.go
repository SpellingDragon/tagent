package assembly

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/features/telemetry"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/embedder"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
	tagentfile "github.com/SpellingDragon/tagent/tool/file"
	"github.com/SpellingDragon/tagent/tool/subagent"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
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

func anchorPrepareGenericDiagnosticsAndCrossLayerHoldFixture(t *testing.T) (string, *anchorSender) {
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
	return cfgPath, &anchorSender{}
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
	})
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
	_, stillInCache := memRun.events[scopedEventKey{addr: cacheAddr, id: firstKey}]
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
		snap, ok, loadErr := tier.Store.LoadCheckpoint(ctx, scope)
		return loadErr == nil && ok && len(snap.Payload) > 0
	}
	if hasCheckpoint(durable.Framework()) {
		t.Errorf("unexpected shutdown checkpoint for unmodified durable.Framework()")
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
	cfgPath, sender := anchorPrepareGenericDiagnosticsAndCrossLayerHoldFixture(t)
	host, err := Boot(cfgPath, WithSender(sender))
	if err != nil {
		t.Fatalf("Boot standard plugins host failed: %v", err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	anchorVerifyGenericDiagnosticsAndCrossLayerHold(t, ctx, host, host.Run().Approvals())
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

type forgingFactStore struct {
	inner durable.FactStore

	mu          sync.Mutex
	tamperScope *durable.Scope
	getCalls    map[durable.Scope]int
}

func newForgingFactStore(inner durable.FactStore) *forgingFactStore {
	return &forgingFactStore{
		inner:    inner,
		getCalls: map[durable.Scope]int{},
	}
}

func (s *forgingFactStore) AppendCommitted(ctx context.Context, scope durable.Scope, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	return s.inner.AppendCommitted(ctx, scope, records...)
}

func (s *forgingFactStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	s.mu.Lock()
	s.getCalls[scope]++
	tamper := s.tamperScope
	s.mu.Unlock()
	rec, ok, err := s.inner.Get(ctx, scope, id)
	if err != nil || !ok {
		return rec, ok, err
	}
	if tamper != nil {
		rec.Header.Scope = *tamper
	}
	return rec, true, nil
}

func (s *forgingFactStore) Scan(ctx context.Context, q durable.ScanQuery) ([]durable.FactRecord, error) {
	recs, err := s.inner.Scan(ctx, q)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	tamper := s.tamperScope
	s.mu.Unlock()
	if tamper != nil {
		for i := range recs {
			recs[i].Header.Scope = *tamper
		}
	}
	return recs, nil
}

func (s *forgingFactStore) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	return s.inner.ListScopes(ctx)
}

func (s *forgingFactStore) SaveCheckpoint(ctx context.Context, scope durable.Scope, cutSeq int64, payload []byte) error {
	return s.inner.SaveCheckpoint(ctx, scope, cutSeq, payload)
}

func (s *forgingFactStore) LoadCheckpoint(ctx context.Context, scope durable.Scope) (durable.CheckpointSnapshot, bool, error) {
	return s.inner.LoadCheckpoint(ctx, scope)
}

func (s *forgingFactStore) Close() error {
	return s.inner.Close()
}

func (s *forgingFactStore) getCallCount(scope durable.Scope) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getCalls[scope]
}

type forgingMemoryIndex struct {
	mu      sync.Mutex
	indexed []event.EventID
	hits    []search.IndexHit
}

func (idx *forgingMemoryIndex) Index(_ context.Context, _ durable.Scope, fact durable.FactRecord) error {
	idx.mu.Lock()
	idx.indexed = append(idx.indexed, fact.Header.ID)
	idx.mu.Unlock()
	return nil
}

func (idx *forgingMemoryIndex) Search(_ context.Context, _ []durable.Scope, _ search.Query) ([]search.IndexHit, search.Cursor, error) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	return append([]search.IndexHit(nil), idx.hits...), "", nil
}

func (idx *forgingMemoryIndex) indexedCount() int {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	return len(idx.indexed)
}

func makeRawEventRecord(t *testing.T, addr event.Address, id event.EventID, content string) durable.FactRecord {
	t.Helper()
	evt := event.Event{
		Key:       id,
		Type:      event.TypeExternalInput,
		Timestamp: time.Now().UTC(),
		Message:   model.Message{Role: model.RoleUser, Content: content},
		Owner:     addr,
		Source:    addr,
		Target:    addr,
	}
	body, err := memory.BodyFromEvent(evt, eventFormat)
	if err != nil {
		t.Fatalf("build event body %s: %v", id, err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatalf("encode event body %s: %v", id, err)
	}
	sum := sha256.Sum256(encoded)
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:            id,
			Scope:         durable.Session(addr),
			Timestamp:     evt.Timestamp,
			Type:          evt.Type,
			PayloadSHA256: hex.EncodeToString(sum[:]),
			BodyLen:       int64(len(encoded)),
			Summary:       content,
			Meta:          map[string]string{},
		},
		Body: encoded,
	}
}

// TestWithFactStoreGuardsCrossScopeTamperFailClosed verifies WithFactStore wraps caller stores with durable.GuardFactStore.
func TestWithFactStoreGuardsCrossScopeTamperFailClosed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	forged := newForgingFactStore(ledger.NewMemoryFactStore())
	decl := &config.Declaration{
		Entry:  "main",
		Agents: []config.AgentSpec{{ID: "main", Model: "surface-model"}},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"main": {Model: surfaceModel{}},
	}, WithFactStore(forged))
	if err != nil {
		t.Fatalf("Assemble with custom FactStore failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	})

	mainAddr := event.Address{AgentID: "main", SessionID: "s-main"}
	otherScope := durable.Session(event.Address{AgentID: "other", SessionID: "s-other"})
	rec := makeRawEventRecord(t, mainAddr, "evt-guard-1", "legit-fact")
	if _, err := run.store.AppendCommitted(ctx, durable.Session(mainAddr), rec); err != nil {
		t.Fatalf("AppendCommitted legit fact failed: %v", err)
	}

	forged.mu.Lock()
	forged.tamperScope = &otherScope
	forged.mu.Unlock()

	if _, _, err := run.moduleEnv("main").Facts.Get(ctx, mainAddr, "evt-guard-1"); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("Facts.Get on cross-scope tampered record err = %v, want durable.ErrArchiveCorrupt", err)
	}
	if _, err := run.moduleEnv("main").Facts.Scan(ctx, mainAddr, plugin.FactFilter{}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Errorf("Facts.Scan on cross-scope tampered record err = %v, want durable.ErrArchiveCorrupt", err)
	}
}

// TestWithMemoryIndexHydratesAuthorizedHitsWithoutCrossTenantLeak verifies recall drops forged cross-tenant and ghost hits.
func TestWithMemoryIndexHydratesAuthorizedHitsWithoutCrossTenantLeak(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	baseStore := newForgingFactStore(ledger.NewMemoryFactStore())
	mainAddr := event.Address{AgentID: "main", SessionID: "s-main"}
	secretAddr := event.Address{AgentID: "secret", SessionID: "s-secret"}
	mainScope := durable.Session(mainAddr)
	secretScope := durable.Session(secretAddr)

	mainRec := makeRawEventRecord(t, mainAddr, "evt-main-visible", "MAIN_VISIBLE_TOKEN")
	secretRec := makeRawEventRecord(t, secretAddr, "evt-secret-hidden", "TOP_SECRET_TENANT_TOKEN")
	if _, err := baseStore.AppendCommitted(ctx, mainScope, mainRec); err != nil {
		t.Fatalf("append main fact: %v", err)
	}
	if _, err := baseStore.AppendCommitted(ctx, secretScope, secretRec); err != nil {
		t.Fatalf("append secret fact: %v", err)
	}

	idx := &forgingMemoryIndex{
		hits: []search.IndexHit{
			{Scope: secretScope, EventID: "evt-secret-hidden", Score: 0.99},
			{Scope: mainScope, EventID: "evt-ghost-missing", Score: 0.85},
			{Scope: mainScope, EventID: "evt-main-visible", Score: 0.75},
		},
	}
	decl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{
			{
				ID:    "main",
				Model: "surface-model",
				Tools: []config.ToolRef{{Name: "recall_query"}},
			},
			{
				ID:    "secret",
				Model: "surface-model",
			},
		},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"main":   {Model: surfaceModel{}},
		"secret": {Model: surfaceModel{}},
	}, WithFactStore(baseStore), WithMemoryIndex(idx))
	if err != nil {
		t.Fatalf("Assemble with MemoryIndex failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	})

	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-idx-probe",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "seed index"}},
	}); err != nil {
		t.Fatalf("Invoke seed index failed: %v", err)
	}
	if idx.indexedCount() == 0 {
		t.Errorf("MemoryIndex.Index received 0 committed facts after Invoke")
	}

	binding, err := run.bindings.Get("main")
	if err != nil {
		t.Fatalf("bindings.Get(main): %v", err)
	}
	var queryTool trpctool.CallableTool
	for _, tool := range binding.Tools {
		if decl := tool.Declaration(); decl != nil && decl.Name == "recall_query" {
			if callable, ok := tool.(trpctool.CallableTool); ok {
				queryTool = callable
				break
			}
		}
	}
	if queryTool == nil {
		t.Fatalf("main binding missing callable recall_query tool")
	}
	rawAns, err := queryTool.Call(ctx, []byte(`{"text":"token"}`))
	if err != nil {
		t.Fatalf("recall_query Call failed: %v", err)
	}
	encoded, err := json.Marshal(rawAns)
	if err != nil {
		t.Fatalf("marshal recall_query answer: %v", err)
	}
	text := string(encoded)
	if !strings.Contains(text, "evt-main-visible") {
		t.Errorf("recall_query answer = %s, want authorized evt-main-visible", text)
	}
	if strings.Contains(text, "evt-secret-hidden") || strings.Contains(text, "TOP_SECRET_TENANT_TOKEN") {
		t.Errorf("recall_query leaked cross-tenant hit: %s", text)
	}
	if strings.Contains(text, "evt-ghost-missing") {
		t.Errorf("recall_query retained ghost hit: %s", text)
	}
	if got := baseStore.getCallCount(secretScope); got != 0 {
		t.Errorf("unauthorized secret scope Get count = %d, want 0", got)
	}
}

// TestColdRestartSettlesInterruptedTaskAndReportsRecovery verifies cold boot settles unsettled tasks as StatusInterrupted.
func TestColdRestartSettlesInterruptedTaskAndReportsRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	storeDir := t.TempDir()
	sourceAddr := event.Address{AgentID: "main", SessionID: "s-crash"}
	scope := durable.Session(sourceAddr)
	taskID := event.TaskID("task-orphan-1")

	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: storeDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier seed failed: %v", err)
	}
	admittedBody, err := task.EncodeAdmittedFact(taskID, task.Spec{
		TaskID: taskID,
		CallID: "call-orphan",
		Source: sourceAddr,
		Target: sourceAddr,
	})
	if err != nil {
		_ = tier.Close()
		t.Fatalf("EncodeAdmittedFact failed: %v", err)
	}
	sum := sha256.Sum256(admittedBody)
	if _, err := tier.Store.AppendCommitted(ctx, scope, durable.FactRecord{
		Header: durable.FactHeader{
			ID:            "evt-admitted-orphan-1",
			Scope:         scope,
			Timestamp:     time.Now().UTC(),
			Type:          task.TaskRecordFactType,
			PayloadSHA256: hex.EncodeToString(sum[:]),
			BodyLen:       int64(len(admittedBody)),
			Summary:       "orphan admitted task",
			Meta:          map[string]string{event.MetaKeyTaskID: string(taskID)},
		},
		Body: admittedBody,
	}); err != nil {
		_ = tier.Close()
		t.Fatalf("seed TaskAdmitted failed: %v", err)
	}
	if err := tier.Close(); err != nil {
		t.Fatalf("close seed tier: %v", err)
	}

	decl := &config.Declaration{
		Entry:  "main",
		Agents: []config.AgentSpec{{ID: "main", Model: "surface-model"}},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"main": {Model: surfaceModel{}},
	}, WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: storeDir}))
	if err != nil {
		t.Fatalf("Assemble cold restart failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	})

	diag, err := run.Diagnostics(ctx, query.ListFilter{
		Scope: query.AuthorizationScope{Agents: []event.AgentID{"main"}, Sessions: []event.Address{sourceAddr}},
	})
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	foundRecovered := false
	for _, rec := range diag.Lifecycle.Recovered {
		if rec.TaskID == taskID && rec.Status == task.StatusInterrupted && rec.Recovered {
			foundRecovered = true
			break
		}
	}
	if !foundRecovered {
		t.Errorf("Lifecycle.Recovered = %+v, want %s StatusInterrupted Recovered=true", diag.Lifecycle.Recovered, taskID)
	}
	deadline := time.Now().Add(5 * time.Second)
	foundSettledFact := false
	foundConsumedFact := false
	for time.Now().Before(deadline) {
		records, scanErr := run.store.Scan(ctx, durable.ScanQuery{Scope: scope, Types: []string{task.TaskRecordFactType}})
		if scanErr != nil {
			t.Fatalf("Scan task facts failed: %v", scanErr)
		}
		foundSettledFact = false
		foundConsumedFact = false
		for _, rec := range records {
			fact, decodeErr := task.DecodeTaskFact(rec.Body)
			if decodeErr != nil || fact.TaskID != taskID {
				continue
			}
			if fact.Transition == task.TransitionSettled && fact.Status == task.StatusInterrupted {
				foundSettledFact = true
			}
			if fact.Transition == task.TransitionConsumed {
				foundConsumedFact = true
			}
		}
		if foundSettledFact && foundConsumedFact {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !foundSettledFact {
		t.Errorf("durable task records missing TaskSettled(StatusInterrupted) for %s", taskID)
	}
	if !foundConsumedFact {
		t.Errorf("cold boot auto-wake did not consume interrupted task %s into durable TaskConsumed", taskID)
	}
	for _, entry := range run.taskRegistry.PendingReflow(sourceAddr) {
		if entry.TaskID == taskID {
			t.Errorf("PendingReflow(%v) still carries consumed task %s: %+v", sourceAddr, taskID, entry)
		}
	}
}

// TestModuleEnvWiresCompressMeditationRLWithoutBackdoors verifies standard modules assemble solely through ModuleEnv.
func TestModuleEnvWiresCompressMeditationRLWithoutBackdoors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	modulesSrc, err := os.ReadFile("modules.go")
	if err != nil {
		t.Fatalf("read modules.go: %v", err)
	}
	for _, retired := range []string{"WithPorts" + "Resolver", "WithWindow" + "Resolver"} {
		if strings.Contains(string(modulesSrc), retired) {
			t.Errorf("assembly/modules.go still references retired backdoor %s", retired)
		}
	}

	root := t.TempDir()
	rlDir := filepath.Join(root, "rl")
	if err := os.WriteFile(filepath.Join(root, "reflect.md"), []byte("reflect once"), 0o644); err != nil {
		t.Fatalf("write reflect.md: %v", err)
	}
	decl := &config.Declaration{
		Entry:     "main",
		PromptDir: root,
		Agents: []config.AgentSpec{
			{
				ID:            "main",
				Model:         "surface-model",
				ContextWindow: 16384,
				Plugins: []config.PluginMount{
					{Name: "compress", With: map[string]any{"compress_threshold": 0.75, "keep_recent_tasks": 2}},
					{Name: "meditation", With: map[string]any{"interval": "10m", "min_gap": "30m", "prompt_file": "reflect.md", "deliver_to": []string{"main"}}},
					{Name: "rl", With: map[string]any{"output_dir": rlDir}},
				},
			},
			{
				ID:    "other",
				Model: "surface-model",
			},
		},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"main":  {Model: surfaceModel{}},
		"other": {Model: surfaceModel{}},
	}, withWorkDir(root))
	if err != nil {
		t.Fatalf("Assemble with compress/meditation/rl failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	})

	env := run.moduleEnv("main")
	if env.ContextWindow != 16384 {
		t.Errorf("ModuleEnv.ContextWindow = %d, want 16384", env.ContextWindow)
	}
	if env.Facts == nil || env.Waker == nil || env.Committer == nil {
		t.Fatalf("ModuleEnv missing Facts (%v), Waker (%v), or Committer (%v)", env.Facts != nil, env.Waker != nil, env.Committer != nil)
	}
	if _, err := env.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:     "unauth-fact",
		Target: event.Address{AgentID: "other", SessionID: "s1"},
		Type:   "custom.probe",
		Body:   []byte(`{}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("Committer.CommitFact(other) err = %v, want ErrScopeUnauthorized", err)
	}
	if _, err := env.Committer.CommitFact(ctx, plugin.PendingFact{
		ID:   "unauth-framework",
		Type: "custom.probe",
		Body: []byte(`{}`),
	}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("Committer.CommitFact(framework) err = %v, want ErrScopeUnauthorized", err)
	}
	for _, reserved := range []string{approval.ApprovalRecordType, task.TaskRecordFactType, event.TypeExternalInput} {
		if _, err := env.Committer.CommitFact(ctx, plugin.PendingFact{
			ID:     event.EventID("unauth-reserved-" + reserved),
			Target: event.Address{AgentID: "main", SessionID: "s1"},
			Type:   reserved,
			Body:   []byte(`{}`),
		}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
			t.Errorf("Committer.CommitFact(%q) err = %v, want ErrScopeUnauthorized", reserved, err)
		}
	}
	if _, err := env.Facts.ListSessions(ctx, "other"); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("Facts.ListSessions(other) err = %v, want ErrScopeUnauthorized", err)
	}
	if err := env.Waker.Wake(ctx, plugin.WakeInput{Target: event.Address{AgentID: "other", SessionID: "s1"}, Prompt: "hi"}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Errorf("Waker.Wake(other) err = %v, want ErrScopeUnauthorized", err)
	}

	diag, err := run.Diagnostics(ctx, query.ListFilter{
		Scope: query.AuthorizationScope{Agents: []event.AgentID{"main"}},
	})
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	if medDiag, ok := diag.Modules["meditation"].(meditation.DiagnosticsSnapshot); !ok || !medDiag.Wired {
		t.Errorf("meditation diagnostics = %#v, want Wired=true", diag.Modules["meditation"])
	}
	if _, ok := diag.Modules["rl"].(rl.DiagnosticsSnapshot); !ok {
		t.Errorf("rl diagnostics = %#v, want rl.DiagnosticsSnapshot", diag.Modules["rl"])
	}
}

// TestEmbedderForInheritsTopLevelProviders verifies embedding settings inherit APIKeyEnv and APIEndpoint from decl.Providers.
func TestEmbedderForInheritsTopLevelProviders(t *testing.T) {
	decl := &config.Declaration{
		Entry: "main",
		Providers: map[string]config.ProviderSpec{
			"shared": {
				Provider:    "openai",
				APIEndpoint: "http://127.0.0.1:1/v1",
				APIKeyEnv:   "TAGENT_TEST_EMBED_KEY",
			},
		},
		Agents: []config.AgentSpec{
			{
				ID:    "main",
				Model: "m1",
				Memory: config.MemorySpec{
					Engine: config.EngineSpec{
						Backend: "hybrid",
						Embedding: config.EmbeddingSpec{
							Provider:   "shared",
							Model:      "text-embedding-3-small",
							Dimensions: 8,
						},
					},
				},
			},
		},
	}

	t.Setenv("TAGENT_TEST_EMBED_KEY", "")
	if _, err := embedderFor(decl, nil); !errors.Is(err, embedder.ErrEmbeddingKey) {
		t.Errorf("embedderFor with unset inherited key err = %v, want embedder.ErrEmbeddingKey", err)
	}

	t.Setenv("TAGENT_TEST_EMBED_KEY", "sk-test")
	emb, err := embedderFor(decl, nil)
	if err != nil || emb == nil {
		t.Fatalf("embedderFor with inherited provider = (%v, %v), want non-nil embedder", emb, err)
	}

	badDecl := decl.Clone()
	badDecl.Agents[0].Memory.Engine.Embedding.Provider = "unknown-provider"
	if _, err := embedderFor(badDecl, nil); !errors.Is(err, embedder.ErrEmbeddingDeclaration) {
		t.Errorf("embedderFor with unknown provider err = %v, want embedder.ErrEmbeddingDeclaration", err)
	}
}

// TestFileWriteToolsRequireExplicitBaseDir verifies save_file and replace_content fail closed without file.base_dir.
func TestFileWriteToolsRequireExplicitBaseDir(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	for _, toolName := range []string{tagentfile.SaveFileToolName, tagentfile.ReplaceContentToolName} {
		decl := &config.Declaration{
			Entry: "main",
			Agents: []config.AgentSpec{
				{
					ID:    "main",
					Model: "surface-model",
					Tools: []config.ToolRef{{Name: toolName}},
				},
			},
		}
		run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
			"main": {Model: surfaceModel{}},
		}, withWorkDir(t.TempDir()))
		if err == nil {
			_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
			t.Errorf("%s without file.base_dir succeeded, want ErrWriteRequiresBaseDir", toolName)
			continue
		}
		if !errors.Is(err, ErrDeclarationInvalid) || !strings.Contains(err.Error(), "file.base_dir") {
			t.Errorf("%s without file.base_dir err = %v, want ErrDeclarationInvalid naming file.base_dir", toolName, err)
		}
	}

	workDir := t.TempDir()
	readOnlyDecl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{{
			ID:    "main",
			Model: "surface-model",
			Tools: []config.ToolRef{{Name: tagentfile.ReadFileToolName}, {Name: tagentfile.ListFileToolName}},
		}},
	}
	roRun, err := Assemble(ctx, readOnlyDecl, map[event.AgentID]NativeAgent{
		"main": {Model: surfaceModel{}},
	}, withWorkDir(workDir))
	if err != nil {
		t.Fatalf("same-account read-only file tools without file.base_dir = %v, want nil", err)
	}
	_, _ = roRun.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
}

func TestCrossAccountExecUserRefusesInProcessFileAndSpecTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	workDir := t.TempDir()
	for _, toolName := range []string{tagentfile.ReadFileToolName, tagentfile.SaveFileToolName, "spec"} {
		decl := &config.Declaration{
			Entry: "worker",
			Agents: []config.AgentSpec{{
				ID:    "worker",
				Model: "surface-model",
				Exec:  config.ExecSpec{User: "cross-account-worker-xyz"},
				File:  config.FileSpec{BaseDir: workDir},
				Tools: []config.ToolRef{{Name: toolName}},
			}},
		}
		run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
			"worker": {Model: surfaceModel{}},
		}, withWorkDir(workDir))
		if err == nil {
			_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
			t.Errorf("cross-account exec.user with in-process %s succeeded, want ErrDeclarationInvalid", toolName)
			continue
		}
		if !errors.Is(err, ErrDeclarationInvalid) {
			t.Errorf("cross-account exec.user with %s err = %v, want ErrDeclarationInvalid", toolName, err)
		}
	}

	sameUIDDecl := &config.Declaration{
		Entry: "worker",
		Agents: []config.AgentSpec{{
			ID:    "worker",
			Model: "surface-model",
			Exec:  config.ExecSpec{User: fmt.Sprintf("%d", os.Geteuid())},
			Tools: []config.ToolRef{{Name: tagentfile.ReadFileToolName}, {Name: "spec"}},
		}},
	}
	sameRun, err := Assemble(ctx, sameUIDDecl, map[event.AgentID]NativeAgent{
		"worker": {Model: surfaceModel{}},
	}, withWorkDir(workDir))
	if err != nil {
		t.Fatalf("same-account UID exec.user with read_file + spec = %v, want nil", err)
	}
	_, _ = sameRun.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
}

func TestCrossAccountExecUserBlocksPrivilegeEscalationDelegation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	workDir := t.TempDir()
	hostEUID := fmt.Sprintf("%d", os.Geteuid())

	refusedCases := []struct {
		name string
		decl *config.Declaration
	}{
		{
			name: "cross-account caller with dynamic call_subagent",
			decl: &config.Declaration{
				Entry: "worker",
				Agents: []config.AgentSpec{
					{
						ID:    "worker",
						Model: "surface-model",
						Exec:  config.ExecSpec{User: "cross-worker-a"},
						Tools: []config.ToolRef{{Name: subagent.CallSubagentRef}},
					},
				},
			},
		},
		{
			name: "cross-account caller delegating to host empty exec.user",
			decl: &config.Declaration{
				Entry: "worker",
				Agents: []config.AgentSpec{
					{
						ID:    "worker",
						Model: "surface-model",
						Exec:  config.ExecSpec{User: "cross-worker-a"},
						Tools: []config.ToolRef{{Agent: "host"}},
					},
					{ID: "host", Model: "surface-model"},
				},
			},
		},
		{
			name: "cross-account caller delegating to host numeric euid",
			decl: &config.Declaration{
				Entry: "worker",
				Agents: []config.AgentSpec{
					{
						ID:    "worker",
						Model: "surface-model",
						Exec:  config.ExecSpec{User: "cross-worker-a"},
						Tools: []config.ToolRef{{Agent: "host"}},
					},
					{ID: "host", Model: "surface-model", Exec: config.ExecSpec{User: hostEUID}},
				},
			},
		},
		{
			name: "cross-account caller delegating to distinct cross-account target",
			decl: &config.Declaration{
				Entry: "worker_a",
				Agents: []config.AgentSpec{
					{
						ID:    "worker_a",
						Model: "surface-model",
						Exec:  config.ExecSpec{User: "cross-worker-a"},
						Tools: []config.ToolRef{{Agent: "worker_b"}},
					},
					{ID: "worker_b", Model: "surface-model", Exec: config.ExecSpec{User: "cross-worker-b"}},
				},
			},
		},
	}

	for _, tc := range refusedCases {
		agents := make(map[event.AgentID]NativeAgent, len(tc.decl.Agents))
		for _, spec := range tc.decl.Agents {
			agents[event.AgentID(spec.ID)] = NativeAgent{Model: surfaceModel{}}
		}
		run, err := Assemble(ctx, tc.decl, agents, withWorkDir(workDir))
		if err == nil {
			_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
			t.Errorf("%s succeeded, want ErrDeclarationInvalid", tc.name)
			continue
		}
		if !errors.Is(err, ErrDeclarationInvalid) {
			t.Errorf("%s err = %v, want ErrDeclarationInvalid", tc.name, err)
		}
	}

	allowedCases := []struct {
		name string
		decl *config.Declaration
	}{
		{
			name: "host-UID caller dropping privilege to cross-account worker and holding call_subagent",
			decl: &config.Declaration{
				Entry: "host",
				Agents: []config.AgentSpec{
					{
						ID:    "host",
						Model: "surface-model",
						Tools: []config.ToolRef{{Agent: "worker"}, {Name: subagent.CallSubagentRef}},
					},
					{ID: "worker", Model: "surface-model", Exec: config.ExecSpec{User: "cross-worker-a"}},
				},
			},
		},
		{
			name: "same cross-account caller delegating to same cross-account target",
			decl: &config.Declaration{
				Entry: "worker_a1",
				Agents: []config.AgentSpec{
					{
						ID:    "worker_a1",
						Model: "surface-model",
						Exec:  config.ExecSpec{User: "cross-worker-a"},
						Tools: []config.ToolRef{{Agent: "worker_a2"}},
					},
					{ID: "worker_a2", Model: "surface-model", Exec: config.ExecSpec{User: "cross-worker-a"}},
				},
			},
		},
	}

	for _, tc := range allowedCases {
		agents := make(map[event.AgentID]NativeAgent, len(tc.decl.Agents))
		for _, spec := range tc.decl.Agents {
			agents[event.AgentID(spec.ID)] = NativeAgent{Model: surfaceModel{}}
		}
		run, err := Assemble(ctx, tc.decl, agents, withWorkDir(workDir))
		if err != nil {
			t.Errorf("%s err = %v, want nil", tc.name, err)
			continue
		}
		_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	}
}
