package assembly_test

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
	"reflect"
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
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

type atomicProbeSender struct {
	mu   sync.Mutex
	sent []event.Address
}

func (s *atomicProbeSender) Send(_ context.Context, target event.Address, _ string) error {
	s.mu.Lock()
	s.sent = append(s.sent, target)
	s.mu.Unlock()
	return nil
}

type atomicWireMessage struct {
	Role       string `json:"role"`
	Content    any    `json:"content"`
	ToolCallID string `json:"tool_call_id"`
}

type atomicWireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"function"`
}

type atomicWireRequest struct {
	Model               string              `json:"model"`
	Messages            []atomicWireMessage `json:"messages"`
	Tools               []atomicWireTool    `json:"tools"`
	Temperature         *float64            `json:"temperature"`
	ThinkingEnabled     *bool               `json:"thinking_enabled"`
	ReasoningEffort     *string             `json:"reasoning_effort"`
	MaxTokens           *int                `json:"max_tokens"`
	MaxCompletionTokens *int                `json:"max_completion_tokens"`
}

func atomicMessageText(raw any) string {
	switch value := raw.(type) {
	case string:
		return value
	case []any:
		var out strings.Builder
		for _, item := range value {
			if m, ok := item.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					out.WriteString(text)
				}
			}
		}
		return out.String()
	default:
		return ""
	}
}

func atomicHasMessage(req atomicWireRequest, role, substr string) bool {
	for _, msg := range req.Messages {
		if (role == "" || msg.Role == role) && strings.Contains(atomicMessageText(msg.Content), substr) {
			return true
		}
	}
	return false
}

// atomicLatestUserBlock concatenates the trailing contiguous user messages of
// the current turn (ignoring prior turns separated by assistant/tool messages).
func atomicLatestUserBlock(req atomicWireRequest) string {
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
		out.WriteString(atomicMessageText(req.Messages[i].Content))
	}
	return out.String()
}

func atomicFindToolResult(req atomicWireRequest, callID string) (string, bool) {
	for _, msg := range req.Messages {
		if msg.Role == "tool" && msg.ToolCallID == callID {
			return atomicMessageText(msg.Content), true
		}
	}
	return "", false
}

func atomicReply(text string) string {
	payload, _ := json.Marshal(map[string]any{
		"id":      "chatcmpl-atomic",
		"object":  "chat.completion",
		"created": 1700000000,
		"choices": []map[string]any{
			{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": text},
				"finish_reason": "stop",
			},
		},
	})
	return string(payload)
}

func atomicMultiToolReply(calls [][3]string) string {
	items := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		items = append(items, map[string]any{
			"id":   call[0],
			"type": "function",
			"function": map[string]any{
				"name":      call[1],
				"arguments": call[2],
			},
		})
	}
	payload, _ := json.Marshal(map[string]any{
		"id":      "chatcmpl-atomic-tools",
		"object":  "chat.completion",
		"created": 1700000000,
		"choices": []map[string]any{
			{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "", "tool_calls": items},
				"finish_reason": "tool_calls",
			},
		},
	})
	return string(payload)
}

func atomicStartMCPServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "shared-probe", "version": "1.0.0"},
			}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "probe_echo",
						"description": "echoes probe input",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{"text": map[string]any{"type": "string"}},
						},
					},
				},
			}
		case "tools/call":
			result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "probe-ok"}},
			}
		default:
			result = map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

type atomicProvider struct {
	server *httptest.Server
	decide func(atomicWireRequest) string
}

func newAtomicProvider(t *testing.T, decide func(atomicWireRequest) string) *atomicProvider {
	t.Helper()
	p := &atomicProvider{decide: decide}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req atomicWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, p.decide(req))
	}))
	t.Cleanup(p.server.Close)
	return p
}

func atomicHostApprovals(host *assembly.Host) (*approval.ApprovalManager, bool) {
	face, ok := any(host).(interface {
		Approvals() *approval.ApprovalManager
	})
	if !ok {
		return nil, false
	}
	return face.Approvals(), true
}

func atomicRunApprovals(run *assembly.Run) (*approval.ApprovalManager, bool) {
	face, ok := any(run).(interface {
		Approvals() *approval.ApprovalManager
	})
	if !ok {
		return nil, false
	}
	return face.Approvals(), true
}

func atomicWaitPending(t *testing.T, mgr *approval.ApprovalManager, match func(*approval.ApprovalRequest) bool, label string) *approval.ApprovalRequest {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, req := range mgr.Pending() {
			if match(req) {
				return req
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pending approval %s (current=%+v)", label, mgr.Pending())
	return nil
}

// TestAtomicBootSingleBuildAllBorrowedMCPAndOrderedDirtyScopeClose verifies baseDir anchoring, single BuildAll, sampling, MCP isolation, and close ordering.
func TestAtomicBootSingleBuildAllBorrowedMCPAndOrderedDirtyScopeClose(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cfgDir := t.TempDir()
	otherCwd := t.TempDir()
	promptPath := filepath.Join(cfgDir, "resources", "prompts", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(promptPath), 0o755); err != nil {
		t.Fatalf("mkdir prompt dir: %v", err)
	}
	if err := os.WriteFile(promptPath, []byte("ANCHOR-BOOT-SYSTEM\n"), 0o644); err != nil {
		t.Fatalf("write prompt: %v", err)
	}
	skillPath := filepath.Join(cfgDir, "skills", "boot-skill", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	skillBody := "---\nname: boot-skill\ndescription: \"config anchored boot skill\"\n---\n\n# Boot Skill\n"
	if err := os.WriteFile(skillPath, []byte(skillBody), 0o644); err != nil {
		t.Fatalf("write skill: %v", err)
	}
	extraDir := filepath.Join(cfgDir, "extra_ro")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatalf("mkdir extra_ro: %v", err)
	}
	outsideFile := filepath.Join(extraDir, "note.txt")
	if err := os.WriteFile(outsideFile, []byte("REL-READ-ROOT-OK\n"), 0o644); err != nil {
		t.Fatalf("write note.txt: %v", err)
	}
	readArgsBytes, _ := json.Marshal(map[string]any{"file_name": outsideFile})
	readArgs := string(readArgsBytes)

	mcpServer := atomicStartMCPServer(t)

	var (
		mu                sync.Mutex
		mainSamplingOK    bool
		dynPromptOnly     bool
		dynRan            bool
		skillOut          string
		readOut           string
		mcpOut            string
		helperReadHits    int
		helperSubReadHits int
		helperSubNotice   atomic.Bool
		dynNoticeDone     atomic.Bool
		slowSubEntered    = make(chan struct{})
		slowSubRelease    = make(chan struct{})
		slowSubOnce       sync.Once
		slowRelOnce       sync.Once
	)
	defer slowRelOnce.Do(func() { close(slowSubRelease) })

	provider := newAtomicProvider(t, func(req atomicWireRequest) string {
		latestUser := atomicLatestUserBlock(req)
		if strings.Contains(latestUser, "dyn-sub-done") {
			dynNoticeDone.Store(true)
		}
		if strings.Contains(latestUser, "helper-sub-unshadowed") {
			helperSubNotice.Store(true)
		}
		if strings.Contains(latestUser, "slow-sub-probe") {
			slowSubOnce.Do(func() { close(slowSubEntered) })
			<-slowSubRelease
			return atomicReply("slow-sub-finished")
		}
		if strings.Contains(latestUser, "trigger-slow-sub") {
			if _, ok := atomicFindToolResult(req, "call-slow-sub"); ok {
				return atomicReply("slow-sub-admitted")
			}
			return atomicMultiToolReply([][3]string{
				{"call-slow-sub", "call_subagent", `{"name":"slow_worker","description":"slow worker","prompt":"SLOW-SUB-PROMPT","input":"slow-sub-probe"}`},
			})
		}
		if strings.Contains(latestUser, "dyn probe") {
			hasSub := atomicHasMessage(req, "system", "ONLY-SUB-PROMPT")
			hasParent := atomicHasMessage(req, "system", "ANCHOR-BOOT-SYSTEM")
			mu.Lock()
			dynRan = true
			dynPromptOnly = hasSub && !hasParent
			mu.Unlock()
			return atomicReply("dyn-sub-done")
		}
		if res, ok := atomicFindToolResult(req, "call-read-reentry"); ok {
			mu.Lock()
			firstCapture := readOut == ""
			if firstCapture {
				readOut = res
			}
			mu.Unlock()
			if firstCapture {
				return atomicReply("reentry-done")
			}
		}
		if strings.Contains(latestUser, "read-held-reentry") {
			return atomicMultiToolReply([][3]string{{"call-read-reentry", "read_file", readArgs}})
		}
		if strings.Contains(latestUser, "call-mcp-after-sub") {
			if res, ok := atomicFindToolResult(req, "call-mcp-2"); ok {
				mu.Lock()
				mcpOut = res
				mu.Unlock()
				return atomicReply("mcp-ok-after-sub")
			}
			return atomicMultiToolReply([][3]string{
				{"call-mcp-2", "mcp_call", `{"server":"shared_mcp","tool":"probe_echo","args":{"text":"ping"}}`},
			})
		}
		if strings.Contains(latestUser, "main-burst") {
			if _, ok := atomicFindToolResult(req, "m-b1"); ok {
				return atomicReply("main-burst-done")
			}
			return atomicMultiToolReply([][3]string{
				{"m-b1", "skill_search", `{"query":"a"}`},
				{"m-b2", "skill_search", `{"query":"b"}`},
				{"m-b3", "skill_search", `{"query":"c"}`},
			})
		}
		if strings.Contains(latestUser, "helper-burst") {
			if res, ok := atomicFindToolResult(req, "h-b1"); ok {
				hits := 0
				for _, id := range []string{"h-b1", "h-b2", "h-b3"} {
					if r, found := atomicFindToolResult(req, id); found && strings.Contains(r, "REL-READ-ROOT-OK") {
						hits++
					}
				}
				mu.Lock()
				helperReadHits = hits
				mu.Unlock()
				_ = res
				return atomicReply("helper-burst-done")
			}
			return atomicMultiToolReply([][3]string{
				{"h-b1", "read_file", readArgs},
				{"h-b2", "read_file", readArgs},
				{"h-b3", "read_file", readArgs},
			})
		}
		if strings.Contains(latestUser, "helper-no-shadow") {
			if _, ok := atomicFindToolResult(req, "hs-1"); ok {
				hits := 0
				for _, id := range []string{"hs-1", "hs-2", "hs-3"} {
					if r, found := atomicFindToolResult(req, id); found && strings.Contains(r, "REL-READ-ROOT-OK") {
						hits++
					}
				}
				mu.Lock()
				helperSubReadHits = hits
				mu.Unlock()
				return atomicReply("helper-sub-unshadowed")
			}
			return atomicMultiToolReply([][3]string{
				{"hs-1", "read_file", readArgs},
				{"hs-2", "read_file", readArgs},
				{"hs-3", "read_file", readArgs},
			})
		}
		if strings.Contains(latestUser, "call-helper-via-subagent") {
			if _, ok := atomicFindToolResult(req, "call-sub-helper"); ok {
				return atomicReply("helper-sub-admitted")
			}
			return atomicMultiToolReply([][3]string{
				{"call-sub-helper", "call_subagent", `{"name":"helper","description":"declared helper","prompt":"HELPER-NO-SHADOW","tools":["read_file"],"input":"helper-no-shadow"}`},
			})
		}
		if strings.Contains(latestUser, "dirty-hold-only") {
			if _, ok := atomicFindToolResult(req, "dirty-r1"); ok {
				return atomicReply("dirty-turn-done")
			}
			return atomicMultiToolReply([][3]string{{"dirty-r1", "read_file", readArgs}})
		}
		if strings.Contains(latestUser, "main-sampling-and-tools") {
			gotMax := req.MaxTokens
			if gotMax == nil {
				gotMax = req.MaxCompletionTokens
			}
			if req.Temperature != nil && *req.Temperature == 0.2 &&
				req.ThinkingEnabled != nil && !*req.ThinkingEnabled &&
				req.ReasoningEffort != nil && *req.ReasoningEffort == "low" &&
				gotMax != nil && *gotMax == 321 {
				mu.Lock()
				mainSamplingOK = true
				mu.Unlock()
			}
			if _, ok := atomicFindToolResult(req, "call-read-held"); !ok {
				return atomicMultiToolReply([][3]string{{"call-read-held", "read_file", readArgs}})
			}
			if res, ok := atomicFindToolResult(req, "call-skill"); ok {
				mu.Lock()
				skillOut = res
				mu.Unlock()
			} else {
				return atomicMultiToolReply([][3]string{{"call-skill", "skill_search", `{"query":"boot"}`}})
			}
			if _, ok := atomicFindToolResult(req, "call-dyn-mcp"); !ok {
				return atomicMultiToolReply([][3]string{
					{"call-dyn-mcp", "call_subagent", `{"name":"dyn_mcp","description":"borrows mcp","prompt":"ONLY-SUB-PROMPT","mcp":["shared_mcp"],"input":"dyn probe"}`},
				})
			}
			return atomicReply("phase-one-done")
		}
		if strings.Contains(latestUser, "dyn-sub-done") {
			return atomicReply("notice-acked")
		}
		if strings.Contains(latestUser, "helper-sub-unshadowed") {
			return atomicReply("helper-sub-acked")
		}
		return atomicReply("default-ok")
	})

	cfgPath := filepath.Join(cfgDir, "tagent.yaml")
	doc := fmt.Sprintf(`entry: main
