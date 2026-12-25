package host

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
	trpcopenai "trpc.group/trpc-go/trpc-agent-go/model/openai"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

// atomicSymptomSwitchSender records outbound sends and toggles transient refusal state.
type atomicSymptomSwitchSender struct {
	mu      sync.Mutex
	refuse  bool
	failErr error
	sent    []hostDeliveryRecord
}

func (s *atomicSymptomSwitchSender) setRefuse(refuse bool, err error) {
	s.mu.Lock()
	s.refuse = refuse
	s.failErr = err
	s.mu.Unlock()
}

func (s *atomicSymptomSwitchSender) Send(ctx context.Context, target event.Address, content string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse {
		if s.failErr != nil {
			return s.failErr
		}
		return errors.New("transient channel failure")
	}
	s.sent = append(s.sent, hostDeliveryRecord{target: target, content: content})
	return nil
}

func (s *atomicSymptomSwitchSender) successCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func (s *atomicSymptomSwitchSender) delivered() []hostDeliveryRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]hostDeliveryRecord(nil), s.sent...)
}

// atomicSymptomFailOnceSender refuses its first send attempt and accepts later attempts.
type atomicSymptomFailOnceSender struct {
	mu       sync.Mutex
	failures int
	sent     []hostDeliveryRecord
}

func (s *atomicSymptomFailOnceSender) Send(ctx context.Context, target event.Address, content string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failures > 0 {
		s.failures--
		return errors.New("transient first send error")
	}
	s.sent = append(s.sent, hostDeliveryRecord{target: target, content: content})
	return nil
}

func (s *atomicSymptomFailOnceSender) successCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

// atomicSymptomABAConsumer holds one boolean pending flag per session scope for ABA checkpoint checks.
type atomicSymptomABAConsumer struct {
	name    string
	mu      sync.Mutex
	pending map[event.Address]bool
}

func newAtomicSymptomABAConsumer(name string) *atomicSymptomABAConsumer {
	return &atomicSymptomABAConsumer{
		name:    name,
		pending: map[event.Address]bool{},
	}
}

func (c *atomicSymptomABAConsumer) Name() string { return c.name }

func (c *atomicSymptomABAConsumer) setPending(scope event.Address, active bool) {
	c.mu.Lock()
	c.pending[scope] = active
	c.mu.Unlock()
}

func (c *atomicSymptomABAConsumer) isPending(scope event.Address) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pending[scope]
}

func (c *atomicSymptomABAConsumer) Apply(ctx context.Context, _ event.Address, _ plugin.CommittedFact) error {
	return ctx.Err()
}

func (c *atomicSymptomABAConsumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	active := c.pending[scope]
	c.mu.Unlock()
	return json.Marshal(struct {
		Pending bool `json:"pending"`
	}{Pending: active})
}

func (c *atomicSymptomABAConsumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var payload struct {
		Pending bool `json:"pending"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}
	c.mu.Lock()
	c.pending[scope] = payload.Pending
	c.mu.Unlock()
	return nil
}

type atomicSymptomCheckpointBody struct {
	Version    int                        `json:"version"`
	CutSeq     int64                      `json:"cut_seq"`
	CutEventID event.EventID              `json:"cut_event_id"`
	Slices     map[string]json.RawMessage `json:"slices"`
}

type atomicSymptomDeliverySlice struct {
	Obligations []struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"obligations"`
}

func atomicSymptomReadScopeSummary(t *testing.T, ctx context.Context, root string, scope durable.Scope) (maxBizSeq int64, latestCkpSeq int64, latestCkp atomicSymptomCheckpointBody, hasCkp bool) {
	t.Helper()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        root,
		WriteRights: false,
	})
	if err != nil {
		t.Fatalf("open read-only tier at %s: %v", root, err)
	}
	defer func() { _ = tier.Close() }()
	records, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil {
		t.Fatalf("scan scope %s: %v", scope, err)
	}
	for _, rec := range records {
		if rec.Header.Seq > maxBizSeq {
			maxBizSeq = rec.Header.Seq
		}
	}
	snap, found, err := tier.Store.LoadCheckpoint(ctx, scope)
	if err != nil {
		t.Fatalf("load checkpoint for %s: %v", scope, err)
	}
	if found {
		hasCkp = true
		latestCkpSeq = snap.CutSeq
		if err := json.Unmarshal(snap.Payload, &latestCkp); err != nil {
			t.Fatalf("decode latest checkpoint for %s: %v", scope, err)
		}
	}
	return maxBizSeq, latestCkpSeq, latestCkp, hasCkp
}

func atomicSymptomMultiToolCallReply(calls [][3]string) string {
	type fnWire struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type callWire struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function fnWire `json:"function"`
	}
	items := make([]callWire, 0, len(calls))
	for _, c := range calls {
		items = append(items, callWire{
			ID:   c[0],
			Type: "function",
			Function: fnWire{
				Name:      c[1],
				Arguments: c[2],
			},
		})
	}
	rawCalls, err := json.Marshal(items)
	if err != nil {
		panic("host: marshal tool calls: " + err.Error())
	}
	return fmt.Sprintf(
		`{"id":"resp-multi","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"batch","tool_calls":%s},"finish_reason":"tool_calls"}]}`,
		string(rawCalls),
	)
}

func atomicSymptomAssistantReplyWithUsage(text string, promptTokens, completionTokens int) string {
	encoded, err := json.Marshal(text)
	if err != nil {
		panic("host: encode assistant reply with usage: " + err.Error())
	}
	return fmt.Sprintf(
		`{"id":"resp-usage","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}}`,
		string(encoded),
		promptTokens,
		completionTokens,
		promptTokens+completionTokens,
	)
}

// atomicSymptomTool implements trpctool.CallableTool for integration checks.
type atomicSymptomTool struct {
	name string
	run  func(ctx context.Context, args []byte) (any, error)
}

func (t *atomicSymptomTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{
		Name:        t.name,
		Description: "integration tool " + t.name,
		InputSchema: &trpctool.Schema{Type: "object"},
	}
}

func (t *atomicSymptomTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	return t.run(ctx, jsonArgs)
}

// atomicSymptomLogger captures framework log lines written through trpclog.Default.
type atomicSymptomLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *atomicSymptomLogger) add(line string) {
	l.mu.Lock()
	l.lines = append(l.lines, line)
	l.mu.Unlock()
}

func (l *atomicSymptomLogger) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func (l *atomicSymptomLogger) Debug(args ...any)                 { l.add(fmt.Sprint(args...)) }
func (l *atomicSymptomLogger) Debugf(format string, args ...any) { l.add(fmt.Sprintf(format, args...)) }
func (l *atomicSymptomLogger) Info(args ...any)                  { l.add(fmt.Sprint(args...)) }
func (l *atomicSymptomLogger) Infof(format string, args ...any)  { l.add(fmt.Sprintf(format, args...)) }
func (l *atomicSymptomLogger) Warn(args ...any)                  { l.add(fmt.Sprint(args...)) }
func (l *atomicSymptomLogger) Warnf(format string, args ...any)  { l.add(fmt.Sprintf(format, args...)) }
func (l *atomicSymptomLogger) Error(args ...any)                 { l.add(fmt.Sprint(args...)) }
func (l *atomicSymptomLogger) Errorf(format string, args ...any) { l.add(fmt.Sprintf(format, args...)) }
func (l *atomicSymptomLogger) Fatal(args ...any)                 { l.add(fmt.Sprint(args...)) }
func (l *atomicSymptomLogger) Fatalf(format string, args ...any) { l.add(fmt.Sprintf(format, args...)) }

