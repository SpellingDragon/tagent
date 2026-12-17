package governance

import (
	"fmt"
	"path"
	"strings"
)

// RiskLevel grades the risk of one tool call, from low to critical.
type RiskLevel string

const (
	// RiskLow is the grade of a read-only call.
	RiskLow RiskLevel = "low"
	// RiskMedium is the grade of an ordinary mutating call.
	RiskMedium RiskLevel = "medium"
	// RiskHigh is the grade of an irreversible or privileged call.
	RiskHigh RiskLevel = "high"
	// RiskCritical is the grade of a call that is blocked outright.
	RiskCritical RiskLevel = "critical"
)

// Rank reports the strength of one risk grade; an empty or unknown grade ranks zero.
func (r RiskLevel) Rank() int {
	switch r {
	case RiskCritical:
		return 4
	case RiskHigh:
		return 3
	case RiskMedium:
		return 2
	case RiskLow:
		return 1
	default:
		return 0
	}
}

// ToolRiskRule is one entry of the declared risk table: a tool name, a prefix or a
// glob pattern beside the grade and optional action the rule applies.
type ToolRiskRule struct {
	// Tool is the exact tool name, or the prefix when Prefix is set.
	Tool string
	// Prefix marks Tool as a prefix match.
	Prefix bool
	// Pattern is a glob pattern matched against the tool name.
	Pattern string
	// Level is the risk grade the rule assigns.
	Level RiskLevel
	// Action optionally overrides the default ruling for the grade.
	Action string
	// Reason is the readable text attached to the verdict and audit record.
	Reason string
	// ID names the rule in the verdict and the audit record.
	ID string
}

// RiskRules is the ordered declared risk table.
type RiskRules []ToolRiskRule

func normalizeAction(action string) string {
	return strings.ToLower(strings.TrimSpace(action))
}

func validAction(action string) bool {
	switch normalizeAction(action) {
	case "", "allow", "audit", "record", "warn", "hold", "deny":
		return true
	default:
		return false
	}
}

// validate reports the first entry that cannot grade a call.
func (rules RiskRules) validate() error {
	for i, rule := range rules {
		hasMatch := strings.TrimSpace(rule.Tool) != "" || strings.TrimSpace(rule.Pattern) != ""
		if !hasMatch {
			return fmt.Errorf("governance: risk rule %d names no tool or pattern", i)
		}
		if rule.Level.Rank() == 0 {
			return fmt.Errorf("governance: risk rule %d (%s) carries the unknown risk grade %q", i, rule.Tool, rule.Level)
		}
		if strings.TrimSpace(rule.Pattern) != "" {
			if _, err := path.Match(rule.Pattern, ""); err != nil {
				return fmt.Errorf("governance: risk rule %d carries invalid pattern %q: %w", i, rule.Pattern, err)
			}
		}
		if !validAction(rule.Action) {
			return fmt.Errorf("governance: risk rule %d carries unknown action %q", i, rule.Action)
		}
		if rule.Level == RiskCritical {
			switch normalizeAction(rule.Action) {
			case "", "deny", "hold":
			default:
				return fmt.Errorf("governance: critical risk rule %d cannot use action %q", i, rule.Action)
			}
		}
	}
	return nil
}

// literalPrefixLen reports how many leading bytes a pattern states literally.
func literalPrefixLen(pattern string) int {
	if i := strings.IndexAny(pattern, "*?["); i >= 0 {
		return i
	}
	return len(pattern)
}

// match reports the rule covering one tool name: an exact name beats every prefix
// or pattern rule, and the longest literal prefix beats a shorter one.
func (rules RiskRules) match(tool string) (ToolRiskRule, bool) {
	for _, rule := range rules {
		if rule.Pattern != "" || rule.Prefix || strings.HasSuffix(rule.Tool, "*") {
			continue
		}
		if rule.Tool == tool {
			return rule, true
		}
	}
	var best ToolRiskRule
	bestLen := -1
	for _, rule := range rules {
		matched := false
		prefixLen := 0
		switch {
		case strings.TrimSpace(rule.Pattern) != "":
			if ok, err := path.Match(rule.Pattern, tool); err == nil && ok {
				matched = true
				prefixLen = literalPrefixLen(rule.Pattern)
			}
		case rule.Prefix || strings.HasSuffix(rule.Tool, "*"):
			prefix := strings.TrimSuffix(rule.Tool, "*")
			if strings.HasPrefix(tool, prefix) {
				matched = true
				prefixLen = len(prefix)
			}
		}
		if matched && prefixLen > bestLen {
			best = rule
			bestLen = prefixLen
		}
	}
	if bestLen >= 0 {
		return best, true
	}
	return ToolRiskRule{}, false
}

// ruleIDOf answers the rule identity a verdict and audit record name.
func ruleIDOf(rule ToolRiskRule) string {
	if strings.TrimSpace(rule.ID) != "" {
		return rule.ID
	}
	return "governance.risk_rule"
}