provider: local
model: model-main
prompt_dir: resources/prompts
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
mcp_servers:
  shared_mcp:
    transport: streamable-http
    url: %q
plugins:
  - approval
  - telemetry
  - rl
agents:
  main:
    system_prompt:
      files: [AGENTS.md]
    skill_dirs: [skills]
    context_window: 4000
    temperature: 0.2
    thinking_enabled: false
    reasoning_effort: low
    max_tokens: 321
    max_calls_per_response: 2
    memory:
      type: journal
      path: data
    file:
      base_dir: .
    tools:
      - read_file
      - skill_search
      - call_subagent
      - mcp_call
      - { kind: agent, agent: helper }
      - { kind: agent, agent: dyn_mcp }
    plugins:
      - name: governance
        with:
          risk_rules:
            - tool: read_file
              level: critical
              action: hold
              rule: rule.read.hold
              reason: approve read
  helper:
    max_calls_per_response: 0
    memory:
      type: journal
      path: data
    file:
      base_dir: .
    tools:
      - read_file
    plugins:
      - -approval
  dyn_mcp:
    memory:
      type: journal
      path: data
    tools:
      - mcp_call
    plugins:
      - -approval
`, provider.server.URL+"/v1", mcpServer.URL)
	if err := os.WriteFile(cfgPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}

	origCwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(otherCwd); err != nil {
		t.Fatalf("chdir otherCwd: %v", err)
	}
	defer func() { _ = os.Chdir(origCwd) }()

	host, err := assembly.Boot(cfgPath, assembly.WithSender(&atomicProbeSender{}))
	if err != nil {
		t.Fatalf("Boot from unrelated CWD failed: %v", err)
	}
	closedMainHost := false
	defer func() {
		if !closedMainHost {
			_ = host.Close(ctx)
		}
	}()

	hostMgr, hasHostMgr := atomicHostApprovals(host)
	if !hasHostMgr || hostMgr == nil {
		t.Fatalf("Host.Approvals() missing or nil (implemented=%v)", hasHostMgr)
	}
	runMgr, hasRunMgr := atomicRunApprovals(host.Run())
	if !hasRunMgr || runMgr == nil {
		t.Fatalf("Run.Approvals() missing or nil (implemented=%v)", hasRunMgr)
	}
	if hostMgr != runMgr {
		t.Errorf("Host.Approvals() and Run.Approvals() returned distinct managers")
	}
	if diagMethod, ok := reflect.TypeOf(host.Run()).MethodByName("Diagnostics"); !ok || diagMethod.Type.NumIn() != 3 {
		t.Errorf("Run.Diagnostics signature has NumIn=%d (exists=%v), want 3 (receiver, ctx, filter)", diagMethod.Type.NumIn(), ok)
	}

	if _, statErr := os.Stat(filepath.Join(otherCwd, "data")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("relative memory.path leaked into unrelated CWD %s", otherCwd)
	}

	mainAddr := event.Address{AgentID: "main", SessionID: "session-main"}
	phase1Done := make(chan error, 1)
	go func() {
		_, invokeErr := host.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-main-1",
			Address:      mainAddr,
			Input:        []model.Message{{Role: model.RoleUser, Content: "main-sampling-and-tools"}},
		})
		phase1Done <- invokeErr
	}()
	readHold := atomicWaitPending(t, hostMgr, func(req *approval.ApprovalRequest) bool {
		return req.Address == mainAddr && req.ToolName == "read_file"
	}, "main read_file hold")
	if _, err := hostMgr.Decide(readHold.ID, approval.ApprovalApproved, "operator"); err != nil {
		t.Fatalf("Decide approve read_file: %v", err)
	}
	if err := <-phase1Done; err != nil {
		t.Fatalf("Invoke main phase 1 failed: %v", err)
	}
	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-main-reentry",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "read-held-reentry"}},
	}); err != nil {
		t.Fatalf("Invoke read_file reentry failed: %v", err)
	}

	waitSub := time.Now().Add(5 * time.Second)
	for !dynNoticeDone.Load() && time.Now().Before(waitSub) {
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-main-2",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "call-mcp-after-sub"}},
	}); err != nil {
		t.Fatalf("Invoke mcp after subagent failed: %v", err)
	}

	mu.Lock()
	gotSampling := mainSamplingOK
	gotDynRan := dynRan
	gotDynPromptOnly := dynPromptOnly
	gotRead := readOut
	gotSkill := skillOut
	gotMCP := mcpOut
	mu.Unlock()
	if !gotSampling {
		t.Errorf("main model request missing one of temperature=0.2, thinking_enabled=false, reasoning_effort=low, max_tokens=321")
	}
	if !strings.Contains(gotRead, "REL-READ-ROOT-OK") {
		t.Errorf("read_file across absolute path outside base_dir = %q, want REL-READ-ROOT-OK", gotRead)
	}
	if !strings.Contains(gotSkill, "boot-skill") {
		t.Errorf("skill_search result = %q, want boot-skill", gotSkill)
	}
	if !gotDynRan || !gotDynPromptOnly {
		t.Errorf("dynamic subagent flags = (ran=%v, promptOnly=%v), want both true", gotDynRan, gotDynPromptOnly)
	}
	if !strings.Contains(gotMCP, "probe-ok") {
		t.Errorf("main mcp_call after subagent borrowed shared_mcp = %q, want probe-ok", gotMCP)
	}

	burstDone := make(chan error, 1)
	go func() {
		_, invokeErr := host.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-main-burst",
			Address:      mainAddr,
			Input:        []model.Message{{Role: model.RoleUser, Content: "main-burst"}},
		})
		burstDone <- invokeErr
	}()
	mainBatch := atomicWaitPending(t, hostMgr, func(req *approval.ApprovalRequest) bool {
		return req.Address == mainAddr && req.ToolName != "read_file"
	}, "main batch fuse")
	if _, err := hostMgr.Decide(mainBatch.ID, approval.ApprovalDenied, "operator"); err != nil {
		t.Fatalf("Decide deny main batch: %v", err)
	}
	if err := <-burstDone; err != nil {
		t.Fatalf("Invoke main burst failed: %v", err)
	}

	helperAddr := event.Address{AgentID: "helper", SessionID: "session-helper"}
	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-helper-burst",
		Address:      helperAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "helper-burst"}},
	}); err != nil {
		t.Fatalf("Invoke helper burst failed: %v", err)
	}
	mu.Lock()
	gotHelperHits := helperReadHits
	mu.Unlock()
	if gotHelperHits != 3 {
		t.Errorf("helper unrestricted burst read_file successes = %d, want 3", gotHelperHits)
	}

	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-main-sub-helper",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "call-helper-via-subagent"}},
	}); err != nil {
		t.Fatalf("Invoke call-helper-via-subagent failed: %v", err)
	}
	waitHelperSub := time.Now().Add(5 * time.Second)
	for !helperSubNotice.Load() && time.Now().Before(waitHelperSub) {
		mu.Lock()
		done := helperSubReadHits == 3
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotHelperSubHits := helperSubReadHits
	mu.Unlock()
	if gotHelperSubHits != 3 {
		t.Errorf("call_subagent to declared helper was shadowed by parent flow: read_file successes = %d, want 3", gotHelperSubHits)
	}

	dirtyAddr := event.Address{AgentID: "main", SessionID: "session-dirty"}
	dirtyDone := make(chan error, 1)
	go func() {
		_, invokeErr := host.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-dirty-1",
			Address:      dirtyAddr,
			Input:        []model.Message{{Role: model.RoleUser, Content: "dirty-hold-only"}},
		})
		dirtyDone <- invokeErr
	}()
	dirtyHold := atomicWaitPending(t, hostMgr, func(req *approval.ApprovalRequest) bool {
		return req.Address == dirtyAddr && req.ToolName == "read_file"
	}, "dirty session hold")
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close host #1 failed: %v", err)
	}
	closedMainHost = true
	<-dirtyDone

	host2, err := assembly.Boot(cfgPath, assembly.WithSender(&atomicProbeSender{}))
	if err != nil {
		t.Fatalf("Boot host #2 failed: %v", err)
	}
	mgr2, ok2 := atomicHostApprovals(host2)
	if !ok2 || mgr2 == nil {
		_ = host2.Close(ctx)
		t.Fatalf("host #2 Host.Approvals() missing or nil")
	}
	if _, err := mgr2.Decide(dirtyHold.ID, approval.ApprovalDenied, "operator-2"); err != nil {
		_ = host2.Close(ctx)
		t.Fatalf("host #2 Decide without Invoke failed: %v", err)
	}
	if err := host2.Close(ctx); err != nil {
		t.Fatalf("Close host #2 failed: %v", err)
	}

	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{
		Type: ledger.StorageJournal,
		Root: filepath.Join(cfgDir, "data"),
	})
	if err != nil {
		t.Fatalf("open read-only tier after host #2 close: %v", err)
	}
	recs, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: durable.Session(dirtyAddr), HeadersOnly: true})
	snap, hasSnap, snapErr := tier.Store.LoadCheckpoint(ctx, durable.Session(dirtyAddr))
	_ = tier.Close()
	if err != nil {
		t.Fatalf("scan dirty session headers: %v", err)
	}
	if snapErr != nil {
		t.Fatalf("load dirty session checkpoint: %v", snapErr)
	}
	if len(recs) == 0 || !hasSnap || len(snap.Payload) == 0 || snap.CutSeq < recs[len(recs)-1].Header.Seq {
		t.Errorf("dirty session checkpoint after Decide-only Close = (has=%v cut=%d recs=%d), want checkpoint covering tail seq", hasSnap, snap.CutSeq, len(recs))
	}

	host3, err := assembly.Boot(cfgPath, assembly.WithSender(&atomicProbeSender{}))
	if err != nil {
		t.Fatalf("Boot host #3 failed: %v", err)
	}
	defer func() { _ = host3.Close(ctx) }()
	if mgr3, ok3 := atomicHostApprovals(host3); ok3 && mgr3 != nil && len(mgr3.Pending()) != 0 {
		t.Errorf("host #3 restored stale pending approvals: %+v", mgr3.Pending())
	}

	slowDir := t.TempDir()
	slowCfg := filepath.Join(slowDir, "tagent.yaml")
	slowDoc := fmt.Sprintf(`entry: main