// atomicSymptomCountingEmbedder computes deterministic unit vectors while counting invocations.
type atomicSymptomCountingEmbedder struct {
	calls atomic.Int64
}

func (e *atomicSymptomCountingEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.calls.Add(1)
	sum := sha256.Sum256([]byte(text))
	return []float32{
		1.0 + float32(sum[0])/255.0,
		1.0 + float32(sum[1])/255.0,
		1.0 + float32(sum[2])/255.0,
		1.0 + float32(sum[3])/255.0,
	}, nil
}

func atomicSymptomEventFactRecord(t *testing.T, scope durable.Scope, owner event.Address, id event.EventID, content string, ts time.Time) durable.FactRecord {
	t.Helper()
	evt := event.Event{
		Key:       id,
		Type:      event.TypeExternalInput,
		Timestamp: ts,
		Message:   model.Message{Role: model.RoleUser, Content: content},
		Meta:      map[string]string{event.MetaKeyEventSummary: content},
		Owner:     owner,
		Source:    owner,
		Target:    owner,
	}
	body, err := memory.BodyFromEvent(evt, "tagent.event.v1")
	if err != nil {
		t.Fatalf("BodyFromEvent(%s): %v", id, err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatalf("Encode(%s): %v", id, err)
	}
	sum := sha256.Sum256(encoded)
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:            id,
			Scope:         scope,
			Timestamp:     ts,
			Type:          evt.Type,
			PayloadSHA256: hex.EncodeToString(sum[:]),
			BodyLen:       int64(len(encoded)),
			Summary:       content,
			Meta:          evt.Meta,
		},
		Body: encoded,
	}
}

func atomicSymptomFindToolResult(req scriptedRequest, callID string) (string, bool) {
	for _, msg := range req.Messages {
		if msg.Role == "tool" && msg.ToolCallID == callID {
			return msg.Content, true
		}
	}
	return "", false
}

func atomicSymptomHasMessageContaining(req scriptedRequest, role, needle string) bool {
	for _, msg := range req.Messages {
		if (role == "" || msg.Role == role) && strings.Contains(msg.Content, needle) {
			return true
		}
	}
	return false
}

func atomicSymptomLastUserMessage(req scriptedRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			return req.Messages[i].Content
		}
	}
	return ""
}

