package rl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// ModuleName is the stable module name the RL observation module registers
// under in the plugin registry.
const ModuleName = "rl"

const (
	maxFixedViews               = 512
	maxTrackedDecisions         = 4096
	maxTrackedToolOrderSessions = 4096
)

// DiagnosticsSnapshot is the read-only diagnostics reading reported by the RL
// streaming module.
type DiagnosticsSnapshot struct {
	CaptureID    string
	OutputDir    string
	Decisions    int64
	Attempts     int64
	Observations int64
	Written      int64
	Losses       int64
	LastLoss     string
}

var (
	// ErrModuleParams reports module parameters outside the declared parameter
	// contract: an unknown key, a wrong value type or a negative bound.
	ErrModuleParams = errors.New("rl: invalid module parameters")
	// ErrModuleOpen reports a module sink that could not be opened at build time.
	ErrModuleOpen = errors.New("rl: the observation capture could not be opened")
)

// ModuleParams is the decoded parameter set of the RL streaming module.
type ModuleParams struct {
	OutputDir      string
	CaptureID      string
	MaxRecordBytes int64
	MaxBytes       int64
}

// Module is the standard RL observation module mounted under "rl": it emits
// versioned decision, attempt and chain observation lines to a single JSONL
// stream via the three plugin hooks.
var Module plugin.Module = plugin.ModuleFunc{
	ModuleName: ModuleName,
	BuildFunc:  buildModule,
}

type sharedEntry struct {
	observer *streamObserver
	params   ModuleParams
	refs     int
}

type sharedModule struct {
	mu    sync.Mutex
	byDir map[string]*sharedEntry
}

// NewModule returns an RL observation module instance that anchors relative
// explicit output_dir values to env.WorkDir, refuses conflicting parameters
// for the same explicit directory, and shares one underlying sink across
// bundles targeting that directory until the last bundle closes.
func NewModule() plugin.Module {
	return &sharedModule{byDir: map[string]*sharedEntry{}}
}

func (m *sharedModule) Name() string { return ModuleName }

func (m *sharedModule) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	decoded, err := DecodeModuleParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	rawDir := strings.TrimSpace(decoded.OutputDir)
	if rawDir == "" {
		return buildDecodedModule(env, decoded)
	}
	absDir := anchorOutputDir(env.WorkDir, rawDir)
	if absDir == "" {
		return buildDecodedModule(env, decoded)
	}
	decoded.OutputDir = absDir

	m.mu.Lock()
	if m.byDir == nil {
		m.byDir = map[string]*sharedEntry{}
	}
	if existing, ok := m.byDir[absDir]; ok {
		if existing.params != decoded {
			m.mu.Unlock()
			return plugin.Bundle{}, fmt.Errorf("%w: conflicting rl parameters for output_dir %q", ErrModuleParams, absDir)
		}
		existing.refs++
		entry := existing
		m.mu.Unlock()
		return m.sharedBundle(absDir, entry), nil
	}
	sinkPath := filepath.Join(absDir, SinkRecordsFile)
	sink, err := NewFileSink(sinkPath, decoded.MaxRecordBytes)
	if err != nil {
		m.mu.Unlock()
		return plugin.Bundle{}, err
	}
	if decoded.MaxBytes > 0 {
		sink.maxBytes = decoded.MaxBytes
	}
	observer := newStreamObserver(resolveCaptureID(env, decoded), absDir, sink)
	entry := &sharedEntry{
		observer: observer,
		params:   decoded,
		refs:     1,
	}
	m.byDir[absDir] = entry
	m.mu.Unlock()
	return m.sharedBundle(absDir, entry), nil
}

