// 契约: docs/FACT-VOCABULARY.md#families
package delivery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// retiredRecord is the prior KV record decoded during one-way delivery migration.
type retiredRecord struct {
	ID      string        `json:"id"`
	Content string        `json:"content"`
	Lineage string        `json:"lineage"`
	Target  event.Address `json:"target"`
	Status  string        `json:"status"`
	HeldAt  time.Time     `json:"held_at"`
}

// SettlementStateOfRetired maps a prior KV delivery record status to its live settlement state.
func SettlementStateOfRetired(status string) (string, bool) {
	switch status {
	case RetiredStatusOwed:
		return StateOwed, true
	case RetiredStatusHeld:
		return HeldStateOf(ReasonApproval), true
	case RetiredStatusRetry:
		return HeldStateOf(ReasonRetryExhausted), true
	case RetiredStatusSent:
		return StateSent, true
	case RetiredStatusRefused:
		return StateRefused, true
	case RetiredStatusHeadless:
		return StateHeadlessRetired, true
	default:
		return "", false
	}
}

// BuildSettlementEvent constructs a committed delivery.settlement fact for target.
func BuildSettlementEvent(
	target event.Address,
	identity, state string,
	d plugin.Delivery,
	heldAt time.Time,
	extra map[string]string,
	now time.Time,
) (event.Event, error) {
	if identity == "" {
		return event.Event{}, errors.New("tagent: the delivery settlement names no identity")
	}
	if now.IsZero() {
		now = time.Now()
	}
	meta := map[string]string{
		event.MetaKeyEventSummary:  SettlementSummary,
		event.MetaKeyTriggerSource: "host",
		MetaIdentity:               identity,
		MetaState:                  state,
		MetaTargetAgent:            string(d.Target.AgentID),
		MetaTargetSession:          string(d.Target.SessionID),
		MetaLineage:                d.Lineage,
	}
	if reason, held := HeldReasonOf(state); held {
		meta[MetaReason] = reason
	}
	if !heldAt.IsZero() {
		meta[MetaHeldAt] = heldAt.UTC().Format(time.RFC3339Nano)
	}
	if StateKeepsBody(state) && d.Content != "" {
		meta[MetaBody] = d.Content
	}
	for name, value := range extra {
		meta[name] = value
	}
	return event.Event{
		Key:       SettlementKey(identity, state),
		Type:      SettlementType,
		Timestamp: now,
		Message: model.Message{
			Role:    model.RoleUser,
			Content: SettlementLine(identity, state, d),
		},
		Meta:   meta,
		Owner:  target,
		Source: target,
		Target: target,
	}, nil
}

// BuildRetryAttemptEvent constructs the settlement fact recording one automatic retry attempt.
func BuildRetryAttemptEvent(target event.Address, identity string, attempt int, d plugin.Delivery, now time.Time) event.Event {
	if now.IsZero() {
		now = time.Now()
	}
	state := RetryState(attempt)
	return event.Event{
		Key:       SettlementKey(identity, state),
		Type:      SettlementType,
		Timestamp: now,
		Message: model.Message{
			Role:    model.RoleUser,
			Content: fmt.Sprintf("delivery retry %d: %s (%d bytes)", attempt, identity, len(d.Content)),
		},
		Meta: map[string]string{
			event.MetaKeyEventSummary:  SettlementSummary,
			event.MetaKeyTriggerSource: "host",
			MetaIdentity:               identity,
			MetaState:                  state,
			MetaTargetAgent:            string(d.Target.AgentID),
			MetaTargetSession:          string(d.Target.SessionID),
		},
		Owner:  target,
		Source: target,
		Target: target,
	}
}

// BuildRefusalFeedbackEvent constructs the session feedback fact recorded when an operator refuses a held delivery.
func BuildRefusalFeedbackEvent(id string, d plugin.Delivery, now time.Time) event.Event {
	if now.IsZero() {
		now = time.Now()
	}
	return event.Event{
		Type:      event.TypeFeedback,
		Timestamp: now,
		Meta: map[string]string{
			event.MetaKeyTriggerSource:          "host",
			event.MetaKeyEventSummary:           "delivery refused",
			event.MetaPrefix + "delivery_id":    id,
			event.MetaPrefix + "lineage":        d.Lineage,
			event.MetaPrefix + "target_agent":   string(d.Target.AgentID),
			event.MetaPrefix + "target_session": string(d.Target.SessionID),
			event.MetaPrefix + "content_bytes":  strconv.Itoa(len(d.Content)),
		},
	}
}

