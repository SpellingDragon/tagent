package ledger

import "github.com/SpellingDragon/tagent/api/event"

// OriginalRef names one stored original with the reference metadata that scopes
// it: the identity the bytes are held under, the owner that registered it and
// the format it was registered in. It is a plain comparable value type: the
// single-layer FactStore carries the bytes and their SHA-256 digest, and no
// retention window or store handle lives on the reference.
type OriginalRef struct {
	// Key is the EventID that owns this original.
	Key event.EventID
	// Owner is the address the reference belongs to.
	Owner event.Address
	// Format is the original format the reference was registered in.
	Format string
}
