// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
// 契约: docs/FACT-VOCABULARY.md#families
package assembly

import (
	"context"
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

type deliveryHost = interface {
	HeldDeliveries() []pkgdelivery.HeldDelivery
	Approve(context.Context, string, interface {
		Send(context.Context, event.Address, string) error
	}) error
	Refuse(context.Context, string) error
	DeliverObligation(context.Context, string, interface {
		Send(context.Context, event.Address, string) error
	}, plugin.Delivery) (int, string)
	DeliverFresh(context.Context, event.Address, string, agent.Turn, interface {
		Send(context.Context, event.Address, string) error
	})
	HandoffSettled(context.Context, event.Address, event.InvocationID) error
	PendingAt(event.Address) bool
	DeliveryKnown(context.Context, event.SessionID, string) (bool, error)
	StateOf(event.SessionID, string) (string, bool)
	Parked(string) (plugin.Delivery, time.Time, bool)
	SettlementStateOf(context.Context, string) (event.Event, string, plugin.Delivery, time.Time, bool, error)
	SettlementFactOf(context.Context, event.EventID) (event.Event, bool, error)
	SettledOnChain(context.Context, string) (string, bool, error)
	WriteDeliverySettlement(context.Context, event.Address, string, string, plugin.Delivery, time.Time, map[string]string) error
	WriteDeliveryRetryAttempt(context.Context, event.Address, string, int, plugin.Delivery) error
	HoldObligation(context.Context, string, plugin.Delivery, string) (string, error)
	MintHeldIdentity() string
	NoteDeliveryState(event.SessionID, string, string)
	ParkHeld(string, plugin.Delivery, time.Time)
	DropHeld(event.SessionID, string)
	Reduce(context.Context, event.Event) error
	DeclareObligation(event.Event)
	RestoreUnconsumed(context.Context) error
	RestorePending(context.Context) error
	RestoreEventified(context.Context) error
	ReplayFacts(context.Context) (map[string]int, error)
	MarshalSlice(event.Address) ([]byte, error)
	RestoreSlice([]byte) error
	ScheduleRetry(string, plugin.Delivery, int)
	CancelRetry(string)
	StopRetries()
	VisitAccounts(func(session event.SessionID, kind, id, state string, d plugin.Delivery, heldAt time.Time)) uint64
	VisitRetries(func(id string, d plugin.Delivery, attempt int, due time.Time)) uint64
	MetaSnapshot() (uint64, bool)
	Obligations(func(identity, state string, d plugin.Delivery, heldAt time.Time))
}

type deliveryConsumer struct {
	host       *Host
	domain     deliveryHost
	mu         sync.Mutex
	queue      map[string]*deliveryRetry
	stopped    bool
	accountRev uint64
	retryRev   uint64
}

func newDeliveryConsumer(host *Host) *deliveryConsumer {
	return &deliveryConsumer{
		host:   host,
		domain: pkgdelivery.NewHost(hostDeliveryPorts{host: host}),
		queue:  map[string]*deliveryRetry{},
	}
}

func (c *deliveryConsumer) stopAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.stopped = true
	domain := c.domain
	c.mu.Unlock()
	if domain != nil {
		domain.StopRetries()
	}
}

func (c *deliveryConsumer) schedule(identity string, d plugin.Delivery, attempt int) {
	if c == nil || c.domain == nil {
		return
	}
	c.domain.ScheduleRetry(identity, d, attempt)
}

func (c *deliveryConsumer) cancel(identity string) {
	if c == nil || c.domain == nil {
		return
	}
	c.domain.CancelRetry(identity)
}

func (h *Host) deliveryConsumer() *deliveryConsumer {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	if h.retries == nil {
		h.retries = newDeliveryConsumer(h)
	} else if h.retries.domain == nil {
		h.retries.domain = pkgdelivery.NewHost(hostDeliveryPorts{host: h})
	}
	consumer := h.retries
	h.mu.Unlock()
	return consumer
}

func (h *Host) deliveryHost() deliveryHost {
	c := h.deliveryConsumer()
	if c == nil {
		return nil
	}
	return c.domain
}

func (h *Host) retryConsumer() *deliveryConsumer {
	return h.deliveryConsumer()
}

