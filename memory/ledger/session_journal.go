// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
//
// One storage root holds one WAL per range: one for every complete (agent, session)
// address that committed a fact, and one for the framework range the global consumers
// fold. The view a storage root opens is that set: a commit lands in the range its
// batch states, a read answers every range the root holds, and the WAL the view holds
// itself is the root's own log, which is the one a batch of no key lands in.
//
// A range's event family — the event body, its identity index entry and the window meta
// the segment store files — travels in one frame with the seat that range states, so a
// range that states no seat holds no family any reader answers, and a commit whose
// frame landed without it is refused by the read rather than answered as half a fact.
package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

const (
	// sessionRangeDirName names the directory a storage root files the session ranges
	// under: one child per agent and one leaf per session, so two agents that reuse one
	// session name file two WALs and one agent's switch rewrites neither.
	sessionRangeDirName = "sessions"
	// sessionHistoryFileName names the history log one session's superseded records
	// move to: the file beside journal.log that the first move out creates and every
	// later move appends to. It is never journalFileName, so a reader that names the
	// active WALs of a root reads no history record as one.
	sessionHistoryFileName = "history.log"
	// sessionWALSwitchTempSuffix names the file a switch writes the retained records
	// into before it takes the active WAL's name, so a stop inside the rewrite leaves
	// the WAL it started with.
	sessionWALSwitchTempSuffix = ".switch"
	// frameworkRangeDirName names the directory of the framework range: the one WAL the
	// global consumers fold, held beside every session's WAL and never inside one.
	frameworkRangeDirName = "framework"
	// frameworkRangeKey names the framework range in the set of ranges one root holds.
	frameworkRangeKey = frameworkRangeDirName
	// legacySharedDirName names the directory the replaced shared journal was written
	// under: every session's facts landed in the one file it held, so a root carrying it
	// states the layout this build refuses.
	legacySharedDirName = "kv"
	// rangeEmptyPart is the directory name one empty address part is written as. The
	// scope validation refuses an address that names no agent or no session, so this
	// name stands only for a root a caller wrote by hand.
	rangeEmptyPart = "_"
	// rangeHexDigits is the alphabet one escaped byte is written in.
	rangeHexDigits = "0123456789abcdef"
)

// SessionRangeKey answers the storage range key one complete session address maps to.
func SessionRangeKey(addr event.Address) string {
	return sessionRangeKey(addr)
}

// StatSessionWatermarks inspects every session range directory under tier's root via
// os.Stat alone, returning [2]int64{journalBytes, historyBytes} keyed by range key
// without opening any WAL or reading file contents. Non-ranged engines answer nil, nil.
func StatSessionWatermarks(tier *Tier) (map[string][2]int64, error) {
	if tier == nil || tier.Store == nil {
		return nil, nil
	}
	rootKV, ok := tier.Store.(*journalKV)
	if !ok || !rootKV.holdsRanges() {
		return nil, nil
	}
	marks := map[string][2]int64{}
	agentsDir := filepath.Join(rootKV.root, sessionRangeDirName)
	agents, err := os.ReadDir(agentsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return marks, nil
		}
		return nil, err
	}
	for _, agentEntry := range agents {
		if !agentEntry.IsDir() {
			continue
		}
		sessions, err := os.ReadDir(filepath.Join(agentsDir, agentEntry.Name()))
		if err != nil {
			return nil, err
		}
		for _, sessionEntry := range sessions {
			if !sessionEntry.IsDir() {
				continue
			}
			dir := filepath.Join(agentsDir, agentEntry.Name(), sessionEntry.Name())
			jStat, err := os.Stat(filepath.Join(dir, journalFileName))
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, err
			}
			if jStat.IsDir() {
				continue
			}
			var hBytes int64
			if hStat, err := os.Stat(filepath.Join(dir, sessionHistoryFileName)); err == nil && !hStat.IsDir() {
				hBytes = hStat.Size()
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			key := sessionRangeDirName + "/" + agentEntry.Name() + "/" + sessionEntry.Name()
			marks[key] = [2]int64{jStat.Size(), hBytes}
		}
	}
	return marks, nil
}

// sessionRangeKey answers the name one session's range is opened under: the directory
// its WAL is filed in, relative to the storage root.
func sessionRangeKey(addr event.Address) string {
	return sessionRangeDirName + "/" + rangePartOf(string(addr.AgentID)) + "/" + rangePartOf(string(addr.SessionID))
}

// rangePartOf escapes one address part into one directory name: every byte a file name
// may carry as itself is kept and every other byte is written as an underscore beside two
// hex digits, so a part holding a separator, a parent directory or an escape character
// itself states one child of the directory it is filed under and no part reaches a
// directory above the root.
func rangePartOf(part string) string {
	if part == "" {
		return rangeEmptyPart
	}
	var out strings.Builder
	out.Grow(len(part))
	for at := 0; at < len(part); at++ {
		c := part[at]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
			out.WriteByte(c)
		default:
			out.WriteByte('_')
			out.WriteByte(rangeHexDigits[c>>4])
			out.WriteByte(rangeHexDigits[c&0x0f])
		}
	}
	return out.String()
}

// rangeKeyOfBatch answers the range one batch commits to, and empty for the barrier a
// batch of no key completes, which lands in the root's own log; a session range or the
// framework range is named by the scope the batch states, and a batch carrying data
// without one is refused by name (see TestBatchDeletesNameTheirRange).
//   - A batch carrying data under a session scope that names only an agent or only a
//     session is refused by name before any range opens, so the fact lands nowhere
func rangeKeyOfBatch(batch Batch) (string, error) {
	if !batch.carriesData() {
		return "", nil
	}
	if batch.Owner.IsZero() {
		return "", fmt.Errorf("%w: the batch carries %d put(s) and %d delete(s) under no range", durable.ErrScopeMissing, len(batch.Puts), len(batch.Deletes))
	}
	if err := batch.Owner.Validate(); err != nil {
		return "", err
	}
	if addr, session := batch.Owner.Address(); session {
		return sessionRangeKey(addr), nil
	}
	return frameworkRangeKey, nil
}

// eventFamilyKey reports whether one key belongs to the event family of a range: the
// event body, the identity index entry and the window meta the segment store files
// beside the seat their commit states.
func eventFamilyKey(key string) bool {
	partition, rest, held := strings.Cut(key, ":")
	if !held {
		return false
	}
	if _, err := strconv.Atoi(partition); err != nil {
		return false
	}
	return strings.HasPrefix(rest, segmentIndexPrefix) ||
		strings.HasPrefix(rest, "evt:") ||
		strings.HasPrefix(rest, "meta:")
}

// rejectLegacyRootLayout refuses a root that still holds the shared journal this build
// replaced: the one directory every session's facts landed in. The ranges of this build
// derive their directories under the root itself and never write that one, so its
// presence states the old layout, and a root stating it is refused by name instead of
// being read as a session root no range holds.
//   - The refused directory is left exactly as it was: nothing is migrated, cleared or
//     rewritten, so the build that wrote it still reads it
func rejectLegacyRootLayout(root string) error {
	shared := filepath.Join(root, legacySharedDirName)
	if _, err := os.Stat(shared); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return fmt.Errorf("%w: %s holds the shared journal this build replaced and states no session WAL layout", ErrJournalLegacyLayout, shared)
}

// openSessionRoot opens the view of one storage root: the root's own log beside the
// ranges it already holds.
//   - The root's own log is opened for writing only beside a log a writer already created, because an open that created one would file a WAL no fact names in a root that committed none: the first commit naming no scope promotes it
//   - The ranges themselves open on the first commit that names one and on the first read that enumerates them, so an open pays the root it states and no range's log
//   - A session's superseded records move to that session's own history log, and the framework range keeps one append-only WAL
func openSessionRoot(cfg StorageConfig) (*journalKV, error) {
	if err := rejectLegacyRootLayout(cfg.Root); err != nil {
		return nil, err
	}
	ownDir := filepath.Join(cfg.Root, kvDirName)
	if err := rejectLegacyShardLayout(ownDir); err != nil {
		return nil, err
	}
	face := cfg.WriteRights
	if face {
		if _, err := os.Stat(filepath.Join(ownDir, journalFileName)); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			face = false
		}
	}
	own, err := openJournalViewNamed(ownDir, journalFileName, face)
	if err != nil {
		return nil, err
	}
	own.root = cfg.Root
	own.writeRights = cfg.WriteRights
	own.switchSeam = &sessionWALSwitchSeam{}
	own.ranges = map[string]*journalKV{}
	own.rangeSeat = true
	if err := own.refreshSeat(context.Background()); err != nil {
		_ = own.Close()
		return nil, err
	}
	return own, nil
}

