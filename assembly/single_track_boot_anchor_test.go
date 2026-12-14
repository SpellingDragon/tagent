// 契约: docs/wiki/platform/platform-subsystems.md#governance-gate
package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	tagentfile "github.com/SpellingDragon/tagent/tool/file"
)

type singleTrackAnchorGovernor struct {
	name string
	mu   sync.Mutex
	seen []string
}

func (g *singleTrackAnchorGovernor) Name() string { return g.name }

func (g *singleTrackAnchorGovernor) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortCallRuling,
		Timing:  plugin.TimingPreSideEffect,
		Failure: plugin.FailClosed,
	}
}

func (g *singleTrackAnchorGovernor) Judge(pass plugin.CallPass) (plugin.Decision, error) {
	g.mu.Lock()
	g.seen = append(g.seen, pass.Final.Function.Name)
	g.mu.Unlock()
	return plugin.Decision{Disposition: plugin.DispositionAllow, Risk: plugin.RiskLow}, nil
}

func (g *singleTrackAnchorGovernor) judgedTools() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.seen...)
}

type singleTrackAnchorObserver struct {
	name string
	mu   sync.Mutex
	seen []event.EventID
}

func (o *singleTrackAnchorObserver) Name() string { return o.name }

func (o *singleTrackAnchorObserver) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

func (o *singleTrackAnchorObserver) ObserveCommit(_ context.Context, id event.EventID) error {
	o.mu.Lock()
	o.seen = append(o.seen, id)
	o.mu.Unlock()
	return nil
}

func (o *singleTrackAnchorObserver) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.seen)
}

type singleTrackAnchorFailingDeliveryRuler struct {
	name string
	mu   sync.Mutex
	seen []plugin.Delivery
	err  error
}

func (r *singleTrackAnchorFailingDeliveryRuler) Name() string { return r.name }

func (r *singleTrackAnchorFailingDeliveryRuler) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.Port("delivery->ruling"),
		Timing:  plugin.TimingPreSideEffect,
		Failure: plugin.FailClosed,
	}
}

func (r *singleTrackAnchorFailingDeliveryRuler) Rule(_ context.Context, d plugin.Delivery) (plugin.Disposition, error) {
	r.mu.Lock()
	r.seen = append(r.seen, d)
	r.mu.Unlock()
	return "", r.err
}

func (r *singleTrackAnchorFailingDeliveryRuler) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.seen)
}

type singleTrackAnchorSender struct {
	mu     sync.Mutex
	bodies []string
}

func (s *singleTrackAnchorSender) Send(_ context.Context, _ event.Address, content string) error {
	s.mu.Lock()
	s.bodies = append(s.bodies, content)
	s.mu.Unlock()
	return nil
}

func (s *singleTrackAnchorSender) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies...)
}

func scanRemovedSingleTrackSymbols(t *testing.T, repo string) []string {
	t.Helper()
	fset := token.NewFileSet()
	var found []string

	assemblyDir := filepath.Join(repo, "assembly")
	assemblyEntries, err := os.ReadDir(assemblyDir)
	if err != nil {
		t.Fatalf("read assembly dir: %v", err)
	}
	assemblyTargets := map[string]bool{
		"WithPolicy":         true,
		"WithDeliveryRuler":  true,
		"WithObserver":       true,
		"declaredGovernorOf": true,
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
			if fn, ok := declNode.(*ast.FuncDecl); ok && assemblyTargets[fn.Name.Name] {
				found = append(found, "assembly."+fn.Name.Name)
			}
		}
	}

	observePath := filepath.Join(repo, "api", "plugin", "observe.go")
	parsedObserve, err := parser.ParseFile(fset, observePath, nil, 0)
	if err != nil {
		t.Fatalf("parse api/plugin/observe.go: %v", err)
	}
	pluginTargets := map[string]bool{
		"ObservationSink": true,
		"Observer":        true,
	}
	for _, declNode := range parsedObserve.Decls {
		genDecl, ok := declNode.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range genDecl.Specs {
			if ts, ok := spec.(*ast.TypeSpec); ok && pluginTargets[ts.Name.Name] {
				found = append(found, "plugin."+ts.Name.Name)
			}
		}
	}
	return found
}

