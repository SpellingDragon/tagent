package task

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

// ErrTaskNotFound reports a task identity the registry holds no record of.
var ErrTaskNotFound = errors.New("task: no task with that identity")

// ErrConcurrencyLimit reports an admission refused because the registry already holds
// its limit of non-terminal tasks. Every task already admitted is left untouched.
var ErrConcurrencyLimit = errors.New("task: the concurrency limit is reached")

// ErrTerminalState reports an attempt to move a task whose terminal fact is already
// stored. A terminal task keeps that one fact and no later signal revives it.
var ErrTerminalState = errors.New("task: the task already holds its terminal fact")

// ErrStatusUnknown reports an attempt to record the unknown status on a task. Unknown
// means not determinable, so it is surfaced and never stored as a status.
var ErrStatusUnknown = errors.New("task: the unknown status is never recorded")

// ErrIllegalTransition reports a status change outside the task state machine.
var ErrIllegalTransition = errors.New("task: the status change is outside the state machine")

// ErrInputMissing reports a resume declaration carrying no event identity, so no repeat
// of that declaration could ever be recognized as the same one.
var ErrInputMissing = errors.New("task: the resume declaration carries no event identity")

// ErrRoundInFlight reports a resume refused because a round of the task is in flight.
var ErrRoundInFlight = errors.New("task: a round of this task is in flight")

// ErrResumeCancelled reports a resume refused for a cancelled task. A cancelled task is
// relaunched or re-spawned under a new identity.
var ErrResumeCancelled = errors.New("task: a cancelled task is resumed by relaunch or re-spawn")

// ErrCommitUncertain reports a status change whose storage outcome is unknown. The
// change is reconciled before any repeat of it.
var ErrCommitUncertain = errors.New("task: the commit outcome of this change is unknown")

// RegistryOption configures one in-memory task registry beyond its commit port
// and admission face.
type RegistryOption func(*MemoryRegistry)

// WithConcurrencyLimit caps how many tasks the registry holds non-terminal at once. An
// admission past that limit is refused by name, and the tasks already admitted are kept.
func WithConcurrencyLimit(limit int) RegistryOption {
	return func(r *MemoryRegistry) { r.limit = limit }
}

// DefaultTerminalTTL is how long a registry keeps the record of a task after the terminal
// outcome it holds, once its run applies the terminal TTL: the task_terminal_ttl of the
// declaration vocabulary, read as the bound of the in-memory account rather than of the fact
// chain. The record is a live read of a task, never the fact of it — every fact stays on the
// chain — so a record pruned here costs a re-entry its target, not the history of the task.
const DefaultTerminalTTL = 2 * time.Hour

// WithTerminalTTL bounds how long the record of a terminal task is kept. A record whose
// task reached a terminal outcome at least that long before a sweep reads is dropped, and a
// call naming it answers ErrTaskNotFound — the refusal the send face renders as a task this
// host holds no record of. A zero TTL keeps every record the registry ever admitted, so a
// registry built beside none behaves exactly as it did before the bound existed.
func WithTerminalTTL(ttl time.Duration) RegistryOption {
	return func(r *MemoryRegistry) { r.terminalTTL = ttl }
}

// obligationEntry is one obligation the account still holds for a task: the
// obligation itself and the routing its notification froze.
type obligationEntry struct {
	obligation Obligation
	envelope   Envelope
}

// specDeclarer is the optional admission-material face a commit implementation
// may offer beside the commit port. A registry that registers a fresh task stores
// the task's admission material through this face beside the task's first
// commit, so the fact chain DurableCommit writes is self-contained: a
// restore rebuilds the task from material the chain already carries and no
// external declaration is needed. An implementation that does not offer the face
// keeps its own persistence shape and the registry declares nothing beside it.
type specDeclarer interface {
	Declare(ctx context.Context, taskID event.TaskID, spec Spec) error
}

