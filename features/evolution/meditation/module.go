package meditation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
)

// DefaultInterval is the tick cadence used when no interval is declared.
const DefaultInterval = 30 * time.Minute

// DefaultSession is the reflection session name used when none is declared.
const DefaultSession = "reflection"

// ErrInvalidParams reports module parameters outside the declared schema.
var ErrInvalidParams = errors.New("meditation: invalid module parameters")

// DiagnosticsSnapshot is the read-only diagnostics reading reported by the meditation module.
type DiagnosticsSnapshot struct {
	Agent           string
	Session         string
	Wired           bool
	Running         bool
	Watermark       time.Time
	Charges         int
	LastRule        string
	LastActiveAt    time.Time
	Ticks           int64
	Fired           int64
	LastDisposition string
	LastReason      string
	Poisoned        bool
	PoisonError     string
}

// Module is the standard parameterized meditation module.
type Module struct{}

// NewModule answers one meditation module.
func NewModule() *Module { return &Module{} }

// Name reports the registered module name.
func (m *Module) Name() string { return ModuleName }

type moduleConfig struct {
	Interval           time.Duration
	MinGap             time.Duration
	Prompt             string
	PromptFile         string
	DeliverTo          []string
	ObservedNamespaces []string
	ReadNamespaces     []string
	Session            string
	PageLimit          int
	FactLimit          int
}

func defaultPrompt() string {
	return "[reflection] reflect on the observed material since the last watermark."
}

type meditationRuntime struct {
	agent    string
	session  string
	addr     event.Address
	consumer *Consumer
	wired    bool

	mu              sync.Mutex
	running         bool
	ticks           int64
	fired           int64
	lastDisposition string
	lastReason      string
}

func (r *meditationRuntime) setRunning(active bool) {
	r.mu.Lock()
	r.running = active
	r.mu.Unlock()
}

func (r *meditationRuntime) recordTick(outcome TickOutcome) {
	r.mu.Lock()
	r.ticks++
	if outcome.Decision.Disposition == TickFired {
		r.fired++
	}
	r.lastDisposition = string(outcome.Decision.Disposition)
	r.lastReason = outcome.Decision.Reason
	r.mu.Unlock()
}

func (r *meditationRuntime) diagnostics(ctx context.Context) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snap := DiagnosticsSnapshot{
		Agent:   r.agent,
		Session: r.session,
		Wired:   r.wired,
	}
	state, err := r.consumer.State(r.addr)
	if err != nil {
		snap.Poisoned = true
		snap.PoisonError = err.Error()
	} else {
		snap.Watermark = state.Watermark
		snap.Charges = state.Energy.Charges
		snap.LastRule = state.Energy.LastRule
		snap.LastActiveAt = state.Energy.LastActiveAt
	}
	r.mu.Lock()
	snap.Running = r.running
	snap.Ticks = r.ticks
	snap.Fired = r.fired
	snap.LastDisposition = r.lastDisposition
	snap.LastReason = r.lastReason
	r.mu.Unlock()
	return snap, nil
}

type replayableGate struct {
	consumer   *Consumer
	scope      event.Address
	commitFact func(ctx context.Context, scope event.Address, evt event.Event) (event.EventID, error)
}

func (g *replayableGate) Current(ctx context.Context) (Watermark, error) {
	if err := ctx.Err(); err != nil {
		return Watermark{}, err
	}
	return g.consumer.Watermark(g.scope)
}

func (g *replayableGate) Advance(ctx context.Context, moment time.Time) error {
	return g.AdvanceWithMeta(ctx, moment, nil)
}

