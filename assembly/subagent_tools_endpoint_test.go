package assembly

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	tagentexec "github.com/SpellingDragon/tagent/tool/exec"
	"github.com/SpellingDragon/tagent/tool/subagent"

	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// w4RepoRoot locates the repository root from the assembly package test directory.
func w4RepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	return filepath.Dir(wd)
}

// w4ForbiddenSubagentReferences audits tool/subagent sources for the physical
// continuation and capture islands and forbidden reverse imports.
func w4ForbiddenSubagentReferences(t *testing.T, root string) []string {
	t.Helper()
	dir := filepath.Join(root, "tool", "subagent")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read tool/subagent directory: %v", err)
	}
	forbidden := []string{
		"continuation" + "Table",
		"Continu" + "ations",
		"with" + "Capture",
		"seal" + "Capture",
	}
	fset := token.NewFileSet()
	var found []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read %s: %v", path, readErr)
		}
		text := string(raw)
		for _, symbol := range forbidden {
			if strings.Contains(text, symbol) {
				found = append(found, entry.Name()+" references "+symbol)
			}
		}
		parsed, parseErr := parser.ParseFile(fset, path, raw, parser.ImportsOnly)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}
		for _, imp := range parsed.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(impPath, "github.com/SpellingDragon/tagent/features/") ||
				impPath == "github.com/SpellingDragon/tagent/assembly" ||
				strings.HasPrefix(impPath, "github.com/SpellingDragon/tagent/assembly/") {
				found = append(found, entry.Name()+" imports "+impPath)
			}
		}
	}
	return found
}

// w4Model is a scripted native model that records every request it receives.
type w4Model struct {
	name     string
	mu       sync.Mutex
	next     int
	requests []model.Request
	step     func(index int, req model.Request) model.Message
}

// GenerateContent records the request and streams the scripted response.
func (m *w4Model) GenerateContent(_ context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	copied := *req
	copied.Messages = append([]model.Message(nil), req.Messages...)
	copied.ToolOrder = append([]string(nil), req.ToolOrder...)
	index := m.next
	m.next++
	m.requests = append(m.requests, copied)
	step := m.step
	m.mu.Unlock()
	msg := model.Message{Role: model.RoleAssistant, Content: "w4-default-answer"}
	if step != nil {
		msg = step(index, copied)
	}
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Done: true, Choices: []model.Choice{{Message: msg}}}
	close(ch)
	return ch, nil
}

// Info reports the model descriptor.
func (m *w4Model) Info() model.Info { return model.Info{Name: m.name} }

// requestSnapshots reports the recorded requests as copies.
func (m *w4Model) requestSnapshots() []model.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]model.Request, len(m.requests))
	for i, req := range m.requests {
		copied := req
		copied.Messages = append([]model.Message(nil), req.Messages...)
		copied.ToolOrder = append([]string(nil), req.ToolOrder...)
		out[i] = copied
	}
	return out
}

// w4ToolCall builds one assistant tool-call message.
func w4ToolCall(callID, name, args string) model.Message {
	return model.Message{
		Role: model.RoleAssistant,
		ToolCalls: []model.ToolCall{{
			ID:       callID,
			Type:     "function",
			Function: model.FunctionDefinitionParam{Name: name, Arguments: []byte(args)},
		}},
	}
}

// w4TranscriptCalled reports whether the transcript carries a call to name.
func w4TranscriptCalled(messages []model.Message, name string) bool {
	for _, msg := range messages {
		for _, call := range msg.ToolCalls {
			if call.Function.Name == name {
				return true
			}
		}
	}
	return false
}

// w4TranscriptCalledID reports whether the transcript carries a call with callID.
func w4TranscriptCalledID(messages []model.Message, callID string) bool {
	for _, msg := range messages {
		for _, call := range msg.ToolCalls {
			if call.ID == callID {
				return true
			}
		}
	}
	return false
}

// w4ToolResult reports the tool message content for callID when present.
func w4ToolResult(messages []model.Message, callID string) (string, bool) {
	for _, msg := range messages {
		if msg.Role == model.RoleTool && msg.ToolID == callID {
			return msg.Content, true
		}
	}
	return "", false
}

// w4TranscriptCarries reports whether any message content contains marker.
func w4TranscriptCarries(messages []model.Message, marker string) bool {
	for _, msg := range messages {
		if strings.Contains(msg.Content, marker) {
			return true
		}
	}
	return false
}

