package plugin_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// TestFlowDiagnosticsCombineAndRegistryIsolation verifies flow composition, diagnostics isolation, registry cloning, and reverse idempotent close.
func TestFlowDiagnosticsCombineAndRegistryIsolation(t *testing.T) {
	ctx := context.Background()
	verifyFlowDiagnosticsNormalErrorAndCancel(t, ctx)
	verifyCombineFlowsAndIdempotentClose(t, ctx)
	verifyRegistryCloneDisabledAndDuplicateMount(t, ctx)
}

// TestModuleEnvPureFieldsAndPluginPackageBoundary checks ModuleEnv keeps three base fields and api/plugin imports stay within allowed packages.
func TestModuleEnvPureFieldsAndPluginPackageBoundary(t *testing.T) {
	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	verifyPackageImports(t, filepath.Join(repoRoot, "api", "plugin"), func(imp string) bool {
		if !strings.HasPrefix(imp, "github.com/SpellingDragon/tagent/") {
			return false
		}
		return imp != "github.com/SpellingDragon/tagent/api/event" && imp != "github.com/SpellingDragon/tagent/api/view"
	})

	dir := filepath.Join(repoRoot, "api", "plugin")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	fset := token.NewFileSet()
	var fields []string
	found := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		for _, decl := range parsed.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name.Name != "ModuleEnv" {
					continue
				}
				found = true
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					t.Fatalf("ModuleEnv is %T, want struct", ts.Type)
				}
				for _, field := range st.Fields.List {
					for _, ident := range field.Names {
						fields = append(fields, ident.Name)
					}
				}
			}
		}
	}
	want := []string{"AgentID", "WorkDir", "PromptDir"}
	if !found || !slices.Equal(fields, want) {
		t.Fatalf("ModuleEnv fields = %v (found=%v), want %v", fields, found, want)
	}
}

func verifyFlowDiagnosticsNormalErrorAndCancel(t *testing.T, ctx context.Context) {
	t.Helper()
	var nilFlow *plugin.Flow
	nilDiag, err := nilFlow.Diagnostics(ctx)
	if err != nil || nilDiag == nil || len(nilDiag) != 0 {
		t.Fatalf("nil Flow Diagnostics = (%#v, %v), want empty non-nil map and nil error", nilDiag, err)
	}

	flow, err := plugin.NewFlow(
		plugin.Bundle{
			Name:        "alpha",
			Diagnostics: func(context.Context) (any, error) { return "ok-alpha", nil },
		},
		plugin.Bundle{
			Name: "no-diag",
		},
	)
	if err != nil {
		t.Fatalf("NewFlow(diagnostics): %v", err)
	}
	diag, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("flow.Diagnostics: %v", err)
	}
	if _, present := diag["no-diag"]; present {
		t.Fatalf("Diagnostics included bundle without Diagnostics func: %+v", diag)
	}
	if diag["alpha"] != "ok-alpha" {
		t.Fatalf("Diagnostics[alpha] = %#v, want %q", diag["alpha"], "ok-alpha")
	}
	diag["alpha"] = "tampered"
	diag["injected"] = 42
	diagAgain, err := flow.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("second flow.Diagnostics: %v", err)
	}
	if _, injected := diagAgain["injected"]; injected {
		t.Fatalf("mutating diagnostics map leaked into subsequent call: %+v", diagAgain)
	}
	if diagAgain["alpha"] != "ok-alpha" {
		t.Fatalf("second Diagnostics[alpha] = %#v, want %q", diagAgain["alpha"], "ok-alpha")
	}

	boom := errors.New("diagnostics backend unavailable")
	called := 0
	brokenFlow, err := plugin.NewFlow(
		plugin.Bundle{
			Name: "healthy",
			Diagnostics: func(context.Context) (any, error) {
				called++
				return map[string]int{"ok": 1}, nil
			},
		},
		plugin.Bundle{
			Name: "broken-diag",
			Diagnostics: func(context.Context) (any, error) {
				called++
				return nil, boom
			},
		},
	)
	if err != nil {
		t.Fatalf("NewFlow(broken diagnostics): %v", err)
	}
	if _, err := brokenFlow.Diagnostics(ctx); !errors.Is(err, boom) || !strings.Contains(err.Error(), "broken-diag") {
		t.Fatalf("brokenFlow.Diagnostics error = %v, want named wrapped boom error", err)
	}

	called = 0
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := brokenFlow.Diagnostics(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("brokenFlow.Diagnostics(canceled) = %v, want context.Canceled", err)
	}
	if called != 0 {
		t.Fatalf("canceled Diagnostics invoked %d readers, want 0", called)
	}
}