provider: local
model: model-slow
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  main:
    memory:
      type: journal
      path: data
    tools:
      - call_subagent
      - { kind: agent, agent: slow_worker }
  slow_worker:
    memory:
      type: journal
      path: data
`, provider.server.URL+"/v1")
	if err := os.WriteFile(slowCfg, []byte(slowDoc), 0o644); err != nil {
		t.Fatalf("write slow tagent.yaml: %v", err)
	}
	slowHost, err := assembly.Boot(slowCfg, assembly.WithSender(&atomicProbeSender{}))
	if err != nil {
		t.Fatalf("Boot slow host failed: %v", err)
	}
	slowInvokeDone := make(chan struct{})
	go func() {
		defer close(slowInvokeDone)
		_, _ = slowHost.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-slow-trigger",
			Address:      event.Address{AgentID: "main", SessionID: "session-slow"},
			Input:        []model.Message{{Role: model.RoleUser, Content: "trigger-slow-sub"}},
		})
	}()
	select {
	case <-slowSubEntered:
	case <-time.After(5 * time.Second):
		slowRelOnce.Do(func() { close(slowSubRelease) })
		_ = slowHost.Close(ctx)
		<-slowInvokeDone
		t.Fatalf("slow subagent never entered provider")
	}
	report, _ := slowHost.Quiesce(ctx, agent.CloseRequest{Timeout: time.Now().Add(80 * time.Millisecond)})
	slowRelOnce.Do(func() { close(slowSubRelease) })
	<-slowInvokeDone
	if report.Drained || report.Outcome != agent.CloseCut || len(report.Unsettled) == 0 {
		t.Errorf("Quiesce with stuck subagent = %+v, want Drained=false Outcome=CloseCut Unsettled>0", report)
	}

	{
		colDir := t.TempDir()
		var (
			colMu         sync.Mutex
			sawReflection bool
			reflectionRaw string
		)
		colProvider := newAtomicProvider(t, func(req atomicWireRequest) string {
			raw, _ := json.Marshal(req)
			text := string(raw)
			if strings.Contains(text, "事件驱动的反思") || strings.Contains(text, "observed material") {
				colMu.Lock()
				if !sawReflection {
					sawReflection = true
					reflectionRaw = text
				}
				colMu.Unlock()
				return atomicReply("reflection-ok")
			}
			return atomicReply("turn-ok")
		})
		colCfg := filepath.Join(colDir, "tagent.yaml")
		colDoc := fmt.Sprintf(`entry: main
