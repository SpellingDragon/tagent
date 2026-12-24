package rl_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/rl"
)

// TestRLDecodeModuleParamsRejectsSwapDirAndNegativeBounds checks parameter decoding and required output dir enforcement.
// - output_dir, capture_id, max_record_bytes and max_bytes decode cleanly
// - swap_dir, unknown keys, wrong types and negative bounds fail with ErrModuleParams
// - Build without output_dir and WorkDir fails with ErrModuleParams
func TestRLDecodeModuleParamsRejectsSwapDirAndNegativeBounds(t *testing.T) {
	valid, err := rl.DecodeModuleParams(map[string]any{
		"output_dir":       "/tmp/rl-out",
		"capture_id":       "cap-1",
		"max_record_bytes": 4096,
		"max_bytes":        1 << 20,
	})
	if err != nil {
		t.Fatalf("valid DecodeModuleParams failed: %v", err)
	}
	if valid.OutputDir != "/tmp/rl-out" || valid.CaptureID != "cap-1" || valid.MaxRecordBytes != 4096 || valid.MaxBytes != 1<<20 {
		t.Fatalf("decoded params = %+v, want expected values", valid)
	}
	invalid := []map[string]any{
		{"swap_dir": "/tmp/swap"},
		{"unknown": true},
		{"output_dir": 123},
		{"capture_id": 123},
		{"max_record_bytes": -1},
		{"max_bytes": -5},
		{"max_record_bytes": "100"},
	}
	for i, params := range invalid {
		if _, err := rl.DecodeModuleParams(params); !errors.Is(err, rl.ErrModuleParams) {
			t.Fatalf("case %d (%v): err = %v, want ErrModuleParams", i, params, err)
		}
	}
	if _, err := rl.Module.Build(context.Background(), plugin.ModuleEnv{AgentID: "bot"}, nil); !errors.Is(err, rl.ErrModuleParams) {
		t.Fatalf("Build without output_dir/WorkDir err = %v, want ErrModuleParams", err)
	}
}

