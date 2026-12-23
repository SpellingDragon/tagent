// Package checkpoint coordinates recoverable stateful consumers over one scoped
// fact store. Every registered consumer keeps one watermark per (consumer,
// scope) pair, derived checkpoints live behind FactStore.SaveCheckpoint and
// FactStore.LoadCheckpoint, restoration falls back to full replay from Seq 1
// whenever a snapshot is missing or invalid, and fact observers drain
// synchronously outside the scope fence in monotonic sequence order.
package checkpoint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"sync"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// checkpointFormatVersion is the envelope layout version this build writes and reads.
const checkpointFormatVersion = 1

// StatefulConsumer is the plugin stateful consumer contract the coordinator drives.
type StatefulConsumer = plugin.StatefulConsumer

// WaterMark names the confirmed position of one consumer inside one scope: the
// sequence and identity of the newest business fact whose state the consumer
// holds.
type WaterMark struct {
	Seq     int64
	EventID event.EventID
}

// CommitMeta carries optional observation metadata supplied to CommitFact.
type CommitMeta struct {
	// Meta overlays additional string attributes onto the observed fact metadata.
	Meta map[string]string
	// DecisionID identifies the model decision that produced the committed fact.
	DecisionID event.DecisionID
	// PromptVersion names the prompt version active when the fact was committed.
	PromptVersion string
	// ToolOrder records the ordinal position of a tool action within its decision.
	ToolOrder int
}

var (
	// ErrCorruptCheckpoint reports a checkpoint snapshot whose envelope cannot be decoded.
	ErrCorruptCheckpoint = errors.New("checkpoint: corrupt checkpoint record")
	// ErrCorruptSlice reports a consumer slice carrying unreadable payload bytes.
	ErrCorruptSlice = errors.New("checkpoint: corrupt consumer slice payload")
	// ErrEmptySlicePayload reports a consumer snapshot carrying no usable payload bytes.
	ErrEmptySlicePayload = errors.New("checkpoint: consumer answered an empty slice payload")
	// ErrInvalidConsumer reports a nil consumer or a consumer naming no name.
	ErrInvalidConsumer = errors.New("checkpoint: invalid stateful consumer")
	// ErrDuplicateConsumer reports a consumer name already registered.
	ErrDuplicateConsumer = errors.New("checkpoint: duplicate consumer name")
	// ErrNoStore reports a Consumer created without a fact store.
	ErrNoStore = errors.New("checkpoint: no fact store is attached")
)

type markKey struct {
	consumer string
	scope    durable.Scope
}

type activeDrainKey struct {
	scope durable.Scope
}

type pendingObservation struct {
	seq       int64
	ctx       context.Context
	reentrant bool
	obs       plugin.FactObservation
	done      chan struct{}
	err       error
}

// checkpointEnvelope is the JSON payload stored for one derived checkpoint in
// one scope: layout version, cut sequence and identity, and one raw JSON slice
// per consumer name.
type checkpointEnvelope struct {
	Version    int                        `json:"version"`
	CutSeq     int64                      `json:"cut_seq"`
	CutEventID event.EventID              `json:"cut_event_id"`
	Slices     map[string]json.RawMessage `json:"slices"`
}

// Consumer coordinates registered stateful consumers over one scoped fact store:
// per-(consumer, scope) watermarks, fenced fact commits, best-effort derived
// checkpoint writes, replay-backed scope restores, and lock-free synchronous
// fact observation draining.
type Consumer struct {
	store durable.FactStore

	mu          sync.Mutex
	consumers   []plugin.StatefulConsumer
	byName      map[string]plugin.StatefulConsumer
	marks       map[markKey]WaterMark
	fence       *scopeFence
	everyN      int
	dirtyScopes map[durable.Scope]struct{}
	pendingN    map[durable.Scope]int
	lastSaveErr map[durable.Scope]error
	observers   []plugin.FactObserver

	obsMu     sync.Mutex
	obsQueues map[durable.Scope][]*pendingObservation
	obsDrain  map[durable.Scope]bool
}

// ConsumerOption configures a checkpoint coordinator during construction.
type ConsumerOption func(*Consumer)

// WithEveryN configures the number of fresh committed facts per scope after
// which CommitFact attempts a best-effort checkpoint save.
func WithEveryN(n int) ConsumerOption {
	return func(c *Consumer) {
		if c == nil {
			return
		}
		if n > 0 {
			c.everyN = n
			return
		}
		c.everyN = 0
	}
}

// WithFactObservers appends post-commit fact observers to the coordinator.
func WithFactObservers(observers ...plugin.FactObserver) ConsumerOption {
	return func(c *Consumer) {
		if c == nil {
			return
		}
		c.appendObserversLocked(observers)
	}
}

