package rl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// ModuleName is the stable module name the RL observation module registers
// under in the plugin registry.
const ModuleName = "rl"

const maxFixedViews = 512

// DiagnosticsSnapshot is the read-only diagnostics reading reported by the RL module.
type DiagnosticsSnapshot struct {
	CaptureID    string
	OutputDir    string
	Snapshots    int
	Decisions    int64
	Observations int64
	Losses       int64
	LastLoss     string
	Sealed       bool
	Partial      bool
}

// ErrModuleParams and the other named errors of the RL observation module:
// each names the way a module build was refused, so a caller routes it by name.
var (
	// ErrModuleParams reports module parameters outside the declared parameter
	// contract: an unknown key, a wrong value type or a negative bound.
	ErrModuleParams = errors.New("rl: invalid module parameters")
	// ErrModuleOpen reports a module capture that could not open its directory
	// or sink at build time.
	ErrModuleOpen = errors.New("rl: the observation capture could not be opened")
)

// ModuleParams is the decoded parameter set of the RL observation module. A
// zero bound takes the sink default, and every bound is validated non-negative
// at decode time so a negative value is refused rather than read as unlimited.
type ModuleParams struct {
	// OutputDir is the directory the capture writes its records under. When empty
	// and WorkDir is stated, it defaults to filepath.Join(env.WorkDir, "rl", env.AgentID)
	// or filepath.Join(env.WorkDir, "rl") if AgentID is empty.
	OutputDir string
	// CaptureID names the capture account the module opens; empty derives a
	// name from the module environment agent.
	CaptureID string
	// SwapDir is the directory fixed request snapshots are persisted to. When
	// empty in module builds, it defaults to filepath.Join(OutputDir, "snapshots").
	SwapDir string
	// MaxRecordBytes bounds one marshaled record line; zero takes the sink default.
	MaxRecordBytes int64
	// MaxInFlight bounds the admitted records not yet accounted by the writer;
	// zero takes the sink default.
	MaxInFlight int64
	// MaxBytes bounds the total marshaled line bytes one capture admits; zero
	// takes the sink default.
	MaxBytes int64
}

// Module is the standard observation module of the RL trajectory capture: it
// registers under "rl", decodes and validates its own parameters, and answers a
// bundle whose fact observer records main and delegated chain decisions with
// their real decision identity, prompt version and tool order.
var Module plugin.Module = plugin.ModuleFunc{
	ModuleName: ModuleName,
	BuildFunc:  buildModule,
}

// DecodeModuleParams validates and decodes one module parameter map: an unknown
// key, a wrong value type or a negative bound is refused with ErrModuleParams
// beside the key it names.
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
		case "swap_dir":
			text, ok := value.(string)
			if !ok {
				return ModuleParams{}, fmt.Errorf("%w: %s must be a string", ErrModuleParams, key)
			}
			decoded.SwapDir = text
		case "max_record_bytes":
			bound, err := moduleBound(key, value)
			if err != nil {
				return ModuleParams{}, err
			}
			decoded.MaxRecordBytes = bound
		case "max_in_flight":
			bound, err := moduleBound(key, value)
			if err != nil {
				return ModuleParams{}, err
			}
			decoded.MaxInFlight = bound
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

// moduleBound decodes one non-negative integer module parameter.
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

// buildModule is the BuildFunc of Module: it decodes the module parameters,
// resolves the capture account and answers the self-contained observation bundle.
func buildModule(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	decoded, err := DecodeModuleParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	capture, genDir, writer, rootLock, err := resolveModuleCapture(env, decoded)
	if err != nil {
		return plugin.Bundle{}, err
	}
	observer := newChainObserver(capture, genDir, writer, rootLock)
	return plugin.Bundle{
		Name:           ModuleName,
		RequestHooks:   []plugin.RequestHook{observer.onRequest},
		FactObservers:  []plugin.FactObserver{observer.observe},
		ModelObservers: []plugin.ModelObserver{observer.onModel},
		Diagnostics:    observer.diagnostics,
		Close:          observer.close,
	}, nil
}

