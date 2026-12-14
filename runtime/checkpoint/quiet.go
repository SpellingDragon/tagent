// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// SliceProjection names the session replay projection checkpoint slice.
const SliceProjection = "projection"

// SliceDelivery names the outbound delivery obligation checkpoint slice.
const SliceDelivery = "delivery"

// SliceTasks names the task registry and settlement receipt checkpoint slice.
const SliceTasks = "tasks"

// SliceInputs names the pending round input checkpoint slice.
const SliceInputs = "inputs"

// SliceCompress names the unanswered compression judgment checkpoint slice.
const SliceCompress = "compress"

// SliceGovernance names the governance and approval attention checkpoint slice.
const SliceGovernance = "governance"

// quietPointKeyPrefix prefixes derived commit-order quiet-point markers in the KV store.
const quietPointKeyPrefix = "tagent/checkpoint/v1/quiet:"

// QuietPointKeyPrefix exports the quiet-point KV key prefix.
const QuietPointKeyPrefix = quietPointKeyPrefix

// ErrUnreadable reports a checkpoint fact whose payload fails decoding or verification.
var ErrUnreadable = errors.New("assembly: the checkpoint fact states no readable checkpoint")

// ErrSurvivorUnstated reports a projection survivor missing both chain body and carried fold text.
var ErrSurvivorUnstated = errors.New("assembly: the checkpoint names a survivor the chain states no entry for")

// ErrRequiredFactUnstated reports a slice-required fact absent from durable storage on restore.
var ErrRequiredFactUnstated = errors.New("assembly: the checkpoint names a required fact the chain no longer holds")

// fallbackSlices lists built-in slices that own dedicated cold-boot fallback coverage paths.
var fallbackSlices = map[string]bool{
	SliceProjection:         true,
	SliceDelivery:           true,
	SliceTasks:              true,
	SliceInputs:             true,
	SliceCompress:           true,
	state.StateSliceMailbox: true,
	SliceGovernance:         true,
}

// IsFallbackSlice reports whether slice name has a built-in cold-boot fallback reader when omitted from a cut.
func IsFallbackSlice(name string) bool {
	return fallbackSlices[name]
}

// orderedAppend is satisfied by storage engines supporting commit-ordered KV appends without extra barrier flushes.
type orderedAppend interface {
	AppendOrdered(ctx context.Context, batch ledger.Batch) error
}

// sessionSlot tracks in-flight writes and idle notification for one addressed session chain.
type sessionSlot struct {
	inFlight int
	idle     chan struct{}
}

type slotKey struct {
	partition int
	session   event.SessionID
}

type chainSeed struct {
	maxTokens int
	survivors []replay.ProjectionEntry
}

type inputRecord struct {
	address  event.Address
	instance event.InstanceID
	key      event.EventID
}

// Consumer coordinates global and per-session in-flight commit fences, checkpoint cuts, filer lifecycle, and boot restoration state.
type Consumer struct {
	mu       sync.Mutex
	inFlight int
	idle     chan struct{}
	sessions map[event.Address]*sessionSlot

	cpMu sync.Mutex

	stateMu          sync.Mutex
	filerStarted     bool
	filerStopped     bool
	cpDue            chan struct{}
	cpPending        map[event.Address]struct{}
	cpStop           chan struct{}
	cpStopOnce       sync.Once
	cpDone           chan struct{}
	cpDoneOnce       sync.Once
	filed            event.EventID
	offset           event.CheckpointOffset
	checkpointSlices map[string]bool
	sessionCuts      map[slotKey]event.CheckpointOffset
	restoreSeats     []interface {
		SeatRestore(context.Context, []event.CheckpointSlice) error
	}
	coverageRestores []interface {
		RestoreCoverage(context.Context, *ledger.Tier) error
	}
	restoredSlices   map[string]bool
	fullReplayOnBoot bool
	restoredProj     map[event.Address]*chainSeed
	bootFilterActive bool
	dormantRanges    map[string]bool
	activeBootRanges []string
	slotRangeKeys    map[slotKey]string
	dormantSeeds     map[event.Address]*chainSeed
	wakingSessions   map[event.Address]chan struct{}
	wakeErrors       map[event.Address]error
	restoredInputs   []inputRecord
}

