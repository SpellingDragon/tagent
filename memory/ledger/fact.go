package ledger

import "github.com/SpellingDragon/tagent/api/event"

// FactKey returns the EventID owning the original reference.
func (r OriginalRef) FactKey() string { return string(r.Key) }

// FactType returns the frozen type a reference ticket is read as.
func (r OriginalRef) FactType() string { return "memory.original" }

// The reference ticket family satisfies the fact category contract.
var _ event.Fact = OriginalRef{}
