// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
//
// The checkpoint coordinator of one run: the framework's half of state
// management. Consumers that hold recoverable state register a slice on the
// state seam; the coordinator aggregates those slices at one partition-sequence
// cut and files the aggregated state as one checkpoint fact. Recovery is the
// mirror of it — read the newest checkpoint, hand every slice back to its
// holder, then replay the facts that landed past the cut through seedFact's
// isolated rebuild (memory ledger only, no After pass, no side effects) — so no
// consumer owns a recovery read path of its own. The newest framework checkpoint
// comes from a backwards walk of the commit order that stops at the first entry of
// the checkpoint type stating no session, so the commits since that checkpoint
// bound the walk; anchor discovery is one pass of the resident commit order that
// copies nothing and reads no body; and the bodies read are the ones committed past
// each chain's cut, except a chain the restored slices carry beside no fold
// product, which replays its whole chain.
//
// The cut is consistent by construction, and the construction is an ordering of
// the single-writer pipeline rather than a lock over it: the coordinator reads
// the watermark, drains the pipeline to a quiet point, reads every slice there
// with no lock of the run held, and files the checkpoint through one ordinary
// append.
//   - The quiet point is a drain and not a fence: a commit holds the flight from its landing to the state it leaves its holder in, so a pipeline holding no flight has applied every fact it landed.
//   - A settlement that lands past the cut is replayed again, and its settlement is idempotent, so the restored account is at worst caught up twice and never short.
//   - Nothing is held across the holders' reads, so a holder that commits under its own lock never waits on the cut that is asking it for its state.
package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// checkpointSliceProjection, checkpointSliceDelivery, checkpointSliceTasks,
// checkpointSliceInputs and checkpointSliceCompress name the framework's own
// state slices. A consumer mounted beside them carries a name of its own, so the
// two families never collide on the seam. The mailbox slice is not among them: it
// is keyed by state.StateSliceMailbox beside the holder that states it.
const (
	// checkpointSliceProjection carries the survivors of every session
	// projection the run presents.
	checkpointSliceProjection = "projection"
	// checkpointSliceDelivery carries the host's whole delivery account: the
	// settlement state of every obligation, the obligations still owed with
	// their body, target, lineage, attempt and hold, and the ordering sequence.
	checkpointSliceDelivery = "delivery"
	// checkpointSliceTasks carries the terminal state of every task the
	// registry settled.
	checkpointSliceTasks = "tasks"
	// checkpointSliceInputs carries the input rounds the chains of the run hold
	// with no answer, so the owed drives a restart reads are the rounds the cut
	// covered rather than only the ones that landed past it.
	checkpointSliceInputs = "inputs"
	// checkpointSliceCompress carries the compression consumer's account: the
	// judgments a producer filed and the identities a product answers, so a boot
	// that reads the checkpoint answers every judgment the cut covered instead of
	// executing the ones it skipped.
	checkpointSliceCompress = "compress"
)

// checkpointSliceGovernance is the state slice the governance seat states. Its name
// is owned by features/evolution/governance beside the seat that answers it, which
// this assembly names here to know the seat reads a cut that states no slice of it.
const checkpointSliceGovernance = "governance"

// restoredFallbackSlices names the state slices the framework's own wiring mounts.
// Each answers a cut that carries no slice of it out of what it serves instead of
// from an empty account: the projection bound falls back to the whole index walk,
// the task account seats itself from the whole log, the mailbox seats the
// obligations its durable account owes, the owed input rounds derive from the fact
// ledger, the compression account reads the judgments its cut covers none of, the
// delivery account rebuilds from the fact chain alone, and the governance seat
// reads the whole stream past its zero cut.
//
// The set is the framework's own faces, never a list a contributed holder joins: a
// holder outside it states no such read, so a cut that never stated its slice
// leaves it empty and the boot answers that by replaying every chain from its
// beginning (see judgeContributedSliceCoverage). A consumer added beside these
// needs no change here — it is answered a whole chain, which is the safe side of
// the judgment.
var restoredFallbackSlices = map[string]bool{
	checkpointSliceProjection: true,
	checkpointSliceDelivery:   true,
	checkpointSliceTasks:      true,
	checkpointSliceInputs:     true,
	checkpointSliceCompress:   true,
	state.StateSliceMailbox:   true,
	checkpointSliceGovernance: true,
}

// ErrCheckpointUnreadable reports a checkpoint fact whose payload does not state
// the cut and slices its identity was content-addressed over, so no state is
// restored from it.
var ErrCheckpointUnreadable = errors.New("assembly: the checkpoint fact states no readable checkpoint")

// ErrCheckpointSurvivorUnstated reports a checkpoint naming a survivor the chain
// states no entry for. The checkpoint names every survivor by identity, type,
// summary and moment and leaves the text to the chain, so a key the chain does
// not state is a checkpoint no boot can rebuild: restoring the entry beside no text
// would present the model material the process never wrote.
var ErrCheckpointSurvivorUnstated = errors.New("assembly: the checkpoint names a survivor the chain states no entry for")

// ErrCheckpointRequiredFactUnstated reports a checkpoint naming a committed fact
// its restore reads back that the chain states no entry for. The slice states the
// identity of every fact it still reads, so a chain that answers none for it is a
// checkpoint no boot can complete: the consumer would start beside state it never
// restored, and the work the fact carries would be silently lost instead of the
// restore refused by name.
var ErrCheckpointRequiredFactUnstated = errors.New("assembly: the checkpoint names a required fact the chain no longer holds")

// commitFence is the quiet point of the fact pipeline: one unit of work holds it
// from the landing of a fact to the state that fact leaves its holder in, and the
// coordinator drains the fence before it reads any state, so a cut is taken where
// the pipeline holds nothing half applied.
//
// The fence never excludes a commit: it is a count the coordinator waits on, not
// a lock the writer takes, so a commit that starts beside a cut lands past the
// cut's watermark and is replayed by the boot. Excluding it would be the lock over
// the commit stream this fence replaces — the one a holder's own commit waits on
// from inside the state reading that asked for it.
type commitFence struct {
	mu sync.Mutex
	// inFlight is the number of units of work the pipeline holds.
	inFlight int
	// idle is the channel a drain parks on: nil while no unit is in flight, and
	// a fresh channel closed by the unit that takes the last one off.
	idle chan struct{}
	// sessions is the per-chain count of the units of work the pipeline holds,
	// keyed by the full address of the chain. A unit of one agent session chain
	// counts here beside the whole, so a cut of one chain drains that chain alone
	// while the framework's own cut still drains every unit the run holds — and two
	// agents sharing one session id never widen each other's wait.
	sessions map[event.Address]*sessionFence
}

// sessionFence is the quiet point of one agent session chain: the units of work
// that chain holds while a commit lands and applies, beside the channel a drain of
// that chain parks on.
type sessionFence struct {
	inFlight int
	// idle is nil while no unit of this chain is in flight.
	idle chan struct{}
}

// enter counts one unit of work onto the fence.
func (f *commitFence) enter() {
	f.mu.Lock()
	if f.inFlight == 0 {
		f.idle = make(chan struct{})
	}
	f.inFlight++
	f.mu.Unlock()
}

// leave counts one unit of work off the fence and answers every drain parked on
// it once the pipeline holds none.
func (f *commitFence) leave() {
	f.mu.Lock()
	f.inFlight--
	if f.inFlight <= 0 && f.idle != nil {
		close(f.idle)
		f.idle = nil
	}
	f.mu.Unlock()
}

