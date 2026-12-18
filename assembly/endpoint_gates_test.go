package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/tests/integration/acceptance"
)

type endpointGateModel struct{}

func (m *endpointGateModel) Info() model.Info { return model.Info{Name: "endpoint-gate-model"} }

func (m *endpointGateModel) GenerateContent(_ context.Context, _ *model.Request) (<-chan *model.Response, error) {
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "endpoint-gate-ok"}}},
		Done:    true,
	}
	close(ch)
	return ch, nil
}

func endpointGateRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("resolve working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not find repository go.mod above %s", dir)
		}
		dir = parent
	}
}

func endpointGateContains(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func endpointGateVerifyTestFuncExists(t *testing.T, repoRoot, ref string) {
	t.Helper()
	parts := strings.SplitN(ref, ":", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		t.Fatalf("scenario anchor %q must have package:FuncName form", ref)
	}
	pkgDir := filepath.Join(repoRoot, filepath.FromSlash(parts[0]))
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		t.Fatalf("read package dir for anchor %q: %v", ref, err)
	}
	fset := token.NewFileSet()
	found := false
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		filePath := filepath.Join(pkgDir, entry.Name())
		parsed, err := parser.ParseFile(fset, filePath, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filePath, err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Recv == nil && fn.Name != nil && fn.Name.Name == parts[1] {
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		t.Errorf("scenario anchor %q is dangling: top-level test function not found in %s", ref, pkgDir)
	}
}

// TestEndpointGuardsZeroExceptionsAndWeChatConfigsStrictValid checks zero-exception registries, scenario anchors, and WeChat YAMLs.
func TestEndpointGuardsZeroExceptionsAndWeChatConfigsStrictValid(t *testing.T) {
	repoRoot := endpointGateRepoRoot(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	decl := &config.Declaration{
		Entry:  "main",
		Agents: []config.AgentSpec{{ID: "main", Model: "endpoint-gate-model"}},
	}
	run, err := Assemble(
		ctx,
		decl,
		map[event.AgentID]NativeAgent{"main": {Model: &endpointGateModel{}}},
		WithStorage(ledger.StorageConfig{Type: ledger.StorageMemory}),
	)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}
	turn, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "endpoint-gate-inv",
		Address:      event.Address{AgentID: "main", SessionID: "endpoint-gate-session"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "ping"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("Invoke terminal = %v, want completed", turn.Terminal)
	}
	if _, err := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	var allowlist struct {
		GenericKeys []string `json:"generic_keys"`
		Exceptions  []any    `json:"exceptions"`
	}
	allowlistRaw, err := os.ReadFile(filepath.Join(repoRoot, "golden", "runtime", "schema_allowlist.json"))
	if err != nil {
		t.Fatalf("read schema_allowlist.json: %v", err)
	}
	if err := json.Unmarshal(allowlistRaw, &allowlist); err != nil {
		t.Fatalf("parse schema_allowlist.json: %v", err)
	}
	if len(allowlist.GenericKeys) == 0 {
		t.Errorf("schema_allowlist.json generic_keys is empty")
	}
	if len(allowlist.Exceptions) != 0 {
		t.Errorf("schema_allowlist.json exceptions = %d, want 0", len(allowlist.Exceptions))
	}

	var arch struct {
		Edges []struct {
			From      string   `json:"from"`
			Allow     []string `json:"allow"`
			Forbidden []string `json:"forbidden"`
			Reason    string   `json:"reason"`
		} `json:"edges"`
	}
	archRaw, err := os.ReadFile(filepath.Join(repoRoot, "golden", "runtime", "architecture.json"))
	if err != nil {
		t.Fatalf("read architecture.json: %v", err)
	}
	if err := json.Unmarshal(archRaw, &arch); err != nil {
		t.Fatalf("parse architecture.json: %v", err)
	}
	sawGovernance, sawSubagent := false, false
	for _, edge := range arch.Edges {
		switch edge.From {
		case "features/evolution/governance":
			sawGovernance = true
			if endpointGateContains(edge.Allow, "runtime/task/approval") {
				t.Errorf("architecture.json features/evolution/governance allow still contains runtime/task/approval")
			}
			if !endpointGateContains(edge.Forbidden, "runtime/task/approval") {
				t.Errorf("architecture.json features/evolution/governance forbidden missing runtime/task/approval")
			}
		case "tool/subagent":
			sawSubagent = true
			if endpointGateContains(edge.Allow, "features/rl") {
				t.Errorf("architecture.json tool/subagent allow still contains features/rl")
			}
			if !endpointGateContains(edge.Forbidden, "features/rl") {
				t.Errorf("architecture.json tool/subagent forbidden missing features/rl")
			}
			if strings.Contains(edge.Reason, "Builder.Capture") {
				t.Errorf("architecture.json tool/subagent reason still mentions Builder.Capture: %s", edge.Reason)
			}
		}
	}
	if !sawGovernance || !sawSubagent {
		t.Fatalf("architecture.json missing expected edge entries (governance=%v, subagent=%v)", sawGovernance, sawSubagent)
	}

	var durableTruth struct {
		Surfaces []struct {
			ID string `json:"id"`
		} `json:"surfaces"`
	}
	durableRaw, err := os.ReadFile(filepath.Join(repoRoot, "golden", "runtime", "durable_truth.json"))
	if err != nil {
		t.Fatalf("read durable_truth.json: %v", err)
	}
	if err := json.Unmarshal(durableRaw, &durableTruth); err != nil {
		t.Fatalf("parse durable_truth.json: %v", err)
	}
	for _, surface := range durableTruth.Surfaces {
		if surface.ID == "assembly.trajectory-capture" {
			t.Errorf("durable_truth.json still contains stale surface assembly.trajectory-capture")
		}
	}

	scenariosPath := filepath.Join(repoRoot, "golden", "runtime", "scenarios.json")
	contract, err := acceptance.LoadScenarioContract(scenariosPath)
	if err != nil {
		t.Fatalf("LoadScenarioContract(%s) failed: %v", scenariosPath, err)
	}
	for _, scenario := range contract.Scenarios {
		endpointGateVerifyTestFuncExists(t, repoRoot, scenario.TestPackage+":"+scenario.TestName)
		for _, anchor := range scenario.AnchorTests {
			endpointGateVerifyTestFuncExists(t, repoRoot, anchor)
		}
	}

	wechatPath := filepath.Join(repoRoot, "examples", "wechat-bot", "tagent.yaml")
	wechatDoc, err := loadHostDocument(wechatPath)
	if err != nil {
		t.Fatalf("loadHostDocument(%s) failed: %v", wechatPath, err)
	}
	wechatDoc.PromptDir = filepath.Join(repoRoot, wechatDoc.PromptDir)
	wechatDecl, err := wechatDoc.Declaration()
	if err != nil {
		t.Fatalf("wechat tagent.yaml Declaration() failed: %v", err)
	}
	foundMeditation := false
	for _, spec := range wechatDecl.Agents {
		if spec.ID != "tagent" {
			continue
		}
		for _, mount := range spec.Plugins {
			if mount.Name == "meditation" && !mount.Disabled {
				foundMeditation = true
				bundle, buildErr := meditation.NewModule().Build(ctx, plugin.ModuleEnv{
					AgentID:   "tagent",
					PromptDir: wechatDoc.PromptDir,
				}, mount.With)
				if buildErr != nil {
					t.Errorf("wechat tagent.yaml meditation plugin params invalid: %v", buildErr)
				} else if bundle.Close != nil {
					_ = bundle.Close(ctx)
				}
			}
		}
	}
	if !foundMeditation {
		t.Errorf("wechat tagent.yaml agents.tagent.plugins missing enabled meditation mount")
	}

	rlPath := filepath.Join(repoRoot, "examples", "wechat-bot", "tagent.rl.yaml")
	rlDoc, err := loadHostDocument(rlPath)
	if err != nil {
		t.Fatalf("loadHostDocument(%s) failed: %v", rlPath, err)
	}
	rlDoc.PromptDir = filepath.Join(repoRoot, rlDoc.PromptDir)
	rlDecl, err := rlDoc.Declaration()
	if err != nil {
		t.Fatalf("wechat tagent.rl.yaml Declaration() failed: %v", err)
	}
	foundGovernance := false
	for _, mount := range rlDecl.Plugins {
		if mount.Name == "governance" && !mount.Disabled {
			foundGovernance = true
			bundle, buildErr := governance.NewModule().Build(ctx, plugin.ModuleEnv{
				AgentID: "tagent",
			}, mount.With)
			if buildErr != nil {
				t.Errorf("wechat tagent.rl.yaml governance plugin params invalid: %v", buildErr)
			} else if bundle.Close != nil {
				_ = bundle.Close(ctx)
			}
		}
	}
	if !foundGovernance {
		t.Errorf("wechat tagent.rl.yaml top-level plugins missing enabled governance mount")
	}

	adrPath := filepath.Join(repoRoot, "docs", "adr", "0009-feature-endpoint-and-pure-three-hooks.md")
	adrBody, err := os.ReadFile(adrPath)
	if err != nil {
		t.Errorf("read ADR-0009 %s: %v", adrPath, err)
	} else if len(strings.TrimSpace(string(adrBody))) == 0 {
		t.Errorf("ADR-0009 %s is empty", adrPath)
	}
}

// TestEndpointGuardsRejectDanglingScenarioAnchorAndLegacySchemaException checks dangling anchors and retired sections fail closed.
func TestEndpointGuardsRejectDanglingScenarioAnchorAndLegacySchemaException(t *testing.T) {
	repoRoot := endpointGateRepoRoot(t)

	badScenarios := `{
  "schema_version": 1,
  "scopes": { "labels": ["deterministic"] },
  "scenarios": [
    {
      "id": "S99",
      "title": "dangling anchor rejection",
      "task_ids": ["05.502"],
      "test_package": "tests/integration/config",
      "test_name": "TestHostDocumentStrictDecodeAndPluginMounts",
      "status": "active",
      "scope": "deterministic",
      "anchor_tests": [
        "memory/ledger:TestNonExistentAnchorXYZ"
      ],
      "observations": {}
    }
  ]
}`
	badScenariosPath := filepath.Join(t.TempDir(), "scenarios.json")
	if err := os.WriteFile(badScenariosPath, []byte(badScenarios), 0o644); err != nil {
		t.Fatalf("write bad scenarios.json: %v", err)
	}
	if _, err := acceptance.LoadScenarioContract(badScenariosPath); !errors.Is(err, acceptance.ErrDanglingScenarioAnchor) {
		t.Errorf("LoadScenarioContract error = %v, want acceptance.ErrDanglingScenarioAnchor", err)
	}

	retiredDocs := []struct {
		label string
		body  string
	}{
		{
			label: "agent-meditation",
			body:  "entry: user\nprovider: local\nmodel: m\nproviders:\n  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: K }\nagents:\n  user:\n    meditation: { enabled: true }\n",
		},
		{
			label: "top-level-governance",
			body:  "entry: user\nprovider: local\nmodel: m\nproviders:\n  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: K }\ngovernance:\n  enabled: true\nagents:\n  user: {}\n",
		},
		{
			label: "top-level-storage",
			body:  "entry: user\nprovider: local\nmodel: m\nproviders:\n  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: K }\nstorage: { type: memory }\nagents:\n  user: {}\n",
		},
	}
	for _, tc := range retiredDocs {
		docPath := filepath.Join(t.TempDir(), tc.label+".yaml")
		if err := os.WriteFile(docPath, []byte(tc.body), 0o644); err != nil {
			t.Fatalf("write %s yaml: %v", tc.label, err)
		}
		if _, err := loadHostDocument(docPath); !errors.Is(err, config.ErrUnknownConfigKey) {
			t.Errorf("%s: loadHostDocument error = %v, want config.ErrUnknownConfigKey", tc.label, err)
		}
	}

	badHostYAML := "provider: local\nagents:\n  alpha:\n    model: m\n    meditation:\n      enabled: true\n"
	badHostPath := filepath.Join(t.TempDir(), "bad_host.yaml")
	if err := os.WriteFile(badHostPath, []byte(badHostYAML), 0o644); err != nil {
		t.Fatalf("write bad host yaml: %v", err)
	}
	cmd := exec.Command(
		"python3",
		filepath.Join(repoRoot, "scripts", "gates", "check_schema_allowlist.py"),
		"--root", repoRoot,
		"--registry", filepath.Join("golden", "runtime", "schema_allowlist.json"),
		"--document", badHostPath,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Errorf("check_schema_allowlist.py unexpectedly accepted agents.alpha.meditation under zero-exception registry; output:\n%s", string(out))
	} else if !strings.Contains(string(out), "meditation") || !strings.Contains(string(out), "no reviewed exception") {
		t.Errorf("check_schema_allowlist.py error output missing expected meditation R1 rejection:\n%s", string(out))
	}
}
