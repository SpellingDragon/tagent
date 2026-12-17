package rl_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/bench"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/features/rl/sample"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

const (
	rlMainPromptVersion   = "prompt-main-v1"
	rlWorkerPromptVersion = "prompt-worker-v1"
)

// TestRLModuleCapturesIsomorphicMainAndSubagentDecisionsWithoutSwallowingErrors captures isomorphic main and subagent decisions with sealed sample read-back.
func TestRLModuleCapturesIsomorphicMainAndSubagentDecisionsWithoutSwallowingErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	captureDir := filepath.Join(root, "capture")
	swapDir := filepath.Join(root, "swap")
	if err := os.MkdirAll(captureDir, 0o755); err != nil {
		t.Fatalf("create the capture directory: %v", err)
	}
	writer, err := rl.NewFileCaptureWriter(captureDir, 4)
	if err != nil {
		t.Fatalf("open the capture writer: %v", err)
	}
	sink, err := rl.NewCaptureSink("cap-rl-anchor", rl.SinkConfig{}, writer)
	if err != nil {
		t.Fatalf("open the capture sink: %v", err)
	}
	trajectory, err := rl.NewTrajectoryCaptureWithBudget("cap-rl-anchor", sink, rl.SnapshotPolicy{}, rl.CaptureBudget{SwapDir: swapDir})
	if err != nil {
		t.Fatalf("open the trajectory capture: %v", err)
	}
	var capturePort rl.Capture = trajectory
	if capturePort == nil {
		t.Fatal("the trajectory capture does not satisfy the Capture port")
	}

	registry := plugin.NewRegistry()
	if err := registry.Register(rl.Module); err != nil {
		t.Fatalf("register the rl module: %v", err)
	}
	if rl.Module.Name() != "rl" {
		t.Fatalf("rl module name = %q, want rl", rl.Module.Name())
	}
	mainAddr := event.Address{AgentID: "main-agent", SessionID: "main-session"}
	workerAddr := event.Address{AgentID: "worker-agent", SessionID: "worker-session"}
	env := plugin.ModuleEnv{
		AgentID: mainAddr.AgentID,
		WorkDir: root,
		Meta:    map[string]any{rl.CaptureMetaKey: trajectory},
	}
	flow, err := registry.BuildAll(ctx, env, []plugin.MountSpec{{
		Name: "rl",
		With: map[string]any{"capture_id": "cap-rl-anchor", "max_in_flight": 512},
	}})
	if err != nil {
		t.Fatalf("mount the rl module through the standard registry: %v", err)
	}
	if flow == nil {
		t.Fatal("the rl module answered no flow")
	}

	mainModel := rlScriptedModel{name: "main-model", steps: []func(*model.Request) model.Message{
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				rlToolCall("call-main-alpha", "tool_alpha", `{"step":1}`),
				rlToolCall("call-main-beta", "tool_beta", `{"step":2}`),
			}}
		},
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "391"}
		},
	}}
	workerModel := rlScriptedModel{name: "worker-model", steps: []func(*model.Request) model.Message{
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				rlToolCall("call-worker-gamma", "tool_gamma", `{"step":3}`),
			}}
		},
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "worker-final"}
		},
	}}
	mainTools := []trpctool.Tool{
		&rlRawTool{name: "tool_alpha", answer: "alpha-answer"},
		&rlRawTool{name: "tool_beta", answer: "beta-answer"},
	}
	workerTools := []trpctool.Tool{
		&rlRawTool{name: "tool_gamma", answer: "gamma-answer"},
	}
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		mainAddr.AgentID: {
			Model:        &mainModel,
			Tools:        mainTools,
			Flow:         flow,
			PromptSource: state.PromptSource{Version: rlMainPromptVersion},
		},
		workerAddr.AgentID: {
			Model:        &workerModel,
			Tools:        workerTools,
			Flow:         flow,
			PromptSource: state.PromptSource{Version: rlWorkerPromptVersion},
		},
	})
	if err != nil {
		t.Fatalf("build the static bindings: %v", err)
	}
	chain := newRLTestChain()
	loop := agent.NewLoop(bindings, state.NewOccupancy(), "instance-rl-anchor", nil)
	loop.SetHistory(chain)
	loop.SetFactCommit(chain.commit)
	adapter, err := rl.NewCaptureAdapter(trajectory)
	if err != nil {
		t.Fatalf("open the capture adapter: %v", err)
	}
	loop.SetCapture(rlTestTurnCapture{adapter: adapter})
	consumers := agent.NewConsumers(loop, ctx, nil)
	loop.SetConsumers(consumers)
	t.Cleanup(func() {
		consumers.Stop()
		loop.StopResidents()
	})

	mainAnswer, err := rlDriveMainTurn(ctx, chain, consumers, mainAddr, "input-main-anchor")
	if err != nil {
		t.Fatalf("drive the main turn: %v", err)
	}
	if mainAnswer.Turn.Terminal != model.KindCompleted || mainAnswer.Turn.DecisionCount != 2 {
		t.Fatalf("main turn = (%v, %d decisions), want completed across two decisions", mainAnswer.Turn.Terminal, mainAnswer.Turn.DecisionCount)
	}
	delegated, err := loop.Delegate(ctx, agent.DelegateRequest{
		Site:          workerAddr,
		Issuer:        mainAddr,
		InvocationID:  "inv-worker-anchor",
		Request:       "run the worker turn",
		Instruction:   "worker instruction",
		TriggerSource: event.LineageDelegation,
	})
	if err != nil {
		t.Fatalf("delegate the worker turn: %v", err)
	}
	if delegated.Status != task.StatusSettled || delegated.Body != "worker-final" {
		t.Fatalf("delegated turn = (%q, %q), want settled worker-final", delegated.Status, delegated.Body)
	}
	if losses := loop.RecordingLosses(); len(losses) != 0 {
		t.Fatalf("recording losses = %+v, want none beside a healthy capture", losses)
	}

	snapshots := trajectory.Snapshots()
	refs := trajectory.SnapshotRefs()
	if len(snapshots) != 2 || len(refs) != 2 {
		t.Fatalf("fixed snapshots = (%d snapshots, %d refs), want the two main decisions captured", len(snapshots), len(refs))
	}
	for i, ref := range refs {
		request, readErr := sample.SnapshotReadBack(trajectory, ref)
		if readErr != nil {
			t.Fatalf("read snapshot %d back: %v", i, readErr)
		}
		if len(request.Messages) == 0 {
			t.Fatalf("snapshot %d read back with no messages", i)
		}
	}
	finalMain := rlFactOfType(t, chain.factsOf(mainAddr), event.TypeAgentOutput)
	finalAnnex := sample.Accept(event.AttemptID("attempt-"+string(finalMain.DecisionID)), rlTask(t, "qa-01"), t.TempDir(), "391")
	if finalAnnex.Verdict != sample.VerdictPass {
		t.Fatalf("main acceptance verdict = %q, want %q", finalAnnex.Verdict, sample.VerdictPass)
	}
	var finalRef rl.SnapshotRef
	for i, snap := range snapshots {
		if snap.Decision == finalMain.DecisionID {
			finalRef = refs[i]
		}
	}
	if finalRef.SnapshotID == "" {
		t.Fatalf("no snapshot reference fixed for the final main decision %q", finalMain.DecisionID)
	}
	total, complete, err := sample.EvaluateSnapshots(ctx, sink, []rl.AnnexRecord{finalAnnex}, trajectory, []rl.SnapshotRef{finalRef})
	if err != nil {
		t.Fatalf("run the sample qualification gate: %v", err)
	}
	if total != 1 || complete != 1 {
		t.Fatalf("sample gate counts = (%d, %d), want 1/1 complete", total, complete)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("close the rl module bundle: %v", err)
	}

	lines := rlReadLines(t, filepath.Join(captureDir, rl.SinkRecordsFile))
	manifest := rlReadSeal(t, captureDir)
	if !manifest.Sealed || manifest.Partial || manifest.CaptureID != "cap-rl-anchor" || manifest.Records == 0 || manifest.Dropped != 0 {
		t.Fatalf("sealed manifest = %+v, want a complete capture of the main and worker trajectories", manifest)
	}
	if manifest.Records != int64(len(lines)) {
		t.Fatalf("manifest records = %d, want the %d landed lines", manifest.Records, len(lines))
	}
	rlAssertIsomorphicTrajectory(t, chain, lines, mainAddr, workerAddr, finalMain.DecisionID)
}

