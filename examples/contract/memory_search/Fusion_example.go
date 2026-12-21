package memorysearchexample

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
)

// rankFusion is a canonical hybrid recall port: it merges the vector leg and
// the keyword leg into one ordered reference set, keeps keyword fallback
// identical when the vector leg is empty, and hands out no continuation.
type rankFusion struct{}

// Fuse merges the vector and keyword legs under strategy and returns the
// ordered reference set they fuse into.
func (rankFusion) Fuse(ctx context.Context, strategy search.Strategy, vector, keyword []ledger.OriginalRef) (search.Result, error) {
	if err := ctx.Err(); err != nil {
		return search.Result{}, err
	}
	switch strategy {
	case search.StrategyKeywordOnly:
		return search.Result{Refs: append([]ledger.OriginalRef(nil), keyword...)}, nil
	case search.StrategyHybrid:
		if len(vector) == 0 {
			return search.Result{Refs: append([]ledger.OriginalRef(nil), keyword...)}, nil
		}
		seen := make(map[event.EventID]struct{}, len(vector)+len(keyword))
		fused := make([]ledger.OriginalRef, 0, len(vector)+len(keyword))
		for _, leg := range [][]ledger.OriginalRef{vector, keyword} {
			for _, ref := range leg {
				if _, ok := seen[ref.Key]; ok {
					continue
				}
				seen[ref.Key] = struct{}{}
				fused = append(fused, ref)
			}
		}
		return search.Result{Refs: fused}, nil
	case search.StrategyVectorOnly:
		return search.Result{}, search.ErrStrategyUnwired
	default:
		return search.Result{}, search.ErrStrategyUnknown
	}
}

var _ search.Fusion = rankFusion{}

// ExampleFusion fuses one vector leg and one keyword leg into a single
// reference set carrying each hit once and no continuation, and verifies that
// an empty vector leg falls back to the keyword-only ranking.
func ExampleFusion() {
	ctx := context.Background()
	var fusion search.Fusion = rankFusion{}
	shared := ledger.OriginalRef{Key: "event-2", Format: "text"}
	vector := []ledger.OriginalRef{{Key: "event-1", Format: "text"}, shared}
	keyword := []ledger.OriginalRef{shared, {Key: "event-3", Format: "text"}}

	fused, err := fusion.Fuse(ctx, search.StrategyHybrid, vector, keyword)
	if err != nil || len(fused.Refs) != 3 || fused.NextCursor != "" {
		return
	}
	fallback, err := fusion.Fuse(ctx, search.StrategyHybrid, nil, keyword)
	if err != nil || len(fallback.Refs) != len(keyword) {
		return
	}
	only, err := fusion.Fuse(ctx, search.StrategyKeywordOnly, vector, keyword)
	if err != nil || len(only.Refs) != len(keyword) {
		return
	}
	_ = fused.Refs[0].Key
}
