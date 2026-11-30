// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
//
// The compression consumer: the execution half of compression. A producer judges
// material over its bound and files a compress request; the consumer reads the
// material that request names, folds it through the projection and files the
// compress product the execution minted. Judgment and execution share no step,
// so what material went is a fact of the chain beside why it went.
package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// CompressionConsumerName is the stable name the compression consumer answers.
const CompressionConsumerName = "compress-consumer"

// compressionProducer names the mechanism a compress product is filed under: the
// consumer itself, so a product states who executed the judgment it answers.
const compressionProducer = "assembly.compress-consumer"

// metaKeyCompressRequest, metaKeyCompressProducer, metaKeyCompressKey,
// metaKeyCompressCovered, metaKeyCompressText and metaKeyCompressSurvivors are
// the metadata keys a compress product fact carries: the product states its five fields, and the event metadata
// is the one durable record of them, because a product is material of the
// projection and never a message of the transcript.
const (
	metaKeyCompressRequest   = "compress_request"
	metaKeyCompressProducer  = "compress_producer"
	metaKeyCompressKey       = "compress_key"
	metaKeyCompressCovered   = "compress_covered"
	metaKeyCompressText      = "compress_text"
	metaKeyCompressSurvivors = "compress_survivors"
)

// compressCoveredSeparator separates the covered keys one product fact states:
// an event key carries no newline, so the list reads back in its own order.
const compressCoveredSeparator = "\n"

// CompressionConsumer executes the compression judgments filed on a chain. It
// reads the material one request names, executes the fold the judgment already
// made and files the product, so the projection restores that product from the
// chain instead of folding the material a second time.
//
// The redline list (3 rules):
// MUST file at most one product per request: the product identity is content-addressed over the judgment.
// MUST NOT judge material of its own: only the requests already on the chain are executed.
// MUST NOT execute a judgment whose material does not stand: it stays pending rather than answering a product of other material.
type CompressionConsumer struct {
	sessions compressSessionSource
	products compressProductStore
	// gists is the model face the consumer asks for the semantic summary of the
	// oldest band. A consumer beside none records the mechanical form, which is
	// the bounded text the fold itself minted.
	gists summaryGists
	mu    sync.Mutex
	// judgments holds the requests one chain filed that no product answers yet, in
	// filing order, keyed by the full address whose material they name. A judgment
	// a product answers leaves this account: the request and the product that
	// answers it stay on the chain, and the consumer reads that answer back by
	// identity instead of holding every answer it ever saw.
	judgments map[event.Address][]pendingJudgment
	// struck counts the judgments a product answered here: the notes that removed
	// a pending judgment, so a note of an answer the account already struck counts
	// once.
	struck int
}

// pendingJudgment is one judgment the consumer still owes beside the window it was
// judged under. The window is the declaration in effect at the judgment, carried
// only in memory: a binding change that lands between the judgment and its
// execution never rewrites the decision the judgment already made, and it never
// reaches a persistent fact, a JSON key or the chain format.
//
// A judgment restored from a checkpoint states no window: the cut that seated it
// recorded the judgment, not the declaration that made it. Such a judgment is
// judged again under the declaration in effect now rather than executed under a
// window it was never judged under (see CompressionConsumer.Execute).
type pendingJudgment struct {
	request event.CompressRequest
	window  FoldWindow
	// windowed reports whether window is the declaration this judgment was made
	// under. It stands false for a judgment a checkpoint restored.
	windowed bool
}

// compressSessionSource is the address face the consumer reads one commit
// through: the agent session chain a committed fact belongs to, and the projection
// and the window that chain registered.
type compressSessionSource interface {
	// SessionOf reports the agent session chain one committed fact belongs to.
	SessionOf(ctx context.Context, id event.EventID) (event.Address, bool)
	// ProjectionOf reports the projection one chain registered for replay beside
	// the window it was registered under.
	ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool)
}

