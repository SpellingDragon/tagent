package plugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/telemetry"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

type silentTelemetryLogger struct{}

func (silentTelemetryLogger) Debug(...any)          {}
func (silentTelemetryLogger) Debugf(string, ...any) {}
func (silentTelemetryLogger) Info(...any)           {}
func (silentTelemetryLogger) Infof(string, ...any)  {}
func (silentTelemetryLogger) Warn(...any)           {}
func (silentTelemetryLogger) Warnf(string, ...any)  {}
func (silentTelemetryLogger) Error(...any)          {}
func (silentTelemetryLogger) Errorf(string, ...any) {}
func (silentTelemetryLogger) Fatal(...any)          {}
func (silentTelemetryLogger) Fatalf(string, ...any) {}

// TestGovernanceHoldDelegatesTicketMintingAndFlowCollectsModuleDiagnostics pins delegated hold tickets and module diagnostics.
func TestGovernanceHoldDelegatesTicketMintingAndFlowCollectsModuleDiagnostics(t *testing.T) {
	ctx := context.Background()
	pol, err := governance.NewPolicy(governance.PolicyConfig{
		RiskRules: []governance.ToolRiskRule{{
			Tool:   "deploy_prod",
			Level:  governance.RiskHigh,
			Action: "hold",
			ID:     "gov.deploy.hold",
			Reason: "prod deploy needs approval",
		}},
	})
	if err != nil || pol.Name() != governance.ModuleName {
		t.Fatalf("NewPolicy = (%v, %v), want policy named %q", pol, err, governance.ModuleName)
	}
	addr := event.Address{AgentID: "agent-policy", SessionID: "sess-policy"}
	held, verdict, err := pol.PreCall(ctx, plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-policy-hold",
		ToolName:  "deploy_prod",
		Arguments: []byte(`{"env":"prod"}`),
	})
	if err != nil || verdict.Kind != plugin.VerdictAllow || held.Meta[plugin.MetaHoldRequested] != "true" {
		t.Fatalf("PreCall(deploy_prod) = (%+v, %+v, %v), want delegated hold allow with %s=true", held, verdict, err, plugin.MetaHoldRequested)
	}
	if held.Meta[plugin.MetaHoldReason] != "prod deploy needs approval" || held.Meta[plugin.MetaHoldRule] != "gov.deploy.hold" ||
		held.Meta[plugin.MetaHoldRisk] != string(governance.RiskHigh) {
		t.Fatalf("PreCall(deploy_prod) meta = %+v, want delegated hold marker for gov.deploy.hold", held.Meta)
	}
	verifySingleLayerHoldAndDiagnostics(t, ctx)
	verifyCrossLayerCombineFlowsAndDiagnostics(t, ctx)
	verifyModuleEnvPortsAndPackageBoundaries(t, ctx)
}

// TestGovernanceHoldFailsClosedWhenNoApproverMounted pins fail-closed denial without an approval module.
func TestGovernanceHoldFailsClosedWhenNoApproverMounted(t *testing.T) {
	ctx := context.Background()
	verifyUnwiredHoldFailsClosed(t, ctx)
	verifyDiagnosticsErrorAndCancel(t, ctx)
	verifyModuleInvalidParamsRefused(t, ctx)
}

func governanceHoldMountParams() map[string]any {
	return map[string]any{
		"risk_rules": []any{
			map[string]any{
				"tool":   "deploy_prod",
				"level":  "high",
				"action": "hold",
				"rule":   "gov.deploy.hold",
				"reason": "prod deploy needs approval",
			},
			map[string]any{
				"tool":   "drop_cluster",
				"level":  "critical",
				"action": "hold",
				"rule":   "gov.cluster.hold",
				"reason": "critical cluster op needs approval",
			},
		},
	}
}

func approvalModuleFunc(approvals *approval.ApprovalManager) plugin.Module {
	return plugin.ModuleFunc{
		ModuleName: approval.ApprovalConsumerName,
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:      approval.ApprovalConsumerName,
				CallHooks: []plugin.CallHook{approvals.CallHook()},
				Consumers: []plugin.StatefulConsumer{approvals},
			}, nil
		},
	}
}

func findGovernanceConsumer(t *testing.T, consumers []plugin.StatefulConsumer) *governance.Consumer {
	t.Helper()
	for _, consumer := range consumers {
		if gov, ok := consumer.(*governance.Consumer); ok {
			return gov
		}
	}
	t.Fatalf("governance consumer not found in %d consumers", len(consumers))
	return nil
}

