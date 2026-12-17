package state

import "github.com/SpellingDragon/tagent/api/event"

// SessionMaterial is the state one holder states about one agent session
// chain: the slice payload it delegates to the framework beside the committed
// facts a restore of that payload still reads back.
type SessionMaterial struct {
	// Payload is the holder's recoverable state about the chain, as JSON.
	Payload []byte
	// RequiredFacts names the committed facts a restore of Payload reads back.
	RequiredFacts []event.EventID
}