type hostDeliveryPorts struct {
	host *Host
}

func (p hostDeliveryPorts) HostCtx() context.Context {
	if p.host == nil {
		return nil
	}
	p.host.mu.Lock()
	ctx := p.host.ctx
	p.host.mu.Unlock()
	return ctx
}

func (p hostDeliveryPorts) HaltedOrClosed() bool {
	if p.host == nil {
		return true
	}
	p.host.mu.Lock()
	halted := p.host.closed || p.host.halted
	p.host.mu.Unlock()
	return halted
}

func (p hostDeliveryPorts) Closed() bool {
	if p.host == nil {
		return true
	}
	p.host.mu.Lock()
	closed := p.host.closed
	p.host.mu.Unlock()
	return closed
}

func (p hostDeliveryPorts) ClosedErr() error        { return ErrHostClosed }
func (p hostDeliveryPorts) MissingSenderErr() error { return ErrHostSenderMissing }
func (p hostDeliveryPorts) MissingFactErr() error   { return ErrCommittedFactMissing }
func (p hostDeliveryPorts) EntryAgent() event.AgentID {
	return p.host.entryAgent()
}

func (p hostDeliveryPorts) HasSender() bool {
	if p.host == nil {
		return false
	}
	p.host.mu.Lock()
	has := p.host.sender != nil
	p.host.mu.Unlock()
	return has
}

func (p hostDeliveryPorts) Send(ctx context.Context, addr event.Address, content string) error {
	if p.host == nil {
		return ErrHostClosed
	}
	p.host.mu.Lock()
	sender := p.host.sender
	p.host.mu.Unlock()
	if sender == nil {
		return ErrHostSenderMissing
	}
	return sender.Send(ctx, addr, content)
}

func (p hostDeliveryPorts) Ruler() plugin.DeliveryRuler {
	if p.host == nil {
		return nil
	}
	p.host.mu.Lock()
	has := p.host.run != nil || p.host.deliveryRuler != nil
	p.host.mu.Unlock()
	if !has {
		return nil
	}
	return hostDeliveryJudger{host: p.host}
}

func (p hostDeliveryPorts) DeliversAt(addr event.Address) bool {
	return p.host.deliversAt(addr)
}

func (p hostDeliveryPorts) ActiveBindings(session event.SessionID) []event.Address {
	if p.host == nil || p.host.run == nil || session == "" {
		return nil
	}
	var bindings []event.Address
	for _, addr := range p.host.run.ActiveSessions("") {
		if addr.SessionID == session {
			bindings = append(bindings, addr)
		}
	}
	return bindings
}

func (p hostDeliveryPorts) SessionFacts(addr event.Address) []event.Event {
	if p.host == nil || p.host.run == nil {
		return nil
	}
	return p.host.run.SessionFacts(addr)
}

func (p hostDeliveryPorts) EnterSessionFence(target event.Address) {
	if p.host != nil && p.host.run != nil {
		p.host.run.flight.enterSession(target)
	}
}

func (p hostDeliveryPorts) LeaveSessionFence(target event.Address) {
	if p.host != nil && p.host.run != nil {
		p.host.run.flight.leaveSession(target)
	}
}

func (p hostDeliveryPorts) LookupLiveFact(key event.EventID) (event.Event, bool) {
	if p.host == nil || p.host.run == nil {
		return event.Event{}, false
	}
	return p.host.run.factOf(key)
}

func (p hostDeliveryPorts) LookupCommitted(ctx context.Context, key event.EventID) (event.Event, error) {
	if p.host == nil || p.host.run == nil || p.host.run.tier == nil {
		return event.Event{}, ErrCommittedFactMissing
	}
	return p.host.run.CommittedEvent(ctx, key)
}

