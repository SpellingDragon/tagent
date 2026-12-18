package governance

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

const (
	// budgetGateReason is the correction material a budget refusal carries.
	budgetGateReason = "the operation budget for this window is exhausted — retry later or lower the risk"
	// criticalGateReason is the correction material a critical refusal carries.
	criticalGateReason = "critical risk rule matched — the call was refused before execution"
)

// PolicyConfig configures one governance policy.
type PolicyConfig struct {
	// RiskRules is the declared risk table.
	RiskRules []ToolRiskRule
	// Budget optionally enables the per-scope budget window.
	Budget *BudgetConfig
	// DefaultRisk is the grade used when no rule matches; empty reads RiskMedium.
	DefaultRisk RiskLevel
	// AgentName is the agent identity stamped on audit records.
	AgentName string
	// Clock overrides the wall clock for budget windows.
	Clock func() time.Time
}

// Policy is the pre-execution call policy of the governance module: it grades,
// audits and rules each call through the standard Verdict vocabulary.
type Policy struct {
	rules       RiskRules
	defaultRisk RiskLevel
	agentName   string
	clock       func() time.Time
	consumer    *Consumer
}

// NewPolicy validates the configuration and builds one governance policy.
func NewPolicy(cfg PolicyConfig) (*Policy, error) {
	rules := append(RiskRules(nil), cfg.RiskRules...)
	if err := rules.validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidParams, err)
	}
	defaultRisk := cfg.DefaultRisk
	if defaultRisk == "" {
		defaultRisk = RiskMedium
	}
	if defaultRisk.Rank() == 0 {
		return nil, fmt.Errorf("%w: unknown default risk grade %q", ErrInvalidParams, cfg.DefaultRisk)
	}
	var budgetCfg *BudgetConfig
	if cfg.Budget != nil {
		if cfg.Budget.Window < 0 || cfg.Budget.BucketCount < 0 || cfg.Budget.MaxHighRisk < 0 || cfg.Budget.MaxMediumRisk < 0 {
			return nil, fmt.Errorf("%w: budget fields cannot be negative", ErrInvalidParams)
		}
		value := *cfg.Budget
		budgetCfg = &value
	}
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	return &Policy{
		rules:       rules,
		defaultRisk: defaultRisk,
		agentName:   strings.TrimSpace(cfg.AgentName),
		clock:       clock,
		consumer:    newConsumer(budgetCfg, clock),
	}, nil
}

// Name reports the policy identity.
func (p *Policy) Name() string { return ModuleName }

// Consumer answers the governance stateful consumer the bundle carries.
func (p *Policy) Consumer() *Consumer {
	if p == nil {
		return nil
	}
	return p.consumer
}

// CallHook answers the standard PreHook[CallPayload] face of the policy.
func (p *Policy) CallHook() plugin.CallHook {
	return func(ctx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		return p.PreCall(ctx, in)
	}
}

