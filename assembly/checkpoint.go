// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package assembly

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	pkgcheckpoint "github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/state"
)

const (
	checkpointSliceProjection = pkgcheckpoint.SliceProjection
	checkpointSliceDelivery   = pkgcheckpoint.SliceDelivery
	checkpointSliceTasks      = pkgcheckpoint.SliceTasks
	checkpointSliceInputs     = pkgcheckpoint.SliceInputs
	checkpointSliceCompress   = pkgcheckpoint.SliceCompress
	checkpointSliceGovernance = pkgcheckpoint.SliceGovernance
	quietPointKeyPrefix       = pkgcheckpoint.QuietPointKeyPrefix
)

// ErrCheckpointUnreadable reports a checkpoint fact whose payload fails decoding or verification.
var ErrCheckpointUnreadable = pkgcheckpoint.ErrUnreadable

// ErrCheckpointSurvivorUnstated reports a projection survivor missing both chain body and carried fold text.
var ErrCheckpointSurvivorUnstated = pkgcheckpoint.ErrSurvivorUnstated

// ErrCheckpointRequiredFactUnstated reports a slice-required fact absent from durable storage on restore.
var ErrCheckpointRequiredFactUnstated = pkgcheckpoint.ErrRequiredFactUnstated

type commitFence struct {
	once  sync.Once
	inner *pkgcheckpoint.Consumer
}

func (f *commitFence) fence() *pkgcheckpoint.Consumer {
	f.once.Do(func() { f.inner = pkgcheckpoint.NewFence() })
	return f.inner
}

func (f *commitFence) enter()                          { f.fence().Enter() }
func (f *commitFence) leave()                          { f.fence().Leave() }
func (f *commitFence) await(ctx context.Context) error { return f.fence().Await(ctx) }
func (f *commitFence) enterSession(addr event.Address) { f.fence().EnterSession(addr) }
func (f *commitFence) leaveSession(addr event.Address) { f.fence().LeaveSession(addr) }
func (f *commitFence) awaitSession(ctx context.Context, a event.Address) error {
	return f.fence().AwaitSession(ctx, a)
}

// StateRegistry returns the state slice registry owned by this run.
func (r *Run) StateRegistry() *state.StateRegistry {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states == nil {
		r.states = state.NewStateRegistry()
	}
	return r.states
}

// RegisterStateSlice binds a recoverable state slice holder onto this run's state seam.
func (r *Run) RegisterStateSlice(holder state.Stateful) (func() error, error) {
	if r == nil {
		return nil, errors.New("assembly: the run is nil")
	}
	return r.StateRegistry().Register(holder)
}

func (r *Run) checkpointWatermark() event.CheckpointOffset {
	r.landing.Lock()
	defer r.landing.Unlock()
	return pkgcheckpoint.CopyOffset(r.landedSeq)
}

// Checkpoint awaits a global quiet point and files an aggregated framework checkpoint fact.
func (r *Run) Checkpoint(ctx context.Context) (event.EventID, bool, error) {
	if r == nil {
		return "", false, nil
	}
	r.checkpointMu.Lock()
	defer r.checkpointMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	r.mu.Lock()
	tier := r.tier
	owner := r.checkpointOwnerLocked()
	r.mu.Unlock()
	if tier == nil || owner.AgentID == "" {
		return "", false, nil
	}
	offset := r.checkpointWatermark()
	partition := memory.PartitionIDFromName(string(owner.AgentID))
	key := event.EventID(event.CheckpointKey(partition, offset[partition]))
	if err := r.flight.await(ctx); err != nil {
		return "", false, err
	}
	if err := pkgcheckpoint.StateQuietPoint(ctx, tier, &r.landing, partition, offset[partition], key); err != nil {
		return "", false, fmt.Errorf("tagent: state the quiet point of the framework checkpoint %s: %w", key, err)
	}
	slices, err := r.states.SnapshotState(ctx)
	if err != nil {
		return "", false, err
	}
	cp, err := event.CheckpointFor(offset, slices)
	if err != nil {
		return "", false, err
	}
	cp.Key = string(key)
	if _, err := r.commitFrameworkFactChecked(ctx, checkpointEventOf(cp, owner)); err != nil {
		return "", false, fmt.Errorf("tagent: file the framework checkpoint %s: %w", key, err)
	}
	r.mu.Lock()
	r.checkpointFiled = key
	r.checkpointOffset = offset
	r.mu.Unlock()
	return key, true, nil
}