// compressProductStore is the product ledger face the consumer files one
// execution through: the filing of one execution result, and the answer the
// chain of an address already states.
type compressProductStore interface {
	// FileCompressProduct files one execution result on the chain of the address
	// whose material was folded, and answers the judgment it names: the answer
	// follows the fact inside one unit of the run's quiet-point fence, so a cut
	// taken after the landing states the answer beside the fact, and the execution
	// the consumer reads as owed stops being owed.
	FileCompressProduct(ctx context.Context, addr event.Address, product event.CompressProduct) error
	// HoldsCompressProduct answers whether the chain of one address already
	// carries the product the execution of one judgment would file. The product
	// identity is content-addressed over the judgment, the producer and the fold
	// product key — never over the product text — so the identity is computed
	// before the material folds again and the answer is read at that identity
	// instead of through the answers the process happens to hold.
	HoldsCompressProduct(ctx context.Context, addr event.Address, request, key event.EventID) (bool, error)
}

// compressExecutor is the face a producer hands one chain's judgments to, so the
// material folds in the commit that judged it instead of waiting for the next one.
type compressExecutor interface {
	// Execute runs every judgment of one address that no product answers yet.
	Execute(ctx context.Context, addr event.Address) error
}

// The consumer serves the fact→observation port the age fold plugin serves, and
// executes the judgments a producer filed.
var (
	_ plugin.Instance           = (*CompressionConsumer)(nil)
	_ plugin.PostCommitObserver = (*CompressionConsumer)(nil)
	_ compressExecutor          = (*CompressionConsumer)(nil)
)

// NewCompressionConsumer assembles the consumer over the session replay face and
// the product ledger face of one run. A nil face answers no session and files no
// product, so an assembly mounted beside none executes nothing instead of
// failing on the first commit.
func NewCompressionConsumer(sessions compressSessionSource, products compressProductStore) *CompressionConsumer {
	return &CompressionConsumer{
		sessions:  sessions,
		products:  products,
		judgments: map[event.Address][]pendingJudgment{},
	}
}

// Name reports the stable name of this plugin instance.
func (c *CompressionConsumer) Name() string { return CompressionConsumerName }

// withSummaryGist attaches the model face the consumer asks for the semantic
// summary of the oldest band. The face is what turns a summary fact into a gist
// of the material it covers; a consumer beside none records the bounded
// mechanical form the fold minted.
func (c *CompressionConsumer) withSummaryGist(gists summaryGists) *CompressionConsumer {
	if c == nil {
		return c
	}
	c.gists = gists
	return c
}

// Port reports the consumption the consumer serves: one committed fact in, one
// execution of the judgments already on the chain.
func (c *CompressionConsumer) Port() plugin.Port { return plugin.PortFactObservation }

// Material declares what this consumer reads, when it reads it and what a failed
// reading leaves behind: one committed fact read after its commit, where a failed
// execution is a named gap and the judgments on the chain keep standing for the
// next reading.
func (c *CompressionConsumer) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

// ObserveCommit executes the judgments one chain filed that no product answers
// yet: the fact that triggered it names the chain, and every judgment of that
// chain stands where the producer left it.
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

// Record notes one judgment a producer filed for a chain, beside the window the
// judgment was made under, so the consumer executes it under that declaration. A
// judgment already noted is noted once: the identity is content-addressed, so a
// re-filed judgment is the same judgment.
func (c *CompressionConsumer) Record(addr event.Address, request event.CompressRequest, window FoldWindow) {
	c.note(addr, pendingJudgment{request: request, window: window, windowed: true})
}

// recordRestored notes one judgment a checkpoint stated, with no window beside it:
// the cut recorded the judgment and not the declaration that made it.
func (c *CompressionConsumer) recordRestored(addr event.Address, request event.CompressRequest) {
	c.note(addr, pendingJudgment{request: request})
}

// note seats one judgment under the order it was filed in, once per identity.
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

// NoteProduct notes one product a chain already carries, so the judgment it
// answers is never executed a second time: this is the restart path, where the
// products of a chain answer judgments the process does not owe yet. The account
// holds the batch still owed and never the answers it read, so the note removes
// the judgment and the answer stays where the chain states it.
func (c *CompressionConsumer) NoteProduct(product event.CompressProduct) {
	if c == nil || product.Answers.Request == "" {
		return
	}
	c.strike(product.Answers.Request)
}

