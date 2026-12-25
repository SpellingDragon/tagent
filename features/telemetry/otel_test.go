package telemetry

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

type invariantSpan struct {
	trace.Span
	name  string
	attrs []attribute.KeyValue
	ended bool
}

func (s *invariantSpan) SetAttributes(kv ...attribute.KeyValue) { s.attrs = append(s.attrs, kv...) }
func (s *invariantSpan) End(...trace.SpanEndOption)             { s.ended = true }

type invariantTracer struct {
	trace.Tracer
	mu    sync.Mutex
	spans []*invariantSpan
}

func (t *invariantTracer) Start(ctx context.Context, name string, _ ...trace.SpanStartOption) (context.Context, trace.Span) {
	t.mu.Lock()
	defer t.mu.Unlock()
	span := &invariantSpan{name: name}
	t.spans = append(t.spans, span)
	return ctx, span
}

func (t *invariantTracer) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.spans)
}

type invariantTracerProvider struct {
	tracenoop.TracerProvider
	mu          sync.Mutex
	tracer      *invariantTracer
	tracerNames []string
}

func (p *invariantTracerProvider) Tracer(name string, _ ...trace.TracerOption) trace.Tracer {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tracerNames = append(p.tracerNames, name)
	return p.tracer
}

type invariantAdd struct {
	counter string
	value   int64
	attrs   []attribute.KeyValue
}

type invariantCounter struct {
	metric.Int64Counter
	name  string
	meter *invariantMeter
}

func (c *invariantCounter) Add(_ context.Context, inc int64, opts ...metric.AddOption) {
	cfg := metric.NewAddConfig(opts)
	set := cfg.Attributes()
	c.meter.mu.Lock()
	defer c.meter.mu.Unlock()
	c.meter.adds = append(c.meter.adds, invariantAdd{counter: c.name, value: inc, attrs: set.ToSlice()})
}

type invariantMeter struct {
	metricnoop.Meter
	mu         sync.Mutex
	names      []string
	failOnName string
	counterErr error
	adds       []invariantAdd
}

func (m *invariantMeter) Int64Counter(name string, _ ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	if m.counterErr != nil && (m.failOnName == "" || m.failOnName == name) {
		return nil, m.counterErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.names = append(m.names, name)
	return &invariantCounter{name: name, meter: m}, nil
}

func (m *invariantMeter) additions() []invariantAdd {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]invariantAdd(nil), m.adds...)
}

type invariantMeterProvider struct {
	metricnoop.MeterProvider
	mu         sync.Mutex
	meter      *invariantMeter
	meterNames []string
}

func (p *invariantMeterProvider) Meter(name string, _ ...metric.MeterOption) metric.Meter {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.meterNames = append(p.meterNames, name)
	return p.meter
}

func withTestOTelProviders(t *testing.T, tracer *invariantTracer, meter *invariantMeter) (*invariantTracerProvider, *invariantMeterProvider) {
	t.Helper()
	tp := &invariantTracerProvider{tracer: tracer}
	mp := &invariantMeterProvider{meter: meter}
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})
	return tp, mp
}

func invariantObservation(key event.EventID, kind string) plugin.FactObservation {
	return plugin.FactObservation{
		Record: plugin.CommittedFact{ID: key, Type: kind, Timestamp: time.Unix(1700000000, 0).UTC()},
	}
}