func hasApprovalAudit(records []governance.DenialRecord, toolName string) bool {
	for _, rec := range records {
		if rec.Subtype == governance.SubtypeApproval && rec.ToolName == toolName {
			return true
		}
	}
	return false
}

func hasPersistedApprovalTicket(t *testing.T, records []durable.FactRecord, ticketID string) bool {
	t.Helper()
	for _, rec := range records {
		var req approval.ApprovalRequest
		if err := json.Unmarshal(rec.Body, &req); err != nil {
			continue
		}
		if req.ID == ticketID {
			return true
		}
	}
	return false
}

func verifySingleLayerHoldAndDiagnostics(t *testing.T, ctx context.Context) {
	t.Helper()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        t.TempDir(),
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("OpenFactStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	approvals := approval.NewApprovalManager("", time.Hour)
	if err := approvals.BindStore(ctx, store); err != nil {
		t.Fatalf("BindStore: %v", err)
	}

	var observedFacts []plugin.FactObservation
	sink := telemetry.FactSinkFunc(func(_ context.Context, fact plugin.FactObservation) error {
		observedFacts = append(observedFacts, fact)
		return nil
	})

	reg := plugin.NewRegistry()
	if err := reg.Register(governance.NewModule()); err != nil {
		t.Fatalf("Register(governance): %v", err)
	}
	if err := reg.Register(approvalModuleFunc(approvals)); err != nil {
		t.Fatalf("Register(approval): %v", err)
	}
	if err := reg.Register(telemetry.NewModule(telemetry.WithSink(sink), telemetry.WithLogger(silentTelemetryLogger{}))); err != nil {
		t.Fatalf("Register(telemetry): %v", err)
	}

	flow, err := reg.BuildAll(ctx, plugin.ModuleEnv{AgentID: "agent-gov"}, []plugin.MountSpec{
		{Name: governance.ModuleName, With: governanceHoldMountParams()},
		{Name: approval.ApprovalConsumerName},
		{Name: telemetry.ModuleName},
	})
	if err != nil {
		t.Fatalf("BuildAll: %v", err)
	}
	defer func() { _ = flow.Close(ctx) }()

	addr := event.Address{AgentID: "agent-gov", SessionID: "sess-single"}
	highCall := plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-high-1",
		ToolName:  "deploy_prod",
		Arguments: []byte(`{"env":"prod"}`),
	}
	_, highVerdict, err := flow.Call(ctx, highCall)
	if err != nil {
		t.Fatalf("flow.Call(high): %v", err)
	}
	if highVerdict.Kind != plugin.VerdictHold || highVerdict.Ref == "" || highVerdict.Rule != "gov.deploy.hold" {
		t.Fatalf("high hold verdict = %+v, want VerdictHold with non-empty Ref and gov.deploy.hold", highVerdict)
	}

	pending := approvals.Pending()
	if len(pending) != 1 || pending[0].ID != highVerdict.Ref {
		t.Fatalf("approvals.Pending() = %+v, want unique ticket %q", pending, highVerdict.Ref)
	}

	critCall := plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-crit-1",
		ToolName:  "drop_cluster",
		Arguments: []byte(`{"cluster":"main"}`),
	}
	_, critVerdict, err := flow.Call(ctx, critCall)
	if err != nil {
		t.Fatalf("flow.Call(critical): %v", err)
	}
	if critVerdict.Kind != plugin.VerdictHold || critVerdict.Ref == "" || critVerdict.Rule != "gov.cluster.hold" {
		t.Fatalf("critical hold verdict = %+v, want VerdictHold with non-empty Ref and gov.cluster.hold", critVerdict)
	}
	if critVerdict.Ref == highVerdict.Ref {
		t.Fatalf("critical hold reused high ticket %q, want distinct ticket", critVerdict.Ref)
	}

	persisted, err := store.Scan(ctx, durable.ScanQuery{
		Scope: durable.Session(addr),
		Types: []string{approval.ApprovalRecordType},
	})
	if err != nil {
		t.Fatalf("store.Scan(session): %v", err)
	}
	if !hasPersistedApprovalTicket(t, persisted, highVerdict.Ref) || !hasPersistedApprovalTicket(t, persisted, critVerdict.Ref) {
		t.Fatalf("persisted session records (%d) miss minted tickets (%q, %q)", len(persisted), highVerdict.Ref, critVerdict.Ref)
	}

	govConsumer := findGovernanceConsumer(t, flow.Consumers)
	audits := govConsumer.Records(addr)
	if !hasApprovalAudit(audits, "deploy_prod") || !hasApprovalAudit(audits, "drop_cluster") {
		t.Fatalf("governance audits = %+v, want SubtypeApproval for deploy_prod and drop_cluster", audits)
	}

	if _, err := approvals.Decide(highVerdict.Ref, approval.ApprovalApproved, "operator"); err != nil {
		t.Fatalf("Decide(approve): %v", err)
	}
	resubmittedHigh := highCall
	resubmittedHigh.CallID = "call-high-2"
	allowedPayload, allowVerdict, err := flow.Call(ctx, resubmittedHigh)
	if err != nil {
		t.Fatalf("flow.Call(approved resubmit): %v", err)
	}
	if allowVerdict.Kind != plugin.VerdictAllow {
		t.Fatalf("approved resubmit verdict = %+v, want VerdictAllow", allowVerdict)
	}
	if _, stillSet := allowedPayload.Meta[plugin.MetaHoldRequested]; stillSet {
		t.Fatalf("approved payload still carries %s", plugin.MetaHoldRequested)
	}
	if allowedPayload.Meta["approval.id"] != highVerdict.Ref {
		t.Fatalf("approved payload approval.id = %q, want %q", allowedPayload.Meta["approval.id"], highVerdict.Ref)
	}

	if _, err := approvals.Decide(critVerdict.Ref, approval.ApprovalDenied, "operator"); err != nil {
		t.Fatalf("Decide(deny): %v", err)
	}
	resubmittedCrit := critCall
	resubmittedCrit.CallID = "call-crit-2"
	_, deniedVerdict, err := flow.Call(ctx, resubmittedCrit)
	if err != nil {
		t.Fatalf("flow.Call(denied resubmit): %v", err)
	}
	if deniedVerdict.Kind != plugin.VerdictDeny {
		t.Fatalf("denied resubmit verdict = %+v, want VerdictDeny", deniedVerdict)
	}

	for _, rec := range persisted[:2] {
		obs := plugin.FactObservation{
			Scope:     addr,
			AgentID:   addr.AgentID,
			SessionID: addr.SessionID,
			Record: plugin.CommittedFact{
				ID:        rec.Header.ID,
				Seq:       rec.Header.Seq,
				Timestamp: rec.Header.Timestamp,
				Type:      rec.Header.Type,
				Body:      rec.Body,
			},
		}
		if err := flow.Observe(ctx, obs); err != nil {
			t.Fatalf("flow.Observe(%s): %v", rec.Header.ID, err)
		}
	}
	if len(observedFacts) != 2 {
		t.Fatalf("telemetry sink observed %d facts, want 2", len(observedFacts))
	}

	diag, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("flow.Diagnostics: %v", err)
	}
	if _, present := diag[approval.ApprovalConsumerName]; present {
		t.Fatalf("Diagnostics included module %q with nil Diagnostics func: %+v", approval.ApprovalConsumerName, diag)
	}
	telSnap, ok := diag[telemetry.ModuleName].(telemetry.DiagnosticsSnapshot)
	if !ok {
		t.Fatalf("Diagnostics[%q] type = %T, want telemetry.DiagnosticsSnapshot", telemetry.ModuleName, diag[telemetry.ModuleName])
	}
	if !telSnap.Observer || !telSnap.SinkWired || telSnap.Observed != 2 || telSnap.Errors != 0 {
		t.Fatalf("telemetry DiagnosticsSnapshot = %+v, want observer=true sink=true observed=2 errors=0", telSnap)
	}
	govSnap, ok := diag[governance.ModuleName].(governance.DiagnosticsSnapshot)
	if !ok {
		t.Fatalf("Diagnostics[%q] type = %T, want governance.DiagnosticsSnapshot", governance.ModuleName, diag[governance.ModuleName])
	}
	if govSnap.RuleCount != 2 || govSnap.Scopes != 1 || govSnap.AuditCount < 2 {
		t.Fatalf("governance DiagnosticsSnapshot = %+v, want rules=2 scopes=1 audits>=2", govSnap)
	}

	diag[telemetry.ModuleName] = "tampered"
	diag["injected"] = 42
	diagAgain, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("second flow.Diagnostics: %v", err)
	}
	if _, injected := diagAgain["injected"]; injected {
		t.Fatalf("mutating returned diagnostics map polluted next Diagnostics call: %+v", diagAgain)
	}
	if snapAgain, ok := diagAgain[telemetry.ModuleName].(telemetry.DiagnosticsSnapshot); !ok || snapAgain.Observed != 2 {
		t.Fatalf("second Diagnostics[%q] = %#v, want untouched telemetry snapshot", telemetry.ModuleName, diagAgain[telemetry.ModuleName])
	}

	var nilFlow *plugin.Flow
	nilDiag, err := nilFlow.Diagnostics(ctx)
	if err != nil || nilDiag == nil || len(nilDiag) != 0 {
		t.Fatalf("nil Flow Diagnostics = (%#v, %v), want empty non-nil map and nil error", nilDiag, err)
	}
}

