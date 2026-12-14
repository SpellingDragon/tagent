// 契约: docs/wiki/platform/org-hot-reload.md#owner-retirement
package assembly

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	tagentfile "github.com/SpellingDragon/tagent/tool/file"
)

func TestThinCompositionRootRunStructStaysWithinFieldBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	decl := &config.Declaration{
		Entry:  "agent-c3",
		Agents: []config.AgentSpec{{ID: "agent-c3", Model: "model-c3", ContextWindow: 4096}},
	}
	natives := map[event.AgentID]NativeAgent{
		"agent-c3": {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("ok-c3")}},
	}
	run, err := Assemble(ctx, decl, natives,
		WithStorage(ledger.StorageConfig{Type: ledger.StorageMemory}),
		WithGovernance(snapshotTestGovernance{}),
	)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}
	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID:  "inv-c3-pos",
		Address:       event.Address{AgentID: "agent-c3", SessionID: "session-c3-pos"},
		TriggerSource: "user",
		Input:         []model.Message{{Role: model.RoleUser, Content: "ping"}},
	}); err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if _, err := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	fields := reflect.TypeOf(Run{}).NumField()
	if fields > 35 {
		t.Errorf("Run struct field count = %d, want <= 35", fields)
	}

	repo := repoRootFromAssemblyTest(t)
	stateDir := filepath.Join(repo, "runtime", "state")
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatalf("read runtime/state: %v", err)
	}
	fset := token.NewFileSet()
	foundTypes := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(stateDir, entry.Name()), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		for _, declNode := range parsed.Decls {
			genDecl, ok := declNode.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range genDecl.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok {
					foundTypes[ts.Name.Name] = true
				}
			}
		}
	}
	for _, expectedType := range []string{"GenerationFaces", "GenerationConsumer"} {
		if !foundTypes[expectedType] {
			t.Fatalf("runtime/state lacks exported type %q", expectedType)
		}
	}
}

func TestGenerationReloadRejectsInvalidSpecWithoutMutatingPublishedFace(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	configPath := filepath.Join(root, "tagent.yaml")
	validBlock := "    tools:\n      - { kind: tool, id: " + tagentfile.ReadFileToolName + " }\n" +
		"    file:\n      base_dir: \"" + root + "\"\n"
	host := bootGenerationHost(t, configPath, generationDocument(root, provider.URL+"/v1", validBlock))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	beforeTools, err := host.Run().SessionToolNames(event.AgentID("user"), event.SessionID("session-c3-neg"))
	if err != nil {
		t.Fatalf("SessionToolNames before invalid reload: %v", err)
	}
	if !slices.Contains(beforeTools, tagentfile.ReadFileToolName) {
		t.Fatalf("initial served tools = %v, want %q", beforeTools, tagentfile.ReadFileToolName)
	}

	brokenBlock := "    tools:\n      - { kind: tool, id: " + tagentfile.ReadFileToolName + " }\n" +
		"    file:\n      base_dir: \"" + filepath.Join(root, "missing-dir-c3") + "\"\n"
	rewriteGenerationDocument(t, configPath, generationDocument(root, provider.URL+"/v1", brokenBlock))

	if _, err := host.Reload(ctx); err == nil {
		t.Fatal("Reload accepted invalid host face spec, want error")
	}
	afterTools, err := host.Run().SessionToolNames(event.AgentID("user"), event.SessionID("session-c3-neg"))
	if err != nil {
		t.Fatalf("SessionToolNames after invalid reload: %v", err)
	}
	if !slices.Equal(beforeTools, afterTools) {
		t.Fatalf("served tool face changed across refused reload: before=%v after=%v", beforeTools, afterTools)
	}

	runType := reflect.TypeOf(Run{})
	if runType.NumField() > 35 {
		t.Errorf("Run struct field count = %d, want <= 35", runType.NumField())
	}
	for _, rlField := range []string{"leases", "leaseMu", "leaseObservers", "leasePublications", "leaseLosses"} {
		if _, exists := runType.FieldByName(rlField); exists {
			t.Errorf("Run struct still holds RL lease field %q", rlField)
		}
	}
}