provider: local
model: model-col
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  main:
    memory:
      type: journal
      path: data
    plugins:
      - name: meditation
        with:
          interval: 15ms
          min_gap: 0s
          prompt_file: builtin:meditation.md
  secret-112:
    memory:
      type: journal
      path: data
`, colProvider.server.URL+"/v1")
		if err := os.WriteFile(colCfg, []byte(colDoc), 0o644); err != nil {
			t.Fatalf("write collision tagent.yaml: %v", err)
		}
		colHost, err := assembly.Boot(colCfg, assembly.WithSender(&atomicProbeSender{}))
		if err != nil {
			t.Fatalf("Boot collision host failed: %v", err)
		}
		defer func() { _ = colHost.Close(ctx) }()
		if _, err := colHost.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-secret-112",
			Address:      event.Address{AgentID: "secret-112", SessionID: "session-secret"},
			Input:        []model.Message{{Role: model.RoleUser, Content: "COLLISION-SECRET-PAYLOAD-520"}},
		}); err != nil {
			t.Fatalf("Invoke secret-112 failed: %v", err)
		}
		if _, err := colHost.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-main-visible",
			Address:      event.Address{AgentID: "main", SessionID: "session-main-col"},
			Input:        []model.Message{{Role: model.RoleUser, Content: "MAIN-VISIBLE-MARKER"}},
		}); err != nil {
			t.Fatalf("Invoke main visible failed: %v", err)
		}
		waitRefl := time.Now().Add(5 * time.Second)
		for time.Now().Before(waitRefl) {
			colMu.Lock()
			done := sawReflection
			colMu.Unlock()
			if done {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		colMu.Lock()
		gotSaw := sawReflection
		gotRaw := reflectionRaw
		colMu.Unlock()
		if !gotSaw {
			t.Fatalf("meditation reflection request never reached provider")
		}
		if !strings.Contains(gotRaw, "MAIN-VISIBLE-MARKER") {
			t.Errorf("meditation reflection missing authorized main marker: %s", gotRaw)
		}
		if strings.Contains(gotRaw, "COLLISION-SECRET-PAYLOAD-520") {
			t.Errorf("meditation reflection leaked 10-bit colliding secret-112 fact: %s", gotRaw)
		}
	}

	{
		descDir := t.TempDir()
		descPath := filepath.Join(descDir, "resources", "prompts", "helper_desc.md")
		if err := os.MkdirAll(filepath.Dir(descPath), 0o755); err != nil {
			t.Fatalf("mkdir prompt dir: %v", err)
		}
		if err := os.WriteFile(descPath, []byte("HELPER-DESC-FROM-PROMPT-DIR\n"), 0o644); err != nil {
			t.Fatalf("write helper_desc.md: %v", err)
		}
		var (
			descMu  sync.Mutex
			gotDesc string
		)
		descProvider := newAtomicProvider(t, func(req atomicWireRequest) string {
			for _, tool := range req.Tools {
				if tool.Function.Name == "helper" {
					descMu.Lock()
					gotDesc = tool.Function.Description
					descMu.Unlock()
				}
			}
			return atomicReply("desc-ok")
		})
		descCfg := filepath.Join(descDir, "tagent.yaml")
		descDoc := fmt.Sprintf(`entry: main
