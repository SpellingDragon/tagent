package rl_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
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

// TestRLDecisionAlignedCaptureAttemptRecordAndPriorSeal pins per-agent dir, aligned snapshots, attempts, persistence, and restart seals.
func TestRLDecisionAlignedCaptureAttemptRecordAndPriorSeal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	workDir := t.TempDir()
	env := plugin.ModuleEnv{AgentID: "bot", WorkDir: workDir}
	bundle1, err := rl.Module.Build(ctx, env, nil)
	if err != nil {
		t.Fatalf("first rl Build failed: %v", err)
	}
	if len(bundle1.ModelObservers) != 1 {
		_ = bundle1.Close(ctx)
		t.Fatalf("rl ModelObservers = %d, want 1", len(bundle1.ModelObservers))
	}
	flow1, err := plugin.NewFlow(bundle1)
	if err != nil {
		_ = bundle1.Close(ctx)
		t.Fatalf("NewFlow: %v", err)
	}

	addr := event.Address{AgentID: "bot", SessionID: "chat-1"}
	tempVal := 0.25
	decl := &trpctool.Declaration{Name: "lookup", Description: "lookup fact"}
	if _, _, err := flow1.Request(ctx, plugin.RequestPayload{
		Address:          addr,
		AgentID:          "bot",
		DecisionID:       "dec-canceled-1",
		Model:            "model-trio",
		Messages:         []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "canceled-turn-payload"}},
		Tools:            []string{"lookup"},
		ToolDeclarations: []*trpctool.Declaration{decl},
		Sampling:         trpcmodel.GenerationConfig{Temperature: &tempVal},
		Meta:             map[string]string{"prompt_version": "pv-1"},
	}); err != nil {
		t.Fatalf("request 1 failed: %v", err)
	}
	if err := flow1.ModelObserve(ctx, plugin.ModelObservation{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-canceled-1",
		Model:      "model-trio",
		Terminal:   "cancelled",
		Error:      "aborted before completion",
		Timestamp:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("model observe 1 failed: %v", err)
	}

	if _, _, err := flow1.Request(ctx, plugin.RequestPayload{
		Address:          addr,
		AgentID:          "bot",
		DecisionID:       "dec-normal-2",
		Model:            "model-trio",
		Messages:         []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "normal-turn-payload"}},
		Tools:            []string{"lookup"},
		ToolDeclarations: []*trpctool.Declaration{decl},
		Sampling:         trpcmodel.GenerationConfig{Temperature: &tempVal},
		Meta:             map[string]string{"prompt_version": "pv-1"},
	}); err != nil {
		t.Fatalf("request 2 failed: %v", err)
	}
	if err := flow1.ModelObserve(ctx, plugin.ModelObservation{
		Address:      addr,
		AgentID:      "bot",
		EpisodeID:    "ep-1",
		DecisionID:   "dec-normal-2",
		AttemptID:    "att-normal-2",
		Model:        "model-trio",
		ModelVersion: "model-trio-v1",
		Response: trpcmodel.Response{
			Model: "model-trio-v1",
			Choices: []trpcmodel.Choice{{
				Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "normal-turn-reply"},
			}},
		},
		Usage:     trpcmodel.Usage{PromptTokens: 14, CompletionTokens: 9, TotalTokens: 23},
		Terminal:  "completed",
		Timestamp: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("model observe 2 failed: %v", err)
	}
	if err := flow1.Observe(ctx, plugin.FactObservation{
		Scope:         addr,
		AgentID:       "bot",
		SessionID:     "chat-1",
		DecisionID:    "dec-normal-2",
		PromptVersion: "pv-1",
		Record: plugin.CommittedFact{
			ID:        "fact-normal-2",
			Type:      event.TypeAgentOutput,
			Timestamp: time.Now().UTC(),
		},
	}); err != nil {
		t.Fatalf("fact observe 2 failed: %v", err)
	}
	if err := flow1.Close(ctx); err != nil {
		t.Fatalf("first flow Close failed: %v", err)
	}

	expectedDir := filepath.Join(workDir, "rl", "bot")
	gen1Dir := filepath.Join(expectedDir, "gen-000001")
	if _, err := os.Stat(filepath.Join(gen1Dir, rl.SinkRecordsFile)); err != nil {
		t.Fatalf("expected generation 1 per-agent records at %s: %v", gen1Dir, err)
	}

	bundle2, err := rl.Module.Build(ctx, env, nil)
	if err != nil {
		t.Fatalf("second rl Build after Close failed: %v", err)
	}
	flow2, err := plugin.NewFlow(bundle2)
	if err != nil {
		_ = bundle2.Close(ctx)
		t.Fatalf("second NewFlow: %v", err)
	}
	if _, _, err := flow2.Request(ctx, plugin.RequestPayload{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-restart-3",
		Model:      "model-trio",
		Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "restart-turn-payload"}},
	}); err != nil {
		t.Fatalf("request 3 failed: %v", err)
	}
	if err := flow2.ModelObserve(ctx, plugin.ModelObservation{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-restart-3",
		Model:      "model-trio",
		Response: trpcmodel.Response{
			Model: "model-trio",
			Choices: []trpcmodel.Choice{{
				Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "restart-turn-reply"},
			}},
		},
		Usage:     trpcmodel.Usage{PromptTokens: 4, CompletionTokens: 3, TotalTokens: 7},
		Terminal:  "completed",
		Timestamp: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("model observe 3 failed: %v", err)
	}
	if err := flow2.Close(ctx); err != nil {
		t.Fatalf("second flow Close failed: %v", err)
	}

	gen2Dir := filepath.Join(expectedDir, "gen-000002")
	manifest1, err := rl.ReadCaptureSeal(gen1Dir)
	if err != nil {
		t.Fatalf("ReadCaptureSeal gen1: %v", err)
	}
	if !manifest1.Sealed || manifest1.Partial {
		t.Fatalf("gen1 manifest = %+v, want sealed non-partial", manifest1)
	}
	manifest, err := rl.ReadCaptureSeal(gen2Dir)
	if err != nil {
		t.Fatalf("ReadCaptureSeal gen2 after restart: %v", err)
	}
	if !manifest.Sealed || manifest.Partial {
		t.Fatalf("gen2 manifest after restart = %+v, want sealed non-partial", manifest)
	}

	f, err := os.Open(filepath.Join(gen1Dir, rl.SinkRecordsFile))
	if err != nil {
		t.Fatalf("open gen1 records file: %v", err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var (
		decisions = map[event.DecisionID]int{}
		snapByDec = map[event.DecisionID]rl.SnapshotRef{}
		normalAtt *rl.AttemptRecord
		gen1Lines int64
	)
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		gen1Lines++
		var line rl.Line
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("unmarshal line: %v", err)
		}
		switch line.Kind {
		case rl.RecordKindDecision:
			if line.Decision != nil {
				decisions[line.Decision.ID]++
				if line.Decision.ModelView.Snapshot.SnapshotID != "" {
					snapByDec[line.Decision.ID] = line.Decision.ModelView.Snapshot
				}
			}
		case rl.RecordKindAttempt:
			if line.Attempt != nil && line.Attempt.DecisionID == "dec-normal-2" {
				cp := *line.Attempt
				normalAtt = &cp
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan records file: %v", err)
	}
	if decisions["dec-normal-2"] != 1 {
		t.Fatalf("decision record count for dec-normal-2 = %d, want 1", decisions["dec-normal-2"])
	}
	if normalAtt == nil || normalAtt.Terminal != model.KindCompleted || normalAtt.Usage.TotalTokens != 23 {
		t.Fatalf("normal AttemptRecord = %+v, want completed with TotalTokens=23", normalAtt)
	}
	snapRef := snapByDec["dec-normal-2"]
	if snapRef.SnapshotID == "" {
		t.Fatalf("missing snapshot ref for dec-normal-2")
	}

	var jsonFiles []string
	_ = filepath.WalkDir(filepath.Join(gen1Dir, "snapshots"), func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".json") {
			jsonFiles = append(jsonFiles, path)
		}
		return nil
	})
	if len(jsonFiles) == 0 {
		t.Fatalf("no persisted snapshot json files under %s", filepath.Join(gen1Dir, "snapshots"))
	}
	matched := false
	for _, snapPath := range jsonFiles {
		raw, readErr := os.ReadFile(snapPath)
		if readErr != nil || rl.VerifySnapshot(snapRef, raw) != nil {
			continue
		}
		var snap rl.RequestSnapshot
		if json.Unmarshal(raw, &snap) != nil {
			continue
		}
		if len(snap.Messages) > 0 && strings.Contains(snap.Messages[0].Content, "normal-turn-payload") && len(snap.ToolSchemas) == 1 && strings.Contains(string(snap.Parameters), "0.25") {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("snapshot for dec-normal-2 missing aligned payload, tool schema, or sampling params")
	}
	var fileRecords int64
	for _, entry := range manifest1.Files {
		if entry.Name == rl.SinkRecordsFile {
			fileRecords = entry.Records
		}
	}
	if fileRecords != gen1Lines {
		t.Fatalf("gen1 seal records count = %d, want %d lines", fileRecords, gen1Lines)
	}
	if manifest1.Records != gen1Lines {
		t.Fatalf("gen1 manifest.Records = %d, want %d lines", manifest1.Records, gen1Lines)
	}
}