// PreCall grades and rules one tool call before its side effect.
func (p *Policy) PreCall(ctx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
	if err := ctx.Err(); err != nil {
		return in, plugin.Deny(err.Error(), "governance.error"), err
	}
	if p == nil {
		return in, plugin.Allow(), nil
	}
	rule, matched := p.rules.match(in.ToolName)
	level := p.defaultRisk
	if matched {
		level = rule.Level
	}
	if override, ok := parseStrictRiskLevel(strings.TrimSpace(in.Meta["risk"])); ok {
		level = override
	}
	ruleID := ""
	reason := ""
	action := ""
	if matched {
		ruleID = ruleIDOf(rule)
		reason = rule.Reason
		action = normalizeAction(rule.Action)
	}
	scope := in.Address
	annotated := withGovernanceMeta(in, level, ruleID, action)

	if level == RiskCritical {
		if action == "hold" {
			if reason == "" {
				reason = criticalGateReason
			}
			p.record(scope, SubtypeApproval, in, level, ruleID, reason)
			return withHoldRequestMeta(annotated, reason, ruleID, level), plugin.Allow(), nil
		}
		if action == "allow" || action == "audit" || action == "record" || action == "warn" {
			action = "deny"
		}
		if reason == "" {
			reason = criticalGateReason
		}
		p.record(scope, SubtypeDenial, in, level, ruleID, reason)
		return annotated, plugin.Deny(reason, ruleID), nil
	}

	if action == "deny" {
		if reason == "" {
			reason = "risk rule refused the call"
		}
		p.record(scope, SubtypeDenial, in, level, ruleID, reason)
		return annotated, plugin.Deny(reason, ruleID), nil
	}
	if action == "hold" {
		if reason == "" {
			reason = "risk rule held the call for approval"
		}
		p.record(scope, SubtypeApproval, in, level, ruleID, reason)
		return withHoldRequestMeta(annotated, reason, ruleID, level), plugin.Allow(), nil
	}

	if (level == RiskHigh || level == RiskMedium) && p.consumer != nil {
		if err := p.consumer.admit(scope, level); err != nil {
			p.record(scope, SubtypeDenial, in, level, ruleID, budgetGateReason)
			return annotated, plugin.Deny(budgetGateReason, ruleID), nil
		}
	}

	audit := false
	switch action {
	case "allow":
		audit = false
	case "audit", "record", "warn":
		audit = true
	default:
		audit = matched || level == RiskHigh
	}
	if audit {
		if reason == "" {
			reason = "risk rule audit"
		}
		p.record(scope, SubtypeAudit, in, level, ruleID, reason)
	}
	return annotated, plugin.Allow(), nil
}

func withGovernanceMeta(in plugin.CallPayload, level RiskLevel, ruleID, action string) plugin.CallPayload {
	meta := make(map[string]string, len(in.Meta)+7)
	for k, v := range in.Meta {
		meta[k] = v
	}
	meta["governance.level"] = string(level)
	if ruleID != "" {
		meta["governance.rule"] = ruleID
	}
	if action != "" {
		meta["governance.action"] = action
	}
	in.Meta = meta
	return in
}

func withHoldRequestMeta(in plugin.CallPayload, reason, ruleID string, level RiskLevel) plugin.CallPayload {
	in.Meta[plugin.MetaHoldRequested] = "true"
	in.Meta[plugin.MetaHoldReason] = reason
	in.Meta[plugin.MetaHoldRule] = ruleID
	in.Meta[plugin.MetaHoldRisk] = string(level)
	return in
}

// Diagnostics answers a read-only snapshot of the policy rules and audit counters.
func (p *Policy) Diagnostics(ctx context.Context) (DiagnosticsSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return DiagnosticsSnapshot{}, err
	}
	if p == nil {
		return DiagnosticsSnapshot{}, nil
	}
	scopes, audits, budgetEnabled := p.consumer.diagnosticsCounts()
	return DiagnosticsSnapshot{
		RuleCount:     len(p.rules),
		BudgetEnabled: budgetEnabled,
		AuditCount:    audits,
		Scopes:        scopes,
	}, nil
}

func (p *Policy) record(scope event.Address, subtype string, in plugin.CallPayload, level RiskLevel, ruleID, reason string) {
	if p == nil || p.consumer == nil {
		return
	}
	record := DenialRecord{
		Subtype:    subtype,
		ToolName:   in.ToolName,
		Level:      level,
		RuleID:     ruleID,
		Reason:     reason,
		ArgsDigest: argsDigest(in.Arguments),
		AgentName:  p.agentName,
		Timestamp:  p.clock().UnixMilli(),
	}
	if in.CallID != "" {
		record.FactID = "call:" + in.CallID
	}
	p.consumer.appendAudit(scope, record)
}

// Observe records committed governance facts into the consumer audit list.
func (p *Policy) Observe(ctx context.Context, observation plugin.FactObservation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p == nil || p.consumer == nil {
		return nil
	}
	record := observation.Record
	copied := record
	if copied.Timestamp.IsZero() {
		copied.Timestamp = time.Now()
	}
	scope := observation.Scope
	if observation.AgentID != "" || observation.SessionID != "" {
		scope = event.Address{AgentID: observation.AgentID, SessionID: observation.SessionID}
	}
	p.consumer.observe(scope, copied)
	return nil
}
