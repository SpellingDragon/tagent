package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/memory/embedder"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

type c14WireMessage struct {
	Role       string `json:"role"`
	Content    any    `json:"content"`
	ToolCallID string `json:"tool_call_id"`
}

type c14WireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

type c14WireRequest struct {
	Model    string           `json:"model"`
	Messages []c14WireMessage `json:"messages"`
	Tools    []c14WireTool    `json:"tools"`
}

func c14MsgText(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					b.WriteString(text)
				}
			}
		}
		return b.String()
	default:
		return ""
	}
}

func c14SystemMessages(req c14WireRequest) []string {
	var out []string
	for _, msg := range req.Messages {
		if msg.Role == "system" {
			out = append(out, c14MsgText(msg.Content))
		}
	}
	return out
}

func c14HasMessage(req c14WireRequest, role, sub string) bool {
	for _, msg := range req.Messages {
		if msg.Role == role && strings.Contains(c14MsgText(msg.Content), sub) {
			return true
		}
	}
	return false
}

func c14LatestUserBlock(req c14WireRequest) string {
	end := -1
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			end = i
			break
		}
	}
	if end < 0 {
		return ""
	}
	start := end
	for start > 0 && req.Messages[start-1].Role == "user" {
		start--
	}
	var out strings.Builder
	for i := start; i <= end; i++ {
		if i > start {
			out.WriteByte('\n')
		}
		out.WriteString(c14MsgText(req.Messages[i].Content))
	}
	return out.String()
}

func c14ToolNames(req c14WireRequest) []string {
	out := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		out = append(out, tool.Function.Name)
	}
	return out
}

func c14ToolReply(id, name, args string) string {
	b, _ := json.Marshal(map[string]any{
		"id":      "resp-" + id,
		"object":  "chat.completion",
		"created": 1700000000,
		"model":   "c14-model",
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": "tool_calls",
			"message": map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []map[string]any{{
					"id":   id,
					"type": "function",
					"function": map[string]any{
						"name":      name,
						"arguments": args,
					},
				}},
			},
		}},
	})
	return string(b)
}

func c14TextReply(text string) string {
	b, _ := json.Marshal(map[string]any{
		"id":      "resp-text",
		"object":  "chat.completion",
		"created": 1700000000,
		"model":   "c14-model",
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": "stop",
			"message": map[string]any{
				"role":    "assistant",
				"content": text,
			},
		}},
	})
	return string(b)
}

func c14LastToolOutput(req c14WireRequest, callID string) (string, bool) {
	for _, msg := range req.Messages {
		if msg.Role == "tool" && msg.ToolCallID == callID {
			return c14MsgText(msg.Content), true
		}
	}
	return "", false
}

func c14LatestCheckpointSlices(t *testing.T, ctx context.Context, root string, scope durable.Scope) map[string]json.RawMessage {
	t.Helper()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: false})
	if err != nil {
		t.Fatalf("open read-only store %s: %v", root, err)
	}
	defer func() { _ = store.Close() }()
	snap, found, err := store.LoadCheckpoint(ctx, scope)
	if err != nil {
		t.Fatalf("load checkpoint %s: %v", scope, err)
	}
	if !found {
		return nil
	}
	var env struct {
		Slices map[string]json.RawMessage `json:"slices"`
	}
	if err := json.Unmarshal(snap.Payload, &env); err != nil {
		t.Fatalf("unmarshal checkpoint envelope %s: %v", scope, err)
	}
	return env.Slices
}

func c14ReadRLPromptVersions(t *testing.T, root string) []string {
	t.Helper()
	var versions []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var rec struct {
				PromptVersion string `json:"prompt_version"`
				ModelView     struct {
					PromptVersion string `json:"prompt_version"`
				} `json:"model_view"`
				Decision struct {
					ModelView struct {
						PromptVersion string `json:"prompt_version"`
					} `json:"model_view"`
				} `json:"decision"`
				Observation struct {
					PromptVersion string `json:"prompt_version"`
				} `json:"observation"`
			}
			if json.Unmarshal([]byte(line), &rec) == nil {
				for _, pv := range []string{
					rec.PromptVersion,
					rec.ModelView.PromptVersion,
					rec.Decision.ModelView.PromptVersion,
					rec.Observation.PromptVersion,
				} {
					if pv != "" {
						versions = append(versions, pv)
					}
				}
			}
		}
		return nil
	})
	return versions
}

