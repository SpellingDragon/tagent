package compress

import (
	"context"
	"fmt"
	"sort"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// Module is the standard plugin module registered under the compress name. It
// rejects unknown mount parameters and answers a bundle carrying the compression
// stateful consumer.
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
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	if m == nil || m.store == nil {
		return plugin.Bundle{}, ErrNoStore
	}
	if len(params) > 0 {
		keys := make([]string, 0, len(params))
		for key := range params {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		return plugin.Bundle{}, fmt.Errorf("%w: unknown parameter %q", ErrInvalidParams, keys[0])
	}
	consumer := NewConsumer(m.store, m.opts...)
	if !consumer.windowed && consumer.windowResolver != nil {
		if window, ok := consumer.windowResolver(env.AgentID); ok {
			consumer.defaultWindow = window
			consumer.windowed = true
		}
	}
	return plugin.Bundle{
		Name:      ModuleName,
		Consumers: []plugin.StatefulConsumer{consumer},
	}, nil
}
