package agent

import (
	"errors"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
)

// TestHandoffEnvelopeContract holds the structured envelope of one delegated call:
// - a complete envelope validates and keeps every field it was built with
// - an envelope naming no intent or no non-empty constraint is refused by name
func TestHandoffEnvelopeContract(t *testing.T) {
	complete := HandoffEnvelope{
		Intent:           "review the change",
		Constraints:      []string{"every finding names a file", "the verdict is explicit"},
		Grants:           []string{"tool:exec_run", "skill:go-service-ops"},
		PendingDecisions: []string{"whether the change ships"},
		Refs:             []event.EventID{"ev-context-1", "ev-context-2"},
	}

	t.Run("a complete envelope validates", func(t *testing.T) {
		if err := complete.Validate(); err != nil {
			t.Fatalf("validate the complete envelope = %v, want it accepted", err)
		}
	})

	t.Run("an envelope naming no intent is refused", func(t *testing.T) {
		blank := complete
		blank.Intent = "   "
		if err := blank.Validate(); !errors.Is(err, ErrHandoffIntentMissing) {
			t.Fatalf("validate an envelope with no intent = %v, want %v", err, ErrHandoffIntentMissing)
		}
	})

	t.Run("an envelope naming no constraint is refused", func(t *testing.T) {
		blank := complete
		blank.Constraints = nil
		if err := blank.Validate(); !errors.Is(err, ErrHandoffConstraintsMissing) {
			t.Fatalf("validate an envelope with no constraint = %v, want %v", err, ErrHandoffConstraintsMissing)
		}
	})

	t.Run("an envelope whose constraints are all blank is refused", func(t *testing.T) {
		blank := complete
		blank.Constraints = []string{"", "   "}
		if err := blank.Validate(); !errors.Is(err, ErrHandoffConstraintsMissing) {
			t.Fatalf("validate an envelope with blank constraints = %v, want %v", err, ErrHandoffConstraintsMissing)
		}
	})
}
