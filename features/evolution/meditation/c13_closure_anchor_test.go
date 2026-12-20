package meditation_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/features/telemetry"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/resources/prompts"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/tool/subagent"
)

type c13RecordingLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *c13RecordingLogger) add(level, text string) {
	l.mu.Lock()
	l.lines = append(l.lines, level+": "+text)
	l.mu.Unlock()
}

func (l *c13RecordingLogger) Debug(args ...any) { l.add("debug", fmt.Sprint(args...)) }
func (l *c13RecordingLogger) Debugf(format string, args ...any) {
	l.add("debug", fmt.Sprintf(format, args...))
}
func (l *c13RecordingLogger) Info(args ...any) { l.add("info", fmt.Sprint(args...)) }
func (l *c13RecordingLogger) Infof(format string, args ...any) {
	l.add("info", fmt.Sprintf(format, args...))
}
func (l *c13RecordingLogger) Warn(args ...any) { l.add("warn", fmt.Sprint(args...)) }
func (l *c13RecordingLogger) Warnf(format string, args ...any) {
	l.add("warn", fmt.Sprintf(format, args...))
}
func (l *c13RecordingLogger) Error(args ...any) { l.add("error", fmt.Sprint(args...)) }
func (l *c13RecordingLogger) Errorf(format string, args ...any) {
	l.add("error", fmt.Sprintf(format, args...))
}
func (l *c13RecordingLogger) Fatal(args ...any) { l.add("fatal", fmt.Sprint(args...)) }
func (l *c13RecordingLogger) Fatalf(format string, args ...any) {
	l.add("fatal", fmt.Sprintf(format, args...))
}

func (l *c13RecordingLogger) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

type c13StubModel struct {
	name string
}

func (m c13StubModel) Info() trpcmodel.Info {
	return trpcmodel.Info{Name: m.name}
}

func (m c13StubModel) GenerateContent(context.Context, *trpcmodel.Request) (<-chan *trpcmodel.Response, error) {
	ch := make(chan *trpcmodel.Response)
	close(ch)
	return ch, nil
}

