package approval_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

func TestApprovalCallHookHoldsApprovesDeniesAndRecovers(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	address := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	mgr := approval.NewApprovalManager("", time.Minute,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(clock),
		approval.WithRequiredTools("dangerous_tool"),
	)
	var hook plugin.CallHook = mgr.CallHook()
	composed := plugin.ComposePre(hook)
	payload := plugin.CallPayload{Address: address, AgentID: address.AgentID, CallID: "c1", ToolName: "dangerous_tool", Arguments: []byte(`{"x":1}`)}
	_, verdict, err := composed(ctx, payload)
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.Ref == "" {
		t.Fatalf("first call = (%+v, %v), want hold with approval ref", verdict, err)
	}
	pending := mgr.Pending()
	if len(pending) != 1 || pending[0].ID != verdict.Ref {
		t.Fatalf("pending = %+v, want the held request %s", pending, verdict.Ref)
	}
	reqID := verdict.Ref

	restarted := approval.NewApprovalManager("", time.Minute, approval.WithApprovalClock(clock), approval.WithRequiredTools("dangerous_tool"))
	if err := restarted.BindStore(ctx, store); err != nil {
		t.Fatalf("BindStore: %v", err)
	}
	_, verdict, err = restarted.CallHook()(ctx, payload)
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.Ref != reqID {
		t.Fatalf("restarted hold = (%+v, %v), want hold ref %s", verdict, err, reqID)
	}

	if _, err := restarted.Decide(reqID, approval.ApprovalApproved, "alice@host"); err != nil {
		t.Fatalf("Decide approved: %v", err)
	}
	_, verdict, err = restarted.CallHook()(ctx, payload)
	if err != nil || verdict.Kind != plugin.VerdictAllow {
		t.Fatalf("approved verdict = (%+v, %v), want allow", verdict, err)
	}

	third := approval.NewApprovalManager("", time.Minute, approval.WithApprovalClock(clock), approval.WithRequiredTools("dangerous_tool"))
	if err := third.BindStore(ctx, store); err != nil {
		t.Fatalf("third BindStore: %v", err)
	}
	if _, verdict, err := third.CallHook()(ctx, payload); err != nil || verdict.Kind != plugin.VerdictAllow {
		t.Fatalf("third approval verdict = (%+v, %v), want allow", verdict, err)
	}

	denyPayload := plugin.CallPayload{Address: address, ToolName: "dangerous_tool", Arguments: []byte(`{"x":2}`)}
	_, verdict, err = third.CallHook()(ctx, denyPayload)
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.Ref == reqID {
		t.Fatalf("changed-argument call = (%+v, %v), want a fresh hold", verdict, err)
	}
	denyID := verdict.Ref
	if _, err := third.Decide(denyID, approval.ApprovalDenied, "bob@host"); err != nil {
		t.Fatalf("Decide denied: %v", err)
	}
	fourth := approval.NewApprovalManager("", time.Minute, approval.WithApprovalClock(clock), approval.WithRequiredTools("dangerous_tool"))
	if err := fourth.BindStore(ctx, store); err != nil {
		t.Fatalf("fourth BindStore: %v", err)
	}
	if _, verdict, err := fourth.CallHook()(ctx, denyPayload); err != nil || verdict.Kind != plugin.VerdictDeny {
		t.Fatalf("denied verdict after restart = (%+v, %v), want deny", verdict, err)
	}

	expPayload := plugin.CallPayload{Address: address, ToolName: "dangerous_tool", Arguments: []byte(`{"x":3}`)}
	_, verdict, err = fourth.CallHook()(ctx, expPayload)
	if err != nil || verdict.Kind != plugin.VerdictHold {
		t.Fatalf("expiry request = (%+v, %v), want hold", verdict, err)
	}
	expiredID := verdict.Ref
	now = now.Add(2 * time.Minute)
	if _, verdict, err := fourth.CallHook()(ctx, expPayload); err != nil || verdict.Kind != plugin.VerdictDeny {
		t.Fatalf("expired verdict = (%+v, %v), want deny", verdict, err)
	}
	if _, err := fourth.Decide(expiredID, approval.ApprovalApproved, "late"); !errors.Is(err, approval.ErrApprovalExpired) {
		t.Fatalf("late Decide = %v, want ErrApprovalExpired", err)
	}
}

