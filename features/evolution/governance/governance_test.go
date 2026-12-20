package governance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

func TestGovernanceRiskRulesDecodeAndGrade(t *testing.T) {
	ctx := context.Background()
	env := plugin.ModuleEnv{AgentID: "worker"}
	module := NewModule()
	if module.Name() != ModuleName {
		t.Fatalf("module name = %q, want %q", module.Name(), ModuleName)
	}
	bundle, err := module.Build(ctx, env, map[string]any{
		"risk_rules": []any{
			map[string]any{"tool": "send", "level": "critical"},
			map[string]any{"tool": "file:*", "prefix": true, "level": "low"},
			map[string]any{"pattern": "exec_*", "level": "high"},
			map[string]any{"tool": "read_file", "level": "low", "rule": "read.allow", "reason": "read is safe"},
		},
	})
	if err != nil {
		t.Fatalf("Build risk rules = %v", err)
	}
	if len(bundle.CallHooks) != 1 || len(bundle.Consumers) != 1 || len(bundle.FactObservers) != 0 {
		t.Fatalf("bundle = %+v, want one call hook, one consumer and zero fact observers", bundle)
	}

	params, err := decodeParams(map[string]any{
		"risk_rules": []any{
			map[string]any{"tool": "send", "level": "critical", "action": "deny", "reason": "blocked", "rule": "send.block"},
			map[string]any{"pattern": "exec_*", "level": "high"},
		},
		"budget": map[string]any{"window": "30m", "bucket_count": 3, "max_high_risk": 2, "max_medium_risk": 5},
	}, env)
	if err != nil {
		t.Fatalf("decodeParams = %v", err)
	}
	rules := RiskRules(params.RiskRules)
	if rule, ok := rules.match("send"); !ok || rule.Level != RiskCritical || ruleIDOf(rule) != "send.block" {
		t.Fatalf("match(send) = (%+v, %v), want critical send.block", rule, ok)
	}
	if rule, ok := rules.match("exec_remote"); !ok || rule.Level != RiskHigh {
		t.Fatalf("match(exec_remote) = (%+v, %v), want pattern high rule", rule, ok)
	}
	if _, ok := rules.match("unknown"); ok {
		t.Fatal("match(unknown) matched, want no rule")
	}

	invalid := []map[string]any{
		{"unknown": true},
		{"risk_rules": "bad"},
		{"risk_rules": []any{map[string]any{"tool": "x"}}},
		{"risk_rules": []any{map[string]any{"tool": "x", "level": "invalid"}}},
		{"risk_rules": []any{map[string]any{"tool": "x", "level": "low", "extra": 1}}},
		{"risk_rules": []any{map[string]any{"tool": "x", "pattern": "[", "level": "low"}}},
		{"risk_rules": []any{map[string]any{"tool": "x", "level": "critical", "action": "allow"}}},
		{"risk_rules": []any{map[string]any{"tool": "x", "level": "low", "action": "explode"}}},
		{"budget": "bad"},
		{"budget": map[string]any{"window": "-1s"}},
		{"budget": map[string]any{"bucket_count": -1}},
		{"budget": map[string]any{"unknown": 1}},
	}
	for i, params := range invalid {
		if _, err := module.Build(ctx, env, params); !errors.Is(err, ErrInvalidParams) {
			t.Fatalf("invalid params %d = %v, want ErrInvalidParams", i, err)
		}
	}
}

