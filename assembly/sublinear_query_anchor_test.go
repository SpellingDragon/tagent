// 契约: docs/wiki/memory/memory-architecture.md#read-paths
package assembly

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

type sublinearCountingKV struct {
	inner    ledger.AtomicStore
	evtReads atomic.Int64
}

func (c *sublinearCountingKV) Read(ctx context.Context, fetch ledger.Fetch) ([]ledger.Pair, error) {
	pairs, err := c.inner.Read(ctx, fetch)
	if err != nil {
		return nil, err
	}
	if strings.Contains(fetch.Key, ":evt:") || strings.Contains(fetch.Key, ":ev:") {
		c.evtReads.Add(1)
	} else {
		for _, pair := range pairs {
			if strings.Contains(pair.Key, ":evt:") || strings.Contains(pair.Key, ":ev:") {
				c.evtReads.Add(1)
			}
		}
	}
	return pairs, nil
}

func (c *sublinearCountingKV) Keys(ctx context.Context, prefix string) ([]string, error) {
	return c.inner.Keys(ctx, prefix)
}

func (c *sublinearCountingKV) Namespaces(ctx context.Context) ([]string, error) {
	return c.inner.Namespaces(ctx)
}

func (c *sublinearCountingKV) Commit(ctx context.Context, batch ledger.Batch) error {
	return c.inner.Commit(ctx, batch)
}

func (c *sublinearCountingKV) resetEvtReads() {
	c.evtReads.Store(0)
}

func (c *sublinearCountingKV) reads() int64 {
	return c.evtReads.Load()
}

func storeSublinearEvent(t *testing.T, ctx context.Context, store *ledger.FileSegmentStore, partition int, key, typ string, tsMillis int64, seq int64, session event.SessionID) ledger.SegmentRecord {
	t.Helper()
	ev := event.Event{
		Key:       event.EventID(key),
		Type:      typ,
		Timestamp: time.UnixMilli(tsMillis),
		Meta:      map[string]string{event.MetaKeyEventSummary: "sum-" + key},
		Message:   model.Message{Role: model.RoleAssistant, Content: "payload-" + key},
		Owner:     event.Address{AgentID: "agent-c7", SessionID: session},
	}
	body, err := memory.BodyFromEvent(ev, "text/plain", "keep")
	if err != nil {
		t.Fatalf("BodyFromEvent %s: %v", key, err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatalf("Encode %s: %v", key, err)
	}
	rec := ledger.SegmentRecord{
		PartitionID: partition,
		WindowTS:    tsMillis,
		Seq:         seq,
		EventKey:    ev.Key,
		EventTime:   tsMillis,
		Body:        encoded,
	}.WithChain(typ, session)
	if err := store.StoreEvent(ctx, rec); err != nil {
		t.Fatalf("StoreEvent %s: %v", key, err)
	}
	return rec
}

func TestSublinearQueryEventsDecodesOnlyMatchedWindowAndType(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	part := memory.PartitionIDFromName("agent-c7")

	writerTier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier writer: %v", err)
	}
	baseTS := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for i := 0; i < 115; i++ {
		storeSublinearEvent(t, ctx, writerTier.Segments, part, fmt.Sprintf("noise-%03d", i), event.TypeTaskSettled, baseTS+int64(i)*1000, int64(i+1), "sess-c7")
	}
	targetStart := baseTS + 200_000
	for i := 0; i < 5; i++ {
		storeSublinearEvent(t, ctx, writerTier.Segments, part, fmt.Sprintf("target-%02d", i), event.TypeAgentOutput, targetStart+int64(i)*1000, int64(i+1), "sess-c7")
	}
	if err := writerTier.Close(); err != nil {
		t.Fatalf("close writer tier: %v", err)
	}

	rawKV, err := ledger.OpenAtomicStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: false})
	if err != nil {
		t.Fatalf("OpenAtomicStore reader: %v", err)
	}
	counting := &sublinearCountingKV{inner: rawKV}
	readerTier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, Engine: counting})
	if err != nil {
		t.Fatalf("OpenTier counting reader: %v", err)
	}
	defer func() { _ = readerTier.Close() }()

	counting.resetEvtReads()
	source := NewTierQuerySource(readerTier.Segments)
	refs, err := source.QueryEvents(ctx, memory.QueryOptions{
		PartitionIDs: []int{part},
		EventTypes:   []string{event.TypeAgentOutput},
		StartTime:    targetStart,
		EndTime:      targetStart + 4000,
		Limit:        3,
		OrderBy:      memory.QueryOrderByAsc,
	})
	if err != nil {
		t.Fatalf("QueryEvents failed: %v", err)
	}
	if len(refs) != 3 {
		t.Fatalf("QueryEvents returned %d refs, want 3", len(refs))
	}
	for i, wantKey := range []event.EventID{"target-00", "target-01", "target-02"} {
		if refs[i].Key != wantKey || refs[i].Type != event.TypeAgentOutput {
			t.Fatalf("ref[%d] = %+v, want key=%s type=%s", i, refs[i], wantKey, event.TypeAgentOutput)
		}
	}
	if reads := counting.reads(); reads > 10 {
		t.Fatalf("QueryEvents read/decoded %d payload keys for Limit=3, want sublinear <= 10", reads)
	}
}

