// 契约: docs/FACT-VOCABULARY.md#families
package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// DropHeld removes a parked delivery from session without altering its terminal state entry.
func (h *host) DropHeld(session event.SessionID, identity string) {
	if h == nil || identity == "" {
		return
	}
	h.mu.Lock()
	changed := false
	if acc := h.accountLocked(session, false); acc != nil {
		if _, ok := acc.held[identity]; ok {
			delete(acc.held, identity)
			h.rev++
			changed = true
		}
	}
	h.mu.Unlock()
	if changed {
		h.syncMirror()
	}
}

func (h *host) accountLocked(session event.SessionID, create bool) *sessionAccount {
	acc := h.accounts[session]
	if acc == nil && create {
		if h.accounts == nil {
			h.accounts = map[event.SessionID]*sessionAccount{}
		}
		acc = &sessionAccount{}
		h.accounts[session] = acc
	}
	return acc
}

func (h *host) migrateRetiredRecords(ctx context.Context) error {
	log := h.ports.DurableLog()
	if log == nil {
		return nil
	}
	records, err := log.Scan(ctx, hostDeliveryPrefix)
	if err != nil {
		return fmt.Errorf("tagent: read the retired delivery records: %w", err)
	}
	keys := make([]string, 0, len(records))
	for key := range records {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		var record retiredRecord
		if err := json.Unmarshal(records[key], &record); err != nil {
			return fmt.Errorf("tagent: the delivery record %s does not unmarshal: %w", key, err)
		}
		state, known := SettlementStateOfRetired(record.Status)
		if !known {
			continue
		}
		if record.ID == "" {
			return fmt.Errorf("tagent: the delivery record %s names no identity", key)
		}
		h.noteHeldSeqNum(HeldSeqOf(record.ID))
		d := plugin.Delivery{Content: record.Content, Lineage: record.Lineage, Target: record.Target}
		if err := h.WriteDeliverySettlement(ctx, record.Target, record.ID, state, d, record.HeldAt, map[string]string{MetaMigrated: key}); err != nil {
			return fmt.Errorf("tagent: the delivery record %s did not migrate: %w", key, err)
		}
		h.ports.Infof("tagent: the retired delivery record %s migrated as %s", record.ID, state)
	}
	return nil
}

func (h *host) noteHeldSeqNum(seq uint64) {
	if h == nil || seq == 0 {
		return
	}
	h.mu.Lock()
	changed := seq > h.heldSeq
	if changed {
		h.heldSeq = seq
		h.rev++
	}
	h.mu.Unlock()
	if changed {
		h.syncMirror()
	}
}

func (h *host) heldReasonAt(addr event.Address) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	acc := h.accountLocked(addr.SessionID, false)
	if acc == nil {
		return "", false
	}
	retrying := ""
	for id, held := range acc.held {
		if held == nil || held.delivery.Target != addr {
			continue
		}
		reason, isHeld := HeldReasonOf(acc.states[id])
		if !isHeld {
			continue
		}
		if reason != ReasonRetrying {
			return reason, true
		}
		retrying = reason
	}
	if retrying != "" {
		return retrying, true
	}
	return "", false
}

func (h *host) noteHeldSeq(identity string) {
	h.noteHeldSeqNum(HeldSeqOf(identity))
}

func (h *host) stated(session event.SessionID, identity string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	acc := h.accountLocked(session, false)
	if acc == nil {
		return false
	}
	_, dec := acc.declared[identity]
	_, parked := acc.held[identity]
	_, st := acc.states[identity]
	return dec || parked || st
}

// Obligations yields all unsettled delivery obligations in sorted identity order.
func (h *host) Obligations(yield func(identity, state string, d plugin.Delivery, heldAt time.Time)) {
	if h == nil || yield == nil {
		return
	}
	type ob struct {
		id, st string
		d      plugin.Delivery
		heldAt time.Time
	}
	h.mu.Lock()
	var out []ob
	seen := map[string]bool{}
	at := func(id, st string, held *heldEntry) {
		if id == "" || seen[id] || StateSettled(st) {
			return
		}
		seen[id] = true
		item := ob{id: id, st: st}
		if held != nil {
			item.d, item.heldAt = held.delivery, held.heldAt
		}
		out = append(out, item)
	}
	for _, acc := range h.accounts {
		for id, held := range acc.held {
			at(id, acc.states[id], held)
		}
		for id, dec := range acc.declared {
			at(id, acc.states[id], dec)
		}
		for id, st := range acc.states {
			at(id, st, nil)
		}
	}
	h.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	for _, item := range out {
		yield(item.id, item.st, item.d, item.heldAt)
	}
}

