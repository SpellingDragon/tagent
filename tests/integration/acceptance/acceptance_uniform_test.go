package acceptance

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/runtime/query"
)

type acceptanceSender struct {
	sent []string
}

func (s *acceptanceSender) Send(ctx context.Context, addr event.Address, content string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.sent = append(s.sent, content)
	return nil
}

// TestAcceptanceScenarioContractAndStaticUniformTurn checks the scenario contract and a full module-assembled turn.
func TestAcceptanceScenarioContractAndStaticUniformTurn(t *testing.T) {
	contract, err := LoadScenarioContract(ContractPath())
	if err != nil {
		t.Fatalf("LoadScenarioContract failed: %v", err)
	}
	if len(contract.Scenarios) == 0 || len(contract.Scopes.Labels) == 0 {
		t.Fatalf("scenario contract carries no scenarios or scope labels: %+v", contract)
	}
	first := contract.Scenarios[0]
	if found, ok := contract.ScenarioByID(first.ID); !ok || found.ID != first.ID {
		t.Fatalf("ScenarioByID(%q) = (%+v, %v), want the declared scenario", first.ID, found, ok)
	}
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"accept-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"acceptance-ok"},"finish_reason":"stop"}]}`)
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
		"  user: {}\n" +
		"storage: { type: journal, root: " + filepath.Join(root, "data") + " }\n"
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	sender := &acceptanceSender{}
	host, err := assembly.Boot(path, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	addr := event.Address{AgentID: "user", SessionID: "acceptance-session"}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "acceptance-inv-1",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "run acceptance"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("turn terminal = %v, want completed", turn.Terminal)
	}
	if len(sender.sent) == 0 || !strings.Contains(sender.sent[0], "acceptance-ok") {
		t.Fatalf("delivered = %+v, want acceptance-ok", sender.sent)
	}
	report, err := host.Run().Diagnostics(ctx, query.ListFilter{Scope: query.AuthorizationScope{Agents: []event.AgentID{"user"}, Sessions: []event.Address{addr}}}, assembly.DiagnosticSwitches{Training: true, Telemetry: true})
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	if report.Instance == "" || !report.Training.Recorder {
		t.Fatalf("diagnostics report = %+v, want instance and training recorder", report)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "data", "sessions")); err != nil {
		t.Fatalf("durable sessions directory missing after close: %v", err)
	}
}
