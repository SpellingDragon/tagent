// 契约: docs/wiki/memory/memory-architecture.md#read-paths
//
// The retrieval over a real store: both legs of one query read through the
// durable QueryEvents face, the keyword leg matches the query
// text and the vector leg recalls the text an embedding places near it, and the
// fusion port merges them into the one ordered reference set the page is cut
// from. A hit stays a reference and the text behind it stays in the original
// store, read byte for byte through the scoped path.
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

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// ErrCursorUnbound reports a continuation cursor that does not bind to the
// query carrying it: a malformed token, or a token minted for another
// retrieval text or another filter set. A cursor is bound to its query and is
// refused by name when it arrives under different terms.
var ErrCursorUnbound = errors.New("search: continuation cursor does not bind to this query")

// ReferenceSource is the query face a retrieval reads through: the event
// references a QueryOptions matches, and the original reference of any readable
// event key. Both legs of a query read through it, so the consumption order of
// the read face holds for the vector leg as well.
//
// The redline list (3 rules):
// MUST return the matching set filtered, totally ordered by (Timestamp, Key), deduplicated by event key and paged by Offset and Limit.
// MUST return identical sequences for two identical queries over identical state.
// MUST NOT expose query internals or add a public body-read method; query-time candidate text stays on the internal candidateTextSource seam.
type ReferenceSource interface {
	// QueryEvents returns the references matching opts: the matching set
	// filtered, totally ordered by (Timestamp, Key) under the named direction,
	// deduplicated by event key and then paged by Offset and Limit. Two
	// identical queries over identical state return identical sequences,
	// whatever the order the events were recorded in.
	QueryEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error)

	// Reference returns the original reference of key, and reports whether the
	// durable source holds a readable one.
	Reference(key event.EventID) (ledger.OriginalRef, bool)
}

// cursorToken is the decoded form of one continuation cursor: the result
// position the next page resumes at and the query binding the token was minted
// under.
type cursorToken struct {
	Offset int    `json:"offset"`
	Sig    string `json:"sig"`
}

const defaultMaxCachedVectors = 1024

// vectorCacheEntry holds one cached candidate embedding beside its event identity
// and candidate text SHA-256 digest inside the LRU list.
type vectorCacheEntry struct {
	key    event.EventID
	digest [32]byte
	vector []float32
}

// boundedVectorLRU maintains derived candidate embeddings under an entry cap
// ordered from most-recently-used at the front to least-recently-used at the
// back; the durable source remains the sole truth of event presence and text.
type boundedVectorLRU struct {
	maxEntries int
	order      *list.List
	items      map[event.EventID]*list.Element
}

// newBoundedVectorLRU creates an empty bounded LRU with maxEntries capacity,
// falling back to defaultMaxCachedVectors when maxEntries is non-positive.
func newBoundedVectorLRU(maxEntries int) *boundedVectorLRU {
	if maxEntries <= 0 {
		maxEntries = defaultMaxCachedVectors
	}
	return &boundedVectorLRU{
		maxEntries: maxEntries,
		order:      list.New(),
		items:      map[event.EventID]*list.Element{},
	}
}

// setMaxEntries updates the LRU capacity and evicts oldest entries when the
// cache exceeds the new cap.
func (c *boundedVectorLRU) setMaxEntries(maxEntries int) {
	if maxEntries <= 0 {
		maxEntries = defaultMaxCachedVectors
	}
	c.maxEntries = maxEntries
	c.trim()
}

// get returns a copy of the cached embedding for key when its text digest
// matches, promoting the entry to the front; a mismatched digest removes the
// stale entry and reports a miss.
func (c *boundedVectorLRU) get(key event.EventID, digest [32]byte) ([]float32, bool) {
	elem, held := c.items[key]
	if !held {
		return nil, false
	}
	entry := elem.Value.(*vectorCacheEntry)
	if entry.digest != digest {
		c.removeElement(elem)
		return nil, false
	}
	c.order.MoveToFront(elem)
	return append([]float32(nil), entry.vector...), true
}

// put inserts or refreshes key at the front of the LRU and evicts the least
// recently used tail entries when the entry count exceeds maxEntries.
func (c *boundedVectorLRU) put(key event.EventID, digest [32]byte, vector []float32) {
	if len(vector) == 0 || c.maxEntries <= 0 {
		return
	}
	copied := append([]float32(nil), vector...)
	if elem, held := c.items[key]; held {
		entry := elem.Value.(*vectorCacheEntry)
		entry.digest = digest
		entry.vector = copied
		c.order.MoveToFront(elem)
	} else {
		elem = c.order.PushFront(&vectorCacheEntry{
			key:    key,
			digest: digest,
			vector: copied,
		})
		c.items[key] = elem
	}
	c.trim()
}

// remove deletes key from both the map and the recency list when present.
func (c *boundedVectorLRU) remove(key event.EventID) {
	if elem, held := c.items[key]; held {
		c.removeElement(elem)
	}
}

