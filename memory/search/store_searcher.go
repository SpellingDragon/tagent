// StoreIndex implements MemoryIndex over a durable FactScanReader by scanning
// a bounded recent window per authorized scope, warming embeddings through a
// bounded async queue, and keeping derived candidate embeddings in a
// fixed-capacity scope-fair LRU cache.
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

// ErrCursorUnbound reports a continuation cursor that is malformed or does not
// match the query and authorized scope set carrying it.
var ErrCursorUnbound = errors.New("search: continuation cursor does not bind to this query")

// DefaultCandidateWindow caps how many most recent records per authorized scope
// StoreIndex scans when serving a query.
const DefaultCandidateWindow = 256

const (
	defaultMaxCachedVectors  = 256
	defaultIndexQueueCap     = 256
	defaultAsyncEmbedTimeout = 30 * time.Second
)

type cursorToken struct {
	Offset int    `json:"offset"`
	Sig    string `json:"sig"`
}

// FactScanReader exposes the read-only FactStore methods used by StoreIndex.
// durable.FactStore satisfies this interface directly.
type FactScanReader interface {
	Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error)
	Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error)
	ListScopes(ctx context.Context) ([]durable.Scope, error)
}

var _ FactScanReader = durable.FactStore(nil)

// StoreIndexOption configures a StoreIndex created by NewStoreIndex.
type StoreIndexOption func(*StoreIndex)

// WithCandidateWindow sets the per-scope recent record scan window. Non-positive
// values leave DefaultCandidateWindow unchanged.
func WithCandidateWindow(limit int) StoreIndexOption {
	return func(s *StoreIndex) {
		if limit > 0 {
			s.candidateWindow = limit
		}
	}
}

// WithVectorCacheCap sets the fixed entry cap for cached candidate embeddings.
// Zero disables caching; negative values are ignored.
func WithVectorCacheCap(cap int) StoreIndexOption {
	return func(s *StoreIndex) {
		if cap >= 0 {
			s.vectorCacheCap = cap
		}
	}
}

type vectorCacheKey struct {
	scope durable.Scope
	id    event.EventID
}

type vectorCacheEntry struct {
	key    vectorCacheKey
	digest [32]byte
	vector []float32
	seq    uint64
}

// boundedVectorCache stores derived candidate embeddings up to maxEntries in
// per-scope LRU lists. On eviction, it removes the oldest entry from the scope
// holding the most entries (breaking ties by oldest global access sequence) so
// a bursty scope cannot flush warm embeddings belonging to quieter scopes.
type boundedVectorCache struct {
	maxEntries int
	clock      uint64
	buckets    map[durable.Scope]*list.List
	items      map[vectorCacheKey]*list.Element
}

func newBoundedVectorCache(maxEntries int) *boundedVectorCache {
	if maxEntries < 0 {
		maxEntries = 0
	}
	return &boundedVectorCache{
		maxEntries: maxEntries,
		buckets:    map[durable.Scope]*list.List{},
		items:      map[vectorCacheKey]*list.Element{},
	}
}

func (c *boundedVectorCache) nextSeq() uint64 {
	c.clock++
	return c.clock
}

func (c *boundedVectorCache) get(key vectorCacheKey, digest [32]byte) ([]float32, bool) {
	elem, held := c.items[key]
	if !held {
		return nil, false
	}
	entry := elem.Value.(*vectorCacheEntry)
	if entry.digest != digest {
		c.removeElement(elem)
		return nil, false
	}
	entry.seq = c.nextSeq()
	if bucket := c.buckets[key.scope]; bucket != nil {
		bucket.MoveToFront(elem)
	}
	return append([]float32(nil), entry.vector...), true
}

func (c *boundedVectorCache) hasDigest(key vectorCacheKey, digest [32]byte) bool {
	elem, held := c.items[key]
	if !held {
		return false
	}
	return elem.Value.(*vectorCacheEntry).digest == digest
}

