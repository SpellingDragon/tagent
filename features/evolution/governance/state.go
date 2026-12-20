package governance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// stateVersion is the layout version of the governance consumer snapshot.
const stateVersion = 1

// maxAuditRecords bounds the audit records one scope keeps in its snapshot.
const maxAuditRecords = 512

// ErrCorruptState reports a governance snapshot payload this code cannot read.
var ErrCorruptState = errors.New("governance: corrupt state payload")

const (
	// MetaKeySubtype names the governance subtype entry of a governance fact.
	MetaKeySubtype = "subtype"
	// SubtypeDenial is the subtype of a refused call's governance record.
	SubtypeDenial = "denial"
	// SubtypeApproval is the subtype of a held call's governance record.
	SubtypeApproval = "approval"
	// SubtypeAudit is the subtype of a recorded execution's governance record.
	SubtypeAudit = "audit"
)

// DenialRecord is one governance audit record kept beside a ruling.
type DenialRecord struct {
	Subtype    string    `json:"subtype"`
	ToolName   string    `json:"tool"`
	Level      RiskLevel `json:"level"`
	RuleID     string    `json:"rule_id"`
	Reason     string    `json:"reason"`
	ArgsDigest string    `json:"args_digest,omitempty"`
	AgentName  string    `json:"agent,omitempty"`
	FactID     string    `json:"fact_id,omitempty"`
	Timestamp  int64     `json:"ts"`
}

type scopeState struct {
	budget *BudgetManager
	audits []DenialRecord
	seen   map[string]bool
}

type stateWire struct {
	Version int            `json:"version"`
	Budget  budgetSnapshot `json:"budget"`
	Audits  []DenialRecord `json:"audits"`
}

// Consumer is the standard stateful consumer of the governance module: per-scope
// budget windows and governance audit records, snapshotted as explicit JSON.
type Consumer struct {
	budgetCfg   *BudgetConfig
	rules       RiskRules
	defaultRisk RiskLevel
	clock       func() time.Time

	mu     sync.Mutex
	scopes map[event.Address]*scopeState
}

func newConsumer(cfg *BudgetConfig, clock func() time.Time) *Consumer {
	if clock == nil {
		clock = time.Now
	}
	var copied *BudgetConfig
	if cfg != nil {
		value := cfg.withDefaults()
		copied = &value
	}
	return &Consumer{
		budgetCfg: copied,
		clock:     clock,
		scopes:    map[event.Address]*scopeState{},
	}
}

// Name reports the consumer name the checkpoint coordinator keys it under.
func (c *Consumer) Name() string { return ModuleName }

func (c *Consumer) stateForLocked(scope event.Address) *scopeState {
	if c.scopes == nil {
		c.scopes = map[event.Address]*scopeState{}
	}
	state := c.scopes[scope]
	if state == nil {
		state = &scopeState{seen: map[string]bool{}}
		if c.budgetCfg != nil {
			state.budget = NewBudgetManager(*c.budgetCfg, WithBudgetClock(c.clock))
		}
		c.scopes[scope] = state
	}
	if state.seen == nil {
		state.seen = map[string]bool{}
	}
	return state
}

func (c *Consumer) canAdmit(scope event.Address, level RiskLevel) error {
	if c == nil || c.budgetCfg == nil || (level != RiskHigh && level != RiskMedium) {
		return nil
	}
	c.mu.Lock()
	state := c.scopes[scope]
	var budget *BudgetManager
	if state != nil {
		budget = state.budget
	}
	c.mu.Unlock()
	if budget == nil {
		return nil
	}
	return budget.Check(level)
}

func (c *Consumer) chargeBudget(scope event.Address, factID string, level RiskLevel) {
	if c == nil || c.budgetCfg == nil || (level != RiskHigh && level != RiskMedium) {
		return
	}
	c.mu.Lock()
	state := c.stateForLocked(scope)
	if factID != "" {
		if state.seen[factID] {
			c.mu.Unlock()
			return
		}
		state.seen[factID] = true
	}
	budget := state.budget
	c.mu.Unlock()
	if budget == nil {
		return
	}
	_ = budget.Admit(level)
}