// memoryTask is one task record: the declaration it was admitted under, the status and
// revision it holds, the mutations recorded against it, and the obligations a manager
// still holds for it.
type memoryTask struct {
	spec        Spec
	status      Status
	revision    int64
	round       int64
	mutations   map[MutationID]CommitRecord
	obligations []obligationEntry
	// blocked keeps the reason beside each notification whose delivery could not
	// proceed. It keeps its write authority for the same reason obligationEntry
	// keeps answered: a refusal's own words have no fact, so the chain
	// cannot compute them back, and the record changes what a reader may conclude
	// about the task — an obligation reported as blocked is not reported as still
	// on its way. Writing the reason into the account is a new persistent surface
	// and stays outside this change.
	blocked []BlockedObligation
	// exitReason is the reason an obligation ended without settlement, reported
	// beside the obligations. It is a report field, not a gate: nothing reads it
	// to decide what the task may do next, and the chain carries the cancelled
	// fact without the executor's words, so a restart reports an empty reason
	// rather than an inferred one.
	exitReason string
	// cancelRequested remembers that a caller asked for this task's cancellation.
	// It keeps its write authority: it gates whether a confirmed stop may record
	// the cancelled fact (a stop with no request open is refused by name), and no
	// committed fact carries the request, so a restart reads it as unrequested
	// rather than inferring a request from a status.
	cancelRequested bool
	stops           []StopEvidence
	handoff         *HandoffTarget
	handoffRecord   HandoffRecord
	admittedAt      time.Time
	changedAt       time.Time
	runSince        time.Time
	// ttlAnchor is the instant the task's time to live is counted from once a
	// write-type re-entry moved it: the round the re-entry opened. It is a
	// movement stamp like changedAt — reading it classifies the task and moves
	// nothing — and a record whose anchor stands at its admission reads the same
	// deadline it always did.
	ttlAnchor time.Time
	// reported is the verdict the detector read over the round the task is in, so it
	// restarts where the round restarts: a suspected verdict read over the round before
	// is never reported against the new one, and the new round is suspected only when
	// its own threshold passes.
	reported LogicalStatus
}

// MemoryRegistry is the in-memory task registry: it admits a task declaration, moves a
// task through the state machine on the commit port, and answers lookups,
// cancellation requests and resume declarations. It satisfies Registry and holds no
// recovery of its own.
type MemoryRegistry struct {
	mu        sync.Mutex
	commit    Commit
	admission *MemoryAdmission
	seq       *NoticeSequencer
	limit     int
	tasks     map[event.TaskID]*memoryTask
	policy    Policy
	now       func() time.Time
	// restored is the chain revision every task the newest framework checkpoint
	// stated stands at, so the boot that restores the account folds only the
	// links that landed past it instead of every chain the storage holds. It is
	// empty beside a registry no checkpoint was restored into.
	restored map[event.TaskID]int64
	// chains is the source a task the checkpoint never stated is read from when a
	// reader names it; nil answers such an identity as unknown.
	chains ChainSource
	// terminalTTL is how long the record of a terminal task is kept: the sweep reads it on
	// every admission, and a zero bound keeps every record.
	terminalTTL time.Duration
	// activity is the pulse the registry reports each time it applied a
	// committed fact; nil reports nothing.
	activity func()
	// *movement is the private sequence of this account: every write of it
	// advances the sequence, so a judgment that spans several accounts reads the
	// accounts' sequences together instead of a mechanism wired beside them.
	*movement
	// inflightAdmissions counts Register calls executing Declare/Commit outside mu.
	inflightAdmissions int
	// pendingDedup coordinates concurrent Register calls sharing one DedupKey.
	pendingDedup map[DedupKey]chan struct{}
	// inflightTasks serializes unlocked Commit calls per task identity.
	inflightTasks map[event.TaskID]chan struct{}
}

// The registry satisfies the task registry port.
var _ Registry = (*MemoryRegistry)(nil)

