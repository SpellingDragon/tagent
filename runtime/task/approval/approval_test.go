package approval_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

func TestApprovalCallHookHoldsApprovesDeniesAndRecovers(t *testing.T) {
	ctx := context.Background()
	store := durable.GuardFactStore(ledger.NewMemoryFactStore())
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	address := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	mgr := approval.NewApprovalManager(time.Minute,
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
	restarted := approval.NewApprovalManager(time.Minute, approval.WithApprovalStore(store), approval.WithApprovalClock(clock), approval.WithRequiredTools("dangerous_tool"))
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
	third := approval.NewApprovalManager(time.Minute, approval.WithApprovalStore(store), approval.WithApprovalClock(clock), approval.WithRequiredTools("dangerous_tool"))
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
	fourth := approval.NewApprovalManager(time.Minute, approval.WithApprovalStore(store), approval.WithApprovalClock(clock), approval.WithRequiredTools("dangerous_tool"))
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
	mgr := approval.NewApprovalManager(time.Hour,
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

	empty, err := approval.NewApprovalManager(time.Hour).Snapshot(ctx, event.Address{})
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
	restored := approval.NewApprovalManager(time.Hour, approval.WithApprovalClock(func() time.Time { return now }))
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
	mgr := approval.NewApprovalManager(time.Hour,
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
	restored := approval.NewApprovalManager(time.Hour, approval.WithApprovalClock(func() time.Time { return now }))
	if err := restored.Restore(ctx, event.Address{}, snap); err != nil {
		t.Fatalf("framework Restore: %v", err)
	}
	if got := restored.Lookup("global_tool", approval.ArgsDigest(args)); got == nil || got.ID != "approval-framework" {
		t.Fatalf("restored framework lookup = %+v, want approval-framework", got)
	}
}

func TestApprovalCoordinatorCheckpointAndCorruptReplay(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	rawStore, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        root,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("OpenFactStore(write): %v", err)
	}
	store := durable.GuardFactStore(rawStore)
	now := time.Unix(12000, 0)
	clock := func() time.Time { return now }
	addr := event.Address{AgentID: "agent-cp", SessionID: "session-cp"}
	scope := durable.Session(addr)

	mgr := approval.NewApprovalManager(time.Hour,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(clock),
	)
	args := []byte(`{"path":"/tmp/x"}`)
	if _, err := mgr.RequestIn(ctx, addr, "approval-cp-1", "write_file", args, "high", "rule-cp", "review"); err != nil {
		_ = store.Close()
		t.Fatalf("RequestIn: %v", err)
	}
	if _, err := mgr.Decide("approval-cp-1", approval.ApprovalApproved, "ops"); err != nil {
		_ = store.Close()
		t.Fatalf("Decide: %v", err)
	}
	cp, err := checkpoint.NewConsumer(store, []plugin.StatefulConsumer{mgr})
	if err != nil {
		_ = store.Close()
		t.Fatalf("checkpoint.NewConsumer: %v", err)
	}
	if err := cp.RestoreScope(ctx, scope); err != nil {
		_ = store.Close()
		t.Fatalf("RestoreScope replay: %v", err)
	}
	if _, err := cp.CheckpointScope(ctx, scope); err != nil {
		_ = store.Close()
		t.Fatalf("CheckpointScope: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close store #1: %v", err)
	}

	raw2, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        root,
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("OpenFactStore(reopen): %v", err)
	}
	store2 := durable.GuardFactStore(raw2)
	mgr2 := approval.NewApprovalManager(time.Hour,
		approval.WithApprovalStore(store2),
		approval.WithApprovalClock(clock),
	)
	cp2, err := checkpoint.NewConsumer(store2, []plugin.StatefulConsumer{mgr2})
	if err != nil {
		_ = store2.Close()
		t.Fatalf("checkpoint.NewConsumer #2: %v", err)
	}
	if err := cp2.RestoreAll(ctx); err != nil {
		_ = store2.Close()
		t.Fatalf("RestoreAll: %v", err)
	}
	got := mgr2.LookupIn(addr, "write_file", approval.ArgsDigest(args))
	if got == nil || got.ID != "approval-cp-1" || got.Status != approval.ApprovalApproved {
		_ = store2.Close()
		t.Fatalf("LookupIn after RestoreAll = %+v, want approved approval-cp-1", got)
	}
	if err := store2.Close(); err != nil {
		t.Fatalf("Close store #2: %v", err)
	}

	var checkpointFiles []string
	var activeLogs []string
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		switch filepath.Base(path) {
		case "checkpoint.json":
			checkpointFiles = append(checkpointFiles, path)
		case "active.log":
			activeLogs = append(activeLogs, path)
		}
		return nil
	}); err != nil {
		t.Fatalf("WalkDir(%s): %v", root, err)
	}
	if len(activeLogs) != 1 || len(checkpointFiles) != 1 {
		t.Fatalf("single-layer files = (active=%v, checkpoint=%v), want 1 each", activeLogs, checkpointFiles)
	}
	if err := os.WriteFile(checkpointFiles[0], []byte("{corrupt checkpoint"), 0o600); err != nil {
		t.Fatalf("corrupt checkpoint.json: %v", err)
	}

	raw3, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        root,
		WriteRights: false,
	})
	if err != nil {
		t.Fatalf("OpenFactStore(corrupt): %v", err)
	}
	defer func() { _ = raw3.Close() }()
	store3 := durable.GuardFactStore(raw3)
	mgr3 := approval.NewApprovalManager(time.Hour,
		approval.WithApprovalStore(store3),
		approval.WithApprovalClock(clock),
	)
	staleArgs := []byte(`{"stale":1}`)
	staleSnap := []byte(`{"requests":[{"id":"approval-stale","tool":"stale_tool","args_digest":"` + approval.ArgsDigest(staleArgs) + `","status":"pending","address":{"AgentID":"agent-cp","SessionID":"session-cp"}}]}`)
	if err := mgr3.Restore(ctx, addr, staleSnap); err != nil {
		t.Fatalf("seed stale request before corrupt replay: %v", err)
	}
	cp3, err := checkpoint.NewConsumer(store3, []plugin.StatefulConsumer{mgr3})
	if err != nil {
		t.Fatalf("checkpoint.NewConsumer #3: %v", err)
	}
	if err := cp3.RestoreScope(ctx, scope); err != nil {
		t.Fatalf("RestoreScope after corrupt checkpoint: %v", err)
	}
	if leaked := mgr3.LookupIn(addr, "stale_tool", approval.ArgsDigest(staleArgs)); leaked != nil {
		t.Fatalf("corrupt checkpoint reset left stale entry: %+v", leaked)
	}
	replayed := mgr3.LookupIn(addr, "write_file", approval.ArgsDigest(args))
	if replayed == nil || replayed.ID != "approval-cp-1" || replayed.Status != approval.ApprovalApproved {
		t.Fatalf("LookupIn after corrupt replay = %+v, want approved approval-cp-1", replayed)
	}
}

