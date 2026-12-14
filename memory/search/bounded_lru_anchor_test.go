// 契约: docs/wiki/memory/memory-architecture.md#embedder-contract
package search

import (
	"container/list"
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

type countingQuerySource struct {
	mu         sync.Mutex
	refs       []memory.EventReference
	texts      map[event.EventID]string
	parts      map[event.EventID]int
	withdrawn  map[event.EventID]bool
	queryCalls int
}

func newCountingQuerySource() *countingQuerySource {
	return &countingQuerySource{
		texts:     map[event.EventID]string{},
		parts:     map[event.EventID]int{},
		withdrawn: map[event.EventID]bool{},
	}
}

func (s *countingQuerySource) add(key event.EventID, partition string, ts int64, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pid := memory.PartitionIDFromName(partition)
	s.refs = append(s.refs, memory.EventReference{
		Key:         key,
		PartitionID: pid,
		Timestamp:   ts,
		Summary:     text,
	})
	s.texts[key] = text
	s.parts[key] = pid
}

func (s *countingQuerySource) withdraw(key event.EventID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withdrawn[key] = true
}

func (s *countingQuerySource) QueryEvents(_ context.Context, opts memory.QueryOptions) ([]memory.EventReference, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queryCalls++

	allowed := map[int]bool{}
	for _, pid := range opts.PartitionIDs {
		allowed[pid] = true
	}
	if len(allowed) == 0 && opts.PartitionID != 0 {
		allowed[opts.PartitionID] = true
	}
	if len(allowed) == 0 {
		return nil, nil
	}

	typeFilter := map[string]bool{}
	for _, typ := range opts.EventTypes {
		typeFilter[typ] = true
	}
	kw := strings.ToLower(opts.Keyword)

	var out []memory.EventReference
	for _, ref := range s.refs {
		if s.withdrawn[ref.Key] {
			continue
		}
		if !allowed[s.parts[ref.Key]] {
			continue
		}
		if len(typeFilter) > 0 && !typeFilter[ref.Type] {
			continue
		}
		if opts.StartTime > 0 && ref.Timestamp < opts.StartTime {
			continue
		}
		if opts.EndTime > 0 && ref.Timestamp > opts.EndTime {
			continue
		}
		if kw != "" {
			txt := strings.ToLower(s.texts[ref.Key])
			if !strings.Contains(txt, kw) && !strings.Contains(strings.ToLower(ref.Summary), kw) {
				continue
			}
		}
		out = append(out, ref)
	}

	desc := opts.OrderBy == memory.QueryOrderByDesc
	sort.Slice(out, func(i, j int) bool {
		if out[i].Timestamp != out[j].Timestamp {
			if desc {
				return out[i].Timestamp > out[j].Timestamp
			}
			return out[i].Timestamp < out[j].Timestamp
		}
		if desc {
			return out[i].Key > out[j].Key
		}
		return out[i].Key < out[j].Key
	})

	if opts.Offset > 0 {
		if opts.Offset >= len(out) {
			return nil, nil
		}
		out = out[opts.Offset:]
	}
	if opts.Limit > 0 && opts.Limit < len(out) {
		out = out[:opts.Limit]
	}
	return append([]memory.EventReference(nil), out...), nil
}

func (s *countingQuerySource) Reference(key event.EventID) (ledger.OriginalRef, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.withdrawn[key] {
		return ledger.OriginalRef{}, false
	}
	if _, ok := s.texts[key]; !ok {
		return ledger.OriginalRef{}, false
	}
	return ledger.OriginalRef{Key: key}, true
}

func (s *countingQuerySource) Text(key event.EventID) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.withdrawn[key] {
		return "", false
	}
	text, ok := s.texts[key]
	return text, ok
}

type deterministicEmbedder struct {
	mu            sync.Mutex
	searcher      **StoreSearcher
	calls         map[string]int
	lockViolation bool
}

func (e *deterministicEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	if e.searcher != nil && *e.searcher != nil {
		if !(*e.searcher).mu.TryLock() {
			e.mu.Lock()
			e.lockViolation = true
			e.mu.Unlock()
		} else {
			(*e.searcher).mu.Unlock()
		}
	}
	e.mu.Lock()
	e.calls[text]++
	e.mu.Unlock()
	return []float32{1, float32(len(text)%13) * 0.01}, nil
}

func (e *deterministicEmbedder) count(text string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[text]
}

