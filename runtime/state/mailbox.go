package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/task"
)

var (
	// ErrDeliveryNotAllowed reports a notification whose task carries no
	// delivery registration, so no target is named for it and the delivery is
	// refused instead of guessed.
	ErrDeliveryNotAllowed = errors.New("state: no delivery registration routes this notification")
	// ErrTaskIdentityMissing reports a delivery registration that carries no
	// task identity, so no notification could ever be routed by it.
	ErrTaskIdentityMissing = errors.New("state: delivery registration carries no task identity")
	// ErrNoticeIdentityMissing reports a notification that carries no task
	// identity, so no repeat of it could ever be recognized as the same
	// notification.
	ErrNoticeIdentityMissing = errors.New("state: notification carries no task identity")
	// ErrNoticeConflict reports a notification that reuses a recorded identity
	// with different content.
	ErrNoticeConflict = errors.New("state: notification identity carries different content")
	// ErrEntryUnknown reports a mailbox entry no acceptance sequence names.
	ErrEntryUnknown = errors.New("state: no mailbox entry at the named acceptance sequence")
	// ErrClaimConflict reports a claim of a mailbox entry another executor
	// already claimed.
	ErrClaimConflict = errors.New("state: the mailbox entry is already claimed")
	// ErrNotClaimed reports a consumption of a mailbox entry no executor has
	// claimed yet.
	ErrNotClaimed = errors.New("state: the mailbox entry is not claimed yet")
	// ErrClaimSettled reports the reclaiming or the repeated consumption of a
	// mailbox entry whose consumption has already completed: the receipt stands
	// as the settled record, and the repeat is refused by name instead of
	// answering the success the first consumption already recorded.
	ErrClaimSettled = errors.New("state: the mailbox entry is already consumed")
	// ErrDeliveryRefused reports a notification whose target refused the delivery
	// beside the site that owns it, so the notification is answered: the refusal
	// is the consumption result of that notification and the account keeps it as
	// the feedback fact it is rather than retrying the same delivery.
	ErrDeliveryRefused = errors.New("state: the target refused the delivery of the notification")
)

// consumptionRecorder is the optional durable face of a mailbox: it stores the
// receipt of one completed logical consumption behind its own sync barrier. A
// store beside no durable log holds no recorder, so the mailbox keeps the only
// record of the consumption there.
type consumptionRecorder interface {
	recordConsumption(ctx context.Context, notice task.Notice) error
}

// durableConsumption is the durable account one mailbox may be opened over: the
// receipt of each completed logical consumption, the open obligations a restore
// folds back into the mailbox, and whether one notification is already answered.
// The same account answers a consumption the mailbox records and the work it
// still owes. The attempt record of a notification's follow-up turn is served by
// its own narrow port beside this one, because a mailbox reads the two accounts
// for two decisions.
type durableConsumption interface {
	consumptionRecorder
	OwedNotices() []task.OutboxNotice
	// settled reports whether the receipt or the refusal of one notification is
	// already in the account, so a restore opens no delivery for it; a read the
	// account could not complete is named instead of answered as no receipt.
	settled(ctx context.Context, notice task.Notice) (bool, error)
}

// noticeKey is the stable identity of one notification: the task, the execution
// round, the category and the sequence number inside the category.
type noticeKey struct {
	task  event.TaskID
	round int64
	kind  task.NoticeKind
	seq   int64
}

