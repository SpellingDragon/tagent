// 契约: docs/wiki/platform/org-hot-reload.md#fingerprint
//
// The binding-window observer (stable plugin name replay-window): a binding
// configuration change is the one committed fact that states a declaration
// moved, so the fold window of the session chains this run already holds is read
// again from the declaration the publication put in service instead of waiting
// for the next attach of that chain.
package assembly

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// replayWindowPlugin is the post-commit face of one run: the run whose held
// registrations it re-windows.
type replayWindowPlugin struct{ run *Run }

// The element satisfies both registration and port faces of the pipeline.
var (
	_ plugin.Instance           = replayWindowPlugin{}
	_ plugin.PostCommitObserver = replayWindowPlugin{}
)

// Name returns the stable plugin name recorded in every observation gap.
func (p replayWindowPlugin) Name() string { return replayWindowPluginName }

// Port reports the fact->observation port this instance serves.
func (p replayWindowPlugin) Port() plugin.Port { return plugin.PortFactObservation }

// Material declares what this observer reads, when it reads it and what a failed
// reading leaves behind: one committed fact read after its commit, where a failed
// refresh is a named gap and every chain keeps the window it holds.
func (p replayWindowPlugin) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

// ObserveCommit re-windows the session chains one agent holds when the committed
// fact states a binding configuration change: the declaration in service is the
// window's one source, so the next fold judgment of an attached session measures
// against the window the publication published rather than the one the chain
// registered at attach.
//
// A fact of another type, a change of another configuration dimension, and a fact
// naming no owning agent refresh nothing: the window a change of another
// dimension leaves alone is the window the session registered, and a registration
// naming no agent is the AttachReplay seam's, kept for every user of the session.
func (p replayWindowPlugin) ObserveCommit(ctx context.Context, id event.EventID) error {
	if p.run == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.run.mu.Lock()
	evt, held := p.run.facts[id]
	p.run.mu.Unlock()
	if !held || evt.Type != event.TypeConfigChange {
		return nil
	}
	if evt.Meta[event.MetaKeyConfigChangeDimension] != event.ConfigChangeDimensionBinding {
		return nil
	}
	agent := evt.Owner.AgentID
	if agent == "" {
		return nil
	}
	p.run.refreshReplayWindows(agent, p.run.foldWindowOfAgent(agent))
	return nil
}