// TestRLRefusesConcurrentDirLockAndUnsealedResidue verifies exclusive directory locking and refusal of unsealed or tampered prior capture state.
func TestRLRefusesConcurrentDirLockAndUnsealedResidue(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	env := plugin.ModuleEnv{AgentID: "bot", WorkDir: dir}
	outDir := filepath.Join(dir, "shared-rl")
	first, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": outDir})
	if err != nil {
		t.Fatalf("first Build failed: %v", err)
	}
	defer func() { _ = first.Close(ctx) }()

	if _, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": outDir}); !errors.Is(err, rl.ErrModuleOpen) {
		t.Fatalf("concurrent rl Build error = %v, want ErrModuleOpen", err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	reopened, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": outDir})
	if err != nil {
		t.Fatalf("reopen Build after Close failed: %v", err)
	}
	if err := reopened.Close(ctx); err != nil {
		t.Fatalf("reopen Close failed: %v", err)
	}

	unsealedDir := filepath.Join(dir, "unsealed-rl")
	if err := os.MkdirAll(unsealedDir, 0o755); err != nil {
		t.Fatalf("mkdir unsealedDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(unsealedDir, rl.SinkRecordsFile), []byte(`{"kind":"decision"}`+"\n"), 0o600); err != nil {
		t.Fatalf("seed unsealed attempts.jsonl: %v", err)
	}
	if _, err := rl.NewFileCaptureWriter(unsealedDir, 4); !errors.Is(err, rl.ErrWriterPriorSeal) {
		t.Fatalf("NewFileCaptureWriter on unsealed residue = %v, want ErrWriterPriorSeal", err)
	}
	isolatedBundle, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": unsealedDir})
	if err != nil {
		t.Fatalf("Module.Build on root with flat unsealed residue should open fresh generation: %v", err)
	}
	if err := isolatedBundle.Close(ctx); err != nil {
		t.Fatalf("close isolated bundle: %v", err)
	}

	crashDir := filepath.Join(dir, "crash-after-seal")
	sealedBundle, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": crashDir})
	if err != nil {
		t.Fatalf("initial sealed Build failed: %v", err)
	}
	sealedFlow, err := plugin.NewFlow(sealedBundle)
	if err != nil {
		_ = sealedBundle.Close(ctx)
		t.Fatalf("NewFlow sealedBundle: %v", err)
	}
	if err := sealedFlow.ModelObserve(ctx, plugin.ModelObservation{
		Address:    event.Address{AgentID: "bot", SessionID: "chat-1"},
		AgentID:    "bot",
		DecisionID: "dec-sealed-1",
		Model:      "model-trio",
		Terminal:   "completed",
		Usage:      trpcmodel.Usage{TotalTokens: 3},
		Timestamp:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("ModelObserve sealed-1: %v", err)
	}
	if err := sealedFlow.Close(ctx); err != nil {
		t.Fatalf("close sealedBundle: %v", err)
	}
	crashGen1 := filepath.Join(crashDir, "gen-000001")
	crashedWriter, err := rl.NewFileCaptureWriter(crashGen1, 4)
	if err != nil {
		t.Fatalf("second NewFileCaptureWriter failed: %v", err)
	}
	if err := crashedWriter.Append(rl.SinkRecordsFile, []byte(`{"kind":"decision","crashed":true}`)); err != nil {
		_ = crashedWriter.Close()
		t.Fatalf("append crashed line: %v", err)
	}
	if err := crashedWriter.Close(); err != nil {
		t.Fatalf("release lock without sealing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(crashGen1, rl.SealFileName)); err != nil {
		t.Fatalf("prior seal.json missing after unsealed crash: %v", err)
	}
	if _, err := rl.NewFileCaptureWriter(crashGen1, 4); !errors.Is(err, rl.ErrWriterPriorSeal) {
		t.Fatalf("third NewFileCaptureWriter after crash residue = %v, want ErrWriterPriorSeal", err)
	}
	nextGenBundle, err := rl.Module.Build(ctx, env, map[string]any{"output_dir": crashDir})
	if err != nil {
		t.Fatalf("third Module.Build after crash residue should open next generation: %v", err)
	}
	if err := nextGenBundle.Close(ctx); err != nil {
		t.Fatalf("close next generation bundle: %v", err)
	}
	if _, err := os.Stat(filepath.Join(crashDir, "gen-000002", rl.SealFileName)); err != nil {
		t.Fatalf("expected sealed gen-000002 after restart: %v", err)
	}
}

// TestRLCancelledResponseFrameStillPersistsAndClearsFixedView verifies cancelled turns carrying response data persist under WithoutCancel without spurious errors.
func TestRLCancelledResponseFrameStillPersistsAndClearsFixedView(t *testing.T) {
	ctx := context.Background()
	outDir := filepath.Join(t.TempDir(), "cancelled-frame")
	bundle, err := rl.Module.Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, map[string]any{"output_dir": outDir})
	if err != nil {
		t.Fatalf("Build failed: %v", err)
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
		DecisionID: "dec-cancel-with-resp",
		Model:      "model-trio",
		Messages:   []trpcmodel.Message{{Role: trpcmodel.RoleUser, Content: "partial-cancel-payload"}},
	}); err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := flow.ModelObserve(canceledCtx, plugin.ModelObservation{
		Address:    addr,
		AgentID:    "bot",
		DecisionID: "dec-cancel-with-resp",
		Model:      "model-trio",
		Terminal:   "cancelled",
		Response: trpcmodel.Response{
			Model: "model-trio-v1",
			Choices: []trpcmodel.Choice{{
				Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "partial"},
			}},
		},
		Usage:     trpcmodel.Usage{TotalTokens: 2},
		Timestamp: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("ModelObserve with cancelled ctx and response failed: %v", err)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(outDir, "gen-000001", rl.SinkRecordsFile))
	if err != nil {
		t.Fatalf("read records: %v", err)
	}
	if !strings.Contains(string(data), "dec-cancel-with-resp") {
		t.Fatalf("cancelled frame with response missing from %s:\n%s", rl.SinkRecordsFile, string(data))
	}
}
