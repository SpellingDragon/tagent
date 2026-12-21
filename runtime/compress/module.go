package compress

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/plugin"
)

const (
	paramCompressThreshold = "compress_threshold"
	paramKeepRecentTasks   = "keep_recent_tasks"
)

type moduleParams struct {
	threshold       float64
	hasThreshold    bool
	keepRecentTasks int
	hasKeep         bool
}

// Module is the standard plugin module registered under the compress name. It
// validates fold-window mount parameters and answers a bundle carrying the
// compression stateful consumer.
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

// Build validates env.ContextWindow and params and builds the compress bundle.
func (m *Module) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	if m == nil || m.store == nil {
		return plugin.Bundle{}, ErrNoStore
	}
	if env.ContextWindow < 0 {
		return plugin.Bundle{}, fmt.Errorf("%w: context_window %d must be non-negative", ErrInvalidParams, env.ContextWindow)
	}
	parsed, err := decodeModuleParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	consumer := NewConsumer(m.store, m.opts...)
	if parsed.hasThreshold || parsed.hasKeep || env.ContextWindow > 0 {
		window := consumer.defaultWindow
		if env.ContextWindow > 0 {
			window.ContextWindow = env.ContextWindow
		}
		if parsed.hasThreshold {
			window.CompressThreshold = parsed.threshold
		}
		if parsed.hasKeep {
			window.KeepRecentTasks = parsed.keepRecentTasks
		}
		consumer.defaultWindow = window.Normalized()
		consumer.windowed = true
	}
	return plugin.Bundle{
		Name:      ModuleName,
		Consumers: []plugin.StatefulConsumer{consumer},
	}, nil
}

// decodeModuleParams validates compress_threshold and keep_recent_tasks and refuses unknown keys.
func decodeModuleParams(params map[string]any) (moduleParams, error) {
	out := moduleParams{
		threshold:       DefaultCompressThreshold,
		keepRecentTasks: DefaultKeepRecentTasks,
	}
	if len(params) == 0 {
		return out, nil
	}
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if key != paramCompressThreshold && key != paramKeepRecentTasks {
			return moduleParams{}, fmt.Errorf("%w: unknown parameter %q", ErrInvalidParams, key)
		}
	}
	for _, key := range keys {
		switch key {
		case paramCompressThreshold:
			value, err := floatParam(key, params[key])
			if err != nil {
				return moduleParams{}, err
			}
			if value <= 0 || value > 1 {
				return moduleParams{}, fmt.Errorf("%w: parameter %q=%v must be in (0, 1]", ErrInvalidParams, key, value)
			}
			out.threshold = value
			out.hasThreshold = true
		case paramKeepRecentTasks:
			value, err := intParam(key, params[key])
			if err != nil {
				return moduleParams{}, err
			}
			if value < 1 {
				return moduleParams{}, fmt.Errorf("%w: parameter %q=%d must be >= 1", ErrInvalidParams, key, value)
			}
			out.keepRecentTasks = value
			out.hasKeep = true
		}
	}
	return out, nil
}

// floatParam decodes one finite floating-point parameter without accepting booleans or strings.
func floatParam(key string, raw any) (float64, error) {
	var value float64
	switch v := raw.(type) {
	case float64:
		value = v
	case float32:
		value = float64(v)
	case int:
		value = float64(v)
	case int8:
		value = float64(v)
	case int16:
		value = float64(v)
	case int32:
		value = float64(v)
	case int64:
		value = float64(v)
	case uint:
		value = float64(v)
	case uint8:
		value = float64(v)
	case uint16:
		value = float64(v)
	case uint32:
		value = float64(v)
	case uint64:
		value = float64(v)
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0, fmt.Errorf("%w: parameter %q expects a number: %v", ErrInvalidParams, key, err)
		}
		value = parsed
	default:
		return 0, fmt.Errorf("%w: parameter %q expects a number, got %T", ErrInvalidParams, key, raw)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("%w: parameter %q must be finite", ErrInvalidParams, key)
	}
	return value, nil
}

// intParam decodes one exact integer parameter without accepting fractional floats, booleans or strings.
func intParam(key string, raw any) (int, error) {
	switch v := raw.(type) {
	case int:
		return v, nil
	case int8:
		return int(v), nil
	case int16:
		return int(v), nil
	case int32:
		return int(v), nil
	case int64:
		if v > math.MaxInt || v < math.MinInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(v), nil
	case uint:
		if uint64(v) > math.MaxInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(v), nil
	case uint8:
		return int(v), nil
	case uint16:
		return int(v), nil
	case uint32:
		return int(v), nil
	case uint64:
		if v > math.MaxInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(v), nil
	case float32:
		return integralFloat(key, float64(v))
	case float64:
		return integralFloat(key, v)
	case json.Number:
		parsed, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("%w: parameter %q expects an integer: %v", ErrInvalidParams, key, err)
		}
		if parsed > math.MaxInt || parsed < math.MinInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(parsed), nil
	default:
		return 0, fmt.Errorf("%w: parameter %q expects an integer, got %T", ErrInvalidParams, key, raw)
	}
}

// integralFloat converts one integral finite float64 parameter to int.
func integralFloat(key string, value float64) (int, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
		return 0, fmt.Errorf("%w: parameter %q expects an integer", ErrInvalidParams, key)
	}
	if value < float64(math.MinInt) || (strconv.IntSize == 64 && value >= 0x1p63) || (strconv.IntSize == 32 && value > math.MaxInt) {
		return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
	}
	return int(value), nil
}
