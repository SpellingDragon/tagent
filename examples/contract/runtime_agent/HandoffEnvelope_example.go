package agentexample

import (
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// ExampleHandoffEnvelope renders one cross-agent handoff in structured form:
// the envelope names the intent, acceptance constraints, grants, pending
// decisions and fact refs, validates itself, renders ExternalContext for local
// handoffs, and round-trips through DataPart and FromDataPart for remote calls.
func ExampleHandoffEnvelope() {
	envelope := agent.HandoffEnvelope{
		Intent:           "review the change",
		Constraints:      []string{"every finding names a file"},
		Grants:           []string{"tool:exec_run"},
		PendingDecisions: []string{"whether the change ships"},
		Refs:             []event.EventID{"ev-context-1"},
	}
	if err := envelope.Validate(); err != nil {
		return
	}
	_ = envelope.ExternalContext()

	restored, err := agent.FromDataPart(envelope.DataPart())
	if err != nil {
		return
	}
	if err := restored.Validate(); err != nil {
		return
	}
}
