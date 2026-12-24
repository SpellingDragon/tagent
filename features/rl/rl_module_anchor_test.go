package rl_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/rl"
)

const (
	rlMainPromptVersion   = "prompt-main-v1"
	rlWorkerPromptVersion = "prompt-worker-v1"
)

type anchorTurnStep struct {
	addr          event.Address
	invocationID  event.InvocationID
	episodeID     event.EpisodeID
	decisionID    event.DecisionID
	attemptID     event.AttemptID
	modelName     string
	promptVersion string
	inputEvents   []event.EventID
	userPrompt    string
	tools         []string
	decls         []*trpctool.Declaration
	sampling      trpcmodel.GenerationConfig
	assistant     trpcmodel.Message
	usage         trpcmodel.Usage
	facts         []plugin.FactObservation
}

// TestRLModuleCapturesIsomorphicMainAndSubagentDecisions verifies the thin three-hook module records aligned main and delegated sequences into one JSONL stream.
// - registry registration and Build use only public ModuleEnv and output_dir parameters
// - main and delegated sequences emit ParseLine-valid decision, attempt and observation lines with aligned prompt versions and monotonic tool order
// - output_dir contains attempts.jsonl with no seal.json, capture.lock, gen- or snapshots artifacts
func TestRLModuleCapturesIsomorphicMainAndSubagentDecisions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	captureDir := filepath.Join(t.TempDir(), "capture")

	registry := plugin.NewRegistry()
	if err := registry.Register(rl.Module); err != nil {
		t.Fatalf("register rl module: %v", err)
	}
	if rl.Module.Name() != "rl" {
		t.Fatalf("rl module name = %q, want rl", rl.Module.Name())
	}
	mainAddr := event.Address{AgentID: "main-agent", SessionID: "main-session"}
	workerAddr := event.Address{AgentID: "worker-agent", SessionID: "worker-session"}
	bundle, err := registry.Build(ctx, plugin.ModuleEnv{AgentID: mainAddr.AgentID}, plugin.MountSpec{
		Name: "rl",
		With: map[string]any{
			"output_dir": captureDir,
			"capture_id": "cap-rl-anchor",
		},
	})
	if err != nil {
		t.Fatalf("build rl module: %v", err)
	}
	if len(bundle.RequestHooks) != 1 || len(bundle.ModelObservers) != 1 || len(bundle.FactObservers) != 1 || bundle.Diagnostics == nil || bundle.Close == nil {
		_ = bundle.Close(ctx)
		t.Fatalf("unexpected bundle shape: req=%d model=%d fact=%d diag=%t close=%t",
			len(bundle.RequestHooks), len(bundle.ModelObservers), len(bundle.FactObservers), bundle.Diagnostics != nil, bundle.Close != nil)
	}
	flow, err := plugin.NewFlow(bundle)
	if err != nil {
		_ = bundle.Close(ctx)
		t.Fatalf("compose rl flow: %v", err)
	}

	now := time.Now().UTC()
	tempMain := 0.2
	tempWorker := 0.5
	thinking := true
	steps := []anchorTurnStep{
		{
			addr:          mainAddr,
			invocationID:  "inv-main-1",
			episodeID:     "ep-main-1",
			decisionID:    "dec-main-1",
			attemptID:     "att-main-1",
			modelName:     "main-model",
			promptVersion: rlMainPromptVersion,
			inputEvents:   []event.EventID{"evt-main-in"},
			userPrompt:    "run main step 1",
			tools:         []string{"tool_alpha", "tool_beta"},
			decls: []*trpctool.Declaration{
				{Name: "tool_alpha", Description: "alpha", InputSchema: &trpctool.Schema{Type: "object"}},
				{Name: "tool_beta", Description: "beta", InputSchema: &trpctool.Schema{Type: "object"}},
			},
			sampling: trpcmodel.GenerationConfig{Temperature: &tempMain, ThinkingEnabled: &thinking},
			assistant: trpcmodel.Message{
				Role: trpcmodel.RoleAssistant,
				ToolCalls: []trpcmodel.ToolCall{
					rlToolCall("call-main-alpha", "tool_alpha", `{"step":1}`),
					rlToolCall("call-main-beta", "tool_beta", `{"step":2}`),
				},
			},
			usage: trpcmodel.Usage{PromptTokens: 20, CompletionTokens: 10, TotalTokens: 30},
			facts: []plugin.FactObservation{
				rlToolFact(mainAddr, "dec-main-1", rlMainPromptVersion, "evt-alpha", 1, "call-main-alpha", "tool_alpha", "sha-alpha", now),
				rlToolFact(mainAddr, "dec-main-1", rlMainPromptVersion, "evt-beta", 2, "call-main-beta", "tool_beta", "sha-beta", now),
			},
		},
		{
			addr:          mainAddr,
			invocationID:  "inv-main-1",
			episodeID:     "ep-main-1",
			decisionID:    "dec-main-2",
			attemptID:     "att-main-2",
			modelName:     "main-model",
			promptVersion: rlMainPromptVersion,
			inputEvents:   []event.EventID{"evt-alpha", "evt-beta"},
			userPrompt:    "finalize main",
			tools:         []string{"tool_alpha", "tool_beta"},
			decls: []*trpctool.Declaration{
				{Name: "tool_alpha", Description: "alpha"},
				{Name: "tool_beta", Description: "beta"},
			},
			sampling:  trpcmodel.GenerationConfig{Temperature: &tempMain},
			assistant: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "391"},
			usage:     trpcmodel.Usage{PromptTokens: 12, CompletionTokens: 3, TotalTokens: 15},
			facts: []plugin.FactObservation{{
				Scope:         mainAddr,
				AgentID:       mainAddr.AgentID,
				SessionID:     mainAddr.SessionID,
				DecisionID:    "dec-main-2",
				PromptVersion: rlMainPromptVersion,
				Record: plugin.CommittedFact{
					ID:            "evt-main-out",
					Seq:           3,
					Type:          event.TypeAgentOutput,
					PayloadSHA256: "sha-main-out",
					Timestamp:     now,
				},
			}},
		},
		{
			addr:          workerAddr,
			invocationID:  "inv-worker-1",
			episodeID:     "ep-worker-1",
			decisionID:    "dec-worker-1",
			attemptID:     "att-worker-1",
			modelName:     "worker-model",
			promptVersion: rlWorkerPromptVersion,
			inputEvents:   []event.EventID{"evt-worker-in"},
			userPrompt:    "run worker step 1",
			tools:         []string{"tool_gamma"},
			decls:         []*trpctool.Declaration{{Name: "tool_gamma", Description: "gamma"}},
			sampling:      trpcmodel.GenerationConfig{Temperature: &tempWorker},
			assistant: trpcmodel.Message{
				Role:      trpcmodel.RoleAssistant,
				ToolCalls: []trpcmodel.ToolCall{rlToolCall("call-worker-gamma", "tool_gamma", `{"step":3}`)},
			},
			usage: trpcmodel.Usage{PromptTokens: 15, CompletionTokens: 5, TotalTokens: 20},
			facts: []plugin.FactObservation{
				rlToolFact(workerAddr, "dec-worker-1", rlWorkerPromptVersion, "evt-gamma", 4, "call-worker-gamma", "tool_gamma", "sha-gamma", now),
			},
		},
		{
			addr:          workerAddr,
			invocationID:  "inv-worker-1",
			episodeID:     "ep-worker-1",
			decisionID:    "dec-worker-2",
			attemptID:     "att-worker-2",
			modelName:     "worker-model",
			promptVersion: rlWorkerPromptVersion,
			inputEvents:   []event.EventID{"evt-gamma"},
			userPrompt:    "finalize worker",
			tools:         []string{"tool_gamma"},
			decls:         []*trpctool.Declaration{{Name: "tool_gamma", Description: "gamma"}},
			sampling:      trpcmodel.GenerationConfig{Temperature: &tempWorker},
			assistant:     trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "worker-final"},
			usage:         trpcmodel.Usage{PromptTokens: 8, CompletionTokens: 4, TotalTokens: 12},
			facts: []plugin.FactObservation{{
				Scope:         workerAddr,
				AgentID:       workerAddr.AgentID,
				SessionID:     workerAddr.SessionID,
				DecisionID:    "dec-worker-2",
				PromptVersion: rlWorkerPromptVersion,
				Record: plugin.CommittedFact{
					ID:            "evt-worker-out",
					Seq:           5,
					Type:          event.TypeAgentOutput,
					PayloadSHA256: "sha-worker-out",
					Timestamp:     now,
				},
			}},
		},
	}

	wantObs := 0
	for _, step := range steps {
		rawInputs, err := json.Marshal(step.inputEvents)
		if err != nil {
			t.Fatalf("marshal input events: %v", err)
		}
		if _, verdict, err := flow.Request(ctx, plugin.RequestPayload{
			Address:          step.addr,
			AgentID:          step.addr.AgentID,
			DecisionID:       step.decisionID,
			Model:            step.modelName,
			Messages:         []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: step.userPrompt}},
			Tools:            step.tools,
			ToolDeclarations: step.decls,
			Sampling:         step.sampling,
			Meta: map[string]string{
				"prompt_version":         step.promptVersion,
				event.MetaKeyInputEvents: string(rawInputs),
			},
		}); err != nil || verdict.Kind != plugin.VerdictAllow {
			t.Fatalf("Request %s = (%v, %v), want Allow", step.decisionID, verdict, err)
		}
		if err := flow.ModelObserve(ctx, plugin.ModelObservation{
			Address:      step.addr,
			AgentID:      step.addr.AgentID,
			InvocationID: step.invocationID,
			EpisodeID:    step.episodeID,
			DecisionID:   step.decisionID,
			AttemptID:    step.attemptID,
			Model:        step.modelName,
			ModelVersion: step.modelName + "-v1",
			Response:     trpcmodel.Response{Model: step.modelName + "-v1", Choices: []trpcmodel.Choice{{Message: step.assistant}}},
			Usage:        step.usage,
			Terminal:     "completed",
			Timestamp:    now,
		}); err != nil {
			t.Fatalf("ModelObserve %s failed: %v", step.decisionID, err)
		}
		for _, fact := range step.facts {
			if err := flow.Observe(ctx, fact); err != nil {
				t.Fatalf("Observe %s failed: %v", fact.Record.ID, err)
			}
			wantObs++
		}
	}

	diag := rlReadDiagnostics(t, ctx, flow)
	if diag.CaptureID != "cap-rl-anchor" || diag.OutputDir != captureDir || diag.Decisions != 4 || diag.Attempts != 4 || diag.Observations != int64(wantObs) || diag.Written != int64(8+wantObs) || diag.Losses != 0 {
		t.Fatalf("diagnostics = %+v, want 4 decisions, 4 attempts, %d observations, %d written and 0 losses", diag, wantObs, 8+wantObs)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("close rl bundle: %v", err)
	}

	_ = filepath.WalkDir(captureDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			t.Fatalf("walk %s: %v", path, walkErr)
		}
		base := d.Name()
		if base == "seal.json" || base == "capture.lock" || base == "snapshots" || strings.HasPrefix(base, "gen-") {
			t.Fatalf("retired artifact created at %s", path)
		}
		return nil
	})

	lines := readParsedLines(t, filepath.Join(captureDir, rl.SinkRecordsFile))
	decisions := map[event.DecisionID]rl.DecisionRecord{}
	attempts := map[event.DecisionID]rl.AttemptRecord{}
	toolNames := make([]string, 0, 3)
	toolOrdersByScope := map[event.Address][]int{}
	lastOrderByScope := map[event.Address]int{}
	for _, line := range lines {
		switch line.Kind {
		case rl.RecordKindDecision:
			if line.Decision != nil {
				decisions[line.Decision.ID] = *line.Decision
			}
		case rl.RecordKindAttempt:
			if line.Attempt != nil {
				attempts[line.Attempt.DecisionID] = *line.Attempt
			}
		case rl.RecordKindObservation:
			obs := line.Observation()
			if obs == nil {
				t.Fatalf("nil observation payload on line %+v", line)
			}
			if obs.ToolOrder < lastOrderByScope[obs.Scope] {
				t.Fatalf("observation tool order for %v = %d after %d", obs.Scope, obs.ToolOrder, lastOrderByScope[obs.Scope])
			}
			lastOrderByScope[obs.Scope] = obs.ToolOrder
			if obs.ToolName != "" {
				toolNames = append(toolNames, obs.ToolName)
				toolOrdersByScope[obs.Scope] = append(toolOrdersByScope[obs.Scope], obs.ToolOrder)
			}
		default:
			t.Fatalf("unexpected line kind %q", line.Kind)
		}
	}
	if len(decisions) != 4 || len(attempts) != 4 {
		t.Fatalf("parsed = (%d decisions, %d attempts), want 4 each", len(decisions), len(attempts))
	}
	for _, step := range steps {
		dec, ok := decisions[step.decisionID]
		if !ok || dec.PromptVersion != step.promptVersion || len(dec.InputEvents) != len(step.inputEvents) {
			t.Fatalf("decision %s mismatch: %+v", step.decisionID, dec)
		}
		att, ok := attempts[step.decisionID]
		if !ok || len(att.Messages) == 0 || att.Sampling == nil || att.Terminal != model.KindCompleted || att.Usage.TotalTokens != step.usage.TotalTokens {
			t.Fatalf("attempt %s mismatch: %+v", step.decisionID, att)
		}
	}
	wantTools := "tool_alpha,tool_beta,tool_gamma"
	if strings.Join(toolNames, ",") != wantTools {
		t.Fatalf("tool names = %v, want %s", toolNames, wantTools)
	}
	if got := toolOrdersByScope[mainAddr]; len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("mainAddr tool orders = %v, want [1 2]", got)
	}
	if got := toolOrdersByScope[workerAddr]; len(got) != 1 || got[0] != 1 {
		t.Fatalf("workerAddr tool orders = %v, want [1] (session-isolated)", got)
	}
}

