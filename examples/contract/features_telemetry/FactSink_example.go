// Package telemetryexample holds the canonical example of the telemetry module and its fact sink.
package telemetryexample

import (
	"context"

	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/telemetry"
)

// demoFactSink records every committed fact observation it receives.
type demoFactSink struct {
	seen int
}

// Observe records one committed fact observation.
func (s *demoFactSink) Observe(ctx context.Context, fact plugin.FactObservation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.seen++
	return nil
}

// ExampleTelemetryModule builds the telemetry module over one typed observation sink.
func ExampleTelemetryModule(ctx context.Context, env plugin.ModuleEnv) (plugin.Bundle, error) {
	module := telemetry.NewModule(telemetry.WithSink(&demoFactSink{}))
	return module.Build(ctx, env, map[string]any{"otel_enabled": false})
}
