// Package delivery dispatches outbound deliveries and records their receipts.
package delivery

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// AcceptTarget resolves a session-only target address against established session bindings or explains refusal.
func AcceptTarget(target event.Address, bindings []event.Address) (event.Address, string) {
	if target.AgentID != "" || target.SessionID == "" {
		return target, ""
	}
	switch len(bindings) {
	case 1:
		target.AgentID = bindings[0].AgentID
		return target, ""
	case 0:
		return target, "no established session address answers it"
	}
	names := make([]string, 0, len(bindings))
	for _, candidate := range bindings {
		names = append(names, string(candidate.AgentID))
	}
	return target, fmt.Sprintf("%d established session addresses (%s) answer it and one owner is required", len(bindings), strings.Join(names, ", "))
}

// ApproveHeld sends one operator-approved held obligation and settles it or restores its held record on failure.
func ApproveHeld(
	ctx context.Context,
	id string,
	d plugin.Delivery,
	heldAt time.Time,
	missingSenderErr error,
	ports interface {
		HasSender() bool
		Send(context.Context, event.Address, string) error
		ScheduleRedrive(context.Context, string, plugin.Delivery)
		Settle(context.Context, string, plugin.Delivery) error
		RestoreHeld(context.Context, string, plugin.Delivery, time.Time, string) error
		Infof(string, ...any)
	},
) error {
	if ports == nil || !ports.HasSender() {
		missing := fmt.Errorf("%w: the held delivery of %s", missingSenderErr, id)
		if ports == nil {
			return missing
		}
		return errors.Join(missing, ports.RestoreHeld(ctx, id, d, heldAt, HeldStateOf(ReasonApproval)))
	}
	if err := ports.Send(ctx, d.Target, d.Content); err != nil {
		refused := fmt.Errorf("tagent: the approved delivery of %s was refused: %w", id, err)
		state, definite := FailureStateOf(err)
		if definite {
			ports.ScheduleRedrive(ctx, id, d)
		}
		return errors.Join(refused, ports.RestoreHeld(ctx, id, d, heldAt, state))
	}
	if err := ports.Settle(ctx, id, d); err != nil {
		landed := fmt.Errorf("tagent: the delivery of %s landed but its receipt did not: %w", id, err)
		return errors.Join(landed, ports.RestoreHeld(ctx, id, d, heldAt, HeldStateOf(ReasonApproval)))
	}
	ports.Infof("tagent: the held delivery of %s was approved and sent", id)
	return nil
}

// RefuseHeld commits a refused settlement and feedback fact for one operator-refused held obligation.
func RefuseHeld(
	ctx context.Context,
	id string,
	d plugin.Delivery,
	heldAt time.Time,
	ports interface {
		WriteState(context.Context, string, plugin.Delivery, string, time.Time) error
		CancelRedrive(string)
		NoteRefusal(context.Context, string, plugin.Delivery) error
		RestoreHeld(context.Context, string, plugin.Delivery, time.Time, string) error
		Infof(string, ...any)
	},
) error {
	if ports == nil {
		return nil
	}
	if err := ports.WriteState(ctx, id, d, StateRefused, heldAt); err != nil {
		unrecorded := fmt.Errorf("tagent: the refusal of the held delivery %s was not recorded: %w", id, err)
		return errors.Join(unrecorded, ports.RestoreHeld(ctx, id, d, heldAt, HeldStateOf(ReasonApproval)))
	}
	ports.CancelRedrive(id)
	if err := ports.NoteRefusal(ctx, id, d); err != nil {
		return errors.Join(err, ports.RestoreHeld(ctx, id, d, heldAt, HeldStateOf(ReasonApproval)))
	}
	ports.Infof("tagent: the held delivery of %s was refused", id)
	return nil
}

