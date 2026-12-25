package approval_test

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

// TestApprovalSingleScopeNoResurrectionAndHoldTicketMinting pins single-scope approval persistence, restart non-resurrection and ResolveHold ticket minting.
func TestApprovalSingleScopeNoResurrectionAndHoldTicketMinting(t *testing.T) {
	ctx := context.Background()
	store := durable.GuardFactStore(ledger.NewMemoryFactStore())
	mgr := approval.NewApprovalManager(time.Hour,
		approval.WithApprovalStore(store),
	)
	verifySessionScopeApprovalWorkflow(t, ctx, store, mgr)
	verifyGovernanceHoldTicketMinting(t, ctx)
}

// TestApprovalRestoreRejectsDuplicateIDAndExpiredDecision pins approval refusal boundaries on invalid snapshots, scope isolation and terminal rulings.
func TestApprovalRestoreRejectsDuplicateIDAndExpiredDecision(t *testing.T) {
	ctx := context.Background()
	verifyInvalidRestoresLeaveBookUntouched(t, ctx)
	verifyRestoreReplacesOnlyTargetScope(t, ctx)
	verifyExpiredAndTerminalDecisionRules(t, ctx)
	verifyInvalidBoundaryInputs(t, ctx)
}

func verifySessionScopeApprovalWorkflow(t *testing.T, ctx context.Context, store durable.FactStore, mgr *approval.ApprovalManager) {
	t.Helper()
	addr := event.Address{AgentID: "agent-scope", SessionID: "session-scope"}
	verifyDecisionSurvivesRestartWithoutResurrection(t, ctx, store, mgr, addr,
		"approval-denied-scope", "exec_denied_tool", []byte(`{"cmd":"rm"}`), approval.ApprovalDenied)
	verifyDecisionSurvivesRestartWithoutResurrection(t, ctx, store, mgr, addr,
		"approval-approved-scope", "exec_approved_tool", []byte(`{"cmd":"ls"}`), approval.ApprovalApproved)
	if frameworkRecords := scanApprovalRecords(t, ctx, store, durable.Framework()); len(frameworkRecords) != 0 {
		t.Fatalf("framework scope holds %d approval records for a session-only book, want 0", len(frameworkRecords))
	}
}

