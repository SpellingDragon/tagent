// Package learning holds integration tests over the static uniform kernel.
package learning

import (
	"bufio"
	"context"
	"errors"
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
	addr := event.Address{AgentID: "user", SessionID: "learning-session"}
	if _, err := host.Invoke(ctx, assembly.InvokeRequest{
		Address: addr,
		Input:   []model.Message{{Role: model.RoleUser, Content: "record the decision"}},
	}); err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	report, err := host.Run().Diagnostics(ctx, query.ListFilter{Scope: query.AuthorizationScope{Agents: []event.AgentID{"user"}, Sessions: []event.Address{addr}}})
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	rlDiag, ok := report.Modules["rl"].(rl.DiagnosticsSnapshot)
	if !ok || rlDiag.Decisions == 0 {
		t.Fatalf("rl module diagnostics = %#v, want rl.DiagnosticsSnapshot with Decisions>0", report.Modules["rl"])
	}
	if rlDiag.Losses != 0 {
		t.Fatalf("rl recording losses = %+v, want none", rlDiag)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	entries, err := os.ReadDir(outputDir)
	if err != nil {
		t.Fatalf("read RL output directory: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != rl.SinkRecordsFile {
		t.Fatalf("RL output directory %s entries = %+v, want only %s", outputDir, entries, rl.SinkRecordsFile)
	}

	readLines := func() []rl.Line {
		t.Helper()
		f, err := os.Open(filepath.Join(outputDir, rl.SinkRecordsFile))
		if err != nil {
			t.Fatalf("open %s: %v", rl.SinkRecordsFile, err)
		}
		defer f.Close()
		var parsed []rl.Line
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			raw := strings.TrimSpace(scanner.Text())
			if raw == "" {
				continue
			}
			line, parseErr := rl.ParseLine([]byte(raw))
			if parseErr != nil {
				t.Fatalf("ParseLine(%s): %v", raw, parseErr)
			}
			parsed = append(parsed, line)
		}
		if err := scanner.Err(); err != nil {
			t.Fatalf("scan %s: %v", rl.SinkRecordsFile, err)
		}
		return parsed
	}

	firstLines := readLines()
	var seenDecision, seenAttempt bool
	for _, line := range firstLines {
		switch line.Kind {
		case rl.RecordKindDecision:
			seenDecision = true
		case rl.RecordKindAttempt:
			seenAttempt = true
		}
	}
	if !seenDecision || !seenAttempt {
		t.Fatalf("first RL stream missing decision or attempt lines: count=%d decision=%v attempt=%v", len(firstLines), seenDecision, seenAttempt)
	}

	restarted, err := assembly.Boot(path)
	if err != nil {
		t.Fatalf("restart Boot failed: %v", err)
	}
	if _, err := restarted.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "rl-restart-inv-2",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "append after restart"}},
	}); err != nil {
		_ = restarted.Close(ctx)
		t.Fatalf("restart Invoke failed: %v", err)
	}
	if err := restarted.Close(ctx); err != nil {
		t.Fatalf("restart Close failed: %v", err)
	}
	entriesAfter, err := os.ReadDir(outputDir)
	if err != nil {
		t.Fatalf("read RL output directory after restart: %v", err)
	}
	if len(entriesAfter) != 1 || entriesAfter[0].Name() != rl.SinkRecordsFile {
		t.Fatalf("RL output directory after restart = %+v, want single stream %s", entriesAfter, rl.SinkRecordsFile)
	}
	if allLines := readLines(); len(allLines) <= len(firstLines) {
		t.Fatalf("RL single stream did not append after restart: before=%d after=%d", len(firstLines), len(allLines))
	}
}