// ExecuteObligation evaluates policy review, sends d through ports, and records hold/retry/settlement receipts.
func ExecuteObligation(
	ctx context.Context,
	obligation string,
	d plugin.Delivery,
	ruler plugin.DeliveryRuler,
	ports interface {
		HasSender() bool
		Send(context.Context, event.Address, string) error
		Hold(context.Context, string, plugin.Delivery, string, string) (string, error)
		ScheduleRedrive(context.Context, string, plugin.Delivery)
		Settle(context.Context, string, plugin.Delivery) error
		Warnf(string, ...any)
	},
) (int, string) {
	if ports == nil || !ports.HasSender() {
		return OutcomeRefused, "the host carries no outbound message sender"
	}
	if ruler != nil {
		disposition, err := ruler.Rule(ctx, d)
		switch {
		case err != nil:
			ports.Warnf("tagent: the review of the delivery to %s failed: %v", d.Target.SessionID, err)
			cause := "the delivery review failed: " + err.Error()
			_, holdErr := ports.Hold(ctx, obligation, d, cause, HeldStateOf(ReasonApproval))
			return OutcomeHeld, cause + holdRecordNote(holdErr)
		case disposition == plugin.DispositionHold:
			cause := "the review held the delivery"
			_, holdErr := ports.Hold(ctx, obligation, d, cause, HeldStateOf(ReasonApproval))
			return OutcomeHeld, cause + holdRecordNote(holdErr)
		case disposition == plugin.DispositionAllow, disposition == plugin.DispositionRecord:
		default:
			ports.Warnf("tagent: the review of the delivery to %s returned %q", d.Target.SessionID, disposition)
			cause := fmt.Sprintf("the delivery review returned %q", disposition)
			_, holdErr := ports.Hold(ctx, obligation, d, cause, HeldStateOf(ReasonApproval))
			return OutcomeHeld, cause + holdRecordNote(holdErr)
		}
	}
	if err := ports.Send(ctx, d.Target, d.Content); err != nil {
		ports.Warnf("tagent: the host delivery to %s was refused: %v", d.Target.SessionID, err)
		cause := "the channel refused the delivery: " + err.Error()
		state, definite := FailureStateOf(err)
		id, holdErr := ports.Hold(ctx, obligation, d, cause, state)
		scheduled := definite && holdErr == nil
		if scheduled {
			ports.ScheduleRedrive(ctx, id, d)
		}
		return OutcomeRefused, err.Error() + retryNote(scheduled) + holdRecordNote(holdErr)
	}
	if obligation != "" {
		if err := ports.Settle(ctx, obligation, d); err != nil {
			ports.Warnf("tagent: the delivery of %s landed but its receipt did not: %v", obligation, err)
			return OutcomeSent, sentRecordNote(err)
		}
	}
	return OutcomeSent, ""
}

// retryNote formats the status suffix appended when automatic redelivery is scheduled.
func retryNote(scheduled bool) string {
	if !scheduled {
		return ""
	}
	return "; the delivery is being redelivered"
}

// sentRecordNote formats the status message returned when outbound delivery succeeded without a durable receipt.
func sentRecordNote(err error) string {
	if err == nil {
		return ""
	}
	return "the delivery landed but its receipt did not: " + err.Error()
}

// holdRecordNote formats the error suffix appended when persisting a held obligation fails.
func holdRecordNote(err error) string {
	if err == nil {
		return ""
	}
	return "; " + err.Error()
}

// DeliverFreshTurn dispatches newly generated assistant bodies, headless retirements, failure notices, or delayed notices.
func DeliverFreshTurn(
	ctx context.Context,
	addr event.Address,
	lineage string,
	turn agent.Turn,
	facts []event.Event,
	deliversAt bool,
	ports interface {
		HasSender() bool
		Known(context.Context, event.SessionID, string) (bool, error)
		RetireHeadless(context.Context, event.Address, string, plugin.Delivery)
		NoteFailure(context.Context, event.Address, agent.Turn)
		DeliverOne(context.Context, plugin.Delivery)
		HeldReasonAt(event.Address) (string, bool)
		Claim(string) bool
		Release(string)
		DeliverObligation(context.Context, string, plugin.Delivery) (int, string)
		Infof(string, ...any)
		Warnf(string, ...any)
		Debugf(string, ...any)
	},
) {
	if ports == nil {
		return
	}
	keys, contents := GeneratedBodies(facts, turn.InvocationID)
	if !deliversAt {
		retireBodies(ctx, addr, lineage, keys, contents, ports)
		return
	}
	if !ports.HasSender() {
		return
	}
	if len(keys) == 0 {
		if turn.Terminal == model.KindFailed {
			if notice := FailureNoticeText(turn.Failure); notice != "" {
				ports.NoteFailure(ctx, addr, turn)
				ports.DeliverOne(ctx, plugin.Delivery{Content: notice, Lineage: lineage, Target: addr})
				return
			}
			ports.Debugf("tagent: the invocation of %s failed without a recorded cause", addr.SessionID)
			return
		}
		if reason, held := ports.HeldReasonAt(addr); held {
			ports.Infof("tagent: the round of %s ended beside no output; the held obligation is announced (%s)", addr.SessionID, reason)
			ports.DeliverOne(ctx, plugin.Delivery{Content: DelayedNoticeText(reason), Lineage: lineage, Target: addr})
		}
		return
	}
	for i, key := range keys {
		identity, ok := FreshObligationID(key)
		if !ok {
			continue
		}
		isKnown, err := ports.Known(ctx, addr.SessionID, identity)
		if err != nil {
			ports.Warnf("tagent: the delivery of %s stands unread and is not resent: %v", identity, err)
			continue
		}
		if isKnown {
			continue
		}
		if !ports.Claim(identity) {
			continue
		}
		d := plugin.Delivery{Content: contents[i], Lineage: lineage, Target: addr}
		if _, cause := ports.DeliverObligation(ctx, identity, d); cause != "" {
			ports.Debugf("tagent: the delivery to %s stands owed: %s", addr.SessionID, cause)
		}
		ports.Release(identity)
	}
}