func verifyDecisionSurvivesRestartWithoutResurrection(t *testing.T, ctx context.Context, store durable.FactStore, mgr *approval.ApprovalManager, addr event.Address, id, tool string, args []byte, ruling approval.ApprovalStatus) {
	t.Helper()
	digest := approval.ArgsDigest(args)
	ticket, err := mgr.RequestIn(ctx, addr, id, tool, args, "high", "rule-"+id, "review "+id)
	if err != nil || ticket == nil || ticket.ID != id || ticket.Status != approval.ApprovalPending {
		t.Fatalf("RequestIn(%s) = (%+v, %v), want pending ticket %s", id, ticket, err, id)
	}
	sessionScope := durable.Session(addr)
	sessionRecords := scanApprovalRecords(t, ctx, store, sessionScope)
	pendingRecord, found := findApprovalRecord(t, sessionRecords, id, approval.ApprovalPending)
	if !found || pendingRecord.Header.Seq <= 0 {
		t.Fatalf("session scope misses pending fact for %s", id)
	}
	pendingSeq := pendingRecord.Header.Seq
	if _, found := findApprovalRecord(t, scanApprovalRecords(t, ctx, store, durable.Framework()), id, ""); found {
		t.Fatalf("framework scope holds request fact for session approval %s", id)
	}

	snap, err := mgr.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("Snapshot(%s): %v", id, err)
	}
	outcome, err := mgr.Decide(id, ruling, "operator")
	if err != nil || outcome == nil || outcome.Status != ruling {
		t.Fatalf("Decide(%s, %s) = (%+v, %v), want %s", id, ruling, outcome, err, ruling)
	}
	sessionAfter := scanApprovalRecords(t, ctx, store, sessionScope)
	decisionRecord, found := findApprovalRecord(t, sessionAfter, id, ruling)
	if !found || decisionRecord.Header.Seq <= pendingSeq {
		t.Fatalf("decision fact for %s seq=%d does not follow pending seq=%d in session scope", id, decisionRecord.Header.Seq, pendingSeq)
	}
	if _, found := findApprovalRecord(t, scanApprovalRecords(t, ctx, store, durable.Framework()), id, ""); found {
		t.Fatalf("framework scope holds decision fact for session approval %s", id)
	}

	restarted := approval.NewApprovalManager(time.Hour)
	if err := restarted.Restore(ctx, addr, snap); err != nil {
		t.Fatalf("Restore(%s): %v", id, err)
	}
	if restored := restarted.LookupIn(addr, tool, digest); restored == nil || restored.Status != approval.ApprovalPending {
		t.Fatalf("restored state for %s = %+v, want pending before tail replay", id, restored)
	}
	for _, record := range sessionAfter {
		if record.Header.Seq <= pendingSeq {
			continue
		}
		if err := restarted.Apply(ctx, addr, plugin.CommittedFact{
			ID:        record.Header.ID,
			Seq:       record.Header.Seq,
			Timestamp: record.Header.Timestamp,
			Type:      record.Header.Type,
			Body:      record.Body,
		}); err != nil {
			t.Fatalf("Apply tail fact %s for %s: %v", record.Header.ID, id, err)
		}
	}
	final := restarted.LookupIn(addr, tool, digest)
	if final == nil || final.ID != id || final.Status != ruling {
		t.Fatalf("after tail replay %s status = %+v, want %s without resurrection", id, final, ruling)
	}
	if pending := restarted.Pending(); len(pending) != 0 {
		t.Fatalf("after tail replay Pending() = %+v, want empty", pending)
	}
	if err := restarted.Apply(ctx, addr, plugin.CommittedFact{
		ID:        pendingRecord.Header.ID,
		Seq:       pendingRecord.Header.Seq,
		Timestamp: pendingRecord.Header.Timestamp,
		Type:      pendingRecord.Header.Type,
		Body:      pendingRecord.Body,
	}); err != nil {
		t.Fatalf("idempotent pending replay %s: %v", id, err)
	}
	if after := restarted.LookupIn(addr, tool, digest); after == nil || after.Status != ruling {
		t.Fatalf("terminal %s reverted to %+v after pending replay", id, after)
	}
	if err := restarted.Apply(ctx, addr, plugin.CommittedFact{
		ID:        decisionRecord.Header.ID,
		Seq:       decisionRecord.Header.Seq,
		Timestamp: decisionRecord.Header.Timestamp,
		Type:      decisionRecord.Header.Type,
		Body:      decisionRecord.Body,
	}); err != nil {
		t.Fatalf("idempotent terminal replay %s: %v", id, err)
	}
	if after := restarted.LookupIn(addr, tool, digest); after == nil || after.Status != ruling {
		t.Fatalf("terminal %s reverted to %+v after terminal replay", id, after)
	}
}

