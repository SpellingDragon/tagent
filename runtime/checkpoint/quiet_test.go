// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory/ledger"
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

type stubReplayPorts struct{}

func (stubReplayPorts) SeedFact(context.Context, event.Event) error { return nil }
func (stubReplayPorts) AddressOf(evt event.Event) event.Address     { return evt.Owner }
func (stubReplayPorts) AgentOf(evt event.Event) event.AgentID       { return evt.Owner.AgentID }
func (stubReplayPorts) DecodeProduct(event.Event) (event.CompressProduct, bool) {
	return event.CompressProduct{}, false
}
func (stubReplayPorts) NoteProduct(event.CompressProduct) {}
func (stubReplayPorts) MapEntry(event.Event) (replay.ProjectionEntry, bool) {
	return replay.ProjectionEntry{}, false
}
func (stubReplayPorts) FoldEntry(context.Context, event.Address, event.AgentID, replay.ProjectionEntry) {
}
func (stubReplayPorts) Warnf(string, ...any) {}

type stubSeat struct{ called int }

func (s *stubSeat) SeatRestore(context.Context, []event.CheckpointSlice) error {
	s.called++
	return nil
}

// TestConsumerStateAndWakeLifecycle verifies Consumer ownership of cuts, seeds, filer, wake locks, and FullReplay ports.
func TestConsumerStateAndWakeLifecycle(t *testing.T) {
	ctx := context.Background()
	c := checkpoint.NewFence()
	addr := event.Address{AgentID: "agent-a", SessionID: "chat-a"}
	rangeKey := ledger.SessionRangeKey(addr)

	c.LockCheckpoint()
	c.NoteFiled("cp-1", event.CheckpointOffset{0: 10}, []string{checkpoint.SliceProjection})
	c.RecordSessionCut(0, "chat-a", event.CheckpointOffset{0: 5})
	c.UnlockCheckpoint()

	key, off := c.Filed()
	if key != "cp-1" || off[0] != 10 {
		t.Fatalf("Filed = (%q, %v)", key, off)
	}
	if cut, ok := c.SessionCut(0, "chat-a"); !ok || cut[0] != 5 {
		t.Fatalf("SessionCut = (%v, %v)", cut, ok)
	}
	if cpCut := c.CheckpointCut(checkpoint.SliceProjection); cpCut[0] != 10 {
		t.Fatalf("CheckpointCut = %v", cpCut)
	}

	seat := &stubSeat{}
	c.RegisterRestoreSeat(seat)
	if err := c.SeatRestoreState(ctx, nil); err != nil || seat.called != 1 {
		t.Fatalf("SeatRestoreState = (called=%d, err=%v)", seat.called, err)
	}
	c.NoteRestoredSlices([]event.CheckpointSlice{{Name: checkpoint.SliceProjection}})
	if miss, name := c.JudgeCoverage([]string{checkpoint.SliceProjection, "custom"}); !miss || name != "custom" || !c.FullReplayOnBoot() {
		t.Fatalf("JudgeCoverage = (%v, %q, full=%v)", miss, name, c.FullReplayOnBoot())
	}

	c.ActivateBootFilter(map[string]bool{rangeKey: true}, []string{"framework"}, map[int]map[event.SessionID]string{0: {"chat-a": rangeKey}})
	c.StoreRestoredSeed(addr, 256, []replay.ProjectionEntry{{Key: "k1"}}, rangeKey)
	if !c.IsDormantSession(addr, rangeKey) {
		t.Fatal("IsDormantSession = false, want true")
	}
	inflight, _, needWake, maxTokens, hasSeed, entries := c.BeginWake(addr, rangeKey)
	if inflight || !needWake || maxTokens != 256 || !hasSeed || len(entries) != 1 {
		t.Fatalf("BeginWake = (inflight=%v needWake=%v max=%d hasSeed=%v entries=%d)", inflight, needWake, maxTokens, hasSeed, len(entries))
	}
	wakeErr := errors.New("corrupt wake")
	c.EndWake(addr, rangeKey, wakeErr)
	if !errors.Is(c.WakeError(addr), wakeErr) {
		t.Fatalf("WakeError = %v, want %v", c.WakeError(addr), wakeErr)
	}
	inflight2, _, needWake2, _, _, _ := c.BeginWake(addr, rangeKey)
	if inflight2 || !needWake2 {
		t.Fatalf("retry BeginWake after failure = (inflight=%v, needWake=%v)", inflight2, needWake2)
	}
	c.EndWake(addr, rangeKey, nil)
	if c.IsDormantSession(addr, rangeKey) {
		t.Fatal("session remained dormant after successful EndWake")
	}

	doneCh := make(chan event.Address, 1)
	c.StartFiler(ctx, func(_ context.Context, a event.Address) error {
		doneCh <- a
		return nil
	}, nil)
	c.RequestSessionCheckpoint(addr)
	select {
	case got := <-doneCh:
		if got != addr {
			t.Fatalf("filer filed %v, want %v", got, addr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("filer timed out")
	}
	c.StopFiler()

	products, landed, decoded, err := checkpoint.FullReplay(ctx, nil, stubReplayPorts{})
	if err != nil || len(products) != 0 || len(landed) != 0 || decoded != 0 {
		t.Fatalf("FullReplay(nil) = (%d, %d, %d, %v)", len(products), len(landed), decoded, err)
	}
}