func TestQueryEventsIndexDropsWithdrawnAndRejectsUnauthorizedPartition(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	authPart := memory.PartitionIDFromName("agent-c7")
	unauthPart := memory.PartitionIDFromName("agent-c7-unauth")

	writerTier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier writer: %v", err)
	}
	baseTS := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC).UnixMilli()
	for i := 0; i < 40; i++ {
		storeSublinearEvent(t, ctx, writerTier.Segments, authPart, fmt.Sprintf("noise-w-%03d", i), event.TypeTaskSettled, baseTS+int64(i)*1000, int64(i+1), "sess-c7-w")
	}
	targetStart := baseTS + 100_000
	rec0 := storeSublinearEvent(t, ctx, writerTier.Segments, authPart, "withdraw-00", event.TypeAgentOutput, targetStart, 1, "sess-c7-w")
	storeSublinearEvent(t, ctx, writerTier.Segments, authPart, "keep-01", event.TypeAgentOutput, targetStart+1000, 1, "sess-c7-w")
	storeSublinearEvent(t, ctx, writerTier.Segments, authPart, "keep-02", event.TypeAgentOutput, targetStart+2000, 1, "sess-c7-w")
	storeSublinearEvent(t, ctx, writerTier.Segments, unauthPart, "secret-unauth", event.TypeAgentOutput, targetStart, 1, "sess-c7-unauth")
	if err := writerTier.Close(); err != nil {
		t.Fatalf("close writer tier: %v", err)
	}

	rawKV, err := ledger.OpenAtomicStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenAtomicStore reopen: %v", err)
	}
	counting := &sublinearCountingKV{inner: rawKV}
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, Engine: counting})
	if err != nil {
		t.Fatalf("OpenTier reopen: %v", err)
	}
	defer func() { _ = tier.Close() }()

	idxKey := fmt.Sprintf("%d:idx:%s", authPart, rec0.EventKey)
	evtKey := fmt.Sprintf("%d:evt:%d:%d", authPart, rec0.WindowTS, rec0.Seq)
	if err := tier.Store.Commit(ctx, ledger.Batch{
		Owner:   durable.Framework(),
		Deletes: []string{idxKey, evtKey},
	}); err != nil {
		t.Fatalf("withdraw event via Commit Deletes: %v", err)
	}

	source := NewTierQuerySource(tier.Segments)
	unauthRefs, err := source.QueryEvents(ctx, memory.QueryOptions{})
	if err == nil && len(unauthRefs) != 0 {
		t.Fatalf("unauthorized empty-partition QueryEvents returned %d refs, want 0 or error", len(unauthRefs))
	}

	counting.resetEvtReads()
	refs, err := source.QueryEvents(ctx, memory.QueryOptions{
		PartitionIDs: []int{authPart},
		EventTypes:   []string{event.TypeAgentOutput},
		StartTime:    targetStart,
		EndTime:      targetStart + 5000,
		Limit:        5,
		OrderBy:      memory.QueryOrderByAsc,
	})
	if err != nil {
		t.Fatalf("QueryEvents after withdrawal failed: %v", err)
	}
	if len(refs) != 2 {
		t.Fatalf("QueryEvents after withdrawal returned %d refs, want 2", len(refs))
	}
	for _, ref := range refs {
		if ref.Key == "withdraw-00" || ref.Key == "secret-unauth" {
			t.Fatalf("QueryEvents returned forbidden/withdrawn event %s", ref.Key)
		}
	}
	if reads := counting.reads(); reads > 10 {
		t.Fatalf("QueryEvents after withdrawal read/decoded %d payload keys, want sublinear <= 10", reads)
	}
}
