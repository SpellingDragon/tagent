package approval_test

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

const (
	holdMetaRequested = "tagent.approval.hold_requested"
	holdMetaReason    = "tagent.approval.hold_reason"
	holdMetaRule      = "tagent.approval.hold_rule"
	holdMetaRisk      = "tagent.approval.hold_risk"
)

// TestApprovalSingleScopeNoResurrectionAndHoldTicketMinting pins single-scope approval persistence, restart non-resurrection and delegated hold ticket minting.
func TestApprovalSingleScopeNoResurrectionAndHoldTicketMinting(t *testing.T) {
	ctx := context.Background()
	store := ledger.NewMemoryFactStore()
	now := time.Unix(10100, 0)
	clock := func() time.Time { return now }
	mgr := approval.NewApprovalManager("", time.Hour,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(clock),
	)
	verifySessionScopeApprovalWorkflow(t, ctx, store, mgr, clock)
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

func verifySessionScopeApprovalWorkflow(t *testing.T, ctx context.Context, store durable.FactStore, mgr *approval.ApprovalManager, clock func() time.Time) {
	t.Helper()
	addr := event.Address{AgentID: "agent-scope", SessionID: "session-scope"}
	verifyDecisionSurvivesRestartWithoutResurrection(t, ctx, store, mgr, addr, clock,
		"approval-denied-scope", "exec_denied_tool", []byte(`{"cmd":"rm"}`), approval.ApprovalDenied)
	verifyDecisionSurvivesRestartWithoutResurrection(t, ctx, store, mgr, addr, clock,
		"approval-approved-scope", "exec_approved_tool", []byte(`{"cmd":"ls"}`), approval.ApprovalApproved)
	if frameworkRecords := scanApprovalRecords(t, ctx, store, durable.Framework()); len(frameworkRecords) != 0 {
		t.Fatalf("framework scope holds %d approval records for a session-only book, want 0", len(frameworkRecords))
	}
}

func verifyDecisionSurvivesRestartWithoutResurrection(t *testing.T, ctx context.Context, store durable.FactStore, mgr *approval.ApprovalManager, addr event.Address, clock func() time.Time, id, tool string, args []byte, ruling approval.ApprovalStatus) {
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

	restarted := approval.NewApprovalManager("", time.Hour, approval.WithApprovalClock(clock))
	if err := restarted.Restore(ctx, addr, snap); err != nil {
		t.Fatalf("Restore(%s): %v", id, err)
	}
	if restored := restarted.Lookup(tool, digest); restored == nil || restored.Status != approval.ApprovalPending {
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
	final := restarted.Lookup(tool, digest)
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
	if after := restarted.Lookup(tool, digest); after == nil || after.Status != ruling {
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
	if after := restarted.Lookup(tool, digest); after == nil || after.Status != ruling {
		t.Fatalf("terminal %s reverted to %+v after terminal replay", id, after)
	}
}

func verifyGovernanceHoldTicketMinting(t *testing.T, ctx context.Context) {
	t.Helper()
	store := ledger.NewMemoryFactStore()
	now := time.Unix(20200, 0)
	clock := func() time.Time { return now }
	addr := event.Address{AgentID: "agent-hold", SessionID: "session-hold"}
	mgr := approval.NewApprovalManager("", time.Hour,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(clock),
	)
	sessionScope := durable.Session(addr)
	args := []byte(`{"path":"secret.txt"}`)
	digest := approval.ArgsDigest(args)
	payload := plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-hold-1",
		ToolName:  "read_file",
		Arguments: args,
		Meta: map[string]string{
			holdMetaRequested: "true",
			holdMetaReason:    "manual check",
			holdMetaRule:      "rule-read",
			holdMetaRisk:      "high",
		},
	}
	_, verdict, err := mgr.PreCall(ctx, payload)
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.Ref == "" || verdict.Reason != "manual check" || verdict.Rule != "rule-read" {
		t.Fatalf("first delegated hold verdict = (%+v, %v), want hold with real ref, reason and rule", verdict, err)
	}
	ref := verdict.Ref
	records := scanApprovalRecords(t, ctx, store, sessionScope)
	if len(records) != 1 {
		t.Fatalf("session scope holds %d approval records after first delegated hold, want 1", len(records))
	}
	stored := decodeApprovalRecord(t, records[0])
	if stored.ID != ref || stored.Status != approval.ApprovalPending || stored.ToolName != "read_file" ||
		stored.ArgsDigest != digest || stored.RiskLevel != "high" || stored.RuleID != "rule-read" ||
		stored.Reason != "manual check" || stored.Address != addr {
		t.Fatalf("persisted hold ticket = %+v, want pending read_file ticket in session scope", stored)
	}
	if frameworkRecords := scanApprovalRecords(t, ctx, store, durable.Framework()); len(frameworkRecords) != 0 {
		t.Fatalf("framework scope holds %d approval records for a delegated session hold, want 0", len(frameworkRecords))
	}
	if pending := mgr.Pending(); len(pending) != 1 || pending[0].ID != ref {
		t.Fatalf("Pending() after first delegated hold = %+v, want single ticket %s", pending, ref)
	}

	reentry := payload
	reentry.CallID = "call-hold-2"
	reentry.Meta = map[string]string{
		holdMetaRequested: "true",
		holdMetaReason:    "manual check",
		holdMetaRule:      "rule-read",
		holdMetaRisk:      "high",
	}
	_, reentryVerdict, err := mgr.PreCall(ctx, reentry)
	if err != nil || reentryVerdict.Kind != plugin.VerdictHold || reentryVerdict.Ref != ref {
		t.Fatalf("re-entered delegated hold verdict = (%+v, %v), want idempotent hold ref %s", reentryVerdict, err, ref)
	}
	if pending := mgr.Pending(); len(pending) != 1 || pending[0].ID != ref {
		t.Fatalf("Pending() after re-entry = %+v, want single ticket %s", pending, ref)
	}
	if afterReentry := scanApprovalRecords(t, ctx, store, sessionScope); len(afterReentry) != 1 {
		t.Fatalf("session scope holds %d approval records after re-entry, want no duplicate ticket", len(afterReentry))
	}

	if _, err := mgr.Decide(ref, approval.ApprovalApproved, "operator"); err != nil {
		t.Fatalf("Decide approved delegated hold: %v", err)
	}
	callerMeta := map[string]string{
		holdMetaRequested: "true",
		holdMetaReason:    "manual check",
		holdMetaRule:      "rule-read",
		holdMetaRisk:      "high",
	}
	allowPayload := plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-hold-3",
		ToolName:  "read_file",
		Arguments: args,
		Meta:      callerMeta,
	}
	allowed, allowVerdict, err := mgr.PreCall(ctx, allowPayload)
	if err != nil || allowVerdict.Kind != plugin.VerdictAllow {
		t.Fatalf("approved delegated hold verdict = (%+v, %v), want allow", allowVerdict, err)
	}
	if _, present := allowed.Meta[holdMetaRequested]; present {
		t.Fatalf("approved PreCall kept unconsumed hold marker in returned meta: %+v", allowed.Meta)
	}
	if allowed.Meta["approval.id"] != ref {
		t.Fatalf("approved PreCall approval id = %q, want %q", allowed.Meta["approval.id"], ref)
	}
	if callerMeta[holdMetaRequested] != "true" {
		t.Fatalf("PreCall mutated caller-owned meta map: %+v", callerMeta)
	}
	if pending := mgr.Pending(); len(pending) != 0 {
		t.Fatalf("Pending() after approval = %+v, want empty", pending)
	}

	legacyMeta := map[string]string{holdMetaRequested: "false"}
	legacyPayload := plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-hold-4",
		ToolName:  "read_file",
		Arguments: args,
		Meta:      legacyMeta,
	}
	legacyAllowed, legacyVerdict, err := mgr.PreCall(ctx, legacyPayload)
	if err != nil || legacyVerdict.Kind != plugin.VerdictAllow {
		t.Fatalf("approved call with stale marker verdict = (%+v, %v), want allow", legacyVerdict, err)
	}
	if _, present := legacyAllowed.Meta[holdMetaRequested]; present {
		t.Fatalf("allowed call kept unconsumed hold marker in returned meta: %+v", legacyAllowed.Meta)
	}
	if legacyMeta[holdMetaRequested] != "false" {
		t.Fatalf("PreCall mutated caller-owned legacy meta map: %+v", legacyMeta)
	}

	expiredArgs := []byte(`{"path":"out.txt"}`)
	expiredPayload := plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-hold-exp-1",
		ToolName:  "write_file",
		Arguments: expiredArgs,
		Meta: map[string]string{
			holdMetaRequested: "true",
			holdMetaReason:    "expiring check",
			holdMetaRule:      "rule-write",
			holdMetaRisk:      "medium",
		},
	}
	_, firstExpiredVerdict, err := mgr.PreCall(ctx, expiredPayload)
	if err != nil || firstExpiredVerdict.Kind != plugin.VerdictHold || firstExpiredVerdict.Ref == "" {
		t.Fatalf("first write hold verdict = (%+v, %v), want hold with ref", firstExpiredVerdict, err)
	}
	oldRef := firstExpiredVerdict.Ref
	now = now.Add(2 * time.Hour)
	renewedPayload := plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-hold-exp-2",
		ToolName:  "write_file",
		Arguments: expiredArgs,
		Meta: map[string]string{
			holdMetaRequested: "true",
			holdMetaReason:    "expiring check",
			holdMetaRule:      "rule-write",
			holdMetaRisk:      "medium",
		},
	}
	_, renewedVerdict, err := mgr.PreCall(ctx, renewedPayload)
	if err != nil || renewedVerdict.Kind != plugin.VerdictHold || renewedVerdict.Ref == "" || renewedVerdict.Ref == oldRef {
		t.Fatalf("renewed expired hold verdict = (%+v, %v), want fresh hold ref different from %s", renewedVerdict, err, oldRef)
	}
	renewedRef := renewedVerdict.Ref
	if pending := mgr.Pending(); len(pending) != 1 || pending[0].ID != renewedRef {
		t.Fatalf("Pending() after renewal = %+v, want single fresh ticket %s", pending, renewedRef)
	}
	if got := mgr.Lookup("write_file", approval.ArgsDigest(expiredArgs)); got == nil || got.ID != renewedRef || got.Status != approval.ApprovalPending {
		t.Fatalf("renewed write lookup = %+v, want pending %s", got, renewedRef)
	}
	_, repeatedVerdict, err := mgr.PreCall(ctx, renewedPayload)
	if err != nil || repeatedVerdict.Kind != plugin.VerdictHold || repeatedVerdict.Ref != renewedRef {
		t.Fatalf("repeated renewed hold verdict = (%+v, %v), want ref %s", repeatedVerdict, err, renewedRef)
	}

	defaultPayload := plugin.CallPayload{
		Address:   addr,
		AgentID:   addr.AgentID,
		CallID:    "call-hold-default",
		ToolName:  "delete_file",
		Arguments: []byte(`{"path":"gone.txt"}`),
		Meta:      map[string]string{holdMetaRequested: "true"},
	}
	_, defaultVerdict, err := mgr.PreCall(ctx, defaultPayload)
	if err != nil || defaultVerdict.Kind != plugin.VerdictHold || defaultVerdict.Ref == "" || strings.TrimSpace(defaultVerdict.Reason) == "" {
		t.Fatalf("default delegated hold verdict = (%+v, %v), want hold with default reason and ref", defaultVerdict, err)
	}
	defaultTicket := mgr.Lookup("delete_file", approval.ArgsDigest([]byte(`{"path":"gone.txt"}`)))
	if defaultTicket == nil || defaultTicket.ID != defaultVerdict.Ref || defaultTicket.RiskLevel != "high" {
		t.Fatalf("default delegated hold ticket = %+v, want risk high ticket %s", defaultTicket, defaultVerdict.Ref)
	}
}

