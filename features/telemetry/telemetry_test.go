package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

func withTestDefaultLogger(t *testing.T, logger trpclog.Logger) {
	t.Helper()
	prev := trpclog.Default
	trpclog.Default = logger
	t.Cleanup(func() {
		trpclog.Default = prev
	})
}

type logLine struct {
	level string
	text  string
}

var errRecordingLogger = errors.New("the logger refused the write")

type recordingLogger struct {
	mu         sync.Mutex
	lines      []logLine
	panicsLeft int
}

func (l *recordingLogger) record(level, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.panicsLeft > 0 {
		l.panicsLeft--
		panic(errRecordingLogger)
	}
	l.lines = append(l.lines, logLine{level: level, text: text})
}

func (l *recordingLogger) Debug(args ...any) { l.record("debug", fmt.Sprint(args...)) }
func (l *recordingLogger) Debugf(format string, args ...any) {
	l.record("debug", fmt.Sprintf(format, args...))
}
func (l *recordingLogger) Info(args ...any) { l.record("info", fmt.Sprint(args...)) }
func (l *recordingLogger) Infof(format string, args ...any) {
	l.record("info", fmt.Sprintf(format, args...))
}
func (l *recordingLogger) Warn(args ...any) { l.record("warn", fmt.Sprint(args...)) }
func (l *recordingLogger) Warnf(format string, args ...any) {
	l.record("warn", fmt.Sprintf(format, args...))
}
func (l *recordingLogger) Error(args ...any) { l.record("error", fmt.Sprint(args...)) }
func (l *recordingLogger) Errorf(format string, args ...any) {
	l.record("error", fmt.Sprintf(format, args...))
}
func (l *recordingLogger) Fatal(args ...any) { l.record("fatal", fmt.Sprint(args...)) }
func (l *recordingLogger) Fatalf(format string, args ...any) {
	l.record("fatal", fmt.Sprintf(format, args...))
}

func (l *recordingLogger) at(level string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range l.lines {
		if line.level == level {
			out = append(out, line.text)
		}
	}
	return out
}

func (l *recordingLogger) taken() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.lines))
	for _, line := range l.lines {
		out = append(out, line.level+": "+line.text)
	}
	return out
}

func turnObservations() []plugin.FactObservation {
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	body := func(role, content string, calls int) []byte {
		payload := map[string]any{"role": role, "content": content}
		if calls > 0 {
			items := make([]map[string]any, calls)
			for i := range items {
				items[i] = map[string]any{"id": fmt.Sprintf("call-%d", i)}
			}
			payload["tool_calls"] = items
		}
		raw, _ := json.Marshal(payload)
		return raw
	}
	return []plugin.FactObservation{
		{Scope: addr, AgentID: "agent-a", SessionID: "session-a", Record: plugin.CommittedFact{ID: "fact-turn", Type: event.TypeExternalInput, Body: body("user", "hello", 0)}},
		{Scope: addr, AgentID: "agent-a", SessionID: "session-a", Record: plugin.CommittedFact{ID: "fact-tool", Type: event.TypeActionCommand, Meta: map[string]string{"tool": "echo"}, Body: body("tool", "out-a", 0)}},
		{Scope: addr, AgentID: "agent-a", SessionID: "session-a", Record: plugin.CommittedFact{ID: "fact-settle", Type: event.TypeTaskSettled, Body: body("tool", "settled", 0)}},
		{Scope: addr, AgentID: "agent-a", SessionID: "session-a", Record: plugin.CommittedFact{ID: "fact-out", Type: event.TypeAgentOutput, Body: body("assistant", "done", 0)}},
	}
}