// TestRLThreeHookStreamAndDirectoryPurity verifies the three-hook bundle emits aligned self-contained JSONL lines without seal, lock or generation files.
// - Build defaults to WorkDir/rl/<agent> and appends into attempts.jsonl
// - RequestHook, ModelObserver and FactObserver emit ParseLine-valid decision, attempt and observation lines
// - emitted records carry input events, sampling, tools, messages and model response
// - pre-existing dirty files in output_dir never block subsequent Build calls
// - output_dir holds no seal.json, capture.lock, gen- or snapshots artifacts
func TestRLThreeHookStreamAndDirectoryPurity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	workDir := t.TempDir()
	env := plugin.ModuleEnv{AgentID: "bot", WorkDir: workDir}
	bundle1, err := rl.Module.Build(ctx, env, nil)
	if err != nil {
		t.Fatalf("first rl Build failed: %v", err)
	}
	if len(bundle1.RequestHooks) != 1 || len(bundle1.ModelObservers) != 1 || len(bundle1.FactObservers) != 1 {
		_ = bundle1.Close(ctx)
		t.Fatalf("unexpected bundle hook counts: req=%d model=%d fact=%d", len(bundle1.RequestHooks), len(bundle1.ModelObservers), len(bundle1.FactObservers))
	}
	flow1, err := plugin.NewFlow(bundle1)
	if err != nil {
		_ = bundle1.Close(ctx)
		t.Fatalf("NewFlow: %v", err)
	}

	addr := event.Address{AgentID: "bot", SessionID: "chat-1"}
	temp := 0.3
	maxTokens := 128
	thinking := true
	effort := "high"
	decl := &trpctool.Declaration{
		Name:        "lookup",
		Description: "lookup fact",
		InputSchema: &trpctool.Schema{Type: "object"},
	}
	inEventsRaw, _ := json.Marshal([]event.EventID{"evt-in-1", "evt-in-2", "evt-in-1"})
	if _, _, err := flow1.Request(ctx, plugin.RequestPayload{
		Address:          addr,
		AgentID:          "bot",
		DecisionID:       "dec-1",
		Model:            "model-trio",
		Messages:         []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "hello world"}},
		DynamicSystem:    []string{"dynamic rule"},
		Tools:            []string{"lookup"},
		ToolDeclarations: []*trpctool.Declaration{decl},
		Sampling: trpcmodel.GenerationConfig{
			Temperature:     &temp,
			MaxTokens:       &maxTokens,
			ThinkingEnabled: &thinking,
			ReasoningEffort: &effort,
		},
		Meta: map[string]string{
			"prompt_version":         "pv-1",
			event.MetaKeyInputEvents: string(inEventsRaw),
		},
	}); err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	if err := flow1.ModelObserve(ctx, plugin.ModelObservation{
		Address:      addr,
		AgentID:      "bot",
		InvocationID: "inv-1",
		EpisodeID:    "ep-1",
		DecisionID:   "dec-1",
		AttemptID:    "att-1",
		Model:        "model-trio",
		ModelVersion: "model-trio-v1",
		Response: trpcmodel.Response{
			Model: "model-trio-v1",
			Choices: []trpcmodel.Choice{{
				Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "reply-1"},
			}},
		},
		Usage:     trpcmodel.Usage{PromptTokens: 12, CompletionTokens: 8, TotalTokens: 20},
		Terminal:  "completed",
		Latency:   15 * time.Millisecond,
		Timestamp: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("ModelObserve failed: %v", err)
	}
	if err := flow1.Observe(ctx, plugin.FactObservation{
		Scope:         addr,
		AgentID:       "bot",
		SessionID:     "chat-1",
		DecisionID:    "dec-1",
		PromptVersion: "pv-1",
		Record: plugin.CommittedFact{
			ID:            "fact-1",
			Seq:           3,
			Type:          event.TypeAgentOutput,
			PayloadSHA256: "deadbeef",
			Timestamp:     time.Now().UTC(),
		},
	}); err != nil {
		t.Fatalf("Observe failed: %v", err)
	}
	rawDiag, err := bundle1.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	diag := rawDiag.(rl.DiagnosticsSnapshot)
	if diag.Decisions != 1 || diag.Attempts != 1 || diag.Observations != 1 || diag.Written != 3 || diag.Losses != 0 {
		t.Fatalf("diagnostics = %+v, want 1 decision, 1 attempt, 1 observation, 3 written, 0 losses", diag)
	}
	if err := flow1.Close(ctx); err != nil {
		t.Fatalf("Close 1 failed: %v", err)
	}

	expectedDir := filepath.Join(workDir, "rl", "bot")
	streamPath := filepath.Join(expectedDir, rl.SinkRecordsFile)
	if err := os.WriteFile(filepath.Join(expectedDir, "stale.tmp"), []byte("residue"), 0o644); err != nil {
		t.Fatalf("seed stale file: %v", err)
	}
	bundle2, err := rl.Module.Build(ctx, env, nil)
	if err != nil {
		t.Fatalf("second rl Build with existing files failed: %v", err)
	}
	flow2, err := plugin.NewFlow(bundle2)
	if err != nil {
		_ = bundle2.Close(ctx)
		t.Fatalf("NewFlow 2: %v", err)
	}
	if err := flow2.ModelObserve(ctx, plugin.ModelObservation{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-2",
		Model:      "model-trio",
		Response: trpcmodel.Response{
			Choices: []trpcmodel.Choice{{
				Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "reply-2"},
			}},
		},
		Usage:     trpcmodel.Usage{TotalTokens: 5},
		Terminal:  "completed",
		Timestamp: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("ModelObserve 2 failed: %v", err)
	}
	if err := flow2.Close(ctx); err != nil {
		t.Fatalf("Close 2 failed: %v", err)
	}

	assertPureRLDirectory(t, expectedDir)
	lines := readParsedLines(t, streamPath)
	var decOne *rl.DecisionRecord
	var attOne *rl.AttemptRecord
	var obsOne *rl.ChainObservationRecord
	var decTwoSeen bool
	for _, line := range lines {
		switch line.Kind {
		case rl.RecordKindDecision:
			if line.Decision != nil && line.Decision.ID == "dec-1" {
				cp := *line.Decision
				decOne = &cp
			}
			if line.Decision != nil && line.Decision.ID == "dec-2" {
				decTwoSeen = true
			}
		case rl.RecordKindAttempt:
			if line.Attempt != nil && line.Attempt.DecisionID == "dec-1" {
				cp := *line.Attempt
				attOne = &cp
			}
		case rl.RecordKindObservation:
			if line.Observation() != nil && line.Observation().DecisionID == "dec-1" {
				cp := *line.Observation()
				obsOne = &cp
			}
		}
	}
	if decOne == nil || attOne == nil || obsOne == nil || !decTwoSeen {
		t.Fatalf("missing expected lines: dec1=%v att1=%v obs1=%v dec2=%v", decOne != nil, attOne != nil, obsOne != nil, decTwoSeen)
	}
	if len(decOne.InputEvents) != 2 || decOne.InputEvents[0] != "evt-in-1" || decOne.InputEvents[1] != "evt-in-2" {
		t.Fatalf("decOne.InputEvents = %v, want deduplicated [evt-in-1 evt-in-2]", decOne.InputEvents)
	}
	if attOne.Sampling == nil || attOne.Sampling.Temperature == nil || *attOne.Sampling.Temperature != 0.3 || attOne.Sampling.ThinkingEnabled == nil || !*attOne.Sampling.ThinkingEnabled || attOne.Sampling.ReasoningEffort == nil || *attOne.Sampling.ReasoningEffort != "high" || attOne.Sampling.MaxTokens == nil || *attOne.Sampling.MaxTokens != 128 {
		t.Fatalf("attOne.Sampling = %+v, want aligned sampling fields", attOne.Sampling)
	}
	if len(attOne.Tools) != 1 || attOne.Tools[0].Name != "lookup" || len(attOne.Tools[0].InputSchema) == 0 {
		t.Fatalf("attOne.Tools = %+v, want lookup with schema", attOne.Tools)
	}
	if len(attOne.Messages) != 2 || attOne.Messages[0].Content != "hello world" || attOne.Messages[1].Role != model.RoleSystem || attOne.Messages[1].Content != "dynamic rule" {
		t.Fatalf("attOne.Messages = %+v, want user message plus dynamic system message", attOne.Messages)
	}
	if attOne.Terminal != model.KindCompleted || attOne.Usage.TotalTokens != 20 || len(attOne.Response.Choices) != 1 || attOne.Response.Choices[0].Message.Content != "reply-1" {
		t.Fatalf("attOne response fields mismatch: %+v", attOne)
	}
	if obsOne.Scope != addr || obsOne.EventID != "fact-1" || obsOne.Seq != 3 || obsOne.Type != event.TypeAgentOutput || obsOne.PayloadSHA256 != "deadbeef" {
		t.Fatalf("obsOne = %+v, want aligned scope, event id, seq, type and sha256", obsOne)
	}
}

