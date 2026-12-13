package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/agent"
	tagentfile "github.com/SpellingDragon/tagent/tool/file"

	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
	"trpc.group/trpc-go/trpc-agent-go/tool/function"
)

// TestFileChangesReachNextRequest checks the 01.6 boundary on the formal entry.
//   - a prompt file rewritten between two invocations enters the next request's messages at once
//   - the rewrite takes effect with no reload and no structural generation in between
//   - a declaration that names no file face carries no file tool: the authorization is the declaration
//
// 契约: docs/wiki/platform/org-hot-reload.md#generations
func TestFileChangesReachNextRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	promptPath := filepath.Join(root, "prompts", "system.md")
	writePromptAt(t, promptPath, "prompt body v1\n")

	provider := &entryModel{name: "model-a", answer: func(*model.Request) *model.Response {
		return entryFinalTurn("settled")
	}}
	decl := &config.Declaration{
		Entry: "agent-a",
		Agents: []config.AgentSpec{{
			ID:    "agent-a",
			Model: "model-a",
			Files: []config.FileRef{{Path: promptPath, Kind: config.FileKindPrompt}},
		}},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		"agent-a": {Model: provider},
	}, assembly.WithGovernance(passPolicy{}))
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}
	address := event.Address{AgentID: "agent-a", SessionID: "session-file-change"}
	if _, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-file-change-1",
		Address:      address,
		Input:        []model.Message{{Role: model.RoleUser, Content: "first"}},
	}); err != nil {
		t.Fatalf("invoke the first request: %v", err)
	}
	requests := provider.recorded()
	if len(requests) != 1 {
		t.Fatalf("recorded requests = %d, want exactly one request of the first invocation", len(requests))
	}
	if !carriesSystemBody(requests[0], "prompt body v1") {
		t.Fatalf("first request = %+v, want the prompt body v1 fixed at its boundary", requests[0].Messages)
	}

	writePromptAt(t, promptPath, "prompt body v2\n")
	if _, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-file-change-2",
		Address:      address,
		Input:        []model.Message{{Role: model.RoleUser, Content: "second"}},
	}); err != nil {
		t.Fatalf("invoke the second request: %v", err)
	}
	requests = provider.recorded()
	if len(requests) != 2 {
		t.Fatalf("recorded requests = %d, want the second invocation's request recorded too", len(requests))
	}
	if !carriesSystemBody(requests[1], "prompt body v2") {
		t.Fatalf("second request = %+v, want the rewritten prompt body v2 carried into the next request", requests[1].Messages)
	}
	for i, msg := range requests[1].Messages {
		if strings.Contains(msg.Content, "prompt body v1") {
			t.Fatalf("second request message %d = %+v, want no stale body from the earlier read", i, msg)
		}
	}
	for _, req := range requests {
		for _, name := range tagentfile.Names() {
			if req.Tools[name] != nil {
				t.Fatalf("request tools carry %q, want no file tool for an agent that declares no file face", name)
			}
		}
	}
}

