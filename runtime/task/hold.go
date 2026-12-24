package task

import (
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

// HoldReceipt is the waiting receipt returned for a call parked on approval.
type HoldReceipt struct {
	// CallID is the native provider call identifier the receipt pairs with.
	CallID string
	// Hold is the waiting state the call was parked in.
	Hold Hold
}
