package governance

import (
	"context"
	"fmt"
	"strings"
	"time"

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
	consumer := newConsumer(budgetCfg, clock)
	consumer.rules = rules
	consumer.defaultRisk = defaultRisk
	return &Policy{
		rules:       rules,
		defaultRisk: defaultRisk,
		agentName:   strings.TrimSpace(cfg.AgentName),
		clock:       clock,
		consumer:    consumer,
	}, nil
}

// Consumer answers the governance stateful consumer the bundle carries.
func (p *Policy) Consumer() *Consumer {
	if p == nil {
		return nil
	}
	return p.consumer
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
			return annotated, withVerdictLevel(plugin.Hold(reason, ruleID, ""), level), nil
		}
		if action == "allow" || action == "audit" || action == "record" || action == "warn" {
			action = "deny"
		}
		if reason == "" {
			reason = criticalGateReason
		}
		return annotated, withVerdictLevel(plugin.Deny(reason, ruleID), level), nil
	}

	if action == "deny" {
		if reason == "" {
			reason = "risk rule refused the call"
		}
		return annotated, withVerdictLevel(plugin.Deny(reason, ruleID), level), nil
	}

	if action == "hold" {
		if (level == RiskHigh || level == RiskMedium) && p.consumer != nil {
			if err := p.consumer.checkAdmit(scope, level); err != nil {
				return annotated, withVerdictLevel(plugin.Deny(budgetGateReason, ruleID), level), nil
			}
		}
		if reason == "" {
			reason = "risk rule held the call for approval"
		}
		return annotated, withVerdictLevel(plugin.Hold(reason, ruleID, ""), level), nil
	}

	if (level == RiskHigh || level == RiskMedium) && p.consumer != nil {
		if err := p.consumer.reserveAdmit(scope, in.CallID, level); err != nil {
			return annotated, withVerdictLevel(plugin.Deny(budgetGateReason, ruleID), level), nil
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
		annotated.Meta["governance.audit"] = "true"
		annotated.Meta["governance.reason"] = reason
	}
	return annotated, plugin.Allow(), nil
}

func withVerdictLevel(verdict plugin.Verdict, level RiskLevel) plugin.Verdict {
	verdict.Meta = map[string]string{"governance.level": string(level)}
	return verdict
}

func withGovernanceMeta(in plugin.CallPayload, level RiskLevel, ruleID, action string) plugin.CallPayload {
	meta := make(map[string]string, len(in.Meta)+5)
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
