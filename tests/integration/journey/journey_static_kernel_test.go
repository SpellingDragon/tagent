// Package journey holds integration tests over the static uniform kernel.
package journey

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
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/runtime/query"
)

type journeySender struct {
	sent []string
}

func (s *journeySender) Send(ctx context.Context, addr event.Address, content string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.sent = append(s.sent, content)
	return nil
}

func journeyDocument(root, endpoint string) string {
	return "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"prompt_dir: " + root + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + endpoint + "\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"plugins:\n" +
		"  - delivery\n" +
		"  - name: compress\n" +
		"    with:\n" +
		"      context_window: 32000\n" +
		"  - approval\n" +
		"  - name: governance\n" +
		"    with:\n" +
		"      risk_rules:\n" +
		"        - { tool: skill_load, level: high, action: deny }\n" +
		"  - meditation\n" +
		"  - telemetry\n" +
		"  - name: rl\n" +
		"    with:\n" +
		"      output_dir: " + filepath.Join(root, "rl") + "\n" +
		"agents:\n" +
		"  user:\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n"
}

// TestJourneyStaticBootAllModulesRestartAndClose checks all seven modules compose through Boot and survive restart.
func TestJourneyStaticBootAllModulesRestartAndClose(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"journey-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"journey-ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	root := t.TempDir()
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(journeyDocument(root, server.URL+"/v1")), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	sender := &journeySender{}
	host, err := assembly.Boot(path, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	addr := event.Address{AgentID: "user", SessionID: "journey-session"}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "journey-inv-1",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "hello journey"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("turn terminal = %v, want completed", turn.Terminal)
	}
	if len(sender.sent) == 0 || sender.sent[0] != "journey-ok" {
		t.Fatalf("delivered = %+v, want journey-ok", sender.sent)
	}
	report, err := host.Run().Diagnostics(ctx, query.ListFilter{Scope: query.AuthorizationScope{Agents: []event.AgentID{"user"}, Sessions: []event.Address{addr}}}, assembly.DiagnosticSwitches{Training: true})
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	rlDiag, ok := report.Modules["rl"].(rl.DiagnosticsSnapshot)
	if !ok || rlDiag.Decisions == 0 {
		t.Fatalf("rl module diagnostics = %#v, want rl.DiagnosticsSnapshot with Decisions>0", report.Modules["rl"])
	}
	facts := host.Run().SessionFacts(addr)
	if len(facts) == 0 {
		t.Fatalf("session facts empty before close")
	}
	firstKey := facts[0].Key
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "data", "sessions")); err != nil {
		t.Fatalf("durable sessions directory missing: %v", err)
	}
	secondSender := &journeySender{}
	restarted, err := assembly.Boot(path, assembly.WithSender(secondSender))
	if err != nil {
		t.Fatalf("restart Boot failed: %v", err)
	}
	restored, err := restarted.Run().CommittedEvent(ctx, firstKey)
	if err != nil || restored.Key != firstKey {
		t.Fatalf("CommittedEvent after restart = (%+v, %v), want %s", restored, err, firstKey)
	}
	if err := restarted.Close(ctx); err != nil {
		t.Fatalf("restarted Close failed: %v", err)
	}
}
