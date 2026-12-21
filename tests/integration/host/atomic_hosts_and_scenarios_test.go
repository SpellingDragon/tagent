package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/tests/integration/acceptance"
	"gopkg.in/yaml.v3"
	trpcopenai "trpc.group/trpc-go/trpc-agent-go/model/openai"
)

func setPlaceholderProviderKeys(t *testing.T, decl *config.Declaration) {
	t.Helper()
	for _, provider := range decl.Providers {
		if env := strings.TrimSpace(provider.APIKeyEnv); env != "" {
			t.Setenv(env, "placeholder-test-key")
		}
	}
	for _, server := range decl.Servers {
		if env := strings.TrimSpace(server.APIKeyEnv); env != "" {
			t.Setenv(env, "placeholder-test-key")
		}
	}
	for _, spec := range decl.Agents {
		if env := strings.TrimSpace(spec.Memory.Engine.Embedding.APIKeyEnv); env != "" {
			t.Setenv(env, "placeholder-test-key")
		}
	}
}

func assertNoLegacyWeChatYAMLFields(t *testing.T, label string, raw []byte) {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", label, err)
	}
	if appMap, ok := doc["app"].(map[string]any); ok {
		if wechatMap, ok := appMap["wechat"].(map[string]any); ok {
			for _, key := range []string{"approval_enabled", "approval_dir", "approval_ttl_minutes"} {
				if _, exists := wechatMap[key]; exists {
					t.Errorf("%s still contains retired app.wechat.%s", label, key)
				}
			}
		}
	}
	if agents, ok := doc["agents"].(map[string]any); ok {
		for id, entry := range agents {
			spec, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if _, exists := spec["read_root"]; exists {
				t.Errorf("%s agent %q still contains retired read_root", label, id)
			}
		}
	}
}

func assertDeclarationAssetsExist(t *testing.T, label, wechatDir string, decl *config.Declaration) {
	t.Helper()
	promptBase := wechatDir
	if strings.TrimSpace(decl.PromptDir) != "" {
		if filepath.IsAbs(decl.PromptDir) {
			promptBase = decl.PromptDir
		} else {
			promptBase = filepath.Join(wechatDir, filepath.FromSlash(decl.PromptDir))
		}
	}
	for _, spec := range decl.Agents {
		for _, ref := range spec.Files {
			if strings.HasPrefix(ref.Path, "builtin:") {
				continue
			}
			if ref.Path == "USER.md" || ref.Path == "TOOLS.md" {
				t.Errorf("%s agent %q still references phantom prompt %q", label, spec.ID, ref.Path)
			}
			full := filepath.Join(promptBase, filepath.FromSlash(ref.Path))
			if _, err := os.Stat(full); err != nil {
				t.Errorf("%s agent %q prompt file %q missing at %s: %v", label, spec.ID, ref.Path, full, err)
			}
		}
		for _, toolRef := range spec.Tools {
			if strings.TrimSpace(toolRef.DescriptionFile) == "" || strings.HasPrefix(toolRef.DescriptionFile, "builtin:") {
				continue
			}
			full := filepath.Join(promptBase, filepath.FromSlash(toolRef.DescriptionFile))
			if _, err := os.Stat(full); err != nil {
				t.Errorf("%s agent %q tool description_file %q missing at %s: %v", label, spec.ID, toolRef.DescriptionFile, full, err)
			}
		}
	}
}

