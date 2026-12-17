package event_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

// TestFactCategoryContract pins the fact category contract every event family answers.
// - each family satisfies event.Fact and answers both questions with a stated value
// - one fact answers the same key every time it is asked
// - facts that differ in identity never share a key
func TestFactCategoryContract(t *testing.T) {
	facts := []event.Fact{
		event.Event{Key: "evt-1", Type: event.TypeAgentOutput},
		event.FileFactFor("agent-1", "prompts/system.md", "prompt", "v1", "file \"prompts/system.md\" kind=prompt version=v1\nhello"),
		event.CompressRequestFor("memory.curation", "seq-1", "the card sequence exceeds the curation bound"),
		event.CompressProductFor("cmp-1", "assembly.age-fold", "-hist-1", []event.EventID{"evt-a"}, "history summary"),
		event.FinalRoundRequestFor("session-a#7", "budget", 3, time.Minute),
		event.Checkpoint{Key: event.CheckpointKey(1, 2), ID: "ckp-1"},
	}

	seen := map[string]string{}
	for _, fact := range facts {
		key, kind := fact.FactKey(), fact.FactType()
		if key == "" || kind == "" {
			t.Fatalf("%T answers key %q and type %q, want both stated", fact, key, kind)
		}
		if again := fact.FactKey(); again != key {
			t.Fatalf("%T answers key %q then %q, want one stable identity", fact, key, again)
		}
		if holder, taken := seen[key]; taken {
			t.Fatalf("%T and %s both answer key %q, want distinct identities", fact, holder, key)
		}
		seen[key] = fmt.Sprintf("%T", fact)
	}
}

// TestFactCategorySeals pins the identity seal of every event family.
// - a fact restated on a non-identity field answers the same key and type
// - a fact re-identified answers a different key
// - every family answers the type word the vocabulary registers
func TestFactCategorySeals(t *testing.T) {
	stamp := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	judged := event.CompressRequestFor("memory.curation", "seq-1", "the card sequence exceeds the curation bound")
	restamped := judged
	restamped.At = stamp
	fileBase := event.FileFactFor("agent-1", "prompts/system.md", "prompt", "v1", "file \"prompts/system.md\" kind=prompt version=v1\nhello")
	fileRestated := fileBase
	fileRestated.Description = "another description under the same identity"
	product := event.CompressProductFor("cmp-1", "assembly.age-fold", "-hist-1", []event.EventID{"evt-a"}, "history summary")
	productRestated := product
	productRestated.Text = "another product text under the same identity"
	finalRound := event.FinalRoundRequestFor("session-a#7", "budget", 3, time.Minute)
	finalRoundRestated := finalRound
	finalRoundRestated.Rounds = 9
	cases := []struct {
		family       string
		fact         event.Fact
		restated     event.Fact
		reidentified event.Fact
		kind         string
	}{
		{
			family:       "event",
			fact:         event.Event{Key: "evt-1", Type: event.TypeAgentOutput, Timestamp: stamp},
			restated:     event.Event{Key: "evt-1", Type: event.TypeAgentOutput, Timestamp: stamp.Add(time.Hour)},
			reidentified: event.Event{Key: "evt-2", Type: event.TypeAgentOutput, Timestamp: stamp},
			kind:         event.TypeAgentOutput,
		},
		{
			family:       "file fact",
			fact:         fileBase,
			restated:     fileRestated,
			reidentified: event.FileFactFor("agent-1", "prompts/other.md", "prompt", "v1", "file \"prompts/other.md\" kind=prompt version=v1\nhello"),
			kind:         event.TypeFileFact,
		},
		{
			family:       "compress request",
			fact:         judged,
			restated:     restamped,
			reidentified: event.CompressRequestFor("memory.curation", "seq-2", "the card sequence exceeds the curation bound"),
			kind:         "compress.request",
		},
		{
			family:       "compress product",
			fact:         product,
			restated:     productRestated,
			reidentified: event.CompressProductFor("cmp-1", "assembly.age-fold", "-hist-2", []event.EventID{"evt-a"}, "history summary"),
			kind:         "compress.product",
		},
		{
			family:       "final round request",
			fact:         finalRound,
			restated:     finalRoundRestated,
			reidentified: event.FinalRoundRequestFor("session-a#8", "budget", 3, time.Minute),
			kind:         "final_round.request",
		},
	}

	for _, c := range cases {
		key := c.fact.FactKey()
		if got := c.fact.FactType(); got != c.kind {
			t.Fatalf("%s answers type %q, want the registered word %q", c.family, got, c.kind)
		}
		if key == "" {
			t.Fatalf("%s answers no identity", c.family)
		}
		if c.restated.FactKey() != key || c.restated.FactType() != c.kind {
			t.Fatalf("%s restated on a non-identity field answers key %q and type %q, want %q and %q",
				c.family, c.restated.FactKey(), c.restated.FactType(), key, c.kind)
		}
		if c.reidentified.FactKey() == key {
			t.Fatalf("%s re-identified still answers key %q", c.family, key)
		}
	}
}
