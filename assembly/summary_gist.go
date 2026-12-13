// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assembly

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// ErrNoSummaryModel reports a band summary asked of a session whose agent holds no model.
var ErrNoSummaryModel = compress.ErrNoSummaryModel

type summaryGists interface {
	SummaryGist(ctx context.Context, addr event.Address, material string) (string, error)
}

func bandSummaryInstruction() string {
	return compress.BandSummaryInstruction()
}

type bandSummaries struct{ run *Run }

var _ summaryGists = bandSummaries{}

// SummaryGist resolves the addressed agent's serving model and delegates summarization to runtime/compress.
func (s bandSummaries) SummaryGist(ctx context.Context, addr event.Address, material string) (string, error) {
	if s.run == nil {
		return "", ErrNoSummaryModel
	}
	return compress.SummarizeBand(ctx, addr, material, func(agentID event.AgentID) (model.Model, bool) {
		s.run.mu.Lock()
		native, held := s.run.natives[agentID]
		lease := s.run.leases[agentID]
		s.run.mu.Unlock()
		var serving model.Model
		switch {
		case lease != nil:
			serving = rl.NewLeaseModel(lease.lease)
		case held && native.Model != nil:
			serving = native.Model
		default:
			return nil, false
		}
		return withHostModelParams(serving, s.run.agentSpecOf(agentID)), true
	})
}
