// The retrieval over a single-layer FactStore: one scan of the authorized
// durable scopes reads each candidate body once and decodes it once into both
// the keyword match and the candidate text the vector leg places, then the
// fusion port merges both legs into the one ordered reference set the page is
// cut from. A hit stays a reference and the text behind it stays in the fact
// store, read through the scope that authorizes it.
package search

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// ErrCursorUnbound reports a continuation cursor that does not bind to the
// query carrying it: a malformed token, or a token minted for another
// retrieval text or another filter set. A cursor is bound to its query and is
// refused by name when it arrives under different terms.
var ErrCursorUnbound = errors.New("search: continuation cursor does not bind to this query")

// ErrScopeUnresolvable reports a query authorized by partition names on a
// store that cannot list its scopes, so no durable Scope can be resolved for
// those names and the read is refused by name instead of widened.
var ErrScopeUnresolvable = errors.New("search: partition authorization cannot be resolved to durable scopes")

// ErrStoreUnwired reports a searcher built beside no fact reader, so no scope
// could be read at all.
var ErrStoreUnwired = errors.New("search: the store is not wired")

// cursorToken is the decoded form of one continuation cursor: the result
// position the next page resumes at and the query binding the token was minted
// under.
type cursorToken struct {
	Offset int    `json:"offset"`
	Sig    string `json:"sig"`
}

const defaultMaxCachedVectors = 1024

// vectorCacheEntry holds one cached candidate embedding beside its event
// identity, its durable scope, its candidate text SHA-256 digest and the search
// epoch that last admitted or reused it.
type vectorCacheEntry struct {
	key       event.EventID
	scope     durable.Scope
	digest    [32]byte
	vector    []float32
	probation bool
	lastEpoch uint64
}

// seenEntry records the last search epoch a candidate key was observed missing
// the vector cache, so a later epoch can tell a repeated candidate from a
// one-time scan item.
type seenEntry struct {
	key   event.EventID
	epoch uint64
}

// scanResistantVectorCache maintains derived candidate embeddings under an
// entry cap, split into a protected working set and one probation probe slot.
// A scan miss never evicts a protected entry: while capacity is available the
// first candidates fill the protected segment and the probe slot, and once full
// only a probe entry observed cold in the current search epoch can be replaced
// by a candidate already seen in an earlier search epoch. The durable store
// stays the sole truth of event presence and text; this cache holds derived
// vectors keyed by live event identity and current text digest.
type scanResistantVectorCache struct {
	maxEntries   int
	protectedCap int
	order        *list.List
	items        map[event.EventID]*list.Element
	protected    int
	probation    int
	seen         map[event.EventID]*list.Element
	seenOrder    *list.List
	epoch        uint64
}

// newScanResistantVectorCache creates an empty bounded cache with maxEntries
// capacity, falling back to defaultMaxCachedVectors when maxEntries is
// non-positive.
func newScanResistantVectorCache(maxEntries int) *scanResistantVectorCache {
	if maxEntries <= 0 {
		maxEntries = defaultMaxCachedVectors
	}
	cache := &scanResistantVectorCache{
		order:     list.New(),
		items:     map[event.EventID]*list.Element{},
		seen:      map[event.EventID]*list.Element{},
		seenOrder: list.New(),
	}
	cache.setMaxEntries(maxEntries)
	return cache
}

// setMaxEntries updates the cache capacity and trims entries beyond the new
// bound, reshaping the protected and probation counts to the new capacity.
func (c *scanResistantVectorCache) setMaxEntries(maxEntries int) {
	if maxEntries <= 0 {
		maxEntries = defaultMaxCachedVectors
	}
	c.maxEntries = maxEntries
	if maxEntries > 1 {
		c.protectedCap = maxEntries - 1
	} else {
		c.protectedCap = 0
	}
	c.trim()
}

// beginSearch advances the cache epoch at the start of one retrieval.
func (c *scanResistantVectorCache) beginSearch() {
	c.epoch++
}

