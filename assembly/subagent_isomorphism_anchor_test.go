// 契约: docs/wiki/agent/agent-architecture.md#subagent-loop
package assembly

import (
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	tagentfile "github.com/SpellingDragon/tagent/tool/file"
	"github.com/SpellingDragon/tagent/tool/subagent"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
)

type subagentAnchorEnv struct {
	name string
	text string
}

func (e *subagentAnchorEnv) Name() string { return e.name }

func (e *subagentAnchorEnv) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortRequestEnvironment,
		Timing:  plugin.TimingRead,
		Failure: plugin.FailClosed,
	}
}

func (e *subagentAnchorEnv) InjectEnvironment(_ context.Context, _ plugin.EnvironmentRequest) ([]string, error) {
	return []string{e.text}, nil
}

type subagentAnchorDenyReadGovernor struct {
	name string
	mu   sync.Mutex
	seen []string
}

func (g *subagentAnchorDenyReadGovernor) Name() string { return g.name }

func (g *subagentAnchorDenyReadGovernor) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortCallRuling,
		Timing:  plugin.TimingPreSideEffect,
		Failure: plugin.FailClosed,
	}
}

func (g *subagentAnchorDenyReadGovernor) Judge(pass plugin.CallPass) (plugin.Decision, error) {
	g.mu.Lock()
	g.seen = append(g.seen, pass.Final.Function.Name)
	g.mu.Unlock()
	if pass.Final.Function.Name == tagentfile.ReadFileToolName {
		return plugin.Decision{
			Risk:   plugin.RiskHigh,
			Rule:   "deny-subagent-read",
			Reason: "blocked by subagent anchor governor",
			Denial: &plugin.Denial{
				CallID: pass.Final.ID,
				Tool:   pass.Final.Function.Name,
				Risk:   plugin.RiskHigh,
				Rule:   "deny-subagent-read",
				Result: trpcmodel.Message{
					Role:     trpcmodel.RoleTool,
					ToolID:   pass.Final.ID,
					ToolName: pass.Final.Function.Name,
					Content:  "blocked by subagent anchor governor",
				},
			},
		}, nil
	}
	return plugin.Decision{Disposition: plugin.DispositionAllow, Risk: plugin.RiskLow}, nil
}

func (g *subagentAnchorDenyReadGovernor) seenTools() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.seen...)
}

type subagentAnchorSender struct{}

func (subagentAnchorSender) Send(context.Context, event.Address, string) error { return nil }

type subagentAnchorWireReq struct {
	Model    string          `json:"model"`
	Messages []model.Message `json:"messages"`
}

func scanSubagentTrpcRunnerImports(t *testing.T, repo string) []string {
	t.Helper()
	dir := filepath.Join(repo, "tool", "subagent")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read tool/subagent: %v", err)
	}
	fset := token.NewFileSet()
	var hits []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse tool/subagent/%s: %v", entry.Name(), err)
		}
		for _, imp := range parsed.Imports {
			if strings.Trim(imp.Path.Value, `"`) == "trpc.group/trpc-go/trpc-agent-go/runner" {
				hits = append(hits, entry.Name())
			}
		}
	}
	return hits
}

func TestSubagentTurnExecutesThroughIsomorphicRuntimeAgentKernel(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	bound, err := (subagent.Builder{
		Model: func(context.Context, string) (trpcmodel.Model, error) {
			return &snapshotTestModel{answer: boundaryAnchorAnswer("bound-ok")}, nil
		},
	}).Bind(ctx, &subagent.Assembly{
		Definition: subagent.Definition{Name: "worker", Model: "model-worker"},
	})
	if err != nil || bound.Model == nil {
		t.Fatalf("subagent.Builder.Bind = (%+v, %v), want bound model", bound, err)
	}

	var mu sync.Mutex
	entryCalls := 0
	var workerReqs [][]model.Message
	workerDone := make(chan struct{})
	var workerOnce sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var req subagentAnchorWireReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Model == "model-worker" {
			mu.Lock()
			workerReqs = append(workerReqs, append([]model.Message(nil), req.Messages...))
			mu.Unlock()
			workerOnce.Do(func() { close(workerDone) })
			fmt.Fprint(w, `{"id":"c9-worker","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"worker ok"},"finish_reason":"stop"}]}`)
			return
		}
		mu.Lock()
		entryCalls++
		call := entryCalls
		mu.Unlock()
		if call == 1 {
			argsBytes, _ := json.Marshal(`{"input":"run subagent"}`)
			fmt.Fprintf(w, `{"id":"c9-delegate","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"delegating","tool_calls":[{"id":"call-c9-worker","type":"function","function":{"name":"worker","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(argsBytes))
			return
		}
		fmt.Fprint(w, `{"id":"c9-entry-done","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"entry ok"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(server.Close)

	root := t.TempDir()
	doc := fmt.Sprintf(`entry: user
provider: local
model: model-entry
prompt_dir: %s
providers:
  local: { provider: openai, api_endpoint: "%s/v1", api_key_env: TAGENT_TEST_API_KEY }
agents:
  user:
    model: model-entry
    context_window: 32000
    tools:
      - { kind: agent, agent: worker }
  worker:
    model: model-worker
    context_window: 32000
storage: { type: localfile, root: %s }
`, root, server.URL, filepath.Join(root, "storage"))
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}

	const envMarker = "## C9SubagentEnv\n- kernel: isomorphic"
	host, err := Boot(configPath, WithSender(subagentAnchorSender{}), WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return []plugin.Instance{&subagentAnchorEnv{name: "c9-env", text: envMarker}}, nil
	}))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, host) })

	if _, err := host.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-c9-pos",
		Address:       event.Address{AgentID: "user", SessionID: "session-c9-pos"},
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "delegate to worker"}},
	}); err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}

	select {
	case <-workerDone:
	case <-time.After(20 * time.Second):
		t.Fatal("worker subagent never received model request")
	}

	mu.Lock()
	reqs := append([][]model.Message(nil), workerReqs...)
	mu.Unlock()
	if len(reqs) == 0 || len(reqs[0]) == 0 {
		t.Fatal("captured 0 messages for subagent model request")
	}
	tail := reqs[0][len(reqs[0])-1]
	if tail.Role != model.RoleSystem || !strings.Contains(tail.Content, envMarker) {
		t.Fatalf("subagent request tail = (%q, %q), want RoleSystem containing %q", tail.Role, tail.Content, envMarker)
	}

	repo := repoRootFromAssemblyTest(t)
	if hits := scanSubagentTrpcRunnerImports(t, repo); len(hits) > 0 {
		t.Errorf("tool/subagent production files still import trpc-agent-go/runner: %v", hits)
	}
	builderType := reflect.TypeOf(subagent.Builder{})
	for _, retiredMethod := range []string{"Serve", "Build"} {
		if _, exists := builderType.MethodByName(retiredMethod); exists {
			t.Errorf("subagent.Builder still exposes retired method %q", retiredMethod)
		}
	}
}

