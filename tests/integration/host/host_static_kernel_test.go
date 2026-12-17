package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/query"
	trpcopenai "trpc.group/trpc-go/trpc-agent-go/model/openai"
)

// hostDeliveryRecord is one outbound message a host sender observed.
type hostDeliveryRecord struct {
	target  event.Address
	content string
}

// hostRecordingSender records every outbound message and can fail sends by name.
type hostRecordingSender struct {
	mu   sync.Mutex
	sent []hostDeliveryRecord
	fail error
}

// Send records one outbound message or returns the configured failure.
func (s *hostRecordingSender) Send(ctx context.Context, target event.Address, content string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	s.sent = append(s.sent, hostDeliveryRecord{target: target, content: content})
	return nil
}

// delivered answers the recorded outbound messages as a copy the caller owns.
func (s *hostRecordingSender) delivered() []hostDeliveryRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]hostDeliveryRecord(nil), s.sent...)
}

// hostBootDocument writes one static host document over the temp root.
func hostBootDocument(t *testing.T, root, endpoint, extra string) string {
	t.Helper()
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + endpoint + "\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  user: {}\n" +
		"storage: { type: journal, root: " + root + " }\n" + extra
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write host document: %v", err)
	}
	return path
}

// TestHostStaticKernelBootInvokePersistAndClose drives one booted host through a full turn, durable restart and clean close.
func TestHostStaticKernelBootInvokePersistAndClose(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	provider := newScriptedProvider(t)
	root := t.TempDir()
	cfgPath := hostBootDocument(t, root, provider.endpoint(), "")
	sender := &hostRecordingSender{}
	host, err := assembly.Boot(cfgPath, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	addr := event.Address{AgentID: "user", SessionID: "host-static-session"}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "host-static-inv-1",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "hello static kernel"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("turn terminal = %v, want completed", turn.Terminal)
	}
	if got := sender.delivered(); len(got) == 0 || got[0].content != "ok" || got[0].target != addr {
		t.Fatalf("delivered = %+v, want one ok message for %+v", got, addr)
	}
	facts := host.Run().SessionFacts(addr)
	if len(facts) == 0 {
		t.Fatalf("session facts empty after invoke")
	}
	var inputKey event.EventID
	for _, fact := range facts {
		if fact.Type == event.TypeExternalInput {
			inputKey = fact.Key
			break
		}
	}
	if inputKey == "" {
		t.Fatalf("session facts carry no external input fact: %+v", facts)
	}
	if got := host.Run().CommittedFacts(); got == 0 {
		t.Fatalf("CommittedFacts = 0, want positive")
	}
	active := host.Run().ActiveSessions("user")
	if len(active) != 1 || active[0] != addr {
		t.Fatalf("ActiveSessions = %+v, want [%+v]", active, addr)
	}
	diag, err := host.Run().Diagnostics(ctx, query.ListFilter{Scope: query.AuthorizationScope{Agents: []event.AgentID{"user"}, Sessions: []event.Address{addr}}}, assembly.DiagnosticSwitches{})
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	if diag.Instance == "" {
		t.Fatalf("Diagnostics instance is empty")
	}
	if diag.Lifecycle.Closing {
		t.Fatalf("Diagnostics reports closing before close")
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	restarted, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("restart Boot failed: %v", err)
	}
	restored, err := restarted.Run().CommittedEvent(ctx, inputKey)
	if err != nil {
		t.Fatalf("CommittedEvent after restart failed: %v", err)
	}
	if restored.Key != inputKey || restored.Type != event.TypeExternalInput {
		t.Fatalf("restored event = %+v, want input fact %s", restored, inputKey)
	}
	if err := restarted.Close(ctx); err != nil {
		t.Fatalf("restarted Close failed: %v", err)
	}
	if _, err := host.Invoke(ctx, assembly.InvokeRequest{Address: addr, Input: []model.Message{{Role: model.RoleUser, Content: "closed"}}}); !errors.Is(err, assembly.ErrHostClosed) {
		t.Fatalf("Invoke on closed host error = %v, want ErrHostClosed", err)
	}
}