// holdsRanges reports whether this view is the one a storage root opened: it carries one
// view per range the root holds, and the log it holds itself is the root's own.
func (k *journalKV) holdsRanges() bool {
	return k != nil && k.ranges != nil
}

// publishesEvents reports whether this range states the seat its event family is
// published under: the seat travels in the same frame as the event, its index and its
// window meta, so a range stating none holds no family a reader answers. The framework
// range states no event family at all, so it answers every key it holds.
func (k *journalKV) publishesEvents() bool {
	if k == nil || !k.gatesEventFamily {
		return true
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.seatStated
}

// refreshSeat states whether this range's WAL holds a seat, which is the statement that
// publishes its event family.
func (k *journalKV) refreshSeat(ctx context.Context) error {
	if !k.gatesEventFamily {
		return nil
	}
	pairs, err := k.readOwnRange(ctx, Fetch{Key: storeSeatKey})
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.seatStated = len(pairs) > 0
	if len(pairs) > 0 {
		var seat storeSeat
		if json.Unmarshal(pairs[0].Value, &seat) == nil {
			k.seatPartitions = append([]int(nil), seat.Partitions...)
		}
	} else {
		k.seatPartitions = nil
	}
	return nil
}

// rangeView answers the view of one range, opening the range the first time a commit or
// a read names it.
func (k *journalKV) rangeView(ctx context.Context, key string) (*journalKV, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.openRangeLocked(ctx, key)
}

// openRangeLocked opens the view of one range unless this view already holds it. The
// caller holds the lock.
//   - A session's view opens its history log beside its WAL, so a fact that left the active WAL by identity is answered from where the switch confirmed it
//   - The framework range holds no history: every fact of the global consumers stays in its one append-only WAL
//   - A session's view holds its descriptors for the operation that names it and gives them up when that operation ends, so the descriptors a resident process holds never grow with the sessions it served; the framework range and the root's own log are one each and keep theirs
func (k *journalKV) openRangeLocked(ctx context.Context, key string) (*journalKV, error) {
	if view, held := k.ranges[key]; held {
		return view, nil
	}
	dir := filepath.Join(k.root, filepath.FromSlash(key))
	name, session := journalFileName, true
	if key == frameworkRangeKey {
		name, session = frameworkJournalFileName, false
	}
	view, err := openRangeState(ctx, dir, name, session, k.writeRights, k.switchSeam)
	if err != nil {
		return nil, err
	}
	k.ranges[key] = view
	return view, nil
}

// openRangeState opens the log one range files beside the state that belongs to it: the
// history log a session's records move to and the seat it publishes.
//   - A view holding the root's write rights opens the files and states them, and one holding none reads beside that writer and states nothing
//   - The directory and the file name it opened are kept on the view, so the operation that takes its descriptors back after a release opens the same log
func openRangeState(ctx context.Context, dir, name string, session, writeRights bool, seam *sessionWALSwitchSeam) (*journalKV, error) {
	view, err := openJournalViewNamed(dir, name, writeRights)
	if err != nil {
		return nil, err
	}
	view.writeRights = writeRights
	view.rangeDir, view.rangeName = dir, name
	view.rangeSession = session
	view.rangeSeat = session
	view.gatesEventFamily = session
	view.switchSeam = seam
	if session {
		history, err := openSessionHistory(dir, writeRights)
		if err != nil {
			_ = view.Close()
			return nil, err
		}
		view.history = history
	}
	view.opening = true
	if err := view.refreshSeat(ctx); err != nil {
		_ = view.Close()
		return nil, err
	}
	view.opening = false
	return view, nil
}

// childViews answers the ranges the root holds beside its own log, in name order, opening
// each one the first time it is enumerated: a range is a directory the root holds a log
// under, so the enumeration pays one listing of the root and one open per range.
func (k *journalKV) childViews(ctx context.Context) ([]*journalKV, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.rangesRead {
		if err := k.openHeldRangesLocked(ctx); err != nil {
			return nil, err
		}
		k.rangesRead = true
	}
	keys := make([]string, 0, len(k.ranges))
	for key := range k.ranges {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	views := make([]*journalKV, 0, len(keys))
	for _, key := range keys {
		views = append(views, k.ranges[key])
	}
	return views, nil
}

// openHeldRangesLocked opens every range the root holds a log for. The caller holds the
// lock. A root that holds no range lists the two directories and opens none.
func (k *journalKV) openHeldRangesLocked(ctx context.Context) error {
	if rangeHoldsLog(filepath.Join(k.root, frameworkRangeDirName), frameworkJournalFileName) {
		if _, err := k.openRangeLocked(ctx, frameworkRangeKey); err != nil {
			return err
		}
	}
	agents, err := os.ReadDir(filepath.Join(k.root, sessionRangeDirName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, agent := range agents {
		if !agent.IsDir() {
			continue
		}
		held, err := os.ReadDir(filepath.Join(k.root, sessionRangeDirName, agent.Name()))
		if err != nil {
			return err
		}
		for _, session := range held {
			if !session.IsDir() {
				continue
			}
			key := sessionRangeDirName + "/" + agent.Name() + "/" + session.Name()
			if !rangeHoldsLog(filepath.Join(k.root, filepath.FromSlash(key)), journalFileName) {
				continue
			}
			if _, err := k.openRangeLocked(ctx, key); err != nil {
				return err
			}
		}
	}
	return nil
}

// rangeHoldsLog reports whether one range directory holds a log under the name the range
// states: a directory a writer never opened states none, so the enumeration opens no view
// of it.
func rangeHoldsLog(dir, name string) bool {
	stat, err := os.Stat(filepath.Join(dir, name))
	return err == nil && !stat.IsDir()
}

// readRangeView answers the view of one named scope without enumerating sibling ranges
// or creating a WAL directory when none exists on disk.
func (k *journalKV) readRangeView(ctx context.Context, scope durable.Scope) (*journalKV, error) {
	key, err := rangeKeyOfScope(scope)
	if err != nil {
		return nil, err
	}
	return k.readRangeByKey(ctx, key)
}

// readRangeByKey answers the view of one range key without enumerating sibling ranges
// or creating a WAL directory when none exists on disk.
func (k *journalKV) readRangeByKey(ctx context.Context, key string) (*journalKV, error) {
	if !k.holdsRanges() {
		return k, nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return nil, ErrReadAfterClose
	}
	if view, held := k.ranges[key]; held {
		return view, nil
	}
	name := journalFileName
	if key == frameworkRangeKey {
		name = frameworkJournalFileName
	}
	if !rangeHoldsLog(filepath.Join(k.root, filepath.FromSlash(key)), name) {
		return nil, nil
	}
	return k.openRangeLocked(ctx, key)
}

// EachHotIndexInRangeNewestFirstUntil streams the hot WAL index of one range key in
// commit order without opening sibling session ranges.
func EachHotIndexInRangeNewestFirstUntil(ctx context.Context, tier *Tier, rangeKey string, visit func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error)) error {
	if tier == nil || tier.Segments == nil {
		return nil
	}
	rootKV, ok := tier.Store.(*journalKV)
	if !ok || !rootKV.holdsRanges() {
		return tier.Segments.EachHotIndexNewestFirstUntil(ctx, visit)
	}
	view, err := rootKV.readRangeByKey(ctx, rangeKey)
	if err != nil || view == nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	walked := map[event.EventID]struct{}{}
	return view.eachHotNewestFirstOwnRange(ctx, func(rawKey string) (bool, error) {
		partition, key, named := segmentIndexEntry(rawKey)
		if !named {
			return true, nil
		}
		if _, placed := walked[key]; placed {
			return true, nil
		}
		pairs, err := view.readOwnRange(ctx, Fetch{Key: rawKey})
		if err != nil {
			return false, err
		}
		if len(pairs) == 0 {
			return false, fmt.Errorf("%w: the commit order named %s and the store holds no value for it", ErrJournalCorrupt, rawKey)
		}
		value := pairs[0].Value
		tier.Segments.indexWalkValueBytes.Add(int64(len(value)))
		tier.Segments.indexWalkValueReads.Add(1)
		position, named := indexPositionOf(partition, value)
		if !named {
			return true, nil
		}
		walked[key] = struct{}{}
		tier.Segments.indexWalkVisits.Add(1)
		return visit(key, position.partition, position.seq, position.typ, position.session)
	})
}

// EachCommittedInRangeNewestFirst streams committed pairs of one range key newest first
// without opening sibling session ranges.
func EachCommittedInRangeNewestFirst(ctx context.Context, tier *Tier, rangeKey string, visit func(key string, value []byte) (bool, error)) error {
	if tier == nil || tier.Store == nil {
		return nil
	}
	rootKV, ok := tier.Store.(*journalKV)
	if !ok || !rootKV.holdsRanges() {
		if ordered, holds := tier.Store.(CommitOrder); holds {
			return ordered.EachCommittedNewestFirst(ctx, visit)
		}
		return nil
	}
	view, err := rootKV.readRangeByKey(ctx, rangeKey)
	if err != nil || view == nil {
		return err
	}
	return view.eachCommittedNewestFirstOwnRangeValue(ctx, visit)
}

// GetEventInRange reads one committed event by identity and partition inside one named
// range key without enumerating sibling session ranges.
func GetEventInRange(ctx context.Context, tier *Tier, rangeKey string, key event.EventID, partition int) (StoredEvent, bool, error) {
	if tier == nil || tier.Segments == nil {
		return StoredEvent{}, false, nil
	}
	rootKV, ok := tier.Store.(*journalKV)
	if !ok || !rootKV.holdsRanges() {
		return tier.Segments.GetEventInPartition(ctx, key, partition)
	}
	view, err := rootKV.readRangeByKey(ctx, rangeKey)
	if err != nil || view == nil {
		return StoredEvent{}, false, err
	}
	idxPairs, err := view.readOwnRange(ctx, Fetch{Key: segmentIndexKey(partition, key)})
	if err != nil || len(idxPairs) == 0 {
		return StoredEvent{}, false, err
	}
	pos, named := indexPositionOf(partition, idxPairs[0].Value)
	if !named {
		return StoredEvent{}, false, nil
	}
	metaPairs, err := view.readOwnRange(ctx, Fetch{Key: windowMetaKey(pos.partition, pos.window)})
	if err != nil || len(metaPairs) == 0 {
		return StoredEvent{}, false, err
	}
	bodyPairs, err := view.readOwnRange(ctx, Fetch{Key: segmentBodyKey(pos)})
	if err != nil {
		return StoredEvent{}, false, err
	}
	if len(bodyPairs) == 0 {
		return StoredEvent{}, false, fmt.Errorf("%w: %s", ErrSegmentBodyMissing, key)
	}
	return StoredEvent{
		Key:         key,
		PartitionID: pos.partition,
		WindowTS:    pos.window,
		Seq:         pos.seq,
		Body:        append([]byte(nil), bodyPairs[0].Value...),
	}, true, nil
}

// Read answers the pairs the fetch names across every range the root states: the root's
// own log first, then the framework range, then each session's WAL in name order. A key
// is answered from the one range that owns it, and a seat is answered as the aggregate
// the ranges state, so a reader of the count sums the ranges instead of reading a value
// one batch shared with every other range. When fetch.Owner names one scope, only that
// range is consulted.
//   - A session range stating no seat answers none of its event family, so a family whose
//     commit landed without its seat is not answered as half a fact
func (k *journalKV) Read(ctx context.Context, fetch Fetch) ([]Pair, error) {
	if !fetch.Owner.IsZero() {
		if !k.holdsRanges() {
			if err := fetch.Owner.Validate(); err != nil {
				return nil, err
			}
			return k.readOwnRange(ctx, fetch)
		}
		view, err := k.readRangeView(ctx, fetch.Owner)
		if err != nil || view == nil {
			return nil, err
		}
		if fetch.Key != "" && fetch.Key != storeSeatKey && !view.answersKey(fetch.Key) {
			return nil, nil
		}
		return view.readOwnRange(ctx, fetch)
	}
	if !k.holdsRanges() {
		return k.readOwnRange(ctx, fetch)
	}
	if fetch.Key == storeSeatKey {
		return k.readAggregateSeat(ctx)
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Pair, 0, 8)
	for _, view := range views {
		if fetch.Key != "" && !view.answersKey(fetch.Key) {
			continue
		}
		pairs, err := view.readOwnRange(ctx, fetch)
		if err != nil {
			return nil, err
		}
		if fetch.Key != "" && len(pairs) > 0 {
			return pairs, nil
		}
		out = append(out, pairs...)
	}
	if fetch.Key == "" {
		sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	}
	return out, nil
}

// readKeyAcrossRanges answers every statement of one key the ranges of this root hold,
// in the order Read answers them: the root's own log, the framework range, then each
// session's WAL in name order.
//   - It is the read of a key the ranges state as a family: a commit lands in the range its scope names, so the record of a family one identity registers under several owners is stated by the range of each of them, and the range that answers first states the scopes it was filed with alone
//   - A view holding no ranges answers the one statement of its own log, so a single-WAL view reads the same statement through this face as through Read
func (k *journalKV) readKeyAcrossRanges(ctx context.Context, key string) ([]Pair, error) {
	if !k.holdsRanges() {
		return k.readOwnRange(ctx, Fetch{Key: key})
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Pair, 0, len(views))
	for _, view := range views {
		if !view.answersKey(key) {
			continue
		}
		pairs, err := view.readOwnRange(ctx, Fetch{Key: key})
		if err != nil {
			return nil, err
		}
		out = append(out, pairs...)
	}
	return out, nil
}

// statesHotKey reports whether any range answering key holds or withdraws it in its
// active hot WAL, without reading any session history.log file.
func (k *journalKV) statesHotKey(key string) bool {
	if k == nil {
		return false
	}
	if !k.holdsRanges() {
		return k.statesHot(key)
	}
	views, err := k.rangeViews(context.Background())
	if err != nil {
		return false
	}
	for _, view := range views {
		if !view.answersKey(key) {
			continue
		}
		if view.statesHot(key) {
			return true
		}
	}
	return false
}

func (k *journalKV) answersKey(key string) bool {
	if !k.rangeSession || !eventFamilyKey(key) {
		return true
	}
	if !k.publishesEvents() {
		return false
	}
	return k.matchesSessionEventPartition(key)
}

// matchesSessionEventPartition checks whether an event-family key belongs to one of
// the partitions stated by this session range's monotonic seat or active hot WAL.
func (k *journalKV) matchesSessionEventPartition(key string) bool {
	wantPrefixStr, _, ok := strings.Cut(key, ":")
	if !ok {
		return true
	}
	wantPart, partErr := strconv.Atoi(wantPrefixStr)
	if partErr != nil {
		return true
	}
	wantPrefix := wantPrefixStr + ":"
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.seatPartitions) > 0 {
		for _, p := range k.seatPartitions {
			if p == wantPart {
				return true
			}
		}
		return false
	}
	if k.history != nil && k.history.stated {
		return true
	}
	if err := k.takeRangeHandlesLocked(context.Background()); err != nil {
		return true
	}
	defer k.dropRangeHandlesLocked()
	if k.log == nil {
		return true
	}
	matched, err := k.log.keys(wantPrefix)
	if err != nil || len(matched) > 0 {
		return true
	}
	allHot, err := k.log.keys("")
	if err != nil {
		return true
	}
	for _, existing := range allHot {
		if eventFamilyKey(existing) {
			return false
		}
	}
	return true
}

// rangeViews answers the root's own view beside every range it holds, in the order a read
// answers them.
func (k *journalKV) rangeViews(ctx context.Context) ([]*journalKV, error) {
	children, err := k.childViews(ctx)
	if err != nil {
		return nil, err
	}
	return append([]*journalKV{k}, children...), nil
}

// Keys answers the keys the prefix names across every range the root states, in key
// order, without reading a value.
func (k *journalKV) Keys(ctx context.Context, prefix string) ([]string, error) {
	if !k.holdsRanges() {
		return k.keysOwnRange(ctx, prefix)
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return nil, err
	}
	stated := make(map[string]struct{}, 16)
	for _, view := range views {
		keys, err := view.keysOwnRange(ctx, prefix)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			stated[key] = struct{}{}
		}
	}
	out := make([]string, 0, len(stated))
	for key := range stated {
		out = append(out, key)
	}
	sort.Strings(out)
	return out, nil
}

// Namespaces answers the key namespaces every range the root states carries, without
// reading a value.
func (k *journalKV) Namespaces(ctx context.Context) ([]string, error) {
	if !k.holdsRanges() {
		return k.namespacesOwnRange(ctx)
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return nil, err
	}
	stated := make(map[string]struct{}, 8)
	for _, view := range views {
		namespaces, err := view.namespacesOwnRange(ctx)
		if err != nil {
			return nil, err
		}
		for _, namespace := range namespaces {
			stated[namespace] = struct{}{}
		}
	}
	out := make([]string, 0, len(stated))
	for namespace := range stated {
		out = append(out, namespace)
	}
	sort.Strings(out)
	return out, nil
}

// Commit applies one batch behind the barrier of the range it states: a batch naming a
// session or the framework range lands in that range's WAL alone, and a barrier of no
// key lands in the root's own log.
func (k *journalKV) Commit(ctx context.Context, batch Batch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !k.holdsRanges() {
		return k.commitOwnRange(ctx, batch)
	}
	key, err := rangeKeyOfBatch(batch)
	if err != nil {
		return err
	}
	if key == "" {
		if err := k.commitOwnRange(ctx, batch); err != nil {
			return err
		}
		return k.syncRanges(ctx)
	}
	view, err := k.rangeView(ctx, key)
	if err != nil {
		return err
	}
	return view.commitOwnRange(ctx, batch)
}

// syncRanges completes a barrier over every range this view already opened, so the
// barrier a caller completes states the ranges it read as well as its own log. A range no
// commit opened is not opened by a barrier: the barrier of a commit already covered it.
func (k *journalKV) syncRanges(ctx context.Context) error {
	k.mu.Lock()
	keys := make([]string, 0, len(k.ranges))
	for key := range k.ranges {
		keys = append(keys, key)
	}
	views := make([]*journalKV, 0, len(keys))
	sort.Strings(keys)
	for _, key := range keys {
		views = append(views, k.ranges[key])
	}
	k.mu.Unlock()
	for _, view := range views {
		if err := view.commitOwnRange(ctx, Batch{}); err != nil {
			return err
		}
	}
	return nil
}

// readAggregateSeat answers the seat one reader of the whole store reads: the count every
// range states summed, the greatest commit sequence any range assigned, and the partitions
// the ranges file an index entry in. A root whose ranges state no seat states none, which
// is the answer the store derives its count from the index under.
func (k *journalKV) readAggregateSeat(ctx context.Context) ([]Pair, error) {
	seat, stated, err := k.aggregateSeat(ctx)
	if err != nil || !stated {
		return nil, err
	}
	value, err := json.Marshal(seat)
	if err != nil {
		return nil, err
	}
	return []Pair{{Key: storeSeatKey, Value: value}}, nil
}

// aggregateSeat sums the seat every range of the root states. The caller reads the answer
// it states instead of a value one commit shared with every other range, so the counts of
// two sessions never land in one statement and no range's count stands for the store's.
func (k *journalKV) aggregateSeat(ctx context.Context) (storeSeat, bool, error) {
	views, err := k.rangeViews(ctx)
	if err != nil {
		return storeSeat{}, false, err
	}
	merged := storeSeat{}
	stated := false
	for _, view := range views {
		pairs, err := view.readOwnRange(ctx, Fetch{Key: storeSeatKey})
		if err != nil {
			return storeSeat{}, false, err
		}
		if len(pairs) == 0 {
			continue
		}
		var seat storeSeat
		if err := json.Unmarshal(pairs[0].Value, &seat); err != nil {
			continue
		}
		stated = true
		merged.Count += seat.Count
		if seat.CommitSeq > merged.CommitSeq {
			merged.CommitSeq = seat.CommitSeq
		}
		for _, partition := range seat.Partitions {
			merged.Partitions = withPartition(merged.Partitions, partition)
		}
	}
	return merged, stated, nil
}

// localizeSeatLocked restates the seat one commit carries as the seat of this range: the
// count of this range's events one past, the greatest commit sequence it assigned and the
// partitions it files an index entry in. The caller holds the lock.
//   - The count is this range's alone, so the aggregate a reader sums is the count of every event the store holds and no range restates another range's events
//   - The commit sequence and the partitions only grow, so a frame that landed without its barrier naming the outcome leaves them stated instead of dropping them
func (k *journalKV) localizeSeatLocked(batch Batch) (Batch, error) {
	if !k.rangeSeat {
		return batch, nil
	}
	at := -1
	for idx, put := range batch.Puts {
		if put.Key == storeSeatKey {
			at = idx
			break
		}
	}
	if at < 0 {
		return batch, nil
	}
	var stated storeSeat
	if err := json.Unmarshal(batch.Puts[at].Value, &stated); err != nil {
		return Batch{}, fmt.Errorf("tagent: decode the seat of %s: %w", k.log.dir, err)
	}
	var prior storeSeat
	value, held, err := k.valueLocked(storeSeatKey)
	if err != nil {
		return Batch{}, err
	}
	if held {
		if err := json.Unmarshal(value, &prior); err != nil {
			return Batch{}, fmt.Errorf("%w: the seat of %s does not decode: %w", ErrJournalCorrupt, k.log.dir, err)
		}
	}
	next := storeSeat{Count: prior.Count + 1, CommitSeq: stated.CommitSeq}
	for _, partition := range prior.Partitions {
		next.Partitions = withPartition(next.Partitions, partition)
	}
	for _, partition := range stated.Partitions {
		next.Partitions = withPartition(next.Partitions, partition)
	}
	if prior.CommitSeq > next.CommitSeq {
		next.CommitSeq = prior.CommitSeq
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return Batch{}, fmt.Errorf("tagent: encode the seat of %s: %w", k.log.dir, err)
	}
	puts := append([]Pair(nil), batch.Puts...)
	puts[at] = Pair{Key: storeSeatKey, Value: encoded}
	batch.Puts = puts
	return batch, nil
}

// EachCommittedNewestFirst names each held key once, newest commit first, from every range
// the root states: the order is the order of the range a key belongs to, because one commit
// of the root belongs to one range and no range numbers another range's commits.
func (k *journalKV) EachCommittedNewestFirst(ctx context.Context, visit func(key string, value []byte) (bool, error)) error {
	if !k.holdsRanges() {
		return k.eachCommittedNewestFirstOwnRangeValue(ctx, visit)
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return err
	}
	for _, view := range views {
		var stopped bool
		if err := view.eachCommittedNewestFirstOwnRangeValue(ctx, func(key string, value []byte) (bool, error) {
			more, err := visit(key, value)
			stopped = !more || err != nil
			return more, err
		}); err != nil {
			return err
		}
		if stopped {
			return nil
		}
	}
	return nil
}

// eachCommittedNewestFirstOwnRangeValue names each held key of this view's own log once,
// newest commit first, with its newest value.
//   - A false visit result stops the walk before older records are read.
//   - A session range extends the same snapshot walk behind the hot order with the keys its history log states, so a key that left the WAL is named with the value the record that carries it holds.
//   - The view is unlocked during visits; a session WAL switch waits for the walk to finish, because replacing the log closes the files the walk reads.
func (k *journalKV) eachCommittedNewestFirstOwnRangeValue(ctx context.Context, visit func(key string, value []byte) (bool, error)) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return ErrReadAfterClose
	}
	if err := k.maintenanceFailureLocked(); err != nil {
		return err
	}
	if err := k.takeRangeHandlesLocked(ctx); err != nil {
		return err
	}
	defer k.dropRangeHandlesLocked()
	k.walks++
	defer func() {
		if finishErr := k.finishWalkLocked(); finishErr != nil {
			err = errors.Join(err, finishErr)
		}
	}()
	stopped := false
	step := func(key string, value []byte) (bool, error) {
		k.mu.Unlock()
		defer k.mu.Lock()
		more, err := visit(key, value)
		if err != nil || !more {
			stopped = true
			return more, err
		}
		return more, nil
	}
	if k.history == nil {
		return k.log.eachKeyNewestFirstValue(step)
	}
	if err := k.log.eachKeyNewestFirstValue(step); err != nil || stopped {
		return err
	}
	if k.history == nil || !k.history.stated {
		return nil
	}
	return k.eachHistoricalNewestFirstLocked(k.hotStatesLocked(), func(key string, value []byte) (bool, error) {
		more, err := visit(key, value)
		if err != nil || !more {
			stopped = true
		}
		return more, err
	})
}