// TestRLModuleReportsRecordingLossOnWriteFailure reports named write losses and sample-gate refusals beside a repaired write path.
func TestRLModuleReportsRecordingLossOnWriteFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	captureDir := filepath.Join(root, "capture")
	swapDir := filepath.Join(root, "swap")
	if err := os.MkdirAll(captureDir, 0o755); err != nil {
		t.Fatalf("create the capture directory: %v", err)
	}
	writer, err := rl.NewFileCaptureWriter(captureDir, 4)
	if err != nil {
		t.Fatalf("open the capture writer: %v", err)
	}
	sink, err := rl.NewCaptureSink("cap-rl-loss", rl.SinkConfig{}, writer)
	if err != nil {
		t.Fatalf("open the capture sink: %v", err)
	}
	trajectory, err := rl.NewTrajectoryCaptureWithBudget("cap-rl-loss", sink, rl.SnapshotPolicy{}, rl.CaptureBudget{SwapDir: swapDir})
	if err != nil {
		t.Fatalf("open the trajectory capture: %v", err)
	}
	var capturePort rl.Capture = trajectory
	if capturePort == nil {
		t.Fatal("the trajectory capture does not satisfy the Capture port")
	}
	registry := plugin.NewRegistry()
	if err := registry.Register(rl.Module); err != nil {
		t.Fatalf("register the rl module: %v", err)
	}
	mainAddr := event.Address{AgentID: "main-agent", SessionID: "main-session"}
	env := plugin.ModuleEnv{
		AgentID: mainAddr.AgentID,
		WorkDir: root,
		Meta:    map[string]any{rl.CaptureMetaKey: trajectory},
	}
	for _, invalid := range []map[string]any{
		{"output_dir": 42},
		{"max_in_flight": -1},
		{"unknown_parameter": "x"},
	} {
		if _, buildErr := registry.Build(ctx, env, plugin.MountSpec{Name: "rl", With: invalid}); !errors.Is(buildErr, rl.ErrModuleParams) {
			t.Fatalf("module build with invalid parameters %v = %v, want ErrModuleParams", invalid, buildErr)
		}
	}
	standaloneDir := filepath.Join(root, "standalone")
	standalone, err := registry.Build(ctx, plugin.ModuleEnv{AgentID: mainAddr.AgentID, WorkDir: root}, plugin.MountSpec{
		Name: "rl",
		With: map[string]any{"output_dir": standaloneDir, "capture_id": "cap-rl-standalone"},
	})
	if err != nil {
		t.Fatalf("build the rl module from its output_dir parameter: %v", err)
	}
	if standalone.Name != "rl" || len(standalone.FactObservers) != 1 || standalone.Close == nil {
		t.Fatalf("standalone bundle = %+v, want the rl observation bundle with an observer and close hook", standalone)
	}
	if err := standalone.Close(ctx); err != nil {
		t.Fatalf("close the standalone rl bundle: %v", err)
	}
	standaloneSeal := rlReadSeal(t, standaloneDir)
	if !standaloneSeal.Sealed || standaloneSeal.Partial {
		t.Fatalf("standalone seal = %+v, want a clean empty capture seal", standaloneSeal)
	}

	flow, err := registry.BuildAll(ctx, env, []plugin.MountSpec{{
		Name: "rl",
		With: map[string]any{"capture_id": "cap-rl-loss"},
	}})
	if err != nil {
		t.Fatalf("mount the rl module for the write-failure checks: %v", err)
	}
	mainModel := rlScriptedModel{name: "loss-model", steps: []func(*model.Request) model.Message{
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				rlToolCall("call-loss-one", "tool_alpha", `{}`),
			}}
		},
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "391"}
		},
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				rlToolCall("call-loss-two", "tool_alpha", `{}`),
			}}
		},
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "391"}
		},
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				rlToolCall("call-loss-three", "tool_alpha", `{}`),
			}}
		},
		func(*model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "391"}
		},
	}}
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		mainAddr.AgentID: {
			Model:        &mainModel,
			Tools:        []trpctool.Tool{&rlRawTool{name: "tool_alpha", answer: "alpha-answer"}},
			Flow:         flow,
			PromptSource: state.PromptSource{Version: rlMainPromptVersion},
		},
	})
	if err != nil {
		t.Fatalf("build the loss bindings: %v", err)
	}
	chain := newRLTestChain()
	loop := agent.NewLoop(bindings, state.NewOccupancy(), "instance-rl-loss", nil)
	loop.SetHistory(chain)
	loop.SetFactCommit(chain.commit)
	adapter, err := rl.NewCaptureAdapter(trajectory)
	if err != nil {
		t.Fatalf("open the capture adapter: %v", err)
	}
	loop.SetCapture(rlTestTurnCapture{adapter: adapter})
	consumers := agent.NewConsumers(loop, ctx, nil)
	loop.SetConsumers(consumers)
	t.Cleanup(func() {
		consumers.Stop()
		loop.StopResidents()
	})

	if err := os.Chmod(captureDir, 0o555); err != nil {
		t.Fatalf("make the capture directory read-only: %v", err)
	}
	restored := false
	t.Cleanup(func() {
		if !restored {
			_ = os.Chmod(captureDir, 0o755)
		}
	})

	firstTurn, err := rlDriveMainTurn(ctx, chain, consumers, mainAddr, "input-loss-1")
	if err != nil {
		t.Fatalf("drive the first failing turn: %v", err)
	}
	if firstTurn.Turn.Terminal != model.KindCompleted || firstTurn.Turn.DecisionCount != 2 {
		t.Fatalf("first failing turn = (%v, %d decisions), want the completed turn unaffected by write failures", firstTurn.Turn.Terminal, firstTurn.Turn.DecisionCount)
	}
	lossesAfterFirst := loop.RecordingLosses()
	if len(lossesAfterFirst) == 0 {
		t.Fatal("recording losses after the first failing turn = 0, want the named write failures counted")
	}
	if !rlHasNamedWriteLoss(lossesAfterFirst, rl.ErrCaptureWrite) {
		t.Fatalf("recording losses = %+v, want a fact-observer loss wrapping ErrCaptureWrite", lossesAfterFirst)
	}
	if errors := rlFactErrorsOfType(chain.factsOf(mainAddr), event.TypeAgentOutput); errors == 0 {
		t.Fatal("the first failing turn committed no agent_output fact: write failure damaged the main fact chain")
	}
	firstLossCount := trajectory.LossCount()
	firstWriteErrors := trajectory.Ledger().WriteErrors
	if firstLossCount == 0 || firstWriteErrors == 0 || trajectory.WriteError() == nil {
		t.Fatalf("capture loss account = (losses %d, write errors %d, err %v), want the refused writes counted at once", firstLossCount, firstWriteErrors, trajectory.WriteError())
	}

	secondTurn, err := rlDriveMainTurn(ctx, chain, consumers, mainAddr, "input-loss-2")
	if err != nil {
		t.Fatalf("drive the second failing turn: %v", err)
	}
	if secondTurn.Turn.Terminal != model.KindCompleted || secondTurn.Turn.DecisionCount != 2 {
		t.Fatalf("second failing turn = (%v, %d decisions), want the completed turn unaffected by write failures", secondTurn.Turn.Terminal, secondTurn.Turn.DecisionCount)
	}
	lossesAfterSecond := loop.RecordingLosses()
	if len(lossesAfterSecond) <= len(lossesAfterFirst) {
		t.Fatalf("recording losses after the second failing turn = %d, want strictly more than %d", len(lossesAfterSecond), len(lossesAfterFirst))
	}
	if trajectory.LossCount() <= firstLossCount || trajectory.Ledger().WriteErrors <= firstWriteErrors {
		t.Fatalf("capture loss count = %d, want strictly more than %d", trajectory.LossCount(), firstLossCount)
	}
	if got := rlFactErrorsOfType(chain.factsOf(mainAddr), event.TypeAgentOutput); got != 2 {
		t.Fatalf("agent_output facts after two failing turns = %d, want 2 committed turns kept intact", got)
	}

	if _, err := os.Stat(filepath.Join(captureDir, rl.SealFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("seal file state after write failures = %v, want no incomplete capture sealed", err)
	}
	partial, err := rl.ReadCaptureSeal(captureDir)
	if err != nil {
		t.Fatalf("read the partial capture state: %v", err)
	}
	if partial.Sealed || !partial.Partial {
		t.Fatalf("partial capture state = %+v, want an unsealed partial account", partial)
	}

	missing := rl.SnapshotRef{SnapshotID: "incomplete-snapshot", Digest: "missing-digest"}
	if _, err := sample.SnapshotReadBack(trajectory, missing); err == nil {
		t.Fatal("SnapshotReadBack of a missing snapshot = nil error, want the incomplete snapshot rejected")
	}
	gateDir := filepath.Join(root, "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatalf("create the gate directory: %v", err)
	}
	gateWriter, err := rl.NewFileCaptureWriter(gateDir, 4)
	if err != nil {
		t.Fatalf("open the gate writer: %v", err)
	}
	gateSink, err := rl.NewCaptureSink("cap-rl-gate", rl.SinkConfig{}, gateWriter)
	if err != nil {
		t.Fatalf("open the gate sink: %v", err)
	}
	incompleteAnnex := sample.Accept("attempt:incomplete", rlTask(t, "qa-01"), t.TempDir(), "391")
	gateTotal, gateComplete, err := sample.EvaluateSnapshots(ctx, gateSink, []rl.AnnexRecord{incompleteAnnex}, trajectory, []rl.SnapshotRef{missing})
	if err != nil {
		t.Fatalf("run the sample gate over an incomplete snapshot: %v", err)
	}
	if gateTotal != 1 || gateComplete != 0 {
		t.Fatalf("sample gate counts over an incomplete snapshot = (%d, %d), want 1 sample and 0 complete", gateTotal, gateComplete)
	}
	gateManifest, err := gateSink.Seal(ctx)
	if err != nil {
		t.Fatalf("seal the gate capture: %v", err)
	}
	if !gateManifest.Sealed || gateManifest.Partial || gateManifest.Records != 2 {
		t.Fatalf("gate manifest = %+v, want the acceptance verdict beside its incomplete marker sealed", gateManifest)
	}
	gateLines := rlReadLines(t, filepath.Join(gateDir, rl.SinkRecordsFile))
	if !rlHasIncompleteAnnex(gateLines) {
		t.Fatal("the sample gate persisted no incomplete marker for the incomplete snapshot")
	}

	if err := os.Chmod(captureDir, 0o755); err != nil {
		t.Fatalf("restore the capture directory permissions: %v", err)
	}
	restored = true
	beforeRepair := map[event.DecisionID]bool{}
	for _, id := range rlDecisionIDs(chain.factsOf(mainAddr)) {
		beforeRepair[id] = true
	}
	writtenBeforeRepair := trajectory.Ledger().Written
	writeErrorsBeforeRepair := trajectory.Ledger().WriteErrors
	thirdTurn, err := rlDriveMainTurn(ctx, chain, consumers, mainAddr, "input-loss-3")
	if err != nil {
		t.Fatalf("drive the turn after restoring permissions: %v", err)
	}
	if thirdTurn.Turn.Terminal != model.KindCompleted || thirdTurn.Turn.DecisionCount != 2 {
		t.Fatalf("repaired turn = (%v, %d decisions), want the completed two-decision turn", thirdTurn.Turn.Terminal, thirdTurn.Turn.DecisionCount)
	}
	if len(loop.RecordingLosses()) != len(lossesAfterSecond) {
		t.Fatalf("recording losses after the repaired turn = %d, want no new loss beside %d", len(loop.RecordingLosses()), len(lossesAfterSecond))
	}
	if got := trajectory.Ledger().WriteErrors; got != writeErrorsBeforeRepair {
		t.Fatalf("write errors after the repaired turn = %d, want no new write failure beside %d", got, writeErrorsBeforeRepair)
	}
	if got := trajectory.Ledger().Written; got <= writtenBeforeRepair {
		t.Fatalf("written records after the repaired turn = %d, want more than %d landed after permissions were restored", got, writtenBeforeRepair)
	}
	refs := trajectory.SnapshotRefs()
	if len(refs) < 2 {
		t.Fatalf("fixed snapshots after repair = %d, want the repaired turn requests captured", len(refs))
	}
	for _, ref := range refs {
		if _, err := sample.SnapshotReadBack(trajectory, ref); err != nil {
			t.Fatalf("SnapshotReadBack of %s after repair: %v", ref.SnapshotID, err)
		}
	}
	if _, sealErr := trajectory.Seal(ctx); !errors.Is(sealErr, rl.ErrCaptureSeal) {
		t.Fatalf("seal over the lossy capture = %v, want ErrCaptureSeal", sealErr)
	}
	if _, err := os.Stat(filepath.Join(captureDir, rl.SealFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("seal file state after the lossy seal = %v, want no incomplete sample file sealed", err)
	}
	linesAfterRepair := rlReadLines(t, filepath.Join(captureDir, rl.SinkRecordsFile))
	repairedDecisions := make(map[event.DecisionID]bool)
	for _, id := range rlDecisionIDs(chain.factsOf(mainAddr)) {
		if !beforeRepair[id] {
			repairedDecisions[id] = true
		}
	}
	if len(repairedDecisions) == 0 {
		t.Fatal("the repaired turn committed no new decision identity")
	}
	foundRepaired := false
	for _, line := range linesAfterRepair {
		if line.Kind == rl.RecordKindDecision && line.Decision != nil && repairedDecisions[line.Decision.ID] {
			foundRepaired = true
		}
	}
	if !foundRepaired {
		t.Fatal("no decision record of the repaired turn landed on disk after restoring permissions")
	}
	if err := flow.Close(ctx); !errors.Is(err, rl.ErrCaptureSeal) {
		t.Fatalf("closing the lossy rl bundle = %v, want ErrCaptureSeal surfaced", err)
	}
}

// rlScriptedModel answers a scripted sequence of messages and records every
// request it received.
type rlScriptedModel struct {
	name   string
	mu     sync.Mutex
	steps  []func(*model.Request) model.Message
	sent   []model.Request
	called chan struct{}
}

func (m *rlScriptedModel) GenerateContent(_ context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	m.sent = append(m.sent, *req)
	step := m.steps[0]
	if len(m.steps) > 1 {
		m.steps = m.steps[1:]
	}
	m.mu.Unlock()
	message := step(req)
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Choices: []model.Choice{{Message: message}}, Done: true}
	close(ch)
	return ch, nil
}

