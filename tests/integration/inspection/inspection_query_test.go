// Package inspection holds integration tests over the static uniform kernel.
package inspection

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
	"github.com/SpellingDragon/tagent/runtime/query"
)

// TestQuerySnapshotScopesAndDiagnostics checks the bounded inventory projection and its authorization filtering.
func TestQuerySnapshotScopesAndDiagnostics(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"inspect-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"inspect-ok"},"finish_reason":"stop"}]}`)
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	host, err := assembly.Boot(path)
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	defer host.Close(ctx)
	addr := event.Address{AgentID: "user", SessionID: "inspection-session"}
	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		Address: addr,
		Input:   []model.Message{{Role: model.RoleUser, Content: "inspect the runtime"}},
	}); err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	scope := query.AuthorizationScope{Agents: []event.AgentID{"user"}, Sessions: []event.Address{addr}}
	snapshot, err := host.Run().Query(ctx, query.ListFilter{Scope: scope})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(snapshot.Details) == 0 {
		t.Fatalf("Query details empty for the authorized scope")
	}
	empty, err := host.Run().Query(ctx, query.ListFilter{})
	if err != nil {
		t.Fatalf("Query with empty scope failed: %v", err)
	}
	if len(empty.Details) != 0 {
		t.Fatalf("Query with empty scope returned %d details, want 0", len(empty.Details))
	}
	report, err := host.Run().Diagnostics(ctx, query.ListFilter{Scope: scope}, assembly.DiagnosticSwitches{Telemetry: true})
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	if report.Instance == "" || !report.Switches.Telemetry {
		t.Fatalf("Diagnostics identity/switches = (%q, %+v), want instance and telemetry switch", report.Instance, report.Switches)
	}
	if report.Modules == nil {
		t.Fatalf("Diagnostics Modules map is nil, want non-nil map")
	}
	if _, mounted := report.Modules["telemetry"]; mounted {
		t.Fatalf("Telemetry module reported while not mounted: %+v", report.Modules)
	}
	if !report.Lifecycle.Reconciliation.Wired {
		t.Fatalf("Diagnostics lifecycle reconciliation not wired: %+v", report.Lifecycle)
	}
}
