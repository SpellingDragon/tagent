package meditation_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// TestMeditationModuleDrivesReplayableReflectionAndRLCapturesViaThreeHooks pins replayable reflection and three-hook RL capture.
func TestMeditationModuleDrivesReplayableReflectionAndRLCapturesViaThreeHooks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	verifyMeditationModuleReplayableReflection(t, ctx)
	verifyRLModulePureThreeHooksCapture(t, ctx)
	verifyEndpointClosureImportBoundaries(t)
}

// TestMeditationAndRLModulesRefuseInvalidParamsAndCorruptWatermark pins invalid params, corrupt watermark and RL write losses.
func TestMeditationAndRLModulesRefuseInvalidParamsAndCorruptWatermark(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	verifyMeditationInvalidParamsRefused(t, ctx)
	verifyMeditationCorruptStatePoisoned(t, ctx)
	verifyRLInvalidParamsAndWriteFailureRefused(t, ctx)
}

type diskMeditationHarness struct {
	store           durable.FactStore
	agent           event.AgentID
	userScope       durable.Scope
	reflectionScope durable.Scope

	mu       sync.Mutex
	seq      int64
	injected []event.Event
	onCommit func(ctx context.Context, addr event.Address, rec durable.FactRecord) error
}

func newDiskMeditationHarness(t *testing.T, store durable.FactStore, agentID event.AgentID, userAddr, reflectionAddr event.Address) *diskMeditationHarness {
	t.Helper()
	userScope, err := checkpoint.ScopeOfAddress(userAddr)
	if err != nil {
		t.Fatalf("ScopeOfAddress(user): %v", err)
	}
	reflScope, err := checkpoint.ScopeOfAddress(reflectionAddr)
	if err != nil {
		t.Fatalf("ScopeOfAddress(reflection): %v", err)
	}
	return &diskMeditationHarness{
		store:           store,
		agent:           agentID,
		userScope:       userScope,
		reflectionScope: reflScope,
	}
}

func (h *diskMeditationHarness) nextID(prefix string) event.EventID {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	return event.EventID(fmt.Sprintf("%s-%d", prefix, h.seq))
}

func (h *diskMeditationHarness) commitEvent(ctx context.Context, addr event.Address, evt event.Event) (event.EventID, error) {
	scope, err := checkpoint.ScopeOfAddress(addr)
	if err != nil {
		return "", err
	}
	if err := scope.Matches(evt.Owner); err != nil {
		return "", err
	}
	if evt.Key == "" {
		evt.Key = h.nextID("fact")
	}
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now().UTC()
	}
	meta := make(map[string]string, len(evt.Meta)+1)
	for k, v := range evt.Meta {
		meta[k] = v
	}
	if _, ok := meta[event.MetaKeyPartitionID]; !ok {
		meta[event.MetaKeyPartitionID] = strconv.Itoa(memory.PartitionIDFromName(string(addr.AgentID)))
	}
	evt.Meta = meta
	body, err := json.Marshal(evt)
	if err != nil {
		return "", err
	}
	rec := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        evt.Key,
			Scope:     scope,
			Timestamp: evt.Timestamp,
			Type:      evt.Type,
			BodyLen:   int64(len(body)),
			Summary:   evt.Meta[event.MetaKeyEventSummary],
			Meta:      meta,
		},
		Body: body,
	}
	if err := h.store.Append(ctx, rec); err != nil {
		return "", err
	}
	stored, found, err := h.store.Get(ctx, scope, evt.Key)
	if err != nil || !found {
		return "", fmt.Errorf("reload committed fact %q: found=%v err=%v", evt.Key, found, err)
	}
	h.mu.Lock()
	cb := h.onCommit
	h.mu.Unlock()
	if cb != nil {
		if err := cb(ctx, addr, stored); err != nil {
			return "", err
		}
	}
	return evt.Key, nil
}

func (h *diskMeditationHarness) QueryEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error) {
	allowed := map[int]bool{}
	for _, pid := range opts.PartitionIDs {
		allowed[pid] = true
	}
	var refs []memory.EventReference
	for _, scope := range []durable.Scope{h.userScope, h.reflectionScope} {
		records, err := h.store.Scan(ctx, durable.ScanQuery{Scope: scope})
		if err != nil {
			return nil, err
		}
		for _, rec := range records {
			pid := memory.PartitionIDFromName(string(h.agent))
			if raw, ok := rec.Header.Meta[event.MetaKeyPartitionID]; ok {
				if parsed, convErr := strconv.Atoi(raw); convErr == nil {
					pid = parsed
				}
			}
			if len(allowed) > 0 && !allowed[pid] {
				continue
			}
			if opts.StartTime > 0 && rec.Header.Timestamp.UnixMilli() < opts.StartTime {
				continue
			}
			refs = append(refs, memory.EventReference{
				Key:         rec.Header.ID,
				PartitionID: pid,
				Type:        rec.Header.Type,
				Timestamp:   rec.Header.Timestamp.UnixMilli(),
			})
		}
	}
	sort.SliceStable(refs, func(i, j int) bool {
		if opts.OrderBy == memory.QueryOrderByDesc {
			return refs[i].Timestamp > refs[j].Timestamp
		}
		return refs[i].Timestamp < refs[j].Timestamp
	})
	if opts.Limit > 0 && len(refs) > opts.Limit {
		refs = refs[:opts.Limit]
	}
	return refs, nil
}