func (c *boundedVectorCache) put(key vectorCacheKey, digest [32]byte, vector []float32) bool {
	if len(vector) == 0 || c.maxEntries <= 0 {
		return false
	}
	copied := append([]float32(nil), vector...)
	if elem, held := c.items[key]; held {
		entry := elem.Value.(*vectorCacheEntry)
		entry.digest = digest
		entry.vector = copied
		entry.seq = c.nextSeq()
		if bucket := c.buckets[key.scope]; bucket != nil {
			bucket.MoveToFront(elem)
		}
		return true
	}
	for len(c.items) >= c.maxEntries {
		if !c.evictOne() {
			break
		}
	}
	bucket := c.buckets[key.scope]
	if bucket == nil {
		bucket = list.New()
		c.buckets[key.scope] = bucket
	}
	entry := &vectorCacheEntry{
		key:    key,
		digest: digest,
		vector: copied,
		seq:    c.nextSeq(),
	}
	c.items[key] = bucket.PushFront(entry)
	return true
}

func (c *boundedVectorCache) evictOne() bool {
	var (
		victim *list.Element
		maxLen int
		minSeq uint64
	)
	for _, bucket := range c.buckets {
		n := bucket.Len()
		if n == 0 {
			continue
		}
		tail := bucket.Back()
		if tail == nil {
			continue
		}
		seq := tail.Value.(*vectorCacheEntry).seq
		if victim == nil || n > maxLen || (n == maxLen && seq < minSeq) {
			victim = tail
			maxLen = n
			minSeq = seq
		}
	}
	if victim == nil {
		return false
	}
	c.removeElement(victim)
	return true
}

func (c *boundedVectorCache) remove(key vectorCacheKey) {
	if elem, held := c.items[key]; held {
		c.removeElement(elem)
	}
}

func (c *boundedVectorCache) removeElement(elem *list.Element) {
	entry := elem.Value.(*vectorCacheEntry)
	if bucket := c.buckets[entry.key.scope]; bucket != nil {
		bucket.Remove(elem)
		if bucket.Len() == 0 {
			delete(c.buckets, entry.key.scope)
		}
	}
	delete(c.items, entry.key)
}

type indexTask struct {
	key    vectorCacheKey
	digest [32]byte
	text   string
}

// StoreIndex is the built-in bounded-window MemoryIndex over FactScanReader.
// When embedder is nil, queries run the keyword leg only. When fusion is nil,
// NewRRFFusion is used.
type StoreIndex struct {
	store           FactScanReader
	embedder        memory.Embedder
	fusion          Fusion
	candidateWindow int
	vectorCacheCap  int
	queueCap        int
	vectorTopK      int
	keywordTopK     int
	mu              sync.Mutex
	vectors         *boundedVectorCache
	queue           []indexTask
	queueHead       int
	queueLen        int
	pending         map[vectorCacheKey][32]byte
	workerRunning   bool
	workerCancel    context.CancelFunc
	closed          bool
	wg              sync.WaitGroup
}

// NewStoreIndex constructs a StoreIndex backed by store, optional embedder,
// optional fusion rule, and StoreIndexOption overrides.
func NewStoreIndex(store FactScanReader, embedder memory.Embedder, fusion Fusion, opts ...StoreIndexOption) *StoreIndex {
	if fusion == nil {
		fusion = NewRRFFusion()
	}
	idx := &StoreIndex{
		store:           store,
		embedder:        embedder,
		fusion:          fusion,
		candidateWindow: DefaultCandidateWindow,
		vectorCacheCap:  defaultMaxCachedVectors,
		queueCap:        defaultIndexQueueCap,
		vectorTopK:      DefaultLimit,
		keywordTopK:     DefaultLimit,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(idx)
		}
	}
	idx.vectors = newBoundedVectorCache(idx.vectorCacheCap)
	return idx
}

var _ MemoryIndex = (*StoreIndex)(nil)

