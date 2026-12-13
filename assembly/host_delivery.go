// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
// 契约: docs/FACT-VOCABULARY.md#families
package assembly

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	pkgdelivery "github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task"
)

const (
	deliverySettlementType       = pkgdelivery.SettlementType
	deliveryFactPrefix           = pkgdelivery.FactPrefix
	deliveryRetryPrefix          = pkgdelivery.RetryPrefix
	hostDeliveryPrefix           = pkgdelivery.RetiredRecordPrefix
	hostDeliveryFreshPrefix      = pkgdelivery.FreshPrefix
	deliveryStateOwed            = pkgdelivery.StateOwed
	deliveryStateHeld            = pkgdelivery.StateHeld
	deliveryStateSent            = pkgdelivery.StateSent
	deliveryStateRefused         = pkgdelivery.StateRefused
	deliveryStateHeadlessRetired = pkgdelivery.StateHeadlessRetired
	deliveryReasonApproval       = pkgdelivery.ReasonApproval
	deliveryReasonRetrying       = pkgdelivery.ReasonRetrying
	deliveryReasonRetryExhausted = pkgdelivery.ReasonRetryExhausted
	deliveryReasonUnknown        = pkgdelivery.ReasonUnknown
	deliveryRetryLimit           = pkgdelivery.RetryLimit
	deliverySettlementSummary    = pkgdelivery.SettlementSummary
	delayedNoticeRetrying        = pkgdelivery.DelayedNoticeRetrying
	delayedNoticeManual          = pkgdelivery.DelayedNoticeManual
	deliveryMetaTargetAgent      = pkgdelivery.MetaTargetAgent
	deliveryMetaTargetSession    = pkgdelivery.MetaTargetSession
	deliveryMetaIdentity         = pkgdelivery.MetaIdentity
	deliveryMetaState            = pkgdelivery.MetaState
	deliveryOwedMeta             = pkgdelivery.MetaOwed
	deliveryTargetAgentMeta      = pkgdelivery.MetaTargetAgent
	deliveryTargetSessionMeta    = pkgdelivery.MetaTargetSession
	deliveryLineageMeta          = pkgdelivery.MetaLineage
	hostDeliveryOwed             = pkgdelivery.RetiredStatusOwed
	hostDeliveryHeld             = pkgdelivery.RetiredStatusHeld
	hostDeliveryRetry            = pkgdelivery.RetiredStatusRetry
	hostDeliverySent             = pkgdelivery.RetiredStatusSent
	hostDeliveryRefused          = pkgdelivery.RetiredStatusRefused
	hostDeliveryHeadless         = pkgdelivery.RetiredStatusHeadless
)

// HeldDelivery describes one obligation currently parked for operator review or retry.
type HeldDelivery = pkgdelivery.HeldDelivery

// deliveryOutcome classifies a delivery attempt outcome inside the host shell.
type deliveryOutcome int

const (
	deliverySent    deliveryOutcome = pkgdelivery.OutcomeSent
	deliveryHeld    deliveryOutcome = pkgdelivery.OutcomeHeld
	deliveryRefused deliveryOutcome = pkgdelivery.OutcomeRefused
)

// hostDeliverFunc dispatches one outbound delivery body through the host account.
type hostDeliverFunc func(ctx context.Context, delivery plugin.Delivery) (deliveryOutcome, string)

type deliverySettlement struct {
	identity string
	state    string
	fact     event.Event
	delivery plugin.Delivery
	heldAt   time.Time
}

type hostDeliveryRecord struct {
	ID      string        `json:"id"`
	Content string        `json:"content"`
	Lineage string        `json:"lineage"`
	Target  event.Address `json:"target"`
	Status  string        `json:"status"`
	HeldAt  time.Time     `json:"held_at"`
}

type heldDelivery struct {
	id       string
	delivery plugin.Delivery
	heldAt   time.Time
}

type deliveryAccount struct {
	held     map[string]*heldDelivery
	declared map[string]*heldDelivery
	states   map[string]string
}

type deliveryLineageKey struct{}

type freshBody struct {
	fact    event.EventID
	content string
}

