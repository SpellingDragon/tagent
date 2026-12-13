// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
//
// journalKV is the key-value seam of the localfile tier over its append-only
// journal. A commit appends one record, completes the log's barrier over it and
// only then publishes its values to the resident set, so a successful return
// means the record is durable and a commit whose write or barrier failed leaves
// the view answering exactly the records the file holds.
package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// journalKV is the localfile tier's key-value view over one journal: positions
// in the log are the persistent state, and memory residency is entry-level with
// a byte budget, so a cold value is evicted from memory and read back from the
// record that carries it.
type journalKV struct {
	mu sync.Mutex
	// log is the append-only record of every commit.
	log *journalLog
	// resident is the entry-level LRU: the keys and values the process holds.
	resident *kvResidentSet
	// lock is the write rights this open took on its storage root, nil beside a
	// read view. The view holds it from the open until Close, which is what makes
	// the duplicate check and the commit of one fact one critical section against
	// every other process.
	lock *rootWriteLock
	// closed reports whether Close ended this view, so a repeated Close releases
	// nothing a second time and a commit states that it met a closed view.
	closed bool
	// maintenanceErr names the maintenance failure that left this view unavailable.
	// The view refuses work until Close releases the root and a new view opens it.
	maintenanceErr error
	// history is the history log of this session range: the file a switch moves the
	// records the newest checkpoint supersedes into. It is nil beside the root's own
	// log and the framework range, which state no history.
	history *sessionHistory
	// switchSeam is the file operations this range's session WAL switch performs. A
	// range holds the seam of the root that opened it, and a view opened straight on
	// one journal directory holds none: it commits no session cut.
	switchSeam *sessionWALSwitchSeam
	// walks counts the enumerations this view handed to a callback. A session WAL
	// switch waits for them, because replacing the log closes the files a walk reads.
	walks int
	// pendingCut is the checkpoint whose switch waited for the last walk. The walk's
	// end runs it, and a later checkpoint of the same session replaces it with the
	// newer cut.
	pendingCut *sessionCheckpointCut
	// root is the storage root this view opened: the directory every range derives its
	// own WAL directory under. It is empty beside a view opened straight on one journal
	// directory, which holds the one range it is.
	root string
	// writeRights is the face this open declared, so a range opened later holds the same
	// face: a view declaring none creates no directory and lands no key.
	writeRights bool
	// ranges holds the view of every range this root has opened, keyed by the directory
	// its WAL is filed in. It is nil beside a view that holds no range but its own, which
	// is the view every range view is.
	ranges map[string]*journalKV
	// rangesRead records that the root's range directories were enumerated once, so a read
	// of the ranges costs one listing and not one per read.
	rangesRead bool
	// rangeDir and rangeName name the log this session range files, so the operation that
	// takes the range's descriptors back after they were given up opens the same files.
	// They are empty beside the root's own log, which holds its descriptors for its life.
	rangeDir  string
	rangeName string
	// opening reports that the open of this view is still stating what it answers: the
	// open reads the seat of the range before any caller holds the view, so the boundary
	// that gives the range's descriptors back does not run inside it.
	opening bool
	// gatesEventFamily reports that this view's event family is published only by the seat
	// its own commit states: a session's WAL and the root's own log answer an event, its
	// index entry and its window meta only beside that seat.
	gatesEventFamily bool
	// seatStated reports whether this view's WAL states a seat, which publishes the event
	// family it holds.
	seatStated     bool
	seatPartitions []int
	// rangeSeat reports that this view's WAL states the seat of its own range: the root's own
	// log and a session's WAL each restate the seat one commit carries as its own count.
	rangeSeat bool
	// rangeSession reports that this view is one session's range: the framework range holds
	// no event family of its own, so no seat publishes what it answers.
	rangeSession bool
}

var _ AtomicStore = (*journalKV)(nil)

// ErrCommitWithoutWriteRights reports a commit carrying keys through a view that
// declared no write rights at open: one root carries one writer, so a view holding
// none reads beside that writer and its commit is refused by name before any byte
// is appended, never admitted as a second writer of the root.
var ErrCommitWithoutWriteRights = errors.New("memory: commit through a view that holds no write rights")

