package task

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/SpellingDragon/tagent/api/event"
)

// Hold is the waiting state produced when approval parks a call before execution.
type Hold struct {
	// TaskID is the task registered beside the approval wait.
	TaskID event.TaskID
	// Reason is the readable reason the approval is waiting.
	Reason string
	// ApprovalID is the globally unique approval ticket identity for this hold.
	ApprovalID string
	// ExpectedDigest is the SHA-256 hex digest of the held call arguments.
	ExpectedDigest string
}

// Denied is the final refusal of a call before execution.
type Denied struct {
	// Tool is the name of the refused tool.
	Tool string
	// Reason is the readable reason the approval refused the call.
	Reason string
}

// PairedResult returns the tool result record paired with the refused native call.
func (d Denied) PairedResult(callID string) Result {
	paired := d
	return Result{CallID: callID, Tool: d.Tool, Denied: &paired}
}

// HoldReceipt is the waiting receipt returned for a call parked on approval.
type HoldReceipt struct {
	// CallID is the native provider call identifier the receipt pairs with.
	CallID string
	// Hold is the waiting state the call was parked in.
	Hold Hold
}

// RulingKind classifies one approval decision.
type RulingKind string

const (
	// RulingRun admits the call for execution.
	RulingRun RulingKind = "run"
	// RulingHold parks the call in an approval wait.
	RulingHold RulingKind = "hold"
	// RulingDeny refuses the call before execution.
	RulingDeny RulingKind = "deny"
)

// Ruling pairs an approval decision class with its readable reason.
type Ruling struct {
	// Kind is the class the decision falls in.
	Kind RulingKind
	// Reason is the readable reason reported beside the decision.
	Reason string
}

// Approver evaluates one tool call name and argument payload before execution.
type Approver func(ctx context.Context, tool string, jsonArgs []byte) (Ruling, error)

// ApprovalAnswer carries a host approval ruling bound to an approval identity
// and argument digest.
type ApprovalAnswer struct {
	// ApprovalID is the approval identity of the hold being resolved.
	ApprovalID string
	// ExpectedDigest is the argument digest bound to the held call.
	ExpectedDigest string
	// Granted reports whether the held call proceeds.
	Granted bool
	// Reason is the host's stated ground for the ruling.
	Reason string
}

// ErrDenied reports a call refused before execution by the approval channel.
var ErrDenied = errors.New("task: the call was refused before execution")

// ErrRulingUnknown reports an approval decision outside the declared RulingKind values.
var ErrRulingUnknown = errors.New("task: the approval decision names no known class")

// ErrApprovalIdentityMismatch reports an approval response naming another approval identity.
var ErrApprovalIdentityMismatch = errors.New("task: the approval response names another approval identity")

// ErrApprovalDigestMismatch reports an approval response naming another argument digest.
var ErrApprovalDigestMismatch = errors.New("task: the approval response names other arguments than the held ones")

// NewApprovalID issues a globally unique approval ticket identity prefixed with "approval-".
func NewApprovalID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic("task: crypto/rand failed to issue an approval identity: " + err.Error())
	}
	return "approval-" + hex.EncodeToString(raw[:])
}

// DigestArgs returns the lowercase hex SHA-256 digest of jsonArgs.
func DigestArgs(jsonArgs []byte) string {
	sum := sha256.Sum256(jsonArgs)
	return hex.EncodeToString(sum[:])
}
