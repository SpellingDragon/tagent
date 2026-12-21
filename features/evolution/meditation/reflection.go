package meditation

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// ErrReflectionAgentUnnamed reports a reflection assembled without the observing
// agent's own identity: an observation face cannot be resolved and no loop
// session can be addressed without it.
var ErrReflectionAgentUnnamed = errors.New("evolution: reflection requires the observing agent's namespace")

// ErrObservationScopeOutOfBounds reports an observation face that names a
// namespace outside the authorized read scope. The face is refused by name at
// assembly instead of being trimmed: reading less than declared would silently
// change what the reflection observes.
var ErrObservationScopeOutOfBounds = errors.New("evolution: the observed namespaces reach outside the authorized read scope")

// ErrReflectionInputUnkeyed reports a reflection input that committed no
// identity: without one, a consumption report cannot name the turn it settles.
var ErrReflectionInputUnkeyed = errors.New("evolution: the reflection input committed no identity")

// ErrReflectionNotPending reports an outcome for a reflection input that is not
// awaiting one: a repeated or stale report never moves the watermark.
var ErrReflectionNotPending = errors.New("evolution: no reflection input awaits an outcome")

// ErrReflectionKeyMismatch reports an outcome naming a reflection input other
// than the one awaiting consumption. The report is refused, so a report about an
// older turn can never settle a newer one.
var ErrReflectionKeyMismatch = errors.New("evolution: the outcome names a reflection input other than the one awaiting consumption")

// TickDisposition is what one reflection tick decided.
type TickDisposition string

const (
	// TickFired reports that this tick injected a reflection input.
	TickFired TickDisposition = "fired"
	// TickPending reports that an injected reflection input still awaits its
	// outcome, so this tick injected nothing.
	TickPending TickDisposition = "pending"
	// TickClosed reports that the gate stayed closed because a fact it needs
	// could not be established.
	TickClosed TickDisposition = "closed"
	// TickNoNovelty reports a readable face holding nothing newer than the
	// watermark that the freshness policy reads as new material.
	TickNoNovelty TickDisposition = "no-novelty"
	// TickRhythm reports that the rhythm floor has not elapsed since the last
	// consumed reflection.
	TickRhythm TickDisposition = "rhythm"
)

// ReflectionOutcome is what became of one injected reflection input.
type ReflectionOutcome string

const (
	// ReflectionConsumed reports a reflection turn that ran: the pre-discharge
	// watermark was already persisted when the tick fired, so settling clears the
	// pending entry.
	ReflectionConsumed ReflectionOutcome = "consumed"
	// ReflectionDeferred reports a reflection turn that yielded to real input at
	// either yield point: the watermark stays where it stands and the very same
	// facts are re-evaluated on the next tick.
	ReflectionDeferred ReflectionOutcome = "deferred"
	// ReflectionInFlight reports an injected input whose turn has not reached an
	// outcome yet; the input stays pending and no second one is injected.
	ReflectionInFlight ReflectionOutcome = "in-flight"
)

// ReflectionReceipt is the loop side's report of one injected reflection input:
// the identity the fact committed under, what became of its turn and the moment
// that outcome was reached.
type ReflectionReceipt struct {
	// Key is the committed identity of the injected fact.
	Key event.EventID
	// Outcome is what became of the injected turn.
	Outcome ReflectionOutcome
	// At is the moment the outcome was reached; it dates the deferral tally and
	// never moves the watermark.
	At time.Time
	// Reason is the named ground of a deferral, when the loop side reports one.
	Reason string
}

// ReflectionInput is the loop-session face one fired reflection injects its
// explicit input event through: the assembly commits the event as a fact of the
// agent's own partition, drives the observing agent's own loop session with it
// and reports what became of that turn.
//
// The receipt reports the outcome of the turn the injected input drove so the
// pending marker clears once the turn finishes or defers.
type ReflectionInput interface {
	// InjectReflection commits one reflection input into the agent's own loop
	// session and reports the outcome of its turn.
	InjectReflection(ctx context.Context, evt event.Event) (ReflectionReceipt, error)
}