// TestSkillBodyReachesNextRequest checks the 04.1 boundary on the formal entry.
//   - a skill body loaded through the skill tool enters the model context of a request after the load
//   - the declared skill bodies the fixed files already carry appear exactly once each
func TestSkillBodyReachesNextRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	writePromptAt(t, filepath.Join(root, "prompts", "system.md"), "system prompt\n")
	writeSkillAt(t, root, "greet", "greet body v1\n")
	writeSkillAt(t, root, "extra", "extra body v1\n")

	round := 0
	provider := &entryModel{name: "model-a", answer: func(req *model.Request) *model.Response {
		round++
		if round == 1 {
			return entryToolTurn(
				entryCall("call-greet", "skill_load", `{"skill":"greet"}`),
				entryCall("call-extra", "skill_load", `{"skill":"extra"}`),
			)
		}
		return entryFinalTurn("settled")
	}}
	decl := &config.Declaration{
		Entry: "agent-a",
		Agents: []config.AgentSpec{{
			ID:    "agent-a",
			Model: "model-a",
			Files: []config.FileRef{
				{Path: filepath.Join(root, "prompts", "system.md"), Kind: config.FileKindPrompt},
				{Path: filepath.Join(root, "skills", "greet", skill.SkillFile), Kind: config.FileKindSkill},
			},
		}},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		"agent-a": {Model: provider},
	}, assembly.WithGovernance(passPolicy{}))
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}
	if _, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-skill-body-1",
		Address:      event.Address{AgentID: "agent-a", SessionID: "session-skill-body"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "load the skills"}},
	}); err != nil {
		t.Fatalf("invoke the skill loads: %v", err)
	}
	requests := provider.recorded()
	if len(requests) < 2 {
		t.Fatalf("recorded requests = %d, want at least the load decision and the closing decision", len(requests))
	}
	if containsBody(requests[0], "extra body v1") {
		t.Fatal("first request carried the extra skill body before the load, want no unloaded body")
	}
	loaded := func(req model.Request, want loadedResult) bool {
		for _, msg := range req.Messages {
			if presentsLoadedResult(msg, want) {
				return true
			}
		}
		return false
	}
	wants := []loadedResult{
		{callID: "call-greet", text: "loaded: greet"},
		{callID: "call-extra", text: "loaded: extra"},
	}
	deadline := time.Now().Add(10 * time.Second)
	var closing model.Request
	for {
		requests = provider.recorded()
		last := requests[len(requests)-1]
		if carriesSystemBody(last, "extra body v1") && loaded(last, wants[0]) && loaded(last, wants[1]) {
			closing = last
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("requests = %+v, want every loaded result in the model context after the load", requests)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !containsBody(closing, "extra body v1") {
		t.Fatalf("closing request = %+v, want the loaded extra skill body in the closing request's model context", closing.Messages)
	}
	if !carriesSystemBody(closing, "extra body v1") {
		t.Fatalf("closing request = %+v, want the loaded skill body carried as boundary material", closing.Messages)
	}
	if trailing := closing.Messages[len(closing.Messages)-1]; trailing.Role != model.RoleSystem ||
		!strings.Contains(trailing.Content, "extra body v1") {
		t.Fatalf("last message = (%q, %q), want the dynamic section closing the request with the loaded body",
			trailing.Role, trailing.Content)
	}
	if got := countBody(closing, "greet body v1"); got != 1 {
		t.Fatalf("closing request carries the greet body %d times, want exactly once beside its load", got)
	}
}

// TestRequestCarriesProjectedBudget checks the 03.4 boundary on the formal entry.
//   - the budget assembly of a registered replay projection rides in front of the request transcript
//   - each presented entry is mapped under the frozen event-type→role table with no mirrored projection entry
func TestRequestCarriesProjectedBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	base := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	proj := replay.NewReplayProjection()
	for _, entry := range []replay.ProjectionEntry{
		{Key: "p-0001", Type: event.TypeExternalInput, Summary: "in", Content: "投影原文一", Time: base},
		{Key: "p-0002", Type: event.TypeAgentOutput, Summary: "out", Content: "投影原文二", Time: base.Add(time.Minute)},
	} {
		proj.Append(ctx, entry)
	}
	presented, err := proj.AssembleBudget(ctx, 100)
	if err != nil {
		t.Fatalf("AssembleBudget: %v", err)
	}

	provider := &entryModel{name: "model-a", answer: func(*model.Request) *model.Response {
		return entryFinalTurn("settled")
	}}
	decl := &config.Declaration{
		Entry:  "agent-a",
		Agents: []config.AgentSpec{{ID: "agent-a", Model: "model-a"}},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		"agent-a": {Model: provider},
	}, assembly.WithGovernance(passPolicy{}))
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}
	chain := agent.RequestChain{Address: event.Address{SessionID: event.SessionID("session-projection")}}
	if err := run.AttachReplay(chain, assembly.FoldWindow{ContextWindow: 100}, proj); err != nil {
		t.Fatalf("AttachReplay: %v", err)
	}
	if _, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-projection-1",
		Address:      event.Address{AgentID: "agent-a", SessionID: chain.Address.SessionID},
		Input:        []model.Message{{Role: model.RoleUser, Content: "带投影的请求"}},
	}); err != nil {
		t.Fatalf("invoke the projected request: %v", err)
	}
	requests := provider.recorded()
	if len(requests) != 1 {
		t.Fatalf("recorded requests = %d, want exactly one formal request", len(requests))
	}
	got := requests[0].Messages
	if len(got) != len(presented)+2 {
		t.Fatalf("request carries %d messages, want the %d projected entries, the transcript and the trailing dynamic system", len(got), len(presented))
	}
	wantRoles := map[string]model.Role{
		event.TypeExternalInput: model.RoleUser,
		event.TypeAgentOutput:   model.RoleAssistant,
	}
	for i, entry := range presented {
		want := presentedTicket(entry.Key, entry.Type) + " " + entry.Content
		if got[i].Content != want {
			t.Fatalf("message %d content = %q, want the ticket of the entry in front of the budget assembly view %q", i, got[i].Content, want)
		}
		if want := wantRoles[entry.Type]; got[i].Role != want {
			t.Fatalf("message %d role = %q, want the frozen type %s mapped onto %q", i, got[i].Role, entry.Type, want)
		}
	}
}

