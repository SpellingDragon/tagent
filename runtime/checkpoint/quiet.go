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
	"runtime"
	"sort"
	"sync"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// checkpointFormatVersion is the envelope layout version this build writes and reads.
const checkpointFormatVersion = 1

// waterMark names the confirmed position of one consumer inside one scope: the
// sequence and identity of the newest business fact whose state the consumer
// holds.
type waterMark struct {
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
	// ErrObserverPanic reports a fact observer that panicked while draining an observation.
	ErrObserverPanic = errors.New("checkpoint: fact observer panicked")
	// ErrScopeTainted reports a scope whose in-memory consumer state failed rollback and cannot be snapshotted until RestoreScope succeeds.
	ErrScopeTainted = errors.New("checkpoint: scope memory state is tainted")
)

type markKey struct {
	consumer string
	scope    durable.Scope
}

type drainFrameKey struct{}

type drainFrame struct {
	scope             durable.Scope
	root              *pendingObservation
	triggeredByParent bool
	prev              *drainFrame
}

type appliedConsumerRecord struct {
	consumer  plugin.StatefulConsumer
	name      string
	priorMark waterMark
	hadPrior  bool
}

type pendingObservation struct {
	seq             int64
	ctx             context.Context
	owner           *pendingObservation
	obs             plugin.FactObservation
	done            chan struct{}
	doneClosed      bool
	selfDone        bool
	pendingChildren int
	errs            []error
	err             error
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

	mu            sync.Mutex
	consumers     []plugin.StatefulConsumer
	byName        map[string]plugin.StatefulConsumer
	marks         map[markKey]waterMark
	fence         *scopeFence
	everyN        int
	dirtyScopes   map[durable.Scope]struct{}
	pendingN      map[durable.Scope]int
	observedSeq   map[durable.Scope]int64
	taintedScopes map[durable.Scope]error
	observers     []plugin.FactObserver

	obsMu             sync.Mutex
	obsQueues         map[durable.Scope][]*pendingObservation
	obsDrain          map[durable.Scope]bool
	obsDrainOwner     map[durable.Scope]uint64
	obsGoroutineFrame map[uint64]*drainFrame
	obsWaitTarget     map[uint64]durable.Scope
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
		for _, observer := range observers {
			if observer != nil {
				c.observers = append(c.observers, observer)
			}
		}
	}
}