// AcceptNotice implements Store.AcceptNotice: one notification enters the
// mailbox of the site its delivery registration names beside a monotonic
// acceptance sequence. The entry records the association to its source facts —
// the committed fact the notification points at, the responsibility range of the
// call that produced it, and the stable notification identity itself — so the
// entry is traceable back to the event, the invocation and the notification
// that produced it. Acceptance is idempotent by the notification's stable
// identity, so a replayed delivery records no second fact and keeps the target
// the first acceptance recorded.
//
// A route the mailbox cannot open is not a refusal: an address this run never
// established, or an instance another one replaced, names routing the delivery
// could not reach at all, so the notification stands undelivered for the next
// attempt instead of being recorded as an answer its target never gave. A target
// that closed its session did answer: the site refused the input, and that
// refusal is the feedback fact the criterion reads.
func (m *MemoryStore) AcceptNotice(ctx context.Context, notice task.Notice) error {
	m.mu.Lock()
	if _, accepted, err := m.noticeSeat(notice); err != nil || accepted {
		m.mu.Unlock()
		return err
	}
	route, ok := m.deliveries[notice.TaskID]
	if !ok {
		m.mu.Unlock()
		return ErrDeliveryNotAllowed
	}
	target := siteKey{addr: route.Target, instance: route.TargetInstance}
	held, err := m.openTarget(target)
	if err != nil {
		if errors.Is(err, ErrSessionClosed) {
			return m.refuseUnlocking(ctx, notice, target, err)
		}
		m.mu.Unlock()
		return err
	}
	m.appendEntry(ctx, held, notice, target)
	m.mu.Unlock()
	return nil
}

// AcceptNoticeClaimed accepts one notification and claims its entry in the same
// critical section, so no resident consumer can take the entry between the two
// steps. It returns the site and sequence actually claimed. A replay claims a
// still-pending entry in its original site; an entry another executor already
// claimed or consumed is refused with ErrClaimConflict.
func (m *MemoryStore) AcceptNoticeClaimed(ctx context.Context, notice task.Notice) (WorkSeat, error) {
	m.mu.Lock()
	prior, accepted, err := m.noticeSeat(notice)
	if err != nil {
		m.mu.Unlock()
		return WorkSeat{}, err
	}
	var held *site
	var target siteKey
	var seq AcceptSeq
	if accepted {
		held, err = m.openSite(prior.site.addr, prior.site.instance)
		if err != nil {
			m.mu.Unlock()
			return WorkSeat{}, err
		}
		target = prior.site
		seq = prior.seq
	} else {
		route, ok := m.deliveries[notice.TaskID]
		if !ok {
			m.mu.Unlock()
			return WorkSeat{}, ErrDeliveryNotAllowed
		}
		target = siteKey{addr: route.Target, instance: route.TargetInstance}
		held, err = m.openTarget(target)
		if err != nil {
			if errors.Is(err, ErrSessionClosed) {
				return WorkSeat{}, m.refuseUnlocking(ctx, notice, target, err)
			}
			m.mu.Unlock()
			return WorkSeat{}, err
		}
		seq = m.appendEntry(ctx, held, notice, target)
	}
	entry := entryAt(&held.session, seq)
	if entry == nil {
		m.mu.Unlock()
		return WorkSeat{}, ErrEntryUnknown
	}
	if entry.Claim != ClaimPending {
		m.mu.Unlock()
		return WorkSeat{}, ErrClaimConflict
	}
	entry.Claim = ClaimClaimed
	seat := WorkSeat{
		Address:   target.addr,
		Instance:  target.instance,
		AcceptSeq: seq,
		Notice:    entry.Notice,
		Claim:     entry.Claim,
	}
	m.mu.Unlock()
	return seat, nil
}

// refuseUnlocking records a closed-site refusal outside m.mu and releases m.mu before returning.
func (m *MemoryStore) refuseUnlocking(ctx context.Context, notice task.Notice, target siteKey, cause error) error {
	key := noticeKeyOf(notice)
	rejection := Rejection{
		Notice:   notice,
		Target:   target.addr,
		Instance: target.instance,
		Reason:   cause.Error(),
		At:       time.Now(),
	}
	_, already := m.refusals[key]
	m.refusals[key] = rejection
	rejections := m.rejections
	m.mu.Unlock()
	if rejections != nil {
		if err := rejections.recordRejection(ctx, rejection); err != nil {
			m.mu.Lock()
			if !already {
				delete(m.refusals, key)
			}
			m.mu.Unlock()
			return fmt.Errorf("state: the refusal of %s left no fact: %w", notice.FactKey(), err)
		}
	}
	m.mu.Lock()
	m.moved()
	m.mu.Unlock()
	return fmt.Errorf("%w: %w", ErrDeliveryRefused, cause)
}

// noticeKeyOf is the stable identity of one notification, taken from the
// identity the notification carries.
func noticeKeyOf(notice task.Notice) noticeKey {
	return noticeKey{task: notice.TaskID, round: notice.Round, kind: notice.Kind, seq: notice.Seq}
}

