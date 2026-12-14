// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assembly

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

// CompressionConsumerName is the stable name the compression consumer answers.
const CompressionConsumerName = compress.CompressionConsumerName

const compressionProducer = compress.ProducerName

const metaKeyCompressRequest = compress.MetaKeyRequest

const metaKeyCompressProducer = compress.MetaKeyProducer

const metaKeyCompressKey = compress.MetaKeyKey

const metaKeyCompressCovered = compress.MetaKeyCovered

const metaKeyCompressText = compress.MetaKeyText

const metaKeyCompressSurvivors = compress.MetaKeySurvivors

type compressHost = interface {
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
}

// CompressionConsumer holds unanswered session judgments and delegates fold execution to runtime/compress.
type CompressionConsumer struct {
	sessions  compressSessionSource
	products  compressProductStore
	gists     summaryGists
	host      compressHost
	mu        sync.Mutex
	judgments map[event.Address][]pendingJudgment
	struck    int
	mirrorRev uint64
}

type pendingJudgment struct {
	request  event.CompressRequest
	window   FoldWindow
	windowed bool
}

type compressSessionSource interface {
	SessionOf(ctx context.Context, id event.EventID) (event.Address, bool)
	ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool)
}

type compressProductStore interface {
	FileCompressProduct(ctx context.Context, addr event.Address, product event.CompressProduct) error
	HoldsCompressProduct(ctx context.Context, addr event.Address, request, key event.EventID) (bool, error)
}

type compressExecutor interface {
	Execute(ctx context.Context, addr event.Address) error
}

var (
	_ plugin.Instance           = (*CompressionConsumer)(nil)
	_ plugin.PostCommitObserver = (*CompressionConsumer)(nil)
	_ compressExecutor          = (*CompressionConsumer)(nil)
)

// NewCompressionConsumer constructs a compression consumer over the session source and product store.
func NewCompressionConsumer(sessions compressSessionSource, products compressProductStore) *CompressionConsumer {
	return &CompressionConsumer{
		sessions:  sessions,
		products:  products,
		host:      compress.NewConsumer(),
		judgments: map[event.Address][]pendingJudgment{},
	}
}

func (c *CompressionConsumer) ensureHost() compressHost {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	h := c.host
	if h == nil {
		h = compress.NewConsumer()
		c.host = h
	}
	c.mu.Unlock()
	return h
}

func (c *CompressionConsumer) syncMirror() {
	if c == nil {
		return
	}
	h := c.ensureHost()
	if h == nil {
		return
	}
	snap := map[event.Address][]pendingJudgment{}
	rev, struck := h.Snapshot(func(addr event.Address, request event.CompressRequest, window FoldWindow, windowed bool) {
		snap[addr] = append(snap[addr], pendingJudgment{request: request, window: window, windowed: windowed})
	})
	c.mu.Lock()
	if rev > c.mirrorRev {
		c.mirrorRev = rev
		c.judgments = snap
		c.struck = struck
	}
	c.mu.Unlock()
}

func (c *CompressionConsumer) importDirectJudgments() {
	h := c.ensureHost()
	if h == nil {
		return
	}
	c.mu.Lock()
	if c.mirrorRev != 0 || len(c.judgments) == 0 {
		c.mu.Unlock()
		return
	}
	snap := make(map[event.Address][]pendingJudgment, len(c.judgments))
	for addr, list := range c.judgments {
		snap[addr] = append([]pendingJudgment(nil), list...)
	}
	c.mu.Unlock()
	for addr, list := range snap {
		for _, item := range list {
			if item.windowed {
				h.Record(addr, item.request, item.window)
			} else {
				h.RecordRestored(addr, item.request)
			}
		}
	}
	c.syncMirror()
}

// Name reports the stable name of this plugin instance.
func (c *CompressionConsumer) Name() string { return CompressionConsumerName }

