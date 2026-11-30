// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assembly

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// AgeFoldPluginName is the stable name the age fold plugin instance answers.
const AgeFoldPluginName = "age-fold"

// FoldWindow is the session window one session chain registered: the context
// window the chain is replayed into, in tokens, and the fold settings the
// declaration gave that window. The unset settings read their declaration
// defaults when the window is normalized, so a declaration naming only its
// context window folds under the default share of its own window.
type FoldWindow struct {
	// ContextWindow is the session context size the chain presents, in tokens.
	ContextWindow int
	// CompressThreshold is the share of that window the replayed projection may
	// fill before the age fold runs.
	CompressThreshold float64
	// KeepRecentTasks is the number of recent task turns the age fold keeps whole.
	KeepRecentTasks int
}

// VolumeThresholdBytes reports the rendered volume a projection of this window
// may carry before an age fold is due, in bytes: the share of the window the
// declaration allows, converted at the one character-to-token ratio the budget
// assembly packs requests under, so the fold fires where the assembly would
// start degrading the projection rather than after it already had. A window
// naming no tokens reports no threshold, and a fold read under it never fires.
//
// The threshold bounds the conversation alone. The delivery settlement receipts
// a projection carries beside it state what the host owes and how far a delivery
// got: they are presented to the model, but they are not a turn, so they neither
// spend this threshold nor make the material beside them fold sooner. A receipt
// leaves the projection with the turns it arrived beside, covered by the fold
// that overtakes them (see coverSettlementFacts).
func (w FoldWindow) VolumeThresholdBytes() int {
	if w.ContextWindow <= 0 {
		return 0
	}
	ratio := w.CompressThreshold
	if ratio <= 0 || ratio > 1 {
		ratio = config.DefaultCompressThreshold
	}
	return int(float64(w.ContextWindow*replay.BudgetCharsPerToken) * ratio)
}

// SessionFolds is the age fold's address face: it resolves a fact's chain,
// projection, window, checkpoint request and compression judgment filing. The
// composition root implements it over the live ledger and replay registry, and
// the full agent+session address keeps shared session ids isolated.
//
// 红线清单（3 条）：
// MUST answer a fact no session chain owns as unowned.
// MUST answer the projection and the window the session registered, never one the plugin invents.
// MUST NOT fold a session whose registered window names no positive token window.
type SessionFolds interface {
	// SessionOf reports the agent session chain one committed fact belongs to.
	SessionOf(ctx context.Context, id event.EventID) (event.Address, bool)
	// ProjectionOf reports the projection one chain registered for replay beside
	// the window it was registered under.
	ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool)
	// RequestCheckpoint asks for a checkpoint of one chain. The request is a
	// signal: the filer takes the cut at a quiet point, and the caller never waits
	// for the cut it asked for.
	RequestCheckpoint(ctx context.Context, addr event.Address)
	// FileCompressRequest files one compression judgment the fold answered on the
	// chain of the address whose material was judged, beside the window the
	// judgment was made under.
	FileCompressRequest(ctx context.Context, addr event.Address, request event.CompressRequest, window FoldWindow) error
}

// AgeFoldPlugin judges the projection of the session the committed fact belongs
// to once its rendered volume passes the window threshold: the process detail of
// the older task turns is due for a fold and the middle band for one history
// summary. The plugin files each judgment as a compress request and executes
// nothing of it, so why material goes is a fact beside the product that says
// what went, and the consumer that reads the request does the folding.
//
// The plugin is an instance of the material flow like any other: it reads the
// fact material and answers an observation, so the pipeline dispatches it beside
// the reflection driver and the commit that grew the projection is the trigger.
// How material folds stays the projection's own rule — the plugin judges nothing
// about it.
type AgeFoldPlugin struct {
	sessions SessionFolds
	// executor runs the judgments the plugin files, so the material folds in the
	// commit that judged it instead of waiting for the next commit to observe
	// the request.
	executor compressExecutor
}

// The plugin serves the fact→observation port the reflection driver serves, and
// observes every commit the run makes.
var (
	_ plugin.Instance           = (*AgeFoldPlugin)(nil)
	_ plugin.PostCommitObserver = (*AgeFoldPlugin)(nil)
)

