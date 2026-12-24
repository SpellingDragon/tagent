package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/task"
	tagentfile "github.com/SpellingDragon/tagent/tool/file"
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
		"  user:\n" +
		"    memory: { type: journal, path: " + root + " }\n" + extra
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
	if got := len(host.Run().SessionFacts(addr)); got == 0 {
		t.Fatalf("len(SessionFacts) = 0, want positive")
	}
	active := host.Run().ActiveSessions("user")
	if len(active) != 1 || active[0] != addr {
		t.Fatalf("ActiveSessions = %+v, want [%+v]", active, addr)
	}
	diag, err := host.Run().Diagnostics(ctx, query.ListFilter{Scope: query.AuthorizationScope{Agents: []event.AgentID{"user"}, Sessions: []event.Address{addr}}})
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
	extra := "    context_window: 32000\n" +
		"plugins:\n" +
		"  - compress\n" +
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
	report, err := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	if err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if !report.Drained {
		t.Fatalf("Close report not drained: %+v", report)
	}
}

type hostTamperingFactStore struct {
	durable.FactStore
	mu          sync.Mutex
	getByScope  map[durable.Scope]int
	corruptBody bool
}

func newHostTamperingFactStore(inner durable.FactStore) *hostTamperingFactStore {
	return &hostTamperingFactStore{
		FactStore:  inner,
		getByScope: map[durable.Scope]int{},
	}
}

func (s *hostTamperingFactStore) setCorruptBody(corrupt bool) {
	s.mu.Lock()
	s.corruptBody = corrupt
	s.mu.Unlock()
}

func (s *hostTamperingFactStore) getCount(scope durable.Scope) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getByScope[scope]
}

func (s *hostTamperingFactStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	s.mu.Lock()
	s.getByScope[scope]++
	corrupt := s.corruptBody
	s.mu.Unlock()
	rec, ok, err := s.FactStore.Get(ctx, scope, id)
	if err != nil || !ok {
		return rec, ok, err
	}
	if corrupt {
		tampered := append([]byte(nil), rec.Body...)
		tampered = append(tampered, '!')
		rec.Body = tampered
	}
	return rec, true, nil
}

type hostForgingMemoryIndex struct {
	indexed atomic.Int64
	hits    []search.IndexHit
}

func (idx *hostForgingMemoryIndex) Index(ctx context.Context, _ durable.Scope, _ durable.FactRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	idx.indexed.Add(1)
	return nil
}

func (idx *hostForgingMemoryIndex) Search(ctx context.Context, _ []durable.Scope, _ search.Query) ([]search.IndexHit, search.Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return append([]search.IndexHit(nil), idx.hits...), "", nil
}