// TestNativeToolFamiliesAdmitted checks the composition-root admission of the native tool families beside the evaluation criterion reference.
//   - every native family enters the model tool face and answers with a real admission receipt
//   - the evaluation reference — a criterion, not a callable tool — is never listed on that face
func TestNativeToolFamiliesAdmitted(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	writePromptAt(t, filepath.Join(root, "prompts", "system.md"), "system prompt\n")
	writeSkillAt(t, root, "greet", "greet body v1\n")

	fnTool := function.NewFunctionTool(
		func(_ context.Context, in struct {
			Text string `json:"text"`
		}) (string, error) {
			return "fn-out:" + in.Text, nil
		},
		function.WithName("fn_tool"),
		function.WithDescription("echo the text back through a native function tool"),
	)
	round := 0
	provider := &entryModel{name: "model-a", answer: func(*model.Request) *model.Response {
		round++
		if round == 1 {
			return entryToolTurn(
				entryCall("call-fn", "fn_tool", `{"text":"hi"}`),
				entryCall("call-save", "save_file", `{"file_name":"probe.txt","contents":"probe\n","overwrite":true}`),
				entryCall("call-load", "skill_load", `{"skill":"greet"}`),
			)
		}
		return entryFinalTurn("settled")
	}}
	spec := config.AgentSpec{
		ID:    "agent-a",
		Model: "model-a",
		Files: []config.FileRef{
			{Path: filepath.Join(root, "prompts", "system.md"), Kind: config.FileKindPrompt},
			{Path: filepath.Join(root, "skills", "greet", skill.SkillFile), Kind: config.FileKindSkill},
		},
		Tools: []config.ToolRef{{Name: "evaluation"}},
	}
	spec.File = config.FileSpec{BaseDir: root}
	decl := &config.Declaration{
		Entry:  "agent-a",
		Agents: []config.AgentSpec{spec},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		"agent-a": {Model: provider, Tools: []trpctool.CallableTool{fnTool}},
	}, assembly.WithGovernance(passPolicy{}))
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}
	turn, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-tool-families",
		Address:      event.Address{AgentID: "agent-a", SessionID: "session-tool-families"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "use the tools"}},
	})
	if err != nil {
		t.Fatalf("invoke the tool families: %v", err)
	}
	requests := provider.recorded()
	if turn.Terminal != model.KindCompleted || turn.DecisionCount < 2 {
		t.Fatalf("turn = (%v, %d decisions), want the completed terminal beside at least the call and the closing decisions", turn.Terminal, turn.DecisionCount)
	}
	if len(requests) < 2 {
		t.Fatalf("recorded requests = %d, want at least the call decision and the closing decision", len(requests))
	}
	tools := requests[0].Tools
	for _, name := range []string{"fn_tool", "read_file", "save_file", "skill_load"} {
		if tools[name] == nil {
			t.Errorf("request tools carry no %q, want every registered native tool family visible to the model", name)
		}
	}
	if tools["evaluation"] != nil {
		t.Fatal("request tools carry the evaluation criterion reference, want it skipped and never on the model tool face")
	}
	closing := requests[len(requests)-1]
	receipts := 0
	for _, msg := range closing.Messages {
		if msg.Role == model.RoleTool && msg.Content == "ok" {
			receipts++
		}
	}
	if receipts != 3 {
		t.Fatalf("closing request carries %d minimal ok admission receipts, want one real receipt per admitted call", receipts)
	}
}

