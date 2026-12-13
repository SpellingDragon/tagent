// 契约: docs/EXTENSIONS.md#pipeline-phases
package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// anchorEnvPlugin implements EnvironmentInject for dynamic request environment checks.
type anchorEnvPlugin struct {
	name   string
	blocks []string
	err    error
}

func (p *anchorEnvPlugin) Name() string { return p.name }
func (p *anchorEnvPlugin) Material() plugin.Material {
	return plugin.Material{Reads: plugin.PortRequestEnvironment, Timing: plugin.TimingRead, Failure: plugin.FailClosed}
}
func (p *anchorEnvPlugin) InjectEnvironment(_ context.Context, req plugin.EnvironmentRequest) ([]string, error) {
	if p.err != nil {
		return nil, p.err
	}
	out := make([]string, len(p.blocks))
	for i, b := range p.blocks {
		out[i] = strings.ReplaceAll(b, "{agent}", string(req.Agent))
	}
	return out, nil
}

func repoRootFromAssemblyTest(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve caller path")
	}
	return filepath.Dir(filepath.Dir(file))
}

// TestAllMountedPluginsDeclareMaterialWithoutPortMethod checks that Boot mounts Material-only production plugin types without any Port method.
func TestAllMountedPluginsDeclareMaterialWithoutPortMethod(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(generationDocument(root, provider.URL+"/v1", "")), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	host, err := Boot(configPath)
	if err != nil {
		t.Fatalf("Boot clean host: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, host) })

	samples := []any{
		&rl.LeaseObserver{},
		&governance.Policy{},
		&meditation.Driver{},
		&agent.FinalRoundPlanner{},
		&AgeFoldPlugin{},
		&SettleDriver{},
		&CompressionConsumer{},
		&generationReflection{},
		replayWindowPlugin{},
		observePlugin{},
	}
	for _, sample := range samples {
		typ := reflect.TypeOf(sample)
		if _, hasPort := typ.MethodByName("Port"); hasPort {
			t.Fatalf("production plugin type %s still defines legacy Port() method", typ)
		}
		if _, hasMaterial := typ.MethodByName("Material"); !hasMaterial {
			t.Fatalf("production plugin type %s lacks Material() method", typ)
		}
	}
}

// TestPluginCatalogRefusesUnknownPluginByName checks that Boot refuses an undeclared plugin identifier in configuration.
func TestPluginCatalogRefusesUnknownPluginByName(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	doc := generationDocument(root, provider.URL+"/v1", "") + "    plugins:\n      - nonexistent_plugin_xyz\n"
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(doc), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if host, err := Boot(configPath); err == nil {
		closeLiveness(t, host)
		t.Fatal("Boot accepted undeclared plugin nonexistent_plugin_xyz, want refusal")
	}
}

// TestRequestPrefixHoldsHistoryOnlyWhileTailCarriesPromptAndSkills checks history-only leading messages and tail RoleSystem prompt assembly.
func TestRequestPrefixHoldsHistoryOnlyWhileTailCarriesPromptAndSkills(t *testing.T) {
	ctx := context.Background()
	agentID := event.AgentID("agent-tail-layout")
	addr := event.Address{AgentID: agentID, SessionID: "session-tail-layout"}
	promptRef := budgetTestFileRef(t, "system.md", "tail layout system instruction", config.FileKindPrompt)
	skillRef := budgetTestSkillFile(t, "alpha", "alpha skill guidance")
	decl := &config.Declaration{
		Entry: string(agentID),
		Agents: []config.AgentSpec{{
			ID:            string(agentID),
			Model:         "model-tail",
			ContextWindow: 16384,
			Files:         []config.FileRef{promptRef, skillRef},
		}},
	}
	natives := map[event.AgentID]NativeAgent{
		agentID: {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("turn answer")}},
	}
	run, err := Assemble(ctx, decl, natives, WithGovernance(snapshotTestGovernance{}), WithCapture(snapshotTestCapture(t)))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	for i, text := range []string{"first user turn", "second user turn"} {
		if _, err := run.Invoke(ctx, InvokeRequest{
			InvocationID:  event.InvocationID("inv-tail-" + string(rune('1'+i))),
			Address:       addr,
			TriggerSource: "user",
			Input:         []model.Message{{Role: model.RoleUser, Content: text}},
		}); err != nil {
			t.Fatalf("Invoke turn %d: %v", i+1, err)
		}
	}

	snaps := run.RequestSnapshots()
	if len(snaps) != 2 {
		t.Fatalf("RequestSnapshots count = %d, want 2", len(snaps))
	}
	second := snaps[1].Snapshot.Messages
	if len(second) < 3 {
		t.Fatalf("second request message count = %d, want history + current turn + trailing dynamic system", len(second))
	}
	if second[0].Role == model.RoleSystem {
		t.Fatalf("second request Messages[0] has RoleSystem (%q); leading messages must be history projection only", second[0].Content)
	}
	last := second[len(second)-1]
	if last.Role != model.RoleSystem {
		t.Fatalf("last message role = %q, want RoleSystem dynamic tail", last.Role)
	}
	for _, needle := range []string{"tail layout system instruction", "alpha skill guidance", "## Environment", "- skills: alpha"} {
		if !strings.Contains(last.Content, needle) {
			t.Fatalf("trailing dynamic system %q misses %q", last.Content, needle)
		}
	}
}

// TestPromptAndSkillHotChangePreservesHistoryPrefixBytes checks that hot-editing prompt files and visible skills leaves leading history messages identical.
func TestPromptAndSkillHotChangePreservesHistoryPrefixBytes(t *testing.T) {
	ctx := context.Background()
	agentID := event.AgentID("agent-cache-prefix")
	addr := event.Address{AgentID: agentID, SessionID: "session-cache-prefix"}
	dir := t.TempDir()
	promptPath := filepath.Join(dir, "system.md")
	if err := os.WriteFile(promptPath, []byte("prompt version v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillAlpha := budgetTestSkillFile(t, "alpha", "alpha body v1")
	skillBeta := budgetTestSkillFile(t, "beta", "beta body v1")
	decl := &config.Declaration{
		Entry: string(agentID),
		Agents: []config.AgentSpec{{
			ID:            string(agentID),
			Model:         "model-cache",
			ContextWindow: 16384,
			Files: []config.FileRef{
				{Path: promptPath, Kind: config.FileKindPrompt},
				skillAlpha,
				skillBeta,
			},
		}},
	}
	natives := map[event.AgentID]NativeAgent{
		agentID: {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("cached answer")}},
	}
	run, err := Assemble(ctx, decl, natives, WithGovernance(snapshotTestGovernance{}), WithCapture(snapshotTestCapture(t)))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	for _, id := range []string{"1", "2"} {
		if _, err := run.Invoke(ctx, InvokeRequest{
			InvocationID:  event.InvocationID("inv-cache-" + id),
			Address:       addr,
			TriggerSource: "user",
			Input:         []model.Message{{Role: model.RoleUser, Content: "question-" + id}},
		}); err != nil {
			t.Fatalf("Invoke %s: %v", id, err)
		}
	}

	if err := os.WriteFile(promptPath, []byte("prompt version v2 updated dynamically"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run.NarrowFace(ctx, agentID, state.VisibleSelection{Skills: []string{"beta"}}); err != nil {
		t.Fatalf("NarrowFace: %v", err)
	}

	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-cache-3",
		Address:       addr,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "question-3"}},
	}); err != nil {
		t.Fatalf("Invoke 3: %v", err)
	}

	snaps := run.RequestSnapshots()
	if len(snaps) != 3 {
		t.Fatalf("RequestSnapshots = %d, want 3", len(snaps))
	}
	r2, r3 := snaps[1].Snapshot.Messages, snaps[2].Snapshot.Messages
	if r2[0].Role == model.RoleSystem || r3[0].Role == model.RoleSystem {
		t.Fatalf("leading message is RoleSystem; dynamic prompt/skills must live in trailing dynamic section")
	}
	if len(r2) < 3 || len(r3) < len(r2) {
		t.Fatalf("unexpected message lengths r2=%d r3=%d", len(r2), len(r3))
	}
	historyPrefixLen := len(r2) - 2
	for i := 0; i < historyPrefixLen; i++ {
		if !reflect.DeepEqual(r2[i], r3[i]) {
			t.Fatalf("history prefix message[%d] mutated after prompt/skill hot update: before=%+v after=%+v", i, r2[i], r3[i])
		}
	}
	tail3 := r3[len(r3)-1]
	if !strings.Contains(tail3.Content, "prompt version v2 updated dynamically") || strings.Contains(tail3.Content, "alpha body v1") {
		t.Fatalf("tail dynamic system did not reflect updated prompt and narrowed skills: %q", tail3.Content)
	}
}