func (h *diskMeditationHarness) CommittedFact(ctx context.Context, id event.EventID) (event.Event, error) {
	for _, scope := range []durable.Scope{h.userScope, h.reflectionScope} {
		rec, found, err := h.store.Get(ctx, scope, id)
		if err != nil {
			return event.Event{}, err
		}
		if !found {
			continue
		}
		var evt event.Event
		if err := json.Unmarshal(rec.Body, &evt); err != nil {
			return event.Event{}, err
		}
		return evt, nil
	}
	return event.Event{}, fmt.Errorf("fact %q not found", id)
}

func (h *diskMeditationHarness) injectInput(ctx context.Context, target event.Address, evt event.Event) (meditation.ReflectionReceipt, error) {
	id, err := h.commitEvent(ctx, target, evt)
	if err != nil {
		return meditation.ReflectionReceipt{}, err
	}
	evt.Key = id
	h.mu.Lock()
	h.injected = append(h.injected, evt)
	h.mu.Unlock()
	return meditation.ReflectionReceipt{
		Key:     id,
		Outcome: meditation.ReflectionConsumed,
		At:      evt.Timestamp,
	}, nil
}

func (h *diskMeditationHarness) injectedCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.injected)
}

func (h *diskMeditationHarness) allStoredRecords(ctx context.Context) ([]durable.FactRecord, error) {
	var all []durable.FactRecord
	for _, scope := range []durable.Scope{h.userScope, h.reflectionScope} {
		records, err := h.store.Scan(ctx, durable.ScanQuery{Scope: scope})
		if err != nil {
			return nil, err
		}
		all = append(all, records...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].Header.Timestamp.Before(all[j].Header.Timestamp)
	})
	return all, nil
}

func readMeditationDiagnostics(t *testing.T, ctx context.Context, flow *plugin.Flow) meditation.DiagnosticsSnapshot {
	t.Helper()
	diag, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("flow.Diagnostics(meditation): %v", err)
	}
	raw, ok := diag[meditation.ModuleName]
	if !ok {
		t.Fatalf("flow.Diagnostics missing %q entry: %+v", meditation.ModuleName, diag)
	}
	snap, ok := raw.(meditation.DiagnosticsSnapshot)
	if !ok {
		t.Fatalf("flow.Diagnostics[%q] type = %T, want meditation.DiagnosticsSnapshot", meditation.ModuleName, raw)
	}
	return snap
}

func readRLDiagnostics(t *testing.T, ctx context.Context, flow *plugin.Flow) rl.DiagnosticsSnapshot {
	t.Helper()
	diag, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("flow.Diagnostics(rl): %v", err)
	}
	raw, ok := diag[rl.ModuleName]
	if !ok {
		t.Fatalf("flow.Diagnostics missing %q entry: %+v", rl.ModuleName, diag)
	}
	snap, ok := raw.(rl.DiagnosticsSnapshot)
	if !ok {
		t.Fatalf("flow.Diagnostics[%q] type = %T, want rl.DiagnosticsSnapshot", rl.ModuleName, raw)
	}
	return snap
}

