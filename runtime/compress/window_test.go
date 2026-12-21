package compress_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

func TestFoldWindowAndProductRoundTrip(t *testing.T) {
	if compress.DefaultCompressThreshold != 0.75 || compress.DefaultKeepRecentTasks != 2 {
		t.Fatalf("defaults = (%v, %d), want (0.75, 2)", compress.DefaultCompressThreshold, compress.DefaultKeepRecentTasks)
	}
	for _, badThreshold := range []float64{0, -0.5, 1.5, math.NaN(), math.Inf(1)} {
		got := (compress.FoldWindow{ContextWindow: 100, CompressThreshold: badThreshold, KeepRecentTasks: 0}).Normalized()
		if got.CompressThreshold != compress.DefaultCompressThreshold || got.KeepRecentTasks != compress.DefaultKeepRecentTasks {
			t.Fatalf("Normalized(threshold=%v) = %+v, want defaults", badThreshold, got)
		}
	}
	window := compress.FoldWindow{ContextWindow: 100}
	wantBytes := int(float64(100*replay.BudgetCharsPerToken) * compress.DefaultCompressThreshold)
	if got := window.VolumeThresholdBytes(); got != wantBytes {
		t.Fatalf("VolumeThresholdBytes() = %d, want %d", got, wantBytes)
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

// TestCompressFactFirstAndDiscardCheckpointReplay verifies chain facts drive lossless replay after Restore("{}").
func TestCompressFactFirstAndDiscardCheckpointReplay(t *testing.T) {
	ctx := context.Background()
	store := durable.GuardFactStore(ledger.NewMemoryFactStore())
	addr := event.Address{AgentID: "agent-a", SessionID: "session-main"}
	otherAddr := event.Address{AgentID: "agent-b", SessionID: "session-other"}
	scope := durable.Session(addr)
	at := time.UnixMilli(1700000000000).UTC()
	window := compress.FoldWindow{ContextWindow: 8192, CompressThreshold: 0.75, KeepRecentTasks: 2}

	req1 := event.CompressRequestFor(compress.ProducerName, "subj-1", "age-1")
	req2 := event.CompressRequestFor(compress.ProducerName, "subj-2", "age-2")
	survivors := replay.EncodeAnchorSurvivors([]replay.ProjectionEntry{{
		Key:     "evt-keep",
		Type:    event.TypeExternalInput,
		Summary: "kept",
		Time:    at,
	}})
	prod1 := event.CompressProductFor(req1.ID, compress.ProducerName, "-hist-1", []event.EventID{"evt-old"}, "secret-folded-summary").WithCheckpoint(survivors)

	events := []event.Event{
		{
			Key:       req1.ID,
			Type:      req1.FactType(),
			Timestamp: at,
			Owner:     addr,
			Source:    addr,
			Target:    addr,
			Meta: map[string]string{
				event.MetaKeyEventSummary: req1.Reason,
				compress.MetaKeyProducer:  req1.Producer,
				compress.MetaKeySubject:   req1.Subject,
			},
			Message: model.Message{Role: model.RoleSystem, Content: "compress request 1"},
		},
		{
			Key:       req2.ID,
			Type:      req2.FactType(),
			Timestamp: at.Add(time.Second),
			Owner:     addr,
			Source:    addr,
			Target:    addr,
			Meta: map[string]string{
				event.MetaKeyEventSummary: req2.Reason,
				compress.MetaKeyProducer:  req2.Producer,
				compress.MetaKeySubject:   req2.Subject,
			},
			Message: model.Message{Role: model.RoleSystem, Content: "compress request 2"},
		},
		compress.ProductEvent(addr, prod1, at.Add(2*time.Second)),
	}
	for _, evt := range events {
		body, err := memory.BodyFromEvent(evt, "tagent.event.v1")
		if err != nil {
			t.Fatalf("BodyFromEvent(%s): %v", evt.Key, err)
		}
		encoded, err := body.Encode()
		if err != nil {
			t.Fatalf("Encode(%s): %v", evt.Key, err)
		}
		if _, err := store.AppendCommitted(ctx, scope, durable.FactRecord{
			Header: durable.FactHeader{
				ID:        evt.Key,
				Scope:     scope,
				Timestamp: evt.Timestamp,
				Type:      evt.Type,
				BodyLen:   int64(len(encoded)),
				Summary:   evt.Meta[event.MetaKeyEventSummary],
				Meta:      evt.Meta,
			},
			Body: encoded,
		}); err != nil {
			t.Fatalf("AppendCommitted(%s): %v", evt.Key, err)
		}
	}

	records, err := store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil {
		t.Fatalf("Scan(scope): %v", err)
	}
	if len(records) != 3 || records[0].Header.Seq != 1 {
		t.Fatalf("scanned records = %d with first seq %d, want 3 starting at seq 1", len(records), records[0].Header.Seq)
	}
	storedProd, ok, err := store.Get(ctx, scope, prod1.ID)
	if err != nil || !ok || storedProd.Header.Type != event.CompressProductType {
		t.Fatalf("product fact Get = (ok=%v, type=%q, err=%v), want persisted compress.product", ok, storedProd.Header.Type, err)
	}

	mod := compress.NewModule(store)
	bundle1, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: addr.AgentID, ContextWindow: window.ContextWindow}, map[string]any{
		"compress_threshold": window.CompressThreshold,
		"keep_recent_tasks":  window.KeepRecentTasks,
	})
	if err != nil {
		t.Fatalf("Build(1): %v", err)
	}
	c1 := bundle1.Consumers[0].(*compress.Consumer)
	otherReq := event.CompressRequestFor(compress.ProducerName, "subj-other", "age-other")
	c1.Record(otherAddr, otherReq, window)

	for _, rec := range records {
		if err := c1.Apply(ctx, addr, plugin.CommittedFact{
			ID:        rec.Header.ID,
			Seq:       rec.Header.Seq,
			Timestamp: rec.Header.Timestamp,
			Type:      rec.Header.Type,
			BodyLen:   rec.Header.BodyLen,
			Summary:   rec.Header.Summary,
			Meta:      rec.Header.Meta,
			Body:      rec.Body,
		}); err != nil {
			t.Fatalf("c1.Apply(%s): %v", rec.Header.ID, err)
		}
	}
	snapBefore, err := c1.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("c1.Snapshot: %v", err)
	}
	if strings.Contains(string(snapBefore), "secret-folded-summary") || strings.Contains(string(snapBefore), "evt-keep") {
		t.Fatalf("snapshot must omit product body and survivors: %s", snapBefore)
	}
	pendingBefore := c1.PendingRequests(addr)
	if len(pendingBefore) != 1 || pendingBefore[0].Request.ID != req2.ID || pendingBefore[0].Window != window {
		t.Fatalf("pendingBefore = %+v, want [%s] with window %+v", pendingBefore, req2.ID, window)
	}

	if err := c1.Restore(ctx, addr, []byte("{}")); err != nil {
		t.Fatalf("c1.Restore({}): %v", err)
	}
	if got := c1.Pending(addr); len(got) != 0 {
		t.Fatalf("c1.Pending(addr) after Restore({}) = %+v, want empty", got)
	}
	if got := c1.Pending(otherAddr); len(got) != 1 || got[0].ID != otherReq.ID {
		t.Fatalf("c1.Pending(otherAddr) after Restore({}) = %+v, want [%s]", got, otherReq.ID)
	}

	bundle2, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: addr.AgentID, ContextWindow: window.ContextWindow}, map[string]any{
		"compress_threshold": window.CompressThreshold,
		"keep_recent_tasks":  window.KeepRecentTasks,
	})
	if err != nil {
		t.Fatalf("Build(2): %v", err)
	}
	c2 := bundle2.Consumers[0].(*compress.Consumer)
	if err := c2.Restore(ctx, addr, []byte("{}")); err != nil {
		t.Fatalf("c2.Restore({}): %v", err)
	}
	for _, rec := range records {
		if err := c2.Apply(ctx, addr, plugin.CommittedFact{
			ID:        rec.Header.ID,
			Seq:       rec.Header.Seq,
			Timestamp: rec.Header.Timestamp,
			Type:      rec.Header.Type,
			BodyLen:   rec.Header.BodyLen,
			Summary:   rec.Header.Summary,
			Meta:      rec.Header.Meta,
			Body:      rec.Body,
		}); err != nil {
			t.Fatalf("c2.Apply(%s): %v", rec.Header.ID, err)
		}
	}
	snapAfter, err := c2.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("c2.Snapshot: %v", err)
	}
	if string(snapAfter) != string(snapBefore) {
		t.Fatalf("replayed snapshot = %s, want %s", snapAfter, snapBefore)
	}
	pendingAfter := c2.PendingRequests(addr)
	if len(pendingAfter) != len(pendingBefore) || pendingAfter[0] != pendingBefore[0] {
		t.Fatalf("pendingAfter = %+v, want %+v", pendingAfter, pendingBefore)
	}

	for _, bad := range [][]byte{[]byte(""), []byte("null"), []byte("{bad")} {
		if err := c2.Restore(ctx, addr, bad); !errors.Is(err, compress.ErrCorruptSnapshot) {
			t.Fatalf("Restore(%q) error = %v, want ErrCorruptSnapshot", bad, err)
		}
	}
}
