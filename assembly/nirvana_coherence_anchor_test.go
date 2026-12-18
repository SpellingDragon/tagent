package assembly_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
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
	"github.com/SpellingDragon/tagent/assembly"
)

type nirvanaWireRequest struct {
	Model    string          `json:"model"`
	Messages []model.Message `json:"messages"`
}

type nirvanaOutbound struct {
	Target  event.Address
	Content string
}

type nirvanaRecordingSender struct {
	mu     sync.Mutex
	sent   []nirvanaOutbound
	notify chan struct{}
}

var _ assembly.MessageSender = (*nirvanaRecordingSender)(nil)

func newNirvanaRecordingSender() *nirvanaRecordingSender {
	return &nirvanaRecordingSender{notify: make(chan struct{}, 1)}
}

func (s *nirvanaRecordingSender) Send(_ context.Context, target event.Address, content string) error {
	s.mu.Lock()
	s.sent = append(s.sent, nirvanaOutbound{Target: target, Content: content})
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
	return nil
}

func (s *nirvanaRecordingSender) waitAtLeast(ctx context.Context, count int) []nirvanaOutbound {
	for {
		snap := s.snapshot()
		if len(snap) >= count {
			return snap
		}
		select {
		case <-ctx.Done():
			return snap
		case <-s.notify:
		}
	}
}

func (s *nirvanaRecordingSender) snapshot() []nirvanaOutbound {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]nirvanaOutbound, len(s.sent))
	copy(out, s.sent)
	return out
}

func writeNirvanaSkillFile(t *testing.T, root, name, description, marker string) {
	t.Helper()
	dir := filepath.Join(root, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir skill dir %s: %v", dir, err)
	}
	body := fmt.Sprintf("---\nname: %s\ndescription: %q\n---\n\n%s\n", name, description, marker)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write SKILL.md for %s: %v", name, err)
	}
}

func messagesContainMarker(msgs []model.Message, marker string) bool {
	for _, msg := range msgs {
		if strings.Contains(msg.Content, marker) {
			return true
		}
		if raw, err := json.Marshal(msg); err == nil && strings.Contains(string(raw), marker) {
			return true
		}
	}
	return false
}

