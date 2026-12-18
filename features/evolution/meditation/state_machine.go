// The meditation trigger is a self-sustaining state machine: external facts
// charge it, one rule discharges it, and the discharge is a real external_input
// fact whose metadata carries the complete cause. Activation resets the charge,
// and self-managed traffic never charges it.
package meditation

import (
	"strconv"
	"sync"
	"time"
)

// MetaKeyActivationRule and the other activation meta keys name the cause the
// existing external_input fact carries.
const (
	MetaKeyActivationRule          = "activation.rule"
	MetaKeyActivationWindowStart   = "activation.window_start"
	MetaKeyActivationWindowEnd     = "activation.window_end"
	MetaKeyActivationSource        = "activation.source"
	MetaKeyActivationSourceLineage = "activation.source_lineage"
	MetaKeyActivationCharges       = "activation.charges"
	MetaKeyActivationRequest       = "activation.request"
)

// activationRule is the internal transfer the state machine took.
type activationRule string

const (
	ruleNovelty         activationRule = "novelty"
	ruleQuietWindow     activationRule = "quiet-window"
	ruleExternalRequest activationRule = "external-request"
)

// energyWindowLimit bounds the dedupe set one open window keeps.
const energyWindowLimit = 256

// EnergyState is the persisted charge of one reflection loop.
type EnergyState struct {
	Charges      int       `json:"charges"`
	WindowStart  time.Time `json:"window_start"`
	LastChargeAt time.Time `json:"last_charge_at"`
	LastSource   string    `json:"last_source"`
	LastLineage  string    `json:"last_lineage"`
	LastRule     string    `json:"last_rule"`
	LastActiveAt time.Time `json:"last_active_at"`
	LastRequest  bool      `json:"last_request"`
	Charged      []string  `json:"charged"`
}

func (e EnergyState) clone() EnergyState {
	out := e
	out.Charged = append([]string(nil), e.Charged...)
	if out.Charged == nil {
		out.Charged = []string{}
	}
	return out
}

// energyStore is the persistence face the state machine transfers charge through.
type energyStore interface {
	LoadEnergy() (EnergyState, error)
	SaveEnergy(EnergyState) error
}

// activation is one discharge of the state machine.
type activation struct {
	Rule        activationRule
	WindowStart time.Time
	WindowEnd   time.Time
	Source      string
	Lineage     string
	Charges     int
}

type stateMachine struct {
	mu    sync.Mutex
	store energyStore
	state EnergyState
}

func newStateMachine(gate WatermarkGate) *stateMachine {
	machine := &stateMachine{state: EnergyState{Charged: []string{}}}
	if store, ok := gate.(energyStore); ok && store != nil {
		machine.store = store
		if record, err := store.LoadEnergy(); err == nil {
			machine.state = record.clone()
		}
	}
	return machine
}

func (m *stateMachine) charge(fact ScannedFact) bool {
	if m == nil {
		return false
	}
	if SelfManagedLineage(fact.Attribution.Lineage) {
		return false
	}
	key := string(fact.Identity.Key)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, charged := range m.state.Charged {
		if key != "" && charged == key {
			return false
		}
	}
	if m.state.Charges == 0 {
		m.state.WindowStart = fact.Content.Timestamp
	}
	m.state.Charges++
	m.state.LastChargeAt = fact.Content.Timestamp
	m.state.LastSource = key
	m.state.LastLineage = fact.Attribution.Lineage
	m.state.LastRequest = fact.request
	if key != "" {
		m.state.Charged = append(m.state.Charged, key)
		if len(m.state.Charged) > energyWindowLimit {
			m.state.Charged = m.state.Charged[len(m.state.Charged)-energyWindowLimit:]
		}
	}
	m.persistLocked()
	return true
}

func (m *stateMachine) evaluate(now time.Time, quiet time.Duration) (activation, bool) {
	if m == nil {
		return activation{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Charges == 0 {
		return activation{}, false
	}
	rule := ruleNovelty
	if m.state.LastRequest {
		rule = ruleExternalRequest
	} else if quiet > 0 && !m.state.LastChargeAt.IsZero() && now.Sub(m.state.LastChargeAt) >= quiet {
		rule = ruleQuietWindow
	}
	return activation{
		Rule:        rule,
		WindowStart: m.state.WindowStart,
		WindowEnd:   now,
		Source:      m.state.LastSource,
		Lineage:     m.state.LastLineage,
		Charges:     m.state.Charges,
	}, true
}

func (m *stateMachine) reset(a activation) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Charges = 0
	m.state.WindowStart = time.Time{}
	m.state.Charged = []string{}
	m.state.LastRule = string(a.Rule)
	m.state.LastActiveAt = a.WindowEnd
	m.persistLocked()
}

func (m *stateMachine) snapshot() EnergyState {
	if m == nil {
		return EnergyState{Charged: []string{}}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.clone()
}

func (m *stateMachine) syncFromStore() {
	if m == nil || m.store == nil {
		return
	}
	record, err := m.store.LoadEnergy()
	if err != nil {
		return
	}
	m.mu.Lock()
	m.state = record.clone()
	m.mu.Unlock()
}

func (m *stateMachine) persistLocked() {
	if m.store == nil {
		return
	}
	_ = m.store.SaveEnergy(m.state.clone())
}

func activationMeta(a activation) map[string]string {
	start := a.WindowStart
	if start.IsZero() {
		start = a.WindowEnd
	}
	return map[string]string{
		MetaKeyActivationRule:          string(a.Rule),
		MetaKeyActivationWindowStart:   start.UTC().Format(time.RFC3339Nano),
		MetaKeyActivationWindowEnd:     a.WindowEnd.UTC().Format(time.RFC3339Nano),
		MetaKeyActivationSource:        a.Source,
		MetaKeyActivationSourceLineage: a.Lineage,
		MetaKeyActivationCharges:       strconv.Itoa(a.Charges),
	}
}