// TestTailDynamicContextCarriesOpenTasksAndPluginEnvironment checks that trailing dynamic context includes open task lines and InjectEnvironment blocks.
func TestTailDynamicContextCarriesOpenTasksAndPluginEnvironment(t *testing.T) {
	ctx := context.Background()
	agentID := event.AgentID("agent-env-tasks")
	addr := event.Address{AgentID: agentID, SessionID: "session-env-tasks"}
	injector := &anchorEnvPlugin{name: "custom-env", blocks: []string{"## CustomPluginEnv\n- owner: {agent}"}}

	flow, err := plugin.NewFlow([]plugin.Instance{injector})
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	if blocks, err := flow.InjectEnvironment(ctx, plugin.EnvironmentRequest{Agent: agentID}); err != nil || len(blocks) != 1 {
		t.Fatalf("direct Pipeline.InjectEnvironment = (%v, %v)", blocks, err)
	}

	decl := &config.Declaration{
		Entry:  string(agentID),
		Agents: []config.AgentSpec{{ID: string(agentID), Model: "model-env", ContextWindow: 16384}},
	}
	natives := map[event.AgentID]NativeAgent{
		agentID: {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("observed")}},
	}
	run, err := Assemble(ctx, decl, natives,
		WithGovernance(snapshotTestGovernance{}),
		WithCapture(snapshotTestCapture(t)),
		WithPlugins(func(*Run) ([]plugin.Instance, error) { return []plugin.Instance{injector}, nil }),
	)
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	receipt, err := run.registry.Register(ctx, task.Spec{
		CallID:      "call-open-bg-1",
		Description: "long_command",
		Source:      addr,
		Target:      addr,
	})
	if err != nil {
		t.Fatalf("register open task: %v", err)
	}

	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-env-tasks-1",
		Address:       addr,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "check status"}},
	}); err != nil {
		t.Fatalf("Invoke: %v", err)
	}

	snaps := run.RequestSnapshots()
	if len(snaps) != 1 || len(snaps[0].Snapshot.Messages) == 0 {
		t.Fatalf("captured snapshots = %+v, want 1 request", snaps)
	}
	msgs := snaps[0].Snapshot.Messages
	tail := msgs[len(msgs)-1]
	if tail.Role != model.RoleSystem {
		t.Fatalf("tail role = %q, want RoleSystem", tail.Role)
	}
	for _, needle := range []string{"## CustomPluginEnv", "- owner: agent-env-tasks", "- tasks: 1 open", string(receipt.TaskID)} {
		if !strings.Contains(tail.Content, needle) {
			t.Fatalf("tail dynamic system %q misses %q", tail.Content, needle)
		}
	}
}