func (g *replayableGate) AdvanceWithMeta(ctx context.Context, moment time.Time, extraMeta map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	state, err := g.consumer.State(g.scope)
	if err != nil {
		return err
	}
	if g.commitFact != nil {
		meta := make(map[string]string, len(extraMeta)+2)
		for k, v := range extraMeta {
			if strings.TrimSpace(v) != "" {
				meta[k] = v
			}
		}
		if meta[MetaKeyActivationRule] == "" && state.Energy.LastRule != "" {
			meta[MetaKeyActivationRule] = state.Energy.LastRule
		}
		if meta[MetaKeyActivationSource] == "" && state.Energy.LastSource != "" {
			meta[MetaKeyActivationSource] = state.Energy.LastSource
		}
		meta[event.MetaKeyTriggerSource] = LineageReflection
		meta[MetaKeyWatermark] = moment.UTC().Format(time.RFC3339Nano)
		evt := event.Event{
			Type:      EventTypeDischarge,
			Timestamp: moment.UTC(),
			Owner:     g.scope,
			Source:    g.scope,
			Target:    g.scope,
			Meta:      meta,
		}
		if _, err := g.commitFact(ctx, g.scope, evt); err != nil {
			return err
		}
	}
	return g.consumer.AdvanceWatermark(ctx, g.scope, moment)
}

func (g *replayableGate) LoadEnergy() (EnergyState, error) {
	state, err := g.consumer.State(g.scope)
	if err != nil {
		return EnergyState{}, err
	}
	return state.Energy.clone(), nil
}

func (g *replayableGate) SaveEnergy(energy EnergyState) error {
	return g.consumer.Gate(g.scope).(energyStore).SaveEnergy(energy)
}

type envObservedFacts struct {
	queryFacts func(ctx context.Context, query plugin.FactQuery) ([]plugin.FactReference, error)
	readFact   func(ctx context.Context, id event.EventID) (event.Event, error)
}

func (f *envObservedFacts) QueryEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error) {
	query := plugin.FactQuery{
		PartitionIDs: append([]int(nil), opts.PartitionIDs...),
		Descending:   opts.OrderBy == memory.QueryOrderByDesc,
		Limit:        opts.Limit,
	}
	if opts.StartTime > 0 {
		query.StartTime = time.UnixMilli(opts.StartTime).UTC()
	}
	refs, err := f.queryFacts(ctx, query)
	if err != nil {
		return nil, err
	}
	out := make([]memory.EventReference, 0, len(refs))
	for _, ref := range refs {
		out = append(out, memory.EventReference{
			Key:         ref.ID,
			PartitionID: ref.PartitionID,
			Type:        ref.Type,
			Timestamp:   ref.Timestamp.UnixMilli(),
		})
	}
	return out, nil
}

func (f *envObservedFacts) CommittedFact(ctx context.Context, id event.EventID) (event.Event, error) {
	return f.readFact(ctx, id)
}

type envReflectionInput struct {
	target event.Address
	inject func(ctx context.Context, target event.Address, evt event.Event) (plugin.InjectReceipt, error)
}

func (i *envReflectionInput) InjectReflection(ctx context.Context, evt event.Event) (ReflectionReceipt, error) {
	receipt, err := i.inject(ctx, i.target, evt)
	if err != nil {
		return ReflectionReceipt{}, err
	}
	return ReflectionReceipt{
		Key:     receipt.Key,
		Outcome: mapInjectOutcome(receipt.Outcome),
		At:      receipt.At,
		Reason:  receipt.Reason,
	}, nil
}

func mapInjectOutcome(raw string) ReflectionOutcome {
	switch strings.TrimSpace(raw) {
	case string(ReflectionConsumed):
		return ReflectionConsumed
	case string(ReflectionDeferred):
		return ReflectionDeferred
	case string(ReflectionInFlight), "in_flight":
		return ReflectionInFlight
	default:
		return ReflectionOutcome(strings.TrimSpace(raw))
	}
}

