// Package pluginexample holds the canonical examples of the uniform plugin contract:
// the parameterized Module registry, the composed Flow and the Verdict vocabulary.
package pluginexample

import (
	"context"

	"github.com/SpellingDragon/tagent/api/plugin"
)

// ExampleModuleFlow drives one parameterized module through the registry into a composed flow.
func ExampleModuleFlow(ctx context.Context, mount plugin.MountSpec) (*plugin.Flow, error) {
	registry := plugin.NewRegistry()
	module := plugin.ModuleFunc{
		ModuleName: "example",
		BuildFunc: func(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name: "example",
				CallHooks: []plugin.CallHook{func(ctx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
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
	return registry.BuildAll(ctx, plugin.ModuleEnv{AgentID: "example"}, []plugin.MountSpec{mount})
}

// ExampleVerdict reports the three rulings a PreHook or PostHook pipeline answers with.
func ExampleVerdict() {
	allow := plugin.Allow()
	hold := plugin.Hold("awaiting operator ruling", "example.hold", "approval-1")
	deny := plugin.Deny("the call is refused by policy", "example.deny")
	if allow.IsBlocking() || !hold.IsBlocking() || !deny.IsBlocking() {
		panic("unexpected verdict blocking state")
	}
}
