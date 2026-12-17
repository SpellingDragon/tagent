package host

import (
	"context"
	"flag"
	"fmt"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
)

var (
	soakRounds     = flag.Int("rounds", 1, "number of soak rounds")
	soakEvents     = flag.Int("events-per-round", 1, "number of invocations per round")
	soakAssertHold = flag.Bool("assert-hold", false, "reserved soak assertion flag")
)

// TestSoakContinuity drives repeated static host turns and confirms every delivery and close drains cleanly.
func TestSoakContinuity(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	_ = soakAssertHold
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	provider := newScriptedProvider(t)
	root := t.TempDir()
	cfgPath := hostBootDocument(t, root, provider.endpoint(), "")
	sender := &hostRecordingSender{}
	host, err := assembly.Boot(cfgPath, assembly.WithSender(sender))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	addr := event.Address{AgentID: "user", SessionID: "soak-session"}
	expected := 0
	for round := 0; round < *soakRounds; round++ {
		for at := 0; at < *soakEvents; at++ {
			inv := event.InvocationID(fmt.Sprintf("soak-%d-%d", round, at))
			turn, err := host.Invoke(ctx, assembly.InvokeRequest{
				InvocationID: inv,
				Address:      addr,
				Input:        []model.Message{{Role: model.RoleUser, Content: fmt.Sprintf("soak round %d event %d", round, at)}},
			})
			if err != nil {
				t.Fatalf("Invoke %s failed: %v", inv, err)
			}
			if turn.Terminal != model.KindCompleted {
				t.Fatalf("Invoke %s terminal = %v, want completed", inv, turn.Terminal)
			}
			expected++
		}
	}
	if got := len(sender.delivered()); got != expected {
		t.Fatalf("delivered messages = %d, want %d", got, expected)
	}
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}