// await answers once the pipeline holds no unit of work: the quiet point a cut
// reads its state at. A unit that enters beside the returned answer lands past
// the cut the caller has already read, so the drain never waits for work the cut
// must also cover.
func (f *commitFence) await(ctx context.Context) error {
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

// enterSession counts one unit of work of an agent session chain onto the fence and
// onto that chain's own count. A fact that names no session chain — a
// configuration record, a checkpoint filed for no session — counts on the whole
// fence alone, so a session drain never waits for it and the framework's own cut
// always covers it.
func (f *commitFence) enterSession(addr event.Address) {
	f.mu.Lock()
	if f.inFlight == 0 {
		f.idle = make(chan struct{})
	}
	f.inFlight++
	if addr.SessionID != "" {
		if f.sessions == nil {
			f.sessions = map[event.Address]*sessionFence{}
		}
		held := f.sessions[addr]
		if held == nil {
			held = &sessionFence{}
			f.sessions[addr] = held
		}
		if held.inFlight == 0 {
			held.idle = make(chan struct{})
		}
		held.inFlight++
	}
	f.mu.Unlock()
}

// leaveSession counts one unit of work of an agent session chain off the fence and
// off that chain's own count, answering the drains parked on either.
func (f *commitFence) leaveSession(addr event.Address) {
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

// awaitSession answers once the named agent session chain holds no unit of work:
// the quiet point a session cut reads its state at. The drain waits for the commits
// of that chain alone: a commit of another chain lands past the cut's watermark and
// is replayed by the boot, so it neither widens the wait nor widens the checkpoint —
// and a commit of another agent that shares the session id is another chain, so it
// never delays this cut.
func (f *commitFence) awaitSession(ctx context.Context, addr event.Address) error {
	if addr.SessionID == "" {
		return f.await(ctx)
	}
	for {
		f.mu.Lock()
		held := f.sessions[addr]
		var idle chan struct{}
		if held != nil {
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

// StateRegistry reports the state seam of this run: the registry a consumer
// mounts its recoverable state on.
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

// RegisterStateSlice mounts one consumer's recoverable state on the state seam
// and answers the disposer that unmounts it, which refuses by name while the
// slice still declares unfinished work.
func (r *Run) RegisterStateSlice(holder state.Stateful) (func() error, error) {
	if r == nil {
		return nil, errors.New("assembly: the run is nil")
	}
	return r.StateRegistry().Register(holder)
}

// checkpointWatermark reports the partition-sequence cut of this run: the last
// slot each partition has committed. The cut is the partition sequence the
// landing path numbers commits with, never the process-local identity counter,
// because that counter is neither monotonic across restarts nor comparable
// between partitions. The read takes the landing lock the slot map is guarded by,
// so a cut never reads the slots beside a commit claiming one.
func (r *Run) checkpointWatermark() event.CheckpointOffset {
	r.landing.Lock()
	defer r.landing.Unlock()
	return r.checkpointWatermarkLocked()
}

// checkpointWatermarkLocked is checkpointWatermark under the landing lock the
// caller holds.
func (r *Run) checkpointWatermarkLocked() event.CheckpointOffset {
	offset := make(event.CheckpointOffset, len(r.landedSeq))
	for partition, seq := range r.landedSeq {
		offset[partition] = seq
	}
	return offset
}

// Checkpoint takes one checkpoint of the whole run now and files the fact it
// states. The cut names the last fact each partition had committed when the cut
// began, and the state is read at the quiet point that follows it, with no lock of
// this run held: the coordinator drains the pipeline — no commit and no state
// application in flight — and asks every holder for its account there. A fact
// that lands while the cut waits for the drain is at worst caught up twice by the
// restore — its slice entry and its replay both apply — and never one the restore
// skips, because every replay path applies a fact by its identity.
//
//   - The run-level cut is this management face and the close of the run (see fileClosingCheckpoint), and no commit states it: the automatic checkpoint of a session chain is that chain's own cut (see requestSessionCheckpoint), so a chain that keeps committing widens no account of the run.
//
// The redline list (3 rules):
// MUST read the watermark before the state, so the cut never states a position past the state it carries.
// MUST read the holders' state with no lock of this run held, so a holder that commits under its own lock never waits on the cut asking it for that state.
// MUST refuse the whole checkpoint when one slice refuses to state itself, rather than restore that consumer beside an empty state.
// MUST NOT file a checkpoint the run cannot name an owner for: a fact naming no owner never reaches the storage tier.
func (r *Run) Checkpoint(ctx context.Context) (event.EventID, bool, error) {
	if r == nil {
		return "", false, nil
	}
	r.checkpointMu.Lock()
	defer r.checkpointMu.Unlock()
	return r.checkpointLocked(ctx)
}

// checkpointLocked is Checkpoint under the cut lock the caller holds. The lock
// serializes the cuts of one run with each other — one cut states one account — and
// it is taken by no commit, so it never stands between a fact and its landing.
//
//   - every cut states a key no earlier cut stated: the key names the owner partition beside the sequence that partition stands at, and the checkpoint's own landing takes a slot past the cut it states, so the next cut of one owner names a later slot and a cut whose owner moved names another partition's key instead of the filed one.
//   - the cut states a quiet point of the commit order between its drain and its state, so the account this cut does not state is the one that lands after it: a fact that landed before the marker is applied and in the slices this cut reads, and a fact that lands after it is outside the state and read back by the boot from its own chain.
//   - a cut whose quiet point cannot be committed files nothing: a boot reads the account past the marker, so a cut the storage holds no position for is a cut that would state an account no restore can bound.
func (r *Run) checkpointLocked(ctx context.Context) (event.EventID, bool, error) {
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
	if err := r.stateQuietPoint(ctx, tier, partition, offset[partition], key); err != nil {
		return "", false, fmt.Errorf("tagent: state the quiet point of the framework checkpoint %s: %w", key, err)
	}
	slices, err := r.states.SnapshotState(ctx)
	if err != nil {
		return "", false, err
	}
	checkpoint, err := event.CheckpointFor(offset, slices)
	if err != nil {
		return "", false, err
	}
	checkpoint.Key = string(key)
	evt := checkpointEventOf(checkpoint, owner)
	if _, err := r.commitFrameworkFactChecked(ctx, evt); err != nil {
		return "", false, fmt.Errorf("tagent: file the framework checkpoint %s: %w", key, err)
	}
	r.mu.Lock()
	r.checkpointFiled = key
	r.checkpointOffset = offset
	r.mu.Unlock()
	return key, true, nil
}

// orderedAppend is the append face a cut states its quiet point through: one record
// enters the engine's append order without the barrier a commit completes, because the
// position has to stand before the snapshot and every later commit's barrier flushes the
// frame ahead of its own.
//   - the record is a position in the order and not a fact: no read face answers it before a later barrier, and a stop may leave it absent or torn, which tailFactKeys reads as no position at all
//   - an engine that keeps no commit order states no position at all; one that states the order without this face writes the marker behind the barrier it always did, so a decorated engine keeps the bound it had instead of silently losing it
type orderedAppend interface {
	AppendOrdered(ctx context.Context, batch ledger.Batch) error
}

// stateQuietPoint states the quiet point of one cut: the key that separates the
// facts this cut's slices state from the facts a boot reads as the tail of the task
// account. The record is one key in the append order and states no fact of any chain,
// so a storage that keeps no commit order states no position here and this cut bounds
// no tail either.
//
// The landing fence is what makes the separation exact on that order. It is taken after
// the pipeline drained, so every fact the storage committed before the marker is applied
// — the registration and the fold of a fact are inside the same fence — and the marker
// enters the append order inside it, so a fact committed after it is one this cut's state
// cannot promise: the boot reads it again by identity, and a slice that folded it already
// states it twice rather than not at all. Order and durability are separate here: the cut
// pays one frame of the log rather than a barrier of its own, and the barrier the
// checkpoint's own commit completes flushes the marker ahead of it. A stop between the
// marker and that commit leaves the frame absent or torn, and both read as no position: a
// cut that files nothing after this write leaves the marker behind, and the boot tells
// that position apart instead of reading it as the end of an account (see tailFactKeys).
func (r *Run) stateQuietPoint(ctx context.Context, tier *ledger.Tier, partition int, seq int64, cut event.EventID) error {
	if _, ordered := tier.Store.(ledger.CommitOrder); !ordered {
		return nil
	}
	r.landing.Lock()
	defer r.landing.Unlock()
	batch := ledger.Batch{Owner: durable.Framework(), Puts: []ledger.Pair{{
		Key:   quietPointKey(partition, seq),
		Value: []byte(cut),
	}}}
	if appender, holds := tier.Store.(orderedAppend); holds {
		return appender.AppendOrdered(ctx, batch)
	}
	return tier.Store.Commit(ctx, batch)
}

// CheckpointSession takes one cut of the named session chain and files the fact
// it states. The cut names the last fact each partition had committed when the
// cut began — the same watermark the framework's own cut names, so a session
// checkpoint and a framework checkpoint are read back on one axis — while the state is
// the state of that chain alone: the cut drains the commits of the chain, asks
// every holder what it states about the session, and files a checkpoint whose slices
// are that session's.
//
//   - The checkpoint is filed under the session's own address under the content identity of the state it states, so the index answers which chain a checkpoint belongs to without reading its body and without the checkpoint entering that chain's projection.
//   - A commit of another chain that lands beside the cut is past its watermark and is replayed by the boot, so the cut pays nothing for it and never waits on it.
//
// The redline list (3 rules):
// MUST read the watermark before the state, so the cut never states a position past the state it carries.
// MUST drain only the named chain, so a cut of one session waits for no commit of another.
// MUST state nothing about a holder that keeps no state of a session, rather than copy another chain's account into this checkpoint.
func (r *Run) CheckpointSession(ctx context.Context, addr event.Address) (event.EventID, bool, error) {
	if r == nil || !addr.IsComplete() {
		return "", false, nil
	}
	r.checkpointMu.Lock()
	defer r.checkpointMu.Unlock()
	return r.checkpointSessionLocked(ctx, addr)
}

// checkpointSessionLocked is CheckpointSession under the cut lock the caller
// holds: one cut states one account, and the lock is taken by no commit.
//
//   - The cut is filed under the content identity of the state it states: the
//     session's own address beside the watermark and the slices. A sequence slot is
//     a position inside one chain's log, so it stands for no commit order across
//     chains, and two sessions of one agent that stand at one slot file two facts of
//     their own instead of overwriting one another.
//   - A chain that states no slice files no checkpoint: a checkpoint of no slice would name a cut no holder answers, so no checkpoint is owed.
func (r *Run) checkpointSessionLocked(ctx context.Context, addr event.Address) (event.EventID, bool, error) {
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
	if err != nil {
		return "", false, err
	}
	if len(slices) == 0 {
		return "", false, nil
	}
	checkpoint, err := event.CheckpointFor(offset, slices)
	if err != nil {
		return "", false, err
	}
	key, err := event.CheckpointSessionKey(addr, offset, slices)
	if err != nil {
		return "", false, err
	}
	checkpoint.Key = string(key)
	evt := checkpointEventOf(checkpoint, addr)
	if _, err := r.commitFactChecked(ctx, evt); err != nil {
		return "", false, fmt.Errorf("tagent: file the session checkpoint %s of session %s: %w", key, addr.SessionID, err)
	}
	return key, true, nil
}

// checkpointEventOf renders one checkpoint as the fact it commits as: the key the
// cut is filed under, the payload as the message body and the two cut entries in
// the metadata. The checkpoint is filed under the owner the cut names, so the index
// answers which chain a checkpoint belongs to without reading its body. A session
// checkpoint names a chain in its owner and still enters no projection: the mapping
// refuses a checkpoint by its frozen type, so the checkpoint never reaches a model
// request.
func checkpointEventOf(checkpoint event.Checkpoint, owner event.Address) event.Event {
	payload, err := event.CheckpointPayloadOf(checkpoint)
	if err != nil {
		payload = nil
	}
	evt := event.Event{
		Key:       event.EventID(checkpoint.Key),
		Type:      event.TypeCheckpoint,
		Timestamp: time.Now().UTC(),
		Owner:     event.Address{AgentID: owner.AgentID, SessionID: owner.SessionID},
		Meta:      checkpoint.MetaEntries(),
	}
	evt.Meta[event.MetaKeyEventSummary] = "framework checkpoint"
	evt.Message.Content = string(payload)
	return evt
}

// checkpointOwnerLocked reports the address a framework checkpoint is filed
// under: the smallest agent the run holds a chain for. The owner moves as a
// smaller agent's chain attaches, so the cut names the owner's partition beside
// its sequence slot — a cut whose owner moved names another partition's key
// instead of repeating the filed one. A restart reads the newest cut of the
// frozen type back from the index in the order they were committed. The read is
// taken under the run lock.
func (r *Run) checkpointOwnerLocked() event.Address {
	agents := make([]event.AgentID, 0, len(r.replays))
	seen := make(map[event.AgentID]bool, len(r.replays))
	for addr := range r.replays {
		if addr.AgentID == "" || seen[addr.AgentID] {
			continue
		}
		seen[addr.AgentID] = true
		agents = append(agents, addr.AgentID)
	}
	if len(agents) == 0 {
		return event.Address{}
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i] < agents[j] })
	return event.Address{AgentID: agents[0]}
}

// fileCheckpoints files the session cuts the chains of this run asked for, from a
// goroutine that holds no lock of this run and no lock of a state holder.
//
//   - The cut asks every holder for its state, and a commit of that holder may stand under the holder's own lock (the delivery flush commits its settlement under the task registry lock). A commit that took the cut itself would therefore wait on the holder whose commit is waiting on the cut, and no timeout breaks that cycle: one side of it is a held lock. The commit signals this wait instead.
//   - A run-level cut is taken by the close (see fileClosingCheckpoint) beside a caller of the management API, and at no other moment: the framework's account is the state of every chain, so no chain states it on its own behalf.
//
// A cut that cannot be taken is reported at ERROR: a session cut is the account a
// restart of that chain reads first, and a checkpoint this filer never filed leaves
// the chain's rebuild to the history behind it. A due already queued when the stop
// arrives files nothing, because the stop is read before the wake: no session cut
// follows the stop.
func (r *Run) fileCheckpoints(ctx context.Context) {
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
			if _, _, err := r.CheckpointSession(ctx, addr); err != nil {
				assemblyError("tagent: the session checkpoint of %v was not filed: %v", addr, err)
			}
		}
	}
}

// requestSessionCheckpoint wakes the filer for a checkpoint of one session chain:
// the caller reached a moment the chain's state is worth stating — a compression
// product landed, the session closed. The request is a signal and never a cut of
// its own, because the caller stands inside the unit of work the cut would wait
// out — the commit that filed the material, held on the quiet-point fence until
// the state that material leaves its holder in is applied — and a cut taken there
// would drain the fence that asks for it. The filer takes the cut on its own
// goroutine, where no commit of any holder is held.
//
// A chain already due is the one due: the checkpoint states the whole state of the
// chain at the cut it takes, so a later request adds no state an earlier one
// would have missed.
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

// takeSessionDue reports the chains a cut is owed for at this wake and clears
// them, in address order so a wake that owes several cuts files them in the same
// order it heard of them.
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

// startCheckpointFiler starts the goroutine that files the session cuts the chains
// of this run ask for. The context keeps the values of the boot and none of its
// cancellation, so a cut is never refused by a caller that already returned. A run
// beside no wake channel files no cut, and states that at once, so a close of it
// joins nothing.
func (r *Run) startCheckpointFiler(ctx context.Context) {
	if r == nil || r.checkpointDue == nil || r.checkpointStop == nil {
		r.finishCheckpointFiler()
		return
	}
	go func() {
		defer r.finishCheckpointFiler()
		r.fileCheckpoints(context.WithoutCancel(ctx))
	}()
}

// finishCheckpointFiler states that the filer returned, so a close that joined it
// waits for a cut that exists and never for one that never started.
func (r *Run) finishCheckpointFiler() {
	if r == nil || r.checkpointDone == nil {
		return
	}
	r.checkpointDoneOnce.Do(func() { close(r.checkpointDone) })
}

// stopCheckpointFiler ends the filer at its next wake and joins it, so no cut is
// taken under the drain a close judges the run by and none is still on its way to
// the store when the close returns: a cut in flight completes before the closing
// checkpoint is taken, so that checkpoint is the last fact the process files. A
// repeated close stops nothing twice and joins nothing twice.
func (r *Run) stopCheckpointFiler() {
	if r == nil || r.checkpointStop == nil {
		return
	}
	r.checkpointStopOnce.Do(func() { close(r.checkpointStop) })
	if r.checkpointDone != nil {
		<-r.checkpointDone
	}
}

// fileClosingCheckpoint files the checkpoint a close owes the restart that reads
// this chain: the state the run reached at the fixed point of its close, so a
// process that stops well after the last session cut of its chains still leaves a
// checkpoint stating what it settled. The filer is stopped before the close takes
// it, so the cut is the last one the process files and no wake races the drain the
// close judges.
//
// The cut waits for the quiet point, so it is taken under the budget the close
// was given: a run that never reached that point inside the budget answers the
// checkpoint of the position it stands at, and the drain report names the work that
// kept it there. A cut that fails for any other reason is answered to the close's
// caller, because the bound on the next boot is that checkpoint and a failure to
// state it is not a fact the run may keep to itself.
func (r *Run) fileClosingCheckpoint(ctx context.Context, budget time.Time) error {
	if r == nil {
		return nil
	}
	cutCtx := context.WithoutCancel(ctx)
	if !budget.IsZero() {
		var cancel context.CancelFunc
		cutCtx, cancel = context.WithDeadline(cutCtx, budget)
		defer cancel()
	}
	if _, _, err := r.Checkpoint(cutCtx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			assemblyWarn("tagent: the close reached its budget before the final checkpoint was filed: %v", err)
			return nil
		}
		return fmt.Errorf("tagent: file the checkpoint the close owes: %w", err)
	}
	return nil
}

