package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task"
)

type fencedCountingStore struct {
	durable.FactStore
	mu               sync.Mutex
	appendCommitteds int
	gets             []event.EventID
	scans            []durable.ScanQuery
	fullScanBodies   int
	saveCheckpoints  int
	loadCheckpoints  int
	failAppend       error
}

func (s *fencedCountingStore) setFailAppend(err error) {
	s.mu.Lock()
	s.failAppend = err
	s.mu.Unlock()
}

func (s *fencedCountingStore) reset() {
	s.mu.Lock()
	s.appendCommitteds = 0
	s.gets = nil
	s.scans = nil
	s.fullScanBodies = 0
	s.saveCheckpoints = 0
	s.loadCheckpoints = 0
	s.mu.Unlock()
}

func (s *fencedCountingStore) snapshot() (appendCommitteds int, gets []event.EventID, scans []durable.ScanQuery, fullScanBodies, saveCheckpoints, loadCheckpoints int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appendCommitteds, append([]event.EventID(nil), s.gets...), append([]durable.ScanQuery(nil), s.scans...), s.fullScanBodies, s.saveCheckpoints, s.loadCheckpoints
}

func (s *fencedCountingStore) AppendCommitted(ctx context.Context, scope durable.Scope, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	s.mu.Lock()
	s.appendCommitteds++
	err := s.failAppend
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.FactStore.AppendCommitted(ctx, scope, records...)
}

func (s *fencedCountingStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	s.mu.Lock()
	s.gets = append(s.gets, id)
	s.mu.Unlock()
	return s.FactStore.Get(ctx, scope, id)
}

func (s *fencedCountingStore) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	records, err := s.FactStore.Scan(ctx, query)
	s.mu.Lock()
	s.scans = append(s.scans, query)
	if !query.HeadersOnly {
		s.fullScanBodies += len(records)
	}
	s.mu.Unlock()
	return records, err
}

func (s *fencedCountingStore) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	return s.FactStore.ListScopes(ctx)
}

func (s *fencedCountingStore) SaveCheckpoint(ctx context.Context, scope durable.Scope, cutSeq int64, payload []byte) error {
	s.mu.Lock()
	s.saveCheckpoints++
	s.mu.Unlock()
	return s.FactStore.SaveCheckpoint(ctx, scope, cutSeq, payload)
}

func (s *fencedCountingStore) LoadCheckpoint(ctx context.Context, scope durable.Scope) (durable.CheckpointSnapshot, bool, error) {
	s.mu.Lock()
	s.loadCheckpoints++
	s.mu.Unlock()
	return s.FactStore.LoadCheckpoint(ctx, scope)
}

type fencedTrackerConsumer struct {
	name    string
	mu      sync.Mutex
	pending map[event.Address]bool
	seenIDs map[event.Address][]event.EventID
}

func newFencedTrackerConsumer(name string) *fencedTrackerConsumer {
	return &fencedTrackerConsumer{
		name:    name,
		pending: map[event.Address]bool{},
		seenIDs: map[event.Address][]event.EventID{},
	}
}

func (c *fencedTrackerConsumer) Name() string { return c.name }

func (c *fencedTrackerConsumer) setPending(addr event.Address, val bool) {
	c.mu.Lock()
	c.pending[addr] = val
	c.mu.Unlock()
}

func (c *fencedTrackerConsumer) isPending(addr event.Address) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pending[addr]
}

func (c *fencedTrackerConsumer) seenCount(addr event.Address) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.seenIDs[addr])
}

func (c *fencedTrackerConsumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.seenIDs[scope] = append(c.seenIDs[scope], record.ID)
	c.mu.Unlock()
	return nil
}

func (c *fencedTrackerConsumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	p := c.pending[scope]
	c.mu.Unlock()
	return json.Marshal(struct {
		Pending bool `json:"pending"`
	}{Pending: p})
}

