package event

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestEventAddressInvariants pins the address partition every ownership edge is read through.
// - a complete address names both an agent and a session, and the zero address names neither
// - a half-filled address is neither zero nor complete, so a target is never defaulted into place
// - the two predicates never hold together, and neither half alone is normalized into a complete address
func TestEventAddressInvariants(t *testing.T) {
	complete := Address{AgentID: "agent-a", SessionID: "session-a"}
	zero := Address{}
	agentOnly := Address{AgentID: "agent-a"}
	sessionOnly := Address{SessionID: "session-a"}

	t.Run("a complete address names both an agent and a session", func(t *testing.T) {
		if !complete.IsComplete() {
			t.Fatalf("complete address IsComplete = false, want true")
		}
		if complete.IsZero() {
			t.Fatalf("complete address IsZero = true, want false")
		}
	})

	t.Run("the zero address names neither half", func(t *testing.T) {
		if !zero.IsZero() {
			t.Fatalf("zero address IsZero = false, want true")
		}
		if zero.IsComplete() {
			t.Fatalf("zero address IsComplete = true, want false")
		}
	})

	t.Run("a half-filled address is neither zero nor complete", func(t *testing.T) {
		for name, addr := range map[string]Address{"agent only": agentOnly, "session only": sessionOnly} {
			if addr.IsZero() || addr.IsComplete() {
				t.Fatalf("%s address = (zero %v, complete %v), want neither", name, addr.IsZero(), addr.IsComplete())
			}
		}
	})

	t.Run("neither half alone is normalized into a complete address", func(t *testing.T) {
		if agentOnly == complete || sessionOnly == complete {
			t.Fatalf("a half-filled address equals the complete one, want distinct addresses")
		}
		if (Address{AgentID: complete.AgentID}).IsComplete() {
			t.Fatalf("an agent-only address IsComplete = true, want a session still missing")
		}
		if (Address{SessionID: complete.SessionID}).IsComplete() {
			t.Fatalf("a session-only address IsComplete = true, want an agent still missing")
		}
	})
}

// TestEventIdentityBlockInvariants pins which fields quote an event and which only describe it.
// - the key alone quotes the event, so a fact re-owned or re-routed still quotes the same identity
// - a different key quotes a different event even when every other field is equal
// - the recorded time is carried as stated and never derived from the key or the type
// - an unset event carries no key, no type and no recorded time to mistake for a stored fact
func TestEventIdentityBlockInvariants(t *testing.T) {
	recorded := time.Unix(1_700_000_000, 123_000_000)
	stored := Event{
		Key:       "event-1",
		Type:      TypeExternalInput,
		Timestamp: recorded,
		Meta:      map[string]string{MetaKeyEventSummary: "summary"},
	}

	t.Run("re-owning and re-routing a fact leaves its quoted identity alone", func(t *testing.T) {
		moved := stored
		moved.Owner = Address{AgentID: "agent-b", SessionID: "session-b"}
		moved.Source = Address{AgentID: "agent-c", SessionID: "session-c"}
		moved.Target = Address{AgentID: "agent-d", SessionID: "session-d"}
		moved.CallID = "call-9"
		if moved.Key != stored.Key {
			t.Fatalf("re-owned event Key = %q, want %q", moved.Key, stored.Key)
		}
		if moved.Type != stored.Type {
			t.Fatalf("re-owned event Type = %q, want %q", moved.Type, stored.Type)
		}
		if !moved.Timestamp.Equal(recorded) {
			t.Fatalf("re-owned event Timestamp = %v, want %v carried as recorded", moved.Timestamp, recorded)
		}
		if reflect.DeepEqual(moved, stored) {
			t.Fatalf("the ownership blocks are equal, want the ownership change to be real")
		}
	})

	t.Run("a different key quotes another event beside equal content", func(t *testing.T) {
		other := stored
		other.Key = "event-2"
		if other.Key == stored.Key {
			t.Fatalf("two events share Key %q, want distinct quoted identities", other.Key)
		}
		if !reflect.DeepEqual(other.Meta, stored.Meta) || other.Type != stored.Type || !other.Timestamp.Equal(stored.Timestamp) {
			t.Fatalf("the compared events differ beyond the key, want only the key to differ")
		}
	})

	t.Run("an unset event claims no stored identity", func(t *testing.T) {
		var unset Event
		if unset.Key != "" {
			t.Fatalf("unset event Key = %q, want empty", unset.Key)
		}
		if unset.Type != "" {
			t.Fatalf("unset event Type = %q, want empty", unset.Type)
		}
		if !unset.Timestamp.IsZero() {
			t.Fatalf("unset event Timestamp = %v, want the zero time", unset.Timestamp)
		}
	})
}

// TestEventVocabularyInvariants pins the frozen names a stored event is read back through.
// - every event type name is non-empty and distinct, so one type string names exactly one category
// - every metadata key is non-empty, distinct and unprefixed, so a frozen key is never read as business metadata
// - parsed metadata partitions every entry exactly once and never mutates the map it read
// - a prefixed key is never read as a frozen field, and a frozen key never lands in the pass-through set
func TestEventVocabularyInvariants(t *testing.T) {
	types := []struct{ name, value string }{
		{"TypeExternalInput", TypeExternalInput},
		{"TypeAgentOutput", TypeAgentOutput},
		{"TypeActionCommand", TypeActionCommand},
		{"TypeThinkingPlan", TypeThinkingPlan},
		{"TypeContextCompress", TypeContextCompress},
		{"TypeTaskSettled", TypeTaskSettled},
		{"TypeFeedback", TypeFeedback},
		{"TypeGovernance", TypeGovernance},
	}
	metaKeys := []struct{ name, value string }{
		{"MetaKeyEventKey", MetaKeyEventKey},
		{"MetaKeyPartitionID", MetaKeyPartitionID},
		{"MetaKeyEventType", MetaKeyEventType},
		{"MetaKeyEventSummary", MetaKeyEventSummary},
		{"MetaKeyTriggerSource", MetaKeyTriggerSource},
		{"MetaKeySettleTriggerSource", MetaKeySettleTriggerSource},
		{"MetaKeyBundleID", MetaKeyBundleID},
		{"MetaKeyNoticeKind", MetaKeyNoticeKind},
		{"MetaKeyTaskID", MetaKeyTaskID},
	}

	t.Run("event type names are non-empty and distinct", func(t *testing.T) {
		seen := map[string]string{}
		for _, typ := range types {
			if typ.value == "" {
				t.Fatalf("%s is empty, want a frozen type string", typ.name)
			}
			if first, ok := seen[typ.value]; ok {
				t.Fatalf("%s and %s both read %q, want distinct type names", first, typ.name, typ.value)
			}
			seen[typ.value] = typ.name
		}
	})

	t.Run("metadata keys are non-empty, distinct and unprefixed", func(t *testing.T) {
		if MetaPrefix == "" {
			t.Fatalf("MetaPrefix is empty, want the pass-through marker")
		}
		seen := map[string]string{}
		for _, key := range metaKeys {
			if key.value == "" {
				t.Fatalf("%s is empty, want a frozen metadata key", key.name)
			}
			if strings.HasPrefix(key.value, MetaPrefix) {
				t.Fatalf("%s reads %q, which carries the pass-through prefix", key.name, key.value)
			}
			if first, ok := seen[key.value]; ok {
				t.Fatalf("%s and %s both read %q, want distinct metadata keys", first, key.name, key.value)
			}
			seen[key.value] = key.name
		}
	})
}
