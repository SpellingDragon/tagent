package assembly_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
)

// thinProductionBudget is the maximum non-test production line count of the
// assembly package.
const thinProductionBudget = 4500

// thinScanProduction parses every non-test Go file of the assembly package and
// returns the summed line count beside the violating constructs.
func thinScanProduction(t *testing.T) (int, []string) {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read assembly dir: %v", err)
	}
	total := 0
	var problems []string
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		total += bytes.Count(raw, []byte("\n"))
		text := string(raw)
		if strings.Contains(text, "syncDeliveryMirror") {
			problems = append(problems, name+": contains syncDeliveryMirror")
		}
		if strings.Contains(text, "skillLoads") {
			problems = append(problems, name+": contains skillLoads")
		}
		file, err := parser.ParseFile(fset, name, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.InterfaceType:
				if typed.Methods != nil && len(typed.Methods.List) > 12 {
					problems = append(problems, fmt.Sprintf("%s:%d: interface carries %d methods", name, fset.Position(typed.Pos()).Line, len(typed.Methods.List)))
				}
			case *ast.StructType:
				if typed.Fields == nil {
					return true
				}
				for _, field := range typed.Fields.List {
					if len(field.Names) == 0 {
						problems = append(problems, fmt.Sprintf("%s:%d: anonymous embedded struct field", name, fset.Position(field.Pos()).Line))
					}
				}
			case *ast.TypeSpec:
				if typed.Assign.IsValid() {
					if _, isInterface := typed.Type.(*ast.InterfaceType); isInterface {
						problems = append(problems, fmt.Sprintf("%s:%d: anonymous interface type alias %s", name, fset.Position(typed.Pos()).Line, typed.Name.Name))
					}
				}
			case *ast.FuncDecl:
				if typed.Recv != nil && typed.Name != nil && typed.Name.Name == "Reload" {
					if receiverTypeName(typed) == "Host" {
						problems = append(problems, fmt.Sprintf("%s:%d: (*Host).Reload method present", name, fset.Position(typed.Pos()).Line))
					}
				}
				if typed.Name != nil && typed.Name.Name == "syncDeliveryMirror" {
					problems = append(problems, fmt.Sprintf("%s:%d: syncDeliveryMirror function present", name, fset.Position(typed.Pos()).Line))
				}
			case *ast.ValueSpec:
				for _, ident := range typed.Names {
					if ident.Name == "skillLoads" {
						problems = append(problems, fmt.Sprintf("%s:%d: global skillLoads variable present", name, fset.Position(ident.Pos()).Line))
					}
				}
			}
			return true
		})
	}
	return total, problems
}

// receiverTypeName answers the bare type name of one method receiver.
func receiverTypeName(decl *ast.FuncDecl) string {
	if decl == nil || decl.Recv == nil || len(decl.Recv.List) == 0 {
		return ""
	}
	switch typed := decl.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		if ident, ok := typed.X.(*ast.Ident); ok {
			return ident.Name
		}
	case *ast.Ident:
		return typed.Name
	}
	return ""
}