type testSink struct {
	mu      sync.Mutex
	lines   []rl.Line
	emitErr error
	closed  int
}

func (s *testSink) Emit(_ context.Context, line rl.Line) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.emitErr != nil {
		return s.emitErr
	}
	s.lines = append(s.lines, line)
	return nil
}

func (s *testSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed++
	return nil
}

// TestRLCancelledFramesAndCustomSinkLossAccounting checks cancelled frame persistence, bounded view eviction and open Sink injection with loss accounting.
// - empty cancelled observations discard their buffered view without emitting records
// - cancelled observations carrying partial responses still emit under WithoutCancel
// - NewModuleWithSink routes lines to custom sinks, rejects nil sinks, and counts emit failures and oversized records in Losses without panicking
// - buffering over 512 pending requests evicts only the oldest entries
func TestRLCancelledFramesAndCustomSinkLossAccounting(t *testing.T) {
	ctx := context.Background()
	if _, err := rl.NewModuleWithSink(nil).Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, nil); !errors.Is(err, rl.ErrModuleOpen) {
		t.Fatalf("NewModuleWithSink(nil) err = %v, want ErrModuleOpen", err)
	}

	sink := &testSink{}
	bundle, err := rl.NewModuleWithSink(sink).Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, map[string]any{"capture_id": "custom-cap"})
	if err != nil {
		t.Fatalf("NewModuleWithSink Build failed: %v", err)
	}
	flow, err := plugin.NewFlow(bundle)
	if err != nil {
		_ = bundle.Close(ctx)
		t.Fatalf("NewFlow: %v", err)
	}
	addr := event.Address{AgentID: "bot", SessionID: "chat-cancel"}
	if _, _, err := flow.Request(ctx, plugin.RequestPayload{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-empty-cancel",
		Model:      "model-x",
		Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "discard"}},
	}); err != nil {
		t.Fatalf("Request empty cancel: %v", err)
	}
	if err := flow.ModelObserve(ctx, plugin.ModelObservation{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-empty-cancel",
		Terminal:   "cancelled",
	}); err != nil {
		t.Fatalf("ModelObserve empty cancel: %v", err)
	}
	if _, _, err := flow.Request(ctx, plugin.RequestPayload{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-partial-cancel",
		Model:      "model-x",
		Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "keep-me"}},
	}); err != nil {
		t.Fatalf("Request partial cancel: %v", err)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := flow.ModelObserve(canceledCtx, plugin.ModelObservation{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-partial-cancel",
		Terminal:   "cancelled",
		Response: trpcmodel.Response{
			Choices: []trpcmodel.Choice{{
				Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "partial"},
			}},
		},
		Usage:     trpcmodel.Usage{TotalTokens: 2},
		Timestamp: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("ModelObserve partial cancel failed: %v", err)
	}
	for i := 0; i < 600; i++ {
		if _, _, err := flow.Request(ctx, plugin.RequestPayload{
			Address:    addr,
			AgentID:    "bot",
			DecisionID: event.DecisionID("dec-fifo-" + strconv.Itoa(i)),
			Model:      "model-fifo",
			Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "msg-" + strconv.Itoa(i)}},
		}); err != nil {
			t.Fatalf("Request fifo %d: %v", i, err)
		}
	}
	if err := flow.ModelObserve(ctx, plugin.ModelObservation{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-fifo-0",
		Terminal:   "completed",
		Usage:      trpcmodel.Usage{TotalTokens: 1},
	}); err != nil {
		t.Fatalf("ModelObserve fifo-0: %v", err)
	}
	if err := flow.ModelObserve(ctx, plugin.ModelObservation{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-fifo-599",
		Terminal:   "completed",
		Usage:      trpcmodel.Usage{TotalTokens: 1},
	}); err != nil {
		t.Fatalf("ModelObserve fifo-599: %v", err)
	}
	sink.mu.Lock()
	var sawPartial, fifo0HasMsg, fifo599HasMsg bool
	for _, line := range sink.lines {
		if line.Kind == rl.RecordKindAttempt && line.Attempt != nil {
			if line.Attempt.DecisionID == "dec-empty-cancel" {
				t.Fatalf("empty cancel emitted attempt line: %+v", line.Attempt)
			}
			if line.Attempt.DecisionID == "dec-partial-cancel" && len(line.Attempt.Messages) == 1 && line.Attempt.Messages[0].Content == "keep-me" {
				sawPartial = true
			}
			if line.Attempt.DecisionID == "dec-fifo-0" && len(line.Attempt.Messages) > 0 {
				fifo0HasMsg = true
			}
			if line.Attempt.DecisionID == "dec-fifo-599" && len(line.Attempt.Messages) == 1 && line.Attempt.Messages[0].Content == "msg-599" {
				fifo599HasMsg = true
			}
		}
	}
	sink.mu.Unlock()
	if !sawPartial || fifo0HasMsg || !fifo599HasMsg {
		t.Fatalf("state mismatch: sawPartial=%t fifo0HasMsg=%t fifo599HasMsg=%t", sawPartial, fifo0HasMsg, fifo599HasMsg)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("Close custom sink flow: %v", err)
	}
	if sink.closed != 1 {
		t.Fatalf("sink close count = %d, want 1", sink.closed)
	}

	failDir := t.TempDir()
	failBundle, err := rl.Module.Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, map[string]any{
		"output_dir":       failDir,
		"max_record_bytes": 32,
	})
	if err != nil {
		t.Fatalf("Build small max_record_bytes failed: %v", err)
	}
	defer func() { _ = failBundle.Close(ctx) }()
	failFlow, err := plugin.NewFlow(failBundle)
	if err != nil {
		t.Fatalf("NewFlow failBundle: %v", err)
	}
	obsErr := failFlow.Observe(ctx, plugin.FactObservation{
		Scope:      addr,
		AgentID:    "bot",
		SessionID:  "chat-cancel",
		DecisionID: "dec-too-big",
		Record:     plugin.CommittedFact{ID: "evt-big", Type: event.TypeAgentOutput, Timestamp: time.Now().UTC()},
	})
	if !errors.Is(obsErr, rl.ErrCaptureRefused) {
		t.Fatalf("oversized Observe err = %v, want ErrCaptureRefused", obsErr)
	}
	rawDiag, err := failBundle.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("Diagnostics failBundle: %v", err)
	}
	diag := rawDiag.(rl.DiagnosticsSnapshot)
	if diag.Losses == 0 || diag.LastLoss == "" {
		t.Fatalf("failBundle diagnostics = %+v, want non-zero Losses and LastLoss", diag)
	}
}

