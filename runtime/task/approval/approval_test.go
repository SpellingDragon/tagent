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
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.Ref != "" {
		t.Fatalf("first call = (%+v, %v), want pure hold verdict without minting ref", verdict, err)
	}
	if len(mgr.Pending()) != 0 {
		t.Fatalf("PreCall minted pending request unexpectedly: %+v", mgr.Pending())
	}
	firstReq, err := mgr.ResolveHold(ctx, address, payload.ToolName, payload.Arguments, "high", verdict.Rule, verdict.Reason, verdict.Ref)
	if err != nil || firstReq == nil || firstReq.Status != approval.ApprovalPending {
		t.Fatalf("first ResolveHold = (%+v, %v), want pending request", firstReq, err)
	}
	reqID := firstReq.ID
	pending := mgr.Pending()
	if len(pending) != 1 || pending[0].ID != reqID {
		t.Fatalf("pending = %+v, want the held request %s", pending, reqID)
	}

	snap, err := mgr.Snapshot(ctx, address)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	restarted := approval.NewApprovalManager("", time.Minute, approval.WithApprovalStore(store), approval.WithApprovalClock(clock), approval.WithRequiredTools("dangerous_tool"))
	if err := restarted.Restore(ctx, address, snap); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	reheld, err := restarted.ResolveHold(ctx, address, payload.ToolName, payload.Arguments, "high", verdict.Rule, verdict.Reason, "")
	if err != nil || reheld == nil || reheld.Status != approval.ApprovalPending || reheld.ID != reqID {
		t.Fatalf("restarted ResolveHold = (%+v, %v), want pending ref %s", reheld, err, reqID)
	}

	if _, err := restarted.Decide(reqID, approval.ApprovalApproved, "alice@host"); err != nil {
		t.Fatalf("Decide approved: %v", err)
	}
	approved, err := restarted.ResolveHold(ctx, address, payload.ToolName, payload.Arguments, "high", verdict.Rule, verdict.Reason, "")
	if err != nil || approved == nil || approved.Status != approval.ApprovalApproved {
		t.Fatalf("approved ResolveHold = (%+v, %v), want approved", approved, err)
	}

	snapApproved, err := restarted.Snapshot(ctx, address)
	if err != nil {
		t.Fatalf("Snapshot approved: %v", err)
	}
	third := approval.NewApprovalManager("", time.Minute, approval.WithApprovalStore(store), approval.WithApprovalClock(clock), approval.WithRequiredTools("dangerous_tool"))
	if err := third.Restore(ctx, address, snapApproved); err != nil {
		t.Fatalf("third Restore: %v", err)
	}
	if got, err := third.ResolveHold(ctx, address, payload.ToolName, payload.Arguments, "high", verdict.Rule, verdict.Reason, ""); err != nil || got == nil || got.Status != approval.ApprovalPending || got.ID == reqID {
		t.Fatalf("third ResolveHold after consumption = (%+v, %v), want fresh pending distinct from %s", got, err, reqID)
	}
	if consumed := third.LookupByID(reqID); consumed == nil || consumed.Status != approval.ApprovalConsumed {
		t.Fatalf("LookupByID(%s) after consumption = %+v, want consumed", reqID, consumed)
	}

	denyArgs := []byte(`{"x":2}`)
	denyReq, err := third.ResolveHold(ctx, address, "dangerous_tool", denyArgs, "high", "approval.required", "call requires approval", "")
	if err != nil || denyReq == nil || denyReq.Status != approval.ApprovalPending || denyReq.ID == reqID {
		t.Fatalf("changed-argument ResolveHold = (%+v, %v), want fresh pending hold", denyReq, err)
	}
	if _, err := third.Decide(denyReq.ID, approval.ApprovalDenied, "bob@host"); err != nil {
		t.Fatalf("Decide denied: %v", err)
	}
	snapDenied, err := third.Snapshot(ctx, address)
	if err != nil {
		t.Fatalf("Snapshot denied: %v", err)
	}
	fourth := approval.NewApprovalManager("", time.Minute, approval.WithApprovalStore(store), approval.WithApprovalClock(clock), approval.WithRequiredTools("dangerous_tool"))
	if err := fourth.Restore(ctx, address, snapDenied); err != nil {
		t.Fatalf("fourth Restore: %v", err)
	}
	if got, err := fourth.ResolveHold(ctx, address, "dangerous_tool", denyArgs, "high", "approval.required", "call requires approval", ""); err != nil || got == nil || got.Status != approval.ApprovalDenied {
		t.Fatalf("denied ResolveHold after restore = (%+v, %v), want denied", got, err)
	}

	expArgs := []byte(`{"x":3}`)
	expReq, err := fourth.ResolveHold(ctx, address, "dangerous_tool", expArgs, "high", "approval.required", "call requires approval", "")
	if err != nil || expReq == nil || expReq.Status != approval.ApprovalPending {
		t.Fatalf("expiry ResolveHold = (%+v, %v), want pending", expReq, err)
	}
	now = now.Add(2 * time.Minute)
	if got := fourth.LookupIn(address, "dangerous_tool", approval.ArgsDigest(expArgs)); got == nil || got.Status != approval.ApprovalExpired {
		t.Fatalf("expired LookupIn = %+v, want expired", got)
	}
	if _, err := fourth.Decide(expReq.ID, approval.ApprovalApproved, "late"); !errors.Is(err, approval.ErrApprovalExpired) {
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
