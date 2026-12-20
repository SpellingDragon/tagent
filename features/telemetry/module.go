// Package telemetry supplies the parameterized observation module over the
// post-commit fact stream: sink observers, framework log lines and layered OTel
// trace and metric records.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	trpclog "trpc.group/trpc-go/trpc-agent-go/log"

	"github.com/SpellingDragon/tagent/api/plugin"
)

// ModuleName is the registered module name of the telemetry module.
const ModuleName = "telemetry"

// ErrInvalidParams reports module parameters outside the declared schema.
var ErrInvalidParams = errors.New("telemetry: invalid module parameters")

// DiagnosticsSnapshot is the read-only diagnostics reading reported by the telemetry module.
type DiagnosticsSnapshot struct {
	Observer      bool
	SinkWired     bool
	OTELEnabled   bool
	Endpoint      string
	Observed      int64
	ModelObserved int64
	Errors        int64
}

// Option configures the telemetry module at construction.
type Option func(*Module)

// WithSink attaches a typed observation sink to the module.
func WithSink(sink FactSink) Option {
	return func(m *Module) { m.sink = sink }
}

// WithLogger attaches the framework logger the log observer renders through.
func WithLogger(logger trpclog.Logger) Option {
	return func(m *Module) { m.logger = logger }
}

// WithTracer attaches the tracer handle the OTel trace layer records through.
func WithTracer(tracer trace.Tracer) Option {
	return func(m *Module) { m.tracer = tracer }
}

// WithMeter attaches the meter handle the OTel metric layer records through.
func WithMeter(meter metric.Meter) Option {
	return func(m *Module) { m.meter = meter }
}

// WithCloser attaches one cleanup function run when the bundle closes.
func WithCloser(closer func(context.Context) error) Option {
	return func(m *Module) {
		if closer != nil {
			m.closers = append(m.closers, closer)
		}
	}
}

// Module is the standard parameterized telemetry module.
type Module struct {
	sink    FactSink
	logger  trpclog.Logger
	tracer  trace.Tracer
	meter   metric.Meter
	closers []func(context.Context) error
}

// NewModule answers one telemetry module configured by options.
func NewModule(opts ...Option) *Module {
	m := &Module{}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// Name reports the registered module name.
func (m *Module) Name() string { return ModuleName }

type telemetryParams struct {
	otelEnabled bool
}

func decodeParams(params map[string]any) (telemetryParams, error) {
	out := telemetryParams{}
	if params == nil {
		return out, nil
	}
	for key, value := range params {
		switch key {
		case "otel_enabled":
			flag, ok := value.(bool)
			if !ok {
				return telemetryParams{}, fmt.Errorf("%w: otel_enabled must be a bool", ErrInvalidParams)
			}
			out.otelEnabled = flag
		default:
			return telemetryParams{}, fmt.Errorf("%w: unknown key %q", ErrInvalidParams, key)
		}
	}
	return out, nil
}

// Build decodes the module parameters and answers the telemetry bundle.
func (m *Module) Build(ctx context.Context, _ plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	cfg, err := decodeParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}

	var observed atomic.Int64
	var modelObserved atomic.Int64
	var errCount atomic.Int64
	logger := trpclog.Default
	if m != nil && m.logger != nil {
		logger = m.logger
	}
	logObserver := NewLogObserver(logger)
	logFact := logObserver.FactObserver()
	observers := []plugin.FactObserver{
		func(obsCtx context.Context, fact plugin.FactObservation) error {
			observed.Add(1)
			if err := logFact(obsCtx, fact); err != nil {
				errCount.Add(1)
				return err
			}
			return nil
		},
	}
	logModel := logObserver.ModelObserver()
	modelObservers := []plugin.ModelObserver{
		func(obsCtx context.Context, obs plugin.ModelObservation) error {
			modelObserved.Add(1)
			if err := logModel(obsCtx, obs); err != nil {
				errCount.Add(1)
				return err
			}
			return nil
		},
	}

	sinkWired := m != nil && m.sink != nil
	if sinkWired {
		commitFact := NewCommitObserver(m.sink).FactObserver()
		observers = append(observers, func(obsCtx context.Context, fact plugin.FactObservation) error {
			if err := commitFact(obsCtx, fact); err != nil {
				errCount.Add(1)
				return err
			}
			return nil
		})
	}
	if cfg.otelEnabled {
		opts := make([]SDKOption, 0, 2)
		if m != nil && m.tracer != nil {
			opts = append(opts, WithSDKTracer(m.tracer))
		}
		if m != nil && m.meter != nil {
			opts = append(opts, WithSDKMeter(m.meter))
		}
		sdk, err := NewSDKObserver(nil, opts...)
		if err != nil {
			return plugin.Bundle{}, err
		}
		sdkFact := sdk.FactObserver()
		observers = append(observers, func(obsCtx context.Context, fact plugin.FactObservation) error {
			if err := sdkFact(obsCtx, fact); err != nil {
				errCount.Add(1)
				return err
			}
			return nil
		})
		sdkModel := sdk.ModelObserver()
		modelObservers = append(modelObservers, func(obsCtx context.Context, obs plugin.ModelObservation) error {
			if err := sdkModel(obsCtx, obs); err != nil {
				errCount.Add(1)
				return err
			}
			return nil
		})
	}

	var closeOnce sync.Once
	var closeErr error
	closers := []func(context.Context) error(nil)
	if m != nil {
		closers = append(closers, m.closers...)
	}
	closeFn := func(closeCtx context.Context) error {
		closeOnce.Do(func() {
			var errs []error
			for i := len(closers) - 1; i >= 0; i-- {
				if err := closers[i](closeCtx); err != nil {
					errs = append(errs, err)
				}
			}
			closeErr = errors.Join(errs...)
		})
		return closeErr
	}

	return plugin.Bundle{
		Name:           ModuleName,
		FactObservers:  observers,
		ModelObservers: modelObservers,
		Diagnostics: func(diagCtx context.Context) (any, error) {
			if err := diagCtx.Err(); err != nil {
				return nil, err
			}
			return DiagnosticsSnapshot{
				Observer:      len(observers) > 0,
				SinkWired:     sinkWired,
				OTELEnabled:   cfg.otelEnabled,
				Observed:      observed.Load(),
				ModelObserved: modelObserved.Load(),
				Errors:        errCount.Load(),
			}, nil
		},
		Close: closeFn,
	}, nil
}

var _ plugin.Module = (*Module)(nil)
