package host

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/SpellingDragon/tagent/cli"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/query"
	trpcopenai "trpc.group/trpc-go/trpc-agent-go/model/openai"
)

// hostRepoRoot resolves the repository root from the integration test package.
func hostRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repo root %s carries no go.mod: %v", root, err)
	}
	return root
}

// hostRunCommand runs one command in dir and fails the test on a non-zero exit.
func hostRunCommand(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s failed in %s: %v\n%s", name, strings.Join(args, " "), dir, err, out)
	}
}

// hostRunCommandExpectFailure runs one command and requires a non-zero exit.
func hostRunCommandExpectFailure(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("%s %s unexpectedly succeeded in %s\n%s", name, strings.Join(args, " "), dir, out)
	}
	return string(out)
}

// TestCLIAndExampleHostsBuildAndRunCleanlyOnStaticUniformKernel is the positive C13 anchor over the static uniform kernel.
func TestCLIAndExampleHostsBuildAndRunCleanlyOnStaticUniformKernel(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	repo := hostRepoRoot(t)

	provider := newScriptedProvider(t)
	native := trpcopenai.New("model-entry", trpcopenai.WithAPIKey("test-key"), trpcopenai.WithBaseURL(provider.endpoint()))
	decl := &config.Declaration{
		Entry:  "user",
		Agents: []config.AgentSpec{{ID: "user", Model: "model-entry"}},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		event.AgentID("user"): {Model: native},
	})
	if err != nil {
		t.Fatalf("assembly.Assemble failed: %v", err)
	}
	addr := event.Address{AgentID: "user", SessionID: "c13-positive-session"}
	turn, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "c13-direct-invoke",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "direct static invocation"}},
	})
	if err != nil {
		t.Fatalf("direct Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("direct turn terminal = %v, want completed", turn.Terminal)
	}

	shell := cli.NewCLI(run, query.AuthorizationScope{Agents: []event.AgentID{"user"}, Sessions: []event.Address{addr}})
	var stdout, stderr bytes.Buffer
	code := shell.Main(ctx, []string{
		"invoke",
		"-agent", "user",
		"-session", "c13-cli-session",
		"-invocation", "c13-cli-invoke",
		"-text", "hello through cli",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("cli invoke exit = %d, stderr = %s", code, stderr.String())
	}
	var cliOut struct {
		InvocationID string     `json:"invocation_id"`
		Terminal     model.Kind `json:"terminal"`
		Decisions    int        `json:"decisions"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &cliOut); err != nil || cliOut.Terminal != model.KindCompleted || cliOut.Decisions == 0 {
		t.Fatalf("cli invoke stdout = %q (err=%v), want completed terminal with decisions", stdout.String(), err)
	}
	if _, err := run.Close(ctx, agent.CloseRequest{Deadline: time.Now().Add(10 * time.Second)}); err != nil {
		t.Fatalf("direct run Close failed: %v", err)
	}

	hostRunCommand(t, repo, "go", "build", "./...")
	hostRunCommand(t, filepath.Join(repo, "examples", "cli-host"), "go", "build", "./...")
	hostRunCommand(t, filepath.Join(repo, "examples", "wechat-bot"), "go", "build", "./...")

	hostRunCommand(t, repo, "python3", "scripts/gates/check_runtime_architecture.py", "--check-policy", "--json")
	hostRunCommand(t, repo, "python3", "scripts/gates/check_runtime_architecture.py", "--implementation", "--json")
	hostRunCommand(t, repo, "python3", "scripts/gates/check_durable_truth_registry.py")
	hostRunCommand(t, repo, "python3", "scripts/gates/check_plugin_mounting.py")
	hostRunCommand(t, repo, "python3", "scripts/gates/check_assembly_symbols.py")
	hostRunCommand(t, repo, "python3", "scripts/gates/check_schema_allowlist.py")
	hostRunCommand(t, repo, "python3", "scripts/gates/check_feature_boundary.py")
	hostRunCommand(t, repo, "python3", "scripts/gates/check_dead_producers.py")
	hostRunCommand(t, repo, "go", "run", "./scripts/codetools", "event-ownership", "--check")
}

// TestArchitectureGuardsRejectBypassAndRemovedLegacyConfig is the negative C13 anchor for removed old configuration and guard rejections.
func TestArchitectureGuardsRejectBypassAndRemovedLegacyConfig(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	repo := hostRepoRoot(t)

	for _, legacy := range []string{
		"reload: { enabled: true }\n",
		"archive: { enabled: true }\n",
		"retention_windows: { days: 7 }\n",
		"config_watch: { interval: 5s }\n",
		"unknown_field: true\n",
	} {
		work := t.TempDir()
		storage := filepath.Join(work, "storage")
		body := "entry: user\n" +
			"provider: local\n" +
			"model: model-entry\n" +
			"providers:\n" +
			"  local: { provider: openai, api_endpoint: \"http://127.0.0.1:1/v1\", api_key_env: TAGENT_TEST_API_KEY }\n" +
			"agents:\n" +
			"  user: {}\n" +
			"storage: { type: journal, root: " + storage + " }\n" + legacy
		path := filepath.Join(work, "tagent.yaml")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write legacy config: %v", err)
		}
		if _, err := assembly.Boot(path); !errors.Is(err, config.ErrUnknownConfigKey) {
			t.Fatalf("legacy field %q: Boot error = %v, want ErrUnknownConfigKey", strings.TrimSpace(legacy), err)
		}
		entries, err := os.ReadDir(work)
		if err != nil {
			t.Fatalf("read work dir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "tagent.yaml" {
			t.Fatalf("legacy field %q: work dir entries = %+v, want only tagent.yaml", strings.TrimSpace(legacy), entries)
		}
		if _, err := os.Stat(storage); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("legacy field %q: storage root was created before strict decode refused: %v", strings.TrimSpace(legacy), err)
		}
	}

	for _, script := range []string{
		"scripts/gates/test_check_runtime_architecture.py",
		"scripts/gates/test_check_plugin_mounting.py",
		"scripts/gates/test_check_assembly_symbols.py",
		"scripts/gates/test_check_durable_truth_registry.py",
		"scripts/gates/test_check_schema_allowlist.py",
		"scripts/gates/test_check_dead_producers.py",
		"scripts/gates/test_check_feature_boundary.py",
	} {
		hostRunCommand(t, repo, "python3", script)
	}

	rawPolicy, err := os.ReadFile(filepath.Join(repo, "golden", "runtime", "architecture.json"))
	if err != nil {
		t.Fatalf("read architecture golden: %v", err)
	}
	var policy map[string]any
	if err := json.Unmarshal(rawPolicy, &policy); err != nil {
		t.Fatalf("decode architecture golden: %v", err)
	}
	edges, _ := policy["edges"].([]any)
	if len(edges) == 0 {
		t.Fatalf("architecture golden has no edges")
	}
	firstEdge, _ := edges[0].(map[string]any)
	firstEdge["allow"] = append(firstEdge["allow"].([]any), "*")
	tampered, err := json.Marshal(policy)
	if err != nil {
		t.Fatalf("encode tampered policy: %v", err)
	}
	tamperedPath := filepath.Join(t.TempDir(), "architecture.json")
	if err := os.WriteFile(tamperedPath, tampered, 0o644); err != nil {
		t.Fatalf("write tampered policy: %v", err)
	}
	hostRunCommandExpectFailure(t, repo, "python3", "scripts/gates/check_runtime_architecture.py", "--golden", tamperedPath, "--check-policy", "--json")

	provider := newScriptedProvider(t)
	root := t.TempDir()
	extra := "plugins:\n" +
		"  - name: compress\n" +
		"    with: { context_window: 32000 }\n" +
		"  - name: approval\n" +
		"    with: { ttl: 5m }\n" +
		"  - name: governance\n" +
		"    with:\n" +
		"      risk_rules:\n" +
		"        - { tool: skill_load, level: high, action: deny }\n"
	cfgPath := hostBootDocument(t, root, provider.endpoint(), extra)
	host, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("Boot compliant parameterized config failed: %v", err)
	}
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "c13-negative-compliant",
		Address:      event.Address{AgentID: "user", SessionID: "c13-negative-session"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "compliant run"}},
	})
	if err != nil {
		t.Fatalf("Invoke on compliant host failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("compliant turn terminal = %v, want completed", turn.Terminal)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close on compliant host failed: %v", err)
	}
}