func invariantAttr(attrs []attribute.KeyValue, key attribute.Key) (attribute.Value, bool) {
	for _, kv := range attrs {
		if kv.Key == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

func TestSDKObserverLayersAndSwitch(t *testing.T) {
	ctx := context.Background()

	closedTracer := &invariantTracer{}
	closedMeter := &invariantMeter{}
	withTestOTelProviders(t, closedTracer, closedMeter)
	withTestDefaultLogger(t, &recordingLogger{})
	closedBundle, err := NewModule().Build(ctx, plugin.ModuleEnv{}, map[string]any{"otel_enabled": false})
	if err != nil {
		t.Fatalf("Build otel_enabled=false = %v", err)
	}
	if len(closedMeter.names) != 0 {
		t.Fatalf("disabled module created counters %v, want none", closedMeter.names)
	}
	for _, observe := range closedBundle.FactObservers {
		if err := observe(ctx, invariantObservation("event-1", "turn.completed")); err != nil {
			t.Fatalf("Observe disabled = %v", err)
		}
	}
	if closedTracer.count() != 0 || len(closedMeter.additions()) != 0 {
		t.Fatalf("disabled layers recorded trace=%d metric=%d, want none", closedTracer.count(), len(closedMeter.additions()))
	}

	openTracer := &invariantTracer{}
	openMeter := &invariantMeter{}
	tp, mp := withTestOTelProviders(t, openTracer, openMeter)
	openObserver, err := NewSDKObserver()
	if err != nil {
		t.Fatalf("NewSDKObserver open = %v", err)
	}
	if len(tp.tracerNames) != 1 || tp.tracerNames[0] != meterName || len(mp.meterNames) != 1 || mp.meterNames[0] != meterName {
		t.Fatalf("provider scope names = tracer:%v meter:%v, want [%s]", tp.tracerNames, mp.meterNames, meterName)
	}
	if openObserver.counter == nil || openObserver.modelCalls == nil || openObserver.modelTokens == nil || len(openMeter.names) != 3 || openMeter.names[0] != counterName || openMeter.names[1] != modelCallsName || openMeter.names[2] != modelTokensName {
		t.Fatalf("open observer counter/names = %v / %v, want [%s %s %s]", openObserver.counter, openMeter.names, counterName, modelCallsName, modelTokensName)
	}
	if err := openObserver.Observe(ctx, invariantObservation("event-1", "turn.completed")); err != nil {
		t.Fatalf("Observe open = %v", err)
	}
	if openTracer.count() != 1 || !openTracer.spans[0].ended || openTracer.spans[0].name != spanName {
		t.Fatalf("spans = %+v, want one ended %s span", openTracer.spans, spanName)
	}
	value, ok := invariantAttr(openTracer.spans[0].attrs, attrEventType)
	if !ok || value.AsString() != "turn.completed" || len(openTracer.spans[0].attrs) != 1 {
		t.Fatalf("span attrs = %v, want only event type", openTracer.spans[0].attrs)
	}
	adds := openMeter.additions()
	if len(adds) != 1 || adds[0].counter != counterName || adds[0].value != 1 {
		t.Fatalf("counter additions = %+v, want one add of 1 on %s", adds, counterName)
	}
	if value, ok := invariantAttr(adds[0].attrs, attrEventType); !ok || value.AsString() != "turn.completed" || len(adds[0].attrs) != 1 {
		t.Fatalf("counter attrs = %v, want only event type", adds[0].attrs)
	}

	if err := openObserver.ObserveModel(ctx, plugin.ModelObservation{
		AgentID:    "bot",
		DecisionID: "dec-1",
		Model:      "gpt-test",
		Terminal:   "completed",
		Usage:      trpcmodel.Usage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10},
		Latency:    25 * time.Millisecond,
	}); err != nil {
		t.Fatalf("ObserveModel = %v", err)
	}
	if openTracer.count() != 2 || !openTracer.spans[1].ended || openTracer.spans[1].name != modelSpanName {
		t.Fatalf("model span = %+v, want ended %s", openTracer.spans, modelSpanName)
	}
	if v, ok := invariantAttr(openTracer.spans[1].attrs, attrTokensTotal); !ok || v.AsInt64() != 10 {
		t.Fatalf("model span attrs = %v, want tokens=10", openTracer.spans[1].attrs)
	}
	adds = openMeter.additions()
	if len(adds) != 3 || adds[1].counter != modelCallsName || adds[1].value != 1 || adds[2].counter != modelTokensName || adds[2].value != 10 {
		t.Fatalf("model additions = %+v, want calls=1 and tokens=10", adds)
	}

	if err := openObserver.ObserveModel(ctx, plugin.ModelObservation{
		AgentID:    "bot",
		DecisionID: "dec-2",
		Model:      "gpt-test",
		Terminal:   "empty",
	}); err != nil {
		t.Fatalf("ObserveModel zero tokens = %v", err)
	}
	if len(openMeter.additions()) != 4 {
		t.Fatalf("zero-token additions = %+v, want no token counter increment", openMeter.additions())
	}

	for _, key := range []event.EventID{"event-a", "event-b"} {
		if err := openObserver.Observe(ctx, invariantObservation(key, "turn.completed")); err != nil {
			t.Fatalf("Observe %s = %v", key, err)
		}
	}
	for _, span := range openTracer.spans {
		for _, attr := range span.attrs {
			if attr.Value.AsString() == "event-a" || attr.Value.AsString() == "event-b" {
				t.Fatalf("span carries high-cardinality identity %q", attr.Value.AsString())
			}
		}
	}

	for _, name := range []string{counterName, modelCallsName, modelTokensName} {
		badMeter := &invariantMeter{failOnName: name, counterErr: errors.New("no meter provider")}
		withTestOTelProviders(t, &invariantTracer{}, badMeter)
		if observer, err := NewSDKObserver(); err == nil || observer != nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("NewSDKObserver bad meter(%s) = (%v, %v), want named counter error", name, observer, err)
		}
	}

	var nilObserver *SDKObserver
	if err := nilObserver.Observe(ctx, invariantObservation("event-1", "turn.completed")); err == nil {
		t.Fatal("nil observer Observe = nil, want error")
	}
	if err := nilObserver.ObserveModel(ctx, plugin.ModelObservation{}); err == nil {
		t.Fatal("nil observer ObserveModel = nil, want error")
	}
	if err := (&SDKObserver{}).Observe(ctx, invariantObservation("event-1", "turn.completed")); err == nil {
		t.Fatal("zero observer Observe = nil, want error")
	}
	if err := (&SDKObserver{}).ObserveModel(ctx, plugin.ModelObservation{}); err == nil {
		t.Fatal("zero observer ObserveModel = nil, want error")
	}
}