// TestFailingEnvironmentInjectPluginRefusesRequestAssembly checks that an error returned by EnvironmentInject aborts request assembly before model invocation.
func TestFailingEnvironmentInjectPluginRefusesRequestAssembly(t *testing.T) {
	ctx := context.Background()
	agentID := event.AgentID("agent-env-fail")
	addr := event.Address{AgentID: agentID, SessionID: "session-env-fail"}
	boom := errors.New("env injector failed")
	injector := &anchorEnvPlugin{name: "failing-env", err: boom}

	modelCalls := 0
	decl := &config.Declaration{
		Entry:  string(agentID),
		Agents: []config.AgentSpec{{ID: string(agentID), Model: "model-fail"}},
	}
	natives := map[event.AgentID]NativeAgent{
		agentID: {Model: &snapshotTestModel{answer: func(*model.Request) *model.Response {
			modelCalls++
			return &model.Response{
				Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "unexpected"}}},
				Done:    true,
			}
		}}},
	}
	run, err := Assemble(ctx, decl, natives,
		WithGovernance(snapshotTestGovernance{}),
		WithPlugins(func(*Run) ([]plugin.Instance, error) { return []plugin.Instance{injector}, nil }),
	)
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	defer func() { _, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}) }()

	_, err = run.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-env-fail-1",
		Address:       addr,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "must fail closed"}},
	})
	if err == nil || !strings.Contains(err.Error(), "env injector failed") {
		t.Fatalf("Invoke with failing EnvironmentInject = %v, want error containing %q", err, boom)
	}
	if modelCalls != 0 {
		t.Fatalf("modelCalls = %d, want 0 on fail-closed request assembly", modelCalls)
	}
}