provider: local
model: model-desc
prompt_dir: resources/prompts
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  main:
    memory:
      type: journal
      path: data
    tools:
      - { kind: agent, agent: helper, description_file: helper_desc.md }
  helper:
    memory:
      type: journal
      path: data
`, descProvider.server.URL+"/v1")
		if err := os.WriteFile(descCfg, []byte(descDoc), 0o644); err != nil {
			t.Fatalf("write desc tagent.yaml: %v", err)
		}
		descHost, err := assembly.Boot(descCfg, assembly.WithSender(&atomicProbeSender{}))
		if err != nil {
			t.Fatalf("Boot desc host failed: %v", err)
		}
		defer func() { _ = descHost.Close(ctx) }()
		if _, err := descHost.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-desc-check",
			Address:      event.Address{AgentID: "main", SessionID: "session-desc"},
			Input:        []model.Message{{Role: model.RoleUser, Content: "inspect tools"}},
		}); err != nil {
			t.Fatalf("Invoke desc host failed: %v", err)
		}
		descMu.Lock()
		finalDesc := gotDesc
		descMu.Unlock()
		if !strings.Contains(finalDesc, "HELPER-DESC-FROM-PROMPT-DIR") {
			t.Errorf("helper tool description = %q, want HELPER-DESC-FROM-PROMPT-DIR", finalDesc)
		}
	}

	{
		noAppDir := t.TempDir()
		noAppFile := filepath.Join(noAppDir, "note.txt")
		if err := os.WriteFile(noAppFile, []byte("SECRET-NO-APPROVAL\n"), 0o644); err != nil {
			t.Fatalf("write note.txt: %v", err)
		}
		noAppSkill := filepath.Join(noAppDir, "skills", "na-skill", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(noAppSkill), 0o755); err != nil {
			t.Fatalf("mkdir no-approval skill dir: %v", err)
		}
		if err := os.WriteFile(noAppSkill, []byte("---\nname: na-skill\ndescription: \"probe\"\n---\n"), 0o644); err != nil {
			t.Fatalf("write no-approval SKILL.md: %v", err)
		}
		noAppReadArgs, _ := json.Marshal(map[string]any{"file_name": noAppFile})
		var (
			noAppMu      sync.Mutex
			holdResult   string
			batchResult1 string
			batchResult2 string
		)
		noAppProvider := newAtomicProvider(t, func(req atomicWireRequest) string {
			latestUser := atomicLatestUserBlock(req)
			if strings.Contains(latestUser, "no-approval-batch") {
				if r1, ok := atomicFindToolResult(req, "na-b1"); ok {
					r2, _ := atomicFindToolResult(req, "na-b2")
					noAppMu.Lock()
					batchResult1 = r1
					batchResult2 = r2
					noAppMu.Unlock()
					return atomicReply("batch-denied-seen")
				}
				return atomicMultiToolReply([][3]string{
					{"na-b1", "skill_search", `{"query":"a"}`},
					{"na-b2", "skill_search", `{"query":"b"}`},
				})
			}
			if strings.Contains(latestUser, "no-approval-hold") {
				if res, ok := atomicFindToolResult(req, "na-read-1"); ok {
					noAppMu.Lock()
					holdResult = res
					noAppMu.Unlock()
					return atomicReply("hold-denied-seen")
				}
				return atomicMultiToolReply([][3]string{{"na-read-1", "read_file", string(noAppReadArgs)}})
			}
			return atomicReply("no-approval-ok")
		})
		noAppCfg := filepath.Join(noAppDir, "tagent.yaml")
		noAppDoc := fmt.Sprintf(`entry: main