func verifyCrossLayerCombineFlowsAndDiagnostics(t *testing.T, ctx context.Context) {
	t.Helper()
	if plugin.CombineFlows(nil, nil) != nil {
		t.Fatal("CombineFlows(nil, nil) != nil, want nil")
	}

	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        t.TempDir(),
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("OpenFactStore(cross): %v", err)
	}
	defer func() { _ = store.Close() }()

	approvals := approval.NewApprovalManager("", time.Hour)
	if err := approvals.BindStore(ctx, store); err != nil {
		t.Fatalf("BindStore(cross): %v", err)
	}

	var closeOrder []string
	runReg := plugin.NewRegistry()
	if err := runReg.Register(governance.NewModule()); err != nil {
		t.Fatalf("Register(governance): %v", err)
	}
	if err := runReg.Register(telemetry.NewModule(
		telemetry.WithLogger(silentTelemetryLogger{}),
		telemetry.WithCloser(func(context.Context) error {
			closeOrder = append(closeOrder, "run-telemetry")
			return nil
		}),
	)); err != nil {
		t.Fatalf("Register(telemetry): %v", err)
	}
	if err := runReg.Register(plugin.ModuleFunc{
		ModuleName: "shared-probe",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:        "shared-probe",
				Diagnostics: func(context.Context) (any, error) { return "run-layer", nil },
				Close: func(context.Context) error {
					closeOrder = append(closeOrder, "run-probe")
					return nil
				},
			}, nil
		},
	}); err != nil {
		t.Fatalf("Register(shared-probe): %v", err)
	}
	runFlow, err := runReg.BuildAll(ctx, plugin.ModuleEnv{AgentID: "agent-cross"}, []plugin.MountSpec{
		{Name: governance.ModuleName, With: governanceHoldMountParams()},
		{Name: telemetry.ModuleName},
		{Name: "shared-probe"},
	})
	if err != nil {
		t.Fatalf("runReg.BuildAll: %v", err)
	}

	agentReg := plugin.NewRegistry()
	if err := agentReg.Register(approvalModuleFunc(approvals)); err != nil {
		t.Fatalf("Register(approval): %v", err)
	}
	if err := agentReg.Register(plugin.ModuleFunc{
		ModuleName: "shared-probe",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name:        "shared-probe",
				Diagnostics: func(context.Context) (any, error) { return "agent-layer", nil },
				Close: func(context.Context) error {
					closeOrder = append(closeOrder, "agent-probe")
					return nil
				},
			}, nil
		},
	}); err != nil {
		t.Fatalf("Register(agent shared-probe): %v", err)
	}
	agentFlow, err := agentReg.BuildAll(ctx, plugin.ModuleEnv{AgentID: "agent-cross"}, []plugin.MountSpec{
		{Name: approval.ApprovalConsumerName},
		{Name: "shared-probe"},
	})
	if err != nil {
		t.Fatalf("agentReg.BuildAll: %v", err)
	}

	combined := plugin.CombineFlows(nil, runFlow, nil, agentFlow)
	if combined == nil {
		t.Fatal("CombineFlows(runFlow, agentFlow) = nil, want composed flow")
	}

	addr := event.Address{AgentID: "agent-cross", SessionID: "sess-cross"}
	call := plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-cross-1",
		ToolName:  "deploy_prod",
		Arguments: []byte(`{"env":"staging"}`),
	}
	_, holdVerdict, err := combined.Call(ctx, call)
	if err != nil {
		t.Fatalf("combined.Call(hold): %v", err)
	}
	if holdVerdict.Kind != plugin.VerdictHold || holdVerdict.Ref == "" {
		t.Fatalf("cross-layer hold verdict = %+v, want VerdictHold with minted Ref", holdVerdict)
	}
	persisted, err := store.Scan(ctx, durable.ScanQuery{
		Scope: durable.Session(addr),
		Types: []string{approval.ApprovalRecordType},
	})
	if err != nil || !hasPersistedApprovalTicket(t, persisted, holdVerdict.Ref) {
		t.Fatalf("cross-layer persisted approval records (%d, %v) miss ticket %q", len(persisted), err, holdVerdict.Ref)
	}

	if _, err := approvals.Decide(holdVerdict.Ref, approval.ApprovalApproved, "operator"); err != nil {
		t.Fatalf("Decide(cross approve): %v", err)
	}
	resubmitted := call
	resubmitted.CallID = "call-cross-2"
	allowedPayload, allowVerdict, err := combined.Call(ctx, resubmitted)
	if err != nil || allowVerdict.Kind != plugin.VerdictAllow {
		t.Fatalf("cross-layer approved call = (%+v, %v), want VerdictAllow", allowVerdict, err)
	}
	if _, stillSet := allowedPayload.Meta[plugin.MetaHoldRequested]; stillSet {
		t.Fatalf("cross-layer approved payload still carries %s", plugin.MetaHoldRequested)
	}
	if allowedPayload.Meta["approval.id"] != holdVerdict.Ref {
		t.Fatalf("cross-layer approval.id = %q, want %q", allowedPayload.Meta["approval.id"], holdVerdict.Ref)
	}

	if err := combined.Observe(ctx, plugin.FactObservation{
		Scope:     addr,
		AgentID:   addr.AgentID,
		SessionID: addr.SessionID,
		Record:    plugin.CommittedFact{ID: "evt-cross-1", Seq: 1, Type: event.TypeAgentOutput},
	}); err != nil {
		t.Fatalf("combined.Observe: %v", err)
	}
	diag, err := combined.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("combined.Diagnostics: %v", err)
	}
	if got := diag["shared-probe"]; got != "agent-layer" {
		t.Fatalf("combined Diagnostics[shared-probe] = %#v, want later flow override %q", got, "agent-layer")
	}
	if snap, ok := diag[telemetry.ModuleName].(telemetry.DiagnosticsSnapshot); !ok || snap.Observed != 1 {
		t.Fatalf("combined telemetry diagnostics = %#v, want observed=1", diag[telemetry.ModuleName])
	}
	if snap, ok := diag[governance.ModuleName].(governance.DiagnosticsSnapshot); !ok || snap.RuleCount != 2 {
		t.Fatalf("combined governance diagnostics = %#v, want RuleCount=2", diag[governance.ModuleName])
	}

	literalHoldFlow := &plugin.Flow{
		Call: func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, plugin.Hold("external approver parked", "approver", ""), nil
		},
	}
	wrappedLiteral := plugin.CombineFlows(literalHoldFlow)
	_, directHold, err := wrappedLiteral.Call(ctx, plugin.CallPayload{ToolName: "custom"})
	if err != nil || directHold.Kind != plugin.VerdictHold || directHold.Rule != "approver" {
		t.Fatalf("direct VerdictHold without MetaHoldRequested = (%+v, %v), want untouched VerdictHold", directHold, err)
	}

	if err := combined.Close(ctx); err != nil {
		t.Fatalf("combined.Close: %v", err)
	}
	if strings.Join(closeOrder, ",") != "agent-probe,run-probe,run-telemetry" {
		t.Fatalf("combined close order = %v, want [agent-probe run-probe run-telemetry]", closeOrder)
	}
}