// TestHostRejectsInvalidInvokeRequestsNamesEveryRefusal checks the named refusals of the invocation entry.
func TestHostRejectsInvalidInvokeRequestsNamesEveryRefusal(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	provider := newScriptedProvider(t)
	root := t.TempDir()
	cfgPath := hostBootDocument(t, root, provider.endpoint(), "")
	host, err := assembly.Boot(cfgPath)
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	defer host.Close(ctx)
	input := []model.Message{{Role: model.RoleUser, Content: "hello"}}
	cases := []struct {
		name string
		req  assembly.InvokeRequest
		want error
	}{
		{name: "missing address", req: assembly.InvokeRequest{Input: input}, want: assembly.ErrHostAddressMissing},
		{name: "undeclared agent", req: assembly.InvokeRequest{Address: event.Address{AgentID: "ghost", SessionID: "s"}, Input: input}, want: assembly.ErrHostAgentUndeclared},
		{name: "missing input", req: assembly.InvokeRequest{Address: event.Address{AgentID: "user", SessionID: "s"}}, want: assembly.ErrHostInputMissing},
	}
	for _, tc := range cases {
		if _, err := host.Invoke(ctx, tc.req); !errors.Is(err, tc.want) {
			t.Errorf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestHostBootRefusesLegacyConfigWithoutCreatingWorkspace checks that removed old document fields refuse cleanly.
func TestHostBootRefusesLegacyConfigWithoutCreatingWorkspace(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	legacyFields := []string{
		"reload: { enabled: true }\n",
		"archive: { enabled: true }\n",
		"retention_windows: { days: 7 }\n",
		"config_watch: { interval: 5s }\n",
		"bogus_key: true\n",
	}
	for _, field := range legacyFields {
		root := t.TempDir()
		body := "entry: user\n" +
			"provider: local\n" +
			"model: model-entry\n" +
			"providers:\n" +
			"  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
			"agents:\n" +
			"  user: {}\n" + field
		path := filepath.Join(root, "tagent.yaml")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write legacy config: %v", err)
		}
		before, err := os.ReadDir(root)
		if err != nil {
			t.Fatalf("read root: %v", err)
		}
		_, err = assembly.Boot(path)
		if !errors.Is(err, config.ErrUnknownConfigKey) {
			t.Errorf("legacy field %q: Boot error = %v, want ErrUnknownConfigKey", strings.TrimSpace(field), err)
		}
		after, err := os.ReadDir(root)
		if err != nil {
			t.Fatalf("read root after refusal: %v", err)
		}
		if len(after) != len(before) {
			t.Errorf("legacy field %q: Boot left %d entries, want %d", strings.TrimSpace(field), len(after), len(before))
		}
	}
}

// TestHostBootsParameterizedModulesAndStoresDurably checks parameterized plugin mounts over a durable tier.
func TestHostBootsParameterizedModulesAndStoresDurably(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	provider := newScriptedProvider(t)
	root := t.TempDir()
	extra := "plugins:\n" +
		"  - name: compress\n" +
		"    with: { context_window: 32000 }\n" +
		"  - name: approval\n" +
		"    with: { ttl: 5m }\n" +
		"  - name: governance\n" +
		"    with:\n" +
		"      risk_rules:\n" +
		"        - { tool: skill_load, level: high, action: deny }\n"
	cfgPath := hostBootDocument(t, root, provider.endpoint(), extra)
	sender := &hostRecordingSender{}
	host, err := assembly.Boot(cfgPath, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot with parameterized modules failed: %v", err)
	}
	addr := event.Address{AgentID: "user", SessionID: "host-modules-session"}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "host-modules-inv",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "run modules"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("turn terminal = %v, want completed", turn.Terminal)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "sessions")); err != nil {
		t.Fatalf("single-layer sessions directory missing: %v", err)
	}
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("reopen durable fact store failed: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close reopened fact store failed: %v", err)
	}
}

// TestAssembleDirectlyDrivesTurnAndClosesCleanly checks the static Assemble entry without Boot.
func TestAssembleDirectlyDrivesTurnAndClosesCleanly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	provider := newScriptedProvider(t)
	native := trpcopenai.New("model-entry", trpcopenai.WithAPIKey("test-key"), trpcopenai.WithBaseURL(provider.endpoint()))
	decl := &config.Declaration{
		Entry:  "user",
		Agents: []config.AgentSpec{{ID: "user", Model: "model-entry"}},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		event.AgentID("user"): {Model: native},
	})
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}
	turn, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "assemble-direct-inv",
		Address:      event.Address{AgentID: "user", SessionID: "assemble-direct-session"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "direct assemble"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("turn terminal = %v, want completed", turn.Terminal)
	}
	report, err := run.Close(ctx, agent.CloseRequest{Deadline: time.Now().Add(5 * time.Second)})
	if err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if !report.Drained {
		t.Fatalf("Close report not drained: %+v", report)
	}
}
