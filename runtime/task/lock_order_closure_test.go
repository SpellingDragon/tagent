package task_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
)

type closureStubConsumer struct {
	name string
}

func (c *closureStubConsumer) Name() string { return c.name }

func (c *closureStubConsumer) Apply(_ context.Context, _ event.Address, _ plugin.CommittedFact) error {
	return nil
}

func (c *closureStubConsumer) Snapshot(_ context.Context, _ event.Address) ([]byte, error) {
	return []byte(`{}`), nil
}

func (c *closureStubConsumer) Restore(_ context.Context, _ event.Address, _ []byte) error {
	return nil
}

type closureHookCommit struct {
	mu      sync.Mutex
	fail    bool
	failErr error
	onCall  func()
	inner   *task.MemoryCommit
}

func (c *closureHookCommit) Commit(ctx context.Context, record task.CommitRecord) (task.CommitResult, error) {
	if c.onCall != nil {
		c.onCall()
	}
	c.mu.Lock()
	shouldFail := c.fail
	err := c.failErr
	c.mu.Unlock()
	if shouldFail {
		return task.CommitNotCommitted, err
	}
	return c.inner.Commit(ctx, record)
}

type closureCountingEmbedder struct {
	calls atomic.Int64
}

func (e *closureCountingEmbedder) Embed(_ context.Context, _ string) ([]float32, error) {
	e.calls.Add(1)
	return []float32{1, 0.5, 0.25}, nil
}

type closureSpySender struct {
	mu      sync.Mutex
	inUse   atomic.Int64
	maxIn   atomic.Int64
	sentCnt atomic.Int64
	blockCh chan struct{}
	entered chan struct{}
}

func (s *closureSpySender) Send(_ context.Context, _ event.Address, _ string) error {
	cur := s.inUse.Add(1)
	for {
		prev := s.maxIn.Load()
		if cur <= prev || s.maxIn.CompareAndSwap(prev, cur) {
			break
		}
	}
	if s.entered != nil {
		select {
		case s.entered <- struct{}{}:
		default:
		}
	}
	if s.blockCh != nil {
		<-s.blockCh
	}
	s.sentCnt.Add(1)
	s.inUse.Add(-1)
	return nil
}

func makeClosureEventRecord(t *testing.T, scope durable.Scope, key event.EventID, at time.Time, text string) durable.FactRecord {
	t.Helper()
	addr, ok := scope.Address()
	if !ok {
		t.Fatalf("expected session scope, got %s", scope)
	}
	ev := event.Event{
		Key:       key,
		Type:      event.TypeAgentOutput,
		Timestamp: at,
		Meta:      map[string]string{event.MetaKeyEventSummary: text},
		Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: text},
		Owner:     addr,
	}
	body, err := memory.BodyFromEvent(ev, "text/plain")
	if err != nil {
		t.Fatalf("BodyFromEvent(%s): %v", key, err)
	}
	raw, err := body.Encode()
	if err != nil {
		t.Fatalf("Encode(%s): %v", key, err)
	}
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        key,
			Scope:     scope,
			Timestamp: at,
			Type:      event.TypeAgentOutput,
			BodyLen:   int64(len(raw)),
			Summary:   text,
		},
		Body: raw,
	}
}

func runWithDeadline(t *testing.T, label string, d time.Duration, fn func()) bool {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		t.Errorf("%s timed out after %s (suspected lock-order deadlock)", label, d)
		return false
	}
}

