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

// buildModuleRegistry registers the seven standard modules over one store and sender.
func buildModuleRegistry(store durable.FactStore, sender delivery.Sender) (*plugin.Registry, error) {
	registry := plugin.NewRegistry()
	for _, module := range []plugin.Module{
		delivery.NewModule(store, sender),
		compress.NewModule(),
		approval.NewModule(store),
		governance.NewModule(),
		meditation.NewModule(),
		telemetry.NewModule(),
		rl.NewModule(),
	} {
		if err := registry.Register(module); err != nil {
			return nil, err
		}
	}
	return registry, nil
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