// strike removes the judgment one product answers from the batch this account
// still owes, and reports whether it removed one. The answer outlives the account:
// the request and the product stay on the chain, so a judgment already struck is
// an execution the consumer owes nothing for and a second note of it removes
// nothing.
func (c *CompressionConsumer) strike(request event.EventID) bool {
	if c == nil || request == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.strikeLocked(request)
}

// strikeLocked removes one answered judgment from the chain that filed it, so the
// account of a chain that owes nothing is no key at all. The removal is by
// identity and never by position: a judgment filed out of order is the judgment
// whose own product answers it, whatever stands around it. The caller holds the
// consumer lock.
func (c *CompressionConsumer) strikeLocked(request event.EventID) bool {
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

// struckNotes reports how many judgments this consumer read an answer for: one
// per answer that removed a judgment it still owed.
func (c *CompressionConsumer) struckNotes() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.struck
}

// Execute runs every judgment of one chain no product answers yet: it reads the
// material the judgment named, folds it and files the product beside it. A chain
// whose projection the run registered none of, and a window naming no positive
// token window, execute nothing — the judgment stays pending as the unexecuted
// judgment it is.
//
// The pass reads the projection and never judges the material afresh: whether
// material is over its bound is already the request on the chain, and the plan
// only answers which product that request names.
// - The plan runs under the window each judgment was made with, never under the window in effect now: a binding change that lands between the judgment and its execution changes the next judgment, and the pending one still folds what it judged under the declaration that judged it. The plans are taken once per distinct window, so an execution owing several judgments under one declaration pays for that declaration once.
// - A judgment a checkpoint restored states no window: the cut recorded the judgment and not the declaration behind it, so it is judged again under the declaration in effect now instead of being executed under a window it never judged by. A re-judged judgment whose plan does not name it stays pending, because the material it named does not stand as that declaration folds it.
// - The plan is executed over the accounting-free view the production judged (foldProjectionOf): the products name the conversation material, and delivery settlement lines stay in the projection the model reads.
// - A history summary covers every settlement fact inside the band it folds: settlement lines never count as fold material (foldProjectionOf), the summary consumes their accounting beside the turns, and the facts stay on the chain readable by identity.
// - The checkpoint is a pure whole-batch preflight, so its survivors equal the entries left by applying that same batch.
// - A judgment the chain already answers is struck before the material is summarized: the product identity is content-addressed over the judgment, the producer and the fold product key, so the answer is read back by identity and the execution costs no model call and no second product.
// - The oldest-band gist is read before the checkpoint, so the survivors a restart rebuilds state the text the chain records rather than the mechanical form the fold minted.
// - Every product is filed through the product ledger face, which answers the judgment it names: the batch shrinks as it is filed, so the account the consumer holds is never one the chain disagrees with.
func (c *CompressionConsumer) Execute(ctx context.Context, addr event.Address) error {
	if c == nil || c.sessions == nil || c.products == nil || addr.SessionID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pending := c.pending(addr)
	if len(pending) == 0 {
		return nil
	}
	projection, current, carried := c.sessions.ProjectionOf(ctx, addr)
	if !carried || projection == nil {
		return nil
	}
	folded := foldProjectionOf(ctx, projection)
	if folded == nil {
		return nil
	}
	windowOf := func(judgment pendingJudgment) FoldWindow {
		if judgment.windowed {
			return judgment.window
		}
		return current
	}
	named := map[FoldWindow]map[event.EventID]replay.FoldProduct{}
	for _, judgment := range pending {
		window := windowOf(judgment)
		if _, planned := named[window]; planned {
			continue
		}
		named[window] = c.planProducts(ctx, folded, window)
	}
	batch := make([]replay.FoldProduct, 0, len(pending))
	for _, judgment := range pending {
		product, stands := named[windowOf(judgment)][judgment.request.ID]
		if !stands {
			continue
		}
		executed, err := c.products.HoldsCompressProduct(ctx, addr, judgment.request.ID, product.Entry.Key)
		if err != nil {
			return err
		}
		if executed {
			c.strike(judgment.request.ID)
			continue
		}
		batch = append(batch, coverSettlementFacts(product, projection))
	}
	for at := range batch {
		batch[at] = c.summarizeProduct(ctx, addr, batch[at])
	}
	var checkpoint []byte
	if len(batch) > 0 {
		checkpoint = anchorCheckpointOf(replay.FoldedEntries(projection.Entries(), batch))
	}
	for at, product := range batch {
		minted := event.CompressProductFor(product.Request.ID, compressionProducer, product.Entry.Key, product.Covered, product.Entry.Content)
		if at == len(batch)-1 {
			minted = minted.WithCheckpoint(checkpoint)
		}
		if err := c.products.FileCompressProduct(ctx, addr, minted); err != nil {
			return err
		}
		projection.ApplyProducts([]replay.FoldProduct{product})
	}
	return nil
}

