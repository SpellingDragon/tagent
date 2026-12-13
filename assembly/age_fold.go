// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assembly

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// AgeFoldPluginName is the stable name the age fold plugin instance answers.
const AgeFoldPluginName = compress.AgeFoldPluginName

// FoldWindow is the session context window and fold policy one session chain registered.
type FoldWindow = compress.FoldWindow

// SessionFolds is the age fold's address face resolving fact ownership, replay projections, checkpoint signals and judgment filing.
//
// 红线清单（3 条）：
// MUST answer a fact no session chain owns as unowned.
// MUST answer the projection and the window the session registered, never one the plugin invents.
// MUST NOT fold a session whose registered window names no positive token window.
type SessionFolds interface {
	SessionOf(ctx context.Context, id event.EventID) (event.Address, bool)
	ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool)
	RequestCheckpoint(ctx context.Context, addr event.Address)
	FileCompressRequest(ctx context.Context, addr event.Address, request event.CompressRequest, window FoldWindow) error
}

// AgeFoldPlugin delegates session fold threshold judgments to runtime/compress.
type AgeFoldPlugin struct {
	sessions SessionFolds
	executor compressExecutor
}

var (
	_ plugin.Instance           = (*AgeFoldPlugin)(nil)
	_ plugin.PostCommitObserver = (*AgeFoldPlugin)(nil)
)

// NewAgeFoldPlugin assembles the fold plugin over the session face of one run.
func NewAgeFoldPlugin(sessions SessionFolds) *AgeFoldPlugin {
	return &AgeFoldPlugin{sessions: sessions}
}

func (p *AgeFoldPlugin) setExecutor(executor compressExecutor) {
	if p == nil {
		return
	}
	p.executor = executor
}

// Name reports the stable name of this plugin instance.
func (p *AgeFoldPlugin) Name() string { return AgeFoldPluginName }

// Material declares post-commit fact observation with gap recording on failure.
func (p *AgeFoldPlugin) Material() plugin.Material { return compress.AgeFoldMaterial() }

// ObserveCommit delegates age fold threshold judgment and judgment filing to runtime/compress.
func (p *AgeFoldPlugin) ObserveCommit(ctx context.Context, id event.EventID) error {
	if p == nil || p.sessions == nil {
		return nil
	}
	var exec func(context.Context, event.Address) error
	if p.executor != nil {
		exec = p.executor.Execute
	}
	return compress.ObserveAgeFold(ctx, id, p.sessions, exec)
}

type ageFoldSessions struct{ run *Run }

var _ SessionFolds = ageFoldSessions{}

// SessionOf reports the agent session chain one committed fact belongs to.
func (s ageFoldSessions) SessionOf(_ context.Context, id event.EventID) (event.Address, bool) {
	s.run.mu.Lock()
	evt, held := s.run.facts[id]
	s.run.mu.Unlock()
	if !held {
		return event.Address{}, false
	}
	addr := replayAddressOf(evt)
	return addr, addr.SessionID != ""
}

// ProjectionOf reports the projection one chain registered beside its fold window.
func (s ageFoldSessions) ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool) {
	_ = s.run.ensureSessionAddressRestored(ctx, addr)
	s.run.mu.Lock()
	_, held, carried := s.run.replaySlotLocked(addr)
	s.run.mu.Unlock()
	if !carried {
		return nil, FoldWindow{}, false
	}
	return held.projection, held.window, true
}

// RequestCheckpoint signals the run filer to take a quiet-point cut of addr.
func (s ageFoldSessions) RequestCheckpoint(_ context.Context, addr event.Address) {
	s.run.requestSessionCheckpoint(addr)
}

// FileCompressRequest records one compression judgment on the addressed chain.
func (s ageFoldSessions) FileCompressRequest(ctx context.Context, addr event.Address, request event.CompressRequest, window FoldWindow) error {
	return s.run.fileCompressRequest(ctx, addr, request, window)
}

func (r *Run) fileCompressRequest(ctx context.Context, addr event.Address, request event.CompressRequest, window FoldWindow) error {
	if addr.SessionID == "" {
		return errors.New("tagent: the compression judgment names no session chain")
	}
	if request.FactKey() == "" {
		return errors.New("tagent: the compression judgment carries no identity")
	}
	r.flight.enter()
	defer r.flight.leave()
	r.mu.Lock()
	held, filed := r.facts[request.ID]
	consumer := r.compress
	r.mu.Unlock()
	if filed && held.Type != request.FactType() {
		return fmt.Errorf("%w: %s", memory.ErrFactKeyConflict, request.ID)
	}
	if !filed {
		stamp := request.At
		if stamp.IsZero() {
			stamp = time.Now()
		}
		if _, err := r.commitFactChecked(ctx, event.Event{
			Key:       request.ID,
			Type:      request.FactType(),
			Timestamp: stamp,
			Meta:      map[string]string{event.MetaKeyEventSummary: request.Reason},
			Owner:     event.Address{AgentID: addr.AgentID, SessionID: addr.SessionID},
		}); err != nil {
			return fmt.Errorf("tagent: the compression judgment of session %s was not committed: %w", addr.SessionID, err)
		}
	}
	consumer.Record(addr, request, window)
	return nil
}
