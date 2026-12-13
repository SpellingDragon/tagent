// 契约: docs/FACT-VOCABULARY.md#families
package delivery

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// ReplayPastCut folds committed delivery facts past each chain's cut and returns observed retry attempt high-water marks.
func ReplayPastCut(
	ctx context.Context,
	seedAttempts map[string]int,
	partitions []int,
	walk func(context.Context, string, func(ledger.StoredEvent) error) error,
	reduce func(context.Context, event.Event) error,
) (map[string]int, error) {
	attempts := make(map[string]int, len(seedAttempts))
	for id, count := range seedAttempts {
		if id != "" {
			attempts[id] = count
		}
	}
	if walk == nil {
		return attempts, nil
	}
	allowed := make(map[int]bool, len(partitions))
	for _, partition := range partitions {
		allowed[partition] = true
	}
	err := walk(ctx, CheckpointSliceName, func(stored ledger.StoredEvent) error {
		if !allowed[stored.PartitionID] {
			return nil
		}
		body, err := memory.DecodeEventBody(stored.Body)
		if err != nil {
			return fmt.Errorf("tagent: replay the committed delivery fact %s: %w", stored.Key, err)
		}
		evt := body.Event()
		evt.Key = stored.Key
		if identity, attempt, retried := RetryAttemptOf(evt); retried {
			if attempt > attempts[identity] {
				attempts[identity] = attempt
			}
			return nil
		}
		if reduce != nil {
			return reduce(ctx, evt)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return attempts, nil
}

// RestoreSingleObligation reconciles one unsettled obligation recovered during restart.
func RestoreSingleObligation(
	ctx context.Context,
	identity, state string,
	d plugin.Delivery,
	heldAt, factTime time.Time,
	entryAgent event.AgentID,
	hasSender bool,
	dropHeld func(event.SessionID, string),
	noteState func(event.SessionID, string, string),
	parkHeld func(string, plugin.Delivery, time.Time),
	retireHeadless func(context.Context, event.Address, string, plugin.Delivery),
	claim func(string) bool,
	release func(string),
	deliverObligation func(context.Context, string, plugin.Delivery) (int, string),
	infof func(string, ...any),
	warnf func(string, ...any),
) error {
	session := d.Target.SessionID
	if StateSettled(state) {
		if dropHeld != nil {
			dropHeld(session, identity)
		}
		if noteState != nil {
			noteState(session, identity, state)
		}
		return nil
	}
	if state != "" && state != StateOwed {
		stamp := heldAt
		if stamp.IsZero() {
			stamp = factTime
		}
		if parkHeld != nil {
			parkHeld(identity, d, stamp)
		}
		if noteState != nil {
			noteState(session, identity, state)
		}
		if infof != nil {
			infof("tagent: the delivery %s stands %s beside the restart", identity, state)
		}
		return nil
	}
	if d.Content == "" {
		return fmt.Errorf("tagent: the owed delivery %s carries no body and no settlement fact states it", identity)
	}
	if d.Target.AgentID != entryAgent {
		if retireHeadless != nil {
			retireHeadless(ctx, d.Target, identity, d)
		}
		return nil
	}
	if claim != nil && !claim(identity) {
		return nil
	}
	if release != nil {
		defer release(identity)
	}
	if !hasSender {
		if warnf != nil {
			warnf("tagent: the owed delivery of %s waits for an outbound sender", identity)
		}
		return nil
	}
	if _, cause := deliverObligation(ctx, identity, d); cause != "" {
		if warnf != nil {
			warnf("tagent: the owed delivery of %s still stands owed: %s", identity, cause)
		}
		return nil
	}
	if infof != nil {
		infof("tagent: the owed delivery of %s was delivered beside the restart", identity)
	}
	return nil
}

// DriveRestoredObligations resolves each recovered obligation and resumes or exhausts retrying entries.
func DriveRestoredObligations(
	ctx context.Context,
	attempts map[string]int,
	collect func(func(identity, state string, d plugin.Delivery, heldAt, factTime time.Time)),
	exactState func(context.Context, event.Address, string) (event.Event, string, plugin.Delivery, time.Time, bool, error),
	restoreOne func(context.Context, string, string, plugin.Delivery, time.Time, time.Time) error,
	stateOf func(event.SessionID, string) (string, bool),
	parkedOf func(string) (plugin.Delivery, bool),
	writeState func(context.Context, string, plugin.Delivery, string, time.Time) error,
	enqueueRetry func(string, plugin.Delivery, int),
	infof func(string, ...any),
	warnf func(string, ...any),
) error {
	type item struct {
		id       string
		state    string
		d        plugin.Delivery
		heldAt   time.Time
		factTime time.Time
	}
	var list []item
	if collect != nil {
		collect(func(id, state string, d plugin.Delivery, heldAt, factTime time.Time) {
			list = append(list, item{id: id, state: state, d: d, heldAt: heldAt, factTime: factTime})
		})
	}
	resumed := make(map[string]event.SessionID)
	for _, entry := range list {
		cur := entry
		if (cur.state == "" || cur.d.Content == "") && exactState != nil {
			evt, st, d, heldAt, stated, err := exactState(ctx, cur.d.Target, cur.id)
			if err != nil {
				return err
			}
			if stated {
				cur.state = st
				cur.d = d
				cur.heldAt = heldAt
				cur.factTime = evt.Timestamp
			}
		}
		if err := restoreOne(ctx, cur.id, cur.state, cur.d, cur.heldAt, cur.factTime); err != nil {
			return err
		}
		if cur.state == HeldStateOf(ReasonRetrying) {
			resumed[cur.id] = cur.d.Target.SessionID
		}
	}
	identities := make([]string, 0, len(resumed))
	for identity := range resumed {
		identities = append(identities, identity)
	}
	sort.Strings(identities)
	for _, identity := range identities {
		session := resumed[identity]
		if state, known := stateOf(session, identity); !known || state != HeldStateOf(ReasonRetrying) {
			continue
		}
		d, parked := parkedOf(identity)
		if !parked {
			continue
		}
		attempt := attempts[identity]
		if attempt >= RetryLimit {
			if writeState != nil {
				if writeErr := writeState(ctx, identity, d, HeldStateOf(ReasonRetryExhausted), time.Time{}); writeErr != nil && warnf != nil {
					warnf("tagent: the exhausted retry state of %s did not commit beside the restart: %v", identity, writeErr)
				}
			}
			if infof != nil {
				infof("tagent: the redelivery of %s refused beside the restart: the chain records %d attempts at the bound", identity, attempt)
			}
			continue
		}
		if enqueueRetry != nil {
			enqueueRetry(identity, d, attempt)
		}
	}
	return nil
}

// ReduceFact folds one committed settlement or declared obligation fact into the delivery account callbacks.
func ReduceFact(
	evt event.Event,
	observeSeq func(string),
	parkHeld func(string, plugin.Delivery, time.Time),
	dropHeld func(event.SessionID, string),
	noteState func(event.SessionID, string, string),
	withFence func(event.Address, func()),
	declare func(event.Event),
) error {
	if id, state, d, heldAt, ok := ParseSettlement(evt); ok {
		if observeSeq != nil {
			observeSeq(id)
		}
		session := d.Target.SessionID
		if state != "" && state != StateOwed && !StateSettled(state) {
			if heldAt.IsZero() {
				heldAt = evt.Timestamp
			}
			if parkHeld != nil {
				parkHeld(id, d, heldAt)
			}
		}
		if StateSettled(state) && dropHeld != nil {
			dropHeld(session, id)
		}
		if noteState != nil {
			noteState(session, id, state)
		}
		return nil
	}
	if id, d, ok := ParseDeclaredObligation(evt); ok {
		if observeSeq != nil {
			observeSeq(id)
		}
		if d.Target.SessionID != "" && withFence != nil {
			withFence(d.Target, func() {
				if declare != nil {
					declare(evt)
				}
			})
			return nil
		}
		if declare != nil {
			declare(evt)
		}
	}
	return nil
}

// SelectHeldReason chooses manual hold precedence over retrying hold among parked obligations for addr.
func SelectHeldReason(visit func(func(target event.Address, state string))) (string, bool) {
	if visit == nil {
		return "", false
	}
	manual := ""
	retrying := ""
	visit(func(_ event.Address, state string) {
		if manual != "" {
			return
		}
		reason, isHeld := HeldReasonOf(state)
		if !isHeld {
			return
		}
		if reason == ReasonRetrying {
			retrying = reason
			return
		}
		manual = reason
	})
	if manual != "" {
		return manual, true
	}
	if retrying != "" {
		return retrying, true
	}
	return "", false
}
