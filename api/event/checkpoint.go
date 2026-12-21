package event

import "encoding/json"

// CheckpointSlice is the recoverable state payload of one registered consumer,
// carried as a pure value separate from the authoritative fact chain.
// RequiredFacts lists the committed fact identities that restoring Payload still
// reads back; the framework carries the list without interpreting Payload.
type CheckpointSlice struct {
	// Name is the consumer name the slice is keyed by.
	Name string `json:"name"`
	// Payload is the consumer's own recoverable state, as JSON.
	Payload json.RawMessage `json:"payload"`
	// RequiredFacts names the committed facts restoring this payload reads back,
	// one identity each, in identity order.
	RequiredFacts []EventID `json:"required_facts,omitempty"`
}