// size reports how many vector entries the cache currently holds.
func (c *scanResistantVectorCache) size() int {
	return len(c.items)
}

// snapshot returns a copy of the cached entries ordered from the most to the
// least recently used.
func (c *scanResistantVectorCache) snapshot() []vectorCacheEntry {
	out := make([]vectorCacheEntry, 0, len(c.items))
	for elem := c.order.Front(); elem != nil; elem = elem.Next() {
		out = append(out, *elem.Value.(*vectorCacheEntry))
	}
	return out
}

// get returns a copy of the cached embedding for key when its text digest
// matches, recording the current search epoch on the entry. A mismatched digest
// removes the stale entry and reports a miss.
func (c *scanResistantVectorCache) get(key event.EventID, digest [32]byte) ([]float32, bool) {
	elem, held := c.items[key]
	if !held {
		return nil, false
	}
	entry := elem.Value.(*vectorCacheEntry)
	if entry.digest != digest {
		c.removeElement(elem)
		return nil, false
	}
	entry.lastEpoch = c.epoch
	c.order.MoveToFront(elem)
	if entry.probation && c.protected < c.protectedCap {
		entry.probation = false
		c.probation--
		c.protected++
	}
	return append([]float32(nil), entry.vector...), true
}

// observeMiss records that key missed the cache in the current search epoch and
// reports whether the key had already been seen in an earlier search epoch.
func (c *scanResistantVectorCache) observeMiss(key event.EventID) bool {
	eligible := false
	if elem, held := c.seen[key]; held {
		seen := elem.Value.(*seenEntry)
		eligible = seen.epoch < c.epoch
		seen.epoch = c.epoch
		c.seenOrder.MoveToBack(elem)
	} else {
		elem = c.seenOrder.PushBack(&seenEntry{key: key, epoch: c.epoch})
		c.seen[key] = elem
	}
	for c.seenOrder.Len() > c.maxEntries {
		front := c.seenOrder.Front()
		if front == nil {
			return eligible
		}
		old := front.Value.(*seenEntry)
		c.seenOrder.Remove(front)
		delete(c.seen, old.key)
	}
	return eligible
}

// put inserts or refreshes key under scope, digest and vector. While capacity
// is available a candidate is admitted; once full, a candidate observed in an
// earlier search epoch can replace only a cold probation probe slot, so a
// sequential scan over more candidates than capacity leaves the protected
// working set intact.
func (c *scanResistantVectorCache) put(key event.EventID, scope durable.Scope, digest [32]byte, vector []float32, eligible bool) bool {
	if len(vector) == 0 || c.maxEntries <= 0 {
		return false
	}
	copied := append([]float32(nil), vector...)
	if elem, held := c.items[key]; held {
		entry := elem.Value.(*vectorCacheEntry)
		entry.scope = scope
		entry.digest = digest
		entry.vector = copied
		entry.lastEpoch = c.epoch
		c.order.MoveToFront(elem)
		return true
	}
	if c.order.Len() < c.maxEntries {
		entry := &vectorCacheEntry{
			key:       key,
			scope:     scope,
			digest:    digest,
			vector:    copied,
			probation: c.protected >= c.protectedCap,
			lastEpoch: c.epoch,
		}
		c.insert(entry)
		c.forgetSeen(key)
		return true
	}
	if !eligible {
		return false
	}
	var probationElem *list.Element
	for elem := c.order.Back(); elem != nil; elem = elem.Prev() {
		if elem.Value.(*vectorCacheEntry).probation {
			probationElem = elem
			break
		}
	}
	if probationElem == nil {
		return false
	}
	if probationElem.Value.(*vectorCacheEntry).lastEpoch >= c.epoch {
		return false
	}
	c.removeElement(probationElem)
	c.insert(&vectorCacheEntry{
		key:       key,
		scope:     scope,
		digest:    digest,
		vector:    copied,
		probation: true,
		lastEpoch: c.epoch,
	})
	c.forgetSeen(key)
	return true
}

