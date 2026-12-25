package plugin_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// TestVerdictLatticeOrderIndependenceAndModelObserverFlow checks hold order independence, snapshot fields, model observers, and pure plugin declarations.
func TestVerdictLatticeOrderIndependenceAndModelObserverFlow(t *testing.T) {
	ctx := context.Background()
	wantHold := plugin.Hold("need approval", "rule.hold", "ref-1")

	allowBundle := func(calls *int) plugin.Bundle {
		return plugin.Bundle{
			Name: "allow-transform",
			CallHooks: []plugin.CallHook{
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					*calls++
					if in.Meta == nil {
						in.Meta = map[string]string{}
					}
					in.Meta["transformed"] = "yes"
					in.Arguments = append(slices.Clone(in.Arguments), []byte(":allow")...)
					return in, plugin.Allow(), nil
				},
			},
		}
	}
	allowMetaBundle := func(calls *int) plugin.Bundle {
		return plugin.Bundle{
			Name: "allow-meta",
			CallHooks: []plugin.CallHook{
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					*calls++
					if in.Meta == nil {
						in.Meta = map[string]string{}
					}
					in.Meta["transformed"] = "yes"
					return in, plugin.Allow(), nil
				},
			},
		}
	}
	holdBundle := func(calls *int) plugin.Bundle {
		return plugin.Bundle{
			Name: "hold-rule",
			CallHooks: []plugin.CallHook{
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					*calls++
					if in.Meta == nil {
						in.Meta = map[string]string{}
					}
					in.Meta["held_by"] = "hold-rule"
					in.Arguments = append(slices.Clone(in.Arguments), []byte(":hold")...)
					return in, wantHold, nil
				},
			},
		}
	}

	var allowCallsA, holdCallsA int
	flowAllowFirst, err := plugin.NewFlow(allowBundle(&allowCallsA), holdBundle(&holdCallsA))
	if err != nil {
		t.Fatalf("NewFlow(allow, hold): %v", err)
	}
	outA, verdictA, err := flowAllowFirst.Call(ctx, plugin.CallPayload{ToolName: "deploy", Arguments: []byte("seed"), TriggerSource: "seed"})
	if err != nil || !reflect.DeepEqual(verdictA, wantHold) {
		t.Errorf("allow->hold verdict = (%+v, %v), want %+v", verdictA, err, wantHold)
	}
	if allowCallsA != 1 || holdCallsA != 1 {
		t.Errorf("allow->hold call counts = (allow=%d, hold=%d), want (1, 1)", allowCallsA, holdCallsA)
	}
	if outA.Meta["transformed"] != "yes" || outA.Meta["held_by"] != "hold-rule" || outA.TriggerSource != "seed" ||
		string(outA.Arguments) != "seed:allow:hold" {
		t.Errorf("allow->hold payload = (trigger=%q, args=%q, meta=%+v), want both hook transforms applied with frozen trigger", outA.TriggerSource, string(outA.Arguments), outA.Meta)
	}

	var allowCallsB, holdCallsB int
	flowHoldFirst, err := plugin.NewFlow(holdBundle(&holdCallsB), allowMetaBundle(&allowCallsB))
	if err != nil {
		t.Fatalf("NewFlow(hold, allow-meta): %v", err)
	}
	outB, verdictB, err := flowHoldFirst.Call(ctx, plugin.CallPayload{ToolName: "deploy", Arguments: []byte("seed"), TriggerSource: "seed"})
	if err != nil || !reflect.DeepEqual(verdictB, wantHold) {
		t.Errorf("hold->allow-meta verdict = (%+v, %v), want %+v", verdictB, err, wantHold)
	}
	if allowCallsB != 1 || holdCallsB != 1 {
		t.Errorf("hold->allow-meta call counts = (allow=%d, hold=%d), want (1, 1)", allowCallsB, holdCallsB)
	}
	if outB.Meta["transformed"] != "yes" || outB.Meta["held_by"] != "hold-rule" || outB.TriggerSource != "seed" ||
		string(outB.Arguments) != "seed:hold" {
		t.Errorf("hold->allow-meta payload = (trigger=%q, args=%q, meta=%+v), want frozen hold args with non-mutating meta transform", outB.TriggerSource, string(outB.Arguments), outB.Meta)
	}
	if !reflect.DeepEqual(verdictA, verdictB) {
		t.Errorf("verdict order mismatch: allow->hold=%+v hold->allow=%+v", verdictA, verdictB)
	}

	var allowCallsMut, holdCallsMut int
	flowHoldThenRewrite, err := plugin.NewFlow(holdBundle(&holdCallsMut), allowBundle(&allowCallsMut))
	if err != nil {
		t.Fatalf("NewFlow(hold, allow-rewrite): %v", err)
	}
	outMut, verdictMut, errMut := flowHoldThenRewrite.Call(ctx, plugin.CallPayload{ToolName: "deploy", Arguments: []byte("seed"), TriggerSource: "seed"})
	if !errors.Is(errMut, plugin.ErrIdentityMutated) || verdictMut.Kind != plugin.VerdictDeny || verdictMut.Rule != "identity-mutated" ||
		allowCallsMut != 1 || holdCallsMut != 1 || string(outMut.Arguments) != "seed:hold" {
		t.Errorf("hold->allow-rewrite = (args=%q, verdict=%+v, err=%v, calls=%d/%d), want ErrIdentityMutated preserving held args", string(outMut.Arguments), verdictMut, errMut, holdCallsMut, allowCallsMut)
	}

	firstHold := plugin.Hold("first hold", "rule.hold.1", "ref-1")
	secondHold := plugin.Hold("second hold", "rule.hold.2", "ref-2")
	var doubleHoldOrder []string
	doubleHoldFlow, err := plugin.NewFlow(
		plugin.Bundle{
			Name: "hold-one",
			CallHooks: []plugin.CallHook{
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					doubleHoldOrder = append(doubleHoldOrder, "first")
					in.Meta = map[string]string{"first": "1"}
					return in, firstHold, nil
				},
			},
		},
		plugin.Bundle{
			Name: "hold-two",
			CallHooks: []plugin.CallHook{
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					doubleHoldOrder = append(doubleHoldOrder, "second")
					in.Meta["second"] = "2"
					return in, secondHold, nil
				},
			},
		},
	)
	if err != nil {
		t.Fatalf("NewFlow(hold-one, hold-two): %v", err)
	}
	doubleOut, doubleVerdict, err := doubleHoldFlow.Call(ctx, plugin.CallPayload{ToolName: "deploy"})
	if err != nil || !reflect.DeepEqual(doubleVerdict, firstHold) {
		t.Errorf("double hold verdict = (%+v, %v), want first hold %+v", doubleVerdict, err, firstHold)
	}
	if !slices.Equal(doubleHoldOrder, []string{"first", "second"}) || doubleOut.Meta["first"] != "1" || doubleOut.Meta["second"] != "2" {
		t.Errorf("double hold trace = (order=%v, meta=%+v), want both hooks executed and transformed", doubleHoldOrder, doubleOut.Meta)
	}

	temp := 0.25
	maxTokens := 512
	effort := "high"
	decl := &trpctool.Declaration{Name: "read_file", Description: "read file contents"}
	snapshotReq := plugin.RequestPayload{
		Address:          event.Address{AgentID: "agent-snap", SessionID: "sess-snap"},
		AgentID:          "agent-snap",
		DecisionID:       "dec-101",
		Model:            "model-alpha",
		Messages:         []trpcmodel.Message{trpcmodel.NewUserMessage("inspect")},
		DynamicSystem:    []string{"ctx-1"},
		Tools:            []string{"read_file"},
		ToolDeclarations: []*trpctool.Declaration{decl},
		Sampling:         trpcmodel.GenerationConfig{Temperature: &temp, MaxTokens: &maxTokens, ReasoningEffort: &effort},
		Meta:             map[string]string{"source": "anchor"},
	}
	reqFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "req-snapshot",
		RequestHooks: []plugin.RequestHook{
			func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(req-snapshot): %v", err)
	}
	gotReq, reqVerdict, err := reqFlow.Request(ctx, snapshotReq)
	if err != nil || !reqVerdict.IsAllow() {
		t.Fatalf("reqFlow.Request = (%+v, %v), want allow", reqVerdict, err)
	}
	if gotReq.DecisionID != "dec-101" || gotReq.Model != "model-alpha" ||
		len(gotReq.ToolDeclarations) != 1 || !reflect.DeepEqual(gotReq.ToolDeclarations[0], decl) ||
		gotReq.ToolDeclarations[0] == decl ||
		gotReq.Sampling.Temperature == nil || *gotReq.Sampling.Temperature != temp || gotReq.Sampling.Temperature == snapshotReq.Sampling.Temperature ||
		gotReq.Sampling.MaxTokens == nil || *gotReq.Sampling.MaxTokens != maxTokens || gotReq.Sampling.MaxTokens == snapshotReq.Sampling.MaxTokens ||
		gotReq.Sampling.ReasoningEffort == nil || *gotReq.Sampling.ReasoningEffort != effort || gotReq.Sampling.ReasoningEffort == snapshotReq.Sampling.ReasoningEffort {
		t.Errorf("request snapshot mutated, dropped, or aliased: %+v", gotReq)
	}
	gotReq.ToolDeclarations[0].Description = "mutated"
	if decl.Description != "read file contents" {
		t.Errorf("mutating returned ToolDeclaration leaked into caller declaration: got %q", decl.Description)
	}

	obsErrA := errors.New("observer alpha failed")
	obsErrB := errors.New("observer beta failed")
	var observedOrder []string
	var seenObservations []plugin.ModelObservation
	obsFlowA, err := plugin.NewFlow(
		plugin.Bundle{
			Name: "obs-a",
			ModelObservers: []plugin.ModelObserver{
				func(_ context.Context, obs plugin.ModelObservation) error {
					observedOrder = append(observedOrder, "a")
					seenObservations = append(seenObservations, obs)
					return obsErrA
				},
			},
		},
		plugin.Bundle{
			Name: "obs-b",
			ModelObservers: []plugin.ModelObserver{
				func(_ context.Context, obs plugin.ModelObservation) error {
					observedOrder = append(observedOrder, "b")
					seenObservations = append(seenObservations, obs)
					return obsErrB
				},
			},
		},
	)
	if err != nil {
		t.Fatalf("NewFlow(obs-a, obs-b): %v", err)
	}
	sampleObs := plugin.ModelObservation{
		Address:       event.Address{AgentID: "agent-obs", SessionID: "sess-obs"},
		AgentID:       "agent-obs",
		InvocationID:  "inv-1",
		EpisodeID:     "ep-1",
		DecisionID:    "dec-1",
		AttemptID:     "att-1",
		Model:         "model-alpha",
		ModelVersion:  "2026-12",
		PromptVersion: "prompt-v3",
		Response:      trpcmodel.Response{ID: "resp-1", Model: "model-alpha", Done: true},
		Usage:         trpcmodel.Usage{PromptTokens: 12, CompletionTokens: 8, TotalTokens: 20},
		Terminal:      "stop",
		Error:         "",
		Responses:     2,
		Latency:       150 * time.Millisecond,
		Timestamp:     time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC),
	}
	if obsFlowA.ModelObserve == nil {
		t.Errorf("obsFlowA.ModelObserve is nil, want composed ModelObserver")
	} else {
		obsErr := obsFlowA.ModelObserve(ctx, sampleObs)
		if !errors.Is(obsErr, obsErrA) || !errors.Is(obsErr, obsErrB) {
			t.Errorf("obsFlowA.ModelObserve error = %v, want joined errors %v and %v", obsErr, obsErrA, obsErrB)
		}
		if !slices.Equal(observedOrder, []string{"a", "b"}) || len(seenObservations) != 2 ||
			!reflect.DeepEqual(seenObservations[0], sampleObs) || !reflect.DeepEqual(seenObservations[1], sampleObs) {
			t.Errorf("obsFlowA broadcast = (order=%v, seen=%d), want [a b] with identical observation", observedOrder, len(seenObservations))
		}
	}

	verifyPurePluginSurfaceAST(t, ".")
}

