package meditation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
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
	"github.com/SpellingDragon/tagent/runtime/agent"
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

type meditationEnvHarness struct {
	mu             sync.Mutex
	authorizedRead map[event.AgentID]bool
	authorizedWake map[event.AgentID]bool
	sessions       map[event.AgentID][]event.Address
	factsByScope   map[event.Address][]plugin.CommittedFact
	nextSeq        map[event.Address]int64
	idSeq          int64
	ready          chan struct{}
	readyErr       error
	wakes          []plugin.WakeInput
	onCommit       func(ctx context.Context, addr event.Address, rec plugin.CommittedFact) error
	wakeFn         func(ctx context.Context, req plugin.WakeInput) error
}

func newMeditationEnvHarness(agentID event.AgentID, sessions ...event.Address) *meditationEnvHarness {
	h := &meditationEnvHarness{
		authorizedRead: map[event.AgentID]bool{agentID: true},
		authorizedWake: map[event.AgentID]bool{agentID: true},
		sessions:       map[event.AgentID][]event.Address{},
		factsByScope:   map[event.Address][]plugin.CommittedFact{},
		nextSeq:        map[event.Address]int64{},
		ready:          make(chan struct{}),
	}
	for _, addr := range sessions {
		h.registerSession(addr)
	}
	return h
}

func (h *meditationEnvHarness) registerSession(addr event.Address) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, existing := range h.sessions[addr.AgentID] {
		if existing == addr {
			return
		}
	}
	h.sessions[addr.AgentID] = append(h.sessions[addr.AgentID], addr)
}

func (h *meditationEnvHarness) commitEvent(ctx context.Context, addr event.Address, evt event.Event) (plugin.CommittedFact, error) {
	h.mu.Lock()
	if evt.Key == "" {
		h.idSeq++
		evt.Key = event.EventID(fmt.Sprintf("fact-%d", h.idSeq))
	}
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now().UTC()
	}
	if evt.Owner.IsZero() {
		evt.Owner = addr
	}
	body, err := json.Marshal(evt)
	if err != nil {
		h.mu.Unlock()
		return plugin.CommittedFact{}, err
	}
	h.nextSeq[addr]++
	meta := make(map[string]string, len(evt.Meta))
	for k, v := range evt.Meta {
		meta[k] = v
	}
	rec := plugin.CommittedFact{
		ID:        evt.Key,
		Seq:       h.nextSeq[addr],
		Timestamp: evt.Timestamp,
		Type:      evt.Type,
		BodyLen:   int64(len(body)),
		Summary:   meta[event.MetaKeyEventSummary],
		Meta:      meta,
		Body:      body,
	}
	h.factsByScope[addr] = append(h.factsByScope[addr], rec)
	exists := false
	for _, s := range h.sessions[addr.AgentID] {
		if s == addr {
			exists = true
			break
		}
	}
	if !exists {
		h.sessions[addr.AgentID] = append(h.sessions[addr.AgentID], addr)
	}
	cb := h.onCommit
	h.mu.Unlock()
	if cb != nil {
		if err := cb(ctx, addr, rec); err != nil {
			return plugin.CommittedFact{}, err
		}
	}
	return rec, nil
}

func (h *meditationEnvHarness) ListSessions(_ context.Context, agentID event.AgentID) ([]event.Address, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.authorizedRead[agentID] {
		return nil, plugin.ErrScopeUnauthorized
	}
	out := append([]event.Address(nil), h.sessions[agentID]...)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].SessionID < out[j].SessionID
	})
	return out, nil
}

func (h *meditationEnvHarness) Get(_ context.Context, session event.Address, id event.EventID) (plugin.CommittedFact, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.authorizedRead[session.AgentID] {
		return plugin.CommittedFact{}, false, plugin.ErrScopeUnauthorized
	}
	for _, rec := range h.factsByScope[session] {
		if rec.ID == id {
			return rec, true, nil
		}
	}
	return plugin.CommittedFact{}, false, nil
}