// remove deletes key from the cached entries and the observed-miss set.
func (c *scanResistantVectorCache) remove(key event.EventID) {
	if elem, held := c.items[key]; held {
		c.removeElement(elem)
	}
	c.forgetSeen(key)
}

// insert adds one entry at the front of the recency list and updates segment
// counts.
func (c *scanResistantVectorCache) insert(entry *vectorCacheEntry) {
	elem := c.order.PushFront(entry)
	c.items[entry.key] = elem
	if entry.probation {
		c.probation++
	} else {
		c.protected++
	}
}

// removeElement removes one entry element from the list and map and updates
// segment counts.
func (c *scanResistantVectorCache) removeElement(elem *list.Element) {
	entry := elem.Value.(*vectorCacheEntry)
	c.order.Remove(elem)
	delete(c.items, entry.key)
	if entry.probation {
		c.probation--
	} else {
		c.protected--
	}
}

// forgetSeen drops key from the bounded observed-miss set when present.
func (c *scanResistantVectorCache) forgetSeen(key event.EventID) {
	if elem, held := c.seen[key]; held {
		seen := elem.Value.(*seenEntry)
		c.seenOrder.Remove(elem)
		delete(c.seen, seen.key)
	}
}

// trim enforces the capacity bound, the protected and probation segment caps
// and the bounded observed-miss set.
func (c *scanResistantVectorCache) trim() {
	for c.order.Len() > c.maxEntries {
		back := c.order.Back()
		if back == nil {
			break
		}
		c.removeElement(back)
	}
	for c.protected > c.protectedCap {
		var victim *list.Element
		for elem := c.order.Back(); elem != nil; elem = elem.Prev() {
			if !elem.Value.(*vectorCacheEntry).probation {
				victim = elem
				break
			}
		}
		if victim == nil {
			break
		}
		if c.probation >= 1 {
			var probationVictim *list.Element
			for elem := c.order.Back(); elem != nil; elem = elem.Prev() {
				if elem.Value.(*vectorCacheEntry).probation {
					probationVictim = elem
					break
				}
			}
			if probationVictim != nil {
				c.removeElement(probationVictim)
				continue
			}
		}
		victim.Value.(*vectorCacheEntry).probation = true
		c.protected--
		c.probation++
	}
	for c.probation > 1 {
		var probationVictim *list.Element
		for elem := c.order.Back(); elem != nil; elem = elem.Prev() {
			if elem.Value.(*vectorCacheEntry).probation {
				probationVictim = elem
				break
			}
		}
		if probationVictim == nil {
			break
		}
		c.removeElement(probationVictim)
	}
	for c.seenOrder.Len() > c.maxEntries {
		front := c.seenOrder.Front()
		if front == nil {
			break
		}
		old := front.Value.(*seenEntry)
		c.seenOrder.Remove(front)
		delete(c.seen, old.key)
	}
}

// StoreSearcher is the Searcher over a single-layer fact reader: one Scan per
// authorized durable Scope answers the candidate records with their bodies, each
// candidate body is decoded once into the keyword match and the candidate text,
// and the embedder's derived candidate vectors are kept in the bounded
// scan-resistant cache by live event identity and text digest. A searcher
// beside no embedder answers through the keyword leg alone, which is the
// byte-identical fallback the hybrid contract states.
//
// Both leg bounds are the one page bound of this package and the fusion runs
// under its canonical rank constant: the retrieval rules are the mechanism's
// own, so no deployment tunes them through a searcher.
type StoreSearcher struct {
	store       durable.FactReader
	embedder    memory.Embedder
	fusion      Fusion
	vectorTopK  int
	keywordTopK int
	mu          sync.Mutex
	vectors     *scanResistantVectorCache
}

