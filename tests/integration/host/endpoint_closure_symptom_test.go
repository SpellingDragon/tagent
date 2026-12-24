package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

const symptomOrdinalType = "symptom.ordinal"

// symptomToolCallReply builds one OpenAI chat completion carrying a single tool call.
func symptomToolCallReply(callID, toolName, rawArgs string) string {
	encodedArgs, err := json.Marshal(rawArgs)
	if err != nil {
		panic("host: encode tool call arguments: " + err.Error())
	}
	return fmt.Sprintf(
		`{"id":%q,"object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"calling","tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%s}}]},"finish_reason":"tool_calls"}]}`,
		"resp-"+callID,
		callID,
		toolName,
		string(encodedArgs),
	)
}

// symptomAssistantReply builds one OpenAI chat completion carrying a terminal assistant message.
func symptomAssistantReply(text string) string {
	encoded, err := json.Marshal(text)
	if err != nil {
		panic("host: encode assistant reply: " + err.Error())
	}
	return fmt.Sprintf(
		`{"id":"resp-stop","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`,
		string(encoded),
	)
}

// symptomContainsTool reports whether tools includes target.
func symptomContainsTool(tools []string, target string) bool {
	for _, name := range tools {
		if name == target {
			return true
		}
	}
	return false
}

// symptomHasFactType reports whether facts includes at least one event of kind.
func symptomHasFactType(facts []event.Event, kind string) bool {
	for _, fact := range facts {
		if fact.Type == kind {
			return true
		}
	}
	return false
}

