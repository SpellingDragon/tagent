// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package assembly

import (
	"context"
	"fmt"

	"github.com/SpellingDragon/tagent/api/event"
	pkgcheckpoint "github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// SessionRetention describes the hot-log fact retention set bounded by a session's newest checkpoint cut.
type SessionRetention = pkgcheckpoint.SessionRetention

type restoredInput struct {
	address  event.Address
	instance event.InstanceID
	key      event.EventID
}

type inputsStateSlice struct{ run *Run }

type inputsSliceWire struct {
	Sessions []inputsSliceSession `json:"sessions"`
}

type inputsSliceSession struct {
	Agent    string          `json:"agent"`
	Session  string          `json:"session"`
	Instance string          `json:"instance,omitempty"`
	Inputs   []event.EventID `json:"inputs,omitempty"`
}

func (s inputsStateSlice) StateName() string { return checkpointSliceInputs }
func (s inputsStateSlice) SnapshotState(ctx context.Context) ([]byte, error) {
	return s.run.pendingInputsSliceWhere(ctx, nil)
}
func (s inputsStateSlice) RestoreState(ctx context.Context, p []byte) error {
	return s.run.restoreInputsSlice(ctx, p)
}

func (s inputsStateSlice) SnapshotSessionState(ctx context.Context, addr event.Address) (state.SessionMaterial, error) {
	if addr.SessionID == "" {
		return state.SessionMaterial{}, nil
	}
	raw, err := s.run.pendingInputsSliceWhere(ctx, func(held event.Address) bool { return held == addr })
	if err != nil {
		return state.SessionMaterial{}, err
	}
	filtered, err := pkgcheckpoint.FilterInputsSessionPayload(raw)
	if err != nil || filtered == nil {
		return state.SessionMaterial{}, err
	}
	return pkgcheckpoint.InputsSessionMaterial(filtered)
}

func (r *Run) pendingInputsSliceWhere(ctx context.Context, keep func(event.Address) bool) ([]byte, error) {
	return pkgcheckpoint.MarshalInputsPayload(ctx, r.ActiveSessions(""), func(addr event.Address) bool {
		if keep != nil && !keep(addr) {
			return true
		}
		return keep == nil && r.isDormantSession(addr)
	}, func(addr event.Address) event.InstanceID {
		if r.store == nil {
			return ""
		}
		return r.store.InstanceOf(addr)
	}, r.SessionFacts)
}

func (r *Run) restoreInputsSlice(ctx context.Context, payload []byte) error {
	var restored []restoredInput
	err := pkgcheckpoint.UnmarshalInputsPayload(ctx, payload, func(callCtx context.Context, key event.EventID) error {
		_, err := r.CommittedEvent(callCtx, key)
		return err
	}, func(addr event.Address, instance event.InstanceID, key event.EventID) {
		restored = append(restored, restoredInput{address: addr, instance: instance, key: key})
	})
	if err != nil {
		return err
	}
	r.mu.Lock()
	seen := make(map[restoredInput]bool, len(r.restoredInputs)+len(restored))
	for _, in := range r.restoredInputs {
		seen[in] = true
	}
	for _, in := range restored {
		if !seen[in] {
			seen[in] = true
			r.restoredInputs = append(r.restoredInputs, in)
		}
	}
	r.mu.Unlock()
	return nil
}

func (r *Run) restoredInputFacts(ctx context.Context, addr event.Address) []event.Event {
	r.mu.Lock()
	var keys []event.EventID
	for _, in := range r.restoredInputs {
		if in.address == addr && in.key != "" {
			keys = append(keys, in.key)
		}
	}
	r.mu.Unlock()
	facts := make([]event.Event, 0, len(keys))
	for _, key := range keys {
		evt, err := r.CommittedEvent(ctx, key)
		if err != nil {
			assemblyWarn("tagent: the owed round %s the checkpoint stated could not be read back: %v", key, err)
			continue
		}
		facts = append(facts, evt)
	}
	return facts
}

// SessionRetention computes the hot-log retention set bounded by addr's newest session checkpoint cut.
func (r *Run) SessionRetention(ctx context.Context, addr event.Address) (SessionRetention, error) {
	if r == nil || !addr.IsComplete() {
		return SessionRetention{}, nil
	}
	required, err := r.states.SessionRequiredFacts(ctx, addr)
	if err != nil {
		return SessionRetention{}, fmt.Errorf("tagent: read the required facts of session %s: %w", addr.SessionID, err)
	}
	r.mu.Lock()
	tier := r.tier
	r.mu.Unlock()
	return pkgcheckpoint.ComputeSessionRetention(ctx, tier, addr, required)
}

func sortAddresses(addresses []event.Address) {
	pkgcheckpoint.SortAddresses(addresses)
}