func (m *rlScriptedModel) Info() model.Info { return model.Info{Name: m.name} }

func rlToolCall(id, name, args string) model.ToolCall {
	return model.ToolCall{
		ID:       id,
		Type:     "function",
		Function: model.FunctionDefinitionParam{Name: name, Arguments: []byte(args)},
	}
}

// rlRawTool is a raw synchronous tool that counts its executions.
type rlRawTool struct {
	name   string
	answer string
	calls  atomic.Int64
}

func (t *rlRawTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name}
}

func (t *rlRawTool) Call(context.Context, []byte) (any, error) {
	t.calls.Add(1)
	return t.answer, nil
}

// rlTestTurnCapture adapts the RL capture adapter onto the loop capture face
// while keeping the loop's per-turn seal from closing the run-wide account.
type rlTestTurnCapture struct {
	adapter *rl.CaptureAdapter
}

func (c rlTestTurnCapture) Snapshot(ctx context.Context, decisionID event.DecisionID, modelName, promptVersion string, visibleTools, visibleSkills []string, req model.Request) error {
	return c.adapter.Snapshot(ctx, decisionID, modelName, promptVersion, visibleTools, visibleSkills, req)
}

func (c rlTestTurnCapture) Record(ctx context.Context, attemptID event.AttemptID, decisionID event.DecisionID, episodeID event.EpisodeID, outcome model.Outcome) error {
	return c.adapter.Record(ctx, attemptID, decisionID, episodeID, outcome)
}

