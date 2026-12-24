package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

type obligation struct {
	id       string
	state    string
	reason   string
	delivery plugin.DeliveryPayload
	attempt  int
	heldAt   time.Time
	seq      int64
}

type retryEntry struct {
	id      string
	attempt int
	due     time.Time
}

type snapshotWire struct {
	Obligations []obligationWire `json:"obligations"`
}

type obligationWire struct {
	ID            string            `json:"id"`
	State         string            `json:"state"`
	Reason        string            `json:"reason,omitempty"`
	Target        event.Address     `json:"target"`
	Content       string            `json:"content,omitempty"`
	TriggerSource string            `json:"trigger_source,omitempty"`
	Meta          map[string]string `json:"meta,omitempty"`
	Attempt       int               `json:"attempt,omitempty"`
	HeldAtMs      int64             `json:"held_at_ms,omitempty"`
	RetryAtMs     int64             `json:"retry_at_ms,omitempty"`
}

// Option configures one delivery consumer at construction.
type Option func(*Consumer)

// WithFlow attaches one composed plugin flow whose Delivery stage rules deliveries.
func WithFlow(flow *plugin.Flow) Option {
	return func(c *Consumer) {
		if c != nil {
			c.flow = flow
		}
	}
}

// WithRetryLimit overrides the redelivery attempt budget.
func WithRetryLimit(limit int) Option {
	return func(c *Consumer) {
		if c != nil && limit > 0 {
			c.retryLimit = limit
		}
	}
}

// WithBackoff overrides the base delay before the first redelivery attempt.
func WithBackoff(unit time.Duration) Option {
	return func(c *Consumer) {
		if c != nil && unit > 0 {
			c.backoffUnit = unit
		}
	}
}

// WithClock overrides the clock the consumer reads.
func WithClock(now func() time.Time) Option {
	return func(c *Consumer) {
		if c != nil && now != nil {
			c.now = now
		}
	}
}

// WithFactCommitter attaches the scoped fact committer used to persist settlement facts.
func WithFactCommitter(committer plugin.ScopedFactCommitter) Option {
	return func(c *Consumer) {
		if c != nil {
			c.committer = committer
		}
	}
}

// Consumer is the delivery stateful consumer and obligation executor. It
// composes the single-layer fact store, the outbound sender and the delivery
// hook pipeline directly without a host callback bag.
type Consumer struct {
	mu          sync.Mutex
	store       durable.FactStore
	committer   plugin.ScopedFactCommitter
	sender      Sender
	hook        plugin.DeliveryHook
	flow        *plugin.Flow
	retryLimit  int
	backoffUnit time.Duration
	now         func() time.Time
	obligations map[string]*obligation
	retries     map[string]*retryEntry
	inflight    map[string]chan struct{}
}

var _ plugin.StatefulConsumer = (*Consumer)(nil)

