// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
// 契约: docs/FACT-VOCABULARY.md#families
package assembly

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	pkgdelivery "github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/state"
)

type deliverySliceWire struct {
	HeldSeq  uint64               `json:"held_seq"`
	Attempts []deliverySliceRetry `json:"attempts,omitempty"`
	Owed     []deliverySliceOwed  `json:"owed,omitempty"`
}

type deliverySliceOwed struct {
	Identity string    `json:"identity"`
	Content  string    `json:"content,omitempty"`
	Lineage  string    `json:"lineage,omitempty"`
	Agent    string    `json:"agent,omitempty"`
	Session  string    `json:"session,omitempty"`
	HeldAt   time.Time `json:"held_at"`
	State    string    `json:"state,omitempty"`
}

type deliverySliceRetry struct {
	Identity string `json:"identity"`
	Content  string `json:"content,omitempty"`
	Lineage  string `json:"lineage,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Session  string `json:"session,omitempty"`
	Attempt  int    `json:"attempt,omitempty"`
}

type deliveryRetry struct {
	delivery plugin.Delivery
	attempt  int
	due      time.Time
}

type deliveryConsumer struct {
	host    *Host
	mu      sync.Mutex
	queue   map[string]*deliveryRetry
	started bool
	stopped bool
	wake    chan struct{}
	stop    chan struct{}
	done    chan struct{}
}

func newDeliveryConsumer(host *Host) *deliveryConsumer {
	return &deliveryConsumer{
		host:  host,
		queue: map[string]*deliveryRetry{},
		wake:  make(chan struct{}, 1),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
}

func (c *deliveryConsumer) start() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.started || c.stopped {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()
	go func() {
		defer close(c.done)
		pkgdelivery.RunRetryLoop(c.wake, c.stop, c.hostDone, c.nextWait, c.deliverDue)
	}()
}

func (c *deliveryConsumer) stopAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	started := c.started
	c.stopped = true
	c.mu.Unlock()
	close(c.stop)
	if started {
		<-c.done
	}
}

func (c *deliveryConsumer) schedule(identity string, d plugin.Delivery, attempt int) {
	if c == nil || identity == "" || attempt >= deliveryRetryLimit {
		return
	}
	wait := c.host.deliveryBackoffWait(attempt)
	c.mu.Lock()
	if c.queue == nil {
		c.queue = map[string]*deliveryRetry{}
	}
	c.queue[identity] = &deliveryRetry{delivery: d, attempt: attempt, due: time.Now().Add(wait)}
	c.mu.Unlock()
	c.start()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *deliveryConsumer) cancel(identity string) {
	if c != nil && identity != "" {
		c.mu.Lock()
		delete(c.queue, identity)
		c.mu.Unlock()
	}
}

func (c *deliveryConsumer) nextWait() (time.Duration, bool) {
	c.mu.Lock()
	dues := make([]time.Time, 0, len(c.queue))
	for _, entry := range c.queue {
		dues = append(dues, entry.due)
	}
	c.mu.Unlock()
	return pkgdelivery.NextDueWait(dues, time.Now())
}

func (c *deliveryConsumer) hostDone() <-chan struct{} {
	if c == nil || c.host == nil {
		return nil
	}
	c.host.mu.Lock()
	ctx := c.host.ctx
	c.host.mu.Unlock()
	if ctx == nil {
		return nil
	}
	return ctx.Done()
}

func (c *deliveryConsumer) deliverDue() {
	now := time.Now()
	c.mu.Lock()
	var due []*deliveryRetry
	var ids []string
	for id, entry := range c.queue {
		if !entry.due.After(now) {
			ids = append(ids, id)
			due = append(due, entry)
		}
	}
	for _, id := range ids {
		delete(c.queue, id)
	}
	c.mu.Unlock()
	for i, id := range ids {
		c.fire(id, due[i])
	}
}

func (c *deliveryConsumer) fire(identity string, entry *deliveryRetry) {
	host := c.host
	if host == nil || entry == nil {
		return
	}
	host.mu.Lock()
	halted := host.closed || host.halted
	sender := host.sender
	ctx := host.ctx
	host.mu.Unlock()
	if halted || sender == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pkgdelivery.FireRedrive(
		ctx, identity, entry.delivery, entry.attempt,
		host.deliveryStateOf, sender.Send, host.settleDelivery,
		host.writeDeliveryState, host.parkHeld, host.writeDeliveryRetryAttempt,
		func(id string, d plugin.Delivery, next int) { host.retryConsumer().schedule(id, d, next) },
		assemblyWarn, assemblyInfo,
	)
}

func (h *Host) retryConsumer() *deliveryConsumer {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	if h.retries == nil {
		h.retries = newDeliveryConsumer(h)
	}
	consumer := h.retries
	h.mu.Unlock()
	consumer.start()
	return consumer
}

func (h *Host) deliveryBackoffWait(attempt int) time.Duration {
	var unit time.Duration
	if h != nil {
		unit = h.deliveryBackoff
	}
	return pkgdelivery.BackoffWait(unit, attempt)
}

func (h *Host) settlementFactInSession(ctx context.Context, target event.Address, key event.EventID) (event.Event, bool, error) {
	if h == nil || h.run == nil || key == "" {
		return event.Event{}, false, nil
	}
	if !target.IsComplete() || h.run.tier == nil || h.run.tier.Segments == nil {
		return h.settlementFactOf(ctx, key)
	}
	if evt, held := h.run.factOf(key); held {
		return evt, true, nil
	}
	stored, held, err := h.run.tier.Segments.GetEventInScope(ctx, durable.Session(target), key, memory.PartitionIDFromName(string(target.AgentID)))
	if err != nil || !held {
		return event.Event{}, false, err
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return event.Event{}, false, err
	}
	evt := body.Event()
	evt.Key = key
	return evt, true, nil
}

func (h *Host) scheduleRedrive(ctx context.Context, identity string, d plugin.Delivery) {
	if h == nil || identity == "" {
		return
	}
	pkgdelivery.ScheduleRedrive(
		ctx, identity, d,
		func(callCtx context.Context, id string) (int, error) {
			return pkgdelivery.RecordedRetryAttempt(callCtx, id, func(c context.Context, k event.EventID) (event.Event, bool, error) {
				return h.settlementFactInSession(c, d.Target, k)
			})
		},
		h.writeDeliveryRetryAttempt,
		func(id string, body plugin.Delivery, attempt int) { h.retryConsumer().schedule(id, body, attempt) },
		assemblyWarn, assemblyInfo,
	)
}

func (h *Host) writeDeliveryRetryAttempt(ctx context.Context, target event.Address, identity string, attempt int, d plugin.Delivery) error {
	if h == nil || h.run == nil {
		return nil
	}
	evt := pkgdelivery.BuildRetryAttemptEvent(target, identity, attempt, d, time.Now())
	if _, held, err := h.settlementFactInSession(ctx, target, evt.Key); err != nil {
		return err
	} else if held {
		return nil
	}
	if _, err := h.run.CommitToSession(ctx, target, evt); err != nil {
		return fmt.Errorf("tagent: the delivery retry attempt %d of %s did not commit: %w", attempt, identity, err)
	}
	return nil
}

func (h *Host) cancelRedrive(identity string) {
	if h == nil || identity == "" {
		return
	}
	h.mu.Lock()
	consumer := h.retries
	h.mu.Unlock()
	if consumer != nil {
		consumer.cancel(identity)
	}
}

func (h *Host) claimDelivery(identity string) bool {
	if h == nil || identity == "" {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.deliveryClaims == nil {
		h.deliveryClaims = map[string]bool{}
	}
	if h.deliveryClaims[identity] {
		return false
	}
	h.deliveryClaims[identity] = true
	return true
}

func (h *Host) releaseDelivery(identity string) {
	if h == nil || identity == "" {
		return
	}
	h.mu.Lock()
	delete(h.deliveryClaims, identity)
	h.mu.Unlock()
}

func (h *Host) parkedDelivery(identity string) (*heldDelivery, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, account := range h.deliveryAccounts {
		if held, parked := account.held[identity]; parked {
			return held, true
		}
	}
	return nil, false
}

func (h *Host) deliveryStateOf(session event.SessionID, identity string) (string, bool) {
	if h == nil || identity == "" {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	account := h.deliveryAccountLocked(session, false)
	if account == nil {
		return "", false
	}
	state, held := account.states[identity]
	return state, held
}

func (h *Host) noteDeliveryState(session event.SessionID, identity, state string) {
	if h == nil || identity == "" {
		return
	}
	h.mu.Lock()
	account := h.deliveryAccountLocked(session, true)
	if account.states == nil {
		account.states = map[string]string{}
	}
	account.states[identity] = state
	delete(account.declared, identity)
	h.mu.Unlock()
}

func (h *Host) parkHeld(identity string, d plugin.Delivery, heldAt time.Time) {
	if h == nil || identity == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	account := h.deliveryAccountLocked(d.Target.SessionID, true)
	if account.held == nil {
		account.held = map[string]*heldDelivery{}
	}
	if _, held := account.held[identity]; held {
		return
	}
	if heldAt.IsZero() {
		heldAt = time.Now()
	}
	account.held[identity] = &heldDelivery{id: identity, delivery: d, heldAt: heldAt}
}

func (h *Host) dropHeld(session event.SessionID, identity string) {
	if h == nil || identity == "" {
		return
	}
	h.mu.Lock()
	if account := h.deliveryAccountLocked(session, false); account != nil {
		delete(account.held, identity)
	}
	h.mu.Unlock()
}

func (h *Host) heldReasonAt(addr event.Address) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	account := h.deliveryAccountLocked(addr.SessionID, false)
	if account == nil {
		return "", false
	}
	return pkgdelivery.SelectHeldReason(func(yield func(event.Address, string)) {
		for id, held := range account.held {
			if held.delivery.Target == addr {
				yield(addr, account.states[id])
			}
		}
	})
}

func (h *Host) noteFailureNotice(ctx context.Context, addr event.Address, turn agent.Turn) {
	if h == nil || h.run == nil {
		return
	}
	if _, err := h.run.CommitToSession(ctx, addr, pkgdelivery.BuildFailureFeedbackEvent(turn, mappedSummaryRunes, time.Now())); err != nil {
		assemblyWarn("tagent: the failure notice of %s left no fact: %v", addr.SessionID, err)
	}
}

func (h *Host) noteHeldSeq(identity string) {
	if h == nil || identity == "" {
		return
	}
	if seq := pkgdelivery.HeldSeqOf(identity); seq > 0 {
		h.mu.Lock()
		if seq > h.heldSeq {
			h.heldSeq = seq
		}
		h.mu.Unlock()
	}
}

func (h *Host) reduceDeliveryFact(_ context.Context, evt event.Event) error {
	return pkgdelivery.ReduceFact(evt, h.noteHeldSeq, h.parkHeld, h.dropHeld, h.noteDeliveryState, func(target event.Address, fn func()) {
		if h != nil && h.run != nil {
			h.run.flight.enterSession(target)
			defer h.run.flight.leaveSession(target)
		}
		fn()
	}, h.declareObligation)
}

func (h *Host) declareObligation(evt event.Event) {
	if h == nil {
		return
	}
	declaration, ok := declaredObligationOf(evt)
	if !ok {
		return
	}
	heldAt := evt.Timestamp
	if heldAt.IsZero() {
		heldAt = time.Now()
	}
	session := declaration.delivery.Target.SessionID
	if h.deliveryStated(session, declaration.identity) {
		return
	}
	var bindings []event.Address
	if h.run != nil && session != "" {
		for _, addr := range h.run.ActiveSessions("") {
			if addr.SessionID == session {
				bindings = append(bindings, addr)
			}
		}
	}
	target, refusal := pkgdelivery.AcceptTarget(declaration.delivery.Target, bindings)
	if refusal != "" {
		h.noteDeliveryState(session, declaration.identity, deliveryStateRefused)
		assemblyWarn("tagent: the delivery of %s against %s was refused at its acceptance: %s", declaration.identity, session, refusal)
		return
	}
	declaration.delivery.Target = target
	h.mu.Lock()
	defer h.mu.Unlock()
	account := h.deliveryAccountLocked(session, true)
	if account.declared == nil {
		account.declared = map[string]*heldDelivery{}
	}
	if _, stated := account.declared[declaration.identity]; !stated {
		account.declared[declaration.identity] = &heldDelivery{id: declaration.identity, delivery: declaration.delivery, heldAt: heldAt}
	}
}

func (h *Host) deliveryStated(session event.SessionID, identity string) bool {
	if h == nil || identity == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	account := h.deliveryAccountLocked(session, false)
	if account == nil {
		return false
	}
	_, stated := account.declared[identity]
	_, parked := account.held[identity]
	_, settled := account.states[identity]
	return stated || parked || settled
}

func (h *Host) deliveryObligations() []deliverySettlement {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []deliverySettlement
	seen := map[string]bool{}
	at := func(id, state string, held *heldDelivery) {
		if id == "" || seen[id] || deliveryStateSettled(state) {
			return
		}
		seen[id] = true
		s := deliverySettlement{identity: id, state: state}
		if held != nil {
			s.delivery = held.delivery
			s.heldAt = held.heldAt
		}
		out = append(out, s)
	}
	for _, account := range h.deliveryAccounts {
		for id, held := range account.held {
			at(id, account.states[id], held)
		}
		for id, dec := range account.declared {
			at(id, account.states[id], dec)
		}
		for id, state := range account.states {
			at(id, state, nil)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].identity < out[j].identity })
	return out
}

func (h *Host) restoreUnconsumedEvents(ctx context.Context, _ interface{ Wake() }) error {
	if err := h.restorePendingDeliveries(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	redrives := h.restoredRedrives
	h.restoredRedrives = nil
	h.mu.Unlock()
	ids := make([]string, 0, len(redrives))
	for id := range redrives {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := redrives[id]
		if st, ok := h.deliveryStateOf(event.SessionID(r.Session), id); ok && deliveryStateSettled(st) {
			continue
		}
		h.retryConsumer().schedule(id, plugin.Delivery{
			Content: r.Content, Lineage: r.Lineage,
			Target: event.Address{AgentID: event.AgentID(r.Agent), SessionID: event.SessionID(r.Session)},
		}, r.Attempt)
	}
	return nil
}

func (h *Host) restorePendingDeliveries(ctx context.Context) error {
	if h == nil || h.run == nil {
		return nil
	}
	if err := pkgdelivery.MigrateRetiredRecords(ctx, h.deliveryDurable(), func(seq uint64) {
		h.mu.Lock()
		if seq > h.heldSeq {
			h.heldSeq = seq
		}
		h.mu.Unlock()
	}, h.writeDeliverySettlement, assemblyInfo); err != nil {
		return err
	}
	return h.restoreEventifiedDeliveries(ctx)
}

func (h *Host) replayDeliveryFacts(ctx context.Context) (map[string]int, error) {
	seed := map[string]int{}
	h.mu.Lock()
	for id, r := range h.restoredRedrives {
		if id != "" && r.Attempt > seed[id] {
			seed[id] = r.Attempt
		}
	}
	h.mu.Unlock()
	consumer := h.retryConsumer()
	consumer.mu.Lock()
	for id, r := range consumer.queue {
		if r != nil && id != "" && r.attempt > seed[id] {
			seed[id] = r.attempt
		}
	}
	consumer.mu.Unlock()
	h.run.mu.Lock()
	tier := h.run.tier
	h.run.mu.Unlock()
	if tier == nil {
		return seed, nil
	}
	return pkgdelivery.ReplayPastCut(ctx, seed, h.run.registeredPartitions(), func(callCtx context.Context, slice string, fn func(ledger.StoredEvent) error) error {
		return h.run.eachFactPastItsChainsCut(callCtx, tier, slice, fn)
	}, h.reduceDeliveryFact)
}

func (h *Host) restoreEventifiedDeliveries(ctx context.Context) error {
	attempts, err := h.replayDeliveryFacts(ctx)
	if err != nil {
		return err
	}
	return pkgdelivery.DriveRestoredObligations(
		ctx, attempts,
		func(yield func(string, string, plugin.Delivery, time.Time, time.Time)) {
			for _, ob := range h.deliveryObligations() {
				yield(ob.identity, ob.state, ob.delivery, ob.heldAt, ob.fact.Timestamp)
			}
		},
		func(callCtx context.Context, target event.Address, id string) (event.Event, string, plugin.Delivery, time.Time, bool, error) {
			return pkgdelivery.NewestSettlement(callCtx, id, func(c context.Context, k event.EventID) (event.Event, bool, error) {
				return h.settlementFactInSession(c, target, k)
			})
		},
		func(callCtx context.Context, id, st string, d plugin.Delivery, heldAt, factTime time.Time) error {
			return h.restoreObligation(callCtx, deliverySettlement{identity: id, state: st, delivery: d, heldAt: heldAt, fact: event.Event{Timestamp: factTime}})
		},
		h.deliveryStateOf,
		func(id string) (plugin.Delivery, bool) {
			held, ok := h.parkedDelivery(id)
			if !ok {
				return plugin.Delivery{}, false
			}
			return held.delivery, true
		},
		h.writeDeliveryState,
		func(id string, d plugin.Delivery, attempt int) { h.retryConsumer().schedule(id, d, attempt) },
		assemblyInfo, assemblyWarn,
	)
}

func (h *Host) restoreObligation(ctx context.Context, s deliverySettlement) error {
	return pkgdelivery.RestoreSingleObligation(
		ctx, s.identity, s.state, s.delivery, s.heldAt, s.fact.Timestamp, h.entryAgent(), h.sender != nil,
		h.dropHeld, h.noteDeliveryState, h.parkHeld, h.retireHeadlessDelivery,
		h.claimDelivery, h.releaseDelivery,
		func(callCtx context.Context, id string, d plugin.Delivery) (int, string) {
			out, cause := h.deliverObligation(callCtx, id, h.sender, d)
			return int(out), cause
		},
		assemblyInfo, assemblyWarn,
	)
}

type deliveryStateSlice struct{ host *Host }

func (s deliveryStateSlice) StateName() string { return checkpointSliceDelivery }
func (s deliveryStateSlice) SnapshotState(context.Context) ([]byte, error) {
	return s.host.deliverySlice()
}
func (s deliveryStateSlice) RestoreState(_ context.Context, p []byte) error {
	return s.host.restoreDeliverySlice(p)
}
func (s deliveryStateSlice) DrivesObservation() {}
func (s deliveryStateSlice) Reduce(ctx context.Context, evt event.Event) error {
	if s.host == nil {
		return nil
	}
	return s.host.reduceDeliveryFact(ctx, evt)
}

func (s deliveryStateSlice) SnapshotSessionState(_ context.Context, addr event.Address) (state.SessionMaterial, error) {
	payload, err := s.host.deliverySliceOf(addr)
	if err != nil || payload == nil {
		return state.SessionMaterial{}, err
	}
	return pkgdelivery.SessionMaterialFromPayload(payload)
}

func (h *Host) registerDeliverySlice() error {
	if h == nil || h.run == nil {
		return nil
	}
	_, err := h.run.RegisterStateSlice(deliveryStateSlice{host: h})
	return err
}

func (h *Host) deliverySlice() ([]byte, error) { return h.deliverySliceWhere(event.Address{}) }

func (h *Host) deliverySliceOf(addr event.Address) ([]byte, error) {
	if h == nil || addr.SessionID == "" {
		return nil, nil
	}
	payload, err := h.deliverySliceWhere(addr)
	if err != nil {
		return nil, err
	}
	return pkgdelivery.FilterSessionPayload(payload)
}

func (h *Host) deliverySliceWhere(addr event.Address) ([]byte, error) {
	if h == nil {
		return []byte("null"), nil
	}
	h.mu.Lock()
	heldSeq := h.heldSeq
	retries := h.retries
	var sessions []event.SessionID
	if addr.SessionID == "" {
		for name := range h.deliveryAccounts {
			sessions = append(sessions, name)
		}
	} else if h.deliveryAccounts[addr.SessionID] != nil {
		sessions = []event.SessionID{addr.SessionID}
	}
	payload, err := pkgdelivery.MarshalSlicePayload(heldSeq, addr, sessions, func(session event.SessionID, yield func(string, string, plugin.Delivery, time.Time)) {
		acc := h.deliveryAccounts[session]
		if acc == nil {
			return
		}
		for id, held := range acc.held {
			if held != nil {
				yield(id, acc.states[id], held.delivery, held.heldAt)
			}
		}
		for id, dec := range acc.declared {
			if dec != nil {
				if _, parked := acc.held[id]; !parked {
					yield(id, acc.states[id], dec.delivery, dec.heldAt)
				}
			}
		}
	}, func(yield func(string, plugin.Delivery, int)) {
		if retries == nil {
			return
		}
		retries.mu.Lock()
		defer retries.mu.Unlock()
		for id, r := range retries.queue {
			if r != nil {
				yield(id, r.delivery, r.attempt)
			}
		}
	})
	h.mu.Unlock()
	return payload, err
}

func (h *Host) restoreDeliverySlice(payload []byte) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	err := pkgdelivery.UnmarshalSlicePayload(payload, func(seq uint64) {
		if seq > h.heldSeq {
			h.heldSeq = seq
		}
	}, func(id, st string, d plugin.Delivery, heldAt time.Time) {
		acc := h.deliveryAccountLocked(d.Target.SessionID, true)
		if st != "" {
			if acc.states == nil {
				acc.states = map[string]string{}
			}
			acc.states[id] = st
		}
		if deliveryStateSettled(st) {
			return
		}
		item := &heldDelivery{id: id, delivery: d, heldAt: heldAt}
		if st == "" {
			if acc.declared == nil {
				acc.declared = map[string]*heldDelivery{}
			}
			if _, ok := acc.declared[id]; !ok {
				acc.declared[id] = item
			}
			return
		}
		if acc.held == nil {
			acc.held = map[string]*heldDelivery{}
		}
		if _, ok := acc.held[id]; !ok {
			acc.held[id] = item
		}
	}, func(id string, d plugin.Delivery, attempt int) {
		if h.restoredRedrives == nil {
			h.restoredRedrives = map[string]deliverySliceRetry{}
		}
		h.restoredRedrives[id] = deliverySliceRetry{
			Identity: id, Content: d.Content, Lineage: d.Lineage,
			Agent: string(d.Target.AgentID), Session: string(d.Target.SessionID), Attempt: attempt,
		}
	})
	if err != nil {
		return err
	}
	h.restoredDelivery = true
	return nil
}