func (h *meditationEnvHarness) Scan(_ context.Context, session event.Address, filter plugin.FactFilter) ([]plugin.CommittedFact, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.authorizedRead[session.AgentID] {
		return nil, plugin.ErrScopeUnauthorized
	}
	typeSet := make(map[string]bool, len(filter.Types))
	for _, typ := range filter.Types {
		typeSet[typ] = true
	}
	var out []plugin.CommittedFact
	for _, rec := range h.factsByScope[session] {
		if len(typeSet) > 0 && !typeSet[rec.Type] {
			continue
		}
		if !filter.Since.IsZero() && rec.Timestamp.Before(filter.Since) {
			continue
		}
		if !filter.Until.IsZero() && rec.Timestamp.After(filter.Until) {
			continue
		}
		out = append(out, rec)
	}
	if filter.Offset > 0 {
		if filter.Offset >= len(out) {
			return nil, nil
		}
		out = out[filter.Offset:]
	}
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func (h *meditationEnvHarness) WaitReady(ctx context.Context) error {
	h.mu.Lock()
	ready := h.ready
	readyErr := h.readyErr
	h.mu.Unlock()
	if readyErr != nil {
		return readyErr
	}
	if ready == nil {
		return ctx.Err()
	}
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *meditationEnvHarness) Wake(ctx context.Context, req plugin.WakeInput) error {
	h.mu.Lock()
	if !h.authorizedWake[req.Target.AgentID] {
		h.mu.Unlock()
		return plugin.ErrScopeUnauthorized
	}
	h.wakes = append(h.wakes, req)
	fn := h.wakeFn
	h.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return nil
}

func (h *meditationEnvHarness) wakeSnapshot() []plugin.WakeInput {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]plugin.WakeInput(nil), h.wakes...)
}

func (h *meditationEnvHarness) recordsOf(addr event.Address) []plugin.CommittedFact {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := append([]plugin.CommittedFact(nil), h.factsByScope[addr]...)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Seq < out[j].Seq
	})
	return out
}