// CheckpointFiled reports the identity of the newest checkpoint this run filed
// and the cut it states, so a caller reads the coverage of the checkpoint it holds.
func (r *Run) CheckpointFiled() (event.EventID, event.CheckpointOffset) {
	if r == nil {
		return "", nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkpointFiled, r.checkpointOffset
}

// attachRestoreStore attaches the store a boot restores from to the run before a
// slice reaches its holder: the holder answers the facts its own state still reads
// through the run's committed-fact view, and that view reads the store this boot
// opened instead of refusing a round the chain holds because the boot has not
// attached it yet.
//
// The store is the one the boot opened and the run keeps it for its life, so a
// second attach of the same store states nothing new; a run holding a store
// already keeps the one it holds.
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

// restoreCheckpoint reads one framework checkpoint fact back and hands every slice
// to the holder that states it, then reports the cut the restored state corresponds
// to. A fact that states no readable checkpoint refuses the restore by name: the
// boot never starts beside state it read as empty.
//
//   - The reference names the framework's cut, which is the only cut stating the account of the whole run: a session cut states one chain, so it is read back by restoreSessionCheckpoint instead.
//   - The read names the partition the reference carries, so it addresses that one index entry instead of probing the partitions the seat states: a checkpoint whose partition the seat under-states is still read back.
//   - Compression entries without an agent are normalized here against this cut's persistent evidence before any slice reaches the state seam; the state package parses no private wire of this package.
//   - The store is attached to the run before a slice reaches its holder (see attachRestoreStore), so a holder that answers the facts its own state still reads asks the store this boot restores from instead of a view the run has not taken yet.
//   - Every owner that declared a restore prerequisite is seated before a slice is handed out, so a holder that reads the account another consumer states restores from a seated one; the slices the seat reads are the owner's, and this call names no slice of any consumer.
//   - seatFromCut is false beside a session cut newer than this one, which states one chain beside no account of the run: the tasks slice of this cut then states an account the run has moved past, and the seat reads the whole log instead. Every slice this cut states is restored either way.
func (r *Run) restoreCheckpoint(ctx context.Context, tier *ledger.Tier, ref anchorRef, seatFromCut bool) (event.CheckpointOffset, error) {
	r.attachRestoreStore(tier)
	stored, held, err := tier.Segments.GetEventInPartition(ctx, ref.key, ref.partition)
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, ref.key)
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return nil, err
	}
	evt := body.Event()
	evt.Key = ref.key
	checkpoint, stated := event.CheckpointOf(evt)
	if !stated {
		return nil, fmt.Errorf("%w: %s", ErrCheckpointUnreadable, ref.key)
	}
	slices, err := inheritCompressSliceAgents(checkpoint.Slices, evt.Owner)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, ref.key)
	}
	seat := checkpoint.Slices
	if !seatFromCut {
		seat = nil
	}
	if err := r.seatRestoreState(ctx, seat); err != nil {
		return nil, err
	}
	if err := r.states.RestoreState(ctx, slices); err != nil {
		return nil, err
	}
	present := make(map[string]bool, len(checkpoint.Slices))
	for _, slice := range checkpoint.Slices {
		present[slice.Name] = true
	}
	r.mu.Lock()
	r.checkpointFiled = event.EventID(checkpoint.Key)
	r.checkpointOffset = checkpoint.Offset
	r.checkpointSlices = present
	r.mu.Unlock()
	r.noteRestoredSlices(checkpoint.Slices)
	return checkpoint.Offset, nil
}

