package plugin

import (
	"bytes"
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

// ErrIdentityMutated reports a pre-hook that altered a frozen identity field,
// downgraded the governance.audit marker, or rewrote CallPayload.Arguments
// after a VerdictHold on RequestPayload, CallPayload, or DeliveryPayload.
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
// {Allow < Hold < Deny}. Each hook receives a deep clone of the committed
// payload so in-place mutations never alias caller input or prior committed
// state. A Hold records the first pending hold verdict, freezes
// CallPayload.Arguments for subsequent hooks, and lets later hooks keep running
// so non-argument transforms complete and a later Deny, error, nil hook or
// unknown verdict kind still takes precedence. After every non-error hook
// return, frozen identity fields, the monotonic governance.audit marker, and
// post-Hold CallPayload.Arguments are verified; any mutation or downgrade fails
// closed immediately with ErrIdentityMutated regardless of verdict kind. A nil
// hook, a hook error, a Deny or a verdict kind outside the three declared kinds
// stops the chain immediately: no later hook runs. When the chain completes
// without a Deny or error, a recorded Hold is returned; otherwise Allow is
// returned.
func ComposePre[T any](hooks ...PreHook[T]) PreHook[T] {
	chain := slices.Clone(hooks)
	return func(ctx context.Context, in T) (T, Verdict, error) {
		current := clonePayload(in)
		var held Verdict
		hasHold := false
		for i, hook := range chain {
			if hook == nil {
				return current, Deny(fmt.Sprintf("pre-hook %d is nil", i), "fail-closed"), fmt.Errorf("%w: index %d", ErrHookNil, i)
			}
			next, verdict, err := hook(ctx, clonePayload(current))
			if err != nil {
				denied := Deny(err.Error(), "error")
				denied.Meta = verdict.Meta
				return current, denied, fmt.Errorf("plugin: pre-hook %d: %w", i, err)
			}
			if identityMutated(current, next, hasHold) {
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

func clonePayload[T any](in T) T {
	switch v := any(in).(type) {
	case RequestPayload:
		v.Messages = cloneMessages(v.Messages)
		v.DynamicSystem = slices.Clone(v.DynamicSystem)
		v.Tools = slices.Clone(v.Tools)
		v.ToolDeclarations = cloneToolDeclarations(v.ToolDeclarations)
		v.Sampling = cloneGenerationConfig(v.Sampling)
		v.Meta = maps.Clone(v.Meta)
		return any(v).(T)
	case CallPayload:
		v.Arguments = bytes.Clone(v.Arguments)
		v.Meta = maps.Clone(v.Meta)
		return any(v).(T)
	case DeliveryPayload:
		v.Meta = maps.Clone(v.Meta)
		return any(v).(T)
	default:
		return in
	}
}

func cloneMessages(in []trpcmodel.Message) []trpcmodel.Message {
	if in == nil {
		return nil
	}
	out := make([]trpcmodel.Message, len(in))
	for i, msg := range in {
		msg.ContentParts = cloneContentParts(msg.ContentParts)
		msg.ToolCalls = cloneToolCalls(msg.ToolCalls)
		out[i] = msg
	}
	return out
}

func cloneContentParts(in []trpcmodel.ContentPart) []trpcmodel.ContentPart {
	if in == nil {
		return nil
	}
	out := make([]trpcmodel.ContentPart, len(in))
	for i, part := range in {
		part.Text = clonePtr(part.Text)
		if part.Image != nil {
			img := *part.Image
			img.Data = bytes.Clone(img.Data)
			part.Image = &img
		}
		if part.Audio != nil {
			aud := *part.Audio
			aud.Data = bytes.Clone(aud.Data)
			part.Audio = &aud
		}
		if part.Video != nil {
			vid := *part.Video
			vid.Data = bytes.Clone(vid.Data)
			part.Video = &vid
		}
		if part.File != nil {
			file := *part.File
			file.Data = bytes.Clone(file.Data)
			part.File = &file
		}
		part.ContentRef = clonePtr(part.ContentRef)
		out[i] = part
	}
	return out
}

func cloneToolCalls(in []trpcmodel.ToolCall) []trpcmodel.ToolCall {
	if in == nil {
		return nil
	}
	out := make([]trpcmodel.ToolCall, len(in))
	for i, call := range in {
		call.Function.Arguments = bytes.Clone(call.Function.Arguments)
		call.Index = clonePtr(call.Index)
		call.ExtraFields = cloneAnyMap(call.ExtraFields, nil)
		out[i] = call
	}
	return out
}

func cloneToolDeclarations(in []*trpctool.Declaration) []*trpctool.Declaration {
	if in == nil {
		return nil
	}
	out := make([]*trpctool.Declaration, len(in))
	for i, decl := range in {
		if decl == nil {
			continue
		}
		cp := *decl
		cp.InputSchema = cloneSchema(decl.InputSchema, nil)
		cp.OutputSchema = cloneSchema(decl.OutputSchema, nil)
		out[i] = &cp
	}
	return out
}

func cloneSchema(in *trpctool.Schema, seen map[*trpctool.Schema]*trpctool.Schema) *trpctool.Schema {
	if in == nil {
		return nil
	}
	if seen == nil {
		seen = map[*trpctool.Schema]*trpctool.Schema{}
	}
	if cloned, ok := seen[in]; ok {
		return cloned
	}
	out := *in
	seen[in] = &out
	out.Required = slices.Clone(in.Required)
	out.Properties = cloneSchemaMap(in.Properties, seen)
	out.Items = cloneSchema(in.Items, seen)
	out.AdditionalProperties = cloneAnyValue(in.AdditionalProperties, seen)
	out.Default = cloneAnyValue(in.Default, seen)
	out.Enum = cloneAnySlice(in.Enum, seen)
	out.Defs = cloneSchemaMap(in.Defs, seen)
	return &out
}

func cloneSchemaMap(in map[string]*trpctool.Schema, seen map[*trpctool.Schema]*trpctool.Schema) map[string]*trpctool.Schema {
	if in == nil {
		return nil
	}
	out := make(map[string]*trpctool.Schema, len(in))
	for k, v := range in {
		out[k] = cloneSchema(v, seen)
	}
	return out
}

func cloneGenerationConfig(in trpcmodel.GenerationConfig) trpcmodel.GenerationConfig {
	in.MaxTokens = clonePtr(in.MaxTokens)
	in.Temperature = clonePtr(in.Temperature)
	in.TopP = clonePtr(in.TopP)
	in.Stop = slices.Clone(in.Stop)
	in.PresencePenalty = clonePtr(in.PresencePenalty)
	in.FrequencyPenalty = clonePtr(in.FrequencyPenalty)
	in.Logprobs = clonePtr(in.Logprobs)
	in.TopLogprobs = clonePtr(in.TopLogprobs)
	in.ReasoningEffort = clonePtr(in.ReasoningEffort)
	in.ThinkingEnabled = clonePtr(in.ThinkingEnabled)
	in.ThinkingTokens = clonePtr(in.ThinkingTokens)
	in.ThinkingLevel = clonePtr(in.ThinkingLevel)
	return in
}

func cloneAnyMap(in map[string]any, seen map[*trpctool.Schema]*trpctool.Schema) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneAnyValue(v, seen)
	}
	return out
}

func cloneAnySlice(in []any, seen map[*trpctool.Schema]*trpctool.Schema) []any {
	if in == nil {
		return nil
	}
	out := make([]any, len(in))
	for i := range in {
		out[i] = cloneAnyValue(in[i], seen)
	}
	return out
}

func cloneAnyValue(in any, seen map[*trpctool.Schema]*trpctool.Schema) any {
	switch v := in.(type) {
	case map[string]any:
		return cloneAnyMap(v, seen)
	case map[string]string:
		return maps.Clone(v)
	case []any:
		return cloneAnySlice(v, seen)
	case []string:
		return slices.Clone(v)
	case []byte:
		return bytes.Clone(v)
	case *trpctool.Schema:
		return cloneSchema(v, seen)
	case trpctool.Schema:
		return *cloneSchema(&v, seen)
	default:
		return in
	}
}

func clonePtr[E any](p *E) *E {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func auditDowngraded(before, after map[string]string) bool {
	return before[metaKeyGovernanceAudit] == "true" && after[metaKeyGovernanceAudit] != "true"
}

func identityMutated[T any](before, after T, holdActive bool) bool {
	switch prev := any(before).(type) {
	case RequestPayload:
		next, ok := any(after).(RequestPayload)
		return !ok || prev.Address != next.Address || prev.AgentID != next.AgentID || prev.DecisionID != next.DecisionID || prev.Model != next.Model || auditDowngraded(prev.Meta, next.Meta)
	case CallPayload:
		next, ok := any(after).(CallPayload)
		if !ok || prev.Address != next.Address || prev.AgentID != next.AgentID || prev.CallID != next.CallID || prev.ToolName != next.ToolName || prev.TriggerSource != next.TriggerSource || auditDowngraded(prev.Meta, next.Meta) {
			return true
		}
		return holdActive && !bytes.Equal(prev.Arguments, next.Arguments)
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