func TestLogObserverRendersBoundedLines(t *testing.T) {
	ctx := context.Background()
	logger := &recordingLogger{}
	observer := NewLogObserver(logger)
	for _, fact := range turnObservations() {
		if err := observer.Observe(ctx, fact); err != nil {
			t.Fatalf("Observe(%s) = %v", fact.Record.ID, err)
		}
	}
	infos := logger.at("info")
	if len(infos) != 2 {
		t.Fatalf("info lines = %v, want turn start and turn end", infos)
	}
	if !strings.Contains(infos[0], "turn start fact=fact-turn") || !strings.Contains(infos[0], "agent=agent-a") {
		t.Fatalf("first info = %q, want turn start of agent-a", infos[0])
	}
	if !strings.Contains(infos[1], "turn end fact=fact-out") || !strings.Contains(infos[1], "session=session-a") {
		t.Fatalf("second info = %q, want turn end of session-a", infos[1])
	}
	debugs := logger.at("debug")
	if len(debugs) != 2 {
		t.Fatalf("debug lines = %v, want tool call and delivery", debugs)
	}
	if !strings.Contains(debugs[0], "tool call fact=fact-tool") || !strings.Contains(debugs[0], "tool=echo") {
		t.Fatalf("first debug = %q, want tool call", debugs[0])
	}
	if !strings.Contains(debugs[0], "content=5B") {
		t.Fatalf("first debug = %q, want bounded content size", debugs[0])
	}
	if !strings.Contains(debugs[1], "delivery fact=fact-settle") || !strings.Contains(debugs[1], "target=agent-a/session-a") {
		t.Fatalf("second debug = %q, want delivery target", debugs[1])
	}
	for _, line := range logger.taken() {
		if strings.Contains(line, "out-a") || strings.Contains(line, "hello") {
			t.Fatalf("line = %q, want no payload content", line)
		}
	}

	noID := &recordingLogger{}
	if err := NewLogObserver(noID).Observe(ctx, plugin.FactObservation{Record: plugin.CommittedFact{Type: event.TypeAgentOutput}}); err != nil {
		t.Fatalf("Observe without identity = %v, want nil", err)
	}
	if warns := noID.at("warn"); len(warns) != 1 || !strings.Contains(warns[0], "fact without an identity") {
		t.Fatalf("warnings = %v, want missing identity warning", warns)
	}

	failing := &recordingLogger{panicsLeft: 1}
	if err := NewLogObserver(failing).Observe(ctx, turnObservations()[0]); err != nil {
		t.Fatalf("Observe through failing logger = %v, want recovered", err)
	}
	if debugs := failing.at("debug"); len(debugs) != 1 || !strings.Contains(debugs[0], "recovered a failing logger") {
		t.Fatalf("debug lines = %v, want recovered gap line", debugs)
	}

	var nilObserver *LogObserver
	if err := nilObserver.Observe(ctx, turnObservations()[0]); !errors.Is(err, ErrLogObserverUnwired) {
		t.Fatalf("nil observer = %v, want ErrLogObserverUnwired", err)
	}
	if err := (&LogObserver{}).Observe(ctx, turnObservations()[0]); !errors.Is(err, ErrLogObserverUnwired) {
		t.Fatalf("unwired observer = %v, want ErrLogObserverUnwired", err)
	}
}