func (c *Consumer) budgetUsage(scope event.Address, level RiskLevel) int64 {
	if c == nil || c.budgetCfg == nil {
		return 0
	}
	c.mu.Lock()
	state := c.stateForLocked(scope)
	budget := state.budget
	c.mu.Unlock()
	if budget == nil {
		return 0
	}
	return budget.Usage(level)
}

func (c *Consumer) appendAudit(scope event.Address, record DenialRecord) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.stateForLocked(scope)
	if record.FactID != "" {
		if state.seen[record.FactID] {
			return
		}
		state.seen[record.FactID] = true
	}
	state.audits = append(state.audits, record)
	if len(state.audits) > maxAuditRecords {
		state.audits = state.audits[len(state.audits)-maxAuditRecords:]
	}
}

// Records answers a copy of the audit records held for the scope, newest last.
func (c *Consumer) Records(scope event.Address) []DenialRecord {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.scopes[scope]
	if state == nil {
		return nil
	}
	return append([]DenialRecord(nil), state.audits...)
}

// BudgetUsage reports the admitted count of one grade in the scope window.
func (c *Consumer) BudgetUsage(ctx context.Context, scope event.Address, level RiskLevel) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return c.budgetUsage(scope, level), nil
}

func (c *Consumer) diagnosticsCounts() (scopes int, audits int, budgetEnabled bool) {
	if c == nil {
		return 0, 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	scopes = len(c.scopes)
	for _, state := range c.scopes {
		if state != nil {
			audits += len(state.audits)
		}
	}
	return scopes, audits, c.budgetCfg != nil
}

// Apply folds committed governance audits and deducts window budget on committed action commands.
func (c *Consumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	switch record.Type {
	case event.TypeGovernance:
		c.observe(scope, record)
	case event.TypeActionCommand:
		if level, ok := c.levelForCommand(record); ok {
			c.chargeBudget(scope, string(record.ID), level)
		}
	}
	return nil
}

func (c *Consumer) levelForCommand(record plugin.CommittedFact) (RiskLevel, bool) {
	rawLevel := record.Meta["governance.level"]
	if rawLevel == "" {
		rawLevel = record.Meta["level"]
	}
	if level, ok := parseStrictRiskLevel(rawLevel); ok {
		return level, true
	}
	tool := record.Meta["tool"]
	if tool == "" {
		tool = record.Meta["governance.tool"]
	}
	if tool == "" {
		return "", false
	}
	if rule, matched := c.rules.match(tool); matched {
		return rule.Level, true
	}
	if c.defaultRisk.Rank() != 0 {
		return c.defaultRisk, true
	}
	return "", false
}

func (c *Consumer) observe(scope event.Address, record plugin.CommittedFact) {
	if record.Type != event.TypeGovernance {
		return
	}
	rawLevel := record.Meta["level"]
	if rawLevel == "" {
		rawLevel = record.Meta["governance.level"]
	}
	level := parseRiskLevelValue(rawLevel)
	subtype := record.Meta[MetaKeySubtype]
	if subtype == "" {
		switch record.Meta["governance.verdict"] {
		case string(plugin.VerdictHold):
			subtype = SubtypeApproval
		case string(plugin.VerdictDeny):
			subtype = SubtypeDenial
		case string(plugin.VerdictAllow):
			subtype = SubtypeAudit
		default:
			subtype = SubtypeAudit
		}
	}
	tool := record.Meta["tool"]
	if tool == "" {
		tool = record.Meta["governance.tool"]
	}
	rule := record.Meta["rule_id"]
	if rule == "" {
		rule = record.Meta["governance.rule"]
	}
	reason := record.Meta["reason"]
	if reason == "" {
		reason = record.Meta["governance.reason"]
	}
	digest := record.Meta["args_digest"]
	agent := record.Meta["agent"]
	c.appendAudit(scope, DenialRecord{
		Subtype:    subtype,
		ToolName:   tool,
		Level:      level,
		RuleID:     rule,
		Reason:     reason,
		ArgsDigest: digest,
		AgentName:  agent,
		FactID:     string(record.ID),
		Timestamp:  record.Timestamp.UnixMilli(),
	})
}

// Snapshot states the scope budget window and audit records as explicit JSON.
func (c *Consumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c == nil {
		return json.Marshal(stateWire{Version: stateVersion, Budget: emptyBudgetSnapshot(), Audits: []DenialRecord{}})
	}
	c.mu.Lock()
	state := c.scopes[scope]
	var snap budgetSnapshot
	var audits []DenialRecord
	if state != nil {
		if state.budget != nil {
			snap = state.budget.snapshot()
		} else {
			snap = emptyBudgetSnapshot()
		}
		audits = append([]DenialRecord(nil), state.audits...)
	} else {
		snap = emptyBudgetSnapshot()
	}
	c.mu.Unlock()
	if audits == nil {
		audits = []DenialRecord{}
	}
	return json.Marshal(stateWire{Version: stateVersion, Budget: snap, Audits: audits})
}

func decodeStateWire(data []byte) (stateWire, error) {
	wire := stateWire{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return stateWire{}, fmt.Errorf("%w: %v", ErrCorruptState, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return stateWire{}, fmt.Errorf("%w: trailing data", ErrCorruptState)
	}
	if wire.Version != stateVersion {
		return stateWire{}, fmt.Errorf("%w: version %d, want %d", ErrCorruptState, wire.Version, stateVersion)
	}
	if wire.Budget.Buckets == nil {
		return stateWire{}, fmt.Errorf("%w: budget buckets missing", ErrCorruptState)
	}
	for i := range wire.Audits {
		record := &wire.Audits[i]
		if record.Level != "" && record.Level.Rank() == 0 {
			return stateWire{}, fmt.Errorf("%w: audit %d carries unknown level %q", ErrCorruptState, i, record.Level)
		}
		if record.Timestamp < 0 {
			return stateWire{}, fmt.Errorf("%w: audit %d carries negative timestamp", ErrCorruptState, i)
		}
	}
	return wire, nil
}

// Restore replaces the whole state of one scope with the stored payload. A
// corrupt payload is refused by name and leaves the prior state untouched.
func (c *Consumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	wire, err := decodeStateWire(data)
	if err != nil {
		return err
	}
	var restored *scopeState
	if c.budgetCfg != nil {
		budget := NewBudgetManager(*c.budgetCfg, WithBudgetClock(c.clock))
		if err := budget.restoreSnapshot(wire.Budget); err != nil {
			return fmt.Errorf("%w: %v", ErrCorruptState, err)
		}
		audits := append([]DenialRecord(nil), wire.Audits...)
		seen := map[string]bool{}
		for _, audit := range audits {
			if audit.FactID != "" {
				seen[audit.FactID] = true
			}
		}
		restored = &scopeState{budget: budget, audits: audits, seen: seen}
	} else {
		if err := validateBudgetSnapshot(wire.Budget, 0); err != nil {
			return fmt.Errorf("%w: %v", ErrCorruptState, err)
		}
		for _, counts := range wire.Budget.Buckets {
			for _, count := range counts {
				if count != 0 {
					return fmt.Errorf("%w: budget usage present beside no budget configuration", ErrCorruptState)
				}
			}
		}
		if wire.Budget.Epoch != 0 && wire.Budget.Epoch < 0 {
			return fmt.Errorf("%w: budget epoch invalid", ErrCorruptState)
		}
		audits := append([]DenialRecord(nil), wire.Audits...)
		seen := map[string]bool{}
		for _, audit := range audits {
			if audit.FactID != "" {
				seen[audit.FactID] = true
			}
		}
		restored = &scopeState{audits: audits, seen: seen}
	}
	c.mu.Lock()
	if c.scopes == nil {
		c.scopes = map[event.Address]*scopeState{}
	}
	c.scopes[scope] = restored
	c.mu.Unlock()
	return nil
}

func parseRiskLevelValue(s string) RiskLevel {
	level := RiskLevel(s)
	if level.Rank() == 0 {
		return RiskMedium
	}
	return level
}

func parseStrictRiskLevel(s string) (RiskLevel, bool) {
	level := RiskLevel(s)
	if level.Rank() == 0 {
		return "", false
	}
	return level, true
}