func (c *CompressionConsumer) withSummaryGist(gists summaryGists) *CompressionConsumer {
	if c == nil {
		return nil
	}
	c.gists = gists
	return c
}

// Material declares post-commit fact observation with gap recording on failure.
func (c *CompressionConsumer) Material() plugin.Material { return compress.ConsumerMaterial() }

// ObserveCommit executes unanswered judgments of the chain that owns id.
func (c *CompressionConsumer) ObserveCommit(ctx context.Context, id event.EventID) error {
	if c == nil || c.sessions == nil || c.products == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	addr, held := c.sessions.SessionOf(ctx, id)
	if !held {
		return nil
	}
	return c.Execute(ctx, addr)
}

// Record notes one judgment filed under window in filing order.
func (c *CompressionConsumer) Record(addr event.Address, request event.CompressRequest, window FoldWindow) {
	if h := c.ensureHost(); h != nil {
		h.Record(addr, request, window)
		c.syncMirror()
	}
}

// NoteProduct strikes the pending judgment answered by product.
func (c *CompressionConsumer) NoteProduct(product event.CompressProduct) {
	if h := c.ensureHost(); h != nil && product.Answers.Request != "" {
		h.NoteProduct(product)
		c.syncMirror()
	}
}

func (c *CompressionConsumer) strike(request event.EventID) bool {
	h := c.ensureHost()
	if h == nil || request == "" {
		return false
	}
	struck := h.Strike(request)
	if struck {
		c.syncMirror()
	}
	return struck
}

func (c *CompressionConsumer) struckNotes() int {
	h := c.ensureHost()
	if h == nil {
		return 0
	}
	return h.StruckNotes()
}

func (c *CompressionConsumer) pending(addr event.Address) []pendingJudgment {
	h := c.ensureHost()
	if h == nil {
		return nil
	}
	var out []pendingJudgment
	h.Pending(addr, func(request event.CompressRequest, window FoldWindow, windowed bool) {
		out = append(out, pendingJudgment{request: request, window: window, windowed: windowed})
	})
	return out
}

type compressRunPorts struct {
	sessions compressSessionSource
	products compressProductStore
	gists    summaryGists
}

func (p compressRunPorts) ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool) {
	return p.sessions.ProjectionOf(ctx, addr)
}

func (p compressRunPorts) HoldsProduct(ctx context.Context, addr event.Address, request, key event.EventID) (bool, error) {
	return p.products.HoldsCompressProduct(ctx, addr, request, key)
}

func (p compressRunPorts) FileProduct(ctx context.Context, addr event.Address, product event.CompressProduct) error {
	return p.products.FileCompressProduct(ctx, addr, product)
}

func (p compressRunPorts) HasGist() bool {
	return p.gists != nil
}

func (p compressRunPorts) Gist(ctx context.Context, addr event.Address, material string) (string, error) {
	if p.gists == nil {
		return "", nil
	}
	return p.gists.SummaryGist(ctx, addr, material)
}

func (p compressRunPorts) Warnf(format string, args ...any) {
	assemblyWarn(format, args...)
}

// Execute delegates batch planning, gist upgrades, and product filing for addr to runtime/compress.
func (c *CompressionConsumer) Execute(ctx context.Context, addr event.Address) error {
	if c == nil || c.sessions == nil || c.products == nil || addr.SessionID == "" {
		return nil
	}
	h := c.ensureHost()
	if h == nil {
		return nil
	}
	err := h.Execute(ctx, addr, compressRunPorts{
		sessions: c.sessions,
		products: c.products,
		gists:    c.gists,
	})
	c.syncMirror()
	return err
}

func (c *CompressionConsumer) planProducts(ctx context.Context, folded *replay.ReplayProjection, window FoldWindow) map[event.EventID]replay.FoldProduct {
	return compress.PlanProducts(ctx, folded, window)
}

