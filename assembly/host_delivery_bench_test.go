// 契约: docs/wiki/reliability/durable-delivery.md#lineage-visibility
package assembly

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// benchOwedRun assembles one run over the localfile tier rooted at root, the
// benchmark counterpart of snapshotTestRun that answers a *testing.B.
func benchOwedRun(b *testing.B, ctx context.Context, root string) *Run {
	b.Helper()
	provider := &snapshotTestModel{answer: func(*model.Request) *model.Response {
		return &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "settled"}}}, Done: true}
	}}
	decl := &config.Declaration{Entry: "agent-a", Agents: []config.AgentSpec{{ID: "agent-a", Model: "model-a"}}}
	natives := map[event.AgentID]NativeAgent{"agent-a": {Model: provider}}
	run, err := assemble(ctx, decl, natives, true, WithGovernance(snapshotTestGovernance{}), WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root}))
	if err != nil {
		b.Fatalf("assemble the benchmark run: %v", err)
	}
	return run
}

// seedOwedColdChain writes one held obligation per identity beside filler that
// pushes every settlement fact out of the hot window, so the recovery read
// discovers them from the durable chain. The window is the ordinary one: no
// residency is kept for an owed fact, the chain answers it by its identity.
func seedOwedColdChain(b *testing.B, ctx context.Context, root string, obligations int) {
	b.Helper()
	run := benchOwedRun(b, ctx, root)
	addr := deliveryTestAddress("session-owed-cold-bench")
	host := deliveryTestHost(ctx, run, newDeliveryTestSender(nil))
	for index := 0; index < obligations; index++ {
		identity := fmt.Sprintf("delivery-owed-bench-%d", index)
		delivery := plugin.Delivery{Content: fmt.Sprintf("owed body %d", index), Lineage: "user", Target: addr}
		if err := host.writeDeliveryState(ctx, identity, delivery, heldStateOf(deliveryReasonApproval), time.Now()); err != nil {
			b.Fatalf("seed owed obligation %d: %v", index, err)
		}
	}
	for index := 0; index < noWindowResidentFacts+64; index++ {
		if _, err := run.commitFactChecked(ctx, event.Event{
			Type: event.TypeFeedback, Timestamp: time.Now(), Owner: addr, Source: addr, Target: addr,
			Meta: map[string]string{event.MetaKeyEventSummary: fmt.Sprintf("cold filler %d", index)},
		}); err != nil {
			b.Fatalf("seed filler %d: %v", index, err)
		}
	}
	deliveryTestStopRetries(host)
	if _, err := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(20 * time.Second)}); err != nil {
		b.Fatalf("close the seeding run: %v", err)
	}
}

// BenchmarkDeliveryOwedColdRead measures the cold recovery read of owed
// obligations outside the hot window, after a warm-up pass. The read costs the
// chain: the account is rebuilt from the settlement facts the window released,
// and no residency is kept for them.
func BenchmarkDeliveryOwedColdRead(b *testing.B) {
	ctx := context.Background()
	warmRoot := b.TempDir()
	seedOwedColdChain(b, ctx, warmRoot, 16)
	warmRun := benchOwedRun(b, ctx, warmRoot)
	warmHost := deliveryTestHost(ctx, warmRun, newDeliveryTestSender(nil))
	if _, err := warmHost.replayDeliveryFacts(ctx); err != nil {
		b.Fatalf("warm-up read: %v", err)
	}
	deliveryTestStopRetries(warmHost)
	if _, err := warmRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(20 * time.Second)}); err != nil {
		b.Fatalf("close warm-up run: %v", err)
	}
	b.ResetTimer()
	for iteration := 0; iteration < b.N; iteration++ {
		b.StopTimer()
		root := b.TempDir()
		seedOwedColdChain(b, ctx, root, 16)
		run := benchOwedRun(b, ctx, root)
		host := deliveryTestHost(ctx, run, newDeliveryTestSender(nil))
		b.StartTimer()
		if _, err := host.replayDeliveryFacts(ctx); err != nil {
			b.Fatalf("cold recovery read: %v", err)
		}
		b.StopTimer()
		deliveryTestStopRetries(host)
		if _, err := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(20 * time.Second)}); err != nil {
			b.Fatalf("close measured run: %v", err)
		}
		b.StartTimer()
	}
}
