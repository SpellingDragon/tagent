package governance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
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
	if err != nil || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "governance.risk_rule" || verdict.IsAllow() {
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
	if err != nil || verdict.Kind != plugin.VerdictDeny || verdict.IsAllow() {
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

	records := testConsumerRecords(consumer, addr)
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
	if got := testConsumerRecords(restored, addr); len(got) != len(records) {
		t.Fatalf("restored records = %d, want %d", len(got), len(records))
	}
	beforeRecords := testConsumerRecords(restored, addr)
	beforeUsage, err := testConsumerBudgetUsage(ctx, restored, addr, RiskHigh)
	if err != nil {
		t.Fatalf("testConsumerBudgetUsage = %v", err)
	}
	if err := restored.Restore(ctx, addr, []byte("{corrupt")); !errors.Is(err, ErrCorruptState) {
		t.Fatalf("corrupt Restore = %v, want ErrCorruptState", err)
	}
	if got := testConsumerRecords(restored, addr); len(got) != len(beforeRecords) {
		t.Fatalf("records after corrupt restore = %d, want %d", len(got), len(beforeRecords))
	}
	afterUsage, err := testConsumerBudgetUsage(ctx, restored, addr, RiskHigh)
	if err != nil || afterUsage != beforeUsage {
		t.Fatalf("budget usage after corrupt restore = (%d, %v), want %d", afterUsage, err, beforeUsage)
	}
}

func testConsumerRecords(c *Consumer, scope event.Address) []DenialRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.scopes[scope]
	if state == nil {
		return nil
	}
	return append([]DenialRecord(nil), state.audits...)
}

func testBudgetUsage(b *BudgetManager, level RiskLevel) int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked(b.Now())
	var total int64
	for _, count := range b.buckets[level] {
		total += count
	}
	return total
}

func testConsumerBudgetUsage(ctx context.Context, c *Consumer, scope event.Address, level RiskLevel) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if c == nil || c.budgetCfg == nil {
		return 0, nil
	}
	c.mu.Lock()
	state := c.stateForLocked(scope)
	budget := state.budget
	c.mu.Unlock()
	return testBudgetUsage(budget, level), nil
}

