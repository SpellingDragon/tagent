package main

import (
	"context"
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
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	tagentmodel "github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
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
	if handled, _, err := gateway.Resolve("boss", "approve "+shortDigest(req.ArgsDigest)); !handled || err != nil {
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
	digest := shortDigest(pending[0].ArgsDigest)
	if !channel.has("text", "boss", digest) {
		t.Fatalf("approver notices = %+v, want digest %s", channel.texts(), digest)
	}
	if err := gateway.NotifyPending(ctx); err != nil {
		t.Fatalf("repeat NotifyPending: %v", err)
	}
	noticeCount := 0
	for _, evt := range channel.texts() {
		if evt.Target == "boss" && strings.Contains(evt.Body, digest) {
			noticeCount++
		}
	}
	if noticeCount != 1 {
		t.Fatalf("approval notices for %s = %d, want 1 (idempotent)", digest, noticeCount)
	}

	if err := channel.emit(ctx, textMessage("boss", "approve "+digest)); err != nil {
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
	driveDone := make(chan error, 1)
	go func() {
		_, err := app.host.Drive(ctx, inboundMessage{ChatID: "chat-f", Text: "burst read"})
		driveDone <- err
	}()

	var digest string
	waitFor(t, "live pending fuse approval pushed while Drive blocks", func() bool {
		pending := host.Approvals().Pending()
		if len(pending) != 1 {
			return false
		}
		d := shortDigest(pending[0].ArgsDigest)
		if channel.has("text", "boss", d) {
			digest = d
			return true
		}
		return false
	})

	if err := channel.emit(ctx, textMessage("boss", "approve "+digest)); err != nil {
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