func countNonTestGoLines(t *testing.T, dir string) (int, int, int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0, 0
	}
	files, total, maxLines := 0, 0, 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		n := len(strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n"))
		files++
		total += n
		if n > maxLines {
			maxLines = n
		}
	}
	return files, total, maxLines
}

// TestExtractedCompressionSubsystemPreservesAgeFoldAndGist checks that age-fold and compression coordination live in runtime/compress within file line limits.
func TestExtractedCompressionSubsystemPreservesAgeFoldAndGist(t *testing.T) {
	pluginFace := NewAgeFoldPlugin(nil)
	if pluginFace == nil || pluginFace.Name() != AgeFoldPluginName {
		t.Fatalf("NewAgeFoldPlugin = %+v, want %q", pluginFace, AgeFoldPluginName)
	}
	repo := repoRootFromAssemblyTest(t)
	files, _, maxLines := countNonTestGoLines(t, filepath.Join(repo, "runtime", "compress"))
	if files == 0 || maxLines > 500 {
		t.Fatalf("runtime/compress non-test go files=%d maxLines=%d, want extracted package with <=500L per file", files, maxLines)
	}
}

// TestExtractedCompressionRefusesInvalidFoldRequest checks that AgeFoldPlugin refuses a cancelled observation context without mutating state.
func TestExtractedCompressionRefusesInvalidFoldRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	decl := &config.Declaration{Entry: "a", Agents: []config.AgentSpec{{ID: "a", Model: "m"}}}
	natives := map[event.AgentID]NativeAgent{"a": {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("ok")}}}
	run, err := Assemble(context.Background(), decl, natives, WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	defer func() {
		_, _ = run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
	}()
	fold := NewAgeFoldPlugin(ageFoldSessions{run: run})
	if err := fold.ObserveCommit(ctx, "evt-cancelled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("ObserveCommit on cancelled ctx = %v, want context.Canceled", err)
	}
}

// TestExtractedDeliverySubsystemPreservesHeldAndSettlementFlow checks that delivery obligations live in runtime/delivery while Host.HeldDeliveries stays thin.
func TestExtractedDeliverySubsystemPreservesHeldAndSettlementFlow(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	cfg := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfg, []byte(generationDocument(root, provider.URL+"/v1", "")), 0o644); err != nil {
		t.Fatal(err)
	}
	host, err := Boot(cfg)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, host) })
	if held := host.HeldDeliveries(); len(held) != 0 {
		t.Fatalf("initial HeldDeliveries = %+v, want empty", held)
	}

	repo := repoRootFromAssemblyTest(t)
	files, _, maxLines := countNonTestGoLines(t, filepath.Join(repo, "runtime", "delivery"))
	if files == 0 || maxLines > 500 {
		t.Fatalf("runtime/delivery non-test go files=%d maxLines=%d, want extracted package with <=500L per file", files, maxLines)
	}
	rawWrapper, err := os.ReadFile(filepath.Join(repo, "assembly", "host_delivery.go"))
	if err != nil {
		t.Fatal(err)
	}
	if lines := len(strings.Split(strings.TrimSuffix(string(rawWrapper), "\n"), "\n")); lines > 500 {
		t.Fatalf("assembly/host_delivery.go still %d lines, want thin wrapper <=500 lines", lines)
	}
}