// Build decodes the module parameters and answers the meditation bundle.
func (m *Module) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	cfg, err := decodeModuleConfig(env, params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	agent := strings.TrimSpace(string(env.AgentID))
	if agent == "" {
		return plugin.Bundle{}, fmt.Errorf("%w: %w", ErrInvalidParams, ErrReflectionAgentUnnamed)
	}
	if _, err := ResolveObservationScope(agent, cfg.ObservedNamespaces, cfg.ReadNamespaces); err != nil {
		return plugin.Bundle{}, fmt.Errorf("%w: %v", ErrInvalidParams, err)
	}
	consumer := NewConsumer()
	reflectionAddr := event.Address{AgentID: event.AgentID(agent), SessionID: event.SessionID(cfg.Session)}
	observer := func(ctx context.Context, observation plugin.FactObservation) error {
		scope := observation.Scope
		if observation.AgentID != "" || observation.SessionID != "" {
			scope = event.Address{AgentID: observation.AgentID, SessionID: observation.SessionID}
		}
		record := observation.Record
		if record.Timestamp.IsZero() {
			record.Timestamp = time.Now()
		}
		return consumer.Apply(ctx, scope, record)
	}
	rt := &meditationRuntime{
		agent:    agent,
		session:  cfg.Session,
		addr:     reflectionAddr,
		consumer: consumer,
	}
	closeFn := func(context.Context) error { return nil }
	if env.QueryFacts != nil && env.ReadFact != nil && env.InjectInput != nil {
		gate := &replayableGate{
			consumer:   consumer,
			scope:      reflectionAddr,
			commitFact: env.CommitFact,
		}
		facts := &envObservedFacts{
			queryFacts: env.QueryFacts,
			readFact:   env.ReadFact,
		}
		input := &envReflectionInput{
			target: reflectionAddr,
			inject: env.InjectInput,
		}
		reflection, err := NewReflection(ReflectionConfig{
			Loop: ReflectionLoop{Agent: agent, Session: cfg.Session},
			Face: ReflectionFace{
				ObservedNamespaces: cfg.ObservedNamespaces,
				ReadNamespaces:     cfg.ReadNamespaces,
				PageLimit:          cfg.PageLimit,
				FactLimit:          cfg.FactLimit,
			},
			Cadence:  ReflectionCadence{Interval: cfg.Interval, MinGap: cfg.MinGap},
			Prompt:   cfg.Prompt,
			Delivery: ReflectionDelivery{Targets: cfg.DeliverTo},
		}, gate, facts, input)
		if err != nil {
			return plugin.Bundle{}, fmt.Errorf("%w: %v", ErrInvalidParams, err)
		}
		rt.wired = true
		baseCtx := env.Lifecycle
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		loopCtx, cancel := context.WithCancel(baseCtx)
		done := make(chan struct{})
		interval := cfg.Interval
		if interval <= 0 {
			interval = DefaultInterval
		}
		go func() {
			defer close(done)
			if env.Ready != nil {
				select {
				case <-env.Ready:
				case <-loopCtx.Done():
					return
				}
			}
			rt.setRunning(true)
			defer rt.setRunning(false)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-loopCtx.Done():
					return
				case now := <-ticker.C:
					outcome := reflection.Tick(loopCtx, now.UTC())
					rt.recordTick(outcome)
				}
			}
		}()
		var (
			closeOnce sync.Once
			closeErr  error
		)
		closeFn = func(closeCtx context.Context) error {
			closeOnce.Do(func() {
				cancel()
				if closeCtx == nil {
					<-done
					return
				}
				select {
				case <-done:
				case <-closeCtx.Done():
					closeErr = closeCtx.Err()
				}
			})
			return closeErr
		}
	}
	return plugin.Bundle{
		Name:          ModuleName,
		FactObservers: []plugin.FactObserver{plugin.FactObserver(observer)},
		Consumers:     []plugin.StatefulConsumer{consumer},
		Diagnostics:   rt.diagnostics,
		Close:         closeFn,
	}, nil
}

var _ plugin.Module = (*Module)(nil)

