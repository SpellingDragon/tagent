package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

type nopDeliverySender struct{}

func (nopDeliverySender) Send(context.Context, event.Address, string) error { return nil }

// TestLocalSmokeSymptomAcceptedSilent checks one accepted inbound mention drives one reply through the handler chain.
func TestLocalSmokeSymptomAcceptedSilent(t *testing.T) {
	rig := newRoutingRig(t)
	channel := newFakeChannel()
	gateway := newApprovalGateway([]string{"boss"})
	gateway.BindManager(approval.NewApprovalManager(0))
	cfg := WechatAppConfig{WorkspaceDir: t.TempDir()}
	typing := bindChannel(rig.host, channel, cfg)
	registerHandlers(rig.host, channel, gateway, cfg, typing)
	rig.then("accepted-answer")
	if err := channel.emit(context.Background(), textMessage("chat-a", "hello")); err != nil {
		t.Fatalf("emit inbound mention: %v", err)
	}
	waitFor(t, "the accepted answer", func() bool { return channel.has("text", "chat-a", "accepted-answer") })
	if got := rig.callCount(); got != 1 {
		t.Fatalf("accepted mention drove %d turns, want 1", got)
	}
}

// TestLocalSmokeSymptomSettledOnce checks a duplicate inbound mention settles as one turn.
func TestLocalSmokeSymptomSettledOnce(t *testing.T) {
	rig := newRoutingRig(t)
	channel := newFakeChannel()
	gateway := newApprovalGateway([]string{"boss"})
	gateway.BindManager(approval.NewApprovalManager(0))
	cfg := WechatAppConfig{WorkspaceDir: t.TempDir()}
	typing := bindChannel(rig.host, channel, cfg)
	registerHandlers(rig.host, channel, gateway, cfg, typing)
	rig.then("settled-answer")
	msg := textMessage("chat-b", "once")
	if err := channel.emit(context.Background(), msg); err != nil {
		t.Fatalf("emit first delivery: %v", err)
	}
	waitFor(t, "the settled answer", func() bool { return channel.has("text", "chat-b", "settled-answer") })
	if err := channel.emit(context.Background(), msg); err != nil {
		t.Fatalf("emit duplicate delivery: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := rig.callCount(); got != 1 {
		t.Fatalf("duplicate mention drove %d turns, want 1", got)
	}
}

// TestLocalSmokeSymptomFailureNotice checks a refused channel send surfaces a named error.
func TestLocalSmokeSymptomFailureNotice(t *testing.T) {
	rig := newRoutingRig(t)
	rig.out.failText = errors.New("channel down")
	rig.then("failed-answer")
	if _, err := rig.host.Drive(context.Background(), inboundMessage{ChatID: "chat-c", Text: "hello"}); err == nil {
		t.Fatalf("Drive succeeded while the channel refused the send")
	}
}

// TestLocalSmokeSymptomExecStateSilent checks an unknown approval ruling stays named and pending.
func TestLocalSmokeSymptomExecStateSilent(t *testing.T) {
	gateway := newApprovalGateway([]string{"boss"})
	gateway.BindManager(approval.NewApprovalManager(0))
	handled, _, err := gateway.Resolve("boss", "approve deadbeef")
	if !handled || !errors.Is(err, approval.ErrApprovalNotFound) {
		t.Fatalf("unknown ruling = (%v, %v), want ErrApprovalNotFound", handled, err)
	}
	if pending := gateway.Manager().Pending(); len(pending) != 0 {
		t.Fatalf("pending after unknown ruling = %+v, want none", pending)
	}
}

// TestLocalSmokeSymptomNoSendTool checks the host refuses a declaration naming the removed send tool.
func TestLocalSmokeSymptomNoSendTool(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	root := t.TempDir()
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  user:\n" +
		"    tools:\n" +
		"      - { kind: tool, id: send }\n"
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if _, err := assembly.Boot(path); !errors.Is(err, assembly.ErrUnknownHostTool) {
		t.Fatalf("Boot with removed send tool error = %v, want ErrUnknownHostTool", err)
	}
}

// TestLocalSmokeSymptomDeliveryHold checks a held delivery stands for review and a refusal settles it.
func TestLocalSmokeSymptomDeliveryHold(t *testing.T) {
	ctx := context.Background()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageMemory})
	if err != nil {
		t.Fatalf("open memory fact store: %v", err)
	}
	defer store.Close()
	consumer := delivery.NewConsumer(store, nopDeliverySender{})
	consumer.SubscribeFlow("user", &plugin.Flow{
		Delivery: func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
			return in, plugin.Hold("requires review", "approval", ""), nil
		},
	})
	payload := delivery.Delivery{
		ObligationID: "hold-1",
		Target:       event.Address{AgentID: "user", SessionID: "smoke-hold"},
		Content:      "held body",
	}
	if outcome, cause := consumer.Deliver(ctx, "hold-1", payload); outcome != delivery.OutcomeHeld {
		t.Fatalf("Deliver outcome = (%d, %q), want OutcomeHeld", outcome, cause)
	}
	if held := consumer.HeldDeliveries(); len(held) != 1 || held[0].ID != "hold-1" {
		t.Fatalf("HeldDeliveries = %+v, want hold-1", held)
	}
	if err := consumer.Refuse(ctx, "hold-1"); err != nil {
		t.Fatalf("Refuse failed: %v", err)
	}
	if held := consumer.HeldDeliveries(); len(held) != 0 {
		t.Fatalf("HeldDeliveries after refusal = %+v, want empty", held)
	}
	records, err := store.Scan(ctx, durable.ScanQuery{Scope: durable.Session(payload.Target), Types: []string{delivery.SettlementType}})
	if err != nil || len(records) == 0 || records[len(records)-1].Header.Meta[delivery.MetaState] != delivery.StateRefused {
		t.Fatalf("settlement records after refusal = (%+v, %v), want trailing state %q", records, err, delivery.StateRefused)
	}
}