// noticeSeat reports where one notification already sits: its first acceptance
// record beside whether it was accepted at all; a notification that reuses a
// recorded identity with different content is refused by name.
func (m *MemoryStore) noticeSeat(notice task.Notice) (acceptedNotice, bool, error) {
	if notice.TaskID == "" {
		return acceptedNotice{}, false, ErrNoticeIdentityMissing
	}
	prior, ok := m.accepted[noticeKeyOf(notice)]
	if !ok {
		return acceptedNotice{}, false, nil
	}
	if prior.notice != notice {
		return acceptedNotice{}, false, ErrNoticeConflict
	}
	return prior, true, nil
}

// appendEntry appends one notification to the mailbox of the target site under
// the acceptance sequence that site assigns next.
func (m *MemoryStore) appendEntry(ctx context.Context, held *site, notice task.Notice, target siteKey) AcceptSeq {
	seq := held.nextSeq
	held.nextSeq++
	held.session.Mailbox = append(held.session.Mailbox, MailboxEntry{
		Notice:       notice,
		EventID:      notice.Event,
		InvocationID: invocationOf(ctx),
		AcceptSeq:    seq,
		Claim:        ClaimPending,
		Receipt:      ConsumeReceipt{},
	})
	m.accepted[noticeKeyOf(notice)] = acceptedNotice{notice: notice, site: target, seq: seq}
	m.moved()
	return seq
}

// openTarget returns the site one delivery target names, or the error naming
// why no input may enter it.
func (m *MemoryStore) openTarget(target siteKey) (*site, error) {
	held, ok := m.sites[target]
	if !ok {
		return nil, ErrUnknownTarget
	}
	if held.retired {
		return nil, ErrInstanceRetired
	}
	if held.closed {
		return nil, ErrSessionClosed
	}
	return held, nil
}

// invocationOf reports the responsibility range the call that produced one
// delivery belongs to, taken from the call identity the delivery context
// carries. A delivery beside no call frame reports an empty range.
func invocationOf(ctx context.Context) event.InvocationID {
	if frame, ok := task.CallFrameFrom(ctx); ok {
		return frame.Identity.InvocationID
	}
	return ""
}

// TrackDelivery registers where the future notifications of one task are
// delivered: the target address and the target instance that receive them. The
// registration is the delivery grant a notification is accepted beside, a later
// registration reroutes what is not yet accepted, and the target of an accepted
// notification stays as its acceptance recorded it.
func (m *MemoryStore) TrackDelivery(ctx context.Context, taskID event.TaskID, target task.HandoffTarget) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if taskID == "" {
		return ErrTaskIdentityMissing
	}
	if !target.Target.IsComplete() {
		return ErrIncompleteAddress
	}
	if target.TargetInstance == "" {
		return ErrInstanceMissing
	}
	m.deliveries[taskID] = target
	return nil
}

// Claim moves one accepted input from pending to claimed in the mailbox of the
// site named. The acceptance sequence stays as acceptance assigned it and the
// consumption receipt stays unrecorded until consumption completes.
func (m *MemoryStore) Claim(ctx context.Context, addr event.Address, instance event.InstanceID, seq AcceptSeq) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, err := m.openSite(addr, instance)
	if err != nil {
		return err
	}
	entry := entryAt(&held.session, seq)
	if entry == nil {
		return ErrEntryUnknown
	}
	if entry.Claim != ClaimPending {
		return ErrClaimConflict
	}
	entry.Claim = ClaimClaimed
	return nil
}