// TestRLFixedViewMultiReadToolOrderIsolationAndSharedOutputDir verifies non-destructive view reads, per-session tool ordering, and NewModule sharing.
// - fixedRequestView survives early fact observations and multiple model attempts for the same decision
// - toolOrder counters remain isolated per session address under concurrent observations
// - NewModule anchors relative output_dir paths, refuses conflicting parameters, and closes shared sinks on the last bundle
func TestRLFixedViewMultiReadToolOrderIsolationAndSharedOutputDir(t *testing.T) {
	ctx := context.Background()

	t.Run("fixed_view_persists_across_retries_and_out_of_order_observations", func(t *testing.T) {
		sink := &testSink{}
		bundle, err := rl.NewModuleWithSink(sink).Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, nil)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		defer func() { _ = bundle.Close(ctx) }()
		flow, err := plugin.NewFlow(bundle)
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		addr := event.Address{AgentID: "bot", SessionID: "sess-retry"}
		temp := 0.4
		inEventsRaw, _ := json.Marshal([]event.EventID{"evt-retry-in"})
		if _, _, err := flow.Request(ctx, plugin.RequestPayload{
			Address:          addr,
			AgentID:          "bot",
			DecisionID:       "dec-multi-read",
			Model:            "model-r",
			Messages:         []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "retry prompt"}},
			Tools:            []string{"lookup"},
			ToolDeclarations: []*trpctool.Declaration{{Name: "lookup", Description: "lookup"}},
			Sampling:         trpcmodel.GenerationConfig{Temperature: &temp},
			Meta:             map[string]string{"prompt_version": "pv-r", event.MetaKeyInputEvents: string(inEventsRaw)},
		}); err != nil {
			t.Fatalf("Request: %v", err)
		}
		if err := flow.Observe(ctx, plugin.FactObservation{
			Scope:      addr,
			AgentID:    "bot",
			SessionID:  addr.SessionID,
			DecisionID: "dec-multi-read",
			Record:     plugin.CommittedFact{ID: "evt-early-obs", Type: event.TypeActionCommand, Meta: map[string]string{"tool": "lookup"}, Timestamp: time.Now().UTC()},
		}); err != nil {
			t.Fatalf("Observe before ModelObserve: %v", err)
		}
		for _, attID := range []event.AttemptID{"att-1", "att-2"} {
			if err := flow.ModelObserve(ctx, plugin.ModelObservation{
				Address:    addr,
				AgentID:    "bot",
				DecisionID: "dec-multi-read",
				AttemptID:  attID,
				Model:      "model-r",
				Response:   trpcmodel.Response{Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: string(attID)}}}},
				Usage:      trpcmodel.Usage{TotalTokens: 3},
				Terminal:   "completed",
				Timestamp:  time.Now().UTC(),
			}); err != nil {
				t.Fatalf("ModelObserve %s: %v", attID, err)
			}
		}
		sink.mu.Lock()
		defer sink.mu.Unlock()
		attemptsSeen := 0
		for _, line := range sink.lines {
			if line.Kind == rl.RecordKindAttempt && line.Attempt != nil {
				attemptsSeen++
				if len(line.Attempt.Messages) != 1 || line.Attempt.Messages[0].Content != "retry prompt" ||
					len(line.Attempt.Tools) != 1 || line.Attempt.Sampling == nil || len(line.Attempt.InputEvents) != 1 {
					t.Fatalf("attempt %s lost fixedRequestView: %+v", line.Attempt.ID, line.Attempt)
				}
			}
		}
		if attemptsSeen != 2 {
			t.Fatalf("attemptsSeen = %d, want 2", attemptsSeen)
		}
	})

	t.Run("tool_order_is_isolated_per_session_under_concurrency", func(t *testing.T) {
		sink := &testSink{}
		bundle, err := rl.NewModuleWithSink(sink).Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, nil)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		defer func() { _ = bundle.Close(ctx) }()
		flow, err := plugin.NewFlow(bundle)
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		sessA := event.Address{AgentID: "bot", SessionID: "sess-a"}
		sessB := event.Address{AgentID: "bot", SessionID: "sess-b"}

		var wg sync.WaitGroup
		for _, sc := range []event.Address{sessA, sessB} {
			wg.Add(1)
			go func(addr event.Address) {
				defer wg.Done()
				for i := 0; i < 4; i++ {
					if err := flow.Observe(ctx, plugin.FactObservation{
						Scope:      addr,
						AgentID:    addr.AgentID,
						SessionID:  addr.SessionID,
						DecisionID: event.DecisionID("dec-" + string(addr.SessionID)),
						Record: plugin.CommittedFact{
							ID:        event.EventID(string(addr.SessionID) + "-" + strconv.Itoa(i)),
							Type:      event.TypeActionCommand,
							Meta:      map[string]string{"tool": "op"},
							Timestamp: time.Now().UTC(),
						},
					}); err != nil {
						t.Errorf("Observe %v #%d: %v", addr, i, err)
					}
				}
			}(sc)
		}
		wg.Wait()

		sink.mu.Lock()
		defer sink.mu.Unlock()
		ordersByScope := map[event.Address][]int{}
		for _, line := range sink.lines {
			if line.Kind == rl.RecordKindObservation && line.Observation() != nil {
				obs := line.Observation()
				ordersByScope[obs.Scope] = append(ordersByScope[obs.Scope], obs.ToolOrder)
			}
		}
		for _, sc := range []event.Address{sessA, sessB} {
			got := ordersByScope[sc]
			if len(got) != 4 || got[0] != 1 || got[1] != 2 || got[2] != 3 || got[3] != 4 {
				t.Fatalf("scope %v tool orders = %v, want [1 2 3 4]", sc, got)
			}
		}
	})

	t.Run("new_module_shares_anchored_output_dir_detects_conflicts_and_refcounts_close", func(t *testing.T) {
		workDir := t.TempDir()
		mod := rl.NewModule()
		if mod.Name() != rl.ModuleName {
			t.Fatalf("Name() = %q, want %q", mod.Name(), rl.ModuleName)
		}
		b1, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "alpha", WorkDir: workDir}, map[string]any{
			"output_dir":       "shared/capture",
			"max_record_bytes": 8192,
		})
		if err != nil {
			t.Fatalf("Build alpha: %v", err)
		}
		b2, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "beta", WorkDir: workDir}, map[string]any{
			"output_dir":       filepath.Join(workDir, "shared", "capture"),
			"max_record_bytes": 8192,
		})
		if err != nil {
			_ = b1.Close(ctx)
			t.Fatalf("Build beta same dir: %v", err)
		}
		if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "gamma", WorkDir: workDir}, map[string]any{
			"output_dir":       "shared/capture",
			"max_record_bytes": 4096,
		}); !errors.Is(err, rl.ErrModuleParams) {
			t.Fatalf("conflicting params err = %v, want ErrModuleParams", err)
		}

		f1, err := plugin.NewFlow(b1)
		if err != nil {
			t.Fatalf("NewFlow b1: %v", err)
		}
		f2, err := plugin.NewFlow(b2)
		if err != nil {
			t.Fatalf("NewFlow b2: %v", err)
		}
		if err := f1.ModelObserve(ctx, plugin.ModelObservation{
			Address:    event.Address{AgentID: "alpha", SessionID: "s1"},
			AgentID:    "alpha",
			DecisionID: "dec-alpha",
			Model:      "m1",
			Response:   trpcmodel.Response{Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "a"}}}},
			Usage:      trpcmodel.Usage{TotalTokens: 1},
			Terminal:   "completed",
			Timestamp:  time.Now().UTC(),
		}); err != nil {
			t.Fatalf("f1 ModelObserve: %v", err)
		}
		if err := f1.Close(ctx); err != nil {
			t.Fatalf("f1 Close: %v", err)
		}
		if err := b1.Close(ctx); err != nil {
			t.Fatalf("b1 duplicate Close: %v", err)
		}
		if err := f2.ModelObserve(ctx, plugin.ModelObservation{
			Address:    event.Address{AgentID: "beta", SessionID: "s2"},
			AgentID:    "beta",
			DecisionID: "dec-beta",
			Model:      "m2",
			Response:   trpcmodel.Response{Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "b"}}}},
			Usage:      trpcmodel.Usage{TotalTokens: 2},
			Terminal:   "completed",
			Timestamp:  time.Now().UTC(),
		}); err != nil {
			t.Fatalf("f2 ModelObserve after f1 Close failed: %v", err)
		}
		if err := f2.Close(ctx); err != nil {
			t.Fatalf("f2 Close: %v", err)
		}

		streamPath := filepath.Join(workDir, "shared", "capture", rl.SinkRecordsFile)
		lines := readParsedLines(t, streamPath)
		var sawAlpha, sawBeta bool
		for _, line := range lines {
			if line.Kind == rl.RecordKindAttempt && line.Attempt != nil {
				if line.Attempt.DecisionID == "dec-alpha" {
					sawAlpha = true
				}
				if line.Attempt.DecisionID == "dec-beta" {
					sawBeta = true
				}
			}
		}
		if !sawAlpha || !sawBeta {
			t.Fatalf("shared attempts.jsonl missing entries: alpha=%t beta=%t", sawAlpha, sawBeta)
		}
	})
}