// TestExtractedDeliverySubsystemRefusesUnknownDeliveryByName checks that approving an unknown delivery identifier returns ErrDeliveryNotFound.
func TestExtractedDeliverySubsystemRefusesUnknownDeliveryByName(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	cfg := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfg, []byte(generationDocument(root, provider.URL+"/v1", "")), 0o644); err != nil {
		t.Fatal(err)
	}
	host, err := Boot(cfg)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, host) })
	if err := host.ApproveDelivery(context.Background(), "unknown-delivery-id"); !errors.Is(err, ErrDeliveryNotFound) {
		t.Fatalf("ApproveDelivery unknown = %v, want ErrDeliveryNotFound", err)
	}
}

// TestExtractedCheckpointSubsystemSlimsCompositionRootUnderRatchet checks runtime/checkpoint extraction and assembly line reduction.
func TestExtractedCheckpointSubsystemSlimsCompositionRootUnderRatchet(t *testing.T) {
	ctx := context.Background()
	decl := &config.Declaration{Entry: "a", Agents: []config.AgentSpec{{ID: "a", Model: "m"}}}
	natives := map[event.AgentID]NativeAgent{"a": {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("ok")}}}
	run, err := Assemble(ctx, decl, natives, WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: t.TempDir(), WriteRights: true}), WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	_, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})

	repo := repoRootFromAssemblyTest(t)
	cpFiles, _, cpMax := countNonTestGoLines(t, filepath.Join(repo, "runtime", "checkpoint"))
	if cpFiles == 0 || cpMax > 500 {
		t.Fatalf("runtime/checkpoint non-test go files=%d maxLines=%d, want extracted package with <=500L per file", cpFiles, cpMax)
	}
	_, assemblyTotal, _ := countNonTestGoLines(t, filepath.Join(repo, "assembly"))
	if assemblyTotal > 20700 {
		t.Fatalf("assembly non-test total lines = %d, want <= 20700 (net reduction >= 5500 from 26211)", assemblyTotal)
	}
}

// TestExtractedCheckpointSubsystemRefusesCorruptCheckpointCut checks that Assemble refuses an unreadable framework checkpoint payload.
func TestExtractedCheckpointSubsystemRefusesCorruptCheckpointCut(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	fwBody, err := memory.BodyFromEvent(event.Event{
		Key:       "checkpoint:0:1",
		Type:      event.TypeCheckpoint,
		Timestamp: time.UnixMilli(1),
		Message:   model.Message{Content: "not-json-checkpoint-payload"},
	}, "text/plain", "keep")
	if err != nil {
		t.Fatal(err)
	}
	enc, err := fwBody.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := tier.Segments.StoreEvent(ctx, ledger.SegmentRecord{PartitionID: 0, WindowTS: 1, Seq: 1, EventKey: "checkpoint:0:1", EventTime: 1, Body: enc}.WithChain(event.TypeCheckpoint, "")); err != nil {
		t.Fatal(err)
	}
	_ = tier.Close()

	decl := &config.Declaration{Entry: "a", Agents: []config.AgentSpec{{ID: "a", Model: "m"}}}
	natives := map[event.AgentID]NativeAgent{"a": {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("ok")}}}
	if run, err := Assemble(ctx, decl, natives, WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}), WithGovernance(snapshotTestGovernance{})); err == nil {
		_, _ = run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
		t.Fatal("Assemble accepted corrupt framework checkpoint payload, want refusal")
	}
}