func inspectCacheLen(v reflect.Value) (int, bool) {
	if !v.IsValid() {
		return 0, false
	}
	for v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return 0, true
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Map, reflect.Slice:
		return v.Len(), true
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(list.List{}) {
			lenField := v.FieldByName("len")
			if lenField.IsValid() && lenField.Kind() == reflect.Int {
				return int(lenField.Int()), true
			}
		}
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			if f.Kind() == reflect.Map {
				return f.Len(), true
			}
		}
		for i := 0; i < v.NumField(); i++ {
			if n, ok := inspectCacheLen(v.Field(i)); ok {
				return n, true
			}
		}
	}
	return 0, false
}

func cachedVectorCount(t *testing.T, s *StoreSearcher) int {
	t.Helper()
	rv := reflect.ValueOf(s).Elem()
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		name := strings.ToLower(rt.Field(i).Name)
		if name == "vectors" || strings.Contains(name, "lru") || strings.Contains(name, "cache") {
			if n, ok := inspectCacheLen(rv.Field(i)); ok {
				return n
			}
		}
	}
	t.Fatalf("failed to inspect vector cache size on %s", rt)
	return 0
}

func hasBoundedLRUStructure(rt reflect.Type) bool {
	if vecField, ok := rt.FieldByName("vectors"); ok && vecField.Type.Kind() != reflect.Map {
		return true
	}
	listType := reflect.TypeOf(list.List{})
	listPtrType := reflect.TypeOf(&list.List{})
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if f.Type == listType || f.Type == listPtrType {
			return true
		}
		lower := strings.ToLower(f.Name)
		if strings.Contains(lower, "lru") ||
			strings.Contains(lower, "cap") ||
			strings.Contains(lower, "max") ||
			strings.Contains(lower, "bound") ||
			strings.Contains(lower, "order") ||
			strings.Contains(lower, "evict") ||
			strings.Contains(lower, "cache") {
			return true
		}
	}
	return false
}

func TestStoreSearcherSinglePassLockFreeEmbedAndBoundedLRU(t *testing.T) {
	ctx := context.Background()
	src := newCountingQuerySource()
	const total = 5000
	for i := 0; i < total; i++ {
		key := event.EventID(fmt.Sprintf("evt-%05d", i))
		src.add(key, "p1", int64(i+1), fmt.Sprintf("topic item %05d", i))
	}

	var searcher *StoreSearcher
	emb := &deterministicEmbedder{searcher: &searcher, calls: map[string]int{}}
	searcher = NewStoreSearcher(src, emb)

	res, err := searcher.Search(ctx, Query{
		Text:       "topic",
		Partitions: []string{"p1"},
		Strategy:   StrategyHybrid,
		Limit:      10,
	})
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if len(res.Refs) == 0 {
		t.Fatalf("Search returned 0 refs, want non-empty hits")
	}
	if emb.lockViolation {
		t.Errorf("Embedder.Embed was invoked while StoreSearcher.mu was locked")
	}
	if src.queryCalls != 1 {
		t.Errorf("QueryEvents call count = %d, want 1 single-pass scan", src.queryCalls)
	}
	if !hasBoundedLRUStructure(reflect.TypeOf(StoreSearcher{})) {
		t.Errorf("StoreSearcher still uses unbounded unordered map without bounded/LRU structure")
	}
	if gotLen := cachedVectorCount(t, searcher); gotLen == 0 || gotLen > 4096 {
		t.Errorf("cached vector count after %d events = %d, want 1..4096", total, gotLen)
	}
}