// CheckpointSession awaits a session quiet point and files a per-session checkpoint fact for addr.
func (r *Run) CheckpointSession(ctx context.Context, addr event.Address) (event.EventID, bool, error) {
	if r == nil || !addr.IsComplete() {
		return "", false, nil
	}
	if err := r.ensureSessionRestored(ctx, addr); err != nil {
		return "", false, err
	}
	r.checkpointMu.Lock()
	defer r.checkpointMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	r.mu.Lock()
	tier := r.tier
	r.mu.Unlock()
	if tier == nil {
		return "", false, nil
	}
	offset := r.checkpointWatermark()
	if err := r.flight.awaitSession(ctx, addr); err != nil {
		return "", false, err
	}
	slices, err := r.states.SnapshotSessionState(ctx, addr)
	if err != nil || len(slices) == 0 {
		return "", false, err
	}
	cp, err := event.CheckpointFor(offset, slices)
	if err != nil {
		return "", false, err
	}
	key, err := event.CheckpointSessionKey(addr, offset, slices)
	if err != nil {
		return "", false, err
	}
	cp.Key = string(key)
	if _, err := r.commitFactChecked(ctx, checkpointEventOf(cp, addr)); err != nil {
		return "", false, fmt.Errorf("tagent: file the session checkpoint %s of session %s: %w", key, addr.SessionID, err)
	}
	return key, true, nil
}

func checkpointEventOf(cp event.Checkpoint, owner event.Address) event.Event {
	return pkgcheckpoint.CheckpointEvent(cp, owner)
}

func (r *Run) checkpointOwnerLocked() event.Address {
	active := make([]event.Address, 0, len(r.replays))
	for addr := range r.replays {
		active = append(active, addr)
	}
	dormant := make([]event.Address, 0, len(r.dormantSeeds))
	for addr := range r.dormantSeeds {
		dormant = append(dormant, addr)
	}
	return pkgcheckpoint.SelectOwner(active, dormant)
}

func (r *Run) requestSessionCheckpoint(addr event.Address) {
	if r == nil || r.checkpointDue == nil || !addr.IsComplete() {
		return
	}
	r.mu.Lock()
	if r.checkpointSessionPending == nil {
		r.checkpointSessionPending = map[event.Address]struct{}{}
	}
	r.checkpointSessionPending[addr] = struct{}{}
	r.mu.Unlock()
	select {
	case r.checkpointDue <- struct{}{}:
	default:
	}
}

func (r *Run) takeSessionDue() []event.Address {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.checkpointSessionPending) == 0 {
		return nil
	}
	pending := make([]event.Address, 0, len(r.checkpointSessionPending))
	for addr := range r.checkpointSessionPending {
		pending = append(pending, addr)
	}
	r.checkpointSessionPending = nil
	sortAddresses(pending)
	return pending
}

func (r *Run) startCheckpointFiler(ctx context.Context) {
	finish := func() {
		if r != nil && r.checkpointDone != nil {
			r.checkpointDoneOnce.Do(func() { close(r.checkpointDone) })
		}
	}
	if r == nil || r.checkpointDue == nil || r.checkpointStop == nil {
		finish()
		return
	}
	go func() {
		defer finish()
		bg := context.WithoutCancel(ctx)
		for {
			select {
			case <-r.checkpointStop:
				return
			default:
			}
			select {
			case <-r.checkpointStop:
				return
			case <-r.checkpointDue:
			}
			for _, addr := range r.takeSessionDue() {
				if _, _, err := r.CheckpointSession(bg, addr); err != nil {
					assemblyError("tagent: the session checkpoint of %v was not filed: %v", addr, err)
				}
			}
		}
	}()
}

func (r *Run) stopCheckpointFiler() {
	if r == nil || r.checkpointStop == nil {
		return
	}
	r.checkpointStopOnce.Do(func() { close(r.checkpointStop) })
	if r.checkpointDone != nil {
		<-r.checkpointDone
	}
}

func (r *Run) fileClosingCheckpoint(ctx context.Context, budget time.Time) error {
	if r == nil {
		return nil
	}
	return pkgcheckpoint.FileClosing(ctx, budget, r.Checkpoint, assemblyWarn)
}