// planProducts answers the products one window names over a folded projection, by
// the judgment identity each product answers. A window naming no positive token
// window plans nothing: a fold under it never fires, so no judgment made under it
// names a product to execute.
func (c *CompressionConsumer) planProducts(ctx context.Context, folded *replay.ReplayProjection, window FoldWindow) map[event.EventID]replay.FoldProduct {
	threshold := window.VolumeThresholdBytes()
	if threshold <= 0 {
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

// summarizeProduct answers the text one history summary records: the semantic
// gist the addressed agent's model answers for the material the fold consumed. A
// consumer beside no gist face, an agent holding no model, a failed request and an
// empty answer all keep the mechanical text the fold minted, so a summary is never
// empty and never blocks the fold: the degradation is the form the fold already
// states, and the reason it was taken is reported.
//
// The answer enters the projection as the model wrote it. The line a request
// presents is truncated where the projection maps it, so no byte bound is applied
// twice and the model's own sampling bounds what it may generate.
func (c *CompressionConsumer) summarizeProduct(ctx context.Context, addr event.Address, product replay.FoldProduct) replay.FoldProduct {
	if c == nil || c.gists == nil || product.Entry.Type != replay.ProjectionTypeHistorySummary {
		return product
	}
	gist, err := c.gists.SummaryGist(ctx, addr, product.Entry.Content)
	if err != nil {
		assemblyWarn("tagent: the semantic summary of session %s stayed mechanical err=%v", addr.SessionID, err)
		return product
	}
	text := strings.TrimSpace(gist)
	if text == "" {
		assemblyWarn("tagent: the semantic summary of session %s answered no text, kept mechanical", addr.SessionID)
		return product
	}
	product.Entry.Content = text
	return product
}

// anchorEntry is one entry of the projection state a fold checkpoint carries.
// Its fields name the entry as the chain states it: identity, frozen type, one
// line of summary, the text of a fold product and the moment. No field reads a
// kind off a key's spelling.
//
//   - A mapped entry carries no text: the fact the entry names states its message, so a restore reads that text back by key and the checkpoint stays the size of the entries it names instead of the size of the bodies behind them.
//   - A fold product carries the text it minted: the product fact files that text under the identity CompressProductFor mints from the request, the producer and the key, which no read of the entry's key reaches, so a restore states the entry from the text the payload carries. That text is the bounded summary the age bound already holds, never the material it covered, so the checkpoint carries the startup state's own copy of it and no second authority over what the product states.
type anchorEntry struct {
	Key     event.EventID
	Type    string
	Summary string
	Content string `json:",omitempty"`
	Time    int64
}

// carriedTextOf reports the text one projection entry states in a checkpoint: the
// text a fold minted, and nothing for an entry the chain states itself.
//
// The minted text is the only readable statement of that entry at boot, so the
// payload keeps it: the entry names the fold product key, and the fact that states
// the text is keyed by the identity minted from the request, the producer and that
// key — the request is no field of the entry — so no identity the payload carries
// reaches the fact. Reading it back would mean scanning every product fact of the
// chain for the key, and re-minting it is refused: a restore that asked the model
// again would state a second summary beside the one the chain records.
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func carriedTextOf(entry replay.ProjectionEntry) string {
	switch entry.Type {
	case replay.ProjectionTypeSegmentFold, replay.ProjectionTypeHistorySummary:
		return entry.Content
	default:
		return ""
	}
}

// anchorCheckpointOf states the projection entries a fold leaves as an opaque
// recovery payload: identity, frozen type, summary, the minted text of a fold
// product and moment, in display order. The bytes are a chain fact's payload,
// never a wording the model reads, and they grow with the entries a fold leaves
// rather than with the material those entries were folded from: the text every
// mapped entry renders stands on the chain under the key the payload names, and
// the text a fold product minted is bounded by the age bound.
func anchorCheckpointOf(entries []replay.ProjectionEntry) []byte {
	out := make([]anchorEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, anchorEntry{
			Key:     entry.Key,
			Type:    entry.Type,
			Summary: entry.Summary,
			Content: carriedTextOf(entry),
			Time:    entry.Time.UnixMilli(),
		})
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return encoded
}

// coverSettlementFacts extends the coverage of one history summary with the
// delivery settlement facts that stand between the oldest and the newest entry
// it folds. A segment product is left as it stands: it folds process detail of
// the new band, which the settlement facts never join. The function is a no-op
// for a summary that covers no entry of the projection it is applied to.
func coverSettlementFacts(product replay.FoldProduct, projection *replay.ReplayProjection) replay.FoldProduct {
	if projection == nil || product.Entry.Type != replay.ProjectionTypeHistorySummary {
		return product
	}
	entries := projection.Entries()
	position := make(map[event.EventID]int, len(entries))
	for at, entry := range entries {
		position[entry.Key] = at
	}
	low, high := len(entries), -1
	for _, key := range product.Covered {
		at, held := position[key]
		if !held {
			continue
		}
		if at < low {
			low = at
		}
		if at > high {
			high = at
		}
	}
	if high < low {
		return product
	}
	extra := make([]event.EventID, 0, 2)
	for at := low; at <= high; at++ {
		if entries[at].Type != deliverySettlementType {
			continue
		}
		extra = append(extra, entries[at].Key)
	}
	if len(extra) == 0 {
		return product
	}
	product.Covered = append(append([]event.EventID{}, product.Covered...), extra...)
	return product
}

// pending reports the judgments one chain filed that no product answers yet, in
// filing order, as the batch an execution of that chain owes. The batch is a copy:
// the execution strikes the judgments it answers as it goes.
func (c *CompressionConsumer) pending(addr event.Address) []pendingJudgment {
	c.mu.Lock()
	defer c.mu.Unlock()
	filed := c.judgments[addr]
	if len(filed) == 0 {
		return nil
	}
	return append([]pendingJudgment(nil), filed...)
}

// judgmentOf reads one committed fact as the judgment it states, under the full
// address its owner names. Another fact type, a missing session or a missing
// identity is not a judgment of this consumer.
//
// The content-addressed identity carries the producer and subject, so recovery
// reconstructs only what the chain holds and never invents a window.
func judgmentOf(evt event.Event) (event.Address, event.CompressRequest, bool) {
	if evt.Type != event.CompressRequestType || evt.Key == "" {
		return event.Address{}, event.CompressRequest{}, false
	}
	addr := replayAddressOf(evt)
	if addr.SessionID == "" {
		return event.Address{}, event.CompressRequest{}, false
	}
	return addr, event.CompressRequest{
		ID:     evt.Key,
		Reason: evt.Meta[event.MetaKeyEventSummary],
		At:     evt.Timestamp,
	}, true
}

// Reduce folds one committed compression fact into the account this consumer
// derives: a judgment the chain carries is a batch the consumer still owes, and a
// product answers the judgment it names, whichever process committed it. The fold
// is the consumer's whole derivation face — the live commit and the rebuild of a
// chain past its cut both drive it — so a restarted run reads the judgments the
// chain filed instead of waiting for the material to be judged a second time, and
// a judgment a product answers executes nothing.
//
// The fold starts no work: the judgments it seats wait for the observation duty
// of this consumer (Execute), which the recovery never drives.
func (c *CompressionConsumer) Reduce(ctx context.Context, evt event.Event) error {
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

// Reduce folds one committed fact into the compression account the run mounts,
// through the consumer that holds it.
func (s compressStateSlice) Reduce(ctx context.Context, evt event.Event) error {
	r := s.run
	r.mu.Lock()
	consumer := r.compress
	r.mu.Unlock()
	return consumer.Reduce(ctx, evt)
}

// DrivesObservation declares that the consumer behind this slice executes the
// judgments it seats: the material folds and the products are filed beside the
// state this slice states, so a recovery seats the judgments and leaves their
// execution to the process that serves the chain.
func (s compressStateSlice) DrivesObservation() {}

// FileCompressProduct files one execution result on the chain of the address whose
// material was folded.
func (s ageFoldSessions) FileCompressProduct(ctx context.Context, addr event.Address, product event.CompressProduct) error {
	return s.run.fileCompressProduct(ctx, addr, product)
}

// HoldsCompressProduct reads one judgment's answer back by identity.
func (s ageFoldSessions) HoldsCompressProduct(ctx context.Context, addr event.Address, request, key event.EventID) (bool, error) {
	return s.run.holdsCompressProduct(ctx, addr, request, key)
}

// holdsCompressProduct answers whether this run's chain already carries the
// product one judgment would be executed as: the identity is content-addressed
// over the judgment, the producer and the product key, so the answer is read at
// one identity — the live ledger first, then the record the chain keeps — instead
// of being restated in the account this process holds.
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

// fileCompressProduct lands one execution result in the live ledger of this run
// under the product's content-addressed identity: a product already on record is
// left as it stands, so one judgment answers one product however often the
// execution runs. The consumer answers the judgment here rather than beside the
// call, so the answer follows the fact inside one unit of the quiet-point fence.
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

// compressProductEvent renders one product fact as the event it commits as: the
// product identity as the event key, the address whose material was folded as the
// owner and the five fields of the product in the event metadata. The message
// stays empty, because a product is material the projection rebuilds and never
// material the transcript carries.
func compressProductEvent(addr event.Address, product event.CompressProduct, at time.Time) event.Event {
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
			metaKeyCompressRequest:    string(product.Answers.Request),
			metaKeyCompressProducer:   product.Answers.Producer,
			metaKeyCompressKey:        string(product.Key),
			metaKeyCompressCovered:    strings.Join(covered, compressCoveredSeparator),
			metaKeyCompressText:       product.Text,
			metaKeyCompressSurvivors:  string(survivors),
		},
		Owner: addr,
	}
}

// compressProductOf reads one committed product fact back as the product it
// carries, and reports whether the fact states every field of one. A fact
// spelling another identity than its own key, and a fact naming no product key,
// answer no product: a product is restored from the one fact that states it, and
// a half-stated fact is refused by name instead of restoring invented material.
func compressProductOf(evt event.Event) (event.CompressProduct, bool) {
	key := event.EventID(evt.Meta[metaKeyCompressKey])
	request := event.EventID(evt.Meta[metaKeyCompressRequest])
	if key == "" || request == "" {
		return event.CompressProduct{}, false
	}
	product := event.CompressProductFor(request, evt.Meta[metaKeyCompressProducer], key, compressCoveredOf(evt.Meta[metaKeyCompressCovered]), evt.Meta[metaKeyCompressText])
	if product.ID != evt.Key {
		return event.CompressProduct{}, false
	}
	if carried := evt.Meta[metaKeyCompressSurvivors]; carried != "" {
		var checkpoint []anchorEntry
		if err := json.Unmarshal([]byte(carried), &checkpoint); err != nil {
			return event.CompressProduct{}, false
		}
		product = product.WithCheckpoint([]byte(carried))
	}
	return product, true
}

// compressCoveredOf reads the covered keys one product fact states, in their
// recorded order.
func compressCoveredOf(covered string) []event.EventID {
	if covered == "" {
		return nil
	}
	parts := strings.Split(covered, compressCoveredSeparator)
	out := make([]event.EventID, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		out = append(out, event.EventID(part))
	}
	return out
}