func (c rlTestTurnCapture) Seal(context.Context) error { return nil }

// rlTestChain is the in-memory chain face and commit face used by the anchor.
type rlTestChain struct {
	mu        sync.Mutex
	facts     []event.Event
	histories map[event.Address][]model.Message
	seq       uint64
}

func newRLTestChain() *rlTestChain {
	return &rlTestChain{histories: map[event.Address][]model.Message{}}
}

func (c *rlTestChain) SessionHistory(addr event.Address) []model.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]model.Message(nil), c.histories[addr]...)
}

func (c *rlTestChain) CommitHistory(addr event.Address, msgs []model.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.histories[addr] = append(c.histories[addr], msgs...)
}

func (c *rlTestChain) SessionFacts(addr event.Address) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]event.Event, 0, len(c.facts))
	for _, fact := range c.facts {
		if fact.Owner == addr {
			out = append(out, fact)
		}
	}
	return out
}

func (c *rlTestChain) commit(evt event.Event) (event.EventID, error) {
	return c.land(evt), nil
}

func (c *rlTestChain) land(evt event.Event) event.EventID {
	c.mu.Lock()
	defer c.mu.Unlock()
	if evt.Key == "" {
		c.seq++
		evt.Key = event.EventID(fmt.Sprintf("fact-rl-anchor-%d", c.seq))
	}
	c.facts = append(c.facts, evt)
	return evt.Key
}