func TestApprovalStatefulConsumerExplicitEmptyAndRestore(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	now := time.Unix(5000, 0)
	mgr := approval.NewApprovalManager("", time.Hour,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(func() time.Time { return now }),
	)
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	reqA, err := mgr.RequestIn(ctx, addrA, "approval-a", "tool_a", []byte(`{"a":1}`), "high", "rule-a", "wait a")
	if err != nil {
		t.Fatalf("RequestIn A: %v", err)
	}
	reqB, err := mgr.RequestIn(ctx, addrB, "approval-b", "tool_b", []byte(`{"b":1}`), "high", "rule-b", "wait b")
	if err != nil {
		t.Fatalf("RequestIn B: %v", err)
	}
	if reqA.ID == "" || reqB.ID == "" {
		t.Fatalf("request identities = (%q, %q), want both non-empty", reqA.ID, reqB.ID)
	}

	empty, err := approval.NewApprovalManager("", time.Hour).Snapshot(ctx, event.Address{})
	if err != nil {
		t.Fatalf("empty Snapshot: %v", err)
	}
	if len(empty) == 0 || string(empty) == "null" {
		t.Fatalf("empty Snapshot = %q, want non-null explicit JSON", string(empty))
	}
	var wire struct {
		Requests []approval.ApprovalRequest `json:"requests"`
	}
	if err := json.Unmarshal(empty, &wire); err != nil || wire.Requests == nil || len(wire.Requests) != 0 {
		t.Fatalf("empty Snapshot decodes to (%+v, %v), want requests []", wire, err)
	}

	snapA, err := mgr.Snapshot(ctx, addrA)
	if err != nil {
		t.Fatalf("Snapshot A: %v", err)
	}
	restored := approval.NewApprovalManager("", time.Hour, approval.WithApprovalClock(func() time.Time { return now }))
	if err := restored.Restore(ctx, addrA, snapA); err != nil {
		t.Fatalf("Restore A: %v", err)
	}
	if got := restored.Lookup("tool_a", reqA.ArgsDigest); got == nil || got.ID != "approval-a" {
		t.Fatalf("restored scope A missing tool_a request: %+v", got)
	}
	if got := restored.Lookup("tool_b", reqB.ArgsDigest); got != nil {
		t.Fatalf("restored scope A leaked scope B request: %+v", got)
	}
	if err := restored.Restore(ctx, addrA, []byte(`{"requests":[]}`)); err != nil {
		t.Fatalf("Restore empty A: %v", err)
	}
	if got := restored.Lookup("tool_a", reqA.ArgsDigest); got != nil {
		t.Fatalf("explicit empty restore kept old request: %+v", got)
	}
	if err := restored.Restore(ctx, addrB, []byte(`{bad json`)); err == nil {
		t.Fatalf("corrupt snapshot restore succeeded, want an error")
	}

	factBody, err := json.Marshal(approval.ApprovalRequest{
		ApprovalSubject:  approval.ApprovalSubject{ID: "approval-applied", ToolName: "tool_c", ArgsDigest: approval.ArgsDigest([]byte(`{"c":1}`))},
		ApprovalEvidence: approval.ApprovalEvidence{Reason: "applied"},
		ApprovalState:    approval.ApprovalState{CreatedMs: now.UnixMilli(), ExpiresMs: now.Add(time.Hour).UnixMilli(), Status: approval.ApprovalPending},
		Address:          addrA,
	})
	if err != nil {
		t.Fatalf("encode applied request: %v", err)
	}
	consumer := restored
	if err := consumer.Apply(ctx, addrA, plugin.CommittedFact{ID: "approval/request/approval-applied", Type: approval.ApprovalRecordType, Body: factBody}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := restored.Lookup("tool_c", approval.ArgsDigest([]byte(`{"c":1}`))); got == nil || got.ID != "approval-applied" {
		t.Fatalf("Apply did not fold the committed request: %+v", got)
	}
	if err := consumer.Apply(ctx, addrA, plugin.CommittedFact{ID: "other", Type: "feedback", Body: []byte("{}")}); err != nil {
		t.Fatalf("Apply other fact: %v", err)
	}
	_ = durable.Framework()
}

func TestApprovalHoldMetaConstantsMatchDelegationProtocol(t *testing.T) {
	pairs := []struct {
		name string
		got  string
		want string
	}{
		{"MetaHoldRequested", approval.MetaHoldRequested, "tagent.approval.hold_requested"},
		{"MetaHoldReason", approval.MetaHoldReason, "tagent.approval.hold_reason"},
		{"MetaHoldRule", approval.MetaHoldRule, "tagent.approval.hold_rule"},
		{"MetaHoldRisk", approval.MetaHoldRisk, "tagent.approval.hold_risk"},
	}
	for _, pair := range pairs {
		if pair.got != pair.want {
			t.Errorf("%s = %q, want %q", pair.name, pair.got, pair.want)
		}
	}
}

func TestApprovalFrameworkRequestStaysInFrameworkScope(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	now := time.Unix(9000, 0)
	mgr := approval.NewApprovalManager("", time.Hour,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(func() time.Time { return now }),
	)
	args := []byte(`{"global":1}`)
	req, err := mgr.Request(ctx, "approval-framework", "global_tool", args, "high", "rule-global", "framework review")
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if req.Address.IsZero() == false || req.ID != "approval-framework" {
		t.Fatalf("framework request = %+v, want zero address and id approval-framework", req)
	}
	frameworkRecords, err := store.Scan(ctx, durable.ScanQuery{Scope: durable.Framework(), Types: []string{approval.ApprovalRecordType}})
	if err != nil || len(frameworkRecords) != 1 {
		t.Fatalf("framework scope scan = (%d records, %v), want 1", len(frameworkRecords), err)
	}
	snap, err := mgr.Snapshot(ctx, event.Address{})
	if err != nil {
		t.Fatalf("framework Snapshot: %v", err)
	}
	restored := approval.NewApprovalManager("", time.Hour, approval.WithApprovalClock(func() time.Time { return now }))
	if err := restored.Restore(ctx, event.Address{}, snap); err != nil {
		t.Fatalf("framework Restore: %v", err)
	}
	if got := restored.Lookup("global_tool", approval.ArgsDigest(args)); got == nil || got.ID != "approval-framework" {
		t.Fatalf("restored framework lookup = %+v, want approval-framework", got)
	}
}