func TestGovernanceCallHookRulesBudgetAndAudit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	module := NewModule()
	bundle, err := module.Build(ctx, plugin.ModuleEnv{AgentID: "worker"}, map[string]any{
		"risk_rules": []any{
			map[string]any{"tool": "skill_load", "level": "critical"},
			map[string]any{"tool": "send", "level": "high"},
			map[string]any{"tool": "hold_tool", "level": "high", "action": "hold", "reason": "needs human"},
		},
		"budget": map[string]any{"max_high_risk": 1, "window": "1h", "bucket_count": 4},
	})
	if err != nil {
		t.Fatalf("Build = %v", err)
	}
	hook := bundle.CallHooks[0]
	addr := event.Address{AgentID: "worker", SessionID: "sess-1"}

	_, verdict, err := hook(ctx, plugin.CallPayload{Address: addr, ToolName: "skill_load", CallID: "call-1"})
	if err != nil || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "governance.risk_rule" || !verdict.IsBlocking() {
		t.Fatalf("critical call verdict = (%+v, %v), want deny", verdict, err)
	}
	consumer := bundle.Consumers[0].(*Consumer)
	_, verdict, err = hook(ctx, plugin.CallPayload{Address: addr, ToolName: "send", CallID: "call-2"})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("first high call verdict = (%+v, %v), want allow with audit", verdict, err)
	}
	if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
		ID:        "act-2",
		Timestamp: now,
		Type:      event.TypeActionCommand,
		Meta:      map[string]string{"tool": "send", "governance.level": string(RiskHigh)},
	}); err != nil {
		t.Fatalf("consumer.Apply(act-2) = %v", err)
	}
	_, verdict, err = hook(ctx, plugin.CallPayload{Address: addr, ToolName: "send", CallID: "call-3"})
	if err != nil || verdict.Kind != plugin.VerdictDeny || !verdict.IsBlocking() {
		t.Fatalf("second high call verdict = (%+v, %v), want budget deny", verdict, err)
	}
	_, verdict, err = hook(ctx, plugin.CallPayload{Address: addr, ToolName: "hold_tool", CallID: "call-4-exhausted"})
	if err != nil || verdict.Kind != plugin.VerdictDeny || verdict.Reason != budgetGateReason {
		t.Fatalf("hold rule after budget exhaustion = (%+v, %v), want budget deny", verdict, err)
	}
	unspentBundle, err := module.Build(ctx, plugin.ModuleEnv{AgentID: "worker"}, map[string]any{
		"risk_rules": []any{
			map[string]any{"tool": "hold_tool", "level": "high", "action": "hold", "reason": "needs human"},
		},
		"budget": map[string]any{"max_high_risk": 1, "window": "1h", "bucket_count": 4},
	})
	if err != nil {
		t.Fatalf("Build unspent = %v", err)
	}
	unspentHook := unspentBundle.CallHooks[0]
	heldPayload, verdict, err := unspentHook(ctx, plugin.CallPayload{Address: addr, ToolName: "hold_tool", CallID: "call-4"})
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.Rule != "governance.risk_rule" || verdict.Reason != "needs human" {
		t.Fatalf("hold rule single hook verdict = (%+v, %v), want native hold verdict", verdict, err)
	}
	if heldPayload.Meta["governance.level"] != string(RiskHigh) || verdict.Meta["governance.level"] != string(RiskHigh) {
		t.Fatalf("hold rule level meta = (payload=%+v verdict=%+v), want high", heldPayload.Meta, verdict.Meta)
	}
	flow, err := plugin.NewFlow(bundle)
	if err != nil {
		t.Fatalf("NewFlow(bundle) = %v", err)
	}
	unspentFlow, err := plugin.NewFlow(unspentBundle)
	if err != nil {
		t.Fatalf("NewFlow(governance) = %v", err)
	}
	_, flowHoldVerdict, err := unspentFlow.Call(ctx, plugin.CallPayload{Address: addr, ToolName: "hold_tool", CallID: "call-4-flow"})
	if err != nil || flowHoldVerdict.Kind != plugin.VerdictHold || flowHoldVerdict.Rule != "governance.risk_rule" || flowHoldVerdict.Reason != "needs human" {
		t.Fatalf("flow verdict = (%+v, %v), want native hold verdict", flowHoldVerdict, err)
	}
	for _, fact := range []plugin.CommittedFact{
		{ID: "gov-1", Timestamp: now, Type: event.TypeGovernance, Meta: map[string]string{"governance.verdict": string(plugin.VerdictDeny), "governance.level": string(RiskCritical), "governance.tool": "skill_load", "governance.rule": "governance.risk_rule", "governance.reason": criticalGateReason}},
		{ID: "gov-2", Timestamp: now, Type: event.TypeGovernance, Meta: map[string]string{"governance.verdict": string(plugin.VerdictAllow), "governance.level": string(RiskHigh), "governance.tool": "send", "governance.rule": "governance.risk_rule", "governance.reason": "risk rule audit"}},
		{ID: "gov-3", Timestamp: now, Type: event.TypeGovernance, Meta: map[string]string{"governance.verdict": string(plugin.VerdictDeny), "governance.level": string(RiskHigh), "governance.tool": "send", "governance.rule": "governance.risk_rule", "governance.reason": budgetGateReason}},
		{ID: "gov-4", Timestamp: now, Type: event.TypeGovernance, Meta: map[string]string{"governance.verdict": string(plugin.VerdictHold), "governance.level": string(RiskHigh), "governance.tool": "hold_tool", "governance.rule": "governance.risk_rule", "governance.reason": "needs human"}},
	} {
		if err := consumer.Apply(ctx, addr, fact); err != nil {
			t.Fatalf("consumer.Apply(%s) = %v", fact.ID, err)
		}
	}
	diagMap, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("Diagnostics = %v", err)
	}
	snap, ok := diagMap[ModuleName].(DiagnosticsSnapshot)
	if !ok || snap.RuleCount != 3 || !snap.BudgetEnabled || snap.Scopes != 1 || snap.AuditCount < 4 {
		t.Fatalf("governance diagnostics = %#v, want 3 rules, budget enabled, 1 scope and >=4 audits", diagMap[ModuleName])
	}
	_, verdict, err = hook(ctx, plugin.CallPayload{Address: addr, ToolName: "read_file", CallID: "call-5"})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("low call verdict = (%+v, %v), want allow", verdict, err)
	}

	records := consumer.Records(addr)
	if len(records) < 4 {
		t.Fatalf("audit records = %+v, want denial, audit and approval records", records)
	}
	foundAudit := false
	for _, record := range records {
		if record.Subtype == SubtypeAudit && record.ToolName == "send" && record.Level == RiskHigh {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatalf("audit records = %+v, want a high-grade audit record", records)
	}

	snapshot, err := consumer.Snapshot(ctx, addr)
	if err != nil || !json.Valid(snapshot) || bytes.Equal(bytes.TrimSpace(snapshot), []byte("null")) {
		t.Fatalf("Snapshot = (%q, %v), want explicit JSON", snapshot, err)
	}
	restored := newConsumer(&BudgetConfig{MaxHighRisk: 1, Window: time.Hour, BucketCount: 4}, func() time.Time { return now })
	if err := restored.Restore(ctx, addr, snapshot); err != nil {
		t.Fatalf("Restore = %v", err)
	}
	if got := restored.Records(addr); len(got) != len(records) {
		t.Fatalf("restored records = %d, want %d", len(got), len(records))
	}
	beforeRecords := restored.Records(addr)
	beforeUsage, err := restored.BudgetUsage(ctx, addr, RiskHigh)
	if err != nil {
		t.Fatalf("BudgetUsage = %v", err)
	}
	if err := restored.Restore(ctx, addr, []byte("{corrupt")); !errors.Is(err, ErrCorruptState) {
		t.Fatalf("corrupt Restore = %v, want ErrCorruptState", err)
	}
	if got := restored.Records(addr); len(got) != len(beforeRecords) {
		t.Fatalf("records after corrupt restore = %d, want %d", len(got), len(beforeRecords))
	}
	afterUsage, err := restored.BudgetUsage(ctx, addr, RiskHigh)
	if err != nil || afterUsage != beforeUsage {
		t.Fatalf("budget usage after corrupt restore = (%d, %v), want %d", afterUsage, err, beforeUsage)
	}
}