func TestBootRoutesGovernanceDeliveryAndObservationSolelyViaMaterial(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("single-track-body"), 0o644); err != nil {
		t.Fatalf("write note.txt: %v", err)
	}

	var mu sync.Mutex
	round := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		mu.Lock()
		round++
		current := round
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if current == 1 {
			argsBytes, _ := json.Marshal(`{"file_name":"note.txt"}`)
			fmt.Fprintf(w, `{"id":"c5-call","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"reading","tool_calls":[{"id":"call-c5-read","type":"function","function":{"name":%q,"arguments":%s}}]},"finish_reason":"tool_calls"}]}`,
				tagentfile.ReadFileToolName, string(argsBytes))
			return
		}
		fmt.Fprint(w, `{"id":"c5-done","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(server.Close)

	agentBlock := "    tools:\n      - { kind: tool, id: " + tagentfile.ReadFileToolName + " }\n" +
		"    file:\n      base_dir: \"" + root + "\"\n"
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(generationDocument(root, server.URL+"/v1", agentBlock)), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}

	gov := &singleTrackAnchorGovernor{name: "c5-governor"}
	obs := &singleTrackAnchorObserver{name: "c5-observer"}
	sender := &singleTrackAnchorSender{}
	host, err := Boot(configPath, WithSender(sender), WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return []plugin.Instance{gov, obs}, nil
	}))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, host) })

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "user", SessionID: "session-c5-pos"}
	turn, err := host.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-c5-pos",
		Address:       addr,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "read note.txt"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("Invoke terminal = %q, want completed", turn.Terminal)
	}
	if obs.count() == 0 {
		t.Fatal("PostCommitObserver observed 0 facts")
	}
	judged := gov.judgedTools()
	if len(judged) == 0 {
		t.Fatal("WithPlugins Governor was not invoked via single-track Material pipeline")
	}
	foundRead := false
	for _, name := range judged {
		if name == tagentfile.ReadFileToolName {
			foundRead = true
		}
	}
	if !foundRead {
		t.Fatalf("Governor judged %v, want %q", judged, tagentfile.ReadFileToolName)
	}

	repo := repoRootFromAssemblyTest(t)
	if leftover := scanRemovedSingleTrackSymbols(t, repo); len(leftover) > 0 {
		t.Fatalf("legacy bypass or observation symbols still present: %v", leftover)
	}
}

func TestBootRefusesBypassAndFailingDeliveryRulerClosesFailClosed(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(generationDocument(root, provider.URL+"/v1", "")), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}

	ruler := &singleTrackAnchorFailingDeliveryRuler{
		name: "c5-failing-delivery-ruler",
		err:  errors.New("delivery blocked by anchor ruler"),
	}
	sender := &singleTrackAnchorSender{}
	host, err := Boot(configPath, WithSender(sender), WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return []plugin.Instance{ruler}, nil
	}))
	if err != nil {
		t.Fatalf("Boot failed to admit delivery->ruling plugin: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, host) })

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "user", SessionID: "session-c5-neg"}
	turn, err := host.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-c5-neg",
		Address:       addr,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("Invoke terminal = %q, want completed", turn.Terminal)
	}
	if ruler.calls() == 0 {
		t.Fatal("DeliveryRuler plugin was not called before outbound delivery")
	}
	if got := sender.sent(); len(got) != 0 {
		t.Fatalf("outbound sender received %v despite failing DeliveryRuler, want FailClosed block", got)
	}
	for _, fact := range host.Run().SessionFacts(addr) {
		if settlement, ok := settlementOf(fact); ok && settlement.state == deliveryStateSent {
			t.Fatalf("unexpected sent settlement recorded despite failing DeliveryRuler: %+v", settlement)
		}
	}
}
