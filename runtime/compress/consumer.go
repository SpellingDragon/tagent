// Package compress owns the compression request ledger, fold-window accounting
// and fold product facts of the runtime. Its consumer folds committed
// compression facts and checkpoints its unanswered requests as explicit JSON.
package compress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
)

const (
	// ConsumerName is the stateful consumer name of the compression ledger.
	ConsumerName = "compress"
	// ModuleName is the plugin registry name of the compress module.
	ModuleName = "compress"
	// CheckpointSliceName is the state slice key of the compression consumer.
	CheckpointSliceName = ConsumerName
	// ProducerName names the mechanism compression products are filed under.
	ProducerName = "runtime.compress"

	// MetaKeyRequest names the answered request key on a compress product fact.
	MetaKeyRequest = "compress_request"
	// MetaKeyProducer names the executing producer on a compress product fact.
	MetaKeyProducer = "compress_producer"
	// MetaKeySubject names the judged subject on a compress request fact.
	MetaKeySubject = "compress_subject"
	// MetaKeyKey names the product key on a compress product fact.
	MetaKeyKey = "compress_key"
	// MetaKeyCovered names the newline-joined covered keys on a compress product fact.
	MetaKeyCovered = "compress_covered"
	// MetaKeyText names the product text on a compress product fact.
	MetaKeyText = "compress_text"
	// MetaKeySurvivors names the encoded survivor checkpoint on a compress product fact.
	MetaKeySurvivors = "compress_survivors"
)

var (
	// ErrInvalidParams reports module parameters outside the declared fields.
	ErrInvalidParams = errors.New("compress: invalid module params")
	// ErrCorruptSnapshot reports a snapshot payload that cannot be restored.
	ErrCorruptSnapshot = errors.New("compress: corrupt snapshot payload")
	// ErrCorruptRecord reports a compression fact body that cannot be decoded.
	ErrCorruptRecord = errors.New("compress: corrupt compress fact")
	// ErrNoStore reports a module built without a fact store.
	ErrNoStore = errors.New("compress: no fact store is attached")
)

type pendingItem struct {
	request  event.CompressRequest
	window   FoldWindow
	windowed bool
}

// PendingRequest is one unanswered compression request beside its fold window.
type PendingRequest struct {
	// Request is the unanswered compression judgment.
	Request event.CompressRequest
	// Window is the fold window the judgment was filed under.
	Window FoldWindow
	// Windowed reports whether Window was recorded with the judgment.
	Windowed bool
}

type snapshotWire struct {
	Pending []pendingWire `json:"pending"`
}

type pendingWire struct {
	ID       event.EventID `json:"id"`
	Producer string        `json:"producer,omitempty"`
	Subject  string        `json:"subject,omitempty"`
	Reason   string        `json:"reason,omitempty"`
	AtMs     int64         `json:"at_ms,omitempty"`
	Address  event.Address `json:"address,omitempty"`
	Window   *FoldWindow   `json:"window,omitempty"`
}

// Option configures one compression consumer at construction.
type Option func(*Consumer)

// WithClock overrides the clock the consumer reads.
func WithClock(now func() time.Time) Option {
	return func(c *Consumer) {
		if c != nil && now != nil {
			c.now = now
		}
	}
}

// WithWindow overrides the default fold window of the consumer.
func WithWindow(window FoldWindow) Option {
	return func(c *Consumer) {
		if c != nil {
			c.defaultWindow = window
			c.windowed = true
		}
	}
}

// Consumer is the compression stateful consumer over one single-layer fact store.
type Consumer struct {
	mu            sync.Mutex
	store         durable.FactStore
	now           func() time.Time
	defaultWindow FoldWindow
	windowed      bool
	pending       map[event.Address][]pendingItem
}

var _ plugin.StatefulConsumer = (*Consumer)(nil)