func TestGovernanceBudgetWindowPersistence(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	clockNow := base
	clock := func() time.Time { return clockNow }
	budget := NewBudgetManager(BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 2, MaxMediumRisk: 1}, WithBudgetClock(clock))
	if err := budget.CheckWithPending(RiskHigh, 0); err != nil || !budget.AdmitAt(RiskHigh, clockNow) {
		t.Fatalf("first high admit = %v", err)
	}
	if err := budget.CheckWithPending(RiskHigh, 0); err != nil || !budget.AdmitAt(RiskHigh, clockNow) {
		t.Fatalf("second high admit = %v", err)
	}
	if err := budget.CheckWithPending(RiskHigh, 0); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("third high check = %v, want ErrBudgetExhausted", err)
	}
	if testBudgetUsage(budget, RiskHigh) != 2 {
		t.Fatalf("usage high = %d, want 2", testBudgetUsage(budget, RiskHigh))
	}
	snap := budget.snapshot()
	restored := NewBudgetManager(BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 2, MaxMediumRisk: 1}, WithBudgetClock(clock))
	if err := restored.restoreSnapshot(snap); err != nil {
		t.Fatalf("restoreSnapshot = %v", err)
	}
	if err := restored.CheckWithPending(RiskHigh, 0); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("restored high check = %v, want ErrBudgetExhausted", err)
	}
	clockNow = base.Add(2 * time.Hour)
	if testBudgetUsage(restored, RiskHigh) != 0 {
		t.Fatalf("usage after window roll = %d, want 0", testBudgetUsage(restored, RiskHigh))
	}
	if err := restored.CheckWithPending(RiskHigh, 0); err != nil || !restored.AdmitAt(RiskHigh, clockNow) {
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
	if got := testConsumerRecords(consumer, addr); len(got) != 0 {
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
	folded := testConsumerRecords(consumer, addr)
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

// TestGovernanceAsyncSingleChargeAndPendingAdmitBounds verifies async deduplication, concurrent reservation caps, and leak reclamation.
// - TypeActionCommand and admitted task facts sharing a call_id consume one budget unit in either arrival order
// - concurrent PreCall requests never exceed MaxHighRisk via pending reservations
// - hold verdicts, downstream denials, and expired reservations release pending slots without leaking
func TestGovernanceAsyncSingleChargeAndPendingAdmitBounds(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "worker", SessionID: "sess-async"}

	t.Run("async_action_and_task_admitted_share_single_budget_charge", func(t *testing.T) {
		now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{
				{Tool: "async_exec", Level: RiskHigh},
			},
			Budget: &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 2, MaxMediumRisk: 5},
			Clock:  func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}
		consumer := policy.Consumer()

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-async-1",
			Timestamp: now,
			Type:      event.TypeActionCommand,
			Meta:      map[string]string{"tool": "async_exec", "governance.level": string(RiskHigh)},
			Body:      []byte(`{"key":"cmd-async-1","type":"action_command","call_id":"call-async-1","message":{"role":"tool","tool_id":"call-async-1"}}`),
		}); err != nil {
			t.Fatalf("Apply action command 1 = %v", err)
		}
		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-admit-1",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-1","spec":{"CallID":"call-async-1","Description":"async_exec"}}`),
		}); err != nil {
			t.Fatalf("Apply task fact 1 = %v", err)
		}
		if got, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || got != 1 {
			t.Fatalf("usage after command+task for call-async-1 = (%d, %v), want 1", got, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-admit-2",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-2","spec":{"CallID":"call-async-2","Description":"async_exec"}}`),
		}); err != nil {
			t.Fatalf("Apply task fact 2 = %v", err)
		}
		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-async-2",
			Timestamp: now,
			Type:      event.TypeActionCommand,
			Meta:      map[string]string{"tool": "async_exec", "governance.level": string(RiskHigh), "call_id": "call-async-2"},
		}); err != nil {
			t.Fatalf("Apply action command 2 = %v", err)
		}
		if got, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || got != 2 {
			t.Fatalf("usage after task+command for call-async-2 = (%d, %v), want 2", got, err)
		}

		standaloneScope := event.Address{AgentID: "worker", SessionID: "sess-standalone"}
		if err := consumer.Apply(ctx, standaloneScope, plugin.CommittedFact{
			ID:        "task-only-1",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-only","spec":{"Description":"async_exec"}}`),
		}); err != nil {
			t.Fatalf("Apply standalone task fact = %v", err)
		}
		if err := consumer.Apply(ctx, standaloneScope, plugin.CommittedFact{
			ID:        "task-only-1",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-only","spec":{"Description":"async_exec"}}`),
		}); err != nil {
			t.Fatalf("Apply duplicate standalone task fact = %v", err)
		}
		if got, err := testConsumerBudgetUsage(ctx, consumer, standaloneScope, RiskHigh); err != nil || got != 1 {
			t.Fatalf("standalone usage = (%d, %v), want 1", got, err)
		}
	})

	t.Run("concurrent_precall_enforces_pending_budget_cap", func(t *testing.T) {
		now := time.Date(2026, 5, 1, 11, 0, 0, 0, time.UTC)
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{
				{Tool: "danger", Level: RiskHigh},
			},
			Budget: &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 2, MaxMediumRisk: 10},
			Clock:  func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}

		const workers = 16
		var allowed atomic.Int32
		var denied atomic.Int32
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				_, verdict, callErr := policy.PreCall(ctx, plugin.CallPayload{
					Address:  addr,
					ToolName: "danger",
					CallID:   fmt.Sprintf("conc-call-%d", idx),
				})
				if callErr != nil {
					t.Errorf("PreCall %d error = %v", idx, callErr)
					return
				}
				if verdict.Kind == plugin.VerdictAllow {
					allowed.Add(1)
				} else if verdict.Kind == plugin.VerdictDeny && verdict.Reason == budgetGateReason {
					denied.Add(1)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		if allowed.Load() != 2 || denied.Load() != workers-2 {
			t.Fatalf("concurrent verdicts = (allow=%d deny=%d), want allow=2 deny=%d", allowed.Load(), denied.Load(), workers-2)
		}
	})

	t.Run("hold_denial_and_aborted_reservations_never_leak", func(t *testing.T) {
		var clockMu sync.Mutex
		now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{
				{Tool: "hold_op", Level: RiskHigh, Action: "hold", Reason: "needs approval"},
				{Tool: "run_op", Level: RiskHigh},
			},
			Budget: &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 1, MaxMediumRisk: 10},
			Clock:  clock,
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}
		consumer := policy.Consumer()

		for i := 0; i < 3; i++ {
			_, verdict, callErr := policy.PreCall(ctx, plugin.CallPayload{
				Address:  addr,
				ToolName: "hold_op",
				CallID:   fmt.Sprintf("hold-%d", i),
			})
			if callErr != nil || verdict.Kind != plugin.VerdictHold {
				t.Fatalf("hold_op #%d = (%+v, %v), want hold", i, verdict, callErr)
			}
		}

		_, verdict, err := policy.PreCall(ctx, plugin.CallPayload{
			Address:  addr,
			ToolName: "run_op",
			CallID:   "call-downstream-denied",
		})
		if err != nil || verdict.Kind != plugin.VerdictAllow {
			t.Fatalf("run_op after holds = (%+v, %v), want allow", verdict, err)
		}
		_, blocked, err := policy.PreCall(ctx, plugin.CallPayload{
			Address:  addr,
			ToolName: "run_op",
			CallID:   "call-while-reserved",
		})
		if err != nil || blocked.Kind != plugin.VerdictDeny || blocked.Reason != budgetGateReason {
			t.Fatalf("run_op while reserved = (%+v, %v), want budget deny", blocked, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "gov-deny-downstream",
			Timestamp: clock(),
			Type:      event.TypeGovernance,
			Meta: map[string]string{
				MetaKeySubtype:       SubtypeDenial,
				"governance.verdict": string(plugin.VerdictDeny),
				"governance.level":   string(RiskHigh),
				"governance.tool":    "run_op",
				"governance.call_id": "call-downstream-denied",
			},
		}); err != nil {
			t.Fatalf("Apply downstream denial = %v", err)
		}

		_, resumed, err := policy.PreCall(ctx, plugin.CallPayload{
			Address:  addr,
			ToolName: "run_op",
			CallID:   "call-aborted-in-flight",
		})
		if err != nil || resumed.Kind != plugin.VerdictAllow {
			t.Fatalf("run_op after downstream denial release = (%+v, %v), want allow", resumed, err)
		}

		clockMu.Lock()
		now = now.Add(defaultPendingAdmitTTL + time.Second)
		clockMu.Unlock()

		_, reclaimed, err := policy.PreCall(ctx, plugin.CallPayload{
			Address:  addr,
			ToolName: "run_op",
			CallID:   "call-after-ttl",
		})
		if err != nil || reclaimed.Kind != plugin.VerdictAllow {
			t.Fatalf("run_op after reservation TTL = (%+v, %v), want allow", reclaimed, err)
		}
	})
}

