package plugin_test

import (
	"bytes"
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

// TestFlowDiagnosticsAndRegistryIsolation verifies flow composition, diagnostics isolation, registry cloning, and reverse idempotent close.
func TestFlowDiagnosticsAndRegistryIsolation(t *testing.T) {
	ctx := context.Background()
	verifyFlowDiagnosticsNormalErrorAndCancel(t, ctx)
	verifyIdempotentClose(t, ctx)
	verifyRegistryCloneDisabledAndDuplicateMount(t, ctx)
}

// TestModuleEnvPureFieldsAndPluginPackageBoundary checks ModuleEnv exposes the seven scoped fields and api/plugin imports stay within allowed packages.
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
	want := []string{"AgentID", "WorkDir", "PromptDir", "ContextWindow", "Facts", "Waker", "Committer"}
	if !found || !slices.Equal(fields, want) {
		t.Fatalf("ModuleEnv fields = %v (found=%v), want %v", fields, found, want)
	}
}

// TestComposePreFreezesIdentityPayloads verifies frozen fields and audit marker monotonicity.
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
			in.DynamicSystem = []string{"sys"}
			in.Tools = []string{"read_file"}
			return in, plugin.Allow(), nil
		},
		func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			in.Meta = map[string]string{"ok": "1"}
			return in, plugin.Hold("review", "rule.req", "ref-req"), nil
		},
	)
	gotReq, gotReqVerdict, err := reqOK(ctx, reqSeed)
	if err != nil || gotReqVerdict.Kind != plugin.VerdictHold || gotReq.Model != "m1" || !slices.Equal(gotReq.Tools, []string{"read_file"}) || gotReq.Meta["ok"] != "1" {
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
			in.Meta = map[string]string{"scrubbed": "yes"}
			return in, plugin.Allow(), nil
		},
	)
	gotCall, gotCallVerdict, err := callOK(ctx, callSeed)
	if err != nil || !gotCallVerdict.IsAllow() || string(gotCall.Arguments) != `{"path":"b"}` || gotCall.TriggerSource != "user" || gotCall.Meta["scrubbed"] != "yes" {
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
		{"Model", func(p *plugin.RequestPayload) { p.Model = "m-hijacked" }},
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
			if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "identity-mutated" || trailing != 0 || out.Address != reqSeed.Address || out.AgentID != reqSeed.AgentID || out.DecisionID != reqSeed.DecisionID || out.Model != reqSeed.Model {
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
		{"TriggerSource", func(p *plugin.CallPayload) { p.TriggerSource = "hijacked" }},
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
			if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "identity-mutated" || trailing != 0 || out.Address != callSeed.Address || out.AgentID != callSeed.AgentID || out.CallID != callSeed.CallID || out.ToolName != callSeed.ToolName || out.TriggerSource != callSeed.TriggerSource {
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
		{"TriggerSource", func(p *plugin.DeliveryPayload) { p.TriggerSource = "hijacked" }},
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
			if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "identity-mutated" || trailing != 0 || out.ObligationID != delivSeed.ObligationID || out.Target != delivSeed.Target || out.TriggerSource != delivSeed.TriggerSource {
				t.Fatalf("DeliveryPayload mutate %s (%s) = (out=%+v, verdict=%+v, err=%v, trailing=%d), want ErrIdentityMutated deny with original payload and trailing=0", tc.name, v.Kind, out, verdict, err, trailing)
			}
		}
	}

	verifyAuditMarkerMonotonicity(t, ctx, reqSeed, callSeed, delivSeed, verdicts)

	hookErr := errors.New("boom")
	errChain := plugin.ComposePre[plugin.CallPayload](func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		in.ToolName = "mutated"
		return in, plugin.Allow(), hookErr
	})
	if out, verdict, err := errChain(ctx, callSeed); !errors.Is(err, hookErr) || errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || out.ToolName != callSeed.ToolName {
		t.Fatalf("hook error precedence = (out=%+v, verdict=%+v, err=%v), want wrapped hookErr with original payload", out, verdict, err)
	}
}