// TestRLModuleReportsRecordingLossOnWriteFailure verifies sink errors stay visible in diagnostics and recover cleanly.
// - oversized records refused by max_record_bytes return ErrCaptureRefused and increment Losses
// - transient custom sink errors count as losses and stop incrementing after recovery
func TestRLModuleReportsRecordingLossOnWriteFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	captureDir := filepath.Join(t.TempDir(), "loss-capture")

	registry := plugin.NewRegistry()
	if err := registry.Register(rl.Module); err != nil {
		t.Fatalf("register rl module: %v", err)
	}
	addr := event.Address{AgentID: "main-agent", SessionID: "loss-session"}
	bundle, err := registry.Build(ctx, plugin.ModuleEnv{AgentID: addr.AgentID}, plugin.MountSpec{
		Name: "rl",
		With: map[string]any{
			"output_dir":       captureDir,
			"max_record_bytes": 64,
		},
	})
	if err != nil {
		t.Fatalf("build rl module: %v", err)
	}
	flow, err := plugin.NewFlow(bundle)
	if err != nil {
		_ = bundle.Close(ctx)
		t.Fatalf("compose rl flow: %v", err)
	}
	defer func() { _ = flow.Close(ctx) }()

	modelErr := flow.ModelObserve(ctx, plugin.ModelObservation{
		Address:    addr,
		AgentID:    addr.AgentID,
		DecisionID: "dec-loss-1",
		Model:      "loss-model",
		Response:   trpcmodel.Response{Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "still-ok"}}}},
		Usage:      trpcmodel.Usage{TotalTokens: 4},
		Terminal:   "completed",
		Timestamp:  time.Now().UTC(),
	})
	if !errors.Is(modelErr, rl.ErrCaptureRefused) {
		t.Fatalf("ModelObserve refusal err = %v, want ErrCaptureRefused", modelErr)
	}
	factErr := flow.Observe(ctx, plugin.FactObservation{
		Scope:      addr,
		AgentID:    addr.AgentID,
		SessionID:  addr.SessionID,
		DecisionID: "dec-loss-1",
		Record:     plugin.CommittedFact{ID: "evt-loss-1", Type: event.TypeAgentOutput, Timestamp: time.Now().UTC()},
	})
	if !errors.Is(factErr, rl.ErrCaptureRefused) {
		t.Fatalf("Observe refusal err = %v, want ErrCaptureRefused", factErr)
	}
	diag := rlReadDiagnostics(t, ctx, flow)
	if diag.Losses < 2 || diag.Written != 0 || diag.LastLoss == "" {
		t.Fatalf("diagnostics = %+v, want Losses>=2, Written=0 and non-empty LastLoss", diag)
	}

	injectErr := errors.New("temporary sink outage")
	customSink := &testSink{emitErr: injectErr}
	customBundle, err := rl.NewModuleWithSink(customSink).Build(ctx, plugin.ModuleEnv{AgentID: addr.AgentID}, nil)
	if err != nil {
		t.Fatalf("NewModuleWithSink Build: %v", err)
	}
	defer func() { _ = customBundle.Close(ctx) }()
	customFlow, err := plugin.NewFlow(customBundle)
	if err != nil {
		t.Fatalf("NewFlow custom: %v", err)
	}
	if err := customFlow.Observe(ctx, plugin.FactObservation{
		Scope:      addr,
		AgentID:    addr.AgentID,
		SessionID:  addr.SessionID,
		DecisionID: "dec-outage-1",
		Record:     plugin.CommittedFact{ID: "evt-outage-1", Type: event.TypeAgentOutput, Timestamp: time.Now().UTC()},
	}); !errors.Is(err, injectErr) {
		t.Fatalf("Observe during outage err = %v, want wrapped %v", err, injectErr)
	}
	customSink.mu.Lock()
	customSink.emitErr = nil
	customSink.mu.Unlock()
	if err := customFlow.Observe(ctx, plugin.FactObservation{
		Scope:      addr,
		AgentID:    addr.AgentID,
		SessionID:  addr.SessionID,
		DecisionID: "dec-outage-2",
		Record:     plugin.CommittedFact{ID: "evt-outage-2", Type: event.TypeAgentOutput, Timestamp: time.Now().UTC()},
	}); err != nil {
		t.Fatalf("Observe after recovery failed: %v", err)
	}
	customDiag := rlReadDiagnostics(t, ctx, customFlow)
	if customDiag.Losses == 0 || customDiag.Written != 2 {
		t.Fatalf("custom diagnostics = %+v, want Losses>0 and Written=2 after recovery", customDiag)
	}
}

