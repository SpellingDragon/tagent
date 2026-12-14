// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
// 契约: docs/FACT-VOCABULARY.md#families
package assembly

import (
	"context"
	"fmt"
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

// HeldDeliveries returns all currently parked obligations ordered by identity.
func (h *Host) HeldDeliveries() []HeldDelivery {
	if h == nil {
		return nil
	}
	return h.deliveryHost().HeldDeliveries()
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
	sender := h.sender
	h.mu.Unlock()
	var sendPort interface {
		Send(context.Context, event.Address, string) error
	}
	if sender != nil {
		sendPort = sender
	}
	return h.deliveryHost().Approve(ctx, id, sendPort)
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
	h.mu.Unlock()
	return h.deliveryHost().Refuse(ctx, id)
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
	return h.deliveryHost().SettlementFactOf(ctx, key)
}

func (h *Host) settlementStateOf(ctx context.Context, identity string) (deliverySettlement, bool, error) {
	if h == nil || identity == "" {
		return deliverySettlement{}, false, nil
	}
	evt, st, d, heldAt, found, err := h.deliveryHost().SettlementStateOf(ctx, identity)
	if err != nil || !found {
		return deliverySettlement{}, false, err
	}
	return deliverySettlement{identity: identity, state: st, fact: evt, delivery: d, heldAt: heldAt}, true, nil
}

func (h *Host) deliverySettledOnChain(ctx context.Context, identity string) (string, bool, error) {
	if h == nil || identity == "" {
		return "", false, nil
	}
	return h.deliveryHost().SettledOnChain(ctx, identity)
}

func (h *Host) deliveryKnown(ctx context.Context, session event.SessionID, identity string) (bool, error) {
	if h == nil {
		return false, nil
	}
	return h.deliveryHost().DeliveryKnown(ctx, session, identity)
}

func (h *Host) deliveryPending(addr event.Address) bool {
	if h == nil {
		return false
	}
	return h.deliveryHost().PendingAt(addr)
}

func (h *Host) writeDeliverySettlement(ctx context.Context, target event.Address, identity, state string, d plugin.Delivery, heldAt time.Time, extra map[string]string) error {
	if h == nil || h.run == nil {
		return nil
	}
	return h.deliveryHost().WriteDeliverySettlement(ctx, target, identity, state, d, heldAt, extra)
}

func (h *Host) writeDeliveryState(ctx context.Context, identity string, d plugin.Delivery, state string, heldAt time.Time) error {
	return h.writeDeliverySettlement(ctx, d.Target, identity, state, d, heldAt, nil)
}

func (h *Host) holdObligation(ctx context.Context, identity string, d plugin.Delivery, state string) (string, error) {
	if h == nil {
		return "", ErrHostClosed
	}
	return h.deliveryHost().HoldObligation(ctx, identity, d, state)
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

func (h *Host) mintHeldIdentity() string {
	return h.deliveryHost().MintHeldIdentity()
}

func (h *Host) deliverOne(ctx context.Context, sender MessageSender, d plugin.Delivery) (deliveryOutcome, string) {
	return h.deliverObligation(ctx, "", sender, d)
}

type hostDeliveryJudger struct {
	host *Host
}

func (j hostDeliveryJudger) Rule(ctx context.Context, d plugin.Delivery) (plugin.Disposition, error) {
	recorded := false
	if j.host != nil && j.host.run != nil {
		agentID := d.Target.AgentID
		if agentID == "" {
			agentID = j.host.entry
		}
		pipeline, err := j.host.run.factPipeline(agentID)
		if err != nil && agentID != j.host.entry && j.host.entry != "" {
			pipeline, err = j.host.run.factPipeline(j.host.entry)
		}
		if err == nil {
			disp, ruleErr := pipeline.JudgeDelivery(ctx, d)
			if ruleErr != nil || (disp != plugin.DispositionAllow && disp != plugin.DispositionRecord) {
				return disp, ruleErr
			}
			if disp == plugin.DispositionRecord {
				recorded = true
			}
		}
	}
	if j.host != nil && j.host.deliveryRuler != nil {
		disp, err := j.host.deliveryRuler.Rule(ctx, d)
		if err != nil || (disp != plugin.DispositionAllow && disp != plugin.DispositionRecord) {
			return disp, err
		}
		if disp == plugin.DispositionRecord {
			recorded = true
		}
	}
	if recorded {
		return plugin.DispositionRecord, nil
	}
	return plugin.DispositionAllow, nil
}

func (h *Host) deliverObligation(ctx context.Context, obligation string, sender MessageSender, d plugin.Delivery) (deliveryOutcome, string) {
	if h == nil {
		return deliveryHeld, ""
	}
	var sendPort interface {
		Send(context.Context, event.Address, string) error
	}
	if sender != nil {
		sendPort = sender
	}
	code, cause := h.deliveryHost().DeliverObligation(ctx, obligation, sendPort, d)
	return deliveryOutcome(code), cause
}

func (h *Host) deliverFresh(ctx context.Context, addr event.Address, sender MessageSender, lineage string, turn agent.Turn) {
	if h == nil || h.run == nil {
		return
	}
	var sendPort interface {
		Send(context.Context, event.Address, string) error
	}
	if sender != nil {
		sendPort = sender
	}
	h.deliveryHost().DeliverFresh(ctx, addr, lineage, turn, sendPort)
}

func (h *Host) handoffSettledBodies(ctx context.Context, addr event.Address, notice task.Notice) error {
	if h == nil || h.run == nil {
		return nil
	}
	return h.deliveryHost().HandoffSettled(ctx, addr, noticeInvocation(notice))
}