func verifyModuleEnvPortsAndPackageBoundaries(t *testing.T, ctx context.Context) {
	t.Helper()
	lifecycleCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan struct{})
	close(ready)

	wantQueryTime := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	wantReceiptAt := time.Date(2026, 3, 4, 5, 6, 8, 0, time.UTC)
	addr := event.Address{AgentID: "agent-env", SessionID: "sess-env"}
	var (
		gotLifecycle context.Context
		gotReadyOpen bool
		gotQuery     plugin.FactQuery
		gotReadID    event.EventID
		gotCommit    event.Address
		gotInject    event.Address
	)
	env := plugin.ModuleEnv{
		AgentID:   "agent-env",
		WorkDir:   "/tmp/work",
		PromptDir: "/tmp/prompts",
		Lifecycle: lifecycleCtx,
		Ready:     ready,
		QueryFacts: func(_ context.Context, query plugin.FactQuery) ([]plugin.FactReference, error) {
			gotQuery = query
			return []plugin.FactReference{{
				ID:          "evt-ref-1",
				PartitionID: 2,
				Type:        event.TypeExternalInput,
				Timestamp:   wantQueryTime,
			}}, nil
		},
		ReadFact: func(_ context.Context, id event.EventID) (event.Event, error) {
			gotReadID = id
			return event.Event{Key: id, Type: event.TypeExternalInput}, nil
		},
		CommitFact: func(_ context.Context, scope event.Address, evt event.Event) (event.EventID, error) {
			gotCommit = scope
			return evt.Key, nil
		},
		InjectInput: func(_ context.Context, target event.Address, evt event.Event) (plugin.InjectReceipt, error) {
			gotInject = target
			return plugin.InjectReceipt{
				Key:     evt.Key,
				Outcome: "accepted",
				At:      wantReceiptAt,
				Reason:  "queued",
			}, nil
		},
	}

	reg := plugin.NewRegistry()
	if err := reg.Register(plugin.ModuleFunc{
		ModuleName: "env-probe",
		BuildFunc: func(buildCtx context.Context, got plugin.ModuleEnv, _ map[string]any) (plugin.Bundle, error) {
			gotLifecycle = got.Lifecycle
			select {
			case <-got.Ready:
				gotReadyOpen = true
			default:
			}
			refs, err := got.QueryFacts(buildCtx, plugin.FactQuery{
				PartitionIDs: []int{2},
				StartTime:    wantQueryTime,
				Descending:   true,
				Limit:        5,
			})
			if err != nil || len(refs) != 1 || refs[0].ID != "evt-ref-1" {
				t.Fatalf("QueryFacts = (%+v, %v), want single evt-ref-1", refs, err)
			}
			evt, err := got.ReadFact(buildCtx, refs[0].ID)
			if err != nil || evt.Key != refs[0].ID {
				t.Fatalf("ReadFact = (%+v, %v), want evt-ref-1", evt, err)
			}
			committedID, err := got.CommitFact(buildCtx, addr, event.Event{Key: "evt-commit-1", Type: event.TypeGovernance})
			if err != nil || committedID != "evt-commit-1" {
				t.Fatalf("CommitFact = (%q, %v), want evt-commit-1", committedID, err)
			}
			receipt, err := got.InjectInput(buildCtx, addr, event.Event{Key: "evt-inject-1", Type: event.TypeExternalInput})
			if err != nil || receipt.Key != "evt-inject-1" || receipt.Outcome != "accepted" || !receipt.At.Equal(wantReceiptAt) || receipt.Reason != "queued" {
				t.Fatalf("InjectInput = (%+v, %v), want accepted receipt", receipt, err)
			}
			return plugin.Bundle{Name: "env-probe"}, nil
		},
	}); err != nil {
		t.Fatalf("Register(env-probe): %v", err)
	}
	flow, err := reg.BuildAll(ctx, env, []plugin.MountSpec{{Name: "env-probe"}})
	if err != nil {
		t.Fatalf("BuildAll(env-probe): %v", err)
	}
	_ = flow.Close(ctx)

	if gotLifecycle != lifecycleCtx || !gotReadyOpen {
		t.Fatalf("Lifecycle/Ready passthrough failed: lifecycle=%v ready=%v", gotLifecycle == lifecycleCtx, gotReadyOpen)
	}
	if len(gotQuery.PartitionIDs) != 1 || gotQuery.PartitionIDs[0] != 2 || !gotQuery.Descending || gotQuery.Limit != 5 {
		t.Fatalf("QueryFacts arg = %+v, want PartitionIDs=[2] Descending=true Limit=5", gotQuery)
	}
	if gotReadID != "evt-ref-1" || gotCommit != addr || gotInject != addr {
		t.Fatalf("port passthrough mismatch: read=%q commit=%+v inject=%+v", gotReadID, gotCommit, gotInject)
	}

	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	verifyPackageImports(t, filepath.Join(repoRoot, "features", "evolution", "governance"), func(imp string) bool {
		return imp == "github.com/SpellingDragon/tagent/runtime/task/approval" ||
			strings.HasPrefix(imp, "github.com/SpellingDragon/tagent/runtime/task/approval/")
	})
	verifyPackageImports(t, filepath.Join(repoRoot, "api", "plugin"), func(imp string) bool {
		if !strings.HasPrefix(imp, "github.com/SpellingDragon/tagent/") {
			return false
		}
		return imp != "github.com/SpellingDragon/tagent/api/event" && imp != "github.com/SpellingDragon/tagent/api/view"
	})
	verifyPackageImports(t, filepath.Join(repoRoot, "features", "telemetry"), func(imp string) bool {
		if !strings.HasPrefix(imp, "github.com/SpellingDragon/tagent/") {
			return false
		}
		return imp != "github.com/SpellingDragon/tagent/api/event" && imp != "github.com/SpellingDragon/tagent/api/plugin"
	})
}

