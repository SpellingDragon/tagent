package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

type fencedCountingStore struct {
	durable.FactStore
	mu               sync.Mutex
	appends          int
	appendCommitteds int
	gets             []event.EventID
	readSlices       int
	scans            []durable.ScanQuery
	fullScanBodies   int
	failAppend       error
}

func (s *fencedCountingStore) setFailAppend(err error) {
	s.mu.Lock()
	s.failAppend = err
	s.mu.Unlock()
}

func (s *fencedCountingStore) reset() {
	s.mu.Lock()
	s.appends = 0
	s.appendCommitteds = 0
	s.gets = nil
	s.readSlices = 0
	s.scans = nil
	s.fullScanBodies = 0
	s.mu.Unlock()
}

func (s *fencedCountingStore) snapshot() (appends, appendCommitteds int, gets []event.EventID, readSlices int, scans []durable.ScanQuery, fullScanBodies int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appends, s.appendCommitteds, append([]event.EventID(nil), s.gets...), s.readSlices, append([]durable.ScanQuery(nil), s.scans...), s.fullScanBodies
}

func (s *fencedCountingStore) Append(ctx context.Context, records ...durable.FactRecord) error {
	s.mu.Lock()
	s.appends++
	err := s.failAppend
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.FactStore.Append(ctx, records...)
}

func (s *fencedCountingStore) AppendCommitted(ctx context.Context, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	s.mu.Lock()
	s.appendCommitteds++
	err := s.failAppend
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if cs, ok := s.FactStore.(durable.CommittedFactStore); ok {
		return cs.AppendCommitted(ctx, records...)
	}
	return ledger.AppendCommitted(ctx, s.FactStore, records...)
}

func (s *fencedCountingStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	s.mu.Lock()
	s.gets = append(s.gets, id)
	s.mu.Unlock()
	return s.FactStore.Get(ctx, scope, id)
}

func (s *fencedCountingStore) ReadSlice(ctx context.Context, scope durable.Scope, id event.EventID, offset, limit int64) ([]byte, int64, bool, error) {
	s.mu.Lock()
	s.readSlices++
	s.mu.Unlock()
	return s.FactStore.ReadSlice(ctx, scope, id, offset, limit)
}

func (s *fencedCountingStore) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	records, err := s.FactStore.Scan(ctx, query)
	s.mu.Lock()
	s.scans = append(s.scans, query)
	if !query.HeadersOnly {
		for _, rec := range records {
			if rec.Header.Type != event.TypeCheckpoint {
				s.fullScanBodies++
			}
		}
	}
	s.mu.Unlock()
	return records, err
}

func (s *fencedCountingStore) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	lister, ok := s.FactStore.(ledger.ScopeLister)
	if !ok {
		return nil, checkpoint.ErrScopeListerUnsupported
	}
	return lister.ListScopes(ctx)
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

func fencedHasScope(scopes []durable.Scope, target durable.Scope) bool {
	for _, s := range scopes {
		if s == target {
			return true
		}
	}
	return false
}

func fencedHistoryLogSize(t *testing.T, root string) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || filepath.Base(path) != "history.log" {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s for history.log: %v", root, err)
	}
	return total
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