// NewMemoryRegistry returns an in-memory task registry over one commit port and one
// admission face. Each status change is submitted to the commit port before the
// registry reports it, so a change the commit did not store is never made visible.
func NewMemoryRegistry(commit Commit, admission *MemoryAdmission, opts ...RegistryOption) *MemoryRegistry {
	r := &MemoryRegistry{
		commit:        commit,
		admission:     admission,
		seq:           NewNoticeSequencer(),
		tasks:         map[event.TaskID]*memoryTask{},
		policy:        DefaultPolicy,
		now:           time.Now,
		movement:      newMovement(),
		pendingDedup:  map[DedupKey]chan struct{}{},
		inflightTasks: map[event.TaskID]chan struct{}{},
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// lockTaskCommit serializes unlocked commit calls targeting taskID without blocking Apply.
func (r *MemoryRegistry) lockTaskCommit(ctx context.Context, taskID event.TaskID) (func(), error) {
	r.mu.Lock()
	for {
		if err := ctx.Err(); err != nil {
			r.mu.Unlock()
			return nil, err
		}
		if r.inflightTasks == nil {
			r.inflightTasks = map[event.TaskID]chan struct{}{}
		}
		if ch, busy := r.inflightTasks[taskID]; busy {
			r.mu.Unlock()
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			r.mu.Lock()
			continue
		}
		ch := make(chan struct{})
		r.inflightTasks[taskID] = ch
		r.mu.Unlock()
		return func() {
			r.mu.Lock()
			delete(r.inflightTasks, taskID)
			close(ch)
			r.mu.Unlock()
		}, nil
	}
}

// Register admits one task declaration and returns its admission receipt. A repeated
// admission of the same dedup key reports the task of the first admission as a dedup
// and adds no obligation; an admission past the concurrency limit is refused by name
// and leaves every admitted task untouched. A fresh admission keeps its pre-registered
// obligation open until the task settles. The admission material of a fresh task is
// stored beside its first commit through the commit port's admission-material face
// when the port offers one, so the stored chain of the task is self-contained and a
// restore needs no external declaration.
func (r *MemoryRegistry) Register(ctx context.Context, spec Spec) (AdmissionReceipt, error) {
	if err := ctx.Err(); err != nil {
		return AdmissionReceipt{CallID: spec.CallID, Accepted: false, Kind: AdmissionRejected}, err
	}
	var dedupWait chan struct{}
	r.mu.Lock()
	for {
		r.pruneTerminalLocked(r.now())
		if spec.DedupKey != "" {
			if existing, ok := r.admission.Lookup(spec.DedupKey); ok {
				r.mu.Unlock()
				return AdmissionReceipt{
					CallID:   spec.CallID,
					TaskID:   existing,
					Accepted: true,
					Kind:     AdmissionDedup,
				}, nil
			}
			if r.pendingDedup == nil {
				r.pendingDedup = map[DedupKey]chan struct{}{}
			}
			if wait, busy := r.pendingDedup[spec.DedupKey]; busy {
				r.mu.Unlock()
				select {
				case <-wait:
				case <-ctx.Done():
					return AdmissionReceipt{CallID: spec.CallID, Accepted: false, Kind: AdmissionRejected}, ctx.Err()
				}
				r.mu.Lock()
				continue
			}
		}
		if r.limit > 0 && r.activeCountLocked() >= r.limit {
			r.mu.Unlock()
			return AdmissionReceipt{CallID: spec.CallID, Accepted: false, Kind: AdmissionRejected}, ErrConcurrencyLimit
		}
		r.inflightAdmissions++
		if spec.DedupKey != "" {
			dedupWait = make(chan struct{})
			r.pendingDedup[spec.DedupKey] = dedupWait
		}
		break
	}
	admitted := r.now()
	taskID := mintTaskID()
	entry := &memoryTask{
		spec:       spec,
		status:     StatusAccepted,
		round:      1,
		mutations:  map[MutationID]CommitRecord{},
		admittedAt: admitted,
		changedAt:  admitted,
	}
	mutation := MutationID("admit:" + string(taskID))
	record := CommitRecord{
		MutationID:       mutation,
		TaskID:           taskID,
		ExpectedRevision: 0,
		Status:           StatusAccepted,
	}
	commit := r.commit
	r.mu.Unlock()

	releasePendingLocked := func() {
		r.inflightAdmissions--
		if dedupWait != nil {
			delete(r.pendingDedup, spec.DedupKey)
			close(dedupWait)
		}
	}

	if declarer, ok := commit.(specDeclarer); ok {
		if err := declarer.Declare(ctx, taskID, spec); err != nil {
			r.mu.Lock()
			releasePendingLocked()
			r.mu.Unlock()
			return AdmissionReceipt{CallID: spec.CallID, Accepted: false, Kind: AdmissionRejected}, err
		}
	}
	result, err := commit.Commit(ctx, record)

	r.mu.Lock()
	defer r.mu.Unlock()
	if result != CommitCommitted {
		releasePendingLocked()
		if err == nil {
			err = ErrCommitUncertain
		}
		return AdmissionReceipt{CallID: spec.CallID, Accepted: false, Kind: AdmissionRejected}, err
	}
	existing, held := r.tasks[taskID]
	if !held {
		r.applyFactLocked(entry, record, r.now())
		entry.obligations = append(entry.obligations, obligationEntry{
			obligation: Obligation{Kind: ObligationAwaitingTool, TaskID: taskID},
		})
		r.tasks[taskID] = entry
		r.noteActivity()
	} else {
		if existing.spec == (Spec{}) {
			existing.spec = spec
		}
		if existing.admittedAt.IsZero() {
			existing.admittedAt = admitted
		}
		if existing.changedAt.IsZero() {
			existing.changedAt = admitted
		}
		if _, seen := existing.mutations[record.MutationID]; !seen {
			r.applyFactLocked(existing, record, r.now())
			existing.obligations = append(existing.obligations, obligationEntry{
				obligation: Obligation{Kind: ObligationAwaitingTool, TaskID: taskID},
			})
			r.noteActivity()
		}
	}
	if spec.DedupKey != "" {
		if registered, ok := r.admission.Lookup(spec.DedupKey); !ok || registered != taskID {
			r.admission.AdmitKey(spec.DedupKey, spec.CallID, taskID)
		}
	}
	releasePendingLocked()
	return AdmissionReceipt{
		CallID:   spec.CallID,
		TaskID:   taskID,
		Accepted: true,
		Kind:     AdmissionFresh,
	}, nil
}

// Lookup returns the declaration and status of the task with the given identity.
// A task the newest checkpoint stated no entry for is read back from its chain
// here, so the boot that restores an account costs no read per finished task and
// a reader still answers the declaration that task was admitted under.
func (r *MemoryRegistry) Lookup(ctx context.Context, taskID event.TaskID) (Spec, Status, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, held, err := r.hydrateLocked(ctx, taskID)
	if err != nil {
		return Spec{}, StatusUnknown, err
	}
	if !held {
		return Spec{}, StatusUnknown, ErrTaskNotFound
	}
	return entry.spec, entry.status, nil
}

// Advance moves one task to the next status and submits the change beside its pending
// notifications to the commit port first. A repeated mutation returns the fact
// already stored and records no second one; a change the commit refuses leaves the
// task where it is; a task that holds its terminal fact moves no more.
//
// A task the newest checkpoint stated no entry for is read back from its chain
// first, so the account a restart kept answers the refusal its terminal holds
// instead of answering that the task is unknown.
func (r *MemoryRegistry) Advance(ctx context.Context, taskID event.TaskID, to Status, mutation MutationID, outbox []Envelope) (CommitResult, error) {
	releaseTask, err := r.lockTaskCommit(ctx, taskID)
	if err != nil {
		return CommitNotCommitted, err
	}
	defer releaseTask()
	r.mu.Lock()
	entry, ok, err := r.hydrateLocked(ctx, taskID)
	if err != nil {
		r.mu.Unlock()
		return CommitNotCommitted, err
	}
	if !ok {
		r.mu.Unlock()
		return CommitNotCommitted, ErrTaskNotFound
	}
	record := CommitRecord{
		MutationID:       mutation,
		TaskID:           taskID,
		ExpectedRevision: entry.revision,
		Status:           to,
		Outbox:           slices.Clone(outbox),
	}
	if result, known, err := entry.repeatOf(record); known {
		r.mu.Unlock()
		return result, err
	}
	switch {
	case to == StatusUnknown:
		r.mu.Unlock()
		return CommitNotCommitted, ErrStatusUnknown
	case to == StatusAccepted:
		r.mu.Unlock()
		return CommitNotCommitted, ErrIllegalTransition
	case isTerminal(entry.status):
		r.mu.Unlock()
		return CommitNotCommitted, ErrTerminalState
	case to == StatusAwaitingApproval && !entersApprovalWait(entry.status):
		r.mu.Unlock()
		return CommitNotCommitted, ErrIllegalTransition
	case entry.status == StatusAwaitingApproval && !leavesApprovalWait(to):
		r.mu.Unlock()
		return CommitNotCommitted, ErrIllegalTransition
	}
	commit := r.commit
	r.mu.Unlock()
	result, err := commit.Commit(ctx, record)
	r.mu.Lock()
	defer r.mu.Unlock()
	if result != CommitCommitted {
		return result, err
	}
	if _, _, applyErr := r.finishCommitLocked(taskID, entry, record); applyErr != nil {
		return CommitNotCommitted, applyErr
	}
	return CommitCommitted, nil
}

// Resume feeds one declared input into an existing task and re-enters the standard
// lifecycle under the same task identity. A round already in flight refuses the
// declaration, and so does a cancelled task. A repeated declaration of the same input
// returns the fact already stored and opens no second obligation.
//
// The channel belongs to the state machine and carries no model tool face: the resume
// tool the model used to call is gone (design DEL-3, a tool member the model never
// sees again). The send tool's re-entry of a task reaches this state machine through
// Reactivate and the continuation table instead, so the input channel stays beneath
// both without a declaration of its own. It carries an event identity rather than free
// text, so a call naming no identity opens no round. A task the newest checkpoint stated
// no entry for is read back from its chain first, so a restart answers the refusal or
// the re-entry that task's own status decides instead of answering that the task is unknown.
func (r *MemoryRegistry) Resume(ctx context.Context, taskID event.TaskID, input event.Event) (AdmissionReceipt, error) {
	releaseTask, err := r.lockTaskCommit(ctx, taskID)
	if err != nil {
		return AdmissionReceipt{TaskID: taskID, Accepted: false, Kind: AdmissionRejected}, err
	}
	defer releaseTask()
	r.mu.Lock()
	entry, ok, err := r.hydrateLocked(ctx, taskID)
	if err != nil {
		r.mu.Unlock()
		return AdmissionReceipt{TaskID: taskID, Accepted: false, Kind: AdmissionRejected}, err
	}
	if !ok {
		r.mu.Unlock()
		return AdmissionReceipt{TaskID: taskID, Accepted: false, Kind: AdmissionRejected}, ErrTaskNotFound
	}
	if input.Key == "" {
		r.mu.Unlock()
		return AdmissionReceipt{TaskID: taskID, Accepted: false, Kind: AdmissionRejected}, ErrInputMissing
	}
	mutation := MutationID("resume:" + string(taskID) + ":" + string(input.Key))
	record := CommitRecord{
		MutationID:       mutation,
		TaskID:           taskID,
		ExpectedRevision: entry.revision,
		Status:           StatusRunning,
	}
	if result, known, err := entry.repeatOf(record); known {
		r.mu.Unlock()
		if result != CommitCommitted {
			return AdmissionReceipt{TaskID: taskID, Accepted: false, Kind: AdmissionRejected}, err
		}
		return AdmissionReceipt{TaskID: taskID, Accepted: true, Kind: AdmissionFresh}, nil
	}
	switch entry.status {
	case StatusRunning:
		r.mu.Unlock()
		return AdmissionReceipt{TaskID: taskID, Accepted: false, Kind: AdmissionRejected}, ErrRoundInFlight
	case StatusCancelled:
		r.mu.Unlock()
		return AdmissionReceipt{TaskID: taskID, Accepted: false, Kind: AdmissionRejected}, ErrResumeCancelled
	}
	commit := r.commit
	r.mu.Unlock()
	result, err := commit.Commit(ctx, record)
	r.mu.Lock()
	defer r.mu.Unlock()
	if result != CommitCommitted {
		if err == nil {
			err = ErrCommitUncertain
		}
		return AdmissionReceipt{TaskID: taskID, Accepted: false, Kind: AdmissionRejected}, err
	}
	if _, _, applyErr := r.finishCommitLocked(taskID, entry, record); applyErr != nil {
		return AdmissionReceipt{TaskID: taskID, Accepted: false, Kind: AdmissionRejected}, applyErr
	}
	return AdmissionReceipt{TaskID: taskID, Accepted: true, Kind: AdmissionFresh}, nil
}

// applyFactLocked applies one committed fact to the task entry it belongs to: the
// one rule the live commit path and the chain fold both run, so a task a run kept
// and a task its chain rebuilds derive the same status, revision, round, delivery
// obligations, execution obligation and handoff from the same fact.
//
// The movement stamp is the caller's: a live move carries the instant it landed, a
// chain link carries none because a link states no instant of its own. The activity
// pulse stays outside the rule — a restore applies facts while waking nothing. The
// caller holds the registry lock and has already established that the fact is
// committed.
//
// - the record decides the status: a link written while progress was still a status stores the reserved ordinal replayedStatus reads as the running phase, its progress notification staying on the chain
// - the round is the highest the chain really opened: a terminal notice names it, a settle or rollback mutation encodes the one it consumed, and a reactivation or resume opens exactly one new round
// - a reactivation or resume opens the execution obligation of the round it opened, so the fact is the whole reason the task owes a turn again: a task its chain rebuilds owes the turn that round waits for instead of standing in flight owing nothing
// - a terminal fact closes the execution obligation the task holds, whichever fact opened it; the obligation a re-entry opens is read before that close, so a settled, failed or cancelled task owes no turn
// - the entry a rebuild creates opens the admission's own execution obligation when it is created, the way a live admission does beside its first commit; an admission fact opens no second one here
// - a notice a restart still owes is stripped from its outbox once the log confirms consumption, so the round reads from the mutations beside them too: a confirmed terminal is consumed, not unopened
func (r *MemoryRegistry) applyFactLocked(entry *memoryTask, fact CommitRecord, stamp time.Time) {
	taskID := fact.TaskID
	fact.Status = replayedStatus(fact.Status)
	entry.markMovement(fact.Status, stamp)
	entry.status = fact.Status
	entry.revision = fact.ExpectedRevision + 1
	entry.mutations[fact.MutationID] = fact
	if target, carried := handoffTargetOf(fact.MutationID); carried {
		entry.applyHandoff(taskID, target)
	}
	entry.round = replayedRound(taskID, entry.round, fact)
	for _, envelope := range fact.Outbox {
		entry.obligations = append(entry.obligations, obligationEntry{
			obligation: Obligation{Kind: ObligationAwaitingDelivery, TaskID: taskID, Notice: envelope.Notice},
			envelope:   envelope,
		})
		r.seq.Observe(envelope.Notice)
		if envelope.Notice.Round > entry.round {
			entry.round = envelope.Notice.Round
		}
	}
	if opensRound(taskID, fact.MutationID) {
		entry.obligations = append(entry.obligations, obligationEntry{
			obligation: Obligation{Kind: ObligationAwaitingTool, TaskID: taskID},
		})
	}
	if isTerminal(fact.Status) {
		entry.closeExecutionObligation("")
	}
}

// finishCommitLocked idempotently folds one committed transition into the task
// entry after the commit port returns outside the registry lock.
func (r *MemoryRegistry) finishCommitLocked(taskID event.TaskID, fallback *memoryTask, record CommitRecord) (*memoryTask, bool, error) {
	cur, held := r.tasks[taskID]
	if !held {
		cur = fallback
		r.tasks[taskID] = cur
	}
	if prior, seen := cur.mutations[record.MutationID]; seen {
		if prior.Status != replayedStatus(record.Status) || !slices.Equal(prior.Outbox, record.Outbox) {
			return cur, false, ErrMutationConflict
		}
		return cur, false, nil
	}
	r.applyFactLocked(cur, record, r.now())
	r.noteActivity()
	return cur, true, nil
}

// noteActivity reports one applied fact through the attached pulse, or nothing
// while no pulse is attached, and advances the sequence the rest criterion is
// fenced by. The caller holds the registry lock, so both the pulse and the
// movement are reported from the one writer that applied the fact.
func (r *MemoryRegistry) noteActivity() {
	r.movement.Add(1)
	if r.activity != nil {
		r.activity()
	}
}

// repeatOf reports the outcome of a mutation the task already stores and whether the
// record names one. An identical repeat returns the fact already stored; the same
// mutation identity beside other content is refused.
func (t *memoryTask) repeatOf(record CommitRecord) (CommitResult, bool, error) {
	if record.MutationID == "" {
		return CommitNotCommitted, false, ErrMutationMissing
	}
	prior, ok := t.mutations[record.MutationID]
	if !ok {
		return CommitUncertain, false, nil
	}
	if prior.Status != record.Status || !slices.Equal(prior.Outbox, record.Outbox) {
		return CommitNotCommitted, true, ErrMutationConflict
	}
	return CommitCommitted, true, nil
}

// closeExecutionObligation drops the awaiting-tool obligation of a task and records the
// reason it ended without settlement when one is given.
func (t *memoryTask) closeExecutionObligation(exitReason string) {
	open := make([]obligationEntry, 0, len(t.obligations))
	for _, entry := range t.obligations {
		if entry.obligation.Kind == ObligationAwaitingTool {
			continue
		}
		open = append(open, entry)
	}
	t.obligations = open
	if exitReason != "" {
		t.exitReason = exitReason
	}
}

// activeCountLocked counts tasks without a terminal fact plus in-flight admissions.
func (r *MemoryRegistry) activeCountLocked() int {
	count := r.inflightAdmissions
	for _, entry := range r.tasks {
		if !isTerminal(entry.status) {
			count++
		}
	}
	return count
}

// PruneTerminal drops the records whose task reached a terminal outcome at least the
// terminal TTL of this registry before at, and reports how many it dropped. The sweep is the
// one place a record leaves the registry, so a re-entry naming a pruned task answers
// ErrTaskNotFound instead of opening a round of a state nobody kept.
//
// The sweep reads the movement stamp that placed the task at its terminal, so a task that was
// re-entered after it settled counts from the terminal of the round it ended in. A
// non-terminal task is never dropped however long it stands: a round in flight is the one
// state a sweep must not silently withdraw, and a task stuck in one is what the broken-round
// account reports instead.
func (r *MemoryRegistry) PruneTerminal(at time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pruneTerminalLocked(at)
}

// pruneTerminalLocked drops one registry's expired terminal records under the lock its reads
// take and reports how many it dropped. Every admission sweeps beside the record it adds, so
// the account of a run that keeps admitting is bounded by the terminal TTL it was built with.
func (r *MemoryRegistry) pruneTerminalLocked(at time.Time) int {
	if r.terminalTTL <= 0 {
		return 0
	}
	dropped := 0
	for taskID, entry := range r.tasks {
		if !isTerminal(entry.status) || entry.changedAt.IsZero() {
			continue
		}
		if at.Sub(entry.changedAt) < r.terminalTTL {
			continue
		}
		delete(r.tasks, taskID)
		r.admission.forget(taskID)
		dropped++
	}
	return dropped
}

// envelope freezes the delivery routing of one notification of this task: the
// target, source and target instance of the declaration the task was admitted
// under, or of the explicit handoff that already moved the task's future
// notifications. The routing is frozen into the notification at its creation and
// is never resolved again later, so a restart or a handoff never re-routes a
// notification that was already created.
func (t *memoryTask) envelope(notice Notice) Envelope {
	envelope := Envelope{
		Notice:         notice,
		Target:         t.spec.Target,
		Source:         t.spec.Source,
		TargetInstance: t.spec.InstanceID,
	}
	if t.handoff != nil {
		envelope.Target = t.handoff.Target
		envelope.TargetInstance = t.handoff.TargetInstance
	}
	return envelope
}

// envelopeOf freezes the delivery routing of one notification of the named task
// and reports whether the registry holds that task at all.
func (r *MemoryRegistry) envelopeOf(taskID event.TaskID, notice Notice) (Envelope, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.tasks[taskID]
	if !ok {
		return Envelope{}, false
	}
	return entry.envelope(notice), true
}

// entersApprovalWait reports whether a task may enter the approval wait from the
// status it holds: a call parked at admission beside an execution under way. The
// wait is execution-phase information, so no terminal task enters it.
func entersApprovalWait(from Status) bool {
	return from == StatusAccepted || from == StatusRunning
}

// leavesApprovalWait reports whether a task may leave the approval wait for the
// status it moves to: the execution continues under way, or a terminal fact
// lands on the wait. A wait never re-opens an admission.
func leavesApprovalWait(to Status) bool {
	return to == StatusRunning ||
		to == StatusSettled || to == StatusFailed || to == StatusCancelled
}

// isTerminal reports whether a status holds a terminal fact: a settled, a failed and a
// cancelled task record that fact once and are not moved again.
func isTerminal(status Status) bool {
	return status == StatusSettled || status == StatusFailed || status == StatusCancelled
}

// mintTaskID mints one task identity: a random hex slug, never a sequence
// number. A task identity is never enumerable — an admission receipt carries
// no task id to the model, and the environment block names the open work, so a
// predictable identifier would only serve enumeration across a shared surface.
func mintTaskID() event.TaskID {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic("task: no randomness for a task identity: " + err.Error())
	}
	return event.TaskID("task-" + hex.EncodeToString(buf[:]))
}