func lockCaptureRoot(dir string) (*os.File, error) {
	lockPath := filepath.Join(dir, LockFileName)
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%w: open lock %s: %v", ErrWriterLocked, lockPath, err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		return nil, fmt.Errorf("%w: %s: %v", ErrWriterLocked, dir, err)
	}
	return lockFile, nil
}

func unlockCaptureRoot(lockFile *os.File) error {
	if lockFile == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
	closeErr := lockFile.Close()
	return errors.Join(unlockErr, closeErr)
}

func nextGenerationDir(root string) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	maxGen := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "gen-") {
			continue
		}
		digits := strings.TrimPrefix(name, "gen-")
		if len(digits) < 6 {
			continue
		}
		allDigits := true
		for i := 0; i < len(digits); i++ {
			if digits[i] < '0' || digits[i] > '9' {
				allDigits = false
				break
			}
		}
		if !allDigits {
			continue
		}
		n, err := strconv.Atoi(digits)
		if err != nil || n <= 0 {
			continue
		}
		if n > maxGen {
			maxGen = n
		}
	}
	return filepath.Join(root, fmt.Sprintf("gen-%06d", maxGen+1)), nil
}

// resolveModuleCapture opens a fresh generation subdirectory under an exclusive
// root capture lock so prior sealed runs and unsealed crash residue stay isolated.
func resolveModuleCapture(env plugin.ModuleEnv, decoded ModuleParams) (*TrajectoryCapture, string, *FileCaptureWriter, *os.File, error) {
	dir := decoded.OutputDir
	if dir == "" && env.WorkDir != "" {
		if agent := strings.TrimSpace(string(env.AgentID)); agent != "" {
			dir = filepath.Join(env.WorkDir, "rl", agent)
		} else {
			dir = filepath.Join(env.WorkDir, "rl")
		}
	}
	if dir == "" {
		return nil, "", nil, nil, fmt.Errorf("%w: output_dir is required when no work directory is stated", ErrModuleParams)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", nil, nil, fmt.Errorf("%w: create %s: %v", ErrModuleOpen, dir, err)
	}
	rootLock, err := lockCaptureRoot(dir)
	if err != nil {
		return nil, "", nil, nil, fmt.Errorf("%w: lock root %s: %w", ErrModuleOpen, dir, err)
	}
	genDir, err := nextGenerationDir(dir)
	if err != nil {
		_ = unlockCaptureRoot(rootLock)
		return nil, "", nil, nil, fmt.Errorf("%w: scan generations under %s: %v", ErrModuleOpen, dir, err)
	}
	if err := os.Mkdir(genDir, 0o755); err != nil {
		_ = unlockCaptureRoot(rootLock)
		return nil, "", nil, nil, fmt.Errorf("%w: create generation %s: %v", ErrModuleOpen, genDir, err)
	}
	swapDir := filepath.Join(genDir, "snapshots")
	if decoded.SwapDir != "" {
		swapDir = filepath.Join(decoded.SwapDir, filepath.Base(genDir))
	}
	if err := os.MkdirAll(swapDir, 0o755); err != nil {
		_ = unlockCaptureRoot(rootLock)
		return nil, "", nil, nil, fmt.Errorf("%w: create snapshot dir %s: %v", ErrModuleOpen, swapDir, err)
	}
	captureID := decoded.CaptureID
	if captureID == "" {
		if env.AgentID != "" {
			captureID = ModuleName + ":" + string(env.AgentID)
		} else {
			captureID = ModuleName
		}
	}
	writer, err := NewFileCaptureWriter(genDir, 0)
	if err != nil {
		_ = unlockCaptureRoot(rootLock)
		return nil, "", nil, nil, fmt.Errorf("%w: open the writer under %s: %w", ErrModuleOpen, genDir, err)
	}
	sink, err := NewCaptureSink(captureID, SinkConfig{
		MaxRecordBytes: decoded.MaxRecordBytes,
		MaxInFlight:    decoded.MaxInFlight,
		MaxBytes:       decoded.MaxBytes,
	}, writer)
	if err != nil {
		_ = writer.Close()
		_ = unlockCaptureRoot(rootLock)
		return nil, "", nil, nil, fmt.Errorf("%w: open the sink under %s: %v", ErrModuleOpen, genDir, err)
	}
	capture, err := NewTrajectoryCaptureWithBudget(captureID, sink, SnapshotPolicy{}, CaptureBudget{SwapDir: swapDir})
	if err != nil {
		_ = writer.Close()
		_ = unlockCaptureRoot(rootLock)
		return nil, "", nil, nil, fmt.Errorf("%w: open the capture under %s: %v", ErrModuleOpen, genDir, err)
	}
	return capture, genDir, writer, rootLock, nil
}