// thinHostModels wires the mock HTTP endpoint for one isolation host: the
// entry agent delegates once to its worker, the worker loads one skill and
// closes its turn.
func thinHostModels(t *testing.T, skillName string, workerDone chan struct{}, mu *sync.Mutex, workerRequests *[][]model.Message, sender *nirvanaRecordingSender) *httptest.Server {
	t.Helper()
	entryCalls := 0
	workerCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var req nirvanaWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Model == "thin-worker" {
			mu.Lock()
			workerCalls++
			call := workerCalls
			*workerRequests = append(*workerRequests, append([]model.Message(nil), req.Messages...))
			mu.Unlock()
			if call == 1 {
				args, _ := json.Marshal(fmt.Sprintf(`{"skill":%q}`, skillName))
				fmt.Fprintf(w, `{"id":"thin-w-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"loading","tool_calls":[{"id":"call-skill","type":"function","function":{"name":"skill_load","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(args))
				return
			}
			if workerDone != nil {
				select {
				case <-workerDone:
				default:
					close(workerDone)
				}
			}
			fmt.Fprint(w, `{"id":"thin-w-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"worker-ok"},"finish_reason":"stop"}]}`)
			return
		}
		entryCalls++
		if entryCalls == 1 {
			args, _ := json.Marshal(`{"input":"load skill"}`)
			fmt.Fprintf(w, `{"id":"thin-e-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"delegating","tool_calls":[{"id":"call-worker","type":"function","function":{"name":"worker","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(args))
			return
		}
		fmt.Fprint(w, `{"id":"thin-e-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"host-final"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)
	_ = sender
	return srv
}

// thinWriteConfig writes a static host document for one isolation host.
func thinWriteConfig(root, apiURL, storageRoot string) string {
	doc := fmt.Sprintf(`entry: user
provider: local
model: thin-entry
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
agents:
  user:
    model: thin-entry
    context_window: 32000
    memory: { type: journal, path: %q }
    tools:
      - { kind: agent, agent: worker }
  worker:
    model: thin-worker
    context_window: 32000
    skill_dirs: [%q]
    plugins:
      - name: compress
        with:
          context_window: 32000
    tools:
      - { kind: tool, id: skill_load }
`, root, apiURL+"/v1", storageRoot, filepath.Join(root, "skills"))
	cfgPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfgPath, []byte(doc), 0o644); err != nil {
		panic(err)
	}
	return cfgPath
}

// thinWaitForWorker waits until the worker finished its model requests.
func thinWaitForWorker(t *testing.T, done <-chan struct{}, ctx context.Context) {
	t.Helper()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("worker did not finish its second model request: %v", ctx.Err())
	}
}

// TestThinStaticAssemblyEliminatesMirrorsGlobalSkillMapAndFileFactBypass
func TestThinStaticAssemblyEliminatesMirrorsGlobalSkillMapAndFileFactBypass(t *testing.T) {
	total, problems := thinScanProduction(t)
	if total > thinProductionBudget {
		t.Errorf("assembly non-test production lines = %d, want <= %d", total, thinProductionBudget)
	}
	for _, problem := range problems {
		t.Errorf("legacy anti-pattern present: %s", problem)
	}

	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	rootA := t.TempDir()
	rootB := t.TempDir()
	const markerA = "THIN_ALPHA_SKILL_MARKER"
	const markerB = "THIN_BETA_SKILL_MARKER"
	writeNirvanaSkillFile(t, rootA, "thin-alpha", "thin alpha", markerA)
	writeNirvanaSkillFile(t, rootB, "thin-beta", "thin beta", markerB)

	var muA, muB sync.Mutex
	var reqsA, reqsB [][]model.Message
	doneA := make(chan struct{})
	doneB := make(chan struct{})
	senderA := newNirvanaRecordingSender()
	senderB := newNirvanaRecordingSender()
	srvA := thinHostModels(t, "thin-alpha", doneA, &muA, &reqsA, senderA)
	srvB := thinHostModels(t, "thin-beta", doneB, &muB, &reqsB, senderB)

	storageA := filepath.Join(rootA, "storage")
	storageB := filepath.Join(rootB, "storage")
	cfgA := thinWriteConfig(rootA, srvA.URL, storageA)
	cfgB := thinWriteConfig(rootB, srvB.URL, storageB)

	hostA, err := assembly.Boot(cfgA, assembly.WithSender(senderA))
	if err != nil {
		t.Fatalf("Boot Host A failed: %v", err)
	}
	closedA := false
	t.Cleanup(func() {
		if !closedA {
			cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer ccancel()
			_ = hostA.Close(cctx)
		}
	})
	if _, hasReload := reflect.TypeOf(hostA).MethodByName("Reload"); hasReload {
		t.Errorf("ADR-0007 Host.Reload method still exists on *assembly.Host")
	}
	hostB, err := assembly.Boot(cfgB, assembly.WithSender(senderB))
	if err != nil {
		t.Fatalf("Boot Host B failed: %v", err)
	}
	closedB := false
	t.Cleanup(func() {
		if !closedB {
			cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer ccancel()
			_ = hostB.Close(cctx)
		}
	})

	if _, err := hostA.Invoke(ctx, assembly.InvokeRequest{
		InvocationID:  event.InvocationID("thin-inv-a"),
		Address:       event.Address{AgentID: "user", SessionID: "thin-sess-a"},
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "run alpha"}},
	}); err != nil {
		t.Fatalf("Host A Invoke failed: %v", err)
	}
	thinWaitForWorker(t, doneA, ctx)
	muA.Lock()
	gotA := append([][]model.Message(nil), reqsA...)
	muA.Unlock()
	if len(gotA) < 2 {
		t.Fatalf("Host A worker requests = %d, want at least 2", len(gotA))
	}
	if !messagesContainMarker(gotA[1], markerA) {
		t.Errorf("Host A worker second request missing its own skill marker %q", markerA)
	}
	if messagesContainMarker(gotA[1], markerB) {
		t.Errorf("Host A worker request leaked Host B skill marker %q", markerB)
	}
	waitA, waitCancelA := context.WithTimeout(ctx, 5*time.Second)
	sentA := senderA.waitAtLeast(waitA, 1)
	waitCancelA()
	if len(sentA) == 0 || sentA[0].Content != "host-final" {
		t.Errorf("Host A deliveries = %+v, want first item \"host-final\"", sentA)
	}

	if _, err := hostB.Invoke(ctx, assembly.InvokeRequest{
		InvocationID:  event.InvocationID("thin-inv-b"),
		Address:       event.Address{AgentID: "user", SessionID: "thin-sess-b"},
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "run beta"}},
	}); err != nil {
		t.Fatalf("Host B Invoke failed: %v", err)
	}
	thinWaitForWorker(t, doneB, ctx)
	muB.Lock()
	gotB := append([][]model.Message(nil), reqsB...)
	muB.Unlock()
	if len(gotB) < 2 {
		t.Fatalf("Host B worker requests = %d, want at least 2", len(gotB))
	}
	if !messagesContainMarker(gotB[1], markerB) {
		t.Errorf("Host B worker second request missing its own skill marker %q", markerB)
	}
	for _, msgs := range gotB {
		if messagesContainMarker(msgs, markerA) {
			t.Errorf("process-global skill map leaked marker %q into independent Host B", markerA)
			break
		}
	}

	closedB = true
	if err := hostB.Close(ctx); err != nil {
		t.Fatalf("Close Host B failed: %v", err)
	}
	closedA = true
	if err := hostA.Close(ctx); err != nil {
		t.Fatalf("Close Host A failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(storageA, "sessions")); err != nil {
		t.Errorf("single-layer sessions directory missing after Close: %v", err)
	}
	restarted, err := assembly.Boot(cfgA, assembly.WithSender(senderA))
	if err != nil {
		t.Fatalf("restart Boot after graceful Close failed: %v", err)
	}
	if err := restarted.Close(ctx); err != nil {
		t.Fatalf("Close restarted Host A failed: %v", err)
	}
}

// TestThinStaticAssemblyRefusesFileFactCommitFailureFailClosed
func TestThinStaticAssemblyRefusesFileFactCommitFailureFailClosed(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	root := t.TempDir()
	const promptMarker = "THIN_PROMPT_MARKER_LANDED"
	promptPath := filepath.Join(root, "prompt.md")
	content := promptMarker + "\n"
	if err := os.WriteFile(promptPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write prompt file: %v", err)
	}

	var mu sync.Mutex
	modelCalls := 0
	sawPrompt := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var req nirvanaWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		modelCalls++
		if messagesContainMarker(req.Messages, promptMarker) {
			sawPrompt = true
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"thin-file-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)

	storageRoot := filepath.Join(root, "storage")
	doc := fmt.Sprintf(`entry: user
provider: local
model: model-entry
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
agents:
  user:
    model: model-entry
    context_window: 32000
    memory: { type: journal, path: %q }
    system_prompt:
      files: [prompt.md]
`, root, srv.URL+"/v1", storageRoot)
	cfgPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfgPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	host, err := assembly.Boot(cfgPath)
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer ccancel()
		_ = host.Close(cctx)
	}()

	blocked := filepath.Join(storageRoot, "framework")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatalf("create framework blocker: %v", err)
	}
	req := assembly.InvokeRequest{
		InvocationID:  event.InvocationID("thin-file-fail"),
		Address:       event.Address{AgentID: "user", SessionID: "thin-file-sess"},
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "run with prompt"}},
	}
	_, invokeErr := host.Invoke(ctx, req)
	if invokeErr == nil {
		t.Errorf("Invoke succeeded while the file fact could not commit, want ErrFileFactCommit")
	} else if !errors.Is(invokeErr, assembly.ErrFileFactCommit) {
		t.Errorf("Invoke error = %v, want ErrFileFactCommit", invokeErr)
	}
	mu.Lock()
	callsAfterFailure := modelCalls
	mu.Unlock()
	if callsAfterFailure != 0 {
		t.Errorf("model calls after refused file fact commit = %d, want 0 (no fallback to in-memory prompt)", callsAfterFailure)
	}

	if err := os.Remove(blocked); err != nil {
		t.Fatalf("remove framework blocker: %v", err)
	}
	retry := req
	retry.InvocationID = event.InvocationID("thin-file-retry")
	if _, err := host.Invoke(ctx, retry); err != nil {
		t.Fatalf("Invoke after storage recovery failed: %v", err)
	}
	mu.Lock()
	callsAfterRetry := modelCalls
	promptSeen := sawPrompt
	mu.Unlock()
	if callsAfterRetry == 0 {
		t.Errorf("model calls after storage recovery = %d, want at least 1", callsAfterRetry)
	}
	if !promptSeen {
		t.Errorf("model request after storage recovery did not carry the fixed prompt content")
	}

	sum := sha256.Sum256([]byte(content))
	version := hex.EncodeToString(sum[:])
	description := "file " + strconv.Quote(promptPath) + " kind=prompt version=" + version + "\n" + content
	fact := event.FileFactFor("user", promptPath, "prompt", version, description)
	committed, err := host.Run().CommittedEvent(ctx, fact.ID)
	if err != nil {
		t.Fatalf("committed file fact missing after retry: %v", err)
	}
	if committed.Type != event.TypeFileFact || committed.Message.Content != description {
		t.Errorf("committed file fact = (%q, %q...), want type %q with the fixed description", committed.Type, committed.Message.Content, event.TypeFileFact)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed host failed: %v", err)
	}
	restarted, err := assembly.Boot(cfgPath)
	if err != nil {
		t.Fatalf("restart Boot after file fact landed failed: %v", err)
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer ccancel()
		_ = restarted.Close(cctx)
	}()
	reloaded, err := restarted.Run().CommittedEvent(ctx, fact.ID)
	if err != nil {
		t.Fatalf("restarted run lost the committed file fact: %v", err)
	}
	if reloaded.Type != event.TypeFileFact || reloaded.Message.Content != description {
		t.Errorf("restarted file fact = (%q, %q...), want type %q with the fixed description", reloaded.Type, reloaded.Message.Content, event.TypeFileFact)
	}
}