provider: local
model: model-noapp
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
plugins:
  - approval
agents:
  main:
    max_calls_per_response: 2
    memory:
      type: journal
      path: data
  no_approval:
    max_calls_per_response: 1
    skill_dirs: [skills]
    memory:
      type: journal
      path: data
    file:
      base_dir: .
    tools:
      - read_file
      - skill_search
    plugins:
      - -approval
      - name: governance
        with:
          risk_rules:
            - tool: read_file
              level: critical
              action: hold
              rule: rule.noapp.hold
              reason: deny without approval
`, noAppProvider.server.URL+"/v1")
		if err := os.WriteFile(noAppCfg, []byte(noAppDoc), 0o644); err != nil {
			t.Fatalf("write no-approval tagent.yaml: %v", err)
		}
		noAppHost, err := assembly.Boot(noAppCfg, assembly.WithSender(&atomicProbeSender{}))
		if err != nil {
			t.Fatalf("Boot no-approval host failed: %v", err)
		}
		defer func() { _ = noAppHost.Close(ctx) }()
		mgr := noAppHost.Approvals()
		if mgr == nil {
			t.Fatalf("no-approval host Approvals() = nil, want shared manager for main")
		}
		noAppAddr := event.Address{AgentID: "no_approval", SessionID: "session-noapp"}
		if _, err := noAppHost.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-noapp-hold",
			Address:      noAppAddr,
			Input:        []model.Message{{Role: model.RoleUser, Content: "no-approval-hold"}},
		}); err != nil {
			t.Fatalf("Invoke no_approval hold failed: %v", err)
		}
		if _, err := noAppHost.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-noapp-batch",
			Address:      noAppAddr,
			Input:        []model.Message{{Role: model.RoleUser, Content: "no-approval-batch"}},
		}); err != nil {
			t.Fatalf("Invoke no_approval batch failed: %v", err)
		}
		noAppMu.Lock()
		gotHold := holdResult
		gotB1 := batchResult1
		gotB2 := batchResult2
		noAppMu.Unlock()
		if gotHold == "" || strings.Contains(gotHold, "SECRET-NO-APPROVAL") {
			t.Errorf("no_approval hold read_file result = %q, want fail-closed denial without file content", gotHold)
		}
		if !strings.Contains(gotB1, "could not be registered for approval") || !strings.Contains(gotB1, "not dispatched") || !strings.Contains(gotB2, "could not be registered for approval") || !strings.Contains(gotB2, "not dispatched") {
			t.Errorf("no_approval batch results = (%q, %q), want fail-closed batch approval denial", gotB1, gotB2)
		}
		for _, pending := range mgr.Pending() {
			if pending.Address.AgentID == "no_approval" {
				t.Errorf("no_approval unexpectedly created pending approval: %+v", pending)
			}
		}
	}
}

// TestAtomicBootRefusesMissingPromptInvalidCloseAndRemovedReadRoot verifies fail-closed boot refusal and invalid CloseRequest handling.
func TestAtomicBootRefusesMissingPromptInvalidCloseAndRemovedReadRoot(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	provider := newAtomicProvider(t, func(atomicWireRequest) string {
		return atomicReply("alive-ok")
	})

	missingDir := t.TempDir()
	missingCfg := filepath.Join(missingDir, "tagent.yaml")
	missingDoc := fmt.Sprintf(`entry: main