// ReflectionInjection is one injected reflection input as the firing tick reports
// it: the identity it committed under, the moment it was injected at, the event
// itself and the digest it carried.
type ReflectionInjection struct {
	// Key is the committed identity of the injected fact.
	Key event.EventID
	// At is the injection moment persisted as the pre-discharge watermark when the
	// tick fired.
	At time.Time
	// Event is the explicit input event as it was handed to the loop session.
	Event event.Event
	// Digest is the self-state summary the input carried.
	Digest DigestSummary
}

// TickDecision is what one reflection tick decided and the named ground behind
// that decision.
type TickDecision struct {
	// Disposition is what this tick decided.
	Disposition TickDisposition
	// Reason is the named ground of the disposition; a closed gate names the fact
	// it could not establish.
	Reason string
	// Cause is the named failure behind a closed gate, when one was returned by a
	// read or by the watermark source.
	Cause error
}

// TickOutcome is the decision one reflection tick reached, the evidence of the
// pass it read and the injection it made.
type TickOutcome struct {
	// Decision is what this tick decided.
	Decision TickDecision
	// Scan is the evidence of the pass this tick read, when a pass ran.
	Scan *ObservationScan
	// Digest is the self-state summary rendered from that same pass.
	Digest DigestSummary
	// Injection is the reflection input this tick injected, when it fired.
	Injection *ReflectionInjection
}

// pendingReflection tracks one injected reflection input awaiting settlement.
type pendingReflection struct {
	key          event.EventID
	at           time.Time
	watermark    time.Time
	prevActiveAt time.Time
	activation   activation
	meta         map[string]string
}

// Reflection is the reflection loop of one agent: it reads the authorized
// observation face, decides whether a reflection is due, wakes the agent's own
// reflection session through ScopedWaker, delivers non-empty committed output
// to authorized sessions, and lets committed reflection output advance the
// in-memory consumer watermark.
type Reflection struct {
	cfg      ReflectionConfig
	scope    ReflectionScope
	addr     event.Address
	gate     WatermarkGate
	facts    ObservedFacts
	input    ReflectionInput
	waker    plugin.ScopedWaker
	consumer *Consumer

	mu               sync.Mutex
	pending          *pendingReflection
	deliveredOutputs map[event.EventID]struct{}
	deliveredOrder   []event.EventID

	machine *stateMachine
}

// NewReflection assembles the reflection loop of one agent over its watermark gate,
// its observed fact-chain face and the reflection-session injection face. A declared
// observation face outside the authorized scope refuses the assembly by name.
func NewReflection(cfg ReflectionConfig, gate WatermarkGate, facts ObservedFacts, input ReflectionInput) (*Reflection, error) {
	scope, err := ResolveObservationScope(cfg.Loop.Agent, cfg.Face.ObservedNamespaces, cfg.Face.ReadNamespaces)
	if err != nil {
		return nil, err
	}
	return &Reflection{
		cfg:     cfg,
		scope:   scope,
		addr:    event.Address{AgentID: event.AgentID(cfg.Loop.Agent), SessionID: event.SessionID(cfg.Loop.Session)},
		gate:    gate,
		facts:   facts,
		input:   input,
		machine: newStateMachine(gate),
	}, nil
}

func newWakerReflection(cfg ReflectionConfig, consumer *Consumer, facts ObservedFacts, waker plugin.ScopedWaker) (*Reflection, error) {
	addr := event.Address{AgentID: event.AgentID(cfg.Loop.Agent), SessionID: event.SessionID(cfg.Loop.Session)}
	gate := consumer.Gate(addr)
	r, err := NewReflection(cfg, gate, facts, nil)
	if err != nil {
		return nil, err
	}
	r.waker = waker
	r.consumer = consumer
	r.deliveredOutputs = map[event.EventID]struct{}{}
	return r, nil
}