func verifyMeditationModuleReplayableReflection(t *testing.T, ctx context.Context) {
	t.Helper()
	root := t.TempDir()
	promptDir := filepath.Join(root, "prompts")
	if err := os.MkdirAll(promptDir, 0o755); err != nil {
		t.Fatalf("create prompt dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(promptDir, "reflect.md"), []byte("reflect on observed history\n"), 0o644); err != nil {
		t.Fatalf("write prompt file: %v", err)
	}
	storeRoot := filepath.Join(root, "store")
	storeCfg := ledger.StorageConfig{Type: ledger.StorageJournal, Root: storeRoot, WriteRights: true}
	store, err := ledger.OpenFactStore(ctx, storeCfg)
	if err != nil {
		t.Fatalf("OpenFactStore: %v", err)
	}

	userAddr := event.Address{AgentID: "worker", SessionID: "session-user"}
	reflectionAddr := event.Address{AgentID: "worker", SessionID: "reflection"}
	harness := newDiskMeditationHarness(t, store, "worker", userAddr, reflectionAddr)

	ready := make(chan struct{})
	reg := plugin.NewRegistry()
	if err := reg.Register(meditation.NewModule(meditation.WithAgentPorts("worker", meditation.AgentPorts{
		ReadNamespaces: []string{"worker"},
		Facts:          harness,
		CommitFact:     harness.commitEvent,
		InjectInput:    harness.injectInput,
		Lifecycle:      ctx,
		Ready:          ready,
	}))); err != nil {
		t.Fatalf("Register(meditation): %v", err)
	}
	mount := []plugin.MountSpec{{
		Name: meditation.ModuleName,
		With: map[string]any{
			"interval":    "5ms",
			"min_gap":     "1ms",
			"prompt_file": "reflect.md",
			"session":     "reflection",
		},
	}}
	env := plugin.ModuleEnv{
		AgentID:   "worker",
		WorkDir:   root,
		PromptDir: promptDir,
	}
	flow, err := reg.BuildAll(ctx, env, mount)
	if err != nil {
		t.Fatalf("BuildAll(meditation): %v", err)
	}
	defer func() { _ = flow.Close(ctx) }()

	medConsumer := findMeditationConsumer(flow.Consumers)
	if medConsumer == nil {
		t.Fatal("meditation bundle carries no *meditation.Consumer")
	}
	harness.onCommit = func(cbCtx context.Context, addr event.Address, rec durable.FactRecord) error {
		return medConsumer.Apply(cbCtx, addr, checkpoint.CommittedFactOf(rec))
	}

	firstAt := time.Now().UTC().Add(-10 * time.Millisecond)
	if _, err := harness.commitEvent(ctx, userAddr, event.Event{
		Key:       "ext-fact-1",
		Type:      event.TypeExternalInput,
		Timestamp: firstAt,
		Owner:     userAddr,
		Source:    userAddr,
		Target:    userAddr,
		Message:   model.Message{Role: model.RoleUser, Content: "fresh external event one"},
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user", event.MetaKeyEventSummary: "fresh external event one"},
	}); err != nil {
		t.Fatalf("commit first external fact: %v", err)
	}

	time.Sleep(35 * time.Millisecond)
	if got := harness.injectedCount(); got != 0 {
		t.Fatalf("meditation fired %d times before Ready closed, want 0", got)
	}
	preReadyDiag := readMeditationDiagnostics(t, ctx, flow)
	if !preReadyDiag.Wired || preReadyDiag.Running || preReadyDiag.Ticks != 0 {
		t.Fatalf("pre-Ready diagnostics = %+v, want Wired=true Running=false Ticks=0", preReadyDiag)
	}

	close(ready)
	deadline := time.Now().Add(500 * time.Millisecond)
	for harness.injectedCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := harness.injectedCount(); got != 1 {
		t.Fatalf("meditation injected %d reflections after Ready closed, want 1", got)
	}

	reflRecords, err := store.Scan(ctx, durable.ScanQuery{Scope: harness.reflectionScope})
	if err != nil {
		t.Fatalf("scan reflection scope: %v", err)
	}
	var dischargeRec *durable.FactRecord
	for i := range reflRecords {
		if reflRecords[i].Header.Type == meditation.EventTypeDischarge {
			dischargeRec = &reflRecords[i]
		}
	}
	if dischargeRec == nil {
		t.Fatalf("reflection scope records = %+v, want persisted %s fact", reflRecords, meditation.EventTypeDischarge)
	}
	if dischargeRec.Header.Meta[meditation.MetaKeyWatermark] == "" || dischargeRec.Header.Meta[meditation.MetaKeyActivationRule] == "" {
		t.Fatalf("discharge meta = %+v, want watermark and activation.rule", dischargeRec.Header.Meta)
	}
	firedWM, err := time.Parse(time.RFC3339Nano, dischargeRec.Header.Meta[meditation.MetaKeyWatermark])
	if err != nil {
		t.Fatalf("parse persisted watermark %q: %v", dischargeRec.Header.Meta[meditation.MetaKeyWatermark], err)
	}

	firedDiag := readMeditationDiagnostics(t, ctx, flow)
	if !firedDiag.Wired || firedDiag.Watermark.IsZero() || firedDiag.Fired < 1 || firedDiag.Ticks < 1 || firedDiag.Poisoned {
		t.Fatalf("fired meditation diagnostics = %+v, want Wired=true Watermark!=0 Fired>=1 Ticks>=1 Poisoned=false", firedDiag)
	}
	if !firedDiag.Watermark.Equal(firedWM) {
		t.Fatalf("diagnostics watermark = %s, want persisted discharge watermark %s", firedDiag.Watermark, firedWM)
	}

	if err := flow.Close(ctx); err != nil {
		t.Fatalf("close first meditation flow: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close first fact store: %v", err)
	}

	reopened, err := ledger.OpenFactStore(ctx, storeCfg)
	if err != nil {
		t.Fatalf("reopen fact store: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	harness2 := newDiskMeditationHarness(t, reopened, "worker", userAddr, reflectionAddr)
	ready2 := make(chan struct{})
	reg2 := plugin.NewRegistry()
	if err := reg2.Register(meditation.NewModule(meditation.WithAgentPorts("worker", meditation.AgentPorts{
		ReadNamespaces: []string{"worker"},
		Facts:          harness2,
		CommitFact:     harness2.commitEvent,
		InjectInput:    harness2.injectInput,
		Lifecycle:      ctx,
		Ready:          ready2,
	}))); err != nil {
		t.Fatalf("second Register(meditation): %v", err)
	}
	env2 := plugin.ModuleEnv{
		AgentID:   "worker",
		WorkDir:   root,
		PromptDir: promptDir,
	}
	flow2, err := reg2.BuildAll(ctx, env2, mount)
	if err != nil {
		t.Fatalf("second BuildAll(meditation): %v", err)
	}
	defer func() { _ = flow2.Close(ctx) }()

	medConsumer2 := findMeditationConsumer(flow2.Consumers)
	if medConsumer2 == nil {
		t.Fatal("restarted meditation bundle carries no *meditation.Consumer")
	}
	replayed, err := harness2.allStoredRecords(ctx)
	if err != nil {
		t.Fatalf("scan stored records for replay: %v", err)
	}
	for _, rec := range replayed {
		if err := medConsumer2.Apply(ctx, reflectionAddr, checkpoint.CommittedFactOf(rec)); err != nil {
			t.Fatalf("replay Apply(%s): %v", rec.Header.ID, err)
		}
	}
	replayedState, err := medConsumer2.State(reflectionAddr)
	if err != nil {
		t.Fatalf("State after replay: %v", err)
	}
	if !replayedState.Watermark.Equal(firedWM) || replayedState.Energy.Charges != 0 {
		t.Fatalf("replayed reflection state = %+v, want watermark %s and 0 charges", replayedState, firedWM)
	}
	harness2.onCommit = func(cbCtx context.Context, addr event.Address, rec durable.FactRecord) error {
		return medConsumer2.Apply(cbCtx, addr, checkpoint.CommittedFactOf(rec))
	}

	close(ready2)
	time.Sleep(40 * time.Millisecond)
	if got := harness2.injectedCount(); got != 0 {
		t.Fatalf("restarted meditation re-reflected old history %d times, want 0", got)
	}

	nextAt := firedWM.Add(100 * time.Microsecond)
	if _, err := harness2.commitEvent(ctx, userAddr, event.Event{
		Key:       "ext-fact-2",
		Type:      event.TypeExternalInput,
		Timestamp: nextAt,
		Owner:     userAddr,
		Source:    userAddr,
		Target:    userAddr,
		Message:   model.Message{Role: model.RoleUser, Content: "new external event after restart"},
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user", event.MetaKeyEventSummary: "new external event after restart"},
	}); err != nil {
		t.Fatalf("commit second external fact: %v", err)
	}

	deadline2 := time.Now().Add(500 * time.Millisecond)
	for harness2.injectedCount() == 0 && time.Now().Before(deadline2) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := harness2.injectedCount(); got != 1 {
		t.Fatalf("restarted meditation injected %d reflections for new fact, want 1", got)
	}
	if err := flow2.Close(ctx); err != nil {
		t.Fatalf("close restarted meditation flow: %v", err)
	}
}

func verifyRLModulePureThreeHooksCapture(t *testing.T, ctx context.Context) {
	t.Helper()
	root := t.TempDir()
	captureDir := filepath.Join(root, "rl-out")
	swapDir := filepath.Join(root, "rl-swap")
	mainAddr := event.Address{AgentID: "main-agent", SessionID: "main-session"}
	workerAddr := event.Address{AgentID: "worker-agent", SessionID: "worker-session"}

	reg := plugin.NewRegistry()
	if err := reg.Register(rl.Module); err != nil {
		t.Fatalf("Register(rl): %v", err)
	}
	mount := plugin.MountSpec{
		Name: rl.ModuleName,
		With: map[string]any{
			"output_dir": captureDir,
			"swap_dir":   swapDir,
			"capture_id": "cap-three-hooks",
		},
	}
	bundle, err := reg.Build(ctx, plugin.ModuleEnv{AgentID: mainAddr.AgentID, WorkDir: root}, mount)
	if err != nil {
		t.Fatalf("Build(rl): %v", err)
	}
	if len(bundle.RequestHooks) != 1 || len(bundle.FactObservers) != 1 || bundle.Diagnostics == nil || bundle.Close == nil {
		_ = bundle.Close(ctx)
		t.Fatalf("rl bundle = (req=%d obs=%d diag=%v close=%v), want RequestHooks, FactObservers, Diagnostics and Close",
			len(bundle.RequestHooks), len(bundle.FactObservers), bundle.Diagnostics != nil, bundle.Close != nil)
	}
	flow, err := plugin.NewFlow(bundle)
	if err != nil {
		_ = bundle.Close(ctx)
		t.Fatalf("NewFlow(rl): %v", err)
	}

	mainModel := &threeHooksScriptedModel{
		name: "main-model",
		steps: []func(*model.Request) model.Message{
			func(*model.Request) model.Message {
				return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
					threeHooksToolCall("call-alpha", "tool_alpha", `{"step":1}`),
					threeHooksToolCall("call-beta", "tool_beta", `{"step":2}`),
				}}
			},
			func(*model.Request) model.Message {
				return model.Message{Role: model.RoleAssistant, Content: "main-done"}
			},
		},
	}
	workerModel := &threeHooksScriptedModel{
		name: "worker-model",
		steps: []func(*model.Request) model.Message{
			func(*model.Request) model.Message {
				return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
					threeHooksToolCall("call-gamma", "tool_gamma", `{"step":3}`),
				}}
			},
			func(*model.Request) model.Message {
				return model.Message{Role: model.RoleAssistant, Content: "worker-done"}
			},
		},
	}
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		mainAddr.AgentID: {
			Model: mainModel,
			Tools: []trpctool.Tool{
				&threeHooksRawTool{name: "tool_alpha", answer: "alpha-ok"},
				&threeHooksRawTool{name: "tool_beta", answer: "beta-ok"},
			},
			Flow:         flow,
			PromptSource: state.PromptSource{Version: "prompt-main-three-hooks"},
		},
		workerAddr.AgentID: {
			Model:        workerModel,
			Tools:        []trpctool.Tool{&threeHooksRawTool{name: "tool_gamma", answer: "gamma-ok"}},
			Flow:         flow,
			PromptSource: state.PromptSource{Version: "prompt-worker-three-hooks"},
		},
	})
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}
	chain := newThreeHooksChain()
	loop := agent.NewLoop(bindings, state.NewOccupancy(), "instance-three-hooks", nil)
	loop.SetHistory(chain)
	loop.SetFactCommit(chain.commit)
	consumers := agent.NewConsumers(loop, ctx, nil)
	loop.SetConsumers(consumers)
	defer func() {
		consumers.Stop()
		loop.StopResidents()
	}()

	mainInput := event.Event{
		Key:          "input-three-hooks-main",
		Type:         event.TypeExternalInput,
		Timestamp:    time.Now().UTC(),
		Owner:        mainAddr,
		Source:       mainAddr,
		Target:       mainAddr,
		InvocationID: "inv-three-hooks-main",
		EpisodeID:    "ep-three-hooks-main",
		Message:      model.Message{Role: model.RoleUser, Content: "run main"},
		Meta:         map[string]string{event.MetaKeyTriggerSource: "user"},
	}
	chain.land(mainInput)
	resident := consumers.Ensure(mainAddr)
	if resident == nil {
		t.Fatal("resident consumer unavailable")
	}
	resident.Drive(mainInput.Key)
	resident.Wake()
	mainAnswer, err := resident.WaitAnswer(ctx, []event.EventID{mainInput.Key})
	if err != nil || mainAnswer.Turn.Terminal != model.KindCompleted || mainAnswer.Turn.DecisionCount != 2 {
		t.Fatalf("main turn = (%+v, %v), want completed with 2 decisions", mainAnswer.Turn, err)
	}

	workerBinding, err := bindings.Get(workerAddr.AgentID)
	if err != nil {
		t.Fatalf("bindings.Get(worker): %v", err)
	}
	delegated, err := loop.SubmitDelegated(ctx, agent.DelegatedInput{
		Site:        workerAddr,
		Binding:     workerBinding,
		Request:     "run worker",
		Instruction: "worker instruction",
	})
	if err != nil || delegated.Status != task.StatusSettled || delegated.Body != "worker-done" {
		t.Fatalf("delegated turn = (%+v, %v), want settled worker-done", delegated, err)
	}

	explicitAddr := event.Address{AgentID: "explicit-agent", SessionID: "explicit-session"}
	_, explicitVerdict, err := flow.Request(ctx, plugin.RequestPayload{
		Address:       explicitAddr,
		AgentID:       explicitAddr.AgentID,
		Messages:      []model.Message{{Role: model.RoleUser, Content: "explicit decision request"}},
		DynamicSystem: []string{"system addendum"},
		Tools:         []string{"tool_delta"},
		Meta: map[string]string{
			"decision_id":    "dec-explicit-1",
			"model":          "explicit-model",
			"prompt_version": "pv-explicit",
			"visible_skills": "skill-a, skill-b",
		},
	})
	if err != nil || !explicitVerdict.IsAllow() {
		t.Fatalf("explicit decision RequestHook = (%+v, %v), want Allow", explicitVerdict, err)
	}
	if err := flow.Observe(ctx, plugin.FactObservation{
		Scope:         explicitAddr,
		AgentID:       explicitAddr.AgentID,
		SessionID:     explicitAddr.SessionID,
		DecisionID:    "dec-explicit-1",
		PromptVersion: "pv-explicit",
		Record: plugin.CommittedFact{
			ID:        "fact-explicit-1",
			Type:      event.TypeAgentOutput,
			Timestamp: time.Now().UTC(),
		},
	}); err != nil {
		t.Fatalf("explicit decision Observe: %v", err)
	}

	rlDiag := readRLDiagnostics(t, ctx, flow)
	if rlDiag.CaptureID != "cap-three-hooks" || filepath.Dir(rlDiag.OutputDir) != captureDir || filepath.Base(rlDiag.OutputDir) != "gen-000001" || rlDiag.Snapshots < 5 || rlDiag.Decisions < 5 || rlDiag.Observations == 0 || rlDiag.Losses != 0 {
		t.Fatalf("rl diagnostics before close = %+v, want generation dir under %s with >=5 snapshots, >=5 decisions, observations>0 and 0 losses", rlDiag, captureDir)
	}

	if err := flow.Close(ctx); err != nil {
		t.Fatalf("flow.Close(rl): %v", err)
	}
	rlClosedDiag := readRLDiagnostics(t, ctx, flow)
	if !rlClosedDiag.Sealed || rlClosedDiag.Partial {
		t.Fatalf("rl diagnostics after close = %+v, want Sealed=true Partial=false", rlClosedDiag)
	}

	manifest, err := rl.ReadCaptureSeal(rlDiag.OutputDir)
	if err != nil {
		t.Fatalf("ReadCaptureSeal: %v", err)
	}
	if !manifest.Sealed || manifest.Partial || manifest.Dropped != 0 {
		t.Fatalf("manifest = %+v, want sealed non-partial with 0 dropped", manifest)
	}
	lines := readThreeHooksRLLines(t, filepath.Join(rlDiag.OutputDir, rl.SinkRecordsFile))
	decisions := map[event.DecisionID]rl.DecisionRecord{}
	var (
		mainObs   int
		workerObs int
		toolOrder []string
	)
	for _, line := range lines {
		if line.Kind == rl.RecordKindDecision && line.Decision != nil {
			decisions[line.Decision.ID] = *line.Decision
		}
		if line.Kind == rl.RecordKindObservation && line.Observation() != nil {
			obs := line.Observation()
			if obs.AgentID == mainAddr.AgentID {
				mainObs++
			}
			if obs.AgentID == workerAddr.AgentID {
				workerObs++
			}
			if obs.ToolName != "" {
				toolOrder = append(toolOrder, obs.ToolName)
			}
		}
	}
	if len(decisions) < 5 || mainObs == 0 || workerObs == 0 {
		t.Fatalf("recorded decisions=%d mainObs=%d workerObs=%d, want >=5 decisions and main+worker observations", len(decisions), mainObs, workerObs)
	}
	if strings.Join(toolOrder, ",") != "tool_alpha,tool_beta,tool_gamma" {
		t.Fatalf("observed tools = %v, want [tool_alpha tool_beta tool_gamma]", toolOrder)
	}
	explicitDec, ok := decisions["dec-explicit-1"]
	if !ok || explicitDec.ModelView.Model != "explicit-model" || len(explicitDec.ModelView.VisibleSkills) != 2 {
		t.Fatalf("explicit decision record = %+v, want model=explicit-model and 2 visible skills", explicitDec)
	}
	for id, rec := range decisions {
		if rec.ModelView.Snapshot.SnapshotID == "" || rec.ModelView.Snapshot.Digest == "" {
			t.Fatalf("decision %q missing SnapshotRef in ModelView: %+v", id, rec.ModelView)
		}
		sum := sha256.Sum256([]byte(rec.ModelView.Snapshot.SnapshotID))
		swapPath := filepath.Join(swapDir, filepath.Base(rlDiag.OutputDir), "snapshot-"+hex.EncodeToString(sum[:])+".json")
		raw, readErr := os.ReadFile(swapPath)
		if readErr != nil {
			t.Fatalf("read swapped snapshot for %q (%s): %v", id, swapPath, readErr)
		}
		if verifyErr := rl.VerifySnapshot(rec.ModelView.Snapshot, raw); verifyErr != nil {
			t.Fatalf("VerifySnapshot(%q): %v", id, verifyErr)
		}
		snap, parseErr := rl.ParseSnapshot(raw)
		if parseErr != nil || len(snap.Messages) == 0 {
			t.Fatalf("ParseSnapshot(%q) = (%+v, %v), want non-empty messages", id, snap, parseErr)
		}
	}
}

