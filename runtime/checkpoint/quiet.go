// Package checkpoint coordinates recoverable stateful consumers over one scoped
// fact store. Every registered consumer keeps one watermark per (consumer,
// scope) pair, snapshots answer explicit JSON state for every scope, and
// restoration replaces one scope's whole state before replaying the facts past
// that consumer's own cut.
package checkpoint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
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

var (
	// ErrCorruptCheckpoint reports a checkpoint record whose envelope cannot be decoded.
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
	// ErrScopeListerUnsupported reports a fact store that lists no scopes.
	ErrScopeListerUnsupported = errors.New("checkpoint: fact store lists no scopes")
)

type markKey struct {
	consumer string
	scope    durable.Scope
}

// checkpointEnvelope is the JSON body of one checkpoint fact in one scope: the
// layout version, the scope's cut sequence and fact identity, and one raw JSON
// payload per consumer name.
type checkpointEnvelope struct {
	Version    int                        `json:"version"`
	CutSeq     int64                      `json:"cut_seq"`
	CutEventID event.EventID              `json:"cut_event_id"`
	Slices     map[string]json.RawMessage `json:"slices"`
}

// Consumer coordinates registered stateful consumers over one scoped fact store:
// per-(consumer, scope) watermarks, fenced fact commits, salted checkpoint
// snapshot writes, automatic history rotation, and scope restores.
type Consumer struct {
	store durable.FactStore

	mu              sync.Mutex
	consumers       []plugin.StatefulConsumer
	byName          map[string]plugin.StatefulConsumer
	marks           map[markKey]WaterMark
	fence           *scopeFence
	rotateThreshold int64
	dirtyScopes     map[durable.Scope]struct{}
	gens            map[durable.Scope]uint64
	maxSeq          map[durable.Scope]int64
	seeded          map[durable.Scope]bool
	rotatedFloor    map[durable.Scope]int64
}

// DefaultRotateThreshold is the default active frame span before CheckpointScope rotates old frames to history.
const DefaultRotateThreshold int64 = 512

// ConsumerOption configures a checkpoint coordinator during construction.
type ConsumerOption func(*Consumer)

// WithRotateThreshold configures the active frame span that triggers history rotation.
func WithRotateThreshold(frames int64) ConsumerOption {
	return func(c *Consumer) {
		if c != nil && frames > 0 {
			c.rotateThreshold = frames
		}
	}
}

// FactCommitterFunc commits one durable fact record and returns its assigned header and freshness.
type FactCommitterFunc = func(ctx context.Context, record durable.FactRecord) (durable.CommittedFact, error)

// FactCommitterBinder receives the coordinator commit entry during consumer registration.
type FactCommitterBinder interface {
	BindFactCommitter(FactCommitterFunc)
}