// CheckpointFiled reports the key and watermark offset of the last framework checkpoint filed or restored.
func (r *Run) CheckpointFiled() (event.EventID, event.CheckpointOffset) {
	if r == nil {
		return "", nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkpointFiled, r.checkpointOffset
}

func (r *Run) attachRestoreStore(tier *ledger.Tier) {
	if r == nil || tier == nil {
		return
	}
	r.mu.Lock()
	if r.tier == nil {
		r.tier = tier
	}
	r.mu.Unlock()
}

type restoreSeat interface {
	SeatRestore(ctx context.Context, slices []event.CheckpointSlice) error
}

type coverageRestore interface {
	RestoreCoverage(ctx context.Context, tier *ledger.Tier) error
}

func (r *Run) seatRestoreState(ctx context.Context, slices []event.CheckpointSlice) error {
	for _, seat := range r.restoreSeats {
		if err := seat.SeatRestore(ctx, slices); err != nil {
			return err
		}
	}
	return nil
}

func (r *Run) restoreCoverageState(ctx context.Context, tier *ledger.Tier) error {
	for _, owner := range r.coverageRestores {
		if err := owner.RestoreCoverage(ctx, tier); err != nil {
			return err
		}
	}
	return nil
}

func (r *Run) durableAccount() *state.DurableCommit {
	if r == nil || r.commit == nil {
		return nil
	}
	d, _ := r.commit.inner.(*state.DurableCommit)
	return d
}

func (r *Run) noteRestoredSlices(slices []event.CheckpointSlice) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.restoredSlices == nil {
		r.restoredSlices = make(map[string]bool, len(slices))
	}
	for _, slice := range slices {
		r.restoredSlices[slice.Name] = true
	}
}

func (r *Run) judgeContributedSliceCoverage() {
	r.mu.Lock()
	stated := make(map[string]bool, len(r.restoredSlices))
	for name := range r.restoredSlices {
		stated[name] = true
	}
	states := r.states
	r.mu.Unlock()
	if len(stated) == 0 || states == nil {
		return
	}
	for _, name := range states.Names() {
		if pkgcheckpoint.IsFallbackSlice(name) || stated[name] {
			continue
		}
		r.mu.Lock()
		r.fullReplayOnBoot = true
		r.mu.Unlock()
		assemblyInfo("tagent: the restored cut states no slice of %q, so this boot replays every chain from its beginning", name)
		return
	}
}

func quietPointKey(partition int, seq int64) string {
	return pkgcheckpoint.QuietPointKey(partition, seq)
}
func quietPointCut(marker string) (int, event.EventID, bool) {
	return pkgcheckpoint.QuietPointCut(marker)
}

func tailFactKeys(ctx context.Context, tier *ledger.Tier) (map[string]struct{}, error) {
	var r *Run
	return r.tailFactKeys(ctx, tier)
}

func (r *Run) tailFactKeys(ctx context.Context, tier *ledger.Tier) (map[string]struct{}, error) {
	filtered := r != nil && r.hasBootFilter()
	var active []string
	if filtered {
		active = r.bootActiveRangesSnapshot()
	}
	return pkgcheckpoint.TailFactKeys(ctx, tier, filtered, active, assemblyInfo)
}

type sessionCheckpointRef struct {
	slot anchorSlot
	ref  anchorRef
}

type restoredChain struct {
	maxTokens int
	survivors []anchorEntry
}

func newestCuts(ctx context.Context, tier *ledger.Tier) ([]sessionCheckpointRef, anchorRef, bool, error) {
	var ordered []sessionCheckpointRef
	fwKey, fwPart, fwSeq, stated, err := pkgcheckpoint.DiscoverNewestCuts(ctx, tier, func(partition int, session event.SessionID, key event.EventID, seq int64) {
		slot := anchorSlot{partition: partition, session: session}
		ordered = append(ordered, sessionCheckpointRef{
			slot: slot,
			ref:  anchorRef{key: key, partition: partition, seq: seq, typ: event.TypeCheckpoint, session: session},
		})
	})
	if err != nil {
		return nil, anchorRef{}, false, err
	}
	return ordered, anchorRef{key: fwKey, partition: fwPart, seq: fwSeq, typ: event.TypeCheckpoint}, stated, nil
}

func (r *Run) restoreNewestCheckpoint(ctx context.Context, tier *ledger.Tier, framework anchorRef, stated bool, seatFromCut bool) (event.CheckpointOffset, bool, error) {
	if !stated {
		return nil, false, nil
	}
	r.attachRestoreStore(tier)
	evt, cp, err := pkgcheckpoint.DecodeFrameworkCheckpoint(ctx, tier, framework.key, framework.partition)
	if err != nil {
		return nil, false, fmt.Errorf("tagent: restore the framework checkpoint %s: %w", framework.key, err)
	}
	slices, err := inheritCompressSliceAgents(cp.Slices, evt.Owner)
	if err != nil {
		return nil, false, fmt.Errorf("tagent: restore the framework checkpoint %s: %w: %s", framework.key, err, framework.key)
	}
	seat := cp.Slices
	if !seatFromCut {
		seat = nil
	}
	if err := r.seatRestoreState(ctx, seat); err != nil {
		return nil, false, fmt.Errorf("tagent: restore the framework checkpoint %s: %w", framework.key, err)
	}
	if err := r.states.RestoreState(ctx, slices); err != nil {
		return nil, false, fmt.Errorf("tagent: restore the framework checkpoint %s: %w", framework.key, err)
	}
	present := make(map[string]bool, len(cp.Slices))
	for _, slice := range cp.Slices {
		present[slice.Name] = true
	}
	r.mu.Lock()
	r.checkpointFiled = event.EventID(cp.Key)
	r.checkpointOffset = cp.Offset
	r.checkpointSlices = present
	r.mu.Unlock()
	r.noteRestoredSlices(cp.Slices)
	return cp.Offset, true, nil
}