func (s *StoreIndex) ensureVectorCacheLocked() {
	if s.vectors == nil {
		s.vectors = newBoundedVectorCache(s.vectorCacheCap)
	}
}

// Close stops the background embedding worker, cancels any in-flight warmup
// embed call, drops queued warmup items, and waits for the worker goroutine to
// exit. Repeated calls are safe no-ops.
func (s *StoreIndex) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	s.queue = nil
	s.queueHead = 0
	s.queueLen = 0
	s.pending = nil
	cancel := s.workerCancel
	s.workerCancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
	return nil
}

func (s *StoreIndex) enqueueIndexTaskLocked(task indexTask) {
	if s.queueCap <= 0 {
		return
	}
	if s.queue == nil {
		s.queue = make([]indexTask, s.queueCap)
	}
	if s.queueLen >= s.queueCap {
		dropped := s.queue[s.queueHead]
		s.queue[s.queueHead] = indexTask{}
		s.queueHead = (s.queueHead + 1) % s.queueCap
		s.queueLen--
		if s.pending[dropped.key] == dropped.digest {
			delete(s.pending, dropped.key)
		}
	}
	tail := (s.queueHead + s.queueLen) % s.queueCap
	s.queue[tail] = task
	s.queueLen++
	if s.pending == nil {
		s.pending = map[vectorCacheKey][32]byte{}
	}
	s.pending[task.key] = task.digest
	if !s.workerRunning {
		workerCtx, cancel := context.WithCancel(context.Background())
		s.workerRunning = true
		s.workerCancel = cancel
		s.wg.Add(1)
		go s.runIndexWorker(workerCtx)
	}
}

func (s *StoreIndex) runIndexWorker(workerCtx context.Context) {
	defer s.wg.Done()
	for {
		s.mu.Lock()
		if s.closed || s.queueLen == 0 {
			if s.workerCancel != nil {
				s.workerCancel()
				s.workerCancel = nil
			}
			s.workerRunning = false
			s.queue = nil
			s.queueHead = 0
			s.queueLen = 0
			s.mu.Unlock()
			return
		}
		task := s.queue[s.queueHead]
		s.queue[s.queueHead] = indexTask{}
		s.queueHead = (s.queueHead + 1) % s.queueCap
		s.queueLen--
		s.mu.Unlock()

		taskCtx, taskCancel := context.WithTimeout(workerCtx, defaultAsyncEmbedTimeout)
		computed, embedErr := s.embedder.Embed(taskCtx, task.text)
		taskCancel()

		s.mu.Lock()
		if s.pending != nil && s.pending[task.key] == task.digest {
			delete(s.pending, task.key)
			if !s.closed && embedErr == nil && len(computed) > 0 {
				s.ensureVectorCacheLocked()
				s.vectors.put(task.key, task.digest, computed)
			}
		}
		s.mu.Unlock()
	}
}

type searchCandidate struct {
	ref       ledger.OriginalRef
	key       event.EventID
	scope     durable.Scope
	scopeKey  string
	summary   string
	text      string
	timestamp int64
}

// Index validates the scope and enqueues a cache warmup task onto the bounded
// async queue without waiting on the embedder. Invalid scopes and mismatched
// record scopes are refused; non-event bodies, full queues, and closed indexes
// degrade silently so commit observation never blocks.
func (s *StoreIndex) Index(ctx context.Context, scope durable.Scope, fact durable.FactRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if !fact.Header.Scope.IsZero() && fact.Header.Scope != scope {
		return durable.ErrScopeOwnerMismatch
	}
	if s == nil || s.embedder == nil || s.vectorCacheCap <= 0 || fact.Header.ID == "" {
		return nil
	}
	if isNonMemoryFactType(fact.Header.Type) {
		return nil
	}
	body, err := memory.DecodeEventBody(fact.Body)
	if err != nil || body.Key != fact.Header.ID || scope.Matches(body.Owner) != nil {
		return nil
	}
	if isNonMemoryFactType(body.Type) {
		return nil
	}
	text := candidateText(body)
	if text == "" {
		return nil
	}
	cacheKey := vectorCacheKey{scope: scope, id: fact.Header.ID}
	digest := sha256.Sum256([]byte(text))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if s.vectors != nil && s.vectors.hasDigest(cacheKey, digest) {
		return nil
	}
	if s.pending != nil && s.pending[cacheKey] == digest {
		return nil
	}
	s.enqueueIndexTaskLocked(indexTask{key: cacheKey, digest: digest, text: text})
	return nil
}