// HandoffSettled dispatches or retires settled background task bodies for invocation.
func HandoffSettled(
	ctx context.Context,
	addr event.Address,
	invocation event.InvocationID,
	facts []event.Event,
	deliversAt bool,
	restoredAccount bool,
	ports interface {
		Known(context.Context, event.SessionID, string) (bool, error)
		StateOf(event.SessionID, string) (string, bool)
		SettledOnChain(context.Context, string) (string, bool, error)
		RetireHeadless(context.Context, event.Address, string, plugin.Delivery)
		Claim(string) bool
		Release(string)
		DeliverObligation(context.Context, string, plugin.Delivery) (int, string)
		Warnf(string, ...any)
		Debugf(string, ...any)
	},
) error {
	if ports == nil {
		return nil
	}
	keys, contents := GeneratedBodies(facts, invocation)
	lineage := LineageOf("task")
	if !deliversAt {
		retireBodies(ctx, addr, lineage, keys, contents, ports)
		return nil
	}
	for i, key := range keys {
		identity, ok := FreshObligationID(key)
		if !ok {
			continue
		}
		state, isKnown := ports.StateOf(addr.SessionID, identity)
		if !isKnown && restoredAccount {
			_, settled, err := ports.SettledOnChain(ctx, identity)
			if err != nil {
				ports.Warnf("tagent: the delivery of %s stands unread and is not sent again: %v", identity, err)
				continue
			}
			if settled {
				continue
			}
		}
		if isKnown && StateSettled(state) {
			continue
		}
		if isKnown && StateUnsettled(state) && state != StateOwed {
			continue
		}
		if !ports.Claim(identity) {
			continue
		}
		d := plugin.Delivery{Content: contents[i], Lineage: lineage, Target: addr}
		if _, cause := ports.DeliverObligation(ctx, identity, d); cause != "" {
			ports.Debugf("tagent: the hand-off delivery to %s stands owed: %s", addr.SessionID, cause)
		}
		ports.Release(identity)
	}
	return nil
}

// retireBodies records headless-retired settlements for unknown assistant bodies generated on non-delivering addresses.
func retireBodies(
	ctx context.Context,
	addr event.Address,
	lineage string,
	keys []event.EventID,
	contents []string,
	ports interface {
		Known(context.Context, event.SessionID, string) (bool, error)
		RetireHeadless(context.Context, event.Address, string, plugin.Delivery)
		Warnf(string, ...any)
	},
) {
	for i, key := range keys {
		identity, ok := FreshObligationID(key)
		if !ok {
			continue
		}
		isKnown, err := ports.Known(ctx, addr.SessionID, identity)
		if err != nil {
			ports.Warnf("tagent: the headless delivery of %s stands unread and is not retired: %v", identity, err)
			continue
		}
		if isKnown {
			continue
		}
		ports.RetireHeadless(ctx, addr, identity, plugin.Delivery{Content: contents[i], Lineage: lineage, Target: addr})
	}
}

type senderPort = interface {
	Send(context.Context, event.Address, string) error
}

// HeldDeliveries returns all currently parked obligations ordered by identity.
func (h *host) HeldDeliveries() []HeldDelivery {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	held := make([]HeldDelivery, 0)
	for _, acc := range h.accounts {
		for _, entry := range acc.held {
			held = append(held, HeldDelivery{ID: entry.id, Delivery: entry.delivery, HeldAt: entry.heldAt})
		}
	}
	h.mu.Unlock()
	sort.Slice(held, func(i, j int) bool { return held[i].ID < held[j].ID })
	return held
}