func verifyInvalidRestoresLeaveBookUntouched(t *testing.T, ctx context.Context) {
	t.Helper()
	store := ledger.NewMemoryFactStore()
	now := time.Unix(30100, 0)
	clock := func() time.Time { return now }
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	mgr := approval.NewApprovalManager("", time.Minute,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(clock),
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
		seed := mgr.Lookup("seed_tool", seedDigest)
		if seed == nil || seed.ID != "approval-seed" || seed.Status != approval.ApprovalPending {
			t.Fatalf("%s: seed request = %+v, want pending approval-seed", stage, seed)
		}
		other := mgr.Lookup("other_tool", otherDigest)
		if other == nil || other.ID != "approval-other" || other.Status != approval.ApprovalPending {
			t.Fatalf("%s: other request = %+v, want pending approval-other", stage, other)
		}
		if pending := mgr.Pending(); len(pending) != 2 {
			t.Fatalf("%s: Pending() = %+v, want two untouched requests", stage, pending)
		}
		if polluted := mgr.Lookup("dup_tool", "aa"); polluted != nil {
			t.Fatalf("%s: duplicate snapshot leaked request: %+v", stage, polluted)
		}
		if polluted := mgr.Lookup("empty_tool", "cc"); polluted != nil {
			t.Fatalf("%s: empty-id snapshot leaked request: %+v", stage, polluted)
		}
		if polluted := mgr.Lookup("missing_tool", "dd"); polluted != nil {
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
		"missing requests": `{}`,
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
	now := time.Unix(30200, 0)
	clock := func() time.Time { return now }
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	mgr := approval.NewApprovalManager("", time.Minute,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(clock),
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
	if got := mgr.Lookup("tool_a", approval.ArgsDigest(argsA)); got != nil {
		t.Fatalf("Restore A left scope A request %+v", got)
	}
	if got := mgr.Lookup("tool_b", approval.ArgsDigest(argsB)); got == nil || got.ID != "approval-b" {
		t.Fatalf("Restore A cleared scope B request: %+v", got)
	}
	if pending := mgr.Pending(); len(pending) != 1 || pending[0].ID != "approval-b" {
		t.Fatalf("Pending() after Restore A = %+v, want only scope B request", pending)
	}
	if err := mgr.Restore(ctx, addrA, snapA); err != nil {
		t.Fatalf("Restore A snapshot: %v", err)
	}
	if got := mgr.Lookup("tool_a", approval.ArgsDigest(argsA)); got == nil || got.ID != "approval-a" {
		t.Fatalf("Restore A snapshot did not restore approval-a: %+v", got)
	}
	if got := mgr.Lookup("tool_b", approval.ArgsDigest(argsB)); got == nil || got.ID != "approval-b" {
		t.Fatalf("Restore A snapshot cleared scope B request: %+v", got)
	}
	if pending := mgr.Pending(); len(pending) != 2 {
		t.Fatalf("Pending() after Restore A snapshot = %+v, want both scope requests", pending)
	}
}

func verifyExpiredAndTerminalDecisionRules(t *testing.T, ctx context.Context) {
	t.Helper()
	store := ledger.NewMemoryFactStore()
	now := time.Unix(40100, 0)
	clock := func() time.Time { return now }
	addr := event.Address{AgentID: "agent-exp", SessionID: "session-exp"}
	mgr := approval.NewApprovalManager("", time.Minute,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(clock),
	)
	expArgs := []byte(`{"exp":1}`)
	if _, err := mgr.RequestIn(ctx, addr, "approval-expired", "exp_tool", expArgs, "high", "rule-exp", "expires soon"); err != nil {
		t.Fatalf("RequestIn expired: %v", err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := mgr.Decide("approval-expired", approval.ApprovalApproved, "late"); !errors.Is(err, approval.ErrApprovalExpired) {
		t.Fatalf("expired Decide = %v, want ErrApprovalExpired", err)
	}
	expired := mgr.Lookup("exp_tool", approval.ArgsDigest(expArgs))
	if expired == nil || expired.Status != approval.ApprovalExpired {
		t.Fatalf("expired lookup = %+v, want ApprovalExpired", expired)
	}
	if pending := mgr.Pending(); len(pending) != 0 {
		t.Fatalf("Pending() after expiry = %+v, want empty", pending)
	}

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
	terminal := mgr.Lookup("term_tool", approval.ArgsDigest(termArgs))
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
	now := time.Unix(40200, 0)
	clock := func() time.Time { return now }
	addrA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	partial := event.Address{AgentID: "agent-a"}
	mgr := approval.NewApprovalManager("", time.Minute,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(clock),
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
		Meta:      map[string]string{holdMetaRequested: "true"},
	}
	_, partialVerdict, partialErr := mgr.PreCall(ctx, partialPayload)
	if partialErr == nil || partialVerdict.Kind != plugin.VerdictDeny || !strings.Contains(strings.ToLower(partialErr.Error()), "address") {
		t.Fatalf("PreCall partial address = (%+v, %v), want deny with address error", partialVerdict, partialErr)
	}
	emptyToolPayload := plugin.CallPayload{
		Address:   addrA,
		ToolName:  "   ",
		Arguments: []byte(`{}`),
		Meta:      map[string]string{holdMetaRequested: "true"},
	}
	_, emptyToolVerdict, emptyToolErr := mgr.PreCall(ctx, emptyToolPayload)
	if !errors.Is(emptyToolErr, approval.ErrApprovalToolMissing) || emptyToolVerdict.Kind != plugin.VerdictDeny {
		t.Fatalf("PreCall empty tool = (%+v, %v), want deny with ErrApprovalToolMissing", emptyToolVerdict, emptyToolErr)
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
	if got := mgr.Lookup("cross_tool", crossDigest); got != nil {
		t.Fatalf("Apply mismatched scope polluted book: %+v", got)
	}

	payloadWithHoldRequested := plugin.CallPayload{
		Address:   addrA,
		ToolName:  "tool_nil_manager",
		Arguments: []byte(`{}`),
		Meta:      map[string]string{holdMetaRequested: "true"},
	}
	var nilMgr *approval.ApprovalManager
	out, verdict, err := nilMgr.PreCall(ctx, payloadWithHoldRequested)
	if err != nil || !verdict.IsAllow() || out.Meta[holdMetaRequested] != "true" {
		t.Fatalf("nil ApprovalManager PreCall = (%+v, %+v, %v), want allow preserving delegated hold marker", out, verdict, err)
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