// eachHistoricalNewestFirstLocked walks the keys this session's history log states
// behind the hot snapshot, hands each to visit with the value its frame carries, and
// stops where visit asks. The caller holds the lock, and the walk hands the view back
// before each visit.
//   - A key the hot snapshot states, whether held or deleted, is skipped so one key is
//     named once, and so is a key the walk already named.
func (k *journalKV) eachHistoricalNewestFirstLocked(stated func(key string) bool, visit func(key string, value []byte) (bool, error)) error {
	return k.history.navigation.eachNewestFirst(stated, func(key string, value []byte) (bool, error) {
		k.mu.Unlock()
		defer k.mu.Lock()
		return visit(key, value)
	})
}

// eachCommittedNewestFirst answers each held key of this view once, newest commit first,
// from every range the root states.
func (k *journalKV) eachCommittedNewestFirst(ctx context.Context, visit func(key string) (bool, error)) error {
	if !k.holdsRanges() {
		return k.eachCommittedNewestFirstOwnRange(ctx, visit)
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return err
	}
	for _, view := range views {
		var stopped bool
		if err := view.eachCommittedNewestFirstOwnRange(ctx, func(key string) (bool, error) {
			more, err := visit(key)
			stopped = !more || err != nil
			return more, err
		}); err != nil {
			return err
		}
		if stopped {
			return nil
		}
	}
	return nil
}

