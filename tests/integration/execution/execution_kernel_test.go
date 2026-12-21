// Package execution holds integration tests over the static uniform kernel.
package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
)

type executorRequest struct {
	Messages []struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCallID string          `json:"tool_call_id"`
	} `json:"messages"`
}

func (r executorRequest) texts() []string {
	out := make([]string, 0, len(r.Messages))
	for _, msg := range r.Messages {
		var text string
		if err := json.Unmarshal(msg.Content, &text); err != nil {
			var parts []struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(msg.Content, &parts)
			for _, part := range parts {
				text += part.Text
			}
		}
		out = append(out, msg.Role+":"+text)
	}
	return out
}

// TestAssembledLoopGovernanceDeniesToolBeforeExecution checks a denied tool never runs and the model reads the refusal.
func TestAssembledLoopGovernanceDeniesToolBeforeExecution(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	var mu sync.Mutex
	var recorded []executorRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req executorRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		recorded = append(recorded, req)
		call := len(recorded)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if call == 1 {
			fmt.Fprint(w, `{"id":"exec-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"calling","tool_calls":[{"id":"call-1","type":"function","function":{"name":"skill_load","arguments":"{\"skill\":\"missing-skill\"}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		}
		fmt.Fprint(w, `{"id":"exec-2","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"after denial"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0o755); err != nil {
		t.Fatalf("mkdir skills: %v", err)
	}
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"prompt_dir: " + root + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + server.URL + "/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"plugins:\n" +
		"  - name: governance\n" +
		"    with:\n" +
		"      risk_rules:\n" +
		"        - { tool: skill_load, level: high, action: deny, reason: denied by rule }\n" +
		"agents:\n" +
		"  user:\n" +
		"    model: model-entry\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n" +
		"    tools:\n" +
		"      - { kind: tool, id: skill_load }\n" +
		"    skill_dirs: [" + filepath.Join(root, "skills") + "]\n"
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	host, err := assembly.Boot(path)
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	defer host.Close(ctx)
	addr := event.Address{AgentID: "user", SessionID: "execution-governance-session"}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		Address: addr,
		Input:   []model.Message{{Role: model.RoleUser, Content: "call the skill tool"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("turn terminal = %v, want completed", turn.Terminal)
	}
	mu.Lock()
	requests := append([]executorRequest(nil), recorded...)
	mu.Unlock()
	if len(requests) < 2 {
		t.Fatalf("model requests = %d, want at least 2", len(requests))
	}
	joined := strings.Join(requests[1].texts(), "\n")
	if !strings.Contains(joined, "refused before execution") || !strings.Contains(joined, "denied by rule") {
		t.Fatalf("second request messages = %q, want the named governance refusal", joined)
	}
	governanceFound := false
	for _, fact := range host.Run().SessionFacts(addr) {
		if fact.Type == event.TypeGovernance && fact.Meta["governance.verdict"] == string(plugin.VerdictDeny) {
			governanceFound = true
		}
	}
	if !governanceFound {
		t.Fatalf("governance denial fact missing from the committed chain")
	}
}

type scopeCounter struct {
	name   string
	mu     sync.Mutex
	counts map[event.Address]int
	ids    map[event.Address][]event.EventID
}

func newScopeCounter(name string) *scopeCounter {
	return &scopeCounter{name: name, counts: map[event.Address]int{}, ids: map[event.Address][]event.EventID{}}
}

func (c *scopeCounter) Name() string { return c.name }

func (c *scopeCounter) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[scope]++
	c.ids[scope] = append(c.ids[scope], record.ID)
	return nil
}

func (c *scopeCounter) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := append([]event.EventID{}, c.ids[scope]...)
	return json.Marshal(struct {
		Count int             `json:"count"`
		IDs   []event.EventID `json:"ids"`
	}{Count: c.counts[scope], IDs: ids})
}

func (c *scopeCounter) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var wire struct {
		Count int             `json:"count"`
		IDs   []event.EventID `json:"ids"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Count < 0 {
		return errors.New("negative counter")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[scope] = wire.Count
	c.ids[scope] = append([]event.EventID{}, wire.IDs...)
	return nil
}

func (c *scopeCounter) value(scope event.Address) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[scope]
}

func appendBusinessFact(t *testing.T, ctx context.Context, store durable.FactStore, scope durable.Scope, id event.EventID, body string) durable.FactRecord {
	t.Helper()
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        id,
			Scope:     scope,
			Timestamp: time.Now().UTC(),
			Type:      "test.fact",
			BodyLen:   int64(len(body)),
		},
		Body: []byte(body),
	}
	committed, err := store.AppendCommitted(ctx, scope, record)
	if err != nil || len(committed) != 1 {
		t.Fatalf("append fact %s: (%+v, %v)", id, committed, err)
	}
	stored, ok, err := store.Get(ctx, scope, id)
	if err != nil || !ok {
		t.Fatalf("get fact %s: (%v, %v)", id, ok, err)
	}
	return stored
}

// TestCheckpointConsumerTracksTwoDimensionalScopeState checks per-consumer scope watermarks survive restart and bad snapshot replay.
func TestCheckpointConsumerTracksTwoDimensionalScopeState(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	addrA := event.Address{AgentID: "agent-a", SessionID: "scope-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "scope-b"}
	scopeA := durable.Session(addrA)
	scopeB := durable.Session(addrB)
	counterA := newScopeCounter("counter-a")
	coordinator, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{counterA})
	if err != nil {
		t.Fatalf("new checkpoint consumer: %v", err)
	}
	for _, item := range []struct {
		scope durable.Scope
		addr  event.Address
		id    event.EventID
		body  string
	}{
		{scopeA, addrA, "a-1", "one"},
		{scopeB, addrB, "b-1", "two"},
		{scopeA, addrA, "a-2", "three"},
	} {
		record := appendBusinessFact(t, ctx, store, item.scope, item.id, item.body)
		if err := coordinator.ApplyFact(ctx, item.scope, checkpoint.CommittedFactOf(record)); err != nil {
			t.Fatalf("apply fact %s: %v", item.id, err)
		}
	}
	if counterA.value(addrA) != 2 || counterA.value(addrB) != 1 {
		t.Fatalf("counter before checkpoint = (%d, %d), want (2, 1)", counterA.value(addrA), counterA.value(addrB))
	}
	mark, ok := coordinator.Watermark("counter-a", scopeA)
	if !ok || mark.Seq != 2 {
		t.Fatalf("watermark before checkpoint = (%+v, %v), want seq 2", mark, ok)
	}
	if _, err := coordinator.CheckpointScope(ctx, scopeA); err != nil {
		t.Fatalf("CheckpointScope failed: %v", err)
	}
	snap, found, err := store.LoadCheckpoint(ctx, scopeA)
	if err != nil || !found || snap.CutSeq != 2 || len(snap.Payload) == 0 {
		t.Fatalf("LoadCheckpoint(scopeA) = (%+v, %v, %v), want cut_seq 2 with payload", snap, found, err)
	}
	factsA, err := store.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil || len(factsA) != 2 {
		t.Fatalf("scopeA business facts = (%d, %v), want exactly 2 with no inline checkpoint record", len(factsA), err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	reopened, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer reopened.Close()
	fresh := newScopeCounter("counter-a")
	restoredCoordinator, err := checkpoint.NewConsumer(reopened, []plugin.StatefulConsumer{fresh})
	if err != nil {
		t.Fatalf("new restored coordinator: %v", err)
	}
	if err := restoredCoordinator.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll failed: %v", err)
	}
	if fresh.value(addrA) != 2 || fresh.value(addrB) != 1 {
		t.Fatalf("counter after restore = (%d, %d), want (2, 1)", fresh.value(addrA), fresh.value(addrB))
	}
	if mark, ok := restoredCoordinator.Watermark("counter-a", scopeA); !ok || mark.Seq != 2 {
		t.Fatalf("watermark after restore = (%+v, %v), want seq 2", mark, ok)
	}
	old := plugin.CommittedFact{ID: "a-1", Seq: 1, Type: "test.fact"}
	if err := restoredCoordinator.ApplyFact(ctx, scopeA, old); err != nil {
		t.Fatalf("apply already-covered fact: %v", err)
	}
	if fresh.value(addrA) != 2 {
		t.Fatalf("counter after replaying covered fact = %d, want 2", fresh.value(addrA))
	}

	if err := reopened.SaveCheckpoint(ctx, scopeA, 2, []byte("{corrupt")); err != nil {
		t.Fatalf("poison checkpoint snapshot: %v", err)
	}
	replayed := newScopeCounter("counter-a")
	replayedCoordinator, err := checkpoint.NewConsumer(reopened, []plugin.StatefulConsumer{replayed})
	if err != nil {
		t.Fatalf("new replayed coordinator: %v", err)
	}
	if err := replayedCoordinator.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll after corrupt snapshot failed: %v", err)
	}
	if replayed.value(addrA) != 2 || replayed.value(addrB) != 1 {
		t.Fatalf("counter after corrupt-snapshot replay = (%d, %d), want (2, 1)", replayed.value(addrA), replayed.value(addrB))
	}
	if mark, ok := replayedCoordinator.Watermark("counter-a", scopeA); !ok || mark.Seq != 2 {
		t.Fatalf("watermark after corrupt-snapshot replay = (%+v, %v), want seq 2", mark, ok)
	}
}