// Tick runs one reflection tick at now: it establishes the execution watermark,
// reads the authorized observation face, renders the digest from that pass,
// enforces pending and rhythm guards, and triggers a reflection wake when due.
func (r *Reflection) Tick(ctx context.Context, now time.Time) TickOutcome {
	if err := ctx.Err(); err != nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "the tick context ended", Cause: err}}
	}
	if r.waker != nil {
		if outcome, held := r.settlePendingWake(ctx, now); held {
			return outcome
		}
	} else if outcome, held := r.pendingOutcome(now); held {
		return outcome
	}
	watermark, err := r.watermark(ctx)
	if err != nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "the execution watermark cannot be established: " + err.Error(), Cause: err}}
	}
	r.machine.syncFromStore()
	scan, err := observe(ctx, r.scope, r.addr, r.facts, ObservationScanRequest{
		Since:     watermark.Moment,
		PageLimit: r.cfg.Face.PageLimit,
		FactLimit: r.cfg.Face.FactLimit,
	})
	if err != nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "the observed face cannot be read: " + err.Error(), Cause: err}}
	}
	for _, fact := range scan.Facts {
		r.machine.charge(fact)
	}
	digest, err := NewScanDigest(scan, r.cfg.Face.FactLimit).Render(ctx, watermark)
	if err != nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "the digest cannot be rendered: " + err.Error(), Cause: err}, Scan: scan}
	}
	if !scan.Verdict.Novelty {
		return TickOutcome{
			Decision: TickDecision{
				Disposition: TickNoNovelty,
				Reason:      "no fact newer than the watermark reads as new material under the freshness policy",
			},
			Scan:   scan,
			Digest: digest,
		}
	}
	if recent := scan.Verdict.Recent; recent != nil && r.cfg.Cadence.MinGap > 0 && now.Sub(recent.Content.Timestamp) < r.cfg.Cadence.MinGap {
		return TickOutcome{
			Decision: TickDecision{
				Disposition: TickRhythm,
				Reason:      fmt.Sprintf("the rhythm floor %s since the host-facing fact recorded at %s has not elapsed", r.cfg.Cadence.MinGap, recent.Content.Timestamp.UTC().Format(time.RFC3339Nano)),
			},
			Scan:   scan,
			Digest: digest,
		}
	}
	discharge, ok := r.machine.evaluate(now, r.cfg.Cadence.Interval)
	if !ok {
		discharge = activation{Rule: ruleNovelty, WindowStart: watermark.Moment, WindowEnd: now, Charges: 1}
		if recent := scan.Verdict.Recent; recent != nil {
			discharge.Source = string(recent.Identity.Key)
			discharge.Lineage = recent.Attribution.Lineage
		}
	}
	candidateWM := now
	if recent := scan.Verdict.Recent; recent != nil && !recent.Content.Timestamp.IsZero() {
		candidateWM = recent.Content.Timestamp
	}
	if !watermark.Moment.IsZero() && candidateWM.Before(watermark.Moment) {
		candidateWM = watermark.Moment
	}
	return r.fire(ctx, now, watermark, candidateWM, scan, digest, discharge)
}

func (r *Reflection) settlePendingWake(ctx context.Context, now time.Time) (TickOutcome, bool) {
	r.mu.Lock()
	pending := r.pending
	r.mu.Unlock()
	if pending == nil {
		return TickOutcome{}, false
	}
	st, err := r.consumer.State(r.addr)
	if err != nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "the execution watermark cannot be established: " + err.Error(), Cause: err}}, true
	}
	if wakeSettled(st, pending.watermark, pending.prevActiveAt) {
		deliverErr := r.deliverPendingOutputs(ctx, pending.prevActiveAt)
		r.mu.Lock()
		r.pending = nil
		r.mu.Unlock()
		if deliverErr != nil {
			return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "reflection output delivery failed: " + deliverErr.Error(), Cause: deliverErr}}, true
		}
		return TickOutcome{}, false
	}
	if r.cfg.Cadence.Interval > 0 && now.Sub(pending.at) > 3*r.cfg.Cadence.Interval {
		r.mu.Lock()
		r.pending = nil
		r.mu.Unlock()
		return TickOutcome{}, false
	}
	reason := fmt.Sprintf("the reflection wake %s issued at %s awaits a committed reflection output", pending.key, pending.at.UTC().Format(time.RFC3339Nano))
	return TickOutcome{Decision: TickDecision{Disposition: TickPending, Reason: reason}}, true
}