// w4ToolMenu reports the tool names one request exposed, in ToolOrder order
// beside any map-only names.
func w4ToolMenu(req model.Request) []string {
	seen := map[string]bool{}
	var out []string
	for _, name := range req.ToolOrder {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for name := range req.Tools {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// w4HasName reports whether names carries target.
func w4HasName(names []string, target string) bool {
	for _, name := range names {
		if name == target {
			return true
		}
	}
	return false
}

// w4Wait waits until cond reports true or the deadline expires.
func w4Wait(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// w4HasFactType reports whether facts carries one event of kind.
func w4HasFactType(facts []event.Event, kind string) bool {
	for _, fact := range facts {
		if fact.Type == kind {
			return true
		}
	}
	return false
}

// w4CloseRun closes one assembled run inside a bounded budget.
func w4CloseRun(t *testing.T, run *Run) {
	t.Helper()
	if run == nil {
		return
	}
	if _, err := run.Close(context.Background(), agent.CloseRequest{Timeout: time.Now().Add(5 * time.Second)}); err != nil {
		t.Errorf("close assembled run: %v", err)
	}
}

// w4LastSystem reports the content of the trailing system message, or the empty string.
func w4LastSystem(messages []model.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == model.RoleSystem {
			return messages[i].Content
		}
	}
	return ""
}

// TestSubagentSingleTurnIsomorphicToolsWithoutContinuationOrCaptureIslands pins single-turn subagent tools, prompt source facts and flow inheritance.
func TestSubagentSingleTurnIsomorphicToolsWithoutContinuationOrCaptureIslands(t *testing.T) {
	var newTool func(subagent.ToolOptions) (*subagent.Tool, error) = subagent.NewTool
	var newTarget func(subagent.TargetOptions) (*subagent.Target, error) = subagent.NewTarget
	var closeTool func(*subagent.Tool, context.Context) error = (*subagent.Tool).Close
	var closeTarget func(*subagent.Target, context.Context) error = (*subagent.Target).Close
	if newTool == nil || newTarget == nil || closeTool == nil || closeTarget == nil {
		t.Fatal("subagent tool signatures did not converge")
	}

	root := w4RepoRoot(t)
	for _, rel := range []string{
		"tool/subagent/continuation.go",
		"tool/subagent/continuation_test.go",
		"tool/subagent/capture.go",
		"tool/subagent/capture_test.go",
	} {
		if _, err := os.Stat(filepath.Join(root, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists (stat err=%v), want physically deleted", rel, err)
		}
	}
	for _, finding := range w4ForbiddenSubagentReferences(t, root) {
		t.Errorf("tool/subagent carries forbidden island reference: %s", finding)
	}

	builder := subagent.Builder{Model: func(_ context.Context, name string) (model.Model, error) {
		return &w4Model{name: name}, nil
	}}
	bound, err := builder.Bind(context.Background(), &subagent.Assembly{
		Definition: subagent.Definition{Name: "worker", Model: "model-worker"},
	})
	if err != nil {
		t.Fatalf("Builder.Bind without flow: %v", err)
	}
	if bound.Flow != nil {
		t.Errorf("Builder.Bind with nil Flow bound %p, want nil so the target or issuer flow inherits", bound.Flow)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	builderPrompt := []config.FileRef{{Path: "prompts/worker.md", Kind: config.FileKindPrompt}}
	promptRoot := t.TempDir()
	promptBuilder := subagent.Builder{
		Model:        builder.Model,
		PromptSource: state.PromptSource{Root: promptRoot, Files: builderPrompt},
	}
	boundDeclared, err := promptBuilder.Bind(ctx, &subagent.Assembly{
		Definition:   subagent.Definition{Name: "worker", Model: "model-worker"},
		PromptSource: state.PromptSource{Files: []config.FileRef{{Path: "prompts/declared.md", Kind: config.FileKindPrompt}}},
	})
	if err != nil {
		t.Fatalf("Builder.Bind with declared prompt source: %v", err)
	}
	if len(boundDeclared.PromptSource.Files) != 1 || boundDeclared.PromptSource.Files[0].Path != "prompts/declared.md" {
		t.Errorf("bound declared prompt source = %+v, want the declared prompt file", boundDeclared.PromptSource)
	}
	if boundDeclared.PromptSource.Root != promptRoot {
		t.Errorf("bound prompt root = %q, want %q", boundDeclared.PromptSource.Root, promptRoot)
	}
	boundFallback, err := promptBuilder.Bind(ctx, &subagent.Assembly{
		Definition: subagent.Definition{Name: "worker", Model: "model-worker"},
	})
	if err != nil {
		t.Fatalf("Builder.Bind with builder prompt source: %v", err)
	}
	if len(boundFallback.PromptSource.Files) != 1 || boundFallback.PromptSource.Files[0].Path != "prompts/worker.md" {
		t.Errorf("bound fallback prompt source = %+v, want the builder prompt file", boundFallback.PromptSource)
	}
	builderPrompt[0].Path = "prompts/mutated.md"
	if boundFallback.PromptSource.Files[0].Path != "prompts/worker.md" {
		t.Errorf("bound prompt source aliases the builder slice: %+v", boundFallback.PromptSource.Files)
	}

	rootDir := t.TempDir()
	const actionPromptName = "action_prompt.md"
	const actionPromptText = "action prompt guidance"
	if err := os.WriteFile(filepath.Join(rootDir, actionPromptName), []byte(actionPromptText), 0o644); err != nil {
		t.Fatalf("write action prompt file: %v", err)
	}

	mainModel := &w4Model{name: "model-main", step: func(_ int, req model.Request) model.Message {
		switch {
		case !w4TranscriptCalled(req.Messages, "action"):
			return w4ToolCall("call-action", "action", `{"input":"run action probe"}`)
		case !w4TranscriptCalled(req.Messages, "knowledge"):
			return w4ToolCall("call-knowledge", "knowledge", `{"input":"run knowledge probe"}`)
		case !w4TranscriptCalledID(req.Messages, "call-dynamic-denied"):
			return w4ToolCall("call-dynamic-denied", "call_subagent", `{"name":"dynamic","description":"dynamic helper","prompt":"dynamic instruction","input":"run dynamic probe"}`)
		case !w4TranscriptCalledID(req.Messages, "call-knowledge-narrowed"):
			return w4ToolCall("call-knowledge-narrowed", "call_subagent", `{"name":"knowledge","description":"narrowed helper","prompt":"narrowed instruction","tools":[],"input":"run narrowed probe"}`)
		default:
			return model.Message{Role: model.RoleAssistant, Content: "main-done"}
		}
	}}
	actionModel := &w4Model{name: "model-action", step: func(int, model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "action-done"}
	}}
	knowledgeModel := &w4Model{name: "model-knowledge", step: func(_ int, req model.Request) model.Message {
		if w4TranscriptCarries(req.Messages, "run narrowed probe") {
			return model.Message{Role: model.RoleAssistant, Content: "narrowed-done"}
		}
		return model.Message{Role: model.RoleAssistant, Content: "knowledge-done"}
	}}

	decl := &config.Declaration{
		Entry:     "main",
		PromptDir: rootDir,
		Agents: []config.AgentSpec{
			{
				ID:    "main",
				Model: "model-main",
				Tools: []config.ToolRef{
					{Name: "action", Params: map[string]string{subagent.ParamAgent: "action"}},
					{Name: "knowledge", Params: map[string]string{subagent.ParamAgent: "knowledge"}},
					{Name: subagent.CallSubagentRef},
				},
			},
			{
				ID:    "action",
				Model: "model-action",
				Files: []config.FileRef{{Path: actionPromptName, Kind: config.FileKindPrompt}},
				Tools: []config.ToolRef{{Name: "exec"}, {Name: "mcp_call"}},
			},
			{
				ID:    "knowledge",
				Model: "model-knowledge",
				Tools: []config.ToolRef{{Name: "mcp_discover"}},
			},
		},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		event.AgentID("main"):      {Model: mainModel},
		event.AgentID("action"):    {Model: actionModel},
		event.AgentID("knowledge"): {Model: knowledgeModel},
	}, withWorkDir(rootDir))
	if err != nil {
		t.Fatalf("Assemble isomorphic subagent declaration: %v", err)
	}
	defer w4CloseRun(t, run)
	if len(run.subagentClosers) == 0 {
		t.Error("assembled run carries no subagent lifecycle closer")
	}

	actionSpec, found := specOf(run.decl, event.AgentID("action"))
	if !found {
		t.Fatal("declared action spec missing")
	}
	actionAssembly, err := run.assemblyOf(actionSpec, skillRepository{})
	if err != nil {
		t.Fatalf("assemblyOf(action): %v", err)
	}
	if actionAssembly.Instruction != "" {
		t.Errorf("declared action assembly instruction = %q, want empty so no synthetic system fact leads the chain", actionAssembly.Instruction)
	}
	wantActionPrompt := filepath.Join(rootDir, actionPromptName)
	if len(actionAssembly.PromptSource.Files) != 1 || actionAssembly.PromptSource.Files[0].Path != wantActionPrompt {
		t.Errorf("action assembly prompt source = %+v, want prompt file %q", actionAssembly.PromptSource, wantActionPrompt)
	}
	if !w4HasName(actionAssembly.Tools, "exec") || !w4HasName(actionAssembly.Tools, "mcp_call") {
		t.Errorf("action assembly tools = %v, want exec and mcp_call declared", actionAssembly.Tools)
	}
	knowledgeSpec, found := specOf(decl, event.AgentID("knowledge"))
	if !found {
		t.Fatal("declared knowledge spec missing")
	}
	knowledgeAssembly, err := run.assemblyOf(knowledgeSpec, skillRepository{})
	if err != nil {
		t.Fatalf("assemblyOf(knowledge): %v", err)
	}
	if !w4HasName(knowledgeAssembly.Tools, "mcp_discover") {
		t.Errorf("knowledge assembly tools = %v, want mcp_discover declared", knowledgeAssembly.Tools)
	}
	if len(knowledgeAssembly.MCP) != 0 {
		t.Errorf("knowledge assembly MCP = %v, want empty for read-only mcp_discover", knowledgeAssembly.MCP)
	}
	mainSpec, found := specOf(decl, event.AgentID("main"))
	if !found {
		t.Fatal("declared main spec missing")
	}
	mainAssembly, err := run.assemblyOf(mainSpec, skillRepository{})
	if err != nil {
		t.Fatalf("assemblyOf(main): %v", err)
	}
	if !w4HasName(mainAssembly.Tools, "action") || !w4HasName(mainAssembly.Tools, "knowledge") {
		t.Errorf("main assembly tools = %v, want the declared agent references", mainAssembly.Tools)
	}
	if w4HasName(mainAssembly.Tools, subagent.CallSubagentRef) {
		t.Errorf("main assembly tools = %v, want call_subagent excluded from inherited declaration tools", mainAssembly.Tools)
	}

	mainAddr := event.Address{AgentID: "main", SessionID: "session-w4"}
	turn, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-w4",
		Address:      mainAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "coordinate subagents"}},
	})
	if err != nil {
		t.Fatalf("Invoke isomorphic main turn: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("main turn terminal = %v, want completed", turn.Terminal)
	}
	w4Wait(t, func() bool { return len(actionModel.requestSnapshots()) >= 1 }, "action subagent model request")
	w4Wait(t, func() bool { return len(knowledgeModel.requestSnapshots()) >= 2 }, "knowledge static and narrowed subagent model requests")
	w4Wait(t, func() bool {
		return w4HasFactType(run.SessionFacts(event.Address{AgentID: "action"}), event.TypeAgentOutput)
	}, "action agent output fact")
	w4Wait(t, func() bool {
		facts := run.SessionFacts(event.Address{AgentID: "knowledge"})
		hasStatic, hasNarrowed := false, false
		for _, fact := range facts {
			if fact.Type != event.TypeAgentOutput {
				continue
			}
			if fact.Message.Content == "knowledge-done" {
				hasStatic = true
			}
			if fact.Message.Content == "narrowed-done" {
				hasNarrowed = true
			}
		}
		return hasStatic && hasNarrowed
	}, "knowledge static and narrowed output facts")

	actionReq := actionModel.requestSnapshots()[0]
	actionTools := w4ToolMenu(actionReq)
	if !w4HasName(actionTools, "exec_run") || !w4HasName(actionTools, "mcp_call") {
		t.Errorf("action subagent tools = %v, want exec_run and mcp_call present", actionTools)
	}
	if !strings.Contains(w4LastSystem(actionReq.Messages), actionPromptText) {
		t.Errorf("action request trailing system = %q, want prompt text %q", w4LastSystem(actionReq.Messages), actionPromptText)
	}
	var staticKnowledgeReq, narrowedKnowledgeReq model.Request
	sawStaticKnowledge, sawNarrowedKnowledge := false, false
	for _, req := range knowledgeModel.requestSnapshots() {
		if w4TranscriptCarries(req.Messages, "run narrowed probe") {
			narrowedKnowledgeReq = req
			sawNarrowedKnowledge = true
			continue
		}
		if w4TranscriptCarries(req.Messages, "run knowledge probe") {
			staticKnowledgeReq = req
			sawStaticKnowledge = true
		}
	}
	if !sawStaticKnowledge {
		t.Fatal("static knowledge subagent model request was not recorded")
	}
	knowledgeTools := w4ToolMenu(staticKnowledgeReq)
	if !w4HasName(knowledgeTools, "mcp_discover") {
		t.Errorf("knowledge subagent tools = %v, want mcp_discover present", knowledgeTools)
	}
	if !sawNarrowedKnowledge {
		t.Fatal("narrowed knowledge subagent model request was not recorded")
	}
	if narrowedTools := w4ToolMenu(narrowedKnowledgeReq); len(narrowedTools) != 0 {
		t.Errorf("narrowed knowledge subagent tools = %v, want empty set for tools:[]", narrowedTools)
	}
	if !w4TranscriptCarries(narrowedKnowledgeReq.Messages, "narrowed instruction") {
		t.Errorf("narrowed knowledge subagent request misses literal prompt instruction")
	}

	actionFacts := run.SessionFacts(event.Address{AgentID: "action"})
	if len(actionFacts) == 0 {
		t.Error("action session committed no facts")
	} else if actionFacts[0].Message.Role == model.RoleSystem {
		t.Errorf("action session chain head = %+v, want no leading synthetic system message", actionFacts[0])
	}
	sum := sha256.Sum256([]byte(actionPromptText))
	version := hex.EncodeToString(sum[:])
	header := "file " + strconv.Quote(wantActionPrompt) + " kind=prompt version=" + version
	description := header + "\n" + actionPromptText
	expectedFileFact := event.FileFactFor("action", wantActionPrompt, "prompt", version, description)
	if committed, lookupErr := run.CommittedEvent(ctx, expectedFileFact.ID); lookupErr != nil || committed.Type != event.TypeFileFact {
		t.Errorf("action prompt file_fact lookup = (%+v, %v), want committed file_fact %s", committed, lookupErr, expectedFileFact.ID)
	}

	sawDynamicDenied := false
	for _, req := range mainModel.requestSnapshots() {
		if w4TranscriptCarries(req.Messages, "run dynamic probe") {
			t.Errorf("unauthorized dynamic subagent unexpectedly triggered a model request")
		}
		if res, ok := w4ToolResult(req.Messages, "call-dynamic-denied"); ok {
			sawDynamicDenied = true
			if !strings.Contains(res, "[call_subagent_denied]") || !strings.Contains(res, "dynamic") {
				t.Errorf("unauthorized dynamic call_subagent result = %q, want [call_subagent_denied] naming dynamic", res)
			}
		}
	}
	if !sawDynamicDenied {
		t.Error("main transcript missing tool result for unauthorized dynamic call_subagent")
	}
	if dynamicFacts := run.SessionFacts(event.Address{AgentID: "dynamic"}); len(dynamicFacts) != 0 {
		t.Errorf("unauthorized dynamic session committed %d facts, want 0", len(dynamicFacts))
	}
}

