package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	tagentmodel "github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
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
		"  - approval\n" +
		"agents:\n" +
		"  user: {}\n" +
		"storage: { type: journal, root: " + filepath.Join(root, "data") + " }\n" +
		"app:\n" +
		"  wechat:\n" +
		"    config_dir: " + filepath.Join(root, "wx") + "\n" +
		"    token_file: token.json\n" +
		"    context_token_dir: " + filepath.Join(root, "ctx") + "\n" +
		"    workspace_dir: " + filepath.Join(root, "ws") + "\n" +
		"    approval_enabled: true\n" +
		"    approval_ttl_minutes: 5\n" +
		"    approvers: [boss]\n"
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := loadWechatConfig(configPath)
	if err != nil {
		t.Fatalf("loadWechatConfig failed: %v", err)
	}
	if !cfg.Governance.Enabled || cfg.Governance.ApprovalTTLMinutes != 5 || len(cfg.App.Wechat.Approvers) != 1 {
		t.Fatalf("loaded approval config = %+v / %+v, want enabled ttl 5 with one approver", cfg.Governance, cfg.App.Wechat)
	}
	gateway := newApprovalGateway(cfg.Governance, cfg.App.Wechat.Approvers)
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
