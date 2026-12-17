// Package compress runs the context compression consumer and window accounting.
package compress

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// CompressionConsumerName is the stable name the compression consumer answers.
const CompressionConsumerName = "compress-consumer"

// ProducerName names the mechanism a compress product is filed under on the durable chain.
const ProducerName = "assembly.compress-consumer"

// CheckpointSliceName is the state slice key storing unanswered compression judgments.
const CheckpointSliceName = "compress"

// ProjectionSliceName is the state slice key storing session projection survivors.
const ProjectionSliceName = "projection"

// MetaKeyRequest names the judgment request key carried on a compress product fact.
const MetaKeyRequest = "compress_request"

// MetaKeyProducer names the producer identifier carried on a compress product fact.
const MetaKeyProducer = "compress_producer"

// MetaKeyKey names the projection entry key carried on a compress product fact.
const MetaKeyKey = "compress_key"

// MetaKeyCovered names the newline-joined covered fact keys carried on a compress product fact.
const MetaKeyCovered = "compress_covered"

// MetaKeyText names the folded text carried on a compress product fact.
const MetaKeyText = "compress_text"

// MetaKeySurvivors names the encoded survivor checkpoint carried on a compress product fact.
const MetaKeySurvivors = "compress_survivors"

// coveredSeparator separates the covered keys one product fact states.
const coveredSeparator = "\n"

// ConsumerMaterial declares post-commit fact observation with gap recording on failure for the compression consumer.
func ConsumerMaterial() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

// PlanProducts maps judgment request identities to the fold products window plans over folded.
func PlanProducts(ctx context.Context, folded *replay.ReplayProjection, window FoldWindow) map[event.EventID]replay.FoldProduct {
	threshold := window.VolumeThresholdBytes()
	if threshold <= 0 || folded == nil {
		return nil
	}
	report, err := folded.PlanByAge(ctx, replay.AgeFoldPlan{
		KeepRecent:      window.KeepRecentTasks,
		VolumeThreshold: threshold,
	})
	if err != nil || len(report.Products) == 0 {
		return nil
	}
	named := make(map[event.EventID]replay.FoldProduct, len(report.Products))
	for _, product := range report.Products {
		named[product.Request.ID] = product
	}
	return named
}

// SummarizeProduct upgrades a history summary product with a semantic gist, falling back to mechanical text on degradation.
func SummarizeProduct(
	ctx context.Context,
	addr event.Address,
	product replay.FoldProduct,
	gist func(context.Context, event.Address, string) (string, error),
	warnf func(string, ...any),
) replay.FoldProduct {
	if gist == nil || product.Entry.Type != replay.ProjectionTypeHistorySummary {
		return product
	}
	raw, err := gist(ctx, addr, product.Entry.Content)
	if err != nil {
		if warnf != nil {
			warnf("tagent: the semantic summary of session %s stayed mechanical err=%v", addr.SessionID, err)
		}
		return product
	}
	text := strings.TrimSpace(raw)
	if text == "" {
		if warnf != nil {
			warnf("tagent: the semantic summary of session %s answered no text, kept mechanical", addr.SessionID)
		}
		return product
	}
	product.Entry.Content = text
	return product
}

type pendingItem struct {
	request  event.CompressRequest
	window   FoldWindow
	windowed bool
}

type consumerHost struct {
	mu        sync.Mutex
	judgments map[event.Address][]pendingItem
	struck    int
	rev       uint64
}

// NewConsumer constructs a compression judgment host owning pending session fold queues and strike accounting.
func NewConsumer() interface {
	Record(addr event.Address, request event.CompressRequest, window FoldWindow)
	RecordRestored(addr event.Address, request event.CompressRequest)
	NoteProduct(product event.CompressProduct)
	Strike(requestID event.EventID) bool
	StruckNotes() int
	Pending(addr event.Address, yield func(request event.CompressRequest, window FoldWindow, windowed bool))
	Snapshot(yield func(addr event.Address, request event.CompressRequest, window FoldWindow, windowed bool)) (uint64, int)
	MarshalSlice() ([]byte, error)
	MarshalSessionSlice(addr event.Address) ([]byte, error)
	RestoreSlice(payload []byte, unreadableErr error) error
	RestoreCoverage(ctx context.Context, tier *ledger.Tier) (int, int, error)
	Reduce(ctx context.Context, evt event.Event) error
	Execute(ctx context.Context, addr event.Address, ports interface {
		ProjectionOf(context.Context, event.Address) (*replay.ReplayProjection, FoldWindow, bool)
		HoldsProduct(context.Context, event.Address, event.EventID, event.EventID) (bool, error)
		FileProduct(context.Context, event.Address, event.CompressProduct) error
		HasGist() bool
		Gist(context.Context, event.Address, string) (string, error)
		Warnf(string, ...any)
	}) error
} {
	return &consumerHost{judgments: map[event.Address][]pendingItem{}}
}