// noteRestoredSlices adds the state slices one restored cut states to the set this
// boot accumulates across the cuts it restores: the framework's cut beside the
// newest cut of every session chain. A holder whose slice the accumulated set names
// started from the state its cut stated, and a holder it does not name started from
// the empty state the seam hands a holder no slice names — which only the holders
// that read their own fallback answer (see judgeContributedSliceCoverage).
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

// judgeContributedSliceCoverage decides whether this boot replays every chain from
// its beginning instead of past the cuts it restored.
//
// A cut states the state of the slices it carries and of no other: a mounted holder
// the cut states no slice of keeps the empty state the seam gave it, and the anchored
// replay that follows folds only the material committed past the cut, so the account
// the chain holds below the cut is absent from that holder (audit #6: eight of
// twenty-four facts folded, the rest silently missing). The framework's own faces
// answer that by reading the facts their cut leaves unstated for them; a holder the
// caller contributed declares no such read, so the whole chain is what answers it.
//
//   - The whole-chain replay is safe for the holders the cut did state: every reducer is idempotent by the identity the fact carries, which the derivation contract freezes in §一 and §五, so folding a fact a slice already stated leaves the state it derives once.
//   - The cost is one O(history) read on the boot that first carries a contribution whose slice an older cut cannot state, never on a steady boot: the framework's own faces stay out of the judgment, so a cut that states their slices keeps the bounded replay.
//   - A boot that restored no cut, and a cut that states no slice at all, bound no read: the anchored replay reads every chain whole there, so the contribution is covered without this set.
//   - The judgment names no consumer: it reads the mounted slice names the seam already holds, and the fallback set is the framework's own faces rather than a list a contributed holder joins.
//
// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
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
		if restoredFallbackSlices[name] || stated[name] {
			continue
		}
		r.mu.Lock()
		r.fullReplayOnBoot = true
		r.mu.Unlock()
		assemblyInfo("tagent: the restored cut states no slice of %q, so this boot replays every chain from its beginning", name)
		return
	}
}