// NewStoreSearcher returns a searcher over the single-layer fact reader store.
// embedder may name nothing, and then the vector leg is empty for every query.
// fusion may name nothing, and then the reciprocal rank fusion under
// RRFRankConstant answers. Both leg bounds are DefaultLimit.
func NewStoreSearcher(store durable.FactReader, embedder memory.Embedder, fusion Fusion) *StoreSearcher {
	if fusion == nil {
		fusion = NewRRFFusion()
	}
	return &StoreSearcher{
		store:       store,
		embedder:    embedder,
		fusion:      fusion,
		vectorTopK:  DefaultLimit,
		keywordTopK: DefaultLimit,
		vectors:     newScanResistantVectorCache(defaultMaxCachedVectors),
	}
}

var _ Searcher = (*StoreSearcher)(nil)

// SetMaxCachedVectors updates the bounded vector cache capacity of the searcher
// and trims entries beyond the new bound.
func (s *StoreSearcher) SetMaxCachedVectors(maxEntries int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureVectorCacheLocked()
	s.vectors.setMaxEntries(maxEntries)
}

// ensureVectorCacheLocked initializes the bounded vector cache when accessed on
// a zero-initialized searcher.
func (s *StoreSearcher) ensureVectorCacheLocked() {
	if s.vectors == nil {
		s.vectors = newScanResistantVectorCache(defaultMaxCachedVectors)
	}
}

// beginSearch advances the vector cache search epoch.
func (s *StoreSearcher) beginSearch() {
	s.mu.Lock()
	s.ensureVectorCacheLocked()
	s.vectors.beginSearch()
	s.mu.Unlock()
}

// searchCandidate is one decoded candidate fact: the reference the query
// answers and the summary and text the keyword and vector legs match beside the
// scope that authorized its read.
type searchCandidate struct {
	ref       ledger.OriginalRef
	key       event.EventID
	scope     durable.Scope
	scopeKey  string
	summary   string
	text      string
	timestamp int64
}

// Search returns the reference set of q, ranked by the retrieval rule the
// query runs under and cut to the page the query asks for.
func (s *StoreSearcher) Search(ctx context.Context, q Query) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := q.Validate(); err != nil {
		return Result{}, err
	}
	if s.store == nil {
		return Result{}, ErrStoreUnwired
	}
	strategy := q.Strategy
	if strategy == "" {
		strategy = StrategyHybrid
	}
	offset := 0
	if q.Cursor != "" {
		resumed, err := s.decodeCursor(q)
		if err != nil {
			return Result{}, err
		}
		offset = resumed
	}
	if strategy != StrategyHybrid && strategy != StrategyKeywordOnly {
		return s.fusion.Fuse(ctx, strategy, nil, nil)
	}
	scopes, err := s.authorizedScopes(ctx, q)
	if err != nil {
		return Result{}, err
	}
	if len(scopes) == 0 {
		return Result{Refs: []ledger.OriginalRef{}}, nil
	}
	s.beginSearch()
	if err := s.pruneWithdrawnVectors(ctx, scopes); err != nil {
		return Result{}, err
	}
	candidates, err := s.readCandidates(ctx, q, scopes)
	if err != nil {
		return Result{}, err
	}
	keyword := s.keywordLeg(q, candidates)
	vector, err := s.vectorLeg(ctx, q, strategy, candidates)
	if err != nil {
		return Result{}, err
	}
	fused, err := s.fusion.Fuse(ctx, strategy, vector, keyword)
	if err != nil {
		return Result{}, err
	}
	return s.page(fused.Refs, offset, q), nil
}