// Consume records the consumption of one claimed input in the mailbox of the
// site named: the entry moves to consumed, its receipt records the completion
// and the consumption position advances over the longest contiguous completed
// prefix of the acceptance sequences. A completion beside an earlier unfinished
// entry is recorded on its own entry while the position stays before the hole
// it leaves. An entry already consumed is refused by name — the receipt of the
// completed consumption stands as the settled record, and a repeat adds nothing
// the first consumption did not already record — and an entry no executor
// claimed is refused.
func (m *MemoryStore) Consume(ctx context.Context, addr event.Address, instance event.InstanceID, seq AcceptSeq) error {
	m.mu.Lock()
	held, err := m.openSite(addr, instance)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	entry := entryAt(&held.session, seq)
	if entry == nil {
		m.mu.Unlock()
		return ErrEntryUnknown
	}
	if entry.Claim == ClaimConsumed {
		m.mu.Unlock()
		return ErrClaimSettled
	}
	if entry.Claim == ClaimCommitting {
		m.mu.Unlock()
		return ErrClaimConflict
	}
	if entry.Claim != ClaimClaimed {
		m.mu.Unlock()
		return ErrNotClaimed
	}
	entry.Claim = ClaimCommitting
	notice := entry.Notice
	consumptions := m.consumptions
	m.mu.Unlock()

	if consumptions != nil {
		if err := consumptions.recordConsumption(ctx, notice); err != nil {
			m.mu.Lock()
			if curSite, openErr := m.openSite(addr, instance); openErr == nil {
				if cur := entryAt(&curSite.session, seq); cur != nil && cur.Notice == notice && cur.Claim == ClaimCommitting {
					cur.Claim = ClaimClaimed
				}
			}
			m.mu.Unlock()
			return err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	curSite, openErr := m.openSite(addr, instance)
	if openErr != nil {
		return nil
	}
	cur := entryAt(&curSite.session, seq)
	if cur == nil || cur.Notice != notice || cur.Claim != ClaimCommitting {
		return nil
	}
	cur.Claim = ClaimConsumed
	cur.Receipt = ConsumeReceipt{Completed: true}
	for {
		next := entryAt(&curSite.session, curSite.session.Consumed+1)
		if next == nil || next.Claim != ClaimConsumed {
			break
		}
		curSite.session.Consumed++
	}
	m.moved()
	return nil
}

// Release returns one claimed input to the pending pool of the mailbox of the
// site named, so an executor that stopped beside a claim hands the work back
// instead of holding it forever: the next claim picks the same input up again
// and finishes it. An entry still pending is refused as not claimed, and an
// entry whose consumption completed is refused by name: a settled entry never
// returns to work.
func (m *MemoryStore) Release(ctx context.Context, addr event.Address, instance event.InstanceID, seq AcceptSeq) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, err := m.openSite(addr, instance)
	if err != nil {
		return err
	}
	entry := entryAt(&held.session, seq)
	if entry == nil {
		return ErrEntryUnknown
	}
	switch entry.Claim {
	case ClaimConsumed:
		return ErrClaimSettled
	case ClaimCommitting:
		return ErrClaimConflict
	case ClaimPending:
		return ErrNotClaimed
	}
	entry.Claim = ClaimPending
	return nil
}

// openSite returns the site one address and instance name, or the error naming
// why no site answers.
func (m *MemoryStore) openSite(addr event.Address, instance event.InstanceID) (*site, error) {
	if !addr.IsComplete() {
		return nil, ErrIncompleteAddress
	}
	if instance == "" {
		return nil, ErrInstanceMissing
	}
	held, ok := m.sites[siteKey{addr: addr, instance: instance}]
	if !ok {
		return nil, ErrUnknownTarget
	}
	return held, nil
}

// entryAt returns the mailbox entry at one acceptance sequence, or nil when the
// mailbox holds no entry there.
func entryAt(s *Session, seq AcceptSeq) *MailboxEntry {
	for i := range s.Mailbox {
		if s.Mailbox[i].AcceptSeq == seq {
			return &s.Mailbox[i]
		}
	}
	return nil
}

// resetMailboxScope clears the in-memory mailbox bookkeeping of one scope so a
// restore replaces that scope's state whole rather than appending onto stale
// entries. A zero scope clears every site.
func (m *MemoryStore) resetMailboxScope(scope event.Address) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, held := range m.sites {
		if scope.IsComplete() && key.addr != scope {
			continue
		}
		held.session.Mailbox = nil
		held.session.Consumed = 0
		held.nextSeq = 1
	}
	for key, accepted := range m.accepted {
		if scope.IsComplete() && accepted.site.addr != scope {
			continue
		}
		delete(m.accepted, key)
	}
}
