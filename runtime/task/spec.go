// Package task is the runtime's single-ledger task model. It declares the
// task specification, status enum, call context frame, approval value types,
// committed fact codec, delivery event builder, and an in-memory
// StatefulConsumer keyed solely by each task's originating session address.
package task

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/SpellingDragon/tagent/api/event"
)

// Spec is the declaration a task is admitted under. It names the task identity,
// the native call the task answers, the dedup identity, the originating and
// target addresses, and the execution serialization label.
type Spec struct {
	// TaskID is the task identity carried with the declaration.
	TaskID event.TaskID
	// CallID is the native provider call identifier, kept byte-identical.
	CallID string
	// DedupKey resolves duplicate admissions to the first registered task.
	DedupKey DedupKey
	// InvocationID scopes the task to one responsibility range.
	InvocationID event.InvocationID
	// InstanceID is the runtime instance the task belongs to.
	InstanceID event.InstanceID
	// Description is the short summary carried into task notifications.
	Description string
	// Source is the originating session address that exclusively owns the task.
	Source event.Address
	// Target is the address the task's work or notifications target.
	Target event.Address
	// TriggerSource records the trigger-source stamp carried by the admission.
	TriggerSource string
	// Execution references the serialized-execution declaration the task runs under.
	Execution Serialization
	// Ancestors records the active delegation ancestor chain carried across tasks.
	Ancestors []string `json:",omitempty"`
}

// DedupKey is the identity a duplicate admission is resolved against. An empty
// key disables deduplication.
type DedupKey string

// Serialization names the serialized-execution declaration a task runs under.
type Serialization string

// Status is the state a task holds from admission to terminal settlement. The
// zero value is StatusUnknown so an unset status is never mistaken for accepted.
type Status int

const (
	// StatusUnknown indicates that the task's status is not determinable.
	StatusUnknown Status = iota
	// StatusAccepted indicates a task admitted on the chain and not yet settled.
	StatusAccepted
	// StatusRunning indicates a task whose execution is under way.
	StatusRunning
	// statusProgressRetired preserves the historical numeric ordinals of later
	// Status values without exposing a storable progress state.
	statusProgressRetired
	// StatusSettled indicates a task whose execution completed with a result.
	StatusSettled
	// StatusFailed indicates a task whose execution ended in failure.
	StatusFailed
	// StatusCancelled indicates a task cancelled by its caller.
	StatusCancelled
	// StatusAwaitingApproval indicates a task parked awaiting approval.
	StatusAwaitingApproval
	// StatusInterrupted indicates an in-flight task settled as interrupted after
	// process crash recovery.
	StatusInterrupted
)

// String returns the canonical lowercase name of the status.
func (s Status) String() string {
	switch s {
	case StatusAccepted:
		return "accepted"
	case StatusRunning:
		return "running"
	case StatusSettled:
		return "settled"
	case StatusFailed:
		return "failed"
	case StatusCancelled:
		return "cancelled"
	case StatusAwaitingApproval:
		return "awaiting_approval"
	case StatusInterrupted:
		return "interrupted"
	default:
		return "unknown"
	}
}

// IsTerminal reports whether the status is a final settlement state.
func (s Status) IsTerminal() bool {
	return s == StatusSettled || s == StatusFailed || s == StatusCancelled || s == StatusInterrupted
}

// isStorable reports whether the status is a valid non-retired task state.
func (s Status) isStorable() bool {
	return s == StatusAccepted || s == StatusRunning || s == StatusAwaitingApproval || s.IsTerminal()
}

// parseStatusName maps a canonical lowercase status name back to its Status.
func parseStatusName(name string) (Status, bool) {
	switch name {
	case "accepted":
		return StatusAccepted, true
	case "running":
		return StatusRunning, true
	case "settled":
		return StatusSettled, true
	case "failed":
		return StatusFailed, true
	case "cancelled":
		return StatusCancelled, true
	case "awaiting_approval":
		return StatusAwaitingApproval, true
	case "interrupted":
		return StatusInterrupted, true
	case "unknown":
		return StatusUnknown, true
	default:
		return StatusUnknown, false
	}
}