func (c *rlTestChain) factsOf(addr event.Address) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]event.Event, 0, len(c.facts))
	for _, fact := range c.facts {
		if fact.Owner == addr {
			out = append(out, fact)
		}
	}
	return out
}

func (c *rlTestChain) allFacts() []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]event.Event(nil), c.facts...)
}

// rlDriveMainTurn lands one external input fact for the address and drives the
// resident consumer until the turn settles.
func rlDriveMainTurn(ctx context.Context, chain *rlTestChain, consumers *agent.Consumers, addr event.Address, key string) (agent.SegmentAnswer, error) {
	input := event.Event{
		Key:          event.EventID(key),
		Type:         event.TypeExternalInput,
		Timestamp:    time.Now(),
		Owner:        addr,
		Source:       addr,
		Target:       addr,
		InvocationID: event.InvocationID("inv-" + key),
		EpisodeID:    event.EpisodeID("ep-" + key),
		Message:      model.Message{Role: model.RoleUser, Content: "run " + key},
		Meta:         map[string]string{event.MetaKeyTriggerSource: "user"},
	}
	chain.land(input)
	consumer := consumers.Ensure(addr)
	if consumer == nil {
		return agent.SegmentAnswer{}, fmt.Errorf("the resident consumer of %s/%s is unavailable", addr.AgentID, addr.SessionID)
	}
	consumer.Drive(input.Key)
	consumer.Wake()
	return consumer.WaitAnswer(ctx, []event.EventID{input.Key})
}

