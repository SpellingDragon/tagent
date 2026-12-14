// 契约: docs/EXTENSIONS.md#consumer-protocol
package assembly

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

type coherenceAnchorSender struct{}

func (coherenceAnchorSender) Send(context.Context, event.Address, string) error { return nil }

type coherenceAnchorEnv struct {
	name string
	text string
}

func (e *coherenceAnchorEnv) Name() string { return e.name }

func (e *coherenceAnchorEnv) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortRequestEnvironment,
		Timing:  plugin.TimingRead,
		Failure: plugin.FailClosed,
	}
}

func (e *coherenceAnchorEnv) InjectEnvironment(_ context.Context, _ plugin.EnvironmentRequest) ([]string, error) {
	return []string{e.text}, nil
}

type coherenceAnchorObserver struct {
	name string
	mu   sync.Mutex
	seen []event.EventID
}

func (o *coherenceAnchorObserver) Name() string { return o.name }

func (o *coherenceAnchorObserver) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

func (o *coherenceAnchorObserver) ObserveCommit(_ context.Context, id event.EventID) error {
	o.mu.Lock()
	o.seen = append(o.seen, id)
	o.mu.Unlock()
	return nil
}

func (o *coherenceAnchorObserver) observed() []event.EventID {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]event.EventID(nil), o.seen...)
}

func coherenceRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve caller path")
	}
	return filepath.Dir(filepath.Dir(file))
}

func scanNoForbiddenImportPrefix(t *testing.T, dir, forbiddenPrefix string) {
	t.Helper()
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		parsed, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range parsed.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(importPath, forbiddenPrefix) {
				t.Errorf("%s imports forbidden layer %q", path, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

func fileHasDirSync(t *testing.T, targetPath string, allLedgerFiles []string) bool {
	t.Helper()
	fset := token.NewFileSet()

	dirSyncHelpers := map[string]bool{}
	for _, path := range allLedgerFiles {
		parsed, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, declNode := range parsed.Decls {
			fn, ok := declNode.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			hasOpen := false
			hasSync := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" && sel.Sel.Name == "Open" {
					hasOpen = true
				}
				if sel.Sel.Name == "Sync" {
					hasSync = true
				}
				return true
			})
			if hasOpen && hasSync {
				if path == targetPath {
					return true
				}
				dirSyncHelpers[fn.Name.Name] = true
			}
		}
	}

	parsedTarget, err := parser.ParseFile(fset, targetPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", targetPath, err)
	}
	foundHelperCall := false
	for _, declNode := range parsedTarget.Decls {
		fn, ok := declNode.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				if dirSyncHelpers[fun.Name] {
					foundHelperCall = true
				}
			case *ast.SelectorExpr:
				if dirSyncHelpers[fun.Sel.Name] {
					foundHelperCall = true
				}
			}
			return !foundHelperCall
		})
	}
	return foundHelperCall
}

func TestPurifiedArchitectureInvariantsHoldThroughPublicBoot(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c13-boot","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"coherence ok"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(server.Close)

	root := t.TempDir()
	doc := fmt.Sprintf(`entry: user
provider: local
model: model-a
prompt_dir: %s
providers:
  local: { provider: openai, api_endpoint: "%s/v1", api_key_env: TAGENT_TEST_API_KEY }
agents:
  user: {}
storage: { type: localfile, root: %s }
`, root, server.URL, filepath.Join(root, "storage"))
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}

	env := &coherenceAnchorEnv{name: "c13-env", text: "## CoherenceEnv\n- ready: true"}
	obs := &coherenceAnchorObserver{name: "c13-obs"}
	host, err := Boot(configPath, WithSender(coherenceAnchorSender{}), WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return []plugin.Instance{env, obs}, nil
	}))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "user", SessionID: "session-c13-pos"}
	turn, err := host.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-c13-pos",
		Address:       addr,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "coherence check"}},
	})
	if err != nil {
		_ = host.Close(ctx)
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		_ = host.Close(ctx)
		t.Fatalf("Invoke terminal = %q, want completed", turn.Terminal)
	}
	observed := obs.observed()
	if len(observed) == 0 {
		_ = host.Close(ctx)
		t.Fatal("PostCommitObserver observed 0 committed facts")
	}
	if _, err := host.Run().CommittedEvent(ctx, observed[0]); err != nil {
		_ = host.Close(ctx)
		t.Fatalf("CommittedEvent(%s) failed: %v", observed[0], err)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("host.Close failed: %v", err)
	}

	if fields := reflect.TypeOf(Run{}).NumField(); fields > 35 {
		t.Errorf("Run struct field count = %d, want <= 35", fields)
	}
	repo := coherenceRepoRoot(t)
	scanNoForbiddenImportPrefix(t, filepath.Join(repo, "memory"), "github.com/SpellingDragon/tagent/runtime/")
	scanNoForbiddenImportPrefix(t, filepath.Join(repo, "runtime"), "github.com/SpellingDragon/tagent/features/")

	fset := token.NewFileSet()
	subagentDir := filepath.Join(repo, "tool", "subagent")
	subagentEntries, err := os.ReadDir(subagentDir)
	if err != nil {
		t.Fatalf("read tool/subagent: %v", err)
	}
	for _, entry := range subagentEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(subagentDir, entry.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse tool/subagent/%s: %v", entry.Name(), err)
		}
		for _, imp := range parsed.Imports {
			if strings.Trim(imp.Path.Value, `"`) == "trpc.group/trpc-go/trpc-agent-go/runner" {
				t.Errorf("tool/subagent/%s still imports trpc-agent-go/runner", entry.Name())
			}
		}
	}

	for _, rel := range []string{
		filepath.Join("examples", "cli-host", "go.mod"),
		filepath.Join("examples", "wechat-bot", "go.mod"),
	} {
		raw, err := os.ReadFile(filepath.Join(repo, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if !strings.Contains(string(raw), "v1.11.2-tagent.3") {
			t.Errorf("%s does not pin v1.11.2-tagent.3", rel)
		}
	}

	ledgerDir := filepath.Join(repo, "memory", "ledger")
	ledgerEntries, err := os.ReadDir(ledgerDir)
	if err != nil {
		t.Fatalf("read memory/ledger: %v", err)
	}
	var ledgerGoFiles []string
	for _, entry := range ledgerEntries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
			ledgerGoFiles = append(ledgerGoFiles, filepath.Join(ledgerDir, entry.Name()))
		}
	}
	for _, name := range []string{"journal.go", "session_journal.go"} {
		full := filepath.Join(ledgerDir, name)
		if !fileHasDirSync(t, full, ledgerGoFiles) {
			t.Errorf("memory/ledger/%s lacks directory Sync() barrier", name)
		}
	}
	if _, err := os.Stat(filepath.Join(ledgerDir, "rustviking_kv.go")); !os.IsNotExist(err) {
		t.Errorf("memory/ledger/rustviking_kv.go still exists (stat err=%v)", err)
	}
}

