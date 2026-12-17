package compress_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

func TestFoldWindowAndProductRoundTrip(t *testing.T) {
	window := compress.FoldWindow{ContextWindow: 100}
	if got := window.VolumeThresholdBytes(); got <= 0 {
		t.Fatalf("VolumeThresholdBytes() = %d, want > 0", got)
	}
	if got := (compress.FoldWindow{}).VolumeThresholdBytes(); got != 0 {
		t.Fatalf("zero FoldWindow VolumeThresholdBytes() = %d, want 0", got)
	}
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	survivors := replay.EncodeAnchorSurvivors([]replay.ProjectionEntry{{
		Key:     "evt-1",
		Type:    event.TypeExternalInput,
		Summary: "hello",
		Time:    time.UnixMilli(1000),
	}})
	product := event.CompressProductFor("req-1", compress.ProducerName, "-hist-1", []event.EventID{"evt-0"}, "summary text").WithCheckpoint(survivors)
	evt := compress.ProductEvent(addr, product, time.UnixMilli(2000))
	decoded, ok := compress.ProductOf(evt)
	if !ok || decoded.ID != product.ID || decoded.Text != "summary text" {
		t.Fatalf("ProductOf round-trip = (%+v, %v), want (%+v, true)", decoded, ok, product)
	}
}

func TestCompressConsumerExplicitEmptyAndRestore(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-host"}
	consumer := compress.NewConsumer(store, compress.WithWindow(compress.FoldWindow{ContextWindow: 1024, CompressThreshold: 0.5, KeepRecentTasks: 2}))
	empty, err := consumer.Snapshot(ctx, addr)
	if err != nil || strings.TrimSpace(string(empty)) != `{"pending":[]}` {
		t.Fatalf("empty Snapshot = (%q, %v), want explicit empty pending", empty, err)
	}
	req1 := event.CompressRequest{ID: "req-1", Reason: "age", At: time.UnixMilli(1000)}
	req2 := event.CompressRequest{ID: "req-2", Reason: "age", At: time.UnixMilli(2000)}
	consumer.Record(addr, req1, compress.FoldWindow{ContextWindow: 1024})
	consumer.Record(addr, req2, compress.FoldWindow{ContextWindow: 2048})
	if got := consumer.Pending(addr); len(got) != 2 || got[0].ID != "req-1" || got[1].ID != "req-2" {
		t.Fatalf("Pending = %+v, want req-1 then req-2", got)
	}
	if !consumer.Answer("req-1") {
		t.Fatalf("Answer(req-1) = false, want true")
	}
	consumer.NoteProduct(event.CompressProductFor("req-2", compress.ProducerName, "-hist-2", nil, "text"))
	if got := consumer.Pending(addr); len(got) != 0 {
		t.Fatalf("Pending after answers = %+v, want none", got)
	}
	if err := consumer.Restore(ctx, addr, []byte(`{"pending":[{"id":"stale","address":{"AgentID":"agent-a","SessionID":"session-host"}}]}`)); err != nil {
		t.Fatalf("Restore(stale): %v", err)
	}
	if got := consumer.Pending(addr); len(got) != 1 || got[0].ID != "stale" {
		t.Fatalf("Pending after stale restore = %+v, want stale", got)
	}
	if err := consumer.Restore(ctx, addr, []byte(`{"pending":[]}`)); err != nil {
		t.Fatalf("Restore(empty): %v", err)
	}
	if got := consumer.Pending(addr); len(got) != 0 {
		t.Fatalf("Pending after empty restore = %+v, want none", got)
	}
	snap, err := consumer.Snapshot(ctx, addr)
	if err != nil || strings.TrimSpace(string(snap)) != `{"pending":[]}` {
		t.Fatalf("Snapshot after empty restore = (%q, %v)", snap, err)
	}
}