// NewConsumer constructs a checkpoint coordinator over store.
func NewConsumer(store durable.FactStore, opts ...ConsumerOption) *Consumer {
	c := &Consumer{
		store:           store,
		byName:          map[string]plugin.StatefulConsumer{},
		marks:           map[markKey]WaterMark{},
		fence:           newScopeFence(),
		rotateThreshold: DefaultRotateThreshold,
		dirtyScopes:     map[durable.Scope]struct{}{},
		gens:            map[durable.Scope]uint64{},
		maxSeq:          map[durable.Scope]int64{},
		seeded:          map[durable.Scope]bool{},
		rotatedFloor:    map[durable.Scope]int64{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.rotateThreshold <= 0 {
		c.rotateThreshold = DefaultRotateThreshold
	}
	return c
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
	if binder, ok := consumer.(FactCommitterBinder); ok {
		binder.BindFactCommitter(c.CommitFact)
	}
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

// DirtyScopes answers the scopes modified since their last checkpoint in stable order.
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

// noteDirtyLocked marks scope as awaiting a checkpoint.
func (c *Consumer) noteDirtyLocked(scope durable.Scope) {
	if c.dirtyScopes == nil {
		c.dirtyScopes = map[durable.Scope]struct{}{}
	}
	c.dirtyScopes[scope] = struct{}{}
}

// noteMaxSeqLocked raises the tracked high-water sequence of scope.
func (c *Consumer) noteMaxSeqLocked(scope durable.Scope, seq int64) {
	if c.maxSeq == nil {
		c.maxSeq = map[durable.Scope]int64{}
	}
	if seq > c.maxSeq[scope] {
		c.maxSeq[scope] = seq
	}
}

// noteGenLocked raises the tracked checkpoint generation salt of scope.
func (c *Consumer) noteGenLocked(scope durable.Scope, gen uint64) {
	if c.gens == nil {
		c.gens = map[durable.Scope]uint64{}
	}
	if gen > c.gens[scope] {
		c.gens[scope] = gen
	}
}

// noteRotatedFloorLocked raises the tracked rotation floor of scope.
func (c *Consumer) noteRotatedFloorLocked(scope durable.Scope, floor int64) {
	if floor <= 0 {
		return
	}
	if c.rotatedFloor == nil {
		c.rotatedFloor = map[durable.Scope]int64{}
	}
	if floor > c.rotatedFloor[scope] {
		c.rotatedFloor[scope] = floor
	}
}

// scanScopeHeadersForBoot prefers active.log headers and falls back to full scan when no checkpoint is present.
func (c *Consumer) scanScopeHeadersForBoot(ctx context.Context, scope durable.Scope) ([]durable.FactRecord, bool, error) {
	if activeScanner, ok := c.store.(ledger.ActiveHeaderScanner); ok {
		activeHeaders, err := activeScanner.ScanActiveHeaders(ctx, scope)
		if err != nil {
			return nil, false, err
		}
		for _, rec := range activeHeaders {
			if rec.Header.Type == event.TypeCheckpoint {
				return activeHeaders, true, nil
			}
		}
	}
	headers, err := c.store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil {
		return nil, false, err
	}
	return headers, false, nil
}

// minFrameSeq answers the lowest positive sequence present in headers.
func minFrameSeq(headers []durable.FactRecord) int64 {
	var minSeq int64
	for _, rec := range headers {
		if rec.Header.Seq <= 0 {
			continue
		}
		if minSeq == 0 || rec.Header.Seq < minSeq {
			minSeq = rec.Header.Seq
		}
	}
	return minSeq
}

// seedScopeWaterLocked initializes sequence, generation, and rotation floor state from stored headers once per scope.
func (c *Consumer) seedScopeWaterLocked(ctx context.Context, scope durable.Scope) error {
	c.mu.Lock()
	alreadySeeded := c.seeded != nil && c.seeded[scope]
	c.mu.Unlock()
	if alreadySeeded {
		return nil
	}
	headers, _, err := c.scanScopeHeadersForBoot(ctx, scope)
	if err != nil {
		return fmt.Errorf("checkpoint: scan scope %s headers: %w", scope, err)
	}
	var maxSeenSeq int64
	var maxSeenGen uint64
	for _, rec := range headers {
		if rec.Header.Seq > maxSeenSeq {
			maxSeenSeq = rec.Header.Seq
		}
		if rec.Header.Type == event.TypeCheckpoint {
			if gen := parseCheckpointGeneration(rec.Header.ID); gen > maxSeenGen {
				maxSeenGen = gen
			}
		}
	}
	floor := minFrameSeq(headers)
	c.mu.Lock()
	c.noteMaxSeqLocked(scope, maxSeenSeq)
	c.noteGenLocked(scope, maxSeenGen)
	c.noteRotatedFloorLocked(scope, floor)
	if c.seeded == nil {
		c.seeded = map[durable.Scope]bool{}
	}
	c.seeded[scope] = true
	c.mu.Unlock()
	return nil
}

// applyFactLocked delivers one business fact to registered consumers under the scope fence.
func (c *Consumer) applyFactLocked(ctx context.Context, scope durable.Scope, addr event.Address, record plugin.CommittedFact) (bool, error) {
	if record.Type == event.TypeCheckpoint {
		return false, nil
	}
	c.mu.Lock()
	consumers := append([]plugin.StatefulConsumer(nil), c.consumers...)
	c.noteMaxSeqLocked(scope, record.Seq)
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

// CommitFact appends one fact through AppendCommitted and folds it into registered consumers under the scope fence.
func (c *Consumer) CommitFact(ctx context.Context, record durable.FactRecord) (durable.CommittedFact, error) {
	if c == nil || c.store == nil {
		return durable.CommittedFact{}, ErrNoStore
	}
	if err := ctx.Err(); err != nil {
		return durable.CommittedFact{}, err
	}
	scope := record.Header.Scope
	if err := scope.Validate(); err != nil {
		return durable.CommittedFact{}, err
	}
	addr, err := AddressOfScope(scope)
	if err != nil {
		return durable.CommittedFact{}, err
	}
	unlock := c.lockScope(scope)
	defer unlock()
	results, err := ledger.AppendCommitted(ctx, c.store, record)
	if err != nil {
		return durable.CommittedFact{}, err
	}
	if len(results) != 1 {
		return durable.CommittedFact{}, fmt.Errorf("%w: append returned %d facts, want 1", ErrCorruptCheckpoint, len(results))
	}
	item := results[0]
	c.mu.Lock()
	c.noteMaxSeqLocked(scope, item.Header.Seq)
	if item.Fresh && item.Header.Type != event.TypeCheckpoint {
		c.noteDirtyLocked(scope)
	}
	c.mu.Unlock()
	if item.Header.Type == event.TypeCheckpoint {
		return item, nil
	}
	fullRecord := record
	fullRecord.Header = item.Header
	if _, err := c.applyFactLocked(ctx, scope, addr, CommittedFactOf(fullRecord)); err != nil {
		return item, err
	}
	if item.Fresh {
		if err := c.maybeAutoCheckpointLocked(ctx, scope, addr); err != nil {
			return item, err
		}
	}
	return item, nil
}

// maybeAutoCheckpointLocked snapshots and rotates scope once the confirmed cut passes rotateThreshold.
func (c *Consumer) maybeAutoCheckpointLocked(ctx context.Context, scope durable.Scope, addr event.Address) error {
	c.mu.Lock()
	consumers := append([]plugin.StatefulConsumer(nil), c.consumers...)
	cutSeq, _ := c.confirmedCutLocked(scope, consumers)
	threshold := c.rotateThreshold
	if threshold <= 0 {
		threshold = DefaultRotateThreshold
	}
	floor := c.rotatedFloor[scope]
	if floor < 1 {
		floor = 1
	}
	seeded := c.seeded != nil && c.seeded[scope]
	c.mu.Unlock()
	if len(consumers) == 0 || cutSeq <= floor || cutSeq-floor <= threshold {
		return nil
	}
	if !seeded {
		if err := c.seedScopeWaterLocked(ctx, scope); err != nil {
			return err
		}
		c.mu.Lock()
		floor = c.rotatedFloor[scope]
		if floor < 1 {
			floor = 1
		}
		c.mu.Unlock()
		if cutSeq <= floor || cutSeq-floor <= threshold {
			return nil
		}
	}
	_, err := c.checkpointScopeLocked(ctx, scope, addr)
	return err
}

// ApplyFact delivers one business fact to every registered consumer and advances
// each consumer's own watermark in the fact's scope under the scope fence, so a
// checkpoint snapshot observes either the whole delivery or none of it. A fact
// already covered by a consumer's watermark is skipped, and a checkpoint record
// is skipped rather than delivered as a business fact.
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
	if record.Type == event.TypeCheckpoint {
		return nil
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
// fence, encodes the salted checkpoint envelope record and appends it through
// AppendCommitted. When the confirmed cut advances past the rotation threshold,
// older frames are rotated to history.log.
func (c *Consumer) CheckpointScope(ctx context.Context, scope durable.Scope) (durable.FactRecord, error) {
	if c == nil || c.store == nil {
		return durable.FactRecord{}, ErrNoStore
	}
	if err := ctx.Err(); err != nil {
		return durable.FactRecord{}, err
	}
	if err := scope.Validate(); err != nil {
		return durable.FactRecord{}, err
	}
	addr, err := AddressOfScope(scope)
	if err != nil {
		return durable.FactRecord{}, err
	}

	unlock := c.lockScope(scope)
	defer unlock()
	return c.checkpointScopeLocked(ctx, scope, addr)
}

// checkpointScopeLocked snapshots consumers, appends a salted checkpoint frame, and rotates under the held scope fence.
func (c *Consumer) checkpointScopeLocked(ctx context.Context, scope durable.Scope, addr event.Address) (durable.FactRecord, error) {
	c.mu.Lock()
	consumers := append([]plugin.StatefulConsumer(nil), c.consumers...)
	cutSeq, cutID := c.confirmedCutLocked(scope, consumers)
	c.mu.Unlock()

	slices := make(map[string]json.RawMessage, len(consumers))
	for _, consumer := range consumers {
		name := consumer.Name()
		payload, err := consumer.Snapshot(ctx, addr)
		if err != nil {
			return durable.FactRecord{}, fmt.Errorf("checkpoint: snapshot consumer %q in %s: %w", name, scope, err)
		}
		trimmed := bytes.TrimSpace(payload)
		if len(payload) == 0 || len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return durable.FactRecord{}, fmt.Errorf("%w: consumer %q in %s", ErrEmptySlicePayload, name, scope)
		}
		if !json.Valid(trimmed) {
			return durable.FactRecord{}, fmt.Errorf("%w: consumer %q in %s carries unreadable JSON", ErrCorruptSlice, name, scope)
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
		return durable.FactRecord{}, err
	}
	if err := c.seedScopeWaterLocked(ctx, scope); err != nil {
		return durable.FactRecord{}, err
	}
	c.mu.Lock()
	nextGen := c.gens[scope] + 1
	if maxKnown := c.maxSeq[scope]; maxKnown > 0 && uint64(maxKnown)+1 > nextGen {
		nextGen = uint64(maxKnown) + 1
	}
	threshold := c.rotateThreshold
	if threshold <= 0 {
		threshold = DefaultRotateThreshold
	}
	floor := c.rotatedFloor[scope]
	if floor < 1 {
		floor = 1
	}
	c.mu.Unlock()
	record := checkpointRecord(scope, nextGen, body)
	committed, err := ledger.AppendCommitted(ctx, c.store, record)
	if err != nil {
		return durable.FactRecord{}, fmt.Errorf("checkpoint: append checkpoint for %s: %w", scope, err)
	}
	if len(committed) != 1 {
		return durable.FactRecord{}, fmt.Errorf("%w: append checkpoint returned %d facts, want 1", ErrCorruptCheckpoint, len(committed))
	}
	record.Header = committed[0].Header
	c.mu.Lock()
	c.noteGenLocked(scope, nextGen)
	c.noteMaxSeqLocked(scope, record.Header.Seq)
	c.mu.Unlock()
	if cutSeq > 0 {
		keepFromSeq := cutSeq
		if record.Header.Seq > 0 && keepFromSeq > record.Header.Seq {
			keepFromSeq = record.Header.Seq
		}
		if keepFromSeq > floor && keepFromSeq-floor >= threshold {
			if _, err := c.store.RotateToHistory(ctx, scope, keepFromSeq); err != nil {
				return durable.FactRecord{}, fmt.Errorf("checkpoint: rotate %s at seq %d: %w", scope, keepFromSeq, err)
			}
			c.mu.Lock()
			if c.rotatedFloor == nil {
				c.rotatedFloor = map[durable.Scope]int64{}
			}
			c.rotatedFloor[scope] = keepFromSeq
			c.mu.Unlock()
		}
	}
	c.mu.Lock()
	delete(c.dirtyScopes, scope)
	c.mu.Unlock()
	return record, nil
}

// WriteCheckpoint is the named alias of CheckpointScope.
func (c *Consumer) WriteCheckpoint(ctx context.Context, scope durable.Scope) (durable.FactRecord, error) {
	return c.CheckpointScope(ctx, scope)
}

// checkpointRecord builds the durable fact record of one encoded checkpoint body with generation salt in its identity.
func checkpointRecord(scope durable.Scope, generation uint64, body []byte) durable.FactRecord {
	sumInput := make([]byte, 0, len(scope.String())+1+len(body))
	sumInput = append(sumInput, scope.String()...)
	sumInput = append(sumInput, '\n')
	sumInput = append(sumInput, body...)
	sum := sha256.Sum256(sumInput)
	payload := sha256.Sum256(body)
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:            event.EventID(fmt.Sprintf("ckp-%d-%s", generation, hex.EncodeToString(sum[:8]))),
			Scope:         scope,
			Timestamp:     time.Now().UTC(),
			Type:          event.TypeCheckpoint,
			PayloadSHA256: hex.EncodeToString(payload[:]),
			BodyLen:       int64(len(body)),
			Summary:       "checkpoint " + scope.String(),
		},
		Body: body,
	}
}

// parseCheckpointGeneration extracts the numeric generation prefix from a salted checkpoint identity.
func parseCheckpointGeneration(id event.EventID) uint64 {
	raw, ok := strings.CutPrefix(string(id), "ckp-")
	if !ok {
		return 0
	}
	genPart, _, hasSalt := strings.Cut(raw, "-")
	if !hasSalt || genPart == "" {
		return 0
	}
	gen, err := strconv.ParseUint(genPart, 10, 64)
	if err != nil {
		return 0
	}
	return gen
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

// decodeCheckpoint reads one checkpoint fact body into its envelope, keeping
// envelope syntax errors and slice payload errors apart by name.
func decodeCheckpoint(record durable.FactRecord) (checkpointEnvelope, error) {
	env := checkpointEnvelope{Slices: map[string]json.RawMessage{}}
	decoder := json.NewDecoder(bytes.NewReader(record.Body))
	token, err := decoder.Token()
	if err != nil {
		return checkpointEnvelope{}, fmt.Errorf("%w: record %q: %v", ErrCorruptCheckpoint, record.Header.ID, err)
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return checkpointEnvelope{}, fmt.Errorf("%w: record %q does not start a JSON object", ErrCorruptCheckpoint, record.Header.ID)
	}
	seenVersion := false
	seenSlices := false
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return checkpointEnvelope{}, fmt.Errorf("%w: record %q: %v", ErrCorruptCheckpoint, record.Header.ID, err)
		}
		key, ok := keyToken.(string)
		if !ok {
			return checkpointEnvelope{}, fmt.Errorf("%w: record %q carries a non-string field name", ErrCorruptCheckpoint, record.Header.ID)
		}
		switch key {
		case "version":
			if err := decoder.Decode(&env.Version); err != nil {
				return checkpointEnvelope{}, fmt.Errorf("%w: record %q version: %v", ErrCorruptCheckpoint, record.Header.ID, err)
			}
			seenVersion = true
		case "cut_seq":
			if err := decoder.Decode(&env.CutSeq); err != nil {
				return checkpointEnvelope{}, fmt.Errorf("%w: record %q cut_seq: %v", ErrCorruptCheckpoint, record.Header.ID, err)
			}
		case "cut_event_id":
			if err := decoder.Decode(&env.CutEventID); err != nil {
				return checkpointEnvelope{}, fmt.Errorf("%w: record %q cut_event_id: %v", ErrCorruptCheckpoint, record.Header.ID, err)
			}
		case "slices":
			slices, err := decodeCheckpointSlices(decoder, record.Header.ID)
			if err != nil {
				return checkpointEnvelope{}, err
			}
			env.Slices = slices
			seenSlices = true
		default:
			var discard json.RawMessage
			if err := decoder.Decode(&discard); err != nil {
				return checkpointEnvelope{}, fmt.Errorf("%w: record %q field %q: %v", ErrCorruptCheckpoint, record.Header.ID, key, err)
			}
		}
	}
	if _, err := decoder.Token(); err != nil {
		return checkpointEnvelope{}, fmt.Errorf("%w: record %q: %v", ErrCorruptCheckpoint, record.Header.ID, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return checkpointEnvelope{}, fmt.Errorf("%w: record %q carries trailing data", ErrCorruptCheckpoint, record.Header.ID)
	}
	if !seenVersion || !seenSlices {
		return checkpointEnvelope{}, fmt.Errorf("%w: record %q misses version or slices", ErrCorruptCheckpoint, record.Header.ID)
	}
	if env.Version != checkpointFormatVersion {
		return checkpointEnvelope{}, fmt.Errorf("%w: record %q states version %d, want %d", ErrCorruptCheckpoint, record.Header.ID, env.Version, checkpointFormatVersion)
	}
	if env.CutSeq < 0 || (env.CutSeq == 0 && env.CutEventID != "") || (env.CutSeq > 0 && env.CutEventID == "") {
		return checkpointEnvelope{}, fmt.Errorf("%w: record %q cut (%d, %q) is inconsistent", ErrCorruptCheckpoint, record.Header.ID, env.CutSeq, env.CutEventID)
	}
	return env, nil
}

// decodeCheckpointSlices decodes the slices object of one checkpoint envelope and
// names the corrupt consumer when one slice payload cannot be read.
func decodeCheckpointSlices(decoder *json.Decoder, recordID event.EventID) (map[string]json.RawMessage, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, fmt.Errorf("%w: record %q slices: %v", ErrCorruptSlice, recordID, err)
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("%w: record %q slices is not a JSON object", ErrCorruptSlice, recordID)
	}
	slices := map[string]json.RawMessage{}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: record %q slices: %v", ErrCorruptSlice, recordID, err)
		}
		name, ok := keyToken.(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("%w: record %q carries an empty consumer name", ErrCorruptSlice, recordID)
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, fmt.Errorf("%w: consumer %q in record %q: %v", ErrCorruptSlice, name, recordID, err)
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return nil, fmt.Errorf("%w: consumer %q in record %q carries no payload", ErrEmptySlicePayload, name, recordID)
		}
		if !json.Valid(trimmed) {
			return nil, fmt.Errorf("%w: consumer %q in record %q carries unreadable JSON", ErrCorruptSlice, name, recordID)
		}
		if _, duplicate := slices[name]; duplicate {
			return nil, fmt.Errorf("%w: record %q states consumer %q twice", ErrCorruptSlice, recordID, name)
		}
		slices[name] = append(json.RawMessage(nil), trimmed...)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("%w: record %q slices: %v", ErrCorruptSlice, recordID, err)
	}
	return slices, nil
}