func TestNirvanaMinimalKernelUniformContractsAndIsomorphism(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	rootA := t.TempDir()
	rootB := t.TempDir()

	const alphaMarker = "ALPHA_ISOLATED_SKILL_MARKER"
	const betaMarker = "BETA_ISOLATED_SKILL_MARKER"
	writeNirvanaSkillFile(t, rootA, "alpha-runbook", "alpha runbook", alphaMarker)
	writeNirvanaSkillFile(t, rootB, "beta-runbook", "beta runbook", betaMarker)

	var muA sync.Mutex
	entryCallsA := 0
	workerCallsA := 0
	var workerReqsA [][]model.Message
	workerDoneA := make(chan struct{})
	var workerDoneOnceA sync.Once

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		if req.Model == "model-worker" {
			muA.Lock()
			workerCallsA++
			call := workerCallsA
			workerReqsA = append(workerReqsA, append([]model.Message(nil), req.Messages...))
			muA.Unlock()
			if call == 1 {
				argsBytes, _ := json.Marshal(`{"skill":"alpha-runbook"}`)
				fmt.Fprintf(w, `{"id":"nirvana-a-w-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"loading alpha","tool_calls":[{"id":"call-alpha-load","type":"function","function":{"name":"skill_load","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(argsBytes))
				return
			}
			workerDoneOnceA.Do(func() { close(workerDoneA) })
			fmt.Fprint(w, `{"id":"nirvana-a-w-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"worker-a-ok"},"finish_reason":"stop"}]}`)
			return
		}
		muA.Lock()
		entryCallsA++
		call := entryCallsA
		muA.Unlock()
		if messagesContainMarker(req.Messages, "turn two") {
			fmt.Fprint(w, `{"id":"nirvana-a-e-turn2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"host-a-turn-2"},"finish_reason":"stop"}]}`)
			return
		}
		switch call {
		case 1:
			argsBytes, _ := json.Marshal(`{"input":"load alpha"}`)
			fmt.Fprintf(w, `{"id":"nirvana-a-e-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"delegating worker","tool_calls":[{"id":"call-worker-a","type":"function","function":{"name":"worker","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(argsBytes))
		case 2:
			fmt.Fprint(w, `{"id":"nirvana-a-e-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"host-a-turn-1"},"finish_reason":"stop"}]}`)
		default:
			fmt.Fprint(w, `{"id":"nirvana-a-e-settle","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"host-a-worker-settled"},"finish_reason":"stop"}]}`)
		}
	}))
	t.Cleanup(srvA.Close)

	var muB sync.Mutex
	entryCallsB := 0
	var workerReqsB [][]model.Message
	workerDoneB := make(chan struct{})
	var workerDoneOnceB sync.Once

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		if req.Model == "model-worker" {
			muB.Lock()
			workerReqsB = append(workerReqsB, append([]model.Message(nil), req.Messages...))
			muB.Unlock()
			workerDoneOnceB.Do(func() { close(workerDoneB) })
			fmt.Fprint(w, `{"id":"nirvana-b-w-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"worker-b-ok"},"finish_reason":"stop"}]}`)
			return
		}
		muB.Lock()
		entryCallsB++
		call := entryCallsB
		muB.Unlock()
		if call == 1 {
			argsBytes, _ := json.Marshal(`{"input":"check isolation"}`)
			fmt.Fprintf(w, `{"id":"nirvana-b-e-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"delegating worker b","tool_calls":[{"id":"call-worker-b","type":"function","function":{"name":"worker","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(argsBytes))
			return
		}
		fmt.Fprint(w, `{"id":"nirvana-b-e-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"host-b-turn-1"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srvB.Close)

	storageRootA := filepath.Join(rootA, "storage")
	storageRootB := filepath.Join(rootB, "storage")

	writeMinimalConfig := func(root, apiURL, storageRoot string) string {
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
    tools:
      - { kind: agent, agent: worker }
  worker:
    model: model-worker
    context_window: 32000
    skill_dirs: [%q]
    tools:
      - { kind: tool, id: skill_load }
`, root, apiURL+"/v1", storageRoot, filepath.Join(root, "skills"))
		cfgPath := filepath.Join(root, "tagent.yaml")
		if err := os.WriteFile(cfgPath, []byte(doc), 0o644); err != nil {
			t.Fatalf("write config %s: %v", cfgPath, err)
		}
		return cfgPath
	}

	cfgPathA := writeMinimalConfig(rootA, srvA.URL, storageRootA)
	cfgPathB := writeMinimalConfig(rootB, srvB.URL, storageRootB)

	senderA := newNirvanaRecordingSender()
	senderB := newNirvanaRecordingSender()

	hostB, err := assembly.Boot(cfgPathB, assembly.WithSender(senderB))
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

	hostA, err := assembly.Boot(cfgPathA, assembly.WithSender(senderA))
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

	addrA := event.Address{AgentID: event.AgentID("user"), SessionID: event.SessionID("sess-a")}
	if _, err := hostA.Invoke(ctx, assembly.InvokeRequest{
		InvocationID:  event.InvocationID("inv-a-1"),
		Address:       addrA,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "run alpha"}},
	}); err != nil {
		t.Fatalf("Host A Invoke turn 1 failed: %v", err)
	}

	select {
	case <-workerDoneA:
	case <-ctx.Done():
		t.Fatalf("Host A worker did not finish second model request before deadline: %v", ctx.Err())
	}

	muA.Lock()
	reqsA := append([][]model.Message(nil), workerReqsA...)
	muA.Unlock()
	if len(reqsA) < 2 {
		t.Fatalf("Host A worker model requests = %d, want at least 2", len(reqsA))
	}
	hasAlphaInSecondReq := false
	for _, msg := range reqsA[1] {
		if msg.Role == model.RoleSystem && strings.Contains(msg.Content, alphaMarker) {
			hasAlphaInSecondReq = true
			break
		}
	}
	if !hasAlphaInSecondReq && !messagesContainMarker(reqsA[1], alphaMarker) {
		t.Errorf("Host A worker second request missing loaded skill marker %q", alphaMarker)
	}

	waitCtxA, waitCancelA := context.WithTimeout(ctx, 5*time.Second)
	sentAfterTurn1 := senderA.waitAtLeast(waitCtxA, 1)
	waitCancelA()
	if len(sentAfterTurn1) == 0 || sentAfterTurn1[0].Content != "host-a-turn-1" {
		t.Fatalf("Host A outbound deliveries after turn 1 = %+v, want first item \"host-a-turn-1\"", sentAfterTurn1)
	}

	addrB := event.Address{AgentID: event.AgentID("user"), SessionID: event.SessionID("sess-b")}
	if _, err := hostB.Invoke(ctx, assembly.InvokeRequest{
		InvocationID:  event.InvocationID("inv-b-1"),
		Address:       addrB,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "run beta"}},
	}); err != nil {
		t.Fatalf("Host B Invoke failed: %v", err)
	}

	select {
	case <-workerDoneB:
	case <-ctx.Done():
		t.Fatalf("Host B worker did not receive model request before deadline: %v", ctx.Err())
	}

	muB.Lock()
	reqsB := append([][]model.Message(nil), workerReqsB...)
	muB.Unlock()
	if len(reqsB) == 0 {
		t.Fatalf("Host B worker model received 0 requests")
	}
	for _, msgs := range reqsB {
		if messagesContainMarker(msgs, alphaMarker) {
			t.Errorf("process-global skillLoads leaked ALPHA_ISOLATED_SKILL_MARKER into independent Host B")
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
	beforeRestartCount := len(senderA.snapshot())

	if _, err := os.Stat(filepath.Join(storageRootA, "journal")); err == nil {
		t.Errorf("legacy double-layer root journal/ directory still created under storage root")
	}
	if info, err := os.Stat(filepath.Join(storageRootA, "sessions")); err != nil || !info.IsDir() {
		t.Errorf("single-layer sessions/ directory missing under storage root (err=%v)", err)
	}

	restartedA, err := assembly.Boot(cfgPathA, assembly.WithSender(senderA))
	if err != nil {
		t.Fatalf("restart Boot Host A failed: %v", err)
	}
	closedRestartedA := false
	t.Cleanup(func() {
		if !closedRestartedA {
			cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer ccancel()
			_ = restartedA.Close(cctx)
		}
	})

	if _, err := restartedA.Invoke(ctx, assembly.InvokeRequest{
		InvocationID:  event.InvocationID("inv-a-2"),
		Address:       addrA,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "turn two"}},
	}); err != nil {
		t.Fatalf("restarted Host A Invoke turn 2 failed: %v", err)
	}

	waitCtxA2, waitCancelA2 := context.WithTimeout(ctx, 5*time.Second)
	_ = senderA.waitAtLeast(waitCtxA2, beforeRestartCount+1)
	waitCancelA2()

	closedRestartedA = true
	if err := restartedA.Close(ctx); err != nil {
		t.Fatalf("Close restarted Host A failed: %v", err)
	}

	totalSentA := senderA.snapshot()
	restartedSentA := totalSentA[beforeRestartCount:]
	if len(restartedSentA) != 1 || restartedSentA[0].Content != "host-a-turn-2" {
		t.Errorf("Host A deliveries after restart = %+v (total=%+v), want exactly 1 new delivery \"host-a-turn-2\" without re-sending settled turns", restartedSentA, totalSentA)
	}
	hostATurn1Count := 0
	for _, item := range totalSentA {
		if item.Content == "host-a-turn-1" {
			hostATurn1Count++
		}
	}
	if hostATurn1Count != 1 {
		t.Errorf("Host A delivery count for \"host-a-turn-1\" across restart = %d, want 1", hostATurn1Count)
	}
}

func TestNirvanaModularReassemblyZeroBypassesAndZeroDocDebt(t *testing.T) {
	repoRoot := filepath.Clean("..")

	for _, requiredRel := range []string{
		"docs/adr/0008-static-assembly-and-uniform-contracts.md",
		"tool/spec/spec.go",
	} {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(requiredRel))); err != nil {
			t.Errorf("required Nirvana artifact %s is missing: %v", requiredRel, err)
		}
	}

	for _, retiredRel := range []string{
		"docs/wiki",
		"docs/api",
		"docs/demos",
		"docs/notes",
		"openspec/specs",
		"GLOSSARY.md",
		"CHANGELOG.md",
		"CONTRIBUTING.md",
		"README.en.md",
	} {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(retiredRel))); err == nil {
			t.Errorf("retired non-ADR debt path %s still exists", retiredRel)
		}
	}

	if evoEntries, err := os.ReadDir(filepath.Join(repoRoot, "features", "evolution")); err == nil {
		for _, entry := range evoEntries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
				t.Errorf("retired root package Go file features/evolution/%s still exists", entry.Name())
			}
		}
	}

	var skeletonFiles []string
	var contractChainFiles []string
	spacedChainPrefix := "//" + " 契约: docs/"
	tightChainPrefix := "//" + "契约: docs/"

	walkErr := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "openspec", ".wechat-config":
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(repoRoot, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if d.Name() == "skeleton_assert.go" {
			skeletonFiles = append(skeletonFiles, relSlash)
		}
		if strings.HasSuffix(d.Name(), ".go") && relSlash != "assembly/nirvana_coherence_anchor_test.go" {
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			text := string(raw)
			if strings.Contains(text, spacedChainPrefix) || strings.Contains(text, tightChainPrefix) {
				contractChainFiles = append(contractChainFiles, relSlash)
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk repo root %s: %v", repoRoot, walkErr)
	}
	if len(skeletonFiles) > 0 {
		sample := skeletonFiles
		if len(sample) > 5 {
			sample = sample[:5]
		}
		t.Errorf("found %d retired skeleton_assert.go files (sample: %v)", len(skeletonFiles), sample)
	}
	if len(contractChainFiles) > 0 {
		sample := contractChainFiles
		if len(sample) > 5 {
			sample = sample[:5]
		}
		t.Errorf("found %d Go files with retired doc contract-chain comments (sample: %v)", len(contractChainFiles), sample)
	}

	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "med.md"), []byte("reflect\n"), 0o644); err != nil {
		t.Fatalf("write med.md: %v", err)
	}

	const guardedMarker = "GUARDED_SKILL_MUST_NOT_LOAD"
	writeNirvanaSkillFile(t, root, "guarded-skill", "guarded skill", guardedMarker)

	var mu sync.Mutex
	entryCalls := 0
	workerCalls := 0
	var workerReqs [][]model.Message
	workerDone := make(chan struct{})
	var workerDoneOnce sync.Once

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
		if req.Model == "model-worker" {
			mu.Lock()
			workerCalls++
			call := workerCalls
			workerReqs = append(workerReqs, append([]model.Message(nil), req.Messages...))
			mu.Unlock()
			if call == 1 {
				argsBytes, _ := json.Marshal(`{"skill":"guarded-skill"}`)
				fmt.Fprintf(w, `{"id":"nirvana-mod-w-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"attempting guarded skill","tool_calls":[{"id":"call-guarded-skill","type":"function","function":{"name":"skill_load","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(argsBytes))
				return
			}
			workerDoneOnce.Do(func() { close(workerDone) })
			fmt.Fprint(w, `{"id":"nirvana-mod-w-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"worker-blocked-done"},"finish_reason":"stop"}]}`)
			return
		}
		mu.Lock()
		entryCalls++
		call := entryCalls
		mu.Unlock()
		if call == 1 {
			argsBytes, _ := json.Marshal(`{"input":"attempt guarded load"}`)
			fmt.Fprintf(w, `{"id":"nirvana-mod-e-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"delegating guarded worker","tool_calls":[{"id":"call-mod-worker","type":"function","function":{"name":"worker","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, string(argsBytes))
			return
		}
		fmt.Fprint(w, `{"id":"nirvana-mod-e-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"entry-done"},"finish_reason":"stop"}]}`)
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
    plugins:
      - name: meditation
        with:
          interval: 10m
          min_gap: 30m
          prompt_file: med.md
    tools:
      - { kind: agent, agent: worker }
  worker:
    model: model-worker
    context_window: 32000
    skill_dirs: [%q]
    plugins:
      - name: governance
        with:
          risk_rules:
            - { tool: skill_load, level: critical }
    tools:
      - { kind: tool, id: skill_load }
`, root, srv.URL+"/v1", storageRoot, filepath.Join(root, "skills"))

	cfgPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfgPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}

	sender := newNirvanaRecordingSender()
	host, err := assembly.Boot(cfgPath, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot with parameterized governance plugin failed: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer ccancel()
			_ = host.Close(cctx)
		}
	})

	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID:  event.InvocationID("inv-mod-1"),
		Address:       event.Address{AgentID: event.AgentID("user"), SessionID: event.SessionID("sess-mod")},
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "run modular check"}},
	}); err != nil {
		t.Fatalf("Invoke modular check failed: %v", err)
	}

	select {
	case <-workerDone:
	case <-ctx.Done():
		t.Fatalf("worker subagent did not finish second model request before deadline: %v", ctx.Err())
	}

	closed = true
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close modular host failed: %v", err)
	}

	mu.Lock()
	reqs := append([][]model.Message(nil), workerReqs...)
	mu.Unlock()
	if len(reqs) < 2 {
		t.Fatalf("worker subagent model requests = %d, want at least 2 after governance interception receipt", len(reqs))
	}
	for _, msgs := range reqs {
		if messagesContainMarker(msgs, guardedMarker) {
			t.Errorf("subagent skill_load escaped kernel PreHook[Call] governance and exposed %s", guardedMarker)
			break
		}
	}

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() && d.Name() == "reflection-anchors" {
			t.Errorf("legacy sidecar directory reflection-anchors still created at %s", path)
		}
		if !d.IsDir() && d.Name() == "anchors.json" {
			t.Errorf("legacy sidecar file anchors.json still created at %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk temp root %s: %v", root, err)
	}
}