func wakeSettled(state State, candidateWM, prevActiveAt time.Time) bool {
	if !state.Watermark.IsZero() && !candidateWM.IsZero() && !state.Watermark.Before(candidateWM) {
		return true
	}
	if !state.Energy.LastActiveAt.IsZero() && state.Energy.LastActiveAt.After(prevActiveAt) {
		return true
	}
	return false
}

// pendingOutcome reports the outcome of a tick held off by an input still awaiting
// its own: while one is pending no second input is injected and the face is not
// read again.
func (r *Reflection) pendingOutcome(now time.Time) (TickOutcome, bool) {
	r.mu.Lock()
	pending := r.pending
	r.mu.Unlock()
	if pending == nil {
		return TickOutcome{}, false
	}
	reason := fmt.Sprintf("the reflection input %s injected at %s awaits its outcome", pending.key, pending.at.UTC().Format(time.RFC3339Nano))
	if r.cfg.Cadence.Interval > 0 && now.Sub(pending.at) > 3*r.cfg.Cadence.Interval {
		reason += fmt.Sprintf("; still in flight past three intervals (%s), and no second input is injected", 3*r.cfg.Cadence.Interval)
	}
	return TickOutcome{Decision: TickDecision{Disposition: TickPending, Reason: reason}}, true
}

// watermark reports the execution watermark the gate holds, refusing by name when
// no source is wired.
func (r *Reflection) watermark(ctx context.Context) (Watermark, error) {
	if r.gate == nil {
		return Watermark{}, ErrWatermarkSourceUnwired
	}
	return r.gate.Current(ctx)
}

// fire dispatches one reflection wake or input into the agent's reflection session.
func (r *Reflection) fire(ctx context.Context, now time.Time, watermark Watermark, candidateWM time.Time, scan *ObservationScan, digest DigestSummary, activation activation) TickOutcome {
	if r.waker != nil {
		return r.fireWake(ctx, now, watermark, candidateWM, scan, digest, activation)
	}
	if r.input == nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "the loop-session injection face is not wired"}, Scan: scan, Digest: digest}
	}
	if r.gate == nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: ErrWatermarkSourceUnwired.Error(), Cause: ErrWatermarkSourceUnwired}, Scan: scan, Digest: digest}
	}
	evt := r.reflectionEvent(now, watermark.Moment, candidateWM, digest, scan, activation)
	receipt, err := r.input.InjectReflection(ctx, evt)
	if err != nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "the reflection input was not injected: " + err.Error(), Cause: err}, Scan: scan, Digest: digest}
	}
	if receipt.Key == "" {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: ErrReflectionInputUnkeyed.Error(), Cause: ErrReflectionInputUnkeyed}, Scan: scan, Digest: digest}
	}
	evt.Key = receipt.Key
	injection := &ReflectionInjection{Key: receipt.Key, At: now, Event: evt, Digest: digest}
	r.mu.Lock()
	r.pending = &pendingReflection{key: receipt.Key, at: now, watermark: candidateWM, activation: activation, meta: evt.Meta}
	r.mu.Unlock()
	outcome := TickOutcome{Decision: TickDecision{Disposition: TickFired}, Injection: injection, Scan: scan, Digest: digest}
	outcome.Decision.Reason = fmt.Sprintf("the reflection input %s was injected into %s", receipt.Key, r.addr.SessionID)
	if err := r.NoteOutcome(ctx, receipt); err != nil {
		return TickOutcome{
			Decision: TickDecision{
				Disposition: TickClosed,
				Reason:      "the reflection input was injected but its outcome could not be settled: " + err.Error(),
				Cause:       err,
			},
			Scan:      scan,
			Digest:    digest,
			Injection: injection,
		}
	}
	return outcome
}