func verifyPackageImports(t *testing.T, dir string, forbidden func(string) bool) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		for _, spec := range parsed.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("Unquote(%s): %v", spec.Path.Value, err)
			}
			if forbidden(path) {
				t.Fatalf("%s/%s imports forbidden package %q", dir, name, path)
			}
		}
	}
}

func verifyUnwiredHoldFailsClosed(t *testing.T, ctx context.Context) {
	t.Helper()
	addr := event.Address{AgentID: "agent-unwired", SessionID: "sess-unwired"}

	runGuardedTool := func(label string, flow *plugin.Flow, call plugin.CallPayload, wantRule, wantReason string) {
		t.Helper()
		executed := 0
		_, verdict, err := flow.Call(ctx, call)
		if err != nil {
			t.Fatalf("%s flow.Call error = %v, want nil with fail-closed VerdictDeny", label, err)
		}
		if verdict.IsAllow() {
			executed++
		}
		if verdict.Kind != plugin.VerdictDeny || !verdict.IsBlocking() {
			t.Fatalf("%s verdict = %+v, want fail-closed VerdictDeny", label, verdict)
		}
		if verdict.Rule != wantRule || verdict.Reason != wantReason {
			t.Fatalf("%s verdict rule/reason = (%q, %q), want (%q, %q)", label, verdict.Rule, verdict.Reason, wantRule, wantReason)
		}
		if executed != 0 {
			t.Fatalf("%s tool executed %d times, want 0", label, executed)
		}
	}

	buildGovOnly := func() *plugin.Flow {
		reg := plugin.NewRegistry()
		if err := reg.Register(governance.NewModule()); err != nil {
			t.Fatalf("Register(governance): %v", err)
		}
		flow, err := reg.BuildAll(ctx, plugin.ModuleEnv{AgentID: "agent-unwired"}, []plugin.MountSpec{
			{Name: governance.ModuleName, With: governanceHoldMountParams()},
		})
		if err != nil {
			t.Fatalf("BuildAll(gov-only): %v", err)
		}
		return flow
	}

	highCall := plugin.CallPayload{Address: addr, AgentID: addr.AgentID, CallID: "u-high", ToolName: "deploy_prod", Arguments: []byte(`{"env":"prod"}`)}
	critCall := plugin.CallPayload{Address: addr, AgentID: addr.AgentID, CallID: "u-crit", ToolName: "drop_cluster", Arguments: []byte(`{"cluster":"main"}`)}

	govOnly := buildGovOnly()
	defer func() { _ = govOnly.Close(ctx) }()
	runGuardedTool("single[governance] high", govOnly, highCall, "gov.deploy.hold", "prod deploy needs approval")
	runGuardedTool("single[governance] critical", govOnly, critCall, "gov.cluster.hold", "critical cluster op needs approval")

	bothReg := plugin.NewRegistry()
	if err := bothReg.Register(governance.NewModule()); err != nil {
		t.Fatalf("Register(governance): %v", err)
	}
	if err := bothReg.Register(telemetry.NewModule(telemetry.WithLogger(silentTelemetryLogger{}))); err != nil {
		t.Fatalf("Register(telemetry): %v", err)
	}
	govAndTel, err := bothReg.BuildAll(ctx, plugin.ModuleEnv{AgentID: "agent-unwired"}, []plugin.MountSpec{
		{Name: governance.ModuleName, With: governanceHoldMountParams()},
		{Name: telemetry.ModuleName},
	})
	if err != nil {
		t.Fatalf("BuildAll(gov+telemetry): %v", err)
	}
	defer func() { _ = govAndTel.Close(ctx) }()
	runGuardedTool("single[governance,telemetry] high", govAndTel, highCall, "gov.deploy.hold", "prod deploy needs approval")
	runGuardedTool("single[governance,telemetry] critical", govAndTel, critCall, "gov.cluster.hold", "critical cluster op needs approval")

	telOnlyReg := plugin.NewRegistry()
	if err := telOnlyReg.Register(telemetry.NewModule(telemetry.WithLogger(silentTelemetryLogger{}))); err != nil {
		t.Fatalf("Register(telemetry): %v", err)
	}
	telOnly, err := telOnlyReg.BuildAll(ctx, plugin.ModuleEnv{AgentID: "agent-unwired"}, []plugin.MountSpec{{Name: telemetry.ModuleName}})
	if err != nil {
		t.Fatalf("BuildAll(telemetry): %v", err)
	}
	crossUnwired := plugin.CombineFlows(buildGovOnly(), telOnly)
	defer func() { _ = crossUnwired.Close(ctx) }()
	runGuardedTool("CombineFlows(gov,telemetry) high", crossUnwired, highCall, "gov.deploy.hold", "prod deploy needs approval")
	runGuardedTool("CombineFlows(gov,telemetry) critical", crossUnwired, critCall, "gov.cluster.hold", "critical cluster op needs approval")

	approvals := approval.NewApprovalManager("", time.Hour)
	misorderedReg := plugin.NewRegistry()
	if err := misorderedReg.Register(approvalModuleFunc(approvals)); err != nil {
		t.Fatalf("Register(approval): %v", err)
	}
	if err := misorderedReg.Register(governance.NewModule()); err != nil {
		t.Fatalf("Register(governance): %v", err)
	}
	misordered, err := misorderedReg.BuildAll(ctx, plugin.ModuleEnv{AgentID: "agent-unwired"}, []plugin.MountSpec{
		{Name: approval.ApprovalConsumerName},
		{Name: governance.ModuleName, With: governanceHoldMountParams()},
	})
	if err != nil {
		t.Fatalf("BuildAll(misordered): %v", err)
	}
	defer func() { _ = misordered.Close(ctx) }()
	runGuardedTool("misordered[approval,governance] high", misordered, highCall, "gov.deploy.hold", "prod deploy needs approval")
	runGuardedTool("misordered[approval,governance] critical", misordered, critCall, "gov.cluster.hold", "critical cluster op needs approval")
	if pending := approvals.Pending(); len(pending) != 0 {
		t.Fatalf("misordered approvals.Pending() = %+v, want 0 tickets", pending)
	}

	bareHoldFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "bare-hold",
		CallHooks: []plugin.CallHook{
			func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
				in.Meta = map[string]string{plugin.MetaHoldRequested: "true"}
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(bare-hold): %v", err)
	}
	_, bareVerdict, err := bareHoldFlow.Call(ctx, plugin.CallPayload{ToolName: "x"})
	if err != nil || bareVerdict.Kind != plugin.VerdictDeny || bareVerdict.Rule != "approval.unwired" || bareVerdict.Reason == "" {
		t.Fatalf("bare hold verdict = (%+v, %v), want default approval.unwired deny", bareVerdict, err)
	}
}

