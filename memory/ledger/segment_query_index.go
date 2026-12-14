package ledger

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// eventSummaryEntry holds the in-memory summary of one committed, live event
// derived from the durable index without reading any event body.
type eventSummaryEntry struct {
	key       event.EventID
	partition int
	window    int64
	seq       int64
	commit    int64
	eventTime int64
	typ       string
	session   event.SessionID
	exactTime bool
}

// partitionSummaryIndex maintains the summary entries of one loaded partition
// sorted by (eventTime, key) on demand for range queries.
type partitionSummaryIndex struct {
	loaded  bool
	dirty   bool
	byKey   map[event.EventID]eventSummaryEntry
	ordered []eventSummaryEntry
}

// upsert inserts or replaces entry and marks the partition order dirty.
func (p *partitionSummaryIndex) upsert(entry eventSummaryEntry) {
	if p.byKey == nil {
		p.byKey = map[event.EventID]eventSummaryEntry{}
	}
	p.byKey[entry.key] = entry
	p.dirty = true
}

// delete removes key from the partition index when present.
func (p *partitionSummaryIndex) delete(key event.EventID) {
	if p == nil || p.byKey == nil {
		return
	}
	if _, held := p.byKey[key]; !held {
		return
	}
	delete(p.byKey, key)
	p.dirty = true
}

// ensureOrdered returns the entries sorted ascending by (eventTime, key).
func (p *partitionSummaryIndex) ensureOrdered() []eventSummaryEntry {
	if !p.dirty {
		return p.ordered
	}
	p.ordered = p.ordered[:0]
	if cap(p.ordered) < len(p.byKey) {
		p.ordered = make([]eventSummaryEntry, 0, len(p.byKey))
	}
	for _, entry := range p.byKey {
		p.ordered = append(p.ordered, entry)
	}
	sort.Slice(p.ordered, func(i, j int) bool {
		return summaryEntryLess(p.ordered[i], p.ordered[j], false)
	})
	p.dirty = false
	return p.ordered
}

// matching returns matching entries within [startTime, endTime] ordered by descending.
func (p *partitionSummaryIndex) matching(eventTypes []string, session event.SessionID, startTime, endTime int64, keyPrefix string, descending bool) []eventSummaryEntry {
	if p == nil || len(p.byKey) == 0 {
		return nil
	}
	ordered := p.ensureOrdered()
	lo := 0
	if startTime > 0 {
		lo = sort.Search(len(ordered), func(i int) bool {
			return ordered[i].eventTime >= startTime
		})
	}
	hi := len(ordered)
	if endTime > 0 {
		hi = sort.Search(len(ordered), func(i int) bool {
			return ordered[i].eventTime > endTime
		})
	}
	if lo >= hi {
		return nil
	}
	out := make([]eventSummaryEntry, 0, hi-lo)
	if !descending {
		for i := lo; i < hi; i++ {
			if entryMatchesSummary(ordered[i], eventTypes, session, keyPrefix) {
				out = append(out, ordered[i])
			}
		}
		return out
	}
	for i := hi - 1; i >= lo; i-- {
		if entryMatchesSummary(ordered[i], eventTypes, session, keyPrefix) {
			out = append(out, ordered[i])
		}
	}
	return out
}

// eventSummaryIndex holds per-partition summary indexes derived from the
// persistent index and synchronized on load, commit, and withdrawal.
type eventSummaryIndex struct {
	gen        uint64
	partitions map[int]*partitionSummaryIndex
}

// newEventSummaryIndex returns an empty in-memory summary index.
func newEventSummaryIndex() *eventSummaryIndex {
	return &eventSummaryIndex{partitions: map[int]*partitionSummaryIndex{}}
}

// reset clears all cached partition summaries after a store reload.
func (idx *eventSummaryIndex) reset() {
	idx.gen++
	idx.partitions = map[int]*partitionSummaryIndex{}
}

// replaceFromPublished replaces the index with the partitions and entries from a rederive scan.
func (idx *eventSummaryIndex) replaceFromPublished(partitions []int, entries []indexEntry) {
	idx.reset()
	for _, partition := range partitions {
		idx.partitions[partition] = &partitionSummaryIndex{
			loaded: true,
			byKey:  map[event.EventID]eventSummaryEntry{},
		}
	}
	for _, entry := range entries {
		part := idx.partitions[entry.position.partition]
		if part == nil {
			part = &partitionSummaryIndex{
				loaded: true,
				byKey:  map[event.EventID]eventSummaryEntry{},
			}
			idx.partitions[entry.position.partition] = part
		}
		part.upsert(summaryEntryFromPosition(entry.key, entry.position))
	}
}