// NewFence constructs an idle commit fence and checkpoint state coordinator.
func NewFence() *Consumer {
	return &Consumer{
		cpDue:            make(chan struct{}, 1),
		cpStop:           make(chan struct{}),
		cpDone:           make(chan struct{}),
		sessionCuts:      map[slotKey]event.CheckpointOffset{},
		checkpointSlices: map[string]bool{},
		restoredSlices:   map[string]bool{},
	}
}

// Enter records the start of a global in-flight write unit.
func (f *Consumer) Enter() {
	f.mu.Lock()
	if f.inFlight == 0 {
		f.idle = make(chan struct{})
	}
	f.inFlight++
	f.mu.Unlock()
}

// Leave records the completion of a global in-flight write unit and wakes idle waiters at zero.
func (f *Consumer) Leave() {
	f.mu.Lock()
	f.inFlight--
	if f.inFlight <= 0 && f.idle != nil {
		close(f.idle)
		f.idle = nil
	}
	f.mu.Unlock()
}

// Await blocks until all global in-flight write units drain or ctx cancels.
func (f *Consumer) Await(ctx context.Context) error {
	for {
		f.mu.Lock()
		idle := f.idle
		f.mu.Unlock()
		if idle == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-idle:
		}
	}
}

// EnterSession records the start of an in-flight write unit scoped to addr.
func (f *Consumer) EnterSession(addr event.Address) {
	f.mu.Lock()
	if f.inFlight == 0 {
		f.idle = make(chan struct{})
	}
	f.inFlight++
	if addr.SessionID != "" {
		if f.sessions == nil {
			f.sessions = map[event.Address]*sessionSlot{}
		}
		held := f.sessions[addr]
		if held == nil {
			held = &sessionSlot{}
			f.sessions[addr] = held
		}
		if held.inFlight == 0 {
			held.idle = make(chan struct{})
		}
		held.inFlight++
	}
	f.mu.Unlock()
}

// LeaveSession records completion of a session-scoped write unit and releases idle waiters.
func (f *Consumer) LeaveSession(addr event.Address) {
	f.mu.Lock()
	f.inFlight--
	if f.inFlight <= 0 && f.idle != nil {
		close(f.idle)
		f.idle = nil
	}
	if addr.SessionID != "" {
		if held := f.sessions[addr]; held != nil {
			held.inFlight--
			if held.inFlight <= 0 {
				if held.idle != nil {
					close(held.idle)
					held.idle = nil
				}
				delete(f.sessions, addr)
			}
		}
	}
	f.mu.Unlock()
}

// AwaitSession blocks until all in-flight writes on addr drain or ctx cancels.
func (f *Consumer) AwaitSession(ctx context.Context, addr event.Address) error {
	if addr.SessionID == "" {
		return f.Await(ctx)
	}
	for {
		f.mu.Lock()
		var idle chan struct{}
		if held := f.sessions[addr]; held != nil {
			idle = held.idle
		}
		f.mu.Unlock()
		if idle == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-idle:
		}
	}
}

// QuietPointKey formats the commit-order marker key of partition and seq.
func QuietPointKey(partition int, seq int64) string {
	return quietPointKeyPrefix + strconv.Itoa(partition) + ":" + strconv.FormatInt(seq, 10)
}

// QuietPointCut parses a quiet-point marker key into its partition and expected checkpoint event key.
func QuietPointCut(marker string) (int, event.EventID, bool) {
	spelled, held := strings.CutPrefix(marker, quietPointKeyPrefix)
	if !held {
		return 0, "", false
	}
	partStr, seqStr, held := strings.Cut(spelled, ":")
	if !held {
		return 0, "", false
	}
	partition, err := strconv.Atoi(partStr)
	if err != nil {
		return 0, "", false
	}
	seq, err := strconv.ParseInt(seqStr, 10, 64)
	if err != nil {
		return 0, "", false
	}
	return partition, event.EventID(event.CheckpointKey(partition, seq)), true
}