// TestSymptomFencedCommitNoABAResurrectionAndZeroBodyColdBoot verifies fenced delivery commit watermarks and salted ABA checkpoints.
func TestSymptomFencedCommitNoABAResurrectionAndZeroBodyColdBoot(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	provider := newScriptedProvider(t)
	provider.decide = func(scriptedRequest) (string, error) {
		return symptomAssistantReply("fenced-delivery-reply"), nil
	}
	root := t.TempDir()
	cfgPath := filepath.Join(root, "tagent.yaml")
	doc := fmt.Sprintf(`entry: main
provider: local
model: model-fenced
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
plugins:
  - approval
  - name: delivery
    with:
      retry_limit: 5
      backoff_ms: 20
agents:
  main:
    memory:
      type: journal
      path: data
`, provider.endpoint())
	writeHostDocumentFile(t, cfgPath, doc)

	sender := &atomicSymptomFailOnceSender{failures: 1}
	host1, err := assembly.Boot(cfgPath, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot #1 failed: %v", err)
	}
	addr := event.Address{AgentID: "main", SessionID: "session-fenced-aba"}
	turn, err := host1.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-fenced-1",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "deliver once across restart"}},
	})
	if err != nil {
		_ = host1.Close(ctx)
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		_ = host1.Close(ctx)
		t.Fatalf("turn terminal = %v, want completed", turn.Terminal)
	}
	deadline := time.Now().Add(3 * time.Second)
	for sender.successCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := sender.successCount(); got != 1 {
		_ = host1.Close(ctx)
		t.Fatalf("sender successCount after retry = %d, want 1", got)
	}
	if err := host1.Close(ctx); err != nil {
		t.Fatalf("Close #1 failed: %v", err)
	}

	sessionScope := durable.Session(addr)
	dataDir := filepath.Join(root, "data")
	maxBizSeq, _, latestCkp, hasCkp := atomicSymptomReadScopeSummary(t, ctx, dataDir, sessionScope)
	if !hasCkp {
		t.Errorf("session %s has no shutdown checkpoint frame", sessionScope)
	} else if latestCkp.CutSeq < maxBizSeq {
		t.Errorf("shutdown checkpoint cut_seq = %d < max business fact seq = %d (delivery settlement bypassed fenced commit)", latestCkp.CutSeq, maxBizSeq)
	}

	host2, err := assembly.Boot(cfgPath, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot #2 failed: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	if got := sender.successCount(); got != 1 {
		t.Errorf("sender successCount after cold reboot = %d, want 1", got)
	}
	if err := host2.Close(ctx); err != nil {
		t.Fatalf("Close #2 failed: %v", err)
	}

	abaDir := t.TempDir()
	tier1, err := ledger.OpenTier(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        abaDir,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("open ABA tier #1: %v", err)
	}
	abaAddr := event.Address{AgentID: "main", SessionID: "session-aba-cycle"}
	abaScope := durable.Session(abaAddr)
	abaSender := &atomicSymptomSwitchSender{}
	dc1 := delivery.NewConsumer(tier1.Store, abaSender, delivery.WithBackoff(time.Millisecond))
	abaConsumer1 := newAtomicSymptomABAConsumer("aba_tracker")
	cp1, err := checkpoint.NewConsumer(tier1.Store, []plugin.StatefulConsumer{dc1, abaConsumer1})
	if err != nil {
		_ = tier1.Close()
		t.Fatalf("new ABA checkpoint consumer #1: %v", err)
	}
	seedRec := atomicSymptomEventFactRecord(t, abaScope, abaAddr, "evt-aba-seed", "seed fact", time.Now().UTC())
	if _, err := cp1.CommitFact(ctx, abaScope, seedRec); err != nil {
		_ = tier1.Close()
		t.Fatalf("CommitFact seed: %v", err)
	}

	ckpA, err := cp1.CheckpointScope(ctx, abaScope)
	if err != nil {
		_ = tier1.Close()
		t.Fatalf("CheckpointScope A: %v", err)
	}

	abaSender.setRefuse(true, errors.New("temporary downstream failure"))
	abaConsumer1.setPending(abaAddr, true)
	_, _ = dc1.Deliver(ctx, "ob-aba-1", plugin.DeliveryPayload{
		ObligationID: "ob-aba-1",
		Target:       abaAddr,
		Content:      "aba message",
	})
	ckpB, err := cp1.CheckpointScope(ctx, abaScope)
	if err != nil {
		_ = tier1.Close()
		t.Fatalf("CheckpointScope B: %v", err)
	}

	abaSender.setRefuse(false, nil)
	if _, err := dc1.RunDueRetries(ctx, time.Now().Add(time.Minute)); err != nil {
		_ = tier1.Close()
		t.Fatalf("RunDueRetries: %v", err)
	}
	if got := abaSender.successCount(); got != 1 {
		_ = tier1.Close()
		t.Fatalf("ABA sender successCount after settle = %d, want 1", got)
	}
	abaConsumer1.setPending(abaAddr, false)
	ckpAPrime, err := cp1.CheckpointScope(ctx, abaScope)
	if err != nil {
		_ = tier1.Close()
		t.Fatalf("CheckpointScope A': %v", err)
	}
	if err := tier1.Close(); err != nil {
		t.Fatalf("close ABA tier #1: %v", err)
	}

	if ckpAPrime.CutSeq < ckpB.CutSeq || ckpAPrime.CutSeq < ckpA.CutSeq || string(ckpAPrime.Payload) == string(ckpB.Payload) {
		t.Errorf("ABA return-to-A checkpoint did not replace B snapshot: A_cut=%d B_cut=%d A'_cut=%d",
			ckpA.CutSeq, ckpB.CutSeq, ckpAPrime.CutSeq)
	}

	_, _, latestABACkp, hasABACkp := atomicSymptomReadScopeSummary(t, ctx, abaDir, abaScope)
	if !hasABACkp {
		t.Fatalf("ABA scope missing latest checkpoint")
	}
	var delSlice atomicSymptomDeliverySlice
	if err := json.Unmarshal(latestABACkp.Slices[delivery.ConsumerName], &delSlice); err != nil {
		t.Fatalf("decode delivery slice from latest ABA checkpoint: %v", err)
	}
	if len(delSlice.Obligations) != 0 {
		t.Errorf("latest ABA checkpoint delivery slice still retains settled obligations: %+v", delSlice.Obligations)
	}

	tier2, err := ledger.OpenTier(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        abaDir,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("open ABA tier #2: %v", err)
	}
	defer func() { _ = tier2.Close() }()
	dc2 := delivery.NewConsumer(tier2.Store, abaSender, delivery.WithBackoff(time.Millisecond))
	abaConsumer2 := newAtomicSymptomABAConsumer("aba_tracker")
	cp2, err := checkpoint.NewConsumer(tier2.Store, []plugin.StatefulConsumer{dc2, abaConsumer2})
	if err != nil {
		t.Fatalf("new ABA checkpoint consumer #2: %v", err)
	}
	if err := cp2.RestoreScope(ctx, abaScope); err != nil {
		t.Fatalf("RestoreScope #2: %v", err)
	}
	if abaConsumer2.isPending(abaAddr) {
		t.Errorf("ABA resurrection detected: aba_tracker restored pending=true from stale checkpoint B")
	}
	if _, err := dc2.RunDueRetries(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("RunDueRetries #2: %v", err)
	}
	if got := abaSender.successCount(); got != 1 {
		t.Errorf("ABA sender successCount after reboot = %d, want 1", got)
	}

	if err := tier2.Store.SaveCheckpoint(ctx, abaScope, ckpAPrime.CutSeq, []byte("{corrupt")); err != nil {
		t.Fatalf("poison ABA checkpoint snapshot: %v", err)
	}
	dc3 := delivery.NewConsumer(tier2.Store, abaSender, delivery.WithBackoff(time.Millisecond))
	abaConsumer3 := newAtomicSymptomABAConsumer("aba_tracker")
	cp3, err := checkpoint.NewConsumer(tier2.Store, []plugin.StatefulConsumer{dc3, abaConsumer3})
	if err != nil {
		t.Fatalf("new ABA checkpoint consumer #3: %v", err)
	}
	if err := cp3.RestoreScope(ctx, abaScope); err != nil {
		t.Fatalf("RestoreScope #3 after corrupt snapshot: %v", err)
	}
	if _, err := dc3.RunDueRetries(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("RunDueRetries #3: %v", err)
	}
	if got := abaSender.successCount(); got != 1 {
		t.Errorf("ABA sender successCount after corrupt-snapshot replay = %d, want 1", got)
	}
}

