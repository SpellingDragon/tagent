package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/event"
)

// PreHook transforms one input before its side effect and answers the ruling
// over whether the pass continues. A later hook receives the value an earlier
// hook answered.
type PreHook[T any] func(ctx context.Context, in T) (T, Verdict, error)

// PostHook observes one committed value after its side effect and answers the
// error its observation failed with.
type PostHook[T any] func(ctx context.Context, fact T) error

// RequestPayload is the request assembly a RequestHook transforms before the
// model request is built.
type RequestPayload struct {
	Address       event.Address
	AgentID       event.AgentID
	Messages      []trpcmodel.Message
	DynamicSystem []string
	Tools         []string
	Meta          map[string]string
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

const (
	// MetaHoldRequested marks a call whose approval ticket minting is delegated
	// to a downstream approval hook when set to "true".
	MetaHoldRequested = "tagent.approval.hold_requested"
	// MetaHoldReason carries the hold reason forwarded to the approval ticket.
	MetaHoldReason = "tagent.approval.hold_reason"
	// MetaHoldRule carries the matched rule identity forwarded to the approval ticket.
	MetaHoldRule = "tagent.approval.hold_rule"
	// MetaHoldRisk carries the risk grade forwarded to the approval ticket.
	MetaHoldRisk = "tagent.approval.hold_risk"
)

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

// StatefulConsumer folds committed facts of one scope into recoverable state
// and answers the checkpoint payload of that scope. Snapshot answers an
// explicit empty non-nil payload when the consumer owes nothing for the scope,
// and Restore replaces the whole state of that scope with the stored payload.
type StatefulConsumer interface {
	Name() string
	Apply(ctx context.Context, scope event.Address, record CommittedFact) error
	Snapshot(ctx context.Context, scope event.Address) ([]byte, error)
	Restore(ctx context.Context, scope event.Address, data []byte) error
}

// ComposePre chains pre-hooks in declared order. Each hook receives the value
// the previous hook answered. A nil hook, a hook error, a Deny, a Hold or a
// verdict kind outside the three declared kinds stops the chain immediately:
// no later hook runs. A hook error and an unknown verdict kind answer a
// blocking verdict beside a wrapped error; a Hold and a Deny answer their own
// verdict.
func ComposePre[T any](hooks ...PreHook[T]) PreHook[T] {
	chain := slices.Clone(hooks)
	return func(ctx context.Context, in T) (T, Verdict, error) {
		current := in
		for i, hook := range chain {
			if hook == nil {
				return current, Deny(fmt.Sprintf("pre-hook %d is nil", i), "fail-closed"), fmt.Errorf("%w: index %d", ErrHookNil, i)
			}
			next, verdict, err := hook(ctx, current)
			if err != nil {
				denied := Deny(err.Error(), "error")
				denied.Meta = verdict.Meta
				return current, denied, fmt.Errorf("plugin: pre-hook %d: %w", i, err)
			}
			switch verdict.Kind {
			case VerdictAllow:
				current = next
			case VerdictHold, VerdictDeny:
				return next, verdict, nil
			default:
				return current, Deny(fmt.Sprintf("pre-hook %d answered verdict kind %q", i, verdict.Kind), "fail-closed"), fmt.Errorf("%w: %q", ErrInvalidVerdict, verdict.Kind)
			}
		}
		return current, Allow(), nil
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