// TestFencedCommitSaltedCheckpointNoABAResurrectionAndAutoRotate verifies fenced commits, salted ABA checkpoints, auto-rotation, and zero-body cold boot.
func TestFencedCommitSaltedCheckpointNoABAResurrectionAndAutoRotate(t *testing.T) {
	ctx := context.Background()
	baseTime := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	mainDir := t.TempDir()
	tier1, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: mainDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier main #1: %v", err)
	}
	counted := &fencedCountingStore{FactStore: tier1.Store}
	addr := event.Address{AgentID: "agent-fenced", SessionID: "session-main"}
	scope := durable.Session(addr)
	sender := newSendSpy(1)
	dc := delivery.NewConsumer(counted, sender, delivery.WithBackoff(time.Millisecond))
	durableCommit := state.NewEmptyDurableCommit(counted, nil)
	tracker := newFencedTrackerConsumer("tracker")
	cp := checkpoint.NewConsumer(counted)
	for _, c := range []plugin.StatefulConsumer{dc, durableCommit, tracker} {
		if err := cp.Register(c); err != nil {
			_ = tier1.Close()
			t.Fatalf("Register(%s): %v", c.Name(), err)
		}
	}

	counted.reset()
	seedCommitted, err := cp.CommitFact(ctx, fencedSeedRecord(scope, "evt-seed-1", "seed", baseTime))
	if err != nil {
		_ = tier1.Close()
		t.Fatalf("CommitFact seed: %v", err)
	}
	if !seedCommitted.Fresh || seedCommitted.Header.Seq != 1 || seedCommitted.Header.PayloadSHA256 == "" {
		_ = tier1.Close()
		t.Fatalf("CommitFact seed header = %+v, want Fresh=true Seq=1 non-empty sha256", seedCommitted)
	}
	if appends, appendCommitteds, gets, _, _, _ := counted.snapshot(); appends != 0 || appendCommitteds != 1 || len(gets) != 0 {
		_ = tier1.Close()
		t.Fatalf("CommitFact seed I/O = (appends=%d, appendCommitteds=%d, gets=%v), want (0, 1, [])", appends, appendCommitteds, gets)
	}
	if !fencedHasScope(cp.DirtyScopes(), scope) {
		_ = tier1.Close()
		t.Fatalf("DirtyScopes after CommitFact = %v, want %s included", cp.DirtyScopes(), scope)
	}

	counted.reset()
	taskSpec := task.Spec{
		CallID: "call-1", DedupKey: "dedup-1", InvocationID: "inv-1", InstanceID: "inst-1",
		Description: "fenced task", Source: addr, Target: addr, TriggerSource: "user", Execution: "serialized",
	}
	if err := durableCommit.Declare(ctx, "task-fenced-1", taskSpec); err != nil {
		_ = tier1.Close()
		t.Fatalf("durableCommit.Declare: %v", err)
	}
	commitRes, err := durableCommit.Commit(ctx, task.CommitRecord{
		MutationID: "mut-1", TaskID: "task-fenced-1", ExpectedRevision: 0, Status: task.StatusRunning,
	})
	if err != nil || commitRes != task.CommitCommitted {
		_ = tier1.Close()
		t.Fatalf("durableCommit.Commit = (%v, %v), want committed", commitRes, err)
	}
	if appends, appendCommitteds, gets, _, _, _ := counted.snapshot(); appends != 0 || appendCommitteds < 2 || len(gets) != 0 {
		_ = tier1.Close()
		t.Fatalf("durableCommit I/O = (appends=%d, appendCommitteds=%d, gets=%v), want (0, >=2, [])", appends, appendCommitteds, gets)
	}

	counted.reset()
	_, _ = dc.Deliver(ctx, "ob-main-1", plugin.DeliveryPayload{ObligationID: "ob-main-1", Target: addr, Content: "deliver me"})
	if appends, appendCommitteds, _, _, _, _ := counted.snapshot(); appends != 0 || appendCommitteds != 1 {
		_ = tier1.Close()
		t.Fatalf("dc.Deliver I/O = (appends=%d, appendCommitteds=%d), want (0, 1)", appends, appendCommitteds)
	}
	if _, err := dc.RunDueRetries(ctx, time.Now().Add(time.Minute)); err != nil {
		_ = tier1.Close()
		t.Fatalf("dc.RunDueRetries: %v", err)
	}
	if got := len(sender.Contents()); got != 1 {
		_ = tier1.Close()
		t.Fatalf("sender contents after retry = %d, want 1", got)
	}
	if !fencedHasScope(cp.DirtyScopes(), scope) {
		_ = tier1.Close()
		t.Fatalf("DirtyScopes after delivery settlement = %v, want %s", cp.DirtyScopes(), scope)
	}

	headersBeforeCkp, err := tier1.Store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil {
		_ = tier1.Close()
		t.Fatalf("Scan headers before checkpoint: %v", err)
	}
	var maxBizSeq int64
	for _, rec := range headersBeforeCkp {
		if rec.Header.Type != event.TypeCheckpoint && rec.Header.Seq > maxBizSeq {
			maxBizSeq = rec.Header.Seq
		}
	}
	counted.reset()
	ckpMain, err := cp.CheckpointScope(ctx, scope)
	if err != nil {
		_ = tier1.Close()
		t.Fatalf("CheckpointScope main: %v", err)
	}
	if appends, appendCommitteds, gets, _, _, _ := counted.snapshot(); appends != 0 || appendCommitteds != 1 || len(gets) != 0 {
		_ = tier1.Close()
		t.Fatalf("CheckpointScope I/O = (appends=%d, appendCommitteds=%d, gets=%v), want (0, 1, [])", appends, appendCommitteds, gets)
	}
	if fencedHasScope(cp.DirtyScopes(), scope) {
		_ = tier1.Close()
		t.Fatalf("DirtyScopes still contains %s after CheckpointScope", scope)
	}
	mainCutSeq, _, mainSlices := fencedDecodeEnvelope(t, ckpMain.Body)
	if mainCutSeq != maxBizSeq {
		_ = tier1.Close()
		t.Fatalf("main checkpoint cut_seq = %d, want %d", mainCutSeq, maxBizSeq)
	}
	var mainDelSlice struct {
		Obligations []json.RawMessage `json:"obligations"`
	}
	if err := json.Unmarshal(mainSlices[delivery.ConsumerName], &mainDelSlice); err != nil {
		_ = tier1.Close()
		t.Fatalf("decode delivery slice: %v", err)
	}
	if len(mainDelSlice.Obligations) != 0 {
		_ = tier1.Close()
		t.Fatalf("main delivery slice retains unsettled obligations: %d", len(mainDelSlice.Obligations))
	}
	if _, err := cp.CheckpointScope(ctx, durable.Framework()); err != nil {
		_ = tier1.Close()
		t.Fatalf("CheckpointScope framework: %v", err)
	}
	if err := tier1.Close(); err != nil {
		t.Fatalf("close main tier #1: %v", err)
	}

	tier2, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: mainDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier main #2: %v", err)
	}
	coldCounted := &fencedCountingStore{FactStore: tier2.Store}
	dc2 := delivery.NewConsumer(coldCounted, sender, delivery.WithBackoff(time.Millisecond))
	durable2 := state.NewEmptyDurableCommit(coldCounted, nil)
	tracker2 := newFencedTrackerConsumer("tracker")
	cp2 := checkpoint.NewConsumer(coldCounted)
	for _, c := range []plugin.StatefulConsumer{dc2, durable2, tracker2} {
		if err := cp2.Register(c); err != nil {
			_ = tier2.Close()
			t.Fatalf("cold Register(%s): %v", c.Name(), err)
		}
	}
	coldCounted.reset()
	if err := cp2.RestoreAll(ctx); err != nil {
		_ = tier2.Close()
		t.Fatalf("RestoreAll: %v", err)
	}
	_, _, coldGets, coldSlices, coldScans, coldFullBodies := coldCounted.snapshot()
	if coldFullBodies != 0 || coldSlices != 0 {
		_ = tier2.Close()
		t.Fatalf("cold RestoreAll read business bodies: fullBodies=%d slices=%d", coldFullBodies, coldSlices)
	}
	for _, sc := range coldScans {
		if !sc.HeadersOnly {
			_ = tier2.Close()
			t.Fatalf("cold RestoreAll executed non-HeadersOnly scan: %+v", sc)
		}
	}
	for _, id := range coldGets {
		if !strings.HasPrefix(string(id), "ckp-") {
			_ = tier2.Close()
			t.Fatalf("cold RestoreAll read business frame body %q", id)
		}
	}
	if len(dc2.Obligations()) != 0 {
		_ = tier2.Close()
		t.Fatalf("cold delivery obligations = %+v, want empty", dc2.Obligations())
	}
	if _, err := dc2.RunDueRetries(ctx, time.Now().Add(time.Minute)); err != nil {
		_ = tier2.Close()
		t.Fatalf("cold RunDueRetries: %v", err)
	}
	if got := len(sender.Contents()); got != 1 {
		_ = tier2.Close()
		t.Fatalf("sender contents after cold reboot = %d, want 1", got)
	}
	if len(cp2.DirtyScopes()) != 0 {
		_ = tier2.Close()
		t.Fatalf("DirtyScopes after clean cold restore = %v, want empty", cp2.DirtyScopes())
	}
	if err := tier2.Close(); err != nil {
		t.Fatalf("close main tier #2: %v", err)
	}

	abaDir := t.TempDir()
	abaTier1, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: abaDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier ABA #1: %v", err)
	}
	abaAddr := event.Address{AgentID: "agent-aba", SessionID: "session-aba"}
	abaScope := durable.Session(abaAddr)
	abaTracker1 := newFencedTrackerConsumer("aba_tracker")
	abaDC1 := delivery.NewConsumer(abaTier1.Store, newSendSpy(0))
	cpABA1 := checkpoint.NewConsumer(abaTier1.Store)
	if err := cpABA1.Register(abaDC1); err != nil {
		_ = abaTier1.Close()
		t.Fatalf("ABA Register dc: %v", err)
	}
	if err := cpABA1.Register(abaTracker1); err != nil {
		_ = abaTier1.Close()
		t.Fatalf("ABA Register tracker: %v", err)
	}
	if _, err := cpABA1.CommitFact(ctx, fencedSeedRecord(abaScope, "evt-aba-1", "seed", baseTime)); err != nil {
		_ = abaTier1.Close()
		t.Fatalf("ABA CommitFact seed: %v", err)
	}
	abaTracker1.setPending(abaAddr, false)
	ckpA, err := cpABA1.CheckpointScope(ctx, abaScope)
	if err != nil {
		_ = abaTier1.Close()
		t.Fatalf("ABA CheckpointScope A: %v", err)
	}
	abaTracker1.setPending(abaAddr, true)
	ckpB, err := cpABA1.CheckpointScope(ctx, abaScope)
	if err != nil {
		_ = abaTier1.Close()
		t.Fatalf("ABA CheckpointScope B: %v", err)
	}
	abaTracker1.setPending(abaAddr, false)
	ckpAPrime, err := cpABA1.CheckpointScope(ctx, abaScope)
	if err != nil {
		_ = abaTier1.Close()
		t.Fatalf("ABA CheckpointScope A': %v", err)
	}
	if ckpAPrime.Header.ID == ckpA.Header.ID || ckpAPrime.Header.Seq <= ckpB.Header.Seq {
		_ = abaTier1.Close()
		t.Fatalf("ABA collision: A=(%s,seq=%d) B=(%s,seq=%d) A'=(%s,seq=%d)",
			ckpA.Header.ID, ckpA.Header.Seq, ckpB.Header.ID, ckpB.Header.Seq, ckpAPrime.Header.ID, ckpAPrime.Header.Seq)
	}
	if err := abaTier1.Close(); err != nil {
		t.Fatalf("close ABA tier #1: %v", err)
	}

	abaTier2, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: abaDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier ABA #2: %v", err)
	}
	abaTracker2 := newFencedTrackerConsumer("aba_tracker")
	abaDC2 := delivery.NewConsumer(abaTier2.Store, newSendSpy(0))
	cpABA2 := checkpoint.NewConsumer(abaTier2.Store)
	if err := cpABA2.Register(abaDC2); err != nil {
		_ = abaTier2.Close()
		t.Fatalf("ABA Register #2 dc: %v", err)
	}
	if err := cpABA2.Register(abaTracker2); err != nil {
		_ = abaTier2.Close()
		t.Fatalf("ABA Register #2 tracker: %v", err)
	}
	if err := cpABA2.RestoreScope(ctx, abaScope); err != nil {
		_ = abaTier2.Close()
		t.Fatalf("ABA RestoreScope #2: %v", err)
	}
	if abaTracker2.isPending(abaAddr) {
		_ = abaTier2.Close()
		t.Fatalf("ABA state resurrected pending=true from stale checkpoint B")
	}
	if err := abaTier2.Close(); err != nil {
		t.Fatalf("close ABA tier #2: %v", err)
	}

	rotDir := t.TempDir()
	rotTier1, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: rotDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier rotate #1: %v", err)
	}
	rotAddr := event.Address{AgentID: "agent-rot", SessionID: "session-rot"}
	rotScope := durable.Session(rotAddr)
	rotTracker1 := newFencedTrackerConsumer("rot_tracker")
	cpRot1 := checkpoint.NewConsumer(rotTier1.Store, checkpoint.WithRotateThreshold(4))
	if err := cpRot1.Register(rotTracker1); err != nil {
		_ = rotTier1.Close()
		t.Fatalf("rotate Register #1: %v", err)
	}
	for i := 1; i <= 6; i++ {
		rec := fencedSeedRecord(rotScope, event.EventID(fmt.Sprintf("evt-rot-%d", i)), fmt.Sprintf("body-%d", i), baseTime.Add(time.Duration(i)*time.Second))
		if _, err := cpRot1.CommitFact(ctx, rec); err != nil {
			_ = rotTier1.Close()
			t.Fatalf("rotate CommitFact %d: %v", i, err)
		}
	}
	if _, err := cpRot1.CheckpointScope(ctx, rotScope); err != nil {
		_ = rotTier1.Close()
		t.Fatalf("rotate CheckpointScope: %v", err)
	}
	if err := rotTier1.Close(); err != nil {
		t.Fatalf("close rotate tier #1: %v", err)
	}
	if histBytes := fencedHistoryLogSize(t, rotDir); histBytes == 0 {
		t.Fatalf("history.log bytes = 0 after reaching rotate threshold, want > 0")
	}

	rotTier2, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: rotDir, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier rotate #2: %v", err)
	}
	rotCounted := &fencedCountingStore{FactStore: rotTier2.Store}
	rotTracker2 := newFencedTrackerConsumer("rot_tracker")
	cpRot2 := checkpoint.NewConsumer(rotCounted, checkpoint.WithRotateThreshold(4))
	if err := cpRot2.Register(rotTracker2); err != nil {
		_ = rotTier2.Close()
		t.Fatalf("rotate Register #2: %v", err)
	}
	rotCounted.reset()
	if err := cpRot2.RestoreScope(ctx, rotScope); err != nil {
		_ = rotTier2.Close()
		t.Fatalf("rotate RestoreScope #2: %v", err)
	}
	_, _, rotGets, rotSlices, _, rotFullBodies := rotCounted.snapshot()
	if rotFullBodies != 0 || rotSlices != 0 {
		_ = rotTier2.Close()
		t.Fatalf("rotated RestoreScope read business bodies: fullBodies=%d slices=%d", rotFullBodies, rotSlices)
	}
	for _, id := range rotGets {
		if !strings.HasPrefix(string(id), "ckp-") {
			_ = rotTier2.Close()
			t.Fatalf("rotated RestoreScope read business frame body %q", id)
		}
	}
	mark, ok := cpRot2.Watermark("rot_tracker", rotScope)
	if !ok || mark.Seq != 6 || mark.EventID != "evt-rot-6" {
		_ = rotTier2.Close()
		t.Fatalf("rotated watermark = (%+v, %v), want Seq=6 EventID=evt-rot-6", mark, ok)
	}
	if err := rotTier2.Close(); err != nil {
		t.Fatalf("close rotate tier #2: %v", err)
	}
}