func (m *sharedModule) sharedBundle(dir string, entry *sharedEntry) plugin.Bundle {
	var (
		closeOnce sync.Once
		closeErr  error
	)
	return plugin.Bundle{
		Name:           ModuleName,
		RequestHooks:   []plugin.RequestHook{entry.observer.onRequest},
		FactObservers:  []plugin.FactObserver{entry.observer.observe},
		ModelObservers: []plugin.ModelObserver{entry.observer.onModel},
		Diagnostics:    entry.observer.diagnostics,
		Close: func(closeCtx context.Context) error {
			closeOnce.Do(func() {
				var shouldClose bool
				m.mu.Lock()
				if entry.refs > 0 {
					entry.refs--
				}
				if entry.refs == 0 {
					if m.byDir[dir] == entry {
						delete(m.byDir, dir)
					}
					shouldClose = true
				}
				m.mu.Unlock()
				if shouldClose {
					closeErr = entry.observer.close(closeCtx)
				}
			})
			return closeErr
		},
	}
}

// NewModuleWithSink returns an RL observation module that streams all emitted
// lines directly into the supplied open Sink implementation.
func NewModuleWithSink(sink Sink) plugin.Module {
	return plugin.ModuleFunc{
		ModuleName: ModuleName,
		BuildFunc: func(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
			if err := ctx.Err(); err != nil {
				return plugin.Bundle{}, err
			}
			decoded, err := DecodeModuleParams(params)
			if err != nil {
				return plugin.Bundle{}, err
			}
			if sink == nil {
				return plugin.Bundle{}, fmt.Errorf("%w: sink is nil", ErrModuleOpen)
			}
			captureID := resolveCaptureID(env, decoded)
			return buildBundle(captureID, decoded.OutputDir, sink), nil
		},
	}
}

// DecodeModuleParams validates and decodes one module parameter map, refusing
// unknown keys, wrong types and negative bounds with ErrModuleParams.
func DecodeModuleParams(params map[string]any) (ModuleParams, error) {
	var decoded ModuleParams
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := params[key]
		switch key {
		case "output_dir":
			text, ok := value.(string)
			if !ok {
				return ModuleParams{}, fmt.Errorf("%w: %s must be a string", ErrModuleParams, key)
			}
			decoded.OutputDir = text
		case "capture_id":
			text, ok := value.(string)
			if !ok {
				return ModuleParams{}, fmt.Errorf("%w: %s must be a string", ErrModuleParams, key)
			}
			decoded.CaptureID = text
		case "max_record_bytes":
			bound, err := moduleBound(key, value)
			if err != nil {
				return ModuleParams{}, err
			}
			decoded.MaxRecordBytes = bound
		case "max_bytes":
			bound, err := moduleBound(key, value)
			if err != nil {
				return ModuleParams{}, err
			}
			decoded.MaxBytes = bound
		default:
			return ModuleParams{}, fmt.Errorf("%w: unknown parameter %q", ErrModuleParams, key)
		}
	}
	return decoded, nil
}

func moduleBound(key string, value any) (int64, error) {
	var bound int64
	switch typed := value.(type) {
	case int:
		bound = int64(typed)
	case int8:
		bound = int64(typed)
	case int16:
		bound = int64(typed)
	case int32:
		bound = int64(typed)
	case int64:
		bound = typed
	case uint:
		bound = int64(typed)
	case uint8:
		bound = int64(typed)
	case uint16:
		bound = int64(typed)
	case uint32:
		bound = int64(typed)
	case uint64:
		if typed > math.MaxInt64 {
			return 0, fmt.Errorf("%w: %s is out of range", ErrModuleParams, key)
		}
		bound = int64(typed)
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed != math.Trunc(typed) {
			return 0, fmt.Errorf("%w: %s must be an integer", ErrModuleParams, key)
		}
		if typed > math.MaxInt64 {
			return 0, fmt.Errorf("%w: %s is out of range", ErrModuleParams, key)
		}
		bound = int64(typed)
	case json.Number:
		parsed, err := strconv.ParseInt(string(typed), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%w: %s must be an integer", ErrModuleParams, key)
		}
		bound = parsed
	default:
		return 0, fmt.Errorf("%w: %s must be an integer", ErrModuleParams, key)
	}
	if bound < 0 {
		return 0, fmt.Errorf("%w: %s must not be negative", ErrModuleParams, key)
	}
	return bound, nil
}

func buildModule(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	decoded, err := DecodeModuleParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	return buildDecodedModule(env, decoded)
}