func verifyGovernanceHoldTicketMinting(t *testing.T, ctx context.Context) {
	t.Helper()
	store := ledger.NewMemoryFactStore()
	addr := event.Address{AgentID: "agent-hold", SessionID: "session-hold"}
	mgr := approval.NewApprovalManager(time.Hour,
		approval.WithApprovalStore(store),
	)
	sessionScope := durable.Session(addr)
	args := []byte(`{"path":"secret.txt"}`)
	digest := approval.ArgsDigest(args)
	req, err := mgr.ResolveHold(ctx, addr, "read_file", args, "high", "rule-read", "manual check", "")
	if err != nil || req == nil || req.ID == "" || req.Status != approval.ApprovalPending || req.Reason != "manual check" || req.RuleID != "rule-read" {
		t.Fatalf("first ResolveHold = (%+v, %v), want pending with real id, reason and rule", req, err)
	}
	ref := req.ID
	records := scanApprovalRecords(t, ctx, store, sessionScope)
	if len(records) != 1 {
		t.Fatalf("session scope holds %d approval records after first hold, want 1", len(records))
	}
	stored := decodeApprovalRecord(t, records[0])
	if stored.ID != ref || stored.Status != approval.ApprovalPending || stored.ToolName != "read_file" ||
		stored.ArgsDigest != digest || stored.RiskLevel != "high" || stored.RuleID != "rule-read" ||
		stored.Reason != "manual check" || stored.Address != addr {
		t.Fatalf("persisted hold ticket = %+v, want pending read_file ticket in session scope", stored)
	}
	if frameworkRecords := scanApprovalRecords(t, ctx, store, durable.Framework()); len(frameworkRecords) != 0 {
		t.Fatalf("framework scope holds %d approval records for a session hold, want 0", len(frameworkRecords))
	}
	if pending := mgr.Pending(); len(pending) != 1 || pending[0].ID != ref {
		t.Fatalf("Pending() after first hold = %+v, want single ticket %s", pending, ref)
	}

	reentryReq, err := mgr.ResolveHold(ctx, addr, "read_file", args, "high", "rule-read", "manual check", "")
	if err != nil || reentryReq == nil || reentryReq.Status != approval.ApprovalPending || reentryReq.ID != ref {
		t.Fatalf("re-entered ResolveHold = (%+v, %v), want idempotent pending ref %s", reentryReq, err, ref)
	}
	if pending := mgr.Pending(); len(pending) != 1 || pending[0].ID != ref {
		t.Fatalf("Pending() after re-entry = %+v, want single ticket %s", pending, ref)
	}
	if afterReentry := scanApprovalRecords(t, ctx, store, sessionScope); len(afterReentry) != 1 {
		t.Fatalf("session scope holds %d approval records after re-entry, want no duplicate ticket", len(afterReentry))
	}

	if _, err := mgr.Decide(ref, approval.ApprovalApproved, "operator"); err != nil {
		t.Fatalf("Decide approved hold: %v", err)
	}
	approvedReq, err := mgr.ResolveHold(ctx, addr, "read_file", args, "high", "rule-read", "manual check", "")
	if err != nil || approvedReq == nil || approvedReq.Status != approval.ApprovalApproved || approvedReq.ID != ref {
		t.Fatalf("approved ResolveHold = (%+v, %v), want approved %s", approvedReq, err, ref)
	}
	if pending := mgr.Pending(); len(pending) != 0 {
		t.Fatalf("Pending() after approval = %+v, want empty", pending)
	}
	otherAddr := event.Address{AgentID: "agent-hold", SessionID: "session-other"}
	if got := mgr.LookupIn(otherAddr, "read_file", digest); got != nil {
		t.Fatalf("LookupIn(otherAddr) leaked %+v", got)
	}

	expiringMgr := approval.NewApprovalManager(25*time.Millisecond, approval.WithApprovalStore(store))
	expiredArgs := []byte(`{"path":"out.txt"}`)
	firstExpired, err := expiringMgr.ResolveHold(ctx, addr, "write_file", expiredArgs, "medium", "rule-write", "expiring check", "")
	if err != nil || firstExpired == nil || firstExpired.ID == "" || firstExpired.Status != approval.ApprovalPending {
		t.Fatalf("first write ResolveHold = (%+v, %v), want pending with id", firstExpired, err)
	}
	oldRef := firstExpired.ID
	time.Sleep(40 * time.Millisecond)
	renewed, err := expiringMgr.ResolveHold(ctx, addr, "write_file", expiredArgs, "medium", "rule-write", "expiring check", "")
	if err != nil || renewed == nil || renewed.ID == "" || renewed.ID == oldRef || renewed.Status != approval.ApprovalPending {
		t.Fatalf("renewed expired ResolveHold = (%+v, %v), want fresh pending id different from %s", renewed, err, oldRef)
	}
	renewedRef := renewed.ID
	if pending := expiringMgr.Pending(); len(pending) != 1 || pending[0].ID != renewedRef {
		t.Fatalf("Pending() after renewal = %+v, want single fresh ticket %s", pending, renewedRef)
	}
	if got := expiringMgr.LookupIn(addr, "write_file", approval.ArgsDigest(expiredArgs)); got == nil || got.ID != renewedRef || got.Status != approval.ApprovalPending {
		t.Fatalf("renewed write LookupIn = %+v, want pending %s", got, renewedRef)
	}
	repeated, err := expiringMgr.ResolveHold(ctx, addr, "write_file", expiredArgs, "medium", "rule-write", "expiring check", "")
	if err != nil || repeated == nil || repeated.ID != renewedRef || repeated.Status != approval.ApprovalPending {
		t.Fatalf("repeated renewed ResolveHold = (%+v, %v), want ref %s", repeated, err, renewedRef)
	}
}