// authorizedScopes resolves the exact durable scopes the query may read from
// its explicit Scopes and its partition names. Partition names resolve against
// the store's ScopeLister to the session scopes whose owning agent maps to an
// authorized partition; a store that cannot list scopes refuses partition
// authorization by name instead of widening the read.
func (s *StoreSearcher) authorizedScopes(ctx context.Context, q Query) ([]durable.Scope, error) {
	resolved := map[string]durable.Scope{}
	add := func(scope durable.Scope) error {
		if err := scope.Validate(); err != nil {
			return err
		}
		key := scope.String()
		if _, held := resolved[key]; !held {
			resolved[key] = scope
		}
		return nil
	}
	for _, scope := range q.Scopes {
		if err := add(scope); err != nil {
			return nil, err
		}
	}
	granted := map[int]bool{}
	for _, name := range q.Partitions {
		if name == "" {
			continue
		}
		granted[memory.PartitionIDFromName(name)] = true
	}
	if len(granted) > 0 {
		lister, ok := s.store.(ledger.ScopeLister)
		if !ok {
			return nil, ErrScopeUnresolvable
		}
		listed, err := lister.ListScopes(ctx)
		if err != nil {
			return nil, err
		}
		for _, scope := range listed {
			addr, session := scope.Address()
			if !session {
				continue
			}
			if !granted[memory.PartitionIDFromName(string(addr.AgentID))] {
				continue
			}
			if err := add(scope); err != nil {
				return nil, err
			}
		}
	}
	scopes := make([]durable.Scope, 0, len(resolved))
	for _, scope := range resolved {
		scopes = append(scopes, scope)
	}
	sort.Slice(scopes, func(i, j int) bool {
		return scopes[i].String() < scopes[j].String()
	})
	return scopes, nil
}

// readCandidates scans each authorized scope once with the query filters, reads
// each matched record body, decodes it once and answers the candidates ordered
// newest first by (Timestamp, Key). Records that do not decode to an event body
// of their scope take no part in retrieval and drop any cached vector under
// their identity.
func (s *StoreSearcher) readCandidates(ctx context.Context, q Query, scopes []durable.Scope) ([]searchCandidate, error) {
	typeSet := make(map[string]struct{}, len(q.Types))
	for _, typ := range q.Types {
		typeSet[typ] = struct{}{}
	}
	candidates := make([]searchCandidate, 0)
	var invalid []event.EventID
	for _, scope := range scopes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		records, err := s.store.Scan(ctx, durable.ScanQuery{
			Scope: scope,
			Types: append([]string(nil), q.Types...),
			Since: q.Since,
			Until: q.Until,
		})
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			body, decodeErr := memory.DecodeEventBody(record.Body)
			if decodeErr != nil || body.Key != record.Header.ID {
				invalid = append(invalid, record.Header.ID)
				continue
			}
			if err := scope.Matches(body.Owner); err != nil {
				invalid = append(invalid, record.Header.ID)
				continue
			}
			if event.CompressionMechanism(body.Type) {
				continue
			}
			if len(typeSet) > 0 {
				if _, admitted := typeSet[body.Type]; !admitted {
					continue
				}
			}
			eventTime := time.UnixMilli(body.Timestamp)
			if !q.Since.IsZero() && eventTime.Before(q.Since) {
				continue
			}
			if !q.Until.IsZero() && eventTime.After(q.Until) {
				continue
			}
			summary := body.Meta[event.MetaKeyEventSummary]
			text := body.Message.Content
			if text == "" {
				text = summary
			}
			ref := body.Ref()
			candidates = append(candidates, searchCandidate{
				ref:       ref,
				key:       ref.Key,
				scope:     scope,
				scopeKey:  scope.String(),
				summary:   summary,
				text:      text,
				timestamp: body.Timestamp,
			})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.timestamp != b.timestamp {
			return a.timestamp > b.timestamp
		}
		if a.key != b.key {
			return a.key > b.key
		}
		return a.scopeKey < b.scopeKey
	})
	seen := make(map[event.EventID]struct{}, len(candidates))
	unique := make([]searchCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if _, dup := seen[candidate.key]; dup {
			continue
		}
		seen[candidate.key] = struct{}{}
		unique = append(unique, candidate)
	}
	if len(invalid) > 0 {
		s.mu.Lock()
		if s.vectors != nil {
			for _, key := range invalid {
				s.vectors.remove(key)
			}
		}
		s.mu.Unlock()
	}
	return unique, nil
}

