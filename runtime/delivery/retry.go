// 契约: docs/FACT-VOCABULARY.md#families
package delivery

import (
	"context"
	"fmt"
	"strconv"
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
	ports interface {
		RecordedAttempt(context.Context, string) (int, error)
		WriteAttempt(context.Context, event.Address, string, int, plugin.Delivery) error
		Enqueue(string, plugin.Delivery, int)
		Warnf(string, ...any)
		Infof(string, ...any)
	},
) {
	if identity == "" || ports == nil {
		return
	}
	attempt, err := ports.RecordedAttempt(ctx, identity)
	if err != nil {
		ports.Warnf("tagent: the redelivery of %s reads no attempt count and is not scheduled: %v", identity, err)
		return
	}
	if attempt >= RetryLimit {
		ports.Infof("tagent: the redelivery of %s refused: the chain records %d attempts at the bound", identity, attempt)
		return
	}
	if err := ports.WriteAttempt(ctx, d.Target, identity, attempt, d); err != nil {
		ports.Warnf("tagent: the retry attempt of %s did not commit and is not scheduled: %v", identity, err)
		return
	}
	ports.Enqueue(identity, d, attempt)
}

// FireRedrive executes one due retry attempt, settling on success or advancing/exhausting the retry state on failure.
func FireRedrive(
	ctx context.Context,
	identity string,
	d plugin.Delivery,
	attempt int,
	ports interface {
		StateOf(event.SessionID, string) (string, bool)
		Send(context.Context, event.Address, string) error
		Settle(context.Context, string, plugin.Delivery) error
		WriteState(context.Context, string, plugin.Delivery, string, time.Time) error
		ParkHeld(string, plugin.Delivery, time.Time)
		WriteAttempt(context.Context, event.Address, string, int, plugin.Delivery) error
		Enqueue(string, plugin.Delivery, int)
		Warnf(string, ...any)
		Infof(string, ...any)
	},
) {
	if ports == nil {
		return
	}
	if state, held := ports.StateOf(d.Target.SessionID, identity); held && StateSettled(state) {
		return
	}
	if err := ports.Send(ctx, d.Target, d.Content); err != nil {
		ports.Warnf("tagent: the redelivery of %s failed: %v", identity, err)
		RecordRetryFailure(ctx, identity, d, attempt, err, ports)
		return
	}
	if err := ports.Settle(ctx, identity, d); err != nil {
		ports.Warnf("tagent: the redelivery of %s landed but its receipt did not: %v", identity, err)
		return
	}
	ports.Infof("tagent: the redelivery of %s succeeded after %d retries", identity, attempt)
}

// RecordRetryFailure records a failed redrive attempt and either schedules attempt+1 or parks the obligation terminally.
func RecordRetryFailure(
	ctx context.Context,
	identity string,
	d plugin.Delivery,
	attempt int,
	sendErr error,
	ports interface {
		WriteState(context.Context, string, plugin.Delivery, string, time.Time) error
		ParkHeld(string, plugin.Delivery, time.Time)
		WriteAttempt(context.Context, event.Address, string, int, plugin.Delivery) error
		Enqueue(string, plugin.Delivery, int)
		Warnf(string, ...any)
		Infof(string, ...any)
	},
) {
	if ports == nil {
		return
	}
	_, definite := FailureStateOf(sendErr)
	if definite && attempt+1 < RetryLimit {
		next := attempt + 1
		if writeErr := ports.WriteState(ctx, identity, d, HeldStateOf(ReasonRetrying), time.Time{}); writeErr != nil {
			ports.Warnf("tagent: the retry state of %s did not commit: %v", identity, writeErr)
		}
		ports.ParkHeld(identity, d, time.Time{})
		if writeErr := ports.WriteAttempt(ctx, d.Target, identity, next, d); writeErr != nil {
			ports.Warnf("tagent: the retry attempt of %s did not commit and is not scheduled: %v", identity, writeErr)
			return
		}
		ports.Enqueue(identity, d, next)
		return
	}
	reason := ReasonUnknown
	if definite {
		reason = ReasonRetryExhausted
	}
	if writeErr := ports.WriteState(ctx, identity, d, HeldStateOf(reason), time.Time{}); writeErr != nil {
		ports.Warnf("tagent: the hold state of %s did not commit: %v", identity, writeErr)
	}
	ports.ParkHeld(identity, d, time.Time{})
	ports.Infof("tagent: the redelivery of %s stopped as %s", identity, reason)
}

