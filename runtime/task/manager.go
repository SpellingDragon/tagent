package task

import (
	"context"
	"errors"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

// Deliverer reports the delivery-layer outcome of one notification against its target.
// Only an acceptance the target states explicitly advances a delivery.
type Deliverer func(ctx context.Context, notice Notice) (DeliveryAcceptance, error)

// ErrNoDeliverer reports a flush that could deliver nothing, because no deliverer is
// attached to the manager.
var ErrNoDeliverer = errors.New("task: no deliverer is attached to this manager")

// refusalReason is the reason recorded beside a notification whose delivery the target
// refused without naming one.
const refusalReason = "the target did not accept the delivery"

// MemoryManager is the in-memory task manager: it admits a task, reports the
// obligations it still holds for one, hands a task's future notifications to another
// target, and flushes the notifications a task still owes. It satisfies Manager and
// records what its faces report without inferring outcomes of its own.
type MemoryManager struct {
	registry        *MemoryRegistry
	deliver         Deliverer
	deliverEnvelope EnvelopeDeliverer
	closed          map[event.InstanceID]bool
}

// The manager satisfies the task manager port.
var _ Manager = (*MemoryManager)(nil)

// NewMemoryManager returns an in-memory task manager over one registry. deliver reports
// the delivery-layer outcome of a notification and may be nil, in which case a flush
// refuses rather than dropping an obligation. Options configure the manager further,
// beside the deliverer.
func NewMemoryManager(registry *MemoryRegistry, deliver Deliverer, opts ...ManagerOption) *MemoryManager {
	m := &MemoryManager{registry: registry, deliver: deliver, closed: map[event.InstanceID]bool{}}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// Admit accepts one task declaration and returns the admission receipt. Admission is
// not a result and does not clear the task's obligation.
func (m *MemoryManager) Admit(ctx context.Context, spec Spec) (AdmissionReceipt, error) {
	return m.registry.Register(ctx, spec)
}

// Obligations reports the obligations the manager still holds for a task, each entry
// classified by the wait it is in beside the task and notification it points at.
// A task the newest checkpoint stated no entry for is read back from its chain
// here, so the report answers a finished task by identity alone, with no lookup
// having to materialize the record first.
func (m *MemoryManager) Obligations(ctx context.Context, taskID event.TaskID) (Obligations, error) {
	m.registry.mu.Lock()
	defer m.registry.mu.Unlock()
	entry, ok, err := m.registry.hydrateLocked(ctx, taskID)
	if err != nil {
		return Obligations{}, err
	}
	if !ok {
		return Obligations{}, ErrTaskNotFound
	}
	report := Obligations{
		Count:      len(entry.obligations),
		Owner:      entry.spec.InvocationID,
		Blocked:    append([]BlockedObligation(nil), entry.blocked...),
		ExitReason: entry.exitReason,
		Logical:    m.registry.policy.classify(entry.status, entry.stamps(), time.Now()),
		Open:       make([]Obligation, 0, len(entry.obligations)),
	}
	for _, open := range entry.obligations {
		report.Open = append(report.Open, open.obligation)
	}
	return report, nil
}

// Handoff moves a task's future notifications to the target address and the target
// instance, keeping the source and target instances distinct, and records the handoff
// link beside the task as one durable mutation of its fact chain, so a registry
// rebuilt from that chain applies the same move and a restarted task routes its
// future notifications to the new target rather than the one its declaration named.
// A notification whose target already answered keeps its old
// target and its identity; a notification with no answer yet has only its open delivery obligation reclassified as handed-off bookkeeping — its frozen routing never moves.
// Every notification already created keeps the routing its envelope froze: a retry of
// one delivers beside that frozen routing and re-resolves no current target. A repeat
// of the handoff already recorded applies nothing a second time. A task the
// newest checkpoint stated no entry for is read back from its chain first, so a
// restart records the move beside the record the chain holds instead of
// answering that the task is unknown.
func (m *MemoryManager) Handoff(ctx context.Context, taskID event.TaskID, target HandoffTarget) error {
	releaseTask, err := m.registry.lockTaskCommit(ctx, taskID)
	if err != nil {
		return err
	}
	defer releaseTask()
	m.registry.mu.Lock()
	entry, ok, err := m.registry.hydrateLocked(ctx, taskID)
	if err != nil {
		m.registry.mu.Unlock()
		return err
	}
	if !ok {
		m.registry.mu.Unlock()
		return ErrTaskNotFound
	}
	if entry.handoff != nil && *entry.handoff == target {
		m.registry.mu.Unlock()
		return nil
	}
	slot := 0
	for mutation := range entry.mutations {
		if _, carried := handoffTargetOf(mutation); carried {
			slot++
		}
	}
	mutation, err := handoffMutation(slot+1, target)
	if err != nil {
		m.registry.mu.Unlock()
		return err
	}
	record := CommitRecord{
		MutationID:       mutation,
		TaskID:           taskID,
		ExpectedRevision: entry.revision,
		Status:           entry.status,
	}
	if result, known, err := entry.repeatOf(record); known {
		if result != CommitCommitted {
			m.registry.mu.Unlock()
			return err
		}
		entry.applyHandoff(taskID, target)
		m.registry.mu.Unlock()
		return nil
	}
	commit := m.registry.commit
	m.registry.mu.Unlock()
	result, err := commit.Commit(ctx, record)
	m.registry.mu.Lock()
	defer m.registry.mu.Unlock()
	if result != CommitCommitted {
		if err == nil {
			err = ErrCommitUncertain
		}
		return err
	}
	_, _, applyErr := m.registry.finishCommitLocked(taskID, entry, record)
	return applyErr
}

// Flush delivers the notifications of a task whose obligations are still open, each
// beside the routing its envelope froze, and retries the ones no target has answered
// yet — including the ones a handoff moved beside the task. Only an acceptance the
// target states explicitly clears an obligation. A refusal is a consumption result
// of its notification, carried by the feedback fact the state account records: the
// obligation ends with it, so no flush offers a refused notification again, and the
// reason stays beside the notification on the diagnostic face. A notification whose
// frozen receiving instance is closed is retained by name as ErrInstanceClosed: it is
// neither dropped nor delivered into a later instance that reuses the address.
//
// A notification no target accepted stays owed, and the reason it could not be
// accepted is recorded beside it, so a report names why a delivery waits instead
// of only that it waits. A task the newest checkpoint stated no entry for is read
// back from its chain first, so a restart flushes the notifications the record
// still owes instead of answering that the task is unknown.
func (m *MemoryManager) Flush(ctx context.Context, taskID event.TaskID) error {
	m.registry.mu.Lock()
	defer m.registry.mu.Unlock()
	defer m.registry.noteActivity()
	entry, ok, err := m.registry.hydrateLocked(ctx, taskID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrTaskNotFound
	}
	if m.deliver == nil && m.deliverEnvelope == nil {
		for _, open := range entry.obligations {
			if owesDelivery(open.obligation.Kind) {
				return ErrNoDeliverer
			}
		}
		return nil
	}
	open := entry.obligations[:0]
	delivery := deliveryContext(ctx, entry.spec)
	for _, held := range entry.obligations {
		if !owesDelivery(held.obligation.Kind) {
			open = append(open, held)
			continue
		}
		if m.closed[held.envelope.TargetInstance] {
			entry.recordBlocked(held.obligation.Notice, ErrInstanceClosed)
			open = append(open, held)
			continue
		}
		outcome, err := m.deliverOne(delivery, held.envelope)
		switch outcome {
		case DeliveryAccepted:
			entry.dropBlocked(held.obligation.Notice)
			continue
		case DeliveryRejected:
			entry.recordBlocked(held.obligation.Notice, err)
			continue
		default:
			if err != nil {
				entry.recordBlocked(held.obligation.Notice, err)
			}
			open = append(open, held)
		}
	}
	entry.obligations = open
	return nil
}

// deliveryContext carries the call identity the task's admission material
// records on the delivery context of every notification flush offers. The
// attribution of a notification is the responsibility range of the call that
// produced it, read from the stored material rather than from whatever call
// frame the transport happens to carry: a delivery driven beside no call frame
// — after a restart, for instance — reports the same invocation the original
// admission recorded instead of an empty one.
func deliveryContext(ctx context.Context, spec Spec) context.Context {
	return WithCallFrame(ctx, CallFrame{
		Identity: CallIdentity{
			InstanceID:   spec.InstanceID,
			InvocationID: spec.InvocationID,
			CallID:       spec.CallID,
		},
		Address:   spec.Target,
		Execution: spec.Execution,
	})
}

// recordBlocked records the reason beside one notification whose delivery could not
// proceed. The record is memory the restore does not rebuild: the account keeps
// the state of an obligation, never the words a target answered with, so a
// restarted task re-learns a refusal by flushing again rather than by reading a
// reason out of its chain.
func (t *memoryTask) recordBlocked(notice Notice, err error) {
	reason := refusalReason
	if err != nil {
		reason = err.Error()
	}
	for i := range t.blocked {
		if t.blocked[i].Notice == notice {
			t.blocked[i].Reason = reason
			return
		}
	}
	t.blocked = append(t.blocked, BlockedObligation{Notice: notice, Reason: reason})
}

// dropBlocked withdraws the blocked record beside one notification.
func (t *memoryTask) dropBlocked(notice Notice) {
	kept := t.blocked[:0]
	for _, blocked := range t.blocked {
		if blocked.Notice == notice {
			continue
		}
		kept = append(kept, blocked)
	}
	t.blocked = kept
}
