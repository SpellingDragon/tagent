// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assembly

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/compress"
	"github.com/SpellingDragon/tagent/runtime/state"
)

type compressStateSlice struct{ run *Run }

type compressSliceWire struct {
	Sessions []compressSliceSession `json:"sessions"`
}

type compressSliceSession struct {
	Agent     string                  `json:"agent,omitempty"`
	Session   string                  `json:"session"`
	Judgments []compressSliceJudgment `json:"judgments"`
}

type compressSliceJudgment struct {
	ID     event.EventID `json:"id"`
	Reason string        `json:"reason,omitempty"`
	At     int64         `json:"at,omitempty"`
}

// StateName reports the name the compression slice is keyed by.
func (s compressStateSlice) StateName() string { return checkpointSliceCompress }

// SnapshotState serializes all unanswered judgments held by the run's compression consumer.
func (s compressStateSlice) SnapshotState(context.Context) ([]byte, error) {
	return s.run.compressSlice()
}

// SnapshotSessionState serializes the unanswered judgments and required facts of one session chain.
func (s compressStateSlice) SnapshotSessionState(_ context.Context, addr event.Address) (state.SessionMaterial, error) {
	payload, err := s.run.compressSliceOf(addr)
	if err != nil || payload == nil {
		return state.SessionMaterial{}, err
	}
	return compress.SessionMaterialFromPayload(payload)
}

// RestoreState merges decoded unanswered judgments into the run's compression consumer.
func (s compressStateSlice) RestoreState(_ context.Context, payload []byte) error {
	return s.run.restoreCompressSlice(payload)
}

func (r *Run) compressSlice() ([]byte, error) {
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	if h := consumer.ensureHost(); h != nil {
		consumer.importDirectJudgments()
		return h.MarshalSlice()
	}
	return nil, nil
}

func (r *Run) restoreCompressSlice(payload []byte) error {
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	h := consumer.ensureHost()
	if h == nil {
		return nil
	}
	if err := h.RestoreSlice(payload, ErrCheckpointUnreadable); err != nil {
		return err
	}
	consumer.syncMirror()
	return nil
}

func (r *Run) compressSliceOf(addr event.Address) ([]byte, error) {
	if addr.SessionID == "" {
		return nil, nil
	}
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	if h := consumer.ensureHost(); h != nil {
		consumer.importDirectJudgments()
		return h.MarshalSessionSlice(addr)
	}
	return nil, nil
}

func inheritCompressSliceAgents(slices []event.CheckpointSlice, owner event.Address) ([]event.CheckpointSlice, error) {
	return compress.InheritSliceAgents(slices, owner, ErrCheckpointUnreadable)
}

func sliceNamed(slices []event.CheckpointSlice, name string) (int, bool) {
	for at, slice := range slices {
		if slice.Name == name {
			return at, true
		}
	}
	return 0, false
}

// RestoreCoverage replays committed compression facts from tier when the restored cut omits the compression slice.
func (s compressStateSlice) RestoreCoverage(ctx context.Context, tier *ledger.Tier) error {
	if tier == nil {
		return nil
	}
	if cut := s.run.checkpointCut(s.StateName()); cut != nil {
		return nil
	}
	read, owed, err := s.run.readCompressionHistory(ctx, tier)
	if err != nil {
		return err
	}
	assemblyInfo("tagent: boot restored the compression account from the chain it states facts=%d owed=%d", read, owed)
	return nil
}

func (r *Run) readCompressionHistory(ctx context.Context, tier *ledger.Tier) (int, int, error) {
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	h := consumer.ensureHost()
	if h == nil {
		read, err := compress.ReadHistoryCoverage(ctx, tier, nil)
		return read, 0, err
	}
	read, owed, err := h.RestoreCoverage(ctx, tier)
	if err != nil {
		return 0, 0, err
	}
	consumer.syncMirror()
	return read, owed, nil
}