// restoreSeat is the declaration face of an owner whose state the holders read
// while they restore: the boot seats that state before it hands any holder a
// slice, because a holder restored ahead of the seat reads an account the boot
// has not read yet and silently drops the work it still owes.
//
// The declaration carries the ownership of the prerequisite: the owner that
// states the account names the slices it seats itself, so the coordinator never
// reads what a slice of another consumer states and a consumer added beside it
// changes no restore step of this file; the wiring that mounts the holder is the
// one that declares it.
type restoreSeat interface {
	// SeatRestore seats the state this owner holds from the slices of one cut. A
	// cut stating no slice passes none, and the seat then reads the account it
	// serves whole.
	SeatRestore(ctx context.Context, slices []event.CheckpointSlice) error
}

// seatRestoreState seats every owner that declared a restore prerequisite, in the
// order the wiring declared them, before any holder is handed a slice.
func (r *Run) seatRestoreState(ctx context.Context, slices []event.CheckpointSlice) error {
	for _, seat := range r.restoreSeats {
		if err := seat.SeatRestore(ctx, slices); err != nil {
			return err
		}
	}
	return nil
}

// coverageRestore is the declaration face of a consumer whose account one restored
// cut covers only as far as the cut states that consumer's slice: the owner that
// states the account reads the facts the cut leaves unstated, so no other
// consumer's coverage stands for its own.
//
// The declaration carries the ownership of the read: the owner names the slice it
// states itself, so the coordinator reads no payload and names no consumer, and
// the wiring that mounts the consumer is the one that declares it.
type coverageRestore interface {
	// RestoreCoverage folds, from the storage tier, the facts the restored cut
	// states no slice of this consumer for. A cut that states the consumer's slice
	// leaves the owner reading past the cut it states; a run that restored no cut
	// declares nothing here, because its rebuild reads every chain whole.
	RestoreCoverage(ctx context.Context, tier *ledger.Tier) error
}

// restoreCoverageState reads what every owner declared the restored cut does not
// state for it, in the order the wiring declared them. The cut states one account
// per consumer only where it carries that consumer's slice; a consumer the cut
// carries no slice of reads the history its account derives from instead of
// starting beside an empty one.
func (r *Run) restoreCoverageState(ctx context.Context, tier *ledger.Tier) error {
	for _, owner := range r.coverageRestores {
		if err := owner.RestoreCoverage(ctx, tier); err != nil {
			return err
		}
	}
	return nil
}

// durableAccount answers the durable task account this run commits through, and
// nil beside a run over the in-memory commit, which keeps no record across exit
// and therefore states no account to seat.
func (r *Run) durableAccount() *state.DurableCommit {
	if r == nil || r.commit == nil {
		return nil
	}
	durable, held := r.commit.inner.(*state.DurableCommit)
	if !held {
		return nil
	}
	return durable
}

// quietPointKeyPrefix names the key family one cut's quiet point stands under: the
// position in the commit order a boot bounds the tail of the task account at. The
// family is derived data of the storage and never a fact: it is one key per cut, it
// enters no chain, and the only reader of it is tailFactKeys.
const quietPointKeyPrefix = "tagent/checkpoint/v1/quiet:"

// quietPointKey is the key one cut's quiet point stands under: the partition the cut
// is filed in beside the sequence that partition stood at, so each cut of one owner
// names a key no earlier cut named and no cut rewrites the marker of another.
func quietPointKey(partition int, seq int64) string {
	return quietPointKeyPrefix + strconv.Itoa(partition) + ":" + strconv.FormatInt(seq, 10)
}

// quietPointCut answers the cut one quiet point names: the key the checkpoint of that
// cut is filed under, whose partition and sequence are the ones the marker's own key
// carries. A key this family does not spell answers false, so a position this run
// cannot read bounds no account.
func quietPointCut(marker string) (int, event.EventID, bool) {
	spelled, held := strings.CutPrefix(marker, quietPointKeyPrefix)
	if !held {
		return 0, "", false
	}
	partitionSpelling, sequenceSpelling, held := strings.Cut(spelled, ":")
	if !held {
		return 0, "", false
	}
	partition, err := strconv.Atoi(partitionSpelling)
	if err != nil {
		return 0, "", false
	}
	seq, err := strconv.ParseInt(sequenceSpelling, 10, 64)
	if err != nil {
		return 0, "", false
	}
	return partition, event.EventID(event.CheckpointKey(partition, seq)), true
}

// quietPointBoundsTheAccount answers whether the cut a quiet point names is in the
// storage. A cut that refused after taking its quiet point, and one whose checkpoint
// commit never landed, leave the marker behind beside no slices: no checkpoint covers
// the facts between the newest account the storage states and that marker, so a tail
// bounded at it drops every task that landed in between and the boot seats an account
// without the work it owes.
func quietPointBoundsTheAccount(ctx context.Context, tier *ledger.Tier, marker string) (bool, error) {
	partition, cut, named := quietPointCut(marker)
	if !named {
		return false, nil
	}
	_, held, err := tier.Segments.GetEventInPartition(ctx, cut, partition)
	if err != nil {
		return false, fmt.Errorf("tagent: read the cut %s a quiet point names: %w", cut, err)
	}
	return held, nil
}

