package telemetry

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// Layer names one SDK observation layer attempted for a committed fact.
type Layer string

const (
	// LayerTrace is the trace span layer.
	LayerTrace Layer = "trace"
	// LayerMetric is the metric counter layer.
	LayerMetric Layer = "metric"
)

// Attempt is one SDK layer attempt for a committed fact.
type Attempt struct {
	Layer   Layer
	Skipped bool
}

// AuditRecord carries the layered attempts made for one committed fact.
type AuditRecord struct {
	Fact     event.EventID
	Attempts []Attempt
}

// AuditSink receives the layered audit record of one observed fact.
type AuditSink interface {
	Audit(ctx context.Context, record AuditRecord) error
}

// SDKObserver records the layered OTel observation of each committed fact.
type SDKObserver struct {
	tracer      trace.Tracer
	meter       metric.Meter
	counter     metric.Int64Counter
	modelCalls  metric.Int64Counter
	modelTokens metric.Int64Counter
	audit       AuditSink
	enabled     bool
}

const (
	spanName        = "tagent.commit"
	modelSpanName   = "tagent.model.call"
	meterName       = "tagent/telemetry"
	counterName     = "tagent.committed.facts"
	modelCallsName  = "tagent.model.calls"
	modelTokensName = "tagent.model.tokens"
)

var (
	attrEventType     = attribute.Key("tagent.event.type")
	attrModelName     = attribute.Key("tagent.model")
	attrModelTerminal = attribute.Key("tagent.model.terminal")
	attrDecisionID    = attribute.Key("tagent.decision.id")
	attrTokensTotal   = attribute.Key("tagent.tokens.total")
	attrLatencyMs     = attribute.Key("tagent.latency_ms")
)

// SDKOption configures one SDKObserver at construction.
type SDKOption func(*SDKObserver)

// WithSDKTracer injects the tracer handle the trace layer records through.
func WithSDKTracer(tracer trace.Tracer) SDKOption {
	return func(o *SDKObserver) {
		if tracer != nil {
			o.tracer = tracer
		}
	}
}

// WithSDKMeter injects the meter handle the metric layer records through.
func WithSDKMeter(meter metric.Meter) SDKOption {
	return func(o *SDKObserver) {
		if meter != nil {
			o.meter = meter
		}
	}
}

// WithOTelDisabled switches the trace and metric layers off by configuration.
func WithOTelDisabled() SDKOption {
	return func(o *SDKObserver) { o.enabled = false }
}

// NewSDKObserver assembles one layered observer over the audit sink and handles.
func NewSDKObserver(audit AuditSink, opts ...SDKOption) (*SDKObserver, error) {
	o := &SDKObserver{
		tracer:  tracenoop.NewTracerProvider().Tracer(meterName),
		meter:   metricnoop.NewMeterProvider().Meter(meterName),
		audit:   audit,
		enabled: true,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	if !o.enabled {
		return o, nil
	}
	counter, err := o.meter.Int64Counter(counterName,
		metric.WithDescription("Committed facts observed through the post-commit bypass"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return nil, fmt.Errorf("telemetry: counter %s: %w", counterName, err)
	}
	modelCalls, err := o.meter.Int64Counter(modelCallsName,
		metric.WithDescription("Model decision calls observed"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return nil, fmt.Errorf("telemetry: counter %s: %w", modelCallsName, err)
	}
	modelTokens, err := o.meter.Int64Counter(modelTokensName,
		metric.WithDescription("Model tokens observed"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return nil, fmt.Errorf("telemetry: counter %s: %w", modelTokensName, err)
	}
	o.counter = counter
	o.modelCalls = modelCalls
	o.modelTokens = modelTokens
	return o, nil
}

// Observe records one committed fact through the layered attempt and audit sink.
func (o *SDKObserver) Observe(ctx context.Context, fact plugin.FactObservation) error {
	if o == nil {
		return errors.New("telemetry: observe on a nil SDK observer")
	}
	record := AuditRecord{Fact: fact.Record.ID, Attempts: make([]Attempt, 0, 2)}
	var failures []error

	traceAttempt := Attempt{Layer: LayerTrace}
	if !o.enabled {
		traceAttempt.Skipped = true
	} else {
		_, span := o.tracer.Start(ctx, spanName)
		span.SetAttributes(attrEventType.String(fact.Record.Type))
		span.End()
	}
	record.Attempts = append(record.Attempts, traceAttempt)

	metricAttempt := Attempt{Layer: LayerMetric}
	if !o.enabled {
		metricAttempt.Skipped = true
	} else {
		o.counter.Add(ctx, 1, metric.WithAttributes(attrEventType.String(fact.Record.Type)))
	}
	record.Attempts = append(record.Attempts, metricAttempt)

	if o.audit != nil {
		if err := o.audit.Audit(ctx, record); err != nil {
			failures = append(failures, fmt.Errorf("telemetry: audit layer: %w", err))
		}
	}
	return errors.Join(failures...)
}

// FactObserver answers the standard PostHook[FactObservation] face of the observer.
func (o *SDKObserver) FactObserver() plugin.FactObserver {
	return func(ctx context.Context, fact plugin.FactObservation) error {
		return o.Observe(ctx, fact)
	}
}

// ObserveModel records one model decision call span and token counters when OTel is enabled.
func (o *SDKObserver) ObserveModel(ctx context.Context, obs plugin.ModelObservation) error {
	if o == nil {
		return errors.New("telemetry: observe model on a nil SDK observer")
	}
	if !o.enabled {
		return nil
	}
	attrs := []attribute.KeyValue{
		attrModelName.String(obs.Model),
		attrModelTerminal.String(obs.Terminal),
		attrDecisionID.String(string(obs.DecisionID)),
		attrTokensTotal.Int(obs.Usage.TotalTokens),
		attrLatencyMs.Int64(obs.Latency.Milliseconds()),
	}
	_, span := o.tracer.Start(ctx, modelSpanName)
	span.SetAttributes(attrs...)
	span.End()
	o.modelCalls.Add(ctx, 1, metric.WithAttributes(attrModelName.String(obs.Model), attrModelTerminal.String(obs.Terminal)))
	if obs.Usage.TotalTokens > 0 {
		o.modelTokens.Add(ctx, int64(obs.Usage.TotalTokens), metric.WithAttributes(attrModelName.String(obs.Model)))
	}
	return nil
}

// ModelObserver answers the standard PostHook[ModelObservation] face of the observer.
func (o *SDKObserver) ModelObserver() plugin.ModelObserver {
	return func(ctx context.Context, obs plugin.ModelObservation) error {
		return o.ObserveModel(ctx, obs)
	}
}
