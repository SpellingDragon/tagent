// Package governance supplies the parameterized governance module: the risk
// table, policy evaluation, budget gate and checkpointed state the static
// kernel mounts.
package governance

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/SpellingDragon/tagent/api/plugin"
)

// ModuleName is the registered module name of the governance module.
const ModuleName = "governance"

// ErrInvalidParams reports module parameters outside the declared schema.
var ErrInvalidParams = errors.New("governance: invalid module parameters")

// DiagnosticsSnapshot is the read-only diagnostics reading reported by the governance module.
type DiagnosticsSnapshot struct {
	RuleCount     int
	BudgetEnabled bool
	AuditCount    int
	Scopes        int
}

// Module is the standard parameterized governance module.
type Module struct{}

// NewModule answers one governance module.
func NewModule() *Module { return &Module{} }

// Name reports the registered module name.
func (m *Module) Name() string { return ModuleName }

// Build decodes the module parameters and answers the governance bundle.
func (m *Module) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	cfg, err := decodeParams(params, env)
	if err != nil {
		return plugin.Bundle{}, err
	}
	policy, err := NewPolicy(cfg)
	if err != nil {
		return plugin.Bundle{}, err
	}
	return plugin.Bundle{
		Name:          ModuleName,
		CallHooks:     []plugin.CallHook{plugin.CallHook(policy.PreCall)},
		FactObservers: []plugin.FactObserver{plugin.FactObserver(policy.Observe)},
		Consumers:     []plugin.StatefulConsumer{policy.Consumer()},
		Diagnostics: func(diagCtx context.Context) (any, error) {
			return policy.Diagnostics(diagCtx)
		},
		Close: func(context.Context) error { return nil },
	}, nil
}

var _ plugin.Module = (*Module)(nil)

func decodeParams(params map[string]any, env plugin.ModuleEnv) (PolicyConfig, error) {
	cfg := PolicyConfig{AgentName: string(env.AgentID)}
	if params == nil {
		return cfg, nil
	}
	for key, value := range params {
		switch key {
		case "risk_rules":
			rules, err := decodeRiskRules(value)
			if err != nil {
				return PolicyConfig{}, err
			}
			cfg.RiskRules = rules
		case "budget":
			budget, err := decodeBudget(value)
			if err != nil {
				return PolicyConfig{}, err
			}
			cfg.Budget = budget
		default:
			return PolicyConfig{}, fmt.Errorf("%w: unknown key %q", ErrInvalidParams, key)
		}
	}
	return cfg, nil
}

func decodeRiskRules(raw any) ([]ToolRiskRule, error) {
	var entries []any
	switch list := raw.(type) {
	case []any:
		entries = list
	case []map[string]any:
		entries = make([]any, len(list))
		for i := range list {
			entries[i] = list[i]
		}
	default:
		return nil, fmt.Errorf("%w: risk_rules must be a list", ErrInvalidParams)
	}
	rules := make([]ToolRiskRule, 0, len(entries))
	for i, item := range entries {
		fields, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: risk_rules[%d] must be a mapping", ErrInvalidParams, i)
		}
		var rule ToolRiskRule
		levelSeen := false
		for key, value := range fields {
			switch key {
			case "tool":
				text, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("%w: risk_rules[%d].tool must be a string", ErrInvalidParams, i)
				}
				rule.Tool = text
			case "prefix":
				flag, ok := value.(bool)
				if !ok {
					return nil, fmt.Errorf("%w: risk_rules[%d].prefix must be a bool", ErrInvalidParams, i)
				}
				rule.Prefix = flag
			case "pattern":
				text, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("%w: risk_rules[%d].pattern must be a string", ErrInvalidParams, i)
				}
				rule.Pattern = text
			case "level":
				text, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("%w: risk_rules[%d].level must be a string", ErrInvalidParams, i)
				}
				level, ok := parseStrictRiskLevel(text)
				if !ok {
					return nil, fmt.Errorf("%w: risk_rules[%d] carries unknown risk level %q", ErrInvalidParams, i, text)
				}
				rule.Level = level
				levelSeen = true
			case "action":
				text, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("%w: risk_rules[%d].action must be a string", ErrInvalidParams, i)
				}
				rule.Action = text
			case "reason":
				text, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("%w: risk_rules[%d].reason must be a string", ErrInvalidParams, i)
				}
				rule.Reason = text
			case "rule":
				text, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("%w: risk_rules[%d].rule must be a string", ErrInvalidParams, i)
				}
				rule.ID = text
			default:
				return nil, fmt.Errorf("%w: risk_rules[%d] names unknown key %q", ErrInvalidParams, i, key)
			}
		}
		if !levelSeen {
			return nil, fmt.Errorf("%w: risk_rules[%d] names no level", ErrInvalidParams, i)
		}
		if len(fields) == 0 {
			return nil, fmt.Errorf("%w: risk_rules[%d] is empty", ErrInvalidParams, i)
		}
		rules = append(rules, rule)
	}
	if err := RiskRules(rules).validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidParams, err)
	}
	return rules, nil
}

func decodeBudget(raw any) (*BudgetConfig, error) {
	fields, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: budget must be a mapping", ErrInvalidParams)
	}
	cfg := &BudgetConfig{}
	for key, value := range fields {
		switch key {
		case "window":
			d, err := decodeDuration(value, "budget.window")
			if err != nil {
				return nil, err
			}
			cfg.Window = d
		case "bucket_count":
			n, err := decodeNonNegativeInt(value, "budget.bucket_count")
			if err != nil {
				return nil, err
			}
			cfg.BucketCount = n
		case "max_high_risk":
			n, err := decodeNonNegativeInt(value, "budget.max_high_risk")
			if err != nil {
				return nil, err
			}
			cfg.MaxHighRisk = n
		case "max_medium_risk":
			n, err := decodeNonNegativeInt(value, "budget.max_medium_risk")
			if err != nil {
				return nil, err
			}
			cfg.MaxMediumRisk = n
		default:
			return nil, fmt.Errorf("%w: budget names unknown key %q", ErrInvalidParams, key)
		}
	}
	if cfg.Window < 0 {
		return nil, fmt.Errorf("%w: budget.window cannot be negative", ErrInvalidParams)
	}
	return cfg, nil
}

func decodeDuration(raw any, field string) (time.Duration, error) {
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

func decodeNonNegativeInt(raw any, field string) (int, error) {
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