// tailFactKeys answers the keys the storage tier committed past the quiet point of its
// newest framework cut, and nil beside a walk that found no such quiet point, a
// position that names no filed cut, or an engine that states no commit order: nil is
// the boot that reads the whole log, never a boot that reads an empty tail. The walk
// ranks entries by the order the engine states and stops at the newest quiet point the
// framework itself stated, so the keys between the two are the chains younger than the
// account and naming them costs their count instead of the history. A checkpoint one
// session chain filed states no quiet point, because the account is bounded by the
// framework cut alone and the tasks behind a session cut are still younger than it.
//
// The walk never falls back to where a checkpoint landed: a fact lands between a cut's
// quiet point and that checkpoint's own slot, and a boot bounded there reads neither
// the slices nor the tail of the work that landed in between.
func tailFactKeys(ctx context.Context, tier *ledger.Tier) (map[string]struct{}, error) {
	if tier == nil || tier.Store == nil {
		return nil, nil
	}
	order, holds := tier.Store.(ledger.CommitOrder)
	if !holds {
		assemblyInfo("tagent: the storage states no commit order, so the boot reads the whole task log")
		return nil, nil
	}
	tail := map[string]struct{}{}
	marker := ""
	err := order.EachCommittedNewestFirst(ctx, func(key string, value []byte) (bool, error) {
		if strings.HasPrefix(key, quietPointKeyPrefix) {
			marker = key
			return false, nil
		}
		tail[key] = struct{}{}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if marker == "" {
		assemblyInfo("tagent: the commit order states no quiet point of a cut, so the boot reads the whole task log")
		return nil, nil
	}
	bounded, err := quietPointBoundsTheAccount(ctx, tier, marker)
	if err != nil {
		return nil, err
	}
	if !bounded {
		assemblyInfo("tagent: the quiet point %s names no filed cut, so the boot reads the whole task log", marker)
		return nil, nil
	}
	return tail, nil
}

// sessionCheckpointRef is one chain's newest cut: the partition+session slot the
// index answered beside the checkpoint that states it.
type sessionCheckpointRef struct {
	slot anchorSlot
	ref  anchorRef
}

// newestCuts walks the index of the storage once, newest commit first, and
// answers the newest cut of every partition+session slot in partition/session
// order beside the newest framework cut.
//
//   - The walk reads every range the root holds: a session's cut is filed in that session's WAL and the run-level cut in the framework range, so one range bounds no walk of another and the walk stops at no entry.
//   - The walk names the hot index alone, because a switch retains the record of the cut it commits beside every record that landed after it: the newest cut of a slot stands in that slot's WAL, while the history behind the range carries the cuts a newer one replaced. The newest cut of every slot and the work past every cut are what this boot restores, so the history behind the ranges is read by no boot.
//   - A range states the commit order of its own WAL, and no range numbers another's commits, so the newest cut of a slot is the newest checkpoint the WAL of that chain states and the newest framework cut is the newest checkpoint the framework range states.
//   - The slot includes the partition because agents may share a session id: two agents of one session are two chains, and each answers the cut its own partition filed.
//   - A session cut the framework cut covers is dropped: the framework cut states the watermark the run had landed when it was taken, so a session cut whose entry lands at or below that watermark states a chain the framework's account already covers, while one above it is the newer state of its chain and is read. The watermark of the cut's payload is the authority the two levels are compared by, because the ranges state no order against one another (see pastCut).
//   - A tier holding no framework cut answers every session cut the storage holds: no session cut bounds the replay of another chain, and the walk then states no framework cut.
//   - The framework cut states no session, so a session cut newer than it never hands the run-level restore a session's cut.
//   - The order within a slot is the commit order of the WAL that slot files, never the highest partition: a run whose owner moved between processes filed its newest checkpoint in the partition of its newest process, and reading the highest partition instead would restore the state of a process that stopped earlier.
//   - The framework reference carries the partition its entry landed in, so the restore reads that body by naming it and never by probing the partitions the seat states: a seat that under-states a partition answers absence beside a body the log holds.
//   - One walk states every cut a boot reads, so the index is walked once per boot however many cuts it restores; the framework cut's body is read once here to compare the two levels, and the restore reads that same body from the store's read cache.
func newestCuts(ctx context.Context, tier *ledger.Tier) ([]sessionCheckpointRef, anchorRef, bool, error) {
	if tier == nil {
		return nil, anchorRef{typ: event.TypeCheckpoint}, false, nil
	}
	held := map[anchorSlot]anchorRef{}
	framework := anchorRef{typ: event.TypeCheckpoint}
	stated := false
	err := tier.Segments.EachHotIndexNewestFirstUntil(ctx, func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error) {
		if typ != event.TypeCheckpoint {
			return true, nil
		}
		if session == "" {
			if !stated {
				framework = anchorRef{key: key, partition: partition, seq: seq, typ: typ}
				stated = true
			}
			return true, nil
		}
		slot := anchorSlot{partition: partition, session: session}
		if _, seen := held[slot]; seen {
			return true, nil
		}
		held[slot] = anchorRef{key: key, partition: partition, seq: seq, typ: typ, session: session}
		return true, nil
	})
	if err != nil {
		return nil, anchorRef{}, false, err
	}
	if stated && len(held) > 0 {
		offset, err := frameworkCutOffset(ctx, tier, framework)
		if err != nil {
			return nil, anchorRef{}, false, err
		}
		for slot, ref := range held {
			if !pastCut(offset, ref) {
				delete(held, slot)
			}
		}
	}
	if len(held) == 0 {
		return nil, framework, stated, nil
	}
	ordered := make([]sessionCheckpointRef, 0, len(held))
	for slot, ref := range held {
		ordered = append(ordered, sessionCheckpointRef{slot: slot, ref: ref})
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].slot.partition != ordered[j].slot.partition {
			return ordered[i].slot.partition < ordered[j].slot.partition
		}
		return ordered[i].slot.session < ordered[j].slot.session
	})
	return ordered, framework, stated, nil
}

// frameworkCutOffset answers the watermark one framework cut states: the last
// landing sequence each partition stood at when the cut was taken. The cut's own
// payload is the position the two restore levels are compared by, because the
// ranges of one root number their commits apart.
//
//   - A reference whose body the storage holds no entry for, and one whose body
//     states no readable checkpoint, are answered as the failures they are: a
//     position no reader can place bounds no session cut.
func frameworkCutOffset(ctx context.Context, tier *ledger.Tier, ref anchorRef) (event.CheckpointOffset, error) {
	stored, held, err := tier.Segments.GetEventInPartition(ctx, ref.key, ref.partition)
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, ref.key)
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return nil, err
	}
	checkpoint, stated := event.CheckpointOf(body.Event())
	if !stated {
		return nil, fmt.Errorf("%w: %s", ErrCheckpointUnreadable, ref.key)
	}
	return checkpoint.Offset, nil
}

// restoreSessionCheckpoints reads the newest checkpoint of every agent session
// chain the storage holds and hands each one's slices to their holders, so a boot
// starts each chain from the state that chain last stated rather than from the
// account the framework's own checkpoint happens to cover. Only the checkpoints the
// walk answers are read, so a boot pays the open state of every chain and never the
// history behind the cuts.
//
//   - The chains are deduped by partition+session and restored in that order, so two agents sharing one session id each restore their own cut and the order the same index answers is the order the same boot restores.
//   - A checkpoint that a later one of the same slot supersedes is not read: the slices of a chain are superseded whole, so the newest checkpoint of a slot states every slice its predecessors state.
//   - The refs are the ones the boot discovered before it restored the framework cut, so the index is walked once for the cuts this boot reads.
func (r *Run) restoreSessionCheckpoints(ctx context.Context, tier *ledger.Tier, chains []sessionCheckpointRef) error {
	if tier == nil {
		return nil
	}
	for _, chain := range chains {
		if err := r.restoreSessionCheckpoint(ctx, tier, chain.ref); err != nil {
			return err
		}
	}
	return nil
}

// restoreSessionCheckpoint reads one session checkpoint back and hands its slices to
// the holders that state them, naming the slices in the set this boot accumulates.
// The restore merges into the state the boot already holds: a checkpoint states
// the slices of its own chain, and the framework's checkpoint beside it states the
// whole account, so the two restores name one state per holder without one
// erasing the other.
//
//   - Compression entries without an agent are normalized here against this cut's persistent evidence before any slice reaches the state seam; the state package parses no private wire of this package.
//   - The store is attached to the run before a slice reaches its holder (see attachRestoreStore), so a holder that answers the facts its own state still reads asks the store this boot restores from instead of a view the run has not taken yet.
//   - The cut is a session cut, so no global offset and no stated slice set of the run moves: the cut bounds the replay of the chain that filed it and of no other (see pastReplayCut).
func (r *Run) restoreSessionCheckpoint(ctx context.Context, tier *ledger.Tier, ref anchorRef) error {
	r.attachRestoreStore(tier)
	stored, held, err := tier.Segments.GetEventInPartition(ctx, ref.key, ref.partition)
	if err != nil {
		return err
	}
	if !held {
		return fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, ref.key)
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return err
	}
	evt := body.Event()
	evt.Key = ref.key
	checkpoint, stated := event.CheckpointOf(evt)
	if !stated {
		return fmt.Errorf("%w: %s", ErrCheckpointUnreadable, ref.key)
	}
	slices, err := inheritCompressSliceAgents(checkpoint.Slices, evt.Owner)
	if err != nil {
		return fmt.Errorf("%w: %s", err, ref.key)
	}
	if err := r.states.RestoreState(ctx, slices); err != nil {
		return err
	}
	r.noteSessionCheckpointCut(ref, checkpoint.Offset)
	r.noteRestoredSlices(checkpoint.Slices)
	return nil
}

