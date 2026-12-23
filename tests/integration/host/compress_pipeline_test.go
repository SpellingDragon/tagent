package host

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
)

type capturedChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type compressMockServer struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests [][]capturedChatMessage
}

func newCompressMockServer(t *testing.T) *compressMockServer {
	t.Helper()
	mock := &compressMockServer{}
	mock.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var payload struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		msgs := make([]capturedChatMessage, 0, len(payload.Messages))
		for _, m := range payload.Messages {
			var text string
			if err := json.Unmarshal(m.Content, &text); err != nil {
				text = strings.TrimSpace(string(m.Content))
			}
			msgs = append(msgs, capturedChatMessage{Role: m.Role, Content: text})
		}
		mock.mu.Lock()
		turnIndex := len(mock.requests) + 1
		mock.requests = append(mock.requests, msgs)
		mock.mu.Unlock()

		reply := fmt.Sprintf("REPLY-%02d %s", turnIndex, strings.Repeat("ack ", 24))
		resp := map[string]any{
			"id":      fmt.Sprintf("cmp-%02d", turnIndex),
			"object":  "chat.completion",
			"created": 1699200000 + turnIndex,
			"choices": []map[string]any{
				{
					"index": 0,
					"message": map[string]any{
						"role":    "assistant",
						"content": reply,
					},
					"finish_reason": "stop",
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(mock.server.Close)
	return mock
}

func (m *compressMockServer) endpoint() string {
	return m.server.URL + "/v1"
}

func (m *compressMockServer) lastMessages(t *testing.T) []capturedChatMessage {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.requests) == 0 {
		t.Fatal("mock server recorded no chat completion request")
	}
	last := m.requests[len(m.requests)-1]
	return append([]capturedChatMessage(nil), last...)
}

func writeCompressHostConfig(t *testing.T, root, dataDir, endpoint string, contextWindow, keepRecent int, threshold float64) string {
	t.Helper()
	doc := fmt.Sprintf(`entry: user
provider: local
model: model-compress
providers:
  local:
    provider: openai
    api_endpoint: %q
    api_key_env: TAGENT_TEST_API_KEY
plugins:
  - name: compress
    with:
      compress_threshold: %.2f
      keep_recent_tasks: %d
agents:
  user:
    context_window: %d
    memory:
      type: journal
      path: %q
`, endpoint, threshold, keepRecent, contextWindow, dataDir)
	cfgPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfgPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write compress host config: %v", err)
	}
	return cfgPath
}

func nonSystemContents(messages []capturedChatMessage) []string {
	out := make([]string, 0, len(messages))
	for _, m := range messages {
		if m.Role == "system" {
			continue
		}
		out = append(out, m.Content)
	}
	return out
}

func containsSubstring(items []string, sub string) bool {
	for _, item := range items {
		if strings.Contains(item, sub) {
			return true
		}
	}
	return false
}

// TestCompressProductRestoresAfterRestart checks age folding and restart continuity.
func TestCompressProductRestoresAfterRestart(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	mock := newCompressMockServer(t)
	root := t.TempDir()
	dataDir := filepath.Join(root, "journal")
	cfgPath := writeCompressHostConfig(t, root, dataDir, mock.endpoint(), 260, 2, 0.75)

	host1, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("initial assembly.Boot failed: %v", err)
	}
	addr := event.Address{AgentID: "user", SessionID: "compress-restart-session"}

	turnInput := func(turn int) string {
		return fmt.Sprintf("TURN-%02d-HEAD %s TURN-%02d-TAIL-VERBATIM", turn, strings.Repeat("payload ", 26), turn)
	}
	for turn := 1; turn <= 4; turn++ {
		res, invErr := host1.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: event.InvocationID(fmt.Sprintf("inv-before-%02d", turn)),
			Address:      addr,
			Input:        []model.Message{{Role: model.RoleUser, Content: turnInput(turn)}},
		})
		if invErr != nil {
			_ = host1.Close(ctx)
			t.Fatalf("turn %d Invoke failed: %v", turn, invErr)
		}
		if res.Terminal != model.KindCompleted {
			_ = host1.Close(ctx)
			t.Fatalf("turn %d terminal = %v, want completed", turn, res.Terminal)
		}
	}

	turn4Msgs := nonSystemContents(mock.lastMessages(t))
	if containsSubstring(turn4Msgs, "TURN-01-TAIL-VERBATIM") {
		t.Fatalf("turn 4 still carried verbatim tail of oldest folded turn 1: %v", turn4Msgs)
	}
	if !containsSubstring(turn4Msgs, "TURN-01-HEAD") {
		t.Fatalf("turn 4 lost folded summary reference to turn 1: %v", turn4Msgs)
	}
	for _, want := range []string{"TURN-02-TAIL-VERBATIM", "TURN-03-TAIL-VERBATIM", "TURN-04-TAIL-VERBATIM"} {
		if !containsSubstring(turn4Msgs, want) {
			t.Fatalf("turn 4 missing recent or in-flight verbatim marker %q: %v", want, turn4Msgs)
		}
	}

	if err := host1.Close(ctx); err != nil {
		t.Fatalf("host1.Close failed: %v", err)
	}

	host2, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("restart assembly.Boot failed: %v", err)
	}
	defer func() {
		if closeErr := host2.Close(ctx); closeErr != nil {
			t.Errorf("host2.Close failed: %v", closeErr)
		}
	}()

	res5, err := host2.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-after-05",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: turnInput(5)}},
	})
	if err != nil {
		t.Fatalf("post-restart turn 5 Invoke failed: %v", err)
	}
	if res5.Terminal != model.KindCompleted {
		t.Fatalf("post-restart turn 5 terminal = %v, want completed", res5.Terminal)
	}

	turn5Msgs := nonSystemContents(mock.lastMessages(t))
	for _, folded := range []string{"TURN-01-TAIL-VERBATIM", "TURN-02-TAIL-VERBATIM"} {
		if containsSubstring(turn5Msgs, folded) {
			t.Fatalf("post-restart turn 5 still carried verbatim tail %q of folded turn: %v", folded, turn5Msgs)
		}
	}
	for _, kept := range []string{"TURN-03-TAIL-VERBATIM", "TURN-04-TAIL-VERBATIM", "TURN-05-TAIL-VERBATIM"} {
		if !containsSubstring(turn5Msgs, kept) {
			t.Fatalf("post-restart turn 5 missing kept recent/in-flight marker %q: %v", kept, turn5Msgs)
		}
	}
	if !containsSubstring(turn5Msgs, "TURN-01-HEAD") || !containsSubstring(turn5Msgs, "TURN-02-HEAD") {
		t.Fatalf("post-restart turn 5 missing folded summary references for older turns: %v", turn5Msgs)
	}
}