func (r *Reflection) fireWake(ctx context.Context, now time.Time, watermark Watermark, candidateWM time.Time, scan *ObservationScan, digest DigestSummary, activation activation) TickOutcome {
	prevState, err := r.consumer.State(r.addr)
	if err != nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "the execution watermark cannot be established: " + err.Error(), Cause: err}, Scan: scan, Digest: digest}
	}
	prevActiveAt := prevState.Energy.LastActiveAt
	evt := r.reflectionEvent(now, watermark.Moment, candidateWM, digest, scan, activation)
	req := plugin.WakeInput{
		Target:        r.addr,
		Prompt:        evt.Message.Content,
		TriggerSource: LineageReflection,
		Meta:          cloneMeta(evt.Meta),
	}
	if err := r.waker.Wake(ctx, req); err != nil {
		return TickOutcome{Decision: TickDecision{Disposition: TickClosed, Reason: "the reflection wake was refused: " + err.Error(), Cause: err}, Scan: scan, Digest: digest}
	}
	key := event.EventID(fmt.Sprintf("wake-%s-%d", r.addr.SessionID, now.UnixNano()))
	evt.Key = key
	injection := &ReflectionInjection{Key: key, At: now, Event: evt, Digest: digest}
	afterState, stateErr := r.consumer.State(r.addr)
	if stateErr == nil && wakeSettled(afterState, candidateWM, prevActiveAt) {
		if deliverErr := r.deliverPendingOutputs(ctx, prevActiveAt); deliverErr != nil {
			return TickOutcome{
				Decision: TickDecision{
					Disposition: TickClosed,
					Reason:      "reflection output delivery failed: " + deliverErr.Error(),
					Cause:       deliverErr,
				},
				Scan:      scan,
				Digest:    digest,
				Injection: injection,
			}
		}
		return TickOutcome{
			Decision: TickDecision{
				Disposition: TickFired,
				Reason:      fmt.Sprintf("the reflection wake %s settled on %s", key, r.addr.SessionID),
			},
			Scan:      scan,
			Digest:    digest,
			Injection: injection,
		}
	}
	r.mu.Lock()
	r.pending = &pendingReflection{
		key:          key,
		at:           now,
		watermark:    candidateWM,
		prevActiveAt: prevActiveAt,
		activation:   activation,
		meta:         evt.Meta,
	}
	r.mu.Unlock()
	return TickOutcome{
		Decision: TickDecision{
			Disposition: TickFired,
			Reason:      fmt.Sprintf("the reflection wake %s was dispatched to %s", key, r.addr.SessionID),
		},
		Scan:      scan,
		Digest:    digest,
		Injection: injection,
	}
}

// NoteOutcome settles what became of the pending reflection input.
func (r *Reflection) NoteOutcome(ctx context.Context, receipt ReflectionReceipt) error {
	r.mu.Lock()
	pending := r.pending
	if pending == nil {
		r.mu.Unlock()
		return ErrReflectionNotPending
	}
	if pending.key != receipt.Key {
		r.mu.Unlock()
		return fmt.Errorf("%w: pending %s, reported %s", ErrReflectionKeyMismatch, pending.key, receipt.Key)
	}
	r.mu.Unlock()

	switch receipt.Outcome {
	case ReflectionInFlight:
		return nil
	case ReflectionDeferred:
		r.mu.Lock()
		r.pending = nil
		r.mu.Unlock()
		return nil
	case ReflectionConsumed:
		if r.gate != nil {
			if err := r.gate.Advance(ctx, pending.at); err != nil {
				r.mu.Lock()
				r.pending = nil
				r.mu.Unlock()
				return err
			}
		}
		r.machine.reset(pending.activation)
		r.mu.Lock()
		r.pending = nil
		r.mu.Unlock()
		return nil
	default:
		return fmt.Errorf("evolution: unknown reflection outcome %q", receipt.Outcome)
	}
}

func (r *Reflection) isDelivered(id event.EventID) bool {
	r.mu.Lock()
	_, seen := r.deliveredOutputs[id]
	r.mu.Unlock()
	return seen
}