// TestLocalSmokeSymptomBootDeployed checks a stored document boots the static kernel and completes one turn.
func TestLocalSmokeSymptomBootDeployed(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"smoke-boot-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"smoke-ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	root := t.TempDir()
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"prompt_dir: " + root + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + server.URL + "/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  user:\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n"
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	host, err := assembly.Boot(path)
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		Address: event.Address{AgentID: "user", SessionID: "smoke-boot-session"},
		Input:   []model.Message{{Role: model.RoleUser, Content: "boot smoke"}},
	})
	if err != nil || turn.Terminal != model.KindCompleted {
		t.Fatalf("Invoke = (%+v, %v), want completed", turn, err)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}

// TestLocalSmokeSymptomNoRecallTraceTool checks the host refuses a declaration naming recall_trace.
func TestLocalSmokeSymptomNoRecallTraceTool(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	root := t.TempDir()
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  user:\n" +
		"    tools:\n" +
		"      - recall_trace\n"
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if _, err := assembly.Boot(path); !errors.Is(err, assembly.ErrUnknownHostTool) {
		t.Fatalf("Boot with recall_trace error = %v, want ErrUnknownHostTool", err)
	}
}

// TestLocalSmokeSymptomNoTopLevelCompressParams checks strict decoding and Boot refuse compress parameters on agent blocks.
func TestLocalSmokeSymptomNoTopLevelCompressParams(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	cases := []struct {
		name string
		line string
	}{
		{name: "compress_threshold", line: "    compress_threshold: 0.8\n"},
		{name: "keep_recent_tasks", line: "    keep_recent_tasks: 2\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			body := "entry: user\n" +
				"provider: local\n" +
				"model: model-entry\n" +
				"providers:\n" +
				"  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
				"agents:\n" +
				"  user:\n" +
				tc.line
			path := filepath.Join(root, "tagent.yaml")
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatalf("write config: %v", err)
			}
			if _, err := config.LoadDeclaration(path); !errors.Is(err, config.ErrUnknownConfigKey) {
				t.Fatalf("LoadDeclaration(%s) error = %v, want config.ErrUnknownConfigKey", tc.name, err)
			}
			if _, err := assembly.Boot(path); !errors.Is(err, config.ErrUnknownConfigKey) {
				t.Fatalf("Boot(%s) error = %v, want config.ErrUnknownConfigKey", tc.name, err)
			}
		})
	}
}