// ErrJournalMaintenanceFailed reports a journal view whose WAL could not be reopened
// after a switch. The view refuses further work until Close releases the root and
// the storage tier is opened again.
var ErrJournalMaintenanceFailed = errors.New("memory: journal maintenance failed; close and reopen the storage tier")

// ErrSessionCutUnreadable reports a commit that files a session checkpoint whose
// cut this build cannot read. The retention of the session is the fact the cut
// states, so the batch is refused by name before any record lands: nothing here
// says the log is damaged, only that the checkpoint refuses to state its cut.
var ErrSessionCutUnreadable = errors.New("memory: the checkpoint states no readable session cut")

// openJournalKV opens the key-value view a writer holds over the journal of dir: the
// view that declares the root's write rights.
func openJournalKV(dir string) (*journalKV, error) {
	return openJournalViewFace(dir, true)
}

// openJournalView opens the key-value view over the journal of dir for the face the caller
// declares. The directory that holds the retired sharded-snapshot layout is refused by
// name, never migrated.
//   - A view holding the root's write rights opens the log for append and cuts a torn tail a stopped writer left
//   - A view holding none reads beside the writer, creates no file, cuts nothing, and refuses a commit carrying keys as ErrCommitWithoutWriteRights
func openJournalView(dir string, writeRights bool) (*journalKV, error) {
	return openJournalViewFace(dir, writeRights)
}

// openJournalViewFace opens the key-value view over the journal of dir for the face the
// caller declares.
func openJournalViewFace(dir string, writeRights bool) (*journalKV, error) {
	return openJournalViewNamed(dir, journalFileName, writeRights)
}

// openJournalViewNamed opens the key-value view over the journal of dir whose log file
// carries name: a session's WAL carries journalFileName and the framework range's WAL
// carries a name of its own, so a reader that names the session WALs never reads a
// framework fact as one.
func openJournalViewNamed(dir, name string, writeRights bool) (*journalKV, error) {
	log, err := openJournalLogNamed(dir, name, writeRights)
	if err != nil {
		return nil, err
	}
	return &journalKV{log: log, resident: newKVResidentSet()}, nil
}