// TestSubagentRefusesMissingPromptFileAndPropagatesSettlementFailure pins declared prompt refusal and retry after repair.
func TestSubagentRefusesMissingPromptFileAndPropagatesSettlementFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootDir := t.TempDir()
	const promptName = "missing_action_prompt.md"
	const promptText = "action prompt after repair"
	decl := &config.Declaration{
		Entry:     "main",
		PromptDir: rootDir,
		Agents: []config.AgentSpec{
			{
				ID:    "main",
				Model: "model-main",
				Tools: []config.ToolRef{{Name: "action", Params: map[string]string{subagent.ParamAgent: "action"}}},
			},
			{
				ID:    "action",
				Model: "model-action",
				Files: []config.FileRef{{Path: promptName, Kind: config.FileKindPrompt}},
			},
		},
	}
	missingMain := &w4Model{name: "model-main"}
	missingAction := &w4Model{name: "model-action"}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		event.AgentID("main"):   {Model: missingMain},
		event.AgentID("action"): {Model: missingAction},
	}, withWorkDir(rootDir))
	if err == nil {
		w4CloseRun(t, run)
		t.Fatalf("Assemble accepted declared sub-agent with missing prompt file %q, want named refusal", promptName)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Assemble missing prompt error = %v, want it to wrap os.ErrNotExist", err)
	}
	if !errors.Is(err, ErrPromptFileUnreadable) {
		t.Errorf("Assemble missing prompt error = %v, want it to name ErrPromptFileUnreadable", err)
	}
	if !strings.Contains(err.Error(), promptName) {
		t.Errorf("Assemble missing prompt error = %v, want the missing file named", err)
	}
	if run != nil {
		t.Errorf("Assemble returned run %v beside missing prompt error, want nil", run)
	}

	if writeErr := os.WriteFile(filepath.Join(rootDir, promptName), []byte(promptText), 0o644); writeErr != nil {
		t.Fatalf("restore the missing prompt file: %v", writeErr)
	}
	fixedMain := &w4Model{name: "model-main", step: func(_ int, req model.Request) model.Message {
		if !w4TranscriptCalled(req.Messages, "action") {
			return w4ToolCall("call-action-fixed", "action", `{"input":"run action after repair"}`)
		}
		return model.Message{Role: model.RoleAssistant, Content: "main-fixed"}
	}}
	fixedAction := &w4Model{name: "model-action", step: func(int, model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "action-fixed"}
	}}
	run2, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		event.AgentID("main"):   {Model: fixedMain},
		event.AgentID("action"): {Model: fixedAction},
	}, withWorkDir(rootDir))
	if err != nil {
		t.Fatalf("Assemble after restoring prompt file: %v", err)
	}
	defer w4CloseRun(t, run2)

	turn, err := run2.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-fixed",
		Address:      event.Address{AgentID: "main", SessionID: "session-w4-fixed"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "delegate after prompt repair"}},
	})
	if err != nil || turn.Terminal != model.KindCompleted {
		t.Fatalf("Invoke after prompt repair = (%+v, %v), want completed", turn, err)
	}
	w4Wait(t, func() bool { return len(fixedAction.requestSnapshots()) >= 1 }, "repaired action model request")
	w4Wait(t, func() bool {
		for _, fact := range run2.SessionFacts(event.Address{AgentID: "action"}) {
			if fact.Type == event.TypeAgentOutput && fact.Message.Content == "action-fixed" {
				return true
			}
		}
		return false
	}, "repaired action output fact")
	sum := sha256.Sum256([]byte(promptText))
	version := hex.EncodeToString(sum[:])
	wantPromptPath := filepath.Join(rootDir, promptName)
	header := "file " + strconv.Quote(wantPromptPath) + " kind=prompt version=" + version
	description := header + "\n" + promptText
	expectedFileFact := event.FileFactFor("action", wantPromptPath, "prompt", version, description)
	if committed, lookupErr := run2.CommittedEvent(ctx, expectedFileFact.ID); lookupErr != nil || committed.Type != event.TypeFileFact {
		t.Errorf("repaired prompt file_fact lookup = (%+v, %v), want committed file_fact %s", committed, lookupErr, expectedFileFact.ID)
	}
}