// BuildFailureFeedbackEvent constructs the session feedback fact recorded for a failed turn with no output.
func BuildFailureFeedbackEvent(turn agent.Turn, maxSummaryRunes int, now time.Time) event.Event {
	if now.IsZero() {
		now = time.Now()
	}
	return event.Event{
		Type:      event.TypeFeedback,
		Timestamp: now,
		Meta: map[string]string{
			event.MetaKeyTriggerSource:          "host",
			event.MetaKeyEventSummary:           FailureNoticeSummaryOf(turn.Failure, maxSummaryRunes),
			event.MetaPrefix + "terminal":       turn.Terminal.String(),
			event.MetaPrefix + "failure_reason": turn.Failure,
		},
		InvocationID: turn.InvocationID,
	}
}

// FailureNoticeSummaryOf formats a single-line bounded event summary for a turn failure cause.
func FailureNoticeSummaryOf(cause string, maxRunes int) string {
	line := cause
	if at := strings.IndexByte(line, '\n'); at >= 0 {
		line = line[:at]
	}
	line = strings.TrimSpace(line)
	summary := FailureNoticeSummary
	if line != "" {
		summary += ": " + line
	}
	if maxRunes <= 0 {
		return summary
	}
	runes := []rune(summary)
	if len(runes) <= maxRunes {
		return summary
	}
	return string(runes[:maxRunes]) + "…"
}

// DelayedNoticeText returns the user-facing delay notice matching a hold reason.
func DelayedNoticeText(reason string) string {
	if reason == ReasonRetrying {
		return DelayedNoticeRetrying
	}
	return DelayedNoticeManual
}

// FailureNoticeText trims and bounds a turn failure cause to FailureNoticeMaxBytes on a UTF-8 boundary.
func FailureNoticeText(cause string) string {
	text := strings.TrimSpace(cause)
	if text == "" || len(text) <= FailureNoticeMaxBytes {
		return text
	}
	cut := FailureNoticeMaxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return strings.TrimSpace(text[:cut]) + FailureNoticeTruncated
}

// LineageOf normalizes triggerSource into a non-empty delivery lineage label.
func LineageOf(triggerSource string) string {
	if stamp := strings.TrimSpace(triggerSource); stamp != "" {
		return stamp
	}
	return "user"
}