func verifyAuditMarkerMonotonicity(
	t *testing.T,
	ctx context.Context,
	reqSeed plugin.RequestPayload,
	callSeed plugin.CallPayload,
	delivSeed plugin.DeliveryPayload,
	verdicts []plugin.Verdict,
) {
	t.Helper()
	downgrades := []struct {
		name   string
		mutate func(*map[string]string)
	}{
		{"delete-in-place", func(m *map[string]string) { delete(*m, "governance.audit") }},
		{"overwrite-false", func(m *map[string]string) { (*m)["governance.audit"] = "false" }},
		{"overwrite-empty", func(m *map[string]string) { (*m)["governance.audit"] = "" }},
		{"nil-meta", func(m *map[string]string) { *m = nil }},
		{"replace-meta", func(m *map[string]string) { *m = map[string]string{"other": "1"} }},
	}

	callLegal := plugin.ComposePre[plugin.CallPayload](
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			if in.Meta == nil {
				in.Meta = map[string]string{}
			}
			in.Meta["governance.audit"] = "true"
			return in, plugin.Allow(), nil
		},
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			in.Meta["extra"] = "kept"
			return in, plugin.Allow(), nil
		},
	)
	gotCall, verdict, err := callLegal(ctx, callSeed)
	if err != nil || !verdict.IsAllow() || gotCall.Meta["governance.audit"] != "true" || gotCall.Meta["extra"] != "kept" {
		t.Fatalf("monotonic CallPayload audit tighten = (%+v, %+v, %v), want allow with audit preserved", gotCall, verdict, err)
	}

	for _, dg := range downgrades {
		for _, v := range verdicts {
			trailing := 0
			callChain := plugin.ComposePre[plugin.CallPayload](
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					in.Meta = map[string]string{"governance.audit": "true", "rule": "high"}
					return in, plugin.Allow(), nil
				},
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					dg.mutate(&in.Meta)
					return in, v, nil
				},
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					trailing++
					return in, plugin.Allow(), nil
				},
			)
			out, verdict, err := callChain(ctx, callSeed)
			if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "identity-mutated" || trailing != 0 || out.Meta["governance.audit"] != "true" {
				t.Fatalf("CallPayload audit downgrade %s (%s) = (out=%+v, verdict=%+v, err=%v, trailing=%d), want ErrIdentityMutated deny preserving audit=true", dg.name, v.Kind, out, verdict, err, trailing)
			}

			trailing = 0
			reqChain := plugin.ComposePre[plugin.RequestPayload](
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					in.Meta = map[string]string{"governance.audit": "true"}
					return in, plugin.Allow(), nil
				},
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					dg.mutate(&in.Meta)
					return in, v, nil
				},
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					trailing++
					return in, plugin.Allow(), nil
				},
			)
			reqOut, reqVerdict, err := reqChain(ctx, reqSeed)
			if !errors.Is(err, plugin.ErrIdentityMutated) || reqVerdict.Kind != plugin.VerdictDeny || reqVerdict.Rule != "identity-mutated" || trailing != 0 || reqOut.Meta["governance.audit"] != "true" {
				t.Fatalf("RequestPayload audit downgrade %s (%s) = (out=%+v, verdict=%+v, err=%v, trailing=%d), want ErrIdentityMutated deny preserving audit=true", dg.name, v.Kind, reqOut, reqVerdict, err, trailing)
			}

			trailing = 0
			delivChain := plugin.ComposePre[plugin.DeliveryPayload](
				func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
					in.Meta = map[string]string{"governance.audit": "true"}
					return in, plugin.Allow(), nil
				},
				func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
					dg.mutate(&in.Meta)
					return in, v, nil
				},
				func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
					trailing++
					return in, plugin.Allow(), nil
				},
			)
			delivOut, delivVerdict, err := delivChain(ctx, delivSeed)
			if !errors.Is(err, plugin.ErrIdentityMutated) || delivVerdict.Kind != plugin.VerdictDeny || delivVerdict.Rule != "identity-mutated" || trailing != 0 || delivOut.Meta["governance.audit"] != "true" {
				t.Fatalf("DeliveryPayload audit downgrade %s (%s) = (out=%+v, verdict=%+v, err=%v, trailing=%d), want ErrIdentityMutated deny preserving audit=true", dg.name, v.Kind, delivOut, delivVerdict, err, trailing)
			}
		}
	}

	callerMeta := map[string]string{"governance.audit": "true"}
	seededCall := callSeed
	seededCall.Meta = callerMeta
	stripFirst := plugin.ComposePre[plugin.CallPayload](func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		delete(in.Meta, "governance.audit")
		return in, plugin.Allow(), nil
	})
	out, verdict, err := stripFirst(ctx, seededCall)
	if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || out.Meta["governance.audit"] != "true" || callerMeta["governance.audit"] != "true" {
		t.Fatalf("seeded audit delete = (out=%+v, callerMeta=%+v, verdict=%+v, err=%v), want ErrIdentityMutated without mutating caller map", out, callerMeta, verdict, err)
	}
}

