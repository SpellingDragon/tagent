package state_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/runtime/state"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

func repoRootForStaticBindings(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

type anchorStubModel struct {
	name string
}

func (m *anchorStubModel) GenerateContent(context.Context, *model.Request) (<-chan *model.Response, error) {
	return nil, nil
}

func (m *anchorStubModel) Info() model.Info {
	return model.Info{Name: m.name}
}

type anchorStubTool struct {
	name string
}

func (t anchorStubTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name}
}

func parseGoFile(t *testing.T, path string) *ast.File {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return parsed
}

func walkGoFiles(t *testing.T, root, relDir string, includeTests bool, visit func(rel string, file *ast.File)) {
	t.Helper()
	base := filepath.Join(root, filepath.FromSlash(relDir))
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		if !includeTests && strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		visit(filepath.ToSlash(rel), parseGoFile(t, path))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", base, err)
	}
}

func TestADR0007HotReloadColumnPurgedAndBindingsImmutable(t *testing.T) {
	root := repoRootForStaticBindings(t)
	retired := []string{
		"runtime/state/genregistry.go",
		"runtime/state/publish.go",
		"runtime/state/retire.go",
		"runtime/state/lease.go",
		"runtime/state/baseline.go",
		"features/rl/lease_model.go",
		"features/rl/lease_observer.go",
		"features/rl/replacement.go",
		"tool/exec/tmux_generation.go",
		"api/event/config_change.go",
		"api/event/model_replacement.go",
		"assembly/host_reload.go",
		"assembly/commit.go",
		"assembly/prepare.go",
		"examples/wechat-bot/config_watch.go",
	}
	for _, rel := range retired {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			t.Errorf("retired hot reload file %s still exists", rel)
		}
	}
	evoDir := filepath.Join(root, "features", "evolution")
	if entries, err := os.ReadDir(evoDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
				t.Errorf("retired root package file features/evolution/%s still exists", entry.Name())
			}
		}
	} else {
		t.Fatalf("read features/evolution: %v", err)
	}
	for _, kept := range []string{"features/evolution/governance", "features/evolution/meditation"} {
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(kept))); err != nil || !info.IsDir() {
			t.Errorf("kept feature directory %s is missing (err=%v)", kept, err)
		}
	}

	forbiddenImport := "github.com/SpellingDragon/tagent/features/evolution"
	walkGoFiles(t, root, "assembly", true, func(rel string, file *ast.File) {
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if path == forbiddenImport {
				t.Errorf("assembly file %s still imports the retired root package %s", rel, forbiddenImport)
			}
		}
		if strings.HasSuffix(rel, "_test.go") {
			return
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name == nil || fn.Name.Name != "Reload" {
				continue
			}
			recv := exprString(fn.Recv.List[0].Type)
			if recv == "Host" || strings.HasSuffix(recv, "*Host") || recv == "*Host" {
				t.Errorf("assembly file %s still declares Host.Reload", rel)
			}
		}
	})

	for _, dir := range []string{"cli", "assembly"} {
		walkGoFiles(t, root, dir, false, func(rel string, file *ast.File) {
			ast.Inspect(file, func(node ast.Node) bool {
				lit, ok := node.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				if value == "/reload" || strings.Contains(value, " /reload") {
					t.Errorf("%s still exposes the retired /reload endpoint literal %q", rel, value)
				}
				return true
			})
		})
	}

	for _, scan := range []struct {
		dir     string
		retired []string
	}{
		{dir: "runtime/state", retired: []string{"type GenRegistry", "type Publisher", "func NewPublisher", "type StatePlan", "type OrgPlan", "type LeaseRef", "type BindingHandle", "type BindingRef", "type Publication"}},
		{dir: "features/rl", retired: []string{"type ModelLease", "type leaseRuntime", "func NewLeaseRuntime", "type LeaseObserver", "type LeaseModel"}},
		{dir: "tool/exec", retired: []string{"func GenRegistration"}},
	} {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(scan.dir)))
		if err != nil {
			t.Fatalf("read %s: %v", scan.dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(scan.dir), entry.Name()))
			if err != nil {
				t.Fatalf("read %s/%s: %v", scan.dir, entry.Name(), err)
			}
			text := string(raw)
			for _, token := range scan.retired {
				if strings.Contains(text, token) {
					t.Errorf("%s/%s still declares retired hot reload symbol %q", scan.dir, entry.Name(), token)
				}
			}
		}
	}

	modelA := &anchorStubModel{name: "model-a"}
	modelB := &anchorStubModel{name: "model-b"}
	toolA := anchorStubTool{name: "tool-a"}
	filesA := []config.FileRef{{Path: "prompts/a.md", Kind: config.FileKindPrompt}}
	toolsA := []trpctool.Tool{toolA}
	entries := map[event.AgentID]state.AgentBinding{
		"agent-a": {
			Model:        modelA,
			Tools:        toolsA,
			PromptSource: state.PromptSource{Files: filesA, Version: "prompt-v1"},
		},
		"agent-b": {Model: modelB},
	}
	bindings, err := state.NewBindings(entries)
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}
	if bindings.Len() != 2 {
		t.Fatalf("Len() = %d, want 2", bindings.Len())
	}
	if ids := bindings.AgentIDs(); !reflect.DeepEqual(ids, []event.AgentID{"agent-a", "agent-b"}) {
		t.Fatalf("AgentIDs() = %v, want sorted [agent-a agent-b]", ids)
	}

	delete(entries, "agent-b")
	entries["agent-a"] = state.AgentBinding{Model: modelB}
	toolsA[0] = anchorStubTool{name: "mutated"}
	filesA[0] = config.FileRef{Path: "prompts/mutated.md", Kind: config.FileKindPrompt}
	if bindings.Len() != 2 {
		t.Fatalf("Len() after mutating the caller's map = %d, want 2", bindings.Len())
	}
	gotA, err := bindings.Get("agent-a")
	if err != nil {
		t.Fatalf("Get(agent-a): %v", err)
	}
	if gotA.Model != modelA {
		t.Fatalf("Get(agent-a).Model = %v, want the model fixed at construction", gotA.Model)
	}
	if len(gotA.Tools) != 1 || gotA.Tools[0].Declaration().Name != "tool-a" {
		t.Fatalf("Get(agent-a).Tools = %v, want [tool-a] copied before the caller mutated its slice", gotA.Tools)
	}
	if len(gotA.PromptSource.Files) != 1 || gotA.PromptSource.Files[0].Path != "prompts/a.md" {
		t.Fatalf("Get(agent-a).PromptSource.Files = %v, want the prompt file copied before mutation", gotA.PromptSource.Files)
	}
	gotA.Tools[0] = anchorStubTool{name: "read-mutated"}
	gotA.PromptSource.Files[0].Path = "prompts/read-mutated.md"
	againA, err := bindings.Get("agent-a")
	if err != nil {
		t.Fatalf("Get(agent-a) second read: %v", err)
	}
	if againA.Tools[0].Declaration().Name != "tool-a" || againA.PromptSource.Files[0].Path != "prompts/a.md" {
		t.Fatalf("Get(agent-a) read copy mutation reached the frozen table: %+v", againA)
	}

	holderType := reflect.TypeOf(&state.Bindings{})
	for _, retiredMethod := range []string{"Hold", "Publish", "Borrow", "BorrowDerived", "Swap", "Renew", "Adopt"} {
		if _, held := holderType.MethodByName(retiredMethod); held {
			t.Errorf("*state.Bindings still exposes retired hot reload method %s", retiredMethod)
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for round := 0; round < 200; round++ {
				for _, id := range []event.AgentID{"agent-a", "agent-b"} {
					binding, err := bindings.Get(id)
					if err != nil {
						errCh <- fmt.Errorf("worker %d Get(%s): %w", worker, id, err)
						return
					}
					if binding.Model == nil {
						errCh <- fmt.Errorf("worker %d Get(%s) returned nil model", worker, id)
						return
					}
					if _, ok := bindings.Lookup(id); !ok {
						errCh <- fmt.Errorf("worker %d Lookup(%s) answered false", worker, id)
						return
					}
				}
				if ids := bindings.AgentIDs(); len(ids) != 2 || ids[0] != "agent-a" || ids[1] != "agent-b" {
					errCh <- fmt.Errorf("worker %d AgentIDs = %v", worker, ids)
					return
				}
				if bindings.Len() != 2 {
					errCh <- fmt.Errorf("worker %d Len = %d", worker, bindings.Len())
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

func exprString(expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.StarExpr:
		return "*" + exprString(node.X)
	case *ast.SelectorExpr:
		return exprString(node.X) + "." + node.Sel.Name
	default:
		return ""
	}
}

func TestStaticBindingsRefuseUnknownAgentAndNilEntry(t *testing.T) {
	bindings, err := state.NewBindings(nil)
	if !errors.Is(err, state.ErrBindingsEmpty) || bindings != nil {
		t.Fatalf("NewBindings(nil) = (%v, %v), want (nil, ErrBindingsEmpty)", bindings, err)
	}
	bindings, err = state.NewBindings(map[event.AgentID]state.AgentBinding{})
	if !errors.Is(err, state.ErrBindingsEmpty) || bindings != nil {
		t.Fatalf("NewBindings(empty) = (%v, %v), want (nil, ErrBindingsEmpty)", bindings, err)
	}

	modelA := &anchorStubModel{name: "model-a"}
	bindings, err = state.NewBindings(map[event.AgentID]state.AgentBinding{
		"": {Model: modelA},
	})
	if !errors.Is(err, state.ErrAgentIDMissing) || bindings != nil {
		t.Fatalf("NewBindings(empty agent id) = (%v, %v), want (nil, ErrAgentIDMissing)", bindings, err)
	}
	bindings, err = state.NewBindings(map[event.AgentID]state.AgentBinding{
		"agent-a": {},
	})
	if !errors.Is(err, state.ErrBindingIncomplete) || bindings != nil {
		t.Fatalf("NewBindings(nil entry) = (%v, %v), want (nil, ErrBindingIncomplete)", bindings, err)
	}
	bindings, err = state.NewBindings(map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: modelA},
		"agent-b": {},
	})
	if !errors.Is(err, state.ErrBindingIncomplete) || bindings != nil {
		t.Fatalf("NewBindings(partly incomplete) = (%v, %v), want (nil, ErrBindingIncomplete) with no partial table", bindings, err)
	}

	valid, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: modelA},
	})
	if err != nil {
		t.Fatalf("NewBindings(valid): %v", err)
	}
	unknown, err := valid.Get("agent-ghost")
	if !errors.Is(err, state.ErrAgentUnknown) || unknown.Model != nil {
		t.Fatalf("Get(agent-ghost) = (%+v, %v), want ErrAgentUnknown with zero binding", unknown, err)
	}
	if got, ok := valid.Lookup("agent-ghost"); ok || got.Model != nil {
		t.Fatalf("Lookup(agent-ghost) = (%+v, %v), want (zero, false)", got, ok)
	}

	var nilBindings *state.Bindings
	if _, err := nilBindings.Get("agent-a"); !errors.Is(err, state.ErrAgentUnknown) {
		t.Fatalf("nil.Get(agent-a) = %v, want ErrAgentUnknown", err)
	}
	if _, ok := nilBindings.Lookup("agent-a"); ok {
		t.Fatal("nil.Lookup(agent-a) = true, want false")
	}
	if nilBindings.Len() != 0 || nilBindings.AgentIDs() != nil {
		t.Fatalf("nil table Len/AgentIDs = (%d, %v), want (0, nil)", nilBindings.Len(), nilBindings.AgentIDs())
	}
}

