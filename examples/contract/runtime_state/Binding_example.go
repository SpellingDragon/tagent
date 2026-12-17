// Package stateexample holds the canonical examples of the static binding table and task account.
package stateexample

import (
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// ExampleBindings builds one immutable static binding table over one declared agent.
func ExampleBindings(native model.Model) (*state.Bindings, error) {
	return state.NewBindings(map[event.AgentID]state.AgentBinding{
		event.AgentID("user"): {Model: native},
	})
}