// eachHotCommittedNewestFirst names each held key of the active WAL of every range the root
// states once, newest commit first, and names no key a history log carries.
//   - The order is the order of the range a key belongs to, on the terms eachCommittedNewestFirst states
//   - A caller that reads the statements a run holds now names the records its WALs state and never the records a switch replaced, so a walk over the live index costs the live work of every range whatever history stands behind it
//   - A key the newest commit that touched it deleted is not held and is named by no walk, exactly as the full walk states it
func (k *journalKV) eachHotCommittedNewestFirst(ctx context.Context, visit func(key string) (bool, error)) error {
	if !k.holdsRanges() {
		return k.eachHotNewestFirstOwnRange(ctx, visit)
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return err
	}
	for _, view := range views {
		var stopped bool
		if err := view.eachHotNewestFirstOwnRange(ctx, func(key string) (bool, error) {
			more, err := visit(key)
			stopped = !more || err != nil
			return more, err
		}); err != nil {
			return err
		}
		if stopped {
			return nil
		}
	}
	return nil
}

// eachHotCommittedInScopeNewestFirst names each held key of the active WAL inside scope,
// newest commit first, without opening sibling ranges or reading history logs.
func (k *journalKV) eachHotCommittedInScopeNewestFirst(ctx context.Context, scope durable.Scope, visit func(key string) (bool, error)) error {
	if scope.IsZero() {
		return k.eachHotCommittedNewestFirst(ctx, visit)
	}
	if !k.holdsRanges() {
		if err := scope.Validate(); err != nil {
			return err
		}
		return k.eachHotNewestFirstOwnRange(ctx, visit)
	}
	view, err := k.readRangeView(ctx, scope)
	if err != nil || view == nil {
		return err
	}
	return view.eachHotNewestFirstOwnRange(ctx, visit)
}