func writeIsolatedWeChatBootCopy(t *testing.T, wechatDir, srcYAML string) string {
	t.Helper()
	raw, err := os.ReadFile(srcYAML)
	if err != nil {
		t.Fatalf("read %s: %v", srcYAML, err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode %s: %v", srcYAML, err)
	}
	if promptDir, _ := doc["prompt_dir"].(string); promptDir != "" && !filepath.IsAbs(promptDir) {
		doc["prompt_dir"] = filepath.Join(wechatDir, filepath.FromSlash(promptDir))
	}
	isolatedDataDir := filepath.Join(t.TempDir(), "data")
	isolatedFileBaseRoot := filepath.Join(t.TempDir(), "file-base")
	if agents, ok := doc["agents"].(map[string]any); ok {
		for _, entry := range agents {
			spec, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if mem, ok := spec["memory"].(map[string]any); ok {
				mem["path"] = isolatedDataDir
			}
			if dirs, ok := spec["skill_dirs"].([]any); ok {
				for i, item := range dirs {
					if dirStr, ok := item.(string); ok && dirStr != "" && !filepath.IsAbs(dirStr) {
						dirs[i] = filepath.Join(wechatDir, filepath.FromSlash(dirStr))
					}
				}
			}
			if fileMap, ok := spec["file"].(map[string]any); ok {
				if baseDir, ok := fileMap["base_dir"].(string); ok && baseDir != "" && !filepath.IsAbs(baseDir) {
					rel := filepath.Clean(filepath.FromSlash(baseDir))
					if rel == "." {
						fileMap["base_dir"] = wechatDir
					} else {
						isolatedBase := filepath.Join(isolatedFileBaseRoot, rel)
						if err := os.MkdirAll(isolatedBase, 0o755); err != nil {
							t.Fatalf("mkdir isolated file.base_dir %s: %v", isolatedBase, err)
						}
						fileMap["base_dir"] = isolatedBase
					}
				}
				if roots, ok := fileMap["read_roots"].([]any); ok {
					for i, item := range roots {
						if rootStr, ok := item.(string); ok && rootStr != "" && !filepath.IsAbs(rootStr) {
							roots[i] = filepath.Join(wechatDir, filepath.FromSlash(rootStr))
						}
					}
				}
			}
		}
	}
	encoded, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal isolated copy of %s: %v", srcYAML, err)
	}
	dst := filepath.Join(t.TempDir(), filepath.Base(srcYAML))
	if err := os.WriteFile(dst, encoded, 0o644); err != nil {
		t.Fatalf("write isolated copy %s: %v", dst, err)
	}
	return dst
}

// TestWeChatAndCLIHostsAtomicConfigAndAllSymptomAnchorsGreen checks migrated WeChat YAMLs, isolated-CWD Boot, minimal Assemble, and golden scenarios.
func TestWeChatAndCLIHostsAtomicConfigAndAllSymptomAnchorsGreen(t *testing.T) {
	repo := hostRepoRoot(t)
	wechatDir := filepath.Join(repo, "examples", "wechat-bot")

	origCWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	unrelatedCWD := t.TempDir()
	if err := os.Chdir(unrelatedCWD); err != nil {
		t.Fatalf("chdir %s: %v", unrelatedCWD, err)
	}
	t.Cleanup(func() { _ = os.Chdir(origCWD) })

	for _, name := range []string{"tagent.yaml", "tagent.rl.yaml"} {
		cfgPath := filepath.Join(wechatDir, name)
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("read %s: %v", cfgPath, err)
		}
		assertNoLegacyWeChatYAMLFields(t, name, raw)
		decl, err := config.LoadDeclaration(cfgPath)
		if err != nil {
			t.Errorf("config.LoadDeclaration(%s) failed: %v", name, err)
			continue
		}
		assertDeclarationAssetsExist(t, name, wechatDir, decl)
		setPlaceholderProviderKeys(t, decl)

		isolatedPath := writeIsolatedWeChatBootCopy(t, wechatDir, cfgPath)
		host, err := assembly.Boot(isolatedPath, assembly.WithSender(&hostRecordingSender{}))
		if err != nil {
			t.Errorf("assembly.Boot(%s) from unrelated CWD failed: %v", name, err)
			continue
		}
		if name == "tagent.yaml" && host.Approvals() == nil {
			t.Errorf("assembly.Boot(tagent.yaml) returned nil host.Approvals()")
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := host.Close(closeCtx); err != nil {
			t.Errorf("host.Close(%s) failed: %v", name, err)
		}
		closeCancel()
	}

	rawRLPath := filepath.Join(wechatDir, "tagent.rl.yaml")
	beforeEntries, err := os.ReadDir(unrelatedCWD)
	if err != nil {
		t.Fatalf("read unrelated CWD before raw Boot: %v", err)
	}
	rlHost, err := assembly.Boot(rawRLPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("assembly.Boot(raw %s) from unrelated CWD failed: %v", rawRLPath, err)
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := rlHost.Close(closeCtx); err != nil {
		t.Errorf("rlHost.Close(raw tagent.rl.yaml) failed: %v", err)
	}
	closeCancel()
	afterEntries, err := os.ReadDir(unrelatedCWD)
	if err != nil {
		t.Fatalf("read unrelated CWD after raw Boot: %v", err)
	}
	if len(afterEntries) != len(beforeEntries) {
		t.Errorf("assembly.Boot(raw tagent.rl.yaml) leaked entries into unrelated CWD: before=%v after=%v", beforeEntries, afterEntries)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	provider := newScriptedProvider(t)
	native := trpcopenai.New("cli-min-model", trpcopenai.WithAPIKey("test-key"), trpcopenai.WithBaseURL(provider.endpoint()))
	cliDecl := &config.Declaration{
		Entry:  "assistant",
		Agents: []config.AgentSpec{{ID: "assistant", Model: "cli-min-model"}},
	}
	run, err := assembly.Assemble(ctx, cliDecl, map[event.AgentID]assembly.NativeAgent{
		"assistant": {Model: native},
	}, assembly.WithStorage(ledger.StorageConfig{Type: ledger.StorageMemory}))
	if err != nil {
		t.Fatalf("assembly.Assemble(cli-host equivalent) failed: %v", err)
	}
	turn, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "cli-atomic-inv",
		Address:      event.Address{AgentID: "assistant", SessionID: "cli-atomic-session"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "ping"}},
	})
	if err != nil || turn.Terminal != model.KindCompleted {
		t.Fatalf("cli-host equivalent Invoke = (%+v, %v), want completed", turn, err)
	}
	if _, err := run.Close(ctx, agent.CloseRequest{Deadline: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("cli-host equivalent Close failed: %v", err)
	}

	scenariosPath := filepath.Join(repo, "golden", "runtime", "scenarios.json")
	if os.Getenv(acceptance.ContractEnvVar) != "" {
		scenariosPath = acceptance.ContractPath()
	}
	if _, err := acceptance.LoadScenarioContract(scenariosPath); err != nil {
		t.Errorf("acceptance.LoadScenarioContract(%s) failed: %v", scenariosPath, err)
	}
}