func TestTelemetryModuleBuildsObserversAndCloses(t *testing.T) {
	ctx := context.Background()
	if n := reflect.TypeOf(Module{}).NumField(); n != 0 {
		t.Fatalf("Module has %d fields, want 0", n)
	}
	logger := &recordingLogger{}
	withTestDefaultLogger(t, logger)
	tracer := &invariantTracer{}
	meter := &invariantMeter{}
	withTestOTelProviders(t, tracer, meter)

	module := NewModule()
	if module.Name() != ModuleName {
		t.Fatalf("module name = %q, want %q", module.Name(), ModuleName)
	}
	bundle, err := module.Build(ctx, plugin.ModuleEnv{}, map[string]any{"otel_enabled": false})
	if err != nil {
		t.Fatalf("Build = %v", err)
	}
	if bundle.Name != ModuleName || len(bundle.FactObservers) != 1 || len(bundle.ModelObservers) != 1 || bundle.Close == nil {
		t.Fatalf("bundle = %+v, want one fact observer, one model observer, and close hook", bundle)
	}
	fact := turnObservations()[3]
	for _, observer := range bundle.FactObservers {
		if err := observer(ctx, fact); err != nil {
			t.Fatalf("observer = %v", err)
		}
	}
	if infos := logger.at("info"); len(infos) != 1 || !strings.Contains(infos[0], "turn end fact=fact-out") {
		t.Fatalf("log lines = %v, want one turn end for fact-out", infos)
	}
	if tracer.count() != 0 || len(meter.additions()) != 0 {
		t.Fatalf("disabled OTel recorded spans=%d metrics=%d, want 0", tracer.count(), len(meter.additions()))
	}
	if err := bundle.Close(ctx); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if err := bundle.Close(ctx); err != nil {
		t.Fatalf("second Close = %v", err)
	}

	nilParamsBundle, err := module.Build(ctx, plugin.ModuleEnv{}, nil)
	if err != nil {
		t.Fatalf("Build(nil params) = %v", err)
	}
	if len(nilParamsBundle.FactObservers) != 1 || len(nilParamsBundle.ModelObservers) != 1 {
		t.Fatalf("nil params observers = (%d, %d), want (1, 1)", len(nilParamsBundle.FactObservers), len(nilParamsBundle.ModelObservers))
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := module.Build(canceled, plugin.ModuleEnv{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Build(canceled) = %v, want context.Canceled", err)
	}

	invalid := []map[string]any{
		{"unknown": 1},
		{"otel_enabled": "yes"},
		{"endpoint": 42},
		{"otel_enabled": false, "endpoint": "collector:4317"},
	}
	for i, params := range invalid {
		if _, err := module.Build(ctx, plugin.ModuleEnv{}, params); !errors.Is(err, ErrInvalidParams) {
			t.Fatalf("invalid params %d = %v, want ErrInvalidParams", i, err)
		}
	}
}

func TestTelemetryModuleDiagnosticsSnapshot(t *testing.T) {
	ctx := context.Background()
	logger := &recordingLogger{}
	withTestDefaultLogger(t, logger)
	tracer := &invariantTracer{}
	meter := &invariantMeter{}
	withTestOTelProviders(t, tracer, meter)

	bundle, err := NewModule().Build(ctx, plugin.ModuleEnv{}, map[string]any{
		"otel_enabled": true,
	})
	if err != nil {
		t.Fatalf("Build = %v", err)
	}
	if bundle.Diagnostics == nil {
		t.Fatal("bundle.Diagnostics = nil, want diagnostics function")
	}
	flow, err := plugin.NewFlow(bundle)
	if err != nil {
		t.Fatalf("NewFlow = %v", err)
	}
	if err := flow.Observe(ctx, turnObservations()[0]); err != nil {
		t.Fatalf("first Observe = %v", err)
	}
	if err := flow.Observe(ctx, turnObservations()[1]); err != nil {
		t.Fatalf("second Observe = %v", err)
	}
	if err := flow.ModelObserve(ctx, plugin.ModelObservation{
		AgentID:    "agent-a",
		DecisionID: "dec-diag-1",
		Model:      "model-diag",
		Terminal:   "completed",
		Usage:      trpcmodel.Usage{PromptTokens: 12, CompletionTokens: 8, TotalTokens: 20},
		Latency:    15 * time.Millisecond,
	}); err != nil {
		t.Fatalf("ModelObserve = %v", err)
	}
	diagMap, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("Diagnostics = %v", err)
	}
	snap, ok := diagMap[ModuleName].(DiagnosticsSnapshot)
	if !ok {
		t.Fatalf("Diagnostics[%q] type = %T, want DiagnosticsSnapshot", ModuleName, diagMap[ModuleName])
	}
	if !snap.Observer || !snap.OTELEnabled || snap.Observed != 2 || snap.ModelObserved != 1 || snap.Errors != 0 {
		t.Fatalf("DiagnosticsSnapshot = %+v, want Observer=true OTELEnabled=true Observed=2 ModelObserved=1 Errors=0", snap)
	}
	if tracer.count() != 3 {
		t.Fatalf("tracer spans = %d, want 3 (2 facts + 1 model)", tracer.count())
	}
	if adds := meter.additions(); len(adds) != 4 {
		t.Fatalf("meter additions = %d, want 4 (2 facts + 1 model call + 1 model tokens)", len(adds))
	}

	withTestDefaultLogger(t, nil)
	errBundle, err := NewModule().Build(ctx, plugin.ModuleEnv{}, map[string]any{"otel_enabled": false})
	if err != nil {
		t.Fatalf("Build unwired logger = %v", err)
	}
	errFlow, err := plugin.NewFlow(errBundle)
	if err != nil {
		t.Fatalf("NewFlow unwired logger = %v", err)
	}
	if err := errFlow.Observe(ctx, turnObservations()[0]); !errors.Is(err, ErrLogObserverUnwired) {
		t.Fatalf("Observe unwired logger = %v, want ErrLogObserverUnwired", err)
	}
	if err := errFlow.ModelObserve(ctx, plugin.ModelObservation{DecisionID: "dec-err-1"}); !errors.Is(err, ErrLogObserverUnwired) {
		t.Fatalf("ModelObserve unwired logger = %v, want ErrLogObserverUnwired", err)
	}
	errDiag, err := errFlow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("Diagnostics unwired logger = %v", err)
	}
	errSnap, ok := errDiag[ModuleName].(DiagnosticsSnapshot)
	if !ok || !errSnap.Observer || errSnap.OTELEnabled || errSnap.Observed != 1 || errSnap.ModelObserved != 1 || errSnap.Errors != 2 {
		t.Fatalf("error DiagnosticsSnapshot = %+v, want Observer=true OTELEnabled=false Observed=1 ModelObserved=1 Errors=2", errDiag[ModuleName])
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := bundle.Diagnostics(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Diagnostics(canceled) = %v, want context.Canceled", err)
	}
}