func (r *Reflection) markDelivered(id event.EventID) {
	if id == "" {
		return
	}
	r.mu.Lock()
	if r.deliveredOutputs == nil {
		r.deliveredOutputs = map[event.EventID]struct{}{}
	}
	if _, seen := r.deliveredOutputs[id]; !seen {
		r.deliveredOutputs[id] = struct{}{}
		r.deliveredOrder = append(r.deliveredOrder, id)
		if len(r.deliveredOrder) > energyWindowLimit {
			oldest := r.deliveredOrder[0]
			r.deliveredOrder = r.deliveredOrder[1:]
			delete(r.deliveredOutputs, oldest)
		}
	}
	r.mu.Unlock()
}

func (r *Reflection) deliverPendingOutputs(ctx context.Context, prevActiveAt time.Time) error {
	delivery := r.cfg.Delivery
	if len(delivery.Targets) == 0 || r.facts == nil || r.waker == nil {
		return nil
	}
	records, err := r.facts.Scan(ctx, r.addr, plugin.FactFilter{
		Types: []string{event.TypeAgentOutput},
		Since: prevActiveAt,
	})
	if err != nil {
		return err
	}
	sort.SliceStable(records, func(i, j int) bool {
		if !records[i].Timestamp.Equal(records[j].Timestamp) {
			return records[i].Timestamp.Before(records[j].Timestamp)
		}
		if records[i].Seq != records[j].Seq {
			return records[i].Seq < records[j].Seq
		}
		return records[i].ID < records[j].ID
	})
	var errs []error
	for _, rec := range records {
		if rec.Type != event.TypeAgentOutput {
			continue
		}
		if !prevActiveAt.IsZero() && !rec.Timestamp.After(prevActiveAt) {
			continue
		}
		if r.isDelivered(rec.ID) {
			continue
		}
		r.markDelivered(rec.ID)
		loaded := rec
		if len(loaded.Body) == 0 && loaded.BodyLen > 0 {
			fetched, found, getErr := r.facts.Get(ctx, r.addr, rec.ID)
			if getErr != nil {
				errs = append(errs, getErr)
				continue
			}
			if !found {
				continue
			}
			loaded = fetched
		}
		_, body := decodeCommittedEvent(loaded)
		summary := strings.TrimSpace(body)
		if summary == "" {
			continue
		}
		seenTargets := make(map[event.Address]bool)
		for _, target := range delivery.Targets {
			targetID := event.AgentID(target)
			sessions, listErr := r.facts.ListSessions(ctx, targetID)
			if listErr != nil {
				errs = append(errs, fmt.Errorf("deliver_to list sessions for %q: %w", target, listErr))
				continue
			}
			sort.SliceStable(sessions, func(i, j int) bool {
				return sessions[i].SessionID < sessions[j].SessionID
			})
			for _, addr := range sessions {
				if !addr.IsComplete() || addr.AgentID != targetID {
					continue
				}
				if addr == r.addr || string(addr.SessionID) == r.cfg.Loop.Session {
					continue
				}
				if seenTargets[addr] {
					continue
				}
				seenTargets[addr] = true
				wakeErr := r.waker.Wake(ctx, plugin.WakeInput{
					Target:        addr,
					Prompt:        summary,
					TriggerSource: LineageReflection,
					Meta: map[string]string{
						event.MetaKeyTriggerSource:            LineageReflection,
						event.MetaPrefix + "delivery_lineage": LineageReflection,
						event.MetaPrefix + "delivery_source":  string(rec.ID),
					},
				})
				if wakeErr != nil {
					errs = append(errs, fmt.Errorf("deliver_to wake %s/%s: %w", addr.AgentID, addr.SessionID, wakeErr))
				}
			}
		}
	}
	return errors.Join(errs...)
}