func verifyEndpointClosureImportBoundaries(t *testing.T) {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve current file path")
	}
	medDir := filepath.Dir(thisFile)
	repoRoot := filepath.Clean(filepath.Join(medDir, "..", "..", ".."))
	rlDir := filepath.Join(repoRoot, "features", "rl")

	checkForbiddenImports(t, medDir, []string{
		"github.com/SpellingDragon/tagent/runtime/agent",
		"github.com/SpellingDragon/tagent/runtime/state",
		"github.com/SpellingDragon/tagent/features/rl",
		"github.com/SpellingDragon/tagent/assembly",
	})
	checkForbiddenImports(t, rlDir, []string{
		"github.com/SpellingDragon/tagent/runtime/agent",
		"github.com/SpellingDragon/tagent/runtime/state",
		"github.com/SpellingDragon/tagent/features/evolution/",
		"github.com/SpellingDragon/tagent/assembly",
	})
}

func checkForbiddenImports(t *testing.T, dir string, forbidden []string) {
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
		path := filepath.Join(dir, name)
		file, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Fatalf("ParseFile(%s): %v", path, parseErr)
		}
		for _, imp := range file.Imports {
			pkg := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if pkg == bad || (strings.HasSuffix(bad, "/") && strings.HasPrefix(pkg, bad)) {
					t.Fatalf("forbidden import %q in %s", pkg, path)
				}
			}
		}
	}
}