// TestVerdictLatticeDownstreamDenyAbsorbsUpstreamHold checks deny, error, invalid verdict, and nil hook precedence over hold and nil model observer refusal.
func TestVerdictLatticeDownstreamDenyAbsorbsUpstreamHold(t *testing.T) {
	ctx := context.Background()

	var trailingCalls int
	trailingAllow := func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		trailingCalls++
		return in, plugin.Allow(), nil
	}
	holdFirst := func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		in.Meta = map[string]string{"upstream": "held"}
		return in, plugin.Hold("needs approval", "rule.hold", "ref-hold"), nil
	}

	denyFlow, err := plugin.NewFlow(
		plugin.Bundle{Name: "hold", CallHooks: []plugin.CallHook{holdFirst}},
		plugin.Bundle{Name: "deny", CallHooks: []plugin.CallHook{
			func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
				in.Meta["downstream"] = "denied"
				return in, plugin.Deny("policy refused", "rule.deny"), nil
			},
		}},
		plugin.Bundle{Name: "trailing", CallHooks: []plugin.CallHook{trailingAllow}},
	)
	if err != nil {
		t.Fatalf("NewFlow(hold, deny, trailing): %v", err)
	}
	denyOut, denyVerdict, err := denyFlow.Call(ctx, plugin.CallPayload{ToolName: "exec"})
	if err != nil || denyVerdict.Kind != plugin.VerdictDeny || denyVerdict.Rule != "rule.deny" || denyVerdict.Reason != "policy refused" {
		t.Errorf("hold->deny verdict = (%+v, %v), want VerdictDeny rule.deny", denyVerdict, err)
	}
	if trailingCalls != 0 || denyOut.Meta["upstream"] != "held" || denyOut.Meta["downstream"] != "denied" {
		t.Errorf("hold->deny outcome = (trailing=%d, meta=%+v), want trailing=0 and merged meta", trailingCalls, denyOut.Meta)
	}

	trailingCalls = 0
	hookErr := errors.New("downstream evaluator failed")
	errFlow, err := plugin.NewFlow(
		plugin.Bundle{Name: "hold", CallHooks: []plugin.CallHook{holdFirst}},
		plugin.Bundle{Name: "err", CallHooks: []plugin.CallHook{
			func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
				v := plugin.Allow()
				v.Meta = map[string]string{"err_meta": "kept"}
				return in, v, hookErr
			},
		}},
		plugin.Bundle{Name: "trailing", CallHooks: []plugin.CallHook{trailingAllow}},
	)
	if err != nil {
		t.Fatalf("NewFlow(hold, err, trailing): %v", err)
	}
	_, errVerdict, err := errFlow.Call(ctx, plugin.CallPayload{ToolName: "exec"})
	if !errors.Is(err, hookErr) || errVerdict.Kind != plugin.VerdictDeny || errVerdict.Meta["err_meta"] != "kept" || trailingCalls != 0 {
		t.Errorf("hold->err = (verdict=%+v, err=%v, trailing=%d), want fail-closed deny wrapping hookErr and trailing=0", errVerdict, err, trailingCalls)
	}

	trailingCalls = 0
	invalidFlow, err := plugin.NewFlow(
		plugin.Bundle{Name: "hold", CallHooks: []plugin.CallHook{holdFirst}},
		plugin.Bundle{Name: "invalid", CallHooks: []plugin.CallHook{
			func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
				return in, plugin.Verdict{Kind: plugin.VerdictKind("unknown")}, nil
			},
		}},
		plugin.Bundle{Name: "trailing", CallHooks: []plugin.CallHook{trailingAllow}},
	)
	if err != nil {
		t.Fatalf("NewFlow(hold, invalid, trailing): %v", err)
	}
	_, invalidVerdict, err := invalidFlow.Call(ctx, plugin.CallPayload{ToolName: "exec"})
	if !errors.Is(err, plugin.ErrInvalidVerdict) || invalidVerdict.Kind != plugin.VerdictDeny || trailingCalls != 0 {
		t.Errorf("hold->invalid = (verdict=%+v, err=%v, trailing=%d), want ErrInvalidVerdict deny and trailing=0", invalidVerdict, err, trailingCalls)
	}

	trailingCalls = 0
	nilChain := plugin.ComposePre[plugin.CallPayload](holdFirst, nil, trailingAllow)
	_, nilVerdict, err := nilChain(ctx, plugin.CallPayload{ToolName: "exec"})
	if !errors.Is(err, plugin.ErrHookNil) || nilVerdict.Kind != plugin.VerdictDeny || trailingCalls != 0 {
		t.Errorf("hold->nil = (verdict=%+v, err=%v, trailing=%d), want ErrHookNil deny and trailing=0", nilVerdict, err, trailingCalls)
	}

	if flow, err := plugin.NewFlow(plugin.Bundle{Name: "nil-model-obs", ModelObservers: []plugin.ModelObserver{nil}}); flow != nil || !errors.Is(err, plugin.ErrHookNil) {
		t.Errorf("NewFlow(nil ModelObserver) = (%v, %v), want (nil, ErrHookNil)", flow, err)
	}
}