// TestSymptomAtomicConfigSingleAnchorReadRootsAndBorrowedMCP verifies baseDir anchoring, multi-root read_file, skill_dirs and borrowed MCP survival.
func TestSymptomAtomicConfigSingleAnchorReadRootsAndBorrowedMCP(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cfgDir := t.TempDir()
	extraReadRoot := t.TempDir()
	otherCwd := t.TempDir()

	promptPath := filepath.Join(cfgDir, "resources", "prompts", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(promptPath), 0o755); err != nil {
		t.Fatalf("mkdir prompt dir: %v", err)
	}
	if err := os.WriteFile(promptPath, []byte("ANCHOR-SYSTEM-PROMPT guidance\n"), 0o644); err != nil {
		t.Fatalf("write prompt file: %v", err)
	}

	skillPath := filepath.Join(cfgDir, "skills", "demo-skill", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	skillBody := "---\nname: demo-skill\ndescription: \"config-anchored demonstration skill\"\n---\n\n# Demo Skill\n"
	if err := os.WriteFile(skillPath, []byte(skillBody), 0o644); err != nil {
		t.Fatalf("write skill file: %v", err)
	}

	outsideFile := filepath.Join(extraReadRoot, "outside_doc.txt")
	if err := os.WriteFile(outsideFile, []byte("MULTI-ROOT-SECRET-OK\n"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	mcpServer := symptomStartMCPServer(t)
	provider := newScriptedProvider(t)

	var (
		mu             sync.Mutex
		sawAnchor      bool
		readFileOut    string
		skillSearchOut string
		mcpCallOut     string
		subagentRan    bool
		subagentNotice bool
	)
	subagentNoticeCh := make(chan struct{})
	var noticeOnce sync.Once

	readFileArgs, err := json.Marshal(map[string]any{"file_name": outsideFile})
	if err != nil {
		t.Fatalf("marshal read_file args: %v", err)
	}

	provider.decide = func(req scriptedRequest) (string, error) {
		if atomicSymptomHasMessageContaining(req, "user", "subagent mcp probe") {
			mu.Lock()
			subagentRan = true
			mu.Unlock()
			return symptomAssistantReply("subagent-mcp-done"), nil
		}

		if atomicSymptomHasMessageContaining(req, "system", "ANCHOR-SYSTEM-PROMPT") {
			mu.Lock()
			sawAnchor = true
			mu.Unlock()
		}

		if atomicSymptomHasMessageContaining(req, "user", "call shared mcp now") {
			if res, ok := atomicSymptomFindToolResult(req, "call-mcp-after-subagent"); ok {
				mu.Lock()
				mcpCallOut = res
				mu.Unlock()
				return symptomAssistantReply("phase2-mcp-ok"), nil
			}
			return symptomToolCallReply(
				"call-mcp-after-subagent",
				"mcp_call",
				`{"server":"shared_mcp","tool":"probe_echo","args":{"text":"ping"}}`,
			), nil
		}

		mu.Lock()
		ranSub := subagentRan
		mu.Unlock()
		if atomicSymptomHasMessageContaining(req, "", "subagent-mcp-done") || (ranSub && atomicSymptomHasMessageContaining(req, "user", "mcp_borrower")) {
			mu.Lock()
			subagentNotice = true
			mu.Unlock()
			noticeOnce.Do(func() { close(subagentNoticeCh) })
			return symptomAssistantReply("subagent-completion-acked"), nil
		}

		if res, ok := atomicSymptomFindToolResult(req, "call-read-outside"); ok {
			mu.Lock()
			readFileOut = res
			mu.Unlock()
		} else {
			return symptomToolCallReply("call-read-outside", "read_file", string(readFileArgs)), nil
		}

		if res, ok := atomicSymptomFindToolResult(req, "call-skill-search"); ok {
			mu.Lock()
			skillSearchOut = res
			mu.Unlock()
		} else {
			return symptomToolCallReply("call-skill-search", "skill_search", `{"query":"demo"}`), nil
		}

		if _, ok := atomicSymptomFindToolResult(req, "call-dynamic-mcp"); !ok {
			return symptomToolCallReply(
				"call-dynamic-mcp",
				"call_subagent",
				`{"name":"mcp_borrower","description":"borrows shared mcp","prompt":"complete briefly","mcp":["shared_mcp"],"input":"subagent mcp probe"}`,
			), nil
		}
		return symptomAssistantReply("phase1-complete"), nil
	}

	cfgPath := filepath.Join(cfgDir, "tagent.yaml")
	doc := fmt.Sprintf(`entry: main
provider: local
model: model-atomic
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
agents:
  main:
    system_prompt:
      files: [AGENTS.md]
    skill_dirs: [skills]
    context_window: 4000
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
      - { agent: mcp_borrower }
  mcp_borrower:
    memory:
      type: journal
      path: data
    tools:
      - mcp_call
`, provider.endpoint(), mcpServer.URL)
	writeHostDocumentFile(t, cfgPath, doc)

	origCwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(otherCwd); err != nil {
		t.Fatalf("chdir to otherCwd: %v", err)
	}
	defer func() { _ = os.Chdir(origCwd) }()

	booted, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("Boot from unrelated CWD failed: %v", err)
	}
	defer func() { _ = booted.Close(ctx) }()

	mainAddr := event.Address{AgentID: "main", SessionID: "session-atomic"}
	turn1, err := booted.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-atomic-1",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "run atomic checks"}},
	})
	if err != nil {
		t.Fatalf("Invoke #1 failed: %v", err)
	}
	if turn1.Terminal != model.KindCompleted {
		t.Fatalf("Invoke #1 terminal = %v, want completed", turn1.Terminal)
	}

	select {
	case <-subagentNoticeCh:
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for dynamic subagent completion backflow")
	}

	turn2, err := booted.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-atomic-2",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "call shared mcp now"}},
	})
	if err != nil {
		t.Fatalf("Invoke #2 failed: %v", err)
	}
	if turn2.Terminal != model.KindCompleted {
		t.Fatalf("Invoke #2 terminal = %v, want completed", turn2.Terminal)
	}

	mu.Lock()
	gotAnchor := sawAnchor
	gotRead := readFileOut
	gotSkill := skillSearchOut
	gotMCP := mcpCallOut
	gotSub := subagentRan
	gotNotice := subagentNotice
	mu.Unlock()

	if !gotAnchor {
		t.Errorf("system prompt did not contain ANCHOR-SYSTEM-PROMPT when booted from unrelated CWD")
	}
	if !strings.Contains(gotRead, "MULTI-ROOT-SECRET-OK") {
		t.Errorf("read_file for absolute outside path = %q, want MULTI-ROOT-SECRET-OK", gotRead)
	}
	if !strings.Contains(gotSkill, "demo-skill") {
		t.Errorf("skill_search result = %q, want demo-skill anchored to config dir", gotSkill)
	}
	if !gotSub || !gotNotice {
		t.Errorf("dynamic subagent execution flags = (ran=%v, notice=%v), want both true", gotSub, gotNotice)
	}
	if !strings.Contains(gotMCP, "probe-ok") {
		t.Errorf("main mcp_call after subagent borrowed shared_mcp = %q, want probe-ok", gotMCP)
	}
	if _, statErr := os.Stat(filepath.Join(otherCwd, "data")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("relative memory.path leaked into unrelated CWD %s", otherCwd)
	}
}

