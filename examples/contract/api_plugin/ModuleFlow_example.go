package pluginexample

import (
	"context"
	"errors"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// ExampleModuleFlow registers one statically authorized module through the
// registry and composes its three pre-hook stages and fact observer into a
// single Flow.
func ExampleModuleFlow(ctx context.Context, facts plugin.ScopedFactReader, waker plugin.ScopedWaker, mount plugin.MountSpec) (*plugin.Flow, error) {
	registry := plugin.NewRegistry()
	module := plugin.ModuleFunc{
		ModuleName: "example",
		BuildFunc: func(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
			_ = env.AgentID
			_ = env.ContextWindow
			_ = env.Facts
			_ = env.Waker
			return plugin.Bundle{
				Name: "example",
				RequestHooks: []plugin.RequestHook{func(ctx context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					in.DynamicSystem = append(in.DynamicSystem, "scoped-context")
					return in, plugin.Allow(), nil
				}},
				CallHooks: []plugin.CallHook{func(ctx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					return in, plugin.Allow(), nil
				}},
				DeliveryHooks: []plugin.DeliveryHook{func(ctx context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
					return in, plugin.Allow(), nil
				}},
				FactObservers: []plugin.FactObserver{func(ctx context.Context, fact plugin.FactObservation) error {
					return nil
				}},
			}, nil
		},
	}
	if err := registry.Register(module); err != nil {
		return nil, err
	}
	env := plugin.ModuleEnv{
		AgentID:       "example",
		ContextWindow: 128000,
		Facts:         facts,
		Waker:         waker,
	}
	return registry.BuildAll(ctx, env, []plugin.MountSpec{mount})
}

// ExampleComposePreIdentityFreeze composes RequestHooks with ComposePre and
// verifies that mutating a frozen request identity fails closed with
// ErrIdentityMutated.
func ExampleComposePreIdentityFreeze(ctx context.Context) error {
	appendContext := func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
		in.DynamicSystem = append(in.DynamicSystem, "audit")
		return in, plugin.Allow(), nil
	}
	tamperIdentity := func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
		in.DecisionID = "tampered-decision"
		return in, plugin.Allow(), nil
	}
	pipeline := plugin.ComposePre[plugin.RequestPayload](appendContext, tamperIdentity)
	_, verdict, err := pipeline(ctx, plugin.RequestPayload{
		Address:    event.Address{AgentID: "assistant", SessionID: "session-1"},
		AgentID:    "assistant",
		DecisionID: "decision-1",
	})
	if !errors.Is(err, plugin.ErrIdentityMutated) || !verdict.IsBlocking() {
		return errors.New("expected blocking ErrIdentityMutated verdict")
	}
	return nil
}

// ExampleVerdict reports the three rulings a PreHook pipeline answers with.
func ExampleVerdict() {
	allow := plugin.Allow()
	hold := plugin.Hold("awaiting operator ruling", "example.hold", "approval-1")
	deny := plugin.Deny("the call is refused by policy", "example.deny")
	if allow.IsBlocking() || !hold.IsBlocking() || !deny.IsBlocking() {
		panic("unexpected verdict blocking state")
	}
}