// EachCommittedNewestFirstFrom names held keys from a commit through every range the root
// states.
func (k *journalKV) EachCommittedNewestFirstFrom(ctx context.Context, from int64, visit func(key string, value []byte) (bool, error)) error {
	return k.eachCommittedNewestFirstFrom(ctx, from, visit)
}

// eachCommittedNewestFirstFrom answers the walk one range states, entered at the commit the
// caller names: the byte belongs to the range it was read from, so a range whose order ends
// before it is walked from its newest commit.
func (k *journalKV) eachCommittedNewestFirstFrom(ctx context.Context, from int64, visit func(key string, value []byte) (bool, error)) error {
	if !k.holdsRanges() {
		return k.eachCommittedNewestFirstFromOwnRange(ctx, from, visit)
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return err
	}
	for _, view := range views {
		var stopped bool
		if err := view.eachCommittedNewestFirstFromOwnRange(ctx, from, func(key string, value []byte) (bool, error) {
			more, err := visit(key, value)
			stopped = !more || err != nil
			return more, err
		}); err != nil {
			return err
		}
		if stopped {
			return nil
		}
	}
	return nil
}

// OrderLineEnd answers the byte the commit that last stated one key ends at, in the range
// that states it: the byte belongs to that range's order file, so the walk entered at it
// reads the range it came from.
func (k *journalKV) OrderLineEnd(ctx context.Context, key string) (int64, bool, error) {
	if !k.holdsRanges() {
		return k.orderLineEndOwnRange(ctx, key)
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return 0, false, err
	}
	for _, view := range views {
		if !view.answersKey(key) {
			continue
		}
		at, held, err := view.orderLineEndOwnRange(ctx, key)
		if err != nil || held {
			return at, held, err
		}
	}
	return 0, false, nil
}

// EachStatementInScopeNewestFirst answers every committed statement of key inside scope,
// newest first, or across every range when scope is zero.
func (k *journalKV) EachStatementInScopeNewestFirst(ctx context.Context, scope durable.Scope, key string, visit func(value []byte, deleted bool) (bool, error)) error {
	if scope.IsZero() {
		return k.EachStatementNewestFirst(ctx, key, visit)
	}
	if !k.holdsRanges() {
		if err := scope.Validate(); err != nil {
			return err
		}
		return k.eachStatementNewestFirstOwnRange(ctx, key, visit)
	}
	view, err := k.readRangeView(ctx, scope)
	if err != nil || view == nil {
		return err
	}
	if !view.answersKey(key) {
		return nil
	}
	return view.eachStatementNewestFirstOwnRange(ctx, key, visit)
}

// EachStatementNewestFirst answers every committed statement of one key across the ranges
// this view holds, newest first, so a caller that refuses a statement reads the one behind
// it. It answers a withdrawal as the tombstone the commit filed, and it stops where visit
// answers false.
func (k *journalKV) EachStatementNewestFirst(ctx context.Context, key string, visit func(value []byte, deleted bool) (bool, error)) error {
	if !k.holdsRanges() {
		return k.eachStatementNewestFirstOwnRange(ctx, key, visit)
	}
	views, err := k.rangeViews(ctx)
	if err != nil {
		return err
	}
	for _, view := range views {
		if !view.answersKey(key) {
			continue
		}
		var stopped bool
		if err := view.eachStatementNewestFirstOwnRange(ctx, key, func(value []byte, deleted bool) (bool, error) {
			more, err := visit(value, deleted)
			stopped = !more || err != nil
			return more, err
		}); err != nil {
			return err
		}
		if stopped {
			return nil
		}
	}
	return nil
}

// eachStatementNewestFirstOwnRange answers the statements of one key this range states,
// newest first: the statements its active WAL carries, then the statements its history log
// carries. A switch moves the records the newest checkpoint supersedes out of the WAL, so
// the statement a caller refuses may sit beside the one the history log still holds.
//   - The view is unlocked during visits, and the walk is counted, because a session WAL
//     switch waits for the reads that hold its files
func (k *journalKV) eachStatementNewestFirstOwnRange(ctx context.Context, key string, visit func(value []byte, deleted bool) (bool, error)) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return ErrReadAfterClose
	}
	if err := k.maintenanceFailureLocked(); err != nil {
		return err
	}
	if err := k.takeRangeHandlesLocked(ctx); err != nil {
		return err
	}
	defer k.dropRangeHandlesLocked()
	k.walks++
	defer func() {
		if finishErr := k.finishWalkLocked(); finishErr != nil {
			err = errors.Join(err, finishErr)
		}
	}()
	stopped := false
	step := func(value []byte, deleted bool) (bool, error) {
		k.mu.Unlock()
		defer k.mu.Lock()
		more, err := visit(value, deleted)
		if err != nil || !more {
			stopped = true
			return more, err
		}
		return more, nil
	}
	if err := k.log.addr.eachStatementNewestFirstOf(key, k.log.addr.orderSize, step); err != nil || stopped {
		return err
	}
	if k.history == nil {
		return nil
	}
	return k.history.eachStatementNewestFirst(key, step)
}

// rangeJournalBytesOpen answers the journal bytes every range this view holds replayed at
// its open, so a boot measure states the reads of the ranges beside its own.
func (k *journalKV) rangeJournalBytesOpen() int64 {
	total := int64(0)
	for _, view := range k.heldRanges() {
		total += view.log.openReadBytes()
	}
	return total
}

