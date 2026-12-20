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
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/compress"
	"github.com/SpellingDragon/tagent/runtime/delivery"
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
	rawDecl, err := config.LoadDeclaration(path)
	if err != nil {
		t.Fatalf("load declaration: %v", err)
	}
	decl, _, err := normalizeDeclaration(rawDecl, root)
	if err != nil {
		t.Fatalf("normalizeDeclaration: %v", err)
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
	if _, err := config.LoadDeclaration(unknownPath); !errors.Is(err, config.ErrUnknownConfigKey) {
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
	dupDecl, err := config.LoadDeclaration(dupPath)
	if err != nil {
		t.Fatalf("load duplicate mount document: %v", err)
	}
	if _, err := config.MergePluginMounts(dupDecl.Plugins, nil, 0); !errors.Is(err, config.ErrInvalidPluginMount) {
		t.Errorf("duplicate mount error = %v, want config.ErrInvalidPluginMount", err)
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

	autoDecl := &config.Declaration{
		Entry:   "main",
		Plugins: []config.PluginMount{{Name: "approval"}},
		Agents: []config.AgentSpec{
			{ID: "main", Model: "surface-model", ContextWindow: 4000},
			{ID: "helper", Model: "surface-model", Plugins: []config.PluginMount{{Name: "approval", Disabled: true}}},
		},
	}
	autoRun, err := Assemble(ctx, autoDecl, map[event.AgentID]NativeAgent{
		"main":   {Model: surfaceModel{}},
		"helper": {Model: surfaceModel{}},
	}, WithSender(&surfaceSender{}))
	if err != nil {
		t.Fatalf("Assemble auto compress + singleton consumers: %v", err)
	}
	names := map[string]int{}
	for _, c := range autoRun.checkpoint.Consumers() {
		names[c.Name()]++
	}
	if names["compress@main"] != 1 {
		t.Errorf("compress@main count = %d, want 1 (all=%v)", names["compress@main"], names)
	}
	if names["compress@helper"] != 0 {
		t.Errorf("compress@helper count = %d, want 0 (all=%v)", names["compress@helper"], names)
	}
	if names["approval"] != 1 || names["approval@main"] != 0 || names["approval@helper"] != 0 {
		t.Errorf("approval consumer registrations = %v, want canonical singleton once", names)
	}
	if names["delivery"] != 1 || names["delivery@main"] != 0 || names["delivery@helper"] != 0 {
		t.Errorf("delivery consumer registrations = %v, want canonical singleton once", names)
	}
	if autoRun.Approvals() == nil {
		t.Errorf("autoRun.Approvals() = nil, want non-nil shared manager")
	}
	hookCalled := false
	hookFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "agent-delivery-hook",
		DeliveryHooks: []plugin.DeliveryHook{
			func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				hookCalled = true
				return in, plugin.Deny("blocked by agent hook", "agent.rule"), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow agent delivery hook: %v", err)
	}
	autoRun.combinedFlows["helper"] = hookFlow
	if outcome, _ := autoRun.deliveryConsumer.Deliver(ctx, "obl-agent-hook", plugin.DeliveryPayload{
		Target:  event.Address{AgentID: "helper", SessionID: "s1"},
		Content: "should block",
	}); outcome != delivery.OutcomeRefused || !hookCalled {
		t.Errorf("per-agent delivery hook = (outcome=%d, called=%v), want refused and called", outcome, hookCalled)
	}
	if _, err := autoRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("close autoRun: %v", err)
	}
}