// Search scans the recent bounded candidate window of each authorized scope,
// runs keyword and optional vector legs, fuses hits, and returns one page of
// IndexHit references beside the continuation cursor.
func (s *StoreIndex) Search(ctx context.Context, authorizedScopes []durable.Scope, q Query) ([]IndexHit, Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if s == nil || s.store == nil {
		return nil, "", ErrStoreUnwired
	}
	if err := q.Validate(); err != nil {
		return nil, "", err
	}
	scopes, err := resolveAuthorizedScopes(authorizedScopes, q.Scopes)
	if err != nil {
		return nil, "", err
	}
	strategy := q.Strategy
	if strategy == "" {
		strategy = StrategyHybrid
	}
	offset := 0
	if q.Cursor != "" {
		resumed, err := s.decodeCursor(q, scopes)
		if err != nil {
			return nil, "", err
		}
		offset = resumed
	}
	if strategy != StrategyHybrid && strategy != StrategyKeywordOnly {
		if _, err := s.fusion.Fuse(ctx, strategy, nil, nil); err != nil {
			return nil, "", err
		}
		return []IndexHit{}, "", nil
	}
	if len(scopes) == 0 {
		return []IndexHit{}, "", nil
	}
	candidates, err := s.readCandidates(ctx, q, scopes)
	if err != nil {
		return nil, "", err
	}
	legLimit := s.legBound(offset, q.PageLimit())
	keyword := s.keywordLeg(q, candidates, legLimit)
	vector, err := s.vectorLeg(ctx, q, strategy, candidates, legLimit)
	if err != nil {
		return nil, "", err
	}
	fused, err := s.fusion.Fuse(ctx, strategy, vector, keyword)
	if err != nil {
		return nil, "", err
	}
	hits := s.scoreFusedHits(strategy, candidates, vector, keyword, fused.Refs)
	pageHits, next := s.page(hits, offset, q, scopes)
	return pageHits, next, nil
}

func resolveAuthorizedScopes(authorizedScopes, narrowingScopes []durable.Scope) ([]durable.Scope, error) {
	allowed := make(map[durable.Scope]struct{}, len(authorizedScopes))
	for _, scope := range authorizedScopes {
		if err := scope.Validate(); err != nil {
			return nil, err
		}
		allowed[scope] = struct{}{}
	}
	if len(allowed) == 0 {
		return nil, nil
	}
	var selected map[durable.Scope]struct{}
	if len(narrowingScopes) == 0 {
		selected = allowed
	} else {
		selected = make(map[durable.Scope]struct{}, len(narrowingScopes))
		for _, scope := range narrowingScopes {
			if err := scope.Validate(); err != nil {
				return nil, err
			}
			if _, ok := allowed[scope]; ok {
				selected[scope] = struct{}{}
			}
		}
	}
	if len(selected) == 0 {
		return nil, nil
	}
	scopes := make([]durable.Scope, 0, len(selected))
	for scope := range selected {
		scopes = append(scopes, scope)
	}
	sort.Slice(scopes, func(i, j int) bool {
		return scopes[i].String() < scopes[j].String()
	})
	return scopes, nil
}

func candidateText(body memory.EventBody) string {
	if body.Message.Content != "" {
		return body.Message.Content
	}
	return body.Meta[event.MetaKeyEventSummary]
}