func verifyMeditationInvalidParamsRefused(t *testing.T, ctx context.Context) {
	t.Helper()
	root := t.TempDir()
	reg := plugin.NewRegistry()
	if err := reg.Register(meditation.NewModule()); err != nil {
		t.Fatalf("Register(meditation): %v", err)
	}
	env := plugin.ModuleEnv{AgentID: "worker", WorkDir: root, PromptDir: root}
	cases := []struct {
		env    plugin.ModuleEnv
		params map[string]any
	}{
		{env: env, params: map[string]any{"unknown_field": true}},
		{env: env, params: map[string]any{"interval": "-5ms"}},
		{env: env, params: map[string]any{"min_gap": "-1ms"}},
		{env: env, params: map[string]any{"prompt_file": "missing.md"}},
		{env: env, params: map[string]any{"observed_namespaces": []string{"other-agent"}}},
		{env: plugin.ModuleEnv{WorkDir: root}, params: map[string]any{"interval": "5ms"}},
	}
	for _, tc := range cases {
		if _, err := reg.Build(ctx, tc.env, plugin.MountSpec{Name: meditation.ModuleName, With: tc.params}); !errors.Is(err, meditation.ErrInvalidParams) {
			t.Fatalf("meditation Build(%+v) = %v, want ErrInvalidParams", tc.params, err)
		}
	}
}