// VisitAccounts visits a consistent snapshot of all held, declared, and state entries and returns the revision.
func (h *host) VisitAccounts(yield func(session event.SessionID, kind, id, state string, d plugin.Delivery, heldAt time.Time)) uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	rev := h.rev
	type snap struct {
		s         event.SessionID
		k, id, st string
		d         plugin.Delivery
		heldAt    time.Time
	}
	var items []snap
	if yield != nil {
		for s, acc := range h.accounts {
			for id, st := range acc.states {
				items = append(items, snap{s: s, k: "state", id: id, st: st})
			}
			for id, held := range acc.held {
				if held != nil {
					items = append(items, snap{s: s, k: "held", id: id, st: acc.states[id], d: held.delivery, heldAt: held.heldAt})
				}
			}
			for id, dec := range acc.declared {
				if dec != nil {
					items = append(items, snap{s: s, k: "declared", id: id, st: acc.states[id], d: dec.delivery, heldAt: dec.heldAt})
				}
			}
		}
	}
	h.mu.Unlock()
	for _, item := range items {
		yield(item.s, item.k, item.id, item.st, item.d, item.heldAt)
	}
	return rev
}

// MetaSnapshot returns heldSeq and restored flag.
func (h *host) MetaSnapshot() (uint64, bool) {
	if h == nil {
		return 0, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.heldSeq, h.restored
}

// Reduce folds one committed settlement or obligation fact into this delivery host.
func (h *host) Reduce(_ context.Context, evt event.Event) error {
	if h == nil || h.ports == nil {
		return nil
	}
	if id, state, d, heldAt, ok := ParseSettlement(evt); ok {
		h.noteHeldSeq(id)
		session := d.Target.SessionID
		if state != "" && state != StateOwed && !StateSettled(state) {
			if heldAt.IsZero() {
				heldAt = evt.Timestamp
			}
			h.ParkHeld(id, d, heldAt)
		}
		if StateSettled(state) {
			h.DropHeld(session, id)
		}
		h.NoteDeliveryState(session, id, state)
		return nil
	}
	if id, d, ok := ParseDeclaredObligation(evt); ok {
		h.noteHeldSeq(id)
		if d.Target.SessionID != "" {
			h.ports.EnterSessionFence(d.Target)
			defer h.ports.LeaveSessionFence(d.Target)
		}
		h.DeclareObligation(evt)
	}
	return nil
}

// DeclareObligation registers one declared obligation onto the session account after resolving its target binding.
func (h *host) DeclareObligation(evt event.Event) {
	if h == nil || h.ports == nil {
		return
	}
	id, d, ok := ParseDeclaredObligation(evt)
	if !ok {
		return
	}
	heldAt := evt.Timestamp
	if heldAt.IsZero() {
		heldAt = time.Now()
	}
	session := d.Target.SessionID
	if h.stated(session, id) {
		return
	}
	target, refusal := AcceptTarget(d.Target, h.ports.ActiveBindings(session))
	if refusal != "" {
		h.NoteDeliveryState(session, id, StateRefused)
		h.ports.Warnf("tagent: the delivery of %s against %s was refused at its acceptance: %s", id, session, refusal)
		return
	}
	d.Target = target
	h.mu.Lock()
	acc := h.accountLocked(session, true)
	if acc.declared == nil {
		acc.declared = map[string]*heldEntry{}
	}
	changed := false
	if _, stated := acc.declared[id]; !stated {
		acc.declared[id] = &heldEntry{id: id, delivery: d, heldAt: heldAt}
		h.rev++
		changed = true
	}
	h.mu.Unlock()
	if changed {
		h.syncMirror()
	}
}

// ReplayFacts seeds retry attempts and replays committed delivery facts past each chain cut.
func (h *host) ReplayFacts(ctx context.Context) (map[string]int, error) {
	attempts := map[string]int{}
	h.mu.Lock()
	for id, r := range h.restoredRedrive {
		if id != "" && r.Attempt > attempts[id] {
			attempts[id] = r.Attempt
		}
	}
	h.mu.Unlock()
	h.retryMu.Lock()
	for id, r := range h.retryQueue {
		if r != nil && id != "" && r.attempt > attempts[id] {
			attempts[id] = r.attempt
		}
	}
	h.retryMu.Unlock()
	if h.ports == nil || !h.ports.HasTier() {
		return attempts, nil
	}
	allowed := map[int]bool{}
	for _, partition := range h.ports.RegisteredPartitions() {
		allowed[partition] = true
	}
	err := h.ports.EachPastCut(ctx, CheckpointSliceName, func(stored ledger.StoredEvent) error {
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
		return h.Reduce(ctx, evt)
	})
	if err != nil {
		return nil, err
	}
	return attempts, nil
}

func (h *host) restoreOne(ctx context.Context, identity, state string, d plugin.Delivery, heldAt, factTime time.Time) error {
	session := d.Target.SessionID
	if StateSettled(state) {
		h.DropHeld(session, identity)
		h.NoteDeliveryState(session, identity, state)
		return nil
	}
	if state != "" && state != StateOwed {
		stamp := heldAt
		if stamp.IsZero() {
			stamp = factTime
		}
		h.ParkHeld(identity, d, stamp)
		h.NoteDeliveryState(session, identity, state)
		h.ports.Infof("tagent: the delivery %s stands %s beside the restart", identity, state)
		return nil
	}
	if d.Content == "" {
		return fmt.Errorf("tagent: the owed delivery %s carries no body and no settlement fact states it", identity)
	}
	if d.Target.AgentID != h.ports.EntryAgent() {
		h.retireHeadlessDelivery(ctx, d.Target, identity, d)
		return nil
	}
	if !h.claimDelivery(identity) {
		return nil
	}
	defer h.releaseDelivery(identity)
	if !h.ports.HasSender() {
		h.ports.Warnf("tagent: the owed delivery of %s waits for an outbound sender", identity)
		return nil
	}
	if _, cause := h.DeliverObligation(ctx, identity, h.defaultSender(), d); cause != "" {
		h.ports.Warnf("tagent: the owed delivery of %s still stands owed: %s", identity, cause)
		return nil
	}
	h.ports.Infof("tagent: the owed delivery of %s was delivered beside the restart", identity)
	return nil
}

// RestorePending migrates retired KV records and restores open obligations from durable storage.
func (h *host) RestorePending(ctx context.Context) error {
	if h == nil || h.ports == nil {
		return nil
	}
	if err := h.migrateRetiredRecords(ctx); err != nil {
		return err
	}
	return h.RestoreEventified(ctx)
}

// RestoreEventified replays settlement facts past chain cuts and reconciles unsettled obligations.
func (h *host) RestoreEventified(ctx context.Context) error {
	if h == nil || h.ports == nil {
		return nil
	}
	attempts, err := h.ReplayFacts(ctx)
	if err != nil {
		return err
	}
	type ob struct {
		id, state string
		d         plugin.Delivery
		heldAt    time.Time
		factTime  time.Time
	}
	var list []ob
	h.Obligations(func(id, state string, d plugin.Delivery, heldAt time.Time) {
		list = append(list, ob{id: id, state: state, d: d, heldAt: heldAt})
	})
	resumed := make(map[string]event.SessionID)
	for _, cur := range list {
		if cur.state == "" || cur.d.Content == "" {
			evt, st, d, heldAt, stated, err := NewestSettlement(ctx, cur.id, func(c context.Context, k event.EventID) (event.Event, bool, error) {
				return h.settlementFactInSession(c, cur.d.Target, k)
			})
			if err != nil {
				return err
			}
			if stated {
				cur.state, cur.d, cur.heldAt, cur.factTime = st, d, heldAt, evt.Timestamp
			}
		}
		if err := h.restoreOne(ctx, cur.id, cur.state, cur.d, cur.heldAt, cur.factTime); err != nil {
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
		if st, known := h.StateOf(resumed[identity], identity); !known || st != HeldStateOf(ReasonRetrying) {
			continue
		}
		d, _, parked := h.Parked(identity)
		if !parked {
			continue
		}
		attempt := attempts[identity]
		if attempt >= RetryLimit {
			if writeErr := h.writeDeliveryState(ctx, identity, d, HeldStateOf(ReasonRetryExhausted), time.Time{}); writeErr != nil {
				h.ports.Warnf("tagent: the exhausted retry state of %s did not commit beside the restart: %v", identity, writeErr)
			}
			h.ports.Infof("tagent: the redelivery of %s refused beside the restart: the chain records %d attempts at the bound", identity, attempt)
			continue
		}
		h.ScheduleRetry(identity, d, attempt)
	}
	return nil
}

// RestoreUnconsumed migrates retired delivery records, replays open obligations, and resumes restored retry entries.
func (h *host) RestoreUnconsumed(ctx context.Context) error {
	if err := h.RestorePending(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	redrives := h.restoredRedrive
	h.restoredRedrive = nil
	h.mu.Unlock()
	ids := make([]string, 0, len(redrives))
	for id := range redrives {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := redrives[id]
		if st, ok := h.StateOf(event.SessionID(r.Session), id); ok && StateSettled(st) {
			continue
		}
		h.ScheduleRetry(id, plugin.Delivery{
			Content: r.Content, Lineage: r.Lineage,
			Target: event.Address{AgentID: event.AgentID(r.Agent), SessionID: event.SessionID(r.Session)},
		}, r.Attempt)
	}
	return nil
}