type fixedEntry struct {
	view        ModelViewRef
	inputEvents []event.EventID
}

// chainObserver records pre-request snapshots, model attempts and committed chain
// facts through the standard RequestHook, ModelObserver, FactObserver, Diagnostics
// and Close module hooks.
type chainObserver struct {
	capture   *TrajectoryCapture
	outputDir string
	writer    *FileCaptureWriter
	rootLock  *os.File

	mu                sync.Mutex
	toolOrder         int
	decisions         map[event.DecisionID]bool
	fixedViews        map[event.DecisionID]fixedEntry
	fixedOrder        []event.DecisionID
	decisionsCount    int64
	observationsCount int64
	losses            int64
	lastLoss          error
	sealed            bool
	partial           bool

	closeOnce sync.Once
	closeErr  error
}

// newChainObserver returns the observer over one capture account.
func newChainObserver(capture *TrajectoryCapture, outputDir string, writer *FileCaptureWriter, rootLock *os.File) *chainObserver {
	return &chainObserver{
		capture:    capture,
		outputDir:  outputDir,
		writer:     writer,
		rootLock:   rootLock,
		decisions:  map[event.DecisionID]bool{},
		fixedViews: map[event.DecisionID]fixedEntry{},
	}
}

func (o *chainObserver) onRequest(ctx context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
	if o == nil || o.capture == nil {
		return in, plugin.Allow(), nil
	}
	decisionID := in.DecisionID
	if decisionID == "" {
		decisionID = event.DecisionID(strings.TrimSpace(in.Meta["decision_id"]))
	}
	if decisionID == "" {
		return in, plugin.Allow(), nil
	}
	req := buildObservedRequest(in)
	view := buildObservedModelView(in)
	fixed, err := o.capture.Scope(view, decisionID).Snapshot(ctx, req)
	if err != nil {
		_ = o.noteLoss("snapshot", decisionID, err)
		return in, plugin.Allow(), nil
	}
	o.storeFixedView(decisionID, fixedEntry{
		view:        fixed,
		inputEvents: observedInputEventsFromMeta(in.Meta),
	})
	return in, plugin.Allow(), nil
}

func (o *chainObserver) storeFixedView(decisionID event.DecisionID, entry fixedEntry) {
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
	o.fixedViews[decisionID] = entry
}

func (o *chainObserver) takeFixedViewLocked(decisionID event.DecisionID) (fixedEntry, bool) {
	entry, ok := o.fixedViews[decisionID]
	if !ok {
		return fixedEntry{}, false
	}
	delete(o.fixedViews, decisionID)
	for i, id := range o.fixedOrder {
		if id == decisionID {
			o.fixedOrder = append(o.fixedOrder[:i], o.fixedOrder[i+1:]...)
			break
		}
	}
	return entry, true
}