func verifyMeditationCorruptStatePoisoned(t *testing.T, ctx context.Context) {
	t.Helper()
	root := t.TempDir()
	storeRoot := filepath.Join(root, "store")
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: storeRoot, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenFactStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	userAddr := event.Address{AgentID: "worker", SessionID: "session-user"}
	reflectionAddr := event.Address{AgentID: "worker", SessionID: "reflection"}
	harness := newDiskMeditationHarness(t, store, "worker", userAddr, reflectionAddr)

	ready := make(chan struct{})
	reg := plugin.NewRegistry()
	if err := reg.Register(meditation.NewModule(meditation.WithAgentPorts("worker", meditation.AgentPorts{
		ReadNamespaces: []string{"worker"},
		Facts:          harness,
		CommitFact:     harness.commitEvent,
		InjectInput:    harness.injectInput,
		Lifecycle:      ctx,
		Ready:          ready,
	}))); err != nil {
		t.Fatalf("Register(meditation): %v", err)
	}
	env := plugin.ModuleEnv{
		AgentID: "worker",
		WorkDir: root,
	}
	flow, err := reg.BuildAll(ctx, env, []plugin.MountSpec{{
		Name: meditation.ModuleName,
		With: map[string]any{"interval": "5ms", "min_gap": "1ms"},
	}})
	if err != nil {
		t.Fatalf("BuildAll(meditation): %v", err)
	}
	defer func() { _ = flow.Close(ctx) }()

	medConsumer := findMeditationConsumer(flow.Consumers)
	if medConsumer == nil {
		t.Fatal("meditation bundle carries no *meditation.Consumer")
	}

	cleanSnap, err := medConsumer.Snapshot(ctx, reflectionAddr)
	if err != nil {
		t.Fatalf("clean Snapshot: %v", err)
	}
	var rawFields map[string]any
	if err := json.Unmarshal(cleanSnap, &rawFields); err != nil {
		t.Fatalf("unmarshal clean snapshot: %v", err)
	}
	for _, deadField := range []string{"deferred", "last_deferred_at", "pending", "pending_at"} {
		if _, found := rawFields[deadField]; found {
			t.Fatalf("meditation State snapshot still carries dead field %q: %s", deadField, cleanSnap)
		}
	}

	corruptPayloads := [][]byte{
		[]byte("{not-json"),
		[]byte(`{"version":99,"watermark":"0001-01-01T00:00:00Z","energy":{"charges":0,"charged":[]}}`),
		[]byte(`{"version":1,"watermark":"0001-01-01T00:00:00Z","energy":{"charges":0,"charged":[]},"deferred":1}`),
		[]byte(`{"version":1,"watermark":"0001-01-01T00:00:00Z","energy":{"charges":-1,"charged":[]}}`),
	}
	for _, payload := range corruptPayloads {
		if err := medConsumer.Restore(ctx, reflectionAddr, payload); !errors.Is(err, meditation.ErrCorruptState) {
			t.Fatalf("Restore(%s) = %v, want ErrCorruptState", payload, err)
		}
	}

	if _, err := harness.commitEvent(ctx, userAddr, event.Event{
		Key:       "ext-poison-1",
		Type:      event.TypeExternalInput,
		Timestamp: time.Now().UTC().Add(-10 * time.Millisecond),
		Owner:     userAddr,
		Source:    userAddr,
		Target:    userAddr,
		Message:   model.Message{Role: model.RoleUser, Content: "fact while poisoned"},
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	}); err != nil {
		t.Fatalf("commit fact while poisoned: %v", err)
	}

	close(ready)
	time.Sleep(35 * time.Millisecond)
	if got := harness.injectedCount(); got != 0 {
		t.Fatalf("poisoned meditation fired %d times, want 0", got)
	}
	poisonDiag := readMeditationDiagnostics(t, ctx, flow)
	if !poisonDiag.Poisoned || poisonDiag.PoisonError == "" || poisonDiag.Fired != 0 {
		t.Fatalf("poisoned meditation diagnostics = %+v, want Poisoned=true PoisonError!=empty Fired=0", poisonDiag)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("close poisoned meditation flow: %v", err)
	}
	afterCloseDiag := readMeditationDiagnostics(t, ctx, flow)
	if afterCloseDiag.Running {
		t.Fatalf("poisoned meditation still Running after Close: %+v", afterCloseDiag)
	}
}