func heldStateOf(reason string) string                  { return pkgdelivery.HeldStateOf(reason) }
func heldReasonOf(state string) (string, bool)          { return pkgdelivery.HeldReasonOf(state) }
func deliveryStateUnsettled(state string) bool          { return pkgdelivery.StateUnsettled(state) }
func deliveryStateSettled(state string) bool            { return pkgdelivery.StateSettled(state) }
func deliverySettlementKey(id, st string) event.EventID { return pkgdelivery.SettlementKey(id, st) }
func deliveryRetryState(attempt int) string             { return pkgdelivery.RetryState(attempt) }
func deliveryRetryAttemptOf(e event.Event) (string, int, bool) {
	return pkgdelivery.RetryAttemptOf(e)
}
func deliveryIdentityOfSettlementKey(k event.EventID) (string, string, bool) {
	return pkgdelivery.IdentityOfSettlementKey(k)
}
func deliverySettlementLine(id, st string, d plugin.Delivery) string {
	return pkgdelivery.SettlementLine(id, st, d)
}
func delayedNoticeText(reason string) string       { return pkgdelivery.DelayedNoticeText(reason) }
func failureNoticeText(cause string) string        { return pkgdelivery.FailureNoticeText(cause) }
func deliveryLineageOf(src string) string          { return pkgdelivery.LineageOf(src) }
func freshObligationOf(b freshBody) (string, bool) { return pkgdelivery.FreshObligationID(b.fact) }

func withDeliveryLineage(ctx context.Context, lineage string) context.Context {
	return context.WithValue(ctx, deliveryLineageKey{}, lineage)
}

func settlementOf(evt event.Event) (deliverySettlement, bool) {
	id, st, d, heldAt, ok := pkgdelivery.ParseSettlement(evt)
	if !ok {
		return deliverySettlement{}, false
	}
	return deliverySettlement{identity: id, state: st, fact: evt, delivery: d, heldAt: heldAt}, true
}

func declaredObligationOf(evt event.Event) (deliverySettlement, bool) {
	id, d, ok := pkgdelivery.ParseDeclaredObligation(evt)
	if !ok {
		return deliverySettlement{}, false
	}
	return deliverySettlement{identity: id, delivery: d}, true
}

func generatedBodiesOf(facts []event.Event, invocation event.InvocationID) []freshBody {
	keys, contents := pkgdelivery.GeneratedBodies(facts, invocation)
	if len(keys) == 0 {
		return nil
	}
	out := make([]freshBody, len(keys))
	for i := range keys {
		out[i] = freshBody{fact: keys[i], content: contents[i]}
	}
	return out
}

func (h *Host) deliveryAccountLocked(session event.SessionID, create bool) *deliveryAccount {
	if h == nil {
		return nil
	}
	account := h.deliveryAccounts[session]
	if account == nil && create {
		if h.deliveryAccounts == nil {
			h.deliveryAccounts = map[event.SessionID]*deliveryAccount{}
		}
		account = &deliveryAccount{}
		h.deliveryAccounts[session] = account
	}
	return account
}

func (h *Host) takeHeldLocked(identity string) (*heldDelivery, bool) {
	for _, account := range h.deliveryAccounts {
		if held, stated := account.held[identity]; stated {
			delete(account.held, identity)
			return held, true
		}
	}
	return nil, false
}

// HeldDeliveries returns all currently parked obligations ordered by identity.
func (h *Host) HeldDeliveries() []HeldDelivery {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	held := make([]HeldDelivery, 0)
	for _, account := range h.deliveryAccounts {
		for _, entry := range account.held {
			held = append(held, HeldDelivery{ID: entry.id, Delivery: entry.delivery, HeldAt: entry.heldAt})
		}
	}
	h.mu.Unlock()
	sort.Slice(held, func(i, j int) bool { return held[i].ID < held[j].ID })
	return held
}

// ApproveDelivery dispatches one held obligation through the outbound sender and records its sent settlement.
func (h *Host) ApproveDelivery(ctx context.Context, id string) error {
	if h == nil {
		return ErrHostClosed
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrHostClosed
	}
	held, ok := h.takeHeldLocked(id)
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrDeliveryNotFound, id)
	}
	sender := h.sender
	h.mu.Unlock()
	var sendFn func(context.Context, event.Address, string) error
	if sender != nil {
		sendFn = sender.Send
	}
	return pkgdelivery.ApproveHeld(ctx, id, held.delivery, held.heldAt, sender != nil, ErrHostSenderMissing, sendFn, h.scheduleRedrive, h.settleDelivery, h.restoreHeldRecord, assemblyInfo)
}

// RefuseDelivery settles one held obligation as refused and records a refusal feedback fact.
func (h *Host) RefuseDelivery(ctx context.Context, id string) error {
	if h == nil {
		return ErrHostClosed
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrHostClosed
	}
	held, ok := h.takeHeldLocked(id)
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrDeliveryNotFound, id)
	}
	h.mu.Unlock()
	return pkgdelivery.RefuseHeld(ctx, id, held.delivery, held.heldAt, h.writeDeliveryState, h.cancelRedrive, h.noteRefusalRecord, h.restoreHeldRecord, assemblyInfo)
}