// readOwnRange returns the pairs the fetch names: the one value held under the key it
// names, or every held pair whose key carries the named prefix, ordered by key.
// A value the resident set evicted is read back from the record that carries it.
//   - A read through a view Close ended is refused as ErrReadAfterClose, never answered as a key the log holds no body for
//   - A value the resident set holds is answered without taking the descriptors of a
//     session range, because the value the set holds is the one the record behind it
//     states: an operation of a resident that reads its own writes pays no open
func (k *journalKV) readOwnRange(ctx context.Context, fetch Fetch) ([]Pair, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return nil, ErrReadAfterClose
	}
	if err := k.maintenanceFailureLocked(); err != nil {
		return nil, err
	}
	if fetch.Key != "" {
		if value, held := k.resident.get(fetch.Key); held {
			return []Pair{{Key: fetch.Key, Value: append([]byte{}, value...)}}, nil
		}
	}
	if err := k.takeRangeHandlesLocked(ctx); err != nil {
		return nil, err
	}
	defer k.dropRangeHandlesLocked()
	if fetch.Key != "" {
		value, held, err := k.valueLocked(fetch.Key)
		if err != nil || !held {
			return nil, err
		}
		return []Pair{{Key: fetch.Key, Value: value}}, nil
	}
	out := make([]Pair, 0, 16)
	err := k.log.eachHeld(fetch.Prefix, func(key string, span journalAddressSpan) error {
		value, err := k.valueOfSpanLocked(key, span)
		if err != nil {
			return err
		}
		out = append(out, Pair{Key: key, Value: value})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if k.history == nil || !k.history.stated {
		return out, nil
	}
	err = k.eachHistoricalNewestFirstLocked(k.hotStatesLocked(), func(key string, value []byte) (bool, error) {
		if fetch.Prefix != "" && !strings.HasPrefix(key, fetch.Prefix) {
			return true, nil
		}
		out = append(out, Pair{Key: key, Value: append([]byte{}, value...)})
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// keysOwnRange returns the keys the prefix names, in key order, from the indexes alone: no
// value is read, so the enumeration a loader pays for stays small.
//   - An enumeration through a closed view is refused as ErrReadAfterClose, never answered as a store holding no key
//   - A session range names the keys its history log states beside the ones its active WAL states, so a key a cut moved out of the WAL is not answered as one the range never held
func (k *journalKV) keysOwnRange(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return nil, ErrReadAfterClose
	}
	if err := k.maintenanceFailureLocked(); err != nil {
		return nil, err
	}
	if err := k.takeRangeHandlesLocked(ctx); err != nil {
		return nil, err
	}
	defer k.dropRangeHandlesLocked()
	keys, err := k.log.keys(prefix)
	if err != nil {
		return nil, err
	}
	if k.history == nil || !k.history.stated {
		return keys, nil
	}
	err = k.eachHistoricalNewestFirstLocked(k.hotStatesLocked(), func(key string, _ []byte) (bool, error) {
		if prefix != "" && !strings.HasPrefix(key, prefix) {
			return true, nil
		}
		keys = append(keys, key)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

// namespacesOwnRange returns the key namespaces the held keys carry, without reading values.
//   - An enumeration through a closed view is refused as ErrReadAfterClose, never answered as a store holding no namespace
func (k *journalKV) namespacesOwnRange(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return nil, ErrReadAfterClose
	}
	if err := k.maintenanceFailureLocked(); err != nil {
		return nil, err
	}
	if err := k.takeRangeHandlesLocked(ctx); err != nil {
		return nil, err
	}
	defer k.dropRangeHandlesLocked()
	return k.log.namespaces()
}

// JournalBytesOpen reports the journal bytes this view's open replayed: the read
// cost of one boot at the engine layer, fixed at open and never the append offset
// the log grew to afterwards. It is read-only and takes no lock, because the open
// sets it before any caller holds the view, and it exists so a boot measure names
// the engine's own read instead of a copy kept beside it. A caller that holds the
// engine as an AtomicStore reads it through the interface the method states.
//
// The read it states is the frames past the watermark the index files state, so it
// is zero beside a root those files already reach: whether a log holds history is a
// fact of its length, and this count states the window the open replays into its
// index, not the integrity verification of the whole log.
func (k *journalKV) JournalBytesOpen() int64 {
	if k == nil || k.log == nil {
		return 0
	}
	return k.log.openReadBytes() + k.rangeJournalBytesOpen()
}

// IndexUnstatedNotice states why this view read the whole log instead of the commits
// past an index watermark: the index files beside the log state no watermark this build
// reads, so the open replayed every frame and the answer states the read that cost. It
// is empty beside a view whose index files state a watermark. The ledger package keeps
// no logger, so the open states the fallback here and the caller that holds one states it.
func (k *journalKV) IndexUnstatedNotice() string {
	if k == nil || k.log == nil || k.log.addr == nil {
		return ""
	}
	return k.log.addr.notice
}

// TornTailBytesOpen reports the byte of the log the last frame the open read starts at
// when that frame is not whole, and whether the log ended in a torn tail at all. The two
// answers are one measure because the byte alone cannot state the second: a log whose one
// frame is torn from its first byte stops at the zero a log of whole frames stops at.
//   - A view holding the root's write rights cut those bytes off the log at open, and a view holding none served the whole frames before them and cut nothing
func (k *journalKV) TornTailBytesOpen() (int64, bool) {
	if k == nil || k.log == nil {
		return 0, false
	}
	return k.log.tornTail, k.log.torn
}

// journalRecordOf answers the one frame a commit unit is appended as: the puts copied
// beside the deletes of the batch and the commit time shared by the whole batch, under
// the format version this build writes.
func journalRecordOf(batch Batch, committedAtNS int64) journalRecord {
	record := journalRecord{Version: journalFormatVersion, CommittedAtNS: committedAtNS}
	for _, put := range batch.Puts {
		record.Puts = append(record.Puts, journalPut{Key: put.Key, Value: append([]byte{}, put.Value...)})
	}
	record.Deletes = append(record.Deletes, batch.Deletes...)
	return record
}

// commitOwnRange appends one record of the batch, completes the barrier over it and
// publishes its values once that barrier returned success. An empty batch
// carries nothing to append and only completes the barrier, which confirms what
// earlier commits appended. The caller holds no staged state across a failed
// append: the record is one frame, so it is all of the batch or none of it. A
// record the frame bound refuses is answered by name: that refusal is decided
// before the write, so it states a commit that landed no key rather than an
// uncertain one. Any other failed append or sync leaves the log's own state that
// the process cannot name, so the failure is reported as ErrCommitUncertain and
// the caller re-reads. That re-read answers absence for the keys of the failed
// batch even beside a batch that landed whole: a view publishes nothing from a
// commit it did not see return success, so an append whose barrier failed is
// reported and not served. A batch that carries keys through a view Close ended is
// refused by name instead, because the record it would append belongs to no
// writer of the root; an empty batch still completes the barrier, so a repeated
// Close stays a no-op.
//   - A batch carrying keys through a view holding no write rights is refused as ErrCommitWithoutWriteRights before any append
//   - A batch that files a session checkpoint switches that session's WAL once the barrier returned: the records the cut supersedes move to the session's history log, and the retained records are renamed over journal.log
//   - A switch that fails after the barrier leaves the published values in place and answers ErrCommitUncertain: the fact is durable, the last good WAL serves the readers, and the switch is retried by a later checkpoint of the same session
//   - A batch carrying no checkpoint fact of its session switches nothing, so a plain commit pays no switch
//   - A batch carrying a seat through one range's WAL restates it as that range's seat, so the count a reader sums is the count of every event the store holds
func (k *journalKV) commitOwnRange(ctx context.Context, batch Batch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed && (len(batch.Puts) > 0 || len(batch.Deletes) > 0) {
		return ErrCommitAfterClose
	}
	if err := k.maintenanceFailureLocked(); err != nil {
		return err
	}
	if err := k.takeRangeHandlesLocked(ctx); err != nil {
		return err
	}
	defer k.dropRangeHandlesLocked()
	var cut sessionCheckpointCut
	filesCut := false
	if k.rangeSession {
		session := event.SessionID("")
		if addr, held := batch.Owner.Address(); held {
			session = addr.SessionID
		}
		recognized, carries, err := sessionCheckpointCutOf(batch, session)
		if err != nil {
			return err
		}
		cut, filesCut = recognized, carries
	}
	seatStated := false
	var seatValue []byte
	if len(batch.Puts) > 0 || len(batch.Deletes) > 0 {
		if k.log.addr != nil && k.log.addr.window != nil {
			return ErrCommitWithoutWriteRights
		}
		localized, err := k.localizeSeatLocked(batch)
		if err != nil {
			return err
		}
		batch = localized
		record := journalRecordOf(batch, time.Now().UnixNano())
		if err := k.log.append(record); err != nil {
			if errors.Is(err, ErrJournalFrameTooLarge) {
				return err
			}
			return fmt.Errorf("%w: %w", ErrCommitUncertain, err)
		}
		for _, put := range batch.Puts {
			if put.Key == storeSeatKey {
				seatStated = true
				seatValue = put.Value
			}
		}
	}
	if err := k.log.sync(); err != nil {
		return fmt.Errorf("%w: %w", ErrCommitUncertain, err)
	}
	for _, put := range batch.Puts {
		k.resident.put(put.Key, append([]byte(nil), put.Value...))
	}
	for _, key := range batch.Deletes {
		k.resident.remove(key)
	}
	if seatStated {
		k.seatStated = true
		var seat storeSeat
		if json.Unmarshal(seatValue, &seat) == nil {
			for _, p := range seat.Partitions {
				k.seatPartitions = withPartition(k.seatPartitions, p)
			}
		}
	}
	if !filesCut {
		return nil
	}
	return k.switchSessionWALLocked(cut)
}

// installLogLocked replaces the whole log handle and drops the resident entries
// belonging to the previous hot window.
func (k *journalKV) installLogLocked(log *journalLog) {
	k.log = log
	k.resident = newKVResidentSet()
}

// maintenanceFailureLocked answers the named unavailable-view error after an
// unrecovered maintenance failure. The caller holds k.mu.
func (k *journalKV) maintenanceFailureLocked() error {
	if k.maintenanceErr == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrJournalMaintenanceFailed, k.maintenanceErr)
}

// takeRangeHandlesLocked takes the descriptors of this session range for the operation
// that names it, and states the range again beside a file that states no log to hold
// the log the view read. The caller holds the lock.
//   - The root's own log and the framework range hold their descriptors for their life, so an operation names them nothing to take
//   - A range whose file another writer changed is read from the file it states now, so a key of that file is never answered as one no record carries
func (k *journalKV) takeRangeHandlesLocked(ctx context.Context) error {
	if !k.rangeSession || k.closed || k.maintenanceErr != nil || k.log == nil || !k.log.released {
		return nil
	}
	if k.log.acquire() {
		return nil
	}
	return k.restateRangeLocked(ctx)
}

// dropRangeHandlesLocked gives the descriptors of this session range back once the
// operation that named it ends, so the descriptors a resident process holds never grow
// with the sessions it served. The caller holds the lock.
//   - A walk in flight pins the log it reads and a checkpoint whose switch waited for that walk pins it too, so neither gives the file up under the records it reads
//   - A view Close ended, a view whose open still states what it answers, the root's own log and the framework range give nothing back
func (k *journalKV) dropRangeHandlesLocked() {
	if !k.rangeSession || k.closed || k.opening || k.walks != 0 || k.pendingCut != nil {
		return
	}
	if k.log == nil || k.log.released {
		return
	}
	if err := k.log.release(); err != nil {
		k.maintenanceErr = fmt.Errorf("tagent: release the descriptors of %s: %w", k.log.dir, err)
	}
}

// restateRangeLocked opens this session range again from the files it states now and
// keeps the view object: the descriptors were given up beside a file another writer
// changed, so the log, the history log and the resident entries of this range are read
// again from that file. The caller holds the lock.
//   - The view keeps its walks, the checkpoint whose switch waits for them and its place in the set of ranges the root holds, so no caller of this range reads a view outside the set the root answers for
//   - A range this open cannot state is a maintenance failure by name: the view answers no key of a range it did not read, and Close releases what it holds
func (k *journalKV) restateRangeLocked(ctx context.Context) error {
	if k.rangeDir == "" {
		return fmt.Errorf("%w: %s states no range directory to state again", ErrJournalMaintenanceFailed, k.log.dir)
	}
	reopened, err := openRangeState(ctx, k.rangeDir, k.rangeName, k.rangeSession, k.writeRights, k.switchSeam)
	if err != nil {
		k.maintenanceErr = err
		return fmt.Errorf("%w: %w", ErrJournalMaintenanceFailed, err)
	}
	previous := k.log
	k.installLogLocked(reopened.log)
	reopened.log = nil
	k.history = reopened.history
	k.seatStated = reopened.seatStated
	k.seatPartitions = reopened.seatPartitions
	return previous.close()
}

// appendOrderedOwnRange enters one record of the batch in this view's append order without
// completing the barrier a commit does, so a caller that states a position in the
// order pays one frame and never a flush of the log.
//   - The order is all this face states: every record appended before it stays before it and every record appended after it lands behind it, so the barrier a later commit completes flushes this frame ahead of the frames that commit carries
//   - A successful return states the record is in the order, never that it landed durably: a stop before that later barrier may leave the frame absent or torn at the tail, and the open that reads a torn tail cuts it, so a reader answers the key as absent — the record is whole or not there, never partly applied
//   - No read face answers the record until a commit completes a barrier over the frame: the index states it behind that commit, so a view never serves a position its own barrier did not confirm
//   - An empty batch enters nothing and completes no barrier, because this face states no durability to confirm
//   - An ordered append states an unknown commit time, because this face confirms no commit of its own
//   - A batch carrying keys through a view Close ended is refused as ErrCommitAfterClose and one through a view holding no write rights as ErrCommitWithoutWriteRights, both before any byte is appended
//   - A record the frame bound refuses is answered by name before the write, and any other failed append answers ErrCommitUncertain, because the bytes it left are ones the process cannot name
func (k *journalKV) appendOrderedOwnRange(ctx context.Context, batch Batch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(batch.Puts) == 0 && len(batch.Deletes) == 0 {
		return nil
	}
	if k.closed {
		return ErrCommitAfterClose
	}
	if err := k.maintenanceFailureLocked(); err != nil {
		return err
	}
	if err := k.takeRangeHandlesLocked(ctx); err != nil {
		return err
	}
	defer k.dropRangeHandlesLocked()
	if k.log.addr != nil && k.log.addr.window != nil {
		return ErrCommitWithoutWriteRights
	}
	if err := k.log.append(journalRecordOf(batch, 0)); err != nil {
		if errors.Is(err, ErrJournalFrameTooLarge) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrCommitUncertain, err)
	}
	return nil
}

// Close ends this view: it releases the journal handle and gives the storage root
// up to the next writer, and repeats as a no-op.
//   - The release is the point the root admits its next writer, so a commit after Close is refused by name rather than appended beside that writer
//   - A read view holds no write rights and releases those of the open it took, so closing one gives up nothing another process was waiting for
//   - A session range whose descriptors an operation gave back takes them again for the close, so a clean stop states its index files and the next open reads them instead of replaying the commits they left: a file another writer changed is left as it is, which reads back the way a killed process does
func (k *journalKV) Close() error {
	if k == nil {
		return nil
	}
	k.mu.Lock()
	if k.closed {
		k.mu.Unlock()
		return nil
	}
	k.closed = true
	var logErr error
	if k.log != nil {
		if k.rangeSession && k.log.released {
			_ = k.log.acquire()
		}
		logErr = k.log.close()
	}
	lock := k.lock
	keys := make([]string, 0, len(k.ranges))
	for key := range k.ranges {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	views := make([]*journalKV, 0, len(keys))
	for _, key := range keys {
		views = append(views, k.ranges[key])
	}
	k.mu.Unlock()
	for _, view := range views {
		if err := view.Close(); err != nil {
			logErr = errors.Join(logErr, err)
		}
	}
	return errors.Join(logErr, lock.release())
}

// valueOfSpanLocked answers the value one enumerated key states, from the resident
// set or from the span the enumeration already read, so a prefix read probes the
// table once per key instead of once per listing and once per value. The caller
// holds the lock.
func (k *journalKV) valueOfSpanLocked(key string, span journalAddressSpan) ([]byte, error) {
	if value, held := k.resident.get(key); held {
		return append([]byte{}, value...), nil
	}
	value, _, err := k.log.addr.value(span)
	if err != nil {
		return nil, err
	}
	k.resident.put(key, value)
	return append([]byte{}, value...), nil
}

// valueLocked answers one key's value from the resident set, reading it back
// from its record on a miss, and answers whether the view holds the key at all.
// A held value of zero bytes is a held key: its emptiness is the value the
// caller committed, not the absence of one. A key the hot index states absent is
// not held and does not fall through to an older statement; a key the hot index never
// states is located in this session's history log. A stated history record the store
// cannot serve reports its own failure. The caller holds the lock.
func (k *journalKV) valueLocked(key string) ([]byte, bool, error) {
	if value, held := k.resident.get(key); held {
		return append([]byte{}, value...), true, nil
	}
	span, state, err := k.log.lookup(key)
	if err != nil {
		return nil, false, err
	}
	if state == journalSlotAbsent {
		return nil, false, nil
	}
	var value []byte
	var held bool
	if state == journalSlotHeld {
		value, held, err = k.log.addr.value(span)
		if err == nil && held {
			k.resident.put(key, value)
		}
	} else if k.history != nil {
		value, held, err = k.history.read(key)
		if errors.Is(err, ErrOriginalMissing) {
			return nil, false, nil
		}
	}
	if err != nil {
		return nil, false, err
	}
	if !held {
		return nil, false, nil
	}
	return append([]byte{}, value...), true, nil
}

// readsOutsideHot reports whether the value stored under key is served from outside the
// hot WALs this view states: no range states the key in its own log, so the range that
// answers it reads its history log. A caller keeps those bytes out of the caches that
// stand for the hot window.
//   - A hot statement wins: a range that states the key in its own log, held or withdrawn, answers the value that log carries
//   - A view holding no range and no cold source states no such value, so every value it answers is hot
func (k *journalKV) readsOutsideHot(key string) bool {
	if k == nil {
		return false
	}
	if !k.holdsRanges() {
		return k.statesCold(key)
	}
	views, err := k.rangeViews(context.Background())
	if err != nil {
		return false
	}
	cold := false
	for _, view := range views {
		if view.statesHot(key) {
			return false
		}
		cold = cold || view.holdsColdSource()
	}
	return cold
}

// readsOutsideHotInScope reports whether key is served from outside the hot WAL of the
// named scope, or across every range when scope is zero.
func (k *journalKV) readsOutsideHotInScope(scope durable.Scope, key string) bool {
	if k == nil {
		return false
	}
	if scope.IsZero() || !k.holdsRanges() {
		return k.readsOutsideHot(key)
	}
	view, err := k.readRangeView(context.Background(), scope)
	if err != nil || view == nil {
		return false
	}
	return view.statesCold(key)
}

// statesCold reports whether this range answers key from outside its own log: the log
// states nothing of the key while the range holds a source that does.
func (k *journalKV) statesCold(key string) bool {
	if !k.holdsColdSource() {
		return false
	}
	return !k.statesHot(key)
}

// holdsColdSource reports whether this view reads values from outside its own log: a
// session range reads its history log.
func (k *journalKV) holdsColdSource() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed || k.maintenanceErr != nil || k.log == nil {
		return false
	}
	return k.history != nil
}

// statesHot reports whether this view's own log states the key, held or withdrawn, so
// the value the key answers is the value that log carries.
//   - The probe reads the index of the range, so it takes the range's descriptors and
//     gives them back when it returns: an answer read through no handle would state a
//     range as one holding no key instead of the range it read, and a caller keeps the
//     bytes of a key this probe answered as cold out of its hot caches
func (k *journalKV) statesHot(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.log == nil {
		return false
	}
	if err := k.takeRangeHandlesLocked(context.Background()); err != nil {
		return false
	}
	defer k.dropRangeHandlesLocked()
	_, state, err := k.log.lookup(key)
	return err == nil && state != journalSlotEmpty
}

// eachCommittedNewestFirstOwnRange names the held keys from the newest commit to the oldest
// and stops when visit answers false. It walks the commit order the engine's address
// states, so the answer costs the records walked and never a sort of the index; a key
// the newest commit that touched it deleted is not held and is skipped, and a key
// several commits rewrote is named once, at its newest commit. The walk hands the view
// back before each visit, the way EachCommittedNewestFirst does, so a caller reads the
// value of a key it names beside the walk instead of under its lock.
//   - A session range extends the hot order with the keys its history log states, on
//     the terms the value walk states them, so the enumeration names the records a cut
//     moved out of the WAL instead of the active statements alone
func (k *journalKV) eachCommittedNewestFirstOwnRange(ctx context.Context, visit func(key string) (bool, error)) error {
	return k.eachOwnRangeNewestFirst(ctx, visit, k.eachHistoricalNewestFirstLocked)
}

// eachHotNewestFirstOwnRange names the held keys of this range's active WAL from the
// newest commit to the oldest and stops when visit answers false. It names no key the
// history log behind the WAL states, so a caller that reads the live statements of a
// range pays the records the WAL holds and never the records a switch replaced.
//   - The newest statement of a key is the one the WAL carries, so the walk names every key the range states now: a record leaves the WAL only behind a newer commit that replaced it
func (k *journalKV) eachHotNewestFirstOwnRange(ctx context.Context, visit func(key string) (bool, error)) error {
	return k.eachOwnRangeNewestFirst(ctx, visit, nil)
}

// eachOwnRangeNewestFirst walks this range's active WAL from its newest commit to its
// oldest and stops when visit answers false, handing the view back before each visit
// the way EachCommittedNewestFirst does.
//   - behind names the keys the WAL states no entry for once the hot walk ran to its end, and nil is the walk of a caller that asks the active statements alone
//   - the two phases stand in one hold of the view's lock, so a switch that waits for the walk cannot replace the log between them
func (k *journalKV) eachOwnRangeNewestFirst(ctx context.Context, visit func(key string) (bool, error), behind func(stated func(key string) bool, visit func(key string, value []byte) (bool, error)) error) (err error) {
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
	stopped := false
	step := func(key string) (bool, error) {
		k.mu.Unlock()
		defer k.mu.Lock()
		more, err := visit(key)
		if err != nil || !more {
			stopped = true
		}
		return more, err
	}
	k.walks++
	defer func() {
		if finishErr := k.finishWalkLocked(); finishErr != nil {
			err = errors.Join(err, finishErr)
		}
	}()
	if err := k.log.eachKeyNewestFirst(step); err != nil || stopped {
		return err
	}
	if behind == nil || k.history == nil || !k.history.stated {
		return nil
	}
	return behind(k.hotStatesLocked(), func(key string, _ []byte) (bool, error) {
		return visit(key)
	})
}

// hotStatesLocked answers the probe the history walk reads: whether this view's hot
// log still states one key, tombstones included. A statement the hot log carries wins
// over the history behind it, and a tombstone there suppresses the older value, so
// the walk reads one probe per historical key instead of a copy of every hot key —
// the copy is what a walk that names a bounded prefix must not pay. The caller holds
// the lock and the descriptors of this view's log, because the probe reads its index.
func (k *journalKV) hotStatesLocked() func(string) bool {
	return func(key string) bool {
		if k.log == nil {
			return false
		}
		_, state, err := k.log.lookup(key)
		return err == nil && state != journalSlotEmpty
	}
}

// commitOrderSeek is the capability of an engine whose commit order can be entered at the commit that last stated one key, instead of only from the newest commit.
//   - it is a capability and not a method every engine carries: an engine that keeps no commit order answers none of it
//   - a caller reads the answer through the type assertion, so a walk without it stays the walk it always was
//   - OrderLineEnd answers where the commit that last stated the key ends in the commit order, in one probe of the identity index and one read of the order-line index
//   - EachCommittedNewestFirstFrom names the held keys from that byte to the oldest on the terms EachCommittedNewestFirst states
//   - so an entry point decides what the walk reads and never what it answers
type commitOrderSeek interface {
	OrderLineEnd(ctx context.Context, key string) (int64, bool, error)
	EachCommittedNewestFirstFrom(ctx context.Context, from int64, visit func(key string, value []byte) (bool, error)) error
}

var _ commitOrderSeek = (*journalKV)(nil)

// factStatementOrder is the capability of an engine that answers the committed statements
// of one key, newest first, together with the withdrawals a commit filed between them.
// A caller that refuses the newest statement of a key — the value does not decode as the
// statement the caller filed, or a commit withdrew the key — reads the statement behind it
// instead of answering the key as one no commit holds.
//   - it is a capability and not a method every engine carries: an engine that keeps no commit order answers none of it, and the caller then reads what the newest state says
//   - the walk is keyed, so the caller pays the statements of that one key and never a table of the keys the log holds
//   - visit answers false to end the walk where it stands, so a caller stops at the newest statement it accepts
type factStatementOrder interface {
	// EachStatementNewestFirst answers every committed statement of key, newest first:
	// the value a commit left under the key, or the withdrawal a commit filed for it.
	EachStatementNewestFirst(ctx context.Context, key string, visit func(value []byte, deleted bool) (bool, error)) error
}

var _ factStatementOrder = (*journalKV)(nil)

// orderLineEndOwnRange answers the byte the order line of the commit that last stated one key ends
// at, and whether this view states one. A view that holds no order-line index, a key the
// index holds none of and a record outside the bytes this view states all answer false, so
// a caller walks the order file as it did before this index existed.
func (k *journalKV) orderLineEndOwnRange(ctx context.Context, key string) (int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return 0, false, ErrReadAfterClose
	}
	if err := k.maintenanceFailureLocked(); err != nil {
		return 0, false, err
	}
	if err := k.takeRangeHandlesLocked(ctx); err != nil {
		return 0, false, err
	}
	defer k.dropRangeHandlesLocked()
	return k.log.addr.orderLineOf(key)
}

func (k *journalKV) eachCommittedNewestFirstFromOwnRange(ctx context.Context, from int64, visit func(key string, value []byte) (bool, error)) (err error) {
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
	step := func(key string, value []byte) (bool, error) {
		k.mu.Unlock()
		defer k.mu.Lock()
		return visit(key, value)
	}
	return k.log.addr.eachNewestFirstAtValue(from, step)
}
