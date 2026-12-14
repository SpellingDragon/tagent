// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package compress

import (
	"context"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// AgeFoldPluginName is the stable name the age fold plugin instance answers.
const AgeFoldPluginName = "age-fold"

// ReplayWindowPluginName is the stable name the binding-window observer answers.
const ReplayWindowPluginName = "replay-window"

// SettlementEntryType names delivery settlement entries excluded from fold volume accounting.
const SettlementEntryType = "delivery.settlement"

// FoldWindow is the context window and fold policy one session chain registered under.
type FoldWindow struct {
	// ContextWindow is the session context size the chain presents, in tokens.
	ContextWindow int
	// CompressThreshold is the share of that window the replayed projection may fill before the age fold runs.
	CompressThreshold float64
	// KeepRecentTasks is the number of recent task turns the age fold keeps whole.
	KeepRecentTasks int
}

// Normalized fills unset or out-of-range fold shares and recent-turn counts from declaration defaults.
func (w FoldWindow) Normalized() FoldWindow {
	if w.CompressThreshold <= 0 || w.CompressThreshold > 1 {
		w.CompressThreshold = config.DefaultCompressThreshold
	}
	if w.KeepRecentTasks <= 0 {
		w.KeepRecentTasks = config.DefaultKeepRecentTasks
	}
	return w
}

// VolumeThresholdBytes reports the rendered byte volume a projection of this window may carry before an age fold is due.
func (w FoldWindow) VolumeThresholdBytes() int {
	if w.ContextWindow <= 0 {
		return 0
	}
	normalized := w.Normalized()
	return int(float64(normalized.ContextWindow*replay.BudgetCharsPerToken) * normalized.CompressThreshold)
}

// AgeFoldMaterial declares post-commit fact observation with gap recording on failure for the age fold plugin.
func AgeFoldMaterial() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

// ObserveAgeFold judges the projection owning id when its accounting-free volume passes the window threshold.
func ObserveAgeFold(
	ctx context.Context,
	id event.EventID,
	sessions interface {
		SessionOf(ctx context.Context, id event.EventID) (event.Address, bool)
		ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool)
		RequestCheckpoint(ctx context.Context, addr event.Address)
		FileCompressRequest(ctx context.Context, addr event.Address, request event.CompressRequest, window FoldWindow) error
	},
	execute func(ctx context.Context, addr event.Address) error,
) error {
	if sessions == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	addr, held := sessions.SessionOf(ctx, id)
	if !held {
		return nil
	}
	projection, window, carried := sessions.ProjectionOf(ctx, addr)
	if !carried || projection == nil {
		return nil
	}
	threshold := window.VolumeThresholdBytes()
	if threshold <= 0 {
		return nil
	}
	plan := replay.AgeFoldPlan{
		KeepRecent:      window.KeepRecentTasks,
		VolumeThreshold: threshold,
	}
	gated, err := projection.PlanByAge(ctx, plan)
	if err != nil {
		return err
	}
	if !gated.Triggered {
		return nil
	}
	folded := replay.ProjectionWithoutType(ctx, projection, SettlementEntryType)
	if folded == nil {
		return nil
	}
	report, err := folded.PlanByAge(ctx, plan)
	if err != nil {
		return err
	}
	if !report.Triggered {
		return nil
	}
	sessions.RequestCheckpoint(ctx, addr)
	for _, product := range report.Products {
		if err := sessions.FileCompressRequest(ctx, addr, product.Request, window); err != nil {
			return err
		}
	}
	if execute == nil {
		return nil
	}
	return execute(ctx, addr)
}

// ReplayWindowMaterial declares post-commit fact observation with gap recording on failure for the binding-window observer.
func ReplayWindowMaterial() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

// ObserveReplayWindowCommit refreshes held session windows for an agent when id commits a binding configuration change.
func ObserveReplayWindowCommit(
	ctx context.Context,
	id event.EventID,
	lookup func(event.EventID) (event.Event, bool),
	refresh func(event.AgentID),
) error {
	if lookup == nil || refresh == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	evt, held := lookup(id)
	if !held || evt.Type != event.TypeConfigChange {
		return nil
	}
	if evt.Meta[event.MetaKeyConfigChangeDimension] != event.ConfigChangeDimensionBinding {
		return nil
	}
	if evt.Owner.AgentID == "" {
		return nil
	}
	refresh(evt.Owner.AgentID)
	return nil
}

type executeHostPorts struct {
	windows map[event.EventID]FoldWindow
	strike  func(event.EventID) bool
	ports   interface {
		ProjectionOf(context.Context, event.Address) (*replay.ReplayProjection, FoldWindow, bool)
		HoldsProduct(context.Context, event.Address, event.EventID, event.EventID) (bool, error)
		FileProduct(context.Context, event.Address, event.CompressProduct) error
		HasGist() bool
		Gist(context.Context, event.Address, string) (string, error)
		Warnf(string, ...any)
	}
}

func (p executeHostPorts) WindowFor(id event.EventID) (FoldWindow, bool) {
	w, ok := p.windows[id]
	return w, ok
}

func (p executeHostPorts) ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool) {
	return p.ports.ProjectionOf(ctx, addr)
}

func (p executeHostPorts) HoldsProduct(ctx context.Context, addr event.Address, request, key event.EventID) (bool, error) {
	return p.ports.HoldsProduct(ctx, addr, request, key)
}

func (p executeHostPorts) FileProduct(ctx context.Context, addr event.Address, product event.CompressProduct) error {
	return p.ports.FileProduct(ctx, addr, product)
}

func (p executeHostPorts) Strike(id event.EventID) {
	if p.strike != nil {
		p.strike(id)
	}
}

func (p executeHostPorts) HasGist() bool {
	return p.ports.HasGist()
}

func (p executeHostPorts) Gist(ctx context.Context, addr event.Address, material string) (string, error) {
	return p.ports.Gist(ctx, addr, material)
}

func (p executeHostPorts) Warnf(format string, args ...any) {
	p.ports.Warnf(format, args...)
}

// Execute plans and commits pending fold products for addr through ports.
func (h *consumerHost) Execute(ctx context.Context, addr event.Address, ports interface {
	ProjectionOf(context.Context, event.Address) (*replay.ReplayProjection, FoldWindow, bool)
	HoldsProduct(context.Context, event.Address, event.EventID, event.EventID) (bool, error)
	FileProduct(context.Context, event.Address, event.CompressProduct) error
	HasGist() bool
	Gist(context.Context, event.Address, string) (string, error)
	Warnf(string, ...any)
}) error {
	if h == nil || ports == nil || addr.SessionID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	filed := h.judgments[addr]
	if len(filed) == 0 {
		h.mu.Unlock()
		return nil
	}
	requests := make([]event.CompressRequest, 0, len(filed))
	windows := make(map[event.EventID]FoldWindow, len(filed))
	for _, item := range filed {
		requests = append(requests, item.request)
		if item.windowed {
			windows[item.request.ID] = item.window
		}
	}
	h.mu.Unlock()
	return ExecutePending(ctx, addr, requests, executeHostPorts{
		windows: windows,
		strike:  h.Strike,
		ports:   ports,
	})
}