// restoredChain is the state one chain's projection slice stated: the survivors
// the chain presented at the cut, in display order. The boot hydrates them from
// the chain itself, so the private fields a mapped entry carries are recovered
// instead of invented from the payload.
type restoredChain struct {
	survivors []anchorEntry
}

// noteSessionCheckpointCut records the offset one restored session checkpoint
// states, so the replays of that chain bound the tail they read after a crash
// beside no framework cut. The offset is filed under the slot of the chain that
// stated it, so a replay resolves it by the chain an entry belongs to and never by
// the partition the entry was filed into.
func (r *Run) noteSessionCheckpointCut(ref anchorRef, offset event.CheckpointOffset) {
	if r == nil || len(offset) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessionCuts == nil {
		r.sessionCuts = map[anchorSlot]event.CheckpointOffset{}
	}
	r.sessionCuts[anchorSlot{partition: ref.partition, session: ref.session}] = copyCheckpointOffset(offset)
}

// pastReplayCut reports whether one index entry lands past the boundary its own
// scope states, so a replay hands back only the material the restored state does
// not already present.
//   - An entry of a session chain answers the cut of that chain when the boot restored one: a cut names the watermark the run had landed when it was taken, and only the chain that filed it is covered by it, so no cut truncates a chain beside it — neither another session of the same partition nor one of another agent.
//   - A chain beside no cut of its own answers the framework cut when that cut states the named slice, because that checkpoint states the account of the chains the run presented when it was taken; a chain created after it holds no fact at or behind it, so the cut covers no material it does not state.
//   - A scope that states no cut reads every entry whole, which is the safe side: a boundary is taken only over material a restored account states.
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

// copyCheckpointOffset copies one checkpoint offset so a reader cannot change the
// cut a restored account states.
func copyCheckpointOffset(offset event.CheckpointOffset) event.CheckpointOffset {
	if len(offset) == 0 {
		return nil
	}
	out := make(event.CheckpointOffset, len(offset))
	for partition, seq := range offset {
		out[partition] = seq
	}
	return out
}

// checkpointCut reports the cut the newest checkpoint of this run states for one
// state slice, or nil beside a checkpoint that states no such slice and beside a
// run that restored none: a reader that holds nil reads the whole history it is
// given.
func (r *Run) checkpointCut(slice string) event.CheckpointOffset {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.checkpointOffset) == 0 || !r.checkpointSlices[slice] {
		return nil
	}
	cut := make(event.CheckpointOffset, len(r.checkpointOffset))
	for partition, seq := range r.checkpointOffset {
		cut[partition] = seq
	}
	return cut
}

// restoreNewestCheckpoint reads the newest framework checkpoint fact of the
// storage tier, hands every state slice back to the holder that states it and
// answers the cut the restored state corresponds to. The reference is the one the
// boot's index walk stated (see newestCuts), so the restore reads that body alone
// and walks the index no second time. A tier holding no framework cut answers no
// cut, and the boot then reads the chains in full: a session cut states one chain
// and never bounds the index walk of the run. A checkpoint the reader cannot state
// refuses the boot by name instead of starting beside an empty state.
//
// seatFromCut is false beside a session cut newer than the one this reads: that
// cut states an account the run has moved past, so the owners that declared a
// restore prerequisite read the whole log (see restoreCheckpointState).
func (r *Run) restoreNewestCheckpoint(ctx context.Context, tier *ledger.Tier, framework anchorRef, stated bool, seatFromCut bool) (event.CheckpointOffset, bool, error) {
	if !stated {
		return nil, false, nil
	}
	offset, err := r.restoreCheckpoint(ctx, tier, framework, seatFromCut)
	if err != nil {
		return nil, false, fmt.Errorf("tagent: restore the framework checkpoint %s: %w", framework.key, err)
	}
	return offset, true, nil
}

// eachFactPastItsChainsCut visits the committed facts each session chain still
// owes a read after the cut its own checkpoint states, in commit order, reading no
// body of the material a restored account presents. A chain this boot restored no
// cut for answers its whole chain, because no other chain's state states it; an
// entry of the framework's own scope answers the framework cut of a checkpoint
// that states the named slice.
//
//   - The walk names every hot index entry: a chain that restored no cut may stand anywhere in the live index, so the material owed is decided entry by entry instead of by a stop only the chains that filed a cut can answer. An entry past a chain's cut landed after the record that cut commits and that record is retained beside every one after it, so no fact this walk owes stands in a history log.
//   - The bodies read are the ones each boundary leaves: a chain past its cut and a chain beside no cut, never the history a restored account already presents.
func (r *Run) eachFactPastItsChainsCut(ctx context.Context, tier *ledger.Tier, slice string, visit func(ledger.StoredEvent) error) error {
	framework := r.checkpointCut(slice)
	var refs []anchorRef
	if err := tier.Segments.EachHotIndexNewestFirstUntil(ctx, func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error) {
		ref := anchorRef{key: key, partition: partition, seq: seq, typ: typ, session: session}
		if typ == event.TypeCheckpoint || !r.pastReplayCut(ref, framework) {
			return true, nil
		}
		refs = append(refs, ref)
		return true, nil
	}); err != nil {
		return err
	}
	return visitStoredInCommitOrder(ctx, tier, refs, visit)
}

