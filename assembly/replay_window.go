// 契约: docs/wiki/platform/org-hot-reload.md#fingerprint
package assembly

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

type replayWindowPlugin struct{ run *Run }

var (
	_ plugin.Instance           = replayWindowPlugin{}
	_ plugin.PostCommitObserver = replayWindowPlugin{}
)

// Name returns the stable plugin name recorded in observation gaps.
func (p replayWindowPlugin) Name() string { return replayWindowPluginName }

// Material declares post-commit fact observation with gap recording on failure.
func (p replayWindowPlugin) Material() plugin.Material { return compress.ReplayWindowMaterial() }

// ObserveCommit refreshes held session fold windows when a binding configuration change commits.
func (p replayWindowPlugin) ObserveCommit(ctx context.Context, id event.EventID) error {
	if p.run == nil {
		return nil
	}
	return compress.ObserveReplayWindowCommit(ctx, id, func(factID event.EventID) (event.Event, bool) {
		p.run.mu.Lock()
		evt, held := p.run.facts[factID]
		p.run.mu.Unlock()
		return evt, held
	}, func(agent event.AgentID) {
		p.run.refreshReplayWindows(agent, p.run.foldWindowOfAgent(agent))
	})
}