// TestFencedCommitRejectsBypassAndPreservesStateOnAppendFailure verifies failed commits and closed stores leave consumer state and watermarks untouched.
func TestFencedCommitRejectsBypassAndPreservesStateOnAppendFailure(t *testing.T) {
	ctx := context.Background()
	baseTime := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	base := ledger.NewMemoryFactStore()
	defer func() { _ = base.Close() }()
	fsStore := &fencedCountingStore{FactStore: base}
	addr := event.Address{AgentID: "agent-neg", SessionID: "session-neg"}
	scope := durable.Session(addr)
	freshScope := durable.Session(event.Address{AgentID: "agent-neg", SessionID: "session-fresh"})

	sender := newSendSpy(1)
	dc := delivery.NewConsumer(fsStore, sender, delivery.WithBackoff(time.Millisecond))
	durableCommit := state.NewEmptyDurableCommit(fsStore, nil)
	tracker := newFencedTrackerConsumer("neg_tracker")
	cp := checkpoint.NewConsumer(fsStore)
	for _, c := range []plugin.StatefulConsumer{dc, durableCommit, tracker} {
		if err := cp.Register(c); err != nil {
			t.Fatalf("Register(%s): %v", c.Name(), err)
		}
	}

	if _, err := cp.CommitFact(ctx, fencedSeedRecord(scope, "evt-neg-seed", "seed", baseTime)); err != nil {
		t.Fatalf("seed CommitFact: %v", err)
	}
	spec := task.Spec{
		CallID: "call-ok", DedupKey: "dedup-ok", InvocationID: "inv-ok", InstanceID: "inst-ok",
		Description: "ok task", Source: addr, Target: addr, TriggerSource: "user", Execution: "serialized",
	}
	if err := durableCommit.Declare(ctx, "task-ok", spec); err != nil {
		t.Fatalf("seed durableCommit.Declare: %v", err)
	}
	_, _ = dc.Deliver(ctx, "ob-keep", plugin.DeliveryPayload{ObligationID: "ob-keep", Target: addr, Content: "keep"})
	if _, err := cp.CheckpointScope(ctx, scope); err != nil {
		t.Fatalf("seed CheckpointScope: %v", err)
	}

	priorMark, markOK := cp.Watermark(tracker.Name(), scope)
	priorSeen := tracker.seenCount(addr)
	priorObs := dc.Obligations()
	priorRev := durableCommit.Revision("task-ok")
	priorFacts := len(durableCommit.Facts("task-ok"))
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

	if _, err := cp.CommitFact(ctx, fencedSeedRecord(freshScope, "evt-neg-fail", "fail", baseTime.Add(time.Second))); !errors.Is(err, diskErr) {
		t.Fatalf("CommitFact on diskErr = %v, want disk full", err)
	}
	if fencedHasScope(cp.DirtyScopes(), freshScope) {
		t.Fatalf("failed CommitFact dirtied %s", freshScope)
	}
	if _, err := cp.CommitFact(ctx, fencedSeedRecord(scope, "evt-neg-fail-2", "fail-2", baseTime.Add(2*time.Second))); !errors.Is(err, diskErr) {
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

	if err := durableCommit.Declare(ctx, "task-fail", spec); !errors.Is(err, diskErr) {
		t.Fatalf("durableCommit.Declare on diskErr = %v, want disk full", err)
	}
	if _, err := durableCommit.Commit(ctx, task.CommitRecord{
		MutationID: "mut-fail", TaskID: "task-ok", ExpectedRevision: priorRev, Status: task.StatusRunning,
	}); !errors.Is(err, diskErr) {
		t.Fatalf("durableCommit.Commit on diskErr = %v, want disk full", err)
	}
	if durableCommit.Revision("task-ok") != priorRev || len(durableCommit.Facts("task-ok")) != priorFacts || len(durableCommit.Facts("task-fail")) != 0 {
		t.Fatalf("failed durableCommit mutated memory tables")
	}
	if appends, _, _, _, _, _ := fsStore.snapshot(); appends != 0 {
		t.Fatalf("bypassed CommitFact with %d raw Append calls", appends)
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
	closedDC := delivery.NewConsumer(closedStore, newSendSpy(0))
	closedDurable := state.NewEmptyDurableCommit(closedStore, nil)
	closedCP := checkpoint.NewConsumer(closedStore)
	if err := closedCP.Register(closedDC); err != nil {
		t.Fatalf("closed Register dc: %v", err)
	}
	if err := closedCP.Register(closedDurable); err != nil {
		t.Fatalf("closed Register durable: %v", err)
	}
	if _, err := closedCP.CommitFact(ctx, fencedSeedRecord(scope, "evt-closed", "closed", baseTime)); !errors.Is(err, durable.ErrClosed) {
		t.Fatalf("CommitFact on closed store = %v, want ErrClosed", err)
	}
	if _, cause := closedDC.Deliver(ctx, "ob-closed", plugin.DeliveryPayload{ObligationID: "ob-closed", Target: addr, Content: "closed"}); !strings.Contains(cause, durable.ErrClosed.Error()) {
		t.Fatalf("closed dc.Deliver cause = %q, want ErrClosed", cause)
	}
	if len(closedDC.Obligations()) != 0 {
		t.Fatalf("closed dc.Deliver retained obligations: %+v", closedDC.Obligations())
	}
	if err := closedDurable.Declare(ctx, "task-closed", spec); !errors.Is(err, durable.ErrClosed) {
		t.Fatalf("closed durable.Declare = %v, want ErrClosed", err)
	}
	if _, err := closedDurable.Commit(ctx, task.CommitRecord{
		MutationID: "mut-closed", TaskID: "task-closed", ExpectedRevision: 0, Status: task.StatusRunning,
	}); !errors.Is(err, durable.ErrClosed) {
		t.Fatalf("closed durable.Commit = %v, want ErrClosed", err)
	}
	if len(closedDurable.Facts("task-closed")) != 0 || closedDurable.Revision("task-closed") != 0 {
		t.Fatalf("closed durableCommit mutated memory tables")
	}
}