// TestColdRestartSettlesUnsettledTaskAndReflowsNextTurn verifies cold boot settles orphan tasks as interrupted and reflows them on the next turn.
func TestColdRestartSettlesUnsettledTaskAndReflowsNextTurn(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	addr := event.Address{AgentID: "user", SessionID: "session-cold-orphan"}
	scope := durable.Session(addr)
	taskID := event.TaskID("task-orphan-boot")

	seedStore, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        dataDir,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("open seed store: %v", err)
	}
	admittedBody, err := task.EncodeAdmittedFact(taskID, task.Spec{
		TaskID: taskID,
		CallID: "call-orphan-boot",
		Source: addr,
		Target: addr,
	})
	if err != nil {
		_ = seedStore.Close()
		t.Fatalf("EncodeAdmittedFact: %v", err)
	}
	sum := sha256.Sum256(admittedBody)
	if _, err := seedStore.AppendCommitted(ctx, scope, durable.FactRecord{
		Header: durable.FactHeader{
			ID:            "evt-orphan-admit",
			Scope:         scope,
			Timestamp:     time.Now().UTC(),
			Type:          task.TaskRecordFactType,
			PayloadSHA256: hex.EncodeToString(sum[:]),
			BodyLen:       int64(len(admittedBody)),
			Summary:       "unsettled task before crash",
			Meta:          map[string]string{event.MetaKeyTaskID: string(taskID)},
		},
		Body: admittedBody,
	}); err != nil {
		_ = seedStore.Close()
		t.Fatalf("seed TaskAdmitted: %v", err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	var mu sync.Mutex
	var recordedReqs []scriptedRequest
	provider := newScriptedProvider(t)
	provider.decide = func(req scriptedRequest) (string, error) {
		mu.Lock()
		recordedReqs = append(recordedReqs, req)
		mu.Unlock()
		return symptomAssistantReply("acknowledged"), nil
	}

	cfgPath := filepath.Join(root, "tagent.yaml")
	doc := fmt.Sprintf(`entry: user
provider: local
model: model-cold
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  user:
    memory:
      type: journal
      path: data
`, provider.endpoint())
	writeHostDocumentFile(t, cfgPath, doc)

	host, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("cold restart Boot failed: %v", err)
	}

	diag, err := host.Run().Diagnostics(ctx, query.ListFilter{
		Scope: query.AuthorizationScope{Agents: []event.AgentID{"user"}, Sessions: []event.Address{addr}},
	})
	if err != nil {
		_ = host.Close(ctx)
		t.Fatalf("Diagnostics failed: %v", err)
	}
	foundRecovered := false
	for _, rec := range diag.Lifecycle.Recovered {
		if rec.TaskID == taskID && rec.Status == task.StatusInterrupted && rec.Recovered {
			foundRecovered = true
			break
		}
	}
	if !foundRecovered {
		_ = host.Close(ctx)
		t.Fatalf("Lifecycle.Recovered = %+v, want %s StatusInterrupted", diag.Lifecycle.Recovered, taskID)
	}

	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-after-crash-1",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "resume after restart"}},
	}); err != nil {
		_ = host.Close(ctx)
		t.Fatalf("first Invoke after crash failed: %v", err)
	}
	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-after-crash-2",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "follow-up turn"}},
	}); err != nil {
		_ = host.Close(ctx)
		t.Fatalf("second Invoke after crash failed: %v", err)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	mu.Lock()
	reqs := append([]scriptedRequest(nil), recordedReqs...)
	mu.Unlock()
	if len(reqs) < 2 {
		t.Fatalf("recorded model requests = %d, want >= 2", len(reqs))
	}
	firstSawReflow := atomicSymptomHasMessageContaining(reqs[0], "", string(taskID)) &&
		atomicSymptomHasMessageContaining(reqs[0], "", "interrupted")
	if !firstSawReflow {
		t.Errorf("first turn after cold boot did not receive interrupted task reflow for %s: %+v", taskID, reqs[0].Messages)
	}
	lastReq := reqs[len(reqs)-1]
	reflowMatches := 0
	for _, msg := range lastReq.Messages {
		if strings.Contains(msg.Content, string(taskID)) {
			reflowMatches++
		}
	}
	if reflowMatches != 1 {
		t.Errorf("subsequent turn carried %d messages mentioning %s, want 1 durable history reflow (no amnesia and no duplicate injection)", reflowMatches, taskID)
	}

	verifyStore, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        dataDir,
		WriteRights: false,
	})
	if err != nil {
		t.Fatalf("reopen store read-only: %v", err)
	}
	defer func() { _ = verifyStore.Close() }()
	records, err := verifyStore.Scan(ctx, durable.ScanQuery{Scope: scope, Types: []string{task.TaskRecordFactType}})
	if err != nil {
		t.Fatalf("scan task records: %v", err)
	}
	var settledCount, consumedCount int
	for _, rec := range records {
		fact, decErr := task.DecodeTaskFact(rec.Body)
		if decErr != nil {
			t.Fatalf("DecodeTaskFact(%s): %v", rec.Header.ID, decErr)
		}
		if fact.TaskID != taskID {
			continue
		}
		if fact.Transition == task.TransitionSettled && fact.Status == task.StatusInterrupted {
			settledCount++
		}
		if fact.Transition == task.TransitionConsumed {
			consumedCount++
		}
	}
	if settledCount != 1 || consumedCount != 1 {
		t.Errorf("durable task chain transitions = (settled=%d, consumed=%d), want (1, 1)", settledCount, consumedCount)
	}
	feedbacks, err := verifyStore.Scan(ctx, durable.ScanQuery{Scope: scope, Types: []string{event.TypeFeedback}})
	if err != nil {
		t.Fatalf("scan feedback records: %v", err)
	}
	reflowFacts := 0
	wantReflowKey := event.EventID("task-reflow-" + string(taskID))
	for _, rec := range feedbacks {
		if rec.Header.ID == wantReflowKey {
			reflowFacts++
		}
	}
	if reflowFacts != 1 {
		t.Errorf("durable %s feedback facts = %d, want 1", wantReflowKey, reflowFacts)
	}
}