func c14Wait(t *testing.T, timeout time.Duration, label string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", label)
}

func c14HasSubstr(items []string, sub string) bool {
	for _, s := range items {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// TestEndToEndEngineWiringSingleRoleSystemScopedConsumerCancelledCloseAndWeChatOnlineApproval checks C14 end-to-end contracts.
func TestEndToEndEngineWiringSingleRoleSystemScopedConsumerCancelledCloseAndWeChatOnlineApproval(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	{
		merged, err := config.MergePluginMounts([]config.PluginMount{{Name: "compress", Disabled: true}}, nil, 4096)
		if err != nil {
			t.Fatalf("MergePluginMounts top -compress: %v", err)
		}
		for _, m := range merged {
			if m.Name == "compress" && !m.Disabled {
				t.Fatalf("top-level -compress was overridden by context_window: %+v", merged)
			}
		}
		reenabled, err := config.MergePluginMounts(
			[]config.PluginMount{{Name: "compress", Disabled: true}},
			[]config.PluginMount{{Name: "compress"}},
			4096,
		)
		if err != nil {
			t.Fatalf("MergePluginMounts agent re-enable compress: %v", err)
		}
		found := false
		for _, m := range reenabled {
			if m.Name == "compress" && !m.Disabled {
				found = true
			}
		}
		if !found {
			t.Fatalf("agent-level compress did not override top-level -compress: %+v", reenabled)
		}
	}

	{
		t.Setenv("TAGENT_C14_MAIN_KEY", "main-key")
		t.Setenv("TAGENT_C14_WORKER_KEY", "worker-key")
		t.Setenv("TAGENT_C14_EMBED_KEY", "embed-key")

		var embedCalls atomic.Int32
		embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/embeddings") {
				http.NotFound(w, r)
				return
			}
			embedCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.25,0.5,0.75,0.5]}],"model":"text-embed-test","usage":{"prompt_tokens":2,"total_tokens":2}}`))
		}))
		defer embedSrv.Close()

		var (
			mu                  sync.Mutex
			skillRefOut         string
			declWorkerReqs      []c14WireRequest
			dynDefaultReqs      []c14WireRequest
			dynCustomReqs       []c14WireRequest
			workerNoticeCount   int
			meditationDelivered atomic.Bool
		)

		workDir := t.TempDir()
		skillDir := filepath.Join(workDir, "skills", "demo")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatalf("mkdir skill dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: demo\ndescription: demo skill\n---\nDEMO SKILL BODY\n"), 0o644); err != nil {
			t.Fatalf("write SKILL.md: %v", err)
		}
		refFile := filepath.Join(skillDir, "ref.txt")
		if err := os.WriteFile(refFile, []byte("SKILL-REF-DOC-OK"), 0o644); err != nil {
			t.Fatalf("write ref.txt: %v", err)
		}
		readSkillRefArgs, _ := json.Marshal(map[string]any{"file_name": refFile})

		providerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				http.NotFound(w, r)
				return
			}
			raw, _ := io.ReadAll(r.Body)
			var req c14WireRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			latestUser := c14LatestUserBlock(req)
			hasMainTurn := c14HasMessage(req, "user", "c14-main-turn")
			_, doneReadSkill := c14LastToolOutput(req, "call-read-skill-ref")
			_, doneRecall := c14LastToolOutput(req, "call-recall")
			_, doneDeclWorker := c14LastToolOutput(req, "call-decl-worker")
			_, doneDynDefault := c14LastToolOutput(req, "call-dyn-default")
			_, doneDynCustom := c14LastToolOutput(req, "call-dyn-custom")
			mainToolsPending := hasMainTurn && (!doneReadSkill || !doneRecall || !doneDeclWorker || !doneDynDefault || !doneDynCustom)
			if strings.Contains(latestUser, "MEDITATION-INSIGHT-C14") {
				meditationDelivered.Store(true)
			}
			if strings.Contains(latestUser, "decl-worker-ok") || strings.Contains(latestUser, "dyn-default-ok") || strings.Contains(latestUser, "dyn-custom-ok") {
				mu.Lock()
				workerNoticeCount++
				mu.Unlock()
			}
			switch {
			case strings.Contains(strings.Join(c14SystemMessages(req), "\n"), "MEDITATION-REFLECT") || strings.Contains(latestUser, "MEDITATION-REFLECT") || strings.Contains(latestUser, "reflection"):
				_, _ = w.Write([]byte(c14TextReply("MEDITATION-INSIGHT-C14")))
			case strings.Contains(latestUser, "decl-worker-probe"):
				mu.Lock()
				declWorkerReqs = append(declWorkerReqs, req)
				mu.Unlock()
				_, _ = w.Write([]byte(c14TextReply("decl-worker-ok")))
			case strings.Contains(latestUser, "dyn-default-probe"):
				mu.Lock()
				dynDefaultReqs = append(dynDefaultReqs, req)
				mu.Unlock()
				_, _ = w.Write([]byte(c14TextReply("dyn-default-ok")))
			case strings.Contains(latestUser, "dyn-custom-probe"):
				mu.Lock()
				dynCustomReqs = append(dynCustomReqs, req)
				mu.Unlock()
				_, _ = w.Write([]byte(c14TextReply("dyn-custom-ok")))
			case mainToolsPending || strings.Contains(latestUser, "c14-main-turn"):
				if out, ok := c14LastToolOutput(req, "call-read-skill-ref"); ok {
					mu.Lock()
					skillRefOut = out
					mu.Unlock()
				}
				switch {
				case !c14HasMessage(req, "tool", "SKILL-REF-DOC-OK") && !doneReadSkill:
					_, _ = w.Write([]byte(c14ToolReply("call-read-skill-ref", "read_file", string(readSkillRefArgs))))
				case !doneRecall:
					_, _ = w.Write([]byte(c14ToolReply("call-recall", "recall_query", `{"text":"c14-main-turn"}`)))
				case !doneDeclWorker:
					_, _ = w.Write([]byte(c14ToolReply("call-decl-worker", "worker", `{"input":"decl-worker-probe"}`)))
				case !doneDynDefault:
					_, _ = w.Write([]byte(c14ToolReply("call-dyn-default", "call_subagent", `{"name":"worker","input":"dyn-default-probe"}`)))
				case !doneDynCustom:
					_, _ = w.Write([]byte(c14ToolReply("call-dyn-custom", "call_subagent", `{"name":"worker","prompt":"CUSTOM-WORKER-PROMPT","input":"dyn-custom-probe"}`)))
				default:
					_, _ = w.Write([]byte(c14TextReply("c14-phase1-done")))
				}
			case strings.Contains(latestUser, "MEDITATION-INSIGHT-C14"):
				_, _ = w.Write([]byte(c14TextReply("delivered-consumed")))
			case strings.Contains(latestUser, "decl-worker-ok") || strings.Contains(latestUser, "dyn-default-ok") || strings.Contains(latestUser, "dyn-custom-ok"):
				_, _ = w.Write([]byte(c14TextReply("notice-acked")))
			default:
				_, _ = w.Write([]byte(c14TextReply("default-ok")))
			}
		}))
		defer providerSrv.Close()

		dataDir := filepath.Join(workDir, "data")
		cfgPath := filepath.Join(workDir, "tagent.yaml")
		doc := fmt.Sprintf(`entry: tagent
