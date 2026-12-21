package meditation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/features/telemetry"
	"github.com/SpellingDragon/tagent/resources/prompts"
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

		userAddr := event.Address{AgentID: "tagent", SessionID: "chat-1"}
		reflectionAddr := event.Address{AgentID: "tagent", SessionID: "reflection"}
		harness := newMeditationEnvHarness("tagent", reflectionAddr, userAddr)

		var (
			mu            sync.Mutex
			order         []string
			wakes         []plugin.WakeInput
			delivered     []plugin.WakeInput
			selfDelivered int
		)
		harness.wakeFn = func(wCtx context.Context, req plugin.WakeInput) error {
			if req.Target == reflectionAddr {
				if req.Meta[event.MetaPrefix+"delivery_lineage"] == meditation.LineageReflection {
					mu.Lock()
					selfDelivered++
					mu.Unlock()
					return nil
				}
				mu.Lock()
				order = append(order, "wake-reflection")
				wakes = append(wakes, req)
				mu.Unlock()
				return harness.emitReflectionTurn(wCtx, req, "reflection-insight-summary")
			}
			if req.Target == userAddr {
				mu.Lock()
				order = append(order, "wake-deliver")
				delivered = append(delivered, req)
				mu.Unlock()
				return nil
			}
			return nil
		}

		bundle, err := meditation.NewModule().Build(ctx, plugin.ModuleEnv{
			AgentID: "tagent",
			WorkDir: t.TempDir(),
			Facts:   harness,
			Waker:   harness,
		}, map[string]any{
			"interval":   "5ms",
			"min_gap":    "0s",
			"deliver_to": []any{"tagent"},
		})
		if err != nil {
			t.Fatalf("meditation Build: %v", err)
		}
		defer func() { _ = bundle.Close(ctx) }()

		harness.onCommit = func(cbCtx context.Context, addr event.Address, rec plugin.CommittedFact) error {
			return bundle.Consumers[0].Apply(cbCtx, addr, rec)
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

		close(harness.ready)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			done := len(order) >= 2
			mu.Unlock()
			if done {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		mu.Lock()
		gotOrder := append([]string(nil), order...)
		gotWakes := append([]plugin.WakeInput(nil), wakes...)
		gotDelivered := append([]plugin.WakeInput(nil), delivered...)
		gotSelf := selfDelivered
		mu.Unlock()

		if len(gotWakes) != 1 {
			t.Fatalf("reflection wakes = %d, want 1", len(gotWakes))
		}
		promptText := gotWakes[0].Prompt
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
		if gotDelivered[0].Prompt != "reflection-insight-summary" {
			t.Fatalf("delivered content = %q, want reflection-insight-summary", gotDelivered[0].Prompt)
		}
		if gotDelivered[0].Target != userAddr {
			t.Fatalf("delivered target = %v, want %v", gotDelivered[0].Target, userAddr)
		}
		if gotDelivered[0].TriggerSource != meditation.LineageReflection || gotDelivered[0].Meta[event.MetaKeyTriggerSource] != meditation.LineageReflection {
			t.Fatalf("delivered trigger_source = (%q, %+v), want %q", gotDelivered[0].TriggerSource, gotDelivered[0].Meta, meditation.LineageReflection)
		}
		wantOrder := []string{"wake-reflection", "wake-deliver"}
		if !reflect.DeepEqual(gotOrder, wantOrder) {
			t.Fatalf("meditation order = %v, want %v", gotOrder, wantOrder)
		}
	}

	{
		userAddr := event.Address{AgentID: "tagent", SessionID: "chat-1"}
		reflectionAddr := event.Address{AgentID: "tagent", SessionID: "reflection"}
		peerAddr := event.Address{AgentID: "peer", SessionID: "peer-1"}
		harness := newMeditationEnvHarness("tagent", userAddr, reflectionAddr, peerAddr)
		harness.authorizedRead["peer"] = true
		var reflCount atomic.Int32
		harness.wakeFn = func(wCtx context.Context, req plugin.WakeInput) error {
			if req.Target == reflectionAddr {
				reflCount.Add(1)
				return harness.emitReflectionTurn(wCtx, req, "cross-agent-insight")
			}
			return plugin.ErrScopeUnauthorized
		}
		bundle, err := meditation.NewModule().Build(ctx, plugin.ModuleEnv{
			AgentID: "tagent",
			WorkDir: t.TempDir(),
			Facts:   harness,
			Waker:   harness,
		}, map[string]any{
			"interval":   "10ms",
			"min_gap":    "0s",
			"deliver_to": []any{"peer"},
		})
		if err != nil {
			t.Fatalf("unauthorized deliver_to Build: %v", err)
		}
		defer func() { _ = bundle.Close(ctx) }()
		flow, err := plugin.NewFlow(bundle)
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		harness.onCommit = func(cbCtx context.Context, addr event.Address, rec plugin.CommittedFact) error {
			return bundle.Consumers[0].Apply(cbCtx, addr, rec)
		}
		if _, err := harness.commitEvent(ctx, userAddr, event.Event{
			Key:       "ext-c13-unauth-deliver",
			Type:      event.TypeExternalInput,
			Timestamp: time.Now().UTC().Add(-20 * time.Millisecond),
			Owner:     userAddr,
			Source:    userAddr,
			Target:    userAddr,
			Message:   model.Message{Role: model.RoleUser, Content: "trigger unauth deliver"},
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
		}); err != nil {
			t.Fatalf("commit external event: %v", err)
		}
		close(harness.ready)
		deadline := time.Now().Add(2 * time.Second)
		var diag meditation.DiagnosticsSnapshot
		for time.Now().Before(deadline) {
			diag = readMeditationDiagnostics(t, ctx, flow)
			if diag.Fired > 0 && diag.LastDisposition == string(meditation.TickClosed) {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if diag.LastDisposition != string(meditation.TickClosed) || !strings.Contains(diag.LastReason, plugin.ErrScopeUnauthorized.Error()) {
			t.Fatalf("unauthorized deliver_to diagnostics = %+v, want closed with ErrScopeUnauthorized", diag)
		}
		if gotPeer := len(harness.recordsOf(peerAddr)); gotPeer != 0 {
			t.Fatalf("unauthorized peer records = %d, want 0 (no direct ledger bypass)", gotPeer)
		}
		if gotRefl := reflCount.Load(); gotRefl != 1 {
			t.Fatalf("reflection wakes after unauthorized deliver_to = %d, want 1", gotRefl)
		}
	}

	{
		root := t.TempDir()
		singleDir := filepath.Join(root, "single")
		sinkPath := filepath.Join(singleDir, rl.SinkRecordsFile)
		directSink, err := rl.NewFileSink(sinkPath, 0)
		if err != nil {
			t.Fatalf("direct NewFileSink: %v", err)
		}
		if err := directSink.Emit(ctx, rl.NewDecisionLine(rl.DecisionRecord{
			ID:        "direct-dec-1",
			Timestamp: time.Now().UTC(),
		})); err != nil {
			_ = directSink.Close()
			t.Fatalf("direct Emit: %v", err)
		}
		if err := directSink.Close(); err != nil {
			t.Fatalf("direct Close: %v", err)
		}
		rawDirect, err := os.ReadFile(sinkPath)
		if err != nil || !strings.Contains(string(rawDirect), "direct-dec-1") {
			t.Fatalf("direct sink file = (%q, %v), want direct-dec-1", string(rawDirect), err)
		}

		streamDir := filepath.Join(root, "rl-stream")
		env := plugin.ModuleEnv{AgentID: "bot", WorkDir: root}
		addr := event.Address{AgentID: "bot", SessionID: "chat-1"}

		bundle1, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": streamDir})
		if err != nil {
			t.Fatalf("rl stream1 Build: %v", err)
		}
		flow1, err := plugin.NewFlow(bundle1)
		if err != nil {
			_ = bundle1.Close(ctx)
			t.Fatalf("rl stream1 NewFlow: %v", err)
		}
		if _, _, err := flow1.Request(ctx, plugin.RequestPayload{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-same-1",
			Model:      "model-trio",
			Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "stream1-payload"}},
		}); err != nil {
			t.Fatalf("stream1 Request: %v", err)
		}
		if err := flow1.ModelObserve(ctx, plugin.ModelObservation{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-same-1",
			Model:      "model-trio",
			Response: trpcmodel.Response{
				Model: "model-trio-v1",
				Choices: []trpcmodel.Choice{{
					Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "stream1-reply"},
				}},
			},
			Usage:     trpcmodel.Usage{PromptTokens: 4, CompletionTokens: 3, TotalTokens: 7},
			Terminal:  "completed",
			Timestamp: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("stream1 ModelObserve: %v", err)
		}
		if err := flow1.Close(ctx); err != nil {
			t.Fatalf("stream1 Close: %v", err)
		}
		diag1 := readRLDiagnostics(t, ctx, flow1)
		if diag1.OutputDir != streamDir || diag1.Decisions < 1 || diag1.Attempts < 1 || diag1.Losses != 0 {
			t.Fatalf("stream1 diagnostics = %+v, want dir=%s decisions>=1 attempts>=1 losses=0", diag1, streamDir)
		}

		bundle2, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": streamDir})
		if err != nil {
			t.Fatalf("stream2 Build on existing dir: %v", err)
		}
		flow2, err := plugin.NewFlow(bundle2)
		if err != nil {
			_ = bundle2.Close(ctx)
			t.Fatalf("stream2 NewFlow: %v", err)
		}
		if _, _, err := flow2.Request(ctx, plugin.RequestPayload{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-same-2",
			Model:      "model-trio",
			Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "stream2-payload"}},
		}); err != nil {
			t.Fatalf("stream2 Request: %v", err)
		}
		if err := flow2.ModelObserve(ctx, plugin.ModelObservation{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: "dec-same-2",
			Model:      "model-trio",
			Response: trpcmodel.Response{
				Model: "model-trio-v1",
				Choices: []trpcmodel.Choice{{
					Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "stream2-reply"},
				}},
			},
			Usage:     trpcmodel.Usage{PromptTokens: 2, CompletionTokens: 1, TotalTokens: 3},
			Terminal:  "completed",
			Timestamp: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("stream2 ModelObserve: %v", err)
		}
		if err := flow2.Close(ctx); err != nil {
			t.Fatalf("stream2 Close: %v", err)
		}
		rawStream, err := os.ReadFile(filepath.Join(streamDir, rl.SinkRecordsFile))
		if err != nil {
			t.Fatalf("read %s: %v", rl.SinkRecordsFile, err)
		}
		if !strings.Contains(string(rawStream), "stream1-payload") || !strings.Contains(string(rawStream), "stream2-payload") {
			t.Fatalf("stream file missing appended records:\n%s", string(rawStream))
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
		userAddr := event.Address{AgentID: "tagent", SessionID: "chat-1"}
		reflectionAddr := event.Address{AgentID: "tagent", SessionID: "reflection"}
		harness := newMeditationEnvHarness("tagent", userAddr, reflectionAddr)

		var (
			failFirst atomic.Bool
			attempts  atomic.Int32
			mu        sync.Mutex
			delivered []string
		)
		failFirst.Store(true)
		harness.wakeFn = func(wCtx context.Context, req plugin.WakeInput) error {
			if req.Target == userAddr {
				mu.Lock()
				delivered = append(delivered, req.Prompt)
				mu.Unlock()
				return nil
			}
			attempts.Add(1)
			if failFirst.Load() {
				return errors.New("simulated model failure")
			}
			return harness.emitReflectionTurn(wCtx, req, "recovered-insight")
		}

		bundle, err := meditation.NewModule().Build(ctx, plugin.ModuleEnv{
			AgentID: "tagent",
			WorkDir: t.TempDir(),
			Facts:   harness,
			Waker:   harness,
		}, map[string]any{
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

		harness.onCommit = func(cbCtx context.Context, addr event.Address, rec plugin.CommittedFact) error {
			return bundle.Consumers[0].Apply(cbCtx, addr, rec)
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

		close(harness.ready)
		deadline := time.Now().Add(2 * time.Second)
		for attempts.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if attempts.Load() == 0 {
			t.Fatal("first reflection attempt never ran")
		}
		time.Sleep(30 * time.Millisecond)

		for _, rec := range harness.recordsOf(reflectionAddr) {
			if rec.Type == event.TypeAgentOutput {
				t.Fatalf("reflection output committed after failed Wake: %+v", rec)
			}
		}
		diagAfterFail := readMeditationDiagnostics(t, ctx, flow)
		if diagAfterFail.Charges == 0 || !diagAfterFail.Watermark.IsZero() {
			t.Fatalf("diagnostics after failed turn = %+v, want Charges>0 and zero watermark", diagAfterFail)
		}

		failFirst.Store(false)
		deadline = time.Now().Add(2 * time.Second)
		var outputCount int
		for time.Now().Before(deadline) {
			mu.Lock()
			got := len(delivered)
			mu.Unlock()
			if got > 0 {
				outputCount = 0
				for _, rec := range harness.recordsOf(reflectionAddr) {
					if rec.Type == event.TypeAgentOutput {
						outputCount++
					}
				}
				if outputCount > 0 {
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
		if outputCount != 1 {
			t.Fatalf("reflection output count after recovery = %d, want 1", outputCount)
		}
		diagAfterRecover := readMeditationDiagnostics(t, ctx, flow)
		if diagAfterRecover.Charges != 0 || diagAfterRecover.Watermark.IsZero() {
			t.Fatalf("diagnostics after recovery = %+v, want Charges=0 and non-zero watermark", diagAfterRecover)
		}
	}

	{
		sink := &c13FailingSink{err: rl.ErrCaptureRefused}
		bundle, err := rl.NewModuleWithSink(sink).Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, nil)
		if err != nil {
			t.Fatalf("NewModuleWithSink Build: %v", err)
		}
		flow, err := plugin.NewFlow(bundle)
		if err != nil {
			_ = bundle.Close(ctx)
			t.Fatalf("NewFlow: %v", err)
		}
		if err := flow.Observe(ctx, plugin.FactObservation{
			Scope:      event.Address{AgentID: "bot", SessionID: "chat-1"},
			AgentID:    "bot",
			SessionID:  "chat-1",
			DecisionID: "dec-loss-1",
			Record:     plugin.CommittedFact{ID: "f-loss-1", Type: event.TypeAgentOutput, Timestamp: time.Now().UTC()},
		}); !errors.Is(err, rl.ErrCaptureRefused) {
			t.Fatalf("Observe with failing sink = %v, want ErrCaptureRefused", err)
		}
		diag := readRLDiagnostics(t, ctx, flow)
		if diag.Losses == 0 || diag.LastLoss == "" {
			t.Fatalf("rl diagnostics after emit error = %+v, want Losses>0 and LastLoss!=empty", diag)
		}
		_ = flow.Close(ctx)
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

type c13FailingSink struct {
	err error
}

func (s *c13FailingSink) Emit(context.Context, rl.Line) error { return s.err }
func (s *c13FailingSink) Close() error                        { return nil }
