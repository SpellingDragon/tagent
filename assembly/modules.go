package assembly

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/features/telemetry"
	"github.com/SpellingDragon/tagent/runtime/compress"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

// deliveryAccount is the narrow behavior face the composition root drives
// outbound delivery obligations through.
type deliveryAccount interface {
	Deliver(ctx context.Context, obligation string, d plugin.DeliveryPayload) (int, string)
	RunDueRetries(ctx context.Context, now time.Time) (int, error)
	Obligations() []delivery.Obligation
	HeldDeliveries() []delivery.HeldDelivery
	Approve(ctx context.Context, obligation string) error
	Refuse(ctx context.Context, obligation string) error
}

// moduleDelivery names the delivery module; the sibling constants name the other standard modules.
const (
	moduleDelivery   = "delivery"
	moduleCompress   = "compress"
	moduleApproval   = "approval"
	moduleGovernance = "governance"
	moduleMeditation = "meditation"
	moduleTelemetry  = "telemetry"
	moduleRL         = "rl"
)

// ErrModuleParams reports module parameters this host cannot decode.
var ErrModuleParams = errors.New("tagent: invalid module parameters")

// buildModuleRegistry registers the seven standard modules over one store.
func buildModuleRegistry(store durable.FactStore, sender delivery.Sender, approvals *approval.ApprovalManager) (*plugin.Registry, error) {
	registry := plugin.NewRegistry()
	var deliveryModule plugin.Module
	if sender != nil {
		deliveryModule = delivery.NewModule(store, sender)
	} else {
		deliveryModule = plugin.ModuleFunc{
			ModuleName: moduleDelivery,
			BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
				return plugin.Bundle{}, delivery.ErrNoSender
			},
		}
	}
	modules := []plugin.Module{
		deliveryModule,
		compress.NewModule(store),
		approvalModule(store, approvals),
		governance.NewModule(),
		meditation.NewModule(),
		telemetry.NewModule(),
		rl.Module,
	}
	for _, module := range modules {
		if err := registry.Register(module); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

// approvalModule adapts the approval manager onto the standard module contract.
func approvalModule(store durable.FactStore, provided *approval.ApprovalManager) plugin.ModuleFunc {
	return plugin.ModuleFunc{
		ModuleName: moduleApproval,
		BuildFunc: func(ctx context.Context, _ plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
			if err := ctx.Err(); err != nil {
				return plugin.Bundle{}, err
			}
			ttl, err := approvalTTL(params)
			if err != nil {
				return plugin.Bundle{}, err
			}
			manager := provided
			if manager == nil {
				manager = approval.NewApprovalManager("", ttl, approval.WithApprovalStore(store))
			}
			if manager.Name() != moduleApproval {
				return plugin.Bundle{}, fmt.Errorf("%w: approval manager carries another name", plugin.ErrInvalidBundle)
			}
			if err := manager.BindStore(ctx, store); err != nil {
				return plugin.Bundle{}, err
			}
			return plugin.Bundle{
				Name:      moduleApproval,
				CallHooks: []plugin.CallHook{manager.CallHook()},
				Consumers: []plugin.StatefulConsumer{manager},
			}, nil
		},
	}
}

// approvalTTL decodes the optional ttl parameter of the approval module.
func approvalTTL(params map[string]any) (time.Duration, error) {
	var ttl time.Duration
	for key, raw := range params {
		if key != "ttl" {
			return 0, fmt.Errorf("%w: unknown approval parameter %q", ErrModuleParams, key)
		}
		switch value := raw.(type) {
		case string:
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return 0, fmt.Errorf("%w: ttl: %v", ErrModuleParams, err)
			}
			ttl = parsed
		case time.Duration:
			ttl = value
		default:
			return 0, fmt.Errorf("%w: ttl expects a duration", ErrModuleParams)
		}
	}
	if ttl < 0 {
		return 0, fmt.Errorf("%w: ttl cannot be negative", ErrModuleParams)
	}
	return ttl, nil
}

// mountSpecs maps config plugin mounts onto registry mount specs.
func mountSpecs(mounts []config.PluginMount) []plugin.MountSpec {
	out := make([]plugin.MountSpec, 0, len(mounts))
	for _, mount := range mounts {
		out = append(out, plugin.MountSpec{Name: mount.Name, Disabled: mount.Disabled, With: mount.With})
	}
	return out
}

// combineFlows joins a run-level flow with one agent flow into one pipeline.
func combineFlows(base, extra *plugin.Flow) *plugin.Flow {
	return plugin.CombineFlows(base, extra)
}

// scopedConsumer keys one agent-level consumer under a per-agent name so two
// agents declaring the same module never collide in the checkpoint slices.
type scopedConsumer struct {
	name  string
	inner plugin.StatefulConsumer
}

var _ plugin.StatefulConsumer = (*scopedConsumer)(nil)

// Name reports the per-agent consumer name.
func (c *scopedConsumer) Name() string { return c.name }

// Apply forwards one committed fact to the wrapped consumer.
func (c *scopedConsumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	return c.inner.Apply(ctx, scope, record)
}

// Snapshot forwards the scope snapshot to the wrapped consumer.
func (c *scopedConsumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	return c.inner.Snapshot(ctx, scope)
}

// Restore forwards the scope restore to the wrapped consumer.
func (c *scopedConsumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	return c.inner.Restore(ctx, scope, data)
}

// bindDeliveryFlow finds the delivery consumer among the built flows and binds
// the composed flow as its delivery hook pipeline.
func (r *Run) bindDeliveryFlow() {
	if r == nil {
		return
	}
	for _, flow := range r.flows {
		if flow == nil {
			continue
		}
		for _, consumer := range flow.Consumers {
			if account, ok := consumer.(deliveryAccount); ok {
				r.deliveryConsumer = account
				_ = delivery.BindFlow(flow)
				return
			}
		}
	}
}
