package compress

import (
	"context"
	"fmt"
	"math"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// Module is the standard plugin module registered under the compress name. It
// validates its build parameters and answers a bundle carrying the compression
// stateful consumer and its fact observer.
type Module struct {
	store durable.FactStore
	opts  []Option
}

// NewModule constructs the compress module over one fact store.
func NewModule(store durable.FactStore, opts ...Option) *Module {
	return &Module{store: store, opts: append([]Option(nil), opts...)}
}

// Name answers the plugin registry name of the compress module.
func (m *Module) Name() string { return ModuleName }

// Build validates params and builds the compress bundle.
func (m *Module) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	_ = env
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	if m == nil || m.store == nil {
		return plugin.Bundle{}, ErrNoStore
	}
	window, configured, err := decodeWindowParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	opts := append([]Option(nil), m.opts...)
	if configured {
		opts = append(opts, WithWindow(window))
	}
	consumer := NewConsumer(m.store, opts...)
	return plugin.Bundle{
		Name:          ModuleName,
		Consumers:     []plugin.StatefulConsumer{consumer},
		FactObservers: []plugin.FactObserver{consumer.Observe},
	}, nil
}

// decodeWindowParams validates the compress module parameter map.
func decodeWindowParams(params map[string]any) (FoldWindow, bool, error) {
	window := FoldWindow{}
	configured := false
	for key, raw := range params {
		switch key {
		case "context_window":
			value, err := intParam(key, raw)
			if err != nil {
				return FoldWindow{}, false, err
			}
			if value < 1 {
				return FoldWindow{}, false, fmt.Errorf("%w: parameter %q=%d needs a positive integer", ErrInvalidParams, key, value)
			}
			window.ContextWindow = value
			configured = true
		case "compress_threshold":
			value, err := floatParam(key, raw)
			if err != nil {
				return FoldWindow{}, false, err
			}
			if value <= 0 || value > 1 {
				return FoldWindow{}, false, fmt.Errorf("%w: parameter %q=%v needs a value in (0, 1]", ErrInvalidParams, key, value)
			}
			window.CompressThreshold = value
			configured = true
		case "keep_recent_tasks":
			value, err := intParam(key, raw)
			if err != nil {
				return FoldWindow{}, false, err
			}
			if value < 1 {
				return FoldWindow{}, false, fmt.Errorf("%w: parameter %q=%d needs a positive integer", ErrInvalidParams, key, value)
			}
			window.KeepRecentTasks = value
			configured = true
		default:
			return FoldWindow{}, false, fmt.Errorf("%w: unknown parameter %q", ErrInvalidParams, key)
		}
	}
	return window, configured, nil
}

// floatParam decodes one numeric parameter.
func floatParam(key string, raw any) (float64, error) {
	switch value := raw.(type) {
	case float64:
		return value, nil
	case float32:
		return float64(value), nil
	case int:
		return float64(value), nil
	case int64:
		return float64(value), nil
	case int32:
		return float64(value), nil
	default:
		return 0, fmt.Errorf("%w: parameter %q expects a number, got %T", ErrInvalidParams, key, raw)
	}
}

// intParam decodes one integer parameter.
func intParam(key string, raw any) (int, error) {
	switch value := raw.(type) {
	case int:
		return value, nil
	case int8:
		return int(value), nil
	case int16:
		return int(value), nil
	case int32:
		return int(value), nil
	case int64:
		return int(value), nil
	case uint:
		return int(value), nil
	case uint8:
		return int(value), nil
	case uint16:
		return int(value), nil
	case uint32:
		return int(value), nil
	case uint64:
		if value > math.MaxInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(value), nil
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
			return 0, fmt.Errorf("%w: parameter %q expects an integer", ErrInvalidParams, key)
		}
		if value > math.MaxInt || value < math.MinInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(value), nil
	default:
		return 0, fmt.Errorf("%w: parameter %q expects an integer, got %T", ErrInvalidParams, key, raw)
	}
}