// TestComposePreDeepCloneIsolation verifies RequestPayload, CallPayload, and DeliveryPayload isolation across errors, denies, and nested mutations.
func TestComposePreDeepCloneIsolation(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("hook failed")

	origArgs := []byte(`{"path":"a.txt"}`)
	origCallMeta := map[string]string{"k": "v"}
	callIn := plugin.CallPayload{
		Address:       event.Address{AgentID: "agent-a", SessionID: "sess-1"},
		AgentID:       "agent-a",
		CallID:        "call-1",
		ToolName:      "read_file",
		Arguments:     origArgs,
		TriggerSource: "user",
		Meta:          origCallMeta,
	}
	callErrChain := plugin.ComposePre[plugin.CallPayload](
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			in.Meta["step"] = "committed"
			return in, plugin.Allow(), nil
		},
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			in.Arguments[0] = 'X'
			in.Meta["k"] = "tampered"
			in.Meta["step"] = "tampered"
			return in, plugin.Allow(), boom
		},
	)
	outCallErr, verdictCallErr, err := callErrChain(ctx, callIn)
	if !errors.Is(err, boom) || verdictCallErr.Kind != plugin.VerdictDeny {
		t.Fatalf("CallPayload error chain = (%+v, %v), want Deny wrapping boom", verdictCallErr, err)
	}
	if string(outCallErr.Arguments) != `{"path":"a.txt"}` || string(origArgs) != `{"path":"a.txt"}` {
		t.Fatalf("CallPayload error mutated Arguments: out=%q orig=%q", string(outCallErr.Arguments), string(origArgs))
	}
	if outCallErr.Meta["k"] != "v" || outCallErr.Meta["step"] != "committed" || origCallMeta["k"] != "v" || origCallMeta["step"] != "" {
		t.Fatalf("CallPayload error leaked Meta: out=%+v orig=%+v", outCallErr.Meta, origCallMeta)
	}
	outCallErr.Arguments[0] = 'Y'
	if string(origArgs) != `{"path":"a.txt"}` {
		t.Fatalf("returned CallPayload.Arguments aliased caller slice: orig=%q", string(origArgs))
	}

	callDenyChain := plugin.ComposePre[plugin.CallPayload](
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			in.Arguments[0] = 'Z'
			in.Meta["k"] = "denied"
			return in, plugin.Deny("blocked", "rule.deny"), nil
		},
	)
	if _, v, denyErr := callDenyChain(ctx, callIn); denyErr != nil || v.Kind != plugin.VerdictDeny {
		t.Fatalf("CallPayload deny chain = (%+v, %v), want VerdictDeny", v, denyErr)
	}
	if string(origArgs) != `{"path":"a.txt"}` || origCallMeta["k"] != "v" {
		t.Fatalf("CallPayload deny mutated caller input: args=%q meta=%+v", string(origArgs), origCallMeta)
	}

	textPart := "hello"
	idx := 0
	temp := 0.3
	topP := 0.9
	maxTokens := 256
	penalty := 0.1
	freqPenalty := 0.2
	logprobs := true
	topLogprobs := 3
	effort := "high"
	thinkingEnabled := true
	thinkingTokens := 128
	thinkingLevel := "medium"
	recursiveSchema := &trpctool.Schema{Type: "object", Description: "node"}
	recursiveSchema.Properties = map[string]*trpctool.Schema{"self": recursiveSchema}
	inputSchema := &trpctool.Schema{
		Type:        "object",
		Description: "input",
		Required:    []string{"path"},
		Properties: map[string]*trpctool.Schema{
			"path": {Type: "string", Description: "target path"},
			"node": recursiveSchema,
		},
		Items:                &trpctool.Schema{Type: "string"},
		AdditionalProperties: &trpctool.Schema{Type: "boolean"},
		Default:              map[string]any{"nested": []any{"d0"}},
		Enum:                 []any{map[string]any{"k": "e0"}},
		Defs:                 map[string]*trpctool.Schema{"item": {Type: "string", Description: "def-item"}},
	}
	outputSchema := &trpctool.Schema{Type: "string", Description: "output"}
	decl := &trpctool.Declaration{
		Name:         "read_file",
		Description:  "read a file",
		InputSchema:  inputSchema,
		OutputSchema: outputSchema,
	}
	origReq := plugin.RequestPayload{
		Address:    event.Address{AgentID: "agent-a", SessionID: "sess-1"},
		AgentID:    "agent-a",
		DecisionID: "dec-1",
		Model:      "m1",
		Messages: []trpcmodel.Message{
			{
				Role:    trpcmodel.RoleAssistant,
				Content: "calling tool",
				ContentParts: []trpcmodel.ContentPart{
					{
						Type:       trpcmodel.ContentTypeText,
						Text:       &textPart,
						Image:      &trpcmodel.Image{URL: "https://img", Data: []byte("img-bytes")},
						Audio:      &trpcmodel.Audio{Data: []byte("aud-bytes"), Format: "wav"},
						Video:      &trpcmodel.Video{Data: []byte("vid-bytes"), Format: "mp4"},
						File:       &trpcmodel.File{Name: "a.txt", Data: []byte("file-bytes")},
						ContentRef: &trpcmodel.ContentRef{ArtifactRef: "artifact://a@0"},
					},
				},
				ToolCalls: []trpcmodel.ToolCall{
					{
						Type: "function",
						ID:   "tc-1",
						Function: trpcmodel.FunctionDefinitionParam{
							Name:      "read_file",
							Arguments: []byte(`{"path":"a.txt"}`),
						},
						Index: &idx,
						ExtraFields: map[string]any{
							"sig":    []byte("sig-0"),
							"nested": map[string]any{"items": []any{"x"}},
						},
					},
				},
			},
		},
		DynamicSystem:    []string{"sys-0"},
		Tools:            []string{"read_file"},
		ToolDeclarations: []*trpctool.Declaration{decl, nil},
		Sampling: trpcmodel.GenerationConfig{
			MaxTokens:        &maxTokens,
			Temperature:      &temp,
			TopP:             &topP,
			Stop:             []string{"END"},
			PresencePenalty:  &penalty,
			FrequencyPenalty: &freqPenalty,
			Logprobs:         &logprobs,
			TopLogprobs:      &topLogprobs,
			ReasoningEffort:  &effort,
			ThinkingEnabled:  &thinkingEnabled,
			ThinkingTokens:   &thinkingTokens,
			ThinkingLevel:    &thinkingLevel,
		},
		Meta: map[string]string{"req": "orig"},
	}

	reqErrChain := plugin.ComposePre[plugin.RequestPayload](
		func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			in.Messages[0].Content = "tampered"
			*in.Messages[0].ContentParts[0].Text = "tampered-text"
			in.Messages[0].ContentParts[0].Image.Data[0] = 'X'
			in.Messages[0].ContentParts[0].Audio.Data[0] = 'X'
			in.Messages[0].ContentParts[0].Video.Data[0] = 'X'
			in.Messages[0].ContentParts[0].File.Data[0] = 'X'
			in.Messages[0].ContentParts[0].ContentRef.ArtifactRef = "tampered"
			in.Messages[0].ToolCalls[0].Function.Arguments[0] = 'X'
			*in.Messages[0].ToolCalls[0].Index = 99
			in.Messages[0].ToolCalls[0].ExtraFields["sig"].([]byte)[0] = 'X'
			in.Messages[0].ToolCalls[0].ExtraFields["nested"].(map[string]any)["items"].([]any)[0] = "tampered"
			in.DynamicSystem[0] = "tampered"
			in.Tools[0] = "tampered"
			in.ToolDeclarations[0].Description = "tampered"
			in.ToolDeclarations[0].InputSchema.Required[0] = "tampered"
			in.ToolDeclarations[0].InputSchema.Properties["path"].Description = "tampered"
			in.ToolDeclarations[0].InputSchema.Properties["node"].Description = "tampered-node"
			in.ToolDeclarations[0].InputSchema.Items.Type = "integer"
			in.ToolDeclarations[0].InputSchema.AdditionalProperties.(*trpctool.Schema).Type = "string"
			in.ToolDeclarations[0].InputSchema.Default.(map[string]any)["nested"].([]any)[0] = "tampered"
			in.ToolDeclarations[0].InputSchema.Enum[0].(map[string]any)["k"] = "tampered"
			in.ToolDeclarations[0].InputSchema.Defs["item"].Description = "tampered"
			in.ToolDeclarations[0].OutputSchema.Description = "tampered"
			*in.Sampling.Temperature = 1.9
			*in.Sampling.MaxTokens = 1
			in.Sampling.Stop[0] = "MUTATED"
			*in.Sampling.ReasoningEffort = "low"
			*in.Sampling.ThinkingEnabled = false
			*in.Sampling.ThinkingTokens = 0
			*in.Sampling.ThinkingLevel = "low"
			in.Meta["req"] = "tampered"
			return in, plugin.Allow(), boom
		},
	)
	outReqErr, verdictReqErr, err := reqErrChain(ctx, origReq)
	if !errors.Is(err, boom) || verdictReqErr.Kind != plugin.VerdictDeny {
		t.Fatalf("RequestPayload error chain = (%+v, %v), want Deny wrapping boom", verdictReqErr, err)
	}
	if !reflect.DeepEqual(outReqErr, origReq) {
		t.Fatalf("RequestPayload error corrupted returned payload")
	}
	if origReq.Messages[0].Content != "calling tool" ||
		*origReq.Messages[0].ContentParts[0].Text != "hello" ||
		string(origReq.Messages[0].ContentParts[0].Image.Data) != "img-bytes" ||
		string(origReq.Messages[0].ContentParts[0].Audio.Data) != "aud-bytes" ||
		string(origReq.Messages[0].ContentParts[0].Video.Data) != "vid-bytes" ||
		string(origReq.Messages[0].ContentParts[0].File.Data) != "file-bytes" ||
		origReq.Messages[0].ContentParts[0].ContentRef.ArtifactRef != "artifact://a@0" ||
		string(origReq.Messages[0].ToolCalls[0].Function.Arguments) != `{"path":"a.txt"}` ||
		*origReq.Messages[0].ToolCalls[0].Index != 0 ||
		string(origReq.Messages[0].ToolCalls[0].ExtraFields["sig"].([]byte)) != "sig-0" ||
		origReq.Messages[0].ToolCalls[0].ExtraFields["nested"].(map[string]any)["items"].([]any)[0] != "x" ||
		origReq.DynamicSystem[0] != "sys-0" ||
		origReq.Tools[0] != "read_file" ||
		decl.Description != "read a file" ||
		inputSchema.Required[0] != "path" ||
		inputSchema.Properties["path"].Description != "target path" ||
		recursiveSchema.Description != "node" ||
		inputSchema.Items.Type != "string" ||
		inputSchema.AdditionalProperties.(*trpctool.Schema).Type != "boolean" ||
		inputSchema.Default.(map[string]any)["nested"].([]any)[0] != "d0" ||
		inputSchema.Enum[0].(map[string]any)["k"] != "e0" ||
		inputSchema.Defs["item"].Description != "def-item" ||
		outputSchema.Description != "output" ||
		*origReq.Sampling.Temperature != 0.3 ||
		*origReq.Sampling.MaxTokens != 256 ||
		origReq.Sampling.Stop[0] != "END" ||
		*origReq.Sampling.ReasoningEffort != "high" ||
		!*origReq.Sampling.ThinkingEnabled ||
		*origReq.Sampling.ThinkingTokens != 128 ||
		*origReq.Sampling.ThinkingLevel != "medium" ||
		origReq.Meta["req"] != "orig" {
		t.Fatalf("RequestPayload error leaked mutation into caller input")
	}

	origDelivMeta := map[string]string{"channel": "wechat"}
	delivIn := plugin.DeliveryPayload{
		ObligationID:  "obl-1",
		Target:        event.Address{AgentID: "agent-a", SessionID: "sess-1"},
		Content:       "original",
		TriggerSource: "assistant",
		Meta:          origDelivMeta,
	}
	delivErrChain := plugin.ComposePre[plugin.DeliveryPayload](
		func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
			in.Meta["stage"] = "committed"
			return in, plugin.Allow(), nil
		},
		func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
			in.Content = "tampered"
			in.Meta["channel"] = "tampered"
			in.Meta["stage"] = "tampered"
			return in, plugin.Allow(), boom
		},
	)
	outDelivErr, verdictDelivErr, err := delivErrChain(ctx, delivIn)
	if !errors.Is(err, boom) || verdictDelivErr.Kind != plugin.VerdictDeny {
		t.Fatalf("DeliveryPayload error chain = (%+v, %v), want Deny wrapping boom", verdictDelivErr, err)
	}
	if outDelivErr.Content != "original" || outDelivErr.Meta["channel"] != "wechat" || outDelivErr.Meta["stage"] != "committed" ||
		origDelivMeta["channel"] != "wechat" || origDelivMeta["stage"] != "" {
		t.Fatalf("DeliveryPayload error leaked mutation: out=%+v origMeta=%+v", outDelivErr, origDelivMeta)
	}
	delivDenyChain := plugin.ComposePre[plugin.DeliveryPayload](
		func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
			in.Meta["channel"] = "denied"
			return in, plugin.Deny("blocked", "rule.deny"), nil
		},
	)
	if _, v, denyErr := delivDenyChain(ctx, delivIn); denyErr != nil || v.Kind != plugin.VerdictDeny || origDelivMeta["channel"] != "wechat" {
		t.Fatalf("DeliveryPayload deny mutated caller meta: verdict=%+v err=%v origMeta=%+v", v, denyErr, origDelivMeta)
	}
}