type stubSkillRepo struct {
	skills map[string]string
}

func (r *stubSkillRepo) Summaries() []skill.Summary {
	out := make([]skill.Summary, 0, len(r.skills))
	for name := range r.skills {
		out = append(out, skill.Summary{Name: name})
	}
	return out
}

func (r *stubSkillRepo) Get(name string) (*skill.Skill, error) {
	body, ok := r.skills[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return &skill.Skill{Summary: skill.Summary{Name: name}, Body: body}, nil
}

func (r *stubSkillRepo) Path(name string) (string, error) {
	if _, ok := r.skills[name]; !ok {
		return "", os.ErrNotExist
	}
	return name, nil
}

type stubCallableTool struct {
	name string
}

func (t *stubCallableTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name}
}

func (t *stubCallableTool) Call(context.Context, []byte) (any, error) {
	return "loaded-skill-ok", nil
}

func TestToolWiringSkillLoadExecUserEmbedderScopedFactsAndSubagentLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const skillBody = "skill instructions body"
	skillTool := &guardedSkillLoad{
		inner: &stubCallableTool{name: "skill_load"},
		repo:  &stubSkillRepo{skills: map[string]string{"ops": skillBody}},
	}
	skillLedger := &state.SkillLedger{}
	skillAddr := event.Address{AgentID: "main", SessionID: "sk-1"}
	ctxWithLedger := state.WithSkillLedger(ctx, skillLedger, skillAddr)
	ans, err := skillTool.Call(ctxWithLedger, []byte(`{"skill":"ops"}`))
	if err != nil || ans != "loaded-skill-ok" {
		t.Fatalf("guardedSkillLoad with ledger = (%v, %v), want (loaded-skill-ok, nil)", ans, err)
	}
	recorded, ok := skillLedger.Get(skillAddr, "ops")
	wantHash := sha256.Sum256([]byte(skillBody))
	if !ok || recorded.Body != skillBody || recorded.Version != hex.EncodeToString(wantHash[:]) {
		t.Fatalf("recorded skill = (%+v, %v), want body+sha256", recorded, ok)
	}
	if _, err := skillTool.Call(ctx, []byte(`{"skill":"ops"}`)); err == nil {
		t.Fatal("guardedSkillLoad without ledger succeeded, want recording error")
	}

	cycleDecl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{
			{ID: "main", Model: "m", Tools: []config.ToolRef{{Name: subagent.CallSubagentRef}}},
			{ID: "b", Model: "m", Tools: []config.ToolRef{{Name: "c", Params: map[string]string{subagent.ParamAgent: "c"}}}},
			{ID: "c", Model: "m", Tools: []config.ToolRef{{Name: "b", Params: map[string]string{subagent.ParamAgent: "b"}}}},
		},
	}
	cycleRun := &Run{ctx: ctx, decl: cycleDecl, toolCache: map[event.AgentID][]trpctool.Tool{}}
	cycleAgents := map[event.AgentID]NativeAgent{
		"main": {Model: &w4Model{name: "m"}},
		"b":    {Model: &w4Model{name: "m"}},
		"c":    {Model: &w4Model{name: "m"}},
	}
	if _, err := cycleRun.buildAgentTools(ctx, cycleDecl, cycleAgents, cycleDecl.Agents[0], &delegationProxy{}, map[event.AgentID]model.Model{"main": cycleAgents["main"].Model}, map[string]model.Model{"m": cycleAgents["main"].Model}, map[event.AgentID]skillRepository{}, map[event.AgentID]bool{}); !errors.Is(err, subagent.ErrDelegationCycle) {
		t.Fatalf("buildAgentTools with cyclic delegation graph err = %v, want subagent.ErrDelegationCycle", err)
	}

	callOnlyDecl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{{
			ID:    "main",
			Model: "model-main",
			Tools: []config.ToolRef{{Name: subagent.CallSubagentRef}},
		}},
	}
	callOnlyRun, err := Assemble(ctx, callOnlyDecl, map[event.AgentID]NativeAgent{
		"main": {Model: &w4Model{name: "model-main"}},
	})
	if err != nil {
		t.Fatalf("Assemble call_subagent only: %v", err)
	}
	if len(callOnlyRun.subagentClosers) != 1 {
		t.Fatalf("call_subagent-only subagentClosers = %d, want 1", len(callOnlyRun.subagentClosers))
	}
	var wrapperTool *declaredSubagentTool
	for _, tool := range callOnlyRun.toolCache["main"] {
		if w, ok := tool.(*declaredSubagentTool); ok {
			wrapperTool = w
		}
	}
	if wrapperTool == nil {
		t.Fatal("declaredSubagentTool missing from main toolCache")
	}
	w4CloseRun(t, callOnlyRun)
	wrapperTool.mu.Lock()
	wrapperClosed := wrapperTool.closed
	wrapperTool.mu.Unlock()
	if !wrapperClosed {
		t.Fatal("Run.Close did not close declaredSubagentTool wrapper")
	}

	targetOnlyDecl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{
			{ID: "main", Model: "model-main", Tools: []config.ToolRef{{Name: "worker", Params: map[string]string{subagent.ParamAgent: "worker"}}}},
			{ID: "worker", Model: "model-worker"},
		},
	}
	targetOnlyRun, err := Assemble(ctx, targetOnlyDecl, map[event.AgentID]NativeAgent{
		"main":   {Model: &w4Model{name: "model-main"}},
		"worker": {Model: &w4Model{name: "model-worker"}},
	})
	if err != nil {
		t.Fatalf("Assemble target-only: %v", err)
	}
	if len(targetOnlyRun.subagentClosers) != 1 {
		t.Fatalf("target-only subagentClosers = %d, want 1", len(targetOnlyRun.subagentClosers))
	}
	var targetTool *subagent.Target
	for _, tool := range targetOnlyRun.toolCache["main"] {
		if tt, ok := tool.(*subagent.Target); ok {
			targetTool = tt
		}
	}
	if targetTool == nil {
		t.Fatal("subagent.Target missing from main toolCache")
	}
	w4CloseRun(t, targetOnlyRun)
	frameCtx := task.WithCallFrame(ctx, task.CallFrame{
		Identity: task.CallIdentity{CallID: "c-after-close"},
		Address:  event.Address{AgentID: "main", SessionID: "s1"},
	})
	closedOut, err := targetTool.Call(frameCtx, []byte(`{"input":"late"}`))
	if err != nil {
		t.Fatalf("closed targetTool.Call returned error %v, want denial string", err)
	}
	if text, ok := closedOut.(string); !ok || !strings.Contains(text, subagent.ErrToolClosed.Error()) {
		t.Fatalf("closed targetTool.Call = %q, want %q", closedOut, subagent.ErrToolClosed.Error())
	}

	spyExec := &spyExecExecutor{}
	execRun := &Run{
		execManagers: map[string]*tagentexec.Manager{
			"alice": tagentexec.NewManager(spyExec),
		},
	}
	preset := execRun.execPresetTools(config.AgentSpec{Exec: config.ExecSpec{User: " alice "}})
	runTool, ok := preset[0].(trpctool.CallableTool)
	if !ok {
		t.Fatalf("preset[0] is not CallableTool: %T", preset[0])
	}
	if _, err := runTool.Call(ctx, []byte(`{"command":"echo","resource":"u-probe"}`)); err != nil {
		t.Fatalf("execPresetTools RunTool.Call: %v", err)
	}
	spyExec.mu.Lock()
	gotExecUser := spyExec.lastUser
	spyExec.mu.Unlock()
	if gotExecUser != "alice" {
		t.Fatalf("execPresetTools bound user = %q, want alice", gotExecUser)
	}

	if tagentexec.IsTmuxAvailable() {
		userExecRun := &Run{}
		badMgr := userExecRun.ensureExecManager("bad;user")
		if _, err := badMgr.Query(ctx, tagentexec.ResourceKey{Key: "probe-bad-user"}); !errors.Is(err, tagentexec.ErrExecUserUnavailable) {
			t.Fatalf("ensureExecManager(bad;user).Query err = %v, want ErrExecUserUnavailable", err)
		}
	}

	emb := &surfaceEmbedder{}
	if got := (&Run{cfg: &assemblyConfig{embedder: emb}}).embedder(); got != emb {
		t.Fatalf("Run.embedder cfg fallback = %v, want %v", got, emb)
	}
	if got := (&Run{}).embedder(); got != nil {
		t.Fatalf("Run.embedder nil cfg = %v, want nil", got)
	}

	memStore := ledger.NewMemoryFactStore()
	scopedAddr := event.Address{AgentID: "beta", SessionID: "store-only"}
	scopedEvt := event.Event{
		Key:       "evt-store-only",
		Type:      event.TypeExternalInput,
		Timestamp: time.Now().UTC(),
		Owner:     scopedAddr,
		Source:    scopedAddr,
		Target:    scopedAddr,
		Message:   model.Message{Role: model.RoleUser, Content: "from-store"},
	}
	evBody, err := memory.BodyFromEvent(scopedEvt, eventFormat)
	if err != nil {
		t.Fatalf("BodyFromEvent: %v", err)
	}
	evRaw, err := evBody.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if _, err := memStore.AppendCommitted(ctx, durable.Session(scopedAddr), durable.FactRecord{
		Header: durable.FactHeader{
			ID:        scopedEvt.Key,
			Scope:     durable.Session(scopedAddr),
			Timestamp: scopedEvt.Timestamp,
			Type:      scopedEvt.Type,
			BodyLen:   int64(len(evRaw)),
		},
		Body: evRaw,
	}); err != nil {
		t.Fatalf("AppendCommitted: %v", err)
	}
	storeOnlyRun := &Run{store: memStore, sites: map[event.Address]struct{}{}}
	if got, err := storeOnlyRun.scopedCommittedEvent(ctx, map[string]bool{"beta": true}, scopedEvt.Key); err != nil || got.Key != scopedEvt.Key {
		t.Fatalf("scopedCommittedEvent from store = (%+v, %v), want %s", got, err, scopedEvt.Key)
	}
	if _, err := (&Run{}).scopedCommittedEvent(ctx, map[string]bool{"beta": true}, scopedEvt.Key); !errors.Is(err, ErrRetrievalUnwired) {
		t.Fatalf("scopedCommittedEvent nil store err = %v, want ErrRetrievalUnwired", err)
	}

	asmRun := &Run{}
	withSkills, err := asmRun.assemblyOf(config.AgentSpec{ID: "a", Model: "m"}, skillRepository{Names: []string{"s1", "s2"}})
	if err != nil || len(withSkills.Skills) != 2 || withSkills.Skills[0] != "s1" || withSkills.Skills[1] != "s2" {
		t.Fatalf("assemblyOf with skills = (%+v, %v), want [s1 s2]", withSkills, err)
	}
	emptySkills, err := asmRun.assemblyOf(config.AgentSpec{ID: "a", Model: "m"}, skillRepository{})
	if err != nil || emptySkills.Skills == nil || len(emptySkills.Skills) != 0 {
		t.Fatalf("assemblyOf empty skills = (%#v, %v), want non-nil empty slice", emptySkills.Skills, err)
	}

	var origFlowCalls, staleFlowCalls atomic.Int32
	origFlowMod := plugin.ModuleFunc{
		ModuleName: "orig-flow",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name: "orig-flow",
				RequestHooks: []plugin.RequestHook{
					func(_ context.Context, req plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
						origFlowCalls.Add(1)
						return req, plugin.Allow(), nil
					},
				},
			}, nil
		},
	}
	flowMainModel := &w4Model{name: "model-main", step: func(_ int, req model.Request) model.Message {
		if !w4TranscriptCalledID(req.Messages, "call-worker-dyn") {
			return w4ToolCall("call-worker-dyn", "call_subagent", `{"name":"worker","prompt":"use binding flow","tools":[],"input":"go"}`)
		}
		return model.Message{Role: model.RoleAssistant, Content: "main-flow-done"}
	}}
	flowWorkerModel := &w4Model{name: "model-worker", step: func(int, model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "worker-flow-done"}
	}}
	flowDecl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{
			{
				ID:    "main",
				Model: "model-main",
				Tools: []config.ToolRef{
					{Name: "worker", Params: map[string]string{subagent.ParamAgent: "worker"}},
					{Name: subagent.CallSubagentRef},
				},
			},
			{
				ID:      "worker",
				Model:   "model-worker",
				Plugins: []config.PluginMount{{Name: "orig-flow"}},
			},
		},
	}
	flowRun, err := Assemble(ctx, flowDecl, map[event.AgentID]NativeAgent{
		"main":   {Model: flowMainModel},
		"worker": {Model: flowWorkerModel},
	}, WithModules(origFlowMod))
	if err != nil {
		t.Fatalf("Assemble flow inheritance run: %v", err)
	}
	defer w4CloseRun(t, flowRun)
	staleFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "stale-flow",
		RequestHooks: []plugin.RequestHook{
			func(_ context.Context, req plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
				staleFlowCalls.Add(1)
				return req, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow stale: %v", err)
	}
	flowRun.combinedFlows["worker"] = staleFlow
	turn, err := flowRun.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-flow-inh",
		Address:      event.Address{AgentID: "main", SessionID: "s-flow"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "delegate worker"}},
	})
	if err != nil || turn.Terminal != model.KindCompleted {
		t.Fatalf("Invoke flowRun = (%+v, %v), want completed", turn, err)
	}
	w4Wait(t, func() bool {
		return w4HasFactType(flowRun.SessionFacts(event.Address{AgentID: "worker"}), event.TypeAgentOutput)
	}, "worker delegated output")
	if origFlowCalls.Load() == 0 || staleFlowCalls.Load() != 0 {
		t.Fatalf("dynamic call_subagent flow calls = (orig=%d, stale=%d), want (>0, 0)", origFlowCalls.Load(), staleFlowCalls.Load())
	}
}