func (r *Run) restoreSessionCheckpoints(ctx context.Context, tier *ledger.Tier, chains []sessionCheckpointRef) error {
	if tier == nil {
		return nil
	}
	for _, chain := range chains {
		r.attachRestoreStore(tier)
		evt, cp, err := pkgcheckpoint.DecodeSessionCheckpoint(ctx, tier, chain.ref.rangeKey, chain.ref.key, chain.ref.partition)
		if err != nil {
			return err
		}
		slices, err := inheritCompressSliceAgents(cp.Slices, evt.Owner)
		if err != nil {
			return fmt.Errorf("%w: %s", err, chain.ref.key)
		}
		if err := r.states.RestoreState(ctx, slices); err != nil {
			return err
		}
		if len(cp.Offset) > 0 {
			r.mu.Lock()
			if r.sessionCuts == nil {
				r.sessionCuts = map[anchorSlot]event.CheckpointOffset{}
			}
			r.sessionCuts[anchorSlot{partition: chain.ref.partition, session: chain.ref.session}] = pkgcheckpoint.CopyOffset(cp.Offset)
			r.mu.Unlock()
		}
		r.noteRestoredSlices(cp.Slices)
	}
	return nil
}

func pastCut(offset event.CheckpointOffset, ref anchorRef) bool {
	return pkgcheckpoint.PastCut(offset, ref.partition, ref.seq)
}

func (r *Run) pastReplayCut(ref anchorRef, framework event.CheckpointOffset) bool {
	if ref.session != "" {
		r.mu.Lock()
		own, held := r.sessionCuts[anchorSlot{partition: ref.partition, session: ref.session}]
		r.mu.Unlock()
		if held {
			return pastCut(own, ref)
		}
	}
	return framework == nil || pastCut(framework, ref)
}

func (r *Run) checkpointCut(slice string) event.CheckpointOffset {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.checkpointOffset) == 0 || !r.checkpointSlices[slice] {
		return nil
	}
	return pkgcheckpoint.CopyOffset(r.checkpointOffset)
}

func (r *Run) eachFactPastItsChainsCut(ctx context.Context, tier *ledger.Tier, slice string, visit func(ledger.StoredEvent) error) error {
	framework := r.checkpointCut(slice)
	var refs []anchorRef
	if err := r.eachBootHotIndexNewestFirstUntil(ctx, tier, func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error) {
		ref := anchorRef{key: key, partition: partition, seq: seq, typ: typ, session: session}
		if typ != event.TypeCheckpoint && r.pastReplayCut(ref, framework) {
			refs = append(refs, ref)
		}
		return true, nil
	}); err != nil {
		return err
	}
	for i := len(refs) - 1; i >= 0; i-- {
		slot := anchorSlot{partition: refs[i].partition, session: refs[i].session}
		stored, held, err := r.getBootSlotEvent(ctx, tier, slot, refs[i].key, refs[i].partition)
		if err != nil {
			return err
		}
		if !held {
			return fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, refs[i].key)
		}
		if err := visit(stored); err != nil {
			return err
		}
	}
	return nil
}

type projectionStateSlice struct{ run *Run }

type projectionSliceWire struct {
	Sessions        []projectionSliceSession `json:"sessions"`
	RangeWatermarks map[string][2]int64      `json:"range_watermarks,omitempty"`
}

type projectionSliceSession struct {
	Agent     string        `json:"agent"`
	Session   string        `json:"session"`
	MaxTokens int           `json:"max_tokens"`
	Entries   []anchorEntry `json:"entries"`
}