func verifyInvalidRestoresLeaveBookUntouched(t *testing.T, ctx context.Context) {
	t.Helper()
	store := ledger.NewMemoryFactStore()
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	mgr := approval.NewApprovalManager(time.Minute,
		approval.WithApprovalStore(store),
	)
	seedArgs := []byte(`{"seed":1}`)
	otherArgs := []byte(`{"other":1}`)
	seedDigest := approval.ArgsDigest(seedArgs)
	otherDigest := approval.ArgsDigest(otherArgs)
	if _, err := mgr.RequestIn(ctx, addrA, "approval-seed", "seed_tool", seedArgs, "high", "rule-seed", "seed review"); err != nil {
		t.Fatalf("seed RequestIn: %v", err)
	}
	if _, err := mgr.RequestIn(ctx, addrB, "approval-other", "other_tool", otherArgs, "high", "rule-other", "other review"); err != nil {
		t.Fatalf("other RequestIn: %v", err)
	}
	assertBaseline := func(stage string) {
		t.Helper()
		seed := mgr.LookupIn(addrA, "seed_tool", seedDigest)
		if seed == nil || seed.ID != "approval-seed" || seed.Status != approval.ApprovalPending {
			t.Fatalf("%s: seed request = %+v, want pending approval-seed", stage, seed)
		}
		other := mgr.LookupIn(addrB, "other_tool", otherDigest)
		if other == nil || other.ID != "approval-other" || other.Status != approval.ApprovalPending {
			t.Fatalf("%s: other request = %+v, want pending approval-other", stage, other)
		}
		if pending := mgr.Pending(); len(pending) != 2 {
			t.Fatalf("%s: Pending() = %+v, want two untouched requests", stage, pending)
		}
		if polluted := mgr.LookupIn(addrA, "dup_tool", "aa"); polluted != nil {
			t.Fatalf("%s: duplicate snapshot leaked request: %+v", stage, polluted)
		}
		if polluted := mgr.LookupIn(addrA, "empty_tool", "cc"); polluted != nil {
			t.Fatalf("%s: empty-id snapshot leaked request: %+v", stage, polluted)
		}
		if polluted := mgr.LookupIn(addrA, "missing_tool", "dd"); polluted != nil {
			t.Fatalf("%s: missing-field snapshot leaked request: %+v", stage, polluted)
		}
	}
	assertBaseline("initial book")

	duplicateBody := []byte(`{"requests":[` +
		`{"id":"approval-dup","tool":"dup_tool","args_digest":"aa","status":"pending","address":{"AgentID":"agent-a","SessionID":"session-a"}},` +
		`{"id":"approval-dup","tool":"dup_tool","args_digest":"aa","status":"pending","address":{"AgentID":"agent-a","SessionID":"session-a"}}]}`)
	if err := mgr.Restore(ctx, addrA, duplicateBody); err == nil || !strings.Contains(strings.ToLower(err.Error()), "snapshot") {
		t.Fatalf("duplicate-id Restore = %v, want named snapshot refusal", err)
	}
	assertBaseline("after duplicate-id Restore")

	emptyIDBody := []byte(`{"requests":[{"id":"","tool":"empty_tool","args_digest":"cc","status":"pending","address":{"AgentID":"agent-a","SessionID":"session-a"}}]}`)
	if err := mgr.Restore(ctx, addrA, emptyIDBody); !errors.Is(err, approval.ErrApprovalIdentityMissing) {
		t.Fatalf("empty-id Restore = %v, want ErrApprovalIdentityMissing", err)
	}
	assertBaseline("after empty-id Restore")

	if err := mgr.Restore(ctx, addrA, []byte(`{bad json`)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "snapshot") {
		t.Fatalf("corrupt JSON Restore = %v, want named snapshot refusal", err)
	}
	assertBaseline("after corrupt JSON Restore")

	invalidSnapshots := map[string]string{
		"missing tool":     `{"requests":[{"id":"approval-missing-tool","args_digest":"dd","status":"pending","address":{"AgentID":"agent-a","SessionID":"session-a"}}]}`,
		"missing digest":   `{"requests":[{"id":"approval-missing-digest","tool":"missing_tool","args_digest":"","status":"pending","address":{"AgentID":"agent-a","SessionID":"session-a"}}]}`,
		"missing status":   `{"requests":[{"id":"approval-missing-status","tool":"missing_tool","args_digest":"dd","address":{"AgentID":"agent-a","SessionID":"session-a"}}]}`,
		"missing requests": `{"other":1}`,
		"partial address":  `{"requests":[{"id":"approval-partial-addr","tool":"missing_tool","args_digest":"dd","status":"pending","address":{"AgentID":"agent-a"}}]}`,
		"foreign scope":    `{"requests":[{"id":"approval-foreign","tool":"missing_tool","args_digest":"dd","status":"pending","address":{"AgentID":"agent-b","SessionID":"session-b"}}]}`,
	}
	for name, body := range invalidSnapshots {
		if err := mgr.Restore(ctx, addrA, []byte(body)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "snapshot") {
			t.Fatalf("%s Restore = %v, want named snapshot refusal", name, err)
		}
		assertBaseline("after " + name + " Restore")
	}

	partialScope := event.Address{AgentID: "agent-a"}
	if err := mgr.Restore(ctx, partialScope, []byte(`{"requests":[]}`)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "address") {
		t.Fatalf("partial-scope Restore = %v, want address refusal", err)
	}
	assertBaseline("after partial-scope Restore")
}

