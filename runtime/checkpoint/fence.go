package checkpoint

import (
	"sync"

	"github.com/SpellingDragon/tagent/api/durable"
)

// scopeFence holds one mutual-exclusion lock per scope so commit folding and
// checkpoint snapshots of the same scope never interleave.
type scopeFence struct {
	mu    sync.Mutex
	locks map[durable.Scope]*sync.Mutex
}

// newScopeFence returns an empty per-scope fence.
func newScopeFence() *scopeFence {
	return &scopeFence{locks: map[durable.Scope]*sync.Mutex{}}
}

// lock acquires the scope mutex and returns its unlock function.
func (f *scopeFence) lock(scope durable.Scope) func() {
	f.mu.Lock()
	mu, held := f.locks[scope]
	if !held {
		mu = &sync.Mutex{}
		f.locks[scope] = mu
	}
	f.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}