func (s projectionStateSlice) StateName() string { return checkpointSliceProjection }
func (s projectionStateSlice) SnapshotState(context.Context) ([]byte, error) {
	return s.run.projectionSliceWhere(nil)
}
func (s projectionStateSlice) RestoreState(_ context.Context, p []byte) error {
	return s.run.restoreProjectionSlice(p)
}
func (s projectionStateSlice) ReduceRepeat(context.Context, event.Event) error { return nil }
func (s projectionStateSlice) Reduce(ctx context.Context, evt event.Event) error {
	if entry, mapped := mappedEntryOf(evt); mapped {
		s.run.foldMapped(ctx, evt, entry)
	}
	return nil
}

func (s projectionStateSlice) SnapshotSessionState(_ context.Context, addr event.Address) (state.SessionMaterial, error) {
	if addr.SessionID == "" {
		return state.SessionMaterial{}, nil
	}
	raw, err := s.run.projectionSliceWhere(func(held event.Address) bool { return held == addr })
	if err != nil {
		return state.SessionMaterial{}, err
	}
	filtered, err := pkgcheckpoint.FilterProjectionSessionPayload(raw)
	if err != nil || filtered == nil {
		return state.SessionMaterial{}, err
	}
	return pkgcheckpoint.ProjectionSessionMaterial(filtered)
}

func (r *Run) projectionSliceWhere(keep func(event.Address) bool) ([]byte, error) {
	r.mu.Lock()
	tier := r.tier
	var addrs []event.Address
	entries := make(map[event.Address]replayEntry, len(r.replays))
	dormant := make(map[event.Address]*restoredChain, len(r.dormantSeeds))
	for addr, held := range r.replays {
		if held.projection != nil && (keep == nil || keep(addr)) {
			addrs = append(addrs, addr)
			entries[addr] = held
		}
	}
	for addr, seed := range r.dormantSeeds {
		if seed != nil && (keep == nil || keep(addr)) {
			if _, loaded := entries[addr]; !loaded {
				addrs = append(addrs, addr)
				dormant[addr] = seed
			}
		}
	}
	r.mu.Unlock()
	return pkgcheckpoint.MarshalProjectionPayload(tier, keep == nil, addrs, func(addr event.Address) (int, []replay.ProjectionEntry, bool) {
		if held, ok := entries[addr]; ok {
			src := held.projection.Entries()
			out := make([]replay.ProjectionEntry, len(src))
			for i, e := range src {
				e.Content = carriedTextOf(e)
				out[i] = e
			}
			return held.window.ContextWindow, out, true
		}
		if seed, ok := dormant[addr]; ok {
			out := make([]replay.ProjectionEntry, len(seed.survivors))
			for i, e := range seed.survivors {
				out[i] = replay.ProjectionEntry{Key: e.Key, Type: e.Type, Summary: e.Summary, Content: e.Content, Time: time.UnixMilli(e.Time)}
			}
			return seed.maxTokens, out, true
		}
		return 0, nil, false
	})
}

func (r *Run) restoreProjectionSlice(payload []byte) error {
	seeds := map[event.Address]*restoredChain{}
	err := pkgcheckpoint.UnmarshalProjectionPayload(payload, func(addr event.Address, maxTokens int, entries []replay.ProjectionEntry) {
		surv := make([]anchorEntry, len(entries))
		for i, e := range entries {
			surv[i] = anchorEntry{Key: e.Key, Type: e.Type, Summary: e.Summary, Content: e.Content, Time: e.Time.UnixMilli()}
		}
		seeds[addr] = &restoredChain{maxTokens: maxTokens, survivors: surv}
	})
	if err != nil {
		return err
	}
	r.mu.Lock()
	if r.restoredProjection == nil {
		r.restoredProjection = map[event.Address]*restoredChain{}
	}
	if r.dormantSeeds == nil {
		r.dormantSeeds = map[event.Address]*restoredChain{}
	}
	for addr, seed := range seeds {
		if r.isDormantRangeLocked(ledger.SessionRangeKey(addr)) {
			r.dormantSeeds[addr] = seed
		} else {
			r.restoredProjection[addr] = seed
		}
	}
	r.mu.Unlock()
	return nil
}

func (r *Run) takeRestoredProjection() map[event.Address]*restoredChain {
	r.mu.Lock()
	defer r.mu.Unlock()
	seeds := r.restoredProjection
	r.restoredProjection = nil
	return seeds
}

func restoredSeedOf(seeds map[event.Address]*restoredChain, slot anchorSlot) (*restoredChain, event.Address, bool) {
	for addr, seed := range seeds {
		if addr.SessionID == slot.session && memory.PartitionIDFromName(string(addr.AgentID)) == slot.partition {
			return seed, addr, true
		}
	}
	return nil, event.Address{}, false
}