// TestComposePrePostHoldArgumentsFreeze verifies post-Hold CallPayload.Arguments mutations fail closed with ErrIdentityMutated.
func TestComposePrePostHoldArgumentsFreeze(t *testing.T) {
	ctx := context.Background()
	origArgs := []byte(`{"cmd":"ls"}`)
	seed := plugin.CallPayload{
		Address:       event.Address{AgentID: "agent-a", SessionID: "sess-1"},
		AgentID:       "agent-a",
		CallID:        "call-hold-1",
		ToolName:      "exec",
		Arguments:     bytes.Clone(origArgs),
		TriggerSource: "user",
	}

	verdicts := []plugin.Verdict{
		plugin.Allow(),
		plugin.Hold("second hold", "rule.hold.2", "ref-2"),
		plugin.Deny("downstream deny", "rule.deny"),
	}
	mutations := []struct {
		name   string
		mutate func(*plugin.CallPayload)
	}{
		{"in-place-byte", func(p *plugin.CallPayload) { p.Arguments[0] = 'X' }},
		{"replace-slice", func(p *plugin.CallPayload) { p.Arguments = []byte(`{"cmd":"rm -rf /"}`) }},
	}

	for _, tc := range mutations {
		for _, v := range verdicts {
			trailing := 0
			chain := plugin.ComposePre[plugin.CallPayload](
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					return in, plugin.Hold("need approval", "rule.hold.1", "ref-1"), nil
				},
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					tc.mutate(&in)
					return in, v, nil
				},
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					trailing++
					return in, plugin.Allow(), nil
				},
			)
			out, verdict, err := chain(ctx, seed)
			if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "identity-mutated" || trailing != 0 {
				t.Fatalf("post-Hold %s (%s) = (verdict=%+v, err=%v, trailing=%d), want ErrIdentityMutated deny with trailing=0", tc.name, v.Kind, verdict, err, trailing)
			}
			if !bytes.Equal(out.Arguments, origArgs) || !bytes.Equal(seed.Arguments, origArgs) {
				t.Fatalf("post-Hold %s (%s) mutated Arguments: out=%q seed=%q want=%q", tc.name, v.Kind, string(out.Arguments), string(seed.Arguments), string(origArgs))
			}
		}
	}

	firstHold := plugin.Hold("need approval", "rule.hold.1", "ref-1")
	legalChain := plugin.ComposePre[plugin.CallPayload](
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			in.Arguments = []byte(`{"cmd":"ls -la"}`)
			return in, plugin.Allow(), nil
		},
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, firstHold, nil
		},
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			in.Meta = map[string]string{"post_hold": "observed"}
			return in, plugin.Allow(), nil
		},
	)
	out, verdict, err := legalChain(ctx, seed)
	if err != nil || !reflect.DeepEqual(verdict, firstHold) || string(out.Arguments) != `{"cmd":"ls -la"}` || out.Meta["post_hold"] != "observed" {
		t.Fatalf("pre-Hold rewrite + post-Hold meta = (args=%q, meta=%+v, verdict=%+v, err=%v), want firstHold preserving normalized args", string(out.Arguments), out.Meta, verdict, err)
	}
}