// Record stores one compression judgment under its filing fold window.
func (h *consumerHost) Record(addr event.Address, request event.CompressRequest, window FoldWindow) {
	h.note(addr, pendingItem{request: request, window: window, windowed: true})
}

// RecordRestored stores one restored compression judgment without a pinned fold window.
func (h *consumerHost) RecordRestored(addr event.Address, request event.CompressRequest) {
	h.note(addr, pendingItem{request: request})
}

func (h *consumerHost) note(addr event.Address, item pendingItem) {
	if h == nil || addr.SessionID == "" || item.request.ID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.judgments == nil {
		h.judgments = map[event.Address][]pendingItem{}
	}
	for at, held := range h.judgments[addr] {
		if held.request.ID != item.request.ID {
			continue
		}
		if !held.windowed && item.windowed {
			h.judgments[addr][at] = item
			h.rev++
		}
		return
	}
	h.judgments[addr] = append(h.judgments[addr], item)
	h.rev++
}

// NoteProduct strikes the pending judgment answered by product.
func (h *consumerHost) NoteProduct(product event.CompressProduct) {
	if h == nil || product.Answers.Request == "" {
		return
	}
	h.Strike(product.Answers.Request)
}

// Strike removes requestID from pending session judgments and increments the strike count when found.
func (h *consumerHost) Strike(requestID event.EventID) bool {
	if h == nil || requestID == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for addr, filed := range h.judgments {
		for at, held := range filed {
			if held.request.ID != requestID {
				continue
			}
			rest := append(filed[:at], filed[at+1:]...)
			if len(rest) == 0 {
				delete(h.judgments, addr)
			} else {
				h.judgments[addr] = rest
			}
			h.struck++
			h.rev++
			return true
		}
	}
	return false
}

// StruckNotes reports how many pending judgments have been struck by settled products.
func (h *consumerHost) StruckNotes() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.struck
}

// Pending yields queued judgments for addr in filing order.
func (h *consumerHost) Pending(addr event.Address, yield func(request event.CompressRequest, window FoldWindow, windowed bool)) {
	if h == nil || yield == nil {
		return
	}
	h.mu.Lock()
	filed := append([]pendingItem(nil), h.judgments[addr]...)
	h.mu.Unlock()
	for _, item := range filed {
		yield(item.request, item.window, item.windowed)
	}
}

// Snapshot yields every queued judgment across sessions along with the monotonic state revision and strike count.
func (h *consumerHost) Snapshot(yield func(addr event.Address, request event.CompressRequest, window FoldWindow, windowed bool)) (uint64, int) {
	if h == nil {
		return 0, 0
	}
	h.mu.Lock()
	rev := h.rev
	struck := h.struck
	var copyMap map[event.Address][]pendingItem
	if yield != nil && len(h.judgments) > 0 {
		copyMap = make(map[event.Address][]pendingItem, len(h.judgments))
		for addr, filed := range h.judgments {
			copyMap[addr] = append([]pendingItem(nil), filed...)
		}
	}
	h.mu.Unlock()
	if yield != nil {
		for addr, filed := range copyMap {
			for _, item := range filed {
				yield(addr, item.request, item.window, item.windowed)
			}
		}
	}
	return rev, struck
}