// TestProjectedContextKeepsItsFixedLayout checks the parts one decision is assembled from and the order they take.
//   - the fixed file contents lead the request as one system prefix, in the order the binding carries them
//   - the folded projection follows the prefix in its replay order, each entry under the frozen event-type role table
//   - the invocation's own input closes the request, so no fifth part sits between them
//   - every callable face the binding carries sits on the request's tool field, not among the messages
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestProjectedContextKeepsItsFixedLayout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	writePromptAt(t, filepath.Join(root, "prompts", "system.md"), "system prompt\n")
	writeSkillAt(t, root, "greet", "greet body v1\n")

	base := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	proj := replay.NewReplayProjection()
	for _, entry := range []replay.ProjectionEntry{
		{Key: "p-0001", Type: event.TypeExternalInput, Summary: "in 1", Content: "投影原文一", Time: base},
		{Key: "p-0002", Type: event.TypeThinkingPlan, Summary: "plan 1", Content: "投影原文二", Time: base.Add(time.Minute)},
		{Key: "p-0003", Type: event.TypeAgentOutput, Summary: "out 1", Content: "投影原文三", Time: base.Add(2 * time.Minute)},
		{Key: "p-0004", Type: event.TypeExternalInput, Summary: "in 2", Content: "投影原文四", Time: base.Add(3 * time.Minute)},
		{Key: "p-0005", Type: event.TypeAgentOutput, Summary: "out 2", Content: "投影原文五", Time: base.Add(4 * time.Minute)},
	} {
		proj.Append(ctx, entry)
	}
	report, err := proj.PlanByAge(ctx, replay.AgeFoldPlan{KeepRecent: 1, VolumeThreshold: 1})
	if err != nil {
		t.Fatalf("PlanByAge: %v", err)
	}
	if !report.Triggered || len(report.Products) == 0 {
		t.Fatalf("the plan judged %d product(s) over volume %d, want the age fold the projection's volume asks for", len(report.Products), report.Volume)
	}
	proj.ApplyProducts(report.Products)
	folded := proj.Entries()
	if len(folded) != 5 {
		t.Fatalf("folded projection holds %d entries, want the five committed entries with the segment product standing in for the one it folded: %v", len(folded), folded)
	}
	if folded[1].Type != replay.ProjectionTypeSegmentFold {
		t.Fatalf("entry 1 type = %q, want the %q product standing where the process detail it folded stood", folded[1].Type, replay.ProjectionTypeSegmentFold)
	}

	provider := &entryModel{name: "model-a", answer: func(*model.Request) *model.Response {
		return entryFinalTurn("settled")
	}}
	spec := config.AgentSpec{
		ID:    "agent-a",
		Model: "model-a",
		Files: []config.FileRef{
			{Path: filepath.Join(root, "prompts", "system.md"), Kind: config.FileKindPrompt},
			{Path: filepath.Join(root, "skills", "greet", skill.SkillFile), Kind: config.FileKindSkill},
		},
	}
	spec.File = config.FileSpec{BaseDir: root}
	decl := &config.Declaration{
		Entry:  "agent-a",
		Agents: []config.AgentSpec{spec},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		"agent-a": {Model: provider},
	}, assembly.WithGovernance(passPolicy{}))
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}
	chain := agent.RequestChain{Address: event.Address{SessionID: event.SessionID("session-layout")}}
	if err := run.AttachReplay(chain, assembly.FoldWindow{ContextWindow: 100}, proj); err != nil {
		t.Fatalf("AttachReplay: %v", err)
	}
	if _, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-layout",
		Address:      event.Address{AgentID: "agent-a", SessionID: chain.Address.SessionID},
		Input:        []model.Message{{Role: model.RoleUser, Content: "装配序的请求"}},
	}); err != nil {
		t.Fatalf("invoke the layout request: %v", err)
	}
	requests := provider.recorded()
	if len(requests) != 1 {
		t.Fatalf("recorded requests = %d, want exactly one formal request", len(requests))
	}
	got := requests[0].Messages
	if len(got) != len(folded)+3 {
		t.Fatalf("request carries %d messages, want the two fixed files, the %d folded entries and the input and nothing else: %v", len(got), len(folded), got)
	}
	if got[0].Role != model.RoleSystem || !strings.Contains(got[0].Content, "system prompt") {
		t.Fatalf("message 0 = (%q, %q), want the prompt file content leading the request", got[0].Role, got[0].Content)
	}
	if got[1].Role != model.RoleSystem || !strings.Contains(got[1].Content, "greet body v1") {
		t.Fatalf("message 1 = (%q, %q), want the skill file content beside the prompt in the static prefix", got[1].Role, got[1].Content)
	}
	for at, entry := range folded {
		want, err := agent.RoleOf(entry.Type)
		if err != nil {
			t.Fatalf("map %s onto a role: %v", entry.Type, err)
		}
		if got[at+2].Role != want {
			t.Fatalf("message %d role = %q, want the frozen %s role %q", at+2, got[at+2].Role, entry.Type, want)
		}
		if presented := presentedContentOf(entry); got[at+2].Content != presented {
			t.Fatalf("message %d content = %q, want the folded entry presented under its ticket %q", at+2, got[at+2].Content, presented)
		}
	}
	if closing := got[len(got)-1]; closing.Role != model.RoleUser || closing.Content != "装配序的请求" {
		t.Fatalf("message %d = (%q, %q), want the invocation input closing the request", len(got)-1, closing.Role, closing.Content)
	}
	for _, name := range []string{"read_file", "save_file", "skill_load"} {
		if face := requests[0].Tools[name]; face == nil {
			t.Errorf("request tools carry no %q, want every registered native tool family on the tool field", name)
		}
	}
}