provider: main_prov
model: main-model
providers:
  main_prov:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_C14_MAIN_KEY
  worker_prov:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_C14_WORKER_KEY
plugins:
  - -compress
  - name: governance
    with:
      risk_rules:
        - tool: read_file
          level: low
          action: allow
          rule: r.read.allow
  - name: approval
    with:
      ttl: 5m
  - name: meditation
    with:
      interval: 40ms
      min_gap: 0s
      session: reflect-c14
      prompt: MEDITATION-REFLECT
      deliver_to: [tagent]
  - rl
agents:
  tagent:
    system_prompt:
      text: MAIN-TEXT-PROMPT
    skill_dirs: [skills]
    context_window: 4000
    memory:
      type: journal
      path: data
      engine:
        backend: semantic
        embedding:
          provider: openai
          model: text-embed-test
          api_key_env: TAGENT_C14_EMBED_KEY
          dimensions: 4
          api_endpoint: %q
    file:
      base_dir: .
    tools:
      - read_file
      - recall_query
      - call_subagent
      - { agent: worker }
  worker:
    provider: worker_prov
    model: worker-model
    system_prompt:
      text: WORKER-TEXT-PROMPT
    memory:
      type: journal
      path: data
    file:
      base_dir: .
    tools:
      - read_file
`, providerSrv.URL+"/v1", providerSrv.URL+"/v1", embedSrv.URL+"/v1")
		writeHostDocumentFile(t, cfgPath, doc)

		host, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
		if err != nil {
			t.Fatalf("Boot failed: %v", err)
		}
		mainAddr := event.Address{AgentID: "tagent", SessionID: "session-c14"}
		turn, err := host.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-c14-1",
			Address:      mainAddr,
			Input:        []model.Message{{Role: model.RoleUser, Content: "c14-main-turn"}},
		})
		if err != nil || turn.Terminal != model.KindCompleted {
			t.Fatalf("Invoke main turn = (%+v, %v), want completed", turn, err)
		}
		c14Wait(t, 8*time.Second, "decl and dynamic worker requests", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(declWorkerReqs) > 0 && len(dynDefaultReqs) > 0 && len(dynCustomReqs) > 0
		})
		if !strings.Contains(skillRefOut, "SKILL-REF-DOC-OK") {
			t.Errorf("read_file of skill_dirs reference = %q, want SKILL-REF-DOC-OK", skillRefOut)
		}
		if embedCalls.Load() == 0 {
			t.Errorf("embedder calls = 0, want > 0 from wired memory.engine.embedding")
		}
		mu.Lock()
		dReq := declWorkerReqs[0]
		defReq := dynDefaultReqs[0]
		custReq := dynCustomReqs[0]
		mu.Unlock()
		if sys := c14SystemMessages(dReq); len(sys) != 1 || !strings.Contains(sys[0], "WORKER-TEXT-PROMPT") {
			t.Errorf("declared worker system messages = %q, want exactly one WORKER-TEXT-PROMPT", sys)
		}
		if defReq.Model != "worker-model" {
			t.Errorf("call_subagent(name=worker) model = %q, want worker-model", defReq.Model)
		}
		if tools := c14ToolNames(defReq); strings.Contains(strings.Join(tools, ","), "recall_query") || !c14HasSubstr(tools, "read_file") {
			t.Errorf("call_subagent(name=worker) tools = %v, want worker tools only", tools)
		}
		if sys := c14SystemMessages(defReq); len(sys) != 1 || !strings.Contains(sys[0], "WORKER-TEXT-PROMPT") {
			t.Errorf("call_subagent(name=worker) system messages = %q, want exactly one WORKER-TEXT-PROMPT", sys)
		}
		if sys := c14SystemMessages(custReq); len(sys) != 1 || !strings.Contains(sys[0], "CUSTOM-WORKER-PROMPT") || strings.Contains(sys[0], "WORKER-TEXT-PROMPT") {
			t.Errorf("call_subagent(name=worker, prompt=custom) system messages = %q, want exactly one CUSTOM-WORKER-PROMPT", sys)
		}

		cancelledCtx, cancelNow := context.WithCancel(context.Background())
		cancelNow()
		if err := host.Close(cancelledCtx); err != nil {
			t.Fatalf("Host.Close(cancelledCtx) failed: %v", err)
		}
		rlAgentDir := filepath.Join(workDir, "rl", "tagent")
		rlStreamPath := filepath.Join(rlAgentDir, rl.SinkRecordsFile)
		rlRaw, err := os.ReadFile(rlStreamPath)
		if err != nil {
			t.Errorf("expected single RL JSONL stream at %s after cancelled Close: %v", rlStreamPath, err)
		} else if len(strings.TrimSpace(string(rlRaw))) == 0 {
			t.Errorf("RL JSONL stream at %s is empty after cancelled Close", rlStreamPath)
		} else {
			for _, rawLine := range strings.Split(strings.TrimSpace(string(rlRaw)), "\n") {
				if strings.TrimSpace(rawLine) == "" {
					continue
				}
				if _, parseErr := rl.ParseLine([]byte(rawLine)); parseErr != nil {
					t.Errorf("RL JSONL line corrupt after cancelled Close: %v", parseErr)
					break
				}
			}
		}
		if entries, readErr := os.ReadDir(rlAgentDir); readErr == nil {
			for _, ent := range entries {
				if ent.Name() != rl.SinkRecordsFile {
					t.Errorf("unexpected artifact %q in RL single-stream directory %s", ent.Name(), rlAgentDir)
				}
			}
		}
		mainSlices := c14LatestCheckpointSlices(t, ctx, dataDir, durable.Session(mainAddr))
		if mainSlices == nil {
			t.Fatalf("missing checkpoint slices for %s after cancelled Close", mainAddr)
		}
		if _, hasCompress := mainSlices["compress@tagent"]; hasCompress {
			t.Errorf("compress@tagent mounted despite top-level -compress: slices=%v", mainSlices)
		}
		if rawWorkerGov, ok := mainSlices["governance@worker"]; ok && string(rawWorkerGov) != "{}" {
			t.Errorf("governance@worker leaked into tagent scope snapshot: %s", string(rawWorkerGov))
		}
		if _, hasWorkerMed := mainSlices["meditation@worker"]; hasWorkerMed {
			t.Errorf("top-level meditation mounted onto delegated worker: slices=%v", mainSlices)
		}

		host2, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
		if err != nil {
			t.Fatalf("cold restart Boot failed: %v", err)
		}
		active := host2.Run().ActiveSessions("tagent")
		foundMain := false
		for _, addr := range active {
			if addr == mainAddr {
				foundMain = true
			}
			if addr.SessionID == "reflect-c14" {
				t.Errorf("ActiveSessions exposed reflection session: %+v", active)
			}
		}
		if !foundMain {
			t.Errorf("ActiveSessions after cold boot = %+v, want restored %+v", active, mainAddr)
		}
		c14Wait(t, 8*time.Second, "meditation delivery into restored business session", func() bool {
			for _, evt := range host2.Run().SessionFacts(mainAddr) {
				if strings.Contains(evt.Message.Content, "MEDITATION-INSIGHT-C14") {
					return true
				}
			}
			return false
		})
		_ = host2.Close(ctx)
		_ = workerNoticeCount
	}

	{
		t.Setenv("TAGENT_C14_PV_KEY", "pv-key")
		pvDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(pvDir, "a.md"), []byte("PROMPT-A-v1"), 0o644); err != nil {
			t.Fatal(err)
		}
		bPath := filepath.Join(pvDir, "b.md")
		if err := os.WriteFile(bPath, []byte("PROMPT-B-v1"), 0o644); err != nil {
			t.Fatal(err)
		}
		pvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(c14TextReply("pv-ok")))
		}))
		defer pvSrv.Close()
		cfgPath := filepath.Join(pvDir, "tagent.yaml")
		doc := fmt.Sprintf(`entry: tagent
