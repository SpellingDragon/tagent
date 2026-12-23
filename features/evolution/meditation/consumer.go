package meditation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// ModuleName is the registered module name of the meditation module.
const ModuleName = "meditation"

// MetaKeyWatermark names the RFC3339Nano candidate watermark timestamp carried
// on reflection wake metadata and committed reflection output facts.
const MetaKeyWatermark = "meditation.watermark"

const stateVersion = 1

// ErrCorruptState reports a meditation state payload this code cannot read.
var ErrCorruptState = errors.New("meditation: corrupt state payload")

// State is the recoverable state of one meditation scope: its execution watermark and energy charge.
type State struct {
	Version   int         `json:"version"`
	Watermark time.Time   `json:"watermark"`
	Energy    EnergyState `json:"energy"`
}

func emptyState() State {
	return State{
		Version: stateVersion,
		Energy:  EnergyState{Charged: []string{}},
	}
}

func (s State) clone() State {
	out := s
	out.Energy = s.Energy.clone()
	return out
}

type scopeState struct {
	state    State
	poisoned error
}

// Consumer is the standard stateful consumer of the meditation module.
type Consumer struct {
	mu             sync.Mutex
	reflectionAddr event.Address
	scopes         map[event.Address]*scopeState
}

// NewConsumer answers an empty meditation consumer.
func NewConsumer() *Consumer {
	return &Consumer{scopes: map[event.Address]*scopeState{}}
}

func newScopedConsumer(reflectionAddr event.Address) *Consumer {
	return &Consumer{
		reflectionAddr: reflectionAddr,
		scopes:         map[event.Address]*scopeState{},
	}
}

func (c *Consumer) isReflectionOutputLocked(scope event.Address, record plugin.CommittedFact) bool {
	if record.Type != event.TypeAgentOutput {
		return false
	}
	if c.reflectionAddr.IsComplete() {
		return scope == c.reflectionAddr
	}
	return record.Meta[event.MetaKeyTriggerSource] == LineageReflection || strings.TrimSpace(record.Meta[MetaKeyWatermark]) != ""
}

// Name reports the consumer name the checkpoint coordinator keys it under.
func (c *Consumer) Name() string { return ModuleName }

func (c *Consumer) stateForLocked(scope event.Address) *scopeState {
	if c.scopes == nil {
		c.scopes = map[event.Address]*scopeState{}
	}
	st := c.scopes[scope]
	if st == nil {
		st = &scopeState{state: emptyState()}
		c.scopes[scope] = st
	}
	if st.poisoned == nil && st.state.Version == 0 {
		st.state = emptyState()
	}
	return st
}

// Apply folds one committed fact into the scope watermark and energy charge.
func (c *Consumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil || scope.IsZero() {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	targetScope := scope
	if c.reflectionAddr.IsComplete() && scope.AgentID == c.reflectionAddr.AgentID {
		targetScope = c.reflectionAddr
	}
	st := c.stateForLocked(targetScope)
	if st.poisoned != nil {
		return fmt.Errorf("%w: %v", ErrCorruptState, st.poisoned)
	}
	if c.isReflectionOutputLocked(scope, record) {
		terminal := strings.TrimSpace(record.Meta["terminal"])
		if terminal != "" && terminal != "completed" {
			if !record.Timestamp.IsZero() && (st.state.Energy.LastActiveAt.IsZero() || record.Timestamp.After(st.state.Energy.LastActiveAt)) {
				st.state.Energy.LastActiveAt = record.Timestamp
			}
			return nil
		}
		wm := record.Timestamp
		if raw := strings.TrimSpace(record.Meta[MetaKeyWatermark]); raw != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				wm = parsed
			}
		}
		if !wm.IsZero() && !st.state.Watermark.IsZero() && wm.Before(st.state.Watermark) {
			return nil
		}
		if wm.After(st.state.Watermark) {
			st.state.Watermark = wm
		}
		st.state.Energy.Charges = 0
		st.state.Energy.WindowStart = time.Time{}
		st.state.Energy.Charged = []string{}
		st.state.Energy.LastRequest = false
		if rule := strings.TrimSpace(record.Meta[MetaKeyActivationRule]); rule != "" {
			st.state.Energy.LastRule = rule
		}
		activeAt := record.Timestamp
		if activeAt.IsZero() {
			activeAt = wm
		}
		if !activeAt.IsZero() && (st.state.Energy.LastActiveAt.IsZero() || activeAt.After(st.state.Energy.LastActiveAt)) {
			st.state.Energy.LastActiveAt = activeAt
		}
		return nil
	}
	if record.Meta[event.MetaKeyDeliverySilent] == "1" {
		return nil
	}
	stamp := record.Meta[event.MetaKeyTriggerSource]
	if SelfManagedLineage(stamp) {
		return nil
	}
	if !st.state.Watermark.IsZero() && !record.Timestamp.IsZero() && !record.Timestamp.After(st.state.Watermark) {
		return nil
	}
	key := string(record.ID)
	for _, charged := range st.state.Energy.Charged {
		if key != "" && charged == key {
			return nil
		}
	}
	if st.state.Energy.Charges == 0 {
		st.state.Energy.WindowStart = record.Timestamp
	}
	st.state.Energy.Charges++
	st.state.Energy.LastChargeAt = record.Timestamp
	st.state.Energy.LastSource = key
	st.state.Energy.LastLineage = stamp
	st.state.Energy.LastRequest = record.Meta[MetaKeyActivationRequest] != ""
	if key != "" {
		st.state.Energy.Charged = append(st.state.Energy.Charged, key)
		if len(st.state.Energy.Charged) > energyWindowLimit {
			st.state.Energy.Charged = st.state.Energy.Charged[len(st.state.Energy.Charged)-energyWindowLimit:]
		}
	}
	return nil
}