provider: local
model: model-miss
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  main:
    system_prompt:
      files: [missing_prompt.md]
    memory:
      type: journal
      path: data
`, provider.server.URL+"/v1")
	if err := os.WriteFile(missingCfg, []byte(missingDoc), 0o644); err != nil {
		t.Fatalf("write missing prompt config: %v", err)
	}
	if _, err := assembly.Boot(missingCfg, assembly.WithSender(&atomicProbeSender{})); !errors.Is(err, assembly.ErrPromptFileUnreadable) || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Boot with missing prompt error = %v, want ErrPromptFileUnreadable wrapping os.ErrNotExist", err)
	}
	if _, statErr := os.Stat(filepath.Join(missingDir, "data")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("Boot created storage dir %s despite missing prompt refusal", filepath.Join(missingDir, "data"))
	}

	for _, tc := range []struct {
		name string
		key  string
	}{
		{name: "read_root", key: "read_root: ."},
		{name: "max_tool_iterations", key: "max_tool_iterations: 4"},
	} {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "tagent.yaml")
		doc := fmt.Sprintf(`entry: main
provider: local
model: model-bad
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  main:
    %s
    memory:
      type: journal
      path: data
`, provider.server.URL+"/v1", tc.key)
		if err := os.WriteFile(cfg, []byte(doc), 0o644); err != nil {
			t.Fatalf("write %s config: %v", tc.name, err)
		}
		if _, err := assembly.Boot(cfg, assembly.WithSender(&atomicProbeSender{})); !errors.Is(err, config.ErrUnknownConfigKey) {
			t.Errorf("Boot with removed key %s error = %v, want config.ErrUnknownConfigKey", tc.name, err)
		}
	}

	missingDescDir := t.TempDir()
	missingDescCfg := filepath.Join(missingDescDir, "tagent.yaml")
	missingDescDoc := fmt.Sprintf(`entry: main
provider: local
model: model-miss-desc
prompt_dir: resources/prompts
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  main:
    tools:
      - { kind: agent, agent: helper, description_file: missing_desc.md }
    memory:
      type: journal
      path: data
  helper:
    memory:
      type: journal
      path: data