func (o *chainObserver) onModel(ctx context.Context, obs plugin.ModelObservation) error {
	if o == nil || o.capture == nil {
		return ErrCaptureSinkMissing
	}
	if obs.DecisionID == "" {
		return nil
	}
	terminal := strings.TrimSpace(obs.Terminal)
	var (
		preTakenEntry fixedEntry
		preTakenFound bool
		preTaken      bool
	)
	emptyResp := len(obs.Response.Choices) == 0 && obs.Usage.TotalTokens == 0 && obs.Responses == 0
	if terminal == "cancelled" || (terminal == "rejected" && emptyResp) {
		o.mu.Lock()
		preTakenEntry, preTakenFound = o.takeFixedViewLocked(obs.DecisionID)
		o.mu.Unlock()
		if emptyResp {
			if preTakenFound && preTakenEntry.view.Snapshot.SnapshotID != "" {
				o.capture.discardSnapshot(preTakenEntry.view.Snapshot)
			}
			return nil
		}
		preTaken = true
		ctx = context.WithoutCancel(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var errs []error
	_, first := o.advance(obs.DecisionID, 0, false)
	ts := obs.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	if first {
		var (
			entry fixedEntry
			found bool
		)
		if preTaken {
			entry, found = preTakenEntry, preTakenFound
		} else {
			o.mu.Lock()
			entry, found = o.takeFixedViewLocked(obs.DecisionID)
			o.mu.Unlock()
		}
		modelView := entry.view
		if !found {
			modelView = ModelViewRef{
				Model:         strings.TrimSpace(obs.Model),
				ModelVersion:  strings.TrimSpace(obs.ModelVersion),
				PromptVersion: obs.PromptVersion,
			}
		} else {
			if modelView.Model == "" {
				modelView.Model = strings.TrimSpace(obs.Model)
			}
			if modelView.ModelVersion == "" {
				modelView.ModelVersion = strings.TrimSpace(obs.ModelVersion)
			}
			if modelView.PromptVersion == "" {
				modelView.PromptVersion = obs.PromptVersion
			}
		}
		decRecord := DecisionRecord{
			Schema:       SchemaCurrent,
			ID:           obs.DecisionID,
			InvocationID: obs.InvocationID,
			EpisodeID:    obs.EpisodeID,
			InputEvents:  entry.inputEvents,
			ModelView:    modelView,
			Timestamp:    ts,
		}
		if err := o.capture.RecordDecision(ctx, decRecord); err != nil {
			errs = append(errs, o.noteLoss("decision", obs.DecisionID, err))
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
	modelVersion := strings.TrimSpace(obs.ModelVersion)
	if modelVersion == "" {
		modelVersion = strings.TrimSpace(obs.Response.Model)
	}
	attempt := AttemptRecord{
		Schema:       SchemaCurrent,
		ID:           attemptID,
		DecisionID:   obs.DecisionID,
		EpisodeID:    obs.EpisodeID,
		ModelVersion: modelVersion,
		Response:     obs.Response,
		Terminal:     parseModelTerminal(terminal),
		Usage:        obs.Usage,
		Error:        obs.Error,
		Logprobs:     detectLogprobs(obs.Response),
		Timestamp:    ts,
	}
	admission, err := o.capture.Record(ctx, attempt)
	if err != nil {
		errs = append(errs, o.noteLoss("attempt", obs.DecisionID, err))
	} else if !admission.Admitted {
		errs = append(errs, o.noteLoss("attempt", obs.DecisionID, fmt.Errorf("%w: %s: %s", ErrCaptureRefused, admission.Bound, admission.Reason)))
	}
	return errors.Join(errs...)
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

// observe is the FactObserver adapted into the module bundle: a fact carrying no
// decision identity names no trajectory decision and is skipped; a decision
// fact is recorded as a decision line once and a chain observation line always,
// and a refused write is counted and returned as a named error.
func (o *chainObserver) observe(ctx context.Context, observation plugin.FactObservation) error {
	if o == nil || o.capture == nil {
		return ErrCaptureSinkMissing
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
	order, first := o.advance(observation.DecisionID, observation.ToolOrder, toolAction)
	var errs []error
	if first {
		modelView := o.resolveDecisionView(observation)
		record := DecisionRecord{
			Schema:       SchemaCurrent,
			ID:           observation.DecisionID,
			InvocationID: decoded.InvocationID,
			EpisodeID:    decoded.EpisodeID,
			InputEvents:  observedInputEvents(observation.Record),
			ModelView:    modelView,
			Timestamp:    observation.Record.Timestamp,
		}
		if err := o.capture.RecordDecision(ctx, record); err != nil {
			errs = append(errs, o.noteLoss("decision", observation.DecisionID, err))
		} else {
			o.mu.Lock()
			o.decisionsCount++
			o.mu.Unlock()
		}
	}
	record := ChainObservationRecord{
		Schema:        SchemaCurrent,
		FactID:        observation.Record.ID,
		FactType:      observation.Record.Type,
		AgentID:       observation.AgentID,
		SessionID:     observation.SessionID,
		DecisionID:    observation.DecisionID,
		PromptVersion: observation.PromptVersion,
		ToolOrder:     order,
		CallID:        callID,
		ToolName:      toolName,
		Timestamp:     observation.Record.Timestamp,
	}
	if err := o.capture.RecordObservation(ctx, record); err != nil {
		errs = append(errs, o.noteLoss("observation", observation.DecisionID, err))
	} else {
		o.mu.Lock()
		o.observationsCount++
		o.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (o *chainObserver) resolveDecisionView(observation plugin.FactObservation) ModelViewRef {
	o.mu.Lock()
	entry, ok := o.takeFixedViewLocked(observation.DecisionID)
	o.mu.Unlock()
	if !ok {
		return ModelViewRef{PromptVersion: observation.PromptVersion}
	}
	fixed := entry.view
	if fixed.PromptVersion == "" {
		fixed.PromptVersion = observation.PromptVersion
	}
	return fixed
}

// advance answers the tool order of one observation and whether this is the
// first fact observed for its decision.
func (o *chainObserver) advance(decision event.DecisionID, observedOrder int, toolAction bool) (int, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	order := o.toolOrder
	if observedOrder > 0 {
		order = observedOrder
		if observedOrder > o.toolOrder {
			o.toolOrder = observedOrder
		}
	} else if toolAction {
		o.toolOrder++
		order = o.toolOrder
	}
	first := !o.decisions[decision]
	if first {
		o.decisions[decision] = true
	}
	return order, first
}

// noteLoss counts one refused record write and returns the error named beside
// the record it stopped.
func (o *chainObserver) noteLoss(kind string, decision event.DecisionID, err error) error {
	o.mu.Lock()
	o.losses++
	o.lastLoss = err
	o.mu.Unlock()
	return fmt.Errorf("rl: record %s of decision %q: %w", kind, decision, err)
}

// close seals the observed capture once and reports a refused seal, a partial
// seal, an observation loss or a recorded write failure as a named error.
func (o *chainObserver) close(ctx context.Context) error {
	if o == nil || o.capture == nil {
		return nil
	}
	o.closeOnce.Do(func() {
		defer func() {
			if o.writer != nil {
				_ = o.writer.Close()
			}
			if o.rootLock != nil {
				_ = unlockCaptureRoot(o.rootLock)
				o.rootLock = nil
			}
		}()
		o.mu.Lock()
		var orphans []SnapshotRef
		for decID, entry := range o.fixedViews {
			if !o.decisions[decID] && entry.view.Snapshot.SnapshotID != "" {
				orphans = append(orphans, entry.view.Snapshot)
			}
			delete(o.fixedViews, decID)
		}
		o.fixedOrder = nil
		o.mu.Unlock()
		for _, ref := range orphans {
			o.capture.discardSnapshot(ref)
		}
		manifest, err := o.capture.Seal(ctx)
		writeErr := o.capture.WriteError()
		o.mu.Lock()
		o.sealed = manifest.Sealed
		o.partial = manifest.Partial
		losses := o.losses
		lastLoss := o.lastLoss
		if writeErr != nil || losses > 0 {
			o.sealed = false
			o.partial = true
		}
		o.mu.Unlock()
		if err != nil {
			o.closeErr = err
			return
		}
		if writeErr != nil {
			o.closeErr = fmt.Errorf("%w: %v", ErrCaptureSeal, writeErr)
			return
		}
		if !manifest.Sealed || manifest.Partial {
			o.closeErr = fmt.Errorf("%w: sealed=%t partial=%t reasons=%v", ErrCaptureSeal, manifest.Sealed, manifest.Partial, manifest.Reasons)
			return
		}
		if losses > 0 {
			o.closeErr = fmt.Errorf("%w: %d observation loss(es): %v", ErrCaptureSeal, losses, lastLoss)
			return
		}
	})
	return o.closeErr
}

func (o *chainObserver) diagnostics(ctx context.Context) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o == nil || o.capture == nil {
		return DiagnosticsSnapshot{}, nil
	}
	captureID := o.capture.CaptureID()
	snapshots := len(o.capture.SnapshotRefs())
	sinkLosses := o.capture.Ledger().WriteErrors
	writeErr := o.capture.WriteError()
	o.mu.Lock()
	losses := o.losses
	if sinkLosses > losses {
		losses = sinkLosses
	}
	lastLoss := ""
	if o.lastLoss != nil {
		lastLoss = o.lastLoss.Error()
	} else if writeErr != nil {
		lastLoss = writeErr.Error()
	}
	snap := DiagnosticsSnapshot{
		CaptureID:    captureID,
		OutputDir:    o.outputDir,
		Snapshots:    snapshots,
		Decisions:    o.decisionsCount,
		Observations: o.observationsCount,
		Losses:       losses,
		LastLoss:     lastLoss,
		Sealed:       o.sealed,
		Partial:      o.partial,
	}
	o.mu.Unlock()
	return snap, nil
}

type declaredToolAdapter struct {
	decl *trpctool.Declaration
}

func (a declaredToolAdapter) Declaration() *trpctool.Declaration {
	return a.decl
}

func buildObservedRequest(in plugin.RequestPayload) model.Request {
	messages := make([]model.Message, 0, len(in.Messages)+1)
	messages = append(messages, in.Messages...)
	if dynamic := joinObservedSystem(in.DynamicSystem); dynamic != "" {
		messages = append(messages, model.Message{Role: model.RoleSystem, Content: dynamic})
	}
	var tools map[string]trpctool.Tool
	if len(in.ToolDeclarations) > 0 {
		tools = make(map[string]trpctool.Tool, len(in.ToolDeclarations))
		for _, decl := range in.ToolDeclarations {
			if decl == nil || strings.TrimSpace(decl.Name) == "" {
				continue
			}
			tools[decl.Name] = declaredToolAdapter{decl: decl}
		}
	}
	return model.Request{
		GenerationConfig: in.Sampling,
		Messages:         messages,
		Tools:            tools,
		ToolOrder:        append([]string(nil), in.Tools...),
	}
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

func buildObservedModelView(in plugin.RequestPayload) ModelViewRef {
	modelName := strings.TrimSpace(in.Model)
	if modelName == "" {
		modelName = strings.TrimSpace(in.Meta["model"])
	}
	if modelName == "" {
		modelName = strings.TrimSpace(string(in.AgentID))
	}
	if modelName == "" {
		modelName = strings.TrimSpace(string(in.Address.AgentID))
	}
	if modelName == "" {
		modelName = "unknown"
	}
	return ModelViewRef{
		Model:         modelName,
		PromptVersion: strings.TrimSpace(in.Meta["prompt_version"]),
		VisibleTools:  unversionedMembers(in.Tools),
		VisibleSkills: unversionedMembers(splitCommaList(in.Meta["visible_skills"])),
	}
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

// decodeObservedEvent decodes either the canonical committed event envelope or
// a bare native message carried in a committed fact body.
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

// observedTool reports the tool call identity and name one tool action fact
// carries, reading the message first and the governance metadata beside it.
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

// observedInputEvents reads the ordered input fact identities one agent output
// carries in its metadata.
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
