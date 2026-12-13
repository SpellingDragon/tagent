// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package compress_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// stubSummaryModel serves a deterministic response stream for band summary tests.
type stubSummaryModel struct {
	reply string
	err   error
}

// Info reports the deterministic model name for tests.
func (m stubSummaryModel) Info() model.Info { return model.Info{Name: "stub"} }

// GenerateContent streams the configured reply or returns the configured error.
func (m stubSummaryModel) GenerateContent(_ context.Context, _ *model.Request) (<-chan *model.Response, error) {
	if m.err != nil {
		return nil, m.err
	}
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: m.reply}}},
		Done:    true,
	}
	close(ch)
	return ch, nil
}

// TestFoldWindowAndProductRoundTrip verifies window threshold computation, fact encoding, and slice round-tripping.
func TestFoldWindowAndProductRoundTrip(t *testing.T) {
	w := compress.FoldWindow{ContextWindow: 100}
	if got := w.VolumeThresholdBytes(); got <= 0 {
		t.Fatalf("VolumeThresholdBytes() = %d, want > 0", got)
	}
	if disabled := (compress.FoldWindow{}).VolumeThresholdBytes(); disabled != 0 {
		t.Fatalf("zero FoldWindow VolumeThresholdBytes() = %d, want 0", disabled)
	}

	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	survivors := replay.EncodeAnchorSurvivors([]replay.ProjectionEntry{{
		Key:     "evt-1",
		Type:    event.TypeExternalInput,
		Summary: "hello",
		Time:    time.UnixMilli(1000),
	}})
	prod := event.CompressProductFor("req-1", compress.ProducerName, "-hist-1", []event.EventID{"evt-0"}, "summary text").
		WithCheckpoint(survivors)
	evt := compress.ProductEvent(addr, prod, time.UnixMilli(2000))
	decoded, ok := compress.ProductOf(evt)
	if !ok || decoded.ID != prod.ID || decoded.Text != "summary text" {
		t.Fatalf("ProductOf round-trip = (%+v, %v), want (%+v, true)", decoded, ok, prod)
	}

	req := event.CompressRequest{ID: "req-1", Reason: "age fold", At: time.UnixMilli(1500)}
	raw, err := compress.MarshalSlice(map[event.Address][]event.CompressRequest{addr: {req}})
	if err != nil || len(raw) == 0 {
		t.Fatalf("MarshalSlice = (%d bytes, %v), want non-empty", len(raw), err)
	}
	mat, err := compress.SessionMaterialFromPayload(raw)
	if err != nil || len(mat.RequiredFacts) != 1 || mat.RequiredFacts[0] != "req-1" {
		t.Fatalf("SessionMaterialFromPayload = (%+v, %v)", mat, err)
	}
	restored, err := compress.UnmarshalSlice(raw, errors.New("unreadable"))
	if err != nil || len(restored[addr]) != 1 || restored[addr][0].ID != "req-1" {
		t.Fatalf("UnmarshalSlice = (%+v, %v)", restored, err)
	}

	unnamed := []event.CheckpointSlice{
		{Name: compress.ProjectionSliceName, Payload: json.RawMessage(`{"sessions":[{"agent":"agent-a","session":"session-a"}]}`)},
		{Name: compress.CheckpointSliceName, Payload: json.RawMessage(`{"sessions":[{"session":"session-a","judgments":[{"id":"req-1"}]}]}`)},
	}
	inherited, err := compress.InheritSliceAgents(unnamed, event.Address{}, errors.New("unreadable"))
	if err != nil {
		t.Fatalf("InheritSliceAgents: %v", err)
	}
	afterInherit, err := compress.UnmarshalSlice(inherited[1].Payload, errors.New("unreadable"))
	if err != nil || len(afterInherit[addr]) != 1 {
		t.Fatalf("UnmarshalSlice after inherit = (%+v, %v)", afterInherit, err)
	}
}

// TestSummarizeBandAndReplayWindow verifies semantic band summarization and binding-window commit filtering.
func TestSummarizeBandAndReplayWindow(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	summary, err := compress.SummarizeBand(ctx, addr, "[01-01 00:00|gen:1] turn", func(id event.AgentID) (model.Model, bool) {
		if id != "agent-a" {
			return nil, false
		}
		return stubSummaryModel{reply: "  [01-01 00:00|gen:1] concise  "}, true
	})
	if err != nil || summary != "[01-01 00:00|gen:1] concise" {
		t.Fatalf("SummarizeBand = (%q, %v)", summary, err)
	}
	if _, err := compress.SummarizeBand(ctx, addr, "material", nil); !errors.Is(err, compress.ErrNoSummaryModel) {
		t.Fatalf("SummarizeBand nil resolver = %v, want ErrNoSummaryModel", err)
	}
	if !strings.Contains(compress.BandSummaryInstruction(), "anchor") {
		t.Fatalf("BandSummaryInstruction missing anchor guidance")
	}

	var refreshed event.AgentID
	cfgEvt := event.Event{
		Key:   "cfg-1",
		Type:  event.TypeConfigChange,
		Owner: event.Address{AgentID: "agent-a"},
		Meta:  map[string]string{event.MetaKeyConfigChangeDimension: event.ConfigChangeDimensionBinding},
	}
	err = compress.ObserveReplayWindowCommit(ctx, "cfg-1", func(id event.EventID) (event.Event, bool) {
		return cfgEvt, id == "cfg-1"
	}, func(agent event.AgentID) {
		refreshed = agent
	})
	if err != nil || refreshed != "agent-a" {
		t.Fatalf("ObserveReplayWindowCommit = (%q, %v), want agent-a", refreshed, err)
	}
}