// TestMeditationAuthorizedDeliverPostDischargeRLGenerationIsolationAndSampledConfig verifies authorized delivery, rl isolation, and sampledModel reporting.
func TestMeditationAuthorizedDeliverPostDischargeRLGenerationIsolationAndSampledConfig(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	{
		tmpl := prompts.MustLookup("meditation.md")
		if strings.Contains(tmpl, "没有定时器") || strings.Contains(tmpl, "`send`") {
			t.Fatalf("meditation.md still contains stale ticker/send guidance:\n%s", tmpl)
		}

		root := t.TempDir()
		store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
			Type:        ledger.StorageJournal,
			Root:        filepath.Join(root, "store"),
			WriteRights: true,
		})
		if err != nil {
			t.Fatalf("open fact store: %v", err)
		}
		defer func() { _ = store.Close() }()

		userAddr := event.Address{AgentID: "tagent", SessionID: "chat-1"}
		reflectionAddr := event.Address{AgentID: "tagent", SessionID: "reflection"}
		harness := newDiskMeditationHarness(t, store, "tagent", userAddr, reflectionAddr)
		sessions := closureSessionQuery{"tagent": {reflectionAddr, userAddr}}

		var (
			mu             sync.Mutex
			order          []string
			injectedEvents []event.Event
			delivered      []event.Event
			selfDelivered  int
		)
		ready := make(chan struct{})

		commitFn := func(cbCtx context.Context, addr event.Address, evt event.Event) (event.EventID, error) {
			if evt.Type == meditation.EventTypeDischarge {
				mu.Lock()
				order = append(order, "discharge")
				mu.Unlock()
			}
			if evt.Type == event.TypeAgentOutput && evt.Source == reflectionAddr {
				if addr == reflectionAddr {
					mu.Lock()
					selfDelivered++
					mu.Unlock()
				}
				if addr == userAddr {
					mu.Lock()
					order = append(order, "deliver")
					delivered = append(delivered, evt)
					mu.Unlock()
				}
			}
			return harness.commitEvent(cbCtx, addr, evt)
		}
		injectFn := func(inCtx context.Context, target event.Address, evt event.Event) (meditation.ReflectionReceipt, error) {
			mu.Lock()
			order = append(order, "inject")
			injectedEvents = append(injectedEvents, evt)
			mu.Unlock()
			inputID, err := harness.commitEvent(inCtx, target, evt)
			if err != nil {
				return meditation.ReflectionReceipt{}, err
			}
			rawIDs, _ := json.Marshal([]event.EventID{inputID})
			outEvt := event.Event{
				Type:      event.TypeAgentOutput,
				Timestamp: evt.Timestamp.Add(time.Millisecond),
				Owner:     reflectionAddr,
				Source:    reflectionAddr,
				Target:    reflectionAddr,
				Message:   model.Message{Role: model.RoleAssistant, Content: "reflection-insight-summary"},
				Meta: map[string]string{
					event.MetaKeyInputEvents:   string(rawIDs),
					event.MetaKeyTriggerSource: meditation.LineageReflection,
				},
			}
			if _, err := harness.commitEvent(inCtx, reflectionAddr, outEvt); err != nil {
				return meditation.ReflectionReceipt{}, err
			}
			return meditation.ReflectionReceipt{
				Key:     inputID,
				Outcome: meditation.ReflectionConsumed,
				At:      evt.Timestamp.Add(2 * time.Millisecond),
			}, nil
		}

		mod := meditation.NewModule(meditation.WithAgentPorts("tagent", meditation.AgentPorts{
			ReadNamespaces: []string{"tagent"},
			Facts:          harness,
			Sessions:       sessions,
			CommitFact:     commitFn,
			InjectInput:    injectFn,
			Lifecycle:      ctx,
			Ready:          ready,
		}))
		bundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "tagent", WorkDir: root}, map[string]any{
			"interval":   "5ms",
			"min_gap":    "0s",
			"deliver_to": []any{"tagent"},
		})
		if err != nil {
			t.Fatalf("meditation Build: %v", err)
		}
		defer func() { _ = bundle.Close(ctx) }()

		harness.onCommit = func(cbCtx context.Context, addr event.Address, rec durable.FactRecord) error {
			return bundle.Consumers[0].Apply(cbCtx, addr, checkpoint.CommittedFactOf(rec))
		}
		if _, err := harness.commitEvent(ctx, userAddr, event.Event{
			Key:       "ext-c13-1",
			Type:      event.TypeExternalInput,
			Timestamp: time.Now().UTC().Add(-20 * time.Millisecond),
			Owner:     userAddr,
			Source:    userAddr,
			Target:    userAddr,
			Message:   model.Message{Role: model.RoleUser, Content: "external event"},
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user", event.MetaKeyEventSummary: "external event"},
		}); err != nil {
			t.Fatalf("commit external event: %v", err)
		}

		close(ready)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			done := len(order) >= 3
			mu.Unlock()
			if done {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		mu.Lock()
		gotOrder := append([]string(nil), order...)
		gotInjected := append([]event.Event(nil), injectedEvents...)
		gotDelivered := append([]event.Event(nil), delivered...)
		gotSelf := selfDelivered
		mu.Unlock()

		if len(gotInjected) != 1 {
			t.Fatalf("injected reflections = %d, want 1", len(gotInjected))
		}
		promptText := gotInjected[0].Message.Content
		if strings.Contains(promptText, "issue one send") {
			t.Fatalf("reflection prompt still asks for removed send tool:\n%s", promptText)
		}
		if !strings.Contains(promptText, "delivery targets") || !strings.Contains(promptText, "chat-1") {
			t.Fatalf("reflection prompt missing delivery targets or chat-1:\n%s", promptText)
		}
		if strings.Contains(promptText, `session "reflection"`) {
			t.Fatalf("reflection prompt included its own reflection session:\n%s", promptText)
		}
		if gotSelf != 0 {
			t.Fatalf("self deliveries to reflection session = %d, want 0", gotSelf)
		}
		if len(gotDelivered) != 1 {
			t.Fatalf("authorized deliveries to chat-1 = %d, want 1", len(gotDelivered))
		}
		if gotDelivered[0].Message.Content != "reflection-insight-summary" {
			t.Fatalf("delivered content = %q, want reflection-insight-summary", gotDelivered[0].Message.Content)
		}
		if gotDelivered[0].Owner != userAddr || gotDelivered[0].Target != userAddr || gotDelivered[0].Source != reflectionAddr {
			t.Fatalf("delivered addressing = owner:%v target:%v source:%v", gotDelivered[0].Owner, gotDelivered[0].Target, gotDelivered[0].Source)
		}
		if gotDelivered[0].Meta[event.MetaPrefix+"delivery_owed"] != "1" || event.IsSilentDelivery(gotDelivered[0]) {
			t.Fatalf("delivered meta = %+v, want delivery_owed=1 and non-silent", gotDelivered[0].Meta)
		}
		if gotDelivered[0].Meta[event.MetaKeyTriggerSource] != meditation.LineageReflection {
			t.Fatalf("delivered trigger_source = %q, want %q", gotDelivered[0].Meta[event.MetaKeyTriggerSource], meditation.LineageReflection)
		}
		wantOrder := []string{"inject", "deliver", "discharge"}
		if !reflect.DeepEqual(gotOrder, wantOrder) {
			t.Fatalf("meditation order = %v, want %v", gotOrder, wantOrder)
		}
	}

	{
		root := t.TempDir()
		singleDir := filepath.Join(root, "single")
		if err := os.MkdirAll(singleDir, 0o755); err != nil {
			t.Fatalf("mkdir singleDir: %v", err)
		}
		directWriter, err := rl.NewFileCaptureWriter(singleDir, 4)
		if err != nil {
			t.Fatalf("direct NewFileCaptureWriter: %v", err)
		}
		if err := directWriter.Append(rl.SinkRecordsFile, []byte(`{"kind":"decision"}`)); err != nil {
			_ = directWriter.Close()
			t.Fatalf("direct Append: %v", err)
		}
		files, syncRes := directWriter.Seal()
		if err := directWriter.Commit(rl.CaptureManifest{
			CaptureID: "direct-single",
			Sealed:    syncRes.Synced,
			Partial:   !syncRes.Synced,
			Records:   1,
			Files:     files,
			Sync:      syncRes,
		}); err != nil {
			_ = directWriter.Close()
			t.Fatalf("direct Commit: %v", err)
		}
		if err := directWriter.Close(); err != nil {
			t.Fatalf("direct Close: %v", err)
		}
		directSeal, err := rl.ReadCaptureSeal(singleDir)
		if err != nil || !directSeal.Sealed || directSeal.Partial {
			t.Fatalf("direct ReadCaptureSeal = (%+v, %v), want sealed non-partial", directSeal, err)
		}

		genRoot := filepath.Join(root, "rl-gen")
		env := plugin.ModuleEnv{AgentID: "bot", WorkDir: root}
		addr := event.Address{AgentID: "bot", SessionID: "chat-1"}

		bundle1, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": genRoot})
		if err != nil {
			t.Fatalf("gen1 Build: %v", err)
		}
		flow1, err := plugin.NewFlow(bundle1)
		if err != nil {
			_ = bundle1.Close(ctx)
			t.Fatalf("gen1 NewFlow: %v", err)
		}
		if _, _, err := flow1.Request(ctx, plugin.RequestPayload{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-same-1",
			Model:      "model-trio",
			Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "gen1-payload"}},
		}); err != nil {
			t.Fatalf("gen1 Request: %v", err)
		}
		if err := flow1.ModelObserve(ctx, plugin.ModelObservation{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-same-1",
			Model:      "model-trio",
			Response: trpcmodel.Response{
				Model: "model-trio-v1",
				Choices: []trpcmodel.Choice{{
					Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "gen1-reply"},
				}},
			},
			Usage:     trpcmodel.Usage{PromptTokens: 4, CompletionTokens: 3, TotalTokens: 7},
			Terminal:  "completed",
			Timestamp: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("gen1 ModelObserve: %v", err)
		}
		if _, _, err := flow1.Request(ctx, plugin.RequestPayload{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-orphan-1",
			Model:      "model-trio",
			Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "orphan-payload"}},
		}); err != nil {
			t.Fatalf("gen1 orphan Request: %v", err)
		}
		if err := flow1.ModelObserve(ctx, plugin.ModelObservation{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-orphan-1",
			Model:      "model-trio",
			Terminal:   "cancelled",
			Timestamp:  time.Now().UTC(),
		}); err != nil {
			t.Fatalf("gen1 orphan ModelObserve: %v", err)
		}
		if _, _, err := flow1.Request(ctx, plugin.RequestPayload{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-prereq-denied-1",
			Model:      "model-trio",
			Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "denied-payload"}},
		}); err != nil {
			t.Fatalf("gen1 prereq-denied Request: %v", err)
		}
		if err := flow1.Close(ctx); err != nil {
			t.Fatalf("gen1 Close: %v", err)
		}
		diag1 := readRLDiagnostics(t, ctx, flow1)
		if filepath.Base(diag1.OutputDir) != "gen-000001" {
			t.Fatalf("gen1 OutputDir = %q, want gen-000001", diag1.OutputDir)
		}
		if diag1.Snapshots != 1 {
			t.Fatalf("gen1 resident snapshots = %d, want 1 after orphan cleanup", diag1.Snapshots)
		}
		gen1SnapRef := findSnapshotRefForDecision(t, filepath.Join(diag1.OutputDir, rl.SinkRecordsFile), "dec-same-1")
		var gen1SnapFiles []string
		_ = filepath.WalkDir(filepath.Join(diag1.OutputDir, "snapshots"), func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".json") {
				gen1SnapFiles = append(gen1SnapFiles, path)
			}
			return nil
		})
		if len(gen1SnapFiles) != 1 {
			t.Fatalf("gen1 snapshot files = %v, want exactly 1 (orphan removed)", gen1SnapFiles)
		}
		gen1RawSnap, err := os.ReadFile(gen1SnapFiles[0])
		if err != nil {
			t.Fatalf("read gen1 snapshot: %v", err)
		}
		if err := rl.VerifySnapshot(gen1SnapRef, gen1RawSnap); err != nil {
			t.Fatalf("gen1 VerifySnapshot: %v", err)
		}

		gen2Dir := filepath.Join(genRoot, "gen-000002")
		if err := os.MkdirAll(gen2Dir, 0o755); err != nil {
			t.Fatalf("mkdir gen2Dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(gen2Dir, rl.SinkRecordsFile), []byte(`{"kind":"decision","crashed":true}`+"\n"), 0o600); err != nil {
			t.Fatalf("seed gen2 crash residue: %v", err)
		}

		bundle3, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": genRoot})
		if err != nil {
			t.Fatalf("gen3 Build after unsealed crash: %v", err)
		}
		flow3, err := plugin.NewFlow(bundle3)
		if err != nil {
			_ = bundle3.Close(ctx)
			t.Fatalf("gen3 NewFlow: %v", err)
		}
		if _, _, err := flow3.Request(ctx, plugin.RequestPayload{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-same-1",
			Model:      "model-trio",
			Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "gen3-payload"}},
		}); err != nil {
			t.Fatalf("gen3 Request: %v", err)
		}
		if err := flow3.ModelObserve(ctx, plugin.ModelObservation{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-same-1",
			Model:      "model-trio",
			Response: trpcmodel.Response{
				Model: "model-trio-v1",
				Choices: []trpcmodel.Choice{{
					Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "gen3-reply"},
				}},
			},
			Usage:     trpcmodel.Usage{PromptTokens: 2, CompletionTokens: 1, TotalTokens: 3},
			Terminal:  "completed",
			Timestamp: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("gen3 ModelObserve: %v", err)
		}
		diag3 := readRLDiagnostics(t, ctx, flow3)
		if err := flow3.Close(ctx); err != nil {
			t.Fatalf("gen3 Close: %v", err)
		}
		if filepath.Base(diag3.OutputDir) != "gen-000003" {
			t.Fatalf("gen3 OutputDir = %q, want gen-000003", diag3.OutputDir)
		}
		seal1, err := rl.ReadCaptureSeal(diag1.OutputDir)
		if err != nil || !seal1.Sealed || seal1.Partial {
			t.Fatalf("gen1 seal after gen3 = (%+v, %v), want sealed non-partial", seal1, err)
		}
		seal3, err := rl.ReadCaptureSeal(diag3.OutputDir)
		if err != nil || !seal3.Sealed || seal3.Partial {
			t.Fatalf("gen3 seal = (%+v, %v), want sealed non-partial", seal3, err)
		}
		gen1After, err := os.ReadFile(gen1SnapFiles[0])
		if err != nil {
			t.Fatalf("re-read gen1 snapshot: %v", err)
		}
		if err := rl.VerifySnapshot(gen1SnapRef, gen1After); err != nil {
			t.Fatalf("gen1 VerifySnapshot after gen3: %v", err)
		}
		if !strings.Contains(string(gen1After), "gen1-payload") {
			t.Fatalf("gen1 snapshot overwritten: %s", string(gen1After))
		}

		temp := 0.4
		thinking := true
		wrapped := subagent.WithSampling(c13StubModel{name: "base"}, subagent.Sampling{
			Temperature:     &temp,
			ThinkingEnabled: &thinking,
			ReasoningEffort: "high",
			MaxTokens:       512,
		})
		reporter, ok := wrapped.(interface {
			EffectiveGenerationConfig(*trpcmodel.Request) trpcmodel.GenerationConfig
		})
		if !ok {
			t.Fatalf("subagent.WithSampling model %T does not implement EffectiveGenerationConfig(*model.Request) model.GenerationConfig", wrapped)
		}
		eff := reporter.EffectiveGenerationConfig(&trpcmodel.Request{})
		if eff.Temperature == nil || *eff.Temperature != 0.4 {
			t.Fatalf("effective Temperature = %v, want 0.4", eff.Temperature)
		}
		if eff.ThinkingEnabled == nil || !*eff.ThinkingEnabled {
			t.Fatalf("effective ThinkingEnabled = %v, want true", eff.ThinkingEnabled)
		}
		if eff.ReasoningEffort == nil || *eff.ReasoningEffort != "high" {
			t.Fatalf("effective ReasoningEffort = %v, want high", eff.ReasoningEffort)
		}
		if eff.MaxTokens == nil || *eff.MaxTokens != 512 {
			t.Fatalf("effective MaxTokens = %v, want 512", eff.MaxTokens)
		}
	}

	{
		logger := &c13RecordingLogger{}
		obs := telemetry.NewLogObserver(logger)
		body1, _ := json.Marshal(map[string]any{
			"message": map[string]any{
				"role":      "tool",
				"tool_name": "lookup_doc",
				"content":   "ok",
			},
		})
		if err := obs.Observe(ctx, plugin.FactObservation{
			Record: plugin.CommittedFact{ID: "act-1", Type: event.TypeActionCommand, Body: body1},
		}); err != nil {
			t.Fatalf("Observe act-1: %v", err)
		}
		body2, _ := json.Marshal(map[string]any{
			"message": map[string]any{
				"role": "assistant",
				"tool_calls": []map[string]any{
					{"id": "call-1", "function": map[string]any{"name": "run_grep"}},
				},
			},
		})
		if err := obs.Observe(ctx, plugin.FactObservation{
			Record: plugin.CommittedFact{ID: "act-2", Type: event.TypeActionCommand, Body: body2},
		}); err != nil {
			t.Fatalf("Observe act-2: %v", err)
		}
		lines := logger.snapshot()
		var got1, got2 bool
		for _, line := range lines {
			if strings.Contains(line, "fact=act-1") && strings.Contains(line, "tool=lookup_doc") {
				got1 = true
			}
			if strings.Contains(line, "fact=act-2") && strings.Contains(line, "tool=run_grep") {
				got2 = true
			}
		}
		if !got1 || !got2 {
			t.Fatalf("telemetry action_command logs missing tool names (got1=%v got2=%v): %v", got1, got2, lines)
		}
	}
}