// PendingAt reports whether any unsettled obligation targets addr.
func (h *host) PendingAt(addr event.Address) bool {
	if h == nil {
		return false
	}
	var pending bool
	h.Obligations(func(_ string, _ string, d plugin.Delivery, _ time.Time) {
		if !pending && d.Target.SessionID != "" && OwnedBy(d.Target, addr) {
			pending = true
		}
	})
	return pending
}

// Approve dispatches one held obligation through sender and settles or restores it.
func (h *host) Approve(ctx context.Context, id string, sender senderPort) error {
	held, ok := h.takeHeld(id)
	if !ok {
		return fmt.Errorf("%w: %s", ErrDeliveryNotFound, id)
	}
	h.syncMirror()
	return ApproveHeld(ctx, id, held.delivery, held.heldAt, h.ports.MissingSenderErr(), senderHostPort{hostPort: hostPort{h: h}, sender: sender})
}

// Refuse settles one held obligation as refused and records a refusal feedback fact.
func (h *host) Refuse(ctx context.Context, id string) error {
	held, ok := h.takeHeld(id)
	if !ok {
		return fmt.Errorf("%w: %s", ErrDeliveryNotFound, id)
	}
	h.syncMirror()
	return RefuseHeld(ctx, id, held.delivery, held.heldAt, hostPort{h: h})
}

// DeliverObligation evaluates policy review, sends d through sender, and records settlement or hold receipts.
func (h *host) DeliverObligation(ctx context.Context, obligation string, sender senderPort, d plugin.Delivery) (int, string) {
	var ruler plugin.DeliveryRuler
	if h.ports != nil {
		ruler = h.ports.Ruler()
	}
	return ExecuteObligation(ctx, obligation, d, ruler, senderHostPort{hostPort: hostPort{h: h}, sender: sender})
}

// DeliverFresh dispatches newly generated assistant bodies, headless retirements, failure notices, or delayed notices.
func (h *host) DeliverFresh(ctx context.Context, addr event.Address, lineage string, turn agent.Turn, sender senderPort) {
	DeliverFreshTurn(ctx, addr, lineage, turn, h.ports.SessionFacts(addr), h.ports.DeliversAt(addr), senderHostPort{hostPort: hostPort{h: h}, sender: sender})
}

// HandoffSettled dispatches or retires settled background task bodies for invocation.
func (h *host) HandoffSettled(ctx context.Context, addr event.Address, invocation event.InvocationID) error {
	h.mu.Lock()
	restored := h.restored
	h.mu.Unlock()
	return HandoffSettled(ctx, addr, invocation, h.ports.SessionFacts(addr), h.ports.DeliversAt(addr), restored, hostPort{h: h})
}

func (h *host) noteRefusalRecord(ctx context.Context, id string, d plugin.Delivery) error {
	if _, err := h.ports.CommitToSession(ctx, d.Target, BuildRefusalFeedbackEvent(id, d, time.Now())); err != nil {
		return fmt.Errorf("tagent: the refusal of the held delivery %s left no fact: %w", id, err)
	}
	return nil
}

func (h *host) noteFailureNotice(ctx context.Context, addr event.Address, turn agent.Turn) {
	if _, err := h.ports.CommitToSession(ctx, addr, BuildFailureFeedbackEvent(turn, h.ports.SummaryMaxRunes(), time.Now())); err != nil {
		h.ports.Warnf("tagent: the failure notice of %s left no fact: %v", addr.SessionID, err)
	}
}

// NoteDeliveryState records state for identity in session and clears any redundant declared entry.
func (h *host) NoteDeliveryState(session event.SessionID, identity, state string) {
	if h == nil || identity == "" {
		return
	}
	h.mu.Lock()
	acc := h.accountLocked(session, true)
	if acc.states == nil {
		acc.states = map[string]string{}
	}
	acc.states[identity] = state
	delete(acc.declared, identity)
	h.rev++
	h.mu.Unlock()
	h.syncMirror()
}

// ParkHeld stores one held delivery onto the session account unless already parked.
func (h *host) ParkHeld(identity string, d plugin.Delivery, heldAt time.Time) {
	if h == nil || identity == "" {
		return
	}
	h.mu.Lock()
	acc := h.accountLocked(d.Target.SessionID, true)
	if acc.held == nil {
		acc.held = map[string]*heldEntry{}
	}
	if _, held := acc.held[identity]; held {
		h.mu.Unlock()
		return
	}
	if heldAt.IsZero() {
		heldAt = time.Now()
	}
	acc.held[identity] = &heldEntry{id: identity, delivery: d, heldAt: heldAt}
	h.rev++
	h.mu.Unlock()
	h.syncMirror()
}