func (h *Host) restoreHeldRecord(ctx context.Context, id string, d plugin.Delivery, heldAt time.Time, state string) error {
	h.parkHeld(id, d, heldAt)
	return h.writeDeliveryState(ctx, id, d, state, heldAt)
}

func (h *Host) noteRefusalRecord(ctx context.Context, id string, d plugin.Delivery) error {
	if h == nil || h.run == nil {
		return nil
	}
	if _, err := h.run.CommitToSession(ctx, d.Target, pkgdelivery.BuildRefusalFeedbackEvent(id, d, time.Now())); err != nil {
		return fmt.Errorf("tagent: the refusal of the held delivery %s left no fact: %w", id, err)
	}
	return nil
}

func (h *Host) deliveryDurable() durable.FactLog {
	if h == nil {
		return nil
	}
	if h.deliveryLog != nil {
		return h.deliveryLog
	}
	if h.run == nil || h.run.tier == nil {
		return nil
	}
	return ledger.TierFactLog(h.run.tier).In(durable.Framework())
}

func (h *Host) settlementFactOf(ctx context.Context, key event.EventID) (event.Event, bool, error) {
	if h == nil || h.run == nil || key == "" {
		return event.Event{}, false, nil
	}
	var committed func(context.Context, event.EventID) (event.Event, error)
	if h.run.tier != nil {
		committed = h.run.CommittedEvent
	}
	return pkgdelivery.LookupSettlementFact(ctx, key, ErrCommittedFactMissing, h.run.factOf, committed)
}

func (h *Host) settlementStateOf(ctx context.Context, identity string) (deliverySettlement, bool, error) {
	if h == nil || identity == "" {
		return deliverySettlement{}, false, nil
	}
	evt, st, d, heldAt, found, err := pkgdelivery.NewestSettlement(ctx, identity, h.settlementFactOf)
	if err != nil || !found {
		return deliverySettlement{}, false, err
	}
	return deliverySettlement{identity: identity, state: st, fact: evt, delivery: d, heldAt: heldAt}, true, nil
}

func (h *Host) deliverySettledOnChain(ctx context.Context, identity string) (string, bool, error) {
	if h == nil || identity == "" {
		return "", false, nil
	}
	return pkgdelivery.SettledOnChain(ctx, identity, h.settlementFactOf)
}

func (h *Host) deliveryKnown(ctx context.Context, session event.SessionID, identity string) (bool, error) {
	if _, known := h.deliveryStateOf(session, identity); known {
		return true, nil
	}
	_, known, err := h.settlementStateOf(ctx, identity)
	return known, err
}

func (h *Host) deliveryPending(addr event.Address) bool {
	if h == nil {
		return false
	}
	for _, ob := range h.deliveryObligations() {
		if ob.delivery.Target.SessionID != "" && pkgdelivery.OwnedBy(ob.delivery.Target, addr) {
			return true
		}
	}
	return false
}

func (h *Host) writeDeliverySettlement(ctx context.Context, target event.Address, identity, state string, d plugin.Delivery, heldAt time.Time, extra map[string]string) error {
	if h == nil || h.run == nil {
		return nil
	}
	evt, err := pkgdelivery.BuildSettlementEvent(target, identity, state, d, heldAt, extra, time.Now())
	if err != nil {
		return err
	}
	h.run.flight.enterSession(target)
	defer h.run.flight.leaveSession(target)
	if _, held, err := h.settlementFactOf(ctx, evt.Key); err != nil {
		return err
	} else if held {
		h.noteDeliveryState(target.SessionID, identity, state)
		return nil
	}
	if _, err := h.run.CommitToSession(ctx, target, evt); err != nil {
		return fmt.Errorf("tagent: the delivery settlement of %s (%s) did not commit: %w", identity, state, err)
	}
	h.noteDeliveryState(target.SessionID, identity, state)
	return nil
}

func (h *Host) writeDeliveryState(ctx context.Context, identity string, d plugin.Delivery, state string, heldAt time.Time) error {
	return h.writeDeliverySettlement(ctx, d.Target, identity, state, d, heldAt, nil)
}

func (h *Host) holdObligation(ctx context.Context, identity string, d plugin.Delivery, state string) (string, error) {
	if h == nil {
		return "", ErrHostClosed
	}
	heldAt := time.Now()
	id := identity
	if id == "" {
		id = h.mintHeldIdentity()
	}
	if err := h.writeDeliveryState(ctx, id, d, state, heldAt); err != nil {
		return id, err
	}
	h.parkHeld(id, d, heldAt)
	return id, nil
}

