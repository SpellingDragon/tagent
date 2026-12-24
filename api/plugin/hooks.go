package plugin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/event"
)

const metaKeyGovernanceAudit = "governance.audit"

// ErrIdentityMutated reports a pre-hook that altered a frozen identity field or
// downgraded the governance.audit marker on RequestPayload, CallPayload, or
// DeliveryPayload.
var ErrIdentityMutated = errors.New("plugin: pre-hook mutated frozen identity")

// PreHook transforms one input before its side effect and answers the ruling
// over whether the pass continues. A later hook receives the value an earlier
// hook answered.
type PreHook[T any] func(ctx context.Context, in T) (T, Verdict, error)

// PostHook observes one committed value after its side effect and answers the
// error its observation failed with.
type PostHook[T any] func(ctx context.Context, fact T) error

// RequestPayload is the request assembly a RequestHook transforms before the
// model request is built, carrying read-only snapshot fields for the decision,
// model, tool declarations and sampling configuration.
type RequestPayload struct {
	Address          event.Address
	AgentID          event.AgentID
	DecisionID       event.DecisionID
	Model            string
	Messages         []trpcmodel.Message
	DynamicSystem    []string
	Tools            []string
	ToolDeclarations []*trpctool.Declaration
	Sampling         trpcmodel.GenerationConfig
	Meta             map[string]string
}

// CallPayload is the tool call a CallHook transforms and rules over before the
// call runs.
type CallPayload struct {
	Address       event.Address
	AgentID       event.AgentID
	CallID        string
	ToolName      string
	Arguments     []byte
	TriggerSource string
	Meta          map[string]string
}

// DeliveryPayload is the outbound delivery a DeliveryHook transforms and rules
// over before it reaches a channel.
type DeliveryPayload struct {
	ObligationID  string
	Target        event.Address
	Content       string
	TriggerSource string
	Meta          map[string]string
}

// CommittedFact is the compact committed fact handed to observers and stateful
// consumers: identity, sequence, time, frozen type, checksum, length, summary,
// metadata and body. The durable record converts field for field.
type CommittedFact struct {
	ID            event.EventID
	Seq           int64
	Timestamp     time.Time
	Type          string
	PayloadSHA256 string
	BodyLen       int64
	Summary       string
	Meta          map[string]string
	Body          []byte
}

// FactObservation is the post-commit observation a FactObserver receives: the
// range the fact belongs to, the committed record, the agent and session
// identities and the decision provenance the commit carried. A zero Scope
// address names the framework range; a complete address names one session.
type FactObservation struct {
	Scope         event.Address
	Record        CommittedFact
	AgentID       event.AgentID
	SessionID     event.SessionID
	DecisionID    event.DecisionID
	PromptVersion string
	ToolOrder     int
}

// RequestHook transforms one request assembly before the model request is built.
type RequestHook = PreHook[RequestPayload]

// CallHook transforms and rules over one tool call before the call runs.
type CallHook = PreHook[CallPayload]

// DeliveryHook transforms and rules over one outbound delivery before it is
// sent.
type DeliveryHook = PreHook[DeliveryPayload]

// FactObserver observes one committed fact after its commit.
type FactObserver = PostHook[FactObservation]

// ModelObservation is the post-model observation a ModelObserver receives after
// a model decision call completes.
type ModelObservation struct {
	Address       event.Address
	AgentID       event.AgentID
	InvocationID  event.InvocationID
	EpisodeID     event.EpisodeID
	DecisionID    event.DecisionID
	AttemptID     event.AttemptID
	Model         string
	ModelVersion  string
	PromptVersion string
	Response      trpcmodel.Response
	Usage         trpcmodel.Usage
	Terminal      string
	Error         string
	Responses     int
	Latency       time.Duration
	Timestamp     time.Time
}

// ModelObserver observes one model decision call after it completes.
type ModelObserver = PostHook[ModelObservation]

// StatefulConsumer folds committed facts of one scope into recoverable state
// and answers the checkpoint payload of that scope. Apply, Snapshot, and
// Restore operate purely in memory on derived state and must not call back into
// the underlying fact store to write. Snapshot answers an explicit empty
// non-nil payload when the consumer owes nothing for the scope, and Restore
// replaces the whole state of that scope with the stored payload.
type StatefulConsumer interface {
	Name() string
	Apply(ctx context.Context, scope event.Address, record CommittedFact) error
	Snapshot(ctx context.Context, scope event.Address) ([]byte, error)
	Restore(ctx context.Context, scope event.Address, data []byte) error
}