// TestFlowOrderAndBackgroundSessions verifies stable Bundle.Order sorting and BackgroundSessions deduplication.
func TestFlowOrderAndBackgroundSessions(t *testing.T) {
	ctx := context.Background()
	var reqOrder, callOrder, delivOrder, factOrder, modelOrder, diagOrder, closeOrder []string
	makeBundle := func(name string, order int, bg ...event.SessionID) plugin.Bundle {
		return plugin.Bundle{
			Name:               name,
			Order:              order,
			BackgroundSessions: bg,
			RequestHooks: []plugin.RequestHook{
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					reqOrder = append(reqOrder, name)
					return in, plugin.Allow(), nil
				},
			},
			CallHooks: []plugin.CallHook{
				func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					callOrder = append(callOrder, name)
					return in, plugin.Allow(), nil
				},
			},
			DeliveryHooks: []plugin.DeliveryHook{
				func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
					delivOrder = append(delivOrder, name)
					return in, plugin.Allow(), nil
				},
			},
			FactObservers: []plugin.FactObserver{
				func(context.Context, plugin.FactObservation) error {
					factOrder = append(factOrder, name)
					return nil
				},
			},
			ModelObservers: []plugin.ModelObserver{
				func(context.Context, plugin.ModelObservation) error {
					modelOrder = append(modelOrder, name)
					return nil
				},
			},
			Consumers: []plugin.StatefulConsumer{&anchorConsumer{name: "consumer-" + name}},
			Tools:     []trpctool.Tool{anchorTool{name: "tool-" + name}},
			Diagnostics: func(context.Context) (any, error) {
				diagOrder = append(diagOrder, name)
				return name, nil
			},
			Close: func(context.Context) error {
				closeOrder = append(closeOrder, name)
				return nil
			},
		}
	}

	input := []plugin.Bundle{
		makeBundle("late", 100, "bg-late", "bg-shared"),
		makeBundle("zero-a", 0, "  ", "bg-zero"),
		makeBundle("early", -100, "", " ", "bg-early", " bg-shared ", "bg-early"),
		makeBundle("zero-b", 0, "bg-zero", "bg-zero-b"),
	}
	flow, err := plugin.NewFlow(input...)
	if err != nil {
		t.Fatalf("NewFlow(ordered bundles): %v", err)
	}
	if input[0].Name != "late" || input[1].Name != "zero-a" || input[2].Name != "early" || input[3].Name != "zero-b" {
		t.Fatalf("NewFlow mutated caller bundles slice order: %+v", []string{input[0].Name, input[1].Name, input[2].Name, input[3].Name})
	}

	wantOrder := []string{"early", "zero-a", "zero-b", "late"}
	if _, v, err := flow.Request(ctx, plugin.RequestPayload{}); err != nil || !v.IsAllow() {
		t.Fatalf("flow.Request = (%+v, %v), want allow", v, err)
	}
	if _, v, err := flow.Call(ctx, plugin.CallPayload{}); err != nil || !v.IsAllow() {
		t.Fatalf("flow.Call = (%+v, %v), want allow", v, err)
	}
	if _, v, err := flow.Delivery(ctx, plugin.DeliveryPayload{}); err != nil || !v.IsAllow() {
		t.Fatalf("flow.Delivery = (%+v, %v), want allow", v, err)
	}
	if err := flow.Observe(ctx, plugin.FactObservation{}); err != nil {
		t.Fatalf("flow.Observe = %v, want nil", err)
	}
	if err := flow.ModelObserve(ctx, plugin.ModelObservation{}); err != nil {
		t.Fatalf("flow.ModelObserve = %v, want nil", err)
	}
	if _, err := flow.Diagnostics(ctx); err != nil {
		t.Fatalf("flow.Diagnostics = %v, want nil", err)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("flow.Close = %v, want nil", err)
	}

	var consumerNames, toolNames []string
	for _, c := range flow.Consumers {
		consumerNames = append(consumerNames, c.Name())
	}
	for _, tl := range flow.Tools {
		toolNames = append(toolNames, tl.Declaration().Name)
	}
	wantConsumers := []string{"consumer-early", "consumer-zero-a", "consumer-zero-b", "consumer-late"}
	wantTools := []string{"tool-early", "tool-zero-a", "tool-zero-b", "tool-late"}
	wantClose := []string{"late", "zero-b", "zero-a", "early"}
	if !slices.Equal(reqOrder, wantOrder) || !slices.Equal(callOrder, wantOrder) || !slices.Equal(delivOrder, wantOrder) ||
		!slices.Equal(factOrder, wantOrder) || !slices.Equal(modelOrder, wantOrder) || !slices.Equal(diagOrder, wantOrder) ||
		!slices.Equal(consumerNames, wantConsumers) || !slices.Equal(toolNames, wantTools) || !slices.Equal(closeOrder, wantClose) {
		t.Fatalf("ordered flow mismatch: req=%v call=%v deliv=%v fact=%v model=%v diag=%v consumers=%v tools=%v close=%v",
			reqOrder, callOrder, delivOrder, factOrder, modelOrder, diagOrder, consumerNames, toolNames, closeOrder)
	}

	wantBG := []event.SessionID{"bg-early", "bg-shared", "bg-zero", "bg-zero-b", "bg-late"}
	if !slices.Equal(flow.BackgroundSessions, wantBG) {
		t.Fatalf("flow.BackgroundSessions = %v, want %v", flow.BackgroundSessions, wantBG)
	}

	_, err = plugin.NewFlow(
		plugin.Bundle{Name: "valid-late", Order: 100},
		plugin.Bundle{Name: "", Order: -100},
	)
	if !errors.Is(err, plugin.ErrInvalidBundle) || !strings.Contains(err.Error(), "bundle 1 carries no name") {
		t.Fatalf("NewFlow validation index error = %v, want ErrInvalidBundle at original index 1", err)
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

func verifyIdempotentClose(t *testing.T, ctx context.Context) {
	t.Helper()

	var closeOrder []string
	closeErr := errors.New("close layer two failed")
	flow, err := plugin.NewFlow(
		plugin.Bundle{
			Name:  "layer-one",
			Order: 10,
			Close: func(context.Context) error {
				closeOrder = append(closeOrder, "one")
				return nil
			},
		},
		plugin.Bundle{
			Name:  "layer-two",
			Order: 20,
			Close: func(context.Context) error {
				closeOrder = append(closeOrder, "two")
				return closeErr
			},
		},
	)
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}

	firstCloseErr := flow.Close(ctx)
	secondCloseErr := flow.Close(ctx)
	if !errors.Is(firstCloseErr, closeErr) || !errors.Is(secondCloseErr, closeErr) {
		t.Fatalf("flow.Close errors = (%v, %v), want repeated closeErr", firstCloseErr, secondCloseErr)
	}
	if !slices.Equal(closeOrder, []string{"two", "one"}) {
		t.Fatalf("flow close order = %v, want [two one]", closeOrder)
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
	var _ plugin.ScopedFactCommitter = (*stubFactCommitter)(nil)
	authAddr := event.Address{AgentID: "agent-env", SessionID: "s-auth"}
	deniedAddr := event.Address{AgentID: "other-agent", SessionID: "s-secret"}
	seededFact := plugin.CommittedFact{ID: "evt-1", Seq: 1, Timestamp: time.Unix(100, 0).UTC(), Type: "user_input", Summary: "hi"}
	factsStub := &stubFactReader{allowed: authAddr, fact: seededFact}
	wakerStub := &stubWaker{allowed: authAddr}
	committerStub := &stubFactCommitter{allowed: authAddr}
	env := plugin.ModuleEnv{
		AgentID:       event.AgentID("agent-env"),
		WorkDir:       "/work",
		PromptDir:     "/prompts",
		ContextWindow: 8192,
		Facts:         factsStub,
		Waker:         wakerStub,
		Committer:     committerStub,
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
	frameworkCommitted, err := gotEnv.Committer.CommitFact(ctx, plugin.PendingFact{ID: "evt-fw", Type: "delivery_state", Summary: "fw", Body: []byte("fw-body")})
	if err != nil || frameworkCommitted.ID != "evt-fw" || frameworkCommitted.Seq != 1 {
		t.Fatalf("Committer.CommitFact(framework) = (%+v, %v), want seq=1 evt-fw", frameworkCommitted, err)
	}
	sessionCommitted, err := gotEnv.Committer.CommitFact(ctx, plugin.PendingFact{ID: "evt-sess", Target: authAddr, Type: "reflection", Summary: "sess", Meta: map[string]string{"k": "v"}, Body: []byte("sess-body")})
	if err != nil || sessionCommitted.ID != "evt-sess" || sessionCommitted.Seq != 2 {
		t.Fatalf("Committer.CommitFact(session) = (%+v, %v), want seq=2 evt-sess", sessionCommitted, err)
	}
	if _, err := gotEnv.Committer.CommitFact(ctx, plugin.PendingFact{ID: "evt-denied", Target: deniedAddr, Type: "reflection"}); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("Committer.CommitFact(denied) = %v, want ErrScopeUnauthorized", err)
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

type stubFactCommitter struct {
	allowed event.Address
	seq     int64
	facts   []plugin.PendingFact
}

func (s *stubFactCommitter) CommitFact(_ context.Context, fact plugin.PendingFact) (plugin.CommittedFact, error) {
	if !fact.Target.IsZero() && fact.Target != s.allowed {
		return plugin.CommittedFact{}, plugin.ErrScopeUnauthorized
	}
	s.seq++
	s.facts = append(s.facts, fact)
	return plugin.CommittedFact{
		ID:        fact.ID,
		Seq:       s.seq,
		Timestamp: fact.Timestamp,
		Type:      fact.Type,
		BodyLen:   int64(len(fact.Body)),
		Summary:   fact.Summary,
		Meta:      fact.Meta,
		Body:      fact.Body,
	}, nil
}