// TestOpenPortsGuardFactStoreAndHydrateAuthorizedMemoryIndex verifies WithFactStore guarding and WithMemoryIndex authorized hydration end to end.
func TestOpenPortsGuardFactStoreAndHydrateAuthorizedMemoryIndex(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tamperStore := newHostTamperingFactStore(ledger.NewMemoryFactStore())
	mainAddr := event.Address{AgentID: "main", SessionID: "s-main"}
	secretAddr := event.Address{AgentID: "secret", SessionID: "s-secret"}
	mainScope := durable.Session(mainAddr)
	secretScope := durable.Session(secretAddr)

	mainRec := atomicSymptomEventFactRecord(t, mainScope, mainAddr, "evt-open-main", "AUTHORIZED_MAIN_FACT", time.Now().UTC())
	secretRec := atomicSymptomEventFactRecord(t, secretScope, secretAddr, "evt-open-secret", "FORBIDDEN_TENANT_SECRET", time.Now().UTC())
	if _, err := tamperStore.AppendCommitted(ctx, mainScope, mainRec); err != nil {
		t.Fatalf("seed main fact: %v", err)
	}
	if _, err := tamperStore.AppendCommitted(ctx, secretScope, secretRec); err != nil {
		t.Fatalf("seed secret fact: %v", err)
	}

	customIndex := &hostForgingMemoryIndex{
		hits: []search.IndexHit{
			{Scope: secretScope, EventID: "evt-open-secret", Score: 0.99},
			{Scope: mainScope, EventID: "evt-open-ghost", Score: 0.90},
			{Scope: mainScope, EventID: "evt-open-main", Score: 0.80},
		},
	}

	var mu sync.Mutex
	var cleanRecallOut string
	var tamperedRecallOut string
	provider := newScriptedProvider(t)
	provider.decide = func(req scriptedRequest) (string, error) {
		if atomicSymptomHasMessageContaining(req, "user", "query tampered") {
			if out, ok := atomicSymptomFindToolResult(req, "call-recall-tampered"); ok {
				mu.Lock()
				tamperedRecallOut = out
				mu.Unlock()
				return symptomAssistantReply("tampered-done"), nil
			}
			return symptomToolCallReply("call-recall-tampered", "recall_query", `{"text":"authorized"}`), nil
		}
		if out, ok := atomicSymptomFindToolResult(req, "call-recall-clean"); ok {
			mu.Lock()
			cleanRecallOut = out
			mu.Unlock()
			return symptomAssistantReply("clean-done"), nil
		}
		return symptomToolCallReply("call-recall-clean", "recall_query", `{"text":"authorized"}`), nil
	}

	mainNative := trpcopenai.New("model-open", trpcopenai.WithAPIKey("test-key"), trpcopenai.WithBaseURL(provider.endpoint()))
	secretNative := trpcopenai.New("model-open", trpcopenai.WithAPIKey("test-key"), trpcopenai.WithBaseURL(provider.endpoint()))
	decl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{
			{ID: "main", Model: "model-open", Tools: []config.ToolRef{{Name: "recall_query"}}},
			{ID: "secret", Model: "model-open"},
		},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		"main":   {Model: mainNative},
		"secret": {Model: secretNative},
	}, assembly.WithFactStore(tamperStore), assembly.WithMemoryIndex(customIndex))
	if err != nil {
		t.Fatalf("Assemble with custom ports failed: %v", err)
	}
	defer func() {
		_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	}()

	if _, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-open-clean",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "query clean"}},
	}); err != nil {
		t.Fatalf("Invoke clean failed: %v", err)
	}
	if customIndex.indexed.Load() == 0 {
		t.Errorf("custom MemoryIndex.Index received 0 committed facts")
	}

	tamperStore.setCorruptBody(true)
	if _, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-open-tampered",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "query tampered"}},
	}); err != nil {
		t.Fatalf("Invoke tampered failed: %v", err)
	}

	mu.Lock()
	gotClean := cleanRecallOut
	gotTampered := tamperedRecallOut
	mu.Unlock()

	if !strings.Contains(gotClean, "evt-open-main") {
		t.Errorf("clean recall_query result = %q, want evt-open-main", gotClean)
	}
	if strings.Contains(gotClean, "evt-open-secret") || strings.Contains(gotClean, "FORBIDDEN_TENANT_SECRET") {
		t.Errorf("clean recall_query leaked cross-tenant hit: %q", gotClean)
	}
	if strings.Contains(gotClean, "evt-open-ghost") {
		t.Errorf("clean recall_query retained ghost hit: %q", gotClean)
	}
	if got := tamperStore.getCount(secretScope); got != 0 {
		t.Errorf("unauthorized secretScope Get count = %d, want 0", got)
	}
	if strings.Contains(gotTampered, "AUTHORIZED_MAIN_FACT") || !strings.Contains(gotTampered, "failed integrity check") {
		t.Errorf("tampered FactStore body was not rejected fail-closed by GuardFactStore: %q", gotTampered)
	}
}