// visitStoredInCommitOrder reads the bodies of the references an index walk named
// and hands them to the visitor in commit order, oldest first, which is the order
// the reducers fold a chain in.
func visitStoredInCommitOrder(ctx context.Context, tier *ledger.Tier, refs []anchorRef, visit func(ledger.StoredEvent) error) error {
	for i := len(refs) - 1; i >= 0; i-- {
		stored, held, err := tier.Segments.GetEventInPartition(ctx, refs[i].key, refs[i].partition)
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

// pastCut reports whether one index reference lands after the cut it is judged
// against: a partition the cut does not name is wholly past it, because the cut
// covers only the partitions that had committed something when it was taken, and
// a fact of a partition the cut never named landed after it by definition.
func pastCut(offset event.CheckpointOffset, ref anchorRef) bool {
	covered, named := offset[ref.partition]
	if !named {
		return true
	}
	return ref.seq > covered
}

// projectionStateSlice is the state slice of the session projections the run
// presents: the survivors of every session chain, keyed by the address the chain
// answers at.
type projectionStateSlice struct {
	run *Run
}

// projectionSliceWire is the payload of the projection slice: one entry per
// session chain, in address order.
type projectionSliceWire struct {
	Sessions []projectionSliceSession `json:"sessions"`
}

// projectionSliceSession is one session chain's survivors: the address, the
// session context capacity stored in the existing max_tokens wire field, and the
// entries the projection presents.
type projectionSliceSession struct {
	Agent     string        `json:"agent"`
	Session   string        `json:"session"`
	MaxTokens int           `json:"max_tokens"`
	Entries   []anchorEntry `json:"entries"`
}

// requiredFacts states the committed facts restoring this payload reads back: one
// identity per survivor whose text the chain holds, in display order. A fold
// product carries the text it minted in the payload, so it is no read of the
// chain — the restore falls back to the carried text when the chain states no
// entry for the product fact.
func (w projectionSliceWire) requiredFacts() []event.EventID {
	var facts []event.EventID
	for _, session := range w.Sessions {
		for _, entry := range session.Entries {
			if entry.Key == "" || entry.Content != "" {
				continue
			}
			facts = append(facts, entry.Key)
		}
	}
	return facts
}

// StateName reports the name the projection slice is keyed by.
func (s projectionStateSlice) StateName() string { return checkpointSliceProjection }

// SnapshotState states the survivors of every session projection the run presents.
func (s projectionStateSlice) SnapshotState(ctx context.Context) ([]byte, error) {
	return s.run.projectionSlice()
}

// SnapshotSessionState states the survivors of one agent session chain beside the
// facts its restore reads from the chain. A chain the run presents no projection
// of answers nil, so the checkpoint of a chain that landed no material carries no
// projection slice.
func (s projectionStateSlice) SnapshotSessionState(_ context.Context, addr event.Address) (state.SessionMaterial, error) {
	payload, err := s.run.projectionSliceOf(addr)
	if err != nil || payload == nil {
		return state.SessionMaterial{}, err
	}
	var wire projectionSliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return state.SessionMaterial{}, err
	}
	return state.SessionMaterial{Payload: payload, RequiredFacts: wire.requiredFacts()}, nil
}

// RestoreState puts the survivors of every session chain back, so the boot replays
// only the material committed past the cut instead of folding the chain again.
func (s projectionStateSlice) RestoreState(ctx context.Context, payload []byte) error {
	return s.run.restoreProjectionSlice(payload)
}

// Reduce folds one committed fact into the survivors of its session chain. The
// fold is the one derivation of the mapped sequence: the live commit drives it,
// and the replay of a chain past its cut folds the same entries through the same
// step, so a restart presents the sequence the process before it presented
// instead of a second reading of the same facts.
func (s projectionStateSlice) Reduce(ctx context.Context, evt event.Event) error {
	entry, mapped := mappedEntryOf(evt)
	if !mapped {
		return nil
	}
	s.run.foldMapped(ctx, evt, entry)
	return nil
}

// ReduceRepeat answers one fact the chain already carries: the sequence states each
// identity where the commit filed it, and a repeat files no position of its own, so
// the fold answers without appending. The judgment belongs to the commit that
// classified the fact, never to the sequence's own order, because the sequence drops
// the identity of the material a rewrite moves out of it (a fold, an age band, a
// product): a repeat read as new material would state what the chain folded away a
// second time, while a commit filing beside another of the same chain is a filing
// however far the chain stands past it.
func (s projectionStateSlice) ReduceRepeat(context.Context, event.Event) error {
	return nil
}

// projectionSlice states the survivors of every session chain the run presents.
func (r *Run) projectionSlice() ([]byte, error) {
	return r.projectionSliceWhere(nil)
}

// projectionSliceOf states the survivors of one agent session chain, or nothing
// beside a chain the run holds no projection of. The chain is named by its full
// address, so the cut of one agent states no survivor of another agent that shares
// the session id.
func (r *Run) projectionSliceOf(addr event.Address) ([]byte, error) {
	if addr.SessionID == "" {
		return nil, nil
	}
	payload, err := r.projectionSliceWhere(func(held event.Address) bool { return held == addr })
	if err != nil {
		return nil, err
	}
	var wire projectionSliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return nil, err
	}
	if len(wire.Sessions) == 0 {
		return nil, nil
	}
	return payload, nil
}

// projectionSliceWhere states the survivors of the session chains the keep admits,
// in address order, or of every chain beside no keep.
func (r *Run) projectionSliceWhere(keep func(event.Address) bool) ([]byte, error) {
	r.mu.Lock()
	addresses := make([]event.Address, 0, len(r.replays))
	entries := make(map[event.Address]replayEntry, len(r.replays))
	for addr, held := range r.replays {
		if held.projection == nil {
			continue
		}
		if keep != nil && !keep(addr) {
			continue
		}
		addresses = append(addresses, addr)
		entries[addr] = held
	}
	r.mu.Unlock()
	sort.Slice(addresses, func(i, j int) bool {
		if addresses[i].AgentID != addresses[j].AgentID {
			return addresses[i].AgentID < addresses[j].AgentID
		}
		return addresses[i].SessionID < addresses[j].SessionID
	})
	wire := projectionSliceWire{Sessions: make([]projectionSliceSession, 0, len(addresses))}
	for _, addr := range addresses {
		held := entries[addr]
		wire.Sessions = append(wire.Sessions, projectionSliceSession{
			Agent:     string(addr.AgentID),
			Session:   string(addr.SessionID),
			MaxTokens: held.window.ContextWindow,
			Entries:   anchorEntriesOf(held.projection.Entries()),
		})
	}
	return json.Marshal(wire)
}

// restoreProjectionSlice puts the survivors of every session chain back as the
// seeds the boot rebuilds from: each chain carries the projection the checkpoint
// stated under the window it declared, so the material committed past the cut
// appends to the state the checkpoint states instead of folding the history again.
//
//   - The checkpoints a boot reads state one state per chain: the framework's checkpoint states every chain and a session checkpoint states one, so each restore adds the chains it states and leaves the rest standing.
func (r *Run) restoreProjectionSlice(payload []byte) error {
	var wire projectionSliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return err
	}
	seeds := make(map[event.Address]*restoredChain, len(wire.Sessions))
	for _, session := range wire.Sessions {
		addr := event.Address{AgentID: event.AgentID(session.Agent), SessionID: event.SessionID(session.Session)}
		if !addr.IsComplete() {
			return fmt.Errorf("assembly: the projection slice names the incomplete address %v", addr)
		}
		seeds[addr] = &restoredChain{survivors: session.Entries}
	}
	r.mu.Lock()
	if r.restoredProjection == nil {
		r.restoredProjection = map[event.Address]*restoredChain{}
	}
	for addr, seed := range seeds {
		r.restoredProjection[addr] = seed
	}
	r.mu.Unlock()
	return nil
}

// takeRestoredProjection hands the seeds a checkpoint stated to the boot that
// rebuilds the chains, and empties the slot so a second boot of the same run
// never starts from the state of the one before it.
func (r *Run) takeRestoredProjection() map[event.Address]*restoredChain {
	r.mu.Lock()
	defer r.mu.Unlock()
	seeds := r.restoredProjection
	r.restoredProjection = nil
	return seeds
}

// restoredSeedOf reports the seed a checkpoint stated for one chain slot: the
// partition a chain was filed into is the partition its agent names, so a
// restored chain is looked up by the slot the index walk reports.
func restoredSeedOf(seeds map[event.Address]*restoredChain, slot anchorSlot) (*restoredChain, event.Address, bool) {
	for addr, seed := range seeds {
		if addr.SessionID != slot.session {
			continue
		}
		if memory.PartitionIDFromName(string(addr.AgentID)) != slot.partition {
			continue
		}
		return seed, addr, true
	}
	return nil, event.Address{}, false
}

// anchorEntriesOf states the projection entries one fold or one checkpoint
// carries: the fields that name the entry as the chain states it, beside the text
// a fold product minted. The text of a mapped entry stays on the chain, so the
// checkpoint of a projection is the size of its entries and never the size of the
// bodies behind them.
func anchorEntriesOf(entries []replay.ProjectionEntry) []anchorEntry {
	out := make([]anchorEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, anchorEntry{
			Key:     entry.Key,
			Type:    entry.Type,
			Summary: entry.Summary,
			Content: carriedTextOf(entry),
			Time:    entry.Time.UnixMilli(),
		})
	}
	return out
}
