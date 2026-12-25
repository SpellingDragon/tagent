// Package telemetry supplies the parameterized observation module over the
// post-commit fact stream: framework log lines and OTel trace and metric records.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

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
	OTELEnabled   bool
	Observed      int64
	ModelObserved int64
	Errors        int64
}

// Module is the standard parameterized telemetry module.
type Module struct{}

// NewModule answers one telemetry module.
func NewModule() *Module {
	return &Module{}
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
	logObserver := NewLogObserver(trpclog.Default)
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

	if cfg.otelEnabled {
		sdk, err := NewSDKObserver()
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
				OTELEnabled:   cfg.otelEnabled,
				Observed:      observed.Load(),
				ModelObserved: modelObserved.Load(),
				Errors:        errCount.Load(),
			}, nil
		},
		Close: func(context.Context) error { return nil },
	}, nil
}

var _ plugin.Module = (*Module)(nil)
