// 契约: docs/FACT-VOCABULARY.md#families
package delivery

import (
	"context"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// BackoffWait computes the exponential retry wait for zero-based attempt using unit (defaulting to BackoffUnit).
func BackoffWait(unit time.Duration, attempt int) time.Duration {
	if unit <= 0 {
		unit = BackoffUnit
	}
	if attempt < 0 {
		attempt = 0
	}
	if attempt > RetryLimit-1 {
		attempt = RetryLimit - 1
	}
	return unit << (2 * attempt)
}

// NextDueWait returns the shortest remaining wait across due timestamps relative to now.
func NextDueWait(dues []time.Time, now time.Time) (time.Duration, bool) {
	if len(dues) == 0 {
		return 0, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	wait := time.Duration(0)
	scheduled := false
	for _, due := range dues {
		until := due.Sub(now)
		if until < 0 {
			until = 0
		}
		if !scheduled || until < wait {
			wait = until
			scheduled = true
		}
	}
	return wait, scheduled
}

// RunRetryLoop drives the timer-based retry dispatch loop until stop or hostDone closes.
func RunRetryLoop(
	wake <-chan struct{},
	stop <-chan struct{},
	hostDone func() <-chan struct{},
	nextWait func() (time.Duration, bool),
	deliverDue func(),
) {
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()
	doneCh := func() <-chan struct{} {
		if hostDone == nil {
			return nil
		}
		return hostDone()
	}
	for {
		wait, scheduled := nextWait()
		if !scheduled {
			select {
			case <-wake:
				continue
			case <-stop:
				return
			case <-doneCh():
				return
			}
		}
		timer.Reset(wait)
		select {
		case <-timer.C:
		case <-wake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			continue
		case <-stop:
			timer.Stop()
			return
		case <-doneCh():
			timer.Stop()
			return
		}
		deliverDue()
	}
}

// ScheduleRedrive records the next retry attempt fact when below RetryLimit and enqueues the timer entry.
func ScheduleRedrive(
	ctx context.Context,
	identity string,
	d plugin.Delivery,
	recordedAttempt func(context.Context, string) (int, error),
	writeAttempt func(context.Context, event.Address, string, int, plugin.Delivery) error,
	enqueue func(string, plugin.Delivery, int),
	warnf func(string, ...any),
	infof func(string, ...any),
) {
	if identity == "" || recordedAttempt == nil || writeAttempt == nil || enqueue == nil {
		return
	}
	attempt, err := recordedAttempt(ctx, identity)
	if err != nil {
		if warnf != nil {
			warnf("tagent: the redelivery of %s reads no attempt count and is not scheduled: %v", identity, err)
		}
		return
	}
	if attempt >= RetryLimit {
		if infof != nil {
			infof("tagent: the redelivery of %s refused: the chain records %d attempts at the bound", identity, attempt)
		}
		return
	}
	if err := writeAttempt(ctx, d.Target, identity, attempt, d); err != nil {
		if warnf != nil {
			warnf("tagent: the retry attempt of %s did not commit and is not scheduled: %v", identity, err)
		}
		return
	}
	enqueue(identity, d, attempt)
}

// FireRedrive executes one due retry attempt, settling on success or advancing/exhausting the retry state on failure.
func FireRedrive(
	ctx context.Context,
	identity string,
	d plugin.Delivery,
	attempt int,
	stateOf func(event.SessionID, string) (string, bool),
	send func(context.Context, event.Address, string) error,
	settle func(context.Context, string, plugin.Delivery) error,
	writeState func(context.Context, string, plugin.Delivery, string, time.Time) error,
	parkHeld func(string, plugin.Delivery, time.Time),
	writeAttempt func(context.Context, event.Address, string, int, plugin.Delivery) error,
	enqueue func(string, plugin.Delivery, int),
	warnf func(string, ...any),
	infof func(string, ...any),
) {
	if send == nil {
		return
	}
	if stateOf != nil {
		if state, held := stateOf(d.Target.SessionID, identity); held && StateSettled(state) {
			return
		}
	}
	if err := send(ctx, d.Target, d.Content); err != nil {
		if warnf != nil {
			warnf("tagent: the redelivery of %s failed: %v", identity, err)
		}
		RecordRetryFailure(ctx, identity, d, attempt, err, writeState, parkHeld, writeAttempt, enqueue, warnf, infof)
		return
	}
	if settle != nil {
		if err := settle(ctx, identity, d); err != nil {
			if warnf != nil {
				warnf("tagent: the redelivery of %s landed but its receipt did not: %v", identity, err)
			}
			return
		}
	}
	if infof != nil {
		infof("tagent: the redelivery of %s succeeded after %d retries", identity, attempt)
	}
}

// RecordRetryFailure records a failed redrive attempt and either schedules attempt+1 or parks the obligation terminally.
func RecordRetryFailure(
	ctx context.Context,
	identity string,
	d plugin.Delivery,
	attempt int,
	sendErr error,
	writeState func(context.Context, string, plugin.Delivery, string, time.Time) error,
	parkHeld func(string, plugin.Delivery, time.Time),
	writeAttempt func(context.Context, event.Address, string, int, plugin.Delivery) error,
	enqueue func(string, plugin.Delivery, int),
	warnf func(string, ...any),
	infof func(string, ...any),
) {
	_, definite := FailureStateOf(sendErr)
	if definite && attempt+1 < RetryLimit {
		next := attempt + 1
		if writeState != nil {
			if writeErr := writeState(ctx, identity, d, HeldStateOf(ReasonRetrying), time.Time{}); writeErr != nil && warnf != nil {
				warnf("tagent: the retry state of %s did not commit: %v", identity, writeErr)
			}
		}
		if parkHeld != nil {
			parkHeld(identity, d, time.Time{})
		}
		if writeAttempt != nil {
			if writeErr := writeAttempt(ctx, d.Target, identity, next, d); writeErr != nil {
				if warnf != nil {
					warnf("tagent: the retry attempt of %s did not commit and is not scheduled: %v", identity, writeErr)
				}
				return
			}
		}
		if enqueue != nil {
			enqueue(identity, d, next)
		}
		return
	}
	reason := ReasonUnknown
	if definite {
		reason = ReasonRetryExhausted
	}
	if writeState != nil {
		if writeErr := writeState(ctx, identity, d, HeldStateOf(reason), time.Time{}); writeErr != nil && warnf != nil {
			warnf("tagent: the hold state of %s did not commit: %v", identity, writeErr)
		}
	}
	if parkHeld != nil {
		parkHeld(identity, d, time.Time{})
	}
	if infof != nil {
		infof("tagent: the redelivery of %s stopped as %s", identity, reason)
	}
}