func (c *fencedTrackerConsumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var payload struct {
		Pending bool `json:"pending"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}
	c.mu.Lock()
	c.pending[scope] = payload.Pending
	c.mu.Unlock()
	return nil
}

func fencedSeedRecord(scope durable.Scope, id event.EventID, content string, ts time.Time) durable.FactRecord {
	body := []byte(content)
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        id,
			Scope:     scope,
			Timestamp: ts,
			Type:      event.TypeFileFact,
			BodyLen:   int64(len(body)),
			Summary:   content,
		},
		Body: body,
	}
}

func fencedTaskRecord(scope durable.Scope, id event.EventID, body []byte, ts time.Time) durable.FactRecord {
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        id,
			Scope:     scope,
			Timestamp: ts,
			Type:      task.TaskRecordFactType,
			BodyLen:   int64(len(body)),
			Summary:   string(id),
		},
		Body: body,
	}
}

func fencedHasScope(scopes []durable.Scope, target durable.Scope) bool {
	for _, s := range scopes {
		if s == target {
			return true
		}
	}
	return false
}

func fencedCollectLedgerFiles(t *testing.T, root string) (activeLogs, checkpointFiles, historyLogs []string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		switch filepath.Base(path) {
		case "active.log":
			activeLogs = append(activeLogs, path)
		case "checkpoint.json":
			checkpointFiles = append(checkpointFiles, path)
		case "history.log":
			historyLogs = append(historyLogs, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return activeLogs, checkpointFiles, historyLogs
}

func fencedDecodeEnvelope(t *testing.T, body []byte) (int64, event.EventID, map[string]json.RawMessage) {
	t.Helper()
	var env struct {
		Version    int                        `json:"version"`
		CutSeq     int64                      `json:"cut_seq"`
		CutEventID event.EventID              `json:"cut_event_id"`
		Slices     map[string]json.RawMessage `json:"slices"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode checkpoint envelope: %v", err)
	}
	return env.CutSeq, env.CutEventID, env.Slices
}

type checkpointFactCommitter struct {
	cp *checkpoint.Consumer
}

func (c checkpointFactCommitter) CommitFact(ctx context.Context, fact plugin.PendingFact) (plugin.CommittedFact, error) {
	scope := durable.Framework()
	if fact.Target.IsComplete() {
		scope = durable.Session(fact.Target)
	}
	rec := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        fact.ID,
			Scope:     scope,
			Timestamp: fact.Timestamp,
			Type:      fact.Type,
			BodyLen:   int64(len(fact.Body)),
			Summary:   fact.Summary,
			Meta:      fact.Meta,
		},
		Body: fact.Body,
	}
	committed, err := c.cp.CommitFact(ctx, scope, rec)
	if err != nil {
		return plugin.CommittedFact{}, err
	}
	return plugin.CommittedFact{
		ID:            committed.Header.ID,
		Seq:           committed.Header.Seq,
		Timestamp:     committed.Header.Timestamp,
		Type:          committed.Header.Type,
		PayloadSHA256: committed.Header.PayloadSHA256,
		BodyLen:       committed.Header.BodyLen,
		Summary:       committed.Header.Summary,
		Meta:          committed.Header.Meta,
		Body:          fact.Body,
	}, nil
}