// keywordLeg answers the keyword leg from the decoded candidates in their
// processing order, bounded by the mechanism leg bound.
func (s *StoreSearcher) keywordLeg(q Query, candidates []searchCandidate) []ledger.OriginalRef {
	queryFold := strings.ToLower(q.Text)
	keyword := make([]ledger.OriginalRef, 0, len(candidates))
	for _, candidate := range candidates {
		if s.keywordTopK > 0 && len(keyword) >= s.keywordTopK {
			break
		}
		if matchesKeyword(queryFold, candidate.summary, candidate.text, true) {
			keyword = append(keyword, candidate.ref)
		}
	}
	return keyword
}

// vectorLeg answers the vector leg of a hybrid query: the query text is
// embedded once, each candidate text is scored against the cached or freshly
// computed vector, and an embedder failure drops the failed candidate from this
// leg without caching a placeholder vector.
func (s *StoreSearcher) vectorLeg(ctx context.Context, q Query, strategy Strategy, candidates []searchCandidate) ([]ledger.OriginalRef, error) {
	if strategy != StrategyHybrid || s.embedder == nil || len(candidates) == 0 {
		return nil, nil
	}
	queryVector, err := s.embedder.Embed(ctx, q.Text)
	if err != nil || len(queryVector) == 0 {
		return nil, nil
	}
	type scoredHit struct {
		ref   ledger.OriginalRef
		key   event.EventID
		score float64
	}
	hits := make([]scoredHit, 0, len(candidates))
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		digest := sha256.Sum256([]byte(candidate.text))
		vector, cached := s.cachedVector(candidate.key, digest)
		if !cached {
			eligible := s.observeMiss(candidate.key)
			computed, embedErr := s.embedder.Embed(ctx, candidate.text)
			if embedErr != nil || len(computed) == 0 {
				continue
			}
			s.storeVector(candidate.key, candidate.scope, digest, computed, eligible)
			vector = computed
		}
		score := cosine(queryVector, vector)
		if score <= 0 {
			continue
		}
		hits = append(hits, scoredHit{ref: candidate.ref, key: candidate.key, score: score})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].key > hits[j].key
	})
	vector := make([]ledger.OriginalRef, 0, len(hits))
	for _, hit := range hits {
		vector = append(vector, hit.ref)
	}
	if s.vectorTopK > 0 && len(vector) > s.vectorTopK {
		vector = vector[:s.vectorTopK]
	}
	return vector, nil
}

// pruneWithdrawnVectors drops cached embeddings of authorized events the store
// does not hold, probing each cached key through the zero-limit byte-range read
// so no body byte is read or decoded.
func (s *StoreSearcher) pruneWithdrawnVectors(ctx context.Context, scopes []durable.Scope) error {
	if s.store == nil {
		return nil
	}
	authorized := make(map[string]bool, len(scopes))
	for _, scope := range scopes {
		authorized[scope.String()] = true
	}
	s.mu.Lock()
	if s.vectors == nil || s.vectors.size() == 0 {
		s.mu.Unlock()
		return nil
	}
	entries := s.vectors.snapshot()
	s.mu.Unlock()
	var withdrawn []event.EventID
	for _, entry := range entries {
		if !authorized[entry.scope.String()] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, _, held, err := s.store.ReadSlice(ctx, entry.scope, entry.key, 0, 0)
		if err != nil {
			return err
		}
		if !held {
			withdrawn = append(withdrawn, entry.key)
		}
	}
	if len(withdrawn) == 0 {
		return nil
	}
	s.mu.Lock()
	if s.vectors != nil {
		for _, key := range withdrawn {
			s.vectors.remove(key)
		}
	}
	s.mu.Unlock()
	return nil
}

// cachedVector returns a copy of the cached embedding of key when its text
// digest matches.
func (s *StoreSearcher) cachedVector(key event.EventID, digest [32]byte) ([]float32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vectors == nil {
		return nil, false
	}
	return s.vectors.get(key, digest)
}

// observeMiss records one candidate miss in the current search epoch and
// reports whether it had already been observed in an earlier epoch.
func (s *StoreSearcher) observeMiss(key event.EventID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureVectorCacheLocked()
	return s.vectors.observeMiss(key)
}