// TestWeChatConfigRefusesLegacyDualTrackApprovalKeys verifies retired declaration keys and WeChat dual-track approval keys fail closed.
func TestWeChatConfigRefusesLegacyDualTrackApprovalKeys(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	repo := hostRepoRoot(t)

	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "read_root",
			body: "entry: user\nprovider: local\nmodel: m\nproviders:\n  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\nagents:\n  user:\n    read_root: .\n",
		},
		{
			name: "max_tool_iterations",
			body: "entry: user\nprovider: local\nmodel: m\nproviders:\n  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\nagents:\n  user:\n    max_tool_iterations: 5\n",
		},
		{
			name: "compress_threshold",
			body: "entry: user\nprovider: local\nmodel: m\nproviders:\n  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\nagents:\n  user:\n    context_window: 4096\n    compress_threshold: 0.75\n",
		},
		{
			name: "keep_recent_tasks",
			body: "entry: user\nprovider: local\nmodel: m\nproviders:\n  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\nagents:\n  user:\n    context_window: 4096\n    keep_recent_tasks: 2\n",
		},
	} {
		path := filepath.Join(t.TempDir(), tc.name+".yaml")
		if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		if _, err := config.LoadDeclaration(path); !errors.Is(err, config.ErrUnknownConfigKey) {
			t.Errorf("config.LoadDeclaration(%s) error = %v, want config.ErrUnknownConfigKey", tc.name, err)
		}
		if _, err := assembly.Boot(path); !errors.Is(err, config.ErrUnknownConfigKey) {
			t.Errorf("assembly.Boot(%s) error = %v, want config.ErrUnknownConfigKey", tc.name, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-run", "^TestWeChatAppConfigRefusesLegacyApprovalKeys$", "-count=1", "-v", ".")
	cmd.Dir = filepath.Join(repo, "examples", "wechat-bot")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("wechat-bot dual-track approval refusal test failed: %v\n%s", err, out)
	}
}