func TestSubagentHandoffRefsAuthorizedByCallerAndScopeKeyedEvents(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var (
		workerMu       sync.Mutex
		workerPayloads []string
	)
	workerModel := &w4Model{name: "model-worker", step: func(_ int, req model.Request) model.Message {
		var parts []string
		for _, msg := range req.Messages {
			parts = append(parts, msg.Content)
		}
		workerMu.Lock()
		workerPayloads = append(workerPayloads, strings.Join(parts, "\n"))
		workerMu.Unlock()
		return model.Message{Role: model.RoleAssistant, Content: "worker-hydrated-ok"}
	}}
	alphaModel := &w4Model{name: "model-alpha", step: func(_ int, req model.Request) model.Message {
		if !w4TranscriptCalledID(req.Messages, "call-static-refs") && !w4TranscriptCalledID(req.Messages, "call-dyn-refs") {
			if strings.Contains(req.Messages[len(req.Messages)-1].Content, "dynamic") {
				return w4ToolCall("call-dyn-refs", "call_subagent",
					`{"name":"worker","input":"inspect dynamic","handoff":{"intent":"check","constraints":["stay-scoped"],"refs":["ref-alpha","ref-shared","ref-secret"]}}`)
			}
			return w4ToolCall("call-static-refs", "worker",
				`{"input":"inspect static","handoff":{"intent":"check","constraints":["stay-scoped"],"refs":["ref-alpha","ref-shared","ref-secret"]}}`)
		}
		return model.Message{Role: model.RoleAssistant, Content: "alpha-dispatched"}
	}}

	decl := &config.Declaration{
		Entry: "alpha",
		Agents: []config.AgentSpec{
			{
				ID:     "alpha",
				Model:  "model-alpha",
				Memory: config.MemorySpec{ReadNamespaces: []string{"shared"}},
				Tools: []config.ToolRef{
					{Name: "worker", Params: map[string]string{subagent.ParamAgent: "worker"}},
					{Name: subagent.CallSubagentRef},
				},
			},
			{ID: "worker", Model: "model-worker"},
			{ID: "shared", Model: "model-worker"},
			{ID: "secret", Model: "model-worker"},
		},
	}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"alpha":  {Model: alphaModel},
		"worker": {Model: workerModel},
		"shared": {Model: &w4Model{name: "model-worker"}},
		"secret": {Model: &w4Model{name: "model-worker"}},
	})
	if err != nil {
		t.Fatalf("Assemble handoff run: %v", err)
	}
	defer w4CloseRun(t, run)

	commitSeed := func(addr event.Address, key event.EventID, content string) {
		t.Helper()
		evt := event.Event{
			Key: key, Type: event.TypeExternalInput, Timestamp: time.Now().UTC(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: content},
		}
		if _, err := run.commitEvent(ctx, evt, durable.Session(addr)); err != nil {
			t.Fatalf("commitEvent(%s, %s): %v", addr, key, err)
		}
	}

	alphaAddr := event.Address{AgentID: "alpha", SessionID: "s-alpha"}
	sharedAddr := event.Address{AgentID: "shared", SessionID: "s-shared"}
	secretAddr := event.Address{AgentID: "secret", SessionID: "s-secret"}
	commitSeed(alphaAddr, "ref-alpha", "ALPHA_CALLER_OWN_FACT")
	commitSeed(sharedAddr, "ref-shared", "SHARED_READ_NS_FACT")
	commitSeed(secretAddr, "ref-secret", "SECRET_FORBIDDEN_FACT")

	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-static-refs",
		Address:      alphaAddr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "static handoff"}},
	}); err != nil {
		t.Fatalf("Invoke static handoff: %v", err)
	}
	w4Wait(t, func() bool {
		workerMu.Lock()
		defer workerMu.Unlock()
		return len(workerPayloads) >= 1
	}, "static target worker payload")

	if _, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-dyn-refs",
		Address:      event.Address{AgentID: "alpha", SessionID: "s-alpha-dyn"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "dynamic handoff"}},
	}); err != nil {
		t.Fatalf("Invoke dynamic handoff: %v", err)
	}
	w4Wait(t, func() bool {
		workerMu.Lock()
		defer workerMu.Unlock()
		return len(workerPayloads) >= 2
	}, "dynamic call_subagent worker payload")

	workerMu.Lock()
	payloads := append([]string(nil), workerPayloads...)
	workerMu.Unlock()
	for i, body := range payloads {
		if !strings.Contains(body, "ALPHA_CALLER_OWN_FACT") {
			t.Errorf("worker payload[%d] missing caller-owned ref ALPHA_CALLER_OWN_FACT", i)
		}
		if !strings.Contains(body, "SHARED_READ_NS_FACT") {
			t.Errorf("worker payload[%d] missing caller read_namespaces ref SHARED_READ_NS_FACT", i)
		}
		if strings.Contains(body, "SECRET_FORBIDDEN_FACT") {
			t.Errorf("worker payload[%d] leaked unauthorized ref SECRET_FORBIDDEN_FACT", i)
		}
	}

	const sharedKey = event.EventID("same-event-id-across-scopes")
	commitSeed(alphaAddr, sharedKey, "ALPHA_SCOPED_BODY")
	commitSeed(secretAddr, sharedKey, "SECRET_SCOPED_BODY")

	if got, ok := run.SessionFact(alphaAddr, sharedKey); !ok || got.Message.Content != "ALPHA_SCOPED_BODY" {
		t.Fatalf("SessionFact(alpha, %s) = (%q, %v), want ALPHA_SCOPED_BODY", sharedKey, got.Message.Content, ok)
	}
	if got, ok := run.SessionFact(secretAddr, sharedKey); !ok || got.Message.Content != "SECRET_SCOPED_BODY" {
		t.Fatalf("SessionFact(secret, %s) = (%q, %v), want SECRET_SCOPED_BODY", sharedKey, got.Message.Content, ok)
	}
	if got, err := run.scopedCommittedEvent(ctx, map[string]bool{"alpha": true}, sharedKey); err != nil || got.Message.Content != "ALPHA_SCOPED_BODY" {
		t.Fatalf("scopedCommittedEvent(alpha, %s) = (%q, %v), want ALPHA_SCOPED_BODY", sharedKey, got.Message.Content, err)
	}

	run.mu.Lock()
	alphaCacheKey := scopedEventKey{addr: alphaAddr, id: sharedKey}
	delete(run.events, alphaCacheKey)
	run.eventsByID[sharedKey] = []scopedEventKey{{addr: secretAddr, id: sharedKey}}
	run.mu.Unlock()

	if got, err := run.scopedCommittedEvent(ctx, map[string]bool{"alpha": true}, sharedKey); err != nil || got.Message.Content != "ALPHA_SCOPED_BODY" {
		t.Fatalf("scopedCommittedEvent after alpha cache eviction = (%q, %v), want store fallback ALPHA_SCOPED_BODY without unauthorized shadowing", got.Message.Content, err)
	}
	if _, err := run.scopedCommittedEvent(ctx, map[string]bool{"worker": true}, sharedKey); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("scopedCommittedEvent(worker, %s) err = %v, want ErrScopeUnauthorized", sharedKey, err)
	}
	if _, err := run.scopedCommittedEvent(ctx, map[string]bool{"worker": true}, "nonexistent-event-id"); !errors.Is(err, ErrCommittedFactMissing) {
		t.Fatalf("scopedCommittedEvent(missing) err = %v, want ErrCommittedFactMissing", err)
	}
}