func verifyPurePluginSurfaceAST(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	retired := map[string]bool{
		"CombineFlows":             true,
		"FactQuery":                true,
		"FactReference":            true,
		"InjectReceipt":            true,
		"IsBlocking":               true,
		"MetaHoldRequested":        true,
		"MetaHoldReason":           true,
		"MetaHoldRule":             true,
		"MetaHoldRisk":             true,
		"composeGuardedCall":       true,
		"defaultUnwiredHoldReason": true,
		"defaultUnwiredHoldRule":   true,
	}
	fset := token.NewFileSet()
	var moduleEnvFields []string
	foundModuleEnv := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("Unquote(%s): %v", imp.Path.Value, err)
			}
			if strings.HasPrefix(path, "github.com/SpellingDragon/tagent/") &&
				path != "github.com/SpellingDragon/tagent/api/event" &&
				path != "github.com/SpellingDragon/tagent/api/view" {
				t.Errorf("%s imports disallowed internal package %q", name, path)
			}
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if retired[d.Name.Name] {
					t.Errorf("%s still declares retired func %q", name, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if retired[s.Name.Name] {
							t.Errorf("%s still declares retired type %q", name, s.Name.Name)
						}
						if s.Name.Name == "ModuleEnv" {
							foundModuleEnv = true
							st, ok := s.Type.(*ast.StructType)
							if !ok {
								t.Fatalf("ModuleEnv is %T, want struct", s.Type)
							}
							for _, field := range st.Fields.List {
								for _, ident := range field.Names {
									moduleEnvFields = append(moduleEnvFields, ident.Name)
								}
							}
						}
					case *ast.ValueSpec:
						for _, ident := range s.Names {
							if retired[ident.Name] {
								t.Errorf("%s still declares retired value %q", name, ident.Name)
							}
						}
					}
				}
			}
		}
	}
	wantFields := []string{"AgentID", "WorkDir", "PromptDir", "ContextWindow", "Facts", "Waker", "Committer"}
	if !foundModuleEnv || !slices.Equal(moduleEnvFields, wantFields) {
		t.Errorf("ModuleEnv fields = %v (found=%v), want %v", moduleEnvFields, foundModuleEnv, wantFields)
	}
}