// NewAgeFoldPlugin assembles the fold plugin over the session face of one run. A
// nil face answers no session, so an assembly mounted beside none folds nothing
// instead of failing on the first commit.
func NewAgeFoldPlugin(sessions SessionFolds) *AgeFoldPlugin {
	return &AgeFoldPlugin{sessions: sessions}
}

// setExecutor attaches the consumer that executes the judgments this plugin
// files. A plugin beside no executor still judges and files, so a host that
// mounts no consumer reads every judgment on the chain and gets no product.
func (p *AgeFoldPlugin) setExecutor(executor compressExecutor) {
	if p == nil {
		return
	}
	p.executor = executor
}

// Name reports the stable name of this plugin instance.
func (p *AgeFoldPlugin) Name() string { return AgeFoldPluginName }

// Port reports the consumption the plugin serves: one committed fact in, one
// observation out. The observation is the fold the fact may trigger.
func (p *AgeFoldPlugin) Port() plugin.Port {
	return plugin.PortFactObservation
}

// Material declares what this plugin reads, when it reads it and what a failed
// reading leaves behind: one committed fact read after its commit, where a failed
// fold is a named gap and the fact keeps standing.
func (p *AgeFoldPlugin) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

// ObserveCommit judges the projection of the chain the committed fact belongs to
// once that projection's rendered volume passes the window threshold, asks for a
// checkpoint of that chain and files the judgment of every product the fold would
// mint. The material itself is left as it stands: the consumer that reads the
// judgment does the folding.
//
// The duty is read-only over the fact and over the projection: a fact whose chain
// registered no projection, a chain whose window names no positive token window and
// a projection still inside its threshold each leave the commit as it stands. A
// failed judgment is reported without rolling the commit back.
// - The presented projection is read first as the cheap gate: inside the threshold, the accounting-free view is inside it too, so the common commit pays one read and no rebuilt view.
// - The fold judges that accounting-free view, because delivery accounting is presented to the model but never counts as the history that trips a fold (foldProjectionOf).
// - The checkpoint is asked for only once both judgments stand: the cheap gate names material over the threshold of the presented view, and the fold's own report names the material it will actually drop. A request filed at the cheap gate alone would take a cut of a chain whose fold minted no product.
// - The window the judgment was made under travels beside the request, so the execution folds the material under the declaration that judged it even when a binding change lands between the judgment and the execution (see CompressionConsumer.pending).
func (p *AgeFoldPlugin) ObserveCommit(ctx context.Context, id event.EventID) error {
	if p == nil || p.sessions == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	addr, held := p.sessions.SessionOf(ctx, id)
	if !held {
		return nil
	}
	projection, window, carried := p.sessions.ProjectionOf(ctx, addr)
	if !carried || projection == nil {
		return nil
	}
	threshold := window.VolumeThresholdBytes()
	if threshold <= 0 {
		return nil
	}
	plan := replay.AgeFoldPlan{
		KeepRecent:      window.KeepRecentTasks,
		VolumeThreshold: threshold,
	}
	gated, err := projection.PlanByAge(ctx, plan)
	if err != nil {
		return err
	}
	if !gated.Triggered {
		return nil
	}
	folded := foldProjectionOf(ctx, projection)
	if folded == nil {
		return nil
	}
	report, err := folded.PlanByAge(ctx, plan)
	if err != nil {
		return err
	}
	if !report.Triggered {
		return nil
	}
	p.sessions.RequestCheckpoint(ctx, addr)
	for _, product := range report.Products {
		if err := p.sessions.FileCompressRequest(ctx, addr, product.Request, window); err != nil {
			return err
		}
	}
	if p.executor == nil {
		return nil
	}
	return p.executor.Execute(ctx, addr)
}

// ageFoldSessions is the address face of one run the fold plugin observes
// through: the live ledger of committed facts beside the replay registrations of
// the chains this run opened. The same face serves the compression consumer
// through two narrower ports of itself — the replay source it reads a commit
// through and the product ledger it files one execution through.
type ageFoldSessions struct{ run *Run }