// symptomWaitAgentOutput polls SessionFacts until an agent output fact lands or deadline expires.
func symptomWaitAgentOutput(run *assembly.Run, addr event.Address, wait time.Duration) []event.Event {
	deadline := time.Now().Add(wait)
	for {
		facts := run.SessionFacts(addr)
		if symptomHasFactType(facts, event.TypeAgentOutput) || time.Now().After(deadline) {
			return facts
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// symptomStartMCPServer starts a minimal streamable HTTP JSON-RPC MCP endpoint for tools/list and tools/call.
func symptomStartMCPServer(t *testing.T) *httptest.Server {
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
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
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
				"serverInfo":      map[string]any{"name": "local-probe", "version": "1.0.0"},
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
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// symptomOrdinalConsumer folds ordered integer facts per session scope for checkpoint verification.
type symptomOrdinalConsumer struct {
	name         string
	yieldOnApply bool
	mu           sync.Mutex
	byScope      map[event.Address][]int
}

// newSymptomOrdinalConsumer constructs an ordinal stateful consumer.
func newSymptomOrdinalConsumer(name string, yieldOnApply bool) *symptomOrdinalConsumer {
	return &symptomOrdinalConsumer{
		name:         name,
		yieldOnApply: yieldOnApply,
		byScope:      map[event.Address][]int{},
	}
}

// Name reports the consumer registration name.
func (c *symptomOrdinalConsumer) Name() string { return c.name }

// Apply appends one ordinal business fact to the consumer scope list.
func (c *symptomOrdinalConsumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if record.Type != symptomOrdinalType {
		return nil
	}
	ordinal, err := strconv.Atoi(strings.TrimSpace(string(record.Body)))
	if err != nil {
		return err
	}
	if c.yieldOnApply {
		runtime.Gosched()
	}
	c.mu.Lock()
	c.byScope[scope] = append(c.byScope[scope], ordinal)
	c.mu.Unlock()
	if c.yieldOnApply {
		runtime.Gosched()
	}
	return nil
}

// Snapshot encodes the folded ordinal list of scope as JSON.
func (c *symptomOrdinalConsumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	items := append([]int(nil), c.byScope[scope]...)
	c.mu.Unlock()
	if items == nil {
		items = []int{}
	}
	return json.Marshal(struct {
		Items []int `json:"items"`
	}{Items: items})
}

// Restore replaces the folded ordinal list of scope from JSON data.
func (c *symptomOrdinalConsumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var payload struct {
		Items []int `json:"items"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}
	c.mu.Lock()
	c.byScope[scope] = append([]int(nil), payload.Items...)
	c.mu.Unlock()
	return nil
}

// items returns a copy of the folded ordinals for scope.
func (c *symptomOrdinalConsumer) items(scope event.Address) []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.byScope[scope]...)
}

// symptomOrdinalRecord builds one durable business record for ordinal in scope.
func symptomOrdinalRecord(scope durable.Scope, ordinal int) durable.FactRecord {
	body := []byte(strconv.Itoa(ordinal))
	sum := sha256.Sum256(body)
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:            event.EventID(fmt.Sprintf("ord-%d", ordinal)),
			Scope:         scope,
			Timestamp:     time.Now().UTC(),
			Type:          symptomOrdinalType,
			PayloadSHA256: hex.EncodeToString(sum[:]),
			BodyLen:       int64(len(body)),
			Summary:       fmt.Sprintf("ordinal %d", ordinal),
		},
		Body: body,
	}
}

// symptomSlowHTTPModel connects synchronously to a slow HTTP stream inside GenerateContent.
type symptomSlowHTTPModel struct {
	name string
	url  string
}

// Info reports the model descriptor.
func (m *symptomSlowHTTPModel) Info() model.Info { return model.Info{Name: m.name} }

// GenerateContent waits on the upstream HTTP response before returning the stream channel.
func (m *symptomSlowHTTPModel) GenerateContent(_ context.Context, _ *model.Request) (<-chan *model.Response, error) {
	resp, err := http.Get(m.url)
	if err != nil {
		return nil, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "released"}}},
		Done:    true,
	}
	close(ch)
	return ch, nil
}

// TestSymptomSubagentIsomorphicToolsAndObservation checks subagent tool surfaces, prompt file facts and session chains.
func TestSymptomSubagentIsomorphicToolsAndObservation(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	provider := newScriptedProvider(t)
	mcpServer := symptomStartMCPServer(t)
	root := t.TempDir()
	storeDir := filepath.Join(root, "journal-store")
	promptText := "action prompt guidance"
	promptPath := filepath.Join(root, "action_prompt.md")
	if err := os.WriteFile(promptPath, []byte(promptText), 0o644); err != nil {
		t.Fatalf("write action prompt file: %v", err)
	}

	var mu sync.Mutex
	var actionTools []string
	var knowledgeTools []string
	actionSeen := make(chan struct{})
	knowledgeSeen := make(chan struct{})
	dynamicSeen := make(chan struct{})
	var actionOnce, knowledgeOnce, dynamicOnce sync.Once

	provider.decide = func(request scriptedRequest) (string, error) {
		switch {
		case request.Model == "model-action":
			mu.Lock()
			actionTools = append([]string(nil), request.Tools...)
			mu.Unlock()
			actionOnce.Do(func() { close(actionSeen) })
			return symptomAssistantReply("action-finished"), nil
		case request.Model == "model-knowledge":
			mu.Lock()
			knowledgeTools = append([]string(nil), request.Tools...)
			mu.Unlock()
			knowledgeOnce.Do(func() { close(knowledgeSeen) })
			return symptomAssistantReply("knowledge-finished"), nil
		case scriptedInvocationInput(request) == "run dynamic probe":
			dynamicOnce.Do(func() { close(dynamicSeen) })
			return symptomAssistantReply("dynamic-finished"), nil
		case scriptedCarriesAgentTool(request, "action"):
			if !scriptedDelegatedTo(request, "action") {
				return symptomToolCallReply("call-action", "action", `{"input":"run action probe"}`), nil
			}
			if !scriptedDelegatedTo(request, "knowledge") {
				return symptomToolCallReply("call-knowledge", "knowledge", `{"input":"run knowledge probe"}`), nil
			}
			if !scriptedDelegatedTo(request, "call_subagent") {
				return symptomToolCallReply(
					"call-dynamic",
					"call_subagent",
					`{"name":"dynamic","description":"dynamic helper","prompt":"dynamic instruction","input":"run dynamic probe"}`,
				), nil
			}
			return symptomAssistantReply("main-finished"), nil
		default:
			return scriptedTerminalAnswer, nil
		}
	}

	doc := fmt.Sprintf(`entry: main
provider: local
model: model-main
prompt_dir: %q
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
mcp_servers:
  local-probe:
    transport: streamable-http
    url: %q
plugins:
  - telemetry
agents:
  main:
    model: model-main
    memory:
      type: journal
      path: %q
    tools:
      - { kind: agent, agent: action }
      - { kind: agent, agent: knowledge }
      - { kind: agent, agent: dynamic }
      - { kind: tool, id: call_subagent }
  action:
    model: model-action
    system_prompt:
      files: [action_prompt.md]
    tools:
      - { kind: tool, id: exec }
      - { kind: tool, id: mcp_call }
  knowledge:
    model: model-knowledge
    tools:
      - { kind: tool, id: mcp_discover }
  dynamic:
    model: model-main
`, root, provider.endpoint(), mcpServer.URL, storeDir)

	cfgPath := filepath.Join(root, "tagent.yaml")
	writeHostDocumentFile(t, cfgPath, doc)

	sender := &hostRecordingSender{}
	host, err := assembly.Boot(cfgPath, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	defer func() { _ = host.Close(ctx) }()

	mainAddr := event.Address{AgentID: "main", SessionID: "session-isomorphic"}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-isomorphic",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "coordinate subagents"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("main turn terminal = %v, want completed", turn.Terminal)
	}

	for name, ch := range map[string]<-chan struct{}{
		"action":    actionSeen,
		"knowledge": knowledgeSeen,
		"dynamic":   dynamicSeen,
	} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("subagent %s did not reach the provider", name)
		}
	}

	mainFacts := symptomWaitAgentOutput(host.Run(), mainAddr, 3*time.Second)
	actionFacts := symptomWaitAgentOutput(host.Run(), event.Address{AgentID: "action"}, 3*time.Second)
	knowledgeFacts := symptomWaitAgentOutput(host.Run(), event.Address{AgentID: "knowledge"}, 3*time.Second)
	dynamicFacts := symptomWaitAgentOutput(host.Run(), event.Address{AgentID: "dynamic"}, 3*time.Second)

	mu.Lock()
	gotActionTools := append([]string(nil), actionTools...)
	gotKnowledgeTools := append([]string(nil), knowledgeTools...)
	mu.Unlock()

	if !symptomContainsTool(gotActionTools, "exec_run") || !symptomContainsTool(gotActionTools, "mcp_call") {
		t.Errorf("action subagent tools = %v, want exec_run and mcp_call present", gotActionTools)
	}
	if !symptomContainsTool(gotKnowledgeTools, "mcp_discover") {
		t.Errorf("knowledge subagent tools = %v, want mcp_discover present", gotKnowledgeTools)
	}

	for label, facts := range map[string][]event.Event{
		"main":      mainFacts,
		"action":    actionFacts,
		"knowledge": knowledgeFacts,
		"dynamic":   dynamicFacts,
	} {
		if !symptomHasFactType(facts, event.TypeExternalInput) || !symptomHasFactType(facts, event.TypeAgentOutput) {
			t.Errorf("%s session facts = %+v, want both external_input and agent_output committed", label, facts)
		}
	}

	if len(actionFacts) > 0 && actionFacts[0].Message.Role == model.RoleSystem {
		t.Errorf("action session chain head = %+v, want no leading synthetic system message", actionFacts[0])
	}
	sum := sha256.Sum256([]byte(promptText))
	version := hex.EncodeToString(sum[:])
	header := "file " + strconv.Quote(promptPath) + " kind=prompt version=" + version
	description := header + "\n" + promptText
	expectedFileFact := event.FileFactFor("action", promptPath, "prompt", version, description)
	if committed, err := host.Run().CommittedEvent(ctx, expectedFileFact.ID); err != nil || committed.Type != event.TypeFileFact {
		t.Errorf("action prompt file_fact lookup = (%+v, %v), want committed file_fact %s", committed, err, expectedFileFact.ID)
	}
}

// TestSymptomCheckpointAtomicCutAndApprovalNoResurrection checks single-scope approval persistence and atomic checkpoint cuts.
func TestSymptomCheckpointAtomicCutAndApprovalNoResurrection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	approvalDir := filepath.Join(t.TempDir(), "approval-store")
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        approvalDir,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("OpenFactStore failed: %v", err)
	}

	approvals := approval.NewApprovalManager(time.Hour, approval.WithApprovalStore(store))
	counter := newSymptomOrdinalConsumer("ordinal-counter", false)
	coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{approvals, counter})
	if err != nil {
		t.Fatalf("NewConsumer failed: %v", err)
	}

	addr := event.Address{AgentID: "main", SessionID: "session-approval"}
	scope := durable.Session(addr)
	seedRecord := symptomOrdinalRecord(scope, 1)
	if _, err := store.AppendCommitted(ctx, scope, seedRecord); err != nil {
		t.Fatalf("AppendCommitted seed record failed: %v", err)
	}
	storedSeed, found, err := store.Get(ctx, scope, seedRecord.Header.ID)
	if err != nil || !found {
		t.Fatalf("Get seed record = (%v, %v), want found", found, err)
	}
	if err := coordinator.ApplyFact(ctx, scope, checkpoint.CommittedFactOf(storedSeed)); err != nil {
		t.Fatalf("ApplyFact seed record failed: %v", err)
	}

	callArgs := []byte(`{"cmd":"ls"}`)
	ticket, err := approvals.RequestIn(ctx, addr, "", "exec_run", callArgs, "high", "rule-exec", "need review")
	if err != nil {
		t.Fatalf("RequestIn failed: %v", err)
	}
	if _, err := coordinator.CheckpointScope(ctx, scope); err != nil {
		t.Fatalf("CheckpointScope failed: %v", err)
	}
	if _, err := approvals.Decide(ticket.ID, approval.ApprovalDenied, "operator"); err != nil {
		t.Fatalf("Decide denied failed: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close initial store failed: %v", err)
	}

	reopenedStore, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        approvalDir,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("Reopen FactStore failed: %v", err)
	}
	defer func() { _ = reopenedStore.Close() }()

	restoredApprovals := approval.NewApprovalManager(time.Hour, approval.WithApprovalStore(reopenedStore))
	restoredCounter := newSymptomOrdinalConsumer("ordinal-counter", false)
	restoredCoordinator, err := checkpoint.NewConsumer(reopenedStore, []plugin.StatefulConsumer{restoredApprovals, restoredCounter})
	if err != nil {
		t.Fatalf("NewConsumer restored failed: %v", err)
	}
	if err := restoredCoordinator.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll failed: %v", err)
	}

	lookedUp := restoredApprovals.Lookup("exec_run", approval.ArgsDigest(callArgs))
	if lookedUp == nil || lookedUp.Status != approval.ApprovalDenied {
		t.Errorf("restored approval status = %+v, want ApprovalDenied without resurrection", lookedUp)
	}
	if pending := restoredApprovals.Pending(); len(pending) != 0 {
		t.Errorf("restored Pending() = %+v, want empty slice", pending)
	}

	cutDir := filepath.Join(t.TempDir(), "atomic-cut-store")
	cutStore, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        cutDir,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("OpenFactStore for atomic cut failed: %v", err)
	}
	defer func() { _ = cutStore.Close() }()

	cutAddr := event.Address{AgentID: "main", SessionID: "session-atomic"}
	cutScope := durable.Session(cutAddr)
	alpha := newSymptomOrdinalConsumer("alpha", true)
	beta := newSymptomOrdinalConsumer("beta", false)
	cutCoordinator, err := checkpoint.NewConsumer(cutStore, []plugin.StatefulConsumer{alpha, beta})
	if err != nil {
		t.Fatalf("NewConsumer atomic cut failed: %v", err)
	}

	const totalWrites = 80
	const totalCheckpoints = 40
	var capturedSnapsMu sync.Mutex
	var capturedSnaps []durable.CheckpointSnapshot

	var wg sync.WaitGroup
	startGate := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-startGate
		for ordinal := 1; ordinal <= totalWrites; ordinal++ {
			rec := symptomOrdinalRecord(cutScope, ordinal)
			if _, err := cutStore.AppendCommitted(ctx, cutScope, rec); err != nil {
				t.Errorf("concurrent AppendCommitted(%d) failed: %v", ordinal, err)
				return
			}
			runtime.Gosched()
			stored, ok, err := cutStore.Get(ctx, cutScope, rec.Header.ID)
			if err != nil || !ok {
				t.Errorf("concurrent Get(%d) = (%v, %v)", ordinal, ok, err)
				return
			}
			if err := cutCoordinator.ApplyFact(ctx, cutScope, checkpoint.CommittedFactOf(stored)); err != nil {
				t.Errorf("concurrent ApplyFact(%d) failed: %v", ordinal, err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-startGate
		for snap := 0; snap < totalCheckpoints; snap++ {
			cpSnap, err := cutCoordinator.CheckpointScope(ctx, cutScope)
			if err != nil {
				t.Errorf("concurrent CheckpointScope(%d) failed: %v", snap, err)
				return
			}
			if cpSnap.CutSeq > 0 {
				capturedSnapsMu.Lock()
				capturedSnaps = append(capturedSnaps, cpSnap)
				capturedSnapsMu.Unlock()
			}
			runtime.Gosched()
		}
	}()
	close(startGate)
	wg.Wait()

	allRecords, err := cutStore.Scan(ctx, durable.ScanQuery{Scope: cutScope})
	if err != nil {
		t.Fatalf("Scan cutScope failed: %v", err)
	}
	sort.Slice(allRecords, func(i, j int) bool { return allRecords[i].Header.Seq < allRecords[j].Header.Seq })

	verifySnapshotCut := func(snap durable.CheckpointSnapshot, maxSeq int64) error {
		prefixStore := ledger.NewMemoryFactStore()
		defer func() { _ = prefixStore.Close() }()
		var prefix []durable.FactRecord
		wantCount := 0
		for _, rec := range allRecords {
			if rec.Header.Seq > maxSeq {
				break
			}
			copyRec := rec
			copyRec.Header.Seq = 0
			prefix = append(prefix, copyRec)
			if rec.Header.Type == symptomOrdinalType {
				wantCount++
			}
		}
		if len(prefix) > 0 {
			if _, err := prefixStore.AppendCommitted(ctx, cutScope, prefix...); err != nil {
				return fmt.Errorf("append prefix up to seq %d: %w", maxSeq, err)
			}
		}
		if len(snap.Payload) > 0 {
			if err := prefixStore.SaveCheckpoint(ctx, cutScope, snap.CutSeq, snap.Payload); err != nil {
				return fmt.Errorf("save snapshot at cut_seq %d: %w", snap.CutSeq, err)
			}
		}
		verifyAlpha := newSymptomOrdinalConsumer("alpha", false)
		verifyBeta := newSymptomOrdinalConsumer("beta", false)
		verifyCoordinator, err := checkpoint.NewConsumer(prefixStore, []plugin.StatefulConsumer{verifyAlpha, verifyBeta})
		if err != nil {
			return err
		}
		if err := verifyCoordinator.RestoreScope(ctx, cutScope); err != nil {
			return fmt.Errorf("restore prefix up to seq %d: %w", maxSeq, err)
		}
		gotAlpha := verifyAlpha.items(cutAddr)
		gotBeta := verifyBeta.items(cutAddr)
		want := make([]int, wantCount)
		for i := 0; i < wantCount; i++ {
			want[i] = i + 1
		}
		if !reflect.DeepEqual(gotAlpha, gotBeta) {
			return fmt.Errorf("at seq %d consumer skew: alpha=%v beta=%v", maxSeq, gotAlpha, gotBeta)
		}
		if !reflect.DeepEqual(gotAlpha, want) {
			return fmt.Errorf("at seq %d restored items=%v, want 1..%d", maxSeq, gotAlpha, wantCount)
		}
		return nil
	}

	fullMaxSeq := int64(0)
	if len(allRecords) > 0 {
		fullMaxSeq = allRecords[len(allRecords)-1].Header.Seq
	}
	for _, snap := range capturedSnaps {
		if err := verifySnapshotCut(snap, snap.CutSeq); err != nil {
			t.Errorf("atomic cut verification failed at cut_seq %d: %v", snap.CutSeq, err)
			break
		}
		if fullMaxSeq > snap.CutSeq {
			if err := verifySnapshotCut(snap, fullMaxSeq); err != nil {
				t.Errorf("tail replay verification failed from cut_seq %d to %d: %v", snap.CutSeq, fullMaxSeq, err)
				break
			}
		}
	}
	if fullMaxSeq > 0 {
		corruptSnap := durable.CheckpointSnapshot{CutSeq: fullMaxSeq, Payload: []byte("{corrupt")}
		if err := verifySnapshotCut(corruptSnap, fullMaxSeq); err != nil {
			t.Errorf("corrupt snapshot fallback replay failed: %v", err)
		}
	}
}

// TestSymptomThreeHooksHoldTicketAndZeroCompatAssembly checks removed section rejection, governance hold tickets and meditation firing.
func TestSymptomThreeHooksHoldTicketAndZeroCompatAssembly(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	provider := newScriptedProvider(t)

	retiredCases := []struct {
		name  string
		build func(storePath string) string
	}{
		{
			name: "top-level-storage",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
agents:
  main: {}
storage:
  type: journal
  root: %q
`, provider.endpoint(), storePath)
			},
		},
		{
			name: "top-level-governance",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
governance:
  risk_rules:
    - { tool: read_file, level: high }
agents:
  main:
    memory:
      type: journal
      path: %q
`, provider.endpoint(), storePath)
			},
		},
		{
			name: "agent-meditation-section",
			build: func(storePath string) string {
				return fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
agents:
  main:
    memory:
      type: journal
      path: %q
    meditation:
      enabled: true
      interval: 10m
`, provider.endpoint(), storePath)
			},
		},
	}

	for _, tc := range retiredCases {
		caseRoot := t.TempDir()
		storePath := filepath.Join(caseRoot, "uncreated-store")
		cfgPath := filepath.Join(caseRoot, "tagent.yaml")
		writeHostDocumentFile(t, cfgPath, tc.build(storePath))
		booted, err := assembly.Boot(cfgPath)
		if err == nil {
			_ = booted.Close(ctx)
			t.Errorf("%s: Boot accepted retired feature section without error", tc.name)
			continue
		}
		if _, statErr := os.Stat(storePath); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s: Boot created workspace directory %s despite refusal (stat err=%v)", tc.name, storePath, statErr)
		}
	}

	holdProvider := newScriptedProvider(t)
	holdProvider.decide = func(request scriptedRequest) (string, error) {
		for _, msg := range request.Messages {
			if msg.Role == "tool" {
				return symptomAssistantReply("hold-acknowledged"), nil
			}
		}
		return symptomToolCallReply("call-read", "read_file", `{"path":"note.txt"}`), nil
	}
	holdRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(holdRoot, "note.txt"), []byte("confidential"), 0o644); err != nil {
		t.Fatalf("write note.txt: %v", err)
	}
	holdDoc := fmt.Sprintf(`entry: main
provider: local
model: model-main
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
plugins:
  - name: governance
    with:
      risk_rules:
        - tool: read_file
          level: high
          action: hold
          reason: manual check
  - name: approval
agents:
  main:
    memory:
      type: journal
      path: %q
    file:
      base_dir: %q
    tools:
      - { kind: tool, id: read_file }
`, holdRoot, holdProvider.endpoint(), filepath.Join(holdRoot, "store"), holdRoot)
	holdCfgPath := filepath.Join(holdRoot, "tagent.yaml")
	writeHostDocumentFile(t, holdCfgPath, holdDoc)

	approvals := approval.NewApprovalManager(time.Hour)
	holdHost, err := assembly.Boot(holdCfgPath, assembly.WithApprovals(approvals), assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("Boot governance+approval host failed: %v", err)
	}
	_, err = holdHost.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-hold",
		Address:      event.Address{AgentID: "main", SessionID: "session-hold"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "read the note"}},
	})
	if err != nil {
		_ = holdHost.Close(ctx)
		t.Fatalf("Invoke under governance hold failed: %v", err)
	}
	if pending := approvals.Pending(); len(pending) != 1 {
		t.Errorf("governance hold + approval Pending() len = %d, want 1 actionable ticket", len(pending))
	}
	_ = holdHost.Close(ctx)

	medProvider := newScriptedProvider(t)
	medRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(medRoot, "reflect.md"), []byte("reflect summary"), 0o644); err != nil {
		t.Fatalf("write reflect.md: %v", err)
	}
	medDoc := fmt.Sprintf(`entry: main
provider: local
model: model-main
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
plugins:
  - name: meditation
    with:
      interval: 5ms
      min_gap: 1ms
      prompt_file: reflect.md
agents:
  main:
    memory:
      type: journal
      path: %q
`, medRoot, medProvider.endpoint(), filepath.Join(medRoot, "store"))
	medCfgPath := filepath.Join(medRoot, "tagent.yaml")
	writeHostDocumentFile(t, medCfgPath, medDoc)

	medHost, err := assembly.Boot(medCfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("Boot meditation host failed: %v", err)
	}
	if _, err := medHost.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-charge",
		Address:      event.Address{AgentID: "main", SessionID: "session-user"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "fresh external material for reflection"}},
	}); err != nil {
		_ = medHost.Close(ctx)
		t.Fatalf("Invoke user turn before reflection failed: %v", err)
	}

	reflectionAddr := event.Address{AgentID: "main", SessionID: "reflection"}
	var reflectionFacts []event.Event
	pollDeadline := time.Now().Add(300 * time.Millisecond)
	for {
		reflectionFacts = medHost.Run().SessionFacts(reflectionAddr)
		if len(reflectionFacts) > 0 || time.Now().After(pollDeadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(reflectionFacts) == 0 {
		t.Errorf("reflection session %+v produced 0 facts within 300ms, want active reflection turn", reflectionAddr)
	}
	_ = medHost.Close(ctx)
}

// TestSymptomGracefulCloseDrainsWithoutAbortingOrHanging checks in-budget turn completion and bounded close return on stuck streams.
func TestSymptomGracefulCloseDrainsWithoutAbortingOrHanging(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	drainProvider := newScriptedProvider(t)
	arrivedCh := make(chan struct{})
	var arrivedOnce sync.Once
	drainProvider.decide = func(request scriptedRequest) (string, error) {
		_ = request
		arrivedOnce.Do(func() { close(arrivedCh) })
		time.Sleep(120 * time.Millisecond)
		return symptomAssistantReply("drain-completed"), nil
	}

	drainRoot := t.TempDir()
	drainDoc := fmt.Sprintf(`entry: main
provider: local
model: model-main
providers:
  local: { provider: openai, api_endpoint: %q, api_key_env: TAGENT_TEST_API_KEY }
agents:
  main:
    memory:
      type: journal
      path: %q
`, drainProvider.endpoint(), filepath.Join(drainRoot, "store"))
	drainCfg := filepath.Join(drainRoot, "tagent.yaml")
	writeHostDocumentFile(t, drainCfg, drainDoc)

	sender := &hostRecordingSender{}
	drainHost, err := assembly.Boot(drainCfg, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot drain host failed: %v", err)
	}
	t.Cleanup(func() { _ = drainHost.Close(context.Background()) })

	type invokeOutcome struct {
		turn agent.Turn
		err  error
	}
	invokeResCh := make(chan invokeOutcome, 1)
	drainAddr := event.Address{AgentID: "main", SessionID: "session-drain"}
	go func() {
		turn, invokeErr := drainHost.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-drain",
			Address:      drainAddr,
			Input:        []model.Message{{Role: model.RoleUser, Content: "finish inside drain budget"}},
		})
		invokeResCh <- invokeOutcome{turn: turn, err: invokeErr}
	}()

	select {
	case <-arrivedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("in-flight turn did not reach provider")
	}

	report, err := drainHost.Quiesce(ctx, agent.CloseRequest{Timeout: time.Now().Add(2 * time.Second)})
	if err != nil {
		t.Errorf("Quiesce returned error: %v", err)
	}
	if !report.Drained {
		t.Errorf("Quiesce report.Drained = false, want true (%+v)", report)
	}
	outcome := <-invokeResCh
	if outcome.err != nil || outcome.turn.Terminal != model.KindCompleted {
		t.Errorf("in-flight Invoke outcome = (%+v, %v), want completed turn without cancellation", outcome.turn, outcome.err)
	}
	if delivered := sender.delivered(); len(delivered) != 1 || delivered[0].content != "drain-completed" {
		t.Errorf("delivered agent_output = %+v, want [drain-completed]", delivered)
	}

	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r
		enteredOnce.Do(func() { close(enteredCh) })
		<-releaseCh
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	native := &symptomSlowHTTPModel{name: "model-slow", url: slowServer.URL}
	decl := &config.Declaration{
		Entry:  "main",
		Agents: []config.AgentSpec{{ID: "main", Model: "model-slow"}},
	}
	slowRun, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		event.AgentID("main"): {Model: native},
	})
	if err != nil {
		releaseOnce.Do(func() { close(releaseCh) })
		slowServer.Close()
		t.Fatalf("Assemble slow run failed: %v", err)
	}

	slowInvokeDone := make(chan struct{})
	type closeOutcome struct {
		report agent.DrainReport
		err    error
	}
	doneCh := make(chan closeOutcome, 1)
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(releaseCh) })
		select {
		case <-slowInvokeDone:
		case <-time.After(2 * time.Second):
		}
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
		}
		slowServer.Close()
	})

	go func() {
		defer close(slowInvokeDone)
		_, _ = slowRun.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-slow",
			Address:      event.Address{AgentID: "main", SessionID: "session-slow"},
			Input:        []model.Message{{Role: model.RoleUser, Content: "stuck upstream stream"}},
		})
	}()

	select {
	case <-enteredCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("slow invocation did not enter upstream handler")
	}

	go func() {
		rep, closeErr := slowRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(50 * time.Millisecond)})
		doneCh <- closeOutcome{report: rep, err: closeErr}
	}()

	select {
	case res := <-doneCh:
		if res.err != nil {
			t.Errorf("Run.Close returned error on drain timeout: %v", res.err)
		}
		if res.report.Drained {
			t.Errorf("Run.Close report.Drained = true on stuck stream, want false (%+v)", res.report)
		}
	case <-time.After(450 * time.Millisecond):
		t.Errorf("Run.Close hung past its drain deadline")
	}
}