func verifyRestoreReplacesOnlyTargetScope(t *testing.T, ctx context.Context) {
	t.Helper()
	store := ledger.NewMemoryFactStore()
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	mgr := approval.NewApprovalManager(time.Minute,
		approval.WithApprovalStore(store),
	)
	argsA := []byte(`{"a":1}`)
	argsB := []byte(`{"b":1}`)
	if _, err := mgr.RequestIn(ctx, addrA, "approval-a", "tool_a", argsA, "high", "rule-a", "wait a"); err != nil {
		t.Fatalf("RequestIn A: %v", err)
	}
	if _, err := mgr.RequestIn(ctx, addrB, "approval-b", "tool_b", argsB, "high", "rule-b", "wait b"); err != nil {
		t.Fatalf("RequestIn B: %v", err)
	}
	snapA, err := mgr.Snapshot(ctx, addrA)
	if err != nil {
		t.Fatalf("Snapshot A: %v", err)
	}
	if err := mgr.Restore(ctx, addrA, []byte(`{"requests":[]}`)); err != nil {
		t.Fatalf("empty Restore A: %v", err)
	}
	if got := mgr.LookupIn(addrA, "tool_a", approval.ArgsDigest(argsA)); got != nil {
		t.Fatalf("Restore A left scope A request %+v", got)
	}
	if got := mgr.LookupIn(addrB, "tool_b", approval.ArgsDigest(argsB)); got == nil || got.ID != "approval-b" {
		t.Fatalf("Restore A cleared scope B request: %+v", got)
	}
	if pending := mgr.Pending(); len(pending) != 1 || pending[0].ID != "approval-b" {
		t.Fatalf("Pending() after Restore A = %+v, want only scope B request", pending)
	}
	if err := mgr.Restore(ctx, addrA, snapA); err != nil {
		t.Fatalf("Restore A snapshot: %v", err)
	}
	if err := mgr.Restore(ctx, addrA, []byte(`{}`)); err != nil {
		t.Fatalf("reset Restore A with {}: %v", err)
	}
	if got := mgr.LookupIn(addrA, "tool_a", approval.ArgsDigest(argsA)); got != nil {
		t.Fatalf("reset Restore A left scope A request %+v", got)
	}
	if got := mgr.LookupIn(addrB, "tool_b", approval.ArgsDigest(argsB)); got == nil || got.ID != "approval-b" {
		t.Fatalf("reset Restore A cleared scope B request: %+v", got)
	}
	if err := mgr.Restore(ctx, addrA, snapA); err != nil {
		t.Fatalf("re-Restore A snapshot after reset: %v", err)
	}
	if got := mgr.LookupIn(addrA, "tool_a", approval.ArgsDigest(argsA)); got == nil || got.ID != "approval-a" {
		t.Fatalf("Restore A snapshot did not restore approval-a: %+v", got)
	}
	if got := mgr.LookupIn(addrB, "tool_b", approval.ArgsDigest(argsB)); got == nil || got.ID != "approval-b" {
		t.Fatalf("Restore A snapshot cleared scope B request: %+v", got)
	}
	if pending := mgr.Pending(); len(pending) != 2 {
		t.Fatalf("Pending() after Restore A snapshot = %+v, want both scope requests", pending)
	}
}