// storeVector caches a defensive copy of vector under key, scope and text
// digest inside the bounded scan-resistant cache.
func (s *StoreSearcher) storeVector(key event.EventID, scope durable.Scope, digest [32]byte, vector []float32, eligible bool) {
	copied := append([]float32(nil), vector...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureVectorCacheLocked()
	s.vectors.put(key, scope, digest, copied, eligible)
}

// matchesKeyword reports whether the case-folded query substring appears in the
// candidate summary or decoded text.
func matchesKeyword(queryFold, summary, candidateText string, hasCandidateText bool) bool {
	if queryFold == "" {
		return true
	}
	if strings.Contains(strings.ToLower(summary), queryFold) {
		return true
	}
	return hasCandidateText && strings.Contains(strings.ToLower(candidateText), queryFold)
}

// page cuts one page out of the fused set: the page bound of the query, the
// result position a continuation cursor names, and the continuation token for
// the page after this one. The zero NextCursor means this is the last page, so
// a cursor is handed out only while references remain behind the page.
func (s *StoreSearcher) page(refs []ledger.OriginalRef, offset int, q Query) Result {
	limit := q.PageLimit()
	if offset >= len(refs) {
		return Result{Refs: []ledger.OriginalRef{}}
	}
	end := offset + limit
	next := Cursor("")
	if end < len(refs) {
		next = encodeCursor(cursorToken{Offset: end, Sig: s.signature(q)})
	} else {
		end = len(refs)
	}
	page := make([]ledger.OriginalRef, end-offset)
	copy(page, refs[offset:end])
	return Result{Refs: page, NextCursor: next}
}

// signature binds a continuation cursor to the query that minted it: the
// retrieval text, the strategy, the partition and scope grants and the type
// filters and time window, so a cursor can only resume the retrieval it belongs
// to.
func (s *StoreSearcher) signature(q Query) string {
	partitions := append([]string(nil), q.Partitions...)
	sort.Strings(partitions)
	scopes := make([]string, 0, len(q.Scopes))
	for _, scope := range q.Scopes {
		scopes = append(scopes, scope.String())
	}
	sort.Strings(scopes)
	types := append([]string(nil), q.Types...)
	sort.Strings(types)
	parts := []string{
		q.Text,
		string(q.Strategy),
		strings.Join(partitions, ","),
		strings.Join(scopes, ","),
		strings.Join(types, ","),
		strconv.FormatInt(q.Since.UnixMilli(), 10),
		strconv.FormatInt(q.Until.UnixMilli(), 10),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// decodeCursor decodes the continuation cursor of q and returns the result
// position it resumes at. A token that does not decode, carries a negative
// position or does not bind to this query is refused by name with
// ErrCursorUnbound.
func (s *StoreSearcher) decodeCursor(q Query) (int, error) {
	payload, err := base64.RawURLEncoding.DecodeString(string(q.Cursor))
	if err != nil {
		return 0, ErrCursorUnbound
	}
	var token cursorToken
	if err := json.Unmarshal(payload, &token); err != nil {
		return 0, ErrCursorUnbound
	}
	if token.Offset < 0 || token.Sig != s.signature(q) {
		return 0, ErrCursorUnbound
	}
	return token.Offset, nil
}

// encodeCursor encodes one continuation token into the opaque cursor a page
// hands out.
func encodeCursor(token cursorToken) Cursor {
	payload, err := json.Marshal(token)
	if err != nil {
		return ""
	}
	return Cursor(base64.RawURLEncoding.EncodeToString(payload))
}

// cosine returns the cosine similarity of two vectors, or zero for vectors of
// different widths or with no magnitude, so a malformed vector contributes
// nothing rather than a spurious score.
func cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	dot, normA, normB := float64(0), float64(0), float64(0)
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		normA += float64(a[i]) * float64(a[i])
		normB += float64(b[i]) * float64(b[i])
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}