// TestSymptomVerdictLatticeOrderIndependentHoldAndSessionFuse verifies approval exposure, hold lattice, risk handling, and session fuse isolation.
func TestSymptomVerdictLatticeOrderIndependentHoldAndSessionFuse(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	provider := newScriptedProvider(t)
	root := t.TempDir()
	cfgPath := filepath.Join(root, "tagent.yaml")
	doc := fmt.Sprintf(`entry: main
provider: local
model: model-approval
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
plugins:
  - approval
agents:
  main:
    memory:
      type: journal
      path: data
`, provider.endpoint())
	writeHostDocumentFile(t, cfgPath, doc)

	bootedHost, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("Boot with plugins:[approval] failed: %v", err)
	}
	approvalsFace, hasHostApprovals := any(bootedHost).(interface {
		Approvals() *approval.ApprovalManager
	})
	if !hasHostApprovals || approvalsFace.Approvals() == nil {
		t.Errorf("Boot with YAML plugins:[approval] did not expose non-nil Host.Approvals() (implemented=%v)", hasHostApprovals)
	}
	if err := bootedHost.Close(ctx); err != nil {
		t.Fatalf("Close bootedHost failed: %v", err)
	}

	policy, err := governance.NewPolicy(governance.PolicyConfig{
		RiskRules: []governance.ToolRiskRule{
			{Tool: "critical_deny_op", Level: governance.RiskCritical, ID: "rule.critical.deny"},
			{Tool: "danger_op", Level: governance.RiskCritical, Action: "hold", ID: "rule.danger.hold", Reason: "critical hold"},
		},
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	probeAddr := event.Address{AgentID: "main", SessionID: "probe"}
	_, denyVerdict, err := policy.PreCall(ctx, plugin.CallPayload{
		Address:  probeAddr,
		ToolName: "critical_deny_op",
		Meta:     map[string]string{"risk": "low"},
	})
	if err != nil {
		t.Fatalf("policy.PreCall critical_deny_op: %v", err)
	}
	if denyVerdict.Kind != plugin.VerdictDeny {
		t.Errorf("Meta[risk]=low downgraded critical_deny_op verdict to %q, want deny", denyVerdict.Kind)
	}
	_, holdVerdict, err := policy.PreCall(ctx, plugin.CallPayload{
		Address:  probeAddr,
		ToolName: "danger_op",
		Meta:     map[string]string{"risk": "low"},
	})
	if err != nil {
		t.Fatalf("policy.PreCall danger_op: %v", err)
	}
	if holdVerdict.Kind != plugin.VerdictHold {
		t.Errorf("governance hold rule emitted verdict %q, want native hold", holdVerdict.Kind)
	}

	govProvider := newScriptedProvider(t)
	var dangerExecCount atomic.Int64
	var safeExecCount atomic.Int64

	dangerTool := &atomicSymptomTool{
		name: "danger_op",
		run: func(context.Context, []byte) (any, error) {
			dangerExecCount.Add(1)
			return "danger-executed", nil
		},
	}
	safeTool := &atomicSymptomTool{
		name: "safe_op",
		run: func(context.Context, []byte) (any, error) {
			safeExecCount.Add(1)
			return "safe-executed", nil
		},
	}

	govProvider.decide = func(req scriptedRequest) (string, error) {
		lastUser := atomicSymptomLastUserMessage(req)
		switch {
		case strings.Contains(lastUser, "trigger burst"):
			if _, ok := atomicSymptomFindToolResult(req, "burst-1"); ok {
				return symptomAssistantReply("burst-settled"), nil
			}
			return atomicSymptomMultiToolCallReply([][3]string{
				{"burst-1", "safe_op", `{"item":"same"}`},
				{"burst-2", "safe_op", `{"item":"same"}`},
				{"burst-3", "safe_op", `{"item":"same"}`},
			}), nil
		case strings.Contains(lastUser, "trigger danger reentry"):
			if _, ok := atomicSymptomFindToolResult(req, "call-danger-2"); ok {
				return symptomAssistantReply("danger-reentry-done"), nil
			}
			return symptomToolCallReply("call-danger-2", "danger_op", `{"target":"prod"}`), nil
		case strings.Contains(lastUser, "trigger danger hold"):
			if _, ok := atomicSymptomFindToolResult(req, "call-danger-1"); ok {
				return symptomAssistantReply("danger-held-done"), nil
			}
			return symptomToolCallReply("call-danger-1", "danger_op", `{"target":"prod"}`), nil
		default:
			return symptomAssistantReply("ok"), nil
		}
	}

	storeRoot := t.TempDir()
	decl := &config.Declaration{
		Entry: "main",
		Plugins: []config.PluginMount{
			{Name: "approval"},
		},
		Agents: []config.AgentSpec{
			{
				ID:                  "main",
				Model:               "model-gov",
				MaxCallsPerResponse: 2,
				Memory: config.MemorySpec{
					Type: string(ledger.StorageJournal),
					Path: storeRoot,
				},
				Plugins: []config.PluginMount{
					{
						Name: "governance",
						With: map[string]any{
							"risk_rules": []any{
								map[string]any{
									"tool":   "danger_op",
									"level":  "critical",
									"action": "hold",
									"rule":   "rule.danger.hold",
									"reason": "danger_op requires approval",
								},
							},
						},
					},
				},
			},
		},
	}
	nativeModel := trpcopenai.New("model-gov", trpcopenai.WithAPIKey("test-key"), trpcopenai.WithBaseURL(govProvider.endpoint()))
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		"main": {
			Model: nativeModel,
			Tools: []trpctool.CallableTool{dangerTool, safeTool},
		},
	}, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("Assemble layered approval+governance failed: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	addrA := event.Address{AgentID: "main", SessionID: "session-a"}
	addrB := event.Address{AgentID: "main", SessionID: "session-b"}

	turnHold, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-hold-1",
		Address:      addrA,
		Input:        []model.Message{{Role: model.RoleUser, Content: "trigger danger hold"}},
	})
	if err != nil {
		t.Fatalf("Invoke danger hold failed: %v", err)
	}
	if turnHold.Terminal != model.KindCompleted {
		t.Fatalf("turnHold terminal = %v, want completed", turnHold.Terminal)
	}
	if got := dangerExecCount.Load(); got != 0 {
		t.Errorf("danger_op ran %d times before approval, want 0", got)
	}

	var govFacts []event.Event
	for _, fact := range run.SessionFacts(addrA) {
		if fact.Type == event.TypeGovernance {
			govFacts = append(govFacts, fact)
		}
	}
	if len(govFacts) != 1 {
		t.Errorf("governance fact count on first hold = %d, want 1", len(govFacts))
	} else if got := govFacts[0].Meta["governance.verdict"]; got != string(plugin.VerdictHold) {
		t.Errorf("layered approval+governance verdict = %q, want %q", got, plugin.VerdictHold)
	}

	runApprovalsFace, hasRunApprovals := any(run).(interface {
		Approvals() *approval.ApprovalManager
	})
	if !hasRunApprovals || runApprovalsFace.Approvals() == nil {
		t.Fatalf("Run with layered plugins:[approval] did not expose non-nil Run.Approvals() (implemented=%v)", hasRunApprovals)
	}
	mgr := runApprovalsFace.Approvals()

	var dangerReqs []*approval.ApprovalRequest
	for _, req := range mgr.Pending() {
		if req.ToolName == "danger_op" && req.Address == addrA {
			dangerReqs = append(dangerReqs, req)
		}
	}
	if len(dangerReqs) != 1 {
		t.Fatalf("pending danger_op requests for %s = %d, want 1 (all=%+v)", addrA, len(dangerReqs), mgr.Pending())
	}
	if _, err := mgr.Decide(dangerReqs[0].ID, approval.ApprovalApproved, "tester"); err != nil {
		t.Fatalf("Decide approve danger_op: %v", err)
	}

	turnReentry, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-hold-2",
		Address:      addrA,
		Input:        []model.Message{{Role: model.RoleUser, Content: "trigger danger reentry"}},
	})
	if err != nil {
		t.Fatalf("Invoke danger reentry failed: %v", err)
	}
	if turnReentry.Terminal != model.KindCompleted {
		t.Fatalf("turnReentry terminal = %v, want completed", turnReentry.Terminal)
	}
	if got := dangerExecCount.Load(); got != 1 {
		t.Errorf("danger_op execution count after approval reentry = %d, want 1", got)
	}

	doneA := make(chan error, 1)
	doneB := make(chan error, 1)
	go func() {
		_, invokeErr := run.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-burst-a",
			Address:      addrA,
			Input:        []model.Message{{Role: model.RoleUser, Content: "trigger burst"}},
		})
		doneA <- invokeErr
	}()
	go func() {
		_, invokeErr := run.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-burst-b",
			Address:      addrB,
			Input:        []model.Message{{Role: model.RoleUser, Content: "trigger burst"}},
		})
		doneB <- invokeErr
	}()

	var batchA, batchB *approval.ApprovalRequest
	waitDeadline := time.Now().Add(5 * time.Second)
	for (batchA == nil || batchB == nil) && time.Now().Before(waitDeadline) {
		for _, req := range mgr.Pending() {
			if req.Address == addrA && req.ToolName != "danger_op" {
				batchA = req
			}
			if req.Address == addrB && req.ToolName != "danger_op" {
				batchB = req
			}
		}
		if batchA == nil || batchB == nil {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if batchA == nil || batchB == nil {
		t.Fatalf("expected two distinct session-scoped batch requests (batchA=%v, batchB=%v, pending=%+v)", batchA != nil, batchB != nil, mgr.Pending())
	}
	if batchA.ID == batchB.ID {
		t.Fatalf("session A and session B collided onto one shared batch request %s", batchA.ID)
	}

	if _, err := mgr.Decide(batchA.ID, approval.ApprovalApproved, "tester"); err != nil {
		t.Fatalf("approve batchA: %v", err)
	}
	select {
	case errA := <-doneA:
		if errA != nil {
			t.Fatalf("session A burst failed after approval: %v", errA)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("session A burst did not complete after approving batchA")
	}
	if got := safeExecCount.Load(); got != 3 {
		t.Errorf("safe_op count after approving session A only = %d, want 3", got)
	}

	select {
	case errB := <-doneB:
		t.Errorf("session B burst was released without its own approval (err=%v, safe_op count=%d)", errB, safeExecCount.Load())
	case <-time.After(450 * time.Millisecond):
	}

	if _, err := mgr.Decide(batchB.ID, approval.ApprovalDenied, "tester"); err != nil {
		t.Fatalf("deny batchB: %v", err)
	}
	select {
	case errB := <-doneB:
		if errB != nil {
			t.Fatalf("session B burst returned error after denial: %v", errB)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("session B burst did not settle after denying batchB")
	}
	if got := safeExecCount.Load(); got != 3 {
		t.Errorf("safe_op count after denying session B = %d, want 3", got)
	}
}

// TestSymptomMeditationDeliverToRLAttemptAndSinglePassTelemetry verifies meditation delivery, RL attempt records, and turn log formatting.
func TestSymptomMeditationDeliverToRLAttemptAndSinglePassTelemetry(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	capturedLog := &atomicSymptomLogger{}
	origLogger := trpclog.Default
	trpclog.Default = capturedLog
	defer func() { trpclog.Default = origLogger }()

	provider := newScriptedProvider(t)
	var (
		mu                          sync.Mutex
		reflectionSeen              bool
		reflectionSawDeliveryTarget bool
		abortedFirst                bool
	)
	reflectionCh := make(chan struct{})
	var reflectionOnce sync.Once

	provider.decide = func(req scriptedRequest) (string, error) {
		var combined strings.Builder
		for _, msg := range req.Messages {
			combined.WriteString(msg.Content)
			combined.WriteByte('\n')
		}
		allText := combined.String()

		if strings.Contains(allText, "[reflection]") || strings.Contains(allText, "last consumed reflection") || strings.Contains(allText, "delivery targets") {
			mu.Lock()
			reflectionSeen = true
			if strings.Contains(allText, "delivery targets") && strings.Contains(allText, "chat-1") {
				reflectionSawDeliveryTarget = true
			}
			mu.Unlock()
			reflectionOnce.Do(func() { close(reflectionCh) })
			return atomicSymptomAssistantReplyWithUsage("reflection-insight-summary", 10, 6), nil
		}

		if strings.Contains(allText, "canceled-turn-payload") && !strings.Contains(allText, "normal-turn-payload") {
			mu.Lock()
			abortedFirst = true
			mu.Unlock()
			return "", errors.New("upstream aborted before completion")
		}

		if strings.Contains(allText, "normal-turn-payload") {
			return atomicSymptomAssistantReplyWithUsage("normal-turn-reply", 14, 9), nil
		}
		return atomicSymptomAssistantReplyWithUsage("fallback-ok", 5, 3), nil
	}

	workDir := t.TempDir()
	cfgPath := filepath.Join(workDir, "tagent.yaml")
	doc := fmt.Sprintf(`entry: bot
provider: local
model: model-trio
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
plugins:
  - telemetry
  - rl
agents:
  bot:
    memory:
      type: journal
      path: data
    plugins:
      - name: meditation
        with:
          interval: 20ms
          min_gap: 0s
          deliver_to:
            - bot
`, provider.endpoint())
	writeHostDocumentFile(t, cfgPath, doc)

	sender := &hostRecordingSender{}
	host, err := assembly.Boot(cfgPath, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}

	chatAddr := event.Address{AgentID: "bot", SessionID: "chat-1"}
	_, _ = host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-canceled-1",
		Address:      chatAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "canceled-turn-payload"}},
	})

	turn2, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-normal-2",
		Address:      chatAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "normal-turn-payload"}},
	})
	if err != nil {
		_ = host.Close(ctx)
		t.Fatalf("Invoke #2 failed: %v", err)
	}
	if turn2.Terminal != model.KindCompleted {
		_ = host.Close(ctx)
		t.Fatalf("Invoke #2 terminal = %v, want completed", turn2.Terminal)
	}

	select {
	case <-reflectionCh:
	case <-time.After(6 * time.Second):
		_ = host.Close(ctx)
		t.Fatalf("timed out waiting for meditation reflection turn")
	}
	time.Sleep(150 * time.Millisecond)

	chatFactsBeforeClose := host.Run().SessionFacts(chatAddr)
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	mu.Lock()
	gotAborted := abortedFirst
	gotRefl := reflectionSeen
	gotReflTargets := reflectionSawDeliveryTarget
	mu.Unlock()
	if !gotAborted {
		t.Errorf("first aborted turn never reached model provider")
	}
	if !gotRefl {
		t.Errorf("meditation reflection turn never fired")
	}

	turnLogLines := 0
	unknownRoleLines := 0
	nonEmptyContentLines := 0
	for _, line := range capturedLog.snapshot() {
		if strings.Contains(line, "tagent: turn start") || strings.Contains(line, "tagent: turn end") {
			turnLogLines++
			if strings.Contains(line, "role=unknown") {
				unknownRoleLines++
			}
			if !strings.Contains(line, "content=empty") {
				nonEmptyContentLines++
			}
		}
	}
	if turnLogLines == 0 {
		t.Errorf("telemetry.LogObserver emitted no turn start/end log lines")
	}
	if unknownRoleLines > 0 {
		t.Errorf("telemetry.LogObserver emitted %d turn lines with role=unknown out of %d", unknownRoleLines, turnLogLines)
	}
	if nonEmptyContentLines == 0 {
		t.Errorf("telemetry.LogObserver emitted all %d turn lines with content=empty", turnLogLines)
	}

	deliveredToChatReflection := false
	for _, rec := range sender.delivered() {
		if rec.target.SessionID == "reflection" {
			t.Errorf("external sender received reflection session delivery: %+v", rec)
		}
		if rec.target == chatAddr && strings.Contains(rec.content, "reflection-insight-summary") {
			deliveredToChatReflection = true
		}
	}
	visibleInChatFacts := false
	for _, evt := range chatFactsBeforeClose {
		if strings.Contains(evt.Message.Content, "reflection-insight-summary") {
			visibleInChatFacts = true
			break
		}
	}
	if !gotReflTargets && !deliveredToChatReflection && !visibleInChatFacts {
		t.Errorf("meditation deliver_to did not surface active target session chat-1 or deliver reflection output")
	}

	rlRoot := filepath.Join(workDir, "rl")
	var attemptFiles []string
	var unexpectedFiles []string
	var generationDirs []string
	_ = filepath.WalkDir(rlRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), "gen-") {
				generationDirs = append(generationDirs, path)
			}
			return nil
		}
		if d.Name() == rl.SinkRecordsFile {
			attemptFiles = append(attemptFiles, path)
			return nil
		}
		unexpectedFiles = append(unexpectedFiles, path)
		return nil
	})
	if len(attemptFiles) == 0 {
		t.Fatalf("no %s found under %s", rl.SinkRecordsFile, rlRoot)
	}
	if len(generationDirs) != 0 {
		t.Errorf("RL single-stream capture created legacy generation dirs: %v", generationDirs)
	}
	if len(unexpectedFiles) != 0 {
		t.Errorf("RL single-stream capture left unexpected files under %s: %v", rlRoot, unexpectedFiles)
	}

	var (
		normalDecisionID event.DecisionID
		foundAttempt     bool
		decisionsByID    = map[event.DecisionID]rl.DecisionRecord{}
		observations     int
	)
	for _, path := range attemptFiles {
		f, openErr := os.Open(path)
		if openErr != nil {
			t.Errorf("open %s: %v", path, openErr)
			continue
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			rawLine := strings.TrimSpace(scanner.Text())
			if rawLine == "" {
				continue
			}
			line, parseErr := rl.ParseLine([]byte(rawLine))
			if parseErr != nil {
				t.Errorf("ParseLine(%s): %v", path, parseErr)
				continue
			}
			switch line.Kind {
			case rl.RecordKindAttempt:
				if line.Attempt != nil {
					hasNormalText := false
					for _, ch := range line.Attempt.Response.Choices {
						if strings.Contains(ch.Message.Content, "normal-turn-reply") {
							hasNormalText = true
						}
					}
					if hasNormalText || line.Attempt.Usage.TotalTokens > 0 {
						foundAttempt = true
						if hasNormalText || normalDecisionID == "" {
							normalDecisionID = line.Attempt.DecisionID
						}
					}
				}
			case rl.RecordKindDecision:
				if line.Decision != nil {
					decisionsByID[line.Decision.ID] = *line.Decision
				}
			case rl.RecordKindObservation:
				observations++
			}
		}
		if scanErr := scanner.Err(); scanErr != nil {
			t.Errorf("scan %s: %v", path, scanErr)
		}
		_ = f.Close()
	}

	if !foundAttempt {
		t.Errorf("RL %s contains no AttemptRecord with model output/usage", rl.SinkRecordsFile)
	}
	if normalDecisionID != "" {
		dec, ok := decisionsByID[normalDecisionID]
		if !ok {
			t.Errorf("no DecisionRecord associated with normal-turn AttemptRecord decision %q", normalDecisionID)
		} else {
			if dec.ModelView.Model == "" {
				t.Errorf("DecisionRecord %q carries empty lightweight ModelView.Model", normalDecisionID)
			}
			matchedNormalPayload := false
			for _, m := range dec.Messages {
				if strings.Contains(m.Content, "normal-turn-payload") {
					matchedNormalPayload = true
					break
				}
			}
			if !matchedNormalPayload {
				t.Errorf("DecisionRecord %q messages did not capture normal-turn-payload", normalDecisionID)
			}
		}
	}
	if observations == 0 {
		t.Errorf("RL %s captured zero chain observations", rl.SinkRecordsFile)
	}
}

