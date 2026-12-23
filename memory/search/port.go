// Package search declares the derived retrieval index contract, authorized hit
// hydration, and hybrid fusion rules for memory recall.
//
// The index stores derived references and optional embeddings only; the durable
// FactStore remains the sole source of truth, and candidate hits are verified
// against authorizedScopes and re-read from the store before delivery.
package search

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// ErrQueryTextMissing reports a retrieval request that carries no retrieval
// text. Empty text is refused rather than degraded into a filter-only listing.
var ErrQueryTextMissing = errors.New("search: the query carries no retrieval text")

// ErrStoreUnwired reports a retrieval or hydration call made without a backing
// fact reader.
var ErrStoreUnwired = errors.New("search: the store is not wired")

// DefaultLimit is the page bound applied when Query.Limit is non-positive, so
// every retrieval page stays finite.
const DefaultLimit = 20

// Cursor is the opaque continuation token returned by Search for the next page
// of the same query and authorized scope set. The zero cursor requests the
// first page.
type Cursor string

// IndexHit is one derived candidate reference returned by MemoryIndex.Search.
// It carries no authoritative body text.
type IndexHit struct {
	Scope   durable.Scope
	EventID event.EventID
	Score   float64
}

// HydratedHit pairs one authorized, re-read authoritative FactRecord with the
// retrieval score of its candidate hit.
type HydratedHit struct {
	Scope  durable.Scope
	Score  float64
	Record durable.FactRecord
}

// MemoryIndex is the read-write derived retrieval port: Index updates derived
// state after durable commits, and Search returns reference hits bounded to
// authorizedScopes.
type MemoryIndex interface {
	Index(ctx context.Context, scope durable.Scope, fact durable.FactRecord) error
	Search(ctx context.Context, authorizedScopes []durable.Scope, q Query) ([]IndexHit, Cursor, error)
}

// FactPointReader reads one authoritative fact record by scope and identity.
type FactPointReader interface {
	Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error)
}

// Query specifies retrieval text, fusion strategy, pagination cursor, optional
// narrowing filters, and page limit.
type Query struct {
	// Text is the retrieval question. Empty text is refused by Validate.
	Text string
	// Strategy selects the fusion rule. Empty defaults to StrategyHybrid.
	Strategy Strategy
	// Cursor resumes a previous page for the same query terms and scopes.
	Cursor Cursor
	// Scopes optionally narrows authorizedScopes to a subset. It never widens
	// access beyond the authorizedScopes argument passed to Search.
	Scopes []durable.Scope
	// Types restricts hits to the listed frozen event types when non-empty.
	Types []string
	// Since and Until bound event timestamps inclusively when non-zero.
	Since time.Time
	Until time.Time
	// Limit caps hits per page; non-positive values fall back to DefaultLimit.
	Limit int
}

// Validate checks that retrieval text is present and every narrowing scope in
// Scopes is valid.
func (q Query) Validate() error {
	if q.Text == "" {
		return ErrQueryTextMissing
	}
	for _, scope := range q.Scopes {
		if err := scope.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// PageLimit returns Limit when positive, and DefaultLimit otherwise.
func (q Query) PageLimit() int {
	if q.Limit > 0 {
		return q.Limit
	}
	return DefaultLimit
}

// Result holds the ordered reference list returned by Fusion.
type Result struct {
	Refs       []ledger.OriginalRef
	NextCursor Cursor
}

type hitKey struct {
	scope durable.Scope
	id    event.EventID
}

// HydrateAuthorizedHits deduplicates valid candidate hits by (Scope, EventID),
// verifies each hit against authorizedScopes, logs a warning when dropping an
// unauthorized hit, and reads authoritative records through reader.Get.
// Invalid, unauthorized, missing, corrupt, or header-mismatched hits are
// dropped and counted.
func HydrateAuthorizedHits(
	ctx context.Context,
	reader FactPointReader,
	authorizedScopes []durable.Scope,
	hits []IndexHit,
) ([]HydratedHit, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if reader == nil {
		return nil, 0, ErrStoreUnwired
	}

	authorized := make(map[durable.Scope]struct{}, len(authorizedScopes))
	for _, scope := range authorizedScopes {
		if scope.Validate() == nil {
			authorized[scope] = struct{}{}
		}
	}

	hydrated := make([]HydratedHit, 0, len(hits))
	seen := make(map[hitKey]struct{}, len(hits))
	dropped := 0
	for _, hit := range hits {
		if err := ctx.Err(); err != nil {
			return nil, dropped, err
		}
		if hit.Scope.Validate() != nil || hit.EventID == "" {
			dropped++
			continue
		}
		key := hitKey{scope: hit.Scope, id: hit.EventID}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if _, allowed := authorized[hit.Scope]; !allowed {
			dropped++
			slog.Default().WarnContext(ctx, "memory/search: dropped unauthorized index hit",
				"scope", hit.Scope.String(),
				"event_id", string(hit.EventID),
			)
			continue
		}

		rec, ok, err := reader.Get(ctx, hit.Scope, hit.EventID)
		if err != nil {
			if errors.Is(err, durable.ErrArchiveCorrupt) {
				dropped++
				continue
			}
			if errors.Is(err, durable.ErrScopeOwnerMismatch) {
				dropped++
				slog.Default().WarnContext(ctx, "memory/search: dropped unauthorized index hit",
					"scope", hit.Scope.String(),
					"event_id", string(hit.EventID),
				)
				continue
			}
			return nil, dropped, err
		}
		if !ok || rec.Header.Scope != hit.Scope || rec.Header.ID != hit.EventID {
			dropped++
			continue
		}
		hydrated = append(hydrated, HydratedHit{
			Scope:  hit.Scope,
			Score:  hit.Score,
			Record: rec,
		})
	}
	return hydrated, dropped, nil
}