func TestPurifiedBootRefusesRemovedBypassesAndRustVikingBackend(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	ctx := context.Background()
	for _, retiredTier := range []ledger.StorageType{ledger.StorageType("file"), ledger.StorageType("rustviking")} {
		tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{
			Type: retiredTier,
			Root: t.TempDir(),
		})
		if err == nil {
			_ = tier.Close()
			t.Errorf("OpenTier(%q) succeeded, want ErrUnknownTier refusal", retiredTier)
		} else if !errors.Is(err, ledger.ErrUnknownTier) {
			t.Errorf("OpenTier(%q) error = %v, want ErrUnknownTier", retiredTier, err)
		}
	}

	repo := coherenceRepoRoot(t)
	if _, err := os.Stat(filepath.Join(repo, "memory", "ledger", "rustviking_kv.go")); !os.IsNotExist(err) {
		t.Errorf("memory/ledger/rustviking_kv.go still exists (stat err=%v)", err)
	}

	fset := token.NewFileSet()
	assemblyDir := filepath.Join(repo, "assembly")
	assemblyEntries, err := os.ReadDir(assemblyDir)
	if err != nil {
		t.Fatalf("read assembly: %v", err)
	}
	removedFuncs := map[string]bool{
		"WithPolicy":        true,
		"WithDeliveryRuler": true,
		"WithObserver":      true,
	}
	for _, entry := range assemblyEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(assemblyDir, entry.Name()), nil, 0)
		if err != nil {
			t.Fatalf("parse assembly/%s: %v", entry.Name(), err)
		}
		for _, declNode := range parsed.Decls {
			if fn, ok := declNode.(*ast.FuncDecl); ok && removedFuncs[fn.Name.Name] {
				t.Errorf("assembly/%s still exposes retired func %q", entry.Name(), fn.Name.Name)
			}
		}
	}

	pluginDir := filepath.Join(repo, "api", "plugin")
	pluginEntries, err := os.ReadDir(pluginDir)
	if err != nil {
		t.Fatalf("read api/plugin: %v", err)
	}
	removedTypes := map[string]bool{
		"ObservationSource": true,
		"ObservationSink":   true,
	}
	for _, entry := range pluginEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(pluginDir, entry.Name()), nil, 0)
		if err != nil {
			t.Fatalf("parse api/plugin/%s: %v", entry.Name(), err)
		}
		for _, declNode := range parsed.Decls {
			genDecl, ok := declNode.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range genDecl.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok && removedTypes[ts.Name.Name] {
					t.Errorf("api/plugin/%s still exposes retired type %q", entry.Name(), ts.Name.Name)
				}
			}
		}
	}

	root := t.TempDir()
	doc := fmt.Sprintf(`entry: user
provider: local
model: model-a
prompt_dir: %s
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:1/v1", api_key_env: TAGENT_TEST_API_KEY }
agents:
  user: {}
storage: { type: localfile, root: %s }
`, root, filepath.Join(root, "storage"))
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}

	host, err := Boot(configPath, WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return []plugin.Instance{undeclaredPortAnchorPlugin{}}, nil
	}))
	if err == nil {
		_, invokeErr := host.Invoke(ctx, InvokeRequest{
			InvocationID:  "inv-c13-neg",
			Address:       event.Address{AgentID: "user", SessionID: "session-c13-neg"},
			TriggerSource: "user",
			Input:         []model.Message{{Role: model.RoleUser, Content: "probe"}},
		})
		_ = host.Close(ctx)
		if invokeErr == nil {
			t.Fatal("Boot and lazy Invoke accepted undeclared port plugin without error")
		}
	}
}

type undeclaredPortAnchorPlugin struct{}

func (undeclaredPortAnchorPlugin) Name() string { return "undeclared-port-anchor" }

func (undeclaredPortAnchorPlugin) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.Port("undeclared->port"),
		Timing:  plugin.TimingRead,
		Failure: plugin.FailClosed,
	}
}