func verifyDiagnosticsErrorAndCancel(t *testing.T, ctx context.Context) {
	t.Helper()
	boom := errors.New("diagnostics backend unavailable")
	called := 0
	flow, err := plugin.NewFlow(
		plugin.Bundle{
			Name: "healthy",
			Diagnostics: func(context.Context) (any, error) {
				called++
				return map[string]int{"ok": 1}, nil
			},
		},
		plugin.Bundle{
			Name: "broken-diag",
			Diagnostics: func(context.Context) (any, error) {
				called++
				return nil, boom
			},
		},
	)
	if err != nil {
		t.Fatalf("NewFlow(diagnostics): %v", err)
	}
	_, err = flow.Diagnostics(ctx)
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "broken-diag") {
		t.Fatalf("flow.Diagnostics error = %v, want named wrapped boom error", err)
	}

	called = 0
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := flow.Diagnostics(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("flow.Diagnostics(canceled) = %v, want context.Canceled", err)
	}
	if called != 0 {
		t.Fatalf("canceled Diagnostics invoked %d readers, want 0", called)
	}
}

func verifyModuleInvalidParamsRefused(t *testing.T, ctx context.Context) {
	t.Helper()
	govMod := governance.NewModule()
	for i, params := range []map[string]any{
		{"unknown_key": true},
		{"risk_rules": []any{map[string]any{"tool": "deploy", "level": "invalid"}}},
		{"risk_rules": []any{map[string]any{"tool": "deploy", "level": "critical", "action": "allow"}}},
		{"budget": map[string]any{"max_high_risk": -1}},
	} {
		if _, err := govMod.Build(ctx, plugin.ModuleEnv{}, params); !errors.Is(err, governance.ErrInvalidParams) {
			t.Fatalf("governance invalid params[%d] = %v, want governance.ErrInvalidParams", i, err)
		}
	}

	telMod := telemetry.NewModule(telemetry.WithLogger(silentTelemetryLogger{}))
	for i, params := range []map[string]any{
		{"unknown_key": 1},
		{"otel_enabled": "true"},
		{"otel_enabled": false, "endpoint": "localhost:4317"},
	} {
		if _, err := telMod.Build(ctx, plugin.ModuleEnv{}, params); !errors.Is(err, telemetry.ErrInvalidParams) {
			t.Fatalf("telemetry invalid params[%d] = %v, want telemetry.ErrInvalidParams", i, err)
		}
	}
}