provider: local
model: pv-model
prompt_dir: .
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_C14_PV_KEY
plugins:
  - rl
agents:
  tagent:
    system_prompt:
      files: [a.md, b.md]
    memory:
      type: journal
      path: data
`, pvSrv.URL+"/v1")
		writeHostDocumentFile(t, cfgPath, doc)

		h1, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
		if err != nil {
			t.Fatalf("pv Boot #1: %v", err)
		}
		addr := event.Address{AgentID: "tagent", SessionID: "pv-session"}
		if _, err := h1.Invoke(ctx, assembly.InvokeRequest{InvocationID: "pv-1", Address: addr, Input: []model.Message{{Role: model.RoleUser, Content: "hello"}}}); err != nil {
			t.Fatalf("pv Invoke #1: %v", err)
		}
		if err := h1.Close(ctx); err != nil {
			t.Fatalf("pv Close #1: %v", err)
		}
		rlDir := filepath.Join(pvDir, "rl", "tagent")
		v1 := c14ReadRLPromptVersions(t, rlDir)
		if len(v1) == 0 {
			t.Fatalf("no prompt_version recorded in RL stream after first boot")
		}
		if err := os.WriteFile(bPath, []byte("PROMPT-B-v2-changed"), 0o644); err != nil {
			t.Fatal(err)
		}
		h2, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
		if err != nil {
			t.Fatalf("pv Boot #2: %v", err)
		}
		if _, err := h2.Invoke(ctx, assembly.InvokeRequest{InvocationID: "pv-2", Address: addr, Input: []model.Message{{Role: model.RoleUser, Content: "hello-2"}}}); err != nil {
			t.Fatalf("pv Invoke #2: %v", err)
		}
		if err := h2.Close(ctx); err != nil {
			t.Fatalf("pv Close #2: %v", err)
		}
		allVersions := c14ReadRLPromptVersions(t, rlDir)
		if len(allVersions) <= len(v1) {
			t.Fatalf("no additional prompt_version appended to RL stream after second boot: before=%d after=%d", len(v1), len(allVersions))
		}
		v2 := allVersions[len(v1):]
		if v1[0] == v2[0] {
			t.Errorf("PromptVersion unchanged after modifying second prompt file b.md: v1=%q v2=%q", v1[0], v2[0])
		}
		if entries, readErr := os.ReadDir(rlDir); readErr == nil {
			if len(entries) != 1 || entries[0].Name() != rl.SinkRecordsFile {
				t.Errorf("RL directory %s entries = %+v, want single stream %s", rlDir, entries, rl.SinkRecordsFile)
			}
		}
	}

	{
		t.Setenv("TAGENT_C14_APPR_KEY", "appr-key")
		apprDir := t.TempDir()
		apprSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(c14TextReply("appr-ok")))
		}))
		defer apprSrv.Close()
		cfgPath := filepath.Join(apprDir, "tagent.yaml")
		doc := fmt.Sprintf(`entry: tagent