// TestFencedCommitSaltedCheckpointNoABAResurrectionAndAutoRotate verifies fenced commits, ABA safety, periodic snapshots, and corrupt replay.
func TestFencedCommitSaltedCheckpointNoABAResurrectionAndAutoRotate(t *testing.T) {
	ctx := context.Background()
	baseTime := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	mainDir := t.TempDir()
	raw1, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: mainDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenFactStore main #1: %v", err)
	}
	counted := &fencedCountingStore{FactStore: durable.GuardFactStore(raw1)}
	addr := event.Address{AgentID: "agent-fenced", SessionID: "session-main"}
	scope := durable.Session(addr)
	sender := newSendSpy(1)
	taskReg := task.NewMemoryRegistry()
	tracker := newFencedTrackerConsumer("tracker")
	cp, err := checkpoint.NewConsumer(counted, []plugin.StatefulConsumer{taskReg, tracker})
	if err != nil {
		_ = raw1.Close()
		t.Fatalf("checkpoint.NewConsumer main #1: %v", err)
	}
	delBundle, err := delivery.NewModule(counted, sender, delivery.WithBackoff(time.Millisecond)).Build(ctx, plugin.ModuleEnv{
		AgentID:   addr.AgentID,
		Committer: checkpointFactCommitter{cp: cp},
	}, nil)
	if err != nil {
		_ = raw1.Close()
		t.Fatalf("delivery.NewModule.Build main #1: %v", err)
	}
	dc := delBundle.Consumers[0].(*delivery.Consumer)
	if err := cp.Register(dc); err != nil {
		_ = raw1.Close()
		t.Fatalf("cp.Register(dc): %v", err)
	}

	counted.reset()
	seedCommitted, err := cp.CommitFact(ctx, scope, fencedSeedRecord(scope, "evt-seed-1", "seed", baseTime))
	if err != nil {
		_ = raw1.Close()
		t.Fatalf("CommitFact seed: %v", err)
	}
	if !seedCommitted.Fresh || seedCommitted.Header.Seq != 1 || seedCommitted.Header.PayloadSHA256 == "" {
		_ = raw1.Close()
		t.Fatalf("CommitFact seed header = %+v, want Fresh=true Seq=1 non-empty sha256", seedCommitted)
	}
	if appendCommitteds, gets, _, _, _, _ := counted.snapshot(); appendCommitteds != 1 || len(gets) != 0 {
		_ = raw1.Close()
		t.Fatalf("CommitFact seed I/O = (appendCommitteds=%d, gets=%v), want (1, [])", appendCommitteds, gets)
	}
	if !fencedHasScope(cp.DirtyScopes(), scope) {
		_ = raw1.Close()
		t.Fatalf("DirtyScopes after CommitFact = %v, want %s included", cp.DirtyScopes(), scope)
	}

	counted.reset()
	taskSpec := task.Spec{
		CallID: "call-1", DedupKey: "dedup-1", InvocationID: "inv-1", InstanceID: "inst-1",
		Description: "fenced task", Source: addr, Target: addr, TriggerSource: "user", Execution: "serialized",
	}
	admittedBody, err := task.EncodeAdmittedFact("task-fenced-1", taskSpec)
	if err != nil {
		_ = raw1.Close()
		t.Fatalf("EncodeAdmittedFact: %v", err)
	}
	settledBody, err := task.EncodeSettledFact("task-fenced-1", task.StatusSettled, "ok", "evt-res-1")
	if err != nil {
		_ = raw1.Close()
		t.Fatalf("EncodeSettledFact: %v", err)
	}
	if _, err := cp.CommitFact(ctx, scope, fencedTaskRecord(scope, "evt-task-admit-1", admittedBody, baseTime.Add(time.Second))); err != nil {
		_ = raw1.Close()
		t.Fatalf("CommitFact task admitted: %v", err)
	}
	if _, err := cp.CommitFact(ctx, scope, fencedTaskRecord(scope, "evt-task-settle-1", settledBody, baseTime.Add(2*time.Second))); err != nil {
		_ = raw1.Close()
		t.Fatalf("CommitFact task settled: %v", err)
	}
	if appendCommitteds, gets, _, _, _, _ := counted.snapshot(); appendCommitteds != 2 || len(gets) != 0 {
		_ = raw1.Close()
		t.Fatalf("task fact commit I/O = (appendCommitteds=%d, gets=%v), want (2, [])", appendCommitteds, gets)
	}
	if entry, ok := taskReg.Get("task-fenced-1"); !ok || entry.Status != task.StatusSettled || entry.Consumed {
		_ = raw1.Close()
		t.Fatalf("taskReg.Get(task-fenced-1) = (%+v, %v), want settled unconsumed", entry, ok)
	}
	if pending := taskReg.PendingReflow(addr); len(pending) != 1 || pending[0].TaskID != "task-fenced-1" {
		_ = raw1.Close()
		t.Fatalf("PendingReflow = %+v, want task-fenced-1", pending)
	}
	if unsettled := taskReg.UnsettledTasks(addr); len(unsettled) != 0 {
		_ = raw1.Close()
		t.Fatalf("UnsettledTasks = %+v, want empty", unsettled)
	}

	counted.reset()
	_, _ = dc.Deliver(ctx, "ob-main-1", plugin.DeliveryPayload{ObligationID: "ob-main-1", Target: addr, Content: "deliver me"})
	if appendCommitteds, _, _, _, _, _ := counted.snapshot(); appendCommitteds != 1 {
		_ = raw1.Close()
		t.Fatalf("dc.Deliver I/O = (appendCommitteds=%d), want 1", appendCommitteds)
	}
	if _, err := dc.RunDueRetries(ctx, time.Now().Add(time.Minute)); err != nil {
		_ = raw1.Close()
		t.Fatalf("dc.RunDueRetries: %v", err)
	}
	if got := len(sender.Contents()); got != 1 {
		_ = raw1.Close()
		t.Fatalf("sender contents after retry = %d, want 1", got)
	}
	if !fencedHasScope(cp.DirtyScopes(), scope) {
		_ = raw1.Close()
		t.Fatalf("DirtyScopes after delivery settlement = %v, want %s", cp.DirtyScopes(), scope)
	}

	headersBeforeCkp, err := raw1.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil {
		_ = raw1.Close()
		t.Fatalf("Scan headers before checkpoint: %v", err)
	}
	var maxBizSeq int64
	for _, rec := range headersBeforeCkp {
		if rec.Header.Seq > maxBizSeq {
			maxBizSeq = rec.Header.Seq
		}
	}
	counted.reset()
	ckpMain, err := cp.CheckpointScope(ctx, scope)
	if err != nil {
		_ = raw1.Close()
		t.Fatalf("CheckpointScope main: %v", err)
	}
	if appendCommitteds, gets, _, _, saveCheckpoints, _ := counted.snapshot(); appendCommitteds != 0 || len(gets) != 0 || saveCheckpoints != 1 {
		_ = raw1.Close()
		t.Fatalf("CheckpointScope I/O = (appendCommitteds=%d, gets=%v, saveCheckpoints=%d), want (0, [], 1)", appendCommitteds, gets, saveCheckpoints)
	}
	if fencedHasScope(cp.DirtyScopes(), scope) {
		_ = raw1.Close()
		t.Fatalf("DirtyScopes still contains %s after CheckpointScope", scope)
	}
	mainCutSeq, _, mainSlices := fencedDecodeEnvelope(t, ckpMain.Payload)
	if mainCutSeq != maxBizSeq || ckpMain.CutSeq != maxBizSeq {
		_ = raw1.Close()
		t.Fatalf("main checkpoint cut_seq = (%d, %d), want %d", ckpMain.CutSeq, mainCutSeq, maxBizSeq)
	}
	var mainDelSlice struct {
		Obligations []json.RawMessage `json:"obligations"`
	}
	if err := json.Unmarshal(mainSlices[delivery.ConsumerName], &mainDelSlice); err != nil {
		_ = raw1.Close()
		t.Fatalf("decode delivery slice: %v", err)
	}
	if len(mainDelSlice.Obligations) != 0 {
		_ = raw1.Close()
		t.Fatalf("main delivery slice retains unsettled obligations: %d", len(mainDelSlice.Obligations))
	}
	if !strings.Contains(string(mainSlices[task.RegistryConsumerName]), "task-fenced-1") {
		_ = raw1.Close()
		t.Fatalf("task slice misses unconsumed settled task: %s", mainSlices[task.RegistryConsumerName])
	}

	consumedBody, err := task.EncodeConsumedFact("task-fenced-1", "evt-con-1")
	if err != nil {
		_ = raw1.Close()
		t.Fatalf("EncodeConsumedFact: %v", err)
	}
	if _, err := cp.CommitFact(ctx, scope, fencedTaskRecord(scope, "evt-task-consume-1", consumedBody, baseTime.Add(3*time.Second))); err != nil {
		_ = raw1.Close()
		t.Fatalf("CommitFact task consumed: %v", err)
	}
	ckpAfterConsume, err := cp.CheckpointScope(ctx, scope)
	if err != nil {
		_ = raw1.Close()
		t.Fatalf("CheckpointScope after consume: %v", err)
	}
	_, _, consumeSlices := fencedDecodeEnvelope(t, ckpAfterConsume.Payload)
	if strings.TrimSpace(string(consumeSlices[task.RegistryConsumerName])) != "{}" {
		_ = raw1.Close()
		t.Fatalf("task slice after consume = %s, want empty object", consumeSlices[task.RegistryConsumerName])
	}
	if _, err := cp.CheckpointScope(ctx, durable.Framework()); err != nil {
		_ = raw1.Close()
		t.Fatalf("CheckpointScope framework: %v", err)
	}
	if err := raw1.Close(); err != nil {
		t.Fatalf("close main store #1: %v", err)
	}

	raw2, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: mainDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenFactStore main #2: %v", err)
	}
	coldCounted := &fencedCountingStore{FactStore: durable.GuardFactStore(raw2)}
	dc2 := delivery.NewConsumer(coldCounted, sender, delivery.WithBackoff(time.Millisecond))
	taskReg2 := task.NewMemoryRegistry()
	tracker2 := newFencedTrackerConsumer("tracker")
	cp2, err := checkpoint.NewConsumer(coldCounted, []plugin.StatefulConsumer{dc2, taskReg2, tracker2})
	if err != nil {
		_ = raw2.Close()
		t.Fatalf("checkpoint.NewConsumer main #2: %v", err)
	}
	coldCounted.reset()
	if err := cp2.RestoreAll(ctx); err != nil {
		_ = raw2.Close()
		t.Fatalf("RestoreAll: %v", err)
	}
	if _, _, _, _, _, loadCheckpoints := coldCounted.snapshot(); loadCheckpoints < 1 {
		_ = raw2.Close()
		t.Fatalf("cold RestoreAll loadCheckpoints = %d, want >= 1", loadCheckpoints)
	}
	if tracker2.seenCount(addr) != 0 {
		_ = raw2.Close()
		t.Fatalf("cold RestoreAll replayed %d covered facts instead of loading checkpoint", tracker2.seenCount(addr))
	}
	if len(dc2.Obligations()) != 0 {
		_ = raw2.Close()
		t.Fatalf("cold delivery obligations = %+v, want empty", dc2.Obligations())
	}
	if _, err := dc2.RunDueRetries(ctx, time.Now().Add(time.Minute)); err != nil {
		_ = raw2.Close()
		t.Fatalf("cold RunDueRetries: %v", err)
	}
	if got := len(sender.Contents()); got != 1 {
		_ = raw2.Close()
		t.Fatalf("sender contents after cold reboot = %d, want 1", got)
	}
	if pending := taskReg2.PendingReflow(addr); len(pending) != 0 {
		_ = raw2.Close()
		t.Fatalf("cold PendingReflow = %+v, want empty", pending)
	}
	if len(cp2.DirtyScopes()) != 0 {
		_ = raw2.Close()
		t.Fatalf("DirtyScopes after clean cold restore = %v, want empty", cp2.DirtyScopes())
	}
	if err := raw2.Close(); err != nil {
		t.Fatalf("close main store #2: %v", err)
	}

	abaDir := t.TempDir()
	abaRaw1, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: abaDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenFactStore ABA #1: %v", err)
	}
	abaStore1 := durable.GuardFactStore(abaRaw1)
	abaAddr := event.Address{AgentID: "agent-aba", SessionID: "session-aba"}
	abaScope := durable.Session(abaAddr)
	abaTracker1 := newFencedTrackerConsumer("aba_tracker")
	abaDC1 := delivery.NewConsumer(abaStore1, newSendSpy(0))
	cpABA1, err := checkpoint.NewConsumer(abaStore1, []plugin.StatefulConsumer{abaDC1, abaTracker1})
	if err != nil {
		_ = abaRaw1.Close()
		t.Fatalf("checkpoint.NewConsumer ABA #1: %v", err)
	}
	if _, err := cpABA1.CommitFact(ctx, abaScope, fencedSeedRecord(abaScope, "evt-aba-1", "seed", baseTime)); err != nil {
		_ = abaRaw1.Close()
		t.Fatalf("ABA CommitFact seed: %v", err)
	}
	abaTracker1.setPending(abaAddr, false)
	ckpA, err := cpABA1.CheckpointScope(ctx, abaScope)
	if err != nil {
		_ = abaRaw1.Close()
		t.Fatalf("ABA CheckpointScope A: %v", err)
	}
	abaTracker1.setPending(abaAddr, true)
	if _, err := cpABA1.CheckpointScope(ctx, abaScope); err != nil {
		_ = abaRaw1.Close()
		t.Fatalf("ABA CheckpointScope B: %v", err)
	}
	abaTracker1.setPending(abaAddr, false)
	ckpAPrime, err := cpABA1.CheckpointScope(ctx, abaScope)
	if err != nil {
		_ = abaRaw1.Close()
		t.Fatalf("ABA CheckpointScope A': %v", err)
	}
	_, _, aSlices := fencedDecodeEnvelope(t, ckpA.Payload)
	_, _, aPrimeSlices := fencedDecodeEnvelope(t, ckpAPrime.Payload)
	if strings.TrimSpace(string(aSlices["aba_tracker"])) != `{"pending":false}` || strings.TrimSpace(string(aPrimeSlices["aba_tracker"])) != `{"pending":false}` {
		_ = abaRaw1.Close()
		t.Fatalf("ABA payloads = (A=%s, A'=%s), want pending=false", aSlices["aba_tracker"], aPrimeSlices["aba_tracker"])
	}
	if err := abaRaw1.Close(); err != nil {
		t.Fatalf("close ABA store #1: %v", err)
	}

	abaRaw2, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: abaDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenFactStore ABA #2: %v", err)
	}
	abaStore2 := durable.GuardFactStore(abaRaw2)
	abaTracker2 := newFencedTrackerConsumer("aba_tracker")
	abaDC2 := delivery.NewConsumer(abaStore2, newSendSpy(0))
	cpABA2, err := checkpoint.NewConsumer(abaStore2, []plugin.StatefulConsumer{abaDC2, abaTracker2})
	if err != nil {
		_ = abaRaw2.Close()
		t.Fatalf("checkpoint.NewConsumer ABA #2: %v", err)
	}
	if err := cpABA2.RestoreScope(ctx, abaScope); err != nil {
		_ = abaRaw2.Close()
		t.Fatalf("ABA RestoreScope #2: %v", err)
	}
	if abaTracker2.isPending(abaAddr) {
		_ = abaRaw2.Close()
		t.Fatalf("ABA state resurrected pending=true from stale checkpoint B")
	}
	if err := abaRaw2.Close(); err != nil {
		t.Fatalf("close ABA store #2: %v", err)
	}

	rotDir := t.TempDir()
	rotRaw1, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: rotDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenFactStore periodic #1: %v", err)
	}
	rotCounted1 := &fencedCountingStore{FactStore: durable.GuardFactStore(rotRaw1)}
	rotAddr := event.Address{AgentID: "agent-rot", SessionID: "session-rot"}
	rotScope := durable.Session(rotAddr)
	rotTracker1 := newFencedTrackerConsumer("rot_tracker")
	cpRot1, err := checkpoint.NewConsumer(rotCounted1, []plugin.StatefulConsumer{rotTracker1}, checkpoint.WithEveryN(4))
	if err != nil {
		_ = rotRaw1.Close()
		t.Fatalf("checkpoint.NewConsumer periodic #1: %v", err)
	}
	for i := 1; i <= 6; i++ {
		rec := fencedSeedRecord(rotScope, event.EventID(fmt.Sprintf("evt-rot-%d", i)), fmt.Sprintf("body-%d", i), baseTime.Add(time.Duration(i)*time.Second))
		if _, err := cpRot1.CommitFact(ctx, rotScope, rec); err != nil {
			_ = rotRaw1.Close()
			t.Fatalf("periodic CommitFact %d: %v", i, err)
		}
	}
	if _, _, _, _, autoSaves, _ := rotCounted1.snapshot(); autoSaves < 1 {
		_ = rotRaw1.Close()
		t.Fatalf("WithEveryN(4) saveCheckpoints = %d, want >= 1", autoSaves)
	}
	if _, err := cpRot1.CheckpointScope(ctx, rotScope); err != nil {
		_ = rotRaw1.Close()
		t.Fatalf("periodic CheckpointScope: %v", err)
	}
	if err := rotRaw1.Close(); err != nil {
		t.Fatalf("close periodic store #1: %v", err)
	}
	activeLogs, checkpointFiles, historyLogs := fencedCollectLedgerFiles(t, rotDir)
	if len(activeLogs) != 1 || len(checkpointFiles) != 1 || len(historyLogs) != 0 {
		t.Fatalf("single-layer layout = (active=%v, checkpoint=%v, history=%v), want (1, 1, 0)", activeLogs, checkpointFiles, historyLogs)
	}

	rotRaw2, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: rotDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenFactStore periodic #2: %v", err)
	}
	rotTracker2 := newFencedTrackerConsumer("rot_tracker")
	cpRot2, err := checkpoint.NewConsumer(durable.GuardFactStore(rotRaw2), []plugin.StatefulConsumer{rotTracker2}, checkpoint.WithEveryN(4))
	if err != nil {
		_ = rotRaw2.Close()
		t.Fatalf("checkpoint.NewConsumer periodic #2: %v", err)
	}
	if err := cpRot2.RestoreScope(ctx, rotScope); err != nil {
		_ = rotRaw2.Close()
		t.Fatalf("periodic RestoreScope #2: %v", err)
	}
	if rotTracker2.seenCount(rotAddr) != 0 {
		_ = rotRaw2.Close()
		t.Fatalf("snapshot restore replayed %d facts, want 0", rotTracker2.seenCount(rotAddr))
	}
	mark, ok := cpRot2.Watermark("rot_tracker", rotScope)
	if !ok || mark.Seq != 6 || mark.EventID != "evt-rot-6" {
		_ = rotRaw2.Close()
		t.Fatalf("snapshot watermark = (%+v, %v), want Seq=6 EventID=evt-rot-6", mark, ok)
	}
	if err := rotRaw2.Close(); err != nil {
		t.Fatalf("close periodic store #2: %v", err)
	}

	if err := os.WriteFile(checkpointFiles[0], []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("corrupt checkpoint.json: %v", err)
	}
	rotRaw3, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: rotDir, WriteRights: false})
	if err != nil {
		t.Fatalf("OpenFactStore periodic #3: %v", err)
	}
	defer func() { _ = rotRaw3.Close() }()
	rotTracker3 := newFencedTrackerConsumer("rot_tracker")
	rotTracker3.setPending(rotAddr, true)
	cpRot3, err := checkpoint.NewConsumer(durable.GuardFactStore(rotRaw3), []plugin.StatefulConsumer{rotTracker3}, checkpoint.WithEveryN(4))
	if err != nil {
		t.Fatalf("checkpoint.NewConsumer periodic #3: %v", err)
	}
	if err := cpRot3.RestoreScope(ctx, rotScope); err != nil {
		t.Fatalf("corrupt checkpoint RestoreScope #3: %v", err)
	}
	if rotTracker3.isPending(rotAddr) {
		t.Fatalf("corrupt checkpoint reset did not clear stale pending state")
	}
	if rotTracker3.seenCount(rotAddr) != 6 {
		t.Fatalf("corrupt checkpoint replay count = %d, want 6 from Seq 1", rotTracker3.seenCount(rotAddr))
	}
	replayMark, replayOK := cpRot3.Watermark("rot_tracker", rotScope)
	if !replayOK || replayMark != mark {
		t.Fatalf("replay watermark = (%+v, %v), want %+v", replayMark, replayOK, mark)
	}
}