func TestGovernanceBudgetWindowPersistence(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	clockNow := base
	clock := func() time.Time { return clockNow }
	budget := NewBudgetManager(BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 2, MaxMediumRisk: 1}, WithBudgetClock(clock))
	if err := budget.Admit(RiskHigh); err != nil {
		t.Fatalf("first high admit = %v", err)
	}
	if err := budget.Admit(RiskHigh); err != nil {
		t.Fatalf("second high admit = %v", err)
	}
	if err := budget.Admit(RiskHigh); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("third high admit = %v, want ErrBudgetExhausted", err)
	}
	if budget.Usage(RiskHigh) != 2 {
		t.Fatalf("usage high = %d, want 2", budget.Usage(RiskHigh))
	}
	snap := budget.snapshot()
	restored := NewBudgetManager(BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 2, MaxMediumRisk: 1}, WithBudgetClock(clock))
	if err := restored.restoreSnapshot(snap); err != nil {
		t.Fatalf("restoreSnapshot = %v", err)
	}
	if err := restored.Admit(RiskHigh); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("restored high admit = %v, want ErrBudgetExhausted", err)
	}
	clockNow = base.Add(2 * time.Hour)
	if restored.Usage(RiskHigh) != 0 {
		t.Fatalf("usage after window roll = %d, want 0", restored.Usage(RiskHigh))
	}
	if err := restored.Admit(RiskHigh); err != nil {
		t.Fatalf("admit after window roll = %v", err)
	}
}