// ExecutePending folds material for unanswered requests of addr and commits the resulting products.
func ExecutePending(
	ctx context.Context,
	addr event.Address,
	requests []event.CompressRequest,
	ports interface {
		WindowFor(event.EventID) (FoldWindow, bool)
		ProjectionOf(context.Context, event.Address) (*replay.ReplayProjection, FoldWindow, bool)
		HoldsProduct(context.Context, event.Address, event.EventID, event.EventID) (bool, error)
		FileProduct(context.Context, event.Address, event.CompressProduct) error
		Strike(event.EventID)
		HasGist() bool
		Gist(context.Context, event.Address, string) (string, error)
		Warnf(string, ...any)
	},
) error {
	if ports == nil || addr.SessionID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(requests) == 0 {
		return nil
	}
	projection, current, carried := ports.ProjectionOf(ctx, addr)
	if !carried || projection == nil {
		return nil
	}
	folded := replay.ProjectionWithoutType(ctx, projection, SettlementEntryType)
	if folded == nil {
		return nil
	}
	resolveWindow := func(id event.EventID) FoldWindow {
		if w, ok := ports.WindowFor(id); ok {
			return w
		}
		return current
	}
	named := map[FoldWindow]map[event.EventID]replay.FoldProduct{}
	for _, req := range requests {
		window := resolveWindow(req.ID)
		if _, planned := named[window]; planned {
			continue
		}
		named[window] = PlanProducts(ctx, folded, window)
	}
	batch := make([]replay.FoldProduct, 0, len(requests))
	for _, req := range requests {
		product, stands := named[resolveWindow(req.ID)][req.ID]
		if !stands {
			continue
		}
		executed, err := ports.HoldsProduct(ctx, addr, req.ID, product.Entry.Key)
		if err != nil {
			return err
		}
		if executed {
			ports.Strike(req.ID)
			continue
		}
		batch = append(batch, replay.CoverEntriesOfType(product, projection, SettlementEntryType))
	}
	var gistFn func(context.Context, event.Address, string) (string, error)
	if ports.HasGist() {
		gistFn = ports.Gist
	}
	for at := range batch {
		batch[at] = SummarizeProduct(ctx, addr, batch[at], gistFn, ports.Warnf)
	}
	var checkpoint []byte
	if len(batch) > 0 {
		checkpoint = replay.EncodeAnchorSurvivors(replay.FoldedEntries(projection.Entries(), batch))
	}
	for at, product := range batch {
		minted := event.CompressProductFor(product.Request.ID, ProducerName, product.Entry.Key, product.Covered, product.Entry.Content)
		if at == len(batch)-1 {
			minted = minted.WithCheckpoint(checkpoint)
		}
		if err := ports.FileProduct(ctx, addr, minted); err != nil {
			return err
		}
		projection.ApplyProducts([]replay.FoldProduct{product})
	}
	return nil
}

// addressOf resolves the replay address of evt from Owner, Target, then Source.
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

// JudgmentOf extracts the session address and compression request from a committed request fact.
func JudgmentOf(evt event.Event) (event.Address, event.CompressRequest, bool) {
	if evt.Type != event.CompressRequestType || evt.Key == "" {
		return event.Address{}, event.CompressRequest{}, false
	}
	addr := addressOf(evt)
	if addr.SessionID == "" {
		return event.Address{}, event.CompressRequest{}, false
	}
	return addr, event.CompressRequest{
		ID:     evt.Key,
		Reason: evt.Meta[event.MetaKeyEventSummary],
		At:     evt.Timestamp,
	}, true
}

// ProductEvent encodes one compression product into its committed durable fact shape.
func ProductEvent(addr event.Address, product event.CompressProduct, at time.Time) event.Event {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	covered := make([]string, 0, len(product.Covered))
	for _, key := range product.Covered {
		covered = append(covered, string(key))
	}
	survivors := product.Checkpoint()
	return event.Event{
		Key:       product.ID,
		Type:      product.FactType(),
		Timestamp: at,
		Meta: map[string]string{
			event.MetaKeyEventSummary: "compress product " + string(product.Key),
			MetaKeyRequest:            string(product.Answers.Request),
			MetaKeyProducer:           product.Answers.Producer,
			MetaKeyKey:                string(product.Key),
			MetaKeyCovered:            strings.Join(covered, coveredSeparator),
			MetaKeyText:               product.Text,
			MetaKeySurvivors:          string(survivors),
		},
		Owner: addr,
	}
}

// ProductOf decodes and verifies a committed compression product fact.
func ProductOf(evt event.Event) (event.CompressProduct, bool) {
	key := event.EventID(evt.Meta[MetaKeyKey])
	request := event.EventID(evt.Meta[MetaKeyRequest])
	if key == "" || request == "" {
		return event.CompressProduct{}, false
	}
	product := event.CompressProductFor(request, evt.Meta[MetaKeyProducer], key, coveredOf(evt.Meta[MetaKeyCovered]), evt.Meta[MetaKeyText])
	if product.ID != evt.Key {
		return event.CompressProduct{}, false
	}
	if carried := evt.Meta[MetaKeySurvivors]; carried != "" {
		if !replay.ValidAnchorSurvivors([]byte(carried)) {
			return event.CompressProduct{}, false
		}
		product = product.WithCheckpoint([]byte(carried))
	}
	return product, true
}

// coveredOf parses newline-separated covered fact keys in recorded order.
func coveredOf(covered string) []event.EventID {
	if covered == "" {
		return nil
	}
	parts := strings.Split(covered, coveredSeparator)
	out := make([]event.EventID, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, event.EventID(part))
		}
	}
	return out
}