// isNonMemoryFactType reports whether typ names an internal mechanism fact
// excluded from conversational memory retrieval.
func isNonMemoryFactType(typ string) bool {
	switch typ {
	case "compress.request",
		"compress.product",
		"tagent.task.fact",
		"delivery.settlement",
		"tagent.approval.fact",
		"tagent.approval.request",
		"file_fact",
		"final_round.request":
		return true
	default:
		return false
	}
}

// decodeEventBodyCandidate decodes raw as memory.EventBody and reports whether
// the payload declares the EventBody schema.
func decodeEventBodyCandidate(raw []byte) (memory.EventBody, bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return memory.EventBody{}, false, nil
		}
		return memory.EventBody{}, true, err
	}
	if fields == nil {
		return memory.EventBody{}, false, nil
	}
	_, hasKey := fields["key"]
	_, hasMessage := fields["message"]
	_, hasFormat := fields["format"]
	if !hasKey || (!hasMessage && !hasFormat) {
		return memory.EventBody{}, false, nil
	}
	body, err := memory.DecodeEventBody(raw)
	if err != nil {
		return memory.EventBody{}, true, err
	}
	return body, true, nil
}

func (s *StoreIndex) readCandidates(ctx context.Context, q Query, scopes []durable.Scope) ([]searchCandidate, error) {
	typeSet := make(map[string]struct{}, len(q.Types))
	for _, typ := range q.Types {
		typeSet[typ] = struct{}{}
	}
	candidates := make([]searchCandidate, 0)
	var invalid []vectorCacheKey
	for _, scope := range scopes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		records, err := s.store.Scan(ctx, durable.ScanQuery{
			Scope:       scope,
			Types:       append([]string(nil), q.Types...),
			Since:       q.Since,
			Until:       q.Until,
			HeadersOnly: true,
		})
		if err != nil {
			return nil, err
		}
		headers := make([]durable.FactHeader, 0, len(records))
		for _, record := range records {
			hdr := record.Header
			if hdr.ID == "" || isNonMemoryFactType(hdr.Type) {
				continue
			}
			if len(typeSet) > 0 {
				if _, admitted := typeSet[hdr.Type]; !admitted {
					continue
				}
			}
			headers = append(headers, hdr)
		}
		sort.Slice(headers, func(i, j int) bool {
			a, b := headers[i], headers[j]
			if !a.Timestamp.Equal(b.Timestamp) {
				return a.Timestamp.Before(b.Timestamp)
			}
			if a.Seq != b.Seq {
				return a.Seq < b.Seq
			}
			return a.ID < b.ID
		})
		scopeSeen := make(map[event.EventID]struct{}, len(headers))
		scopeCount := 0
		for i := len(headers) - 1; i >= 0; i-- {
			if s.candidateWindow > 0 && scopeCount >= s.candidateWindow {
				break
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			hdr := headers[i]
			if _, dup := scopeSeen[hdr.ID]; dup {
				continue
			}
			scopeSeen[hdr.ID] = struct{}{}

			record, ok, err := s.store.Get(ctx, scope, hdr.ID)
			if err != nil {
				if errors.Is(err, durable.ErrArchiveCorrupt) {
					invalid = append(invalid, vectorCacheKey{scope: scope, id: hdr.ID})
					continue
				}
				return nil, err
			}
			if !ok {
				invalid = append(invalid, vectorCacheKey{scope: scope, id: hdr.ID})
				continue
			}
			if (!record.Header.Scope.IsZero() && record.Header.Scope != scope) ||
				(record.Header.ID != "" && record.Header.ID != hdr.ID) {
				invalid = append(invalid, vectorCacheKey{scope: scope, id: hdr.ID})
				continue
			}
			if isNonMemoryFactType(record.Header.Type) {
				continue
			}
			body, isEvent, decodeErr := decodeEventBodyCandidate(record.Body)
			if !isEvent {
				continue
			}
			if decodeErr != nil || body.Key != hdr.ID || scope.Matches(body.Owner) != nil {
				invalid = append(invalid, vectorCacheKey{scope: scope, id: hdr.ID})
				continue
			}
			if isNonMemoryFactType(body.Type) {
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
			ref := body.Ref()
			candidates = append(candidates, searchCandidate{
				ref:       ref,
				key:       ref.Key,
				scope:     scope,
				scopeKey:  scope.String(),
				summary:   body.Meta[event.MetaKeyEventSummary],
				text:      candidateText(body),
				timestamp: body.Timestamp,
			})
			scopeCount++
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
	seen := make(map[vectorCacheKey]struct{}, len(candidates))
	unique := make([]searchCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		ck := vectorCacheKey{scope: candidate.scope, id: candidate.key}
		if _, dup := seen[ck]; dup {
			continue
		}
		seen[ck] = struct{}{}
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

func (s *StoreIndex) legBound(offset, limit int) int {
	bound := DefaultLimit
	if s.keywordTopK > bound {
		bound = s.keywordTopK
	}
	if s.vectorTopK > bound {
		bound = s.vectorTopK
	}
	if limit > 0 {
		window := limit
		if window < math.MaxInt {
			window++
		}
		if offset > 0 {
			if window > math.MaxInt-offset {
				window = math.MaxInt
			} else {
				window += offset
			}
		}
		if window > bound {
			bound = window
		}
	}
	if bound <= 0 {
		bound = DefaultLimit
	}
	return bound
}

func (s *StoreIndex) keywordLeg(q Query, candidates []searchCandidate, limit int) []ledger.OriginalRef {
	queryFold := strings.ToLower(q.Text)
	keyword := make([]ledger.OriginalRef, 0, len(candidates))
	for _, candidate := range candidates {
		if limit > 0 && len(keyword) >= limit {
			break
		}
		if matchesKeyword(queryFold, candidate.summary, candidate.text) {
			keyword = append(keyword, candidate.ref)
		}
	}
	return keyword
}

func (s *StoreIndex) vectorLeg(ctx context.Context, q Query, strategy Strategy, candidates []searchCandidate, limit int) ([]ledger.OriginalRef, error) {
	if strategy != StrategyHybrid || s.embedder == nil || len(candidates) == 0 {
		return nil, nil
	}
	queryVector, err := s.embedder.Embed(ctx, q.Text)
	if err != nil || len(queryVector) == 0 {
		return nil, nil
	}
	type scoredHit struct {
		ref      ledger.OriginalRef
		key      event.EventID
		scopeKey string
		score    float64
	}
	hits := make([]scoredHit, 0, len(candidates))
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cacheKey := vectorCacheKey{scope: candidate.scope, id: candidate.key}
		digest := sha256.Sum256([]byte(candidate.text))
		vector, cached := s.cachedVector(cacheKey, digest)
		if !cached {
			computed, embedErr := s.embedder.Embed(ctx, candidate.text)
			if embedErr != nil || len(computed) == 0 {
				continue
			}
			s.storeVector(cacheKey, digest, computed)
			vector = computed
		}
		score := cosine(queryVector, vector)
		if score <= 0 {
			continue
		}
		hits = append(hits, scoredHit{ref: candidate.ref, key: candidate.key, scopeKey: candidate.scopeKey, score: score})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		if hits[i].key != hits[j].key {
			return hits[i].key > hits[j].key
		}
		return hits[i].scopeKey < hits[j].scopeKey
	})
	vector := make([]ledger.OriginalRef, 0, len(hits))
	for _, hit := range hits {
		vector = append(vector, hit.ref)
	}
	if limit > 0 && len(vector) > limit {
		vector = vector[:limit]
	}
	return vector, nil
}

func (s *StoreIndex) scoreFusedHits(
	strategy Strategy,
	candidates []searchCandidate,
	vector, keyword, fused []ledger.OriginalRef,
) []IndexHit {
	byRef := make(map[ledger.OriginalRef]searchCandidate, len(candidates))
	for _, candidate := range candidates {
		byRef[candidate.ref] = candidate
	}
	k := RRFRankConstant
	if rrf, ok := s.fusion.(RRFFusion); ok {
		k = rrf.rankConstant()
	}
	scores := make(map[ledger.OriginalRef]float64, len(fused))
	accumulate := func(leg []ledger.OriginalRef) {
		seen := make(map[ledger.OriginalRef]bool, len(leg))
		for rank, ref := range leg {
			if seen[ref] {
				continue
			}
			seen[ref] = true
			scores[ref] += 1 / float64(k+rank)
		}
	}
	if strategy == StrategyHybrid && len(vector) > 0 {
		accumulate(vector)
	}
	accumulate(keyword)

	hits := make([]IndexHit, 0, len(fused))
	for i, ref := range fused {
		candidate, ok := byRef[ref]
		if !ok {
			continue
		}
		score, ranked := scores[ref]
		if !ranked {
			score = 1 / float64(k+i)
		}
		hits = append(hits, IndexHit{
			Scope:   candidate.scope,
			EventID: candidate.key,
			Score:   score,
		})
	}
	return hits
}

func (s *StoreIndex) cachedVector(key vectorCacheKey, digest [32]byte) ([]float32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vectors == nil {
		return nil, false
	}
	return s.vectors.get(key, digest)
}

func (s *StoreIndex) storeVector(key vectorCacheKey, digest [32]byte, vector []float32) {
	copied := append([]float32(nil), vector...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureVectorCacheLocked()
	s.vectors.put(key, digest, copied)
}

func matchesKeyword(queryFold, summary, candidateText string) bool {
	if queryFold == "" {
		return true
	}
	if strings.Contains(strings.ToLower(summary), queryFold) {
		return true
	}
	return strings.Contains(strings.ToLower(candidateText), queryFold)
}

func (s *StoreIndex) page(hits []IndexHit, offset int, q Query, scopes []durable.Scope) ([]IndexHit, Cursor) {
	if offset < 0 || offset >= len(hits) {
		return []IndexHit{}, ""
	}
	limit := q.PageLimit()
	remaining := len(hits) - offset
	end := len(hits)
	if limit < remaining {
		end = offset + limit
	}
	next := Cursor("")
	if end < len(hits) {
		next = encodeCursor(cursorToken{Offset: end, Sig: s.signature(q, scopes)})
	}
	out := make([]IndexHit, end-offset)
	copy(out, hits[offset:end])
	return out, next
}

func (s *StoreIndex) signature(q Query, scopes []durable.Scope) string {
	scopeNames := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scopeNames = append(scopeNames, scope.String())
	}
	sort.Strings(scopeNames)
	types := append([]string(nil), q.Types...)
	sort.Strings(types)
	parts := []string{
		q.Text,
		string(q.Strategy),
		strings.Join(scopeNames, ","),
		strings.Join(types, ","),
		strconv.FormatInt(q.Since.UnixMilli(), 10),
		strconv.FormatInt(q.Until.UnixMilli(), 10),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

func (s *StoreIndex) decodeCursor(q Query, scopes []durable.Scope) (int, error) {
	payload, err := base64.RawURLEncoding.DecodeString(string(q.Cursor))
	if err != nil {
		return 0, ErrCursorUnbound
	}
	var token cursorToken
	if err := json.Unmarshal(payload, &token); err != nil {
		return 0, ErrCursorUnbound
	}
	if token.Offset < 0 || token.Sig != s.signature(q, scopes) {
		return 0, ErrCursorUnbound
	}
	return token.Offset, nil
}

func encodeCursor(token cursorToken) Cursor {
	payload, err := json.Marshal(token)
	if err != nil {
		return ""
	}
	return Cursor(base64.RawURLEncoding.EncodeToString(payload))
}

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