provider: local
model: appr-model
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_C14_APPR_KEY
agents:
  tagent:
    memory:
      type: journal
      path: data
`, apprSrv.URL+"/v1")
		writeHostDocumentFile(t, cfgPath, doc)
		mgr1 := approval.NewApprovalManager(5 * time.Minute)
		h1, err := assembly.Boot(cfgPath, assembly.WithApprovals(mgr1), assembly.WithSender(&hostRecordingSender{}))
		if err != nil {
			t.Fatalf("WithApprovals Boot #1: %v", err)
		}
		addr := event.Address{AgentID: "tagent", SessionID: "appr-session"}
		args := []byte(`{"path":"secret.txt"}`)
		req, err := mgr1.ResolveHold(ctx, addr, "read_file", args, "high", "r.hold", "manual", "")
		if err != nil || req == nil || req.Status != approval.ApprovalPending {
			t.Fatalf("ResolveHold #1 = (%+v, %v)", req, err)
		}
		if err := h1.Close(ctx); err != nil {
			t.Fatalf("WithApprovals Close #1: %v", err)
		}

		mgr2 := approval.NewApprovalManager(5 * time.Minute)
		h2, err := assembly.Boot(cfgPath, assembly.WithApprovals(mgr2), assembly.WithSender(&hostRecordingSender{}))
		if err != nil {
			t.Fatalf("WithApprovals Boot #2: %v", err)
		}
		defer func() { _ = h2.Close(ctx) }()
		pending := mgr2.Pending()
		if len(pending) != 1 || pending[0].ID != req.ID {
			t.Fatalf("restored WithApprovals pending = %+v, want [%s]", pending, req.ID)
		}
		if _, err := mgr2.Decide(req.ID, approval.ApprovalApproved, "op"); err != nil {
			t.Fatalf("Decide approve: %v", err)
		}
		consumed, err := mgr2.ResolveHold(ctx, addr, "read_file", args, "high", "r.hold", "manual", "")
		if err != nil || consumed == nil || consumed.Status != approval.ApprovalApproved {
			t.Fatalf("ResolveHold consume once = (%+v, %v)", consumed, err)
		}
		reheld, err := mgr2.ResolveHold(ctx, addr, "read_file", args, "high", "r.hold", "manual", "")
		if err != nil || reheld == nil || reheld.Status != approval.ApprovalPending || reheld.ID == req.ID {
			t.Fatalf("ResolveHold second replay = (%+v, %v), want fresh pending", reheld, err)
		}
	}
}

// TestBootRefusesMissingEmbeddingKeyMissingSkillDirAndCloseSurfacesCheckpointErrorsWhenNotDrained verifies negative fail-closed boundaries for C14.
func TestBootRefusesMissingEmbeddingKeyMissingSkillDirAndCloseSurfacesCheckpointErrorsWhenNotDrained(t *testing.T) {
	{
		t.Setenv("TAGENT_C14_NEG_KEY", "ok-key")
		_ = os.Unsetenv("TAGENT_C14_MISSING_EMBED_KEY")
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "tagent.yaml")
		doc := `entry: tagent