// loadPartitions populates unloaded partitions from published index entries.
func (idx *eventSummaryIndex) loadPartitions(partitions []int, entries []indexEntry) {
	idx.gen++
	for _, partition := range partitions {
		idx.partitions[partition] = &partitionSummaryIndex{
			loaded: true,
			byKey:  map[event.EventID]eventSummaryEntry{},
		}
	}
	for _, entry := range entries {
		part := idx.partitions[entry.position.partition]
		if part == nil {
			continue
		}
		part.upsert(summaryEntryFromPosition(entry.key, entry.position))
	}
}

// isLoaded reports whether partition already holds its derived summary entries.
func (idx *eventSummaryIndex) isLoaded(partition int) bool {
	part := idx.partitions[partition]
	return part != nil && part.loaded
}

// publish updates the summary index on a committed event when its partition is loaded.
func (idx *eventSummaryIndex) publish(rec SegmentRecord, commit int64) {
	idx.gen++
	part := idx.partitions[rec.PartitionID]
	if part == nil || !part.loaded {
		return
	}
	eventTime := rec.EventTime
	if eventTime == 0 {
		eventTime = rec.WindowTS
	}
	part.upsert(eventSummaryEntry{
		key:       rec.EventKey,
		partition: rec.PartitionID,
		window:    rec.WindowTS,
		seq:       rec.Seq,
		commit:    commit,
		eventTime: eventTime,
		typ:       rec.typ,
		session:   rec.session,
		exactTime: rec.EventTime > 0,
	})
}

// upsertEntry inserts or updates one verified entry in a loaded partition.
func (idx *eventSummaryIndex) upsertEntry(entry eventSummaryEntry) {
	part := idx.partitions[entry.partition]
	if part == nil || !part.loaded {
		return
	}
	part.upsert(entry)
}

// delete drops key from the partition summary index when loaded.
func (idx *eventSummaryIndex) delete(partition int, key event.EventID) {
	part := idx.partitions[partition]
	if part == nil || !part.loaded {
		return
	}
	part.delete(key)
}

// candidates collects matching summary entries across partitions sorted in the requested direction.
func (idx *eventSummaryIndex) candidates(partitions []int, eventTypes []string, session event.SessionID, startTime, endTime int64, keyPrefix string, descending bool) []eventSummaryEntry {
	if len(partitions) == 0 {
		return nil
	}
	if len(partitions) == 1 {
		part := idx.partitions[partitions[0]]
		return part.matching(eventTypes, session, startTime, endTime, keyPrefix, descending)
	}
	byKey := map[event.EventID]eventSummaryEntry{}
	for _, partition := range partitions {
		part := idx.partitions[partition]
		for _, entry := range part.matching(eventTypes, session, startTime, endTime, keyPrefix, descending) {
			if prior, held := byKey[entry.key]; held && (prior.window > entry.window || (prior.window == entry.window && prior.commit >= entry.commit)) {
				continue
			}
			byKey[entry.key] = entry
		}
	}
	if len(byKey) == 0 {
		return nil
	}
	out := make([]eventSummaryEntry, 0, len(byKey))
	for _, entry := range byKey {
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool {
		return summaryEntryLess(out[i], out[j], descending)
	})
	return out
}

// ensureSummaryIndexLocked returns the initialized summary index while s.mu is held.
func (s *FileSegmentStore) ensureSummaryIndexLocked() *eventSummaryIndex {
	if s.summaryIndex == nil {
		s.summaryIndex = newEventSummaryIndex()
	}
	return s.summaryIndex
}