// rlAssertIsomorphicTrajectory verifies the recorded lines carry real chain
// decision identities, prompt versions and monotonic tool order for both the
// main and delegated turns.
func rlAssertIsomorphicTrajectory(t *testing.T, chain *rlTestChain, lines []rl.Line, mainAddr, workerAddr event.Address, finalMain event.DecisionID) {
	t.Helper()
	facts := chain.allFacts()
	factByID := make(map[event.EventID]event.Event, len(facts))
	for _, fact := range facts {
		factByID[fact.Key] = fact
	}
	decisions := map[event.DecisionID]rl.DecisionRecord{}
	observations := make([]rl.ChainObservationRecord, 0)
	for _, line := range lines {
		switch line.Kind {
		case rl.RecordKindDecision:
			if line.Decision != nil {
				decisions[line.Decision.ID] = *line.Decision
			}
		case rl.RecordKindObservation:
			if line.Observation() != nil {
				observations = append(observations, *line.Observation())
			}
		case rl.RecordKindRequest, rl.RecordKindAttempt:
		case rl.RecordKindAnnex:
		default:
			t.Fatalf("unexpected trajectory line kind %q", line.Kind)
		}
	}
	if len(decisions) < 4 {
		t.Fatalf("decision records = %d, want the two main and two worker decisions recorded", len(decisions))
	}
	if _, held := decisions[finalMain]; !held {
		t.Fatalf("decision records = %+v, want the real final main decision %q recorded", decisions, finalMain)
	}
	mainObservation, workerObservation := 0, 0
	lastToolOrder := 0
	toolNames := make([]string, 0)
	for _, obs := range observations {
		fact, held := factByID[obs.FactID]
		if !held {
			t.Fatalf("observation %+v names no committed chain fact", obs)
		}
		if fact.DecisionID != obs.DecisionID || fact.Type != obs.FactType {
			t.Fatalf("observation %+v disagrees with the chain fact %+v", obs, fact)
		}
		if obs.PromptVersion == "" {
			t.Fatalf("observation %+v carries no prompt version", obs)
		}
		if obs.ToolOrder < lastToolOrder {
			t.Fatalf("observation tool order = %d after %d, want non-decreasing order", obs.ToolOrder, lastToolOrder)
		}
		lastToolOrder = obs.ToolOrder
		switch obs.AgentID {
		case mainAddr.AgentID:
			mainObservation++
			if obs.SessionID != mainAddr.SessionID || obs.PromptVersion != rlMainPromptVersion {
				t.Fatalf("main observation = %+v, want main session and prompt version %q", obs, rlMainPromptVersion)
			}
		case workerAddr.AgentID:
			workerObservation++
			if obs.SessionID != workerAddr.SessionID || obs.PromptVersion != rlWorkerPromptVersion {
				t.Fatalf("worker observation = %+v, want worker session and prompt version %q", obs, rlWorkerPromptVersion)
			}
		default:
			t.Fatalf("observation names unexpected agent %q", obs.AgentID)
		}
		if obs.ToolName != "" {
			if obs.ToolOrder <= 0 {
				t.Fatalf("tool observation %+v carries no positive tool order", obs)
			}
			toolNames = append(toolNames, obs.ToolName)
		}
	}
	if mainObservation == 0 || workerObservation == 0 {
		t.Fatalf("observations = (main %d, worker %d), want both main and delegated turns observed", mainObservation, workerObservation)
	}
	wantTools := []string{"tool_alpha", "tool_beta", "tool_gamma"}
	if strings.Join(toolNames, ",") != strings.Join(wantTools, ",") {
		t.Fatalf("observed tool order = %v, want the real chain call order %v", toolNames, wantTools)
	}
	toolOrders := make([]int, 0, len(toolNames))
	for _, obs := range observations {
		if obs.ToolName != "" {
			toolOrders = append(toolOrders, obs.ToolOrder)
		}
	}
	for i := 1; i < len(toolOrders); i++ {
		if toolOrders[i] <= toolOrders[i-1] {
			t.Fatalf("tool orders = %v, want strictly increasing execution order", toolOrders)
		}
	}
	mainDecisionFound, workerDecisionFound := false, false
	for id, record := range decisions {
		for _, fact := range facts {
			if fact.DecisionID != id {
				continue
			}
			switch fact.Owner.AgentID {
			case mainAddr.AgentID:
				mainDecisionFound = true
				if record.ModelView.PromptVersion != rlMainPromptVersion {
					t.Fatalf("main decision %q prompt version = %q, want %q", id, record.ModelView.PromptVersion, rlMainPromptVersion)
				}
			case workerAddr.AgentID:
				workerDecisionFound = true
				if record.ModelView.PromptVersion != rlWorkerPromptVersion {
					t.Fatalf("worker decision %q prompt version = %q, want %q", id, record.ModelView.PromptVersion, rlWorkerPromptVersion)
				}
			}
			break
		}
	}
	if !mainDecisionFound || !workerDecisionFound {
		t.Fatalf("decision records = (main %t, worker %t), want decisions from both chains bound to real decision ids", mainDecisionFound, workerDecisionFound)
	}
	if !rlHasAnnexVerdict(lines, sample.VerdictPass) {
		t.Fatal("no sealed pass annex line found in the capture product")
	}
}

