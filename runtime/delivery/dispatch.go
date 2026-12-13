// 契约: docs/FACT-VOCABULARY.md#families
package delivery

import (
	"context"
	"errors"
	"fmt"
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
	hasSender bool,
	missingSenderErr error,
	send func(context.Context, event.Address, string) error,
	scheduleRedrive func(context.Context, string, plugin.Delivery),
	settle func(context.Context, string, plugin.Delivery) error,
	restoreHeld func(context.Context, string, plugin.Delivery, time.Time, string) error,
	infof func(string, ...any),
) error {
	if !hasSender || send == nil {
		missing := fmt.Errorf("%w: the held delivery of %s", missingSenderErr, id)
		return errors.Join(missing, restoreHeld(ctx, id, d, heldAt, HeldStateOf(ReasonApproval)))
	}
	if err := send(ctx, d.Target, d.Content); err != nil {
		refused := fmt.Errorf("tagent: the approved delivery of %s was refused: %w", id, err)
		state, definite := FailureStateOf(err)
		if definite && scheduleRedrive != nil {
			scheduleRedrive(ctx, id, d)
		}
		return errors.Join(refused, restoreHeld(ctx, id, d, heldAt, state))
	}
	if err := settle(ctx, id, d); err != nil {
		landed := fmt.Errorf("tagent: the delivery of %s landed but its receipt did not: %w", id, err)
		return errors.Join(landed, restoreHeld(ctx, id, d, heldAt, HeldStateOf(ReasonApproval)))
	}
	if infof != nil {
		infof("tagent: the held delivery of %s was approved and sent", id)
	}
	return nil
}

// RefuseHeld commits a refused settlement and feedback fact for one operator-refused held obligation.
func RefuseHeld(
	ctx context.Context,
	id string,
	d plugin.Delivery,
	heldAt time.Time,
	writeState func(context.Context, string, plugin.Delivery, string, time.Time) error,
	cancelRedrive func(string),
	noteRefusal func(context.Context, string, plugin.Delivery) error,
	restoreHeld func(context.Context, string, plugin.Delivery, time.Time, string) error,
	infof func(string, ...any),
) error {
	if err := writeState(ctx, id, d, StateRefused, heldAt); err != nil {
		unrecorded := fmt.Errorf("tagent: the refusal of the held delivery %s was not recorded: %w", id, err)
		return errors.Join(unrecorded, restoreHeld(ctx, id, d, heldAt, HeldStateOf(ReasonApproval)))
	}
	if cancelRedrive != nil {
		cancelRedrive(id)
	}
	if noteRefusal != nil {
		if err := noteRefusal(ctx, id, d); err != nil {
			return errors.Join(err, restoreHeld(ctx, id, d, heldAt, HeldStateOf(ReasonApproval)))
		}
	}
	if infof != nil {
		infof("tagent: the held delivery of %s was refused", id)
	}
	return nil
}

