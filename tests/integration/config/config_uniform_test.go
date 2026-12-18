// Package config holds integration tests over the static uniform kernel.
package config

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

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
)

// TestHostDocumentStrictDecodeAndPluginMounts checks strict config decoding and parameterized Boot assembly.
func TestHostDocumentStrictDecodeAndPluginMounts(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"cfg-1","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"config-ok"},"finish_reason":"stop"}]}`)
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
		"  - name: compress\n" +
		"    with:\n" +
		"      context_window: 32000\n" +
		"  - name: approval\n" +
		"    with:\n" +
		"      ttl: 5m\n" +
		"agents:\n" +
		"  user:\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "data") + " }\n"
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	host, err := assembly.Boot(path)
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		Address: event.Address{AgentID: "user", SessionID: "config-session"},
		Input:   []model.Message{{Role: model.RoleUser, Content: "hello"}},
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
	legacy := "entry: user\n" +
		"provider: local\n" +
		"model: model-entry\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  user:\n" +
		"    memory: { type: journal, path: " + filepath.Join(root, "legacy-data") + " }\n" +
		"reload: { enabled: true }\n"
	legacyPath := filepath.Join(root, "legacy.yaml")
	if err := os.WriteFile(legacyPath, []byte(legacy), 0o644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	if _, err := assembly.Boot(legacyPath); !errors.Is(err, config.ErrUnknownConfigKey) {
		t.Fatalf("legacy config error = %v, want ErrUnknownConfigKey", err)
	}
	if _, err := os.Stat(filepath.Join(root, "legacy-data")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy storage root was created before refusal: %v", err)
	}
}
