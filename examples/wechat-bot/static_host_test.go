package main

import (
	"context"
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
	"unicode/utf8"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	tagentmodel "github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
	"gopkg.in/yaml.v3"
)

// TestWechatStaticHostBootsAndDelivers checks the static host boot, outbound delivery and approval options of the WeChat app.
func TestWechatStaticHostBootsAndDelivers(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_SESSION_ID", "static-test")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"static-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	root := t.TempDir()
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"prompt_dir: " + root + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + server.URL + "/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"plugins:\n" +
		"  - name: approval\n" +
		"    with:\n" +
		"      ttl: 5m\n" +
		"agents:\n" +
		"  user:\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n" +
		"app:\n" +
		"  wechat:\n" +
		"    config_dir: " + filepath.Join(root, "wx") + "\n" +
		"    token_file: token.json\n" +
		"    context_token_dir: " + filepath.Join(root, "ctx") + "\n" +
		"    workspace_dir: " + filepath.Join(root, "ws") + "\n" +
		"    approvers: [boss]\n"
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := loadWechatConfig(configPath)
	if err != nil {
		t.Fatalf("loadWechatConfig failed: %v", err)
	}
	if len(cfg.App.Wechat.Approvers) != 1 {
		t.Fatalf("loaded approvers = %+v, want one approver", cfg.App.Wechat.Approvers)
	}
	gateway := newApprovalGateway(cfg.App.Wechat.Approvers)
	app, err := newWechatApp(cfg, gateway)
	if err != nil {
		t.Fatalf("newWechatApp failed: %v", err)
	}
	channel := newFakeChannel()
	typing := bindChannel(app.host, channel, cfg.App.Wechat)
	host, err := assembly.Boot(configPath, app.options()...)
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	if err := app.prepare(); err != nil {
		t.Fatalf("app.prepare failed: %v", err)
	}
	if host.Approvals() == nil {
		t.Fatalf("Boot returned nil host.Approvals() with approval plugin mounted")
	}
	gateway.BindManager(host.Approvals())
	if gateway.Manager() != host.Approvals() || !gateway.Enabled() {
		t.Fatalf("gateway did not bind host.Approvals()")
	}
	closed := false
	defer func() {
		if !closed {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = host.Close(ctx)
		}
	}()
	app.host.invoke = func(ctx context.Context, req assembly.InvokeRequest) (bool, error) {
		turn, err := host.Invoke(ctx, req)
		if err != nil {
			return false, err
		}
		return turn.Terminal == tagentmodel.KindFailed, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := app.host.Drive(ctx, inboundMessage{ChatID: "chat-x", Text: "hello"}); err != nil {
		t.Fatalf("Drive failed: %v", err)
	}
	waitFor(t, "the static host reply on the channel", func() bool {
		return channel.has("text", "chat-x", "ok")
	})
	if typing == nil {
		t.Fatalf("bindChannel returned nil typing map")
	}
	addr := event.Address{AgentID: "user", SessionID: event.SessionID("static-test:user:chat-x")}
	if len(host.Run().SessionFacts(addr)) == 0 {
		t.Fatalf("static host committed no facts for %+v", addr)
	}
	req, err := gateway.Manager().Request(ctx, "static-req", "exec", []byte(`{"cmd":"ls"}`), "critical", "critical", "held")
	if err != nil {
		t.Fatalf("approval request through the bound book failed: %v", err)
	}
	if handled, _, err := gateway.Resolve("boss", "approve "+req.ID); !handled || err != nil {
		t.Fatalf("approval ruling through the gateway = (%v, %v)", handled, err)
	}
	closed = true
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}

// TestWeChatAppConfigRefusesLegacyApprovalKeys checks that retired app.wechat dual-track approval keys are rejected by strict decoding.
func TestWeChatAppConfigRefusesLegacyApprovalKeys(t *testing.T) {
	legacyKeys := []struct {
		name string
		line string
	}{
		{name: "approval_enabled", line: "    approval_enabled: true\n"},
		{name: "approval_dir", line: "    approval_dir: \"\"\n"},
		{name: "approval_ttl_minutes", line: "    approval_ttl_minutes: 30\n"},
	}
	for _, tc := range legacyKeys {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "tagent.yaml")
			body := "entry: user\n" +
				"app:\n" +
				"  wechat:\n" +
				"    config_dir: \".wechat-config\"\n" +
				"    token_file: \"token.json\"\n" +
				"    context_token_dir: \".wechat-context-tokens\"\n" +
				"    workspace_dir: \".tagent-workspace\"\n" +
				tc.line
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatalf("write config: %v", err)
			}
			if _, err := loadWechatConfig(path); err == nil {
				t.Fatalf("loadWechatConfig accepted retired key %s", tc.name)
			}
		})
	}
}