// TestDefaultSandboxGrantsZeroWriteToolsAndCompressPluginParamsWork verifies default zero-write file sandbox and compress plugin parameter migration.
func TestDefaultSandboxGrantsZeroWriteToolsAndCompressPluginParamsWork(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var mu sync.Mutex
	var observedTools []string
	provider := newScriptedProvider(t)
	provider.decide = func(req scriptedRequest) (string, error) {
		mu.Lock()
		observedTools = append([]string(nil), req.Tools...)
		mu.Unlock()
		return symptomAssistantReply("sandbox-ok"), nil
	}

	for _, writeTool := range []string{tagentfile.SaveFileToolName, tagentfile.ReplaceContentToolName} {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "tagent.yaml")
		doc := fmt.Sprintf(`entry: user
provider: local
model: model-sandbox
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
agents:
  user:
    tools:
      - %s
`, provider.endpoint(), writeTool)
		writeHostDocumentFile(t, cfgPath, doc)
		if _, err := assembly.Boot(cfgPath); !errors.Is(err, assembly.ErrDeclarationInvalid) {
			t.Errorf("Boot with %s without file.base_dir = %v, want ErrDeclarationInvalid", writeTool, err)
		}
	}

	roDir := t.TempDir()
	roReadRoot := filepath.Join(roDir, "readonly")
	if err := os.MkdirAll(roReadRoot, 0o755); err != nil {
		t.Fatalf("mkdir readonly root: %v", err)
	}
	roCfg := filepath.Join(roDir, "tagent.yaml")
	roDoc := fmt.Sprintf(`entry: user
provider: local
model: model-sandbox
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
plugins:
  - name: compress
    with:
      compress_threshold: 0.75
      keep_recent_tasks: 2
agents:
  user:
    context_window: 16000
    memory:
      type: journal
      path: data
    file:
      base_dir: readonly
    tools:
      - read_file
`, provider.endpoint())
	writeHostDocumentFile(t, roCfg, roDoc)

	host, err := assembly.Boot(roCfg, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("Boot read-only agent with compress plugin params failed: %v", err)
	}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-sandbox-ro",
		Address:      event.Address{AgentID: "user", SessionID: "session-sandbox"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "check tool surface"}},
	})
	if err != nil {
		_ = host.Close(ctx)
		t.Fatalf("Invoke read-only sandbox failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		_ = host.Close(ctx)
		t.Fatalf("read-only sandbox terminal = %v, want completed", turn.Terminal)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close read-only sandbox failed: %v", err)
	}

	mu.Lock()
	gotTools := append([]string(nil), observedTools...)
	mu.Unlock()
	if symptomContainsTool(gotTools, tagentfile.SaveFileToolName) || symptomContainsTool(gotTools, tagentfile.ReplaceContentToolName) {
		t.Errorf("read-only agent exposed write tools: %v", gotTools)
	}
	if !symptomContainsTool(gotTools, tagentfile.ReadFileToolName) {
		t.Errorf("agent with read_file missing read_file tool: %v", gotTools)
	}

	emptyTools, err := tagentfile.Tools(tagentfile.Options{})
	if err != nil {
		t.Fatalf("default file tools without base_dir failed: %v", err)
	}
	if len(emptyTools) != 0 {
		t.Errorf("default file surface without base_dir mounted %d tools, want 0", len(emptyTools))
	}
	readOnlyTools, err := tagentfile.Tools(tagentfile.Options{
		BaseDir: roReadRoot,
		Tools:   []string{tagentfile.ReadFileToolName},
	})
	if err != nil {
		t.Fatalf("read-only file tools failed: %v", err)
	}
	if len(readOnlyTools) != 1 || readOnlyTools[0].Declaration().Name != tagentfile.ReadFileToolName {
		t.Errorf("read-only file surface = %d tools, want only %s", len(readOnlyTools), tagentfile.ReadFileToolName)
	}
}
