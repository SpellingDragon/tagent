package delivery

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

type routedCommitter struct {
	mu      sync.Mutex
	byAgent map[event.AgentID]plugin.ScopedFactCommitter
}

var _ plugin.ScopedFactCommitter = (*routedCommitter)(nil)

func (r *routedCommitter) bind(agentID event.AgentID, committer plugin.ScopedFactCommitter) {
	if agentID == "" || committer == nil {
		return
	}
	r.mu.Lock()
	r.byAgent[agentID] = committer
	r.mu.Unlock()
}

func (r *routedCommitter) hasAny() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.byAgent) > 0
}

func (r *routedCommitter) CommitFact(ctx context.Context, fact plugin.PendingFact) (plugin.CommittedFact, error) {
	switch {
	case fact.Target.IsComplete():
		r.mu.Lock()
		target := r.byAgent[fact.Target.AgentID]
		r.mu.Unlock()
		if target == nil {
			return plugin.CommittedFact{}, fmt.Errorf("%w: agent %q", plugin.ErrScopeUnauthorized, fact.Target.AgentID)
		}
		return target.CommitFact(ctx, fact)
	case fact.Target.IsZero():
		r.mu.Lock()
		var target plugin.ScopedFactCommitter
		for _, candidate := range r.byAgent {
			if candidate != nil {
				target = candidate
				break
			}
		}
		r.mu.Unlock()
		if target == nil {
			return plugin.CommittedFact{}, ErrNoStore
		}
		return target.CommitFact(ctx, fact)
	default:
		return plugin.CommittedFact{}, durable.ErrScopeIncomplete
	}
}

// Module is the standard plugin module registered under the delivery name. It
// validates its build parameters and answers a bundle carrying the shared
// delivery stateful consumer routed through each mounted agent's committer.
type Module struct {
	store  durable.FactStore
	sender Sender
	opts   []Option

	mu       sync.Mutex
	router   *routedCommitter
	consumer *Consumer
	limit    int
	backoff  time.Duration
}

// NewModule constructs the delivery module over one fact store and sender.
func NewModule(store durable.FactStore, sender Sender, opts ...Option) *Module {
	return &Module{
		store:  store,
		sender: sender,
		opts:   append([]Option(nil), opts...),
		router: &routedCommitter{byAgent: map[event.AgentID]plugin.ScopedFactCommitter{}},
	}
}

// Name answers the plugin registry name of the delivery module.
func (m *Module) Name() string { return ModuleName }

// Build validates params and builds the delivery bundle.
func (m *Module) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	if m == nil || (m.store == nil && env.Committer == nil) {
		return plugin.Bundle{}, ErrNoStore
	}
	if m.sender == nil {
		return plugin.Bundle{}, ErrNoSender
	}
	limit, backoff, err := decodeModuleParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.consumer != nil {
		if limit != m.limit || backoff != m.backoff {
			return plugin.Bundle{}, fmt.Errorf("%w: conflicting delivery parameters", ErrInvalidParams)
		}
		if env.Committer != nil {
			m.router.bind(env.AgentID, env.Committer)
		}
		return plugin.Bundle{
			Name:      ModuleName,
			Consumers: []plugin.StatefulConsumer{m.consumer},
		}, nil
	}
	opts := append([]Option(nil), m.opts...)
	if env.Committer != nil {
		m.router.bind(env.AgentID, env.Committer)
	}
	if m.router.hasAny() {
		opts = append(opts, WithFactCommitter(m.router))
	} else if m.store == nil {
		return plugin.Bundle{}, ErrNoStore
	}
	if limit > 0 {
		opts = append(opts, WithRetryLimit(limit))
	}
	if backoff > 0 {
		opts = append(opts, WithBackoff(backoff))
	}
	m.consumer = NewConsumer(m.store, m.sender, opts...)
	m.limit = limit
	m.backoff = backoff
	return plugin.Bundle{
		Name:      ModuleName,
		Consumers: []plugin.StatefulConsumer{m.consumer},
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