func TestSubagentZeroTrpcRunnerAndPropagatesPipelineRefusal(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	repo := repoRootFromAssemblyTest(t)
	if hits := scanSubagentTrpcRunnerImports(t, repo); len(hits) > 0 {
		t.Errorf("tool/subagent production files still import trpc-agent-go/runner: %v", hits)
	}

	root := t.TempDir()
	const secretPayload = "SECRET-C9-CANARY-PAYLOAD"
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte(secretPayload), 0o644); err != nil {
		t.Fatalf("write secret.txt: %v", err)
	}

	var mu sync.Mutex
	entryCalls := 0
	workerCalls := 0
	var workerMsgsAfterTool []model.Message
	workerFinished := make(chan struct{})
	var workerDoneOnce sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var req subagentAnchorWireReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Model == "model-worker" {
			mu.Lock()
			workerCalls++
			call := workerCalls
			if call >= 2 {
				workerMsgsAfterTool = append([]model.Message(nil), req.Messages...)
			}
			mu.Unlock()
			if call == 1 {
				argsBytes, _ := json.Marshal(`{"file_name":"secret.txt"}`)
				fmt.Fprintf(w, `{"id":"c9-w-call","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"reading","tool_calls":[{"id":"call-c9-read","type":"function","function":{"name":%q,"arguments":%s}}]},"finish_reason":"tool_calls"}]}`,
					tagentfile.ReadFileToolName, string(argsBytes))
				return
			}
			workerDoneOnce.Do(func() { close(workerDoneOnceChannel(workerFinished)) })
			fmt.Fprint(w, `{"id":"c9-w-done","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"worker done"},"finish_reason":"stop"}]}`)
			return
		}
		mu.Lock()
		entryCalls++
		call := entryCalls
		mu.Unlock()
		if call == 1 {
			argsBytes, _ := json.Marshal(`{"input":"read secret.txt"}`)
			fmt.Fprintf(w, `{"id":"c9-e-delegate","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"delegating","tool_calls":[{"id":"call-c9-sub","type":"function","function":{"name":"worker","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(argsBytes))
			return
		}
		fmt.Fprint(w, `{"id":"c9-e-done","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"entry done"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(server.Close)

	doc := fmt.Sprintf(`entry: user
provider: local
model: model-entry
prompt_dir: %s
providers:
  local: { provider: openai, api_endpoint: "%s/v1", api_key_env: TAGENT_TEST_API_KEY }
agents:
  user:
    model: model-entry
    context_window: 32000
    tools:
      - { kind: agent, agent: worker }
  worker:
    model: model-worker
    context_window: 32000
    tools:
      - { kind: tool, id: %s }
    file:
      base_dir: "%s"
storage: { type: localfile, root: %s }
`, root, server.URL, tagentfile.ReadFileToolName, root, filepath.Join(root, "storage"))
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}

	gov := &subagentAnchorDenyReadGovernor{name: "c9-deny-read"}
	host, err := Boot(configPath, WithSender(subagentAnchorSender{}), WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return []plugin.Instance{gov}, nil
	}))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, host) })

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := host.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-c9-neg",
		Address:       event.Address{AgentID: "user", SessionID: "session-c9-neg"},
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "delegate secret read"}},
	}); err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}

	select {
	case <-workerFinished:
	case <-time.After(20 * time.Second):
		t.Fatal("worker subagent never reached post-tool round")
	}

	mu.Lock()
	msgs := append([]model.Message(nil), workerMsgsAfterTool...)
	mu.Unlock()
	for _, msg := range msgs {
		if strings.Contains(msg.Content, secretPayload) {
			t.Fatalf("subagent read secret file bypassing Governor pipeline: %q", msg.Content)
		}
	}
	sawReadCall := false
	for _, toolName := range gov.seenTools() {
		if toolName == tagentfile.ReadFileToolName {
			sawReadCall = true
		}
	}
	if !sawReadCall {
		t.Fatalf("Governor never ruled subagent tool %q; seen=%v", tagentfile.ReadFileToolName, gov.seenTools())
	}
}

func workerDoneOnceChannel(ch chan struct{}) chan struct{} { return ch }
