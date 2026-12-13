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
	consumer.mu.Lock()
	owed := make(map[event.Address][]event.CompressRequest, len(consumer.judgments))
	for addr, filed := range consumer.judgments {
		if len(filed) == 0 {
			continue
		}
		reqs := make([]event.CompressRequest, 0, len(filed))
		for _, item := range filed {
			reqs = append(reqs, item.request)
		}
		owed[addr] = reqs
	}
	consumer.mu.Unlock()
	return compress.MarshalSlice(owed)
}

func (r *Run) restoreCompressSlice(payload []byte) error {
	decoded, err := compress.UnmarshalSlice(payload, ErrCheckpointUnreadable)
	if err != nil {
		return err
	}
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	consumer.mu.Lock()
	defer consumer.mu.Unlock()
	if consumer.judgments == nil {
		consumer.judgments = map[event.Address][]pendingJudgment{}
	}
	for addr, reqs := range decoded {
		if len(reqs) == 0 {
			continue
		}
		filed := make([]pendingJudgment, 0, len(reqs))
		for _, req := range reqs {
			filed = append(filed, pendingJudgment{request: req})
		}
		consumer.judgments[addr] = filed
	}
	return nil
}

func (r *Run) compressSliceOf(addr event.Address) ([]byte, error) {
	if addr.SessionID == "" {
		return nil, nil
	}
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	consumer.mu.Lock()
	held := consumer.judgments[addr]
	var reqs []event.CompressRequest
	if len(held) > 0 {
		reqs = make([]event.CompressRequest, 0, len(held))
		for _, item := range held {
			reqs = append(reqs, item.request)
		}
	}
	consumer.mu.Unlock()
	return compress.MarshalSessionSlice(addr, reqs)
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
	read, err := compress.ReadHistoryCoverage(ctx, tier, func(callCtx context.Context, evt event.Event) error {
		r.mu.Lock()
		consumer := r.compress
		r.mu.Unlock()
		if consumer == nil {
			return nil
		}
		return consumer.Reduce(callCtx, evt)
	})
	if err != nil {
		return 0, 0, err
	}
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	if consumer == nil {
		return read, 0, nil
	}
	consumer.mu.Lock()
	owed := 0
	for _, filed := range consumer.judgments {
		owed += len(filed)
	}
	consumer.mu.Unlock()
	return read, owed, nil
}