func buildDecodedModule(env plugin.ModuleEnv, decoded ModuleParams) (plugin.Bundle, error) {
	dir := resolveOutputDir(env, decoded)
	if dir == "" {
		return plugin.Bundle{}, fmt.Errorf("%w: output_dir is required when no work directory is stated", ErrModuleParams)
	}
	sinkPath := filepath.Join(dir, SinkRecordsFile)
	sink, err := NewFileSink(sinkPath, decoded.MaxRecordBytes)
	if err != nil {
		return plugin.Bundle{}, err
	}
	if decoded.MaxBytes > 0 {
		sink.maxBytes = decoded.MaxBytes
	}
	captureID := resolveCaptureID(env, decoded)
	return buildBundle(captureID, dir, sink), nil
}

func buildBundle(captureID, outputDir string, sink Sink) plugin.Bundle {
	observer := newStreamObserver(captureID, outputDir, sink)
	return plugin.Bundle{
		Name:           ModuleName,
		RequestHooks:   []plugin.RequestHook{observer.onRequest},
		FactObservers:  []plugin.FactObserver{observer.observe},
		ModelObservers: []plugin.ModelObserver{observer.onModel},
		Diagnostics:    observer.diagnostics,
		Close:          observer.close,
	}
}

func anchorOutputDir(workDir, rawDir string) string {
	trimmed := strings.TrimSpace(rawDir)
	if trimmed == "" {
		return ""
	}
	native := filepath.FromSlash(trimmed)
	if filepath.IsAbs(native) {
		return filepath.Clean(native)
	}
	base := strings.TrimSpace(workDir)
	if base == "" {
		return filepath.Clean(native)
	}
	return filepath.Clean(filepath.Join(base, native))
}

func resolveOutputDir(env plugin.ModuleEnv, decoded ModuleParams) string {
	if strings.TrimSpace(decoded.OutputDir) != "" {
		return anchorOutputDir(env.WorkDir, decoded.OutputDir)
	}
	if strings.TrimSpace(env.WorkDir) == "" {
		return ""
	}
	if agent := strings.TrimSpace(string(env.AgentID)); agent != "" {
		return filepath.Join(env.WorkDir, "rl", agent)
	}
	return filepath.Join(env.WorkDir, "rl")
}

func resolveCaptureID(env plugin.ModuleEnv, decoded ModuleParams) string {
	if strings.TrimSpace(decoded.CaptureID) != "" {
		return decoded.CaptureID
	}
	if env.AgentID != "" {
		return ModuleName + ":" + string(env.AgentID)
	}
	return ModuleName
}

type fixedRequestView struct {
	address       event.Address
	agentID       event.AgentID
	decisionID    event.DecisionID
	inputEvents   []event.EventID
	model         string
	promptVersion string
	tools         []ToolSummary
	visibleTools  []VersionedName
	visibleSkills []VersionedName
	sampling      SamplingSnapshot
	messages      []model.Message
}

type streamObserver struct {
	captureID string
	outputDir string
	sink      Sink

	mu                sync.Mutex
	toolOrders        map[event.Address]int
	toolOrderScopes   []event.Address
	decisions         map[event.DecisionID]bool
	decisionOrder     []event.DecisionID
	fixedViews        map[event.DecisionID]fixedRequestView
	fixedOrder        []event.DecisionID
	decisionsCount    int64
	attemptsCount     int64
	observationsCount int64
	writtenCount      int64
	losses            int64
	lastLoss          error

	closeOnce sync.Once
	closeErr  error
}

func newStreamObserver(captureID, outputDir string, sink Sink) *streamObserver {
	return &streamObserver{
		captureID:  captureID,
		outputDir:  outputDir,
		sink:       sink,
		toolOrders: map[event.Address]int{},
		decisions:  map[event.DecisionID]bool{},
		fixedViews: map[event.DecisionID]fixedRequestView{},
	}
}