func (h *meditationEnvHarness) replayAll(ctx context.Context, consumer plugin.StatefulConsumer) error {
	h.mu.Lock()
	scopes := make([]event.Address, 0, len(h.factsByScope))
	for scope := range h.factsByScope {
		scopes = append(scopes, scope)
	}
	sort.SliceStable(scopes, func(i, j int) bool {
		if scopes[i].AgentID != scopes[j].AgentID {
			return scopes[i].AgentID < scopes[j].AgentID
		}
		return scopes[i].SessionID < scopes[j].SessionID
	})
	copied := make(map[event.Address][]plugin.CommittedFact, len(scopes))
	for _, scope := range scopes {
		recs := append([]plugin.CommittedFact(nil), h.factsByScope[scope]...)
		sort.SliceStable(recs, func(i, j int) bool {
			return recs[i].Seq < recs[j].Seq
		})
		copied[scope] = recs
	}
	h.mu.Unlock()
	for _, scope := range scopes {
		for _, rec := range copied[scope] {
			if err := consumer.Apply(ctx, scope, rec); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h *meditationEnvHarness) emitReflectionTurn(ctx context.Context, req plugin.WakeInput, outputText string) error {
	inputAt := time.Now().UTC()
	inputMeta := map[string]string{
		event.MetaKeyTriggerSource: meditation.LineageReflection,
	}
	for k, v := range req.Meta {
		inputMeta[k] = v
	}
	if _, err := h.commitEvent(ctx, req.Target, event.Event{
		Type:      event.TypeExternalInput,
		Timestamp: inputAt,
		Owner:     req.Target,
		Source:    req.Target,
		Target:    req.Target,
		Message:   model.Message{Role: model.RoleUser, Content: req.Prompt},
		Meta:      inputMeta,
	}); err != nil {
		return err
	}
	outMeta := map[string]string{
		event.MetaKeyTriggerSource: meditation.LineageReflection,
	}
	if wm := req.Meta[meditation.MetaKeyWatermark]; wm != "" {
		outMeta[meditation.MetaKeyWatermark] = wm
	}
	_, err := h.commitEvent(ctx, req.Target, event.Event{
		Type:      event.TypeAgentOutput,
		Timestamp: inputAt.Add(time.Millisecond),
		Owner:     req.Target,
		Source:    req.Target,
		Target:    req.Target,
		Message:   model.Message{Role: model.RoleAssistant, Content: outputText},
		Meta:      outMeta,
	})
	return err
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

	userAddr := event.Address{AgentID: "worker", SessionID: "session-user"}
	reflectionAddr := event.Address{AgentID: "worker", SessionID: "reflection"}
	harness := newMeditationEnvHarness("worker", userAddr, reflectionAddr)

	reg := plugin.NewRegistry()
	if err := reg.Register(meditation.NewModule()); err != nil {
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
		Facts:     harness,
		Waker:     harness,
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
	harness.onCommit = func(cbCtx context.Context, addr event.Address, rec plugin.CommittedFact) error {
		return medConsumer.Apply(cbCtx, addr, rec)
	}
	harness.wakeFn = func(wakeCtx context.Context, req plugin.WakeInput) error {
		if req.Target != reflectionAddr {
			return plugin.ErrScopeUnauthorized
		}
		return harness.emitReflectionTurn(wakeCtx, req, "first-reflection-output")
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
	if got := len(harness.wakeSnapshot()); got != 0 {
		t.Fatalf("meditation fired %d times before Ready closed, want 0", got)
	}
	preReadyDiag := readMeditationDiagnostics(t, ctx, flow)
	if !preReadyDiag.Wired || preReadyDiag.Running || preReadyDiag.Ticks != 0 {
		t.Fatalf("pre-Ready diagnostics = %+v, want Wired=true Running=false Ticks=0", preReadyDiag)
	}

	close(harness.ready)
	deadline := time.Now().Add(500 * time.Millisecond)
	for len(harness.wakeSnapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	wakes := harness.wakeSnapshot()
	if len(wakes) != 1 {
		t.Fatalf("meditation issued %d wakes after Ready closed, want 1", len(wakes))
	}
	if wakes[0].Target != reflectionAddr || wakes[0].TriggerSource != meditation.LineageReflection {
		t.Fatalf("wake = %+v, want target=%v trigger=%q", wakes[0], reflectionAddr, meditation.LineageReflection)
	}
	rawWM := wakes[0].Meta[meditation.MetaKeyWatermark]
	if rawWM == "" {
		t.Fatalf("wake meta = %+v, want %s", wakes[0].Meta, meditation.MetaKeyWatermark)
	}
	firedWM, err := time.Parse(time.RFC3339Nano, rawWM)
	if err != nil {
		t.Fatalf("parse wake watermark %q: %v", rawWM, err)
	}

	var outputRec *plugin.CommittedFact
	reflRecords := harness.recordsOf(reflectionAddr)
	for i := range reflRecords {
		if reflRecords[i].Type == event.TypeAgentOutput {
			outputRec = &reflRecords[i]
		}
	}
	if outputRec == nil {
		t.Fatalf("reflection records = %+v, want committed %s fact", reflRecords, event.TypeAgentOutput)
	}

	firedDiag := readMeditationDiagnostics(t, ctx, flow)
	if !firedDiag.Wired || firedDiag.Watermark.IsZero() || firedDiag.Fired < 1 || firedDiag.Ticks < 1 || firedDiag.Poisoned {
		t.Fatalf("fired meditation diagnostics = %+v, want Wired=true Watermark!=0 Fired>=1 Ticks>=1 Poisoned=false", firedDiag)
	}
	if !firedDiag.Watermark.Equal(firedWM) {
		t.Fatalf("diagnostics watermark = %s, want committed reflection watermark %s", firedDiag.Watermark, firedWM)
	}
	if firedDiag.Charges != 0 {
		t.Fatalf("diagnostics charges = %d, want 0 after committed reflection output", firedDiag.Charges)
	}

	if err := flow.Close(ctx); err != nil {
		t.Fatalf("close first meditation flow: %v", err)
	}
	afterCloseDiag := readMeditationDiagnostics(t, ctx, flow)
	if afterCloseDiag.Running {
		t.Fatalf("meditation still Running after Close: %+v", afterCloseDiag)
	}

	harness2 := newMeditationEnvHarness("worker", userAddr, reflectionAddr)
	harness2.factsByScope = map[event.Address][]plugin.CommittedFact{
		userAddr:       harness.recordsOf(userAddr),
		reflectionAddr: harness.recordsOf(reflectionAddr),
	}
	harness2.nextSeq = map[event.Address]int64{
		userAddr:       int64(len(harness2.factsByScope[userAddr])),
		reflectionAddr: int64(len(harness2.factsByScope[reflectionAddr])),
	}
	harness2.wakeFn = func(wakeCtx context.Context, req plugin.WakeInput) error {
		return harness2.emitReflectionTurn(wakeCtx, req, "second-reflection-output")
	}

	reg2 := plugin.NewRegistry()
	if err := reg2.Register(meditation.NewModule()); err != nil {
		t.Fatalf("second Register(meditation): %v", err)
	}
	env2 := plugin.ModuleEnv{
		AgentID:   "worker",
		WorkDir:   root,
		PromptDir: promptDir,
		Facts:     harness2,
		Waker:     harness2,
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
	if err := medConsumer2.Restore(ctx, reflectionAddr, []byte("{}")); err != nil {
		t.Fatalf("Restore reset payload {}: %v", err)
	}
	if err := harness2.replayAll(ctx, medConsumer2); err != nil {
		t.Fatalf("replayAll after reset: %v", err)
	}
	replayedState, err := medConsumer2.State(reflectionAddr)
	if err != nil {
		t.Fatalf("State after replay: %v", err)
	}
	if !replayedState.Watermark.Equal(firedWM) || replayedState.Energy.Charges != 0 {
		t.Fatalf("replayed reflection state = %+v, want watermark %s and 0 charges", replayedState, firedWM)
	}
	harness2.onCommit = func(cbCtx context.Context, addr event.Address, rec plugin.CommittedFact) error {
		return medConsumer2.Apply(cbCtx, addr, rec)
	}

	close(harness2.ready)
	time.Sleep(40 * time.Millisecond)
	if got := len(harness2.wakeSnapshot()); got != 0 {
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
	for len(harness2.wakeSnapshot()) == 0 && time.Now().Before(deadline2) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := len(harness2.wakeSnapshot()); got != 1 {
		t.Fatalf("restarted meditation issued %d wakes for new fact, want 1", got)
	}
	if err := flow2.Close(ctx); err != nil {
		t.Fatalf("close restarted meditation flow: %v", err)
	}
}

func verifyRLModulePureThreeHooksCapture(t *testing.T, ctx context.Context) {
	t.Helper()
	root := t.TempDir()
	captureDir := filepath.Join(root, "rl-out")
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
	loop := agent.NewLoop(bindings, state.NewOccupancy(), "instance-three-hooks")
	loop.SetChain(chain)
	loop.SetFactCommitter(func(_ context.Context, evt event.Event, scope durable.Scope) (durable.CommittedFact, error) {
		if !scope.IsZero() {
			return durable.CommittedFact{}, nil
		}
		id, err := chain.commit(evt)
		if err != nil || id == "" {
			return durable.CommittedFact{}, err
		}
		return durable.CommittedFact{Header: durable.FactHeader{ID: id}, Fresh: true}, nil
	})
	consumers := agent.NewConsumers(loop, ctx, nil)
	loop.SetConsumers(consumers)
	defer func() {
		loop.StopResidentsWithin(time.Now().Add(5 * time.Second))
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
	if rlDiag.CaptureID != "cap-three-hooks" || rlDiag.OutputDir != captureDir || rlDiag.Decisions < 5 || rlDiag.Observations == 0 || rlDiag.Losses != 0 {
		t.Fatalf("rl diagnostics before close = %+v, want dir %s with >=5 decisions, observations>0 and 0 losses", rlDiag, captureDir)
	}

	if err := flow.Close(ctx); err != nil {
		t.Fatalf("flow.Close(rl): %v", err)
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
		if len(rec.Messages) == 0 {
			t.Fatalf("decision %q missing inline Messages: %+v", id, rec)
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
		"github.com/SpellingDragon/tagent/memory",
		"github.com/SpellingDragon/tagent/memory/",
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
	promptDir := filepath.Join(root, "prompts")
	if err := os.MkdirAll(promptDir, 0o755); err != nil {
		t.Fatalf("create prompt dir: %v", err)
	}
	outsideFile := filepath.Join(root, "outside.md")
	if err := os.WriteFile(outsideFile, []byte("escaped prompt\n"), 0o644); err != nil {
		t.Fatalf("write outside prompt: %v", err)
	}
	linkPath := filepath.Join(promptDir, "escape-link.md")
	if err := os.Symlink(outsideFile, linkPath); err != nil {
		t.Fatalf("create escape symlink: %v", err)
	}
	reg := plugin.NewRegistry()
	if err := reg.Register(meditation.NewModule()); err != nil {
		t.Fatalf("Register(meditation): %v", err)
	}
	harness := newMeditationEnvHarness("worker")
	env := plugin.ModuleEnv{AgentID: "worker", WorkDir: root, PromptDir: promptDir, Facts: harness}
	cases := []struct {
		env    plugin.ModuleEnv
		params map[string]any
	}{
		{env: env, params: map[string]any{"unknown_field": true}},
		{env: env, params: map[string]any{"interval": "-5ms"}},
		{env: env, params: map[string]any{"min_gap": "-1ms"}},
		{env: env, params: map[string]any{"prompt_file": "missing.md"}},
		{env: env, params: map[string]any{"prompt_file": "../outside.md"}},
		{env: env, params: map[string]any{"prompt_file": outsideFile}},
		{env: env, params: map[string]any{"prompt_file": "escape-link.md"}},
		{env: env, params: map[string]any{"observed_namespaces": []string{"other-agent"}}},
		{env: plugin.ModuleEnv{AgentID: "worker", WorkDir: root, PromptDir: promptDir}, params: map[string]any{"observed_namespaces": []string{"other-agent"}}},
		{env: plugin.ModuleEnv{WorkDir: root}, params: map[string]any{"interval": "5ms"}},
	}
	for _, tc := range cases {
		if _, err := reg.Build(ctx, tc.env, plugin.MountSpec{Name: meditation.ModuleName, With: tc.params}); !errors.Is(err, meditation.ErrInvalidParams) {
			t.Fatalf("meditation Build(%+v) = %v, want ErrInvalidParams", tc.params, err)
		}
	}
	if _, err := reg.Build(ctx, env, plugin.MountSpec{Name: meditation.ModuleName, With: map[string]any{"observed_namespaces": []string{"other-agent"}}}); !errors.Is(err, meditation.ErrObservationScopeOutOfBounds) {
		t.Fatalf("unauthorized observed_namespaces error = %v, want ErrObservationScopeOutOfBounds", err)
	}
}

func verifyMeditationCorruptStatePoisoned(t *testing.T, ctx context.Context) {
	t.Helper()
	root := t.TempDir()
	userAddr := event.Address{AgentID: "worker", SessionID: "session-user"}
	reflectionAddr := event.Address{AgentID: "worker", SessionID: "reflection"}
	harness := newMeditationEnvHarness("worker", userAddr, reflectionAddr)

	reg := plugin.NewRegistry()
	if err := reg.Register(meditation.NewModule()); err != nil {
		t.Fatalf("Register(meditation): %v", err)
	}
	env := plugin.ModuleEnv{
		AgentID: "worker",
		WorkDir: root,
		Facts:   harness,
		Waker:   harness,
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

	close(harness.ready)
	time.Sleep(35 * time.Millisecond)
	if got := len(harness.wakeSnapshot()); got != 0 {
		t.Fatalf("poisoned meditation fired %d times, want 0", got)
	}
	poisonDiag := readMeditationDiagnostics(t, ctx, flow)
	if !poisonDiag.Poisoned || poisonDiag.PoisonError == "" || poisonDiag.Fired != 0 {
		t.Fatalf("poisoned meditation diagnostics = %+v, want Poisoned=true PoisonError!=empty Fired=0", poisonDiag)
	}
	if err := medConsumer.Restore(ctx, reflectionAddr, []byte("{}")); err != nil {
		t.Fatalf("Restore reset payload {} failed: %v", err)
	}
	clearedDiag := readMeditationDiagnostics(t, ctx, flow)
	if clearedDiag.Poisoned || clearedDiag.PoisonError != "" {
		t.Fatalf("diagnostics after {} reset = %+v, want Poisoned=false", clearedDiag)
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

	failBundle, err := rl.NewModuleWithSink(&c13FailingSink{err: rl.ErrCaptureRefused}).Build(ctx, validEnv, map[string]any{"capture_id": "cap-fail"})
	if err != nil {
		t.Fatalf("rl.NewModuleWithSink Build: %v", err)
	}
	failFlow, err := plugin.NewFlow(failBundle)
	if err != nil {
		_ = failBundle.Close(ctx)
		t.Fatalf("NewFlow(rl fail): %v", err)
	}
	defer func() { _ = failFlow.Close(ctx) }()

	addr := event.Address{AgentID: "worker", SessionID: "sess-ro"}
	_, verdict, err := failFlow.Request(ctx, plugin.RequestPayload{
		Address:  addr,
		AgentID:  addr.AgentID,
		Messages: []model.Message{{Role: model.RoleUser, Content: "hello"}},
		Tools:    []string{"tool_alpha"},
		Meta:     map[string]string{"prompt_version": "pv-ro"},
	})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("rl RequestHook under failing sink = (%+v, %v), want Allow without blocking inference", verdict, err)
	}
	obsErr := failFlow.Observe(ctx, plugin.FactObservation{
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
	if !errors.Is(obsErr, rl.ErrCaptureRefused) {
		t.Fatalf("rl Observe under failing sink = %v, want ErrCaptureRefused", obsErr)
	}
	lossDiag := readRLDiagnostics(t, ctx, failFlow)
	if lossDiag.Losses == 0 || lossDiag.LastLoss == "" {
		t.Fatalf("rl diagnostics on write failure = %+v, want Losses>0 and LastLoss!=empty", lossDiag)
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