func verifyRLInvalidParamsAndWriteFailureRefused(t *testing.T, ctx context.Context) {
	t.Helper()
	reg := plugin.NewRegistry()
	if err := reg.Register(rl.Module); err != nil {
		t.Fatalf("Register(rl): %v", err)
	}
	validEnv := plugin.ModuleEnv{AgentID: "worker", WorkDir: t.TempDir()}
	badCases := []struct {
		env    plugin.ModuleEnv
		params map[string]any
	}{
		{env: validEnv, params: map[string]any{"unknown_key": "v"}},
		{env: validEnv, params: map[string]any{"output_dir": 123}},
		{env: validEnv, params: map[string]any{"max_in_flight": -1}},
		{env: plugin.ModuleEnv{AgentID: "worker"}, params: map[string]any{}},
	}
	for _, tc := range badCases {
		if _, err := reg.Build(ctx, tc.env, plugin.MountSpec{Name: rl.ModuleName, With: tc.params}); !errors.Is(err, rl.ErrModuleParams) {
			t.Fatalf("rl Build(%+v) = %v, want ErrModuleParams", tc.params, err)
		}
	}

	roDir := filepath.Join(t.TempDir(), "readonly-rl")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatalf("create readonly-rl dir: %v", err)
	}
	flow, err := reg.BuildAll(ctx, validEnv, []plugin.MountSpec{{
		Name: rl.ModuleName,
		With: map[string]any{"output_dir": roDir, "capture_id": "cap-readonly"},
	}})
	if err != nil {
		t.Fatalf("BuildAll(rl readonly): %v", err)
	}
	roGenDir := readRLDiagnostics(t, ctx, flow).OutputDir
	if err := os.Chmod(roGenDir, 0o555); err != nil {
		t.Fatalf("chmod readonly: %v", err)
	}
	defer func() { _ = os.Chmod(roGenDir, 0o755) }()

	addr := event.Address{AgentID: "worker", SessionID: "sess-ro"}
	_, verdict, err := flow.Request(ctx, plugin.RequestPayload{
		Address:  addr,
		AgentID:  addr.AgentID,
		Messages: []model.Message{{Role: model.RoleUser, Content: "hello"}},
		Tools:    []string{"tool_alpha"},
		Meta:     map[string]string{"prompt_version": "pv-ro"},
	})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("rl RequestHook under read-only dir = (%+v, %v), want Allow without blocking inference", verdict, err)
	}
	obsErr := flow.Observe(ctx, plugin.FactObservation{
		Scope:         addr,
		AgentID:       addr.AgentID,
		SessionID:     addr.SessionID,
		DecisionID:    "dec-ro-1",
		PromptVersion: "pv-ro",
		Record: plugin.CommittedFact{
			ID:        "fact-ro-1",
			Type:      event.TypeAgentOutput,
			Timestamp: time.Now().UTC(),
		},
	})
	if obsErr == nil {
		t.Fatal("rl Observe under read-only output_dir = nil, want write error surfaced")
	}
	lossDiag := readRLDiagnostics(t, ctx, flow)
	if lossDiag.Losses == 0 || lossDiag.LastLoss == "" {
		t.Fatalf("rl diagnostics on write failure = %+v, want Losses>0 and LastLoss!=empty", lossDiag)
	}
	if closeErr := flow.Close(ctx); !errors.Is(closeErr, rl.ErrCaptureSeal) {
		t.Fatalf("flow.Close(rl readonly) = %v, want ErrCaptureSeal", closeErr)
	}
	if _, statErr := os.Stat(filepath.Join(roDir, rl.SealFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("seal file state after write failure = %v, want no seal persisted", statErr)
	}
	closedDiag := readRLDiagnostics(t, ctx, flow)
	if closedDiag.Sealed || !closedDiag.Partial || closedDiag.Losses == 0 {
		t.Fatalf("rl diagnostics after failed close = %+v, want Sealed=false Partial=true Losses>0", closedDiag)
	}
}