func (o *streamObserver) onRequest(ctx context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
	if o == nil || o.sink == nil {
		return in, plugin.Allow(), nil
	}
	decisionID := in.DecisionID
	if decisionID == "" {
		decisionID = event.DecisionID(strings.TrimSpace(in.Meta["decision_id"]))
	}
	if decisionID == "" {
		return in, plugin.Allow(), nil
	}
	agentID := in.AgentID
	if agentID == "" {
		agentID = in.Address.AgentID
	}
	view := fixedRequestView{
		address:       in.Address,
		agentID:       agentID,
		decisionID:    decisionID,
		inputEvents:   observedInputEventsFromMeta(in.Meta),
		model:         resolveModelName(in),
		promptVersion: strings.TrimSpace(in.Meta["prompt_version"]),
		tools:         summarizeTools(in.Tools, in.ToolDeclarations),
		visibleTools:  unversionedMembers(in.Tools),
		visibleSkills: unversionedMembers(splitCommaList(in.Meta["visible_skills"])),
		sampling:      samplingSnapshotFromConfig(in.Sampling),
		messages:      cloneMessagesWithDynamicSystem(in.Messages, in.DynamicSystem),
	}
	o.storeFixedView(decisionID, view)
	return in, plugin.Allow(), nil
}

func (o *streamObserver) storeFixedView(decisionID event.DecisionID, view fixedRequestView) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, exists := o.fixedViews[decisionID]; !exists {
		o.fixedOrder = append(o.fixedOrder, decisionID)
		for len(o.fixedOrder) > maxFixedViews {
			evicted := o.fixedOrder[0]
			o.fixedOrder = o.fixedOrder[1:]
			delete(o.fixedViews, evicted)
		}
	}
	o.fixedViews[decisionID] = view
}

func (o *streamObserver) lookupFixedViewLocked(decisionID event.DecisionID) (fixedRequestView, bool) {
	view, ok := o.fixedViews[decisionID]
	if !ok {
		return fixedRequestView{}, false
	}
	return view, true
}

func (o *streamObserver) dropFixedViewLocked(decisionID event.DecisionID) {
	if _, ok := o.fixedViews[decisionID]; !ok {
		return
	}
	delete(o.fixedViews, decisionID)
	for i, id := range o.fixedOrder {
		if id == decisionID {
			o.fixedOrder = append(o.fixedOrder[:i], o.fixedOrder[i+1:]...)
			break
		}
	}
}