// ExecuteObligation evaluates policy review, sends d through send, and records hold/retry/settlement receipts.
func ExecuteObligation(
	ctx context.Context,
	obligation string,
	d plugin.Delivery,
	ruler plugin.DeliveryRuler,
	hasSender bool,
	send func(context.Context, event.Address, string) error,
	hold func(context.Context, string, plugin.Delivery, string, string) (string, error),
	scheduleRedrive func(context.Context, string, plugin.Delivery),
	settle func(context.Context, string, plugin.Delivery) error,
	warnf func(string, ...any),
) (int, string) {
	if !hasSender || send == nil {
		return OutcomeRefused, "the host carries no outbound message sender"
	}
	if ruler != nil {
		disposition, err := ruler.Rule(ctx, d)
		switch {
		case err != nil:
			if warnf != nil {
				warnf("tagent: the review of the delivery to %s failed: %v", d.Target.SessionID, err)
			}
			cause := "the delivery review failed: " + err.Error()
			_, holdErr := hold(ctx, obligation, d, cause, HeldStateOf(ReasonApproval))
			return OutcomeHeld, cause + holdRecordNote(holdErr)
		case disposition == plugin.DispositionHold:
			cause := "the review held the delivery"
			_, holdErr := hold(ctx, obligation, d, cause, HeldStateOf(ReasonApproval))
			return OutcomeHeld, cause + holdRecordNote(holdErr)
		case disposition == plugin.DispositionAllow, disposition == plugin.DispositionRecord:
		default:
			if warnf != nil {
				warnf("tagent: the review of the delivery to %s returned %q", d.Target.SessionID, disposition)
			}
			cause := fmt.Sprintf("the delivery review returned %q", disposition)
			_, holdErr := hold(ctx, obligation, d, cause, HeldStateOf(ReasonApproval))
			return OutcomeHeld, cause + holdRecordNote(holdErr)
		}
	}
	if err := send(ctx, d.Target, d.Content); err != nil {
		if warnf != nil {
			warnf("tagent: the host delivery to %s was refused: %v", d.Target.SessionID, err)
		}
		cause := "the channel refused the delivery: " + err.Error()
		state, definite := FailureStateOf(err)
		id, holdErr := hold(ctx, obligation, d, cause, state)
		scheduled := definite && holdErr == nil
		if scheduled && scheduleRedrive != nil {
			scheduleRedrive(ctx, id, d)
		}
		return OutcomeRefused, err.Error() + retryNote(scheduled) + holdRecordNote(holdErr)
	}
	if obligation != "" && settle != nil {
		if err := settle(ctx, obligation, d); err != nil {
			if warnf != nil {
				warnf("tagent: the delivery of %s landed but its receipt did not: %v", obligation, err)
			}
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
	hasSender bool,
	known func(context.Context, event.SessionID, string) (bool, error),
	retireHeadless func(context.Context, event.Address, string, plugin.Delivery),
	noteFailure func(context.Context, event.Address, agent.Turn),
	deliverOne func(context.Context, plugin.Delivery),
	heldReasonAt func(event.Address) (string, bool),
	claim func(string) bool,
	release func(string),
	deliverObligation func(context.Context, string, plugin.Delivery) (int, string),
	infof func(string, ...any),
	warnf func(string, ...any),
	debugf func(string, ...any),
) {
	keys, contents := GeneratedBodies(facts, turn.InvocationID)
	if !deliversAt {
		retireBodies(ctx, addr, lineage, keys, contents, known, retireHeadless, warnf)
		return
	}
	if !hasSender {
		return
	}
	if len(keys) == 0 {
		if turn.Terminal == model.KindFailed {
			if notice := FailureNoticeText(turn.Failure); notice != "" {
				if noteFailure != nil {
					noteFailure(ctx, addr, turn)
				}
				if deliverOne != nil {
					deliverOne(ctx, plugin.Delivery{Content: notice, Lineage: lineage, Target: addr})
				}
				return
			}
			if debugf != nil {
				debugf("tagent: the invocation of %s failed without a recorded cause", addr.SessionID)
			}
			return
		}
		if heldReasonAt != nil {
			if reason, held := heldReasonAt(addr); held {
				if infof != nil {
					infof("tagent: the round of %s ended beside no output; the held obligation is announced (%s)", addr.SessionID, reason)
				}
				if deliverOne != nil {
					deliverOne(ctx, plugin.Delivery{Content: DelayedNoticeText(reason), Lineage: lineage, Target: addr})
				}
			}
		}
		return
	}
	for i, key := range keys {
		identity, ok := FreshObligationID(key)
		if !ok {
			continue
		}
		isKnown, err := known(ctx, addr.SessionID, identity)
		if err != nil {
			if warnf != nil {
				warnf("tagent: the delivery of %s stands unread and is not resent: %v", identity, err)
			}
			continue
		}
		if isKnown {
			continue
		}
		if claim != nil && !claim(identity) {
			continue
		}
		d := plugin.Delivery{Content: contents[i], Lineage: lineage, Target: addr}
		if _, cause := deliverObligation(ctx, identity, d); cause != "" && debugf != nil {
			debugf("tagent: the delivery to %s stands owed: %s", addr.SessionID, cause)
		}
		if release != nil {
			release(identity)
		}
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
	known func(context.Context, event.SessionID, string) (bool, error),
	stateOf func(event.SessionID, string) (string, bool),
	settledOnChain func(context.Context, string) (string, bool, error),
	retireHeadless func(context.Context, event.Address, string, plugin.Delivery),
	claim func(string) bool,
	release func(string),
	deliverObligation func(context.Context, string, plugin.Delivery) (int, string),
	warnf func(string, ...any),
	debugf func(string, ...any),
) error {
	keys, contents := GeneratedBodies(facts, invocation)
	lineage := LineageOf("task")
	if !deliversAt {
		retireBodies(ctx, addr, lineage, keys, contents, known, retireHeadless, warnf)
		return nil
	}
	for i, key := range keys {
		identity, ok := FreshObligationID(key)
		if !ok {
			continue
		}
		state, isKnown := stateOf(addr.SessionID, identity)
		if !isKnown && restoredAccount && settledOnChain != nil {
			_, settled, err := settledOnChain(ctx, identity)
			if err != nil {
				if warnf != nil {
					warnf("tagent: the delivery of %s stands unread and is not sent again: %v", identity, err)
				}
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
		if claim != nil && !claim(identity) {
			continue
		}
		d := plugin.Delivery{Content: contents[i], Lineage: lineage, Target: addr}
		if _, cause := deliverObligation(ctx, identity, d); cause != "" && debugf != nil {
			debugf("tagent: the hand-off delivery to %s stands owed: %s", addr.SessionID, cause)
		}
		if release != nil {
			release(identity)
		}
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
	known func(context.Context, event.SessionID, string) (bool, error),
	retireHeadless func(context.Context, event.Address, string, plugin.Delivery),
	warnf func(string, ...any),
) {
	for i, key := range keys {
		identity, ok := FreshObligationID(key)
		if !ok {
			continue
		}
		if known != nil {
			isKnown, err := known(ctx, addr.SessionID, identity)
			if err != nil {
				if warnf != nil {
					warnf("tagent: the headless delivery of %s stands unread and is not retired: %v", identity, err)
				}
				continue
			}
			if isKnown {
				continue
			}
		}
		if retireHeadless != nil {
			retireHeadless(ctx, addr, identity, plugin.Delivery{Content: contents[i], Lineage: lineage, Target: addr})
		}
	}
}
