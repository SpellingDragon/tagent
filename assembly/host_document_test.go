// 契约: docs/adr/0004-feature-mounting-is-a-plugin-registry.md
package assembly

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// specNamed reports the declared agent spec of one declaration.
func specNamed(t *testing.T, decl *config.Declaration, id string) config.AgentSpec {
	t.Helper()
	for _, spec := range decl.Agents {
		if spec.ID == id {
			return spec
		}
	}
	t.Fatalf("the declaration carries no agent %q", id)
	return config.AgentSpec{}
}

// TestHostDocumentCarriesTheDeclaredPluginMount pins the declaration surface end to end.
//   - the host dialect reads the plugins key
//   - the mapping writes that key into the agent spec
func TestHostDocumentCarriesTheDeclaredPluginMount(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "tagent.yaml")
	block := "    context_window: 128000\n    plugins: [\"-age-fold\", age-fold]\n"
	if err := os.WriteFile(path, []byte(generationDocument(root, "http://127.0.0.1:1/v1", block)), 0o644); err != nil {
		t.Fatalf("write the document: %v", err)
	}
	doc, err := loadHostDocument(path)
	if err != nil {
		t.Fatalf("load the document: %v", err)
	}
	decl, err := doc.Declaration()
	if err != nil {
		t.Fatalf("declare the document: %v", err)
	}
	spec := specNamed(t, decl, "user")
	want := []string{"-age-fold", "age-fold"}
	if len(spec.Plugins) != len(want) {
		t.Fatalf("the mapped declaration carries %v, want %v", spec.Plugins, want)
	}
	for i, entry := range want {
		if spec.Plugins[i] != entry {
			t.Fatalf("the mapped declaration carries %v, want %v", spec.Plugins, want)
		}
	}
}

// writeHostDocument writes one host document over a fresh temporary root and
// answers the path it was written to.
func writeHostDocument(t *testing.T, name, agentBlock string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, name)
	document := generationDocument(root, "http://127.0.0.1:1/v1", agentBlock)
	if err := os.WriteFile(path, []byte(document), 0o644); err != nil {
		t.Fatalf("write the document: %v", err)
	}
	return path
}

// TestHostDocumentRefusesARetiredBudgetKey pins the strict decode of a retired budget key.
//   - the key the configuration surface retired is refused, not read past
//   - the refusal names the nested field it landed on, so a leftover declaration is read off the error
func TestHostDocumentRefusesARetiredBudgetKey(t *testing.T) {
	path := writeHostDocument(t, "tagent.yaml", "    context_window: 128000\n    summary_budget_bytes: 512\n")
	_, err := loadHostDocument(path)
	if err == nil {
		t.Fatalf("the document carrying the retired summary_budget_bytes was read, want the strict decode to refuse it")
	}
	if !errors.Is(err, config.ErrUnknownConfigKey) {
		t.Fatalf("the refusal of the retired budget key = %v, want it classified as a key outside the schema", err)
	}
	if !strings.Contains(err.Error(), "agents.user.summary_budget_bytes") {
		t.Fatalf("the refusal = %v, want it naming the retired agents.user.summary_budget_bytes", err)
	}
}

// TestHostDocumentDecodesDeployedYamlWithoutRemovedKeys pins the deployed document shape one budget knob leaves behind.
//
//   - a document naming the memory tier beside context_window alone decodes, declares and plans
//   - the mapped declaration carries the declared window, and the plan carries the declared tier
//   - the plan states the archive directory beside the tier's path: a deployment naming no archive key keeps its archive at <path>.archive
//   - the storage the plan carries is a config the ledger opens, so the tier the plan names is consumed and not only stated
//   - none of the removed budget keys is required for either step
//
// 契约: docs/wiki/platform/platform-subsystems.md#config-surface
func TestHostDocumentDecodesDeployedYamlWithoutRemovedKeys(t *testing.T) {
	const declaredWindow = 64000
	root := t.TempDir()
	store := filepath.Join(root, "store")
	path := filepath.Join(root, "tagent.yaml")
	document := "entry: user\n" +
		"provider: local\n" +
		"model: model-a\n" +
		"prompt_dir: " + root + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  user:\n" +
		"    context_window: " + fmt.Sprint(declaredWindow) + "\n" +
		"    memory:\n" +
		"      type: localfile\n" +
		"      path: " + store + "\n"
	if err := os.WriteFile(path, []byte(document), 0o644); err != nil {
		t.Fatalf("write the deployed document: %v", err)
	}

	doc, err := loadHostDocument(path)
	if err != nil {
		t.Fatalf("load the deployed document = %v, want the declaration read with no removed budget key beside it", err)
	}
	decl, err := doc.Declaration()
	if err != nil {
		t.Fatalf("declare the deployed document = %v, want the memory tier mapped beside the declared window", err)
	}
	spec := specNamed(t, decl, "user")
	if spec.ContextWindow != declaredWindow {
		t.Fatalf("the mapped declaration carries the window %d, want the declared %d", spec.ContextWindow, declaredWindow)
	}

	plan, err := MemoryPlanOf(decl, "", "")
	if err != nil {
		t.Fatalf("plan the deployed declaration = %v, want the declared tier merged", err)
	}
	storage := plan.Storage()
	if storage == nil {
		t.Fatalf("the plan carries no storage tier, want the tier agent %q declares", "user")
	}
	if string(storage.Type) != "localfile" || storage.Root != store {
		t.Fatalf("the plan carries the tier %q at %q, want localfile at %q", storage.Type, storage.Root, store)
	}
	archiveRoot := filepath.Clean(store) + ".archive"
	if got := filepath.Clean(storage.ArchiveRoot); got != archiveRoot {
		t.Errorf("the plan states the archive root %q, want the %q the declared path derives: a deployment naming no archive key archives beside its data path", storage.ArchiveRoot, archiveRoot)
	}

	tier, err := ledger.OpenTier(context.Background(), *storage)
	if err != nil {
		t.Fatalf("open the ledger over the tier the plan carries (type %q at %q) = %v, want the config the declared tier maps to", storage.Type, storage.Root, err)
	}
	defer func() { _ = tier.Close() }()
}

// TestDeployedYamlDecodesAfterKeyRemoval pins the repository deployment document after retired keys are removed.
func TestDeployedYamlDecodesAfterKeyRemoval(t *testing.T) {
	const path = "../examples/wechat-bot/tagent.yaml"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the deployed document: %v", err)
	}
	for _, key := range []string{"replay_window:", "summary_budget_bytes:", "hot_log_max_bytes:", "archive_max_age:", "long_context_tokens:"} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("the deployed document still declares the retired key %q", key)
		}
	}
	doc, err := loadHostDocument(path)
	if err != nil {
		t.Fatalf("load the deployed document: %v", err)
	}
	decl, err := doc.Declaration()
	if err != nil {
		t.Fatalf("declare the deployed document: %v", err)
	}
	if _, err := MemoryPlanOf(decl, "", ""); err != nil {
		t.Fatalf("plan the deployed document: %v", err)
	}
}