func TestGovernancePendingAdmitTTLIdempotencyAndChargeBoundaries(t *testing.T) {
	ctx := context.Background()

	t.Run("default_pending_ttl_reclaims_at_two_minutes", func(t *testing.T) {
		now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{{Tool: "run_op", Level: RiskHigh}},
			Budget:    &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 1, MaxMediumRisk: 10},
			Clock:     func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}
		addr := event.Address{AgentID: "worker", SessionID: "sess-default-ttl"}

		_, v1, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "run_op", CallID: "call-1"})
		if err != nil || v1.Kind != plugin.VerdictAllow {
			t.Fatalf("initial PreCall = (%+v, %v), want allow", v1, err)
		}

		now = now.Add(2*time.Minute - time.Second)
		_, v2, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "run_op", CallID: "call-2"})
		if err != nil || v2.Kind != plugin.VerdictDeny || v2.Reason != budgetGateReason {
			t.Fatalf("PreCall before 2m TTL = (%+v, %v), want budget deny", v2, err)
		}

		now = now.Add(time.Second)
		_, v3, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "run_op", CallID: "call-3"})
		if err != nil || v3.Kind != plugin.VerdictAllow {
			t.Fatalf("PreCall at 2m TTL = (%+v, %v), want allow", v3, err)
		}
	})

	t.Run("short_window_clamps_pending_ttl", func(t *testing.T) {
		now := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{{Tool: "run_op", Level: RiskHigh}},
			Budget:    &BudgetConfig{Window: 30 * time.Second, BucketCount: 3, MaxHighRisk: 1, MaxMediumRisk: 10},
			Clock:     func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}
		addr := event.Address{AgentID: "worker", SessionID: "sess-short-ttl"}

		_, v1, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "run_op", CallID: "short-1"})
		if err != nil || v1.Kind != plugin.VerdictAllow {
			t.Fatalf("initial PreCall = (%+v, %v), want allow", v1, err)
		}

		now = now.Add(29 * time.Second)
		_, v2, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "run_op", CallID: "short-2"})
		if err != nil || v2.Kind != plugin.VerdictDeny || v2.Reason != budgetGateReason {
			t.Fatalf("PreCall before 30s window TTL = (%+v, %v), want budget deny", v2, err)
		}

		now = now.Add(time.Second)
		_, v3, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "run_op", CallID: "short-3"})
		if err != nil || v3.Kind != plugin.VerdictAllow {
			t.Fatalf("PreCall at 30s window TTL = (%+v, %v), want allow", v3, err)
		}
	})

	t.Run("reserve_admit_reuses_same_call_id_and_isolates_empty_call_id", func(t *testing.T) {
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{{Tool: "run_op", Level: RiskHigh}},
			Budget:    &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 1, MaxMediumRisk: 10},
			Clock:     func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}

		addrNamed := event.Address{AgentID: "worker", SessionID: "sess-idem-named"}
		_, v1, err := policy.PreCall(ctx, plugin.CallPayload{Address: addrNamed, ToolName: "run_op", CallID: "call-same"})
		if err != nil || v1.Kind != plugin.VerdictAllow {
			t.Fatalf("first named PreCall = (%+v, %v), want allow", v1, err)
		}
		_, v2, err := policy.PreCall(ctx, plugin.CallPayload{Address: addrNamed, ToolName: "run_op", CallID: "call-same"})
		if err != nil || v2.Kind != plugin.VerdictAllow {
			t.Fatalf("re-entrant same CallID PreCall = (%+v, %v), want allow", v2, err)
		}
		_, v3, err := policy.PreCall(ctx, plugin.CallPayload{Address: addrNamed, ToolName: "run_op", CallID: "call-other"})
		if err != nil || v3.Kind != plugin.VerdictDeny || v3.Reason != budgetGateReason {
			t.Fatalf("distinct CallID while reserved = (%+v, %v), want budget deny", v3, err)
		}

		addrEmpty := event.Address{AgentID: "worker", SessionID: "sess-idem-empty"}
		_, e1, err := policy.PreCall(ctx, plugin.CallPayload{Address: addrEmpty, ToolName: "run_op", CallID: ""})
		if err != nil || e1.Kind != plugin.VerdictAllow {
			t.Fatalf("first empty CallID PreCall = (%+v, %v), want allow", e1, err)
		}
		_, e2, err := policy.PreCall(ctx, plugin.CallPayload{Address: addrEmpty, ToolName: "run_op", CallID: ""})
		if err != nil || e2.Kind != plugin.VerdictDeny || e2.Reason != budgetGateReason {
			t.Fatalf("second empty CallID PreCall = (%+v, %v), want budget deny", e2, err)
		}
	})

	t.Run("duplicate_charge_releases_matching_pending_slot", func(t *testing.T) {
		now := time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{{Tool: "run_op", Level: RiskHigh}},
			Budget:    &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 2, MaxMediumRisk: 10},
			Clock:     func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}
		consumer := policy.Consumer()
		addr := event.Address{AgentID: "worker", SessionID: "sess-dup-release"}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-dup-1",
			Timestamp: now,
			Type:      event.TypeActionCommand,
			Meta:      map[string]string{"tool": "run_op", "governance.level": string(RiskHigh), "call_id": "call-dup"},
		}); err != nil {
			t.Fatalf("Apply initial command = %v", err)
		}

		_, vRes, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "run_op", CallID: "call-dup"})
		if err != nil || vRes.Kind != plugin.VerdictAllow {
			t.Fatalf("PreCall reserving second slot = (%+v, %v), want allow", vRes, err)
		}
		_, vFull, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "run_op", CallID: "call-probe"})
		if err != nil || vFull.Kind != plugin.VerdictDeny || vFull.Reason != budgetGateReason {
			t.Fatalf("PreCall while full = (%+v, %v), want budget deny", vFull, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-dup-1",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","call_id":"call-dup","spec":{"CallID":"call-dup","Description":"run_op"}}`),
		}); err != nil {
			t.Fatalf("Apply duplicate task fact = %v", err)
		}

		_, vAfter, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "run_op", CallID: "call-after-release"})
		if err != nil || vAfter.Kind != plugin.VerdictAllow {
			t.Fatalf("PreCall after duplicate charge released pending slot = (%+v, %v), want allow", vAfter, err)
		}
		if got, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || got != 1 {
			t.Fatalf("BudgetUsage = (%d, %v), want 1", got, err)
		}
	})

	t.Run("charge_prunes_expired_pending_and_ignores_out_of_window_replays", func(t *testing.T) {
		t0 := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
		now := t0
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{{Tool: "run_op", Level: RiskHigh}},
			Budget:    &BudgetConfig{Window: time.Minute, BucketCount: 6, MaxHighRisk: 2, MaxMediumRisk: 10},
			Clock:     func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}
		consumer := policy.Consumer()

		addrExpired := event.Address{AgentID: "worker", SessionID: "sess-prune-on-charge"}
		_, v1, err := policy.PreCall(ctx, plugin.CallPayload{Address: addrExpired, ToolName: "run_op", CallID: "call-expired"})
		if err != nil || v1.Kind != plugin.VerdictAllow {
			t.Fatalf("PreCall call-expired = (%+v, %v), want allow", v1, err)
		}
		now = t0.Add(2 * time.Minute)
		if err := consumer.Apply(ctx, addrExpired, plugin.CommittedFact{
			ID:        "cmd-expired",
			Timestamp: t0,
			Type:      event.TypeActionCommand,
			Meta:      map[string]string{"tool": "run_op", "governance.level": string(RiskHigh), "call_id": "call-expired"},
		}); err != nil {
			t.Fatalf("Apply cmd-expired = %v", err)
		}
		if got, err := testConsumerBudgetUsage(ctx, consumer, addrExpired, RiskHigh); err != nil || got != 0 {
			t.Fatalf("usage for stale fact after expired pending = (%d, %v), want 0", got, err)
		}

		addrHistoric := event.Address{AgentID: "worker", SessionID: "sess-historic-replay"}
		if err := consumer.Apply(ctx, addrHistoric, plugin.CommittedFact{
			ID:        "cmd-historic",
			Timestamp: now.Add(-2 * time.Minute),
			Type:      event.TypeActionCommand,
			Meta:      map[string]string{"tool": "run_op", "governance.level": string(RiskHigh), "call_id": "call-historic"},
		}); err != nil {
			t.Fatalf("Apply cmd-historic = %v", err)
		}
		if got, err := testConsumerBudgetUsage(ctx, consumer, addrHistoric, RiskHigh); err != nil || got != 0 {
			t.Fatalf("usage for out-of-window replay without pending = (%d, %v), want 0", got, err)
		}

		addrLive := event.Address{AgentID: "worker", SessionID: "sess-live-pending-old-ts"}
		_, vLive, err := policy.PreCall(ctx, plugin.CallPayload{Address: addrLive, ToolName: "run_op", CallID: "call-live"})
		if err != nil || vLive.Kind != plugin.VerdictAllow {
			t.Fatalf("PreCall call-live = (%+v, %v), want allow", vLive, err)
		}
		if err := consumer.Apply(ctx, addrLive, plugin.CommittedFact{
			ID:        "cmd-live-old-ts",
			Timestamp: now.Add(-2 * time.Minute),
			Type:      event.TypeActionCommand,
			Meta:      map[string]string{"tool": "run_op", "governance.level": string(RiskHigh), "call_id": "call-live"},
		}); err != nil {
			t.Fatalf("Apply cmd-live-old-ts = %v", err)
		}
		if got, err := testConsumerBudgetUsage(ctx, consumer, addrLive, RiskHigh); err != nil || got != 1 {
			t.Fatalf("usage for live pending with old fact timestamp = (%d, %v), want 1", got, err)
		}
	})

	t.Run("task_fact_wire_decodes_call_id_contract", func(t *testing.T) {
		raw := []byte(`{"transition":"admitted","call_id":"call-top","tool":"run_op","level":"high","spec":{"CallID":"call-spec-camel","call_id":"call-spec-snake","tool":"spec_op","description":"run_op"}}`)
		var wire taskFactWire
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatalf("json.Unmarshal(taskFactWire) = %v", err)
		}
		if wire.Transition != taskTransitionAdmitted || wire.CallID != "call-top" || wire.Tool != "run_op" || wire.Level != "high" {
			t.Fatalf("taskFactWire top-level fields = %+v, want call-top/run_op/high", wire)
		}
		if wire.Spec.CallID != "call-spec-camel" || wire.Spec.CallIDSnake != "call-spec-snake" || wire.Spec.Tool != "spec_op" || wire.Spec.Description != "run_op" {
			t.Fatalf("taskFactWire spec fields = %+v, want call-spec-camel/call-spec-snake/spec_op/run_op", wire.Spec)
		}
	})
}

func TestGovernanceRiskUpgradeSpecToolScopingAndSnapshot(t *testing.T) {
	ctx := context.Background()

	t.Run("task_admitted_medium_upgrades_to_high_on_action_command_without_double_count", func(t *testing.T) {
		now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{
				{Tool: "exec_run", Level: RiskHigh},
			},
			Budget: &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 1, MaxMediumRisk: 2},
			Clock:  func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}
		consumer := policy.Consumer()
		addr := event.Address{AgentID: "worker", SessionID: "sess-upgrade"}

		_, v1, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "exec_run", CallID: "call-hi-1"})
		if err != nil || !v1.IsAllow() {
			t.Fatalf("initial PreCall exec_run = (%+v, %v), want allow", v1, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-admit-hi-1",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-hi-1","spec":{"CallID":"call-hi-1","Description":"delegate call-hi-1 to action"}}`),
		}); err != nil {
			t.Fatalf("Apply task admitted = %v", err)
		}

		if med, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskMedium); err != nil || med != 1 {
			t.Fatalf("medium usage after generic TaskAdmitted = (%d, %v), want 1", med, err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || hi != 0 {
			t.Fatalf("high usage after generic TaskAdmitted = (%d, %v), want 0", hi, err)
		}

		_, vRace, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "exec_run", CallID: "call-hi-race"})
		if err != nil || vRace.Kind != plugin.VerdictDeny || vRace.Reason != budgetGateReason {
			t.Fatalf("concurrent PreCall while high pending awaits upgrade = (%+v, %v), want budget deny", vRace, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-hi-1",
			Timestamp: now.Add(time.Second),
			Type:      event.TypeActionCommand,
			Meta: map[string]string{
				"tool":             "exec_run",
				"governance.level": string(RiskHigh),
				"call_id":          "call-hi-1",
			},
		}); err != nil {
			t.Fatalf("Apply action command = %v", err)
		}

		if hi, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || hi != 1 {
			t.Fatalf("high usage after upgrade = (%d, %v), want 1", hi, err)
		}
		if med, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskMedium); err != nil || med != 0 {
			t.Fatalf("medium usage after upgrade = (%d, %v), want 0", med, err)
		}

		_, v2, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "exec_run", CallID: "call-hi-2"})
		if err != nil || v2.Kind != plugin.VerdictDeny || v2.Reason != budgetGateReason {
			t.Fatalf("second exec_run PreCall after upgrade = (%+v, %v), want budget deny", v2, err)
		}

		_, vMed, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "plain_op", CallID: "call-med-1"})
		if err != nil || !vMed.IsAllow() {
			t.Fatalf("medium PreCall after upgrade returned medium slot = (%+v, %v), want allow", vMed, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-admit-hi-1-dup",
			Timestamp: now.Add(2 * time.Second),
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-hi-1","spec":{"CallID":"call-hi-1","Description":"delegate call-hi-1 to action"}}`),
		}); err != nil {
			t.Fatalf("Apply trailing lower-level TaskAdmitted = %v", err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || hi != 1 {
			t.Fatalf("high usage after trailing duplicate = (%d, %v), want 1", hi, err)
		}
		if med, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskMedium); err != nil || med != 0 {
			t.Fatalf("medium usage after trailing duplicate = (%d, %v), want 0", med, err)
		}
	})

	t.Run("task_admitted_spec_tool_grades_directly_over_description", func(t *testing.T) {
		now := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{
				{Tool: "exec_run", Level: RiskHigh},
				{Tool: "read_file", Level: RiskLow},
			},
			Budget: &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 1, MaxMediumRisk: 5},
			Clock:  func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}
		consumer := policy.Consumer()
		addr := event.Address{AgentID: "worker", SessionID: "sess-spec-tool"}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-low-spec-tool",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-low","spec":{"CallID":"call-low-1","tool":"read_file","Description":"exec_run"}}`),
		}); err != nil {
			t.Fatalf("Apply low spec.tool = %v", err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || hi != 0 {
			t.Fatalf("high usage after low spec.tool = (%d, %v), want 0", hi, err)
		}
		if med, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskMedium); err != nil || med != 0 {
			t.Fatalf("medium usage after low spec.tool = (%d, %v), want 0", med, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-hi-spec-tool",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-hi","spec":{"CallID":"call-spec-1","tool":"exec_run","Description":"delegate call-spec-1 to action"}}`),
		}); err != nil {
			t.Fatalf("Apply high spec.tool = %v", err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || hi != 1 {
			t.Fatalf("high usage after spec.tool=exec_run = (%d, %v), want 1", hi, err)
		}
		if med, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskMedium); err != nil || med != 0 {
			t.Fatalf("medium usage after spec.tool=exec_run = (%d, %v), want 0", med, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-spec-1",
			Timestamp: now.Add(time.Second),
			Type:      event.TypeActionCommand,
			Meta: map[string]string{
				"tool":             "exec_run",
				"governance.level": string(RiskHigh),
				"call_id":          "call-spec-1",
			},
		}); err != nil {
			t.Fatalf("Apply matching action command = %v", err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || hi != 1 {
			t.Fatalf("high usage after spec.tool+command = (%d, %v), want 1", hi, err)
		}

		_, blocked, err := policy.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "exec_run", CallID: "call-spec-2"})
		if err != nil || blocked.Kind != plugin.VerdictDeny || blocked.Reason != budgetGateReason {
			t.Fatalf("second exec_run PreCall = (%+v, %v), want budget deny", blocked, err)
		}
	})

	t.Run("snapshot_restore_preserves_charged_and_upgraded_levels", func(t *testing.T) {
		now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
		cfg := PolicyConfig{
			RiskRules: []ToolRiskRule{{Tool: "exec_run", Level: RiskHigh}},
			Budget:    &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 1, MaxMediumRisk: 5},
			Clock:     func() time.Time { return now },
		}
		p1, err := NewPolicy(cfg)
		if err != nil {
			t.Fatalf("NewPolicy p1 = %v", err)
		}
		addr := event.Address{AgentID: "worker", SessionID: "sess-snap-upgrade"}

		if err := p1.Consumer().Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-snap-1",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-snap-1","spec":{"CallID":"call-snap-1","InvocationID":"inv-1","Description":"delegate call-snap-1 to action"}}`),
		}); err != nil {
			t.Fatalf("p1 Apply TaskAdmitted = %v", err)
		}
		midSnap, err := p1.Consumer().Snapshot(ctx, addr)
		if err != nil {
			t.Fatalf("p1 Snapshot = %v", err)
		}

		p2, err := NewPolicy(cfg)
		if err != nil {
			t.Fatalf("NewPolicy p2 = %v", err)
		}
		if err := p2.Consumer().Restore(ctx, addr, midSnap); err != nil {
			t.Fatalf("p2 Restore = %v", err)
		}
		if err := p2.Consumer().Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-snap-1",
			Timestamp: now.Add(time.Second),
			Type:      event.TypeActionCommand,
			Meta: map[string]string{
				"tool":             "exec_run",
				"governance.level": string(RiskHigh),
				"call_id":          "call-snap-1",
				"decision_id":      "dec-1",
			},
		}); err != nil {
			t.Fatalf("p2 Apply TypeActionCommand = %v", err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, p2.Consumer(), addr, RiskHigh); err != nil || hi != 1 {
			t.Fatalf("p2 high usage after restore+upgrade = (%d, %v), want 1", hi, err)
		}
		if med, err := testConsumerBudgetUsage(ctx, p2.Consumer(), addr, RiskMedium); err != nil || med != 0 {
			t.Fatalf("p2 medium usage after restore+upgrade = (%d, %v), want 0", med, err)
		}

		upgradedSnap, err := p2.Consumer().Snapshot(ctx, addr)
		if err != nil {
			t.Fatalf("p2 Snapshot = %v", err)
		}
		p3, err := NewPolicy(cfg)
		if err != nil {
			t.Fatalf("NewPolicy p3 = %v", err)
		}
		if err := p3.Consumer().Restore(ctx, addr, upgradedSnap); err != nil {
			t.Fatalf("p3 Restore = %v", err)
		}
		if err := p3.Consumer().Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-snap-1-replay-alt-id",
			Timestamp: now.Add(2 * time.Second),
			Type:      event.TypeActionCommand,
			Meta: map[string]string{
				"tool":             "exec_run",
				"governance.level": string(RiskHigh),
				"call_id":          "call-snap-1",
				"decision_id":      "dec-1",
			},
		}); err != nil {
			t.Fatalf("p3 Apply duplicate after restore = %v", err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, p3.Consumer(), addr, RiskHigh); err != nil || hi != 1 {
			t.Fatalf("p3 high usage after restore+duplicate = (%d, %v), want 1", hi, err)
		}
		if med, err := testConsumerBudgetUsage(ctx, p3.Consumer(), addr, RiskMedium); err != nil || med != 0 {
			t.Fatalf("p3 medium usage after restore+duplicate = (%d, %v), want 0", med, err)
		}
		_, blocked, err := p3.PreCall(ctx, plugin.CallPayload{Address: addr, ToolName: "exec_run", CallID: "call-snap-2"})
		if err != nil || blocked.Kind != plugin.VerdictDeny || blocked.Reason != budgetGateReason {
			t.Fatalf("p3 PreCall after restore = (%+v, %v), want budget deny", blocked, err)
		}

		corruptPayloads := []string{
			`{"version":1,"budget":{"epoch":1,"buckets":{"high":[0,0,0,0],"medium":[0,0,0,0]}},"audits":[],"charged_calls":[{"call_id":"","level":"high","at":1}]}`,
			`{"version":1,"budget":{"epoch":1,"buckets":{"high":[0,0,0,0],"medium":[0,0,0,0]}},"audits":[],"charged_calls":[{"call_id":"c1","level":"low","at":1}]}`,
			`{"version":1,"budget":{"epoch":1,"buckets":{"high":[0,0,0,0],"medium":[0,0,0,0]}},"audits":[],"charged_calls":[{"call_id":"c1","level":"high","at":-1}]}`,
		}
		for i, payload := range corruptPayloads {
			if err := p3.Consumer().Restore(ctx, addr, []byte(payload)); !errors.Is(err, ErrCorruptState) {
				t.Fatalf("corrupt charged_calls[%d] = %v, want ErrCorruptState", i, err)
			}
		}
		if err := p3.Consumer().Restore(ctx, event.Address{}, upgradedSnap); !errors.Is(err, ErrCorruptState) {
			t.Fatalf("zero scope Restore with charged_calls = %v, want ErrCorruptState", err)
		}
		noBudget := newConsumer(nil, cfg.Clock)
		if err := noBudget.Restore(ctx, addr, []byte(`{"version":1,"budget":{"epoch":0,"buckets":{"high":[],"medium":[]}},"audits":[],"charged_calls":[{"call_id":"c1","level":"high","at":1}]}`)); !errors.Is(err, ErrCorruptState) {
			t.Fatalf("no-budget Restore with charged_calls = %v, want ErrCorruptState", err)
		}
	})

	t.Run("scoped_call_ids_separate_turns_while_deduping_paired_facts", func(t *testing.T) {
		now := time.Date(2026, 7, 1, 13, 0, 0, 0, time.UTC)
		policy, err := NewPolicy(PolicyConfig{
			RiskRules: []ToolRiskRule{{Tool: "exec_run", Level: RiskHigh}},
			Budget:    &BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 5, MaxMediumRisk: 10},
			Clock:     func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("NewPolicy = %v", err)
		}
		consumer := policy.Consumer()
		addr := event.Address{AgentID: "worker", SessionID: "sess-scoped-calls"}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-turn-1",
			Timestamp: now,
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-1","spec":{"CallID":"call_1","InvocationID":"inv-1","DedupKey":"inst\u0000inv-1\u0000dec-1\u0000call_1:delegate","Description":"delegate call_1 to worker"}}`),
		}); err != nil {
			t.Fatalf("Apply turn 1 task = %v", err)
		}
		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-turn-1",
			Timestamp: now.Add(time.Second),
			Type:      event.TypeActionCommand,
			Meta:      map[string]string{"tool": "exec_run", "governance.level": string(RiskHigh)},
			Body:      []byte(`{"call_id":"call_1","invocation_id":"inv-1","decision_id":"dec-1"}`),
		}); err != nil {
			t.Fatalf("Apply turn 1 cmd = %v", err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || hi != 1 {
			t.Fatalf("high usage after turn 1 = (%d, %v), want 1", hi, err)
		}
		if med, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskMedium); err != nil || med != 0 {
			t.Fatalf("medium usage after turn 1 = (%d, %v), want 0", med, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "task-turn-2",
			Timestamp: now.Add(2 * time.Second),
			Type:      taskRecordFactType,
			Body:      []byte(`{"transition":"admitted","task_id":"t-2","spec":{"CallID":"call_1","InvocationID":"inv-1","DedupKey":"inst\u0000inv-1\u0000dec-2\u0000call_1:delegate","Description":"delegate call_1 to worker"}}`),
		}); err != nil {
			t.Fatalf("Apply turn 2 task = %v", err)
		}
		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-turn-2",
			Timestamp: now.Add(3 * time.Second),
			Type:      event.TypeActionCommand,
			Meta:      map[string]string{"tool": "exec_run", "governance.level": string(RiskHigh)},
			Body:      []byte(`{"call_id":"call_1","invocation_id":"inv-1","decision_id":"dec-2"}`),
		}); err != nil {
			t.Fatalf("Apply turn 2 cmd = %v", err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || hi != 2 {
			t.Fatalf("high usage after second decision reusing call_1 = (%d, %v), want 2", hi, err)
		}
		if med, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskMedium); err != nil || med != 0 {
			t.Fatalf("medium usage after second decision reusing call_1 = (%d, %v), want 0", med, err)
		}

		if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
			ID:        "cmd-turn-3",
			Timestamp: now.Add(4 * time.Second),
			Type:      event.TypeActionCommand,
			Meta:      map[string]string{"tool": "exec_run", "governance.level": string(RiskHigh), "call_id": "call_1", "invocation_id": "inv-2"},
		}); err != nil {
			t.Fatalf("Apply turn 3 cmd = %v", err)
		}
		if hi, err := testConsumerBudgetUsage(ctx, consumer, addr, RiskHigh); err != nil || hi != 3 {
			t.Fatalf("high usage after second invocation reusing call_1 = (%d, %v), want 3", hi, err)
		}
	})

	t.Run("budget_upgrade_across_bucket_roll_preserves_single_total", func(t *testing.T) {
		base := time.Date(2026, 7, 1, 14, 0, 0, 0, time.UTC)
		now := base
		budget := NewBudgetManager(
			BudgetConfig{Window: time.Hour, BucketCount: 4, MaxHighRisk: 2, MaxMediumRisk: 5},
			WithBudgetClock(func() time.Time { return now }),
		)

		t1 := base.Add(14*time.Minute + 59*time.Second)
		now = t1
		if !budget.AdmitAt(RiskMedium, t1) {
			t.Fatal("AdmitAt(RiskMedium) = false, want true")
		}

		now = base.Add(15*time.Minute + time.Second)
		if !budget.UpgradeAt(RiskMedium, RiskHigh, t1) {
			t.Fatal("UpgradeAt(RiskMedium, RiskHigh, t1) = false, want true")
		}
		if got := testBudgetUsage(budget, RiskHigh); got != 1 {
			t.Fatalf("high usage after roll upgrade = %d, want 1", got)
		}
		if got := testBudgetUsage(budget, RiskMedium); got != 0 {
			t.Fatalf("medium usage after roll upgrade = %d, want 0", got)
		}
		if budget.UpgradeAt(RiskHigh, RiskMedium, t1) {
			t.Fatal("UpgradeAt downgrade returned true, want false")
		}
		if budget.UpgradeAt(RiskHigh, RiskHigh, t1) {
			t.Fatal("UpgradeAt same level returned true, want false")
		}
	})
}
