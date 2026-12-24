package governance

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

// stateVersion is the layout version of the governance consumer snapshot.
const stateVersion = 1

// maxAuditRecords bounds the audit records one scope keeps in its snapshot.
const maxAuditRecords = 512

// maxSeenRecords bounds the fact identifiers one scope tracks for idempotency.
const maxSeenRecords = 4096

// defaultPendingAdmitTTL bounds how long an uncommitted pre-call budget
// reservation remains active before automatic reclamation.
const defaultPendingAdmitTTL = 2 * time.Minute

const (
	taskRecordFactType     = "tagent.task.fact"
	taskTransitionAdmitted = "admitted"
)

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

type pendingAdmit struct {
	callID string
	level  RiskLevel
	at     time.Time
}

type scopeState struct {
	budget    *BudgetManager
	audits    []DenialRecord
	seen      map[string]bool
	seenOrder []string
	seenHead  int
	pending   []pendingAdmit
}

func (s *scopeState) prunePending(now time.Time, ttl time.Duration) {
	if len(s.pending) == 0 {
		return
	}
	kept := s.pending[:0]
	for _, entry := range s.pending {
		if ttl > 0 && !now.IsZero() && !entry.at.IsZero() {
			if entry.at.After(now) || now.Sub(entry.at) >= ttl {
				continue
			}
		}
		kept = append(kept, entry)
	}
	s.pending = kept
}

func (s *scopeState) pendingCount(level RiskLevel) int64 {
	var count int64
	for _, entry := range s.pending {
		if entry.level == level {
			count++
		}
	}
	return count
}

func (s *scopeState) consumePending(callID string, level RiskLevel) bool {
	if callID != "" {
		for i, entry := range s.pending {
			if entry.callID == callID {
				s.pending = append(s.pending[:i], s.pending[i+1:]...)
				return true
			}
		}
		for i, entry := range s.pending {
			if entry.callID == "" && entry.level == level {
				s.pending = append(s.pending[:i], s.pending[i+1:]...)
				return true
			}
		}
		return false
	}
	for i, entry := range s.pending {
		if entry.level == level {
			s.pending = append(s.pending[:i], s.pending[i+1:]...)
			return true
		}
	}
	return false
}

func (s *scopeState) releasePendingByCallID(callID string) {
	if callID == "" || len(s.pending) == 0 {
		return
	}
	kept := s.pending[:0]
	for _, entry := range s.pending {
		if entry.callID == callID {
			continue
		}
		kept = append(kept, entry)
	}
	s.pending = kept
}

func (s *scopeState) hasSeen(id string) bool {
	if id == "" || s.seen == nil {
		return false
	}
	return s.seen[id]
}