func cloneMeta(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// reflectionEvent builds the explicit input event one fired reflection dispatches.
func (r *Reflection) reflectionEvent(now, since, candidateWM time.Time, digest DigestSummary, scan *ObservationScan, activation activation) event.Event {
	meta := event.WithSilentDelivery(activationMeta(activation))
	meta[event.MetaKeyTriggerSource] = LineageReflection
	if !candidateWM.IsZero() {
		meta[MetaKeyWatermark] = candidateWM.UTC().Format(time.RFC3339Nano)
	}
	return event.Event{
		Type:      event.TypeExternalInput,
		Timestamp: now,
		Meta:      meta,
		Message:   model.Message{Role: model.RoleUser, Content: r.reflectionTextWithMaterial(now, since, digest.Body, scan)},
		Owner:     r.addr,
		Source:    r.addr,
		Target:    r.addr,
	}
}

// reflectionTextWithMaterial renders the input beside the committed bodies of
// the pass: the injection moment, watermark, digest, material, declared
// delivery targets and static prompt.
func (r *Reflection) reflectionTextWithMaterial(now, since time.Time, digest string, scan *ObservationScan) string {
	parts := []string{fmt.Sprintf("[reflection] a scheduled reflection input\n\nlast consumed reflection: %s\ninjected at: %s",
		describeMoment(since), now.UTC().Format(time.RFC3339Nano))}
	if digest != "" {
		parts = append(parts, digest)
	}
	if material := materialText(scan); material != "" {
		parts = append(parts, material)
	}
	if delivery := r.deliveryText(); delivery != "" {
		parts = append(parts, delivery)
	}
	if r.cfg.Prompt != "" {
		parts = append(parts, r.cfg.Prompt)
	}
	return strings.Join(parts, "\n\n")
}

// materialFactLimit bounds how many committed bodies the material section of a
// reflection input carries.
const materialFactLimit = 4

// materialText renders the real committed bodies of the pass, newest first: the
// same agent's own facts read as content beside the digest's summaries, so a
// self-observation reflects on the conversation itself instead of a shadow of it.
// The section is bounded and states how many bodies the bound left out.
func materialText(scan *ObservationScan) string {
	if scan == nil {
		return ""
	}
	ordered := make([]ScannedFact, 0, len(scan.negatives)+len(scan.Facts))
	ordered = append(ordered, scan.negatives...)
	ordered = append(ordered, scan.Facts...)
	seen := make(map[event.EventID]bool, len(ordered))
	lines := []string{"observed material (committed bodies, newest first):"}
	listed := 0
	omitted := 0
	for _, fact := range ordered {
		if seen[fact.Identity.Key] {
			continue
		}
		seen[fact.Identity.Key] = true
		if strings.TrimSpace(fact.body) == "" {
			continue
		}
		if listed >= materialFactLimit {
			omitted++
			continue
		}
		lineage := "external"
		if fact.Attribution.SelfManaged {
			lineage = "self-managed"
		}
		lines = append(lines, fmt.Sprintf("- [%s] %s (%s, %s):\n%s",
			fact.Identity.Key, fact.Content.Type, fact.Identity.Partition, lineage, fact.body))
		listed++
	}
	if listed == 0 {
		return ""
	}
	if omitted > 0 {
		lines = append(lines, fmt.Sprintf("omitted: %d committed body(ies) beyond the material bound", omitted))
	}
	return strings.Join(lines, "\n")
}

// deliveryText renders the authorized delivery targets and their live sessions,
// excluding the reflection session itself.
func (r *Reflection) deliveryText() string {
	delivery := r.cfg.Delivery
	if len(delivery.Targets) == 0 || delivery.Sessions == nil {
		return ""
	}
	lines := []string{"delivery targets (non-empty output is forwarded by the host to authorized live sessions listed below):"}
	for _, target := range delivery.Targets {
		bound := 0
		for _, addr := range delivery.Sessions.ActiveSessions(event.AgentID(target)) {
			if !addr.IsComplete() || addr.AgentID != event.AgentID(target) {
				continue
			}
			if addr == r.addr || string(addr.SessionID) == r.cfg.Loop.Session {
				continue
			}
			lines = append(lines, fmt.Sprintf("- agent %q, session %q", string(addr.AgentID), string(addr.SessionID)))
			bound++
		}
		if bound == 0 {
			lines = append(lines, fmt.Sprintf("- agent %q: no live session, so a body sent there would be refused", target))
		}
	}
	return strings.Join(lines, "\n")
}

// describeMoment renders one anchor for a human reader, naming a start with no
// prior execution as such rather than printing a zero timestamp.
func describeMoment(moment time.Time) string {
	if moment.IsZero() {
		return "none (first reflection)"
	}
	return moment.UTC().Format(time.RFC3339Nano)
}
