// The in-memory parent map used by a canonical replay. The zero value is ready
// to use; durable recall reads parents from the event chain instead of a journal.
package replay

import (
	"sync"

	"github.com/SpellingDragon/tagent/api/event"
)

// MemoryRelations is the causal parent map between committed facts. Parents are
// set and read here, never on the fact payload, inside one
// (PartitionID, SessionID) chain. Its zero value is an empty usable map.
type MemoryRelations struct {
	mu      sync.Mutex
	parents map[event.EventID]event.EventID
}

// GetParent returns the parent of child, empty when there is none.
func (r *MemoryRelations) GetParent(child event.EventID) (event.EventID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.parents[child], nil
}
