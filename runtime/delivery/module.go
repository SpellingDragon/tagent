package delivery

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// BindFlow attaches one composed flow as the delivery pipeline of the delivery
// consumer the flow carries.
func BindFlow(flow *plugin.Flow) error {
	if flow == nil {
		return fmt.Errorf("%w: nil flow", ErrDeliveryNotFound)
	}
	for _, consumer := range flow.Consumers {
		if dc, ok := consumer.(*Consumer); ok {
			dc.SetFlow(flow)
			return nil
		}
	}
	return fmt.Errorf("%w: flow carries no delivery consumer", ErrDeliveryNotFound)
}

// Module is the standard plugin module registered under the delivery name. It
// validates its build parameters and answers a bundle carrying the delivery
// stateful consumer and its fact observer.
type Module struct {
	store  durable.FactStore
	sender Sender
	opts   []Option
}

// NewModule constructs the delivery module over one fact store and sender.
func NewModule(store durable.FactStore, sender Sender, opts ...Option) *Module {
	return &Module{store: store, sender: sender, opts: append([]Option(nil), opts...)}
}

// Name answers the plugin registry name of the delivery module.
func (m *Module) Name() string { return ModuleName }

// Build validates params and builds the delivery bundle.
func (m *Module) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	_ = env
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	if m == nil || m.store == nil {
		return plugin.Bundle{}, ErrNoStore
	}
	if m.sender == nil {
		return plugin.Bundle{}, ErrNoSender
	}
	limit, backoff, err := decodeModuleParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	opts := append([]Option(nil), m.opts...)
	if limit > 0 {
		opts = append(opts, WithRetryLimit(limit))
	}
	if backoff > 0 {
		opts = append(opts, WithBackoff(backoff))
	}
	consumer := NewHost(m.store, m.sender, opts...)
	return plugin.Bundle{
		Name:          ModuleName,
		Consumers:     []plugin.StatefulConsumer{consumer},
		FactObservers: []plugin.FactObserver{consumer.Observe},
	}, nil
}

// decodeModuleParams validates the delivery module parameter map.
func decodeModuleParams(params map[string]any) (int, time.Duration, error) {
	limit := 0
	var backoff time.Duration
	for key, raw := range params {
		switch key {
		case "retry_limit":
			value, err := intParam(key, raw)
			if err != nil {
				return 0, 0, err
			}
			if value < 1 {
				return 0, 0, fmt.Errorf("%w: parameter %q=%d needs a positive integer", ErrInvalidParams, key, value)
			}
			limit = value
		case "backoff_ms":
			value, err := intParam(key, raw)
			if err != nil {
				return 0, 0, err
			}
			if value < 1 {
				return 0, 0, fmt.Errorf("%w: parameter %q=%d needs a positive integer", ErrInvalidParams, key, value)
			}
			backoff = time.Duration(value) * time.Millisecond
		default:
			return 0, 0, fmt.Errorf("%w: unknown parameter %q", ErrInvalidParams, key)
		}
	}
	return limit, backoff, nil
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
	case float32:
		return integralFloat(key, float64(value))
	case float64:
		return integralFloat(key, value)
	default:
		return 0, fmt.Errorf("%w: parameter %q expects an integer, got %T", ErrInvalidParams, key, raw)
	}
}

// integralFloat converts one integral floating-point parameter to int.
func integralFloat(key string, value float64) (int, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
		return 0, fmt.Errorf("%w: parameter %q expects an integer", ErrInvalidParams, key)
	}
	if value > math.MaxInt || value < math.MinInt {
		return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
	}
	return int(value), nil
}