// keys returns a snapshot of all currently cached event keys.
func (c *boundedVectorLRU) keys() []event.EventID {
	out := make([]event.EventID, 0, len(c.items))
	for key := range c.items {
		out = append(out, key)
	}
	return out
}

// trim evicts tail entries while len(items) exceeds maxEntries.
func (c *boundedVectorLRU) trim() {
	for c.order.Len() > c.maxEntries {
		back := c.order.Back()
		if back == nil {
			return
		}
		c.removeElement(back)
	}
}

// removeElement removes elem from both order and items.
func (c *boundedVectorLRU) removeElement(elem *list.Element) {
	entry := elem.Value.(*vectorCacheEntry)
	c.order.Remove(elem)
	delete(c.items, entry.key)
}

// StoreSearcher is the Searcher over a real store: the durable query source
// both legs read through and the embedder whose candidate vectors are cached in
// memory by live event identity and text digest. A searcher beside no embedder
// answers through the keyword leg alone, which is the byte-identical fallback
// the hybrid contract states.
//
// Both leg bounds are the one page bound of this package and the fusion runs
// under its canonical rank constant: the retrieval rules are the mechanism's
// own, so no deployment tunes them through a searcher.
type StoreSearcher struct {
	source      ReferenceSource
	embedder    memory.Embedder
	fusion      Fusion
	vectorTopK  int
	keywordTopK int
	mu          sync.Mutex
	vectors     *boundedVectorLRU
}

// NewStoreSearcher returns a searcher over source. embedder may name nothing,
// and then the vector leg is empty for every query; both leg bounds are
// DefaultLimit and the fusion behind the searcher is the reciprocal rank fusion
// of this package under RRFRankConstant.
func NewStoreSearcher(source ReferenceSource, embedder memory.Embedder) *StoreSearcher {
	return &StoreSearcher{
		source:      source,
		embedder:    embedder,
		fusion:      NewRRFFusion(),
		vectorTopK:  DefaultLimit,
		keywordTopK: DefaultLimit,
		vectors:     newBoundedVectorLRU(defaultMaxCachedVectors),
	}
}

var _ Searcher = (*StoreSearcher)(nil)

// setMaxCachedVectors updates the bounded LRU capacity of the searcher and
// evicts oldest entries if the current size exceeds the new cap.
func (s *StoreSearcher) setMaxCachedVectors(maxEntries int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureVectorCacheLocked()
	s.vectors.setMaxEntries(maxEntries)
}

// ensureVectorCacheLocked initializes the bounded LRU when accessed on a
// zero-initialized searcher.
func (s *StoreSearcher) ensureVectorCacheLocked() {
	if s.vectors == nil {
		s.vectors = newBoundedVectorLRU(defaultMaxCachedVectors)
	}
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
	s.pruneWithdrawnVectors()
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

	partitions := partitionIDsOf(q.Partitions)
	var (
		vector  []ledger.OriginalRef
		keyword []ledger.OriginalRef
		err     error
	)
	if strategy == StrategyHybrid && s.embedder != nil && len(partitions) > 0 {
		queryVector, embedErr := s.embedder.Embed(ctx, q.Text)
		if embedErr == nil && len(queryVector) > 0 {
			vector, keyword, err = s.searchSinglePass(ctx, q, partitions, queryVector)
		} else {
			keyword, err = s.keywordOnlyScan(ctx, q, partitions)
		}
	} else {
		keyword, err = s.keywordOnlyScan(ctx, q, partitions)
	}
	if err != nil {
		return Result{}, err
	}
	fused, err := s.fusion.Fuse(ctx, strategy, vector, keyword)
	if err != nil {
		return Result{}, err
	}
	return s.page(fused.Refs, offset, q), nil
}

// keywordOnlyScan queries the authorized partition set once with keyword
// pushdown and resolves live original references.
func (s *StoreSearcher) keywordOnlyScan(ctx context.Context, q Query, partitions []int) ([]ledger.OriginalRef, error) {
	opts := q.QueryOptions()
	opts.PartitionIDs = partitions
	opts.Limit = s.keywordTopK
	refs, err := s.source.QueryEvents(ctx, opts)
	if err != nil {
		return nil, err
	}
	return s.referencesOf(refs), nil
}

// candidateTextSource supplies the original text of one event key on demand.
type candidateTextSource interface {
	Text(event.EventID) (string, bool)
}

// pruneWithdrawnVectors drops cached embeddings whose event identity is absent
// from the durable source, keeping the derived LRU bounded to live refs.
func (s *StoreSearcher) pruneWithdrawnVectors() {
	if s.source == nil {
		return
	}
	s.mu.Lock()
	if s.vectors == nil || len(s.vectors.items) == 0 {
		s.mu.Unlock()
		return
	}
	keys := s.vectors.keys()
	s.mu.Unlock()

	var withdrawn []event.EventID
	for _, key := range keys {
		if _, held := s.source.Reference(key); !held {
			withdrawn = append(withdrawn, key)
		}
	}
	if len(withdrawn) == 0 {
		return
	}
	s.mu.Lock()
	if s.vectors != nil {
		for _, key := range withdrawn {
			s.vectors.remove(key)
		}
	}
	s.mu.Unlock()
}