provider: local
model: m
providers:
  local:
    provider: openai
    api_endpoint: "http://127.0.0.1:1/v1"
    api_key_env: TAGENT_C14_NEG_KEY
agents:
  tagent:
    memory:
      type: journal
      path: data
      engine:
        backend: semantic
        embedding:
          provider: openai
          model: text-embed-3-small
          api_key_env: TAGENT_C14_MISSING_EMBED_KEY
          dimensions: 1536
`
		writeHostDocumentFile(t, cfgPath, doc)
		if _, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{})); !errors.Is(err, embedder.ErrEmbeddingKey) {
			t.Errorf("Boot with missing embedding key = %v, want ErrEmbeddingKey", err)
		}
	}

	{
		t.Setenv("TAGENT_C14_NEG_KEY", "ok-key")
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "tagent.yaml")
		doc := `entry: tagent
provider: local
model: m
providers:
  local:
    provider: openai
    api_endpoint: "http://127.0.0.1:1/v1"
    api_key_env: TAGENT_C14_NEG_KEY
agents:
  tagent:
    skill_dirs: [does-not-exist]
    memory:
      type: journal
      path: data
`
		writeHostDocumentFile(t, cfgPath, doc)
		if _, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{})); err == nil {
			t.Errorf("Boot with missing skill_dirs succeeded, want named error")
		}
	}

	{
		t.Setenv("TAGENT_C14_NEG_KEY", "ok-key")
		started := make(chan struct{})
		release := make(chan struct{})
		slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-started:
			default:
				close(started)
			}
			<-release
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(c14TextReply("late-done")))
		}))
		defer func() {
			close(release)
			slowSrv.Close()
		}()

		dir := t.TempDir()
		dataDir := filepath.Join(dir, "data")
		cfgPath := filepath.Join(dir, "tagent.yaml")
		doc := fmt.Sprintf(`entry: tagent