func TestSkillLedgerIsolatedPerBindingsInstance(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	entries := map[event.AgentID]state.AgentBinding{
		addr.AgentID: {Model: &anchorStubModel{name: "m"}},
	}
	left, err := state.NewBindings(entries)
	if err != nil {
		t.Fatalf("NewBindings left: %v", err)
	}
	right, err := state.NewBindings(entries)
	if err != nil {
		t.Fatalf("NewBindings right: %v", err)
	}
	if err := left.SkillLedger().Record(addr, state.LoadedSkill{Name: "runbook", Body: "LEFT_BODY"}); err != nil {
		t.Fatalf("left Record: %v", err)
	}
	if _, ok := left.SkillLedger().Get(addr, "runbook"); !ok {
		t.Fatalf("left ledger misses its recorded skill")
	}
	if _, ok := right.SkillLedger().Get(addr, "runbook"); ok {
		t.Fatalf("right ledger observed the skill of an independent Bindings instance")
	}
	skills := left.SkillLedger().SkillsFor(addr)
	if len(skills) != 1 || skills[0].Body != "LEFT_BODY" {
		t.Fatalf("SkillsFor = %+v, want the recorded skill", skills)
	}
	ctx := state.WithSkillLedger(context.Background(), right.SkillLedger(), addr)
	if err := state.RecordLoadedSkill(ctx, state.LoadedSkill{Name: "second", Body: "RIGHT_BODY"}); err != nil {
		t.Fatalf("RecordLoadedSkill: %v", err)
	}
	if names := right.SkillLedger().Names(addr); len(names) != 1 || names[0] != "second" {
		t.Fatalf("right ledger names = %v, want [second]", names)
	}
	if err := state.RecordLoadedSkill(context.Background(), state.LoadedSkill{Name: "none"}); err == nil {
		t.Fatalf("RecordLoadedSkill without a carried ledger succeeded, want an error")
	}
}

