package telemetry

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"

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

type invariantAdd struct {
	value int64
	attrs []attribute.KeyValue
}

type invariantCounter struct {
	metric.Int64Counter
	meter *invariantMeter
}

func (c *invariantCounter) Add(_ context.Context, inc int64, opts ...metric.AddOption) {
	cfg := metric.NewAddConfig(opts)
	set := cfg.Attributes()
	c.meter.mu.Lock()
	defer c.meter.mu.Unlock()
	c.meter.adds = append(c.meter.adds, invariantAdd{value: inc, attrs: set.ToSlice()})
}

type invariantMeter struct {
	metricnoop.Meter
	mu         sync.Mutex
	names      []string
	counterErr error
	adds       []invariantAdd
}

func (m *invariantMeter) Int64Counter(name string, opts ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	if m.counterErr != nil {
		return nil, m.counterErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.names = append(m.names, name)
	return &invariantCounter{meter: m}, nil
}

func (m *invariantMeter) additions() []invariantAdd {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]invariantAdd(nil), m.adds...)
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

	tracer := &invariantTracer{}
	meter := &invariantMeter{}
	closed, err := NewSDKObserver(WithOTelDisabled(), WithSDKTracer(tracer), WithSDKMeter(meter))
	if err != nil {
		t.Fatalf("NewSDKObserver closed = %v", err)
	}
	if closed.counter != nil || len(meter.names) != 0 {
		t.Fatalf("closed observer created counter %v / %v, want none", closed.counter, meter.names)
	}
	if err := closed.Observe(ctx, invariantObservation("event-1", "turn.completed")); err != nil {
		t.Fatalf("Observe closed = %v", err)
	}
	if tracer.count() != 0 || len(meter.additions()) != 0 {
		t.Fatalf("closed layers recorded trace=%d metric=%d, want none", tracer.count(), len(meter.additions()))
	}

	openTracer := &invariantTracer{}
	openMeter := &invariantMeter{}
	openObserver, err := NewSDKObserver(WithSDKTracer(openTracer), WithSDKMeter(openMeter))
	if err != nil {
		t.Fatalf("NewSDKObserver open = %v", err)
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
	if len(adds) != 1 || adds[0].value != 1 {
		t.Fatalf("counter additions = %+v, want one add of 1", adds)
	}
	if value, ok := invariantAttr(adds[0].attrs, attrEventType); !ok || value.AsString() != "turn.completed" || len(adds[0].attrs) != 1 {
		t.Fatalf("counter attrs = %v, want only event type", adds[0].attrs)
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

	badMeter := &invariantMeter{counterErr: errors.New("no meter provider")}
	if observer, err := NewSDKObserver(WithSDKMeter(badMeter)); err == nil || observer != nil || !strings.Contains(err.Error(), counterName) {
		t.Fatalf("NewSDKObserver bad meter = (%v, %v), want named counter error", observer, err)
	}
	var nilObserver *SDKObserver
	if err := nilObserver.Observe(ctx, invariantObservation("event-1", "turn.completed")); err == nil {
		t.Fatal("nil observer Observe = nil, want error")
	}
}