// TestSymptomStoreSearcherAdmissionAboveCapacityAndOrderedDrain verifies StoreIndex caching, hydration and dirty scope drain.
func TestSymptomStoreSearcherAdmissionAboveCapacityAndOrderedDrain(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	searchDir := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        searchDir,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("open search tier: %v", err)
	}
	const seedCount = search.DefaultCandidateWindow
	const numSeedScopes = search.DefaultMaxCachedVectors / search.DefaultCandidateWindow
	workAddr := event.Address{AgentID: "work", SessionID: "active"}
	workScope := durable.Session(workAddr)
	baseTime := time.Now().UTC().Add(-time.Hour)

	seedScopes := make([]durable.Scope, numSeedScopes)
	for s := 0; s < numSeedScopes; s++ {
		seedAddr := event.Address{AgentID: "seed", SessionID: event.SessionID(fmt.Sprintf("warmup-%02d", s))}
		seedScope := durable.Session(seedAddr)
		seedScopes[s] = seedScope
		seedBatch := make([]durable.FactRecord, seedCount)
		for i := 0; i < seedCount; i++ {
			seedBatch[i] = atomicSymptomEventFactRecord(
				t,
				seedScope,
				seedAddr,
				event.EventID(fmt.Sprintf("seed-%03d", i)),
				fmt.Sprintf("seed %02d warmup document number %d", s, i),
				baseTime.Add(time.Duration(i)*time.Second),
			)
		}
		if _, err := tier.Store.AppendCommitted(ctx, seedScope, seedBatch...); err != nil {
			_ = tier.Close()
			t.Fatalf("append seed batch %d: %v", s, err)
		}
	}
	const workCount = 24
	workBatch := make([]durable.FactRecord, workCount)
	for i := 0; i < workCount; i++ {
		workBatch[i] = atomicSymptomEventFactRecord(
			t,
			workScope,
			workAddr,
			event.EventID(fmt.Sprintf("work-%03d", i)),
			fmt.Sprintf("working set semantic candidate %d topic alpha", i),
			baseTime.Add(time.Duration(300+i)*time.Second),
		)
	}
	if _, err := tier.Store.AppendCommitted(ctx, workScope, workBatch...); err != nil {
		_ = tier.Close()
		t.Fatalf("append work batch: %v", err)
	}

	embedder := &atomicSymptomCountingEmbedder{}
	index := search.NewStoreIndex(tier.Store, embedder, search.NewRRFFusion())
	defer func() { _ = index.Close() }()

	for s, seedScope := range seedScopes {
		seedQuery := search.Query{
			Text:     "seed warmup",
			Strategy: search.StrategyHybrid,
			Scopes:   []durable.Scope{seedScope},
			Limit:    20,
		}
		if _, _, err := index.Search(ctx, []durable.Scope{seedScope}, seedQuery); err != nil {
			_ = tier.Close()
			t.Fatalf("warmup search seedScopes[%d] failed: %v", s, err)
		}
	}

	workQuery := search.Query{
		Text:     "working set semantic topic alpha",
		Strategy: search.StrategyHybrid,
		Scopes:   []durable.Scope{workScope},
		Limit:    20,
	}
	if _, _, err := index.Search(ctx, []durable.Scope{workScope}, workQuery); err != nil {
		_ = tier.Close()
		t.Fatalf("initial work search failed: %v", err)
	}
	beforeWarmWork := embedder.calls.Load()
	workHits, _, err := index.Search(ctx, []durable.Scope{workScope}, workQuery)
	if err != nil {
		_ = tier.Close()
		t.Fatalf("warm work search failed: %v", err)
	}
	warmWorkCalls := embedder.calls.Load() - beforeWarmWork
	if warmWorkCalls > 2 {
		t.Errorf("warm work search embedder calls = %d for %d candidates with DefaultMaxCachedVectors=%d, want <= 2", warmWorkCalls, workCount, search.DefaultMaxCachedVectors)
	}
	if len(workHits) == 0 {
		t.Fatalf("workScope search returned no hits")
	}

	beforeSeedRecheck := embedder.calls.Load()
	seedRecheckQuery := search.Query{
		Text:     "seed warmup",
		Strategy: search.StrategyHybrid,
		Scopes:   seedScopes,
		Limit:    20,
	}
	if _, _, err := index.Search(ctx, seedScopes, seedRecheckQuery); err != nil {
		_ = tier.Close()
		t.Fatalf("seed recheck search failed: %v", err)
	}
	seedRecheckCalls := embedder.calls.Load() - beforeSeedRecheck
	if seedRecheckCalls <= 2 {
		t.Errorf("seed recheck embedder calls = %d, want > 2 proving real bounded eviction above DefaultMaxCachedVectors=%d", seedRecheckCalls, search.DefaultMaxCachedVectors)
	}

	mixedHits := append([]search.IndexHit{
		{Scope: seedScopes[0], EventID: "seed-000", Score: 0.99},
		{Scope: workScope, EventID: "work-ghost-missing", Score: 0.95},
	}, workHits...)
	hydrated, dropped, err := search.HydrateAuthorizedHits(ctx, tier.Store, []durable.Scope{workScope}, mixedHits)
	if err != nil {
		_ = tier.Close()
		t.Fatalf("HydrateAuthorizedHits failed: %v", err)
	}
	if dropped != 2 {
		t.Errorf("HydrateAuthorizedHits dropped = %d, want 2 (cross-tenant + ghost)", dropped)
	}
	if len(hydrated) != len(workHits) {
		t.Errorf("HydrateAuthorizedHits len = %d, want %d", len(hydrated), len(workHits))
	}
	for _, h := range hydrated {
		if h.Scope != workScope || h.Record.Header.Scope != workScope {
			t.Errorf("hydrated hit leaked unauthorized scope: %+v", h)
		}
	}
	if err := tier.Close(); err != nil {
		t.Fatalf("close search tier: %v", err)
	}

	drainRoot := t.TempDir()
	provider := newScriptedProvider(t)
	provider.decide = func(scriptedRequest) (string, error) {
		return symptomAssistantReply("recovered-drain-reply"), nil
	}
	cfgPath := filepath.Join(drainRoot, "tagent.yaml")
	doc := fmt.Sprintf(`entry: main
provider: local
model: model-drain
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
plugins:
  - name: delivery
    with:
      retry_limit: 5
      backoff_ms: 20
agents:
  main:
    memory:
      type: journal
      path: data
`, provider.endpoint())
	writeHostDocumentFile(t, cfgPath, doc)

	ctrlSender := &atomicSymptomSwitchSender{}
	ctrlSender.setRefuse(true, errors.New("offline during boot 1"))

	host1, err := assembly.Boot(cfgPath, assembly.WithSender(ctrlSender))
	if err != nil {
		t.Fatalf("drain Boot #1 failed: %v", err)
	}
	drainAddr := event.Address{AgentID: "main", SessionID: "session-recovered-dirty"}
	turn, err := host1.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-drain-1",
		Address:      drainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "enqueue unsettled delivery"}},
	})
	if err != nil {
		_ = host1.Close(ctx)
		t.Fatalf("drain Invoke #1 failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		_ = host1.Close(ctx)
		t.Fatalf("drain Invoke #1 terminal = %v, want completed", turn.Terminal)
	}
	if err := host1.Close(ctx); err != nil {
		t.Fatalf("drain Close #1 failed: %v", err)
	}

	drainScope := durable.Session(drainAddr)
	drainDataDir := filepath.Join(drainRoot, "data")
	_, ckp1Seq, ckp1Body, hasCkp1 := atomicSymptomReadScopeSummary(t, ctx, drainDataDir, drainScope)
	if !hasCkp1 {
		t.Fatalf("drain Boot #1 wrote no checkpoint for %s", drainScope)
	}
	var slice1 atomicSymptomDeliverySlice
	if err := json.Unmarshal(ckp1Body.Slices[delivery.ConsumerName], &slice1); err != nil {
		t.Fatalf("decode delivery slice from ckp1: %v", err)
	}
	if len(slice1.Obligations) != 1 {
		t.Fatalf("ckp1 unsettled delivery obligations = %d, want 1", len(slice1.Obligations))
	}

	ctrlSender.setRefuse(false, nil)
	host2, err := assembly.Boot(cfgPath, assembly.WithSender(ctrlSender))
	if err != nil {
		t.Fatalf("drain Boot #2 failed: %v", err)
	}
	retryDeadline := time.Now().Add(3 * time.Second)
	for ctrlSender.successCount() < 1 && time.Now().Before(retryDeadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := ctrlSender.successCount(); got != 1 {
		_ = host2.Close(ctx)
		t.Fatalf("recovered background retry successCount = %d, want 1", got)
	}
	if err := host2.Close(ctx); err != nil {
		t.Fatalf("drain Close #2 failed: %v", err)
	}

	maxBizSeq2, ckp2Seq, ckp2Body, hasCkp2 := atomicSymptomReadScopeSummary(t, ctx, drainDataDir, drainScope)
	if !hasCkp2 {
		t.Fatalf("drain Boot #2 scope missing checkpoint")
	}
	if ckp2Seq <= ckp1Seq {
		t.Errorf("recovered dirty session received no shutdown checkpoint on Close #2: ckp2Seq=%d <= ckp1Seq=%d", ckp2Seq, ckp1Seq)
	}
	var slice2 atomicSymptomDeliverySlice
	if err := json.Unmarshal(ckp2Body.Slices[delivery.ConsumerName], &slice2); err != nil {
		t.Fatalf("decode delivery slice from ckp2: %v", err)
	}
	if len(slice2.Obligations) != 0 {
		t.Errorf("latest checkpoint after recovered settlement still holds unsettled obligations: %+v", slice2.Obligations)
	}
	if ckp2Body.CutSeq < maxBizSeq2 {
		t.Errorf("latest checkpoint cut_seq = %d < max business fact seq = %d after recovered settlement", ckp2Body.CutSeq, maxBizSeq2)
	}
}
