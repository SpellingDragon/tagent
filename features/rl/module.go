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
	"sync"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// ModuleName is the stable module name the RL observation module registers
// under in the plugin registry.
const ModuleName = "rl"

// CaptureMetaKey names the optional ModuleEnv.Meta entry a host uses to hand
// the RL module an already-open *TrajectoryCapture, so the module's fact
// observer and the host's capture port write into one trajectory account. A
// host that omits the entry lets the module open its own capture under the
// module parameters.
const CaptureMetaKey = "rl.capture"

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
	// OutputDir is the directory the capture writes its records under. It is
	// required when the host injects no capture through CaptureMetaKey, and
	// defaults to filepath.Join(env.WorkDir, "rl") when WorkDir is stated.
	OutputDir string
	// CaptureID names the capture account the module opens; empty derives a
	// name from the module environment agent.
	CaptureID string
	// SwapDir is the directory evicted request snapshots swap out to; empty
	// keeps fixed snapshots resident.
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
// resolves the capture account (the host-injected one when env.Meta names it,
// otherwise the one opened under OutputDir) and answers the observation bundle.
func buildModule(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	decoded, err := DecodeModuleParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	capture, err := resolveModuleCapture(env, decoded)
	if err != nil {
		return plugin.Bundle{}, err
	}
	observer := newChainObserver(capture)
	return plugin.Bundle{
		Name:          ModuleName,
		FactObservers: []plugin.FactObserver{observer.observe},
		Close:         observer.close,
	}, nil
}

// resolveModuleCapture answers the trajectory capture the module observes
// through: the capture the host injected through CaptureMetaKey, or a new
// capture opened under the decoded output directory.
func resolveModuleCapture(env plugin.ModuleEnv, decoded ModuleParams) (*TrajectoryCapture, error) {
	if env.Meta != nil {
		if raw, provided := env.Meta[CaptureMetaKey]; provided {
			capture, ok := raw.(*TrajectoryCapture)
			if !ok || capture == nil {
				return nil, fmt.Errorf("%w: %s must be a non-nil *TrajectoryCapture", ErrModuleParams, CaptureMetaKey)
			}
			if decoded.CaptureID != "" && decoded.CaptureID != capture.CaptureID() {
				return nil, fmt.Errorf("%w: capture_id %q does not match the injected capture %q", ErrModuleParams, decoded.CaptureID, capture.CaptureID())
			}
			return capture, nil
		}
	}
	dir := decoded.OutputDir
	if dir == "" && env.WorkDir != "" {
		dir = filepath.Join(env.WorkDir, "rl")
	}
	if dir == "" {
		return nil, fmt.Errorf("%w: output_dir is required when no capture is injected", ErrModuleParams)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("%w: create %s: %v", ErrModuleOpen, dir, err)
	}
	captureID := decoded.CaptureID
	if captureID == "" {
		if env.AgentID != "" {
			captureID = ModuleName + ":" + string(env.AgentID)
		} else {
			captureID = ModuleName
		}
	}
	writer, err := NewFileCaptureWriter(dir, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: open the writer under %s: %v", ErrModuleOpen, dir, err)
	}
	sink, err := NewCaptureSink(captureID, SinkConfig{
		MaxRecordBytes: decoded.MaxRecordBytes,
		MaxInFlight:    decoded.MaxInFlight,
		MaxBytes:       decoded.MaxBytes,
	}, writer)
	if err != nil {
		return nil, fmt.Errorf("%w: open the sink under %s: %v", ErrModuleOpen, dir, err)
	}
	capture, err := NewTrajectoryCaptureWithBudget(captureID, sink, SnapshotPolicy{}, CaptureBudget{SwapDir: decoded.SwapDir})
	if err != nil {
		return nil, fmt.Errorf("%w: open the capture under %s: %v", ErrModuleOpen, dir, err)
	}
	return capture, nil
}

// chainObserver records the committed chain facts one module observes through
// the standard post-commit FactObserver pass: each decision is recorded once, and
// every decision-scoped fact lands as a chain observation carrying its real
// decision identity, prompt version, agent and session identities and tool order.
type chainObserver struct {
	capture *TrajectoryCapture

	mu        sync.Mutex
	toolOrder int
	decisions map[event.DecisionID]bool
	losses    int64
	lastLoss  error
}

// newChainObserver returns the observer over one capture account.
func newChainObserver(capture *TrajectoryCapture) *chainObserver {
	return &chainObserver{capture: capture, decisions: map[event.DecisionID]bool{}}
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
	message := decodeObservedMessage(observation.Record.Body)
	toolAction := observation.Record.Type == event.TypeActionCommand || observation.Record.Type == event.TypeGovernance
	toolName, callID := observedTool(message, observation, toolAction)
	order, first := o.advance(observation.DecisionID, observation.ToolOrder, toolAction)
	var errs []error
	if first {
		record := DecisionRecord{
			Schema:      SchemaCurrent,
			ID:          observation.DecisionID,
			InputEvents: observedInputEvents(observation.Record),
			ModelView:   ModelViewRef{PromptVersion: observation.PromptVersion},
			Timestamp:   observation.Record.Timestamp,
		}
		if err := o.capture.RecordDecision(ctx, record); err != nil {
			errs = append(errs, o.noteLoss("decision", observation.DecisionID, err))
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
	}
	return errors.Join(errs...)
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

// close seals the observed capture and reports a refused seal, a partial seal
// or a recorded write failure as a named error.
func (o *chainObserver) close(ctx context.Context) error {
	if o == nil || o.capture == nil {
		return nil
	}
	manifest, err := o.capture.Seal(ctx)
	if err != nil {
		return err
	}
	if writeErr := o.capture.WriteError(); writeErr != nil {
		return fmt.Errorf("%w: %v", ErrCaptureSeal, writeErr)
	}
	if !manifest.Sealed || manifest.Partial {
		return fmt.Errorf("%w: sealed=%t partial=%t reasons=%v", ErrCaptureSeal, manifest.Sealed, manifest.Partial, manifest.Reasons)
	}
	return nil
}

// decodeObservedMessage decodes the native message a committed fact carries; an
// empty or non-object body answers the zero message.
func decodeObservedMessage(body []byte) model.Message {
	if len(body) == 0 {
		return model.Message{}
	}
	var message model.Message
	if err := json.Unmarshal(body, &message); err != nil {
		return model.Message{}
	}
	return message
}

// observedTool reports the tool call identity and name one tool action fact
// carries, reading the message first and the governance metadata beside it.
func observedTool(message model.Message, observation plugin.FactObservation, toolAction bool) (string, string) {
	if !toolAction {
		return "", ""
	}
	name := message.ToolName
	callID := message.ToolID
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
	raw := record.Meta[event.MetaKeyInputEvents]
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