func TestStoreSearcherLRUEvictsOldestAndWithdrawnWithoutCrossPartitionLeak(t *testing.T) {
	ctx := context.Background()

	probeSrc := newCountingQuerySource()
	for i := 0; i < 5000; i++ {
		probeSrc.add(event.EventID(fmt.Sprintf("probe-%05d", i)), "p1", int64(i+1), fmt.Sprintf("topic probe %05d", i))
	}
	probeSearcher := NewStoreSearcher(probeSrc, &deterministicEmbedder{calls: map[string]int{}})
	if _, err := probeSearcher.Search(ctx, Query{Text: "topic", Partitions: []string{"p1"}, Strategy: StrategyHybrid, Limit: 5}); err != nil {
		t.Fatalf("probe Search error: %v", err)
	}
	capacity := cachedVectorCount(t, probeSearcher)
	if capacity < 3 || capacity > 4096 {
		t.Fatalf("StoreSearcher default cache size after 5000 inserts = %d, want 3..4096", capacity)
	}

	src := newCountingQuerySource()
	src.add("e-cold", "p1", 100, "topic cold alpha")
	src.add("e-hot", "p1", 200, "topic hot beta")
	src.add("e-withdrawn", "p1", 300, "topic withdrawn gamma")
	src.add("e-secret", "secret", 400, "topic secret leak")

	emb := &deterministicEmbedder{calls: map[string]int{}}
	searcher := NewStoreSearcher(src, emb)

	for _, ts := range []int64{100, 200, 300} {
		if _, err := searcher.Search(ctx, Query{
			Text:       "topic",
			Partitions: []string{"p1"},
			Since:      time.UnixMilli(ts),
			Until:      time.UnixMilli(ts),
			Strategy:   StrategyHybrid,
			Limit:      5,
		}); err != nil {
			t.Fatalf("seed Search(%d) error: %v", ts, err)
		}
	}
	if emb.count("topic cold alpha") != 1 || emb.count("topic hot beta") != 1 || emb.count("topic withdrawn gamma") != 1 {
		t.Fatalf("initial seed embed counts unexpected: cold=%d hot=%d withdrawn=%d",
			emb.count("topic cold alpha"), emb.count("topic hot beta"), emb.count("topic withdrawn gamma"))
	}
	if emb.count("topic secret leak") != 0 {
		t.Fatalf("unauthorized partition embedded %d times, want 0", emb.count("topic secret leak"))
	}

	fillerCount := capacity - 3
	for i := 0; i < fillerCount; i++ {
		src.add(event.EventID(fmt.Sprintf("filler-%05d", i)), "p1", int64(1000+i), fmt.Sprintf("topic filler %05d", i))
	}
	if fillerCount > 0 {
		if _, err := searcher.Search(ctx, Query{
			Text:       "topic",
			Partitions: []string{"p1"},
			Since:      time.UnixMilli(1000),
			Until:      time.UnixMilli(int64(1000 + fillerCount)),
			Strategy:   StrategyHybrid,
			Limit:      5,
		}); err != nil {
			t.Fatalf("filler Search error: %v", err)
		}
	}

	if _, err := searcher.Search(ctx, Query{
		Text:       "topic",
		Partitions: []string{"p1"},
		Since:      time.UnixMilli(200),
		Until:      time.UnixMilli(200),
		Strategy:   StrategyHybrid,
		Limit:      5,
	}); err != nil {
		t.Fatalf("refresh e-hot error: %v", err)
	}
	if got := emb.count("topic hot beta"); got != 1 {
		t.Fatalf("e-hot embed count on cache hit = %d, want 1", got)
	}

	src.add("e-overflow", "p1", 20000, "topic overflow delta")
	if _, err := searcher.Search(ctx, Query{
		Text:       "topic",
		Partitions: []string{"p1"},
		Since:      time.UnixMilli(20000),
		Until:      time.UnixMilli(20000),
		Strategy:   StrategyHybrid,
		Limit:      5,
	}); err != nil {
		t.Fatalf("overflow Search error: %v", err)
	}

	if _, err := searcher.Search(ctx, Query{
		Text:       "topic",
		Partitions: []string{"p1"},
		Since:      time.UnixMilli(200),
		Until:      time.UnixMilli(200),
		Strategy:   StrategyHybrid,
		Limit:      5,
	}); err != nil {
		t.Fatalf("recheck e-hot error: %v", err)
	}
	if got := emb.count("topic hot beta"); got != 1 {
		t.Fatalf("hot entry embed count = %d after overflow, want 1 (zero recompute)", got)
	}

	if _, err := searcher.Search(ctx, Query{
		Text:       "topic",
		Partitions: []string{"p1"},
		Since:      time.UnixMilli(100),
		Until:      time.UnixMilli(100),
		Strategy:   StrategyHybrid,
		Limit:      5,
	}); err != nil {
		t.Fatalf("recheck e-cold error: %v", err)
	}
	if got := emb.count("topic cold alpha"); got != 2 {
		t.Fatalf("oldest entry embed count = %d after overflow, want 2 (evicted then recomputed)", got)
	}

	src.withdraw("e-withdrawn")
	afterWithdraw, err := searcher.Search(ctx, Query{
		Text:       "topic",
		Partitions: []string{"p1"},
		Since:      time.UnixMilli(250),
		Until:      time.UnixMilli(500),
		Strategy:   StrategyHybrid,
		Limit:      10,
	})
	if err != nil {
		t.Fatalf("post-withdraw Search error: %v", err)
	}
	if carriesKey(afterWithdraw.Refs, "e-withdrawn") {
		t.Fatalf("withdrawn event still returned in %v", keysOf(afterWithdraw.Refs))
	}
	if carriesKey(afterWithdraw.Refs, "e-secret") || emb.count("topic secret leak") != 0 {
		t.Fatalf("unauthorized partition leaked: refs=%v secretEmbeds=%d", keysOf(afterWithdraw.Refs), emb.count("topic secret leak"))
	}
}
