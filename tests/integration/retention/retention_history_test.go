// Package retention holds integration tests over the static uniform kernel.
package retention

import (
	"context"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// TestFactStoreRetentionRotationAndWatermarks checks active and history logs stay one readable truth after rotation.
func TestFactStoreRetentionRotationAndWatermarks(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier failed: %v", err)
	}
	addr := event.Address{AgentID: "agent-r", SessionID: "retention-session"}
	scope := durable.Session(addr)
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		id := event.EventID("ret-" + string(rune('a'+i)))
		body := "body-" + string(rune('0'+i))
		if err := tier.Store.Append(ctx, durable.FactRecord{
			Header: durable.FactHeader{
				ID:        id,
				Scope:     scope,
				Timestamp: base.Add(time.Duration(i) * time.Second),
				Type:      "test.fact",
				BodyLen:   int64(len(body)),
			},
			Body: []byte(body),
		}); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}
	result, err := tier.Store.RotateToHistory(ctx, scope, 4)
	if err != nil {
		t.Fatalf("RotateToHistory failed: %v", err)
	}
	if result.Archived != 3 || result.Remaining != 2 {
		t.Fatalf("rotation result = %+v, want archived 3 and remaining 2", result)
	}
	marks, err := ledger.StatSessionWatermarks(tier)
	if err != nil {
		t.Fatalf("StatSessionWatermarks failed: %v", err)
	}
	key := ledger.SessionRangeKey(addr)
	sizes, ok := marks[key]
	if !ok || sizes[0] <= 0 || sizes[1] <= 0 {
		t.Fatalf("session watermarks = %+v, want active and history bytes for %s", marks, key)
	}
	scopes, err := tier.ListScopes(ctx)
	if err != nil || len(scopes) != 1 {
		t.Fatalf("ListScopes = (%v, %v), want one session scope", scopes, err)
	}
	if got, isSession := scopes[0].Address(); !isSession || got != addr {
		t.Fatalf("listed scope address = (%+v, %v), want %+v", got, isSession, addr)
	}
	records, err := tier.Store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil || len(records) != 5 {
		t.Fatalf("scan after rotation = (%d, %v), want 5", len(records), err)
	}
	if err := tier.Close(); err != nil {
		t.Fatalf("close tier: %v", err)
	}
	reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("reopen tier: %v", err)
	}
	defer reopened.Close()
	records, err = reopened.Store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil || len(records) != 5 {
		t.Fatalf("scan after reopen = (%d, %v), want 5", len(records), err)
	}
	slice, total, ok, err := reopened.Store.ReadSlice(ctx, scope, "ret-a", 0, 6)
	if err != nil || !ok || total != 6 || string(slice) != "body-0" {
		t.Fatalf("ReadSlice archived fact = (%q, %d, %v, %v), want body-0", slice, total, ok, err)
	}
}