// TestWechatConfigAnchorsRelativeDirsAndBootFailureCreatesNoDirs checks config-dir anchoring and clean Boot failures.
func TestWechatConfigAnchorsRelativeDirsAndBootFailureCreatesNoDirs(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_WECHAT_WORKSPACE_DIR", "")

	origCWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	unrelatedCWD := t.TempDir()
	if err := os.Chdir(unrelatedCWD); err != nil {
		t.Fatalf("chdir %s: %v", unrelatedCWD, err)
	}
	t.Cleanup(func() { _ = os.Chdir(origCWD) })

	cfgDir := t.TempDir()
	absCfgDir, err := filepath.Abs(cfgDir)
	if err != nil {
		t.Fatalf("abs cfgDir: %v", err)
	}
	badConfigPath := filepath.Join(absCfgDir, "bad.yaml")
	badBody := "entry: user\n" +
		"provider: local\n" +
		"model: m\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  user:\n" +
		"    system_prompt:\n" +
		"      files: [missing.md]\n" +
		"app:\n" +
		"  wechat:\n" +
		"    config_dir: \".wechat-config\"\n" +
		"    token_file: \"token.json\"\n" +
		"    context_token_dir: \".wechat-context-tokens\"\n" +
		"    workspace_dir: \".tagent-workspace\"\n"
	if err := os.WriteFile(badConfigPath, []byte(badBody), 0o644); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	badCfg, err := loadWechatConfig(badConfigPath)
	if err != nil {
		t.Fatalf("loadWechatConfig(bad) failed: %v", err)
	}
	if badCfg.App.Wechat.ConfigDir != filepath.Join(absCfgDir, ".wechat-config") {
		t.Fatalf("ConfigDir = %q, want %q", badCfg.App.Wechat.ConfigDir, filepath.Join(absCfgDir, ".wechat-config"))
	}
	if badCfg.App.Wechat.TokenFile != filepath.Join(absCfgDir, "token.json") {
		t.Fatalf("TokenFile = %q, want %q", badCfg.App.Wechat.TokenFile, filepath.Join(absCfgDir, "token.json"))
	}
	if badCfg.App.Wechat.ContextTokenDir != filepath.Join(absCfgDir, ".wechat-context-tokens") {
		t.Fatalf("ContextTokenDir = %q, want %q", badCfg.App.Wechat.ContextTokenDir, filepath.Join(absCfgDir, ".wechat-context-tokens"))
	}
	if badCfg.App.Wechat.WorkspaceDir != filepath.Join(absCfgDir, ".tagent-workspace") {
		t.Fatalf("WorkspaceDir = %q, want %q", badCfg.App.Wechat.WorkspaceDir, filepath.Join(absCfgDir, ".tagent-workspace"))
	}
	badApp, err := newWechatApp(badCfg, newApprovalGateway(nil))
	if err != nil {
		t.Fatalf("newWechatApp(bad) failed: %v", err)
	}
	if _, err := assembly.Boot(badConfigPath, badApp.options()...); err == nil {
		t.Fatal("assembly.Boot(bad) succeeded, want missing prompt refusal")
	}
	for _, root := range []string{absCfgDir, unrelatedCWD} {
		for _, sub := range []string{".wechat-config", ".wechat-context-tokens", ".tagent-workspace"} {
			if _, err := os.Stat(filepath.Join(root, sub)); !os.IsNotExist(err) {
				t.Errorf("rejected Boot created %s under %s (err=%v)", sub, root, err)
			}
		}
	}

	envWorkspace := filepath.Join(t.TempDir(), "env-ws")
	t.Setenv("TAGENT_WECHAT_WORKSPACE_DIR", envWorkspace)
	overrideCfg, err := loadWechatConfig(badConfigPath)
	if err != nil {
		t.Fatalf("loadWechatConfig with env workspace failed: %v", err)
	}
	if overrideCfg.App.Wechat.WorkspaceDir != envWorkspace {
		t.Fatalf("WorkspaceDir with env = %q, want %q", overrideCfg.App.Wechat.WorkspaceDir, envWorkspace)
	}
}