// TestMeditationFailedTurnRetainsEnergyRLSingleDirWriterRefusesResidueAndTelemetryRejectsGhostEndpoint verifies failure retention and negative paths.
func TestMeditationFailedTurnRetainsEnergyRLSingleDirWriterRefusesResidueAndTelemetryRejectsGhostEndpoint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	{
		root := t.TempDir()
		store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
			Type:        ledger.StorageJournal,
			Root:        filepath.Join(root, "store"),
			WriteRights: true,
		})
		if err != nil {
			t.Fatalf("open fact store: %v", err)
		}
		defer func() { _ = store.Close() }()

		userAddr := event.Address{AgentID: "tagent", SessionID: "chat-1"}
		reflectionAddr := event.Address{AgentID: "tagent", SessionID: "reflection"}
		harness := newDiskMeditationHarness(t, store, "tagent", userAddr, reflectionAddr)
		sessions := closureSessionQuery{"tagent": {userAddr}}

		var (
			failFirst atomic.Bool
			attempts  atomic.Int32
			mu        sync.Mutex
			delivered []string
		)
		failFirst.Store(true)
		ready := make(chan struct{})

		commitFn := func(cbCtx context.Context, addr event.Address, evt event.Event) (event.EventID, error) {
			if evt.Type == event.TypeAgentOutput && addr == userAddr {
				mu.Lock()
				delivered = append(delivered, evt.Message.Content)
				mu.Unlock()
			}
			return harness.commitEvent(cbCtx, addr, evt)
		}
		injectFn := func(inCtx context.Context, target event.Address, evt event.Event) (meditation.ReflectionReceipt, error) {
			attempts.Add(1)
			if failFirst.Load() {
				return meditation.ReflectionReceipt{}, errors.New("simulated model failure")
			}
			inputID, err := harness.commitEvent(inCtx, target, evt)
			if err != nil {
				return meditation.ReflectionReceipt{}, err
			}
			rawIDs, _ := json.Marshal([]event.EventID{inputID})
			outEvt := event.Event{
				Type:      event.TypeAgentOutput,
				Timestamp: evt.Timestamp.Add(time.Millisecond),
				Owner:     reflectionAddr,
				Source:    reflectionAddr,
				Target:    reflectionAddr,
				Message:   model.Message{Role: model.RoleAssistant, Content: "recovered-insight"},
				Meta: map[string]string{
					event.MetaKeyInputEvents:   string(rawIDs),
					event.MetaKeyTriggerSource: meditation.LineageReflection,
				},
			}
			if _, err := harness.commitEvent(inCtx, reflectionAddr, outEvt); err != nil {
				return meditation.ReflectionReceipt{}, err
			}
			return meditation.ReflectionReceipt{
				Key:     inputID,
				Outcome: meditation.ReflectionConsumed,
				At:      evt.Timestamp.Add(2 * time.Millisecond),
			}, nil
		}

		mod := meditation.NewModule(meditation.WithAgentPorts("tagent", meditation.AgentPorts{
			ReadNamespaces: []string{"tagent"},
			Facts:          harness,
			Sessions:       sessions,
			CommitFact:     commitFn,
			InjectInput:    injectFn,
			Lifecycle:      ctx,
			Ready:          ready,
		}))
		bundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "tagent", WorkDir: root}, map[string]any{
			"interval":   "15ms",
			"min_gap":    "0s",
			"deliver_to": []any{"tagent"},
		})
		if err != nil {
			t.Fatalf("meditation Build: %v", err)
		}
		defer func() { _ = bundle.Close(ctx) }()
		flow, err := plugin.NewFlow(bundle)
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}

		harness.onCommit = func(cbCtx context.Context, addr event.Address, rec durable.FactRecord) error {
			return bundle.Consumers[0].Apply(cbCtx, addr, checkpoint.CommittedFactOf(rec))
		}
		if _, err := harness.commitEvent(ctx, userAddr, event.Event{
			Key:       "ext-c13-retry-1",
			Type:      event.TypeExternalInput,
			Timestamp: time.Now().UTC().Add(-20 * time.Millisecond),
			Owner:     userAddr,
			Source:    userAddr,
			Target:    userAddr,
			Message:   model.Message{Role: model.RoleUser, Content: "event before failure"},
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user", event.MetaKeyEventSummary: "event before failure"},
		}); err != nil {
			t.Fatalf("commit external event: %v", err)
		}

		close(ready)
		deadline := time.Now().Add(2 * time.Second)
		for attempts.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if attempts.Load() == 0 {
			t.Fatal("first reflection attempt never ran")
		}
		time.Sleep(30 * time.Millisecond)

		reflRecords, err := store.Scan(ctx, durable.ScanQuery{Scope: harness.reflectionScope})
		if err != nil {
			t.Fatalf("scan reflection scope: %v", err)
		}
		for _, rec := range reflRecords {
			if rec.Header.Type == meditation.EventTypeDischarge {
				t.Fatalf("discharge persisted after failed InjectReflection: %+v", rec.Header)
			}
		}
		diagAfterFail := readMeditationDiagnostics(t, ctx, flow)
		if diagAfterFail.Charges == 0 || !diagAfterFail.Watermark.IsZero() {
			t.Fatalf("diagnostics after failed turn = %+v, want Charges>0 and zero watermark", diagAfterFail)
		}

		failFirst.Store(false)
		deadline = time.Now().Add(2 * time.Second)
		var dischargeCount int
		for time.Now().Before(deadline) {
			mu.Lock()
			got := len(delivered)
			mu.Unlock()
			if got > 0 {
				reflRecords, err = store.Scan(ctx, durable.ScanQuery{Scope: harness.reflectionScope})
				if err != nil {
					t.Fatalf("re-scan reflection scope: %v", err)
				}
				dischargeCount = 0
				for _, rec := range reflRecords {
					if rec.Header.Type == meditation.EventTypeDischarge {
						dischargeCount++
					}
				}
				if dischargeCount > 0 {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		mu.Lock()
		gotDelivered := append([]string(nil), delivered...)
		mu.Unlock()
		if len(gotDelivered) != 1 || gotDelivered[0] != "recovered-insight" {
			t.Fatalf("delivered after retry = %v, want [recovered-insight]", gotDelivered)
		}
		if dischargeCount != 1 {
			t.Fatalf("discharge count after recovery = %d, want 1", dischargeCount)
		}
	}

	{
		dir := filepath.Join(t.TempDir(), "residue")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir residue dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, rl.SinkRecordsFile), []byte(`{"kind":"decision"}`+"\n"), 0o600); err != nil {
			t.Fatalf("seed residue: %v", err)
		}
		if _, err := rl.NewFileCaptureWriter(dir, 4); !errors.Is(err, rl.ErrWriterPriorSeal) {
			t.Fatalf("NewFileCaptureWriter error = %v, want ErrWriterPriorSeal", err)
		}
	}

	{
		_, err := telemetry.NewModule().Build(ctx, plugin.ModuleEnv{}, map[string]any{
			"otel_enabled": true,
			"endpoint":     "http://localhost:4317",
		})
		if !errors.Is(err, telemetry.ErrInvalidParams) || !strings.Contains(err.Error(), `unknown key "endpoint"`) {
			t.Fatalf("telemetry Build with endpoint = %v, want ErrInvalidParams with unknown key \"endpoint\"", err)
		}
	}
}

func findSnapshotRefForDecision(t *testing.T, path string, decisionID event.DecisionID) rl.SnapshotRef {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var line rl.Line
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("unmarshal line: %v", err)
		}
		if line.Kind == rl.RecordKindDecision && line.Decision != nil && line.Decision.ID == decisionID {
			if line.Decision.ModelView.Snapshot.SnapshotID == "" {
				t.Fatalf("decision %s missing SnapshotID", decisionID)
			}
			return line.Decision.ModelView.Snapshot
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	t.Fatalf("decision %s not found in %s", decisionID, path)
	return rl.SnapshotRef{}
}