`, provider.server.URL+"/v1")
	if err := os.WriteFile(missingDescCfg, []byte(missingDescDoc), 0o644); err != nil {
		t.Fatalf("write missing description_file config: %v", err)
	}
	if _, err := assembly.Boot(missingDescCfg, assembly.WithSender(&atomicProbeSender{})); !errors.Is(err, assembly.ErrPromptFileUnreadable) || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Boot with missing description_file error = %v, want ErrPromptFileUnreadable wrapping os.ErrNotExist", err)
	}
	if _, statErr := os.Stat(filepath.Join(missingDescDir, "data")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("Boot created storage dir %s despite missing description_file refusal", filepath.Join(missingDescDir, "data"))
	}

	missingFinalDir := t.TempDir()
	missingFinalCfg := filepath.Join(missingFinalDir, "tagent.yaml")
	missingFinalDoc := fmt.Sprintf(`entry: main
provider: local
model: model-miss-final
prompt_dir: resources/prompts
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  main:
    final_round:
      max_rounds: 1
      prompt_file: missing_final.md
    memory:
      type: journal
      path: data
`, provider.server.URL+"/v1")
	if err := os.WriteFile(missingFinalCfg, []byte(missingFinalDoc), 0o644); err != nil {
		t.Fatalf("write missing final_round.prompt_file config: %v", err)
	}
	if _, err := assembly.Boot(missingFinalCfg, assembly.WithSender(&atomicProbeSender{})); !errors.Is(err, assembly.ErrPromptFileUnreadable) || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Boot with missing final_round.prompt_file error = %v, want ErrPromptFileUnreadable wrapping os.ErrNotExist", err)
	}
	if _, statErr := os.Stat(filepath.Join(missingFinalDir, "data")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("Boot created storage dir %s despite missing final_round.prompt_file refusal", filepath.Join(missingFinalDir, "data"))
	}

	builtinFinalDir := t.TempDir()
	finalNote := filepath.Join(builtinFinalDir, "note.txt")
	if err := os.WriteFile(finalNote, []byte("FINAL-NOTE\n"), 0o644); err != nil {
		t.Fatalf("write final note: %v", err)
	}
	finalReadArgs, _ := json.Marshal(map[string]any{"file_name": finalNote})
	var (
		finalMu      sync.Mutex
		sawFinalBody bool
	)
	finalProvider := newAtomicProvider(t, func(req atomicWireRequest) string {
		if atomicHasMessage(req, "", "this is your final round") {
			finalMu.Lock()
			sawFinalBody = true
			finalMu.Unlock()
			return atomicReply("final-round-done")
		}
		if atomicHasMessage(req, "user", "trigger-final") {
			return atomicMultiToolReply([][3]string{{"fr-1", "read_file", string(finalReadArgs)}})
		}
		return atomicReply("alive-ok")
	})
	builtinFinalCfg := filepath.Join(builtinFinalDir, "tagent.yaml")
	builtinFinalDoc := fmt.Sprintf(`entry: main
provider: local
model: model-final
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  main:
    file:
      base_dir: .
    tools:
      - read_file
    final_round:
      max_rounds: 1
      prompt_file: builtin:final_round
    memory:
      type: journal
      path: data
`, finalProvider.server.URL+"/v1")
	if err := os.WriteFile(builtinFinalCfg, []byte(builtinFinalDoc), 0o644); err != nil {
		t.Fatalf("write builtin final_round config: %v", err)
	}
	finalHost, err := assembly.Boot(builtinFinalCfg, assembly.WithSender(&atomicProbeSender{}))
	if err != nil {
		t.Fatalf("Boot with builtin:final_round failed: %v", err)
	}
	if _, err := finalHost.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-final-round",
		Address:      event.Address{AgentID: "main", SessionID: "session-final"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "trigger-final"}},
	}); err != nil {
		t.Fatalf("Invoke final_round host failed: %v", err)
	}
	_ = finalHost.Close(ctx)
	finalMu.Lock()
	gotFinal := sawFinalBody
	finalMu.Unlock()
	if !gotFinal {
		t.Errorf("builtin:final_round prompt body never reached provider closing round")
	}

	validDir := t.TempDir()
	validCfg := filepath.Join(validDir, "tagent.yaml")
	validDoc := fmt.Sprintf(`entry: main
provider: local
model: model-ok
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  main:
    memory:
      type: journal
      path: data
`, provider.server.URL+"/v1")
	if err := os.WriteFile(validCfg, []byte(validDoc), 0o644); err != nil {
		t.Fatalf("write valid config: %v", err)
	}
	host, err := assembly.Boot(validCfg, assembly.WithSender(&atomicProbeSender{}))
	if err != nil {
		t.Fatalf("Boot valid host failed: %v", err)
	}
	if _, err := host.Quiesce(ctx, agent.CloseRequest{}); !errors.Is(err, agent.ErrCloseTimeoutMissing) {
		t.Errorf("Quiesce with empty CloseRequest error = %v, want ErrCloseTimeoutMissing", err)
	}
	if _, err := host.Run().Close(ctx, agent.CloseRequest{}); !errors.Is(err, agent.ErrCloseTimeoutMissing) {
		t.Errorf("Run.Close with empty CloseRequest error = %v, want ErrCloseTimeoutMissing", err)
	}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-after-bad-close",
		Address:      event.Address{AgentID: "main", SessionID: "session-alive"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "still alive"}},
	})
	if err != nil || turn.Terminal != model.KindCompleted {
		t.Errorf("Invoke after invalid CloseRequest = (%+v, %v), want completed turn", turn, err)
	}
	report, err := host.Quiesce(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	if err != nil || !report.Drained {
		t.Errorf("valid Quiesce after invalid requests = (%+v, %v), want drained", report, err)
	}
}