func TestADR0010SingleLedgerTaskAccountsPurged(t *testing.T) {
	root := repoRootForStaticBindings(t)
	retired := []string{
		"runtime/state/durable.go",
		"runtime/state/mailbox.go",
		"runtime/state/mailbox_checkpoint.go",
		"runtime/state/memory.go",
		"runtime/state/session.go",
		"runtime/state/store.go",
		"runtime/state/stateful_consumer_test.go",
	}
	for _, rel := range retired {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			t.Errorf("retired task account file %s still exists", rel)
		}
	}

	forbiddenImports := map[string]struct{}{
		"github.com/SpellingDragon/tagent/api/durable":   {},
		"github.com/SpellingDragon/tagent/memory/ledger": {},
		"github.com/SpellingDragon/tagent/runtime/task":  {},
	}
	forbiddenSymbols := map[string]struct{}{
		"DurableCommit": {},
		"MemoryStore":   {},
		"WorkSeat":      {},
		"AcceptSeq":     {},
	}
	walkGoFiles(t, root, "runtime/state", true, func(rel string, file *ast.File) {
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if _, forbidden := forbiddenImports[path]; forbidden {
				t.Errorf("%s still imports forbidden package %s", rel, path)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			ident, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			if _, forbidden := forbiddenSymbols[ident.Name]; forbidden {
				t.Errorf("%s still references retired identifier %s", rel, ident.Name)
			}
			return true
		})
	})
}