// NewConsumer constructs one compression consumer over store and options.
func NewConsumer(store durable.FactStore, opts ...Option) *Consumer {
	c := &Consumer{
		store:   store,
		now:     time.Now,
		pending: map[event.Address][]pendingItem{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Name reports the stateful consumer name of the compression ledger.
func (c *Consumer) Name() string { return ConsumerName }

// Window answers the default fold window of the consumer.
func (c *Consumer) Window() FoldWindow {
	if c == nil {
		return FoldWindow{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.defaultWindow
}

// Record queues one unanswered compression request under its fold window.
func (c *Consumer) Record(addr event.Address, request event.CompressRequest, window FoldWindow) {
	if c == nil || addr.SessionID == "" || request.ID == "" {
		return
	}
	if window == (FoldWindow{}) {
		window = c.Window()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == nil {
		c.pending = map[event.Address][]pendingItem{}
	}
	held := c.pending[addr]
	for at := range held {
		if held[at].request.ID != request.ID {
			continue
		}
		updated := held[at]
		if request.Producer != "" {
			updated.request.Producer = request.Producer
		}
		if request.Subject != "" {
			updated.request.Subject = request.Subject
		}
		if request.Reason != "" {
			updated.request.Reason = request.Reason
		}
		if !request.At.IsZero() {
			updated.request.At = request.At
		}
		if !updated.windowed || window != (FoldWindow{}) {
			updated.window = window
			updated.windowed = true
		}
		held[at] = updated
		c.pending[addr] = held
		return
	}
	c.pending[addr] = append(held, pendingItem{request: request, window: window, windowed: true})
}

// Answer removes one answered request from the pending queue.
func (c *Consumer) Answer(requestID event.EventID) bool {
	return c.answerInScope(event.Address{}, requestID)
}

// answerInScope removes one answered request matching scope from the pending queue.
func (c *Consumer) answerInScope(scope event.Address, requestID event.EventID) bool {
	if c == nil || requestID == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for addr, filed := range c.pending {
		if !scopeMatchesAddress(scope, addr) {
			continue
		}
		for at, item := range filed {
			if item.request.ID != requestID {
				continue
			}
			rest := append(filed[:at], filed[at+1:]...)
			if len(rest) == 0 {
				delete(c.pending, addr)
			} else {
				c.pending[addr] = rest
			}
			return true
		}
	}
	return false
}

// NoteProduct answers the request one committed compression product addressed.
func (c *Consumer) NoteProduct(product event.CompressProduct) {
	if product.Answers.Request == "" {
		return
	}
	c.Answer(product.Answers.Request)
}

// Pending answers the unanswered requests of addr in filing order.
func (c *Consumer) Pending(addr event.Address) []event.CompressRequest {
	items := c.PendingRequests(addr)
	out := make([]event.CompressRequest, 0, len(items))
	for _, item := range items {
		out = append(out, item.Request)
	}
	return out
}

// PendingRequests answers the unanswered requests of addr beside their windows.
func (c *Consumer) PendingRequests(addr event.Address) []PendingRequest {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []PendingRequest{}
	addresses := make([]event.Address, 0, len(c.pending))
	for candidate := range c.pending {
		if scopeMatchesAddress(addr, candidate) {
			addresses = append(addresses, candidate)
		}
	}
	sort.Slice(addresses, func(i, j int) bool {
		if addresses[i].AgentID != addresses[j].AgentID {
			return addresses[i].AgentID < addresses[j].AgentID
		}
		return addresses[i].SessionID < addresses[j].SessionID
	})
	for _, candidate := range addresses {
		for _, item := range c.pending[candidate] {
			out = append(out, PendingRequest{Request: item.request, Window: item.window, Windowed: item.windowed})
		}
	}
	return out
}

// Apply folds one committed compression request or product fact into the queue.
func (c *Consumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if c == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if record.Type != event.CompressRequestType && record.Type != event.CompressProductType {
		return nil
	}
	body, err := memory.DecodeEventBody(record.Body)
	if err != nil {
		return fmt.Errorf("compress: decode fact %q: %w", record.ID, err)
	}
	evt := body.Event()
	if evt.Key == "" {
		evt.Key = record.ID
	}
	if evt.Type == "" {
		evt.Type = record.Type
	}
	switch evt.Type {
	case event.CompressRequestType:
		addr := addressOf(evt)
		if !addr.IsComplete() && scope.IsComplete() {
			addr = scope
		}
		if addr.SessionID == "" {
			return nil
		}
		at := evt.Timestamp
		if at.IsZero() {
			at = record.Timestamp
		}
		request := event.CompressRequest{
			ID:       evt.Key,
			Producer: evt.Meta[MetaKeyProducer],
			Subject:  evt.Meta[MetaKeySubject],
			Reason:   evt.Meta[event.MetaKeyEventSummary],
			At:       at,
		}
		c.Record(addr, request, c.Window())
		return nil
	case event.CompressProductType:
		product, ok := ProductOf(evt)
		if !ok {
			return fmt.Errorf("%w: fact %q carries no decodable compress product", ErrCorruptRecord, record.ID)
		}
		targetScope := scope
		if !targetScope.IsComplete() {
			if addr := addressOf(evt); addr.IsComplete() {
				targetScope = addr
			}
		}
		c.answerInScope(targetScope, product.Answers.Request)
		return nil
	default:
		return nil
	}
}

// Snapshot answers the pending compression requests of scope as explicit JSON.
func (c *Consumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if c == nil {
		return []byte(`{"pending":[]}`), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	items := make([]pendingWire, 0)
	for addr, filed := range c.pending {
		if !scopeMatchesAddress(scope, addr) {
			continue
		}
		for _, item := range filed {
			if item.request.ID == "" {
				continue
			}
			wire := pendingWire{
				ID:       item.request.ID,
				Producer: item.request.Producer,
				Subject:  item.request.Subject,
				Reason:   item.request.Reason,
				Address:  addr,
			}
			if !item.request.At.IsZero() {
				wire.AtMs = item.request.At.UnixMilli()
			}
			if item.windowed {
				window := item.window
				wire.Window = &window
			}
			items = append(items, wire)
		}
	}
	c.mu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		if items[i].Address.AgentID != items[j].Address.AgentID {
			return items[i].Address.AgentID < items[j].Address.AgentID
		}
		if items[i].Address.SessionID != items[j].Address.SessionID {
			return items[i].Address.SessionID < items[j].Address.SessionID
		}
		return items[i].ID < items[j].ID
	})
	return json.Marshal(snapshotWire{Pending: items})
}

// Restore replaces the whole pending state of scope with the stored payload.
func (c *Consumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if c == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("%w: empty payload", ErrCorruptSnapshot)
	}
	var wire snapshotWire
	if err := json.Unmarshal(trimmed, &wire); err != nil {
		return fmt.Errorf("%w: %v", ErrCorruptSnapshot, err)
	}
	seen := map[event.EventID]bool{}
	type restoredItem struct {
		addr event.Address
		item pendingItem
	}
	restored := make([]restoredItem, 0, len(wire.Pending))
	for _, entry := range wire.Pending {
		if entry.ID == "" {
			return fmt.Errorf("%w: pending request names no identity", ErrCorruptSnapshot)
		}
		if seen[entry.ID] {
			return fmt.Errorf("%w: request %q appears twice", ErrCorruptSnapshot, entry.ID)
		}
		seen[entry.ID] = true
		addr := entry.Address
		if !addr.IsComplete() {
			if scope.IsComplete() {
				addr = scope
			} else {
				return fmt.Errorf("%w: request %q names no session address", ErrCorruptSnapshot, entry.ID)
			}
		}
		if addr.SessionID == "" {
			return fmt.Errorf("%w: request %q names no session", ErrCorruptSnapshot, entry.ID)
		}
		if scope.IsComplete() && !scopeMatchesAddress(scope, addr) {
			return fmt.Errorf("%w: request %q belongs to another scope", ErrCorruptSnapshot, entry.ID)
		}
		request := event.CompressRequest{
			ID:       entry.ID,
			Producer: entry.Producer,
			Subject:  entry.Subject,
			Reason:   entry.Reason,
		}
		if entry.AtMs != 0 {
			request.At = time.UnixMilli(entry.AtMs)
		}
		item := pendingItem{request: request}
		if entry.Window != nil {
			item.window = *entry.Window
			item.windowed = true
		}
		restored = append(restored, restoredItem{addr: addr, item: item})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for addr := range c.pending {
		if scopeMatchesAddress(scope, addr) {
			delete(c.pending, addr)
		}
	}
	if c.pending == nil {
		c.pending = map[event.Address][]pendingItem{}
	}
	for _, item := range restored {
		c.pending[item.addr] = append(c.pending[item.addr], item.item)
	}
	return nil
}

// scopeMatchesAddress reports whether address belongs to scope.
func scopeMatchesAddress(scope, addr event.Address) bool {
	if scope.IsZero() {
		return true
	}
	if addr.SessionID == "" {
		return false
	}
	if scope.SessionID != "" && addr.SessionID != scope.SessionID {
		return false
	}
	if scope.AgentID != "" && addr.AgentID != "" && addr.AgentID != scope.AgentID {
		return false
	}
	return true
}

// addressOf resolves the replay address of evt from Owner, Target then Source.
func addressOf(evt event.Event) event.Address {
	var agentID event.AgentID
	var sessionID event.SessionID
	for _, candidate := range []event.Address{evt.Owner, evt.Target, evt.Source} {
		if agentID == "" && candidate.AgentID != "" {
			agentID = candidate.AgentID
		}
		if sessionID == "" && candidate.SessionID != "" {
			sessionID = candidate.SessionID
		}
	}
	return event.Address{AgentID: agentID, SessionID: sessionID}
}
