// 契约: docs/FACT-VOCABULARY.md#families
package delivery

import (
	"context"
	"encoding/json"
	"sort"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// sliceWire encodes the delivery checkpoint slice payload.
type sliceWire struct {
	HeldSeq  uint64       `json:"held_seq"`
	Attempts []sliceRetry `json:"attempts,omitempty"`
	Owed     []sliceOwed  `json:"owed,omitempty"`
}

// sliceOwed encodes one unsettled or declared delivery obligation inside a checkpoint slice.
type sliceOwed struct {
	Identity string    `json:"identity"`
	Content  string    `json:"content,omitempty"`
	Lineage  string    `json:"lineage,omitempty"`
	Agent    string    `json:"agent,omitempty"`
	Session  string    `json:"session,omitempty"`
	HeldAt   time.Time `json:"held_at"`
	State    string    `json:"state,omitempty"`
}

// sliceRetry encodes one queued retry attempt inside a checkpoint slice.
type sliceRetry struct {
	Identity string `json:"identity"`
	Content  string `json:"content,omitempty"`
	Lineage  string `json:"lineage,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Session  string `json:"session,omitempty"`
	Attempt  int    `json:"attempt,omitempty"`
}

// requiredFacts collects settlement fact keys that must remain reachable for unsettled slice entries.
func (w sliceWire) requiredFacts() []event.EventID {
	facts := make([]event.EventID, 0, len(w.Owed))
	for _, owed := range w.Owed {
		if owed.Identity == "" || !StateUnsettled(owed.State) {
			continue
		}
		facts = append(facts, SettlementKey(owed.Identity, owed.State))
	}
	return facts
}

// OwnedBy reports whether target belongs to the session (and optional agent) filter addr.
func OwnedBy(target, addr event.Address) bool {
	if target.SessionID != addr.SessionID {
		return false
	}
	return target.AgentID == "" || target.AgentID == addr.AgentID
}

// SessionMaterialFromPayload wraps a non-empty session delivery slice payload with its required settlement fact keys.
func SessionMaterialFromPayload(payload []byte) (state.SessionMaterial, error) {
	if payload == nil {
		return state.SessionMaterial{}, nil
	}
	var wire sliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return state.SessionMaterial{}, err
	}
	return state.SessionMaterial{Payload: payload, RequiredFacts: wire.requiredFacts()}, nil
}

type heldEntry struct {
	id       string
	delivery plugin.Delivery
	heldAt   time.Time
}

type sessionAccount struct {
	held     map[string]*heldEntry
	declared map[string]*heldEntry
	states   map[string]string
}

type retryEntry struct {
	delivery plugin.Delivery
	attempt  int
	due      time.Time
}

type deliveryPorts = interface {
	HostCtx() context.Context
	HaltedOrClosed() bool
	Closed() bool
	ClosedErr() error
	MissingSenderErr() error
	MissingFactErr() error
	EntryAgent() event.AgentID
	HasSender() bool
	Send(context.Context, event.Address, string) error
	Ruler() plugin.DeliveryRuler
	DeliversAt(event.Address) bool
	ActiveBindings(event.SessionID) []event.Address
	SessionFacts(event.Address) []event.Event
	EnterSessionFence(event.Address)
	LeaveSessionFence(event.Address)
	LookupLiveFact(event.EventID) (event.Event, bool)
	LookupCommitted(context.Context, event.EventID) (event.Event, error)
	LookupInSession(context.Context, event.Address, event.EventID) (event.Event, bool, error)
	CommitToSession(context.Context, event.Address, event.Event) (event.EventID, error)
	DurableLog() durable.FactLog
	BackoffUnit() time.Duration
	RegisteredPartitions() []int
	HasTier() bool
	EachPastCut(context.Context, string, func(ledger.StoredEvent) error) error
	SummaryMaxRunes() int
	Infof(string, ...any)
	Warnf(string, ...any)
	Debugf(string, ...any)
	SyncMirror()
}

type host struct {
	ports deliveryPorts

	mu              sync.Mutex
	accounts        map[event.SessionID]*sessionAccount
	heldSeq         uint64
	restored        bool
	claims          map[string]bool
	restoredRedrive map[string]sliceRetry
	rev             uint64

	retryMu      sync.Mutex
	retryQueue   map[string]*retryEntry
	retryStarted bool
	retryStopped bool
	retryWake    chan struct{}
	retryStop    chan struct{}
	retryDone    chan struct{}
	retryRev     uint64
}

// NewHost constructs the delivery domain host owning obligation accounts, retry state, and slice serialization.
func NewHost(ports deliveryPorts) interface {
	HeldDeliveries() []HeldDelivery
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
} {
	return &host{
		ports:      ports,
		accounts:   map[event.SessionID]*sessionAccount{},
		claims:     map[string]bool{},
		retryQueue: map[string]*retryEntry{},
		retryWake:  make(chan struct{}, 1),
		retryStop:  make(chan struct{}),
		retryDone:  make(chan struct{}),
	}
}

// MarshalSlice encodes open delivery obligations and pending retry attempts optionally filtered by addr.
func (h *host) MarshalSlice(addr event.Address) ([]byte, error) {
	if h == nil {
		return []byte("null"), nil
	}
	wire := sliceWire{Attempts: []sliceRetry{}, Owed: make([]sliceOwed, 0)}
	type owedSnap struct {
		id, state string
		d         plugin.Delivery
		heldAt    time.Time
	}
	h.mu.Lock()
	wire.HeldSeq = h.heldSeq
	var sessions []event.SessionID
	if addr.SessionID == "" {
		for s := range h.accounts {
			sessions = append(sessions, s)
		}
	} else if h.accounts[addr.SessionID] != nil {
		sessions = []event.SessionID{addr.SessionID}
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i] < sessions[j] })
	for _, s := range sessions {
		acc := h.accounts[s]
		if acc == nil {
			continue
		}
		byID := map[string]owedSnap{}
		for id, held := range acc.held {
			if held != nil && id != "" {
				byID[id] = owedSnap{id: id, state: acc.states[id], d: held.delivery, heldAt: held.heldAt}
			}
		}
		for id, dec := range acc.declared {
			if dec != nil && id != "" {
				if _, exists := byID[id]; !exists {
					byID[id] = owedSnap{id: id, state: acc.states[id], d: dec.delivery, heldAt: dec.heldAt}
				}
			}
		}
		ids := make([]string, 0, len(byID))
		for id := range byID {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			entry := byID[id]
			if addr.SessionID != "" && !OwnedBy(entry.d.Target, addr) {
				continue
			}
			wire.Owed = append(wire.Owed, sliceOwed{
				Identity: entry.id, Content: entry.d.Content, Lineage: entry.d.Lineage,
				Agent: string(entry.d.Target.AgentID), Session: string(entry.d.Target.SessionID),
				HeldAt: entry.heldAt, State: entry.state,
			})
		}
	}
	h.mu.Unlock()

	if addr.SessionID != "" && len(wire.Owed) == 0 {
		return nil, nil
	}

	h.retryMu.Lock()
	retryIDs := make([]string, 0, len(h.retryQueue))
	byRetry := make(map[string]retryEntry, len(h.retryQueue))
	for id, r := range h.retryQueue {
		if r != nil && id != "" {
			retryIDs = append(retryIDs, id)
			byRetry[id] = *r
		}
	}
	h.retryMu.Unlock()
	sort.Strings(retryIDs)
	for _, id := range retryIDs {
		r := byRetry[id]
		if addr.SessionID != "" && !OwnedBy(r.delivery.Target, addr) {
			continue
		}
		wire.Attempts = append(wire.Attempts, sliceRetry{
			Identity: id, Content: r.delivery.Content, Lineage: r.delivery.Lineage,
			Agent: string(r.delivery.Target.AgentID), Session: string(r.delivery.Target.SessionID),
			Attempt: r.attempt,
		})
	}
	return json.Marshal(wire)
}

// RestoreSlice decodes payload and merges recovered obligations and retry attempts into this host.
func (h *host) RestoreSlice(payload []byte) error {
	if h == nil {
		return nil
	}
	var wire sliceWire
	if err := json.Unmarshal(payload, &wire); err != nil {
		return err
	}
	h.mu.Lock()
	if wire.HeldSeq > h.heldSeq {
		h.heldSeq = wire.HeldSeq
	}
	for _, owed := range wire.Owed {
		if owed.Identity == "" {
			continue
		}
		d := plugin.Delivery{
			Content: owed.Content, Lineage: owed.Lineage,
			Target: event.Address{AgentID: event.AgentID(owed.Agent), SessionID: event.SessionID(owed.Session)},
		}
		acc := h.accountLocked(d.Target.SessionID, true)
		if owed.State != "" {
			if acc.states == nil {
				acc.states = map[string]string{}
			}
			acc.states[owed.Identity] = owed.State
		}
		if StateSettled(owed.State) {
			continue
		}
		item := &heldEntry{id: owed.Identity, delivery: d, heldAt: owed.HeldAt}
		if owed.State == "" {
			if acc.declared == nil {
				acc.declared = map[string]*heldEntry{}
			}
			if _, ok := acc.declared[owed.Identity]; !ok {
				acc.declared[owed.Identity] = item
			}
			continue
		}
		if acc.held == nil {
			acc.held = map[string]*heldEntry{}
		}
		if _, ok := acc.held[owed.Identity]; !ok {
			acc.held[owed.Identity] = item
		}
	}
	for _, retry := range wire.Attempts {
		if retry.Identity == "" {
			continue
		}
		if h.restoredRedrive == nil {
			h.restoredRedrive = map[string]sliceRetry{}
		}
		h.restoredRedrive[retry.Identity] = retry
	}
	h.restored = true
	h.rev++
	h.mu.Unlock()
	h.syncMirror()
	return nil
}

type hostPort struct{ h *host }

func (p hostPort) HasSender() bool { return p.h.ports != nil && p.h.ports.HasSender() }
func (p hostPort) Send(ctx context.Context, addr event.Address, content string) error {
	return p.h.ports.Send(ctx, addr, content)
}
func (p hostPort) Settle(ctx context.Context, id string, d plugin.Delivery) error {
	return p.h.settleDelivery(ctx, id, d)
}
func (p hostPort) RestoreHeld(ctx context.Context, id string, d plugin.Delivery, heldAt time.Time, state string) error {
	return p.h.restoreHeldRecord(ctx, id, d, heldAt, state)
}
func (p hostPort) ScheduleRedrive(ctx context.Context, id string, d plugin.Delivery) {
	p.h.scheduleRedrive(ctx, id, d)
}
func (p hostPort) CancelRedrive(id string) { p.h.CancelRetry(id) }
func (p hostPort) WriteState(ctx context.Context, id string, d plugin.Delivery, state string, heldAt time.Time) error {
	return p.h.writeDeliveryState(ctx, id, d, state, heldAt)
}
func (p hostPort) NoteRefusal(ctx context.Context, id string, d plugin.Delivery) error {
	return p.h.noteRefusalRecord(ctx, id, d)
}
func (p hostPort) Hold(ctx context.Context, obligation string, d plugin.Delivery, reason, state string) (string, error) {
	return p.h.holdDelivery(ctx, obligation, d, reason, state)
}
func (p hostPort) Known(ctx context.Context, s event.SessionID, id string) (bool, error) {
	return p.h.DeliveryKnown(ctx, s, id)
}
func (p hostPort) RetireHeadless(ctx context.Context, addr event.Address, id string, d plugin.Delivery) {
	p.h.retireHeadlessDelivery(ctx, addr, id, d)
}
func (p hostPort) NoteFailure(ctx context.Context, addr event.Address, turn agent.Turn) {
	p.h.noteFailureNotice(ctx, addr, turn)
}
func (p hostPort) HeldReasonAt(addr event.Address) (string, bool) { return p.h.heldReasonAt(addr) }
func (p hostPort) Claim(id string) bool                           { return p.h.claimDelivery(id) }
func (p hostPort) Release(id string)                              { p.h.releaseDelivery(id) }
func (p hostPort) StateOf(s event.SessionID, id string) (string, bool) {
	return p.h.StateOf(s, id)
}
func (p hostPort) SettledOnChain(ctx context.Context, id string) (string, bool, error) {
	return p.h.SettledOnChain(ctx, id)
}
func (p hostPort) DeliverObligation(ctx context.Context, id string, d plugin.Delivery) (int, string) {
	return p.h.DeliverObligation(ctx, id, p.h.defaultSender(), d)
}
func (p hostPort) WriteAttempt(ctx context.Context, target event.Address, id string, attempt int, d plugin.Delivery) error {
	return p.h.WriteDeliveryRetryAttempt(ctx, target, id, attempt, d)
}
func (p hostPort) Enqueue(id string, d plugin.Delivery, attempt int) {
	p.h.ScheduleRetry(id, d, attempt)
}
func (p hostPort) ParkHeld(id string, d plugin.Delivery, heldAt time.Time) {
	p.h.ParkHeld(id, d, heldAt)
}
func (p hostPort) Infof(format string, args ...any)  { p.h.ports.Infof(format, args...) }
func (p hostPort) Warnf(format string, args ...any)  { p.h.ports.Warnf(format, args...) }
func (p hostPort) Debugf(format string, args ...any) { p.h.ports.Debugf(format, args...) }

type senderHostPort struct {
	hostPort
	sender senderPort
}

func (p senderHostPort) HasSender() bool { return p.sender != nil }
func (p senderHostPort) Send(ctx context.Context, addr event.Address, content string) error {
	if p.sender == nil {
		return p.h.ports.MissingSenderErr()
	}
	return p.sender.Send(ctx, addr, content)
}
func (p senderHostPort) DeliverOne(ctx context.Context, d plugin.Delivery) {
	p.h.DeliverObligation(ctx, "", p.sender, d)
}
func (p senderHostPort) DeliverObligation(ctx context.Context, id string, d plugin.Delivery) (int, string) {
	return p.h.DeliverObligation(ctx, id, p.sender, d)
}

func (h *host) claimDelivery(identity string) bool {
	if h == nil || identity == "" {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.claims == nil {
		h.claims = map[string]bool{}
	}
	if h.claims[identity] {
		return false
	}
	h.claims[identity] = true
	return true
}

func (h *host) releaseDelivery(identity string) {
	if h == nil || identity == "" {
		return
	}
	h.mu.Lock()
	delete(h.claims, identity)
	h.mu.Unlock()
}