func TestLockOrderNoDeadlockRotateIntentRecoveryZeroHistoryDoubleReadAndSketchSLRU(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	func() {
		root := t.TempDir()
		store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
		if err != nil {
			t.Fatalf("open fact store: %v", err)
		}
		defer func() { _ = store.Close() }()

		cp := checkpoint.NewConsumer(store, checkpoint.WithRotateThreshold(32))
		durableCommit := state.NewEmptyDurableCommit(store, nil)
		registry := task.NewMemoryRegistry(durableCommit, task.NewMemoryAdmission(), task.WithConcurrencyLimit(128))
		mailbox := state.NewMemoryStore(state.NewAuthority(), durableCommit)
		mailboxConsumer := state.NewMailboxConsumer(mailbox)

		if err := cp.Register(durableCommit); err != nil {
			t.Fatalf("register durableCommit: %v", err)
		}
		if err := cp.Register(registry); err != nil {
			t.Fatalf("register registry: %v", err)
		}
		if err := cp.Register(mailboxConsumer); err != nil {
			t.Fatalf("register mailboxConsumer: %v", err)
		}

		addr := event.Address{AgentID: "agent-lock", SessionID: "session-lock"}
		otherAddr := event.Address{AgentID: "agent-other", SessionID: "session-other"}
		inst := event.InstanceID("inst-lock")
		scope := durable.Session(addr)
		if _, err := mailbox.Establish(ctx, addr, inst); err != nil {
			t.Fatalf("establish mailbox: %v", err)
		}

		ok := runWithDeadline(t, "concurrent task/mailbox/checkpoint", 5*time.Second, func() {
			var wg sync.WaitGroup
			errCh := make(chan error, 128)
			recordErr := func(err error) {
				if err != nil {
					select {
					case errCh <- err:
					default:
					}
				}
			}

			for g := 0; g < 3; g++ {
				wg.Add(1)
				go func(g int) {
					defer wg.Done()
					for i := 0; i < 6; i++ {
						spec := task.Spec{
							CallID:        fmt.Sprintf("call-%d-%d", g, i),
							DedupKey:      task.DedupKey(fmt.Sprintf("dedup-%d-%d", g, i)),
							InvocationID:  event.InvocationID(fmt.Sprintf("inv-%d-%d", g, i)),
							InstanceID:    inst,
							Description:   "lock order task",
							Source:        addr,
							Target:        addr,
							TriggerSource: "user",
							Execution:     "serialized",
						}
						receipt, err := registry.Register(ctx, spec)
						if err != nil {
							recordErr(fmt.Errorf("Register %d-%d: %w", g, i, err))
							return
						}
						_, err = registry.Advance(ctx, receipt.TaskID, task.StatusRunning, task.MutationID(fmt.Sprintf("run:%s", receipt.TaskID)), nil)
						if err != nil {
							recordErr(fmt.Errorf("Advance running %d-%d: %w", g, i, err))
							return
						}
						notice := task.Notice{TaskID: receipt.TaskID, Round: 1, Kind: task.NoticeSettled, Seq: 0}
						env := task.Envelope{Notice: notice, Target: addr, Source: addr, TargetInstance: inst}
						_, err = registry.Advance(ctx, receipt.TaskID, task.StatusSettled, task.MutationID(fmt.Sprintf("settle:%s:1", receipt.TaskID)), []task.Envelope{env})
						if err != nil {
							recordErr(fmt.Errorf("Advance settled %d-%d: %w", g, i, err))
							return
						}
						if err := mailbox.TrackDelivery(ctx, receipt.TaskID, task.HandoffTarget{Target: addr, TargetInstance: inst}); err != nil {
							recordErr(fmt.Errorf("TrackDelivery %d-%d: %w", g, i, err))
							return
						}
						seat, err := mailbox.AcceptNoticeClaimed(ctx, notice)
						if err != nil {
							recordErr(fmt.Errorf("AcceptNoticeClaimed %d-%d: %w", g, i, err))
							return
						}
						if err := mailbox.Consume(ctx, seat.Address, seat.Instance, seat.AcceptSeq); err != nil {
							recordErr(fmt.Errorf("Consume %d-%d: %w", g, i, err))
							return
						}
					}
				}(g)
			}

			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 12; i++ {
					if _, err := cp.CheckpointScope(ctx, scope); err != nil {
						recordErr(fmt.Errorf("CheckpointScope %d: %w", i, err))
						return
					}
					time.Sleep(time.Millisecond)
				}
			}()

			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 12; i++ {
					body, err := task.EncodeTaskRecord(task.TaskRecord{
						Fact: task.CommitRecord{
							MutationID:       task.MutationID(fmt.Sprintf("xscope-%d", i)),
							TaskID:           event.TaskID(fmt.Sprintf("missing-task-%d", i)),
							ExpectedRevision: 0,
							Status:           task.StatusRunning,
						},
					})
					if err != nil {
						recordErr(err)
						return
					}
					_, err = cp.CommitFact(ctx, durable.FactRecord{
						Header: durable.FactHeader{
							ID:        event.EventID(fmt.Sprintf("xscope-fact-%d", i)),
							Scope:     durable.Session(otherAddr),
							Timestamp: base.Add(time.Duration(i) * time.Millisecond),
							Type:      task.TaskRecordFactType,
							BodyLen:   int64(len(body)),
							Summary:   "cross-scope task fact",
						},
						Body: body,
					})
					if err != nil {
						recordErr(fmt.Errorf("CommitFact cross-scope %d: %w", i, err))
						return
					}
				}
			}()

			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 30; i++ {
					body, err := task.EncodeTaskRecord(task.TaskRecord{
						Fact: task.CommitRecord{
							MutationID:       task.MutationID(fmt.Sprintf("apply-only-%d", i)),
							TaskID:           event.TaskID(fmt.Sprintf("apply-task-%d", i)),
							ExpectedRevision: 0,
							Status:           task.StatusRunning,
						},
					})
					if err != nil {
						recordErr(err)
						return
					}
					err = registry.Apply(ctx, otherAddr, plugin.CommittedFact{
						ID:   event.EventID(fmt.Sprintf("apply-fact-%d", i)),
						Type: task.TaskRecordFactType,
						Body: body,
					})
					if err != nil {
						recordErr(err)
						return
					}
				}
			}()

			wg.Wait()
			close(errCh)
			for err := range errCh {
				t.Errorf("concurrent lock-order run error: %v", err)
			}
		})
		if !ok {
			return
		}
	}()

	func() {
		root := t.TempDir()
		addr := event.Address{AgentID: "agent-rot", SessionID: "session-rot"}
		scope := durable.Session(addr)
		dir := filepath.Join(root, filepath.FromSlash(ledger.SessionRangeKey(addr)))
		activePath := filepath.Join(dir, "active.log")
		historyPath := filepath.Join(dir, "history.log")
		intentPath := filepath.Join(dir, "rotate.intent")

		store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		cp := checkpoint.NewConsumer(store, checkpoint.WithRotateThreshold(4))
		if err := cp.Register(&closureStubConsumer{name: "stub"}); err != nil {
			t.Fatalf("register stub consumer: %v", err)
		}

		for i := 1; i <= 6; i++ {
			rec := makeClosureEventRecord(t, scope, event.EventID(fmt.Sprintf("rot-%02d", i)), base.Add(time.Duration(i)*time.Second), fmt.Sprintf("msg %d", i))
			if _, err := cp.CommitFact(ctx, rec); err != nil {
				t.Fatalf("CommitFact %d: %v", i, err)
			}
		}

		histInfo, err := os.Stat(historyPath)
		if err != nil || histInfo.Size() == 0 {
			t.Fatalf("expected runtime auto-rotation to populate history.log, stat=(%v, %v)", histInfo, err)
		}
		baseHistorySize := histInfo.Size()
		activeHeaders, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
		if err != nil {
			t.Fatalf("scan after auto-rotate: %v", err)
		}
		hasCkp := false
		for _, rec := range activeHeaders {
			if rec.Header.Type == event.TypeCheckpoint {
				hasCkp = true
				break
			}
		}
		if !hasCkp {
			t.Fatalf("expected runtime auto-rotation to write a checkpoint frame")
		}
		if err := store.Close(); err != nil {
			t.Fatalf("close store: %v", err)
		}

		activeBytes, err := os.ReadFile(activePath)
		if err != nil || len(activeBytes) == 0 {
			t.Fatalf("read active.log: (%d, %v)", len(activeBytes), err)
		}
		histBytes, err := os.ReadFile(historyPath)
		if err != nil {
			t.Fatalf("read history.log: %v", err)
		}
		partial := append([]byte(nil), activeBytes[:min(len(activeBytes)/2, 24)]...)
		if err := os.WriteFile(historyPath, append(histBytes, partial...), 0o644); err != nil {
			t.Fatalf("write partial history tail: %v", err)
		}
		intentBytes, err := json.Marshal(map[string]int64{
			"base_history_size": baseHistorySize,
			"keep_from_seq":     999,
		})
		if err != nil {
			t.Fatalf("marshal rotate.intent: %v", err)
		}
		if err := os.WriteFile(intentPath, intentBytes, 0o644); err != nil {
			t.Fatalf("write rotate.intent: %v", err)
		}

		reopened, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
		if err != nil {
			t.Fatalf("reopen store for intent recovery: %v", err)
		}
		cp2 := checkpoint.NewConsumer(reopened, checkpoint.WithRotateThreshold(4))
		if err := cp2.Register(&closureStubConsumer{name: "stub"}); err != nil {
			t.Fatalf("register stub2: %v", err)
		}
		if err := cp2.RestoreAll(ctx); err != nil {
			_ = reopened.Close()
			t.Fatalf("RestoreAll after rotate.intent crash: %v", err)
		}
		if _, err := os.Stat(intentPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("rotate.intent still present after recovery: err=%v", err)
		}
		healedInfo, err := os.Stat(historyPath)
		if err != nil || healedInfo.Size() != baseHistorySize {
			t.Errorf("history.log size after intent recovery = (%v, %v), want %d", healedInfo, err, baseHistorySize)
		}
		if err := reopened.Close(); err != nil {
			t.Fatalf("close reopened: %v", err)
		}

		if err := os.Chmod(historyPath, 0o000); err != nil {
			t.Fatalf("chmod history.log 0000: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(historyPath, 0o644) })

		coldStore, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
		if err != nil {
			t.Fatalf("open coldStore: %v", err)
		}
		cp3 := checkpoint.NewConsumer(coldStore, checkpoint.WithRotateThreshold(4))
		if err := cp3.Register(&closureStubConsumer{name: "stub"}); err != nil {
			t.Fatalf("register stub3: %v", err)
		}
		if err := cp3.RestoreAll(ctx); err != nil {
			_ = os.Chmod(historyPath, 0o644)
			_ = coldStore.Close()
			t.Fatalf("cold RestoreAll read archived history.log: %v", err)
		}
		if err := os.Chmod(historyPath, 0o644); err != nil {
			t.Fatalf("restore history.log mode: %v", err)
		}
		if _, ok, err := coldStore.Get(ctx, scope, "rot-01"); err != nil || !ok {
			t.Errorf("archived fact rot-01 after cold boot = (ok=%v, err=%v), want (true, nil)", ok, err)
		}
		if err := coldStore.Close(); err != nil {
			t.Fatalf("close coldStore: %v", err)
		}
	}()

	func() {
		store := ledger.NewMemoryFactStore()
		defer func() { _ = store.Close() }()

		seedScope := durable.Session(event.Address{AgentID: "seed-sketch", SessionID: "s1"})
		workScope := durable.Session(event.Address{AgentID: "work-sketch", SessionID: "s1"})
		for i := 0; i < 64; i++ {
			rec := makeClosureEventRecord(t, seedScope, event.EventID(fmt.Sprintf("seed-%03d", i)), base.Add(time.Duration(i)*time.Second), fmt.Sprintf("seed warmup item %d", i))
			if err := store.Append(ctx, rec); err != nil {
				t.Fatalf("append seed %d: %v", i, err)
			}
		}
		const totalWork = 200
		for i := 0; i < totalWork; i++ {
			rec := makeClosureEventRecord(t, workScope, event.EventID(fmt.Sprintf("work-%03d", i)), base.Add(time.Duration(100+i)*time.Second), fmt.Sprintf("sketch candidate item %d", i))
			if err := store.Append(ctx, rec); err != nil {
				t.Fatalf("append work %d: %v", i, err)
			}
		}

		emb := &closureCountingEmbedder{}
		searcher := search.NewStoreSearcher(store, emb, search.NewRRFFusion())
		searcher.SetMaxCachedVectors(64)

		seedQuery := search.Query{Text: "seed warmup", Strategy: search.StrategyHybrid, Scopes: []durable.Scope{seedScope}, Limit: 20}
		workQuery := search.Query{Text: "sketch candidate", Strategy: search.StrategyHybrid, Scopes: []durable.Scope{workScope}, Limit: 20}

		if _, err := searcher.Search(ctx, seedQuery); err != nil {
			t.Fatalf("seed search: %v", err)
		}
		if _, err := searcher.Search(ctx, workQuery); err != nil {
			t.Fatalf("work round 1: %v", err)
		}
		var wg sync.WaitGroup
		errCh := make(chan error, 4)
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := searcher.Search(ctx, workQuery); err != nil {
					errCh <- err
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("concurrent work round 2: %v", err)
		}

		beforeRound3 := emb.calls.Load()
		if _, err := searcher.Search(ctx, workQuery); err != nil {
			t.Fatalf("work round 3: %v", err)
		}
		round3Calls := emb.calls.Load() - beforeRound3
		if round3Calls > 160 {
			t.Errorf("round 3 embedder calls = %d for %d candidates with maxEntries=64, want <= 160", round3Calls, totalWork)
		}
	}()
}

func TestRotateToHistoryWithoutIntentStillRefusesCorruptArchiveAndRollbackOnCommitError(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)

	func() {
		root := t.TempDir()
		addr := event.Address{AgentID: "agent-corrupt", SessionID: "session-corrupt"}
		scope := durable.Session(addr)
		dir := filepath.Join(root, filepath.FromSlash(ledger.SessionRangeKey(addr)))
		historyPath := filepath.Join(dir, "history.log")

		store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		for i := 1; i <= 3; i++ {
			rec := makeClosureEventRecord(t, scope, event.EventID(fmt.Sprintf("c-%02d", i)), base.Add(time.Duration(i)*time.Second), fmt.Sprintf("body %d", i))
			if err := store.Append(ctx, rec); err != nil {
				t.Fatalf("append %d: %v", i, err)
			}
		}
		if _, err := store.RotateToHistory(ctx, scope, 3); err != nil {
			t.Fatalf("RotateToHistory: %v", err)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("close store: %v", err)
		}

		orig, err := os.ReadFile(historyPath)
		if err != nil {
			t.Fatalf("read history.log: %v", err)
		}
		corrupted := append(append([]byte(nil), orig...), []byte("TGFSpartial")...)
		if err := os.WriteFile(historyPath, corrupted, 0o644); err != nil {
			t.Fatalf("corrupt history.log: %v", err)
		}

		reopened, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
		if err != nil {
			t.Fatalf("reopen corrupt store: %v", err)
		}
		defer func() { _ = reopened.Close() }()
		if _, err := reopened.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true}); !errors.Is(err, durable.ErrArchiveCorrupt) {
			t.Errorf("Scan on corrupt history without intent = %v, want ErrArchiveCorrupt", err)
		}
		after, err := os.ReadFile(historyPath)
		if err != nil || string(after) != string(corrupted) {
			t.Errorf("corrupt history.log without intent was modified")
		}
	}()

	func() {
		addr := event.Address{AgentID: "agent-rb", SessionID: "session-rb"}
		var registry *task.MemoryRegistry
		hook := &closureHookCommit{
			fail:    true,
			failErr: errors.New("injected commit failure"),
			inner:   task.NewMemoryCommit(nil),
		}
		registry = task.NewMemoryRegistry(hook, task.NewMemoryAdmission(), task.WithConcurrencyLimit(1))
		hook.onCall = func() {
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _, _ = registry.Lookup(ctx, "nonexistent")
			}()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Errorf("registry lock held while calling Commit port")
			}
		}
		spec := task.Spec{
			CallID:        "call-rb",
			DedupKey:      "dedup-rb",
			InvocationID:  "inv-rb",
			InstanceID:    "inst-rb",
			Description:   "rollback task",
			Source:        addr,
			Target:        addr,
			TriggerSource: "user",
			Execution:     "serialized",
		}
		if _, err := registry.Register(ctx, spec); err == nil {
			t.Fatalf("expected Register to fail on injected commit error")
		}
		hook.mu.Lock()
		hook.fail = false
		hook.onCall = nil
		hook.mu.Unlock()

		receipt, err := registry.Register(ctx, spec)
		if err != nil {
			t.Fatalf("retry Register after rollback failed: %v", err)
		}
		if receipt.Kind != task.AdmissionFresh {
			t.Errorf("retry Register Kind = %v, want AdmissionFresh", receipt.Kind)
		}
	}()

	func() {
		store := ledger.NewMemoryFactStore()
		durableCommit := state.NewEmptyDurableCommit(store, nil)
		mailbox := state.NewMemoryStore(state.NewAuthority(), durableCommit)

		var failConsume atomic.Bool
		failConsume.Store(true)
		durableCommit.BindFactCommitter(func(ctx context.Context, rec durable.FactRecord) (durable.CommittedFact, error) {
			if failConsume.Load() {
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = mailbox.Unconsumed()
				}()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Errorf("mailbox lock held while recording consumption")
				}
				return durable.CommittedFact{}, errors.New("injected consume failure")
			}
			out, err := ledger.AppendCommitted(ctx, store, rec)
			if err != nil {
				return durable.CommittedFact{}, err
			}
			return out[0], nil
		})

		addr := event.Address{AgentID: "agent-mb", SessionID: "session-mb"}
		inst := event.InstanceID("inst-mb")
		if _, err := mailbox.Establish(ctx, addr, inst); err != nil {
			t.Fatalf("Establish: %v", err)
		}
		notice := task.Notice{TaskID: "task-mb", Round: 1, Kind: task.NoticeSettled, Seq: 0}
		if err := mailbox.TrackDelivery(ctx, "task-mb", task.HandoffTarget{Target: addr, TargetInstance: inst}); err != nil {
			t.Fatalf("TrackDelivery: %v", err)
		}
		seat, err := mailbox.AcceptNoticeClaimed(ctx, notice)
		if err != nil {
			t.Fatalf("AcceptNoticeClaimed: %v", err)
		}
		if err := mailbox.Consume(ctx, seat.Address, seat.Instance, seat.AcceptSeq); err == nil {
			t.Fatalf("expected Consume to fail on injected commit error")
		}
		seats := mailbox.Unconsumed()
		if len(seats) != 1 || seats[0].Claim != state.ClaimClaimed {
			t.Fatalf("seats after failed Consume = %+v, want 1 ClaimClaimed seat", seats)
		}

		failConsume.Store(false)
		if err := mailbox.Consume(ctx, seat.Address, seat.Instance, seat.AcceptSeq); err != nil {
			t.Fatalf("retry Consume after rollback failed: %v", err)
		}
		if got := mailbox.Unconsumed(); len(got) != 0 {
			t.Fatalf("expected zero unconsumed seats after successful Consume, got %+v", got)
		}
	}()

	func() {
		store := ledger.NewMemoryFactStore()
		spy := &closureSpySender{
			blockCh: make(chan struct{}),
			entered: make(chan struct{}, 4),
		}
		flow := &plugin.Flow{
			Delivery: func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
				return in, plugin.Verdict{Kind: plugin.VerdictAllow}, nil
			},
		}
		c := delivery.NewConsumer(store, spy, delivery.WithFlow(flow))
		addr := event.Address{AgentID: "agent-del", SessionID: "session-del"}
		payload := plugin.DeliveryPayload{ObligationID: "obl-race", Target: addr, Content: "hello"}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.Deliver(ctx, "obl-race", payload)
		}()
		<-spy.entered
		secondDone := make(chan int, 1)
		go func() {
			o, _ := c.Deliver(ctx, "obl-race", payload)
			secondDone <- o
		}()
		var outcome int
		secondReturned := false
		select {
		case outcome = <-secondDone:
			secondReturned = true
		case <-time.After(500 * time.Millisecond):
			t.Errorf("concurrent Deliver entered sender.Send concurrently without exclusion")
		}
		close(spy.blockCh)
		if !secondReturned {
			outcome = <-secondDone
		}
		wg.Wait()
		if outcome == delivery.OutcomeSent && spy.maxIn.Load() > 1 {
			t.Errorf("concurrent Deliver overlapped sender.Send maxIn=%d", spy.maxIn.Load())
		}
		if spy.maxIn.Load() > 1 {
			t.Errorf("single obligation invoked sender.Send concurrently maxIn=%d, want 1", spy.maxIn.Load())
		}
		if spy.sentCnt.Load() != 1 {
			t.Errorf("single obligation sentCnt=%d, want 1", spy.sentCnt.Load())
		}
	}()
}
