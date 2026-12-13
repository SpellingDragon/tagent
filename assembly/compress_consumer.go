// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assembly

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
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

// CompressionConsumer holds unanswered session judgments and delegates fold execution to runtime/compress.
type CompressionConsumer struct {
	sessions  compressSessionSource
	products  compressProductStore
	gists     summaryGists
	mu        sync.Mutex
	judgments map[event.Address][]pendingJudgment
	struck    int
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
		judgments: map[event.Address][]pendingJudgment{},
	}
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
	c.note(addr, pendingJudgment{request: request, window: window, windowed: true})
}

func (c *CompressionConsumer) recordRestored(addr event.Address, request event.CompressRequest) {
	c.note(addr, pendingJudgment{request: request})
}

func (c *CompressionConsumer) note(addr event.Address, judgment pendingJudgment) {
	if c == nil || addr.SessionID == "" || judgment.request.ID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for at, held := range c.judgments[addr] {
		if held.request.ID != judgment.request.ID {
			continue
		}
		if !held.windowed && judgment.windowed {
			c.judgments[addr][at] = judgment
		}
		return
	}
	c.judgments[addr] = append(c.judgments[addr], judgment)
}

// NoteProduct strikes the pending judgment answered by product.
func (c *CompressionConsumer) NoteProduct(product event.CompressProduct) {
	if c == nil || product.Answers.Request == "" {
		return
	}
	c.strike(product.Answers.Request)
}

func (c *CompressionConsumer) strike(request event.EventID) bool {
	if c == nil || request == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for addr, filed := range c.judgments {
		for at, held := range filed {
			if held.request.ID != request {
				continue
			}
			rest := append(filed[:at], filed[at+1:]...)
			if len(rest) == 0 {
				delete(c.judgments, addr)
			} else {
				c.judgments[addr] = rest
			}
			c.struck++
			return true
		}
	}
	return false
}

func (c *CompressionConsumer) struckNotes() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.struck
}

func (c *CompressionConsumer) pending(addr event.Address) []pendingJudgment {
	c.mu.Lock()
	defer c.mu.Unlock()
	filed := c.judgments[addr]
	if len(filed) == 0 {
		return nil
	}
	return append([]pendingJudgment(nil), filed...)
}

// Execute delegates batch planning, gist upgrades, and product filing for addr to runtime/compress.
func (c *CompressionConsumer) Execute(ctx context.Context, addr event.Address) error {
	if c == nil || c.sessions == nil || c.products == nil || addr.SessionID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	held := c.pending(addr)
	if len(held) == 0 {
		return nil
	}
	requests := make([]event.CompressRequest, 0, len(held))
	windows := make(map[event.EventID]FoldWindow, len(held))
	for _, item := range held {
		requests = append(requests, item.request)
		if item.windowed {
			windows[item.request.ID] = item.window
		}
	}
	var gistFn func(context.Context, event.Address, string) (string, error)
	if c.gists != nil {
		gistFn = c.gists.SummaryGist
	}
	return compress.ExecutePending(
		ctx,
		addr,
		requests,
		func(id event.EventID) (FoldWindow, bool) {
			w, ok := windows[id]
			return w, ok
		},
		c.sessions.ProjectionOf,
		c.products.HoldsCompressProduct,
		c.products.FileCompressProduct,
		func(id event.EventID) { c.strike(id) },
		gistFn,
		assemblyWarn,
	)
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

func judgmentOf(evt event.Event) (event.Address, event.CompressRequest, bool) {
	return compress.JudgmentOf(evt)
}

// Reduce folds one committed compression request or product fact into the consumer account.
func (c *CompressionConsumer) Reduce(_ context.Context, evt event.Event) error {
	if c == nil {
		return nil
	}
	if addr, request, judgment := judgmentOf(evt); judgment {
		c.recordRestored(addr, request)
		return nil
	}
	if product, stated := compressProductOf(evt); stated {
		c.NoteProduct(product)
	}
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