// TestLocalSmokeSymptomRejectsRLSwapDir checks Boot refuses the unknown swap_dir parameter on the rl plugin.
func TestLocalSmokeSymptomRejectsRLSwapDir(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	root := t.TempDir()
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"plugins:\n" +
		"  - name: rl\n" +
		"    with:\n" +
		"      swap_dir: " + filepath.Join(root, "swap") + "\n" +
		"agents:\n" +
		"  user: {}\n"
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if _, err := assembly.Boot(path); !errors.Is(err, rl.ErrModuleParams) {
		t.Fatalf("Boot with rl swap_dir error = %v, want rl.ErrModuleParams", err)
	}
}

// TestLocalSmokeSymptomApprovalDedupEventPushAndStrictParse checks C09 approval dedup, OnPending push and strict parsing.
func TestLocalSmokeSymptomApprovalDedupEventPushAndStrictParse(t *testing.T) {
	ctx := context.Background()
	rig := newRoutingRig(t)
	channel := newFakeChannel()
	gateway := newApprovalGateway([]string{"boss"})
	manager := approval.NewApprovalManager(5 * time.Minute)
	gateway.SetContext(ctx)
	gateway.BindManager(manager)
	gateway.SetSender(channel)
	cfg := WechatAppConfig{WorkspaceDir: t.TempDir()}
	typing := bindChannel(rig.host, channel, cfg)
	registerHandlers(rig.host, channel, gateway, cfg, typing)

	req1, err := manager.RequestIn(ctx, event.Address{}, "appr-live-1111", "exec", []byte(`{"cmd":"ls"}`), "high", "r1", "need approval 1")
	if err != nil {
		t.Fatalf("register req1: %v", err)
	}
	waitFor(t, "OnPending pushes req1 without any polling loop", func() bool {
		return channel.has("text", "boss", req1.ID)
	})

	rig.then("chat-reply-for-phrase")
	phraseMsg := textMessage("boss", "同意 你的方案")
	phraseMsg.ClientID = "cid-phrase-1"
	if err := channel.emit(ctx, phraseMsg); err != nil {
		t.Fatalf("emit natural phrase: %v", err)
	}
	waitFor(t, "natural phrase routed to chat turn", func() bool {
		return channel.has("text", "boss", "chat-reply-for-phrase")
	})
	if got := manager.LookupByID(req1.ID); got == nil || got.Status != approval.ApprovalPending {
		t.Fatalf("natural phrase ruled pending approval: %+v", got)
	}

	rig.then("chat-reply-for-bare-agree")
	bareAgreeMsg := textMessage("boss", "同意")
	bareAgreeMsg.ClientID = "cid-bare-agree-1"
	if err := channel.emit(ctx, bareAgreeMsg); err != nil {
		t.Fatalf("emit bare 同意: %v", err)
	}
	waitFor(t, "bare 同意 routed to chat turn", func() bool {
		return channel.has("text", "boss", "chat-reply-for-bare-agree")
	})
	if got := manager.LookupByID(req1.ID); got == nil || got.Status != approval.ApprovalPending {
		t.Fatalf("bare 同意 ruled pending approval: %+v", got)
	}

	approveMsg := textMessage("boss", "批准")
	approveMsg.ClientID = "cid-approve-1"
	if err := channel.emit(ctx, approveMsg); err != nil {
		t.Fatalf("emit first approve: %v", err)
	}
	if got := manager.LookupByID(req1.ID); got == nil || got.Status != approval.ApprovalApproved {
		t.Fatalf("req1 after strict approve = %+v, want approved", got)
	}

	req2, err := manager.RequestIn(ctx, event.Address{}, "appr-live-2222", "exec", []byte(`{"cmd":"pwd"}`), "high", "r2", "need approval 2")
	if err != nil {
		t.Fatalf("register req2: %v", err)
	}
	if err := channel.emit(ctx, approveMsg); err != nil {
		t.Fatalf("emit duplicate approve: %v", err)
	}
	if got := manager.LookupByID(req2.ID); got == nil || got.Status != approval.ApprovalPending {
		t.Fatalf("duplicate approve message bypassed dedup and ruled req2: %+v", got)
	}
}
