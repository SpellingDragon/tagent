// 契约: docs/wiki/platform/resource-ownership.md#overview
package assembly

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

func TestDomainSubsystemsOwnRuntimeStateWithoutClosureBags(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	decl := &config.Declaration{
		Entry:  "agent-c2",
		Agents: []config.AgentSpec{{ID: "agent-c2", Model: "model-c2", ContextWindow: 4096}},
	}
	natives := map[event.AgentID]NativeAgent{
		"agent-c2": {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("ok-c2")}},
	}
	run, err := Assemble(ctx, decl, natives,
		WithStorage(ledger.StorageConfig{Type: ledger.StorageMemory}),
		WithGovernance(snapshotTestGovernance{}),
	)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}
	turn, err := run.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-c2-pos",
		Address:       event.Address{AgentID: "agent-c2", SessionID: "session-c2-pos"},
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "ping"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("Invoke terminal = %q, want completed", turn.Terminal)
	}
	if _, err := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	repo := repoRootFromAssemblyTest(t)
	var violations []string
	for _, subpkg := range []string{"runtime/compress", "runtime/delivery", "runtime/checkpoint"} {
		dir := filepath.Join(repo, subpkg)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		fset := token.NewFileSet()
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			full := filepath.Join(dir, entry.Name())
			parsed, err := parser.ParseFile(fset, full, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", full, err)
			}
			for _, declNode := range parsed.Decls {
				fn, ok := declNode.(*ast.FuncDecl)
				if !ok || !fn.Name.IsExported() || fn.Type.Params == nil {
					continue
				}
				funcParamCount := 0
				for _, field := range fn.Type.Params.List {
					if _, isFunc := field.Type.(*ast.FuncType); isFunc {
						if len(field.Names) == 0 {
							funcParamCount++
						} else {
							funcParamCount += len(field.Names)
						}
					}
				}
				if funcParamCount >= 4 {
					violations = append(violations, fmt.Sprintf("%s.%s(%d closure params)", subpkg, fn.Name.Name, funcParamCount))
				}
			}
		}
	}
	if len(violations) > 0 {
		t.Fatalf("exported domain functions still carry >=4 closure callback parameters: %v", violations)
	}
}

func TestSubsystemStateHostRefusesCorruptRecoveryWithoutLeakingSlot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	root := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier failed: %v", err)
	}
	corruptBody, err := memory.BodyFromEvent(event.Event{
		Key:       "checkpoint:c2:corrupt",
		Type:      event.TypeCheckpoint,
		Timestamp: time.UnixMilli(1),
		Message:   model.Message{Content: "{corrupt-checkpoint-slice"},
	}, "text/plain", "keep")
	if err != nil {
		t.Fatalf("BodyFromEvent failed: %v", err)
	}
	encoded, err := corruptBody.Encode()
	if err != nil {
		t.Fatalf("Encode failed: %v", err)
	}
	if err := tier.Segments.StoreEvent(ctx, ledger.SegmentRecord{
		PartitionID: 0,
		WindowTS:    1,
		Seq:         1,
		EventKey:    "checkpoint:c2:corrupt",
		EventTime:   1,
		Body:        encoded,
	}.WithChain(event.TypeCheckpoint, "")); err != nil {
		t.Fatalf("StoreEvent failed: %v", err)
	}
	if err := tier.Close(); err != nil {
		t.Fatalf("Close tier failed: %v", err)
	}

	decl := &config.Declaration{
		Entry:  "agent-c2-neg",
		Agents: []config.AgentSpec{{ID: "agent-c2-neg", Model: "model-c2-neg"}},
	}
	natives := map[event.AgentID]NativeAgent{
		"agent-c2-neg": {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("ok")}},
	}
	failedRun, err := Assemble(ctx, decl, natives,
		WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true}),
		WithGovernance(snapshotTestGovernance{}),
	)
	if err == nil || failedRun != nil {
		if failedRun != nil {
			_, _ = failedRun.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)})
		}
		t.Fatalf("Assemble on corrupt checkpoint slice = (%v, %v), want error and nil Run", failedRun, err)
	}

	runType := reflect.TypeOf(Run{})
	for _, legacyField := range []string{"checkpointMu", "dormantRanges", "wakingSessions", "obligations"} {
		if _, exists := runType.FieldByName(legacyField); exists {
			t.Errorf("Run struct still holds subsystem private field %q", legacyField)
		}
	}
}