// QuerySummaryEvents streams committed events matching the pushed-down summary
// predicates from the in-memory summary index and decodes only live matched entries.
//   - partitions names the admitted partitions; an empty slice yields zero events without reading any partition.
//   - eventTypes narrows to those frozen types when non-empty, leaving untyped entries as candidates for body verification.
//   - session narrows to that session when non-empty, leaving entries without a summary session as candidates for body verification.
//   - startTime and endTime bound EventTime inclusively in Unix milliseconds, with zero leaving that bound open.
//   - keyPrefix restricts candidates to event keys carrying that prefix when non-empty.
//   - descending visits entries newest first by (EventTime, EventKey) when true and oldest first when false.
//   - offset skips the first offset matching events without reading bodies for entries carrying complete exact summary fields; admitLegacy verifies skipped entries lacking complete summary fields when non-nil.
//   - visit stops streaming as soon as it returns false or a non-nil error.
//
// 契约: docs/wiki/memory/memory-architecture.md#file-segment-store
func (s *FileSegmentStore) QuerySummaryEvents(
	ctx context.Context,
	partitions []int,
	eventTypes []string,
	session event.SessionID,
	startTime, endTime int64,
	keyPrefix string,
	descending bool,
	offset int,
	admitLegacy func(StoredEvent) (bool, error),
	visit func(StoredEvent) (bool, error),
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	scoped := uniqueSortedPartitions(partitions)
	if len(scoped) == 0 {
		return nil
	}
	freshlyLoaded, err := s.ensureSummaryPartitionsLoaded(ctx, scoped)
	if err != nil {
		return err
	}
	s.mu.Lock()
	candidates := s.ensureSummaryIndexLocked().candidates(scoped, eventTypes, session, startTime, endTime, keyPrefix, descending)
	s.mu.Unlock()
	skipped := 0
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		fresh := freshlyLoaded[candidate.partition]
		if offset > 0 && skipped < offset && summaryEntryIsExact(candidate, session) {
			if fresh {
				skipped++
				continue
			}
			verifiedEntry, live, err := s.verifySummaryCandidate(ctx, candidate)
			if err != nil {
				return err
			}
			if !live {
				continue
			}
			if !summaryMatchesTimeWindow(verifiedEntry, startTime, endTime) ||
				!entryMatchesSummary(verifiedEntry, eventTypes, session, keyPrefix) {
				continue
			}
			if summaryEntryIsExact(verifiedEntry, session) {
				skipped++
				continue
			}
			candidate = verifiedEntry
			fresh = true
		}
		stored, live, err := s.readSummaryCandidate(ctx, candidate, fresh)
		if err != nil {
			return err
		}
		if !live {
			continue
		}
		if offset > 0 && skipped < offset {
			if admitLegacy != nil {
				ok, err := admitLegacy(stored)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
			}
			skipped++
			continue
		}
		more, err := visit(stored)
		if err != nil {
			return err
		}
		if !more {
			return nil
		}
	}
	return nil
}