// The face satisfies the address port the fold plugin reads.
var _ SessionFolds = ageFoldSessions{}

// SessionOf reports the agent session chain one committed fact belongs to; a fact
// this run holds no record of belongs to no chain.
func (s ageFoldSessions) SessionOf(ctx context.Context, id event.EventID) (event.Address, bool) {
	s.run.mu.Lock()
	evt, held := s.run.facts[id]
	s.run.mu.Unlock()
	if !held {
		return event.Address{}, false
	}
	addr := replayAddressOf(evt)
	return addr, addr.SessionID != ""
}

// ProjectionOf reports the projection one chain registered for replay beside the
// window it was registered under. The read names the full address, so it answers
// the chain of the agent that owns it and never the chain of another agent that
// shares the session id.
func (s ageFoldSessions) ProjectionOf(_ context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool) {
	s.run.mu.Lock()
	_, held, carried := s.run.replaySlotLocked(addr)
	s.run.mu.Unlock()
	if !carried {
		return nil, FoldWindow{}, false
	}
	return held.projection, held.window, true
}

// RequestCheckpoint asks the filer of this run for a checkpoint of one chain. The
// request is a signal: the plugin stands inside the commit's unit of work, so the
// cut is taken by the filer on its own goroutine where that unit is not held.
func (s ageFoldSessions) RequestCheckpoint(_ context.Context, addr event.Address) {
	s.run.requestSessionCheckpoint(addr)
}

// FileCompressRequest files one compression judgment on the chain of the address
// whose material was judged, beside the window the judgment was made under.
func (s ageFoldSessions) FileCompressRequest(ctx context.Context, addr event.Address, request event.CompressRequest, window FoldWindow) error {
	return s.run.fileCompressRequest(ctx, addr, request, window)
}

// fileCompressRequest lands one compression judgment in the live ledger of this
// run under the identity the judgment is quoted by, and notes it to the consumer
// that executes judgments beside the window the judgment was made under. A
// judgment already on record is left as it stands: the identity is content-
// addressed, so a re-filed judgment is the same judgment and never a second fact.
// The fact carries no message, because a judgment about material is not material
// of its own and must never enter the projection it judged.
// A judgment the commit refused lands in no ledger and reaches no consumer: the
// refusal — a commit that failed, or an identity already naming another fact —
// is answered to the caller instead of being handed to memory as a filed
// judgment, so no product can answer a request the chain never holds. The fact
// carries the full address of its chain, so the judgment persists beside the
// product that answers it: an ownerless judgment never reaches the durable
// chain, and the resident window would release it with nothing to read back.
//
//   - The judgment fact and the account noted for it are one unit of work: the whole write holds the run's quiet-point fence, so a cut taken after the landing states the judgment instead of restoring a consumer beside a judgment the chain already carries.
func (r *Run) fileCompressRequest(ctx context.Context, addr event.Address, request event.CompressRequest, window FoldWindow) error {
	if addr.SessionID == "" {
		return errors.New("tagent: the compression judgment names no session chain")
	}
	if request.FactKey() == "" {
		return errors.New("tagent: the compression judgment carries no identity")
	}
	r.flight.enter()
	defer r.flight.leave()
	r.mu.Lock()
	held, filed := r.facts[request.ID]
	consumer := r.compress
	r.mu.Unlock()
	if filed && held.Type != request.FactType() {
		return fmt.Errorf("%w: %s", memory.ErrFactKeyConflict, request.ID)
	}
	if !filed {
		stamp := request.At
		if stamp.IsZero() {
			stamp = time.Now()
		}
		if _, err := r.commitFactChecked(ctx, event.Event{
			Key:       request.ID,
			Type:      request.FactType(),
			Timestamp: stamp,
			Meta:      map[string]string{event.MetaKeyEventSummary: request.Reason},
			Owner:     event.Address{AgentID: addr.AgentID, SessionID: addr.SessionID},
		}); err != nil {
			return fmt.Errorf("tagent: the compression judgment of session %s was not committed: %w", addr.SessionID, err)
		}
	}
	consumer.Record(addr, request, window)
	return nil
}