// TestApprovalTruncateArgsUTF8Safe verifies long multi-byte UTF-8 arguments truncate cleanly on rune boundaries without splitting characters.
func TestApprovalTruncateArgsUTF8Safe(t *testing.T) {
	ctx := context.Background()
	mgr := approval.NewApprovalManager(time.Minute)

	shortChinese := []byte(`{"note":"` + strings.Repeat("审批参数中文测试", 40) + `"}`)
	if len(shortChinese) <= 500 || utf8.RuneCount(shortChinese) > 500 {
		t.Fatalf("shortChinese setup invalid: bytes=%d runes=%d", len(shortChinese), utf8.RuneCount(shortChinese))
	}
	shortReq, err := mgr.Request(ctx, "req-utf8-short", "exec", shortChinese, "high", "rule.utf8", "check short")
	if err != nil {
		t.Fatalf("Request(shortChinese): %v", err)
	}
	if !utf8.ValidString(shortReq.ArgsPreview) {
		t.Fatalf("shortReq.ArgsPreview is not valid UTF-8: %q", shortReq.ArgsPreview)
	}
	if shortReq.ArgsPreview != string(shortChinese) {
		t.Fatalf("shortReq.ArgsPreview was unexpectedly truncated: got %d runes, want %d", utf8.RuneCountInString(shortReq.ArgsPreview), utf8.RuneCount(shortChinese))
	}

	longChinese := []byte(`{"payload":"` + strings.Repeat("高危操作审批日志正文内容", 60) + `"}`)
	if utf8.RuneCount(longChinese) <= 500 {
		t.Fatalf("longChinese setup invalid: runes=%d", utf8.RuneCount(longChinese))
	}
	longReq, err := mgr.Request(ctx, "req-utf8-long", "exec", longChinese, "high", "rule.utf8", "check long")
	if err != nil {
		t.Fatalf("Request(longChinese): %v", err)
	}
	if !utf8.ValidString(longReq.ArgsPreview) {
		t.Fatalf("longReq.ArgsPreview is not valid UTF-8: %q", longReq.ArgsPreview)
	}
	if strings.ContainsRune(longReq.ArgsPreview, utf8.RuneError) {
		t.Fatalf("longReq.ArgsPreview contains replacement rune: %q", longReq.ArgsPreview)
	}
	if !strings.HasSuffix(longReq.ArgsPreview, "…") {
		t.Fatalf("longReq.ArgsPreview = %q, want trailing ellipsis", longReq.ArgsPreview)
	}
	if got := utf8.RuneCountInString(longReq.ArgsPreview); got != 501 {
		t.Fatalf("longReq.ArgsPreview rune count = %d, want 501 (500 + ellipsis)", got)
	}
	wantPrefix := string([]rune(string(longChinese))[:500])
	if !strings.HasPrefix(longReq.ArgsPreview, wantPrefix) {
		t.Fatalf("longReq.ArgsPreview prefix mismatch")
	}
}

