package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SpellingDragon/tagent/api/config"
	"gopkg.in/yaml.v3"
)

type stubRelay struct {
	resets int
}

func (r *stubRelay) Reset() { r.resets++ }

func (r *stubRelay) StatsJSON() ([]byte, error) {
	return []byte(`{"api_calls":2,"prompt_tokens":10,"completion_tokens":5,"requests":[{"first_token_ms":1,"complete_ms":2},{"first_token_ms":1,"complete_ms":2}]}`), nil
}

// TestDeclaredToolsAndBuildHostDocument checks the migrated wechat-bot action declaration projection.
func TestDeclaredToolsAndBuildHostDocument(t *testing.T) {
	wechatConfig := filepath.Join("..", "..", "tagent.yaml")
	got, err := declaredTools(wechatConfig)
	if err != nil {
		t.Fatalf("declaredTools(%s) failed: %v", wechatConfig, err)
	}
	want := []string{
		"read_file",
		"list_file",
		"search_file",
		"search_content",
		"read_multiple_files",
		"save_file",
		"replace_content",
		"exec_run",
		"exec_release",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("declaredTools = %v, want %v", got, want)
	}

	workspace := t.TempDir()
	promptDir := t.TempDir()
	encoded, err := buildHostDocument(bridgeConfig{
		workspace:    workspace,
		wechatConfig: wechatConfig,
		promptDir:    promptDir,
		relayURL:     "http://127.0.0.1:1/v1",
		apiKeyEnv:    "BENCH_TEST_KEY",
		model:        "bench-model",
	})
	if err != nil {
		t.Fatalf("buildHostDocument failed: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(encoded, &doc); err != nil {
		t.Fatalf("decode host document: %v", err)
	}
	if doc["entry"] != "action" || doc["provider"] != "bench" || doc["model"] != "bench-model" {
		t.Fatalf("unexpected host header: %+v", doc)
	}
	agents, ok := doc["agents"].(map[string]any)
	if !ok {
		t.Fatalf("host document missing agents: %+v", doc)
	}
	action, ok := agents["action"].(map[string]any)
	if !ok {
		t.Fatalf("host document missing action agent: %+v", agents)
	}
	fileSection, ok := action["file"].(map[string]any)
	if !ok || fileSection["base_dir"] != workspace {
		t.Fatalf("action.file = %+v, want base_dir=%s", action["file"], workspace)
	}
	for _, entry := range action["tools"].([]any) {
		name := toolRefName(entry)
		if name == "mcp_call" || name == "mcp_discover" {
			t.Errorf("host document kept MCP tool %q", name)
		}
	}
	hostPath := filepath.Join(t.TempDir(), "host.yaml")
	if err := os.WriteFile(hostPath, encoded, 0o644); err != nil {
		t.Fatalf("write host document: %v", err)
	}
	if _, err := config.LoadDeclaration(hostPath); err != nil {
		t.Fatalf("config.LoadDeclaration(bench host.yaml) failed: %v", err)
	}
}

// TestBridgeHandleBootsAndConsultsApprover checks scripted action tool calls through Boot and approver.
func TestBridgeHandleBootsAndConsultsApprover(t *testing.T) {
	t.Setenv("BENCH_TEST_API_KEY", "test-key")
	var calls atomic.Int32
	var sawFile atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"id":"bridge-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"tc-b1","type":"function","function":{"name":"read_file","arguments":"{\"file_name\":\"sample.txt\"}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		}
		if strings.Contains(string(body), "bridge-sample-content") {
			sawFile.Store(true)
			fmt.Fprint(w, `{"id":"bridge-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"bridge-ok"},"finish_reason":"stop"}]}`)
			return
		}
		fmt.Fprint(w, `{"id":"bridge-miss","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"missing-sample"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "sample.txt"), []byte("bridge-sample-content"), 0o644); err != nil {
		t.Fatalf("write sample.txt: %v", err)
	}
	promptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(promptDir, "bench_action.md"), []byte(benchPrompt), 0o644); err != nil {
		t.Fatalf("write bench_action.md: %v", err)
	}
	relay := &stubRelay{}
	answer := handle(request{
		Protocol:  protocolVersion,
		TaskID:    "task-1",
		Prompts:   []string{"read sample.txt"},
		Workspace: workspace,
	}, bridgeConfig{
		workspace:    workspace,
		wechatConfig: filepath.Join("..", "..", "tagent.yaml"),
		promptDir:    promptDir,
		relayURL:     server.URL + "/v1",
		apiKeyEnv:    "BENCH_TEST_API_KEY",
		model:        "bench-model",
	}, relay)

	if relay.resets != 1 {
		t.Fatalf("relay.resets = %d, want 1", relay.resets)
	}
	if answer.Status != "ok" || !answer.Delivered || answer.Output != "bridge-ok" || answer.Error != "" {
		t.Fatalf("handle answer = %+v, want delivered bridge-ok", answer)
	}
	if !sawFile.Load() {
		t.Fatal("scripted model did not receive sample.txt content")
	}
	if answer.ApprovalCalls != 1 {
		t.Fatalf("answer.ApprovalCalls = %d, want 1", answer.ApprovalCalls)
	}
}