func TestGovernanceModuleInvalidParamsWriteNothing(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	env := plugin.ModuleEnv{AgentID: "worker", WorkDir: dir}
	module := NewModule()
	if _, err := module.Build(ctx, env, map[string]any{"risk_rules": []any{map[string]any{"tool": "x", "level": "bad"}}}); !errors.Is(err, ErrInvalidParams) || !strings.Contains(err.Error(), "risk") {
		t.Fatalf("Build invalid = %v, want named ErrInvalidParams", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir = %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("invalid Build wrote entries %v, want none", entries)
	}
}

// TestGovernanceIgnoresRiskMetaBackdoorAndUnwiredHoldFailsClosed checks risk override rejection, native hold verdicts, and single-channel consumer folding.
func TestGovernanceIgnoresRiskMetaBackdoorAndUnwiredHoldFailsClosed(t *testing.T) {
	ctx := context.Background()
	module := NewModule()
	bundle, err := module.Build(ctx, plugin.ModuleEnv{AgentID: "worker"}, map[string]any{
		"risk_rules": []any{
			map[string]any{"tool": "critical_deny_op", "level": "critical", "rule": "rule.critical.deny", "reason": "deny critical"},
			map[string]any{"tool": "danger_hold_op", "level": "critical", "action": "hold", "rule": "rule.critical.hold", "reason": "hold critical"},
			map[string]any{"tool": "high_hold_op", "level": "high", "action": "hold", "rule": "rule.high.hold", "reason": "hold high"},
			map[string]any{"tool": "high_audit_op", "level": "high", "action": "audit", "rule": "rule.high.audit", "reason": "audit high"},
		},
	})
	if err != nil {
		t.Fatalf("Build = %v", err)
	}
	if len(bundle.FactObservers) != 0 {
		t.Fatalf("FactObservers len = %d, want 0", len(bundle.FactObservers))
	}
	if len(bundle.CallHooks) != 1 || len(bundle.Consumers) != 1 {
		t.Fatalf("bundle hooks=%d consumers=%d, want 1 each", len(bundle.CallHooks), len(bundle.Consumers))
	}
	hook := bundle.CallHooks[0]
	consumer := bundle.Consumers[0].(*Consumer)
	addr := event.Address{AgentID: "worker", SessionID: "sess-neg"}

	_, denyVerdict, err := hook(ctx, plugin.CallPayload{
		Address:  addr,
		ToolName: "critical_deny_op",
		CallID:   "c-deny",
		Meta:     map[string]string{"risk": "low"},
	})
	if err != nil || denyVerdict.Kind != plugin.VerdictDeny || denyVerdict.Rule != "rule.critical.deny" {
		t.Errorf("critical_deny_op with Meta[risk]=low = (%+v, %v), want deny rule.critical.deny", denyVerdict, err)
	}
	if got := denyVerdict.Meta["governance.level"]; got != string(RiskCritical) {
		t.Errorf("critical_deny_op verdict level = %q, want critical", got)
	}

	for _, tc := range []struct {
		tool  string
		level RiskLevel
		rule  string
	}{
		{tool: "danger_hold_op", level: RiskCritical, rule: "rule.critical.hold"},
		{tool: "high_hold_op", level: RiskHigh, rule: "rule.high.hold"},
	} {
		heldPayload, holdVerdict, holdErr := hook(ctx, plugin.CallPayload{
			Address:  addr,
			ToolName: tc.tool,
			CallID:   "c-" + tc.tool,
			Meta:     map[string]string{"risk": "low"},
		})
		if holdErr != nil || holdVerdict.Kind != plugin.VerdictHold || holdVerdict.Rule != tc.rule {
			t.Errorf("%s with Meta[risk]=low = (%+v, %v), want native VerdictHold %s", tc.tool, holdVerdict, holdErr, tc.rule)
		}
		if got := holdVerdict.Meta["governance.level"]; got != string(tc.level) {
			t.Errorf("%s verdict governance.level = %q, want %s", tc.tool, got, tc.level)
		}
		if got := heldPayload.Meta["governance.level"]; got != string(tc.level) {
			t.Errorf("%s payload governance.level = %q, want %s", tc.tool, got, tc.level)
		}
		if _, leaked := heldPayload.Meta["tagent.approval.hold_requested"]; leaked {
			t.Errorf("%s leaked deprecated hold_requested marker", tc.tool)
		}
	}

	auditPayload, auditVerdict, err := hook(ctx, plugin.CallPayload{
		Address:  addr,
		ToolName: "high_audit_op",
		CallID:   "c-audit",
		Meta:     map[string]string{"risk": "low"},
	})
	if err != nil || auditVerdict.Kind != plugin.VerdictAllow {
		t.Errorf("high_audit_op = (%+v, %v), want allow", auditVerdict, err)
	}
	if auditPayload.Meta["governance.audit"] != "true" || auditPayload.Meta["governance.level"] != string(RiskHigh) {
		t.Errorf("high_audit_op meta = %+v, want governance.audit=true and governance.level=high", auditPayload.Meta)
	}
	if got := consumer.Records(addr); len(got) != 0 {
		t.Errorf("consumer.Records before committed facts = %d, want 0", len(got))
	}

	now := time.Unix(1700000000, 0).UTC()
	facts := []struct {
		id      event.EventID
		verdict string
		level   string
		tool    string
		rule    string
		reason  string
		wantSub string
	}{
		{"gov-hold-1", string(plugin.VerdictHold), "critical", "danger_hold_op", "rule.critical.hold", "hold critical", SubtypeApproval},
		{"gov-deny-1", string(plugin.VerdictDeny), "critical", "critical_deny_op", "rule.critical.deny", "deny critical", SubtypeDenial},
		{"gov-allow-1", string(plugin.VerdictAllow), "high", "high_audit_op", "rule.high.audit", "audit high", SubtypeAudit},
	}
	for _, f := range facts {
		if applyErr := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        f.id,
			Seq:       1,
			Timestamp: now,
			Type:      event.TypeGovernance,
			Meta: map[string]string{
				"governance.verdict": f.verdict,
				"governance.level":   f.level,
				"governance.tool":    f.tool,
				"governance.rule":    f.rule,
				"governance.reason":  f.reason,
			},
		}); applyErr != nil {
			t.Fatalf("consumer.Apply(%s) = %v", f.id, applyErr)
		}
	}
	folded := consumer.Records(addr)
	if len(folded) != len(facts) {
		t.Fatalf("folded records len = %d, want %d (%+v)", len(folded), len(facts), folded)
	}
	for i, f := range facts {
		rec := folded[i]
		if rec.FactID != string(f.id) || rec.Subtype != f.wantSub || string(rec.Level) != f.level || rec.ToolName != f.tool || rec.RuleID != f.rule || rec.Reason != f.reason {
			t.Errorf("folded[%d] = %+v, want fact=%s subtype=%s level=%s tool=%s rule=%s reason=%s", i, rec, f.id, f.wantSub, f.level, f.tool, f.rule, f.reason)
		}
	}
}