func (p hostDeliveryPorts) LookupInSession(ctx context.Context, target event.Address, key event.EventID) (event.Event, bool, error) {
	if p.host == nil || p.host.run == nil || p.host.run.tier == nil || p.host.run.tier.Segments == nil {
		return event.Event{}, false, nil
	}
	stored, held, err := p.host.run.tier.Segments.GetEventInScope(ctx, durable.Session(target), key, memory.PartitionIDFromName(string(target.AgentID)))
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

func (p hostDeliveryPorts) CommitToSession(ctx context.Context, target event.Address, evt event.Event) (event.EventID, error) {
	if p.host == nil || p.host.run == nil {
		return "", nil
	}
	return p.host.run.CommitToSession(ctx, target, evt)
}

func (p hostDeliveryPorts) DurableLog() durable.FactLog {
	return p.host.deliveryDurable()
}

func (p hostDeliveryPorts) BackoffUnit() time.Duration {
	if p.host == nil {
		return 0
	}
	p.host.mu.Lock()
	unit := p.host.deliveryBackoff
	p.host.mu.Unlock()
	return unit
}

func (p hostDeliveryPorts) RegisteredPartitions() []int {
	if p.host == nil || p.host.run == nil {
		return nil
	}
	return p.host.run.registeredPartitions()
}

func (p hostDeliveryPorts) HasTier() bool {
	if p.host == nil || p.host.run == nil {
		return false
	}
	p.host.run.mu.Lock()
	has := p.host.run.tier != nil
	p.host.run.mu.Unlock()
	return has
}

func (p hostDeliveryPorts) EachPastCut(ctx context.Context, slice string, fn func(ledger.StoredEvent) error) error {
	if p.host == nil || p.host.run == nil {
		return nil
	}
	p.host.run.mu.Lock()
	tier := p.host.run.tier
	p.host.run.mu.Unlock()
	if tier == nil {
		return nil
	}
	return p.host.run.eachFactPastItsChainsCut(ctx, tier, slice, fn)
}

func (p hostDeliveryPorts) SummaryMaxRunes() int      { return mappedSummaryRunes }
func (p hostDeliveryPorts) Infof(f string, a ...any)  { assemblyInfo(f, a...) }
func (p hostDeliveryPorts) Warnf(f string, a ...any)  { assemblyWarn(f, a...) }
func (p hostDeliveryPorts) Debugf(f string, a ...any) { assemblyDebug(f, a...) }
func (p hostDeliveryPorts) SyncMirror()               { p.host.syncDeliveryMirror() }

func (h *Host) syncDeliveryMirror() {
	if h == nil {
		return
	}
	h.mu.Lock()
	c := h.retries
	h.mu.Unlock()
	if c == nil || c.domain == nil {
		return
	}
	type accountSnap struct {
		session      event.SessionID
		kind, id, st string
		d            plugin.Delivery
		heldAt       time.Time
	}
	var accItems []accountSnap
	accRev := c.domain.VisitAccounts(func(session event.SessionID, kind, id, st string, d plugin.Delivery, heldAt time.Time) {
		accItems = append(accItems, accountSnap{session: session, kind: kind, id: id, st: st, d: d, heldAt: heldAt})
	})
	heldSeq, restored := c.domain.MetaSnapshot()

	type retrySnap struct {
		id      string
		d       plugin.Delivery
		attempt int
		due     time.Time
	}
	var retryItems []retrySnap
	retryRev := c.domain.VisitRetries(func(id string, d plugin.Delivery, attempt int, due time.Time) {
		retryItems = append(retryItems, retrySnap{id: id, d: d, attempt: attempt, due: due})
	})

	h.mu.Lock()
	if accRev > c.accountRev {
		accounts := map[event.SessionID]*deliveryAccount{}
		for _, item := range accItems {
			acc := accounts[item.session]
			if acc == nil {
				acc = &deliveryAccount{}
				accounts[item.session] = acc
			}
			switch item.kind {
			case "state":
				if acc.states == nil {
					acc.states = map[string]string{}
				}
				acc.states[item.id] = item.st
			case "held":
				if acc.held == nil {
					acc.held = map[string]*heldDelivery{}
				}
				acc.held[item.id] = &heldDelivery{id: item.id, delivery: item.d, heldAt: item.heldAt}
			case "declared":
				if acc.declared == nil {
					acc.declared = map[string]*heldDelivery{}
				}
				acc.declared[item.id] = &heldDelivery{id: item.id, delivery: item.d, heldAt: item.heldAt}
			}
		}
		h.deliveryAccounts = accounts
		h.heldSeq = heldSeq
		h.restoredDelivery = restored
		c.accountRev = accRev
	}
	h.mu.Unlock()

	c.mu.Lock()
	if retryRev > c.retryRev {
		q := make(map[string]*deliveryRetry, len(retryItems))
		for _, r := range retryItems {
			q[r.id] = &deliveryRetry{delivery: r.d, attempt: r.attempt, due: r.due}
		}
		c.queue = q
		c.retryRev = retryRev
	}
	c.mu.Unlock()
}

func (h *Host) writeDeliveryRetryAttempt(ctx context.Context, target event.Address, identity string, attempt int, d plugin.Delivery) error {
	if h == nil || h.run == nil {
		return nil
	}
	return h.deliveryHost().WriteDeliveryRetryAttempt(ctx, target, identity, attempt, d)
}

func (h *Host) parkedDelivery(identity string) (*heldDelivery, bool) {
	if h == nil || identity == "" {
		return nil, false
	}
	d, heldAt, ok := h.deliveryHost().Parked(identity)
	if !ok {
		return nil, false
	}
	return &heldDelivery{id: identity, delivery: d, heldAt: heldAt}, true
}

func (h *Host) deliveryStateOf(session event.SessionID, identity string) (string, bool) {
	if h == nil || identity == "" {
		return "", false
	}
	return h.deliveryHost().StateOf(session, identity)
}

func (h *Host) noteDeliveryState(session event.SessionID, identity, state string) {
	if h == nil || identity == "" {
		return
	}
	h.deliveryHost().NoteDeliveryState(session, identity, state)
}

func (h *Host) parkHeld(identity string, d plugin.Delivery, heldAt time.Time) {
	if h == nil || identity == "" {
		return
	}
	h.deliveryHost().ParkHeld(identity, d, heldAt)
}

func (h *Host) dropHeld(session event.SessionID, identity string) {
	if h == nil || identity == "" {
		return
	}
	h.deliveryHost().DropHeld(session, identity)
}

func (h *Host) reduceDeliveryFact(ctx context.Context, evt event.Event) error {
	if h == nil {
		return nil
	}
	return h.deliveryHost().Reduce(ctx, evt)
}

func (h *Host) declareObligation(evt event.Event) {
	if h == nil {
		return
	}
	h.deliveryHost().DeclareObligation(evt)
}

func (h *Host) deliveryObligations() []deliverySettlement {
	if h == nil {
		return nil
	}
	var out []deliverySettlement
	h.deliveryHost().Obligations(func(identity, state string, d plugin.Delivery, heldAt time.Time) {
		out = append(out, deliverySettlement{identity: identity, state: state, delivery: d, heldAt: heldAt})
	})
	return out
}

func (h *Host) restoreUnconsumedEvents(ctx context.Context, _ interface{ Wake() }) error {
	if h == nil || h.run == nil {
		return nil
	}
	return h.deliveryHost().RestoreUnconsumed(ctx)
}

func (h *Host) restorePendingDeliveries(ctx context.Context) error {
	if h == nil || h.run == nil {
		return nil
	}
	return h.deliveryHost().RestorePending(ctx)
}

func (h *Host) replayDeliveryFacts(ctx context.Context) (map[string]int, error) {
	if h == nil || h.run == nil {
		return map[string]int{}, nil
	}
	return h.deliveryHost().ReplayFacts(ctx)
}

func (h *Host) restoreEventifiedDeliveries(ctx context.Context) error {
	if h == nil || h.run == nil {
		return nil
	}
	return h.deliveryHost().RestoreEventified(ctx)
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

func (h *Host) deliverySlice() ([]byte, error) {
	if h == nil {
		return []byte("null"), nil
	}
	return h.deliveryHost().MarshalSlice(event.Address{})
}

func (h *Host) deliverySliceOf(addr event.Address) ([]byte, error) {
	if h == nil || addr.SessionID == "" {
		return nil, nil
	}
	return h.deliveryHost().MarshalSlice(addr)
}

func (h *Host) restoreDeliverySlice(payload []byte) error {
	if h == nil {
		return nil
	}
	return h.deliveryHost().RestoreSlice(payload)
}