func verifyCombineFlowsAndIdempotentClose(t *testing.T, ctx context.Context) {
	t.Helper()
	if plugin.CombineFlows(nil, nil) != nil {
		t.Fatal("CombineFlows(nil, nil) != nil, want nil")
	}

	var closeOrder []string
	var callOrder []string
	closeErr := errors.New("close layer two failed")
	flowOne, err := plugin.NewFlow(
		plugin.Bundle{
			Name: "layer-one",
			CallHooks: []plugin.CallHook{
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					callOrder = append(callOrder, "one")
					return in, plugin.Hold("parked", "rule.one", "ref-1"), nil
				},
			},
			Diagnostics: func(context.Context) (any, error) { return "first", nil },
			Close: func(context.Context) error {
				closeOrder = append(closeOrder, "one")
				return nil
			},
		},
	)
	if err != nil {
		t.Fatalf("NewFlow(flowOne): %v", err)
	}
	flowTwo, err := plugin.NewFlow(
		plugin.Bundle{
			Name: "layer-one",
			CallHooks: []plugin.CallHook{
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					callOrder = append(callOrder, "two")
					return in, plugin.Allow(), nil
				},
			},
			Diagnostics: func(context.Context) (any, error) { return "override", nil },
			Close: func(context.Context) error {
				closeOrder = append(closeOrder, "two")
				return closeErr
			},
		},
	)
	if err != nil {
		t.Fatalf("NewFlow(flowTwo): %v", err)
	}

	combined := plugin.CombineFlows(nil, flowOne, nil, flowTwo)
	if combined == nil {
		t.Fatal("CombineFlows returned nil, want merged flow")
	}
	_, verdict, err := combined.Call(ctx, plugin.CallPayload{ToolName: "deploy"})
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.Ref != "ref-1" {
		t.Fatalf("combined.Call = (%+v, %v), want VerdictHold ref-1", verdict, err)
	}
	if !slices.Equal(callOrder, []string{"one", "two"}) {
		t.Fatalf("combined call order = %v, want [one two]", callOrder)
	}
	diag, err := combined.Diagnostics(ctx)
	if err != nil || diag["layer-one"] != "override" {
		t.Fatalf("combined.Diagnostics = (%+v, %v), want later flow override", diag, err)
	}

	firstCloseErr := combined.Close(ctx)
	secondCloseErr := combined.Close(ctx)
	if !errors.Is(firstCloseErr, closeErr) || !errors.Is(secondCloseErr, closeErr) {
		t.Fatalf("combined.Close errors = (%v, %v), want repeated closeErr", firstCloseErr, secondCloseErr)
	}
	if !slices.Equal(closeOrder, []string{"two", "one"}) {
		t.Fatalf("combined close order = %v, want [two one]", closeOrder)
	}

	var nilFlow *plugin.Flow
	if err := nilFlow.Close(ctx); err != nil {
		t.Fatalf("nil Flow Close = %v, want nil", err)
	}
}

func verifyRegistryCloneDisabledAndDuplicateMount(t *testing.T, ctx context.Context) {
	t.Helper()
	var gotEnv plugin.ModuleEnv
	var closed []string
	reg := plugin.NewRegistry()
	if err := reg.Register(plugin.ModuleFunc{
		ModuleName: "alpha",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
			gotEnv = env
			if nested, ok := params["nested"].(map[string]any); ok {
				nested["key"] = "mutated"
			}
			if list, ok := params["items"].([]any); ok {
				list[0] = "changed"
			}
			return plugin.Bundle{
				Name: "alpha",
				Close: func(context.Context) error {
					closed = append(closed, "alpha")
					return nil
				},
			}, nil
		},
	}); err != nil {
		t.Fatalf("Register(alpha): %v", err)
	}
	disabledBuilt := false
	if err := reg.Register(plugin.ModuleFunc{
		ModuleName: "beta",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			disabledBuilt = true
			return plugin.Bundle{Name: "beta"}, nil
		},
	}); err != nil {
		t.Fatalf("Register(beta): %v", err)
	}

	origParams := map[string]any{
		"nested": map[string]any{"key": "origin"},
		"items":  []any{"seed"},
	}
	env := plugin.ModuleEnv{
		AgentID:   event.AgentID("agent-env"),
		WorkDir:   "/work",
		PromptDir: "/prompts",
	}
	if _, err := reg.Build(ctx, env, plugin.MountSpec{Name: "beta", Disabled: true}); !errors.Is(err, plugin.ErrMountDisabled) {
		t.Fatalf("Build(disabled) = %v, want ErrMountDisabled", err)
	}
	builtFlow, err := reg.BuildAll(ctx, env, []plugin.MountSpec{
		{Name: "alpha", With: origParams},
		{Name: "beta", Disabled: true},
	})
	if err != nil {
		t.Fatalf("BuildAll = %v, want nil", err)
	}
	if disabledBuilt {
		t.Fatal("disabled mount beta was built during BuildAll")
	}
	if gotEnv != env {
		t.Fatalf("module env = %+v, want %+v", gotEnv, env)
	}
	if origParams["nested"].(map[string]any)["key"] != "origin" || origParams["items"].([]any)[0] != "seed" {
		t.Fatalf("BuildAll leaked parameter mutation to caller: %#v", origParams)
	}
	if err := builtFlow.Close(ctx); err != nil {
		t.Fatalf("builtFlow.Close = %v, want nil", err)
	}

	closed = nil
	if dupFlow, err := reg.BuildAll(ctx, env, []plugin.MountSpec{
		{Name: "alpha"},
		{Name: "alpha"},
	}); dupFlow != nil || !errors.Is(err, plugin.ErrDuplicateMount) {
		t.Fatalf("BuildAll(duplicate) = (%v, %v), want (nil, ErrDuplicateMount)", dupFlow, err)
	}
	if !slices.Equal(closed, []string{"alpha"}) {
		t.Fatalf("BuildAll(duplicate) closed = %v, want [alpha]", closed)
	}
}

func verifyPackageImports(t *testing.T, dir string, forbidden func(string) bool) {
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
		parsed, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		for _, spec := range parsed.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("Unquote(%s): %v", spec.Path.Value, err)
			}
			if forbidden(path) {
				t.Fatalf("%s/%s imports forbidden package %q", dir, name, path)
			}
		}
	}
}