// QuietPointBoundsAccount verifies that the checkpoint fact named by marker was durably committed in framework scope.
func QuietPointBoundsAccount(ctx context.Context, tier *ledger.Tier, marker string) (bool, error) {
	partition, cut, named := QuietPointCut(marker)
	if !named {
		return false, nil
	}
	_, held, err := tier.Segments.GetEventInScope(ctx, durable.Framework(), cut, partition)
	if err != nil {
		return false, fmt.Errorf("tagent: read the cut %s a quiet point names: %w", cut, err)
	}
	return held, nil
}

// StateQuietPoint records a quiet-point marker in the commit-ordered KV log under landingMu.
func StateQuietPoint(ctx context.Context, tier *ledger.Tier, landingMu *sync.Mutex, partition int, seq int64, cut event.EventID) error {
	if tier == nil {
		return nil
	}
	if _, ordered := tier.Store.(ledger.CommitOrder); !ordered {
		return nil
	}
	if landingMu != nil {
		landingMu.Lock()
		defer landingMu.Unlock()
	}
	batch := ledger.Batch{Owner: durable.Framework(), Puts: []ledger.Pair{{
		Key:   QuietPointKey(partition, seq),
		Value: []byte(cut),
	}}}
	if appender, holds := tier.Store.(orderedAppend); holds {
		return appender.AppendOrdered(ctx, batch)
	}
	return tier.Store.Commit(ctx, batch)
}

// TailFactKeys collects KV keys committed after the newest verified framework quiet-point marker.
func TailFactKeys(
	ctx context.Context,
	tier *ledger.Tier,
	filtered bool,
	activeRanges []string,
	infof func(string, ...any),
) (map[string]struct{}, error) {
	if tier == nil || tier.Store == nil {
		return nil, nil
	}
	order, holds := tier.Store.(ledger.CommitOrder)
	if !holds {
		if infof != nil {
			infof("tagent: the storage states no commit order, so the boot reads the whole task log")
		}
		return nil, nil
	}
	tail := map[string]struct{}{}
	marker := ""
	if filtered {
		if err := ledger.EachCommittedInRangeNewestFirst(ctx, tier, "framework", func(key string, _ []byte) (bool, error) {
			if strings.HasPrefix(key, quietPointKeyPrefix) {
				marker = key
				return false, nil
			}
			tail[key] = struct{}{}
			return true, nil
		}); err != nil {
			return nil, err
		}
		if marker != "" {
			for _, rangeKey := range activeRanges {
				if err := ledger.EachCommittedInRangeNewestFirst(ctx, tier, rangeKey, func(key string, _ []byte) (bool, error) {
					tail[key] = struct{}{}
					return true, nil
				}); err != nil {
					return nil, err
				}
			}
		}
	} else {
		if err := order.EachCommittedNewestFirst(ctx, func(key string, _ []byte) (bool, error) {
			if strings.HasPrefix(key, quietPointKeyPrefix) {
				marker = key
				return false, nil
			}
			tail[key] = struct{}{}
			return true, nil
		}); err != nil {
			return nil, err
		}
	}
	if marker == "" {
		if infof != nil {
			infof("tagent: the commit order states no quiet point of a cut, so the boot reads the whole task log")
		}
		return nil, nil
	}
	bounded, err := QuietPointBoundsAccount(ctx, tier, marker)
	if err != nil {
		return nil, err
	}
	if !bounded {
		if infof != nil {
			infof("tagent: the quiet point %s names no filed cut, so the boot reads the whole task log", marker)
		}
		return nil, nil
	}
	return tail, nil
}

// LockCheckpoint acquires the framework checkpoint serialization lock.
func (c *Consumer) LockCheckpoint() { c.cpMu.Lock() }

// UnlockCheckpoint releases the framework checkpoint serialization lock.
func (c *Consumer) UnlockCheckpoint() { c.cpMu.Unlock() }