// heldRanges answers the ranges this view already opened, in name order, without opening
// another: a measure states what the view read and never what a listing would open.
func (k *journalKV) heldRanges() []*journalKV {
	if !k.holdsRanges() {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	keys := make([]string, 0, len(k.ranges))
	for key := range k.ranges {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	views := make([]*journalKV, 0, len(keys))
	for _, key := range keys {
		views = append(views, k.ranges[key])
	}
	return views
}

// AppendOrdered enters one record of the batch in the order of the range it states.
func (k *journalKV) AppendOrdered(ctx context.Context, batch Batch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !k.holdsRanges() {
		return k.appendOrderedOwnRange(ctx, batch)
	}
	key, err := rangeKeyOfBatch(batch)
	if err != nil {
		return err
	}
	if key == "" {
		return k.appendOrderedOwnRange(ctx, batch)
	}
	view, err := k.rangeView(ctx, key)
	if err != nil {
		return err
	}
	return view.appendOrderedOwnRange(ctx, batch)
}

// sessionCheckpointCut is the cut one committed batch files for one session: the
// identity of the checkpoint fact beside the facts its slices state as required.
type sessionCheckpointCut struct {
	// factKey is the identity of the checkpoint fact the cut committed.
	factKey event.EventID
	// required names the committed facts the checkpoint's slices still read back.
	required []event.EventID
}

// sessionCheckpointCutOf answers the cut one batch files for one session, and
// whether the batch files one at all. The recognition reads what the commit states:
// the index entry's carried frozen type and session, and the event body beside it
// for the identities the slices require. No key spelling is parsed, so a cut filed
// under any key the coordinator chooses is recognized by the type it declares.
//   - A batch carrying no index entry of the checkpoint type filed under this session states no cut, so a plain commit switches nothing
//   - A batch whose checkpoint index states no event body, or a body this build cannot read, is refused by name as ErrSessionCutUnreadable beside the recognized cut: the retention of the session depends on the slices, so no record may move on a guess, and the refusal says what the checkpoint failed to state rather than reporting the log as damaged
func sessionCheckpointCutOf(batch Batch, session event.SessionID) (sessionCheckpointCut, bool, error) {
	if session == "" {
		return sessionCheckpointCut{}, false, nil
	}
	for _, put := range batch.Puts {
		partition, id, index := segmentIndexEntry(put.Key)
		if !index {
			continue
		}
		position, stated := indexPositionOf(partition, put.Value)
		if !stated || position.typ != event.TypeCheckpoint || position.session != session {
			continue
		}
		cut := sessionCheckpointCut{factKey: id}
		bodyKey := fmt.Sprintf("%d:evt:%d:%d", partition, position.window, position.seq)
		var body []byte
		for _, candidate := range batch.Puts {
			if candidate.Key == bodyKey {
				body = candidate.Value
				break
			}
		}
		if body == nil {
			return cut, true, fmt.Errorf("%w: the checkpoint %s of session %s states no event body in its batch", ErrSessionCutUnreadable, id, session)
		}
		var wire struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			return cut, true, fmt.Errorf("%w: the event body of checkpoint %s: %w", ErrSessionCutUnreadable, id, err)
		}
		var payload event.CheckpointPayload
		if err := json.Unmarshal([]byte(wire.Message.Content), &payload); err != nil {
			return cut, true, fmt.Errorf("%w: the checkpoint payload of %s: %w", ErrSessionCutUnreadable, id, err)
		}
		for _, slice := range payload.Slices {
			cut.required = append(cut.required, slice.RequiredFacts...)
		}
		return cut, true, nil
	}
	return sessionCheckpointCut{}, false, nil
}

// sessionWALFrame is one frame of a session WAL as the switch reads it: the bytes
// the log holds for it and the fact identity it states.
type sessionWALFrame struct {
	// begin and end are the log bytes the whole frame spans.
	begin int64
	end   int64
	// identity names the fact the frame states: the event identities its index
	// entries name, or the checksum of its payload beside a frame that names none.
	identity string
	// facts are the event identities whose index entries the frame carries.
	facts []event.EventID
}

// sessionWALFrameIdentity answers the fact identity of one frame: the event
// identities its index entries name, so a record committed twice states one
// identity, or the checksum of its payload beside a record that names no event.
func sessionWALFrameIdentity(payload []byte, spans journalSpans) string {
	facts := make([]string, 0, len(spans.puts))
	for _, put := range spans.puts {
		if _, id, index := segmentIndexEntry(put.key); index {
			facts = append(facts, string(id))
		}
	}
	if len(facts) == 0 {
		return fmt.Sprintf("record:%x", sha256.Sum256(payload))
	}
	sort.Strings(facts)
	return "fact:" + strings.Join(facts, "\x00")
}

// sessionWALFramesLocked reads every frame of this view's active WAL, oldest first,
// as the switch ranks them. The caller holds the lock and the log states no sealed
// interval.
func (k *journalKV) sessionWALFramesLocked() ([]sessionWALFrame, error) {
	size := k.log.size
	frames := make([]sessionWALFrame, 0, 16)
	complete, err := journalReplay(journalLogBytes{log: k.log}, 0, size, func(payload []byte, at int64) error {
		spans, err := journalSpansAt(payload, at)
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrJournalCorrupt, k.log.path, err)
		}
		frame := sessionWALFrame{
			begin:    at - journalFrameHeaderBytes,
			end:      at + int64(len(payload)),
			identity: sessionWALFrameIdentity(payload, spans),
		}
		for _, put := range spans.puts {
			if _, id, index := segmentIndexEntry(put.key); index {
				frame.facts = append(frame.facts, id)
			}
		}
		frames = append(frames, frame)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if complete != size {
		return nil, fmt.Errorf("%w: %s ends at the byte %d beside the %d its writer holds", ErrJournalCorrupt, k.log.path, complete, size)
	}
	return frames, nil
}

// sessionWALReadLocked answers the raw bytes of one frame of this view's active WAL.
// The caller holds the lock.
func (k *journalKV) sessionWALReadLocked(frame sessionWALFrame) ([]byte, error) {
	body := make([]byte, frame.end-frame.begin)
	if _, err := k.log.file.ReadAt(body, frame.begin); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrJournalCorrupt, k.log.path, err)
	}
	return body, nil
}

// sessionWALRetainedFrames answers, for every frame of one session WAL, whether the
// committed cut keeps it: the checkpoint fact itself, every record that landed after
// it, and every older record that states a fact the checkpoint's slices still
// require. It answers false beside a log that does not hold the checkpoint fact.
func sessionWALRetainedFrames(frames []sessionWALFrame, cut sessionCheckpointCut) ([]bool, bool) {
	at := -1
	for idx, frame := range frames {
		for _, fact := range frame.facts {
			if fact == cut.factKey {
				at = idx
			}
		}
	}
	if at < 0 {
		return nil, false
	}
	required := make(map[event.EventID]struct{}, len(cut.required))
	for _, fact := range cut.required {
		required[fact] = struct{}{}
	}
	retained := make([]bool, len(frames))
	for idx := at; idx < len(frames); idx++ {
		retained[idx] = true
	}
	for idx := 0; idx < at; idx++ {
		for _, fact := range frames[idx].facts {
			if _, held := required[fact]; held {
				retained[idx] = true
				break
			}
		}
	}
	return retained, true
}

// sessionHistory is the history log of one session range: the file the switch moves
// superseded records into. It is a log of whole, checksummed frames in the format
// the active WAL states, created by the first move out and appended to by every
// later one, and it states no index of its own: a key the active WAL states no
// entry for is located by the frames that carry it.
type sessionHistory struct {
	// path is the file the history records are written to.
	path string
	// notice is the named report of a tail this open cut: the byte the last complete
	// frame ends at beside what the cut removed, empty beside a history of whole frames.
	notice string
	// stated reports that this range states a history log: the file stood when the
	// range opened, or a switch of this view wrote it. A range that states none moved
	// no record out of its WAL, so that WAL is the whole statement of what the range
	// holds and a key it never stated is one no record carries.
	stated bool
	// navigation locates a key in the frames of the current generation of the file.
	navigation *historyNavigation
	// confirmed names the fact identity every whole record of the history states,
	// beside the file state it was read under. A switch reads the set to keep one
	// record out of the history twice, and the set grows by the records the switch
	// itself appends, so a switch pays the records it moves and never the history
	// behind them; a file another writer grew, replaced or cut states another file
	// and the set is read again from its bytes.
	confirmed     map[string]struct{}
	confirmedSlot archiveFileSlot
	confirmedHeld bool
	// writeRights reports the face this range opened under: a view holding the
	// root's write rights cuts a tail a stopped writer left, and one holding none
	// reads the frames before it and cuts nothing.
	writeRights bool
}

// openSessionHistory records whether the history log of one session range exists on
// disk via os.Stat without reading file bytes. Frame validation and torn-tail truncation
// happen lazily when history is first read; mid-log CRC corruption is never truncated
// and always returns ErrArchiveCorrupt.
func openSessionHistory(dir string, writeRights bool) (*sessionHistory, error) {
	path := filepath.Join(dir, sessionHistoryFileName)
	history := &sessionHistory{path: path, writeRights: writeRights}
	history.navigation = &historyNavigation{
		path:        path,
		writeRights: writeRights,
		notice:      &history.notice,
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return history, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		history.stated = true
	}
	return history, nil
}

