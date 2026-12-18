package assembly

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// writeThinYAML writes one host document file under a temp root.
func writeThinYAML(t *testing.T, root, body string) string {
	t.Helper()
	path := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// TestBootDocumentNormalizesFeatureMountsAndRejectsUnknownKeys checks explicit plugin mounts and strict document decoding.
func TestBootDocumentNormalizesFeatureMountsAndRejectsUnknownKeys(t *testing.T) {
	root := t.TempDir()
	path := writeThinYAML(t, root, fmt.Sprintf(`entry: user
provider: local
model: model-entry
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:0/v1", api_key_env: TAGENT_TEST_API_KEY }
plugins:
  - compress
  - name: governance
    with:
      risk_rules:
        - { tool: skill_load, level: high, action: audit }
  - name: telemetry
    with:
      otel_enabled: true
agents:
  user:
    model: model-entry
    plugins:
      - name: compress
        with:
          context_window: 4096
      - -meditation
  worker:
    model: model-worker
    plugins:
      - name: governance
        with:
          budget: { max_high_risk: 2 }
`, root))
	doc, err := loadHostDocument(path)
	if err != nil {
		t.Fatalf("load document: %v", err)
	}
	decl, err := doc.Declaration()
	if err != nil {
		t.Fatalf("Declaration: %v", err)
	}
	top := map[string]config.PluginMount{}
	for _, mount := range decl.Plugins {
		top[mount.Name] = mount
	}
	if len(decl.Plugins) != 3 {
		t.Errorf("top-level mounts = %d, want 3 (compress, governance, telemetry): %+v", len(decl.Plugins), decl.Plugins)
	}
	if _, ok := top["compress"]; !ok {
		t.Errorf("explicit compress mount missing: %+v", decl.Plugins)
	}
	if _, ok := top["governance"]; !ok || top["governance"].With["risk_rules"] == nil {
		t.Errorf("explicit governance mount missing: %+v", top["governance"])
	}
	if _, ok := top["telemetry"]; !ok || top["telemetry"].With["otel_enabled"] != true {
		t.Errorf("explicit telemetry mount missing: %+v", top["telemetry"])
	}
	for _, spec := range decl.Agents {
		if spec.ID == "user" {
			if len(spec.Plugins) != 2 || spec.Plugins[0].Name != "compress" || spec.Plugins[1].Name != "meditation" || !spec.Plugins[1].Disabled {
				t.Errorf("user plugins = %+v, want compress then disabled meditation", spec.Plugins)
			}
		}
		if spec.ID == "worker" {
			if len(spec.Plugins) != 1 || spec.Plugins[0].Name != "governance" || spec.Plugins[0].With["budget"] == nil {
				t.Errorf("worker plugins = %+v, want governance with budget", spec.Plugins)
			}
		}
	}

	unknownPath := writeThinYAML(t, t.TempDir(), "entry: user\nunknown_key: true\n")
	if _, err := loadHostDocument(unknownPath); !errors.Is(err, config.ErrUnknownConfigKey) {
		t.Errorf("unknown key error = %v, want ErrUnknownConfigKey", err)
	}

	dupRoot := t.TempDir()
	dupPath := writeThinYAML(t, dupRoot, fmt.Sprintf(`entry: user
provider: local
model: m
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:0/v1", api_key_env: E }
plugins:
  - name: governance
  - name: governance
agents:
  user:
    model: m
`, dupRoot))
	dupDoc, err := loadHostDocument(dupPath)
	if err != nil {
		t.Fatalf("load duplicate mount document: %v", err)
	}
	if _, err := dupDoc.Declaration(); !errors.Is(err, plugin.ErrDuplicateMount) {
		t.Errorf("duplicate mount error = %v, want plugin.ErrDuplicateMount", err)
	}
}

// TestBootRefusesUnknownModuleAndReleasesStorageLock checks that a failed module build refuses boot and releases opened resources.
func TestBootRefusesUnknownModuleAndReleasesStorageLock(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	root := t.TempDir()
	storageRoot := filepath.Join(root, "storage")
	base := fmt.Sprintf(`entry: user
provider: local
model: model-entry
prompt_dir: %q
providers:
  local: { provider: openai, api_endpoint: "http://127.0.0.1:0/v1", api_key_env: TAGENT_TEST_API_KEY }
`, root)
	path := writeThinYAML(t, root, base+`plugins:
  - missing-module
agents:
  user:
    model: model-entry
    memory: { type: journal, path: "`+storageRoot+`" }
`)
	if _, err := Boot(path); !errors.Is(err, plugin.ErrUnknownModule) {
		t.Fatalf("Boot with unknown module error = %v, want ErrUnknownModule", err)
	}
	writeThinYAML(t, root, base+`plugins:
  - name: compress
    with:
      bogus_param: 1
agents:
  user:
    model: model-entry
    memory: { type: journal, path: "`+storageRoot+`" }
`)
	if _, err := Boot(path); !errors.Is(err, compress.ErrInvalidParams) {
		t.Fatalf("Boot with invalid module params error = %v, want compress.ErrInvalidParams", err)
	}
	writeThinYAML(t, root, base+`agents:
  user:
    model: model-entry
    memory: { type: journal, path: "`+storageRoot+`" }
`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	host, err := Boot(path)
	if err != nil {
		t.Fatalf("valid Boot after failed boots failed: %v", err)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	again, err := Boot(path)
	if err != nil {
		t.Fatalf("second valid Boot after Close failed: %v", err)
	}
	if err := again.Close(ctx); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
}