// TestWechatHoldNotifiesApproverAndResumesAfterApproval checks hold notification, ruling and resumed execution.
func TestWechatHoldNotifiesApproverAndResumesAfterApproval(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_SESSION_ID", "hold-notify-test")

	var phase atomic.Int32
	var turnCalls atomic.Int32
	var sawFileContent atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		callIdx := turnCalls.Add(1)
		if callIdx == 1 {
			fmt.Fprint(w, `{"id":"hold-call","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"tc-1","type":"function","function":{"name":"read_file","arguments":"{\"file_name\":\"note.txt\"}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		}
		if phase.Load() == 0 {
			fmt.Fprint(w, `{"id":"hold-wait","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"waiting for approval"},"finish_reason":"stop"}]}`)
			return
		}
		if strings.Contains(string(body), "hello-after-approval") {
			sawFileContent.Store(true)
			fmt.Fprint(w, `{"id":"hold-done","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"approved-and-read"},"finish_reason":"stop"}]}`)
			return
		}
		fmt.Fprint(w, `{"id":"hold-miss","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"missing-file-content"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	root := t.TempDir()
	workDir := filepath.Join(root, "files")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "note.txt"), []byte("hello-after-approval"), 0o644); err != nil {
		t.Fatalf("write note.txt: %v", err)
	}
	configPath := filepath.Join(root, "tagent.yaml")
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"prompt_dir: " + root + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + server.URL + "/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"plugins:\n" +
		"  - name: approval\n" +
		"    with:\n" +
		"      ttl: 10m\n" +
		"  - name: governance\n" +
		"    with:\n" +
		"      risk_rules:\n" +
		"        - tool: read_file\n" +
		"          level: high\n" +
		"          action: hold\n" +
		"          reason: \"need human approval\"\n" +
		"agents:\n" +
		"  user:\n" +
		"    file: { base_dir: " + workDir + " }\n" +
		"    tools: [read_file]\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n" +
		"app:\n" +
		"  wechat:\n" +
		"    config_dir: \".wechat-config\"\n" +
		"    token_file: \"token.json\"\n" +
		"    context_token_dir: \".wechat-context-tokens\"\n" +
		"    workspace_dir: \".tagent-workspace\"\n" +
		"    approvers: [boss]\n"
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := loadWechatConfig(configPath)
	if err != nil {
		t.Fatalf("loadWechatConfig: %v", err)
	}
	gateway := newApprovalGateway(cfg.App.Wechat.Approvers)
	app, err := newWechatApp(cfg, gateway)
	if err != nil {
		t.Fatalf("newWechatApp: %v", err)
	}
	host, err := assembly.Boot(configPath, app.options()...)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()
		_ = host.Close(closeCtx)
	}()
	if err := app.prepare(); err != nil {
		t.Fatalf("app.prepare: %v", err)
	}
	app.host.invoke = func(ctx context.Context, req assembly.InvokeRequest) (bool, error) {
		turn, err := host.Invoke(ctx, req)
		if err != nil {
			return false, err
		}
		return turn.Terminal == tagentmodel.KindFailed, nil
	}
	channel := newFakeChannel()
	gateway.BindManager(host.Approvals())
	gateway.SetSender(channel)
	typing := bindChannel(app.host, channel, cfg.App.Wechat)
	registerHandlers(app.host, channel, gateway, cfg.App.Wechat, typing)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := app.host.Drive(ctx, inboundMessage{ChatID: "chat-h", Text: "read note"}); err != nil {
		t.Fatalf("first Drive: %v", err)
	}
	pending := host.Approvals().Pending()
	if len(pending) != 1 || pending[0].ToolName != "read_file" {
		t.Fatalf("pending after first Drive = %+v, want one held read_file", pending)
	}
	reqID := pending[0].ID
	if !channel.has("text", "boss", reqID) {
		t.Fatalf("approver notices = %+v, want request ID %s", channel.texts(), reqID)
	}
	if err := gateway.NotifyPending(ctx); err != nil {
		t.Fatalf("repeat NotifyPending: %v", err)
	}
	noticeCount := 0
	for _, evt := range channel.texts() {
		if evt.Target == "boss" && strings.Contains(evt.Body, reqID) {
			noticeCount++
		}
	}
	if noticeCount != 1 {
		t.Fatalf("approval notices for %s = %d, want 1 (idempotent)", reqID, noticeCount)
	}

	if err := channel.emit(ctx, textMessage("boss", "approve "+reqID)); err != nil {
		t.Fatalf("approval reply emit: %v", err)
	}
	if !channel.has("text", "boss", "审批已记录") {
		t.Fatalf("approval ruling reply = %+v, want recorded ruling", channel.texts())
	}
	if got := len(host.Approvals().Pending()); got != 0 {
		t.Fatalf("pending after approval = %d, want 0", got)
	}

	phase.Store(1)
	turnCalls.Store(0)
	if _, err := app.host.Drive(ctx, inboundMessage{ChatID: "chat-h", Text: "read note again"}); err != nil {
		t.Fatalf("second Drive: %v", err)
	}
	if !sawFileContent.Load() {
		t.Fatal("approved read_file did not return note.txt content to the model")
	}
	waitFor(t, "approved answer delivered", func() bool {
		return channel.has("text", "chat-h", "approved-and-read")
	})
}

// TestWeChatOnlineApprovalDuringBlockedFuseCall verifies pending batch approval notifications fire while h.invoke blocks inside the storm fuse.
func TestWeChatOnlineApprovalDuringBlockedFuseCall(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_SESSION_ID", "fuse-live")

	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "a.txt"), []byte("FILE-A"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "b.txt"), []byte("FILE-B"), 0o644); err != nil {
		t.Fatalf("write b.txt: %v", err)
	}

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"id":"fuse-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"file_name\":\"a.txt\"}"}},{"id":"c2","type":"function","function":{"name":"read_file","arguments":"{\"file_name\":\"b.txt\"}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		}
		if strings.Contains(string(raw), "FILE-A") && strings.Contains(string(raw), "FILE-B") {
			fmt.Fprint(w, `{"id":"fuse-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"fuse-approved-ok"},"finish_reason":"stop"}]}`)
			return
		}
		fmt.Fprint(w, `{"id":"fuse-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"fuse-missing-files"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	configPath := filepath.Join(root, "tagent.yaml")
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + server.URL + "/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"plugins:\n" +
		"  - name: approval\n" +
		"    with:\n" +
		"      ttl: 5m\n" +
		"agents:\n" +
		"  user:\n" +
		"    max_calls_per_response: 1\n" +
		"    file: { base_dir: " + workDir + " }\n" +
		"    tools: [read_file]\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n" +
		"app:\n" +
		"  wechat:\n" +
		"    config_dir: \".wechat-config\"\n" +
		"    token_file: \"token.json\"\n" +
		"    context_token_dir: \".wechat-context-tokens\"\n" +
		"    workspace_dir: \".tagent-workspace\"\n" +
		"    approvers: [boss]\n"
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := loadWechatConfig(configPath)
	if err != nil {
		t.Fatalf("loadWechatConfig: %v", err)
	}
	gateway := newApprovalGateway(cfg.App.Wechat.Approvers)
	app, err := newWechatApp(cfg, gateway)
	if err != nil {
		t.Fatalf("newWechatApp: %v", err)
	}
	host, err := assembly.Boot(configPath, app.options()...)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()
		_ = host.Close(closeCtx)
	}()
	if err := app.prepare(); err != nil {
		t.Fatalf("app.prepare: %v", err)
	}
	app.host.invoke = func(ctx context.Context, req assembly.InvokeRequest) (bool, error) {
		turn, err := host.Invoke(ctx, req)
		if err != nil {
			return false, err
		}
		return turn.Terminal == tagentmodel.KindFailed, nil
	}
	channel := newFakeChannel()
	gateway.BindManager(host.Approvals())
	gateway.SetSender(channel)
	typing := bindChannel(app.host, channel, cfg.App.Wechat)
	registerHandlers(app.host, channel, gateway, cfg.App.Wechat, typing)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	go gateway.StartNotifier(ctx)
	driveDone := make(chan error, 1)
	go func() {
		_, err := app.host.Drive(ctx, inboundMessage{ChatID: "chat-f", Text: "burst read"})
		driveDone <- err
	}()

	var reqID string
	waitFor(t, "live pending fuse approval pushed while Drive blocks", func() bool {
		pending := host.Approvals().Pending()
		if len(pending) != 1 {
			return false
		}
		id := pending[0].ID
		if channel.has("text", "boss", id) {
			reqID = id
			return true
		}
		return false
	})

	if err := channel.emit(ctx, textMessage("boss", "approve "+reqID)); err != nil {
		t.Fatalf("emit approve: %v", err)
	}
	if err := <-driveDone; err != nil {
		t.Fatalf("blocked fuse Drive failed after approval: %v", err)
	}
	waitFor(t, "fuse approved reply delivered", func() bool {
		return channel.has("text", "chat-f", "fuse-approved-ok")
	})
}

// TestWechatProductionConfigsStrictDecodeAndBoot checks strict declaration decoding and sandboxed Boot for tagent.yaml and tagent.rl.yaml.
func TestWechatProductionConfigsStrictDecodeAndBoot(t *testing.T) {
	for _, envKey := range []string{
		"ZAI_API_KEY",
		"DEEPSEEK_API_KEY",
		"MOONSHOT_API_KEY",
		"TENCENT_HY_API_KEY",
		"TENCENT_API_KEY",
		"GOOGLE_API_KEY",
	} {
		t.Setenv(envKey, "test-key")
	}

	wantRecallTools := []string{"recall_query", "recall_get", "recall_recent"}

	prodDecl, err := config.LoadDeclaration("tagent.yaml")
	if err != nil {
		t.Fatalf("config.LoadDeclaration(tagent.yaml) failed: %v", err)
	}
	var sawTagentCompress, sawTagentMeditation, sawRecallCompress, sawRecallAgent bool
	for _, spec := range prodDecl.Agents {
		switch spec.ID {
		case "tagent":
			for _, mount := range spec.Plugins {
				if mount.Disabled {
					continue
				}
				switch mount.Name {
				case "meditation":
					sawTagentMeditation = true
				case "compress":
					sawTagentCompress = true
					assertCompressMountParams(t, "tagent.yaml:agents.tagent", mount.With, 0.8, 2)
				}
			}
		case "recall":
			sawRecallAgent = true
			gotTools := make([]string, 0, len(spec.Tools))
			for _, ref := range spec.Tools {
				gotTools = append(gotTools, ref.Name)
			}
			if !reflect.DeepEqual(gotTools, wantRecallTools) {
				t.Fatalf("tagent.yaml agents.recall.tools = %v, want %v", gotTools, wantRecallTools)
			}
			for _, mount := range spec.Plugins {
				if !mount.Disabled && mount.Name == "compress" {
					sawRecallCompress = true
					assertCompressMountParams(t, "tagent.yaml:agents.recall", mount.With, 0.8, 2)
				}
			}
		}
	}
	if !sawTagentMeditation {
		t.Fatal("tagent.yaml agents.tagent.plugins missing enabled meditation mount")
	}
	if !sawTagentCompress {
		t.Fatal("tagent.yaml agents.tagent.plugins missing enabled compress mount")
	}
	if !sawRecallAgent || !sawRecallCompress {
		t.Fatalf("tagent.yaml recall agent check failed (agent=%v, compress=%v)", sawRecallAgent, sawRecallCompress)
	}

	rlDecl, err := config.LoadDeclaration("tagent.rl.yaml")
	if err != nil {
		t.Fatalf("config.LoadDeclaration(tagent.rl.yaml) failed: %v", err)
	}
	sawGovernance := false
	for _, mount := range rlDecl.Plugins {
		if !mount.Disabled && mount.Name == "governance" {
			sawGovernance = true
		}
	}
	if !sawGovernance {
		t.Fatal("tagent.rl.yaml top-level plugins missing enabled governance mount")
	}
	sawRLRecall := false
	for _, spec := range rlDecl.Agents {
		if spec.ID != "recall" {
			continue
		}
		sawRLRecall = true
		gotTools := make([]string, 0, len(spec.Tools))
		for _, ref := range spec.Tools {
			gotTools = append(gotTools, ref.Name)
		}
		if !reflect.DeepEqual(gotTools, wantRecallTools) {
			t.Fatalf("tagent.rl.yaml agents.recall.tools = %v, want %v", gotTools, wantRecallTools)
		}
	}
	if !sawRLRecall {
		t.Fatal("tagent.rl.yaml missing recall agent declaration")
	}

	bootProductionConfigInSandbox(t, "tagent.yaml")
	bootProductionConfigInSandbox(t, "tagent.rl.yaml")
}

func assertCompressMountParams(t *testing.T, label string, with map[string]any, wantThreshold float64, wantKeep int64) {
	t.Helper()
	gotThreshold, ok := with["compress_threshold"].(float64)
	if !ok || gotThreshold != wantThreshold {
		t.Fatalf("%s compress.with.compress_threshold = %#v (%T), want %v", label, with["compress_threshold"], with["compress_threshold"], wantThreshold)
	}
	var gotKeep int64
	switch v := with["keep_recent_tasks"].(type) {
	case int:
		gotKeep = int64(v)
	case int64:
		gotKeep = v
	default:
		t.Fatalf("%s compress.with.keep_recent_tasks = %#v (%T), want %d", label, with["keep_recent_tasks"], with["keep_recent_tasks"], wantKeep)
	}
	if gotKeep != wantKeep {
		t.Fatalf("%s compress.with.keep_recent_tasks = %d, want %d", label, gotKeep, wantKeep)
	}
}

func bootProductionConfigInSandbox(t *testing.T, srcPath string) {
	t.Helper()
	absWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatalf("read %s: %v", srcPath, err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", srcPath, err)
	}
	sandbox := t.TempDir()
	anchor := func(rel string) string {
		if rel == "" || filepath.IsAbs(rel) {
			return rel
		}
		return filepath.Join(absWD, rel)
	}
	if promptDir, ok := doc["prompt_dir"].(string); ok && promptDir != "" {
		doc["prompt_dir"] = anchor(promptDir)
	}
	if agents, ok := doc["agents"].(map[string]any); ok {
		sandboxData := filepath.Join(sandbox, "data")
		for _, entry := range agents {
			spec, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if dirs, ok := spec["skill_dirs"].([]any); ok {
				anchored := make([]any, 0, len(dirs))
				for _, item := range dirs {
					if s, ok := item.(string); ok {
						anchored = append(anchored, anchor(s))
					} else {
						anchored = append(anchored, item)
					}
				}
				spec["skill_dirs"] = anchored
			}
			if fileSpec, ok := spec["file"].(map[string]any); ok {
				if baseDir, ok := fileSpec["base_dir"].(string); ok && baseDir != "" && !filepath.IsAbs(baseDir) {
					rel := filepath.Clean(filepath.FromSlash(baseDir))
					if rel == "." {
						fileSpec["base_dir"] = absWD
					} else {
						isolatedBase := filepath.Join(sandbox, "file-base", rel)
						if err := os.MkdirAll(isolatedBase, 0o755); err != nil {
							t.Fatalf("mkdir isolated file.base_dir %s: %v", isolatedBase, err)
						}
						fileSpec["base_dir"] = isolatedBase
					}
				}
				if roots, ok := fileSpec["read_roots"].([]any); ok {
					anchored := make([]any, 0, len(roots))
					for _, item := range roots {
						if s, ok := item.(string); ok {
							anchored = append(anchored, anchor(s))
						} else {
							anchored = append(anchored, item)
						}
					}
					fileSpec["read_roots"] = anchored
				}
			}
			if memSpec, ok := spec["memory"].(map[string]any); ok {
				if _, hasPath := memSpec["path"]; hasPath {
					memSpec["path"] = sandboxData
				}
			}
		}
	}
	if appSection, ok := doc["app"].(map[string]any); ok {
		if wechatSection, ok := appSection["wechat"].(map[string]any); ok {
			wechatSection["config_dir"] = filepath.Join(sandbox, "wx-config")
			wechatSection["context_token_dir"] = filepath.Join(sandbox, "wx-tokens")
			wechatSection["workspace_dir"] = filepath.Join(sandbox, "wx-workspace")
		}
	}

	encoded, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal sandbox %s: %v", srcPath, err)
	}
	if strings.Contains(string(encoded), ".wechat-config") {
		t.Fatalf("sandbox copy of %s still references .wechat-config", srcPath)
	}
	cfgPath := filepath.Join(sandbox, filepath.Base(srcPath))
	if err := os.WriteFile(cfgPath, encoded, 0o644); err != nil {
		t.Fatalf("write sandbox %s: %v", srcPath, err)
	}
	host, err := assembly.Boot(cfgPath)
	if err != nil {
		t.Fatalf("assembly.Boot(%s sandbox) failed: %v", srcPath, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := host.Close(ctx); err != nil {
		t.Fatalf("host.Close(%s sandbox) failed: %v", srcPath, err)
	}
}

// TestWeChatApprovalConcurrentSameArgsMatchByID checks concurrent identical-args requests resolve independently by request ID or unique prefix.
func TestWeChatApprovalConcurrentSameArgsMatchByID(t *testing.T) {
	ctx := context.Background()
	gateway := newApprovalGateway([]string{"boss"})
	manager := approval.NewApprovalManager(5 * time.Minute)
	gateway.BindManager(manager)

	args := []byte(`{"cmd":"rm -rf /tmp/demo"}`)
	addr1 := event.Address{AgentID: "user", SessionID: "same-args:user:chat-1"}
	addr2 := event.Address{AgentID: "user", SessionID: "same-args:user:chat-2"}
	req1, err := manager.RequestIn(ctx, addr1, "appr-1111aaaa", "exec", args, "high", "rule-exec", "session 1 hold")
	if err != nil {
		t.Fatalf("register req1: %v", err)
	}
	req2, err := manager.RequestIn(ctx, addr2, "appr-2222bbbb", "exec", args, "high", "rule-exec", "session 2 hold")
	if err != nil {
		t.Fatalf("register req2: %v", err)
	}
	if req1.ArgsDigest != req2.ArgsDigest || req1.ID == req2.ID {
		t.Fatalf("expected identical ArgsDigest and distinct IDs, got req1=%+v req2=%+v", req1, req2)
	}

	if handled, _, err := gateway.Resolve("boss", "approve appr-"); !handled || !errors.Is(err, ErrApprovalAmbiguous) {
		t.Fatalf("shared prefix ruling = (%v, %v), want ErrApprovalAmbiguous", handled, err)
	}
	if handled, reply, err := gateway.Resolve("boss", "批准 1111 确认通过"); !handled || err != nil || !strings.Contains(reply, req1.ID) {
		t.Fatalf("approve req1 by stripped prefix = (%v, %q, %v)", handled, reply, err)
	}
	if handled, reply, err := gateway.Resolve("boss", "reject "+req2.ID+" 拒绝执行"); !handled || err != nil || !strings.Contains(reply, req2.ID) {
		t.Fatalf("reject req2 by full ID = (%v, %q, %v)", handled, reply, err)
	}
	if got := manager.LookupByID(req1.ID); got == nil || got.Status != approval.ApprovalApproved {
		t.Fatalf("req1 status = %+v, want approved", got)
	}
	if got := manager.LookupByID(req2.ID); got == nil || got.Status != approval.ApprovalDenied {
		t.Fatalf("req2 status = %+v, want denied", got)
	}
	if got := len(manager.Pending()); got != 0 {
		t.Fatalf("remaining pending = %d, want 0", got)
	}
}

// TestWeChatApprovalShorthandAndVerbs checks shorthand replies, ambiguity refusal, verb aliases, whitelist and disabled state.
func TestWeChatApprovalShorthandAndVerbs(t *testing.T) {
	ctx := context.Background()
	gateway := newApprovalGateway([]string{"boss"})

	if handled, _, err := gateway.Resolve("boss", "approve"); !handled || !errors.Is(err, ErrApprovalDisabled) {
		t.Fatalf("disabled gateway ruling = (%v, %v), want ErrApprovalDisabled", handled, err)
	}

	manager := approval.NewApprovalManager(5 * time.Minute)
	gateway.BindManager(manager)

	if handled, reply, err := gateway.Resolve("boss", "普通聊天消息"); handled || reply != "" || err != nil {
		t.Fatalf("plain text = (%v, %q, %v), want unhandled", handled, reply, err)
	}
	if handled, _, err := gateway.Resolve("stranger", "批准"); !handled || !errors.Is(err, ErrApprovalNotApprover) {
		t.Fatalf("non-approver shorthand = (%v, %v), want ErrApprovalNotApprover", handled, err)
	}
	if handled, _, err := gateway.Resolve("boss", "批准"); !handled || !errors.Is(err, approval.ErrApprovalNotFound) {
		t.Fatalf("shorthand with 0 pending = (%v, %v), want ErrApprovalNotFound", handled, err)
	}

	req1, err := manager.Request(ctx, "hold-solo-1", "exec", []byte(`{"cmd":"pwd"}`), "high", "r1", "solo")
	if err != nil {
		t.Fatalf("register solo req1: %v", err)
	}
	if handled, reply, err := gateway.Resolve("boss", "批准"); !handled || err != nil || !strings.Contains(reply, req1.ID) {
		t.Fatalf("shorthand approve = (%v, %q, %v)", handled, reply, err)
	}
	if got := manager.LookupByID(req1.ID); got == nil || got.Status != approval.ApprovalApproved {
		t.Fatalf("req1 status = %+v, want approved", got)
	}

	req2, err := manager.Request(ctx, "hold-solo-2", "exec", []byte(`{"cmd":"whoami"}`), "high", "r2", "solo-deny")
	if err != nil {
		t.Fatalf("register solo req2: %v", err)
	}
	if handled, reply, err := gateway.Resolve("boss", "deny"); !handled || err != nil || !strings.Contains(reply, req2.ID) {
		t.Fatalf("shorthand deny = (%v, %q, %v)", handled, reply, err)
	}
	if got := manager.LookupByID(req2.ID); got == nil || got.Status != approval.ApprovalDenied {
		t.Fatalf("req2 status = %+v, want denied", got)
	}

	if _, err := manager.Request(ctx, "hold-pair-1", "exec", []byte(`{"cmd":"ls /"}`), "high", "r3", "pair-1"); err != nil {
		t.Fatalf("register pair-1: %v", err)
	}
	if _, err := manager.Request(ctx, "hold-pair-2", "exec", []byte(`{"cmd":"ls /tmp"}`), "high", "r3", "pair-2"); err != nil {
		t.Fatalf("register pair-2: %v", err)
	}
	if handled, _, err := gateway.Resolve("boss", "approve"); !handled || !errors.Is(err, ErrApprovalAmbiguous) {
		t.Fatalf("shorthand with 2 pending = (%v, %v), want ErrApprovalAmbiguous", handled, err)
	}
	if handled, _, err := gateway.Resolve("boss", "同意"); !handled || !errors.Is(err, ErrApprovalAmbiguous) {
		t.Fatalf("Chinese shorthand with 2 pending = (%v, %v), want ErrApprovalAmbiguous", handled, err)
	}
	if got := len(manager.Pending()); got != 2 {
		t.Fatalf("pending after ambiguous shorthand = %d, want 2", got)
	}
}

type flakyApproverSender struct {
	mu       sync.Mutex
	failLeft map[string]int
	attempts map[string]int
	sent     map[string][]string
}

func (s *flakyApproverSender) SendTextToUser(_ context.Context, toUserID, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attempts == nil {
		s.attempts = map[string]int{}
	}
	if s.sent == nil {
		s.sent = map[string][]string{}
	}
	s.attempts[toUserID]++
	if s.failLeft[toUserID] > 0 {
		s.failLeft[toUserID]--
		return errors.New("transient send failure")
	}
	s.sent[toUserID] = append(s.sent[toUserID], text)
	return nil
}

func (s *flakyApproverSender) snapshot() (attempts map[string]int, sent map[string][]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	attempts = make(map[string]int, len(s.attempts))
	for k, v := range s.attempts {
		attempts[k] = v
	}
	sent = make(map[string][]string, len(s.sent))
	for k, v := range s.sent {
		sent[k] = append([]string(nil), v...)
	}
	return attempts, sent
}

// TestWeChatApprovalPerApproverIdempotentBackoffAndUTF8 checks per-approver idempotency, backoff, UTF-8 preview and triggered notifier.
func TestWeChatApprovalPerApproverIdempotentBackoffAndUTF8(t *testing.T) {
	ctx := context.Background()
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	gateway := newApprovalGateway([]string{"approver-a", "approver-b"})
	gateway.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	gateway.retryBase = 100 * time.Millisecond
	gateway.retryMax = 30 * time.Second

	manager := approval.NewApprovalManager(10 * time.Minute)
	sender := &flakyApproverSender{
		failLeft: map[string]int{"approver-b": 2},
	}
	gateway.BindManager(manager)
	gateway.SetSender(sender)

	longChinese := fmt.Sprintf(`{"note":"%s"}`, strings.Repeat("中文参数摘要边界保护", 60))
	req, err := manager.Request(ctx, "appr-utf8-001", "exec", []byte(longChinese), "high", "rule-cn", "高危中文指令审批")
	if err != nil {
		t.Fatalf("register utf8 req: %v", err)
	}

	if err := gateway.NotifyPending(ctx); err == nil {
		t.Fatal("first NotifyPending succeeded despite approver-b transient failure")
	}
	attempts, sent := sender.snapshot()
	if attempts["approver-a"] != 1 || len(sent["approver-a"]) != 1 {
		t.Fatalf("approver-a after pass 1: attempts=%d sent=%d, want 1/1", attempts["approver-a"], len(sent["approver-a"]))
	}
	if attempts["approver-b"] != 1 || len(sent["approver-b"]) != 0 {
		t.Fatalf("approver-b after pass 1: attempts=%d sent=%d, want 1/0", attempts["approver-b"], len(sent["approver-b"]))
	}
	body := sent["approver-a"][0]
	if !utf8.ValidString(body) || strings.ContainsRune(body, utf8.RuneError) {
		t.Fatalf("rendered approval text contains invalid UTF-8: %q", body)
	}
	for _, want := range []string{req.ID, "exec", "high", "rule-cn", "高危中文指令审批", "中文参数摘要边界保护"} {
		if !strings.Contains(body, want) {
			t.Fatalf("approval body missing %q: %q", want, body)
		}
	}

	advance(50 * time.Millisecond)
	if err := gateway.NotifyPending(ctx); err != nil {
		t.Fatalf("NotifyPending inside first backoff window returned %v, want nil (deferred)", err)
	}
	attempts, _ = sender.snapshot()
	if attempts["approver-a"] != 1 || attempts["approver-b"] != 1 {
		t.Fatalf("attempts inside 100ms window = %+v, want a=1 b=1", attempts)
	}

	advance(60 * time.Millisecond)
	if err := gateway.NotifyPending(ctx); err == nil {
		t.Fatal("second attempt for approver-b succeeded, want second transient failure")
	}
	attempts, sent = sender.snapshot()
	if attempts["approver-a"] != 1 || len(sent["approver-a"]) != 1 {
		t.Fatalf("approver-a was re-sent on approver-b retry: attempts=%d sent=%d", attempts["approver-a"], len(sent["approver-a"]))
	}
	if attempts["approver-b"] != 2 || len(sent["approver-b"]) != 0 {
		t.Fatalf("approver-b after pass 2: attempts=%d sent=%d, want 2/0", attempts["approver-b"], len(sent["approver-b"]))
	}

	advance(150 * time.Millisecond)
	if err := gateway.NotifyPending(ctx); err != nil {
		t.Fatalf("NotifyPending inside doubled 200ms window returned %v, want nil", err)
	}
	attempts, _ = sender.snapshot()
	if attempts["approver-b"] != 2 {
		t.Fatalf("approver-b retried before doubled 200ms backoff: attempts=%d", attempts["approver-b"])
	}

	advance(60 * time.Millisecond)
	if err := gateway.NotifyPending(ctx); err != nil {
		t.Fatalf("third attempt for approver-b failed: %v", err)
	}
	attempts, sent = sender.snapshot()
	if attempts["approver-a"] != 1 || len(sent["approver-a"]) != 1 {
		t.Fatalf("approver-a final count = %d/%d, want 1/1", attempts["approver-a"], len(sent["approver-a"]))
	}
	if attempts["approver-b"] != 3 || len(sent["approver-b"]) != 1 {
		t.Fatalf("approver-b final count = %d/%d, want 3/1", attempts["approver-b"], len(sent["approver-b"]))
	}

	if handled, _, err := gateway.Resolve("approver-a", "approve "+req.ID); !handled || err != nil {
		t.Fatalf("resolve req = (%v, %v)", handled, err)
	}
	if err := gateway.NotifyPending(ctx); err != nil {
		t.Fatalf("post-settle NotifyPending: %v", err)
	}
	gateway.mu.Lock()
	_, hasDelivered := gateway.delivered[req.ID]
	_, hasRetries := gateway.retries[req.ID]
	gateway.mu.Unlock()
	if hasDelivered || hasRetries {
		t.Fatalf("settled request %s retained gateway state (delivered=%v retries=%v)", req.ID, hasDelivered, hasRetries)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	doneFirst := make(chan struct{})
	go func() {
		gateway.StartNotifier(runCtx)
		close(doneFirst)
	}()
	waitFor(t, "single notifier active", func() bool {
		gateway.mu.Lock()
		defer gateway.mu.Unlock()
		return gateway.notifierRunning
	})
	dupReturned := make(chan struct{})
	go func() {
		gateway.StartNotifier(runCtx)
		close(dupReturned)
	}()
	select {
	case <-dupReturned:
	case <-time.After(time.Second):
		t.Fatal("second StartNotifier call did not return immediately")
	}

	reqLive, err := manager.Request(ctx, "appr-wake-002", "exec", []byte(`{"cmd":"date"}`), "high", "r-wake", "wake")
	if err != nil {
		t.Fatalf("register wake req: %v", err)
	}
	gateway.Trigger()
	waitFor(t, "triggered notifier delivery", func() bool {
		_, s := sender.snapshot()
		for _, msg := range s["approver-a"] {
			if strings.Contains(msg, reqLive.ID) {
				return true
			}
		}
		return false
	})
	cancel()
	select {
	case <-doneFirst:
	case <-time.After(time.Second):
		t.Fatal("StartNotifier did not stop after ctx cancel")
	}
}

// TestSessionRouterPrewarmFromActiveSessions checks cold-start router prewarming from persisted ActiveSessions with escaped chat IDs and sub-session filtering.
func TestSessionRouterPrewarmFromActiveSessions(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_SESSION_ID", "prewarm-test")

	prefix := sessionPrefixOf("user")
	router, err := NewSessionRouter("user", prefix)
	if err != nil {
		t.Fatalf("NewSessionRouter: %v", err)
	}
	specialChats := []string{
		"team/alpha",
		"user:123?a=1&b=2",
		"中文群聊 #1",
		"team%2Fencoded",
	}
	persisted := make([]event.Address, 0, len(specialChats)+3)
	for _, chat := range specialChats {
		addr, err := router.AddressFor(chat)
		if err != nil {
			t.Fatalf("AddressFor(%q): %v", chat, err)
		}
		persisted = append(persisted, addr)
	}
	subAddr := event.Address{AgentID: "user", SessionID: event.SessionID(string(persisted[0].SessionID) + "#sub:call-1")}
	otherAgentAddr := event.Address{AgentID: "other", SessionID: event.SessionID(prefix + "chat-other")}
	foreignPrefixAddr := event.Address{AgentID: "user", SessionID: "foreign:user:chat-x"}
	persisted = append(persisted, subAddr, otherAgentAddr, foreignPrefixAddr)

	coldRouter, err := NewSessionRouter("user", prefix)
	if err != nil {
		t.Fatalf("cold NewSessionRouter: %v", err)
	}
	if err := coldRouter.Bind(persisted[0], "live-override"); err != nil {
		t.Fatalf("Bind live target: %v", err)
	}
	if added := coldRouter.Prewarm(persisted); added != len(specialChats)-1 {
		t.Fatalf("Prewarm added = %d, want %d", added, len(specialChats)-1)
	}
	if got, ok := coldRouter.Target(persisted[0]); !ok || got != "live-override" {
		t.Fatalf("Prewarm overwrote existing runtime binding: (%q, %v)", got, ok)
	}
	for i := 1; i < len(specialChats); i++ {
		if got, ok := coldRouter.Target(persisted[i]); !ok || got != specialChats[i] {
			t.Fatalf("Prewarm Target(%v) = (%q, %v), want %q", persisted[i], got, ok, specialChats[i])
		}
	}
	for _, ignored := range []event.Address{subAddr, otherAgentAddr, foreignPrefixAddr} {
		if got, ok := coldRouter.Target(ignored); ok {
			t.Fatalf("Prewarm unexpectedly bound %v -> %q", ignored, got)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"prewarm-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	root := t.TempDir()
	configPath := filepath.Join(root, "tagent.yaml")
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"prompt_dir: " + root + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + server.URL + "/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  user:\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n" +
		"app:\n" +
		"  wechat:\n" +
		"    config_dir: " + filepath.Join(root, "wx") + "\n" +
		"    token_file: token.json\n" +
		"    context_token_dir: " + filepath.Join(root, "ctx") + "\n" +
		"    workspace_dir: " + filepath.Join(root, "ws") + "\n"
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := loadWechatConfig(configPath)
	if err != nil {
		t.Fatalf("loadWechatConfig: %v", err)
	}
	app1, err := newWechatApp(cfg, newApprovalGateway(nil))
	if err != nil {
		t.Fatalf("newWechatApp 1: %v", err)
	}
	host1, err := assembly.Boot(configPath, app1.options()...)
	if err != nil {
		t.Fatalf("Boot 1: %v", err)
	}
	if err := app1.prepare(); err != nil {
		t.Fatalf("prepare 1: %v", err)
	}
	channel1 := newFakeChannel()
	bindChannel(app1.host, channel1, cfg.App.Wechat)
	app1.host.invoke = func(ctx context.Context, req assembly.InvokeRequest) (bool, error) {
		turn, err := host1.Invoke(ctx, req)
		if err != nil {
			return false, err
		}
		return turn.Terminal == tagentmodel.KindFailed, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	specialChat := "wx/room:42?tag=cn"
	addr, err := app1.host.Drive(ctx, inboundMessage{ChatID: specialChat, Text: "hello"})
	if err != nil {
		t.Fatalf("Drive 1: %v", err)
	}
	if err := host1.Close(ctx); err != nil {
		t.Fatalf("Close 1: %v", err)
	}

	app2, err := newWechatApp(cfg, newApprovalGateway(nil))
	if err != nil {
		t.Fatalf("newWechatApp 2: %v", err)
	}
	host2, err := assembly.Boot(configPath, app2.options()...)
	if err != nil {
		t.Fatalf("Boot 2: %v", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()
		_ = host2.Close(closeCtx)
	}()
	app2.host.router.Prewarm(host2.Run().ActiveSessions(""))
	if got, ok := app2.host.router.Target(addr); !ok || got != specialChat {
		t.Fatalf("cold-boot Target(%v) = (%q, %v), want %q", addr, got, ok, specialChat)
	}
}

// TestStaticHostOpsSceneFiltersByAgentName checks opsScene reads recent events by exact AgentID in descending time order without partition hashing.
func TestStaticHostOpsSceneFiltersByAgentName(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_SESSION_ID", "ops-scene-test")

	if _, err := fetchWALTail(context.Background(), opsScene(nil), "user", 4); !errors.Is(err, errSceneUnwired) {
		t.Fatalf("opsScene(nil) err = %v, want errSceneUnwired", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"scene-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"scene-ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	root := t.TempDir()
	configPath := filepath.Join(root, "tagent.yaml")
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"prompt_dir: " + root + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + server.URL + "/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  user:\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n" +
		"  other:\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n"
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	host, err := assembly.Boot(configPath)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()
		_ = host.Close(closeCtx)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-user-1",
		Address:      event.Address{AgentID: "user", SessionID: "ops-scene-test:user:c1"},
		Input:        []tagentmodel.Message{{Role: tagentmodel.RoleUser, Content: "hi user"}},
	}); err != nil {
		t.Fatalf("Invoke user: %v", err)
	}

	scene := opsScene(host)
	refs, err := fetchWALTail(ctx, scene, "user", 2)
	if err != nil {
		t.Fatalf("fetchWALTail(user): %v", err)
	}
	if len(refs) == 0 || len(refs) > 2 {
		t.Fatalf("fetchWALTail(user) len = %d, want 1..2", len(refs))
	}
	for i := 1; i < len(refs); i++ {
		if refs[i-1].Timestamp < refs[i].Timestamp {
			t.Fatalf("refs not sorted descending: %+v", refs)
		}
	}
	otherRefs, err := fetchWALTail(ctx, scene, "other", 2)
	if err != nil {
		t.Fatalf("fetchWALTail(other): %v", err)
	}
	if len(otherRefs) != 0 {
		t.Fatalf("fetchWALTail(other) = %+v, want empty", otherRefs)
	}
}
