package meditation

import (
	"fmt"
	"sort"
	"strings"

	"github.com/SpellingDragon/tagent/api/event"
)

// ReflectionScope is the resolved observation face of one reflecting agent:
// its own agent identity and the exact authorized agent namespaces it observes.
//
// A declared face stays within the namespaces authorized for reading plus the
// agent's own namespace, an undeclared face defaults to the agent itself, and
// any namespace outside that boundary is refused at assembly.
type ReflectionScope struct {
	// Own is the observing agent's own exact identity.
	Own event.AgentID
	// Names lists the exact observed agent namespaces in declared order, deduplicated.
	Names []event.AgentID
}

// ResolveObservationScope resolves the observation face of one agent from its
// declared namespaces, the namespaces it is authorized to read and its own
// identity.
//
// An undeclared face is the agent's own identity and never widens to read.
// A declared name outside {own} U read is refused with ErrObservationScopeOutOfBounds.
func ResolveObservationScope(own string, declared, read []string) (ReflectionScope, error) {
	if own == "" {
		return ReflectionScope{}, ErrReflectionAgentUnnamed
	}
	authorized := make(map[string]bool, len(read)+1)
	authorized[own] = true
	for _, name := range read {
		authorized[name] = true
	}
	names := make([]event.AgentID, 0, len(declared)+1)
	if len(declared) == 0 {
		names = append(names, event.AgentID(own))
	}
	seen := make(map[string]bool, len(declared))
	var refused []string
	for _, name := range declared {
		if name == "" || seen[name] {
			continue
		}
		if !authorized[name] {
			refused = append(refused, name)
			continue
		}
		seen[name] = true
		names = append(names, event.AgentID(name))
	}
	if len(refused) > 0 {
		sort.Strings(refused)
		return ReflectionScope{}, fmt.Errorf("%w: %s", ErrObservationScopeOutOfBounds, strings.Join(refused, ", "))
	}
	return ReflectionScope{Own: event.AgentID(own), Names: names}, nil
}