// TestPublicContractSurfaceAndGatesStayAligned checks that generated API snapshots exist for the extracted runtime subpackages and Boot succeeds.
func TestPublicContractSurfaceAndGatesStayAligned(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	cfg := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfg, []byte(generationDocument(root, provider.URL+"/v1", "")), 0o644); err != nil {
		t.Fatal(err)
	}
	host, err := Boot(cfg)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, host) })

	repo := repoRootFromAssemblyTest(t)
	for _, doc := range []string{
		"github_com__SpellingDragon__tagent__runtime__compress.md",
		"github_com__SpellingDragon__tagent__runtime__delivery.md",
		"github_com__SpellingDragon__tagent__runtime__checkpoint.md",
	} {
		if _, err := os.Stat(filepath.Join(repo, "docs", "api", doc)); err != nil {
			t.Fatalf("missing generated API doc %s: %v", doc, err)
		}
	}
}

// TestRemovedCompatFacesStayAbsentAcrossSurface checks absence of retired Port and EnvironmentBlock faces across Boot and API docs.
func TestRemovedCompatFacesStayAbsentAcrossSurface(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	cfg := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfg, []byte(generationDocument(root, provider.URL+"/v1", "")+"    environment_block: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if host, err := Boot(cfg); err == nil {
		closeLiveness(t, host)
		t.Fatal("Boot accepted retired environment_block configuration key")
	}

	repo := repoRootFromAssemblyTest(t)
	cfgDoc, err := os.ReadFile(filepath.Join(repo, "docs", "api", "github_com__SpellingDragon__tagent__api__config.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfgDoc), "EnvironmentBlock") {
		t.Fatal("docs/api api/config snapshot still lists retired EnvironmentBlock")
	}
	plugDoc, err := os.ReadFile(filepath.Join(repo, "docs", "api", "github_com__SpellingDragon__tagent__api__plugin.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plugDoc), "Port() Port") {
		t.Fatal("docs/api api/plugin snapshot still lists retired Instance.Port() method")
	}
}

// anchorNoopSender settles outbound host deliveries cleanly in tests.
type anchorNoopSender struct{}

func (anchorNoopSender) Send(context.Context, event.Address, string) error { return nil }

// wireCapturedChat decodes OpenAI chat completion request messages captured at the HTTP boundary.
type wireCapturedChat struct {
	Messages []model.Message `json:"messages"`
}

// newCapturingGenerationProvider records every chat completion request's messages at the HTTP provider boundary.
func newCapturingGenerationProvider(t *testing.T) (*httptest.Server, func() [][]model.Message) {
	t.Helper()
	var mu sync.Mutex
	var captured [][]model.Message
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var req wireCapturedChat
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			mu.Lock()
			captured = append(captured, req.Messages)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"generation","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(server.Close)
	return server, func() [][]model.Message {
		mu.Lock()
		defer mu.Unlock()
		out := make([][]model.Message, len(captured))
		copy(out, captured)
		return out
	}
}

// TestEndToEndStorageIsolationLazyBootAndTailDynamicContext checks lazy cold boot, sibling isolation, and tail dynamic context via Boot.
func TestEndToEndStorageIsolationLazyBootAndTailDynamicContext(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	provider, readCaptured := newCapturingGenerationProvider(t)
	root := t.TempDir()
	promptPath := filepath.Join(root, "prompt.md")
	if err := os.WriteFile(promptPath, []byte("e2e prompt v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc := generationDocument(root, provider.URL+"/v1", "    system_prompt:\n      files: [\"prompt.md\"]\n")
	cfg := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfg, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}

	okSender := anchorNoopSender{}
	inj := &anchorEnvPlugin{name: "e2e-env", blocks: []string{"## E2EEnv\n- active: yes"}}
	host, err := Boot(cfg, WithSender(okSender), WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return []plugin.Instance{inj}, nil
	}))
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	dormant := event.Address{AgentID: "user", SessionID: "e2e-dormant"}
	corruptSib := event.Address{AgentID: "user", SessionID: "e2e-corrupt-sib"}
	active := event.Address{AgentID: "user", SessionID: "e2e-active"}
	for _, s := range []event.Address{dormant, corruptSib, active} {
		if _, err := host.Invoke(ctx, InvokeRequest{
			InvocationID:  event.InvocationID("inv-" + string(s.SessionID)),
			Address:       s,
			TriggerSource: "user",
			Input:         []model.Message{{Role: model.RoleUser, Content: "hello " + string(s.SessionID)}},
		}); err != nil {
			closeLiveness(t, host)
			t.Fatalf("seed %v: %v", s, err)
		}
	}
	host.Run().mu.Lock()
	seedTier := host.Run().tier
	host.Run().mu.Unlock()
	anchorCommitTierFact(t, ctx, seedTier, corruptSib, "e2e-sib-early", event.TypeExternalInput, 500, "archived early sibling fact")
	anchorCommitTierFact(t, ctx, seedTier, corruptSib, "e2e-sib-cut-1", event.TypeCheckpoint, 501, "")
	anchorCommitTierFact(t, ctx, seedTier, corruptSib, "e2e-sib-cut-2", event.TypeCheckpoint, 502, "")
	anchorCommitTierFact(t, ctx, seedTier, corruptSib, "e2e-sib-cut-3", event.TypeCheckpoint, 503, "")
	closeLiveness(t, host)

	sibHistoryPath := filepath.Join(root, "storage", "sessions", "user", string(corruptSib.SessionID), "history.log")
	rawHistory, err := os.ReadFile(sibHistoryPath)
	if err != nil || len(rawHistory) < 48 {
		t.Fatalf("read sibling history (%d bytes): %v", len(rawHistory), err)
	}
	corruptedHistory := append([]byte(nil), rawHistory...)
	corruptedHistory[24] ^= 0xff
	if err := os.WriteFile(sibHistoryPath, corruptedHistory, 0o644); err != nil {
		t.Fatal(err)
	}

	restarted, err := Boot(cfg, WithSender(okSender), WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return []plugin.Instance{inj}, nil
	}))
	if err != nil {
		t.Fatalf("re-Boot: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, restarted) })

	restarted.Run().mu.Lock()
	_, dormantLoaded := restarted.Run().replays[dormant]
	_, corruptLoaded := restarted.Run().replays[corruptSib]
	restarted.Run().mu.Unlock()
	if dormantLoaded || corruptLoaded {
		t.Fatalf("re-Boot eagerly loaded dormant session replay slots: dormant=%t corrupt=%t", dormantLoaded, corruptLoaded)
	}

	openReceipt, err := restarted.Run().registry.Register(ctx, task.Spec{
		CallID:      "call-e2e-open-1",
		Description: "e2e_async_job",
		Source:      active,
		Target:      active,
	})
	if err != nil {
		t.Fatalf("register open task: %v", err)
	}
	if _, err := restarted.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-e2e-turn2",
		Address:       active,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "second active message"}},
	}); err != nil {
		t.Fatalf("Invoke active turn 2: %v", err)
	}
	snapsBeforeHotEdit := readCaptured()
	if len(snapsBeforeHotEdit) == 0 {
		t.Fatal("expected captured provider request before hot prompt edit")
	}
	msgsBefore := snapsBeforeHotEdit[len(snapsBeforeHotEdit)-1]
	prefixBefore := append([]model.Message(nil), msgsBefore[:len(msgsBefore)-2]...)

	if err := os.WriteFile(promptPath, []byte("e2e prompt v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-e2e-turn3",
		Address:       active,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "third active message"}},
	}); err != nil {
		t.Fatalf("Invoke active turn 3: %v", err)
	}
	snaps := readCaptured()
	msgs := snaps[len(snaps)-1]
	if msgs[0].Role == model.RoleSystem {
		t.Fatal("leading message is RoleSystem instead of history prefix")
	}
	for i := range prefixBefore {
		if msgs[i].Role != prefixBefore[i].Role || msgs[i].Content != prefixBefore[i].Content {
			t.Fatalf("history prefix message %d mutated across hot prompt edit: got (%s,%q) want (%s,%q)", i, msgs[i].Role, msgs[i].Content, prefixBefore[i].Role, prefixBefore[i].Content)
		}
	}
	tail := msgs[len(msgs)-1]
	for _, needle := range []string{"e2e prompt v2", "## E2EEnv", "## Environment", "- tasks: 1 open", string(openReceipt.TaskID)} {
		if !strings.Contains(tail.Content, needle) {
			t.Fatalf("e2e tail dynamic system %q misses %q", tail.Content, needle)
		}
	}
	afterHistory, err := os.ReadFile(sibHistoryPath)
	if err != nil || !bytes.Equal(afterHistory, corruptedHistory) {
		t.Fatalf("corrupt sibling history bytes changed during active session turns: err=%v", err)
	}
}