// NewConsumer constructs one delivery consumer over store, sender and options.
func NewConsumer(store durable.FactStore, sender Sender, opts ...Option) *Consumer {
	c := &Consumer{
		store:       store,
		sender:      sender,
		retryLimit:  RetryLimit,
		backoffUnit: BackoffUnit,
		now:         time.Now,
		obligations: map[string]*obligation{},
		retries:     map[string]*retryEntry{},
		inflight:    map[string]chan struct{}{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Name reports the stateful consumer name of the delivery ledger.
func (c *Consumer) Name() string { return ConsumerName }

// SetFlow attaches the composed plugin flow whose delivery hook rules outbound bodies.
func (c *Consumer) SetFlow(flow *plugin.Flow) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.flow = flow
	c.mu.Unlock()
}

// deliveryHook answers the unified delivery hook this consumer runs before sending.
func (c *Consumer) deliveryHook() plugin.DeliveryHook {
	c.mu.Lock()
	flow := c.flow
	hook := c.hook
	c.mu.Unlock()
	if flow != nil && flow.Delivery != nil {
		return flow.Delivery
	}
	if hook != nil {
		return hook
	}
	return plugin.ComposePre[plugin.DeliveryPayload]()
}

// Apply folds one committed delivery settlement fact into the in-memory ledger.
func (c *Consumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if c == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if record.Type != SettlementType {
		return nil
	}
	parsed, err := decodeSettlementBody(record.Body)
	if err != nil {
		return fmt.Errorf("delivery: apply fact %q: %w", record.ID, err)
	}
	if !parsed.Target.IsComplete() && scope.IsComplete() {
		parsed.Target = scope
	}
	c.mu.Lock()
	c.adoptLocked(parsed, record.Seq, time.Time{})
	c.mu.Unlock()
	return nil
}

// adoptLocked folds one settlement record into memory.
func (c *Consumer) adoptLocked(rec SettlementRecord, seq int64, due time.Time) {
	state := rec.State
	if state == "" {
		state = StateOwed
	}
	now := c.now().UTC()
	cur := c.obligations[rec.Obligation]
	if cur != nil && cur.seq > 0 && seq > 0 && seq < cur.seq {
		return
	}
	if cur != nil && cur.seq > 0 && seq > 0 && cur.seq == seq && cur.state == state {
		return
	}
	if cur != nil && StateSettled(cur.state) {
		if cur.state == state {
			if seq > cur.seq {
				cur.seq = seq
			}
			return
		}
		return
	}
	payload := plugin.DeliveryPayload{
		ObligationID:  rec.Obligation,
		Target:        rec.Target,
		Content:       rec.Content,
		TriggerSource: rec.TriggerSource,
		Meta:          cloneMeta(rec.Meta),
	}
	if cur == nil {
		cur = &obligation{id: rec.Obligation, heldAt: now}
		c.obligations[rec.Obligation] = cur
	}
	cur.state = state
	cur.reason = rec.Reason
	cur.delivery = payload
	if rec.Attempt > 0 {
		cur.attempt = rec.Attempt
	}
	if cur.heldAt.IsZero() {
		cur.heldAt = now
	}
	if seq > 0 {
		cur.seq = seq
	}
	if StateSettled(state) {
		delete(c.retries, rec.Obligation)
		return
	}
	if state == HeldStateOf(ReasonRetrying) {
		if due.IsZero() {
			due = now.Add(BackoffWait(c.backoffUnit, retryBackoffAttempt(cur.attempt)))
		}
		c.retries[rec.Obligation] = &retryEntry{id: rec.Obligation, attempt: cur.attempt, due: due}
		return
	}
	delete(c.retries, rec.Obligation)
}

// retryBackoffAttempt answers the zero-based backoff index of one attempt count.
func retryBackoffAttempt(attempt int) int {
	if attempt <= 1 {
		return 0
	}
	return attempt - 1
}

// Snapshot answers the unsettled obligations of a complete session scope as
// explicit JSON, or an empty obligation list for the zero framework scope.
func (c *Consumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if c == nil {
		return []byte(`{"obligations":[]}`), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.IsZero() {
		return []byte(`{"obligations":[]}`), nil
	}
	if !scope.IsComplete() {
		return nil, fmt.Errorf("%w: incomplete scope %v", ErrCorruptSnapshot, scope)
	}
	c.mu.Lock()
	items := make([]obligationWire, 0)
	for _, ob := range c.obligations {
		if ob == nil || !StateUnsettled(ob.state) {
			continue
		}
		if !scopeMatchesAddress(scope, ob.delivery.Target) {
			continue
		}
		item := obligationWire{
			ID:            ob.id,
			State:         ob.state,
			Reason:        ob.reason,
			Target:        ob.delivery.Target,
			Content:       ob.delivery.Content,
			TriggerSource: ob.delivery.TriggerSource,
			Meta:          cloneMeta(ob.delivery.Meta),
			Attempt:       ob.attempt,
		}
		if !ob.heldAt.IsZero() {
			item.HeldAtMs = ob.heldAt.UnixMilli()
		}
		if entry, ok := c.retries[ob.id]; ok && entry != nil && !entry.due.IsZero() {
			item.RetryAtMs = entry.due.UnixMilli()
		}
		items = append(items, item)
	}
	c.mu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return json.Marshal(snapshotWire{Obligations: items})
}

// Restore replaces the in-memory state of one complete session scope with the
// stored payload. The zero framework scope carries no delivery obligations; it
// accepts only empty payloads and leaves all session obligations untouched.
func (c *Consumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if c == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !scope.IsZero() && !scope.IsComplete() {
		return fmt.Errorf("%w: incomplete scope %v", ErrCorruptSnapshot, scope)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("%w: empty payload", ErrCorruptSnapshot)
	}
	var wire snapshotWire
	if err := json.Unmarshal(trimmed, &wire); err != nil {
		return fmt.Errorf("%w: %v", ErrCorruptSnapshot, err)
	}
	if scope.IsZero() {
		if len(wire.Obligations) > 0 {
			return fmt.Errorf("%w: framework scope carries session obligations", ErrCorruptSnapshot)
		}
		return nil
	}
	now := c.now().UTC()
	type restoredItem struct {
		rec       SettlementRecord
		heldAtMs  int64
		retryAtMs int64
	}
	restored := make([]restoredItem, 0, len(wire.Obligations))
	seen := map[string]bool{}
	for _, item := range wire.Obligations {
		if item.ID == "" {
			return fmt.Errorf("%w: obligation names no identity", ErrCorruptSnapshot)
		}
		if seen[item.ID] {
			return fmt.Errorf("%w: obligation %q appears twice", ErrCorruptSnapshot, item.ID)
		}
		seen[item.ID] = true
		state := item.State
		if state == "" {
			state = StateOwed
		}
		if !StateUnsettled(state) {
			continue
		}
		if state != StateOwed {
			if _, held := HeldReasonOf(state); !held {
				return fmt.Errorf("%w: obligation %q names unknown state %q", ErrCorruptSnapshot, item.ID, state)
			}
		}
		target := item.Target
		if !target.IsComplete() {
			target = scope
		}
		if !scopeMatchesAddress(scope, target) {
			return fmt.Errorf("%w: obligation %q targets another scope", ErrCorruptSnapshot, item.ID)
		}
		restored = append(restored, restoredItem{
			rec: SettlementRecord{
				Obligation:    item.ID,
				State:         state,
				Reason:        item.Reason,
				Target:        target,
				Content:       item.Content,
				TriggerSource: item.TriggerSource,
				Meta:          cloneMeta(item.Meta),
				Attempt:       item.Attempt,
			},
			heldAtMs:  item.HeldAtMs,
			retryAtMs: item.RetryAtMs,
		})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, ob := range c.obligations {
		if ob == nil || scopeMatchesAddress(scope, ob.delivery.Target) {
			delete(c.obligations, id)
		}
	}
	for id := range c.retries {
		ob := c.obligations[id]
		if ob == nil || scopeMatchesAddress(scope, ob.delivery.Target) {
			delete(c.retries, id)
		}
	}
	for _, item := range restored {
		ob := &obligation{
			id:       item.rec.Obligation,
			state:    item.rec.State,
			reason:   item.rec.Reason,
			delivery: plugin.DeliveryPayload{ObligationID: item.rec.Obligation, Target: item.rec.Target, Content: item.rec.Content, TriggerSource: item.rec.TriggerSource, Meta: cloneMeta(item.rec.Meta)},
			attempt:  item.rec.Attempt,
			heldAt:   now,
		}
		if item.heldAtMs > 0 {
			ob.heldAt = time.UnixMilli(item.heldAtMs).UTC()
		}
		c.obligations[ob.id] = ob
		if ob.state == HeldStateOf(ReasonRetrying) {
			due := now.Add(BackoffWait(c.backoffUnit, retryBackoffAttempt(ob.attempt)))
			if item.retryAtMs > 0 {
				due = time.UnixMilli(item.retryAtMs).UTC()
			}
			c.retries[ob.id] = &retryEntry{id: ob.id, attempt: ob.attempt, due: due}
		}
	}
	return nil
}

// scopeMatchesAddress reports whether one target belongs to a complete session scope.
func scopeMatchesAddress(scope, target event.Address) bool {
	return scope.IsComplete() && target == scope
}

// recordSettlement persists one settlement fact and folds it into memory.
func (c *Consumer) recordSettlement(ctx context.Context, rec SettlementRecord) error {
	if c == nil {
		return nil
	}
	if rec.Obligation == "" {
		return fmt.Errorf("%w: settlement names no obligation", ErrCorruptRecord)
	}
	if rec.State == "" {
		rec.State = StateOwed
	}
	if !rec.Target.IsComplete() {
		return fmt.Errorf("%w: obligation %q names no complete target", ErrCorruptRecord, rec.Obligation)
	}
	c.mu.Lock()
	if cur := c.obligations[rec.Obligation]; cur != nil && StateSettled(cur.state) {
		c.mu.Unlock()
		return nil
	}
	committer := c.committer
	store := c.store
	c.mu.Unlock()
	var committedSeq int64
	if committer != nil || store != nil {
		body, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		factID := rec.FactID()
		ts := c.now().UTC()
		summary := SettlementSummary + " " + rec.Obligation + " " + rec.State
		meta := map[string]string{
			MetaIdentity:      rec.Obligation,
			MetaState:         rec.State,
			MetaReason:        rec.Reason,
			MetaTargetAgent:   string(rec.Target.AgentID),
			MetaTargetSession: string(rec.Target.SessionID),
		}
		if committer != nil {
			committed, err := committer.CommitFact(ctx, plugin.PendingFact{
				ID:        factID,
				Target:    rec.Target,
				Timestamp: ts,
				Type:      SettlementType,
				Summary:   summary,
				Meta:      meta,
				Body:      body,
			})
			if err != nil {
				return fmt.Errorf("delivery: record settlement %s: %w", factID, err)
			}
			committedSeq = committed.Seq
		} else {
			record := durable.FactRecord{
				Header: durable.FactHeader{
					ID:        factID,
					Scope:     durable.Session(rec.Target),
					Timestamp: ts,
					Type:      SettlementType,
					BodyLen:   int64(len(body)),
					Summary:   summary,
					Meta:      meta,
				},
				Body: body,
			}
			committed, err := store.AppendCommitted(ctx, record.Header.Scope, record)
			if err != nil {
				return fmt.Errorf("delivery: record settlement %s: %w", factID, err)
			}
			if len(committed) > 0 {
				committedSeq = committed[0].Header.Seq
			}
		}
	}
	c.mu.Lock()
	c.adoptLocked(rec, committedSeq, time.Time{})
	c.mu.Unlock()
	return nil
}

// releaseInflight removes obligation's in-flight barrier and wakes waiters.
func (c *Consumer) releaseInflight(obligation string, done chan struct{}) {
	c.mu.Lock()
	if cur, ok := c.inflight[obligation]; ok && cur == done {
		delete(c.inflight, obligation)
	}
	c.mu.Unlock()
	close(done)
}

// StateOf answers the current state of one obligation, including terminal states.
func (c *Consumer) StateOf(obligation string) (string, bool) {
	if c == nil || obligation == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ob := c.obligations[obligation]
	if ob == nil {
		return "", false
	}
	return ob.state, true
}

// Obligations answers the unsettled obligations in identity order.
func (c *Consumer) Obligations() []Obligation {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	out := make([]Obligation, 0)
	for _, ob := range c.obligations {
		if ob == nil || !StateUnsettled(ob.state) {
			continue
		}
		out = append(out, Obligation{ID: ob.id, State: ob.state, Reason: ob.reason, Delivery: ob.delivery, Attempt: ob.attempt, HeldAt: ob.heldAt})
	}
	c.mu.Unlock()
	sortObligations(out)
	return out
}

// HeldDeliveries answers the obligations currently parked for review in identity order.
func (c *Consumer) HeldDeliveries() []HeldDelivery {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	out := make([]HeldDelivery, 0)
	for _, ob := range c.obligations {
		if ob == nil {
			continue
		}
		if _, held := HeldReasonOf(ob.state); !held {
			continue
		}
		out = append(out, HeldDelivery{ID: ob.id, Delivery: ob.delivery, HeldAt: ob.heldAt})
	}
	c.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// PendingRetries answers the queued automatic redeliveries in identity order.
func (c *Consumer) PendingRetries() []RetryEntry {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	out := make([]RetryEntry, 0, len(c.retries))
	for id, entry := range c.retries {
		if entry == nil {
			continue
		}
		out = append(out, RetryEntry{ID: id, Attempt: entry.attempt, Due: entry.due})
	}
	c.mu.Unlock()
	sortRetries(out)
	return out
}

// Deliver runs the delivery hook pipeline and sends one obligation.
func (c *Consumer) Deliver(ctx context.Context, obligation string, d plugin.DeliveryPayload) (int, string) {
	return ExecuteObligation(ctx, c, obligation, d)
}

// RunDueRetries executes queued redeliveries whose due time is not after now.
func (c *Consumer) RunDueRetries(ctx context.Context, now time.Time) (int, error) {
	if c == nil {
		return 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	type dueItem struct {
		id      string
		attempt int
		due     time.Time
	}
	c.mu.Lock()
	var due []dueItem
	for id, entry := range c.retries {
		ob := c.obligations[id]
		if ob == nil || ob.state != HeldStateOf(ReasonRetrying) || entry == nil {
			delete(c.retries, id)
			continue
		}
		if !entry.due.After(now) {
			due = append(due, dueItem{id: id, attempt: entry.attempt, due: entry.due})
		}
	}
	c.mu.Unlock()
	sort.Slice(due, func(i, j int) bool { return due[i].id < due[j].id })
	executed := 0
	for _, item := range due {
		if err := ctx.Err(); err != nil {
			return executed, err
		}
		c.mu.Lock()
		ob := c.obligations[item.id]
		entry := c.retries[item.id]
		if ob == nil || ob.state != HeldStateOf(ReasonRetrying) || entry == nil || entry.due.After(now) {
			c.mu.Unlock()
			continue
		}
		if _, busy := c.inflight[item.id]; busy {
			c.mu.Unlock()
			continue
		}
		d := ob.delivery
		c.mu.Unlock()
		executeObligation(ctx, c, item.id, d, modeRetry)
		executed++
	}
	return executed, nil
}

// Hold parks one obligation for approval without calling the sender.
func (c *Consumer) Hold(ctx context.Context, obligation string, d plugin.DeliveryPayload, reason string) error {
	if c == nil {
		return nil
	}
	if obligation == "" {
		return fmt.Errorf("%w: empty identity", ErrDeliveryNotFound)
	}
	if reason == "" {
		reason = ReasonApproval
	}
	d.ObligationID = obligation
	if c.isTerminalLocal(obligation) {
		return nil
	}
	return c.recordSettlement(ctx, SettlementRecord{
		Obligation:    obligation,
		State:         HeldStateOf(reason),
		Reason:        reason,
		Target:        d.Target,
		Content:       d.Content,
		TriggerSource: d.TriggerSource,
		Meta:          cloneMeta(d.Meta),
	})
}

// Settle records a landed sent settlement for one obligation.
func (c *Consumer) Settle(ctx context.Context, obligation string, d plugin.DeliveryPayload) error {
	if c == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if obligation == "" {
		return fmt.Errorf("%w: empty identity", ErrDeliveryNotFound)
	}
	d.ObligationID = obligation
	for {
		c.mu.Lock()
		if c.inflight == nil {
			c.inflight = map[string]chan struct{}{}
		}
		if wait, busy := c.inflight[obligation]; busy {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if ob := c.obligations[obligation]; ob != nil && StateSettled(ob.state) {
			c.mu.Unlock()
			return nil
		}
		done := make(chan struct{})
		c.inflight[obligation] = done
		c.mu.Unlock()
		defer c.releaseInflight(obligation, done)
		return c.recordSettlement(ctx, SettlementRecord{
			Obligation:    obligation,
			State:         StateSent,
			Target:        d.Target,
			Content:       d.Content,
			TriggerSource: d.TriggerSource,
			Meta:          cloneMeta(d.Meta),
		})
	}
}

// Refuse records a terminal operator refusal for one held obligation.
// When the obligation is currently in flight, Refuse waits for that execution
// to finish (or ctx to cancel) and becomes a no-op if a terminal state landed,
// preserving the single-terminal invariant.
func (c *Consumer) Refuse(ctx context.Context, obligation string) error {
	if c == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for {
		c.mu.Lock()
		if c.inflight == nil {
			c.inflight = map[string]chan struct{}{}
		}
		if wait, busy := c.inflight[obligation]; busy {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		ob := c.obligations[obligation]
		if ob == nil {
			c.mu.Unlock()
			return fmt.Errorf("%w: %s", ErrDeliveryNotFound, obligation)
		}
		if StateSettled(ob.state) {
			c.mu.Unlock()
			return nil
		}
		d := ob.delivery
		reason := ob.reason
		done := make(chan struct{})
		c.inflight[obligation] = done
		c.mu.Unlock()
		defer c.releaseInflight(obligation, done)
		return c.recordSettlement(ctx, SettlementRecord{
			Obligation:    obligation,
			State:         StateRefused,
			Reason:        reason,
			Target:        d.Target,
			Content:       d.Content,
			TriggerSource: d.TriggerSource,
			Meta:          cloneMeta(d.Meta),
		})
	}
}

// Approve reruns one held obligation through the pipeline and sends it when allowed.
func (c *Consumer) Approve(ctx context.Context, obligation string) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	ob := c.obligations[obligation]
	if ob == nil {
		c.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrDeliveryNotFound, obligation)
	}
	d := ob.delivery
	c.mu.Unlock()
	outcome, cause := executeObligation(ctx, c, obligation, d, modeApprove)
	if outcome != OutcomeSent {
		return fmt.Errorf("delivery: approval of %s did not land: %s", obligation, cause)
	}
	return nil
}

// isTerminalLocal reports whether obligation already reached a terminal state in memory.
func (c *Consumer) isTerminalLocal(obligation string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ob := c.obligations[obligation]
	return ob != nil && StateSettled(ob.state)
}