type ctxAwareFactStore struct {
	durable.FactStore
}

func (s *ctxAwareFactStore) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return durable.FactRecord{}, false, err
	}
	return s.FactStore.Get(ctx, scope, id)
}

type unnamedTestTool struct{ decl *trpctool.Declaration }

func (u *unnamedTestTool) Declaration() *trpctool.Declaration { return u.decl }

func TestSubagentToolFlowBindingFallbackAndAppendUnique(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		callerFlowOnWorker atomic.Int32
		workerFlowOnWorker atomic.Int32
		workerRan          atomic.Int32
	)
	callerMod := plugin.ModuleFunc{
		ModuleName: "caller-flow-probe",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name: "caller-flow-probe",
				RequestHooks: []plugin.RequestHook{
					func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
						if in.AgentID == "worker" {
							callerFlowOnWorker.Add(1)
						}
						return in, plugin.Allow(), nil
					},
				},
			}, nil
		},
	}
	workerMod := plugin.ModuleFunc{
		ModuleName: "worker-flow-probe",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name: "worker-flow-probe",
				RequestHooks: []plugin.RequestHook{
					func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
						if in.AgentID == "worker" {
							workerFlowOnWorker.Add(1)
						}
						return in, plugin.Allow(), nil
					},
				},
			}, nil
		},
	}

	decl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{
			{
				ID:      "main",
				Model:   "model-shared",
				Plugins: []config.PluginMount{{Name: "caller-flow-probe"}},
				Tools: []config.ToolRef{
					{Name: "worker", Params: map[string]string{subagent.ParamAgent: "worker"}},
					{Name: subagent.CallSubagentRef},
				},
			},
			{
				ID:      "worker",
				Model:   "model-shared",
				Plugins: []config.PluginMount{{Name: "worker-flow-probe"}},
			},
		},
	}
	workerModel := &w4Model{name: "model-shared", step: func(_ int, _ model.Request) model.Message {
		workerRan.Add(1)
		return model.Message{Role: model.RoleAssistant, Content: "worker-ok"}
	}}
	mainModel := &w4Model{name: "model-shared", step: func(_ int, _ model.Request) model.Message {
		workerRan.Add(1)
		return model.Message{Role: model.RoleAssistant, Content: "main-ok"}
	}}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"main":   {Model: mainModel},
		"worker": {Model: workerModel},
	}, WithModules(callerMod, workerMod))
	if err != nil {
		t.Fatalf("Assemble flow binding run: %v", err)
	}
	defer w4CloseRun(t, run)

	mainBinding, err := run.bindings.Get("main")
	if err != nil {
		t.Fatalf("bindings.Get(main): %v", err)
	}
	var wrapper *declaredSubagentTool
	for _, tool := range mainBinding.Tools {
		if dt, ok := tool.(*declaredSubagentTool); ok {
			wrapper = dt
			break
		}
	}
	if wrapper == nil {
		t.Fatal("main binding missing declaredSubagentTool")
	}

	frameCtx := task.WithCallFrame(ctx, task.CallFrame{
		Address: event.Address{AgentID: "main", SessionID: "s-fb-check"},
		Identity: task.CallIdentity{
			InstanceID:   run.instance,
			InvocationID: "inv-fb-1",
			DecisionID:   "dec-fb-1",
			CallID:       "call-fb-1",
		},
	})
	fbRes, err := wrapper.fallback.Call(frameCtx, []byte(`{"name":"worker","input":"via-fallback"}`))
	if err != nil {
		t.Fatalf("fallback.Call(worker): %v", err)
	}
	if s, ok := fbRes.(string); ok && strings.Contains(s, "denied") {
		t.Fatalf("fallback.Call(worker) denied: %s", s)
	}
	w4Wait(t, func() bool { return workerRan.Load() >= 1 }, "fallback worker turn")
	if workerFlowOnWorker.Load() != 1 || callerFlowOnWorker.Load() != 0 {
		t.Fatalf("fallback worker flows = (worker=%d, caller=%d), want (1, 0)", workerFlowOnWorker.Load(), callerFlowOnWorker.Load())
	}

	modelTable := map[event.AgentID]model.Model{"main": mainModel, "worker": workerModel}
	byModelName := map[string]model.Model{"model-shared": workerModel}
	repos := map[event.AgentID]skillRepository{}
	unbound := run.builderFor("main", "worker", decl, nil, modelTable, byModelName, repos, map[event.AgentID]bool{}, false, nil, []string{"model-shared"})
	if unbound.Flow != nil {
		t.Fatalf("builderFor(bindTargetFlow=false).Flow = %p, want nil", unbound.Flow)
	}
	bound := run.builderFor("main", "worker", decl, nil, modelTable, byModelName, repos, map[event.AgentID]bool{}, true, nil, []string{"model-shared"})
	if bound.Flow != run.combinedFlows["worker"] || bound.Flow == nil {
		t.Fatalf("builderFor(bindTargetFlow=true).Flow = %p, want %p", bound.Flow, run.combinedFlows["worker"])
	}

	var (
		sentinelHits atomic.Int32
		bareRan      atomic.Int32
	)
	bareDecl := &config.Declaration{
		Entry: "main",
		Agents: []config.AgentSpec{
			{ID: "main", Model: "model-main", Tools: []config.ToolRef{{Agent: "worker"}}},
			{ID: "worker", Model: "model-worker"},
		},
	}
	bareMainModel := &w4Model{name: "model-main", step: func(_ int, _ model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "bare-main-ok"}
	}}
	bareWorkerModel := &w4Model{name: "model-worker", step: func(_ int, _ model.Request) model.Message {
		bareRan.Add(1)
		return model.Message{Role: model.RoleAssistant, Content: "bare-worker-ok"}
	}}
	bareAgents := map[event.AgentID]NativeAgent{
		"main":   {Model: bareMainModel},
		"worker": {Model: bareWorkerModel},
	}
	bareRun, err := Assemble(ctx, bareDecl, bareAgents)
	if err != nil {
		t.Fatalf("Assemble bare target flow run: %v", err)
	}
	defer w4CloseRun(t, bareRun)

	sentinelFlow, err := plugin.NewFlow(plugin.Bundle{
		Name: "sentinel-target-flow",
		RequestHooks: []plugin.RequestHook{
			func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
				if in.AgentID == "worker" {
					sentinelHits.Add(1)
				}
				return in, plugin.Allow(), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow(sentinel): %v", err)
	}
	bareRun.combinedFlows["worker"] = sentinelFlow

	bareModels := map[event.AgentID]model.Model{"main": bareMainModel, "worker": bareWorkerModel}
	bareByName := map[string]model.Model{"model-main": bareMainModel, "model-worker": bareWorkerModel}
	targetTool, err := bareRun.buildTargetTool(
		ctx, bareDecl, bareAgents, "main", config.ToolRef{Agent: "worker"}, "worker",
		&delegationProxy{delegate: bareRun.delegator}, bareModels, bareByName, map[event.AgentID]skillRepository{}, map[event.AgentID]bool{},
	)
	if err != nil {
		t.Fatalf("buildTargetTool(worker): %v", err)
	}
	targetCtx := task.WithCallFrame(ctx, task.CallFrame{
		Address: event.Address{AgentID: "main", SessionID: "s-target-flow"},
		Identity: task.CallIdentity{
			InstanceID:   bareRun.instance,
			InvocationID: "inv-tf-1",
			DecisionID:   "dec-tf-1",
			CallID:       "call-tf-1",
		},
	})
	targetRes, err := targetTool.Call(targetCtx, []byte(`{"input":"run-target"}`))
	if err != nil {
		t.Fatalf("targetTool.Call(worker): %v", err)
	}
	if s, ok := targetRes.(string); ok && strings.Contains(s, "denied") {
		t.Fatalf("targetTool.Call(worker) denied: %s", s)
	}
	w4Wait(t, func() bool { return bareRan.Load() >= 1 }, "target tool worker turn")
	if sentinelHits.Load() != 1 {
		t.Fatalf("buildTargetTool sentinelFlow hits = %d, want 1", sentinelHits.Load())
	}

	t1 := &unnamedTestTool{decl: &trpctool.Declaration{Name: "dup"}}
	t2 := &unnamedTestTool{decl: &trpctool.Declaration{Name: "dup"}}
	t3 := &unnamedTestTool{decl: &trpctool.Declaration{Name: "other"}}
	tNilDecl := &unnamedTestTool{decl: nil}
	tEmptyName := &unnamedTestTool{decl: &trpctool.Declaration{Name: ""}}
	tools := []trpctool.Tool{nil, t1}
	appendToolUnique(&tools, nil)
	appendToolUnique(&tools, t2)
	if len(tools) != 2 || tools[1] != t1 {
		t.Fatalf("appendToolUnique duplicate produced len=%d tools[1]=%p, want len=2 first=%p", len(tools), tools[1], t1)
	}
	appendToolUnique(&tools, t3)
	appendToolUnique(&tools, tNilDecl)
	appendToolUnique(&tools, tEmptyName)
	if len(tools) != 5 || tools[2] != t3 || tools[3] != tNilDecl || tools[4] != tEmptyName {
		t.Fatalf("appendToolUnique unique/unnamed produced len=%d", len(tools))
	}
}

func TestScopedCommittedEventCacheStoreUnauthorizedAndCanceledContext(t *testing.T) {
	ctx := context.Background()
	alphaAddr := event.Address{AgentID: "alpha", SessionID: "s-alpha"}
	secretAddr := event.Address{AgentID: "secret", SessionID: "s-secret"}

	cacheOnly := &Run{}
	cacheOnly.rememberEvent(event.Event{
		Key:     "evt-cache-secret",
		Type:    event.TypeExternalInput,
		Owner:   secretAddr,
		Source:  secretAddr,
		Target:  secretAddr,
		Message: model.Message{Role: model.RoleUser, Content: "top-secret"},
	})
	if _, err := cacheOnly.scopedCommittedEvent(ctx, map[string]bool{"alpha": true}, "evt-cache-secret"); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("cache-only unauthorized err = %v, want ErrScopeUnauthorized", err)
	}
	if _, err := cacheOnly.scopedCommittedEvent(ctx, map[string]bool{"alpha": true}, "evt-absent"); !errors.Is(err, ErrRetrievalUnwired) {
		t.Fatalf("cache-only missing with nil store err = %v, want ErrRetrievalUnwired", err)
	}

	memStore := ledger.NewMemoryFactStore()
	secretRec := encodedEventFactRecord(t, secretAddr, "evt-store-secret", event.TypeExternalInput, model.RoleUser, "store-secret", nil)
	if _, err := memStore.AppendCommitted(ctx, durable.Session(secretAddr), secretRec); err != nil {
		t.Fatalf("AppendCommitted(secret): %v", err)
	}
	storeRun := &Run{
		store: &ctxAwareFactStore{FactStore: memStore},
		sites: map[event.Address]struct{}{alphaAddr: {}, secretAddr: {}},
	}
	if _, err := storeRun.scopedCommittedEvent(ctx, map[string]bool{"alpha": true}, "evt-store-secret"); !errors.Is(err, plugin.ErrScopeUnauthorized) {
		t.Fatalf("store-only unauthorized err = %v, want ErrScopeUnauthorized", err)
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := storeRun.scopedCommittedEvent(canceledCtx, map[string]bool{"alpha": true}, "evt-canceled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("scopedCommittedEvent(canceledCtx) err = %v, want context.Canceled", err)
	}
}

func TestAssemblyOfPromptSourceAndCheckPromptFilesWorkDir(t *testing.T) {
	workDir := t.TempDir()
	relPath := filepath.Join("prompts", "rel.md")
	absPath := filepath.Join(workDir, relPath)
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(absPath, []byte("hello prompt"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	run := &Run{
		workDir: workDir,
		decl:    &config.Declaration{},
	}
	spec := config.AgentSpec{
		ID:    "worker",
		Model: "m1",
		Files: []config.FileRef{{Path: relPath}},
	}
	asm, err := run.assemblyOf(spec, skillRepository{})
	if err != nil {
		t.Fatalf("assemblyOf(workDir rel file): %v", err)
	}
	if len(asm.PromptSource.Files) != 1 || asm.PromptSource.Files[0].Path != relPath {
		t.Fatalf("assemblyOf Files = %+v, want [%s]", asm.PromptSource.Files, relPath)
	}

	run.inlinePrompts = map[event.AgentID]string{"worker": "inline body"}
	asmInline, err := run.assemblyOf(spec, skillRepository{})
	if err != nil {
		t.Fatalf("assemblyOf(inline prompt): %v", err)
	}
	if len(asmInline.PromptSource.Files) != 0 {
		t.Fatalf("assemblyOf with inlinePrompts kept Files = %+v, want empty", asmInline.PromptSource.Files)
	}

	run.inlinePrompts = nil
	specWithSys := spec
	specWithSys.SystemPrompt.Text = "explicit system prompt"
	asmSys, err := run.assemblyOf(specWithSys, skillRepository{})
	if err != nil {
		t.Fatalf("assemblyOf(SystemPrompt.Text): %v", err)
	}
	if len(asmSys.PromptSource.Files) != 0 {
		t.Fatalf("assemblyOf with SystemPrompt.Text kept Files = %+v, want empty", asmSys.PromptSource.Files)
	}

	nilRunSpec := config.AgentSpec{
		ID:    "worker",
		Model: "m1",
		Files: []config.FileRef{{Path: absPath}},
	}
	asmNil, err := (*Run)(nil).assemblyOf(nilRunSpec, skillRepository{})
	if err != nil {
		t.Fatalf("(*Run)(nil).assemblyOf(abs file): %v", err)
	}
	if len(asmNil.PromptSource.Files) != 1 || asmNil.PromptSource.Files[0].Path != absPath {
		t.Fatalf("(*Run)(nil).assemblyOf Files = %+v, want [%s]", asmNil.PromptSource.Files, absPath)
	}

	promptDir := t.TempDir()
	otherRel := "override.md"
	if err := os.WriteFile(filepath.Join(promptDir, otherRel), []byte("from prompt dir"), 0o600); err != nil {
		t.Fatalf("WriteFile override: %v", err)
	}
	run.decl.PromptDir = promptDir
	if err := run.checkPromptFiles(config.AgentSpec{ID: "worker", Files: []config.FileRef{{Path: otherRel}}}); err != nil {
		t.Fatalf("checkPromptFiles(PromptDir override): %v", err)
	}
	if err := run.checkPromptFiles(config.AgentSpec{ID: "worker", Files: []config.FileRef{{Path: "missing.md"}}}); !errors.Is(err, ErrPromptFileUnreadable) {
		t.Fatalf("checkPromptFiles(missing) err = %v, want ErrPromptFileUnreadable", err)
	}
}