// State answers a copy of the restored state of one scope.
func (c *Consumer) State(scope event.Address) (State, error) {
	if c == nil {
		return emptyState(), nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.scopes[scope]
	if st == nil {
		return emptyState(), nil
	}
	if st.poisoned != nil {
		return State{}, fmt.Errorf("%w: %v", ErrCorruptState, st.poisoned)
	}
	return st.state.clone(), nil
}

// Watermark answers the execution watermark of one scope.
func (c *Consumer) Watermark(scope event.Address) (Watermark, error) {
	state, err := c.State(scope)
	if err != nil {
		return Watermark{}, err
	}
	return Watermark{Moment: state.Watermark}, nil
}

// AdvanceWatermark moves the watermark of one scope to the moment a consumed
// reflection turn was injected at and leaves it unmoved when not later.
func (c *Consumer) AdvanceWatermark(ctx context.Context, scope event.Address, moment time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.stateForLocked(scope)
	if st.poisoned != nil {
		return fmt.Errorf("%w: %v", ErrCorruptState, st.poisoned)
	}
	if !moment.After(st.state.Watermark) {
		return nil
	}
	st.state.Watermark = moment
	return nil
}

// Snapshot states the scope watermark and energy charge as explicit JSON.
func (c *Consumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := emptyState()
	if scope.IsZero() {
		return json.Marshal(state)
	}
	if c != nil {
		c.mu.Lock()
		st := c.scopes[scope]
		if st != nil {
			if st.poisoned != nil {
				c.mu.Unlock()
				return nil, fmt.Errorf("%w: %v", ErrCorruptState, st.poisoned)
			}
			state = st.state.clone()
		}
		c.mu.Unlock()
	}
	state.Version = stateVersion
	if state.Energy.Charged == nil {
		state.Energy.Charged = []string{}
	}
	return json.Marshal(state)
}

func decodeState(data []byte) (State, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return State{}, fmt.Errorf("%w: empty state payload", ErrCorruptState)
	}
	state := State{}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return State{}, fmt.Errorf("%w: %v", ErrCorruptState, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return State{}, fmt.Errorf("%w: trailing data", ErrCorruptState)
	}
	if state.Version != stateVersion {
		return State{}, fmt.Errorf("%w: version %d, want %d", ErrCorruptState, state.Version, stateVersion)
	}
	if state.Energy.Charges < 0 {
		return State{}, fmt.Errorf("%w: negative charge %d", ErrCorruptState, state.Energy.Charges)
	}
	if len(state.Energy.Charged) > energyWindowLimit {
		return State{}, fmt.Errorf("%w: charge set carries %d entries", ErrCorruptState, len(state.Energy.Charged))
	}
	if state.Energy.Charged == nil {
		state.Energy.Charged = []string{}
	}
	return state, nil
}

// Restore replaces the whole state of one scope with the stored payload. An
// explicit empty object resets the scope cleanly for replay from sequence one,
// while any other corrupt payload is refused by name and closes the gate.
func (c *Consumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	isEmptyReset := bytes.Equal(bytes.TrimSpace(data), []byte("{}"))
	if scope.IsZero() {
		if isEmptyReset {
			return nil
		}
		_, err := decodeState(data)
		return err
	}
	if isEmptyReset {
		c.mu.Lock()
		if c.scopes == nil {
			c.scopes = map[event.Address]*scopeState{}
		}
		c.scopes[scope] = &scopeState{state: emptyState()}
		c.mu.Unlock()
		return nil
	}
	state, err := decodeState(data)
	if err != nil {
		c.mu.Lock()
		st := c.stateForLocked(scope)
		st.poisoned = err
		c.mu.Unlock()
		return err
	}
	c.mu.Lock()
	if c.scopes == nil {
		c.scopes = map[event.Address]*scopeState{}
	}
	c.scopes[scope] = &scopeState{state: state.clone()}
	c.mu.Unlock()
	return nil
}

type scopeGate struct {
	consumer *Consumer
	scope    event.Address
}

// Gate answers the WatermarkGate and energy store bound to one scope.
func (c *Consumer) Gate(scope event.Address) WatermarkGate {
	return &scopeGate{consumer: c, scope: scope}
}

func (g *scopeGate) Current(ctx context.Context) (Watermark, error) {
	if err := ctx.Err(); err != nil {
		return Watermark{}, err
	}
	return g.consumer.Watermark(g.scope)
}

func (g *scopeGate) Advance(ctx context.Context, moment time.Time) error {
	return g.consumer.AdvanceWatermark(ctx, g.scope, moment)
}

func (g *scopeGate) LoadEnergy() (EnergyState, error) {
	state, err := g.consumer.State(g.scope)
	if err != nil {
		return EnergyState{}, err
	}
	return state.Energy.clone(), nil
}

func (g *scopeGate) SaveEnergy(energy EnergyState) error {
	if g.consumer == nil {
		return nil
	}
	g.consumer.mu.Lock()
	defer g.consumer.mu.Unlock()
	st := g.consumer.stateForLocked(g.scope)
	if st.poisoned != nil {
		return fmt.Errorf("%w: %v", ErrCorruptState, st.poisoned)
	}
	st.state.Energy = energy.clone()
	return nil
}
