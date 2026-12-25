package telemetry

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/SpellingDragon/tagent/api/plugin"
)

// SDKObserver records OTel trace spans and metric counters for committed facts
// and model calls.
type SDKObserver struct {
	tracer      trace.Tracer
	counter     metric.Int64Counter
	modelCalls  metric.Int64Counter
	modelTokens metric.Int64Counter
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

// NewSDKObserver assembles one OTel observer using the global OpenTelemetry providers.
func NewSDKObserver() (*SDKObserver, error) {
	tracer := otel.GetTracerProvider().Tracer(meterName)
	meter := otel.GetMeterProvider().Meter(meterName)
	counter, err := meter.Int64Counter(counterName,
		metric.WithDescription("Committed facts observed through the post-commit bypass"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return nil, fmt.Errorf("telemetry: counter %s: %w", counterName, err)
	}
	modelCalls, err := meter.Int64Counter(modelCallsName,
		metric.WithDescription("Model decision calls observed"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return nil, fmt.Errorf("telemetry: counter %s: %w", modelCallsName, err)
	}
	modelTokens, err := meter.Int64Counter(modelTokensName,
		metric.WithDescription("Model tokens observed"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return nil, fmt.Errorf("telemetry: counter %s: %w", modelTokensName, err)
	}
	return &SDKObserver{
		tracer:      tracer,
		counter:     counter,
		modelCalls:  modelCalls,
		modelTokens: modelTokens,
	}, nil
}

// Observe records one committed fact span and counter.
func (o *SDKObserver) Observe(ctx context.Context, fact plugin.FactObservation) error {
	if o == nil || o.tracer == nil || o.counter == nil {
		return errors.New("telemetry: observe on an unwired SDK observer")
	}
	_, span := o.tracer.Start(ctx, spanName)
	span.SetAttributes(attrEventType.String(fact.Record.Type))
	span.End()
	o.counter.Add(ctx, 1, metric.WithAttributes(attrEventType.String(fact.Record.Type)))
	return nil
}

// FactObserver answers the standard PostHook[FactObservation] face of the observer.
func (o *SDKObserver) FactObserver() plugin.FactObserver {
	return func(ctx context.Context, fact plugin.FactObservation) error {
		return o.Observe(ctx, fact)
	}
}

// ObserveModel records one model decision call span and token counters.
func (o *SDKObserver) ObserveModel(ctx context.Context, obs plugin.ModelObservation) error {
	if o == nil || o.tracer == nil || o.modelCalls == nil || o.modelTokens == nil {
		return errors.New("telemetry: observe model on an unwired SDK observer")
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