func decodeModuleConfig(env plugin.ModuleEnv, params map[string]any) (moduleConfig, error) {
	cfg := moduleConfig{
		Interval: DefaultInterval,
		Prompt:   defaultPrompt(),
		Session:  DefaultSession,
	}
	if params == nil {
		return cfg, nil
	}
	promptSeen := false
	_ = promptSeen
	for key, value := range params {
		switch key {
		case "interval":
			d, err := decodeMeditationDuration(value, "interval")
			if err != nil {
				return moduleConfig{}, err
			}
			if d > 0 {
				cfg.Interval = d
			}
		case "min_gap":
			d, err := decodeMeditationDuration(value, "min_gap")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.MinGap = d
		case "prompt_file":
			text, ok := value.(string)
			if !ok {
				return moduleConfig{}, fmt.Errorf("%w: prompt_file must be a string", ErrInvalidParams)
			}
			trimmed := strings.TrimSpace(text)
			if trimmed == "" {
				return moduleConfig{}, fmt.Errorf("%w: prompt_file cannot be empty", ErrInvalidParams)
			}
			body, err := readPromptFile(env, trimmed)
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.PromptFile = trimmed
			cfg.Prompt = body
			promptSeen = true
		case "deliver_to":
			list, err := decodeStringList(value, "deliver_to")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.DeliverTo = list
		case "observed_namespaces":
			list, err := decodeStringList(value, "observed_namespaces")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.ObservedNamespaces = list
		case "read_namespaces":
			list, err := decodeStringList(value, "read_namespaces")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.ReadNamespaces = list
		case "session":
			text, ok := value.(string)
			if !ok {
				return moduleConfig{}, fmt.Errorf("%w: session must be a string", ErrInvalidParams)
			}
			trimmed := strings.TrimSpace(text)
			if trimmed == "" {
				return moduleConfig{}, fmt.Errorf("%w: session cannot be empty", ErrInvalidParams)
			}
			cfg.Session = trimmed
		case "page_limit":
			n, err := decodeMeditationInt(value, "page_limit")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.PageLimit = n
		case "fact_limit":
			n, err := decodeMeditationInt(value, "fact_limit")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.FactLimit = n
		default:
			return moduleConfig{}, fmt.Errorf("%w: unknown key %q", ErrInvalidParams, key)
		}
	}
	_ = promptSeen
	return cfg, nil
}

func readPromptFile(env plugin.ModuleEnv, name string) (string, error) {
	path := name
	if !filepath.IsAbs(path) {
		base := strings.TrimSpace(env.PromptDir)
		if base == "" {
			base = strings.TrimSpace(env.WorkDir)
		}
		if base != "" {
			path = filepath.Join(base, path)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%w: prompt_file %q cannot be read: %v", ErrInvalidParams, name, err)
	}
	body := string(raw)
	if strings.TrimSpace(body) == "" {
		return "", fmt.Errorf("%w: prompt_file %q is empty", ErrInvalidParams, name)
	}
	return body, nil
}

func decodeMeditationDuration(raw any, field string) (time.Duration, error) {
	switch value := raw.(type) {
	case time.Duration:
		if value < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return value, nil
	case string:
		d, err := time.ParseDuration(value)
		if err != nil {
			return 0, fmt.Errorf("%w: %s: %v", ErrInvalidParams, field, err)
		}
		if d < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return d, nil
	case int:
		if value < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return time.Duration(value), nil
	case int64:
		if value < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return time.Duration(value), nil
	case float64:
		if value < 0 || math.Trunc(value) != value {
			return 0, fmt.Errorf("%w: %s must be a non-negative whole number of nanoseconds", ErrInvalidParams, field)
		}
		return time.Duration(value), nil
	default:
		return 0, fmt.Errorf("%w: %s has unsupported type %T", ErrInvalidParams, field, raw)
	}
}

func decodeMeditationInt(raw any, field string) (int, error) {
	switch value := raw.(type) {
	case int:
		if value < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return value, nil
	case int64:
		if value < 0 || value > math.MaxInt {
			return 0, fmt.Errorf("%w: %s is out of range", ErrInvalidParams, field)
		}
		return int(value), nil
	case float64:
		if value < 0 || math.Trunc(value) != value || value > math.MaxInt {
			return 0, fmt.Errorf("%w: %s must be a non-negative whole number", ErrInvalidParams, field)
		}
		return int(value), nil
	default:
		return 0, fmt.Errorf("%w: %s has unsupported type %T", ErrInvalidParams, field, raw)
	}
}

func decodeStringList(raw any, field string) ([]string, error) {
	var entries []string
	switch list := raw.(type) {
	case []string:
		entries = list
	case []any:
		entries = make([]string, 0, len(list))
		for i, item := range list {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%w: %s[%d] must be a string", ErrInvalidParams, field, i)
			}
			entries = append(entries, text)
		}
	default:
		return nil, fmt.Errorf("%w: %s must be a list of strings", ErrInvalidParams, field)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return nil, fmt.Errorf("%w: %s carries an empty entry", ErrInvalidParams, field)
		}
		if seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out, nil
}