type threeHooksScriptedModel struct {
	name  string
	mu    sync.Mutex
	steps []func(*model.Request) model.Message
}

func (m *threeHooksScriptedModel) GenerateContent(_ context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	step := m.steps[0]
	if len(m.steps) > 1 {
		m.steps = m.steps[1:]
	}
	m.mu.Unlock()
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Choices: []model.Choice{{Message: step(req)}}, Done: true}
	close(ch)
	return ch, nil
}

func (m *threeHooksScriptedModel) Info() model.Info { return model.Info{Name: m.name} }

func threeHooksToolCall(id, name, args string) model.ToolCall {
	return model.ToolCall{
		ID:       id,
		Type:     "function",
		Function: model.FunctionDefinitionParam{Name: name, Arguments: []byte(args)},
	}
}

type threeHooksRawTool struct {
	name   string
	answer string
	calls  atomic.Int64
}

func (t *threeHooksRawTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name}
}
func (t *threeHooksRawTool) Call(context.Context, []byte) (any, error) {
	t.calls.Add(1)
	return t.answer, nil
}

type threeHooksChain struct {
	mu        sync.Mutex
	facts     []event.Event
	histories map[event.Address][]model.Message
	seq       uint64
}

func newThreeHooksChain() *threeHooksChain {
	return &threeHooksChain{histories: map[event.Address][]model.Message{}}
}

func (c *threeHooksChain) SessionHistory(addr event.Address) []model.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]model.Message(nil), c.histories[addr]...)
}

func (c *threeHooksChain) CommitHistory(addr event.Address, msgs []model.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.histories[addr] = append(c.histories[addr], msgs...)
}

func (c *threeHooksChain) SessionFacts(addr event.Address) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []event.Event
	for _, fact := range c.facts {
		if fact.Owner == addr {
			out = append(out, fact)
		}
	}
	return out
}

func (c *threeHooksChain) commit(evt event.Event) (event.EventID, error) { return c.land(evt), nil }

func (c *threeHooksChain) land(evt event.Event) event.EventID {
	c.mu.Lock()
	defer c.mu.Unlock()
	if evt.Key == "" {
		c.seq++
		evt.Key = event.EventID(fmt.Sprintf("three-hooks-fact-%d", c.seq))
	}
	c.facts = append(c.facts, evt)
	return evt.Key
}

func readThreeHooksRLLines(t *testing.T, path string) []rl.Line {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out []rl.Line
	for _, text := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(text) == "" {
			continue
		}
		line, err := rl.ParseLine([]byte(text))
		if err != nil {
			t.Fatalf("ParseLine(%q): %v", text, err)
		}
		out = append(out, line)
	}
	return out
}
