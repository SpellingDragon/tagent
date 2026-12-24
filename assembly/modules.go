package assembly

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/features/telemetry"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/compress"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

// deliveryAccount is the narrow behavior face the composition root drives outbound delivery obligations through.
type deliveryAccount interface {
	Deliver(ctx context.Context, obligation string, d plugin.DeliveryPayload) (int, string)
	RunDueRetries(ctx context.Context, now time.Time) (int, error)
	Obligations() []delivery.Obligation
	HeldDeliveries() []delivery.HeldDelivery
	Approve(ctx context.Context, obligation string) error
	Refuse(ctx context.Context, obligation string) error
}

// deliveryFlowBinder sets the composed delivery hook pipeline on a delivery consumer.
type deliveryFlowBinder interface {
	SetFlow(flow *plugin.Flow)
}

// moduleDelivery and moduleApproval name the two host-shared singleton modules.
const (
	moduleDelivery = "delivery"
	moduleApproval = "approval"
)

// ErrModuleParams reports module parameters this host cannot decode.
var ErrModuleParams = errors.New("tagent: invalid module parameters")

// buildModuleRegistry registers the seven standard modules over one store and run context.
func buildModuleRegistry(store durable.FactStore, sender delivery.Sender, r *Run, approvalCommitter func(context.Context, durable.FactRecord) (durable.CommittedFact, error)) (*plugin.Registry, error) {
	registry := plugin.NewRegistry()
	var deliveryModule plugin.Module
	if sender != nil {
		deliveryModule = sharedDeliveryModule(store, sender)
	} else {
		deliveryModule = plugin.ModuleFunc{
			ModuleName: moduleDelivery,
			BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
				return plugin.Bundle{}, delivery.ErrNoSender
			},
		}
	}
	var approvals *approval.ApprovalManager
	if r != nil {
		approvals = r.approvals
	}
	modules := []plugin.Module{
		deliveryModule,
		compress.NewModule(),
		approvalModule(store, approvals, approvalCommitter),
		governance.NewModule(),
		meditation.NewModule(),
		telemetry.NewModule(),
		rl.NewModule(),
	}
	for _, module := range modules {
		if err := registry.Register(module); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

// routedDeliveryCommitter dispatches shared delivery settlement commits through each mounted agent's own committer.
type routedDeliveryCommitter struct {
	mu      sync.Mutex
	byAgent map[event.AgentID]plugin.ScopedFactCommitter
}

var _ plugin.ScopedFactCommitter = (*routedDeliveryCommitter)(nil)

func (c *routedDeliveryCommitter) bind(agentID event.AgentID, committer plugin.ScopedFactCommitter) {
	if agentID == "" || committer == nil {
		return
	}
	c.mu.Lock()
	c.byAgent[agentID] = committer
	c.mu.Unlock()
}

func (c *routedDeliveryCommitter) CommitFact(ctx context.Context, fact plugin.PendingFact) (plugin.CommittedFact, error) {
	c.mu.Lock()
	var target plugin.ScopedFactCommitter
	switch {
	case fact.Target.IsComplete():
		target = c.byAgent[fact.Target.AgentID]
	case fact.Target.IsZero():
		for _, candidate := range c.byAgent {
			if candidate != nil {
				target = candidate
				break
			}
		}
	default:
		c.mu.Unlock()
		return plugin.CommittedFact{}, durable.ErrScopeIncomplete
	}
	c.mu.Unlock()
	if target == nil {
		if fact.Target.IsZero() {
			return plugin.CommittedFact{}, ErrHostStorageMissing
		}
		return plugin.CommittedFact{}, fmt.Errorf("%w: agent %q", plugin.ErrScopeUnauthorized, fact.Target.AgentID)
	}
	return target.CommitFact(ctx, fact)
}

// sharedDeliveryModule builds one delivery consumer shared across all agents mounting delivery.
func sharedDeliveryModule(store durable.FactStore, sender delivery.Sender) plugin.ModuleFunc {
	base := delivery.NewModule(store, sender)
	router := &routedDeliveryCommitter{byAgent: map[event.AgentID]plugin.ScopedFactCommitter{}}
	var (
		mu          sync.Mutex
		built       bool
		first       plugin.Bundle
		firstParams map[string]any
	)
	return plugin.ModuleFunc{
		ModuleName: moduleDelivery,
		BuildFunc: func(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
			mu.Lock()
			defer mu.Unlock()
			if built {
				if _, err := base.Build(ctx, env, params); err != nil {
					return plugin.Bundle{}, err
				}
				if !sameParams(firstParams, params) {
					return plugin.Bundle{}, fmt.Errorf("%w: conflicting delivery parameters", ErrModuleParams)
				}
				router.bind(env.AgentID, env.Committer)
				return plugin.Bundle{
					Name:        first.Name,
					Consumers:   first.Consumers,
					Diagnostics: first.Diagnostics,
				}, nil
			}
			routedEnv := env
			if env.Committer != nil {
				router.bind(env.AgentID, env.Committer)
				routedEnv.Committer = router
			}
			bundle, err := base.Build(ctx, routedEnv, params)
			if err != nil {
				return plugin.Bundle{}, err
			}
			first = bundle
			firstParams = cloneParamMap(params)
			built = true
			return bundle, nil
		},
	}
}

// sameParams compares two parameter maps, treating nil and empty maps as identical.
func sameParams(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

// cloneParamMap shallow-copies a module parameter map.
func cloneParamMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// approvalModule adapts the shared approval manager onto the standard module contract.
func approvalModule(store durable.FactStore, provided *approval.ApprovalManager, committer func(context.Context, durable.FactRecord) (durable.CommittedFact, error)) plugin.ModuleFunc {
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
				opts := []approval.ApprovalOption{approval.WithApprovalStore(store)}
				if committer != nil {
					opts = append(opts, approval.WithApprovalFactCommitter(committer))
				}
				manager = approval.NewApprovalManager(ttl, opts...)
			}
			if manager.Name() != moduleApproval {
				return plugin.Bundle{}, fmt.Errorf("%w: approval manager carries another name", plugin.ErrInvalidBundle)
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

// sharedApprovalManager creates or binds the shared ApprovalManager when any merged agent mounts approval.
func sharedApprovalManager(store durable.FactStore, provided *approval.ApprovalManager, mergedByAgent map[event.AgentID][]config.PluginMount, ids []event.AgentID, committer func(context.Context, durable.FactRecord) (durable.CommittedFact, error)) (*approval.ApprovalManager, error) {
	if provided != nil {
		if committer != nil {
			provided.BindFactCommitter(committer)
		}
		return provided, nil
	}
	enabled := false
	var chosenTTL time.Duration
	ttlSet := false
	for _, id := range ids {
		for _, mount := range mergedByAgent[id] {
			if mount.Disabled || mount.Name != moduleApproval {
				continue
			}
			ttl, err := approvalTTL(mount.With)
			if err != nil {
				return nil, err
			}
			if ttlSet && ttl != chosenTTL {
				return nil, fmt.Errorf("%w: conflicting approval ttl (%s vs %s)", ErrModuleParams, chosenTTL, ttl)
			}
			chosenTTL = ttl
			ttlSet = true
			enabled = true
		}
	}
	if !enabled {
		return nil, nil
	}
	opts := []approval.ApprovalOption{approval.WithApprovalStore(store)}
	if committer != nil {
		opts = append(opts, approval.WithApprovalFactCommitter(committer))
	}
	return approval.NewApprovalManager(chosenTTL, opts...), nil
}

// isDeliveryConsumer reports whether consumer implements the host delivery account surface.
func isDeliveryConsumer(consumer plugin.StatefulConsumer) bool {
	_, ok := consumer.(deliveryAccount)
	return ok
}

// mountSpecs maps config plugin mounts onto registry mount specs.
func mountSpecs(mounts []config.PluginMount) []plugin.MountSpec {
	out := make([]plugin.MountSpec, 0, len(mounts))
	for _, mount := range mounts {
		out = append(out, plugin.MountSpec{Name: mount.Name, Disabled: mount.Disabled, With: mount.With})
	}
	return out
}

// scopedConsumer keys one per-agent consumer under a scoped name and isolates session facts by AgentID.
type scopedConsumer struct {
	name    string
	agentID event.AgentID
	inner   plugin.StatefulConsumer
}

var _ plugin.StatefulConsumer = (*scopedConsumer)(nil)

// Name reports the per-agent consumer name.
func (c *scopedConsumer) Name() string { return c.name }

// Apply forwards one committed fact when it belongs to this consumer's agent or the framework scope.
func (c *scopedConsumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if scope.IsComplete() && scope.AgentID != c.agentID {
		return nil
	}
	return c.inner.Apply(ctx, scope, record)
}

// Snapshot forwards the scope snapshot for this consumer's agent and returns an empty object for other agents.
func (c *scopedConsumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if scope.IsComplete() && scope.AgentID != c.agentID {
		return []byte("{}"), nil
	}
	return c.inner.Snapshot(ctx, scope)
}

// Restore forwards the scope restore when it belongs to this consumer's agent or the framework scope.
func (c *scopedConsumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if scope.IsComplete() && scope.AgentID != c.agentID {
		return nil
	}
	return c.inner.Restore(ctx, scope, data)
}

// errApprovalDisabled reports a hold or batch request for an agent without approval enabled.
var errApprovalDisabled = errors.New("tagent: approval is disabled for this agent")

// scopedApprovalBook restricts an approval manager to the agents enabled for approval.
type scopedApprovalBook struct {
	inner   *approval.ApprovalManager
	allowed map[event.AgentID]bool
}

var _ agent.ApprovalBook = (*scopedApprovalBook)(nil)

func (b *scopedApprovalBook) permits(addr event.Address) bool {
	return b != nil && b.inner != nil && b.allowed[addr.AgentID]
}

func (b *scopedApprovalBook) ResolveHold(ctx context.Context, addr event.Address, tool string, args []byte, risk, rule, reason, ref string) (*approval.ApprovalRequest, error) {
	if !b.permits(addr) {
		return nil, fmt.Errorf("%w: agent %q", errApprovalDisabled, addr.AgentID)
	}
	return b.inner.ResolveHold(ctx, addr, tool, args, risk, rule, reason, ref)
}

func (b *scopedApprovalBook) RequestIn(ctx context.Context, addr event.Address, id, tool string, args []byte, risk, rule, reason string) (*approval.ApprovalRequest, error) {
	if !b.permits(addr) {
		return nil, fmt.Errorf("%w: agent %q", errApprovalDisabled, addr.AgentID)
	}
	return b.inner.RequestIn(ctx, addr, id, tool, args, risk, rule, reason)
}

func (b *scopedApprovalBook) LookupIn(addr event.Address, tool, argsDigest string) *approval.ApprovalRequest {
	if !b.permits(addr) {
		return nil
	}
	return b.inner.LookupIn(addr, tool, argsDigest)
}

func (b *scopedApprovalBook) LookupByID(id string) *approval.ApprovalRequest {
	if b == nil || b.inner == nil {
		return nil
	}
	if req := b.inner.LookupByID(id); req != nil && b.permits(req.Address) {
		return req
	}
	return nil
}

func (b *scopedApprovalBook) ConsumeApproved(ctx context.Context, addr event.Address, id string) (*approval.ApprovalRequest, error) {
	if !b.permits(addr) {
		return nil, fmt.Errorf("%w: agent %q", errApprovalDisabled, addr.AgentID)
	}
	return b.inner.ConsumeApproved(ctx, addr, id)
}

// bindDeliveryFlow locates the shared delivery consumer and binds a dispatcher preserving per-agent delivery hooks.
func (r *Run) bindDeliveryFlow() {
	if r == nil {
		return
	}
	for _, flow := range r.flows {
		if flow == nil {
			continue
		}
		for _, consumer := range flow.Consumers {
			account, ok := consumer.(deliveryAccount)
			if !ok {
				continue
			}
			r.deliveryConsumer = account
			if binder, ok := consumer.(deliveryFlowBinder); ok {
				binder.SetFlow(&plugin.Flow{
					Delivery: func(ctx context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
						if targetFlow := r.combinedFlows[in.Target.AgentID]; targetFlow != nil && targetFlow.Delivery != nil {
							return targetFlow.Delivery(ctx, in)
						}
						if r.decl != nil {
							if entryFlow := r.combinedFlows[event.AgentID(r.decl.Entry)]; entryFlow != nil && entryFlow.Delivery != nil && in.Target.AgentID == "" {
								return entryFlow.Delivery(ctx, in)
							}
						}
						return in, plugin.Allow(), nil
					},
				})
			}
			return
		}
	}
}