// AdmissionKind classifies one admission receipt.
type AdmissionKind int

const (
	// AdmissionFresh indicates a newly registered task admission.
	AdmissionFresh AdmissionKind = iota
	// AdmissionDedup indicates a repeated admission resolved to an existing task.
	AdmissionDedup
	// AdmissionRejected indicates a refused admission.
	AdmissionRejected
)

// AdmissionReceiptText is the model-visible content of an admission receipt.
// Internal task identifiers and state words are excluded.
const AdmissionReceiptText = "ok"

// AdmissionReceipt is the receipt returned when a call is admitted.
type AdmissionReceipt struct {
	// CallID is the native provider call identifier the receipt pairs with.
	CallID string
	// TaskID is the task the admitted call was registered as.
	TaskID event.TaskID
	// Accepted reports whether the call was admitted.
	Accepted bool
	// Kind classifies the receipt as fresh, dedup, or rejected.
	Kind AdmissionKind
}

// Text returns the minimal model-visible confirmation text.
func (AdmissionReceipt) Text() string {
	return AdmissionReceiptText
}

// String renders the receipt as its minimal model-visible confirmation text.
func (r AdmissionReceipt) String() string {
	return r.Text()
}

// MarshalJSON encodes the receipt as its minimal model-visible confirmation text.
func (r AdmissionReceipt) MarshalJSON() ([]byte, error) {
	return []byte(`"` + AdmissionReceiptText + `"`), nil
}

// CallFrame carries the per-call admission identity, owning address, and
// execution serialization label on a context.
type CallFrame struct {
	// Identity is the call identity duplicate admissions resolve against.
	Identity CallIdentity
	// Address is the address the call belongs to.
	Address event.Address
	// Execution names the serialized execution the call runs under.
	Execution Serialization
}

// callFrameKey is the private context key for CallFrame values.
type callFrameKey struct{}

// WithCallFrame returns a derived context carrying frame.
func WithCallFrame(ctx context.Context, frame CallFrame) context.Context {
	return context.WithValue(ctx, callFrameKey{}, frame)
}

// CallFrameFrom returns the CallFrame carried by ctx, if present.
func CallFrameFrom(ctx context.Context) (CallFrame, bool) {
	frame, ok := ctx.Value(callFrameKey{}).(CallFrame)
	return frame, ok
}

// delegationChainKey is the private context key for active delegation ancestor chains.
type delegationChainKey struct{}

// WithDelegationChain returns a derived context carrying an ordered copy of
// chain with blank entries removed.
func WithDelegationChain(ctx context.Context, chain ...string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cleaned := make([]string, 0, len(chain))
	for _, raw := range chain {
		if id := strings.TrimSpace(raw); id != "" {
			cleaned = append(cleaned, id)
		}
	}
	return context.WithValue(ctx, delegationChainKey{}, cleaned)
}

// DelegationChainFromContext returns a copy of the delegation ancestor chain
// carried by ctx, or nil when none is present.
func DelegationChainFromContext(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	raw, _ := ctx.Value(delegationChainKey{}).([]string)
	if len(raw) == 0 {
		return nil
	}
	return slices.Clone(raw)
}

// ErrCallFrameMissing reports a call context carrying no CallFrame.
var ErrCallFrameMissing = errors.New("task: the call context carries no call frame")

// Result is the recorded outcome of one tool or sub-agent call.
type Result struct {
	// CallID is the native provider call identifier the result pairs with.
	CallID string
	// Tool is the name of the tool the result belongs to.
	Tool string
	// TaskID is the task the result settles, if any.
	TaskID event.TaskID
	// Output is the output returned by the tool execution.
	Output any
	// Err is the error returned by the tool execution.
	Err error
	// Denied holds the refusal metadata when the call was denied before execution.
	Denied *Denied
}