provider: local
model: m
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_C14_NEG_KEY
agents:
  tagent:
    memory:
      type: journal
      path: data
`, slowSrv.URL+"/v1")
		writeHostDocumentFile(t, cfgPath, doc)

		host, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
		if err != nil {
			t.Fatalf("Boot slow host: %v", err)
		}
		invokeDone := make(chan error, 1)
		go func() {
			_, invErr := host.Invoke(context.Background(), assembly.InvokeRequest{
				InvocationID: "inv-stuck",
				Address:      event.Address{AgentID: "tagent", SessionID: "stuck-session"},
				Input:        []model.Message{{Role: model.RoleUser, Content: "hang"}},
			})
			invokeDone <- invErr
		}()
		c14Wait(t, 5*time.Second, "stuck model request to start", func() bool {
			select {
			case <-started:
				return true
			default:
				return false
			}
		})

		var sessionCheckpoint string
		_ = filepath.Walk(dataDir, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr == nil && !info.IsDir() && info.Name() == "active.log" {
				sessionCheckpoint = filepath.Join(filepath.Dir(path), "checkpoint.json")
			}
			return nil
		})
		if sessionCheckpoint == "" {
			t.Fatalf("could not locate session scope directory under %s", dataDir)
		}
		if err := os.RemoveAll(sessionCheckpoint); err != nil {
			t.Fatalf("remove %s: %v", sessionCheckpoint, err)
		}
		if err := os.MkdirAll(sessionCheckpoint, 0o755); err != nil {
			t.Fatalf("mkdir obstruction %s: %v", sessionCheckpoint, err)
		}

		shortCtx, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer shortCancel()
		closeErr := host.Close(shortCtx)
		report := host.CloseReport()
		if report.Drained {
			t.Errorf("expected !drained close report while request was blocked, got %+v", report)
		}
		if closeErr == nil {
			t.Errorf("Host.Close swallowed checkpoint I/O error when !drained (report=%+v)", report)
		}
		<-invokeDone
	}
}