// latestCheckpointRecord answers the checkpoint frame with the highest sequence.
func latestCheckpointRecord(records []durable.FactRecord) (durable.FactRecord, bool) {
	var latest durable.FactRecord
	found := false
	for _, record := range records {
		if record.Header.Type != event.TypeCheckpoint {
			continue
		}
		if !found || record.Header.Seq > latest.Header.Seq ||
			(record.Header.Seq == latest.Header.Seq && record.Header.ID > latest.Header.ID) {
			latest = record
			found = true
		}
	}
	return latest, found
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

// RestoreScope restores every registered consumer of scope from the newest
// checkpoint frame and replays the business facts past each consumer's own cut.
// The scan reads only frame headers; the checkpoint frame and the tail business
// frames past the lowest cut are read by identity. A consumer without a slice
// in that checkpoint replays from the start, or past its confirmed watermark
// when the coordinator already holds one in the scope. Watermarks commit only
// after every consumer of the scope succeeded.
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

	headers, activeOnly, err := c.scanScopeHeadersForBoot(ctx, scope)
	if err != nil {
		return fmt.Errorf("checkpoint: scan scope %s for restore: %w", scope, err)
	}
	sortRecordsBySeq(headers)
	bootActiveMin := int64(0)
	if activeOnly {
		bootActiveMin = minFrameSeq(headers)
	}

	var maxSeenSeq int64
	var maxBizSeq int64
	var maxSeenGen uint64
	for _, header := range headers {
		if header.Header.Seq > maxSeenSeq {
			maxSeenSeq = header.Header.Seq
		}
		if header.Header.Type == event.TypeCheckpoint {
			if gen := parseCheckpointGeneration(header.Header.ID); gen > maxSeenGen {
				maxSeenGen = gen
			}
		} else if header.Header.Seq > maxBizSeq {
			maxBizSeq = header.Header.Seq
		}
	}

	latestCheckpoint, hasCheckpoint := latestCheckpointRecord(headers)
	slices := map[string]json.RawMessage{}
	cutSeq := int64(0)
	cutID := event.EventID("")
	if hasCheckpoint {
		record, found, err := c.store.Get(ctx, scope, latestCheckpoint.Header.ID)
		if err != nil {
			return fmt.Errorf("checkpoint: restore %s checkpoint %q: %w", scope, latestCheckpoint.Header.ID, err)
		}
		if !found {
			return fmt.Errorf("checkpoint: restore %s checkpoint %q: record is missing", scope, latestCheckpoint.Header.ID)
		}
		env, err := decodeCheckpoint(record)
		if err != nil {
			return fmt.Errorf("checkpoint: restore %s checkpoint %q: %w", scope, record.Header.ID, err)
		}
		slices = env.Slices
		cutSeq, cutID = env.CutSeq, env.CutEventID
	}

	c.mu.Lock()
	consumers := append([]plugin.StatefulConsumer(nil), c.consumers...)
	priorMarks := make([]WaterMark, len(consumers))
	priorSeen := make([]bool, len(consumers))
	for i, consumer := range consumers {
		priorMarks[i], priorSeen[i] = c.marks[markKey{consumer: consumer.Name(), scope: scope}]
	}
	c.mu.Unlock()

	type planItem struct {
		consumer  plugin.StatefulConsumer
		name      string
		payload   json.RawMessage
		hasSlice  bool
		cutSeq    int64
		floor     int64
		resume    WaterMark
		hasResume bool
		mark      WaterMark
	}
	plan := make([]planItem, 0, len(consumers))
	minFloor := int64(0)
	floorSet := false
	for i, consumer := range consumers {
		name := consumer.Name()
		item := planItem{consumer: consumer, name: name, resume: priorMarks[i], hasResume: priorSeen[i]}
		payload, hasSlice := slices[name]
		if hasSlice {
			item.hasSlice = true
			item.payload = append(json.RawMessage(nil), payload...)
			item.cutSeq = cutSeq
			item.floor = cutSeq
			item.mark = WaterMark{Seq: cutSeq, EventID: cutID}
		} else if priorSeen[i] {
			item.floor = priorMarks[i].Seq
			item.mark = priorMarks[i]
		}
		if !floorSet || item.floor < minFloor {
			minFloor = item.floor
			floorSet = true
		}
		plan = append(plan, item)
	}

	for i := range plan {
		item := &plan[i]
		if !item.hasSlice {
			continue
		}
		if err := item.consumer.Restore(ctx, addr, item.payload); err != nil {
			return fmt.Errorf("checkpoint: restore consumer %q in %s: %w", item.name, scope, err)
		}
	}

	if activeOnly && len(plan) > 0 && floorSet && bootActiveMin > 0 && bootActiveMin > minFloor+1 {
		fullHeaders, scanErr := c.store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
		if scanErr != nil {
			return fmt.Errorf("checkpoint: scan scope %s history for restore: %w", scope, scanErr)
		}
		sortRecordsBySeq(fullHeaders)
		headers = fullHeaders
		maxSeenSeq = 0
		maxBizSeq = 0
		maxSeenGen = 0
		for _, header := range headers {
			if header.Header.Seq > maxSeenSeq {
				maxSeenSeq = header.Header.Seq
			}
			if header.Header.Type == event.TypeCheckpoint {
				if gen := parseCheckpointGeneration(header.Header.ID); gen > maxSeenGen {
					maxSeenGen = gen
				}
			} else if header.Header.Seq > maxBizSeq {
				maxBizSeq = header.Header.Seq
			}
		}
	}

	tail := make([]durable.FactRecord, 0)
	if len(plan) > 0 && floorSet {
		for _, header := range headers {
			if header.Header.Type == event.TypeCheckpoint {
				continue
			}
			if header.Header.Seq <= minFloor {
				continue
			}
			stored, found, err := c.store.Get(ctx, scope, header.Header.ID)
			if err != nil {
				return fmt.Errorf("checkpoint: read business fact %q in %s: %w", header.Header.ID, scope, err)
			}
			if !found {
				return fmt.Errorf("checkpoint: restore %s: business fact %q is missing", scope, header.Header.ID)
			}
			tail = append(tail, stored)
		}
	}

	for i := range plan {
		item := &plan[i]
		for _, record := range tail {
			if item.hasSlice {
				if record.Header.Seq <= item.cutSeq {
					continue
				}
			} else if item.hasResume && record.Header.Seq > 0 && record.Header.Seq <= item.resume.Seq {
				continue
			}
			fact := CommittedFactOf(record)
			if err := item.consumer.Apply(ctx, addr, fact); err != nil {
				return fmt.Errorf("checkpoint: apply fact %q to consumer %q in %s: %w", record.Header.ID, item.name, scope, err)
			}
			item.mark = WaterMark{Seq: record.Header.Seq, EventID: record.Header.ID}
		}
	}

	c.mu.Lock()
	if c.marks == nil {
		c.marks = map[markKey]WaterMark{}
	}
	for _, item := range plan {
		c.marks[markKey{consumer: item.name, scope: scope}] = item.mark
	}
	c.noteMaxSeqLocked(scope, maxSeenSeq)
	c.noteGenLocked(scope, maxSeenGen)
	if bootActiveMin > 0 {
		c.noteRotatedFloorLocked(scope, bootActiveMin)
	}
	if c.seeded == nil {
		c.seeded = map[durable.Scope]bool{}
	}
	c.seeded[scope] = true
	if len(tail) > 0 || (hasCheckpoint && maxBizSeq > cutSeq) || (!hasCheckpoint && maxBizSeq > 0) {
		c.noteDirtyLocked(scope)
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
	lister, ok := c.store.(ledger.ScopeLister)
	if !ok {
		return ErrScopeListerUnsupported
	}
	scopes, err := lister.ListScopes(ctx)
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