func (h *host) startRetries() {
	if h == nil {
		return
	}
	h.retryMu.Lock()
	if h.retryStarted || h.retryStopped {
		h.retryMu.Unlock()
		return
	}
	h.retryStarted = true
	h.retryMu.Unlock()
	go func() {
		defer close(h.retryDone)
		RunRetryLoop(h.retryWake, h.retryStop, h.hostDone, h.nextRetryWait, h.deliverDueRetries)
	}()
}

// StopRetries halts the retry dispatch goroutine and waits for exit if started.
func (h *host) StopRetries() {
	if h == nil {
		return
	}
	h.retryMu.Lock()
	if h.retryStopped {
		h.retryMu.Unlock()
		return
	}
	started := h.retryStarted
	h.retryStopped = true
	h.retryMu.Unlock()
	close(h.retryStop)
	if started {
		<-h.retryDone
	}
}

// ScheduleRetry enqueues identity for backoff redelivery when below RetryLimit.
func (h *host) ScheduleRetry(identity string, d plugin.Delivery, attempt int) {
	if h == nil || identity == "" || attempt >= RetryLimit {
		return
	}
	wait := BackoffWait(h.ports.BackoffUnit(), attempt)
	h.retryMu.Lock()
	if h.retryStopped {
		h.retryMu.Unlock()
		return
	}
	if h.retryQueue == nil {
		h.retryQueue = map[string]*retryEntry{}
	}
	h.retryQueue[identity] = &retryEntry{delivery: d, attempt: attempt, due: time.Now().Add(wait)}
	h.retryRev++
	h.retryMu.Unlock()
	h.syncMirror()
	h.startRetries()
	select {
	case h.retryWake <- struct{}{}:
	default:
	}
}

// CancelRetry removes any pending retry attempt for identity.
func (h *host) CancelRetry(identity string) {
	if h == nil || identity == "" {
		return
	}
	h.retryMu.Lock()
	_, exists := h.retryQueue[identity]
	if exists {
		delete(h.retryQueue, identity)
		h.retryRev++
	}
	h.retryMu.Unlock()
	if exists {
		h.syncMirror()
	}
}

// VisitRetries yields a snapshot of queued retry attempts and returns the monotonic retry revision.
func (h *host) VisitRetries(yield func(id string, d plugin.Delivery, attempt int, due time.Time)) uint64 {
	if h == nil {
		return 0
	}
	h.retryMu.Lock()
	rev := h.retryRev
	type item struct {
		id string
		r  retryEntry
	}
	var items []item
	if yield != nil {
		for id, entry := range h.retryQueue {
			if entry != nil {
				items = append(items, item{id: id, r: *entry})
			}
		}
	}
	h.retryMu.Unlock()
	for _, it := range items {
		yield(it.id, it.r.delivery, it.r.attempt, it.r.due)
	}
	return rev
}

func (h *host) nextRetryWait() (time.Duration, bool) {
	h.retryMu.Lock()
	dues := make([]time.Time, 0, len(h.retryQueue))
	for _, entry := range h.retryQueue {
		if entry != nil {
			dues = append(dues, entry.due)
		}
	}
	h.retryMu.Unlock()
	return NextDueWait(dues, time.Now())
}

func (h *host) hostDone() <-chan struct{} {
	if h == nil || h.ports == nil {
		return nil
	}
	ctx := h.ports.HostCtx()
	if ctx == nil {
		return nil
	}
	return ctx.Done()
}