// TestApprovalOnPendingEventNotification verifies event-driven pending callbacks across RequestIn, ResolveHold, persistence failure, reentrancy, and concurrency.
func TestApprovalOnPendingEventNotification(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-notify", SessionID: "session-notify"}

	var nilMgr *approval.ApprovalManager
	nilMgr.OnPending(func(approval.ApprovalRequest) {
		t.Fatalf("nil manager must not invoke OnPending callback")
	})

	now := time.Unix(70000, 0)
	store := durable.GuardFactStore(ledger.NewMemoryFactStore())
	mgr := approval.NewApprovalManager(time.Minute,
		approval.WithApprovalStore(store),
		approval.WithApprovalClock(func() time.Time { return now }),
	)
	mgr.OnPending(nil)

	var mu sync.Mutex
	var events []approval.ApprovalRequest
	mgr.OnPending(func(req approval.ApprovalRequest) {
		mu.Lock()
		events = append(events, req)
		mu.Unlock()
		if got := mgr.LookupByID(req.ID); got == nil || got.ID != req.ID {
			t.Errorf("LookupByID(%s) inside OnPending = %+v, want persisted request", req.ID, got)
		}
		if len(mgr.Pending()) == 0 {
			t.Errorf("Pending() inside OnPending returned empty for %s", req.ID)
		}
	})

	reqArgs := []byte(`{"cmd":"echo hi"}`)
	req1, err := mgr.RequestIn(ctx, addr, "appr-ev-1", "exec", reqArgs, "high", "r-1", "need confirm")
	if err != nil {
		t.Fatalf("RequestIn first: %v", err)
	}
	if _, err := mgr.RequestIn(ctx, addr, "appr-ev-1", "exec", reqArgs, "high", "r-1", "need confirm"); err != nil {
		t.Fatalf("RequestIn repeat ID: %v", err)
	}
	if _, err := mgr.RequestIn(ctx, addr, "", "exec", reqArgs, "high", "r-1", "need confirm"); err != nil {
		t.Fatalf("RequestIn repeat subject: %v", err)
	}
	mu.Lock()
	if len(events) != 1 || events[0].ID != req1.ID || events[0].Status != approval.ApprovalPending || events[0].Address != addr {
		mu.Unlock()
		t.Fatalf("OnPending events after RequestIn repeats = %+v, want single %s", events, req1.ID)
	}
	mu.Unlock()

	holdArgs := []byte(`{"cmd":"rm -rf /tmp/x"}`)
	hold1, err := mgr.ResolveHold(ctx, addr, "exec", holdArgs, "critical", "r-2", "danger", "")
	if err != nil {
		t.Fatalf("ResolveHold first: %v", err)
	}
	if _, err := mgr.ResolveHold(ctx, addr, "exec", holdArgs, "critical", "r-2", "danger", ""); err != nil {
		t.Fatalf("ResolveHold repeat: %v", err)
	}
	mu.Lock()
	if len(events) != 2 || events[1].ID != hold1.ID || events[1].Status != approval.ApprovalPending {
		mu.Unlock()
		t.Fatalf("OnPending events after ResolveHold repeat = %+v, want 2 with second=%s", events, hold1.ID)
	}
	mu.Unlock()

	if _, err := mgr.Decide(hold1.ID, approval.ApprovalApproved, "ops"); err != nil {
		t.Fatalf("Decide hold1: %v", err)
	}
	if _, err := mgr.ResolveHold(ctx, addr, "exec", holdArgs, "critical", "r-2", "danger", ""); err != nil {
		t.Fatalf("ResolveHold consume approved: %v", err)
	}
	hold2, err := mgr.ResolveHold(ctx, addr, "exec", holdArgs, "critical", "r-2", "danger", "")
	if err != nil || hold2.ID == hold1.ID {
		t.Fatalf("ResolveHold after consume = (%+v, %v), want fresh id", hold2, err)
	}
	mu.Lock()
	if len(events) != 3 || events[2].ID != hold2.ID {
		mu.Unlock()
		t.Fatalf("OnPending events after renewal = %+v, want 3 with third=%s", events, hold2.ID)
	}
	mu.Unlock()

	reentrantMgr := approval.NewApprovalManager(time.Minute)
	var decidedInCallback atomic.Bool
	reentrantMgr.OnPending(func(req approval.ApprovalRequest) {
		if _, err := reentrantMgr.Decide(req.ID, approval.ApprovalApproved, "sync-callback"); err != nil {
			t.Errorf("Decide inside OnPending: %v", err)
			return
		}
		decidedInCallback.Store(true)
	})
	reentrantReq, err := reentrantMgr.ResolveHold(ctx, addr, "exec", []byte(`{"sync":1}`), "high", "r-sync", "sync", "")
	if err != nil {
		t.Fatalf("reentrant ResolveHold: %v", err)
	}
	if !decidedInCallback.Load() {
		t.Fatalf("OnPending did not execute synchronous Decide")
	}
	if got := reentrantMgr.LookupByID(reentrantReq.ID); got == nil || got.Status != approval.ApprovalApproved {
		t.Fatalf("LookupByID after callback Decide = %+v, want approved", got)
	}

	failErr := errors.New("disk full")
	var failNotified atomic.Int32
	failMgr := approval.NewApprovalManager(time.Minute, approval.WithApprovalFactCommitter(
		func(context.Context, durable.FactRecord) (durable.CommittedFact, error) {
			return durable.CommittedFact{}, failErr
		},
	))
	failMgr.OnPending(func(approval.ApprovalRequest) {
		failNotified.Add(1)
	})
	if _, err := failMgr.RequestIn(ctx, addr, "fail-1", "exec", []byte(`{"fail":1}`), "high", "r-f", "fail"); !errors.Is(err, failErr) {
		t.Fatalf("RequestIn persist error = %v, want %v", err, failErr)
	}
	if _, err := failMgr.ResolveHold(ctx, addr, "exec", []byte(`{"fail":2}`), "high", "r-f", "fail", ""); !errors.Is(err, failErr) {
		t.Fatalf("ResolveHold persist error = %v, want %v", err, failErr)
	}
	if failNotified.Load() != 0 {
		t.Fatalf("OnPending fired %d times after persistence failure, want 0", failNotified.Load())
	}

	raceMgr := approval.NewApprovalManager(time.Minute)
	var baseCount atomic.Int64
	raceMgr.OnPending(func(req approval.ApprovalRequest) {
		if req.Status == approval.ApprovalPending {
			baseCount.Add(1)
		}
	})
	const workers = 8
	const perWorker = 10
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			raceMgr.OnPending(func(approval.ApprovalRequest) {})
			for step := range perWorker {
				args := []byte(strings.Repeat("x", id+1) + string(rune('a'+step)))
				if step%2 == 0 {
					_, _ = raceMgr.RequestIn(ctx, addr, "", "exec", args, "high", "r-race", "race")
				} else {
					_, _ = raceMgr.ResolveHold(ctx, addr, "exec", args, "high", "r-race", "race", "")
				}
			}
		}(w)
	}
	wg.Wait()
	if got := baseCount.Load(); got != workers*perWorker {
		t.Fatalf("concurrent OnPending base callback count = %d, want %d", got, workers*perWorker)
	}
}
