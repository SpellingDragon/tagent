package memorysearchexample

import (
	"context"
	"strings"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
)

// indexedRef records one derived index reference beside searchable text so
// derivedMemoryIndex never serves authoritative bodies directly.
type indexedRef struct {
	id   event.EventID
	text string
}

// derivedMemoryIndex is a minimal MemoryIndex that records derived references
// per scope and answers candidate hits strictly within authorizedScopes.
type derivedMemoryIndex struct {
	entries map[durable.Scope][]indexedRef
}

// Index records one derived reference for fact under scope.
func (idx *derivedMemoryIndex) Index(ctx context.Context, scope durable.Scope, fact durable.FactRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if idx.entries == nil {
		idx.entries = map[durable.Scope][]indexedRef{}
	}
	idx.entries[scope] = append(idx.entries[scope], indexedRef{
		id:   fact.Header.ID,
		text: strings.ToLower(string(fact.Body)),
	})
	return nil
}

// Search returns candidate IndexHits bounded to authorizedScopes and optionally
// narrowed by q.Scopes.
func (idx *derivedMemoryIndex) Search(ctx context.Context, authorizedScopes []durable.Scope, q search.Query) ([]search.IndexHit, search.Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if err := q.Validate(); err != nil {
		return nil, "", err
	}
	allowed := make(map[durable.Scope]struct{}, len(authorizedScopes))
	for _, scope := range authorizedScopes {
		if scope.Validate() == nil {
			allowed[scope] = struct{}{}
		}
	}
	effective := authorizedScopes
	if len(q.Scopes) > 0 {
		effective = make([]durable.Scope, 0, len(q.Scopes))
		for _, scope := range q.Scopes {
			if _, ok := allowed[scope]; ok {
				effective = append(effective, scope)
			}
		}
	}
	needle := strings.ToLower(q.Text)
	limit := q.PageLimit()
	hits := make([]search.IndexHit, 0, limit)
	for _, scope := range effective {
		for _, item := range idx.entries[scope] {
			if !strings.Contains(item.text, needle) {
				continue
			}
			hits = append(hits, search.IndexHit{
				Scope:   scope,
				EventID: item.id,
				Score:   1.0,
			})
			if len(hits) == limit {
				return hits, "", nil
			}
		}
	}
	return hits, "", nil
}

var _ search.MemoryIndex = (*derivedMemoryIndex)(nil)

// ExampleMemoryIndex indexes committed facts into a derived MemoryIndex,
// queries within authorizedScopes, and re-verifies candidate hits through
// HydrateAuthorizedHits so a forged cross-tenant hit is dropped and counted.
func ExampleMemoryIndex() {
	ctx := context.Background()
	store := durable.GuardFactStore(ledger.NewMemoryFactStore())
	scopeA := durable.Session(event.Address{AgentID: "assistant", SessionID: "session-1"})
	scopeB := durable.Session(event.Address{AgentID: "other", SessionID: "session-2"})

	bodyA := []byte(`{"text":"hello authorized"}`)
	if _, err := store.AppendCommitted(ctx, scopeA, durable.FactRecord{
		Header: durable.FactHeader{ID: "event-1", Scope: scopeA, Type: "example.fact", BodyLen: int64(len(bodyA))},
		Body:   bodyA,
	}); err != nil {
		return
	}
	bodyB := []byte(`{"text":"hello forbidden"}`)
	if _, err := store.AppendCommitted(ctx, scopeB, durable.FactRecord{
		Header: durable.FactHeader{ID: "event-2", Scope: scopeB, Type: "example.fact", BodyLen: int64(len(bodyB))},
		Body:   bodyB,
	}); err != nil {
		return
	}

	recA, ok, err := store.Get(ctx, scopeA, "event-1")
	if err != nil || !ok {
		return
	}
	index := &derivedMemoryIndex{}
	if err := index.Index(ctx, scopeA, recA); err != nil {
		return
	}

	authorized := []durable.Scope{scopeA}
	hits, _, err := index.Search(ctx, authorized, search.Query{
		Text:     "hello",
		Strategy: search.StrategyHybrid,
		Limit:    5,
	})
	if err != nil {
		return
	}
	candidates := append(hits, search.IndexHit{Scope: scopeB, EventID: "event-2", Score: 1.0})
	hydrated, dropped, err := search.HydrateAuthorizedHits(ctx, store, authorized, candidates)
	if err != nil || len(hydrated) != 1 || dropped != 1 {
		return
	}
	_ = hydrated[0].Record.Header.ID
}