func (o *streamObserver) onModel(ctx context.Context, obs plugin.ModelObservation) error {
	if o == nil || o.sink == nil {
		return nil
	}
	if obs.DecisionID == "" {
		return nil
	}
	terminal := strings.TrimSpace(obs.Terminal)
	emptyResp := len(obs.Response.Choices) == 0 && obs.Usage.TotalTokens == 0 && obs.Responses == 0
	if (terminal == "cancelled" || terminal == "rejected") && emptyResp {
		o.mu.Lock()
		o.dropFixedViewLocked(obs.DecisionID)
		o.mu.Unlock()
		return nil
	}
	if terminal == "cancelled" {
		ctx = context.WithoutCancel(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	first := o.markDecisionFirst(obs.DecisionID)
	o.mu.Lock()
	view, found := o.lookupFixedViewLocked(obs.DecisionID)
	o.mu.Unlock()
	agentID := view.agentID
	if agentID == "" {
		agentID = obs.AgentID
	}
	if agentID == "" {
		agentID = obs.Address.AgentID
	}
	sessionID := view.address.SessionID
	if sessionID == "" {
		sessionID = obs.Address.SessionID
	}
	modelName := view.model
	if modelName == "" {
		modelName = strings.TrimSpace(obs.Model)
	}
	modelVersion := strings.TrimSpace(obs.ModelVersion)
	if modelVersion == "" {
		modelVersion = strings.TrimSpace(obs.Response.Model)
	}
	promptVersion := view.promptVersion
	if promptVersion == "" {
		promptVersion = obs.PromptVersion
	}
	var sampling *SamplingSnapshot
	if found {
		cp := cloneSamplingSnapshot(view.sampling)
		sampling = &cp
	}
	ts := obs.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	var errs []error
	if first {
		decRecord := DecisionRecord{
			Schema:        SchemaCurrent,
			ID:            obs.DecisionID,
			InvocationID:  obs.InvocationID,
			EpisodeID:     obs.EpisodeID,
			AgentID:       agentID,
			SessionID:     sessionID,
			InputEvents:   view.inputEvents,
			Model:         modelName,
			ModelVersion:  modelVersion,
			PromptVersion: promptVersion,
			Tools:         view.tools,
			Sampling:      sampling,
			Messages:      view.messages,
			ModelView: ModelViewRef{
				Model:         modelName,
				ModelVersion:  modelVersion,
				PromptVersion: promptVersion,
				VisibleTools:  view.visibleTools,
				VisibleSkills: view.visibleSkills,
			},
			Timestamp: ts,
		}
		if err := o.emit(ctx, "decision", obs.DecisionID, NewDecisionLine(decRecord)); err != nil {
			errs = append(errs, err)
		} else {
			o.mu.Lock()
			o.decisionsCount++
			o.mu.Unlock()
		}
	}
	attemptID := obs.AttemptID
	if attemptID == "" {
		attemptID = event.AttemptID("attempt-" + string(obs.DecisionID))
	}
	attempt := AttemptRecord{
		Schema:        SchemaCurrent,
		ID:            attemptID,
		DecisionID:    obs.DecisionID,
		InvocationID:  obs.InvocationID,
		EpisodeID:     obs.EpisodeID,
		AgentID:       agentID,
		SessionID:     sessionID,
		InputEvents:   view.inputEvents,
		Model:         modelName,
		ModelVersion:  modelVersion,
		PromptVersion: promptVersion,
		Tools:         view.tools,
		Sampling:      sampling,
		Messages:      view.messages,
		Response:      obs.Response,
		Terminal:      parseModelTerminal(terminal),
		Usage:         obs.Usage,
		Error:         obs.Error,
		Logprobs:      detectLogprobs(obs.Response),
		LatencyMS:     obs.Latency.Milliseconds(),
		Timestamp:     ts,
	}
	if err := o.emit(ctx, "attempt", obs.DecisionID, NewAttemptLine(attempt)); err != nil {
		errs = append(errs, err)
	} else {
		o.mu.Lock()
		o.attemptsCount++
		o.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (o *streamObserver) observe(ctx context.Context, observation plugin.FactObservation) error {
	if o == nil || o.sink == nil {
		return nil
	}
	if observation.DecisionID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	decoded := decodeObservedEvent(observation.Record.Body)
	toolAction := observation.Record.Type == event.TypeActionCommand || observation.Record.Type == event.TypeGovernance
	toolName, callID := observedTool(decoded, observation, toolAction)
	sessionAddr := observation.Scope
	if sessionAddr.AgentID == "" {
		sessionAddr.AgentID = observation.AgentID
	}
	if sessionAddr.SessionID == "" {
		sessionAddr.SessionID = observation.SessionID
	}
	order, first := o.advance(sessionAddr, observation.DecisionID, observation.ToolOrder, toolAction)
	var errs []error
	if first {
		o.mu.Lock()
		view, found := o.lookupFixedViewLocked(observation.DecisionID)
		o.mu.Unlock()
		agentID := view.agentID
		if agentID == "" {
			agentID = observation.AgentID
		}
		if agentID == "" {
			agentID = observation.Scope.AgentID
		}
		sessionID := view.address.SessionID
		if sessionID == "" {
			sessionID = observation.SessionID
		}
		if sessionID == "" {
			sessionID = observation.Scope.SessionID
		}
		promptVersion := view.promptVersion
		if promptVersion == "" {
			promptVersion = observation.PromptVersion
		}
		inputEvents := observedInputEvents(observation.Record)
		if len(inputEvents) == 0 {
			inputEvents = view.inputEvents
		}
		var sampling *SamplingSnapshot
		if found {
			cp := cloneSamplingSnapshot(view.sampling)
			sampling = &cp
		}
		record := DecisionRecord{
			Schema:        SchemaCurrent,
			ID:            observation.DecisionID,
			InvocationID:  decoded.InvocationID,
			EpisodeID:     decoded.EpisodeID,
			AgentID:       agentID,
			SessionID:     sessionID,
			InputEvents:   inputEvents,
			Model:         view.model,
			PromptVersion: promptVersion,
			Tools:         view.tools,
			Sampling:      sampling,
			Messages:      view.messages,
			ModelView: ModelViewRef{
				Model:         view.model,
				PromptVersion: promptVersion,
				VisibleTools:  view.visibleTools,
				VisibleSkills: view.visibleSkills,
			},
			Timestamp: observation.Record.Timestamp,
		}
		if err := o.emit(ctx, "decision", observation.DecisionID, NewDecisionLine(record)); err != nil {
			errs = append(errs, err)
		} else {
			o.mu.Lock()
			o.decisionsCount++
			o.mu.Unlock()
		}
	}
	record := ChainObservationRecord{
		Schema:        SchemaCurrent,
		Scope:         observation.Scope,
		EventID:       observation.Record.ID,
		Seq:           observation.Record.Seq,
		Type:          observation.Record.Type,
		AgentID:       observation.AgentID,
		SessionID:     observation.SessionID,
		DecisionID:    observation.DecisionID,
		PromptVersion: observation.PromptVersion,
		ToolOrder:     order,
		CallID:        callID,
		ToolName:      toolName,
		PayloadSHA256: observation.Record.PayloadSHA256,
		Timestamp:     observation.Record.Timestamp,
	}
	if err := o.emit(ctx, "observation", observation.DecisionID, NewObservationLine(record)); err != nil {
		errs = append(errs, err)
	} else {
		o.mu.Lock()
		o.observationsCount++
		o.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (o *streamObserver) emit(ctx context.Context, kind string, decision event.DecisionID, line Line) error {
	if err := o.sink.Emit(ctx, line); err != nil {
		return o.noteLoss(kind, decision, err)
	}
	o.mu.Lock()
	o.writtenCount++
	o.mu.Unlock()
	return nil
}

func (o *streamObserver) markDecisionFirst(decision event.DecisionID) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.markDecisionFirstLocked(decision)
}

func (o *streamObserver) markDecisionFirstLocked(decision event.DecisionID) bool {
	first := !o.decisions[decision]
	if first {
		o.decisions[decision] = true
		o.decisionOrder = append(o.decisionOrder, decision)
		for len(o.decisionOrder) > maxTrackedDecisions {
			evicted := o.decisionOrder[0]
			o.decisionOrder = o.decisionOrder[1:]
			delete(o.decisions, evicted)
		}
	}
	return first
}

func (o *streamObserver) advance(scope event.Address, decision event.DecisionID, observedOrder int, toolAction bool) (int, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.toolOrders == nil {
		o.toolOrders = map[event.Address]int{}
	}
	cur, tracked := o.toolOrders[scope]
	order := cur
	if observedOrder > 0 {
		order = observedOrder
		if observedOrder > cur {
			if !tracked {
				o.trackToolOrderScopeLocked(scope)
			}
			o.toolOrders[scope] = observedOrder
		}
	} else if toolAction {
		if !tracked {
			o.trackToolOrderScopeLocked(scope)
		}
		cur++
		o.toolOrders[scope] = cur
		order = cur
	}
	first := o.markDecisionFirstLocked(decision)
	return order, first
}

func (o *streamObserver) trackToolOrderScopeLocked(scope event.Address) {
	o.toolOrderScopes = append(o.toolOrderScopes, scope)
	for len(o.toolOrderScopes) > maxTrackedToolOrderSessions {
		evicted := o.toolOrderScopes[0]
		o.toolOrderScopes = o.toolOrderScopes[1:]
		delete(o.toolOrders, evicted)
	}
}

func (o *streamObserver) noteLoss(kind string, decision event.DecisionID, err error) error {
	o.mu.Lock()
	o.losses++
	o.lastLoss = err
	o.mu.Unlock()
	return fmt.Errorf("rl: record %s of decision %q: %w", kind, decision, err)
}

func (o *streamObserver) close(context.Context) error {
	if o == nil || o.sink == nil {
		return nil
	}
	o.closeOnce.Do(func() {
		o.mu.Lock()
		clear(o.fixedViews)
		o.fixedOrder = nil
		clear(o.toolOrders)
		o.toolOrderScopes = nil
		o.mu.Unlock()
		o.closeErr = o.sink.Close()
	})
	return o.closeErr
}

func (o *streamObserver) diagnostics(ctx context.Context) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o == nil {
		return DiagnosticsSnapshot{}, nil
	}
	o.mu.Lock()
	lastLoss := ""
	if o.lastLoss != nil {
		lastLoss = o.lastLoss.Error()
	}
	snap := DiagnosticsSnapshot{
		CaptureID:    o.captureID,
		OutputDir:    o.outputDir,
		Decisions:    o.decisionsCount,
		Attempts:     o.attemptsCount,
		Observations: o.observationsCount,
		Written:      o.writtenCount,
		Losses:       o.losses,
		LastLoss:     lastLoss,
	}
	o.mu.Unlock()
	return snap, nil
}

func parseModelTerminal(raw string) model.Kind {
	switch strings.TrimSpace(raw) {
	case "completed":
		return model.KindCompleted
	case "failed":
		return model.KindFailed
	case "cancelled":
		return model.KindCancelled
	case "partial-only":
		return model.KindPartialOnly
	default:
		return model.KindUnknown
	}
}

func detectLogprobs(resp model.Response) LogprobsState {
	for _, choice := range resp.Choices {
		if choice.Logprobs != nil {
			return LogprobsPresent
		}
	}
	return LogprobsUnknown
}

func resolveModelName(in plugin.RequestPayload) string {
	for _, candidate := range []string{
		strings.TrimSpace(in.Model),
		strings.TrimSpace(in.Meta["model"]),
		strings.TrimSpace(string(in.AgentID)),
		strings.TrimSpace(string(in.Address.AgentID)),
	} {
		if candidate != "" {
			return candidate
		}
	}
	return "unknown"
}

func summarizeTools(order []string, decls []*trpctool.Declaration) []ToolSummary {
	byName := make(map[string]*trpctool.Declaration, len(decls))
	declOrder := make([]string, 0, len(decls))
	for _, decl := range decls {
		if decl == nil {
			continue
		}
		name := strings.TrimSpace(decl.Name)
		if name == "" {
			continue
		}
		if _, seen := byName[name]; !seen {
			declOrder = append(declOrder, name)
		}
		byName[name] = decl
	}
	if len(order) == 0 && len(declOrder) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(order)+len(declOrder))
	out := make([]ToolSummary, 0, len(order)+len(declOrder))
	appendTool := func(raw string) {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		entry := ToolSummary{Name: name}
		if decl, ok := byName[name]; ok {
			entry.Description = decl.Description
			if decl.InputSchema != nil {
				if encoded, err := json.Marshal(decl.InputSchema); err == nil {
					entry.InputSchema = encoded
				}
			}
		}
		out = append(out, entry)
	}
	for _, name := range order {
		appendTool(name)
	}
	for _, name := range declOrder {
		appendTool(name)
	}
	return out
}

func samplingSnapshotFromConfig(cfg model.GenerationConfig) SamplingSnapshot {
	return cloneSamplingSnapshot(SamplingSnapshot{
		MaxTokens:        cfg.MaxTokens,
		Temperature:      cfg.Temperature,
		TopP:             cfg.TopP,
		Stream:           cfg.Stream,
		Stop:             cfg.Stop,
		PresencePenalty:  cfg.PresencePenalty,
		FrequencyPenalty: cfg.FrequencyPenalty,
		Logprobs:         cfg.Logprobs,
		TopLogprobs:      cfg.TopLogprobs,
		ReasoningEffort:  cfg.ReasoningEffort,
		ThinkingEnabled:  cfg.ThinkingEnabled,
		ThinkingTokens:   cfg.ThinkingTokens,
		ThinkingLevel:    cfg.ThinkingLevel,
	})
}

func cloneSamplingSnapshot(in SamplingSnapshot) SamplingSnapshot {
	return SamplingSnapshot{
		MaxTokens:        clonePtr(in.MaxTokens),
		Temperature:      clonePtr(in.Temperature),
		TopP:             clonePtr(in.TopP),
		Stream:           in.Stream,
		Stop:             append([]string(nil), in.Stop...),
		PresencePenalty:  clonePtr(in.PresencePenalty),
		FrequencyPenalty: clonePtr(in.FrequencyPenalty),
		Logprobs:         clonePtr(in.Logprobs),
		TopLogprobs:      clonePtr(in.TopLogprobs),
		ReasoningEffort:  clonePtr(in.ReasoningEffort),
		ThinkingEnabled:  clonePtr(in.ThinkingEnabled),
		ThinkingTokens:   clonePtr(in.ThinkingTokens),
		ThinkingLevel:    clonePtr(in.ThinkingLevel),
	}
}

func clonePtr[T any](in *T) *T {
	if in == nil {
		return nil
	}
	v := *in
	return &v
}

func cloneMessagesWithDynamicSystem(in []model.Message, dynamicSystem []string) []model.Message {
	dynamic := joinObservedSystem(dynamicSystem)
	if len(in) == 0 && dynamic == "" {
		return nil
	}
	var out []model.Message
	if len(in) > 0 {
		if raw, err := json.Marshal(in); err == nil {
			_ = json.Unmarshal(raw, &out)
		} else {
			out = append([]model.Message(nil), in...)
		}
	}
	if dynamic != "" {
		out = append(out, model.Message{Role: model.RoleSystem, Content: dynamic})
	}
	return out
}

func joinObservedSystem(segments []string) string {
	parts := make([]string, 0, len(segments))
	for _, seg := range segments {
		if trimmed := strings.TrimSpace(seg); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "\n\n")
}

func unversionedMembers(names []string) []VersionedName {
	if len(names) == 0 {
		return nil
	}
	out := make([]VersionedName, 0, len(names))
	for _, name := range names {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			out = append(out, VersionedName{Name: trimmed})
		}
	}
	return out
}

func splitCommaList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

type observedEventPayload struct {
	Message      model.Message      `json:"message"`
	InvocationID event.InvocationID `json:"invocation_id,omitempty"`
	EpisodeID    event.EpisodeID    `json:"episode_id,omitempty"`
	CallID       string             `json:"call_id,omitempty"`
}

func decodeObservedEvent(body []byte) observedEventPayload {
	if len(body) == 0 {
		return observedEventPayload{}
	}
	var envelope observedEventPayload
	if err := json.Unmarshal(body, &envelope); err == nil {
		msg := envelope.Message
		if msg.Role != "" || msg.Content != "" || msg.ToolName != "" || msg.ToolID != "" || len(msg.ToolCalls) > 0 || envelope.CallID != "" || envelope.InvocationID != "" {
			return envelope
		}
	}
	var direct model.Message
	if err := json.Unmarshal(body, &direct); err == nil {
		return observedEventPayload{Message: direct}
	}
	return observedEventPayload{}
}

func observedTool(decoded observedEventPayload, observation plugin.FactObservation, toolAction bool) (string, string) {
	if !toolAction {
		return "", ""
	}
	name := decoded.Message.ToolName
	callID := decoded.Message.ToolID
	if callID == "" {
		callID = decoded.CallID
	}
	if name == "" {
		name = observation.Record.Meta["governance.tool"]
	}
	if callID == "" {
		callID = observation.Record.Meta["governance.call_id"]
	}
	return name, callID
}

func observedInputEvents(record plugin.CommittedFact) []event.EventID {
	return observedInputEventsFromMeta(record.Meta)
}

func observedInputEventsFromMeta(meta map[string]string) []event.EventID {
	raw := meta[event.MetaKeyInputEvents]
	if raw == "" {
		return nil
	}
	var decoded []event.EventID
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return nil
	}
	out := make([]event.EventID, 0, len(decoded))
	seen := make(map[event.EventID]bool, len(decoded))
	for _, id := range decoded {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