func verifyExpiredAndTerminalDecisionRules(t *testing.T, ctx context.Context) {
	t.Helper()
	store := ledger.NewMemoryFactStore()
	addr := event.Address{AgentID: "agent-exp", SessionID: "session-exp"}
	expMgr := approval.NewApprovalManager(25*time.Millisecond,
		approval.WithApprovalStore(store),
	)
	expArgs := []byte(`{"exp":1}`)
	if _, err := expMgr.RequestIn(ctx, addr, "approval-expired", "exp_tool", expArgs, "high", "rule-exp", "expires soon"); err != nil {
		t.Fatalf("RequestIn expired: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	if _, err := expMgr.Decide("approval-expired", approval.ApprovalApproved, "late"); !errors.Is(err, approval.ErrApprovalExpired) {
		t.Fatalf("expired Decide = %v, want ErrApprovalExpired", err)
	}
	expired := expMgr.LookupIn(addr, "exp_tool", approval.ArgsDigest(expArgs))
	if expired == nil || expired.Status != approval.ApprovalExpired {
		t.Fatalf("expired lookup = %+v, want ApprovalExpired", expired)
	}
	if pending := expMgr.Pending(); len(pending) != 0 {
		t.Fatalf("Pending() after expiry = %+v, want empty", pending)
	}

	mgr := approval.NewApprovalManager(time.Minute, approval.WithApprovalStore(store))
	termArgs := []byte(`{"term":1}`)
	if _, err := mgr.RequestIn(ctx, addr, "approval-terminal", "term_tool", termArgs, "high", "rule-term", "terminal"); err != nil {
		t.Fatalf("RequestIn terminal: %v", err)
	}
	if _, err := mgr.Decide("approval-terminal", approval.ApprovalDenied, "operator"); err != nil {
		t.Fatalf("first terminal Decide: %v", err)
	}
	if _, err := mgr.Decide("approval-terminal", approval.ApprovalApproved, "second"); !errors.Is(err, approval.ErrApprovalAlreadyDecided) {
		t.Fatalf("second terminal Decide = %v, want ErrApprovalAlreadyDecided", err)
	}
	terminal := mgr.LookupIn(addr, "term_tool", approval.ArgsDigest(termArgs))
	if terminal == nil || terminal.Status != approval.ApprovalDenied || terminal.DecidedBy != "operator" {
		t.Fatalf("terminal lookup = %+v, want denied by operator without reversal", terminal)
	}
	if repeated, err := mgr.Decide("approval-terminal", approval.ApprovalDenied, "operator"); err != nil || repeated == nil || repeated.Status != approval.ApprovalDenied {
		t.Fatalf("idempotent terminal Decide = (%+v, %v), want denied", repeated, err)
	}
}

func verifyInvalidBoundaryInputs(t *testing.T, ctx context.Context) {
	t.Helper()
	store := ledger.NewMemoryFactStore()
	now := time.Now().UTC()
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	partial := event.Address{AgentID: "agent-a"}
	mgr := approval.NewApprovalManager(time.Minute,
		approval.WithApprovalStore(store),
	)
	if _, err := mgr.RequestIn(ctx, partial, "", "tool_partial", []byte(`{}`), "high", "rule", "why"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "address") {
		t.Fatalf("RequestIn partial address = %v, want address refusal", err)
	}
	if _, err := mgr.RequestIn(ctx, addrA, "", "   ", []byte(`{}`), "high", "rule", "why"); !errors.Is(err, approval.ErrApprovalToolMissing) {
		t.Fatalf("RequestIn empty tool = %v, want ErrApprovalToolMissing", err)
	}
	if _, err := mgr.Snapshot(ctx, partial); err == nil || !strings.Contains(strings.ToLower(err.Error()), "address") {
		t.Fatalf("Snapshot partial address = %v, want address refusal", err)
	}

	partialPayload := plugin.CallPayload{
		Address:   partial,
		ToolName:  "tool_partial",
		Arguments: []byte(`{}`),
	}
	_, partialVerdict, partialErr := mgr.PreCall(ctx, partialPayload)
	if partialErr == nil || partialVerdict.Kind != plugin.VerdictDeny || !strings.Contains(strings.ToLower(partialErr.Error()), "address") {
		t.Fatalf("PreCall partial address = (%+v, %v), want deny with address error", partialVerdict, partialErr)
	}
	if _, err := mgr.ResolveHold(ctx, partial, "tool_partial", []byte(`{}`), "high", "rule", "why", ""); err == nil || !strings.Contains(strings.ToLower(err.Error()), "address") {
		t.Fatalf("ResolveHold partial address = %v, want address refusal", err)
	}
	if _, err := mgr.ResolveHold(ctx, addrA, "   ", []byte(`{}`), "high", "rule", "why", ""); !errors.Is(err, approval.ErrApprovalToolMissing) {
		t.Fatalf("ResolveHold empty tool = %v, want ErrApprovalToolMissing", err)
	}

	crossArgs := []byte(`{"cross":1}`)
	crossDigest := approval.ArgsDigest(crossArgs)
	crossBody, err := json.Marshal(approval.ApprovalRequest{
		ApprovalSubject:  approval.ApprovalSubject{ID: "approval-cross", ToolName: "cross_tool", ArgsDigest: crossDigest},
		ApprovalEvidence: approval.ApprovalEvidence{Reason: "cross scope"},
		ApprovalState:    approval.ApprovalState{CreatedMs: now.UnixMilli(), ExpiresMs: now.Add(time.Hour).UnixMilli(), Status: approval.ApprovalPending},
		Address:          addrA,
	})
	if err != nil {
		t.Fatalf("marshal cross-scope request: %v", err)
	}
	if err := mgr.Apply(ctx, addrB, plugin.CommittedFact{
		ID:   "approval/request/approval-cross/pending",
		Type: approval.ApprovalRecordType,
		Body: crossBody,
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "scope") {
		t.Fatalf("Apply mismatched scope = %v, want named scope refusal", err)
	}
	if got := mgr.LookupIn(addrA, "cross_tool", crossDigest); got != nil {
		t.Fatalf("Apply mismatched scope polluted book: %+v", got)
	}

	nilPayload := plugin.CallPayload{
		Address:   addrA,
		ToolName:  "tool_nil_manager",
		Arguments: []byte(`{}`),
	}
	var nilMgr *approval.ApprovalManager
	_, verdict, err := nilMgr.PreCall(ctx, nilPayload)
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("nil ApprovalManager PreCall = (%+v, %v), want allow", verdict, err)
	}
}

func scanApprovalRecords(t *testing.T, ctx context.Context, store durable.FactStore, scope durable.Scope) []durable.FactRecord {
	t.Helper()
	records, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, Types: []string{approval.ApprovalRecordType}})
	if err != nil {
		t.Fatalf("Scan(%s): %v", scope, err)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Header.Seq != records[j].Header.Seq {
			return records[i].Header.Seq < records[j].Header.Seq
		}
		return records[i].Header.ID < records[j].Header.ID
	})
	return records
}

