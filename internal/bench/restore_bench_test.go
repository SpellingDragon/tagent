package bench

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// BenchmarkRestoreLatency measures the restart assembly over a durable fact
// log: the setup commits one session per invocation, the timed iteration
// re-assembles the same root and reads every committed fact back.
func BenchmarkRestoreLatency(b *testing.B) {
	for _, facts := range []int{0, 1, 64, 256} {
		b.Run(fmt.Sprintf("facts=%d", facts), func(b *testing.B) {
			storage := ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: b.TempDir()}
			writer := assemble(b, assembly.WithStorage(storage))
			for i := 0; i < facts; i++ {
				drive(b, writer, i, event.SessionID(fmt.Sprintf("restore-%d", i)))
			}
			committed := len(writer.SessionFacts(event.Address{AgentID: benchAgent}))
			if facts > 0 && committed == 0 {
				b.Fatalf("setup committed no fact across %d session(s)", facts)
			}
			closeRun(b, writer)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				restarted := assemble(b, assembly.WithStorage(storage))
				restored := len(restarted.SessionFacts(event.Address{AgentID: benchAgent}))
				if restored != committed {
					b.Fatalf("restored facts = %d, want %d", restored, committed)
				}
				closeRun(b, restarted)
			}
		})
	}
}

// closeRun quiesces one assembled run and releases its storage root.
func closeRun(b *testing.B, run *assembly.Run) {
	b.Helper()
	if _, err := run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(30 * time.Second)}); err != nil {
		b.Fatalf("close the benchmark runtime: %v", err)
	}
}