// TestFencedCommitRejectsBypassAndPreservesStateOnAppendFailure verifies failed commits and closed stores leave consumer state and watermarks untouched.
func TestFencedCommitRejectsBypassAndPreservesStateOnAppendFailure(t *testing.T) {
	ctx := context.Background()
	baseTime := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	base := durable.GuardFactStore(ledger.NewMemoryFactStore())
	defer func() { _ = base.Close() }()
	fsStore := &fencedCountingStore{FactStore: base}
	addr := event.Address{AgentID: "agent-neg", SessionID: "session-neg"}
	scope := durable.Session(addr)
	freshScope := durable.Session(event.Address{AgentID: "agent-neg", SessionID: "session-fresh"})

	sender := newSendSpy(1)
	taskReg := task.NewMemoryRegistry()
	tracker := newFencedTrackerConsumer("neg_tracker")
	cp, err := checkpoint.NewConsumer(fsStore, []plugin.StatefulConsumer{taskReg, tracker})
	if err != nil {
		t.Fatalf("checkpoint.NewConsumer: %v", err)
	}
	delBundle, err := delivery.NewModule(fsStore, sender, delivery.WithBackoff(time.Millisecond)).Build(ctx, plugin.ModuleEnv{
		AgentID:   addr.AgentID,
		Committer: checkpointFactCommitter{cp: cp},
	}, nil)
	if err != nil {
		t.Fatalf("delivery.NewModule.Build: %v", err)
	}
	dc := delBundle.Consumers[0].(*delivery.Consumer)
	if err := cp.Register(dc); err != nil {
		t.Fatalf("cp.Register(dc): %v", err)
	}

	if _, err := cp.CommitFact(ctx, scope, fencedSeedRecord(scope, "evt-neg-seed", "seed", baseTime)); err != nil {
		t.Fatalf("seed CommitFact: %v", err)
	}
	spec := task.Spec{
		CallID: "call-ok", DedupKey: "dedup-ok", InvocationID: "inv-ok", InstanceID: "inst-ok",
		Description: "ok task", Source: addr, Target: addr, TriggerSource: "user", Execution: "serialized",
	}
	admitOK, err := task.EncodeAdmittedFact("task-ok", spec)
	if err != nil {
		t.Fatalf("EncodeAdmittedFact(task-ok): %v", err)
	}
	if _, err := cp.CommitFact(ctx, scope, fencedTaskRecord(scope, "evt-task-ok-admit", admitOK, baseTime.Add(100*time.Millisecond))); err != nil {
		t.Fatalf("seed task CommitFact: %v", err)
	}
	_, _ = dc.Deliver(ctx, "ob-keep", plugin.DeliveryPayload{ObligationID: "ob-keep", Target: addr, Content: "keep"})
	if _, err := cp.CheckpointScope(ctx, scope); err != nil {
		t.Fatalf("seed CheckpointScope: %v", err)
	}

	priorMark, markOK := cp.Watermark(tracker.Name(), scope)
	priorSeen := tracker.seenCount(addr)
	priorObs := dc.Obligations()
	priorHeaders, err := base.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil {
		t.Fatalf("Scan prior headers: %v", err)
	}
	if !markOK || len(priorObs) != 1 || priorObs[0].ID != "ob-keep" {
		t.Fatalf("precondition failed: mark=(%+v,%v) obs=%+v", priorMark, markOK, priorObs)
	}

	diskErr := errors.New("disk full")
	fsStore.setFailAppend(diskErr)
	fsStore.reset()

	if _, err := cp.CommitFact(ctx, freshScope, fencedSeedRecord(freshScope, "evt-neg-fail", "fail", baseTime.Add(time.Second))); !errors.Is(err, diskErr) {
		t.Fatalf("CommitFact on diskErr = %v, want disk full", err)
	}
	if fencedHasScope(cp.DirtyScopes(), freshScope) {
		t.Fatalf("failed CommitFact dirtied %s", freshScope)
	}
	if _, err := cp.CommitFact(ctx, scope, fencedSeedRecord(scope, "evt-neg-fail-2", "fail-2", baseTime.Add(2*time.Second))); !errors.Is(err, diskErr) {
		t.Fatalf("CommitFact scope on diskErr = %v, want disk full", err)
	}
	afterMark, _ := cp.Watermark(tracker.Name(), scope)
	if afterMark != priorMark || tracker.seenCount(addr) != priorSeen {
		t.Fatalf("failed CommitFact mutated tracker: mark=%+v->%+v seen=%d->%d", priorMark, afterMark, priorSeen, tracker.seenCount(addr))
	}

	_, deliverCause := dc.Deliver(ctx, "ob-fail", plugin.DeliveryPayload{ObligationID: "ob-fail", Target: addr, Content: "should not stick"})
	if !strings.Contains(deliverCause, "disk full") {
		t.Fatalf("dc.Deliver cause on diskErr = %q, want disk full", deliverCause)
	}
	if st, ok := dc.StateOf("ob-fail"); ok {
		t.Fatalf("failed dc.Deliver polluted memory state for ob-fail: %q", st)
	}
	if got := dc.Obligations(); len(got) != 1 || got[0].ID != "ob-keep" {
		t.Fatalf("failed dc.Deliver mutated obligations: %+v", got)
	}
	if _, err := dc.RunDueRetries(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("dc.RunDueRetries returned unexpected error: %v", err)
	}
	if got := dc.Obligations(); len(got) != 1 || got[0].ID != "ob-keep" {
		t.Fatalf("failed RunDueRetries settlement mutated ob-keep: %+v", got)
	}

	admitFail, err := task.EncodeAdmittedFact("task-fail", spec)
	if err != nil {
		t.Fatalf("EncodeAdmittedFact(task-fail): %v", err)
	}
	if _, err := cp.CommitFact(ctx, scope, fencedTaskRecord(scope, "evt-task-fail-admit", admitFail, baseTime.Add(3*time.Second))); !errors.Is(err, diskErr) {
		t.Fatalf("task admit CommitFact on diskErr = %v, want disk full", err)
	}
	settleFail, err := task.EncodeSettledFact("task-ok", task.StatusFailed, "disk full", "")
	if err != nil {
		t.Fatalf("EncodeSettledFact(task-ok): %v", err)
	}
	if _, err := cp.CommitFact(ctx, scope, fencedTaskRecord(scope, "evt-task-ok-settle-fail", settleFail, baseTime.Add(4*time.Second))); !errors.Is(err, diskErr) {
		t.Fatalf("task settle CommitFact on diskErr = %v, want disk full", err)
	}
	if _, leaked := taskReg.Get("task-fail"); leaked {
		t.Fatalf("failed task admission polluted registry")
	}
	if entry, ok := taskReg.Get("task-ok"); !ok || entry.Status != task.StatusAccepted {
		t.Fatalf("failed task settlement mutated task-ok: (%+v, %v)", entry, ok)
	}
	afterHeaders, err := base.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil {
		t.Fatalf("Scan after headers: %v", err)
	}
	if len(afterHeaders) != len(priorHeaders) {
		t.Fatalf("failed writes left partial frames: before=%d after=%d", len(priorHeaders), len(afterHeaders))
	}

	closedStore := ledger.NewMemoryFactStore()
	if err := closedStore.Close(); err != nil {
		t.Fatalf("Close closedStore: %v", err)
	}
	closedTaskReg := task.NewMemoryRegistry()
	closedCP, err := checkpoint.NewConsumer(closedStore, []plugin.StatefulConsumer{closedTaskReg})
	if err != nil {
		t.Fatalf("checkpoint.NewConsumer closed: %v", err)
	}
	closedBundle, err := delivery.NewModule(nil, newSendSpy(0)).Build(ctx, plugin.ModuleEnv{
		AgentID:   addr.AgentID,
		Committer: checkpointFactCommitter{cp: closedCP},
	}, nil)
	if err != nil {
		t.Fatalf("delivery.NewModule.Build closed: %v", err)
	}
	closedDC := closedBundle.Consumers[0].(*delivery.Consumer)
	if err := closedCP.Register(closedDC); err != nil {
		t.Fatalf("closedCP.Register(closedDC): %v", err)
	}
	if _, err := closedCP.CommitFact(ctx, scope, fencedSeedRecord(scope, "evt-closed", "closed", baseTime)); !errors.Is(err, durable.ErrClosed) {
		t.Fatalf("CommitFact on closed store = %v, want ErrClosed", err)
	}
	if _, cause := closedDC.Deliver(ctx, "ob-closed", plugin.DeliveryPayload{ObligationID: "ob-closed", Target: addr, Content: "closed"}); !strings.Contains(cause, durable.ErrClosed.Error()) {
		t.Fatalf("closed dc.Deliver cause = %q, want ErrClosed", cause)
	}
	if len(closedDC.Obligations()) != 0 {
		t.Fatalf("closed dc.Deliver retained obligations: %+v", closedDC.Obligations())
	}
	admitClosed, err := task.EncodeAdmittedFact("task-closed", spec)
	if err != nil {
		t.Fatalf("EncodeAdmittedFact(task-closed): %v", err)
	}
	if _, err := closedCP.CommitFact(ctx, scope, fencedTaskRecord(scope, "evt-task-closed-admit", admitClosed, baseTime.Add(time.Second))); !errors.Is(err, durable.ErrClosed) {
		t.Fatalf("closed task CommitFact = %v, want ErrClosed", err)
	}
	if _, leaked := closedTaskReg.Get("task-closed"); leaked {
		t.Fatalf("closed task CommitFact polluted registry")
	}
}
