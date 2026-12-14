// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assembly

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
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
	return compress.SummarizeBand(ctx, addr, material, s.run.servingModelFor)
}