// presentedContentOf reports the text one projected entry reaches the model as:
// its content behind the ticket line that names the fact the entry speaks for,
// in the shape the request boundary presents projected material under.
func presentedContentOf(entry replay.ProjectionEntry) string {
	ticket := replay.TicketOf(entry.Key, entry.Type)
	if ticket == "" {
		return entry.Content
	}
	return ticket + " " + entry.Content
}

// writePromptAt writes one prompt file at the named path.
func writePromptAt(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create the prompt directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write the prompt file: %v", err)
	}
}

// writeSkillAt writes one skill folder with its SKILL.md under the given root,
// in the shape the framework skill repository scans and parses.
func writeSkillAt(t *testing.T, root, name, body string) {
	t.Helper()
	dir := filepath.Join(root, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create the skill directory: %v", err)
	}
	content := "---\nname: " + name + "\ndescription: \"the named skill\"\n---\n\n" + body
	if err := os.WriteFile(filepath.Join(dir, skill.SkillFile), []byte(content), 0o644); err != nil {
		t.Fatalf("write the skill file: %v", err)
	}
}

// containsBody reports whether any message of the request carries the named
// body.
func containsBody(req model.Request, body string) bool {
	return countBody(req, body) > 0
}

// carriesSystemBody reports whether a system-role boundary message of the
// request carries the named body.
func carriesSystemBody(req model.Request, body string) bool {
	for _, msg := range req.Messages {
		if msg.Role == model.RoleSystem && strings.Contains(msg.Content, body) {
			return true
		}
	}
	return false
}

// countBody reports how many messages of the request carry the named body.
func countBody(req model.Request, body string) int {
	got := 0
	for _, msg := range req.Messages {
		if strings.Contains(msg.Content, body) {
			got++
		}
	}
	return got
}

// loadedResult is one settled skill load the model context must present.
type loadedResult struct {
	callID string
	text   string
}

// presentsLoadedResult reports whether one message presents the settled body
// of the load: the live observation the decision of its range reads (user
// role), or the result fact the decision after the closed range reads (tool
// role). Both carry the call identity and the settled body, and the receipt
// "ok" carries none of it.
func presentsLoadedResult(message model.Message, want loadedResult) bool {
	if message.ToolID != want.callID || message.ToolName != "skill_load" {
		return false
	}
	if message.Role != model.RoleUser && message.Role != model.RoleTool {
		return false
	}
	return strings.Contains(message.Content, want.text)
}