// locate answers the newest statement one key's history records carry beside the frame
// that states it. It is the typed entry every historical read answers through.
//   - A range that states no history log answers ErrOriginalMissing: its active WAL is the whole statement of what it holds.
//   - A stated file outside the generation this view holds is ErrArchiveMissing, and bytes no frame of this build states are ErrArchiveCorrupt, so neither is answered as a key no statement carries.
func (h *sessionHistory) locate(key string) (historyLocation, bool, error) {
	if h == nil || h.path == "" || !h.stated {
		return historyLocation{}, false, ErrOriginalMissing
	}
	location, stated, err := h.navigation.locate(key)
	if err != nil {
		return historyLocation{}, false, err
	}
	if !stated {
		return historyLocation{}, false, ErrOriginalMissing
	}
	return location, true, nil
}

// read answers the newest value one key's history records state via ReadAt on the
// located span, and whether the key is held at all: a record that deletes the key
// answers it as not held, so a moved tombstone never resurrects a value behind it.
func (h *sessionHistory) read(key string) ([]byte, bool, error) {
	location, _, err := h.locate(key)
	if err != nil {
		return nil, false, err
	}
	if location.deleted {
		return nil, false, ErrOriginalMissing
	}
	return append([]byte(nil), location.value...), true, nil
}

// historyStatement is one statement a history log filed for a key: the value the record
// carried, or the withdrawal it states.
type historyStatement struct {
	value   []byte
	deleted bool
}

// eachStatementNewestFirst answers every statement of one key the history log carries,
// newest first, streaming frame headers and reading matching value spans via ReadAt.
func (h *sessionHistory) eachStatementNewestFirst(key string, visit func(value []byte, deleted bool) (bool, error)) error {
	if h == nil || h.path == "" || !h.stated {
		return nil
	}
	walk, err := streamHistoryFrames(h.path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrArchiveMissing, h.path)
	}
	if err != nil {
		return err
	}
	if walk.damage != nil {
		return walk.damage
	}
	if walk.complete < walk.fileSize && h.writeRights {
		msg := fmt.Sprintf("the history log %s ends in a frame its writer did not finish at the byte %d: %d byte(s) past the last complete frame are cut",
			h.path, walk.complete, walk.fileSize-walk.complete)
		if err := os.Truncate(h.path, walk.complete); err != nil {
			return fmt.Errorf("tagent: cut the torn tail of the history log %s: %w", h.path, err)
		}
		h.notice = msg
	}
	var stated []historyStatement
	for _, frame := range walk.whole {
		spans, err := historySpansOf(frame, h.path)
		if err != nil {
			return err
		}
		for _, put := range spans.puts {
			if put.key != key {
				continue
			}
			value, err := readLocationValue(h.path, frame.begin, frame.end, put)
			if err != nil {
				return err
			}
			stated = append(stated, historyStatement{value: value})
		}
		for _, deleted := range spans.deletes {
			if deleted == key {
				stated = append(stated, historyStatement{deleted: true})
			}
		}
	}
	for at := len(stated) - 1; at >= 0; at-- {
		more, err := visit(stated[at].value, stated[at].deleted)
		if err != nil || !more {
			return err
		}
	}
	return nil
}

// identities answers the fact identity every record of the history states, so an
// append of the same record twice states it once. A tail the writer did not finish
// states no identity, because no record of it is whole: a write-rights view cuts it
// before the set is read, so the append of a retried switch lands behind the last
// whole frame and never behind a torn one; a reading view refuses by name.
func (h *sessionHistory) identities() (map[string]struct{}, error) {
	present := map[string]struct{}{}
	if h == nil || h.path == "" {
		return present, nil
	}
	now, err := archiveFileSlotAt(h.path)
	if err != nil {
		return nil, archiveFaultOf(err, h.path)
	}
	if h.confirmedHeld && h.confirmedSlot.holds(now) {
		return copyIdentities(h.confirmed), nil
	}
	body, err := os.ReadFile(h.path)
	if errors.Is(err, os.ErrNotExist) {
		h.confirmed, h.confirmedSlot, h.confirmedHeld = present, now, true
		return copyIdentities(present), nil
	}
	if err != nil {
		return nil, err
	}
	walk := readHistoryFrames(body, h.path)
	if walk.damage != nil {
		return nil, walk.damage
	}
	if walk.complete < int64(len(body)) {
		if !h.writeRights {
			return nil, archiveCorruptOf("the history log %s ends in a frame its writer did not finish at the byte %d: %d byte(s) past the last complete frame",
				h.path, walk.complete, int64(len(body))-walk.complete)
		}
		if err := os.Truncate(h.path, walk.complete); err != nil {
			return nil, fmt.Errorf("tagent: cut the torn tail of the history log %s: %w", h.path, err)
		}
		h.confirmedHeld = false
		return h.identities()
	}
	for _, frame := range walk.whole {
		spans, err := historySpansOf(frame, h.path)
		if err != nil {
			return nil, err
		}
		present[sessionWALFrameIdentity(frame.payload, spans)] = struct{}{}
	}
	h.confirmed, h.confirmedSlot, h.confirmedHeld = present, now, true
	return copyIdentities(present), nil
}

// copyIdentities answers a set the caller owns: the switch marks the records it
// decides to move on its own copy, so an append the seam refuses leaves the
// confirmed set of the history as untouched as the file.
func copyIdentities(set map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{}, len(set))
	for identity := range set {
		out[identity] = struct{}{}
	}
	return out
}

// confirmAppended keeps the confirmed set of a history a switch just appended to:
// the records the switch moved are the identities the set gains, and the file
// state it is held under is the one the append left. The caller holds the range
// lock and states the append landed whole.
func (h *sessionHistory) confirmAppended(added map[string]struct{}) {
	if h == nil || !h.confirmedHeld {
		return
	}
	for identity := range added {
		h.confirmed[identity] = struct{}{}
	}
	if now, err := archiveFileSlotAt(h.path); err == nil {
		h.confirmedSlot = now
	} else {
		h.confirmedHeld = false
	}
}

// sessionWALSwitchSeam is the file operations one session WAL switch performs, in
// the order it performs them: confirm the history, write the new WAL, sync it, name
// it over journal.log and sync the directory. Every operation is the real file
// operation beside a field the test layer fills to stop that one step.
type sessionWALSwitchSeam struct {
	// fault names one step that answers a failure instead of running, so a test
	// states the outcome of a stop at that step. It is empty beside a healthy switch.
	fault         string
	appendHistory func(path string, data []byte) error
	writeWAL      func(path string, data []byte) error
	syncWAL       func(path string) error
	renameWAL     func(from, to string) error
	syncDir       func(dir string) error
}

// stopped answers whether this seam was told to stop at the named step.
func (s *sessionWALSwitchSeam) stopped(step string) bool {
	return s != nil && s.fault == step
}

// confirmHistory states whole records in the history log behind their barrier.
func (s *sessionWALSwitchSeam) confirmHistory(path string, data []byte) error {
	if s.stopped("history") {
		return errors.New("tagent: the switch is stopped at the history confirmation")
	}
	if s.stopped("partial-history") {
		if len(data) <= journalFrameHeaderBytes {
			return errors.New("tagent: the partial history step states no frame to cut")
		}
		cut := len(data) - journalFrameHeaderBytes
		if err := appendSessionHistoryFile(path, data[:cut]); err != nil {
			return err
		}
		return errors.New("tagent: the switch is stopped at the history confirmation")
	}
	if s != nil && s.appendHistory != nil {
		return s.appendHistory(path, data)
	}
	return appendSessionHistoryFile(path, data)
}

// writeTempWAL states the retained records in the switch's temporary file.
func (s *sessionWALSwitchSeam) writeTempWAL(path string, data []byte) error {
	if s.stopped("write") {
		return errors.New("tagent: the switch is stopped at the WAL write")
	}
	if s != nil && s.writeWAL != nil {
		return s.writeWAL(path, data)
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("tagent: open the WAL %s: %w", path, err)
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return fmt.Errorf("tagent: state the WAL %s: %w", path, err)
	}
	return file.Close()
}

