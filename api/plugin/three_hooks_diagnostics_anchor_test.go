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
	"time"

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

// TestModuleEnvPureFieldsAndPluginPackageBoundary checks ModuleEnv exposes the six scoped fields and api/plugin imports stay within allowed packages.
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
	want := []string{"AgentID", "WorkDir", "PromptDir", "ContextWindow", "Facts", "Waker"}
	if !found || !slices.Equal(fields, want) {
		t.Fatalf("ModuleEnv fields = %v (found=%v), want %v", fields, found, want)
	}
}

// TestComposePreFreezesIdentityPayloads checks legal transforms succeed and any frozen identity mutation fails closed with ErrIdentityMutated.
func TestComposePreFreezesIdentityPayloads(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "sess-1"}
	otherAddr := event.Address{AgentID: "agent-b", SessionID: "sess-2"}
	verdicts := []plugin.Verdict{
		plugin.Allow(),
		plugin.Hold("pending", "rule.hold", "ref-1"),
		plugin.Deny("blocked", "rule.deny"),
	}

	reqSeed := plugin.RequestPayload{
		Address:    addr,
		AgentID:    "agent-a",
		DecisionID: "dec-1",
		Model:      "m1",
	}
	reqOK := plugin.ComposePre[plugin.RequestPayload](
		func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			in.Model = "m2"
			in.DynamicSystem = []string{"sys"}
			return in, plugin.Allow(), nil
		},
		func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			in.Meta = map[string]string{"ok": "1"}
			return in, plugin.Hold("review", "rule.req", "ref-req"), nil
		},
	)
	gotReq, gotReqVerdict, err := reqOK(ctx, reqSeed)
	if err != nil || gotReqVerdict.Kind != plugin.VerdictHold || gotReq.Model != "m2" || gotReq.Meta["ok"] != "1" {
		t.Fatalf("RequestPayload legal transform = (%+v, %+v, %v), want Hold with transformed fields", gotReq, gotReqVerdict, err)
	}

	callSeed := plugin.CallPayload{
		Address:       addr,
		AgentID:       "agent-a",
		CallID:        "call-1",
		ToolName:      "read_file",
		Arguments:     []byte(`{"path":"a"}`),
		TriggerSource: "user",
	}
	callOK := plugin.ComposePre[plugin.CallPayload](
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			in.Arguments = []byte(`{"path":"b"}`)
			in.TriggerSource = "user:scrubbed"
			return in, plugin.Allow(), nil
		},
	)
	gotCall, gotCallVerdict, err := callOK(ctx, callSeed)
	if err != nil || !gotCallVerdict.IsAllow() || string(gotCall.Arguments) != `{"path":"b"}` || gotCall.TriggerSource != "user:scrubbed" {
		t.Fatalf("CallPayload legal transform = (%+v, %+v, %v), want Allow with transformed fields", gotCall, gotCallVerdict, err)
	}

	delivSeed := plugin.DeliveryPayload{
		ObligationID:  "obl-1",
		Target:        addr,
		Content:       "hello",
		TriggerSource: "assistant",
	}
	delivOK := plugin.ComposePre[plugin.DeliveryPayload](
		func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
			in.Content = "hello world"
			in.Meta = map[string]string{"fmt": "plain"}
			return in, plugin.Allow(), nil
		},
	)
	gotDeliv, gotDelivVerdict, err := delivOK(ctx, delivSeed)
	if err != nil || !gotDelivVerdict.IsAllow() || gotDeliv.Content != "hello world" || gotDeliv.Meta["fmt"] != "plain" {
		t.Fatalf("DeliveryPayload legal transform = (%+v, %+v, %v), want Allow with transformed fields", gotDeliv, gotDelivVerdict, err)
	}

	reqMutations := []struct {
		name   string
		mutate func(*plugin.RequestPayload)
	}{
		{"Address", func(p *plugin.RequestPayload) { p.Address = otherAddr }},
		{"AgentID", func(p *plugin.RequestPayload) { p.AgentID = "agent-b" }},
		{"DecisionID", func(p *plugin.RequestPayload) { p.DecisionID = "dec-hijacked" }},
	}
	for _, tc := range reqMutations {
		for _, v := range verdicts {
			trailing := 0
			chain := plugin.ComposePre[plugin.RequestPayload](
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					return in, plugin.Hold("upstream", "rule.up", "ref-up"), nil
				},
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					tc.mutate(&in)
					return in, v, nil
				},
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					trailing++
					return in, plugin.Allow(), nil
				},
			)
			out, verdict, err := chain(ctx, reqSeed)
			if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "identity-mutated" || trailing != 0 || out.Address != reqSeed.Address || out.AgentID != reqSeed.AgentID || out.DecisionID != reqSeed.DecisionID {
				t.Fatalf("RequestPayload mutate %s (%s) = (out=%+v, verdict=%+v, err=%v, trailing=%d), want ErrIdentityMutated deny with original payload and trailing=0", tc.name, v.Kind, out, verdict, err, trailing)
			}
		}
	}

	callMutations := []struct {
		name   string
		mutate func(*plugin.CallPayload)
	}{
		{"Address", func(p *plugin.CallPayload) { p.Address = otherAddr }},
		{"AgentID", func(p *plugin.CallPayload) { p.AgentID = "agent-b" }},
		{"CallID", func(p *plugin.CallPayload) { p.CallID = "call-hijacked" }},
		{"ToolName", func(p *plugin.CallPayload) { p.ToolName = "exec_shell" }},
	}
	for _, tc := range callMutations {
		for _, v := range verdicts {
			trailing := 0
			chain := plugin.ComposePre[plugin.CallPayload](
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					tc.mutate(&in)
					return in, v, nil
				},
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					trailing++
					return in, plugin.Allow(), nil
				},
			)
			out, verdict, err := chain(ctx, callSeed)
			if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "identity-mutated" || trailing != 0 || out.Address != callSeed.Address || out.AgentID != callSeed.AgentID || out.CallID != callSeed.CallID || out.ToolName != callSeed.ToolName {
				t.Fatalf("CallPayload mutate %s (%s) = (out=%+v, verdict=%+v, err=%v, trailing=%d), want ErrIdentityMutated deny with original payload and trailing=0", tc.name, v.Kind, out, verdict, err, trailing)
			}
		}
	}

	delivMutations := []struct {
		name   string
		mutate func(*plugin.DeliveryPayload)
	}{
		{"ObligationID", func(p *plugin.DeliveryPayload) { p.ObligationID = "obl-hijacked" }},
		{"Target", func(p *plugin.DeliveryPayload) { p.Target = otherAddr }},
	}
	for _, tc := range delivMutations {
		for _, v := range verdicts {
			trailing := 0
			chain := plugin.ComposePre[plugin.DeliveryPayload](
				func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
					tc.mutate(&in)
					return in, v, nil
				},
				func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
					trailing++
					return in, plugin.Allow(), nil
				},
			)
			out, verdict, err := chain(ctx, delivSeed)
			if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "identity-mutated" || trailing != 0 || out.ObligationID != delivSeed.ObligationID || out.Target != delivSeed.Target {
				t.Fatalf("DeliveryPayload mutate %s (%s) = (out=%+v, verdict=%+v, err=%v, trailing=%d), want ErrIdentityMutated deny with original payload and trailing=0", tc.name, v.Kind, out, verdict, err, trailing)
			}
		}
	}

	hookErr := errors.New("boom")
	errChain := plugin.ComposePre[plugin.CallPayload](func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		in.ToolName = "mutated"
		return in, plugin.Allow(), hookErr
	})
	if out, verdict, err := errChain(ctx, callSeed); !errors.Is(err, hookErr) || errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || out.ToolName != callSeed.ToolName {
		t.Fatalf("hook error precedence = (out=%+v, verdict=%+v, err=%v), want wrapped hookErr with original payload", out, verdict, err)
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
	var _ plugin.ScopedFactReader = (*stubFactReader)(nil)
	var _ plugin.ScopedWaker = (*stubWaker)(nil)
	authAddr := event.Address{AgentID: "agent-env", SessionID: "s-auth"}
	deniedAddr := event.Address{AgentID: "other-agent", SessionID: "s-secret"}
	seededFact := plugin.CommittedFact{ID: "evt-1", Seq: 1, Timestamp: time.Unix(100, 0).UTC(), Type: "user_input", Summary: "hi"}
	factsStub := &stubFactReader{allowed: authAddr, fact: seededFact}
	wakerStub := &stubWaker{allowed: authAddr}
	env := plugin.ModuleEnv{
		AgentID:       event.AgentID("agent-env"),
		WorkDir:       "/work",
		PromptDir:     "/prompts",
		ContextWindow: 8192,
		Facts:         factsStub,
		Waker:         wakerStub,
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
	sessions, err := gotEnv.Facts.ListSessions(ctx, env.AgentID)
	if err != nil || !slices.Equal(sessions, []event.Address{authAddr}) {
		t.Fatalf("Facts.ListSessions = (%v, %v), want ([%v], nil)", sessions, err, authAddr)
	}
	gotFact, ok, err := gotEnv.Facts.Get(ctx, authAddr, seededFact.ID)
	if err != nil || !ok || gotFact.ID != seededFact.ID {
		t.Fatalf("Facts.Get(auth) = (%+v, %v, %v), want seeded fact", gotFact, ok, err)
	}
	scanned, err := gotEnv.Facts.Scan(ctx, authAddr, plugin.FactFilter{Types: []string{"user_input"}, Since: time.Unix(0, 0).UTC(), Until: time.Unix(200, 0).UTC(), Limit: 10, HeadersOnly: true})
	if err != nil || len(scanned) != 1 || scanned[0].ID != seededFact.ID {
		t.Fatalf("Facts.Scan(auth) = (%+v, %v), want 1 seeded fact", scanned, err)
	}
	if _, _, err := gotEnv.Facts.Get(ctx, deniedAddr, seededFact.ID); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("Facts.Get(denied) = %v, want ErrScopeUnauthorized", err)
	}
	if err := gotEnv.Waker.WaitReady(ctx); err != nil {
		t.Fatalf("Waker.WaitReady = %v, want nil", err)
	}
	if err := gotEnv.Waker.Wake(ctx, plugin.WakeInput{Target: authAddr, Prompt: "ping", TriggerSource: "meditation", Meta: map[string]string{"k": "v"}}); err != nil {
		t.Fatalf("Waker.Wake(auth) = %v, want nil", err)
	}
	if len(wakerStub.wakes) != 1 || wakerStub.wakes[0].Target != authAddr || wakerStub.wakes[0].Prompt != "ping" {
		t.Fatalf("recorded wakes = %+v, want 1 wake to %v", wakerStub.wakes, authAddr)
	}
	if err := gotEnv.Waker.Wake(ctx, plugin.WakeInput{Target: deniedAddr, Prompt: "ping"}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("Waker.Wake(denied) = %v, want ErrScopeUnauthorized", err)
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

type stubFactReader struct {
	allowed event.Address
	fact    plugin.CommittedFact
}

func (s *stubFactReader) ListSessions(_ context.Context, agentID event.AgentID) ([]event.Address, error) {
	if agentID != s.allowed.AgentID {
		return nil, plugin.ErrScopeUnauthorized
	}
	return []event.Address{s.allowed}, nil
}

func (s *stubFactReader) Get(_ context.Context, session event.Address, id event.EventID) (plugin.CommittedFact, bool, error) {
	if session != s.allowed {
		return plugin.CommittedFact{}, false, plugin.ErrScopeUnauthorized
	}
	if id != s.fact.ID {
		return plugin.CommittedFact{}, false, nil
	}
	return s.fact, true, nil
}

func (s *stubFactReader) Scan(_ context.Context, session event.Address, filter plugin.FactFilter) ([]plugin.CommittedFact, error) {
	if session != s.allowed {
		return nil, plugin.ErrScopeUnauthorized
	}
	if len(filter.Types) > 0 && !slices.Contains(filter.Types, s.fact.Type) {
		return nil, nil
	}
	if !filter.Since.IsZero() && s.fact.Timestamp.Before(filter.Since) {
		return nil, nil
	}
	if !filter.Until.IsZero() && s.fact.Timestamp.After(filter.Until) {
		return nil, nil
	}
	return []plugin.CommittedFact{s.fact}, nil
}

type stubWaker struct {
	allowed event.Address
	wakes   []plugin.WakeInput
}

func (s *stubWaker) WaitReady(context.Context) error { return nil }

func (s *stubWaker) Wake(_ context.Context, req plugin.WakeInput) error {
	if req.Target != s.allowed {
		return plugin.ErrScopeUnauthorized
	}
	s.wakes = append(s.wakes, req)
	return nil
}