// NewConsumer constructs a checkpoint coordinator over store, registers
// consumers in order, and applies opts.
func NewConsumer(store durable.FactStore, consumers []plugin.StatefulConsumer, opts ...ConsumerOption) (*Consumer, error) {
	if store == nil {
		return nil, ErrNoStore
	}
	c := &Consumer{
		store:             store,
		byName:            map[string]plugin.StatefulConsumer{},
		marks:             map[markKey]waterMark{},
		fence:             newScopeFence(),
		dirtyScopes:       map[durable.Scope]struct{}{},
		pendingN:          map[durable.Scope]int{},
		observedSeq:       map[durable.Scope]int64{},
		taintedScopes:     map[durable.Scope]error{},
		obsQueues:         map[durable.Scope][]*pendingObservation{},
		obsDrain:          map[durable.Scope]bool{},
		obsDrainOwner:     map[durable.Scope]uint64{},
		obsGoroutineFrame: map[uint64]*drainFrame{},
		obsWaitTarget:     map[uint64]durable.Scope{},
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

// noteDirtyLocked marks scope as awaiting a checkpoint save.
func (c *Consumer) noteDirtyLocked(scope durable.Scope) {
	if c.dirtyScopes == nil {
		c.dirtyScopes = map[durable.Scope]struct{}{}
	}
	c.dirtyScopes[scope] = struct{}{}
}

// clearSaveStateLocked clears dirty and pending count state for scope after a successful save.
func (c *Consumer) clearSaveStateLocked(scope durable.Scope) {
	delete(c.dirtyScopes, scope)
	if c.pendingN != nil {
		delete(c.pendingN, scope)
	}
}

func verifyContiguousRecords(scope durable.Scope, records []durable.FactRecord) error {
	for i, rec := range records {
		wantSeq := int64(i + 1)
		if rec.Header.Seq != wantSeq {
			return fmt.Errorf("%w: scope %s fact chain breaks contiguous sequence at index %d: got seq %d, want %d",
				durable.ErrArchiveCorrupt, scope, i, rec.Header.Seq, wantSeq)
		}
	}
	return nil
}

// applyFactLocked delivers one business fact to registered consumers under the
// scope fence, committing watermarks only when every consumer succeeds across a
// contiguous sequence step and rolling back already-applied consumers (or
// tainting scope) on partial failure.
func (c *Consumer) applyFactLocked(ctx context.Context, scope durable.Scope, addr event.Address, record plugin.CommittedFact) (bool, error) {
	if record.Seq <= 0 {
		return false, fmt.Errorf("%w: apply fact %q in %s carries non-positive seq %d",
			durable.ErrArchiveCorrupt, record.ID, scope, record.Seq)
	}
	c.mu.Lock()
	if taintErr := c.taintedScopes[scope]; taintErr != nil {
		c.mu.Unlock()
		return false, fmt.Errorf("%w: scope %s: %w", ErrScopeTainted, scope, taintErr)
	}
	consumers := append([]plugin.StatefulConsumer(nil), c.consumers...)
	priorMarks := make([]waterMark, len(consumers))
	hadPriors := make([]bool, len(consumers))
	for i, consumer := range consumers {
		priorMarks[i], hadPriors[i] = c.marks[markKey{consumer: consumer.Name(), scope: scope}]
	}
	c.mu.Unlock()

	applied := make([]appliedConsumerRecord, 0, len(consumers))
	rollbackIfNeeded := func(cause error) (bool, error) {
		if len(applied) > 0 {
			rollbackCtx := context.WithoutCancel(ctx)
			if rollbackErr := c.rollbackAppliedConsumersLocked(rollbackCtx, scope, addr, applied); rollbackErr != nil {
				c.mu.Lock()
				if c.taintedScopes == nil {
					c.taintedScopes = map[durable.Scope]error{}
				}
				c.taintedScopes[scope] = rollbackErr
				c.mu.Unlock()
				return false, errors.Join(cause, rollbackErr)
			}
		}
		return false, cause
	}
	for i, consumer := range consumers {
		name := consumer.Name()
		priorSeq := int64(0)
		if hadPriors[i] {
			priorSeq = priorMarks[i].Seq
			if record.Seq < priorSeq {
				continue
			}
			if record.Seq == priorSeq {
				if record.ID != priorMarks[i].EventID {
					return rollbackIfNeeded(fmt.Errorf("%w: consumer %q in %s watermark (%d, %q) conflicts with (%d, %q)",
						durable.ErrArchiveCorrupt, name, scope, priorSeq, priorMarks[i].EventID, record.Seq, record.ID))
				}
				continue
			}
		}
		if record.Seq != priorSeq+1 {
			return rollbackIfNeeded(fmt.Errorf("%w: consumer %q in %s expected contiguous seq %d, got %d (fact %q)",
				durable.ErrArchiveCorrupt, name, scope, priorSeq+1, record.Seq, record.ID))
		}
		if err := consumer.Apply(ctx, addr, record); err != nil {
			applyErr := fmt.Errorf("checkpoint: apply fact %q to consumer %q in %s: %w", record.ID, name, scope, err)
			return rollbackIfNeeded(applyErr)
		}
		applied = append(applied, appliedConsumerRecord{
			consumer:  consumer,
			name:      name,
			priorMark: priorMarks[i],
			hadPrior:  hadPriors[i],
		})
	}
	if len(applied) == 0 {
		return false, nil
	}
	c.mu.Lock()
	if c.marks == nil {
		c.marks = map[markKey]waterMark{}
	}
	for _, entry := range applied {
		c.marks[markKey{consumer: entry.name, scope: scope}] = waterMark{Seq: record.Seq, EventID: record.ID}
	}
	c.noteDirtyLocked(scope)
	c.mu.Unlock()
	return true, nil
}

// rollbackAppliedConsumersLocked restores consumers mutated earlier in a failed
// applyFactLocked pass back to their pre-call confirmed watermarks under the scope fence.
func (c *Consumer) rollbackAppliedConsumersLocked(ctx context.Context, scope durable.Scope, addr event.Address, applied []appliedConsumerRecord) error {
	if c.store == nil {
		return ErrNoStore
	}
	records, err := c.store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil {
		return fmt.Errorf("checkpoint: scan scope %s for rollback: %w", scope, err)
	}
	sortRecordsBySeq(records)
	if err := verifyContiguousRecords(scope, records); err != nil {
		return err
	}
	maxFactSeq := int64(len(records))
	env, hasEnv, err := c.loadValidCheckpoint(ctx, scope, records, maxFactSeq)
	if err != nil {
		return err
	}
	for _, entry := range applied {
		targetSeq := int64(0)
		if entry.hadPrior {
			targetSeq = entry.priorMark.Seq
		}
		if targetSeq > 0 && !hasFactAt(records, entry.priorMark.Seq, entry.priorMark.EventID) {
			return fmt.Errorf("checkpoint: rollback consumer %q in %s: missing confirmed fact seq %d id %q",
				entry.name, scope, entry.priorMark.Seq, entry.priorMark.EventID)
		}
		if err := restoreConsumerUpTo(ctx, scope, addr, entry.consumer, records, env, hasEnv, targetSeq); err != nil {
			return err
		}
	}
	return nil
}

// restoreConsumerUpTo resets one consumer from a valid checkpoint slice (when
// its cut does not exceed targetSeq) or "{}" and replays facts through targetSeq.
func restoreConsumerUpTo(ctx context.Context, scope durable.Scope, addr event.Address, consumer plugin.StatefulConsumer, records []durable.FactRecord, env checkpointEnvelope, hasEnv bool, targetSeq int64) error {
	name := consumer.Name()
	startSeq := int64(0)
	usedSnapshot := false
	if hasEnv && env.CutSeq <= targetSeq {
		if slice, ok := env.Slices[name]; ok {
			sliceCopy := append([]byte(nil), slice...)
			if err := consumer.Restore(ctx, addr, sliceCopy); err == nil {
				usedSnapshot = true
				startSeq = env.CutSeq
			} else if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
		}
	}
	if !usedSnapshot {
		if err := consumer.Restore(ctx, addr, []byte("{}")); err != nil {
			return fmt.Errorf("checkpoint: rollback reset consumer %q in %s: %w", name, scope, err)
		}
		startSeq = 0
	}
	for _, record := range records {
		if record.Header.Seq <= startSeq {
			continue
		}
		if record.Header.Seq > targetSeq {
			break
		}
		if err := consumer.Apply(ctx, addr, CommittedFactOf(record)); err != nil {
			return fmt.Errorf("checkpoint: rollback replay fact %q to consumer %q in %s: %w", record.Header.ID, name, scope, err)
		}
	}
	return nil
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

	item, obsItems, commitErr := c.commitFactFenced(ctx, scope, addr, record, meta)
	if len(obsItems) > 0 {
		if drainErr := c.drainObservations(ctx, scope, obsItems); drainErr != nil {
			if commitErr != nil {
				return item, errors.Join(commitErr, drainErr)
			}
			return item, drainErr
		}
	}
	if commitErr != nil {
		return item, commitErr
	}
	return item, nil
}

func (c *Consumer) commitFactFenced(ctx context.Context, scope durable.Scope, addr event.Address, record durable.FactRecord, meta []CommitMeta) (durable.CommittedFact, []*pendingObservation, error) {
	unlock := c.lockScope(scope)
	defer unlock()

	c.mu.Lock()
	if taintErr := c.taintedScopes[scope]; taintErr != nil {
		c.mu.Unlock()
		return durable.CommittedFact{}, nil, fmt.Errorf("%w: scope %s: %w", ErrScopeTainted, scope, taintErr)
	}
	c.mu.Unlock()

	results, err := c.store.AppendCommitted(ctx, scope, record)
	if err != nil {
		return durable.CommittedFact{}, nil, err
	}
	if len(results) != 1 {
		return durable.CommittedFact{}, nil, fmt.Errorf("%w: append returned %d facts, want 1", durable.ErrArchiveCorrupt, len(results))
	}
	item := results[0]

	c.mu.Lock()
	hasConsumers := len(c.consumers) > 0
	var minPriorSeq int64
	if hasConsumers {
		for i, consumer := range c.consumers {
			mark, seen := c.marks[markKey{consumer: consumer.Name(), scope: scope}]
			seq := int64(0)
			if seen {
				seq = mark.Seq
			}
			if i == 0 || seq < minPriorSeq {
				minPriorSeq = seq
			}
		}
	}
	c.mu.Unlock()

	var obsItems []*pendingObservation
	if hasConsumers && item.Header.Seq > 1 && minPriorSeq < item.Header.Seq-1 {
		tail, err := c.loadPendingTailLocked(ctx, scope, minPriorSeq, item.Header)
		if err != nil {
			return item, nil, err
		}
		for _, tailRec := range tail {
			applied, err := c.applyFactLocked(ctx, scope, addr, CommittedFactOf(tailRec))
			if err != nil {
				return item, obsItems, err
			}
			if obs := c.afterApplyLocked(ctx, scope, addr, tailRec, nil, applied, false, true); obs != nil {
				obsItems = append(obsItems, obs)
			}
		}
	}

	fullRecord := record
	fullRecord.Header = item.Header
	applied, err := c.applyFactLocked(ctx, scope, addr, CommittedFactOf(fullRecord))
	if err != nil {
		return item, obsItems, err
	}
	if obs := c.afterApplyLocked(ctx, scope, addr, fullRecord, meta, applied, item.Fresh, hasConsumers); obs != nil {
		obsItems = append(obsItems, obs)
	}
	return item, obsItems, nil
}

func (c *Consumer) loadPendingTailLocked(ctx context.Context, scope durable.Scope, minPriorSeq int64, target durable.FactHeader) ([]durable.FactRecord, error) {
	query := durable.ScanQuery{Scope: scope}
	if minPriorSeq > 0 {
		query.Offset = int(minPriorSeq)
	}
	records, err := c.store.Scan(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: scan scope %s for catch-up: %w", scope, err)
	}
	sortRecordsBySeq(records)
	if !hasFactAt(records, target.Seq, target.ID) {
		return nil, fmt.Errorf("%w: scope %s missing committed fact (%d, %q) while catching up from seq %d",
			durable.ErrArchiveCorrupt, scope, target.Seq, target.ID, minPriorSeq)
	}
	tail := make([]durable.FactRecord, 0, len(records))
	wantSeq := minPriorSeq + 1
	for _, rec := range records {
		if rec.Header.Seq <= minPriorSeq {
			continue
		}
		if rec.Header.Seq >= target.Seq {
			break
		}
		if rec.Header.Seq != wantSeq {
			return nil, fmt.Errorf("%w: scope %s catch-up breaks contiguous sequence: got seq %d, want %d",
				durable.ErrArchiveCorrupt, scope, rec.Header.Seq, wantSeq)
		}
		if rec.Header.ID == target.ID {
			return nil, fmt.Errorf("%w: scope %s fact %q appears at both seq %d and seq %d",
				durable.ErrArchiveCorrupt, scope, target.ID, rec.Header.Seq, target.Seq)
		}
		tail = append(tail, rec)
		wantSeq++
	}
	if wantSeq != target.Seq {
		return nil, fmt.Errorf("%w: scope %s catch-up ended at seq %d, want %d",
			durable.ErrArchiveCorrupt, scope, wantSeq-1, target.Seq-1)
	}
	return tail, nil
}

func (c *Consumer) afterApplyLocked(ctx context.Context, scope durable.Scope, addr event.Address, fullRecord durable.FactRecord, meta []CommitMeta, applied bool, fresh bool, hasConsumers bool) *pendingObservation {
	seq := fullRecord.Header.Seq
	c.mu.Lock()
	shouldEmit := false
	if hasConsumers {
		if applied && seq > c.observedSeq[scope] {
			if c.observedSeq == nil {
				c.observedSeq = map[durable.Scope]int64{}
			}
			c.observedSeq[scope] = seq
			shouldEmit = true
		}
	} else if fresh {
		shouldEmit = true
		if seq == c.observedSeq[scope]+1 {
			if c.observedSeq == nil {
				c.observedSeq = map[durable.Scope]int64{}
			}
			c.observedSeq[scope] = seq
		}
	}
	if !shouldEmit {
		c.mu.Unlock()
		return nil
	}
	c.noteDirtyLocked(scope)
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
	if !hasObservers {
		return nil
	}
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
	obsItem := &pendingObservation{
		seq: seq,
		ctx: ctx,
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
	c.enqueueObservation(ctx, scope, obsItem)
	return obsItem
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

func currentGoroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	rest := buf[:n]
	const prefix = "goroutine "
	if len(rest) <= len(prefix) {
		return 0
	}
	for i := 0; i < len(prefix); i++ {
		if rest[i] != prefix[i] {
			return 0
		}
	}
	var id uint64
	hasDigit := false
	for _, b := range rest[len(prefix):] {
		if b < '0' || b > '9' {
			break
		}
		hasDigit = true
		id = id*10 + uint64(b-'0')
	}
	if !hasDigit {
		return 0
	}
	return id
}

// drainFrameOf extracts the calling goroutine's active observation drain stack from ctx.
func drainFrameOf(ctx context.Context) *drainFrame {
	if ctx == nil {
		return nil
	}
	frame, _ := ctx.Value(drainFrameKey{}).(*drainFrame)
	return frame
}

func reentrantDrainInfoFromFrame(frame *drainFrame, scope durable.Scope) (sameScope bool, owner *pendingObservation) {
	if frame == nil {
		return false, nil
	}
	ownChain := true
	for f := frame; f != nil; f = f.prev {
		if f.scope == scope {
			if ownChain {
				return true, f.root
			}
			return true, nil
		}
		if !f.triggeredByParent {
			ownChain = false
		}
	}
	return false, nil
}

// reentrantDrainInfo reports whether ctx is executing inside an active observer
// drain on scope and returns the owning root observation when attributable.
func reentrantDrainInfo(ctx context.Context, scope durable.Scope) (sameScope bool, owner *pendingObservation) {
	return reentrantDrainInfoFromFrame(drainFrameOf(ctx), scope)
}

func (c *Consumer) wouldWaitCycleLocked(waiter uint64, target durable.Scope) bool {
	if waiter == 0 {
		return false
	}
	visited := make(map[uint64]struct{})
	curScope := target
	for {
		owner := c.obsDrainOwner[curScope]
		if owner == 0 {
			return false
		}
		if owner == waiter {
			return true
		}
		if _, seen := visited[owner]; seen {
			return false
		}
		visited[owner] = struct{}{}
		nextScope, waiting := c.obsWaitTarget[owner]
		if !waiting {
			return false
		}
		curScope = nextScope
	}
}

func isOwnedByBatch(head *pendingObservation, batch []*pendingObservation) bool {
	for _, item := range batch {
		if head == item || head.owner == item {
			return true
		}
	}
	return false
}

func allDoneLocked(items []*pendingObservation) bool {
	for _, item := range items {
		if !item.doneClosed {
			return false
		}
	}
	return true
}

func joinErrors(errs []error) error {
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	default:
		return errors.Join(errs...)
	}
}

func joinPendingErrorsLocked(items []*pendingObservation) error {
	var errs []error
	for _, item := range items {
		if item.err != nil {
			errs = append(errs, item.err)
		}
	}
	return joinErrors(errs)
}

func waitPendingObservations(ctx context.Context, items []*pendingObservation) error {
	var errs []error
	for _, item := range items {
		select {
		case <-item.done:
			if item.err != nil {
				errs = append(errs, item.err)
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return joinErrors(errs)
}

// enqueueObservation inserts item into scope's pending queue in monotonic Seq
// order and links it to owner when the commit re-entered scope.
func (c *Consumer) enqueueObservation(ctx context.Context, scope durable.Scope, item *pendingObservation) {
	sameScope, owner := reentrantDrainInfo(ctx, scope)
	c.obsMu.Lock()
	if !sameScope && c.obsDrain[scope] {
		if gid := currentGoroutineID(); gid != 0 && c.obsDrainOwner[scope] == gid {
			_, owner = reentrantDrainInfoFromFrame(c.obsGoroutineFrame[gid], scope)
		}
	}
	if c.obsQueues == nil {
		c.obsQueues = map[durable.Scope][]*pendingObservation{}
	}
	if owner != nil {
		item.owner = owner
		owner.pendingChildren++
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

// invokeFactObserver runs one observer and converts panics into wrapped ErrObserverPanic errors.
func invokeFactObserver(ctx context.Context, observer plugin.FactObserver, scope durable.Scope, seq int64, index int, obs plugin.FactObservation) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%w: fact observer %d on %s seq %d: %v", ErrObserverPanic, index, scope, seq, recovered)
		}
	}()
	if callErr := observer(ctx, obs); callErr != nil {
		return fmt.Errorf("checkpoint: fact observer %d on %s seq %d: %w", index, scope, seq, callErr)
	}
	return nil
}

// closePendingLocked finalizes item.err and closes item.done once while c.obsMu is held.
func closePendingLocked(item *pendingObservation) {
	if item == nil || item.doneClosed {
		return
	}
	item.err = errors.Join(item.errs...)
	item.doneClosed = true
	close(item.done)
}

// completeObservationLocked attributes errs to head and closes its root barrier
// once the root and every re-entrant child observation have drained.
func completeObservationLocked(head *pendingObservation, errs []error) {
	if head.owner == nil {
		head.errs = append(head.errs, errs...)
		head.selfDone = true
		if head.pendingChildren == 0 {
			closePendingLocked(head)
		}
		return
	}
	root := head.owner
	root.errs = append(root.errs, errs...)
	if root.pendingChildren > 0 {
		root.pendingChildren--
	}
	head.errs = append(head.errs, errs...)
	head.selfDone = true
	closePendingLocked(head)
	if root.selfDone && root.pendingChildren == 0 {
		closePendingLocked(root)
	}
}

// drainObservations runs queued observations for scope synchronously on the
// calling goroutine, returning immediately on same-scope re-entry or when
// waiting on another scope's drainer would form a cross-scope cycle.
func (c *Consumer) drainObservations(ctx context.Context, scope durable.Scope, obsItems []*pendingObservation) error {
	if len(obsItems) == 0 {
		return nil
	}
	sameScope, _ := reentrantDrainInfo(ctx, scope)
	if sameScope {
		return nil
	}
	gid := currentGoroutineID()
	c.obsMu.Lock()
	if c.obsDrain == nil {
		c.obsDrain = map[durable.Scope]bool{}
	}
	if c.obsDrain[scope] {
		if gid != 0 && c.obsDrainOwner[scope] == gid {
			c.obsMu.Unlock()
			return nil
		}
		if allDoneLocked(obsItems) {
			err := joinPendingErrorsLocked(obsItems)
			c.obsMu.Unlock()
			return err
		}
		if c.wouldWaitCycleLocked(gid, scope) {
			c.obsMu.Unlock()
			return nil
		}
		if gid != 0 {
			if c.obsWaitTarget == nil {
				c.obsWaitTarget = map[uint64]durable.Scope{}
			}
			c.obsWaitTarget[gid] = scope
		}
		c.obsMu.Unlock()
		waitErr := waitPendingObservations(ctx, obsItems)
		if gid != 0 {
			c.obsMu.Lock()
			delete(c.obsWaitTarget, gid)
			c.obsMu.Unlock()
		}
		return waitErr
	}
	c.obsDrain[scope] = true
	if gid != 0 {
		if c.obsDrainOwner == nil {
			c.obsDrainOwner = map[durable.Scope]uint64{}
		}
		c.obsDrainOwner[scope] = gid
	}
	drainerBaseFrame := drainFrameOf(ctx)
	var savedGoroutineFrame *drainFrame
	if gid != 0 {
		savedGoroutineFrame = c.obsGoroutineFrame[gid]
		if drainerBaseFrame == nil {
			drainerBaseFrame = savedGoroutineFrame
		}
	}
	c.obsMu.Unlock()

	finished := false
	var current *pendingObservation
	defer func() {
		if finished {
			return
		}
		abortErr := fmt.Errorf("%w: observation drain aborted on %s", ErrObserverPanic, scope)
		c.obsMu.Lock()
		remaining := c.obsQueues[scope]
		delete(c.obsQueues, scope)
		delete(c.obsDrain, scope)
		delete(c.obsDrainOwner, scope)
		if gid != 0 {
			if savedGoroutineFrame == nil {
				delete(c.obsGoroutineFrame, gid)
			} else {
				c.obsGoroutineFrame[gid] = savedGoroutineFrame
			}
		}
		if current != nil {
			root := current
			if current.owner != nil {
				root = current.owner
			}
			root.errs = append(root.errs, abortErr)
			root.selfDone = true
			root.pendingChildren = 0
			closePendingLocked(current)
			closePendingLocked(root)
		}
		for _, item := range remaining {
			root := item
			if item.owner != nil {
				root = item.owner
			}
			root.errs = append(root.errs, abortErr)
			root.selfDone = true
			root.pendingChildren = 0
			closePendingLocked(item)
			closePendingLocked(root)
		}
		c.obsMu.Unlock()
	}()

	for {
		c.obsMu.Lock()
		queue := c.obsQueues[scope]
		if len(queue) == 0 {
			delete(c.obsQueues, scope)
			delete(c.obsDrain, scope)
			delete(c.obsDrainOwner, scope)
			finished = true
			resultErr := joinPendingErrorsLocked(obsItems)
			c.obsMu.Unlock()
			return resultErr
		}
		head := queue[0]
		c.obsQueues[scope] = queue[1:]
		c.obsMu.Unlock()

		current = head
		c.mu.Lock()
		observers := append([]plugin.FactObserver(nil), c.observers...)
		c.mu.Unlock()

		root := head
		if head.owner != nil {
			root = head.owner
		}
		frame := &drainFrame{
			scope:             scope,
			root:              root,
			triggeredByParent: isOwnedByBatch(head, obsItems),
			prev:              drainerBaseFrame,
		}
		obsCtx := context.WithValue(head.ctx, drainFrameKey{}, frame)
		if gid != 0 {
			c.obsMu.Lock()
			if c.obsGoroutineFrame == nil {
				c.obsGoroutineFrame = map[uint64]*drainFrame{}
			}
			c.obsGoroutineFrame[gid] = frame
			c.obsMu.Unlock()
		}
		var errs []error
		for i, observer := range observers {
			if observer == nil {
				continue
			}
			if err := invokeFactObserver(obsCtx, observer, scope, head.seq, i, head.obs); err != nil {
				errs = append(errs, err)
			}
		}
		c.obsMu.Lock()
		if gid != 0 {
			if savedGoroutineFrame == nil {
				delete(c.obsGoroutineFrame, gid)
			} else {
				c.obsGoroutineFrame[gid] = savedGoroutineFrame
			}
		}
		completeObservationLocked(head, errs)
		c.obsMu.Unlock()
		current = nil
	}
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

// checkpointScopeLocked snapshots consumers and calls SaveCheckpoint while scopeFence is held.
func (c *Consumer) checkpointScopeLocked(ctx context.Context, scope durable.Scope, addr event.Address) (durable.CheckpointSnapshot, error) {
	c.mu.Lock()
	if taintErr := c.taintedScopes[scope]; taintErr != nil {
		c.noteDirtyLocked(scope)
		c.mu.Unlock()
		return durable.CheckpointSnapshot{}, fmt.Errorf("%w: scope %s: %w", ErrScopeTainted, scope, taintErr)
	}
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
			c.noteDirtyLocked(scope)
			c.mu.Unlock()
			return durable.CheckpointSnapshot{}, wrapped
		}
		trimmed := bytes.TrimSpace(payload)
		if len(payload) == 0 || len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			wrapped := fmt.Errorf("%w: consumer %q in %s", ErrEmptySlicePayload, name, scope)
			c.mu.Lock()
			c.noteDirtyLocked(scope)
			c.mu.Unlock()
			return durable.CheckpointSnapshot{}, wrapped
		}
		if !json.Valid(trimmed) {
			wrapped := fmt.Errorf("%w: consumer %q in %s carries unreadable JSON", ErrCorruptSlice, name, scope)
			c.mu.Lock()
			c.noteDirtyLocked(scope)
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
		c.noteDirtyLocked(scope)
		c.mu.Unlock()
		return durable.CheckpointSnapshot{}, err
	}
	if err := c.store.SaveCheckpoint(ctx, scope, cutSeq, body); err != nil {
		wrapped := fmt.Errorf("checkpoint: save checkpoint for %s at seq %d: %w", scope, cutSeq, err)
		c.mu.Lock()
		c.noteDirtyLocked(scope)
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

// loadValidCheckpoint loads and validates the saved checkpoint envelope for
// scope against records up to maxFactSeq. Unreadable or out-of-range snapshots
// answer ok=false so callers fall back to replay from Seq 1.
func (c *Consumer) loadValidCheckpoint(ctx context.Context, scope durable.Scope, records []durable.FactRecord, maxFactSeq int64) (checkpointEnvelope, bool, error) {
	snap, found, loadErr := c.store.LoadCheckpoint(ctx, scope)
	if err := ctx.Err(); err != nil {
		return checkpointEnvelope{}, false, err
	}
	if loadErr != nil || !found || snap.CutSeq < 0 || snap.CutSeq > maxFactSeq {
		return checkpointEnvelope{}, false, nil
	}
	env, decErr := decodeCheckpoint(snap.Payload)
	if decErr != nil || env.CutSeq != snap.CutSeq {
		return checkpointEnvelope{}, false, nil
	}
	if env.CutSeq > 0 && !hasFactAt(records, env.CutSeq, env.CutEventID) {
		return checkpointEnvelope{}, false, nil
	}
	return env, true, nil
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
	return c.restoreScopeLocked(ctx, scope, addr)
}

// restoreScopeLocked restores every registered consumer for scope under the
// scope fence and clears any taint recorded on scope once restoration succeeds.
func (c *Consumer) restoreScopeLocked(ctx context.Context, scope durable.Scope, addr event.Address) error {
	records, err := c.store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil {
		return fmt.Errorf("checkpoint: scan scope %s for restore: %w", scope, err)
	}
	sortRecordsBySeq(records)
	if err := verifyContiguousRecords(scope, records); err != nil {
		return err
	}
	maxFactSeq := int64(len(records))

	c.mu.Lock()
	consumers := append([]plugin.StatefulConsumer(nil), c.consumers...)
	c.mu.Unlock()

	env, hasEnv, err := c.loadValidCheckpoint(ctx, scope, records, maxFactSeq)
	if err != nil {
		return err
	}

	usedSnapshot := false
	cutSeq := int64(0)
	cutID := event.EventID("")
	if hasEnv {
		allSlicesPresent := true
		for _, consumer := range consumers {
			if _, ok := env.Slices[consumer.Name()]; !ok {
				allSlicesPresent = false
				break
			}
		}
		if allSlicesPresent {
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
	nextMarks := make([]waterMark, len(consumers))
	for i := range consumers {
		nextMarks[i] = waterMark{Seq: cutSeq, EventID: cutID}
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
			nextMarks[i] = waterMark{Seq: record.Header.Seq, EventID: record.Header.ID}
		}
	}

	c.mu.Lock()
	if c.marks == nil {
		c.marks = map[markKey]waterMark{}
	}
	for i, consumer := range consumers {
		c.marks[markKey{consumer: consumer.Name(), scope: scope}] = nextMarks[i]
	}
	if c.observedSeq == nil {
		c.observedSeq = map[durable.Scope]int64{}
	}
	if maxFactSeq > c.observedSeq[scope] {
		c.observedSeq[scope] = maxFactSeq
	}
	delete(c.taintedScopes, scope)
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