func rlFactOfType(t *testing.T, facts []event.Event, want string) event.Event {
	t.Helper()
	for i := len(facts) - 1; i >= 0; i-- {
		if facts[i].Type == want {
			return facts[i]
		}
	}
	t.Fatalf("no %q fact committed in %+v", want, facts)
	return event.Event{}
}

func rlFactErrorsOfType(facts []event.Event, want string) int {
	count := 0
	for _, fact := range facts {
		if fact.Type == want {
			count++
		}
	}
	return count
}

func rlDecisionIDs(facts []event.Event) []event.DecisionID {
	seen := map[event.DecisionID]bool{}
	out := make([]event.DecisionID, 0)
	for _, fact := range facts {
		if fact.DecisionID == "" || seen[fact.DecisionID] {
			continue
		}
		seen[fact.DecisionID] = true
		out = append(out, fact.DecisionID)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func rlHasNamedWriteLoss(losses []agent.RecordingLoss, target error) bool {
	for _, loss := range losses {
		if loss.Kind == "fact-observer" && errors.Is(loss.Err, target) {
			return true
		}
	}
	return false
}

func rlHasIncompleteAnnex(lines []rl.Line) bool {
	for _, line := range lines {
		if line.Kind == rl.RecordKindAnnex && line.Annex() != nil && line.Annex().Verdict == sample.VerdictIncomplete {
			return true
		}
	}
	return false
}

func rlHasAnnexVerdict(lines []rl.Line, verdict string) bool {
	for _, line := range lines {
		if line.Kind == rl.RecordKindAnnex && line.Annex() != nil && line.Annex().Verdict == verdict {
			return true
		}
	}
	return false
}

func rlReadLines(t *testing.T, path string) []rl.Line {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read record file %s: %v", path, err)
	}
	lines := make([]rl.Line, 0)
	for _, raw := range strings.Split(string(content), "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		line, err := rl.ParseLine([]byte(raw))
		if err != nil {
			t.Fatalf("parse record line %q: %v", raw, err)
		}
		lines = append(lines, line)
	}
	return lines
}

func rlReadSeal(t *testing.T, dir string) rl.CaptureManifest {
	t.Helper()
	manifest, err := rl.ReadCaptureSeal(dir)
	if err != nil {
		t.Fatalf("read capture seal under %s: %v", dir, err)
	}
	return manifest
}

func rlTask(t *testing.T, id string) bench.Task {
	t.Helper()
	tasks, err := bench.All()
	if err != nil {
		t.Fatalf("load the bench task set: %v", err)
	}
	for _, task := range tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("bench task %q not found", id)
	return bench.Task{}
}