func decodeApprovalRecord(t *testing.T, record durable.FactRecord) approval.ApprovalRequest {
	t.Helper()
	var req approval.ApprovalRequest
	if err := json.Unmarshal(record.Body, &req); err != nil {
		t.Fatalf("decode approval record %s: %v", record.Header.ID, err)
	}
	return req
}

func findApprovalRecord(t *testing.T, records []durable.FactRecord, id string, status approval.ApprovalStatus) (durable.FactRecord, bool) {
	t.Helper()
	for _, record := range records {
		req := decodeApprovalRecord(t, record)
		if req.ID != id {
			continue
		}
		if status == "" || req.Status == status {
			return record, true
		}
	}
	return durable.FactRecord{}, false
}

type spyApprovalCommitter struct {
	mu    sync.Mutex
	seq   int64
	facts []plugin.PendingFact
}

func (s *spyApprovalCommitter) CommitFact(_ context.Context, fact plugin.PendingFact) (plugin.CommittedFact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	s.facts = append(s.facts, fact)
	return plugin.CommittedFact{
		ID:        fact.ID,
		Seq:       s.seq,
		Timestamp: fact.Timestamp,
		Type:      fact.Type,
		BodyLen:   int64(len(fact.Body)),
		Summary:   fact.Summary,
		Meta:      fact.Meta,
		Body:      append([]byte(nil), fact.Body...),
	}, nil
}

func (s *spyApprovalCommitter) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.facts)
}

