// Package learning holds integration tests over the static uniform kernel.
package learning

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

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/runtime/query"
)

// TestRLModuleCapturesTurnAndValidatesParams checks the RL module observes decisions into a bounded capture.
func TestRLModuleCapturesTurnAndValidatesParams(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	if _, err := rl.DecodeModuleParams(map[string]any{"bogus": true}); !errors.Is(err, rl.ErrModuleParams) {
		t.Fatalf("invalid RL params error = %v, want ErrModuleParams", err)
	}
	params, err := rl.DecodeModuleParams(map[string]any{"output_dir": t.TempDir(), "max_bytes": 1 << 20})
	if err != nil || params.OutputDir == "" || params.MaxBytes != 1<<20 {
		t.Fatalf("DecodeModuleParams = (%+v, %v), want valid decoded bounds", params, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"rl-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"rl-answer"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	root := t.TempDir()
	outputDir := filepath.Join(root, "rl-out")
	body := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"prompt_dir: " + root + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + server.URL + "/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"plugins:\n" +
		"  - name: rl\n" +
		"    with:\n" +
		"      output_dir: " + outputDir + "\n" +
		"agents:\n" +
		"  user: {}\n" +
		"storage: { type: journal, root: " + filepath.Join(root, "data") + " }\n"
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
	addr := event.Address{AgentID: "user", SessionID: "learning-session"}
	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		Address: addr,
		Input:   []model.Message{{Role: model.RoleUser, Content: "record the decision"}},
	}); err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	report, err := host.Run().Diagnostics(ctx, query.ListFilter{Scope: query.AuthorizationScope{Agents: []event.AgentID{"user"}, Sessions: []event.Address{addr}}}, assembly.DiagnosticSwitches{Training: true})
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	if !report.Training.Recorder || !report.Training.Face.Available || !report.Training.Face.Open {
		t.Fatalf("training diagnostics = %+v, want recorder available and open", report.Training)
	}
	if len(report.Training.Losses) != 0 {
		t.Fatalf("training recording losses = %+v, want none", report.Training.Losses)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	entries, err := os.ReadDir(outputDir)
	if err != nil {
		t.Fatalf("read RL output directory: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("RL output directory %s is empty after a recorded turn", outputDir)
	}
}