// syncTempWAL completes the barrier of the switch's temporary file.
func (s *sessionWALSwitchSeam) syncTempWAL(path string) error {
	if s.stopped("sync") {
		return errors.New("tagent: the switch is stopped at the WAL sync")
	}
	if s != nil && s.syncWAL != nil {
		return s.syncWAL(path)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("tagent: open the WAL %s: %w", path, err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return fmt.Errorf("tagent: complete the barrier of %s: %w", path, err)
	}
	return file.Close()
}

// nameTempWAL renames the switch's temporary file over the active WAL.
func (s *sessionWALSwitchSeam) nameTempWAL(from, to string) error {
	if s.stopped("rename") {
		return errors.New("tagent: the switch is stopped at the WAL rename")
	}
	if s != nil && s.renameWAL != nil {
		return s.renameWAL(from, to)
	}
	if err := os.Rename(from, to); err != nil {
		return fmt.Errorf("tagent: name the WAL %s: %w", to, err)
	}
	return nil
}

// syncDirectory completes the barrier of the directory the new WAL was named in.
func (s *sessionWALSwitchSeam) syncDirectory(dir string) error {
	if s.stopped("dirsync") {
		return errors.New("tagent: the switch is stopped at the directory sync")
	}
	if s != nil && s.syncDir != nil {
		return s.syncDir(dir)
	}
	if err := syncParentDir(dir); err != nil {
		return fmt.Errorf("tagent: complete the directory barrier of %s: %w", dir, err)
	}
	return nil
}

// appendSessionHistoryFile appends whole records to one history log and completes
// their barrier, creating the file the first move out writes.
func appendSessionHistoryFile(path string, data []byte) error {
	_, statErr := os.Stat(path)
	created := errors.Is(statErr, os.ErrNotExist)
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("tagent: open the history log %s: %w", path, err)
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return fmt.Errorf("tagent: state the history of %s: %w", path, err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return fmt.Errorf("tagent: complete the barrier of %s: %w", path, err)
	}
	if created {
		if err := syncParentDir(filepath.Dir(path)); err != nil {
			file.Close()
			_ = os.Remove(path)
			return fmt.Errorf("%w: tagent: complete the directory barrier of %s: %w", ErrJournalBarrier, path, err)
		}
	}
	return file.Close()
}

// switchSessionWALLocked replaces this session's active WAL after its checkpoint
// commit: the records the cut supersedes are confirmed in the history log, the
// retained records are written, synced and renamed over journal.log, the directory
// is synced, and the view reopens the file the rename placed. The caller holds the
// lock and the checkpoint's own barrier already returned, so the fact is durable
// whatever step of the switch fails here.
//   - The retained set is the newest checkpoint fact, the facts its slices state as required that this WAL holds, and every record that landed after the checkpoint
//   - A walk in flight pins the log it reads, so the switch waits for it and the walk's end runs the pending switch
//   - The descriptors of the log stand for the whole switch: the commit that files the cut takes them at its entry, and the walk that runs a waiting switch gives them back only after that switch returned
//   - A stop leaves the last good copy on the disk: no history byte is removed, no active WAL byte is overwritten before the rename, and the view reads the WAL it had or the one the rename placed
//   - The index files are derived from the log, and the open states them again from the bytes the new WAL holds
//   - They go before the rename, so an open beside the switch reads either the old log beside no index or the new log beside none, never a statement the log it reads does not carry
func (k *journalKV) switchSessionWALLocked(cut sessionCheckpointCut) error {
	if k.walks > 0 {
		k.pendingCut = &cut
		return nil
	}
	frames, err := k.sessionWALFramesLocked()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCommitUncertain, err)
	}
	retained, found := sessionWALRetainedFrames(frames, cut)
	if !found {
		return fmt.Errorf("%w: the checkpoint %s of %s is not among the frames of its WAL", ErrCommitUncertain, cut.factKey, k.log.dir)
	}
	confirmed, err := k.history.identities()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCommitUncertain, err)
	}
	var historyData []byte
	retainedData := make([]byte, 0, k.log.size)
	moved := map[string]struct{}{}
	for idx, frame := range frames {
		body, err := k.sessionWALReadLocked(frame)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrCommitUncertain, err)
		}
		if retained[idx] {
			retainedData = append(retainedData, body...)
			continue
		}
		if _, held := confirmed[frame.identity]; held {
			continue
		}
		confirmed[frame.identity] = struct{}{}
		moved[frame.identity] = struct{}{}
		historyData = append(historyData, body...)
	}
	if len(historyData) != 0 {
		if err := k.switchSeam.confirmHistory(k.history.path, historyData); err != nil {
			return fmt.Errorf("%w: tagent: the checkpoint of %s is on disk, but its superseded records were not confirmed in %s: %w", ErrCommitUncertain, k.log.dir, k.history.path, err)
		}
		k.history.stated = true
		k.history.confirmAppended(moved)
	}
	temp := k.log.path + sessionWALSwitchTempSuffix
	if err := k.switchSeam.writeTempWAL(temp, retainedData); err != nil {
		os.Remove(temp)
		return fmt.Errorf("%w: tagent: the checkpoint of %s is on disk, but the new WAL was not written: %w", ErrCommitUncertain, k.log.dir, err)
	}
	if err := k.switchSeam.syncTempWAL(temp); err != nil {
		os.Remove(temp)
		return fmt.Errorf("%w: tagent: the checkpoint of %s is on disk, but the new WAL was not synced: %w", ErrCommitUncertain, k.log.dir, err)
	}
	if err := k.discardAddressIndexLocked(); err != nil {
		os.Remove(temp)
		return fmt.Errorf("%w: tagent: the checkpoint of %s is on disk, but its index files were not discarded: %w", ErrCommitUncertain, k.log.dir, err)
	}
	if err := k.switchSeam.nameTempWAL(temp, k.log.path); err != nil {
		os.Remove(temp)
		if reopenErr := k.reopenLogLocked(); reopenErr != nil {
			return fmt.Errorf("%w: %w: %w", ErrCommitUncertain, ErrJournalMaintenanceFailed, errors.Join(err, reopenErr))
		}
		return fmt.Errorf("%w: tagent: the checkpoint of %s is on disk, but the new WAL was not named: %w", ErrCommitUncertain, k.log.dir, err)
	}
	dirErr := k.switchSeam.syncDirectory(k.log.dir)
	if reopenErr := k.reopenLogLocked(); reopenErr != nil {
		return fmt.Errorf("%w: %w: %w", ErrCommitUncertain, ErrJournalMaintenanceFailed, errors.Join(dirErr, reopenErr))
	}
	if dirErr != nil {
		return fmt.Errorf("%w: tagent: the checkpoint of %s is on disk, but the directory of its new WAL was not synced: %w", ErrCommitUncertain, k.log.dir, dirErr)
	}
	return nil
}

// discardAddressIndexLocked removes the derived index files of this view's log, so
// the open that follows states them from the bytes the log holds. The caller holds
// the lock.
func (k *journalKV) discardAddressIndexLocked() error {
	for _, name := range []string{journalOrderFileName, journalSlotFileName, journalOrderLineFileName} {
		path := filepath.Join(k.log.dir, name)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("tagent: discard the index %s: %w", path, err)
		}
	}
	return nil
}

// reopenLogLocked closes this view's log and opens it again, so the bytes the file
// holds now are the bytes the view answers. The caller holds the lock and the
// descriptors the switch read this view's WAL through.
//   - A log whose open fails leaves the view without a log and reports the named
//     maintenance failure, so no commit appends behind the process that took over
func (k *journalKV) reopenLogLocked() error {
	dir, name := k.log.dir, k.log.name
	closeErr := k.log.close()
	reopened, err := openJournalLogNamed(dir, name, true)
	if err != nil {
		k.log = nil
		k.maintenanceErr = err
		return fmt.Errorf("%w: %w", ErrJournalMaintenanceFailed, err)
	}
	k.installLogLocked(reopened)
	k.maintenanceErr = nil
	if closeErr != nil {
		return fmt.Errorf("tagent: release the log of %s: %w", dir, closeErr)
	}
	return nil
}

// finishWalkLocked releases one walk pin and runs the session WAL switch that waited
// for the last walk. The caller holds the lock; a failure of the switch is answered
// to the walk that releases the pin.
func (k *journalKV) finishWalkLocked() error {
	k.walks--
	if k.walks != 0 || k.pendingCut == nil {
		return nil
	}
	cut := *k.pendingCut
	k.pendingCut = nil
	if err := k.switchSessionWALLocked(cut); err != nil {
		k.pendingCut = &cut
		return err
	}
	return nil
}

// SessionHistoryNotice states the named reports of the history logs this view
// opened whose tail an open cut, one per range, and empty beside a root whose
// history logs end in whole frames. The ledger package keeps no logger, so the open
// states the cut here and the caller that holds one states it.
func (k *journalKV) SessionHistoryNotice() string {
	if k == nil || k.history != nil {
		if k == nil || k.history == nil {
			return ""
		}
		return k.history.notice
	}
	notices := make([]string, 0, 2)
	for _, view := range k.heldRanges() {
		if view.history != nil && view.history.notice != "" {
			notices = append(notices, view.history.notice)
		}
	}
	return strings.Join(notices, "; ")
}
