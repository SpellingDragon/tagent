package agent

import (
	"errors"
	"strings"

	"github.com/SpellingDragon/tagent/api/event"
)

// HandoffEnvelope is one cross-agent handoff in structured form: the task the
// delegated turn serves, the acceptance constraints its result is held to, the
// capabilities the handoff grants it, the decisions it may not take on its own and
// the stored facts it starts from. It travels beside the natural-language request
// of the call and never replaces it: the JSON field names below are the wire
// names it travels under.
//
// The four segments of the handoff contract map onto this record:
// - the task is Intent;
// - the context summary is Refs beside the natural-language request;
// - the deliverable stays the natural-language request's own outcome;
// - the acceptance criteria are Constraints.
type HandoffEnvelope struct {
	// Intent is the task the delegated turn exists to serve.
	Intent string `json:"intent"`
	// Constraints lists the acceptance criteria the handed-back result must satisfy.
	Constraints []string `json:"constraints,omitempty"`
	// Grants lists the capabilities the handoff grants the delegated turn, each
	// named with the kind it belongs to (tool, skill or mcp).
	Grants []string `json:"grants,omitempty"`
	// PendingDecisions lists the decisions the delegated turn may not take on its own.
	PendingDecisions []string `json:"pending_decisions,omitempty"`
	// Refs names the stored facts the handed-off context starts from.
	Refs []event.EventID `json:"refs,omitempty"`
}

// ErrHandoffIntentMissing reports an envelope that names no intent, so no delegated
// turn could tell which task it serves.
var ErrHandoffIntentMissing = errors.New("agent: the handoff envelope names no intent")

// ErrHandoffConstraintsMissing reports an envelope that carries no non-empty
// acceptance constraint, so no handed-back result could be accepted or refused
// against it.
var ErrHandoffConstraintsMissing = errors.New("agent: the handoff envelope names no acceptance constraint")

// Validate reports whether the envelope names what a delegated turn could serve and
// be accepted against: a non-empty intent and at least one non-empty constraint.
func (h HandoffEnvelope) Validate() error {
	if strings.TrimSpace(h.Intent) == "" {
		return ErrHandoffIntentMissing
	}
	for _, constraint := range h.Constraints {
		if strings.TrimSpace(constraint) != "" {
			return nil
		}
	}
	return ErrHandoffConstraintsMissing
}