func TestRLFixedViewCapToolOrderScopeFallbackEvictionAndCloseReset(t *testing.T) {
	ctx := context.Background()

	t.Run("fixed_view_evicts_at_exact_512_bound", func(t *testing.T) {
		sink := &testSink{}
		bundle, err := rl.NewModuleWithSink(sink).Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, nil)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		defer func() { _ = bundle.Close(ctx) }()
		flow, err := plugin.NewFlow(bundle)
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		addr := event.Address{AgentID: "bot", SessionID: "sess-cap-512"}
		for i := 0; i < 513; i++ {
			id := event.DecisionID("dec-cap-" + strconv.Itoa(i))
			if _, _, err := flow.Request(ctx, plugin.RequestPayload{
				Address:    addr,
				AgentID:    "bot",
				DecisionID: id,
				Model:      "model-cap",
				Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "msg-" + strconv.Itoa(i)}},
			}); err != nil {
				t.Fatalf("Request %d: %v", i, err)
			}
		}
		for _, id := range []event.DecisionID{"dec-cap-0", "dec-cap-1"} {
			if err := flow.ModelObserve(ctx, plugin.ModelObservation{
				Address:    addr,
				AgentID:    "bot",
				DecisionID: id,
				Terminal:   "completed",
				Usage:      trpcmodel.Usage{TotalTokens: 1},
			}); err != nil {
				t.Fatalf("ModelObserve %s: %v", id, err)
			}
		}
		sink.mu.Lock()
		defer sink.mu.Unlock()
		var got0, got1 *rl.AttemptRecord
		for _, line := range sink.lines {
			if line.Kind == rl.RecordKindAttempt && line.Attempt != nil {
				if line.Attempt.DecisionID == "dec-cap-0" {
					cp := *line.Attempt
					got0 = &cp
				}
				if line.Attempt.DecisionID == "dec-cap-1" {
					cp := *line.Attempt
					got1 = &cp
				}
			}
		}
		if got0 == nil || got1 == nil {
			t.Fatalf("missing attempts: got0=%v got1=%v", got0 != nil, got1 != nil)
		}
		if len(got0.Messages) != 0 {
			t.Fatalf("dec-cap-0 should be evicted at 512 bound, got messages %+v", got0.Messages)
		}
		if len(got1.Messages) != 1 || got1.Messages[0].Content != "msg-1" {
			t.Fatalf("dec-cap-1 should remain buffered at 512 bound, got messages %+v", got1.Messages)
		}
	})

	t.Run("tool_order_preserves_scope_agent_and_falls_back_when_empty", func(t *testing.T) {
		sink := &testSink{}
		bundle, err := rl.NewModuleWithSink(sink).Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, nil)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		defer func() { _ = bundle.Close(ctx) }()
		flow, err := plugin.NewFlow(bundle)
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
		observations := []plugin.FactObservation{
			{
				Scope:      event.Address{AgentID: "agent-a", SessionID: "shared-sess"},
				AgentID:    "",
				SessionID:  "shared-sess",
				DecisionID: "dec-scope-a",
				Record:     plugin.CommittedFact{ID: "ev-scope-a", Type: event.TypeActionCommand, Meta: map[string]string{"tool": "op"}, Timestamp: now},
			},
			{
				Scope:      event.Address{AgentID: "agent-b", SessionID: "shared-sess"},
				AgentID:    "",
				SessionID:  "shared-sess",
				DecisionID: "dec-scope-b",
				Record:     plugin.CommittedFact{ID: "ev-scope-b", Type: event.TypeActionCommand, Meta: map[string]string{"tool": "op"}, Timestamp: now},
			},
			{
				Scope:      event.Address{SessionID: "fallback-sess"},
				AgentID:    "agent-c",
				SessionID:  "fallback-sess",
				DecisionID: "dec-fallback-c",
				Record:     plugin.CommittedFact{ID: "ev-fallback-c", Type: event.TypeActionCommand, Meta: map[string]string{"tool": "op"}, Timestamp: now},
			},
			{
				Scope:      event.Address{SessionID: "fallback-sess"},
				AgentID:    "agent-d",
				SessionID:  "fallback-sess",
				DecisionID: "dec-fallback-d",
				Record:     plugin.CommittedFact{ID: "ev-fallback-d", Type: event.TypeActionCommand, Meta: map[string]string{"tool": "op"}, Timestamp: now},
			},
		}
		for _, obs := range observations {
			if err := flow.Observe(ctx, obs); err != nil {
				t.Fatalf("Observe %s: %v", obs.Record.ID, err)
			}
		}
		sink.mu.Lock()
		defer sink.mu.Unlock()
		orderByEvent := map[event.EventID]int{}
		for _, line := range sink.lines {
			if line.Kind == rl.RecordKindObservation && line.Observation() != nil {
				orderByEvent[line.Observation().EventID] = line.Observation().ToolOrder
			}
		}
		for _, id := range []event.EventID{"ev-scope-a", "ev-scope-b", "ev-fallback-c", "ev-fallback-d"} {
			if got := orderByEvent[id]; got != 1 {
				t.Fatalf("event %s ToolOrder = %d, want 1", id, got)
			}
		}
	})

	t.Run("tool_order_fifo_evicts_oldest_session_at_4096_bound", func(t *testing.T) {
		sink := &testSink{}
		bundle, err := rl.NewModuleWithSink(sink).Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, nil)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		defer func() { _ = bundle.Close(ctx) }()
		flow, err := plugin.NewFlow(bundle)
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		now := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
		for i := 0; i < 4097; i++ {
			sess := event.SessionID("s-" + strconv.Itoa(i))
			if err := flow.Observe(ctx, plugin.FactObservation{
				Scope:      event.Address{AgentID: "bot", SessionID: sess},
				AgentID:    "bot",
				SessionID:  sess,
				DecisionID: "dec-shared",
				Record: plugin.CommittedFact{
					ID:        event.EventID("ev-" + strconv.Itoa(i)),
					Type:      event.TypeActionCommand,
					Meta:      map[string]string{"tool": "op"},
					Timestamp: now,
				},
			}); err != nil {
				t.Fatalf("Observe %d: %v", i, err)
			}
		}
		rechecks := []struct {
			sess      event.SessionID
			eventID   event.EventID
			wantOrder int
		}{
			{sess: "s-1", eventID: "ev-recheck-1", wantOrder: 2},
			{sess: "s-0", eventID: "ev-recheck-0", wantOrder: 1},
		}
		for _, tc := range rechecks {
			if err := flow.Observe(ctx, plugin.FactObservation{
				Scope:      event.Address{AgentID: "bot", SessionID: tc.sess},
				AgentID:    "bot",
				SessionID:  tc.sess,
				DecisionID: "dec-shared",
				Record: plugin.CommittedFact{
					ID:        tc.eventID,
					Type:      event.TypeActionCommand,
					Meta:      map[string]string{"tool": "op"},
					Timestamp: now,
				},
			}); err != nil {
				t.Fatalf("recheck Observe %s: %v", tc.eventID, err)
			}
		}
		sink.mu.Lock()
		defer sink.mu.Unlock()
		gotOrder := map[event.EventID]int{}
		for _, line := range sink.lines {
			if line.Kind == rl.RecordKindObservation && line.Observation() != nil {
				id := line.Observation().EventID
				if id == "ev-recheck-0" || id == "ev-recheck-1" {
					gotOrder[id] = line.Observation().ToolOrder
				}
			}
		}
		for _, tc := range rechecks {
			if got := gotOrder[tc.eventID]; got != tc.wantOrder {
				t.Fatalf("%s ToolOrder = %d, want %d", tc.eventID, got, tc.wantOrder)
			}
		}
	})

	t.Run("close_clears_tool_order_state", func(t *testing.T) {
		sink := &testSink{}
		bundle, err := rl.NewModuleWithSink(sink).Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, nil)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		obsHook := bundle.FactObservers[0]
		addr := event.Address{AgentID: "bot", SessionID: "sess-close-reset"}
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

		if err := obsHook(ctx, plugin.FactObservation{
			Scope:      addr,
			AgentID:    "bot",
			SessionID:  addr.SessionID,
			DecisionID: "dec-before-close",
			Record:     plugin.CommittedFact{ID: "ev-before-close", Type: event.TypeActionCommand, Meta: map[string]string{"tool": "op"}, Timestamp: now},
		}); err != nil {
			t.Fatalf("Observe before close: %v", err)
		}
		if err := bundle.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := obsHook(ctx, plugin.FactObservation{
			Scope:      addr,
			AgentID:    "bot",
			SessionID:  addr.SessionID,
			DecisionID: "dec-after-close",
			Record:     plugin.CommittedFact{ID: "ev-after-close", Type: event.TypeActionCommand, Meta: map[string]string{"tool": "op"}, Timestamp: now},
		}); err != nil {
			t.Fatalf("Observe after close: %v", err)
		}
		sink.mu.Lock()
		defer sink.mu.Unlock()
		gotOrder := map[event.EventID]int{}
		for _, line := range sink.lines {
			if line.Kind == rl.RecordKindObservation && line.Observation() != nil {
				gotOrder[line.Observation().EventID] = line.Observation().ToolOrder
			}
		}
		if gotOrder["ev-before-close"] != 1 || gotOrder["ev-after-close"] != 1 {
			t.Fatalf("tool orders across close = %v, want before=1 and after=1", gotOrder)
		}
	})
}

func assertPureRLDirectory(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		base := d.Name()
		if base == "seal.json" || base == "capture.lock" || base == "snapshots" || strings.HasPrefix(base, "gen-") {
			t.Fatalf("retired RL artifact created at %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(%s): %v", dir, err)
	}
}

func readParsedLines(t *testing.T, path string) []rl.Line {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var out []rl.Line
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		line, err := rl.ParseLine([]byte(raw))
		if err != nil {
			t.Fatalf("ParseLine(%s): %v", raw, err)
		}
		out = append(out, line)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return out
}
