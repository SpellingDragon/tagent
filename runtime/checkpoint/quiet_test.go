// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint_test

import (
	"context"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
)

// TestQuietPointAndFence verifies commit fence lifecycle, quiet-point key round-tripping, and cut comparison.
func TestQuietPointAndFence(t *testing.T) {
	ctx := context.Background()
	fence := checkpoint.NewFence()
	addr := event.Address{AgentID: "agent-a", SessionID: "chat-a"}
	fence.EnterSession(addr)
	fence.LeaveSession(addr)
	if err := fence.AwaitSession(ctx, addr); err != nil {
		t.Fatalf("AwaitSession: %v", err)
	}
	fence.Enter()
	fence.Leave()
	if err := fence.Await(ctx); err != nil {
		t.Fatalf("Await: %v", err)
	}

	marker := checkpoint.QuietPointKey(3, 42)
	part, cut, ok := checkpoint.QuietPointCut(marker)
	if !ok || part != 3 || string(cut) != event.CheckpointKey(3, 42) {
		t.Fatalf("QuietPointCut(%q) = (%d, %q, %v)", marker, part, cut, ok)
	}
	off := event.CheckpointOffset{3: 42}
	if checkpoint.PastCut(off, 3, 42) || !checkpoint.PastCut(off, 3, 43) {
		t.Fatalf("PastCut mismatch for offset %v", off)
	}
	if !checkpoint.IsFallbackSlice(checkpoint.SliceProjection) {
		t.Fatalf("IsFallbackSlice(%q) = false, want true", checkpoint.SliceProjection)
	}
}

// TestProjectionAndInputsSliceRoundTrip verifies projection and pending-inputs slice serialization and decoding.
func TestProjectionAndInputsSliceRoundTrip(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "chat-a"}
	entries := []replay.ProjectionEntry{{
		Key:     "evt-1",
		Type:    event.TypeExternalInput,
		Summary: "hello",
		Time:    time.UnixMilli(1000),
	}}
	rawProj, err := checkpoint.MarshalProjectionPayload(nil, false, []event.Address{addr}, func(a event.Address) (int, []replay.ProjectionEntry, bool) {
		return 1000, entries, a == addr
	})
	if err != nil || len(rawProj) == 0 {
		t.Fatalf("MarshalProjectionPayload = (%d, %v)", len(rawProj), err)
	}
	matProj, err := checkpoint.ProjectionSessionMaterial(rawProj)
	if err != nil || len(matProj.RequiredFacts) != 1 || matProj.RequiredFacts[0] != "evt-1" {
		t.Fatalf("ProjectionSessionMaterial = (%+v, %v)", matProj, err)
	}
	var gotCount int
	if err := checkpoint.UnmarshalProjectionPayload(rawProj, func(_ event.Address, maxTokens int, got []replay.ProjectionEntry) {
		if maxTokens == 1000 && len(got) == 1 {
			gotCount++
		}
	}); err != nil || gotCount != 1 {
		t.Fatalf("UnmarshalProjectionPayload = (count=%d, err=%v)", gotCount, err)
	}

	rawIn, err := checkpoint.MarshalInputsPayload(ctx, []event.Address{addr}, nil, func(event.Address) event.InstanceID {
		return "inst-1"
	}, func(event.Address) []event.Event {
		return []event.Event{{Key: "in-1", Type: event.TypeExternalInput, Message: model.Message{Role: model.RoleUser, Content: "ask"}}}
	})
	if err != nil || len(rawIn) == 0 {
		t.Fatalf("MarshalInputsPayload = (%d, %v)", len(rawIn), err)
	}
	var restoredInputs int
	err = checkpoint.UnmarshalInputsPayload(ctx, rawIn, func(context.Context, event.EventID) error { return nil }, func(event.Address, event.InstanceID, event.EventID) {
		restoredInputs++
	})
	if err != nil || restoredInputs != 1 {
		t.Fatalf("UnmarshalInputsPayload = (count=%d, err=%v)", restoredInputs, err)
	}
}