// cachedVector returns a copy of the cached embedding of key when its text
// digest matches, refreshing its LRU position.
func (s *StoreSearcher) cachedVector(key event.EventID, digest [32]byte) ([]float32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vectors == nil {
		return nil, false
	}
	return s.vectors.get(key, digest)
}

// storeVector caches a defensive copy of vector under key and its text digest
// inside the bounded LRU.
func (s *StoreSearcher) storeVector(key event.EventID, digest [32]byte, vector []float32) {
	copied := append([]float32(nil), vector...)
	s.mu.Lock()
	s.ensureVectorCacheLocked()
	s.vectors.put(key, digest, copied)
	s.mu.Unlock()
}

// removeCachedVector drops one key from the bounded vector LRU if present.
func (s *StoreSearcher) removeCachedVector(key event.EventID) {
	s.mu.Lock()
	if s.vectors != nil {
		s.vectors.remove(key)
	}
	s.mu.Unlock()
}

// searchSinglePass scans the authorized partition candidates once via
// QueryEvents and builds both the keyword leg and the vector leg from the same
// ordered candidate sequence while keeping embedder.Embed calls outside s.mu.
func (s *StoreSearcher) searchSinglePass(ctx context.Context, q Query, partitions []int, queryVector []float32) ([]ledger.OriginalRef, []ledger.OriginalRef, error) {
	opts := q.QueryOptions()
	opts.PartitionIDs = partitions
	opts.Limit = 0
	opts.Keyword = ""
	refs, err := s.source.QueryEvents(ctx, opts)
	if err != nil {
		return nil, nil, err
	}

	textSource, _ := s.source.(candidateTextSource)
	queryFold := strings.ToLower(q.Text)
	seen := make(map[event.EventID]struct{}, len(refs))

	type scoredRef struct {
		ref   ledger.OriginalRef
		score float64
		key   event.EventID
	}
	var (
		keyword []ledger.OriginalRef
		hits    []scoredRef
	)
	for _, ref := range refs {
		if _, dup := seen[ref.Key]; dup {
			continue
		}
		seen[ref.Key] = struct{}{}

		original, held := s.source.Reference(ref.Key)
		if !held {
			s.removeCachedVector(ref.Key)
			continue
		}

		text := ref.Summary
		hasOriginalText := false
		if textSource != nil {
			if originalText, stated := textSource.Text(ref.Key); stated {
				text = originalText
				hasOriginalText = true
			}
		}

		if (s.keywordTopK <= 0 || len(keyword) < s.keywordTopK) && matchesKeyword(queryFold, ref.Summary, text, hasOriginalText) {
			keyword = append(keyword, original)
		}

		digest := sha256.Sum256([]byte(text))
		vector, cached := s.cachedVector(ref.Key, digest)
		if !cached {
			computed, embedErr := s.embedder.Embed(ctx, text)
			if embedErr != nil || len(computed) == 0 {
				continue
			}
			s.storeVector(ref.Key, digest, computed)
			vector = computed
		}
		score := cosine(queryVector, vector)
		if score <= 0 {
			continue
		}
		hits = append(hits, scoredRef{ref: original, score: score, key: ref.Key})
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
	return vector, keyword, nil
}

// matchesKeyword reports whether the case-folded query substring appears in the
// candidate summary or original text.
func matchesKeyword(queryFold, summary, candidateText string, hasCandidateText bool) bool {
	if queryFold == "" {
		return true
	}
	if strings.Contains(strings.ToLower(summary), queryFold) {
		return true
	}
	return hasCandidateText && strings.Contains(strings.ToLower(candidateText), queryFold)
}

// referencesOf resolves the recall reference of each event reference, dropping
// the hits the durable read holds no reference for.
func (s *StoreSearcher) referencesOf(refs []memory.EventReference) []ledger.OriginalRef {
	out := make([]ledger.OriginalRef, 0, len(refs))
	for _, ref := range refs {
		if original, held := s.source.Reference(ref.Key); held {
			out = append(out, original)
		}
	}
	return out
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
// retrieval text, the strategy, the partition and type filters and the time
// window, so a cursor can only resume the retrieval it belongs to.
func (s *StoreSearcher) signature(q Query) string {
	partitions := append([]string(nil), q.Partitions...)
	sort.Strings(partitions)
	types := append([]string(nil), q.Types...)
	sort.Strings(types)
	parts := []string{
		q.Text,
		string(q.Strategy),
		strings.Join(partitions, ","),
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

// partitionIDsOf derives the partition IDs of the named partitions: the
// authorized set a query may read. An empty name set derives an empty ID set,
// which the read face scans as nothing.
func partitionIDsOf(names []string) []int {
	ids := make([]int, 0, len(names))
	for _, name := range names {
		ids = append(ids, memory.PartitionIDFromName(name))
	}
	return ids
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