// ensureSummaryPartitionsLoaded populates any unloaded partitions in the summary
// index and reports which partitions were freshly scanned in this call.
func (s *FileSegmentStore) ensureSummaryPartitionsLoaded(ctx context.Context, scoped []int) (map[int]bool, error) {
	freshlyLoaded := make(map[int]bool, len(scoped))
	for attempt := 0; attempt < 2; attempt++ {
		s.mu.Lock()
		idx := s.ensureSummaryIndexLocked()
		gen := idx.gen
		var missing []int
		for _, partition := range scoped {
			if !idx.isLoaded(partition) {
				missing = append(missing, partition)
			}
		}
		s.mu.Unlock()
		if len(missing) == 0 {
			return freshlyLoaded, nil
		}
		entries, err := s.publishedEntriesOf(ctx, missing)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		idx = s.ensureSummaryIndexLocked()
		if idx.gen == gen {
			idx.loadPartitions(missing, entries)
			for _, partition := range missing {
				freshlyLoaded[partition] = true
			}
			s.mu.Unlock()
			return freshlyLoaded, nil
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.ensureSummaryIndexLocked()
	var missing []int
	for _, partition := range scoped {
		if !idx.isLoaded(partition) {
			missing = append(missing, partition)
		}
	}
	if len(missing) == 0 {
		return freshlyLoaded, nil
	}
	entries, err := s.publishedEntriesOf(ctx, missing)
	if err != nil {
		return nil, err
	}
	idx.loadPartitions(missing, entries)
	for _, partition := range missing {
		freshlyLoaded[partition] = true
	}
	return freshlyLoaded, nil
}

// livePublishedIndexPositionLocked verifies that candidate still holds both a live
// durable index entry and a publishing window meta without resurrecting withdrawn entries.
func (s *FileSegmentStore) livePublishedIndexPositionLocked(ctx context.Context, partition int, key event.EventID) (indexPosition, bool, error) {
	verified, named, err := s.indexedPositionInScopeLocked(ctx, durable.Scope{}, partition, key)
	if err != nil || !named {
		return indexPosition{}, false, err
	}
	return s.publishedPositionInScope(ctx, durable.Scope{}, verified)
}

// verifySummaryCandidate verifies that a cached summary candidate remains
// published without reading any event body, evicting withdrawn entries or
// returning the refreshed summary entry.
func (s *FileSegmentStore) verifySummaryCandidate(ctx context.Context, candidate eventSummaryEntry) (eventSummaryEntry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	verified, held, err := s.verifyPublishedSummaryLocked(ctx, candidate.partition, candidate.key)
	if err != nil || !held {
		return eventSummaryEntry{}, false, err
	}
	return summaryEntryFromPosition(candidate.key, verified), true, nil
}

// verifyPublishedSummaryLocked checks durable index and window-meta liveness under s.mu,
// deleting withdrawn entries from memory or refreshing the cached summary entry.
func (s *FileSegmentStore) verifyPublishedSummaryLocked(ctx context.Context, partition int, key event.EventID) (indexPosition, bool, error) {
	verified, held, err := s.livePublishedIndexPositionLocked(ctx, partition, key)
	if err != nil {
		return indexPosition{}, false, err
	}
	if !held {
		s.ensureSummaryIndexLocked().delete(partition, key)
		s.cache.delete(key)
		return indexPosition{}, false, nil
	}
	s.ensureSummaryIndexLocked().upsertEntry(summaryEntryFromPosition(key, verified))
	return verified, true, nil
}

// readSummaryCandidate verifies index liveness against the backing store when
// using a cached partition summary and reads the event body on demand.
func (s *FileSegmentStore) readSummaryCandidate(ctx context.Context, candidate eventSummaryEntry, freshlyLoaded bool) (StoredEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pos := indexPosition{
		partition: candidate.partition,
		window:    candidate.window,
		seq:       candidate.seq,
		commit:    candidate.commit,
		typ:       candidate.typ,
		session:   candidate.session,
		eventTime: candidate.eventTime,
		exactTime: candidate.exactTime,
	}
	if !freshlyLoaded {
		verified, held, err := s.verifyPublishedSummaryLocked(ctx, candidate.partition, candidate.key)
		if err != nil || !held {
			return StoredEvent{}, false, err
		}
		pos = verified
	}
	stored, held, err := s.storedAtInScopeLocked(ctx, durable.Scope{}, candidate.key, pos)
	if err != nil {
		if errors.Is(err, ErrSegmentBodyMissing) {
			_, stillHeld, posErr := s.livePublishedIndexPositionLocked(ctx, candidate.partition, candidate.key)
			if posErr == nil && !stillHeld {
				s.ensureSummaryIndexLocked().delete(candidate.partition, candidate.key)
				s.cache.delete(candidate.key)
				return StoredEvent{}, false, nil
			}
		}
		return StoredEvent{}, false, err
	}
	return stored, held, nil
}

// summaryEntryFromPosition builds one summary entry from a parsed index position.
func summaryEntryFromPosition(key event.EventID, position indexPosition) eventSummaryEntry {
	eventTime := position.eventTime
	if eventTime == 0 {
		eventTime = position.window
	}
	return eventSummaryEntry{
		key:       key,
		partition: position.partition,
		window:    position.window,
		seq:       position.seq,
		commit:    position.commit,
		eventTime: eventTime,
		typ:       position.typ,
		session:   position.session,
		exactTime: position.exactTime,
	}
}

// summaryEntryIsExact reports whether entry carries complete summary fields for
// exact millisecond ordering, type filtering, and requested session filtering.
func summaryEntryIsExact(entry eventSummaryEntry, session event.SessionID) bool {
	return entry.typ != "" && entry.exactTime && (session == "" || entry.session != "")
}

// summaryMatchesTimeWindow reports whether entry falls inside the inclusive
// millisecond bounds [startTime, endTime], with zero leaving a bound open.
func summaryMatchesTimeWindow(entry eventSummaryEntry, startTime, endTime int64) bool {
	if startTime > 0 && entry.eventTime < startTime {
		return false
	}
	if endTime > 0 && entry.eventTime > endTime {
		return false
	}
	return true
}

// summaryEntryLess compares two summary entries under the (eventTime, key) total order.
func summaryEntryLess(a, b eventSummaryEntry, descending bool) bool {
	if a.eventTime != b.eventTime {
		if descending {
			return a.eventTime > b.eventTime
		}
		return a.eventTime < b.eventTime
	}
	if descending {
		return a.key > b.key
	}
	return a.key < b.key
}

// entryMatchesSummary checks the non-time predicates pushdown evaluates in memory.
func entryMatchesSummary(entry eventSummaryEntry, eventTypes []string, session event.SessionID, keyPrefix string) bool {
	if entry.typ != "" && event.CompressionMechanism(entry.typ) {
		return false
	}
	if len(eventTypes) > 0 && entry.typ != "" && !summaryTypeAdmitted(eventTypes, entry.typ) {
		return false
	}
	if session != "" && entry.session != "" && entry.session != session {
		return false
	}
	if keyPrefix != "" && !strings.HasPrefix(string(entry.key), keyPrefix) {
		return false
	}
	return true
}

// summaryTypeAdmitted reports whether eventType is present in admitted types.
func summaryTypeAdmitted(types []string, eventType string) bool {
	for _, admitted := range types {
		if admitted == eventType {
			return true
		}
	}
	return false
}

// uniqueSortedPartitions returns a sorted deduplicated copy of partitions.
func uniqueSortedPartitions(partitions []int) []int {
	if len(partitions) == 0 {
		return nil
	}
	seen := make(map[int]bool, len(partitions))
	out := make([]int, 0, len(partitions))
	for _, partition := range partitions {
		if seen[partition] {
			continue
		}
		seen[partition] = true
		out = append(out, partition)
	}
	sort.Ints(out)
	return out
}