func (h *Host) holdDelivery(ctx context.Context, obligation string, d plugin.Delivery, reason, state string) (string, error) {
	if h == nil {
		return "", ErrHostClosed
	}
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	if closed {
		assemblyWarn("tagent: the held delivery to %s was dropped beside a closed host", d.Target.SessionID)
		return "", fmt.Errorf("%w: the held delivery to %s", ErrHostClosed, d.Target.SessionID)
	}
	id, err := h.holdObligation(ctx, obligation, d, state)
	assemblyInfo("tagent: the delivery to %s was held as %s: %s", d.Target.SessionID, state, reason)
	if err != nil {
		return id, fmt.Errorf("tagent: the hold of %s left no record: %w", id, err)
	}
	return id, nil
}

func (h *Host) retireHeadlessDelivery(ctx context.Context, addr event.Address, identity string, d plugin.Delivery) {
	if err := h.writeDeliverySettlement(ctx, addr, identity, deliveryStateHeadlessRetired, d, time.Time{}, nil); err != nil {
		assemblyWarn("tagent: the owed delivery of %s at the headless address %s was not retired: %v", identity, addr.AgentID, err)
		return
	}
	assemblyInfo("tagent: the owed delivery of %s at the headless address %s was retired without a send", identity, addr.AgentID)
}

func (h *Host) settleDelivery(ctx context.Context, identity string, d plugin.Delivery) error {
	if err := h.writeDeliveryState(ctx, identity, d, deliveryStateSent, time.Time{}); err != nil {
		return err
	}
	h.dropHeld(d.Target.SessionID, identity)
	h.cancelRedrive(identity)
	return nil
}

func (h *Host) mintHeldIdentity() string {
	h.mu.Lock()
	h.heldSeq++
	seq := h.heldSeq
	h.mu.Unlock()
	return "delivery-" + strconv.FormatUint(seq, 10)
}

func (h *Host) deliverOne(ctx context.Context, sender MessageSender, d plugin.Delivery) (deliveryOutcome, string) {
	return h.deliverObligation(ctx, "", sender, d)
}

func (h *Host) deliverObligation(ctx context.Context, obligation string, sender MessageSender, d plugin.Delivery) (deliveryOutcome, string) {
	var sendFn func(context.Context, event.Address, string) error
	if sender != nil {
		sendFn = sender.Send
	}
	code, cause := pkgdelivery.ExecuteObligation(ctx, obligation, d, h.deliveryRuler, sender != nil, sendFn, h.holdDelivery, h.scheduleRedrive, h.settleDelivery, assemblyWarn)
	return deliveryOutcome(code), cause
}

func (h *Host) deliverFresh(ctx context.Context, addr event.Address, sender MessageSender, lineage string, turn agent.Turn) {
	if h == nil || h.run == nil {
		return
	}
	deliver := func(callCtx context.Context, id string, d plugin.Delivery) (int, string) {
		out, cause := h.deliverObligation(callCtx, id, sender, d)
		return int(out), cause
	}
	one := func(callCtx context.Context, d plugin.Delivery) { h.deliverOne(callCtx, sender, d) }
	pkgdelivery.DeliverFreshTurn(ctx, addr, lineage, turn, h.run.SessionFacts(addr), h.deliversAt(addr), sender != nil, h.deliveryKnown, h.retireHeadlessDelivery, h.noteFailureNotice, one, h.heldReasonAt, h.claimDelivery, h.releaseDelivery, deliver, assemblyInfo, assemblyWarn, assemblyDebug)
}

func (h *Host) handoffSettledBodies(ctx context.Context, addr event.Address, notice task.Notice) error {
	if h == nil || h.run == nil {
		return nil
	}
	h.mu.Lock()
	restored := h.restoredDelivery
	h.mu.Unlock()
	deliver := func(callCtx context.Context, id string, d plugin.Delivery) (int, string) {
		out, cause := h.deliverObligation(callCtx, id, h.sender, d)
		return int(out), cause
	}
	return pkgdelivery.HandoffSettled(ctx, addr, noticeInvocation(notice), h.run.SessionFacts(addr), h.deliversAt(addr), restored, h.deliveryKnown, h.deliveryStateOf, h.deliverySettledOnChain, h.retireHeadlessDelivery, h.claimDelivery, h.releaseDelivery, deliver, assemblyWarn, assemblyDebug)
}