func (h *host) deliverDueRetries() {
	now := time.Now()
	h.retryMu.Lock()
	var due []*retryEntry
	var ids []string
	for id, entry := range h.retryQueue {
		if entry != nil && !entry.due.After(now) {
			ids = append(ids, id)
			due = append(due, entry)
		}
	}
	for _, id := range ids {
		delete(h.retryQueue, id)
	}
	if len(ids) > 0 {
		h.retryRev++
	}
	h.retryMu.Unlock()
	if len(ids) > 0 {
		h.syncMirror()
	}
	for i, id := range ids {
		h.fireDueRetry(id, due[i])
	}
}

func (h *host) fireDueRetry(identity string, entry *retryEntry) {
	if h == nil || entry == nil || h.ports == nil {
		return
	}
	if h.ports.HaltedOrClosed() || !h.ports.HasSender() {
		return
	}
	ctx := h.ports.HostCtx()
	if ctx == nil {
		ctx = context.Background()
	}
	FireRedrive(ctx, identity, entry.delivery, entry.attempt, hostPort{h: h})
}

type retryTargetPort struct {
	hostPort
	target event.Address
}

func (p retryTargetPort) RecordedAttempt(ctx context.Context, id string) (int, error) {
	return RecordedRetryAttempt(ctx, id, func(c context.Context, k event.EventID) (event.Event, bool, error) {
		return p.h.settlementFactInSession(c, p.target, k)
	})
}

func (h *host) scheduleRedrive(ctx context.Context, identity string, d plugin.Delivery) {
	if h == nil || identity == "" {
		return
	}
	ScheduleRedrive(ctx, identity, d, retryTargetPort{hostPort: hostPort{h: h}, target: d.Target})
}

// WriteDeliveryRetryAttempt commits a single retry-attempt settlement record unless already committed.
func (h *host) WriteDeliveryRetryAttempt(ctx context.Context, target event.Address, identity string, attempt int, d plugin.Delivery) error {
	if h == nil || h.ports == nil {
		return nil
	}
	evt := BuildRetryAttemptEvent(target, identity, attempt, d, time.Now())
	if _, held, err := h.settlementFactInSession(ctx, target, evt.Key); err != nil {
		return err
	} else if held {
		return nil
	}
	if _, err := h.ports.CommitToSession(ctx, target, evt); err != nil {
		return fmt.Errorf("tagent: the delivery retry attempt %d of %s did not commit: %w", attempt, identity, err)
	}
	return nil
}

func (h *host) syncMirror() {
	if h != nil && h.ports != nil {
		h.ports.SyncMirror()
	}
}

func (h *host) defaultSender() senderPort {
	if h != nil && h.ports != nil && h.ports.HasSender() {
		return h.ports
	}
	return nil
}

// MintHeldIdentity allocates the next monotonic delivery-<N> obligation identity.
func (h *host) MintHeldIdentity() string {
	h.mu.Lock()
	h.heldSeq++
	seq := h.heldSeq
	h.rev++
	h.mu.Unlock()
	h.syncMirror()
	return "delivery-" + strconv.FormatUint(seq, 10)
}

func (h *host) takeHeld(identity string) (*heldEntry, bool) {
	h.mu.Lock()
	var found *heldEntry
	for _, acc := range h.accounts {
		if held, stated := acc.held[identity]; stated {
			delete(acc.held, identity)
			h.rev++
			found = held
			break
		}
	}
	h.mu.Unlock()
	return found, found != nil
}

// StateOf reports the recorded state of identity in session.
func (h *host) StateOf(session event.SessionID, identity string) (string, bool) {
	if h == nil || identity == "" {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	acc := h.accountLocked(session, false)
	if acc == nil {
		return "", false
	}
	st, held := acc.states[identity]
	return st, held
}

// Parked returns the parked delivery and hold timestamp for identity if currently held.
func (h *host) Parked(identity string) (plugin.Delivery, time.Time, bool) {
	if h == nil || identity == "" {
		return plugin.Delivery{}, time.Time{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, acc := range h.accounts {
		if held, parked := acc.held[identity]; parked && held != nil {
			return held.delivery, held.heldAt, true
		}
	}
	return plugin.Delivery{}, time.Time{}, false
}