// NewConsumer constructs a checkpoint coordinator over store, registers
// consumers in order, and applies opts.
func NewConsumer(store durable.FactStore, consumers []plugin.StatefulConsumer, opts ...ConsumerOption) (*Consumer, error) {
	if store == nil {
		return nil, ErrNoStore
	}
	c := &Consumer{
		store:       store,
		byName:      map[string]plugin.StatefulConsumer{},
		marks:       map[markKey]WaterMark{},
		fence:       newScopeFence(),
		dirtyScopes: map[durable.Scope]struct{}{},
		pendingN:    map[durable.Scope]int{},
		lastSaveErr: map[durable.Scope]error{},
		obsQueues:   map[durable.Scope][]*pendingObservation{},
		obsDrain:    map[durable.Scope]bool{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	for _, consumer := range consumers {
		if err := c.Register(consumer); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// AddFactObservers appends post-commit fact observers after construction.
func (c *Consumer) AddFactObservers(observers ...plugin.FactObserver) {
	if c == nil || len(observers) == 0 {
		return
	}
	c.mu.Lock()
	c.appendObserversLocked(observers)
	c.mu.Unlock()
}

// appendObserversLocked appends non-nil observers while c.mu is held or during construction.
func (c *Consumer) appendObserversLocked(observers []plugin.FactObserver) {
	for _, observer := range observers {
		if observer != nil {
			c.observers = append(c.observers, observer)
		}
	}
}

// lockScope acquires the scope fence and answers its unlock function.
func (c *Consumer) lockScope(scope durable.Scope) func() {
	c.mu.Lock()
	if c.fence == nil {
		c.fence = newScopeFence()
	}
	fence := c.fence
	c.mu.Unlock()
	return fence.lock(scope)
}

// isNilConsumer reports whether the interface value is nil or holds a nil pointer.
func isNilConsumer(consumer plugin.StatefulConsumer) bool {
	if consumer == nil {
		return true
	}
	value := reflect.ValueOf(consumer)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// Register adds one stateful consumer. A nil consumer, an empty name and a
// repeated name are refused by name.
func (c *Consumer) Register(consumer plugin.StatefulConsumer) error {
	if c == nil {
		return fmt.Errorf("%w: coordinator is nil", ErrInvalidConsumer)
	}
	if isNilConsumer(consumer) {
		return fmt.Errorf("%w: consumer is nil", ErrInvalidConsumer)
	}
	name := consumer.Name()
	if name == "" {
		return fmt.Errorf("%w: consumer name is empty", ErrInvalidConsumer)
	}
	c.mu.Lock()
	if c.byName == nil {
		c.byName = map[string]plugin.StatefulConsumer{}
	}
	if _, exists := c.byName[name]; exists {
		c.mu.Unlock()
		return fmt.Errorf("%w: %q", ErrDuplicateConsumer, name)
	}
	c.consumers = append(c.consumers, consumer)
	c.byName[name] = consumer
	c.mu.Unlock()
	return nil
}

// Consumers answers the registered consumers in registration order.
func (c *Consumer) Consumers() []plugin.StatefulConsumer {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]plugin.StatefulConsumer(nil), c.consumers...)
}

// Watermark answers the confirmed watermark of one consumer in one scope.
func (c *Consumer) Watermark(consumerName string, scope durable.Scope) (WaterMark, bool) {
	if c == nil {
		return WaterMark{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	mark, ok := c.marks[markKey{consumer: consumerName, scope: scope}]
	return mark, ok
}

// DirtyScopes answers the scopes modified since their last saved checkpoint in stable order.
func (c *Consumer) DirtyScopes() []durable.Scope {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	if len(c.dirtyScopes) == 0 {
		c.mu.Unlock()
		return nil
	}
	scopes := make([]durable.Scope, 0, len(c.dirtyScopes))
	for scope := range c.dirtyScopes {
		scopes = append(scopes, scope)
	}
	c.mu.Unlock()
	sortScopes(scopes)
	return scopes
}

// LastCheckpointError answers the most recent checkpoint failure recorded for scope.
func (c *Consumer) LastCheckpointError(scope durable.Scope) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSaveErr[scope]
}

// noteDirtyLocked marks scope as awaiting a checkpoint save.
func (c *Consumer) noteDirtyLocked(scope durable.Scope) {
	if c.dirtyScopes == nil {
		c.dirtyScopes = map[durable.Scope]struct{}{}
	}
	c.dirtyScopes[scope] = struct{}{}
}

// noteSaveErrLocked records the latest checkpoint failure for scope and keeps scope dirty.
func (c *Consumer) noteSaveErrLocked(scope durable.Scope, err error) {
	if err == nil {
		return
	}
	c.noteDirtyLocked(scope)
	if c.lastSaveErr == nil {
		c.lastSaveErr = map[durable.Scope]error{}
	}
	c.lastSaveErr[scope] = err
}

// clearSaveStateLocked clears dirty, pending count, and error state for scope after a successful save.
func (c *Consumer) clearSaveStateLocked(scope durable.Scope) {
	delete(c.dirtyScopes, scope)
	delete(c.lastSaveErr, scope)
	if c.pendingN != nil {
		delete(c.pendingN, scope)
	}
}

// applyFactLocked delivers one business fact to registered consumers under the scope fence.
func (c *Consumer) applyFactLocked(ctx context.Context, scope durable.Scope, addr event.Address, record plugin.CommittedFact) (bool, error) {
	c.mu.Lock()
	consumers := append([]plugin.StatefulConsumer(nil), c.consumers...)
	c.mu.Unlock()
	advanced := false
	for _, consumer := range consumers {
		name := consumer.Name()
		c.mu.Lock()
		prior, seen := c.marks[markKey{consumer: name, scope: scope}]
		c.mu.Unlock()
		if seen && record.Seq > 0 && record.Seq <= prior.Seq {
			continue
		}
		if err := consumer.Apply(ctx, addr, record); err != nil {
			return advanced, fmt.Errorf("checkpoint: apply fact %q to consumer %q in %s: %w", record.ID, name, scope, err)
		}
		c.mu.Lock()
		if c.marks == nil {
			c.marks = map[markKey]WaterMark{}
		}
		c.marks[markKey{consumer: name, scope: scope}] = WaterMark{Seq: record.Seq, EventID: record.ID}
		c.noteDirtyLocked(scope)
		c.mu.Unlock()
		advanced = true
	}
	return advanced, nil
}

// CommitFact appends one fact to scope, folds it into registered consumers,
// runs best-effort periodic checkpointing when WithEveryN is configured, and
// synchronously drains fact observers outside the scope fence in monotonic Seq order.
func (c *Consumer) CommitFact(ctx context.Context, scope durable.Scope, record durable.FactRecord, meta ...CommitMeta) (durable.CommittedFact, error) {
	if c == nil || c.store == nil {
		return durable.CommittedFact{}, ErrNoStore
	}
	if err := ctx.Err(); err != nil {
		return durable.CommittedFact{}, err
	}
	if err := scope.Validate(); err != nil {
		return durable.CommittedFact{}, err
	}
	addr, err := AddressOfScope(scope)
	if err != nil {
		return durable.CommittedFact{}, err
	}
	if record.Header.Scope.IsZero() {
		record.Header.Scope = scope
	} else if record.Header.Scope != scope {
		return durable.CommittedFact{}, fmt.Errorf("%w: record %q scope %s does not match target %s",
			durable.ErrScopeOwnerMismatch, record.Header.ID, record.Header.Scope, scope)
	}

	unlock := c.lockScope(scope)
	results, err := c.store.AppendCommitted(ctx, scope, record)
	if err != nil {
		unlock()
		return durable.CommittedFact{}, err
	}
	if len(results) != 1 {
		unlock()
		return durable.CommittedFact{}, fmt.Errorf("%w: append returned %d facts, want 1", durable.ErrArchiveCorrupt, len(results))
	}
	item := results[0]
	if item.Fresh {
		c.mu.Lock()
		c.noteDirtyLocked(scope)
		c.mu.Unlock()
	}

	fullRecord := record
	fullRecord.Header = item.Header
	if _, err := c.applyFactLocked(ctx, scope, addr, CommittedFactOf(fullRecord)); err != nil {
		unlock()
		return item, err
	}

	var obsItem *pendingObservation
	if item.Fresh {
		c.mu.Lock()
		if c.pendingN == nil {
			c.pendingN = map[durable.Scope]int{}
		}
		c.pendingN[scope]++
		shouldSnapshot := c.everyN > 0 && c.pendingN[scope] >= c.everyN
		hasObservers := len(c.observers) > 0
		c.mu.Unlock()

		if shouldSnapshot {
			_, _ = c.checkpointScopeLocked(ctx, scope, addr)
		}
		if hasObservers {
			obsFact := CommittedFactOf(fullRecord)
			obsFact.Meta = mergeCommitMeta(obsFact.Meta, meta)
			var (
				decisionID    event.DecisionID
				promptVersion string
				toolOrder     int
			)
			for _, extra := range meta {
				if extra.DecisionID != "" {
					decisionID = extra.DecisionID
				}
				if extra.PromptVersion != "" {
					promptVersion = extra.PromptVersion
				}
				if extra.ToolOrder != 0 {
					toolOrder = extra.ToolOrder
				}
			}
			if decisionID == "" {
				if id := obsFact.Meta["decision_id"]; id != "" {
					decisionID = event.DecisionID(id)
				}
			}
			obsItem = &pendingObservation{
				seq:       item.Header.Seq,
				ctx:       ctx,
				reentrant: isActiveDrain(ctx, scope),
				obs: plugin.FactObservation{
					Scope:         addr,
					Record:        obsFact,
					AgentID:       addr.AgentID,
					SessionID:     addr.SessionID,
					DecisionID:    decisionID,
					PromptVersion: promptVersion,
					ToolOrder:     toolOrder,
				},
				done: make(chan struct{}),
			}
			c.enqueueObservation(scope, obsItem)
		}
	}
	unlock()

	if obsItem != nil {
		if err := c.drainObservations(ctx, scope, obsItem); err != nil {
			return item, err
		}
	}
	return item, nil
}

// mergeCommitMeta clones base and overlays every non-empty CommitMeta map.
func mergeCommitMeta(base map[string]string, extras []CommitMeta) map[string]string {
	if len(extras) == 0 {
		return base
	}
	out := base
	for _, extra := range extras {
		if len(extra.Meta) == 0 {
			continue
		}
		if out == nil {
			out = make(map[string]string, len(extra.Meta))
		}
		for key, value := range extra.Meta {
			out[key] = value
		}
	}
	return out
}

// isActiveDrain reports whether ctx belongs to the goroutine already draining scope.
func isActiveDrain(ctx context.Context, scope durable.Scope) bool {
	if ctx == nil {
		return false
	}
	active, _ := ctx.Value(activeDrainKey{scope: scope}).(bool)
	return active
}

// enqueueObservation inserts item into scope's pending queue in monotonic Seq order.
func (c *Consumer) enqueueObservation(scope durable.Scope, item *pendingObservation) {
	c.obsMu.Lock()
	if c.obsQueues == nil {
		c.obsQueues = map[durable.Scope][]*pendingObservation{}
	}
	queue := c.obsQueues[scope]
	insertAt := len(queue)
	for insertAt > 0 && queue[insertAt-1].seq > item.seq {
		insertAt--
	}
	if insertAt == len(queue) {
		queue = append(queue, item)
	} else {
		queue = append(queue, nil)
		copy(queue[insertAt+1:], queue[insertAt:])
		queue[insertAt] = item
	}
	c.obsQueues[scope] = queue
	c.obsMu.Unlock()
}

// drainObservations runs queued observations for scope synchronously on the
// calling goroutine, returning immediately on re-entrant calls carrying
// activeDrainKey for scope and waiting for self.done when another goroutine
// already owns draining. Errors from re-entrant items drained by the active
// loop are joined with self.err on return.
func (c *Consumer) drainObservations(ctx context.Context, scope durable.Scope, self *pendingObservation) error {
	if isActiveDrain(ctx, scope) {
		return nil
	}
	c.obsMu.Lock()
	if c.obsDrain == nil {
		c.obsDrain = map[durable.Scope]bool{}
	}
	if c.obsDrain[scope] {
		c.obsMu.Unlock()
		select {
		case <-self.done:
			return self.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c.obsDrain[scope] = true
	c.obsMu.Unlock()

	finished := false
	var current *pendingObservation
	defer func() {
		if finished {
			return
		}
		if current != nil {
			close(current.done)
		}
		c.obsMu.Lock()
		delete(c.obsDrain, scope)
		c.obsMu.Unlock()
	}()

	var reentrantErrs []error
	for {
		c.obsMu.Lock()
		queue := c.obsQueues[scope]
		if len(queue) == 0 {
			delete(c.obsQueues, scope)
			delete(c.obsDrain, scope)
			finished = true
			c.obsMu.Unlock()
			if len(reentrantErrs) == 0 {
				return self.err
			}
			return errors.Join(append([]error{self.err}, reentrantErrs...)...)
		}
		head := queue[0]
		c.obsQueues[scope] = queue[1:]
		c.obsMu.Unlock()

		current = head
		c.mu.Lock()
		observers := append([]plugin.FactObserver(nil), c.observers...)
		c.mu.Unlock()

		obsCtx := context.WithValue(head.ctx, activeDrainKey{scope: scope}, true)
		var errs []error
		for i, observer := range observers {
			if observer == nil {
				continue
			}
			if err := observer(obsCtx, head.obs); err != nil {
				errs = append(errs, fmt.Errorf("checkpoint: fact observer %d on %s seq %d: %w", i, scope, head.seq, err))
			}
		}
		head.err = errors.Join(errs...)
		if head.reentrant && head.err != nil {
			reentrantErrs = append(reentrantErrs, head.err)
		}
		close(head.done)
		current = nil
	}
}

// ApplyFact delivers one committed business fact to every registered consumer
// and advances each consumer's watermark under the scope fence. Facts already
// covered by a consumer's watermark are skipped.
func (c *Consumer) ApplyFact(ctx context.Context, scope durable.Scope, record plugin.CommittedFact) error {
	if c == nil {
		return ErrNoStore
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	addr, err := AddressOfScope(scope)
	if err != nil {
		return err
	}
	unlock := c.lockScope(scope)
	defer unlock()
	_, err = c.applyFactLocked(ctx, scope, addr, record)
	return err
}

// CheckpointScope snapshots every registered consumer for scope under the scope
// fence and persists the encoded envelope through FactStore.SaveCheckpoint.
func (c *Consumer) CheckpointScope(ctx context.Context, scope durable.Scope) (durable.CheckpointSnapshot, error) {
	if c == nil || c.store == nil {
		return durable.CheckpointSnapshot{}, ErrNoStore
	}
	if err := ctx.Err(); err != nil {
		return durable.CheckpointSnapshot{}, err
	}
	if err := scope.Validate(); err != nil {
		return durable.CheckpointSnapshot{}, err
	}
	addr, err := AddressOfScope(scope)
	if err != nil {
		return durable.CheckpointSnapshot{}, err
	}

	unlock := c.lockScope(scope)
	defer unlock()
	return c.checkpointScopeLocked(ctx, scope, addr)
}

// CheckpointDirty saves checkpoints for every currently dirty scope in stable order.
func (c *Consumer) CheckpointDirty(ctx context.Context) error {
	if c == nil || c.store == nil {
		return ErrNoStore
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var errs []error
	for _, scope := range c.DirtyScopes() {
		if _, err := c.CheckpointScope(ctx, scope); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// checkpointScopeLocked snapshots consumers and calls SaveCheckpoint while scopeFence is held.
func (c *Consumer) checkpointScopeLocked(ctx context.Context, scope durable.Scope, addr event.Address) (durable.CheckpointSnapshot, error) {
	c.mu.Lock()
	consumers := append([]plugin.StatefulConsumer(nil), c.consumers...)
	cutSeq, cutID := c.confirmedCutLocked(scope, consumers)
	c.mu.Unlock()

	slices := make(map[string]json.RawMessage, len(consumers))
	for _, consumer := range consumers {
		name := consumer.Name()
		payload, err := consumer.Snapshot(ctx, addr)
		if err != nil {
			wrapped := fmt.Errorf("checkpoint: snapshot consumer %q in %s: %w", name, scope, err)
			c.mu.Lock()
			c.noteSaveErrLocked(scope, wrapped)
			c.mu.Unlock()
			return durable.CheckpointSnapshot{}, wrapped
		}
		trimmed := bytes.TrimSpace(payload)
		if len(payload) == 0 || len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			wrapped := fmt.Errorf("%w: consumer %q in %s", ErrEmptySlicePayload, name, scope)
			c.mu.Lock()
			c.noteSaveErrLocked(scope, wrapped)
			c.mu.Unlock()
			return durable.CheckpointSnapshot{}, wrapped
		}
		if !json.Valid(trimmed) {
			wrapped := fmt.Errorf("%w: consumer %q in %s carries unreadable JSON", ErrCorruptSlice, name, scope)
			c.mu.Lock()
			c.noteSaveErrLocked(scope, wrapped)
			c.mu.Unlock()
			return durable.CheckpointSnapshot{}, wrapped
		}
		slices[name] = append(json.RawMessage(nil), trimmed...)
	}

	body, err := encodeCheckpoint(checkpointEnvelope{
		Version:    checkpointFormatVersion,
		CutSeq:     cutSeq,
		CutEventID: cutID,
		Slices:     slices,
	})
	if err != nil {
		c.mu.Lock()
		c.noteSaveErrLocked(scope, err)
		c.mu.Unlock()
		return durable.CheckpointSnapshot{}, err
	}
	if err := c.store.SaveCheckpoint(ctx, scope, cutSeq, body); err != nil {
		wrapped := fmt.Errorf("checkpoint: save checkpoint for %s at seq %d: %w", scope, cutSeq, err)
		c.mu.Lock()
		c.noteSaveErrLocked(scope, wrapped)
		c.mu.Unlock()
		return durable.CheckpointSnapshot{}, wrapped
	}
	c.mu.Lock()
	c.clearSaveStateLocked(scope)
	c.mu.Unlock()
	return durable.CheckpointSnapshot{CutSeq: cutSeq, Payload: body}, nil
}

// encodeCheckpoint renders one checkpoint envelope as canonical JSON bytes.
func encodeCheckpoint(env checkpointEnvelope) ([]byte, error) {
	if env.Version != checkpointFormatVersion {
		return nil, fmt.Errorf("%w: envelope version %d is not %d", ErrCorruptCheckpoint, env.Version, checkpointFormatVersion)
	}
	if env.CutSeq < 0 || (env.CutSeq == 0 && env.CutEventID != "") || (env.CutSeq > 0 && env.CutEventID == "") {
		return nil, fmt.Errorf("%w: envelope cut (%d, %q) is inconsistent", ErrCorruptCheckpoint, env.CutSeq, env.CutEventID)
	}
	if env.Slices == nil {
		env.Slices = map[string]json.RawMessage{}
	}
	for name, raw := range env.Slices {
		if name == "" {
			return nil, fmt.Errorf("%w: checkpoint slice names no consumer", ErrCorruptSlice)
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return nil, fmt.Errorf("%w: consumer %q carries no payload", ErrEmptySlicePayload, name)
		}
		if !json.Valid(trimmed) {
			return nil, fmt.Errorf("%w: consumer %q carries unreadable JSON", ErrCorruptSlice, name)
		}
		env.Slices[name] = append(json.RawMessage(nil), trimmed...)
	}
	return json.Marshal(env)
}

// decodeCheckpoint reads one checkpoint snapshot payload into its envelope,
// keeping envelope syntax errors and slice payload errors apart by name.
func decodeCheckpoint(payload []byte) (checkpointEnvelope, error) {
	env := checkpointEnvelope{Slices: map[string]json.RawMessage{}}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	token, err := decoder.Token()
	if err != nil {
		return checkpointEnvelope{}, fmt.Errorf("%w: %v", ErrCorruptCheckpoint, err)
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return checkpointEnvelope{}, fmt.Errorf("%w: payload does not start a JSON object", ErrCorruptCheckpoint)
	}
	seenVersion := false
	seenSlices := false
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return checkpointEnvelope{}, fmt.Errorf("%w: %v", ErrCorruptCheckpoint, err)
		}
		key, ok := keyToken.(string)
		if !ok {
			return checkpointEnvelope{}, fmt.Errorf("%w: payload carries a non-string field name", ErrCorruptCheckpoint)
		}
		switch key {
		case "version":
			if err := decoder.Decode(&env.Version); err != nil {
				return checkpointEnvelope{}, fmt.Errorf("%w: version: %v", ErrCorruptCheckpoint, err)
			}
			seenVersion = true
		case "cut_seq":
			if err := decoder.Decode(&env.CutSeq); err != nil {
				return checkpointEnvelope{}, fmt.Errorf("%w: cut_seq: %v", ErrCorruptCheckpoint, err)
			}
		case "cut_event_id":
			if err := decoder.Decode(&env.CutEventID); err != nil {
				return checkpointEnvelope{}, fmt.Errorf("%w: cut_event_id: %v", ErrCorruptCheckpoint, err)
			}
		case "slices":
			slices, err := decodeCheckpointSlices(decoder)
			if err != nil {
				return checkpointEnvelope{}, err
			}
			env.Slices = slices
			seenSlices = true
		default:
			var discard json.RawMessage
			if err := decoder.Decode(&discard); err != nil {
				return checkpointEnvelope{}, fmt.Errorf("%w: field %q: %v", ErrCorruptCheckpoint, key, err)
			}
		}
	}
	if _, err := decoder.Token(); err != nil {
		return checkpointEnvelope{}, fmt.Errorf("%w: %v", ErrCorruptCheckpoint, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return checkpointEnvelope{}, fmt.Errorf("%w: payload carries trailing data", ErrCorruptCheckpoint)
	}
	if !seenVersion || !seenSlices {
		return checkpointEnvelope{}, fmt.Errorf("%w: payload misses version or slices", ErrCorruptCheckpoint)
	}
	if env.Version != checkpointFormatVersion {
		return checkpointEnvelope{}, fmt.Errorf("%w: payload states version %d, want %d", ErrCorruptCheckpoint, env.Version, checkpointFormatVersion)
	}
	if env.CutSeq < 0 || (env.CutSeq == 0 && env.CutEventID != "") || (env.CutSeq > 0 && env.CutEventID == "") {
		return checkpointEnvelope{}, fmt.Errorf("%w: cut (%d, %q) is inconsistent", ErrCorruptCheckpoint, env.CutSeq, env.CutEventID)
	}
	return env, nil
}

// decodeCheckpointSlices decodes the slices object of one checkpoint envelope and
// names the corrupt consumer when one slice payload cannot be read.
func decodeCheckpointSlices(decoder *json.Decoder) (map[string]json.RawMessage, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, fmt.Errorf("%w: slices: %v", ErrCorruptSlice, err)
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("%w: slices is not a JSON object", ErrCorruptSlice)
	}
	slices := map[string]json.RawMessage{}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: slices: %v", ErrCorruptSlice, err)
		}
		name, ok := keyToken.(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("%w: slices carries an empty consumer name", ErrCorruptSlice)
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, fmt.Errorf("%w: consumer %q: %v", ErrCorruptSlice, name, err)
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return nil, fmt.Errorf("%w: consumer %q carries no payload", ErrEmptySlicePayload, name)
		}
		if !json.Valid(trimmed) {
			return nil, fmt.Errorf("%w: consumer %q carries unreadable JSON", ErrCorruptSlice, name)
		}
		if _, duplicate := slices[name]; duplicate {
			return nil, fmt.Errorf("%w: slices states consumer %q twice", ErrCorruptSlice, name)
		}
		slices[name] = append(json.RawMessage(nil), trimmed...)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("%w: slices: %v", ErrCorruptSlice, err)
	}
	return slices, nil
}

// sortRecordsBySeq orders records by sequence and then identity.
func sortRecordsBySeq(records []durable.FactRecord) {
	sort.Slice(records, func(i, j int) bool {
		if records[i].Header.Seq != records[j].Header.Seq {
			return records[i].Header.Seq < records[j].Header.Seq
		}
		return records[i].Header.ID < records[j].Header.ID
	})
}

// hasFactAt reports whether records contains the exact (seq, id) cut anchor.
func hasFactAt(records []durable.FactRecord, seq int64, id event.EventID) bool {
	for _, rec := range records {
		if rec.Header.Seq == seq && rec.Header.ID == id {
			return true
		}
	}
	return false
}

// confirmedCutLocked answers the cut a checkpoint written for scope carries: the
// newest business fact every registered consumer has folded through this
// coordinator in scope. A scope where any registered consumer holds no confirmed
// watermark keeps cut zero.
func (c *Consumer) confirmedCutLocked(scope durable.Scope, consumers []plugin.StatefulConsumer) (int64, event.EventID) {
	if len(consumers) == 0 {
		return 0, ""
	}
	var minSeq int64
	var minID event.EventID
	for i, consumer := range consumers {
		mark, seen := c.marks[markKey{consumer: consumer.Name(), scope: scope}]
		if !seen {
			return 0, ""
		}
		if i == 0 || mark.Seq < minSeq || (mark.Seq == minSeq && mark.EventID < minID) {
			minSeq, minID = mark.Seq, mark.EventID
		}
	}
	if minSeq <= 0 {
		return 0, ""
	}
	return minSeq, minID
}

// RestoreScope scans the authoritative fact chain of scope and restores every
// registered consumer from the saved checkpoint snapshot when valid; any
// missing, unreadable, out-of-range, incomplete, or rejected snapshot is
// discarded in favor of resetting every consumer with "{}" and replaying from Seq 1.
func (c *Consumer) RestoreScope(ctx context.Context, scope durable.Scope) error {
	if c == nil || c.store == nil {
		return ErrNoStore
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	addr, err := AddressOfScope(scope)
	if err != nil {
		return err
	}

	unlock := c.lockScope(scope)
	defer unlock()

	records, err := c.store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil {
		return fmt.Errorf("checkpoint: scan scope %s for restore: %w", scope, err)
	}
	sortRecordsBySeq(records)
	var maxFactSeq int64
	for _, rec := range records {
		if rec.Header.Seq > maxFactSeq {
			maxFactSeq = rec.Header.Seq
		}
	}

	c.mu.Lock()
	consumers := append([]plugin.StatefulConsumer(nil), c.consumers...)
	c.mu.Unlock()

	snap, found, loadErr := c.store.LoadCheckpoint(ctx, scope)
	if err := ctx.Err(); err != nil {
		return err
	}

	usedSnapshot := false
	cutSeq := int64(0)
	cutID := event.EventID("")
	if loadErr == nil && found && snap.CutSeq >= 0 && snap.CutSeq <= maxFactSeq {
		if env, decErr := decodeCheckpoint(snap.Payload); decErr == nil && env.CutSeq == snap.CutSeq {
			anchorOK := env.CutSeq == 0 || hasFactAt(records, env.CutSeq, env.CutEventID)
			allSlicesPresent := true
			for _, consumer := range consumers {
				if _, ok := env.Slices[consumer.Name()]; !ok {
					allSlicesPresent = false
					break
				}
			}
			if anchorOK && allSlicesPresent {
				restoredOK := true
				for _, consumer := range consumers {
					sliceCopy := append([]byte(nil), env.Slices[consumer.Name()]...)
					if err := consumer.Restore(ctx, addr, sliceCopy); err != nil {
						if ctxErr := ctx.Err(); ctxErr != nil {
							return ctxErr
						}
						restoredOK = false
						break
					}
				}
				if restoredOK {
					usedSnapshot = true
					cutSeq = env.CutSeq
					cutID = env.CutEventID
				}
			}
		}
	}

	if !usedSnapshot {
		for _, consumer := range consumers {
			if err := consumer.Restore(ctx, addr, []byte("{}")); err != nil {
				return fmt.Errorf("checkpoint: reset consumer %q in %s: %w", consumer.Name(), scope, err)
			}
		}
		cutSeq = 0
		cutID = ""
	}

	tailCount := 0
	nextMarks := make([]WaterMark, len(consumers))
	for i := range consumers {
		nextMarks[i] = WaterMark{Seq: cutSeq, EventID: cutID}
	}
	for _, record := range records {
		if usedSnapshot && record.Header.Seq <= cutSeq {
			continue
		}
		tailCount++
		fact := CommittedFactOf(record)
		for i, consumer := range consumers {
			if err := consumer.Apply(ctx, addr, fact); err != nil {
				return fmt.Errorf("checkpoint: apply fact %q to consumer %q in %s: %w", record.Header.ID, consumer.Name(), scope, err)
			}
			nextMarks[i] = WaterMark{Seq: record.Header.Seq, EventID: record.Header.ID}
		}
	}

	c.mu.Lock()
	if c.marks == nil {
		c.marks = map[markKey]WaterMark{}
	}
	for i, consumer := range consumers {
		c.marks[markKey{consumer: consumer.Name(), scope: scope}] = nextMarks[i]
	}
	if !usedSnapshot || tailCount > 0 {
		c.noteDirtyLocked(scope)
	}
	if c.pendingN == nil {
		c.pendingN = map[durable.Scope]int{}
	}
	if usedSnapshot {
		c.pendingN[scope] = tailCount
	} else {
		c.pendingN[scope] = len(records)
	}
	c.mu.Unlock()
	return nil
}

// sortScopes orders scopes with the framework scope first, then sessions by agent and session.
func sortScopes(scopes []durable.Scope) {
	sort.Slice(scopes, func(i, j int) bool {
		addrI, sessionI := scopes[i].Address()
		addrJ, sessionJ := scopes[j].Address()
		if sessionI != sessionJ {
			return !sessionI
		}
		if addrI.AgentID != addrJ.AgentID {
			return addrI.AgentID < addrJ.AgentID
		}
		return addrI.SessionID < addrJ.SessionID
	})
}

// RestoreAll lists the scopes of the attached store and restores each one.
func (c *Consumer) RestoreAll(ctx context.Context) error {
	if c == nil || c.store == nil {
		return ErrNoStore
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	scopes, err := c.store.ListScopes(ctx)
	if err != nil {
		return fmt.Errorf("checkpoint: list scopes: %w", err)
	}
	sortScopes(scopes)
	for _, scope := range scopes {
		if err := c.RestoreScope(ctx, scope); err != nil {
			return err
		}
	}
	return nil
}

// CommittedFactOf converts one durable fact record to the plugin committed fact,
// copying metadata and body so callers cannot mutate stored state.
func CommittedFactOf(record durable.FactRecord) plugin.CommittedFact {
	meta := map[string]string(nil)
	if record.Header.Meta != nil {
		meta = make(map[string]string, len(record.Header.Meta))
		for key, value := range record.Header.Meta {
			meta[key] = value
		}
	}
	return plugin.CommittedFact{
		ID:            record.Header.ID,
		Seq:           record.Header.Seq,
		Timestamp:     record.Header.Timestamp,
		Type:          record.Header.Type,
		PayloadSHA256: record.Header.PayloadSHA256,
		BodyLen:       record.Header.BodyLen,
		Summary:       record.Header.Summary,
		Meta:          meta,
		Body:          append([]byte(nil), record.Body...),
	}
}

// ScopeOfAddress maps the zero address to the framework scope and a complete
// address to its session scope; a partial address is refused by name.
func ScopeOfAddress(addr event.Address) (durable.Scope, error) {
	if addr.IsZero() {
		return durable.Framework(), nil
	}
	if !addr.IsComplete() {
		return durable.Scope{}, fmt.Errorf("%w: address agent %q session %q", durable.ErrScopeIncomplete, addr.AgentID, addr.SessionID)
	}
	return durable.Session(addr), nil
}

// AddressOfScope maps one valid scope to the address consumers receive: zero
// for the framework scope, the complete session address for a session scope.
func AddressOfScope(scope durable.Scope) (event.Address, error) {
	if err := scope.Validate(); err != nil {
		return event.Address{}, err
	}
	if addr, ok := scope.Address(); ok {
		return addr, nil
	}
	return event.Address{}, nil
}

// SortAddresses orders addresses lexicographically by AgentID then SessionID.
func SortAddresses(addresses []event.Address) {
	sort.Slice(addresses, func(i, j int) bool {
		if addresses[i].AgentID != addresses[j].AgentID {
			return addresses[i].AgentID < addresses[j].AgentID
		}
		return addresses[i].SessionID < addresses[j].SessionID
	})
}