// ComposePre chains pre-hooks in declared order under the total order
// {Allow < Hold < Deny}. Each hook receives the value the previous hook
// answered. A Hold records the first pending hold verdict and lets later hooks
// keep running so payload transforms complete and a later Deny, error, nil hook
// or unknown verdict kind still takes precedence. After every non-error hook
// return, frozen identity fields and the monotonic governance.audit marker on
// RequestPayload, CallPayload, and DeliveryPayload are verified; any mutation
// or downgrade fails closed immediately with ErrIdentityMutated regardless of
// verdict kind. A nil hook, a hook error, a Deny or a verdict kind outside the
// three declared kinds stops the chain immediately: no later hook runs. When
// the chain completes without a Deny or error, a recorded Hold is returned;
// otherwise Allow is returned.
func ComposePre[T any](hooks ...PreHook[T]) PreHook[T] {
	chain := slices.Clone(hooks)
	return func(ctx context.Context, in T) (T, Verdict, error) {
		current := in
		var held Verdict
		hasHold := false
		for i, hook := range chain {
			if hook == nil {
				return current, Deny(fmt.Sprintf("pre-hook %d is nil", i), "fail-closed"), fmt.Errorf("%w: index %d", ErrHookNil, i)
			}
			next, verdict, err := hook(ctx, clonePayloadMeta(current))
			if err != nil {
				denied := Deny(err.Error(), "error")
				denied.Meta = verdict.Meta
				return current, denied, fmt.Errorf("plugin: pre-hook %d: %w", i, err)
			}
			if identityMutated(current, next) {
				return current, Deny(fmt.Sprintf("pre-hook %d mutated frozen identity", i), "identity-mutated"), fmt.Errorf("plugin: pre-hook %d: %w", i, ErrIdentityMutated)
			}
			switch verdict.Kind {
			case VerdictAllow:
				current = next
			case VerdictHold:
				current = next
				if !hasHold {
					held = verdict
					hasHold = true
				}
			case VerdictDeny:
				return next, verdict, nil
			default:
				return current, Deny(fmt.Sprintf("pre-hook %d answered verdict kind %q", i, verdict.Kind), "fail-closed"), fmt.Errorf("%w: %q", ErrInvalidVerdict, verdict.Kind)
			}
		}
		if hasHold {
			return current, held, nil
		}
		return current, Allow(), nil
	}
}

func clonePayloadMeta[T any](in T) T {
	switch v := any(in).(type) {
	case RequestPayload:
		if v.Meta != nil {
			v.Meta = maps.Clone(v.Meta)
			return any(v).(T)
		}
	case CallPayload:
		if v.Meta != nil {
			v.Meta = maps.Clone(v.Meta)
			return any(v).(T)
		}
	case DeliveryPayload:
		if v.Meta != nil {
			v.Meta = maps.Clone(v.Meta)
			return any(v).(T)
		}
	}
	return in
}

func auditDowngraded(before, after map[string]string) bool {
	return before[metaKeyGovernanceAudit] == "true" && after[metaKeyGovernanceAudit] != "true"
}

func identityMutated[T any](before, after T) bool {
	switch prev := any(before).(type) {
	case RequestPayload:
		next, ok := any(after).(RequestPayload)
		return !ok || prev.Address != next.Address || prev.AgentID != next.AgentID || prev.DecisionID != next.DecisionID || prev.Model != next.Model || auditDowngraded(prev.Meta, next.Meta)
	case CallPayload:
		next, ok := any(after).(CallPayload)
		return !ok || prev.Address != next.Address || prev.AgentID != next.AgentID || prev.CallID != next.CallID || prev.ToolName != next.ToolName || prev.TriggerSource != next.TriggerSource || auditDowngraded(prev.Meta, next.Meta)
	case DeliveryPayload:
		next, ok := any(after).(DeliveryPayload)
		return !ok || prev.ObligationID != next.ObligationID || prev.Target != next.Target || prev.TriggerSource != next.TriggerSource || auditDowngraded(prev.Meta, next.Meta)
	default:
		return false
	}
}

// ComposePost chains post-hooks in declared order. Every hook runs even when an
// earlier hook failed, and all errors are joined so no failed observation is
// swallowed.
func ComposePost[T any](hooks ...PostHook[T]) PostHook[T] {
	chain := slices.Clone(hooks)
	return func(ctx context.Context, fact T) error {
		var errs []error
		for i, hook := range chain {
			if hook == nil {
				errs = append(errs, fmt.Errorf("%w: index %d", ErrHookNil, i))
				continue
			}
			if err := hook(ctx, fact); err != nil {
				errs = append(errs, fmt.Errorf("plugin: post-hook %d: %w", i, err))
			}
		}
		return errors.Join(errs...)
	}
}