func (s *scopeState) markSeen(factID string) bool {
	if factID == "" {
		return true
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	if s.seen[factID] {
		return false
	}
	if len(s.seenOrder) < maxSeenRecords {
		s.seenOrder = append(s.seenOrder, factID)
	} else {
		evicted := s.seenOrder[s.seenHead]
		delete(s.seen, evicted)
		s.seenOrder[s.seenHead] = factID
		s.seenHead = (s.seenHead + 1) % maxSeenRecords
	}
	s.seen[factID] = true
	return true
}

type taskFactWire struct {
	Transition string `json:"transition"`
	CallID     string `json:"call_id"`
	Tool       string `json:"tool"`
	Level      string `json:"level"`
	Spec       struct {
		CallID      string `json:"CallID"`
		CallIDSnake string `json:"call_id"`
		Tool        string `json:"tool"`
		Description string `json:"description"`
	} `json:"spec"`
}

type callIDBodyWire struct {
	CallID      string `json:"call_id"`
	CallIDCamel string `json:"CallID"`
	Spec        struct {
		CallID      string `json:"CallID"`
		CallIDSnake string `json:"call_id"`
	} `json:"spec"`
	Message struct {
		ToolID     string `json:"tool_id"`
		ToolCallID string `json:"tool_call_id"`
	} `json:"message"`
}

func extractCallID(record plugin.CommittedFact) string {
	for _, key := range []string{"governance.call_id", "call_id"} {
		if v := strings.TrimSpace(record.Meta[key]); v != "" {
			return v
		}
	}
	trimmed := bytes.TrimSpace(record.Body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var wire callIDBodyWire
	if err := json.Unmarshal(trimmed, &wire); err != nil {
		return ""
	}
	for _, candidate := range []string{
		wire.CallID,
		wire.CallIDCamel,
		wire.Spec.CallID,
		wire.Spec.CallIDSnake,
		wire.Message.ToolID,
		wire.Message.ToolCallID,
	} {
		if v := strings.TrimSpace(candidate); v != "" {
			return v
		}
	}
	return ""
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

func (c *Consumer) newScopeState() *scopeState {
	state := &scopeState{seen: map[string]bool{}}
	if c.budgetCfg != nil {
		state.budget = NewBudgetManager(*c.budgetCfg, WithBudgetClock(c.clock))
	}
	return state
}

func (c *Consumer) stateForLocked(scope event.Address) *scopeState {
	if c.scopes == nil {
		c.scopes = map[event.Address]*scopeState{}
	}
	state := c.scopes[scope]
	if state == nil {
		state = c.newScopeState()
		c.scopes[scope] = state
	}
	if state.seen == nil {
		state.seen = map[string]bool{}
	}
	return state
}

func (c *Consumer) pendingTTL() time.Duration {
	ttl := defaultPendingAdmitTTL
	if c != nil && c.budgetCfg != nil && c.budgetCfg.Window > 0 && c.budgetCfg.Window < ttl {
		ttl = c.budgetCfg.Window
	}
	return ttl
}

func (c *Consumer) checkAdmit(scope event.Address, level RiskLevel) error {
	if c == nil || c.budgetCfg == nil || (level != RiskHigh && level != RiskMedium) {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.stateForLocked(scope)
	if state.budget == nil {
		return nil
	}
	now := state.budget.Now()
	state.prunePending(now, c.pendingTTL())
	return state.budget.CheckWithPending(level, state.pendingCount(level))
}

func (c *Consumer) reserveAdmit(scope event.Address, callID string, level RiskLevel) error {
	if c == nil || c.budgetCfg == nil || (level != RiskHigh && level != RiskMedium) {
		return nil
	}
	callID = strings.TrimSpace(callID)
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.stateForLocked(scope)
	if state.budget == nil {
		return nil
	}
	now := state.budget.Now()
	state.prunePending(now, c.pendingTTL())
	if callID != "" {
		for i, entry := range state.pending {
			if entry.callID != callID {
				continue
			}
			if entry.level == level {
				state.pending[i].at = now
				return nil
			}
			state.pending = append(state.pending[:i], state.pending[i+1:]...)
			break
		}
	}
	if err := state.budget.CheckWithPending(level, state.pendingCount(level)); err != nil {
		return err
	}
	state.pending = append(state.pending, pendingAdmit{
		callID: callID,
		level:  level,
		at:     now,
	})
	return nil
}

func (c *Consumer) releasePending(scope event.Address, callID string) {
	if c == nil || callID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.scopes[scope]
	if state == nil {
		return
	}
	state.releasePendingByCallID(callID)
}

func (c *Consumer) chargeBudgetAt(scope event.Address, factID, callID string, level RiskLevel, at time.Time) {
	if c == nil || c.budgetCfg == nil || (level != RiskHigh && level != RiskMedium) {
		return
	}
	callID = strings.TrimSpace(callID)
	callKey := ""
	if callID != "" {
		callKey = "call:" + callID
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.stateForLocked(scope)
	if state.hasSeen(factID) || state.hasSeen(callKey) {
		if callID != "" {
			state.releasePendingByCallID(callID)
		}
		return
	}
	state.markSeen(factID)
	if callKey != "" {
		state.markSeen(callKey)
	}
	budget := state.budget
	if budget == nil {
		return
	}
	now := budget.Now()
	state.prunePending(now, c.pendingTTL())
	hadPending := state.consumePending(callID, level)
	effectiveAt := at
	switch {
	case effectiveAt.IsZero():
		effectiveAt = now
	case effectiveAt.Before(now.Add(-budget.cfg.Window)) && hadPending:
		effectiveAt = now
	}
	_ = budget.AdmitAt(level, effectiveAt)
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
	if !state.markSeen(record.FactID) {
		return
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

// Apply folds committed governance audits and deducts window budget on committed action commands and admitted task facts.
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
			c.chargeBudgetAt(scope, string(record.ID), extractCallID(record), level, record.Timestamp)
		}
	case taskRecordFactType:
		if level, ok := c.levelForTaskFact(record); ok {
			c.chargeBudgetAt(scope, string(record.ID), extractCallID(record), level, record.Timestamp)
		}
	}
	return nil
}

func (c *Consumer) levelForTaskFact(record plugin.CommittedFact) (RiskLevel, bool) {
	var (
		wire        taskFactWire
		bodyDecoded bool
	)
	decodeBody := func() {
		if bodyDecoded || len(bytes.TrimSpace(record.Body)) == 0 {
			return
		}
		bodyDecoded = true
		_ = json.Unmarshal(record.Body, &wire)
	}

	transition := strings.TrimSpace(record.Meta["transition"])
	if transition == "" {
		decodeBody()
		transition = strings.TrimSpace(wire.Transition)
	}
	if transition != taskTransitionAdmitted {
		return "", false
	}

	rawLevel := strings.TrimSpace(record.Meta["governance.level"])
	if rawLevel == "" {
		rawLevel = strings.TrimSpace(record.Meta["level"])
	}
	if level, ok := parseStrictRiskLevel(rawLevel); ok {
		return level, true
	}

	tool := strings.TrimSpace(record.Meta["tool"])
	if tool == "" {
		tool = strings.TrimSpace(record.Meta["governance.tool"])
	}
	if tool == "" {
		decodeBody()
		if level, ok := parseStrictRiskLevel(strings.TrimSpace(wire.Level)); ok {
			return level, true
		}
		tool = strings.TrimSpace(wire.Tool)
		if tool == "" {
			tool = strings.TrimSpace(wire.Spec.Tool)
		}
		if tool == "" {
			tool = strings.TrimSpace(wire.Spec.Description)
		}
	}
	if tool != "" {
		if rule, matched := c.rules.match(tool); matched {
			return rule.Level, true
		}
	}
	if c.defaultRisk.Rank() != 0 {
		return c.defaultRisk, true
	}
	return "", false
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
	if subtype == SubtypeDenial || subtype == SubtypeApproval {
		if callID := extractCallID(record); callID != "" {
			c.releasePending(scope, callID)
		}
	}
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
	if c == nil || scope.IsZero() {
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

// Restore replaces the whole state of one scope with the stored payload. An
// explicit empty object resets a session scope cleanly while leaving the zero
// scope isolated; a corrupt payload is refused by name and leaves prior state
// untouched.
func (c *Consumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("{}")) {
		if scope.IsZero() {
			return nil
		}
		if !scope.IsComplete() {
			return fmt.Errorf("%w: incomplete scope %v", ErrCorruptState, scope)
		}
		c.mu.Lock()
		if c.scopes == nil {
			c.scopes = map[event.Address]*scopeState{}
		}
		c.scopes[scope] = c.newScopeState()
		c.mu.Unlock()
		return nil
	}
	wire, err := decodeStateWire(trimmed)
	if err != nil {
		return err
	}
	if scope.IsZero() {
		if err := validateBudgetSnapshot(wire.Budget, 0); err != nil {
			return fmt.Errorf("%w: %v", ErrCorruptState, err)
		}
		if len(wire.Audits) > 0 {
			return fmt.Errorf("%w: zero scope carries audit records", ErrCorruptState)
		}
		for _, counts := range wire.Budget.Buckets {
			for _, count := range counts {
				if count != 0 {
					return fmt.Errorf("%w: zero scope carries budget usage", ErrCorruptState)
				}
			}
		}
		return nil
	}
	var restored *scopeState
	if c.budgetCfg != nil {
		budget := NewBudgetManager(*c.budgetCfg, WithBudgetClock(c.clock))
		if err := budget.restoreSnapshot(wire.Budget); err != nil {
			return fmt.Errorf("%w: %v", ErrCorruptState, err)
		}
		audits := append([]DenialRecord(nil), wire.Audits...)
		restored = &scopeState{budget: budget, audits: audits, seen: map[string]bool{}}
		for _, audit := range audits {
			restored.markSeen(audit.FactID)
		}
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
		audits := append([]DenialRecord(nil), wire.Audits...)
		restored = &scopeState{audits: audits, seen: map[string]bool{}}
		for _, audit := range audits {
			restored.markSeen(audit.FactID)
		}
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