func rlReadDiagnostics(t *testing.T, ctx context.Context, flow *plugin.Flow) rl.DiagnosticsSnapshot {
	t.Helper()
	report, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("read diagnostics: %v", err)
	}
	raw, ok := report[rl.ModuleName]
	if !ok {
		t.Fatalf("diagnostics map missing %q: %+v", rl.ModuleName, report)
	}
	snap, ok := raw.(rl.DiagnosticsSnapshot)
	if !ok {
		t.Fatalf("diagnostics type = %T, want rl.DiagnosticsSnapshot", raw)
	}
	return snap
}

func rlToolCall(id, name, args string) model.ToolCall {
	return model.ToolCall{
		ID:       id,
		Type:     "function",
		Function: model.FunctionDefinitionParam{Name: name, Arguments: []byte(args)},
	}
}

func rlToolFact(addr event.Address, decisionID event.DecisionID, promptVersion string, eventID event.EventID, seq int64, callID, toolName, sha string, ts time.Time) plugin.FactObservation {
	body, _ := json.Marshal(map[string]any{
		"message": map[string]any{
			"role":      model.RoleTool,
			"tool_id":   callID,
			"tool_name": toolName,
			"content":   toolName + "-result",
		},
		"call_id": callID,
	})
	return plugin.FactObservation{
		Scope:         addr,
		AgentID:       addr.AgentID,
		SessionID:     addr.SessionID,
		DecisionID:    decisionID,
		PromptVersion: promptVersion,
		Record: plugin.CommittedFact{
			ID:            eventID,
			Seq:           seq,
			Type:          event.TypeActionCommand,
			PayloadSHA256: sha,
			Body:          body,
			Timestamp:     ts,
		},
	}
}