// FailureStateOf classifies an outbound send error into its held state token and whether automatic retry applies.
func FailureStateOf(err error) (string, bool) {
	if err == nil {
		return HeldStateOf(ReasonUnknown), false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && !netErr.Timeout() {
		return HeldStateOf(ReasonRetrying), true
	}
	return HeldStateOf(ReasonUnknown), false
}

// LookupSettlementFact resolves key from live memory first and falls back to committed storage.
func LookupSettlementFact(
	ctx context.Context,
	key event.EventID,
	missingErr error,
	live func(event.EventID) (event.Event, bool),
	committed func(context.Context, event.EventID) (event.Event, error),
) (event.Event, bool, error) {
	if key == "" {
		return event.Event{}, false, nil
	}
	if live != nil {
		if evt, held := live(key); held {
			return evt, true, nil
		}
	}
	if committed == nil {
		return event.Event{}, false, nil
	}
	restored, err := committed(ctx, key)
	if err != nil {
		if missingErr != nil && errors.Is(err, missingErr) {
			return event.Event{}, false, nil
		}
		return event.Event{}, false, fmt.Errorf("tagent: the settlement fact %s could not be read: %w", key, err)
	}
	return restored, true, nil
}

// NewestSettlement scans all candidate settlement states of identity and returns the newest committed settlement.
func NewestSettlement(
	ctx context.Context,
	identity string,
	lookup func(context.Context, event.EventID) (event.Event, bool, error),
) (event.Event, string, plugin.Delivery, time.Time, bool, error) {
	if identity == "" || lookup == nil {
		return event.Event{}, "", plugin.Delivery{}, time.Time{}, false, nil
	}
	var newestEvt event.Event
	var newestState string
	var newestDelivery plugin.Delivery
	var newestHeldAt time.Time
	found := false
	for _, state := range SettlementStates() {
		evt, held, err := lookup(ctx, SettlementKey(identity, state))
		if err != nil {
			return event.Event{}, "", plugin.Delivery{}, time.Time{}, false, err
		}
		if !held {
			continue
		}
		_, parsedState, d, heldAt, ok := ParseSettlement(evt)
		if !ok {
			continue
		}
		if !found || evt.Timestamp.After(newestEvt.Timestamp) {
			newestEvt = evt
			newestState = parsedState
			newestDelivery = d
			newestHeldAt = heldAt
			found = true
		}
	}
	return newestEvt, newestState, newestDelivery, newestHeldAt, found, nil
}

// SettledOnChain checks whether identity already holds a terminal settlement fact on the chain.
func SettledOnChain(
	ctx context.Context,
	identity string,
	lookup func(context.Context, event.EventID) (event.Event, bool, error),
) (string, bool, error) {
	if identity == "" || lookup == nil {
		return "", false, nil
	}
	for _, state := range []string{StateSent, StateRefused, StateHeadlessRetired} {
		evt, held, err := lookup(ctx, SettlementKey(identity, state))
		if err != nil {
			return "", false, err
		}
		if !held {
			continue
		}
		if _, _, _, _, ok := ParseSettlement(evt); !ok {
			continue
		}
		return state, true, nil
	}
	return "", false, nil
}

// RecordedRetryAttempt finds the highest recorded retry attempt index for identity below RetryLimit.
func RecordedRetryAttempt(
	ctx context.Context,
	identity string,
	lookup func(context.Context, event.EventID) (event.Event, bool, error),
) (int, error) {
	highest := 0
	if lookup == nil {
		return 0, nil
	}
	for attempt := 0; attempt < RetryLimit; attempt++ {
		_, held, err := lookup(ctx, SettlementKey(identity, RetryState(attempt)))
		if err != nil {
			return 0, err
		}
		if held {
			highest = attempt
		}
	}
	return highest, nil
}

// SettlementFactOf looks up a delivery settlement fact in live memory or committed storage.
func (h *host) SettlementFactOf(ctx context.Context, key event.EventID) (event.Event, bool, error) {
	if h == nil || h.ports == nil || key == "" {
		return event.Event{}, false, nil
	}
	return LookupSettlementFact(ctx, key, h.ports.MissingFactErr(), h.ports.LookupLiveFact, h.ports.LookupCommitted)
}

func (h *host) settlementFactInSession(ctx context.Context, target event.Address, key event.EventID) (event.Event, bool, error) {
	if h == nil || h.ports == nil || key == "" {
		return event.Event{}, false, nil
	}
	if !target.IsComplete() {
		return h.SettlementFactOf(ctx, key)
	}
	if evt, held := h.ports.LookupLiveFact(key); held {
		return evt, true, nil
	}
	evt, found, err := h.ports.LookupInSession(ctx, target, key)
	if err != nil {
		return event.Event{}, false, err
	}
	if found {
		return evt, true, nil
	}
	return h.SettlementFactOf(ctx, key)
}

// SettlementStateOf resolves the newest committed settlement state for identity.
func (h *host) SettlementStateOf(ctx context.Context, identity string) (event.Event, string, plugin.Delivery, time.Time, bool, error) {
	if h == nil || identity == "" {
		return event.Event{}, "", plugin.Delivery{}, time.Time{}, false, nil
	}
	return NewestSettlement(ctx, identity, h.SettlementFactOf)
}

// SettledOnChain reports whether identity holds a terminal settlement fact on the ledger.
func (h *host) SettledOnChain(ctx context.Context, identity string) (string, bool, error) {
	if h == nil || identity == "" {
		return "", false, nil
	}
	return SettledOnChain(ctx, identity, h.SettlementFactOf)
}

// DeliveryKnown reports whether identity is known in memory or committed settlement storage.
func (h *host) DeliveryKnown(ctx context.Context, session event.SessionID, identity string) (bool, error) {
	if _, known := h.StateOf(session, identity); known {
		return true, nil
	}
	_, _, _, _, known, err := h.SettlementStateOf(ctx, identity)
	return known, err
}

// WriteDeliverySettlement commits a settlement event unless that exact transition key already exists.
func (h *host) WriteDeliverySettlement(ctx context.Context, target event.Address, identity, state string, d plugin.Delivery, heldAt time.Time, extra map[string]string) error {
	if h == nil || h.ports == nil {
		return nil
	}
	evt, err := BuildSettlementEvent(target, identity, state, d, heldAt, extra, time.Now())
	if err != nil {
		return err
	}
	h.ports.EnterSessionFence(target)
	defer h.ports.LeaveSessionFence(target)
	if _, held, err := h.SettlementFactOf(ctx, evt.Key); err != nil {
		return err
	} else if held {
		h.NoteDeliveryState(target.SessionID, identity, state)
		return nil
	}
	if _, err := h.ports.CommitToSession(ctx, target, evt); err != nil {
		return fmt.Errorf("tagent: the delivery settlement of %s (%s) did not commit: %w", identity, state, err)
	}
	h.NoteDeliveryState(target.SessionID, identity, state)
	return nil
}

func (h *host) writeDeliveryState(ctx context.Context, identity string, d plugin.Delivery, state string, heldAt time.Time) error {
	return h.WriteDeliverySettlement(ctx, d.Target, identity, state, d, heldAt, nil)
}

// HoldObligation mints an identity when empty, writes a held settlement record, and parks the delivery.
func (h *host) HoldObligation(ctx context.Context, obligation string, d plugin.Delivery, state string) (string, error) {
	if h == nil || h.ports == nil {
		return "", nil
	}
	heldAt := time.Now()
	id := obligation
	if id == "" {
		id = h.MintHeldIdentity()
	}
	if err := h.writeDeliveryState(ctx, id, d, state, heldAt); err != nil {
		return id, err
	}
	h.ParkHeld(id, d, heldAt)
	return id, nil
}

func (h *host) holdDelivery(ctx context.Context, obligation string, d plugin.Delivery, reason, state string) (string, error) {
	if h == nil || h.ports == nil {
		return "", nil
	}
	if h.ports.Closed() {
		h.ports.Warnf("tagent: the held delivery to %s was dropped beside a closed host", d.Target.SessionID)
		return "", fmt.Errorf("%w: the held delivery to %s", h.ports.ClosedErr(), d.Target.SessionID)
	}
	id, err := h.HoldObligation(ctx, obligation, d, state)
	h.ports.Infof("tagent: the delivery to %s was held as %s: %s", d.Target.SessionID, state, reason)
	if err != nil {
		return id, fmt.Errorf("tagent: the hold of %s left no record: %w", id, err)
	}
	return id, nil
}

func (h *host) retireHeadlessDelivery(ctx context.Context, addr event.Address, identity string, d plugin.Delivery) {
	if err := h.WriteDeliverySettlement(ctx, addr, identity, StateHeadlessRetired, d, time.Time{}, nil); err != nil {
		h.ports.Warnf("tagent: the owed delivery of %s at the headless address %s was not retired: %v", identity, addr.AgentID, err)
		return
	}
	h.ports.Infof("tagent: the owed delivery of %s at the headless address %s was retired without a send", identity, addr.AgentID)
}

func (h *host) settleDelivery(ctx context.Context, identity string, d plugin.Delivery) error {
	if err := h.writeDeliveryState(ctx, identity, d, StateSent, time.Time{}); err != nil {
		return err
	}
	h.DropHeld(d.Target.SessionID, identity)
	h.CancelRetry(identity)
	return nil
}

func (h *host) restoreHeldRecord(ctx context.Context, id string, d plugin.Delivery, heldAt time.Time, state string) error {
	h.ParkHeld(id, d, heldAt)
	return h.writeDeliveryState(ctx, id, d, state, heldAt)
}