func (c *CompressionConsumer) summarizeProduct(ctx context.Context, addr event.Address, product replay.FoldProduct) replay.FoldProduct {
	var gistFn func(context.Context, event.Address, string) (string, error)
	if c != nil && c.gists != nil {
		gistFn = c.gists.SummaryGist
	}
	return compress.SummarizeProduct(ctx, addr, product, gistFn, assemblyWarn)
}

type anchorEntry struct {
	Key     event.EventID
	Type    string
	Summary string
	Content string `json:",omitempty"`
	Time    int64
}

func carriedTextOf(entry replay.ProjectionEntry) string {
	return replay.CarriedTextOf(entry)
}

func anchorCheckpointOf(entries []replay.ProjectionEntry) []byte {
	return replay.EncodeAnchorSurvivors(entries)
}

func coverSettlementFacts(product replay.FoldProduct, projection *replay.ReplayProjection) replay.FoldProduct {
	return replay.CoverEntriesOfType(product, projection, compress.SettlementEntryType)
}

// Reduce folds one committed compression request or product fact into the consumer account.
func (c *CompressionConsumer) Reduce(ctx context.Context, evt event.Event) error {
	h := c.ensureHost()
	if h == nil {
		return nil
	}
	if err := h.Reduce(ctx, evt); err != nil {
		return err
	}
	c.syncMirror()
	return nil
}

// Reduce forwards committed fact reduction to the run's mounted compression consumer.
func (s compressStateSlice) Reduce(ctx context.Context, evt event.Event) error {
	s.run.mu.Lock()
	consumer := s.run.compress
	s.run.mu.Unlock()
	return consumer.Reduce(ctx, evt)
}

// DrivesObservation marks the compression slice as observation-driven so recovery does not execute pending folds.
func (s compressStateSlice) DrivesObservation() {}

// FileCompressProduct commits one fold product on the addressed session chain.
func (s ageFoldSessions) FileCompressProduct(ctx context.Context, addr event.Address, product event.CompressProduct) error {
	return s.run.fileCompressProduct(ctx, addr, product)
}

// HoldsCompressProduct checks whether the chain already holds a product for request and key.
func (s ageFoldSessions) HoldsCompressProduct(ctx context.Context, addr event.Address, request, key event.EventID) (bool, error) {
	return s.run.holdsCompressProduct(ctx, addr, request, key)
}

func (r *Run) holdsCompressProduct(ctx context.Context, addr event.Address, request, key event.EventID) (bool, error) {
	if request == "" || key == "" {
		return false, nil
	}
	minted := event.CompressProductFor(request, compressionProducer, key, nil, "")
	r.mu.Lock()
	_, live := r.facts[minted.ID]
	r.mu.Unlock()
	if live {
		return true, nil
	}
	return r.chainHoldsFact(ctx, event.Event{Key: minted.ID, Owner: addr})
}

func (r *Run) fileCompressProduct(ctx context.Context, addr event.Address, product event.CompressProduct) error {
	if addr.SessionID == "" {
		return errors.New("tagent: the compression product names no session chain")
	}
	if product.FactKey() == "" {
		return errors.New("tagent: the compression product carries no identity")
	}
	r.flight.enter()
	defer r.flight.leave()
	r.mu.Lock()
	_, filed := r.facts[product.ID]
	consumer := r.compress
	r.mu.Unlock()
	if filed {
		consumer.strike(product.Answers.Request)
		return nil
	}
	if _, err := r.commitFactChecked(ctx, compressProductEvent(addr, product, time.Now())); err != nil {
		assemblyWarn("tagent: the compression product of session %s was not committed err=%v", addr.SessionID, err)
		return err
	}
	consumer.strike(product.Answers.Request)
	return nil
}

func compressProductEvent(addr event.Address, product event.CompressProduct, at time.Time) event.Event {
	return compress.ProductEvent(addr, product, at)
}

func compressProductOf(evt event.Event) (event.CompressProduct, bool) {
	return compress.ProductOf(evt)
}