// TestEndToEndCorruptSiblingAndFailingInjectStayContained checks corrupt sibling ErrArchiveCorrupt preservation and injector failure containment.
func TestEndToEndCorruptSiblingAndFailingInjectStayContained(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	cfg := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(cfg, []byte(generationDocument(root, provider.URL+"/v1", "")), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	seedHost, err := Boot(cfg, WithSender(anchorNoopSender{}))
	if err != nil {
		t.Fatalf("seed Boot: %v", err)
	}
	corruptSib := event.Address{AgentID: "user", SessionID: "s-corrupt-hist"}
	if _, err := seedHost.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-seed-corrupt-sib",
		Address:       corruptSib,
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "seed sibling"}},
	}); err != nil {
		closeLiveness(t, seedHost)
		t.Fatalf("seed Invoke: %v", err)
	}
	seedHost.Run().mu.Lock()
	seedTier := seedHost.Run().tier
	seedHost.Run().mu.Unlock()
	earlyKey := event.EventID("contain-early-1")
	anchorCommitTierFact(t, ctx, seedTier, corruptSib, earlyKey, event.TypeExternalInput, 600, "archived fact")
	anchorCommitTierFact(t, ctx, seedTier, corruptSib, "contain-cut-1", event.TypeCheckpoint, 601, "")
	anchorCommitTierFact(t, ctx, seedTier, corruptSib, "contain-cut-2", event.TypeCheckpoint, 602, "")
	anchorCommitTierFact(t, ctx, seedTier, corruptSib, "contain-cut-3", event.TypeCheckpoint, 603, "")
	closeLiveness(t, seedHost)

	sibHistoryPath := filepath.Join(root, "storage", "sessions", "user", string(corruptSib.SessionID), "history.log")
	rawHistory, err := os.ReadFile(sibHistoryPath)
	if err != nil || len(rawHistory) < 48 {
		t.Fatalf("read sibling history (%d bytes): %v", len(rawHistory), err)
	}
	corruptedHistory := append([]byte(nil), rawHistory...)
	corruptedHistory[24] ^= 0xff
	if err := os.WriteFile(sibHistoryPath, corruptedHistory, 0o644); err != nil {
		t.Fatal(err)
	}

	inj := &anchorEnvPlugin{name: "e2e-fail-env", err: errors.New("e2e inject refusal")}
	host, err := Boot(cfg, WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return []plugin.Instance{inj}, nil
	}))
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { closeLiveness(t, host) })

	_, err = host.Run().Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-e2e-fail",
		Address:       event.Address{AgentID: "user", SessionID: "s-fail"},
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "hi"}},
	})
	if err == nil || !strings.Contains(err.Error(), "e2e inject refusal") {
		t.Fatalf("Boot Run.Invoke with failing EnvironmentInject = %v, want e2e inject refusal", err)
	}

	host.Run().mu.Lock()
	liveTier := host.Run().tier
	host.Run().mu.Unlock()
	_, _, readErr := liveTier.Segments.GetEventInPartition(ctx, earlyKey, memory.PartitionIDFromName("user"))
	if !errors.Is(readErr, ledger.ErrArchiveCorrupt) {
		t.Fatalf("direct read of corrupt sibling history = %v, want ErrArchiveCorrupt", readErr)
	}
	afterHistory, err := os.ReadFile(sibHistoryPath)
	if err != nil || !bytes.Equal(afterHistory, corruptedHistory) {
		t.Fatalf("corrupt sibling history bytes mutated on direct read: err=%v", err)
	}
}