func TestApprovalModuleFailClosedOnUnauthorizedScope(t *testing.T) {
	ctx := context.Background()
	store := durable.GuardFactStore(ledger.NewMemoryFactStore())
	committerA := &spyApprovalCommitter{}
	committerB := &spyApprovalCommitter{}
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	addrRogue := event.Address{AgentID: "agent-rogue", SessionID: "session-rogue"}

	mod := approval.NewModule(store)
	bA, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: addrA.AgentID, Committer: committerA}, map[string]any{"ttl": "1m"})
	if err != nil {
		t.Fatalf("Build agent-a: %v", err)
	}
	bB, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: addrB.AgentID, Committer: committerB}, map[string]any{"ttl": "1m"})
	if err != nil {
		t.Fatalf("Build agent-b: %v", err)
	}
	if len(bA.Consumers) != 1 || len(bB.Consumers) != 1 || bA.Consumers[0] != bB.Consumers[0] {
		t.Fatalf("shared approval manager did not converge")
	}
	mgr := bA.Consumers[0].(*approval.ApprovalManager)

	if _, err := mgr.RequestIn(ctx, addrA, "apr-a", "tool_a", []byte(`{"a":1}`), "high", "rule-a", "review a"); err != nil {
		t.Fatalf("RequestIn authorized agent-a: %v", err)
	}
	if _, err := mgr.RequestIn(ctx, addrB, "apr-b", "tool_b", []byte(`{"b":1}`), "high", "rule-b", "review b"); err != nil {
		t.Fatalf("RequestIn authorized agent-b: %v", err)
	}
	if committerA.count() != 1 || committerB.count() != 1 {
		t.Fatalf("bound commit counts = (%d, %d), want (1, 1)", committerA.count(), committerB.count())
	}

	rogueArgs := []byte(`{"rogue":1}`)
	if _, err := mgr.RequestIn(ctx, addrRogue, "apr-rogue", "tool_rogue", rogueArgs, "high", "rule-rogue", "unauthorized"); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("RequestIn unauthorized scope = %v, want ErrScopeUnauthorized", err)
	}
	if _, err := mgr.ResolveHold(ctx, addrRogue, "tool_rogue", []byte(`{"rogue":2}`), "high", "rule-rogue", "unauthorized hold", ""); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("ResolveHold unauthorized scope = %v, want ErrScopeUnauthorized", err)
	}
	if got := mgr.LookupIn(addrRogue, "tool_rogue", approval.ArgsDigest(rogueArgs)); got != nil {
		t.Fatalf("unauthorized RequestIn polluted book: %+v", got)
	}

	now := time.Now().UTC()
	restoredRogue, err := json.Marshal(struct {
		Requests []approval.ApprovalRequest `json:"requests"`
	}{
		Requests: []approval.ApprovalRequest{{
			ApprovalSubject:  approval.ApprovalSubject{ID: "apr-rogue-restored", ToolName: "tool_rogue", ArgsDigest: approval.ArgsDigest(rogueArgs)},
			ApprovalEvidence: approval.ApprovalEvidence{Reason: "restored"},
			ApprovalState:    approval.ApprovalState{CreatedMs: now.UnixMilli(), ExpiresMs: now.Add(time.Hour).UnixMilli(), Status: approval.ApprovalPending},
			Address:          addrRogue,
		}},
	})
	if err != nil {
		t.Fatalf("marshal restored rogue request: %v", err)
	}
	if err := mgr.Restore(ctx, addrRogue, restoredRogue); err != nil {
		t.Fatalf("Restore rogue scope: %v", err)
	}
	if _, err := mgr.Decide("apr-rogue-restored", approval.ApprovalApproved, "operator"); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("Decide unauthorized scope = %v, want ErrScopeUnauthorized", err)
	}
	if got := mgr.LookupByID("apr-rogue-restored"); got == nil || got.Status != approval.ApprovalPending {
		t.Fatalf("failed Decide mutated rogue request: %+v", got)
	}

	if committerA.count() != 1 || committerB.count() != 1 {
		t.Fatalf("unauthorized attempts mutated bound committers: (%d, %d)", committerA.count(), committerB.count())
	}
	if records := scanApprovalRecords(t, ctx, store, durable.Session(addrRogue)); len(records) != 0 {
		t.Fatalf("raw store persisted %d records for unauthorized scope, want 0", len(records))
	}
	if records := scanApprovalRecords(t, ctx, store, durable.Framework()); len(records) != 0 {
		t.Fatalf("raw store persisted %d framework records, want 0", len(records))
	}
	scopes, err := store.ListScopes(ctx)
	if err != nil {
		t.Fatalf("ListScopes: %v", err)
	}
	if len(scopes) != 0 {
		t.Fatalf("raw store received %d scopes %v, want 0", len(scopes), scopes)
	}
}
